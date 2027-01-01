package jobs_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/importer"
	"github.com/nananek/nekono-library/server/internal/jobs"
	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/search"
	"github.com/nananek/nekono-library/server/internal/storage"
)

func integrationPDF() []byte {
	var b bytes.Buffer
	var offsets []int
	b.WriteString("%PDF-1.4\n")
	add := func(s string) {
		offsets = append(offsets, b.Len())
		b.WriteString(s)
	}
	add("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	add("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	add("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 300] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>\nendobj\n")
	stream := "BT /F1 12 Tf 20 250 Td (Integration Hello) Tj ET\n"
	add(fmt.Sprintf("4 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", len(stream), stream))
	add("5 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>\nendobj\n")
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 6\n0000000000 65535 f \n")
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	return b.Bytes()
}

func TestIntegrationWorkerImportExport(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	store, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	lockConn, err := store.Pool().Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire lock conn: %v", err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock(4242424242)`); err != nil {
		t.Fatalf("advisory lock: %v", err)
	}
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)
	if _, err := store.Pool().Exec(ctx, `TRUNCATE books, folders, tags, book_tags, pages, page_text_revisions,
		ops, elements, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations, asset_reclaim_queue RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	blobs, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := t.TempDir()
	worker := jobs.NewWorker(store, blobs, cacheDir, nil)
	pdfData := integrationPDF()
	sum := sha256.Sum256(pdfData)
	sha := hex.EncodeToString(sum[:])

	enqueueUpload := func(name string, data []byte, meta map[string]any) (string, string) {
		uploadID := uuid.NewString()
		key := storage.UploadKey(uploadID)
		if err := blobs.Put(ctx, key, bytes.NewReader(data), int64(len(data)), "application/octet-stream"); err != nil {
			t.Fatal(err)
		}
		u := model.Upload{
			ID: uploadID, State: "open", Filename: name, Size: int64(len(data)), SHA256: sha,
			Received: int64(len(data)), ObjectKey: key, Metadata: meta,
			ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(), ChunkSize: 16 << 20,
		}
		if err := store.InsertUpload(ctx, u); err != nil {
			t.Fatal(err)
		}
		jobID, err := store.CreateJob(ctx, "import_upload", map[string]any{"upload_id": uploadID})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CompleteUpload(ctx, uploadID, meta, jobID); err != nil {
			t.Fatal(err)
		}
		return uploadID, jobID
	}

	uploadID, jobID := enqueueUpload("book.pdf", pdfData, map[string]any{
		"title": "取り込みテスト", "author": "著者", "folder_path": "テスト/棚", "tags": []any{"t1", "t2"},
	})
	processed, err := worker.RunOnce(ctx)
	if err != nil || !processed {
		t.Fatalf("RunOnce import: processed=%v err=%v", processed, err)
	}
	job, err := store.GetJob(ctx, jobID)
	if err != nil || job.State != "done" {
		t.Fatalf("import job=%+v err=%v", job, err)
	}
	res := job.Result.(map[string]any)
	bookID := res["book_id"].(string)
	if bookID == "" || res["duplicate"] == true {
		t.Fatalf("import result=%v", res)
	}
	// Upload row and staged object removed; the source PDF is not stored.
	if _, err := store.GetUpload(ctx, uploadID); err == nil {
		t.Fatal("upload row should be deleted after import")
	}
	if _, err := blobs.Stat(ctx, storage.UploadKey(uploadID)); err == nil {
		t.Fatal("upload object should be deleted after import")
	}
	if info, err := blobs.Stat(ctx, storage.AssetKey(sha)); err == nil {
		t.Fatalf("source PDF asset must not be stored: %+v", info)
	}
	book, err := store.GetBook(ctx, bookID)
	if err != nil || book.Title != "取り込みテスト" || book.Author != "著者" || book.SourceKind != "pdf" || book.PageCount != 1 {
		t.Fatalf("book=%+v err=%v", book, err)
	}
	if len(book.Tags) != 2 {
		t.Fatalf("tags=%v", book.Tags)
	}
	page, err := store.GetPage(ctx, bookID, 0)
	if err != nil || page.Text == "" || !bytes.Contains([]byte(page.Text), []byte("Integration Hello")) {
		t.Fatalf("page text=%q err=%v", page.Text, err)
	}
	var bg map[string]any
	if err := json.Unmarshal(page.BgRef, &bg); err != nil {
		t.Fatalf("page bg_ref=%s: %v", page.BgRef, err)
	}
	if bg["kind"] != "image" {
		t.Fatalf("page bg_ref kind=%v want image: %s", bg["kind"], page.BgRef)
	}
	pageKey, _ := bg["object_key"].(string)
	if pageKey == "" || pageKey == storage.AssetKey(sha) {
		t.Fatalf("page image key=%q", pageKey)
	}
	if info, err := blobs.Stat(ctx, pageKey); err != nil || info.Size == 0 {
		t.Fatalf("page image asset missing: %+v err=%v", info, err)
	}
	if book.CoverPath != pageKey {
		t.Fatalf("cover=%q want page image %q", book.CoverPath, pageKey)
	}
	// A normal import creates only its own job and no extra background jobs.
	var extraJobs int
	if err := store.Pool().QueryRow(ctx, `SELECT count(*) FROM jobs WHERE id <> $1::uuid`, jobID).Scan(&extraJobs); err != nil {
		t.Fatal(err)
	}
	if extraJobs != 0 {
		t.Fatalf("unexpected extra jobs after import=%d", extraJobs)
	}
	hits, err := search.NewPG(store.Pool()).Search(ctx, search.Query{Query: "Integration Hello", Limit: 10})
	if err != nil || len(hits) != 1 || hits[0].BookID != bookID {
		t.Fatalf("search hits=%+v err=%v", hits, err)
	}

	// Duplicate import returns existing book and cleans up.
	dupUpload, dupJob := enqueueUpload("copy.pdf", pdfData, map[string]any{"title": "別名"})
	if ok, err := worker.RunOnce(ctx); err != nil || !ok {
		t.Fatalf("RunOnce duplicate: %v %v", ok, err)
	}
	dj, err := store.GetJob(ctx, dupJob)
	if err != nil || dj.State != "done" {
		t.Fatalf("dup job=%+v err=%v", dj, err)
	}
	dres := dj.Result.(map[string]any)
	if dres["duplicate"] != true || dres["book_id"] != bookID {
		t.Fatalf("dup result=%v", dres)
	}
	if _, err := store.GetUpload(ctx, dupUpload); err == nil {
		t.Fatal("duplicate upload row should be deleted")
	}

	// Export PDF without annotations.
	exportJob, err := store.CreateJob(ctx, "export_pdf", map[string]any{"book_id": bookID, "annotations": false})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := worker.RunOnce(ctx); err != nil || !ok {
		t.Fatalf("RunOnce export: %v %v", ok, err)
	}
	ej, err := store.GetJob(ctx, exportJob)
	if err != nil || ej.State != "done" {
		t.Fatalf("export job=%+v err=%v", ej, err)
	}
	rc, err := blobs.Get(ctx, storage.ExportKey(exportJob))
	if err != nil {
		t.Fatalf("export object missing: %v", err)
	}
	var out bytes.Buffer
	_, _ = out.ReadFrom(rc)
	rc.Close()
	if !bytes.HasPrefix(out.Bytes(), []byte("%PDF-")) {
		t.Fatalf("export is not PDF: %q", out.Bytes()[:min(10, out.Len())])
	}

	// Annotated export: the worker loads live elements from the DB and embeds
	// them before writing the PDF.
	if _, _, err := store.RegisterDevice(ctx, "it-export-device", "IT"); err != nil {
		t.Fatalf("register device: %v", err)
	}
	elemID := uuid.NewString()
	elemJSON, _ := json.Marshal(map[string]any{
		"id": elemID, "type": "stroke", "tool": "pen",
		"color": []float64{0.1, 0.2, 0.8, 1}, "width": 2.0,
		"points": [][]float64{{20, 20, 1}, {80, 40, 1}},
	})
	if _, err := store.AppendOps(ctx, bookID, []model.OpInput{{
		OpID: uuid.NewString(), PageIdx: 0, ElemID: elemID, Kind: "upsert",
		Element: elemJSON, ElementKind: "stroke",
		LWW: model.LWW{Counter: 1, Hash: "it-export-1"}, DeviceID: "it-export-device",
	}}); err != nil {
		t.Fatalf("append annotation op: %v", err)
	}
	annotatedJob, err := store.CreateJob(ctx, "export_pdf", map[string]any{"book_id": bookID, "annotations": true})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := worker.RunOnce(ctx); err != nil || !ok {
		t.Fatalf("RunOnce annotated export: %v %v", ok, err)
	}
	aj, err := store.GetJob(ctx, annotatedJob)
	if err != nil || aj.State != "done" {
		t.Fatalf("annotated export job=%+v err=%v", aj, err)
	}
	arc, err := blobs.Get(ctx, storage.ExportKey(annotatedJob))
	if err != nil {
		t.Fatalf("annotated export object missing: %v", err)
	}
	var aout bytes.Buffer
	_, _ = aout.ReadFrom(arc)
	arc.Close()
	if !bytes.HasPrefix(aout.Bytes(), []byte("%PDF-")) {
		t.Fatalf("annotated export is not PDF: %q", aout.Bytes()[:min(10, aout.Len())])
	}

	// Scan book ZIP import and image-based PDF export.
	var imgBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 40, 60))
	for y := 0; y < 60; y++ {
		for x := 0; x < 40; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 3), uint8(y * 2), 180, 255})
		}
	}
	if err := png.Encode(&imgBuf, img); err != nil {
		t.Fatal(err)
	}
	metaBytes, _ := json.Marshal(map[string]any{
		"format": "nekono-library-scan/1", "title": "スキャン本", "author": "スキャナ",
		"pages":   []any{map[string]any{"file": "pages/0001.png", "text": "Scan OCR Text"}},
		"outline": []any{map[string]any{"title": "第1ページ", "page": 1}},
	})
	zipPath := filepath.Join(t.TempDir(), "scan.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	for name, data := range map[string][]byte{
		"meta.json": metaBytes, "pages/0001.png": imgBuf.Bytes(),
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zf.Close()
	zipData, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	scanUpload, scanJob := enqueueUpload("scan.zip", zipData, map[string]any{"tags": []any{"scan"}})
	// Clear SHA check from helper so the ZIP is hashed by the worker itself.
	scanU, err := store.GetUpload(ctx, scanUpload)
	if err != nil {
		t.Fatal(err)
	}
	scanU.SHA256 = ""
	_, _ = store.Pool().Exec(ctx, `UPDATE uploads SET sha256='' WHERE id=$1::uuid`, scanUpload)
	if ok, err := worker.RunOnce(ctx); err != nil || !ok {
		t.Fatalf("RunOnce scan: %v %v", ok, err)
	}
	sj, err := store.GetJob(ctx, scanJob)
	if err != nil || sj.State != "done" {
		t.Fatalf("scan job=%+v err=%v", sj, err)
	}
	scanBookID := sj.Result.(map[string]any)["book_id"].(string)
	scanBook, err := store.GetBook(ctx, scanBookID)
	if err != nil || scanBook.SourceKind != "images" || scanBook.Title != "スキャン本" || scanBook.PageCount != 1 {
		t.Fatalf("scan book=%+v err=%v", scanBook, err)
	}
	scanPage, err := store.GetPage(ctx, scanBookID, 0)
	if err != nil || !bytes.Contains(scanPage.BgRef, []byte(`"kind"`)) || !bytes.Contains(scanPage.BgRef, []byte(`"image"`)) {
		t.Fatalf("scan page bg=%s err=%v", scanPage.BgRef, err)
	}
	hits, err = search.NewPG(store.Pool()).Search(ctx, search.Query{Query: "scanocrtext", Limit: 10})
	if err != nil || len(hits) != 1 || hits[0].BookID != scanBookID {
		t.Fatalf("scan search hits=%+v err=%v", hits, err)
	}
	scanExport, err := store.CreateJob(ctx, "export_pdf", map[string]any{"book_id": scanBookID, "annotations": false})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := worker.RunOnce(ctx); err != nil || !ok {
		t.Fatalf("RunOnce scan export: %v %v", ok, err)
	}
	sej, err := store.GetJob(ctx, scanExport)
	if err != nil || sej.State != "done" {
		t.Fatalf("scan export job=%+v err=%v", sej, err)
	}
	rc2, err := blobs.Get(ctx, storage.ExportKey(scanExport))
	if err != nil {
		t.Fatalf("scan export missing: %v", err)
	}
	out2 := make([]byte, 5)
	_, _ = rc2.Read(out2)
	rc2.Close()
	if string(out2) != "%PDF-" {
		t.Fatalf("scan export not PDF: %q", out2)
	}
	_ = scanU

	// Expired upload cleanup.
	expID := uuid.NewString()
	expKey := storage.UploadKey(expID)
	_ = blobs.Put(ctx, expKey, bytes.NewReader([]byte("x")), 1, "")
	if err := store.InsertUpload(ctx, model.Upload{
		ID: expID, State: "open", Filename: "old", Size: 1, ObjectKey: expKey,
		ExpiresAt: time.Now().Add(-time.Hour), CreatedAt: time.Now().Add(-2 * time.Hour), ChunkSize: 16 << 20,
	}); err != nil {
		t.Fatal(err)
	}
	worker.CleanupOnce(ctx)
	if _, err := store.GetUpload(ctx, expID); err == nil {
		t.Fatal("expired upload row should be removed")
	}
	if _, err := blobs.Stat(ctx, expKey); err == nil {
		t.Fatal("expired upload object should be removed")
	}
}

func TestIntegrationFailedImportCleansUpNewAssetsOnly(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	store, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	lockConn, err := store.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock(4242424242)`); err != nil {
		t.Fatal(err)
	}
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)
	if _, err := store.Pool().Exec(ctx, `TRUNCATE books, folders, tags, book_tags, pages, page_text_revisions,
		elements, ops, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations, asset_reclaim_queue RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	blobs, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worker := jobs.NewWorker(store, blobs, t.TempDir(), nil)

	scanPNG := func(w, h int) []byte {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				img.Set(x, y, color.RGBA{uint8(x * 13), uint8(y * 17), uint8(w + h), 255})
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	scanZip := func(title string, img []byte) []byte {
		meta, _ := json.Marshal(map[string]any{
			"format": "nekono-library-scan/1",
			"title":  title,
			"pages":  []any{map[string]any{"file": "p.png", "text": "scan"}},
			"outline": []any{
				map[string]any{"title": "bad", "page": 99, "children": []any{}},
			},
		})
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for name, data := range map[string][]byte{"meta.json": meta, "p.png": img} {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(data); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	enqueue := func(name string, data []byte) (string, string) {
		sum := sha256.Sum256(data)
		uploadID := uuid.NewString()
		key := storage.UploadKey(uploadID)
		if err := blobs.Put(ctx, key, bytes.NewReader(data), int64(len(data)), "application/octet-stream"); err != nil {
			t.Fatal(err)
		}
		if err := store.InsertUpload(ctx, model.Upload{
			ID: uploadID, State: "open", Filename: name, Size: int64(len(data)),
			SHA256: hex.EncodeToString(sum[:]), Received: int64(len(data)), ObjectKey: key,
			ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(), ChunkSize: 16 << 20,
		}); err != nil {
			t.Fatal(err)
		}
		jobID, err := store.CreateJob(ctx, "import_upload", map[string]any{"upload_id": uploadID})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CompleteUpload(ctx, uploadID, map[string]any{"title": name}, jobID); err != nil {
			t.Fatal(err)
		}
		return uploadID, jobID
	}

	existingImage := scanPNG(20, 20)
	existingSum := sha256.Sum256(existingImage)
	existingKey := storage.AssetKey(hex.EncodeToString(existingSum[:]))
	if err := blobs.Put(ctx, existingKey, bytes.NewReader(existingImage), int64(len(existingImage)), "image/png"); err != nil {
		t.Fatal(err)
	}
	anchorID, _, err := store.PersistImportedBook(ctx, db.ImportBookInput{Filename: "anchor.zip"}, &importer.ParsedBook{
		Title: "Anchor", SourceKind: "images",
		Pages: []importer.ParsedPage{{
			Idx: 0, WidthPt: 10, HeightPt: 10,
			BgRef: map[string]any{"kind": "image", "object_key": existingKey},
		}},
	}, "failed-import-anchor")
	if err != nil {
		t.Fatal(err)
	}

	// Reusing an existing asset in a failed import must keep that asset.
	existingUpload, existingJob := enqueue("reuse.zip", scanZip("ReuseExisting", existingImage))
	if ok, err := worker.RunOnce(ctx); err != nil || !ok {
		t.Fatalf("RunOnce existing reuse: %v %v", ok, err)
	}
	ej, err := store.GetJob(ctx, existingJob)
	if err != nil || ej.State != "failed" {
		t.Fatalf("reuse job=%+v err=%v", ej, err)
	}
	if info, err := blobs.Stat(ctx, existingKey); err != nil || info.Size == 0 {
		t.Fatalf("existing asset was deleted by failed import: %+v err=%v", info, err)
	}
	if _, err := blobs.Stat(ctx, storage.UploadKey(existingUpload)); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("failed import upload object still exists: err=%v", err)
	}
	if _, err := store.GetBook(ctx, anchorID); err != nil {
		t.Fatalf("anchor book: %v", err)
	}

	// A newly created asset from a failed import must be removed.
	newImage := scanPNG(31, 29)
	newSum := sha256.Sum256(newImage)
	newKey := storage.AssetKey(hex.EncodeToString(newSum[:]))
	newUpload, newJob := enqueue("leak.zip", scanZip("LeakNew", newImage))
	if ok, err := worker.RunOnce(ctx); err != nil || !ok {
		t.Fatalf("RunOnce new asset leak: %v %v", ok, err)
	}
	nj, err := store.GetJob(ctx, newJob)
	if err != nil || nj.State != "failed" {
		t.Fatalf("leak job=%+v err=%v", nj, err)
	}
	if _, err := blobs.Stat(ctx, newKey); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("failed import leaked asset %s: err=%v", newKey, err)
	}
	if _, err := blobs.Stat(ctx, storage.UploadKey(newUpload)); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("failed import upload object still exists: err=%v", err)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestIntegrationCleanupPurgesExpiredAuthRows(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	store, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	lockConn, err := store.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock(4242424242)`); err != nil {
		t.Fatal(err)
	}
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)
	if _, err := store.Pool().Exec(ctx, `TRUNCATE books, folders, tags, book_tags, pages, page_text_revisions,
		ops, elements, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations, asset_reclaim_queue RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	ownerID := uuid.NewString()
	otherID := uuid.NewString()
	if err := store.EnsureOwner(ctx, ownerID, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureOwner(ctx, otherID, "other"); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(time.Microsecond)
	mkChallenge := func(tag string, exp time.Time, userID string) string {
		id, err := store.CreateChallenge(ctx, "login", []byte(tag), userID, exp)
		if err != nil {
			t.Fatalf("CreateChallenge %s: %v", tag, err)
		}
		return id
	}
	mkSession := func(tag string, exp time.Time, userID string) string {
		id := uuid.NewString()
		sess := model.Session{
			ID: id, UserID: userID, CreatedAt: exp.Add(-48 * time.Hour),
			ExpiresAt: exp, LastSeen: exp.Add(-time.Hour), UserAgent: tag,
		}
		if err := store.InsertSession(ctx, sess, []byte(uuid.NewString())); err != nil {
			t.Fatalf("InsertSession %s: %v", tag, err)
		}
		return id
	}
	expiredCh := mkChallenge("expired", base.Add(-time.Hour), ownerID)
	boundaryCh := mkChallenge("boundary", base, ownerID)
	activeCh := mkChallenge("active", base.Add(time.Hour), ownerID)
	expiredSe := mkSession("expired", base.Add(-time.Hour), ownerID)
	boundarySe := mkSession("boundary", base, otherID)
	activeOwnerSe := mkSession("active-owner", base.Add(time.Hour), ownerID)
	activeOtherSe := mkSession("active-other", base.Add(time.Hour), otherID)

	if err := store.PurgeExpiredAuth(ctx, base); err != nil {
		t.Fatalf("PurgeExpiredAuth: %v", err)
	}
	countPresent := func(table, id string) int {
		t.Helper()
		var n int
		if err := store.Pool().QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE id=$1::uuid`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, tc := range []struct {
		table, id string
		want      int
	}{
		{"auth_challenges", expiredCh, 0},
		{"auth_challenges", boundaryCh, 0},
		{"auth_challenges", activeCh, 1},
		{"sessions", expiredSe, 0},
		{"sessions", boundarySe, 0},
		{"sessions", activeOwnerSe, 1},
		{"sessions", activeOtherSe, 1},
	} {
		if got := countPresent(tc.table, tc.id); got != tc.want {
			t.Fatalf("after purge %s %s count=%d want=%d", tc.table, tc.id, got, tc.want)
		}
	}

	// Run multiple workers concurrently through the periodic cleanup path.
	workerExpiredCh := mkChallenge("worker-expired", time.Now().Add(-time.Minute), ownerID)
	workerExpiredSe := mkSession("worker-expired", time.Now().Add(-time.Minute), ownerID)
	blobs, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w1 := jobs.NewWorker(store, blobs, t.TempDir(), nil)
	w2 := jobs.NewWorker(store, blobs, t.TempDir(), nil)
	var wg sync.WaitGroup
	for _, w := range []*jobs.Worker{w1, w2} {
		wg.Add(1)
		go func(w *jobs.Worker) {
			defer wg.Done()
			w.CleanupOnce(ctx)
		}(w)
	}
	wg.Wait()
	for _, tc := range []struct {
		table, id string
		want      int
	}{
		{"auth_challenges", workerExpiredCh, 0},
		{"auth_challenges", activeCh, 1},
		{"sessions", workerExpiredSe, 0},
		{"sessions", activeOwnerSe, 1},
		{"sessions", activeOtherSe, 1},
	} {
		if got := countPresent(tc.table, tc.id); got != tc.want {
			t.Fatalf("after concurrent cleanup %s %s count=%d want=%d", tc.table, tc.id, got, tc.want)
		}
	}
}

