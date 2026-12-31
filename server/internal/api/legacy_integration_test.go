package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/nananek/nekono-library/server/internal/auth"
	"github.com/nananek/nekono-library/server/internal/config"
	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/importer"
	"github.com/nananek/nekono-library/server/internal/storage"
)

func TestIntegrationLegacyPDFBackgroundRejectedAndDeleted(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	blobs := integrationS3(t)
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
		ops, elements, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations, asset_reclaim_queue RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}

	hash, err := auth.HashPassword("secret")
	if err != nil {
		t.Fatal(err)
	}
	username := "legacy-it-owner"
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
	req := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Cookie", cookie)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}

	legacyKey := "assets/legacy-pdf-it"
	pdfData := []byte("%PDF-1.4 legacy background")
	if err := blobs.Put(ctx, legacyKey, bytes.NewReader(pdfData), int64(len(pdfData)), "application/pdf"); err != nil {
		t.Fatal(err)
	}
	bookID, _, err := store.PersistImportedBook(ctx, db.ImportBookInput{Filename: "legacy.pdf"}, &importer.ParsedBook{
		Title: "Legacy PDF Background", SourceKind: "pdf", CoverKey: legacyKey,
		Pages: []importer.ParsedPage{{
			Idx: 0, WidthPt: 200, HeightPt: 300,
			BgRef: map[string]any{"kind": "pdf", "object_key": legacyKey, "page": 0},
		}},
	}, "legacy-it-sha")
	if err != nil {
		t.Fatal(err)
	}

	w := req("GET", "/api/v1/books/"+bookID)
	if w.Code != http.StatusOK || decodeBody(t, w)["legacy_pdf_background"] != true {
		t.Fatalf("get legacy book status=%d body=%s", w.Code, w.Body.String())
	}
	for _, path := range []string{
		"/api/v1/books/" + bookID + "/pages/1",
		"/api/v1/books/" + bookID + "/pages/1/image?w=450",
	} {
		w = req("GET", path)
		if w.Code != http.StatusConflict {
			t.Fatalf("%s status=%d want 409 body=%s", path, w.Code, w.Body.String())
		}
		var body struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Error.Code != "legacy_pdf_background" || body.Error.Message != "旧形式の本です。削除して取り込み直してください" {
			t.Fatalf("%s error=%+v", path, body.Error)
		}
	}
	var jobCount int
	if err := store.Pool().QueryRow(ctx, `SELECT count(*) FROM jobs`).Scan(&jobCount); err != nil {
		t.Fatal(err)
	}
	if jobCount != 0 {
		t.Fatalf("unexpected jobs=%d", jobCount)
	}

	w = req("DELETE", "/api/v1/books/"+bookID)
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete legacy book status=%d body=%s", w.Code, w.Body.String())
	}
	if _, err := blobs.Stat(ctx, legacyKey); err == nil {
		t.Fatal("legacy PDF asset should be deleted with the book")
	} else if !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("stat legacy asset: %v", err)
	}
}
