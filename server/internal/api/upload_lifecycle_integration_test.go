package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/auth"
	"github.com/nananek/nekono-library/server/internal/config"
	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/jobs"
	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/storage"
)

type uploadIT struct {
	store  *db.Store
	blobs  storage.BlobStore
	srv    *Server
	cookie string
}

func newUploadIT(t *testing.T) *uploadIT {
	t.Helper()
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	blobs := integrationS3(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)
	store, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	lockConn, err := store.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock(4242424242)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)
		lockConn.Release()
	})
	if _, err := store.Pool().Exec(ctx, `TRUNCATE books, folders, tags, book_tags, pages, page_text_revisions,
		ops, elements, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations,
		asset_reclaim_queue, upload_reclaim_queue RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("secret")
	if err != nil {
		t.Fatal(err)
	}
	username := "upload-it-owner"
	cfg := config.Config{Username: username, PasswordHash: hash, RPID: "localhost", Origin: "https://localhost", CacheDir: t.TempDir()}
	svc, err := auth.NewService(store, auth.Config{Username: username, PasswordHash: hash, RPID: "localhost", Origin: "https://localhost"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureOwner(ctx); err != nil {
		t.Fatal(err)
	}
	tok, _, err := svc.LoginPassword(ctx, username, "secret", "integration", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(Options{Config: cfg, Store: store, Auth: svc, Blobs: blobs})
	return &uploadIT{store: store, blobs: blobs, srv: srv, cookie: sessionCookieName + "=" + tok}
}

func (e *uploadIT) do(method, path string, body []byte, contentType string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set("Cookie", e.cookie)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	e.srv.ServeHTTP(w, r)
	return w
}

func (e *uploadIT) createUpload(t *testing.T, size int64, sha string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"filename": "it.bin", "size": size, "sha256": sha})
	w := e.do("POST", "/api/v1/uploads", body, "application/json")
	if w.Code != http.StatusCreated {
		t.Fatalf("create upload status=%d body=%s", w.Code, w.Body.String())
	}
	var out struct {
		ID string `json:"upload_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.ID == "" {
		t.Fatalf("create upload body=%s err=%v", w.Body.String(), err)
	}
	return out.ID
}

func (e *uploadIT) putID(id string, offset int64, data []byte) *httptest.ResponseRecorder {
	return e.do("PUT", fmt.Sprintf("/api/v1/uploads/%s?offset=%d", id, offset), data, "application/octet-stream")
}

func (e *uploadIT) complete(id string, meta map[string]any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(meta)
	return e.do("POST", "/api/v1/uploads/"+id+"/complete", raw, "application/json")
}

func (e *uploadIT) readKey(t *testing.T, key string) ([]byte, bool) {
	t.Helper()
	rc, err := e.blobs.Get(context.Background(), key)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return nil, false
		}
		// Some S3 implementations surface missing objects as status errors.
		if strings.Contains(err.Error(), "NoSuchKey") || strings.Contains(err.Error(), "NotFound") || strings.Contains(err.Error(), "404") {
			return nil, false
		}
		t.Fatalf("get %s: %v", key, err)
	}
	defer rc.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(rc); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return buf.Bytes(), true
}