type itPB struct{}

func (itPB) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func itPBVarint(v uint64) []byte {
	var out []byte
	for v >= 0x80 {
		out = append(out, byte(v)|0x80)
		v >>= 7
	}
	return append(out, byte(v))
}

func itPBFieldBytes(num int, b []byte) []byte {
	out := append(itPBVarint(uint64(num<<3|2)), itPBVarint(uint64(len(b)))...)
	return append(out, b...)
}

func itPBFieldVarint(num int, v uint64) []byte {
	out := itPBVarint(uint64(num << 3))
	return append(out, itPBVarint(v)...)
}

func itPBFieldFixed32(num int, v float32) []byte {
	out := itPBVarint(uint64(num<<3 | 5))
	bits := math.Float32bits(v)
	return append(out, byte(bits), byte(bits>>8), byte(bits>>16), byte(bits>>24))
}

func itPBDelimited(records ...[]byte) []byte {
	var out []byte
	for _, r := range records {
		out = append(out, itPBVarint(uint64(len(r)))...)
		out = append(out, r...)
	}
	return out
}

func itLWWString(s string, counter uint64) []byte {
	ver := append(itPBFieldVarint(1, counter), itPBFieldVarint(2, 12345)...)
	return append(itPBFieldBytes(1, []byte(s)), itPBFieldBytes(2, ver)...)
}

