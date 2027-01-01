package api

import (
	"bytes"
	"context"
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
	"github.com/nananek/nekono-library/server/internal/search"
	"github.com/nananek/nekono-library/server/internal/storage"
)

type inputValidationIT struct {
	store  *db.Store
	srv    *Server
	cookie string
}

func newInputValidationIT(t *testing.T) *inputValidationIT {
	t.Helper()
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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
	blobs, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("secret")
	if err != nil {
		t.Fatal(err)
	}
	username := "input-validation-it-owner"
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
	srv := New(Options{Config: cfg, Store: store, Auth: svc, Blobs: blobs, Searcher: search.NewPG(store.Pool())})
	return &inputValidationIT{store: store, srv: srv, cookie: sessionCookieName + "=" + tok}
}

func (e *inputValidationIT) do(method, path string, body any) *httptest.ResponseRecorder {
	var payload []byte
	switch v := body.(type) {
	case nil:
	case []byte:
		payload = v
	default:
		payload, _ = json.Marshal(v)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(payload))
	r.Header.Set("Cookie", e.cookie)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.srv.ServeHTTP(w, r)
	return w
}

func TestIntegrationInvalidUUIDInputsReturn4xx(t *testing.T) {
	e := newInputValidationIT(t)
	pathCases := []struct {
		method string
		path   string
		body   any
	}{
		{"GET", "/api/v1/books/not-a-uuid", nil},
		{"PATCH", "/api/v1/books/not-a-uuid", map[string]any{"title": "x"}},
		{"DELETE", "/api/v1/books/not-a-uuid", nil},
		{"GET", "/api/v1/books/not-a-uuid/pages/1", nil},
		{"GET", "/api/v1/books/not-a-uuid/pages/1/image", nil},
		{"GET", "/api/v1/books/not-a-uuid/outline", nil},
		{"POST", "/api/v1/books/not-a-uuid/assets", nil},
		{"POST", "/api/v1/books/not-a-uuid/ops", map[string]any{"op_id": "x"}},
		{"GET", "/api/v1/books/not-a-uuid/changes", nil},
		{"POST", "/api/v1/books/not-a-uuid/exports", map[string]any{"annotations": true}},
		{"GET", "/api/v1/jobs/not-a-uuid", nil},
		{"GET", "/api/v1/exports/not-a-uuid/file", nil},
		{"DELETE", "/api/v1/auth/sessions/not-a-uuid", nil},
		{"DELETE", "/api/v1/auth/passkeys/not-a-uuid", nil},
		{"PATCH", "/api/v1/folders/not-a-uuid", map[string]any{"name": "x"}},
		{"DELETE", "/api/v1/folders/not-a-uuid", nil},
		{"PUT", "/api/v1/uploads/not-a-uuid?offset=0", []byte("x")},
		{"POST", "/api/v1/uploads/not-a-uuid/complete", map[string]any{}},
		{"DELETE", "/api/v1/uploads/not-a-uuid", nil},
	}
	for _, tc := range pathCases {
		w := e.do(tc.method, tc.path, tc.body)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s %s status=%d body=%s want 404", tc.method, tc.path, w.Code, w.Body.String())
			continue
		}
		errObj := decodeBody(t, w)["error"].(map[string]any)
		if errObj["code"] != "not_found" {
			t.Errorf("%s %s error=%v want not_found", tc.method, tc.path, errObj)
		}
	}

	validID := uuid.NewString()
	queryCases := []string{
		"/api/v1/books?folder=not-a-uuid",
		"/api/v1/search?q=hello&folder=not-a-uuid",
		"/api/v1/search?q=hello&doc_id=not-a-uuid",
		"/api/v1/search?q=hello&book_id=not-a-uuid",
	}
	for _, path := range queryCases {
		w := e.do("GET", path, nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("GET %s status=%d body=%s want 400", path, w.Code, w.Body.String())
			continue
		}
		errObj := decodeBody(t, w)["error"].(map[string]any)
		if errObj["code"] != "invalid_request" {
			t.Errorf("GET %s error=%v want invalid_request", path, errObj)
		}
	}
	for _, path := range []string{
		"/api/v1/books?folder=" + validID,
		"/api/v1/search?q=hello&folder=" + validID + "&doc_id=" + validID,
	} {
		if w := e.do("GET", path, nil); w.Code != http.StatusOK {
			t.Errorf("GET %s status=%d body=%s want 200", path, w.Code, w.Body.String())
		}
	}
}

