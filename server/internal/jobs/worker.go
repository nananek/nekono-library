package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/events"
	"github.com/nananek/nekono-library/server/internal/importer"
	"github.com/nananek/nekono-library/server/internal/storage"
)

type Worker struct {
	Store    *db.Store
	Blobs    storage.BlobStore
	CacheDir string
	Hub      *events.Hub
	Poll     time.Duration
	Cleanup  time.Duration
}

func NewWorker(store *db.Store, blobs storage.BlobStore, cacheDir string, hub *events.Hub) *Worker {
	return &Worker{
		Store: store, Blobs: blobs, CacheDir: cacheDir, Hub: hub,
		Poll: 2 * time.Second, Cleanup: 10 * time.Minute,
	}
}

const uploadImportGrace = 24 * time.Hour

func expiredUploadState(state string) bool {
	switch state {
	case "open", "expired", "finalizing", "completing":
		return true
	}
	return false
}

func (w *Worker) Start(ctx context.Context) {
	if err := os.MkdirAll(filepath.Join(w.CacheDir, "tmp"), 0o755); err != nil {
		log.Printf("worker: mkdir cache: %q", err)
	}
	go func() {
		t := time.NewTicker(w.Cleanup)
		defer t.Stop()
		w.CleanupOnce(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				w.CleanupOnce(ctx)
			}
		}
	}()
	go func() {
		poll := w.Poll
		if poll <= 0 {
			poll = 2 * time.Second
		}
		for {
			if ctx.Err() != nil {
				return
			}
			processed, err := w.RunOnce(ctx)
			if err != nil {
				log.Printf("worker: %q", err)
			}
			if processed {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(poll):
			}
		}
	}()
}

// RunOnce claims and processes at most one job.
func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	job, err := w.Store.ClaimJob(ctx)
	if err != nil {
		return false, err
	}
	if job == nil {
		return false, nil
	}
	defer w.Store.ReleaseJobLock(job.ID)
	w.publish(job.ID, "running", 0, nil, "")
	state := "done"
	errMsg := ""
	var result any
	switch job.Kind {
	case "import_upload":
		result, err = w.handleImport(ctx, job.ID, job.Args)
	case "export_pdf":
		result, err = w.handleExport(ctx, job.ID, job.Args)
	default:
		err = fmt.Errorf("unknown job kind %q", job.Kind)
	}
	if err != nil {
		state = "failed"
		log.Printf("job %s (%s) failed: %q", job.ID, job.Kind, err)
		errMsg = publicJobError(err)
	}
	if ferr := w.Store.FinishJob(ctx, job.ID, state, errMsg, result); ferr != nil {
		return true, fmt.Errorf("finish job %s: %w", job.ID, ferr)
	}
	progress := 100
	if state == "failed" {
		progress = 0
	}
	w.publish(job.ID, state, progress, result, errMsg)
	return true, nil
}

func publicJobError(err error) string {
	switch {
	case errors.Is(err, importer.ErrInvalidArchive), errors.Is(err, importer.ErrInvalidBook):
		return "invalid book file"
	case strings.Contains(err.Error(), "legacy_pdf_background"):
		return "legacy_pdf_background: 旧形式の本です。削除して取り込み直してください"
	case strings.Contains(err.Error(), "font_missing"):
		return "font_missing: テキスト注釈に必要なフォントが見つかりません"
	default:
		return "internal error"
	}
}

func (w *Worker) publish(jobID, state string, progress int, result any, errMsg string) {
	if w.Hub == nil {
		return
	}
	w.Hub.Publish("job", map[string]any{
		"id": jobID, "state": state, "progress": progress, "result": result, "error": errMsg,
	})
}

func (w *Worker) progress(ctx context.Context, jobID string, p int) {
	_ = w.Store.UpdateJobProgress(ctx, jobID, p)
	w.publish(jobID, "running", p, nil, "")
}