func itGNEvent(evType int, objUUID string, payload []byte) []byte {
	b := itPBFieldBytes(1, []byte(objUUID))
	return append(b, itPBFieldBytes(evType, payload)...)
}

func itTinyJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, img, nil); err != nil {
		t.Fatal(err)
	}
	return jpg.Bytes()
}

func itGoodNotesEntries(t *testing.T) map[string][]byte {
	t.Helper()
	jpg := itTinyJPEG(t)
	doc := "IT-DOC-0001"
	page := "IT-PAGE-0001"
	entry := "IT-ENTRY-0001"
	attObj := "IT-ATT-OBJ-1"
	fileUUID := "it-file-bg-1"
	var events [][]byte
	att := itPBFieldBytes(1, []byte(attObj))
	att = append(att, itPBFieldBytes(2, []byte(fileUUID))...)
	att = append(att, itPBFieldVarint(5, uint64(len(jpg)))...)
	att = append(att, itPBFieldBytes(6, []byte(doc))...)
	attSub := append(itPBFieldVarint(1, 1), itPBFieldVarint(2, 1)...)
	att = append(att, itPBFieldBytes(12, attSub)...)
	events = append(events, itGNEvent(6, attObj, att))
	pageObj := itPBFieldBytes(1, []byte(doc))
	pageObj = append(pageObj, itPBFieldBytes(2, []byte(page))...)
	pageObj = append(pageObj, itPBFieldBytes(4, []byte(attObj))...)
	pageObj = append(pageObj, itPBFieldVarint(5, 1)...)
	dim := append(itPBFieldFixed32(1, float32(16*11.0/6.0)), itPBFieldFixed32(2, float32(16*11.0/6.0))...)
	pageObj = append(pageObj, itPBFieldBytes(8, dim)...)
	events = append(events, itGNEvent(2, page, pageObj))
	ent := itPBFieldBytes(1, []byte(doc))
	ent = append(ent, itPBFieldBytes(2, []byte(entry))...)
	ent = append(ent, itPBFieldBytes(3, itLWWString(page, 1))...)
	ent = append(ent, itPBFieldBytes(4, itLWWString("4uZpq001", 1))...)
	events = append(events, itGNEvent(54, entry, ent))
	return map[string][]byte{
		"index.events.pb":         itPBDelimited(events...),
		"attachments/" + fileUUID: jpg,
	}
}