func (e *uploadIT) jobCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM jobs WHERE kind='import_upload'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *uploadIT) reclaimRows(t *testing.T, uploadID string) int {
	t.Helper()
	var n int
	if err := e.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM upload_reclaim_queue WHERE upload_id=$1::uuid`, uploadID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestIntegrationUploadConcurrentNonOverlappingPut(t *testing.T) {
	e := newUploadIT(t)
	ctx := context.Background()
	for round := 0; round < 4; round++ {
		const chunk = 512
		parts := make([][]byte, 8)
		var full bytes.Buffer
		for i := range parts {
			p := bytes.Repeat([]byte{byte('A' + (round*7+i)%26)}, chunk)
			parts[i] = p
			full.Write(p)
		}
		sum := sha256.Sum256(full.Bytes())
		sha := hex.EncodeToString(sum[:])
		id := e.createUpload(t, int64(full.Len()), sha)
		var wg sync.WaitGroup
		errs := make(chan string, len(parts))
		for i := range parts {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				w := e.putID(id, int64(i*chunk), parts[i])
				if w.Code != http.StatusOK {
					errs <- fmt.Sprintf("offset %d status=%d body=%s", i*chunk, w.Code, w.Body.String())
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for msg := range errs {
			t.Fatal(msg)
		}
		w := e.complete(id, map[string]any{"title": fmt.Sprintf("Concurrent-%d", round)})
		if w.Code != http.StatusAccepted {
			t.Fatalf("round %d complete status=%d body=%s", round, w.Code, w.Body.String())
		}
		got, ok := e.readKey(t, storage.UploadKey(id))
		if !ok || !bytes.Equal(got, full.Bytes()) {
			t.Fatalf("round %d final object mismatch len=%d want=%d", round, len(got), full.Len())
		}
		// Completed upload objects are durable through the queue and the import
		// job still sees the complete object.
		u, err := e.store.GetUpload(ctx, id)
		if err != nil || u.State != "completed" || u.JobID == nil {
			t.Fatalf("upload after complete=%+v err=%v", u, err)
		}
		if w := e.do("DELETE", "/api/v1/uploads/"+id, nil, ""); w.Code != http.StatusNoContent {
			t.Fatalf("cleanup delete status=%d body=%s", w.Code, w.Body.String())
		}
		if _, ok := e.readKey(t, storage.UploadKey(id)); ok {
			t.Fatal("final object remained after delete")
		}
		if n := e.reclaimRows(t, id); n != 0 {
			t.Fatalf("reclaim rows left after delete=%d", n)
		}
	}
}

func TestIntegrationUploadSameOffsetResendGapAndConcurrentOverwrite(t *testing.T) {
	e := newUploadIT(t)
	ctx := context.Background()
	// Full coverage first, then shrink the same offset and leave a hole.
	data := []byte("abcdefghijkl")
	id := e.createUpload(t, int64(len(data)), "")
	if w := e.putID(id, 0, data[:6]); w.Code != 200 {
		t.Fatalf("put 0 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(id, 6, data[6:]); w.Code != 200 {
		t.Fatalf("put 6 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(id, 0, data[:2]); w.Code != 200 {
		t.Fatalf("resend shorter status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.complete(id, map[string]any{}); w.Code != http.StatusConflict {
		t.Fatalf("complete with same-offset hole status=%d body=%s", w.Code, w.Body.String())
	}
	if e.jobCount(t) != 0 {
		t.Fatal("job created for incomplete upload")
	}
	if _, ok := e.readKey(t, storage.UploadKey(id)); ok {
		t.Fatal("incomplete upload produced a final object")
	}
	// A digest-matched repair at the same offset restores contiguous coverage.
	if w := e.putID(id, 0, data[:6]); w.Code != 200 {
		t.Fatalf("repair status=%d body=%s", w.Code, w.Body.String())
	}
	sum := sha256.Sum256(data)
	if w := e.complete(id, map[string]any{}); w.Code != http.StatusAccepted {
		t.Fatalf("complete after repair status=%d body=%s", w.Code, w.Body.String())
	}
	got, ok := e.readKey(t, storage.UploadKey(id))
	if !ok || !bytes.Equal(got, data) {
		t.Fatalf("repaired object=%q ok=%v", got, ok)
	}
	_ = sum

	// Concurrent same-offset PUTs with identical spans must not tear bytes.
	for round := 0; round < 4; round++ {
		id := e.createUpload(t, 8, "")
		if w := e.putID(id, 4, []byte("TAIL")); w.Code != 200 {
			t.Fatalf("tail put status=%d body=%s", w.Code, w.Body.String())
		}
		var wg sync.WaitGroup
		results := make(chan *httptest.ResponseRecorder, 2)
		for _, v := range []string{"AAAA", "BBBB"} {
			wg.Add(1)
			go func(v string) {
				defer wg.Done()
				results <- e.putID(id, 0, []byte(v))
			}(v)
		}
		wg.Wait()
		close(results)
		for w := range results {
			if w.Code != 200 {
				t.Fatalf("concurrent same-offset put status=%d body=%s", w.Code, w.Body.String())
			}
		}
		if w := e.complete(id, map[string]any{}); w.Code != http.StatusAccepted {
			t.Fatalf("complete after same-offset overwrite status=%d body=%s", w.Code, w.Body.String())
		}
		got, ok := e.readKey(t, storage.UploadKey(id))
		if !ok || len(got) != 8 || string(got[4:]) != "TAIL" {
			t.Fatalf("same-offset result=%q ok=%v", got, ok)
		}
		if string(got[:4]) != "AAAA" && string(got[:4]) != "BBBB" {
			t.Fatalf("torn same-offset bytes=%q", got[:4])
		}
	}
	_ = ctx
}

func TestIntegrationUploadCompleteRejectsGapsAndBadDigest(t *testing.T) {
	e := newUploadIT(t)
	ctx := context.Background()
	// Single-part hole.
	id := e.createUpload(t, 10, "")
	if w := e.putID(id, 0, []byte("abc")); w.Code != 200 {
		t.Fatalf("put status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.complete(id, map[string]any{}); w.Code != http.StatusConflict {
		t.Fatalf("single-part hole complete status=%d body=%s", w.Code, w.Body.String())
	}
	u, err := e.store.GetUpload(ctx, id)
	if err != nil || u.State != "open" {
		t.Fatalf("upload state after rejected complete=%+v err=%v", u, err)
	}
	if _, ok := e.readKey(t, storage.UploadKey(id)); ok {
		t.Fatal("single-part hole materialized an object")
	}

	// Aligned chunked (multipart-style) span hole.
	id2 := e.createUpload(t, 30, "")
	if w := e.putID(id2, 0, []byte("0123456789")); w.Code != 200 {
		t.Fatalf("put part0 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(id2, 20, []byte("abcdefghij")); w.Code != 200 {
		t.Fatalf("put part2 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.complete(id2, map[string]any{}); w.Code != http.StatusConflict {
		t.Fatalf("aligned span hole complete status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(id2, 10, []byte("KLMNOPQRST")); w.Code != 200 {
		t.Fatalf("fill part1 status=%d body=%s", w.Code, w.Body.String())
	}
	// Use a deliberately small chunk size to exercise aligned chunks through
	// the real HTTP API.
	if w := e.complete(id2, map[string]any{}); w.Code != http.StatusAccepted {
		t.Fatalf("complete after filling hole status=%d body=%s", w.Code, w.Body.String())
	}
	got2, ok := e.readKey(t, storage.UploadKey(id2))
	if !ok || string(got2) != "0123456789KLMNOPQRSTabcdefghij" {
		t.Fatalf("aligned assembled=%q ok=%v", got2, ok)
	}

	// Seeded chunked upload with a small chunk size: aligned part spans with a
	// hole must also be rejected and accepted only after the hole is filled.
	idChunked := uuid.NewString()
	chunkedKey := storage.UploadKey(idChunked)
	if err := e.store.InsertUpload(ctx, model.Upload{
		ID: idChunked, State: "open", Filename: "aligned.bin", Size: 30, ObjectKey: chunkedKey,
		ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(), ChunkSize: 10,
		MultipartID: uploadChunkedMode, Mode: uploadChunkedMode, Metadata: map[string]any{},
		Parts: map[string]model.UploadPartInfo{},
	}); err != nil {
		t.Fatal(err)
	}
	if w := e.putID(idChunked, 0, []byte("0123456789")); w.Code != 200 {
		t.Fatalf("chunked aligned put part0 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(idChunked, 20, []byte("abcdefghij")); w.Code != 200 {
		t.Fatalf("chunked aligned put part2 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.complete(idChunked, map[string]any{}); w.Code != http.StatusConflict {
		t.Fatalf("chunked aligned span hole complete status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(idChunked, 10, []byte("KLMNOPQRST")); w.Code != 200 {
		t.Fatalf("chunked aligned fill part1 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.complete(idChunked, map[string]any{}); w.Code != http.StatusAccepted {
		t.Fatalf("chunked aligned complete after fill status=%d body=%s", w.Code, w.Body.String())
	}
	gotChunked, ok := e.readKey(t, chunkedKey)
	if !ok || string(gotChunked) != "0123456789KLMNOPQRSTabcdefghij" {
		t.Fatalf("chunked aligned assembled=%q ok=%v", gotChunked, ok)
	}

	// Legacy S3 multipart gap rejection.
	mpID := uuid.NewString()
	mpKey := storage.UploadKey(mpID)
	mp, err := e.blobs.CreateMultipartUpload(ctx, mpKey, "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.InsertUpload(ctx, model.Upload{
		ID: mpID, State: "open", Filename: "mp.bin", Size: 30, ObjectKey: mpKey,
		ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(), ChunkSize: 10,
		MultipartID: mp, Mode: "multipart", Metadata: map[string]any{},
		Parts: map[string]model.UploadPartInfo{},
	}); err != nil {
		t.Fatal(err)
	}
	if w := e.putID(mpID, 0, []byte("0123456789")); w.Code != 200 {
		t.Fatalf("legacy put part0 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(mpID, 20, []byte("abcdefghij")); w.Code != 200 {
		t.Fatalf("legacy put part2 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.complete(mpID, map[string]any{}); w.Code != http.StatusConflict {
		t.Fatalf("legacy multipart gap complete status=%d body=%s", w.Code, w.Body.String())
	}

	// Versioned chunk digest mismatch is rejected, then partial repair with a
	// valid digest succeeds and only the repaired part is used.
	data := []byte("abcdefghijkl")
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	id3 := e.createUpload(t, int64(len(data)), sha)
	if w := e.putID(id3, 0, data[:6]); w.Code != 200 {
		t.Fatalf("put0 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(id3, 6, data[6:]); w.Code != 200 {
		t.Fatalf("put6 status=%d body=%s", w.Code, w.Body.String())
	}
	u3, err := e.store.GetUpload(ctx, id3)
	if err != nil {
		t.Fatal(err)
	}
	part0 := u3.Parts[fmt.Sprint(-1)]
	if part0.Key == "" {
		t.Fatalf("missing versioned key for part0: %+v", u3.Parts)
	}
	if err := e.blobs.Put(ctx, part0.Key, bytes.NewReader([]byte("XXXXXX")), 6, "application/octet-stream"); err != nil {
		t.Fatal(err)
	}
	if w := e.complete(id3, map[string]any{}); w.Code != http.StatusConflict {
		t.Fatalf("tampered part complete status=%d body=%s", w.Code, w.Body.String())
	}
	if e.jobCount(t) != 2 { // id2 and idChunked jobs exist
		t.Fatalf("job count after bad digest=%d want 2", e.jobCount(t))
	}
	if w := e.putID(id3, 0, data[:6]); w.Code != 200 {
		t.Fatalf("repair put0 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.complete(id3, map[string]any{}); w.Code != http.StatusAccepted {
		t.Fatalf("complete after repair status=%d body=%s", w.Code, w.Body.String())
	}
	got3, ok := e.readKey(t, storage.UploadKey(id3))
	if !ok || !bytes.Equal(got3, data) {
		t.Fatalf("repaired final=%q ok=%v", got3, ok)
	}

	// Declared whole-file SHA mismatch must never complete.
	badSHA := strings.Repeat("00", 32)
	id4 := e.createUpload(t, 6, badSHA)
	if w := e.putID(id4, 0, []byte("abcdef")); w.Code != 200 {
		t.Fatalf("put id4 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.complete(id4, map[string]any{}); w.Code != http.StatusConflict {
		t.Fatalf("bad sha complete status=%d body=%s", w.Code, w.Body.String())
	}
	if e.jobCount(t) != 3 { // id2, idChunked and id3 only
		t.Fatalf("job count after bad SHA=%d want 3", e.jobCount(t))
	}
}

func TestIntegrationUploadDeleteAndCleanupRaces(t *testing.T) {
	e := newUploadIT(t)
	ctx := context.Background()
	// Delete racing with PUT: after 204 the upload must not revive or leave
	// objects behind.
	for round := 0; round < 5; round++ {
		id := e.createUpload(t, 1024, "")
		var wg sync.WaitGroup
		putCh := make(chan *httptest.ResponseRecorder, 1)
		delCh := make(chan *httptest.ResponseRecorder, 1)
		wg.Add(2)
		go func() {
			defer wg.Done()
			putCh <- e.putID(id, 0, bytes.Repeat([]byte("x"), 512))
		}()
		go func() {
			defer wg.Done()
			delCh <- e.do("DELETE", "/api/v1/uploads/"+id, nil, "")
		}()
		wg.Wait()
		putResp := <-putCh
		delResp := <-delCh
		if delResp.Code != http.StatusNoContent && delResp.Code != http.StatusNotFound {
			t.Fatalf("round %d delete status=%d body=%s", round, delResp.Code, delResp.Body.String())
		}
		if putResp.Code != http.StatusOK && putResp.Code != http.StatusNotFound && putResp.Code != http.StatusConflict {
			t.Fatalf("round %d put status=%d body=%s", round, putResp.Code, putResp.Body.String())
		}
		if w := e.putID(id, 0, []byte("revive")); w.Code != http.StatusNotFound {
			t.Fatalf("round %d put after delete status=%d body=%s", round, w.Code, w.Body.String())
		}
		if w := e.complete(id, map[string]any{}); w.Code != http.StatusNotFound {
			t.Fatalf("round %d complete after delete status=%d body=%s", round, w.Code, w.Body.String())
		}
		if _, ok := e.readKey(t, storage.UploadKey(id)); ok {
			t.Fatalf("round %d orphan object after delete", round)
		}
		if n := e.reclaimRows(t, id); n != 0 {
			t.Fatalf("round %d reclaim rows left=%d", round, n)
		}
	}

	// A completing upload (interrupted before final commit) is cleaned up by
	// the expiry worker; a late retry must not recreate the object or job.
	id := e.createUpload(t, 12, "")
	data := []byte("abcdefghijkl")
	if w := e.putID(id, 0, data[:6]); w.Code != 200 {
		t.Fatalf("put0 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(id, 6, data[6:]); w.Code != 200 {
		t.Fatalf("put6 status=%d body=%s", w.Code, w.Body.String())
	}
	u, err := e.store.GetUpload(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.BeginUploadCompleting(ctx, id, map[string]any{"title": "Stale"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Simulate a final object left behind by a crash during completing.
	if err := e.blobs.Put(ctx, u.ObjectKey, bytes.NewReader(data), int64(len(data)), "application/octet-stream"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Pool().Exec(ctx, `UPDATE uploads SET expires_at=now() - interval '1 hour' WHERE id=$1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	worker := jobs.NewWorker(e.store, e.blobs, t.TempDir(), nil)
	worker.CleanupOnce(ctx)
	if _, err := e.store.GetUpload(ctx, id); err == nil {
		t.Fatal("expired completing upload row was not removed")
	}
	if _, ok := e.readKey(t, u.ObjectKey); ok {
		t.Fatal("expired completing upload object was not reclaimed")
	}
	if n := e.reclaimRows(t, id); n != 0 {
		t.Fatalf("expired upload reclaim rows left=%d", n)
	}
	if w := e.complete(id, map[string]any{}); w.Code != http.StatusNotFound {
		t.Fatalf("late complete after cleanup status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(id, 0, []byte("late")); w.Code != http.StatusNotFound {
		t.Fatalf("late put after cleanup status=%d body=%s", w.Code, w.Body.String())
	}
	if _, ok := e.readKey(t, u.ObjectKey); ok {
		t.Fatal("late request recreated an orphan object after cleanup")
	}
	if e.jobCount(t) != 0 {
		t.Fatalf("job created for cleaned upload=%d", e.jobCount(t))
	}
}

func TestIntegrationUploadCompletingRetryIdempotent(t *testing.T) {
	e := newUploadIT(t)
	ctx := context.Background()
	data := []byte("abcdefghijkl")
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	id := e.createUpload(t, int64(len(data)), sha)
	if w := e.putID(id, 0, data[:6]); w.Code != 200 {
		t.Fatalf("put0 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(id, 6, data[6:]); w.Code != 200 {
		t.Fatalf("put6 status=%d body=%s", w.Code, w.Body.String())
	}
	// Commit the persistent completing state as if a previous completion
	// attempt had crashed before creating the job.
	if _, err := e.store.BeginUploadCompleting(ctx, id, map[string]any{"title": "Retry"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if w := e.complete(id, map[string]any{"title": "Ignored"}); w.Code != http.StatusAccepted {
		t.Fatalf("resume complete status=%d body=%s", w.Code, w.Body.String())
	}
	if e.jobCount(t) != 1 {
		t.Fatalf("job count after resume=%d want 1", e.jobCount(t))
	}
	u, err := e.store.GetUpload(ctx, id)
	if err != nil || u.State != "completed" || u.JobID == nil {
		t.Fatalf("upload after resume=%+v err=%v", u, err)
	}
	if u.Metadata["title"] != "Retry" {
		t.Fatalf("metadata overwritten on resume: %+v", u.Metadata)
	}
	// Second call after completion keeps the existing conflict contract and
	// does not create another job.
	if w := e.complete(id, map[string]any{}); w.Code != http.StatusConflict {
		t.Fatalf("second complete status=%d body=%s", w.Code, w.Body.String())
	}
	if e.jobCount(t) != 1 {
		t.Fatalf("duplicate job count=%d want 1", e.jobCount(t))
	}
	got, ok := e.readKey(t, storage.UploadKey(id))
	if !ok || !bytes.Equal(got, data) {
		t.Fatalf("resumed object=%q ok=%v", got, ok)
	}
	// Versioned chunks are durably reclaimed after completion.
	worker := jobs.NewWorker(e.store, e.blobs, t.TempDir(), nil)
	worker.CleanupOnce(ctx)
	if n := e.reclaimRows(t, id); n != 1 {
		// Only the active final object row remains; chunk rows are gone.
		var active int
		if err := e.store.Pool().QueryRow(ctx, `SELECT count(*) FROM upload_reclaim_queue WHERE upload_id=$1::uuid`, id).Scan(&active); err != nil {
			t.Fatal(err)
		}
		if active != 1 {
			t.Fatalf("reclaim rows after cleanup=%d want 1 active final", active)
		}
	}

	// Legacy S3 multipart retry after CompleteMultipartUpload already consumed
	// the multipart upload but the DB commit failed.
	mpID := uuid.NewString()
	mpKey := storage.UploadKey(mpID)
	mp, err := e.blobs.CreateMultipartUpload(ctx, mpKey, "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.InsertUpload(ctx, model.Upload{
		ID: mpID, State: "open", Filename: "mp-retry.bin", Size: int64(len(data)),
		SHA256: sha, ObjectKey: mpKey, ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(),
		ChunkSize: int64(len(data)), MultipartID: mp, Mode: "multipart", Metadata: map[string]any{},
		Parts: map[string]model.UploadPartInfo{},
	}); err != nil {
		t.Fatal(err)
	}
	if w := e.putID(mpID, 0, data); w.Code != 200 {
		t.Fatalf("legacy put status=%d body=%s", w.Code, w.Body.String())
	}
	uLegacy, err := e.store.GetUpload(ctx, mpID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.BeginUploadCompleting(ctx, mpID, map[string]any{"title": "LegacyRetry"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	part1 := uLegacy.Parts["1"]
	if err := e.blobs.CompleteMultipartUpload(ctx, mpKey, mp, []storage.CompletedPart{{PartNumber: 1, ETag: part1.ETag}}); err != nil {
		t.Fatal(err)
	}
	if w := e.complete(mpID, map[string]any{}); w.Code != http.StatusAccepted {
		t.Fatalf("legacy retry complete status=%d body=%s", w.Code, w.Body.String())
	}
	gotLegacy, ok := e.readKey(t, mpKey)
	if !ok || !bytes.Equal(gotLegacy, data) {
		t.Fatalf("legacy retry object=%q ok=%v", gotLegacy, ok)
	}
	if e.jobCount(t) != 2 {
		t.Fatalf("legacy retry job count=%d want 2", e.jobCount(t))
	}
}

type failingDeleteBlobs struct {
	storage.BlobStore
	fail atomic.Bool
}

func (b *failingDeleteBlobs) Delete(ctx context.Context, key string) error {
	if b.fail.Load() {
		return errors.New("injected delete failure")
	}
	return b.BlobStore.Delete(ctx, key)
}

func TestIntegrationUploadReclaimQueueRetriesDeleteFailure(t *testing.T) {
	e := newUploadIT(t)
	ctx := context.Background()
	id := e.createUpload(t, 12, "")
	data := []byte("abcdefghijkl")
	if w := e.putID(id, 0, data[:6]); w.Code != 200 {
		t.Fatalf("put0 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(id, 6, data[6:]); w.Code != 200 {
		t.Fatalf("put6 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.complete(id, map[string]any{}); w.Code != http.StatusAccepted {
		t.Fatalf("complete status=%d body=%s", w.Code, w.Body.String())
	}
	failBlobs := &failingDeleteBlobs{BlobStore: e.blobs}
	failBlobs.fail.Store(true)
	e.srv = New(Options{Config: e.srv.cfg, Store: e.store, Auth: e.srv.auth, Blobs: failBlobs})
	if w := e.do("DELETE", "/api/v1/uploads/"+id, nil, ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete with failing blob status=%d body=%s", w.Code, w.Body.String())
	}
	if _, err := e.store.GetUpload(ctx, id); err == nil {
		t.Fatal("upload row should be removed even when blob delete fails")
	}
	if _, ok := e.readKey(t, storage.UploadKey(id)); !ok {
		t.Fatal("final object should remain while delete is failing")
	}
	if n := e.reclaimRows(t, id); n == 0 {
		t.Fatal("failed delete did not leave a durable reclaim queue entry")
	}
	failBlobs.fail.Store(false)
	worker := jobs.NewWorker(e.store, failBlobs, t.TempDir(), nil)
	worker.CleanupOnce(ctx)
	if _, ok := e.readKey(t, storage.UploadKey(id)); ok {
		t.Fatal("worker did not retry and delete the queued object")
	}
	if n := e.reclaimRows(t, id); n != 0 {
		t.Fatalf("reclaim rows remained after retry=%d", n)
	}
}

type blockingVersionBlobs struct {
	storage.BlobStore
	uploadID string
	entered  chan struct{}
	release  chan struct{}
	once     sync.Once
	relOnce  sync.Once
}

func (b *blockingVersionBlobs) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if strings.HasPrefix(key, "uploads/"+b.uploadID+".v-") {
		b.once.Do(func() {
			close(b.entered)
			<-b.release
		})
	}
	return b.BlobStore.Get(ctx, key)
}

func (b *blockingVersionBlobs) releaseNow() {
	b.relOnce.Do(func() { close(b.release) })
}

func TestIntegrationUploadUUIDCaseVariantIsSerialized(t *testing.T) {
	e := newUploadIT(t)
	data := []byte("abcdefghijkl")
	id := e.createUpload(t, int64(len(data)), "")
	if w := e.putID(id, 0, data[:6]); w.Code != 200 {
		t.Fatalf("put0 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(id, 6, data[6:]); w.Code != 200 {
		t.Fatalf("put6 status=%d body=%s", w.Code, w.Body.String())
	}
	blocker := &blockingVersionBlobs{
		BlobStore: e.blobs, uploadID: id,
		entered: make(chan struct{}), release: make(chan struct{}),
	}
	defer blocker.releaseNow()
	e.srv = New(Options{Config: e.srv.cfg, Store: e.store, Auth: e.srv.auth, Blobs: blocker})
	compCh := make(chan *httptest.ResponseRecorder, 1)
	go func() { compCh <- e.complete(id, map[string]any{"title": "CaseVariant"}) }()
	select {
	case <-blocker.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("complete did not reach versioned-part verification")
	}
	putCh := make(chan *httptest.ResponseRecorder, 1)
	go func() { putCh <- e.putID(strings.ToUpper(id), 0, []byte("ab")) }()
	var putResp *httptest.ResponseRecorder
	select {
	case putResp = <-putCh:
		if putResp.Code == http.StatusOK {
			t.Fatalf("case-variant PUT bypassed the upload lock: status=%d body=%s", putResp.Code, putResp.Body.String())
		}
	case <-time.After(150 * time.Millisecond):
	}
	blocker.releaseNow()
	compResp := <-compCh
	if putResp == nil {
		putResp = <-putCh
	}
	if compResp.Code != http.StatusAccepted {
		t.Fatalf("complete status=%d body=%s", compResp.Code, compResp.Body.String())
	}
	if putResp.Code != http.StatusConflict {
		t.Fatalf("case-variant PUT after complete status=%d body=%s", putResp.Code, putResp.Body.String())
	}
	got, ok := e.readKey(t, storage.UploadKey(id))
	if !ok || !bytes.Equal(got, data) {
		t.Fatalf("final object=%q ok=%v want=%q", got, ok, data)
	}
}

func TestIntegrationUploadLegacyStagedRejectedWithoutDataLoss(t *testing.T) {
	e := newUploadIT(t)
	ctx := context.Background()
	id := uuid.NewString()
	key := storage.UploadKey(id)
	data := []byte("helloWORLD")
	if err := e.blobs.Put(ctx, key, bytes.NewReader(data), int64(len(data)), "application/octet-stream"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Pool().Exec(ctx, `INSERT INTO uploads(id, state, filename, size, object_key, expires_at, chunk_size, multipart_id, mode, parts)
		VALUES($1::uuid, 'open', 'legacy-staged.bin', $2, $3, now() + interval '1 hour', 1024, 'staged', 'multipart',
		'{"-1":{"etag":"staged","size":5,"offset":0},"-6":{"etag":"staged","size":5,"offset":5}}'::jsonb)`,
		id, len(data), key); err != nil {
		t.Fatal(err)
	}
	if w := e.complete(id, map[string]any{"title": "LegacyStaged"}); w.Code != http.StatusConflict {
		t.Fatalf("legacy staged complete status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(id, 0, []byte("zz")); w.Code != http.StatusConflict {
		t.Fatalf("legacy staged put status=%d body=%s", w.Code, w.Body.String())
	}
	got, ok := e.readKey(t, key)
	if !ok || !bytes.Equal(got, data) {
		t.Fatalf("legacy staged object changed: got=%q ok=%v want=%q", got, ok, data)
	}
	if e.jobCount(t) != 0 {
		t.Fatalf("job created for legacy staged upload=%d", e.jobCount(t))
	}
}

func TestIntegrationUploadConvertedBaseMissingDigestRejected(t *testing.T) {
	e := newUploadIT(t)
	ctx := context.Background()
	id := uuid.NewString()
	key := storage.UploadKey(id)
	data := []byte("abcdefghijkl")
	mp, err := e.blobs.CreateMultipartUpload(ctx, key, "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	etag, err := e.blobs.UploadPart(ctx, key, mp, 1, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.InsertUpload(ctx, model.Upload{
		ID: id, State: "open", Filename: "missing-digest.bin", Size: int64(len(data)),
		ObjectKey: key, ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(),
		ChunkSize: int64(len(data)), MultipartID: mp, Mode: "multipart",
		Parts: map[string]model.UploadPartInfo{
			"1": {ETag: etag, Size: int64(len(data)), Offset: 0},
		},
		Metadata: map[string]any{},
	}); err != nil {
		t.Fatal(err)
	}
	if w := e.putID(id, 10, []byte("ZZ")); w.Code != 200 {
		t.Fatalf("conversion put status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.complete(id, map[string]any{"title": "MissingDigest"}); w.Code != http.StatusConflict {
		t.Fatalf("complete accepted legacy base without digest: status=%d body=%s", w.Code, w.Body.String())
	}
	if e.jobCount(t) != 0 {
		t.Fatalf("job created for missing digest upload=%d", e.jobCount(t))
	}
}

type failFinalizeOnceStore struct {
	*db.Store
	fail atomic.Bool
}

func (s *failFinalizeOnceStore) FinalizeCompletedUpload(ctx context.Context, id string) (string, error) {
	if s.fail.Swap(false) {
		return "", errors.New("simulated crash after final object write")
	}
	return s.Store.FinalizeCompletedUpload(ctx, id)
}

func TestIntegrationUploadCompletingRetryAfterFinalPutCrashWithBase(t *testing.T) {
	e := newUploadIT(t)
	ctx := context.Background()
	id := uuid.NewString()
	key := storage.UploadKey(id)
	data := []byte("abcdef")
	prefix := data[:3]
	mp, err := e.blobs.CreateMultipartUpload(ctx, key, "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	etag, err := e.blobs.UploadPart(ctx, key, mp, 1, bytes.NewReader(prefix), int64(len(prefix)))
	if err != nil {
		t.Fatal(err)
	}
	prefixSum := sha256.Sum256(prefix)
	dataSum := sha256.Sum256(data)
	if err := e.store.InsertUpload(ctx, model.Upload{
		ID: id, State: "open", Filename: "crash-retry.bin", Size: int64(len(data)),
		SHA256: hex.EncodeToString(dataSum[:]), ObjectKey: key,
		ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(), ChunkSize: 3,
		MultipartID: mp, Mode: "multipart",
		Parts: map[string]model.UploadPartInfo{
			"1": {ETag: etag, Size: 3, Offset: 0, SHA256: hex.EncodeToString(prefixSum[:])},
		},
		Metadata: map[string]any{},
	}); err != nil {
		t.Fatal(err)
	}
	if w := e.putID(id, 4, []byte("ef")); w.Code != 200 {
		t.Fatalf("put offset4 status=%d body=%s", w.Code, w.Body.String())
	}
	if w := e.putID(id, 3, []byte("d")); w.Code != 200 {
		t.Fatalf("put offset3 status=%d body=%s", w.Code, w.Body.String())
	}
	failStore := &failFinalizeOnceStore{Store: e.store}
	failStore.fail.Store(true)
	e.srv = New(Options{Config: e.srv.cfg, Store: failStore, Auth: e.srv.auth, Blobs: e.blobs})
	if w := e.complete(id, map[string]any{"title": "CrashRetry"}); w.Code == http.StatusAccepted {
		t.Fatalf("first complete unexpectedly succeeded without finalize")
	}
	e.srv = New(Options{Config: e.srv.cfg, Store: e.store, Auth: e.srv.auth, Blobs: e.blobs})
	if w := e.complete(id, map[string]any{}); w.Code != http.StatusAccepted {
		t.Fatalf("retry after crash status=%d body=%s", w.Code, w.Body.String())
	}
	got, ok := e.readKey(t, key)
	if !ok || !bytes.Equal(got, data) {
		t.Fatalf("final object=%q ok=%v want=%q", got, ok, data)
	}
	if e.jobCount(t) != 1 {
		t.Fatalf("job count after retry=%d want 1", e.jobCount(t))
	}
}

type flakyAbortBlobs struct {
	storage.BlobStore
	fail      atomic.Bool
	attempts  atomic.Int32
	successes atomic.Int32
}

func (b *flakyAbortBlobs) AbortMultipartUpload(ctx context.Context, key, uploadID string) error {
	b.attempts.Add(1)
	if b.fail.Load() {
		return errors.New("injected abort failure")
	}
	err := b.BlobStore.AbortMultipartUpload(ctx, key, uploadID)
	if err == nil {
		b.successes.Add(1)
	}
	return err
}

func TestIntegrationUploadLegacyMultipartAbortRetriedAfterDelete(t *testing.T) {
	e := newUploadIT(t)
	ctx := context.Background()
	id := uuid.NewString()
	key := storage.UploadKey(id)
	mp, err := e.blobs.CreateMultipartUpload(ctx, key, "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.blobs.UploadPart(ctx, key, mp, 1, bytes.NewReader([]byte("12345")), 5); err != nil {
		t.Fatal(err)
	}
	if err := e.store.InsertUpload(ctx, model.Upload{
		ID: id, State: "open", Filename: "abort.bin", Size: 10,
		ObjectKey: key, ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(),
		ChunkSize: 5, MultipartID: mp, Mode: "multipart", Metadata: map[string]any{},
		Parts: map[string]model.UploadPartInfo{},
	}); err != nil {
		t.Fatal(err)
	}
	wrapper := &flakyAbortBlobs{BlobStore: e.blobs}
	wrapper.fail.Store(true)
	e.srv = New(Options{Config: e.srv.cfg, Store: e.store, Auth: e.srv.auth, Blobs: wrapper})
	if w := e.do("DELETE", "/api/v1/uploads/"+id, nil, ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", w.Code, w.Body.String())
	}
	if wrapper.attempts.Load() == 0 {
		t.Fatal("delete did not attempt to abort legacy multipart upload")
	}
	var queued int
	if err := e.store.Pool().QueryRow(ctx, `SELECT count(*) FROM upload_reclaim_queue WHERE upload_id=$1::uuid AND multipart_id <> ''`, id).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued == 0 {
		t.Fatal("failed abort was not recorded in the durable queue")
	}
	wrapper.fail.Store(false)
	worker := jobs.NewWorker(e.store, wrapper, t.TempDir(), nil)
	worker.CleanupOnce(ctx)
	if wrapper.successes.Load() == 0 {
		t.Fatalf("abort was not retried by worker (attempts=%d successes=%d)", wrapper.attempts.Load(), wrapper.successes.Load())
	}
}

func TestIntegrationUploadLegacyMultipartConversionAbortRetried(t *testing.T) {
	e := newUploadIT(t)
	ctx := context.Background()
	id := uuid.NewString()
	key := storage.UploadKey(id)
	mp, err := e.blobs.CreateMultipartUpload(ctx, key, "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.InsertUpload(ctx, model.Upload{
		ID: id, State: "open", Filename: "convert-abort.bin", Size: 10, ObjectKey: key,
		ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(), ChunkSize: 4,
		MultipartID: mp, Mode: "multipart", Parts: map[string]model.UploadPartInfo{},
		Metadata: map[string]any{},
	}); err != nil {
		t.Fatal(err)
	}
	wrapper := &flakyAbortBlobs{BlobStore: e.blobs}
	wrapper.fail.Store(true)
	e.srv = New(Options{Config: e.srv.cfg, Store: e.store, Auth: e.srv.auth, Blobs: wrapper})
	if w := e.putID(id, 2, []byte("xx")); w.Code != http.StatusOK {
		t.Fatalf("conversion put status=%d body=%s", w.Code, w.Body.String())
	}
	u, err := e.store.GetUpload(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if u.Mode != "chunked" || u.MultipartID != uploadStagedMode {
		t.Fatalf("upload after conversion mode=%q multipart_id=%q", u.Mode, u.MultipartID)
	}
	var queued int
	if err := e.store.Pool().QueryRow(ctx, `SELECT count(*) FROM upload_multipart_aborts WHERE upload_id=$1::uuid`, id).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued == 0 {
		t.Fatal("multipart abort was not durably queued during conversion")
	}
	wrapper.fail.Store(false)
	worker := jobs.NewWorker(e.store, wrapper, t.TempDir(), nil)
	worker.CleanupOnce(ctx)
	if wrapper.successes.Load() == 0 {
		t.Fatalf("conversion abort failure was not retried by worker (attempts=%d successes=%d)", wrapper.attempts.Load(), wrapper.successes.Load())
	}
	if err := e.store.Pool().QueryRow(ctx, `SELECT count(*) FROM upload_multipart_aborts WHERE upload_id=$1::uuid`, id).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatalf("multipart abort queue rows remained=%d", queued)
	}
	if w := e.do("DELETE", "/api/v1/uploads/"+id, nil, ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete after conversion status=%d body=%s", w.Code, w.Body.String())
	}
}
