package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/auth"
	"github.com/nananek/nekono-library/server/internal/config"
	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/importer"
	"github.com/nananek/nekono-library/server/internal/storage"
)

func TestIntegrationDeleteBookAssetReferencePreservationAndCleanup(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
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
	hash, err := auth.HashPassword("secret")
	if err != nil {
		t.Fatal(err)
	}
	username := "asset-ref-it-owner"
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
	cookie := sessionCookieName + "=" + tok
	srv := New(Options{Config: cfg, Store: store, Auth: svc, Blobs: blobs})

	do := func(method, path string, body []byte, contentType string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("Cookie", cookie)
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}
	postJSON := func(path string, body any) *httptest.ResponseRecorder {
		data, _ := json.Marshal(body)
		return do("POST", path, data, "application/json")
	}
	seedBook := func(title, sourceKind, key, sha string) string {
		id, _, err := store.PersistImportedBook(ctx, db.ImportBookInput{Filename: title + ".zip"}, &importer.ParsedBook{
			Title: title, SourceKind: sourceKind,
			Pages: []importer.ParsedPage{{
				Idx: 0, WidthPt: 10, HeightPt: 10,
				BgRef: map[string]any{"kind": "image", "object_key": key},
			}},
		}, sha)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	addImageElement := func(bookID, deviceID, sha string) {
		if w := postJSON("/api/v1/devices", map[string]any{"id": deviceID, "name": "IT"}); w.Code != http.StatusCreated {
			t.Fatalf("register device status=%d body=%s", w.Code, w.Body.String())
		}
		elemID := uuid.NewString()
		op := map[string]any{
			"op_id": uuid.NewString(), "page_idx": 1, "elem_id": elemID, "kind": "upsert",
			"element": map[string]any{"id": elemID, "type": "image", "attachment": sha, "frame": []float64{1, 1, 10, 10}},
			"lww":     map[string]any{"counter": 1, "hash": "h"}, "device_id": deviceID,
		}
		if w := postJSON("/api/v1/books/"+bookID+"/ops", op); w.Code != http.StatusOK {
			t.Fatalf("post image op status=%d body=%s", w.Code, w.Body.String())
		}
	}
	deleteBook := func(id string) {
		if w := do("DELETE", "/api/v1/books/"+id, nil, ""); w.Code != http.StatusNoContent {
			t.Fatalf("delete book status=%d body=%s", w.Code, w.Body.String())
		}
	}

	pngSum := sha256.Sum256(testPNGAsset)
	pngSha := hex.EncodeToString(pngSum[:])
	pngKey := storage.AssetKey(pngSha)
	jpegSum := sha256.Sum256(testJPEGAsset)
	jpegKey := storage.AssetKey(hex.EncodeToString(jpegSum[:]))
	if err := blobs.Put(ctx, pngKey, bytes.NewReader(testPNGAsset), int64(len(testPNGAsset)), "image/png"); err != nil {
		t.Fatal(err)
	}
	bookA := seedBook("A", "images", pngKey, "book-a")
	bookB := seedBook("B", "goodnotes", jpegKey, "book-b")
	if w := do("POST", "/api/v1/books/"+bookB+"/assets", testPNGAsset, "image/png"); w.Code != http.StatusCreated {
		t.Fatalf("upload shared png status=%d body=%s", w.Code, w.Body.String())
	}
	addImageElement(bookB, "device-b", pngSha)
	deleteBook(bookA)
	if w := do("GET", "/api/v1/books/"+bookB+"/assets/"+pngSha, nil, ""); w.Code != http.StatusOK {
		t.Fatalf("shared annotation asset lost after deleting A: status=%d body=%s", w.Code, w.Body.String())
	}

	webpSum := sha256.Sum256(testWEBPAsset)
	webpSha := hex.EncodeToString(webpSum[:])
	bookC := seedBook("C", "images", jpegKey, "book-c")
	if w := do("POST", "/api/v1/books/"+bookC+"/assets", testWEBPAsset, "image/webp"); w.Code != http.StatusCreated {
		t.Fatalf("upload webp to C status=%d body=%s", w.Code, w.Body.String())
	}
	addImageElement(bookC, "device-c", webpSha)
	deleteBook(bookC)
	if w := do("GET", "/api/v1/books/"+bookB+"/assets/"+webpSha, nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("orphan annotation asset retained after deleting C: status=%d body=%s", w.Code, w.Body.String())
	}

	// Uploaded-but-unreferenced assets are owned by the uploading book and
	// must also be reclaimed when that book is deleted.
	bookD := seedBook("D", "images", jpegKey, "book-d")
	if w := do("POST", "/api/v1/books/"+bookD+"/assets", testWEBPAsset, "image/webp"); w.Code != http.StatusCreated {
		t.Fatalf("upload uncommitted webp to D status=%d body=%s", w.Code, w.Body.String())
	}
	deleteBook(bookD)
	if w := do("GET", "/api/v1/books/"+bookB+"/assets/"+webpSha, nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("orphan uploaded asset retained after deleting D: status=%d body=%s", w.Code, w.Body.String())
	}
	if w := do("GET", "/api/v1/books/"+bookD+"/assets/"+webpSha, nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("deleted book still serves asset: status=%d body=%s", w.Code, w.Body.String())
	}
}
