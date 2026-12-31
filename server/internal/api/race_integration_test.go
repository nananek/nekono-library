package api

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/auth"
	"github.com/nananek/nekono-library/server/internal/config"
	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/importer"
	"github.com/nananek/nekono-library/server/internal/jobs"
	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/storage"
)

type raceEnv struct {
	store     *db.Store
	lockStore *db.Store
	blobs     *storage.Local
	srv       *Server
	cookie    string
}

func newRaceEnv(t *testing.T) *raceEnv {
	t.Helper()
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx := context.Background()
	store, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	lockStore, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lockStore.Close)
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
		elements, ops, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, book_assets, assets RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	blobs, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("secret")
	if err != nil {
		t.Fatal(err)
	}
	username := "race-it-owner"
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
	return &raceEnv{store: store, lockStore: lockStore, blobs: blobs, srv: srv, cookie: sessionCookieName + "=" + tok}
}

func (e *raceEnv) do(method, path string, body []byte, contentType string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set("Cookie", e.cookie)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	e.srv.ServeHTTP(w, r)
	return w
}

func (e *raceEnv) seedBook(t *testing.T, title, assetKey string) string {
	t.Helper()
	id, _, err := e.store.PersistImportedBook(context.Background(), db.ImportBookInput{Filename: title + ".zip"}, &importer.ParsedBook{
		Title: title, SourceKind: "images",
		Pages: []importer.ParsedPage{{
			Idx: 0, WidthPt: 10, HeightPt: 10,
			BgRef: map[string]any{"kind": "image", "object_key": assetKey},
		}},
	}, "race-"+uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *raceEnv) waitForLockedQuery(querySubstr string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var n int
		err := e.store.Pool().QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type='Lock' AND query ILIKE $1`, "%"+querySubstr+"%").Scan(&n)
		if err == nil && n > 0 {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func TestIntegrationDeleteUploadRaceRejectsUpload(t *testing.T) {
	e := newRaceEnv(t)
	ctx := context.Background()
	bookA := e.seedBook(t, "RaceDeleteA", "assets/"+strings.Repeat("1", 64))
	bookB := e.seedBook(t, "RaceDeleteB", "assets/"+strings.Repeat("2", 64))
	lockTx, err := e.lockStore.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockTx.Exec(ctx, `SELECT id FROM books WHERE id=$1::uuid FOR NO KEY UPDATE`, bookA); err != nil {
		lockTx.Rollback(ctx)
		t.Fatal(err)
	}
	delCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		delCh <- e.do("DELETE", "/api/v1/books/"+bookA, nil, "")
	}()
	if !e.waitForLockedQuery("UPDATE books SET deleted_at=now()", 5*time.Second) {
		lockTx.Rollback(ctx)
		t.Fatal("DELETE did not wait on the locked book row")
	}
	upCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		upCh <- e.do("POST", "/api/v1/books/"+bookA+"/assets", testPNGAsset, "image/png")
	}()
	_ = e.waitForLockedQuery("FOR SHARE", 2*time.Second)
	if err := lockTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var del, up *httptest.ResponseRecorder
	select {
	case del = <-delCh:
	case <-time.After(10 * time.Second):
		t.Fatal("DELETE did not finish")
	}
	select {
	case up = <-upCh:
	case <-time.After(10 * time.Second):
		t.Fatal("upload did not finish")
	}
	if del.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", del.Code, del.Body.String())
	}
	if up.Code == http.StatusCreated || (up.Code != http.StatusNotFound && up.Code != http.StatusConflict) {
		t.Fatalf("upload racing with delete status=%d body=%s", up.Code, up.Body.String())
	}
	sum := sha256.Sum256(testPNGAsset)
	sha := hex.EncodeToString(sum[:])
	if w := e.do("GET", "/api/v1/books/"+bookB+"/assets/"+sha, nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("orphan asset visible through another book: status=%d", w.Code)
	}
	if w := e.do("GET", "/api/v1/books/"+bookA+"/assets/"+sha, nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("deleted book asset status=%d", w.Code)
	}
}

func TestIntegrationUpdateBookRaceWithDelete(t *testing.T) {
	e := newRaceEnv(t)
	ctx := context.Background()
	book := e.seedBook(t, "RaceUpdate", "assets/"+strings.Repeat("3", 64))
	lockTx, err := e.lockStore.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockTx.Exec(ctx, `SELECT id FROM books WHERE id=$1::uuid FOR NO KEY UPDATE`, book); err != nil {
		lockTx.Rollback(ctx)
		t.Fatal(err)
	}
	delCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		delCh <- e.do("DELETE", "/api/v1/books/"+book, nil, "")
	}()
	if !e.waitForLockedQuery("UPDATE books SET deleted_at=now()", 5*time.Second) {
		lockTx.Rollback(ctx)
		t.Fatal("DELETE did not wait on the locked book row")
	}
	patchCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		patchCh <- e.do("PATCH", "/api/v1/books/"+book, []byte(`{"title":"RACE_TITLE","tags":["race"]}`), "application/json")
	}()
	_ = e.waitForLockedQuery("FOR UPDATE", 2*time.Second)
	if err := lockTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var del, patch *httptest.ResponseRecorder
	select {
	case del = <-delCh:
	case <-time.After(10 * time.Second):
		t.Fatal("DELETE did not finish")
	}
	select {
	case patch = <-patchCh:
	case <-time.After(10 * time.Second):
		t.Fatal("PATCH did not finish")
	}
	if del.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", del.Code, del.Body.String())
	}
	if patch.Code != http.StatusNotFound {
		t.Fatalf("racing PATCH status=%d body=%s want 404", patch.Code, patch.Body.String())
	}
	var title string
	var deleted bool
	if err := e.store.Pool().QueryRow(ctx, `SELECT title, deleted_at IS NOT NULL FROM books WHERE id=$1::uuid`, book).Scan(&title, &deleted); err != nil {
		t.Fatal(err)
	}
	if !deleted || title != "RaceUpdate" {
		t.Fatalf("deleted book mutated: title=%q deleted=%v", title, deleted)
	}
	if w := e.do("PATCH", "/api/v1/books/"+book, []byte("{"), "application/json"); w.Code != http.StatusNotFound {
		t.Fatalf("invalid JSON on deleted book status=%d want 404", w.Code)
	}
	if w := e.do("PATCH", "/api/v1/books/"+uuid.NewString(), []byte("{"), "application/json"); w.Code != http.StatusNotFound {
		t.Fatalf("invalid JSON on missing book status=%d want 404", w.Code)
	}
}

func TestIntegrationFailedImportCleanupRacePreservesLiveReference(t *testing.T) {
	e := newRaceEnv(t)
	ctx := context.Background()
	bookB := e.seedBook(t, "RaceCleanupB", "assets/"+strings.Repeat("4", 64))
	if _, _, err := e.store.RegisterDevice(ctx, "race-device", "IT"); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(testPNGAsset)
	sha := hex.EncodeToString(sum[:])
	meta, _ := json.Marshal(map[string]any{
		"format": "nekono-library-scan/1",
		"title":  "RaceCleanupFail",
		"dpi":    72,
		"pages":  []any{map[string]any{"file": "p.png", "text": "scan", "width_pt": 12.0, "height_pt": 8.0}},
		"outline": []any{
			map[string]any{"title": "bad", "page": 99, "children": []any{}},
		},
	})
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for name, data := range map[string][]byte{"meta.json": meta, "p.png": testPNGAsset} {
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
	zipData := zipBuf.Bytes()
	zipSum := sha256.Sum256(zipData)
	uploadID := uuid.NewString()
	uploadKey := storage.UploadKey(uploadID)
	if err := e.blobs.Put(ctx, uploadKey, bytes.NewReader(zipData), int64(len(zipData)), "application/octet-stream"); err != nil {
		t.Fatal(err)
	}
	if err := e.store.InsertUpload(ctx, model.Upload{
		ID: uploadID, State: "open", Filename: "fail-race.zip", Size: int64(len(zipData)),
		SHA256: hex.EncodeToString(zipSum[:]), Received: int64(len(zipData)), ObjectKey: uploadKey,
		ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(), ChunkSize: 16 << 20,
	}); err != nil {
		t.Fatal(err)
	}
	jobID, err := e.store.CreateJob(ctx, "import_upload", map[string]any{"upload_id": uploadID})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.CompleteUpload(ctx, uploadID, map[string]any{"title": "RaceCleanupFail"}, jobID); err != nil {
		t.Fatal(err)
	}

	lockTx, err := e.lockStore.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockTx.Exec(ctx, `LOCK TABLE book_assets IN ACCESS EXCLUSIVE MODE`); err != nil {
		lockTx.Rollback(ctx)
		t.Fatal(err)
	}
	worker := jobs.NewWorker(e.store, e.blobs, t.TempDir(), nil)
	runCh := make(chan error, 1)
	go func() {
		ok, err := worker.RunOnce(ctx)
		if err == nil && !ok {
			err = errors.New("no job processed")
		}
		runCh <- err
	}()
	if !e.waitForLockedQuery("FROM book_assets", 5*time.Second) {
		lockTx.Rollback(ctx)
		t.Fatal("failed-import cleanup did not wait on book_assets")
	}
	elemID := uuid.NewString()
	elemJSON, _ := json.Marshal(map[string]any{
		"id": elemID, "type": "image", "attachment": sha, "frame": []float64{1, 1, 10, 10},
	})
	results, err := e.store.AppendOps(ctx, bookB, []model.OpInput{{
		OpID: uuid.NewString(), PageIdx: 0, ElemID: elemID, Kind: "upsert",
		Element: elemJSON, ElementKind: "image",
		LWW: model.LWW{Counter: 1, Hash: "h"}, DeviceID: "race-device",
	}})
	if err != nil {
		lockTx.Rollback(ctx)
		t.Fatalf("append image op while cleanup paused: %v", err)
	}
	if len(results) != 1 || results[0].Status != "applied" {
		lockTx.Rollback(ctx)
		t.Fatalf("image op result=%+v", results)
	}
	if err := lockTx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-runCh:
		if err != nil {
			t.Fatalf("worker RunOnce: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not finish")
	}
	job, err := e.store.GetJob(ctx, jobID)
	if err != nil || job.State != "failed" {
		t.Fatalf("import job=%+v err=%v", job, err)
	}
	if _, err := e.blobs.Stat(ctx, storage.AssetKey(sha)); err != nil {
		t.Fatalf("live asset deleted by failed-import cleanup: %v", err)
	}
	if w := e.do("GET", "/api/v1/books/"+bookB+"/assets/"+sha, nil, ""); w.Code != http.StatusOK {
		t.Fatalf("asset fetch status=%d body=%s", w.Code, w.Body.String())
	}
}