func argsMap(args any) map[string]any {
	if m, ok := args.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func stringArg(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func boolArg(m map[string]any, key string) (bool, bool) {
	if v, ok := m[key].(bool); ok {
		return v, true
	}
	return false, false
}

func stringSliceArg(m map[string]any, key string) []string {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	switch t := v.(type) {
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case []string:
		return t
	case string:
		if strings.TrimSpace(t) == "" {
			return nil
		}
		parts := strings.Split(t, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if s := strings.TrimSpace(p); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

type blobSink struct {
	ctx     context.Context
	blobs   storage.BlobStore
	mu      *sync.Mutex
	created *[]string
	pin     func(ctx context.Context, key string, ensureBlob func(context.Context) error) error
}

func newBlobSink(ctx context.Context, blobs storage.BlobStore, pin func(context.Context, string, func(context.Context) error) error) blobSink {
	return blobSink{ctx: ctx, blobs: blobs, mu: &sync.Mutex{}, created: &[]string{}, pin: pin}
}

func (s blobSink) PutBytes(ctx context.Context, data []byte, contentType string) (string, error) {
	if s.mu != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	sum := sha256.Sum256(data)
	key := storage.AssetKey(hex.EncodeToString(sum[:]))
	ensureBlob := func(ctx context.Context) error {
		if _, err := s.blobs.Stat(ctx, key); err == nil {
			return nil
		} else if !errors.Is(err, storage.ErrNotFound) {
			return err
		}
		if err := s.blobs.Put(ctx, key, bytes.NewReader(data), int64(len(data)), contentType); err != nil {
			return err
		}
		if s.created != nil {
			*s.created = append(*s.created, key)
		}
		return nil
	}
	if s.pin != nil {
		if err := s.pin(ctx, key, ensureBlob); err != nil {
			return "", err
		}
		return key, nil
	}
	if err := ensureBlob(ctx); err != nil {
		return "", err
	}
	return key, nil
}

func (s blobSink) CreatedKeys() []string {
	if s.mu != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	if s.created == nil {
		return nil
	}
	return append([]string(nil), (*s.created)...)
}

func (w *Worker) handleImport(ctx context.Context, jobID string, args any) (any, error) {
	m := argsMap(args)
	uploadID := stringArg(m, "upload_id")
	if uploadID == "" {
		return nil, errors.New("upload_id missing")
	}
	cleanupCtx := context.WithoutCancel(ctx)
	defer func() {
		if err := w.Store.ReleaseAssetReservations(cleanupCtx, uploadID); err != nil {
			log.Printf("import release reservations %s: %q", uploadID, err)
		}
	}()
	unlock, err := w.Store.LockUpload(ctx, uploadID)
	if err != nil {
		return nil, fmt.Errorf("lock upload: %w", err)
	}
	up, err := w.Store.BeginUploadImporting(ctx, uploadID)
	unlock()
	if err != nil {
		return nil, fmt.Errorf("begin upload import: %w", err)
	}
	w.progress(ctx, jobID, 5)
	tmpDir := filepath.Join(w.CacheDir, "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(tmpDir, "import-*")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	defer tmp.Close()
	cleanupUpload := func() {
		w.removeUpload(cleanupCtx, uploadID)
	}
	rc, err := w.Blobs.Get(ctx, up.ObjectKey)
	if err != nil {
		cleanupUpload()
		return nil, fmt.Errorf("get upload object: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), rc)
	rc.Close()
	if err != nil {
		cleanupUpload()
		return nil, fmt.Errorf("download upload: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanupUpload()
		return nil, err
	}
	sha := hex.EncodeToString(h.Sum(nil))
	if up.Size > 0 && n != up.Size {
		cleanupUpload()
		return nil, fmt.Errorf("upload size mismatch: got %d, expected %d", n, up.Size)
	}
	if up.SHA256 != "" && !strings.EqualFold(up.SHA256, sha) {
		cleanupUpload()
		return nil, fmt.Errorf("sha256 mismatch")
	}
	w.progress(ctx, jobID, 20)
	if existing, err := w.Store.GetBookBySHA(ctx, sha); err == nil {
		cleanupUpload()
		return map[string]any{"book_id": existing.ID, "duplicate": true}, nil
	}
	kind, err := importer.DetectKind(tmpPath)
	if err != nil {
		cleanupUpload()
		return nil, err
	}
	w.progress(ctx, jobID, 35)
	sink := newBlobSink(ctx, w.Blobs, func(ctx context.Context, key string, ensureBlob func(context.Context) error) error {
		return w.Store.ReserveAsset(ctx, uploadID, key, ensureBlob)
	})
	cleanupAssets := func() {
		if err := w.Store.ReleaseAssetReservations(cleanupCtx, uploadID); err != nil {
			log.Printf("import cleanup reservations %s: %q", uploadID, err)
		}
		for _, key := range sink.CreatedKeys() {
			if _, err := w.Store.ReclaimAssetIfUnused(cleanupCtx, key, w.deleteAssetBlob); err != nil {
				log.Printf("import cleanup asset %s: %q", key, err)
			}
		}
	}
	var parsed *importer.ParsedBook
	switch kind {
	case "pdf":
		data, readErr := os.ReadFile(tmpPath)
		if readErr != nil {
			cleanupUpload()
			return nil, readErr
		}
		parsed, err = importer.ParsePDFBook(ctx, data, sha, sink)
	case "goodnotes":
		parsed, err = importer.ParseGoodNotes(ctx, tmpPath, sink)
	case "images":
		parsed, err = importer.ParseScanZIP(ctx, tmpPath, sink)
	default:
		err = fmt.Errorf("unsupported kind %q", kind)
	}
	if err != nil {
		cleanupAssets()
		cleanupUpload()
		return nil, fmt.Errorf("parse %s: %w", kind, err)
	}
	w.progress(ctx, jobID, 70)
	for _, warning := range parsed.Warnings {
		log.Printf("import warning (%s): %q", uploadID, warning)
	}
	var title, author, folderID, folderPath string
	if v, ok := up.Metadata["title"].(string); ok {
		title = v
	}
	if v, ok := up.Metadata["author"].(string); ok {
		author = v
	}
	if v, ok := up.Metadata["folder_id"].(string); ok {
		folderID = v
	}
	if v, ok := up.Metadata["folder_path"].(string); ok {
		folderPath = v
	}
	tags := stringSliceArg(up.Metadata, "tags")
	input := db.ImportBookInput{
		Title: title, Author: author, FolderID: folderID, FolderPath: folderPath,
		Tags: tags, Filename: up.Filename, ReservationID: uploadID,
		VerifyAsset: func(ctx context.Context, key string) error {
			if _, err := w.Blobs.Stat(ctx, key); err != nil {
				return fmt.Errorf("asset %s missing: %w", key, err)
			}
			return nil
		},
	}
	bookID, duplicate, err := w.Store.PersistImportedBook(ctx, input, parsed, sha)
	if err != nil {
		cleanupAssets()
		cleanupUpload()
		return nil, fmt.Errorf("persist book: %w", err)
	}
	cleanupUpload()
	result := map[string]any{"book_id": bookID, "duplicate": duplicate}
	if len(parsed.Warnings) > 0 {
		result["warnings"] = parsed.Warnings
	}
	return result, nil
}

func (w *Worker) handleExport(ctx context.Context, jobID string, args any) (any, error) {
	m := argsMap(args)
	bookID := stringArg(m, "book_id")
	if bookID == "" {
		return nil, errors.New("book_id missing")
	}
	includeAnnotations, _ := boolArg(m, "annotations")
	book, err := w.Store.GetBook(ctx, bookID)
	if err != nil {
		return nil, fmt.Errorf("get book: %w", err)
	}
	w.progress(ctx, jobID, 15)
	pages, err := w.Store.ListPages(ctx, bookID)
	if err != nil {
		return nil, err
	}
	pe := make([]pageForExport, 0, len(pages))
	for _, p := range pages {
		var ref map[string]any
		_ = json.Unmarshal(p.BgRef, &ref)
		if kind, _ := ref["kind"].(string); kind == "pdf" {
			return nil, errors.New("legacy_pdf_background: 旧形式の本です。削除して取り込み直してください")
		}
		pePage := pageForExport{Idx: p.Idx, WidthPt: p.WidthPt, HeightPt: p.HeightPt, BgRef: ref}
		if includeAnnotations {
			elems, err := w.Store.ListElements(ctx, bookID, p.Idx)
			if err != nil {
				return nil, fmt.Errorf("list annotation elements: %w", err)
			}
			pePage.Elements = elems
		}
		pe = append(pe, pePage)
	}
	outlines, err := w.Store.ListOutlines(ctx, bookID)
	if err != nil {
		return nil, err
	}
	runner := &exportRunner{blobs: w.Blobs, cacheDir: w.CacheDir}
	w.progress(ctx, jobID, 40)
	key, err := runner.run(ctx, jobID, bookID, book.SourceKind, pe, outlines)
	if err != nil {
		return nil, err
	}
	w.progress(ctx, jobID, 95)
	return map[string]any{"key": key, "url": "/api/v1/exports/" + jobID + "/file"}, nil
}

func (w *Worker) deleteAssetBlob(ctx context.Context, key string) error {
	if w.Blobs == nil {
		return nil
	}
	err := w.Blobs.Delete(ctx, key)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	return err
}

func (w *Worker) deleteUploadBlob(ctx context.Context, key string) error {
	if w.Blobs == nil {
		return nil
	}
	err := w.Blobs.Delete(ctx, key)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	return err
}

func (w *Worker) abortUploadMultipart(ctx context.Context, key, multipartID string) error {
	if w.Blobs == nil {
		return nil
	}
	err := w.Blobs.AbortMultipartUpload(ctx, key, multipartID)
	if storage.IsMissingMultipartUpload(err) {
		return nil
	}
	return err
}

func (w *Worker) removeUploadLocked(ctx context.Context, uploadID string) {
	if _, err := w.Store.RemoveUpload(ctx, uploadID); err != nil {
		if !errors.Is(err, db.ErrNotFound) {
			log.Printf("worker: remove upload %s: %q", uploadID, err)
		}
	}
	if _, err := w.Store.ReclaimUploadObjects(ctx, uploadID, 1000, w.deleteUploadBlob, w.abortUploadMultipart); err != nil {
		log.Printf("worker: reclaim upload objects %s: %q", uploadID, err)
	}
	if _, err := w.Store.ReclaimUploadMultipartAborts(ctx, uploadID, 1000, w.abortUploadMultipart); err != nil {
		log.Printf("worker: reclaim upload multipart aborts %s: %q", uploadID, err)
	}
}

func (w *Worker) removeUpload(ctx context.Context, uploadID string) {
	unlock, err := w.Store.LockUpload(ctx, uploadID)
	if err != nil {
		log.Printf("worker: lock upload %s: %q", uploadID, err)
		return
	}
	defer unlock()
	w.removeUploadLocked(ctx, uploadID)
}

func (w *Worker) CleanupOnce(ctx context.Context) {
	now := time.Now()
	ups, err := w.Store.ListExpiredUploads(ctx, now)
	if err == nil {
		for _, listed := range ups {
			unlock, lockErr := w.Store.LockUpload(ctx, listed.ID)
			if lockErr != nil {
				log.Printf("worker: lock expired upload %s: %q", listed.ID, lockErr)
				continue
			}
			up, getErr := w.Store.GetUpload(ctx, listed.ID)
			if getErr == nil && expiredUploadState(up.State) && time.Now().After(up.ExpiresAt) {
				if _, removeErr := w.Store.RemoveUpload(ctx, up.ID); removeErr != nil && !errors.Is(removeErr, db.ErrNotFound) {
					log.Printf("worker: remove expired upload %s: %q", up.ID, removeErr)
				}
				if _, reclaimErr := w.Store.ReclaimUploadObjects(ctx, up.ID, 1000, w.deleteUploadBlob, w.abortUploadMultipart); reclaimErr != nil {
					log.Printf("worker: reclaim expired upload %s: %q", up.ID, reclaimErr)
				}
			}
			unlock()
		}
	}
	staleBefore := now.Add(-uploadImportGrace)
	if stale, err := w.Store.ListStaleCompletedUploads(ctx, staleBefore); err == nil {
		for _, listed := range stale {
			unlock, lockErr := w.Store.LockUpload(ctx, listed.ID)
			if lockErr != nil {
				log.Printf("worker: lock stale upload %s: %q", listed.ID, lockErr)
				continue
			}
			up, getErr := w.Store.GetUpload(ctx, listed.ID)
			if getErr == nil && (up.State == "completed" || up.State == "importing") {
				staleAt := up.CreatedAt
				if up.CompletedAt != nil {
					staleAt = *up.CompletedAt
				}
				if up.ImportingAt != nil {
					staleAt = *up.ImportingAt
				}
				if staleAt.Before(staleBefore) {
					if _, removeErr := w.Store.RemoveUpload(ctx, up.ID); removeErr != nil && !errors.Is(removeErr, db.ErrNotFound) {
						log.Printf("worker: remove stale upload %s: %q", up.ID, removeErr)
					}
					if _, reclaimErr := w.Store.ReclaimUploadObjects(ctx, up.ID, 1000, w.deleteUploadBlob, w.abortUploadMultipart); reclaimErr != nil {
						log.Printf("worker: reclaim stale upload %s: %q", up.ID, reclaimErr)
					}
					if _, abortErr := w.Store.ReclaimUploadMultipartAborts(ctx, up.ID, 1000, w.abortUploadMultipart); abortErr != nil {
						log.Printf("worker: reclaim stale upload aborts %s: %q", up.ID, abortErr)
					}
				}
			}
			unlock()
		}
	}
	if _, err := w.Store.ReclaimUploadQueue(ctx, 100, now.Add(-15*time.Minute), w.deleteUploadBlob, w.abortUploadMultipart); err != nil {
		log.Printf("cleanup queued upload objects: %q", err)
	}
	if _, err := w.Store.ReclaimUploadMultipartAborts(ctx, "", 100, w.abortUploadMultipart); err != nil {
		log.Printf("cleanup upload multipart aborts: %q", err)
	}
	old, err := w.Store.OldDoneExportJobs(ctx, now.Add(-7*24*time.Hour))
	if err == nil {
		for _, id := range old {
			_ = w.Blobs.Delete(ctx, storage.ExportKey(id))
		}
	}
	if err := w.Store.PurgeExpiredAuth(ctx, now); err != nil {
		log.Printf("purge expired auth: %q", err)
	}
	if err := w.Store.PurgeStaleAssetReservations(ctx, now.Add(-24*time.Hour)); err != nil {
		log.Printf("purge stale asset reservations: %q", err)
	}
	if keys, err := w.Store.ListAssetReclaimQueue(ctx, 100); err == nil {
		for _, key := range keys {
			if _, err := w.Store.ReclaimAssetIfUnused(ctx, key, w.deleteAssetBlob); err != nil {
				log.Printf("cleanup queued asset %s: %q", key, err)
			}
		}
	}
	if keys, err := w.Store.ListDeletingAssets(ctx, 100); err == nil {
		for _, key := range keys {
			if _, err := w.Store.ReclaimAssetIfUnused(ctx, key, w.deleteAssetBlob); err != nil {
				log.Printf("cleanup asset %s: %q", key, err)
			}
		}
	}
}