func itWritePaddedZip(t *testing.T, path string, entries map[string][]byte, padding int64) {
	t.Helper()
	zf, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	for name, data := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	pw, err := zw.CreateHeader(&zip.FileHeader{Name: "padding.bin", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(pw, itPB{}, padding); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationImportNonPDFDoesNotLoadWholeUpload(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	store, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	lockConn, err := store.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock(4242424242)`); err != nil {
		t.Fatal(err)
	}
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)
	if _, err := store.Pool().Exec(ctx, `TRUNCATE books, folders, tags, book_tags, pages, page_text_revisions,
		ops, elements, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations,
		asset_reclaim_queue, upload_reclaim_queue, upload_multipart_aborts RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	blobs, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worker := jobs.NewWorker(store, blobs, t.TempDir(), nil)
	dir := t.TempDir()
	const paddingSize = 48 << 20
	cases := []struct {
		name    string
		fname   string
		entries map[string][]byte
	}{
		{"goodnotes", "large.goodnotes", itGoodNotesEntries(t)},
		{"scan", "large-scan.zip", map[string][]byte{
			"meta.json":   []byte(`{"format":"nekono-library-scan/1","title":"PaddedScan","dpi":72,"pages":[{"file":"pages/1.jpg"}]}`),
			"pages/1.jpg": itTinyJPEG(t),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			zipPath := filepath.Join(dir, tc.fname)
			itWritePaddedZip(t, zipPath, tc.entries, paddingSize)
			info, err := os.Stat(zipPath)
			if err != nil {
				t.Fatal(err)
			}
			uploadID := uuid.NewString()
			key := storage.UploadKey(uploadID)
			rf, err := os.Open(zipPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := blobs.Put(ctx, key, rf, info.Size(), "application/octet-stream"); err != nil {
				rf.Close()
				t.Fatal(err)
			}
			rf.Close()
			if err := store.InsertUpload(ctx, model.Upload{
				ID: uploadID, State: "open", Filename: tc.fname, Size: info.Size(),
				ObjectKey: key, ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(), ChunkSize: 16 << 20,
			}); err != nil {
				t.Fatal(err)
			}
			jobID, err := store.CreateJob(ctx, "import_upload", map[string]any{"upload_id": uploadID})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.CompleteUpload(ctx, uploadID, map[string]any{"title": "Padded-" + tc.name}, jobID); err != nil {
				t.Fatal(err)
			}
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			processed, runErr := worker.RunOnce(ctx)
			runtime.ReadMemStats(&after)
			if runErr != nil || !processed {
				t.Fatalf("RunOnce: processed=%v err=%v", processed, runErr)
			}
			job, err := store.GetJob(ctx, jobID)
			if err != nil {
				t.Fatal(err)
			}
			if job.State != "done" {
				t.Fatalf("import job state=%q error=%q want done", job.State, job.Error)
			}
			res, _ := job.Result.(map[string]any)
			bookID, _ := res["book_id"].(string)
			if bookID == "" {
				t.Fatalf("import result=%v want book_id", job.Result)
			}
			book, err := store.GetBook(ctx, bookID)
			if err != nil || book.PageCount < 1 {
				t.Fatalf("imported book=%+v err=%v", book, err)
			}
			if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 16<<20 {
				t.Fatalf("import of non-PDF allocated %d bytes (>=16MiB) for a 48MiB padded archive", allocated)
			}
			if _, err := store.GetUpload(ctx, uploadID); err == nil {
				t.Fatal("upload row should be removed after successful import")
			}
			if _, err := blobs.Stat(ctx, key); err == nil {
				t.Fatal("upload object should be removed after successful import")
			}
			if err := os.Remove(zipPath); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestIntegrationWorkerStartDoesNotRecoverRunningJob(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	store, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	lockConn, err := store.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock(4242424242)`); err != nil {
		t.Fatal(err)
	}
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)
	if _, err := store.Pool().Exec(ctx, `TRUNCATE books, folders, tags, book_tags, pages, page_text_revisions,
		ops, elements, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations,
		asset_reclaim_queue, upload_reclaim_queue, upload_multipart_aborts RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	blobs, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	jobID, err := store.CreateJob(ctx, "export_pdf", map[string]any{"book_id": uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimJob(ctx)
	if err != nil || claimed == nil || claimed.ID != jobID || claimed.State != "running" {
		t.Fatalf("claim running job: claimed=%+v err=%v", claimed, err)
	}
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		w := jobs.NewWorker(store, blobs, t.TempDir(), nil)
		w.Poll = 10 * time.Millisecond
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.Start(runCtx)
		}()
	}
	// Give workers time to poll and (on the buggy implementation) reprocess
	// the job that was already claimed by another worker.
	time.Sleep(300 * time.Millisecond)
	stop()
	wg.Wait()
	job, err := store.GetJob(ctx, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.State != "running" {
		t.Fatalf("worker Start requeued a claimed running job: state=%q want running", job.State)
	}
}

func TestIntegrationCleanupStaleCompletedUploads(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	store, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	lockConn, err := store.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock(4242424242)`); err != nil {
		t.Fatal(err)
	}
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)
	if _, err := store.Pool().Exec(ctx, `TRUNCATE books, folders, tags, book_tags, pages, page_text_revisions,
		ops, elements, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations,
		asset_reclaim_queue, upload_reclaim_queue, upload_multipart_aborts RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	blobs, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	insert := func(state string, completedAt, importingAt *time.Time) (string, string) {
		id := uuid.NewString()
		key := storage.UploadKey(id)
		if err := blobs.Put(ctx, key, bytes.NewReader([]byte("x")), 1, "application/octet-stream"); err != nil {
			t.Fatal(err)
		}
		if err := store.InsertUpload(ctx, model.Upload{
			ID: id, State: state, Filename: state + ".bin", Size: 1, ObjectKey: key,
			ExpiresAt: now.Add(time.Hour), CreatedAt: old, ChunkSize: 16 << 20,
			CompletedAt: completedAt, ImportingAt: importingAt,
		}); err != nil {
			t.Fatal(err)
		}
		return id, key
	}
	staleCompleted, staleCompletedKey := insert("completed", &old, nil)
	staleImporting, staleImportingKey := insert("importing", &old, &old)
	freshCompleted, freshCompletedKey := insert("completed", &now, nil)
	activeImporting, activeImportingKey := insert("completed", &old, nil)
	latest, err := store.BeginUploadImporting(ctx, activeImporting)
	if err != nil {
		t.Fatal(err)
	}
	if latest.State != "importing" || latest.ImportingAt == nil {
		t.Fatalf("active upload after BeginUploadImporting=%+v", latest)
	}

	worker := jobs.NewWorker(store, blobs, t.TempDir(), nil)
	worker.CleanupOnce(ctx)

	for _, tc := range []struct {
		name  string
		id    string
		key   string
		alive bool
	}{
		{"stale completed", staleCompleted, staleCompletedKey, false},
		{"stale importing", staleImporting, staleImportingKey, false},
		{"fresh completed", freshCompleted, freshCompletedKey, true},
		{"active importing", activeImporting, activeImportingKey, true},
	} {
		_, getErr := store.GetUpload(ctx, tc.id)
		if tc.alive && getErr != nil {
			t.Fatalf("%s row was removed: %v", tc.name, getErr)
		}
		if !tc.alive && getErr == nil {
			t.Fatalf("%s row was not removed", tc.name)
		}
		_, statErr := blobs.Stat(ctx, tc.key)
		if tc.alive && statErr != nil {
			t.Fatalf("%s object was removed: %v", tc.name, statErr)
		}
		if !tc.alive && statErr == nil {
			t.Fatalf("%s object was not removed", tc.name)
		}
	}
	for _, id := range []string{staleCompleted, staleImporting} {
		var queued int
		if err := store.Pool().QueryRow(ctx, `SELECT count(*) FROM upload_reclaim_queue WHERE upload_id=$1::uuid`, id).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if queued != 0 {
			t.Fatalf("stale upload %s left %d reclaim rows", id, queued)
		}
	}
}

func TestIntegrationExpiredCleanupPreservesImportingUpload(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	store, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	lockConn, err := store.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock(4242424242)`); err != nil {
		t.Fatal(err)
	}
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)
	if _, err := store.Pool().Exec(ctx, `TRUNCATE books, folders, tags, book_tags, pages, page_text_revisions,
		ops, elements, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations,
		asset_reclaim_queue, upload_reclaim_queue, upload_multipart_aborts RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	blobs, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	key := storage.UploadKey(id)
	if err := blobs.Put(ctx, key, bytes.NewReader([]byte("x")), 1, "application/octet-stream"); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := store.InsertUpload(ctx, model.Upload{
		ID: id, State: "completing", Filename: "expired.bin", Size: 1, ObjectKey: key,
		ExpiresAt: old, CreatedAt: old, ChunkSize: 16 << 20,
		Metadata: map[string]any{}, Parts: map[string]model.UploadPartInfo{},
	}); err != nil {
		t.Fatal(err)
	}
	// Hold the upload lock so cleanup blocks after its expired-list snapshot.
	unlock, err := store.LockUpload(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	worker := jobs.NewWorker(store, blobs, t.TempDir(), nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.CleanupOnce(ctx)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := store.Pool().QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND NOT granted`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cleanup did not wait on the upload advisory lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := store.FinalizeCompletedUpload(ctx, id); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	up, err := store.BeginUploadImporting(ctx, id)
	if err != nil {
		t.Fatalf("begin importing: %v", err)
	}
	if up.State != "importing" || up.ImportingAt == nil {
		t.Fatalf("upload after BeginUploadImporting=%+v", up)
	}
	unlock()
	<-done
	got, err := store.GetUpload(ctx, id)
	if err != nil {
		t.Fatalf("active importing upload row was deleted by expired cleanup: %v", err)
	}
	if got.State != "importing" {
		t.Fatalf("active importing upload state=%q want importing", got.State)
	}
	if _, err := blobs.Stat(ctx, key); err != nil {
		t.Fatalf("active importing upload object was deleted: %v", err)
	}
}