func TestIntegrationFolderPatchMissingAndDuplicateCreate(t *testing.T) {
	e := newInputValidationIT(t)
	create := func(name string, parentID *string) *httptest.ResponseRecorder {
		body := map[string]any{"name": name}
		if parentID != nil {
			body["parent_id"] = *parentID
		}
		return e.do("POST", "/api/v1/folders", body)
	}
	createOK := func(name string, parentID *string) string {
		t.Helper()
		w := create(name, parentID)
		if w.Code != http.StatusCreated {
			t.Fatalf("create folder %q status=%d body=%s", name, w.Code, w.Body.String())
		}
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.ID == "" {
			t.Fatalf("create folder %q body=%s err=%v", name, w.Body.String(), err)
		}
		return out.ID
	}
	expectFolderExists := func(w *httptest.ResponseRecorder, label string) {
		t.Helper()
		if w.Code != http.StatusConflict {
			t.Fatalf("%s status=%d body=%s want 409", label, w.Code, w.Body.String())
		}
		errObj := decodeBody(t, w)["error"].(map[string]any)
		if errObj["code"] != "folder_exists" || errObj["message"] != "folder already exists" {
			t.Fatalf("%s error=%v", label, errObj)
		}
	}

	rootID := createOK("alpha", nil)
	expectFolderExists(create("alpha", nil), "duplicate root folder")
	childID := createOK("beta", &rootID)
	expectFolderExists(create("beta", &rootID), "duplicate child folder")
	if otherID := createOK("beta", nil); otherID == rootID || otherID == childID {
		t.Fatalf("same name under another parent should create a new folder: %s", otherID)
	}
	gammaID := createOK("gamma", &rootID)
	expectFolderExists(e.do("PATCH", "/api/v1/folders/"+gammaID, map[string]any{"name": "beta"}), "rename folder to duplicate sibling")

	missing := uuid.NewString()
	for _, body := range []map[string]any{
		{"name": "ghost"},
		{"parent_id": rootID},
		{"name": "ghost", "parent_id": rootID},
	} {
		w := e.do("PATCH", "/api/v1/folders/"+missing, body)
		if w.Code != http.StatusNotFound {
			t.Fatalf("PATCH missing folder %v status=%d body=%s want 404", body, w.Code, w.Body.String())
		}
		errObj := decodeBody(t, w)["error"].(map[string]any)
		if errObj["code"] != "not_found" {
			t.Fatalf("PATCH missing folder %v error=%v want not_found", body, errObj)
		}
	}
	if w := e.do("PATCH", "/api/v1/folders/"+gammaID, map[string]any{"name": "delta"}); w.Code != http.StatusOK {
		t.Fatalf("rename existing folder status=%d body=%s want 200", w.Code, w.Body.String())
	}
	if w := e.do("POST", "/api/v1/folders", map[string]any{"name": "bad-parent", "parent_id": "not-a-uuid"}); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid parent_id status=%d body=%s want 400", w.Code, w.Body.String())
	}
	if w := e.do("POST", "/api/v1/folders", map[string]any{"name": "missing-parent", "parent_id": uuid.NewString()}); w.Code != http.StatusNotFound {
		t.Fatalf("missing parent_id status=%d body=%s want 404", w.Code, w.Body.String())
	}
	if w := e.do("PATCH", "/api/v1/folders/"+gammaID, map[string]any{"parent_id": uuid.NewString()}); w.Code != http.StatusNotFound {
		t.Fatalf("PATCH missing parent_id status=%d body=%s want 404", w.Code, w.Body.String())
	}
}
