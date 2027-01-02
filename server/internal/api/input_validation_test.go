package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/search"
)

func TestInvalidUUIDPathReturnsNotFound(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	cases := []struct {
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
		{"POST", "/api/v1/books/not-a-uuid/exports", []byte("{bad")},
		{"GET", "/api/v1/jobs/not-a-uuid", nil},
		{"GET", "/api/v1/exports/not-a-uuid/file", nil},
		{"DELETE", "/api/v1/auth/sessions/not-a-uuid", nil},
		{"DELETE", "/api/v1/auth/passkeys/not-a-uuid", nil},
		{"PATCH", "/api/v1/folders/not-a-uuid", map[string]any{"name": "x"}},
		{"DELETE", "/api/v1/folders/not-a-uuid", nil},
	}
	for _, tc := range cases {
		rr := e.request(t, tc.method, tc.path, tc.body, cookie)
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s %s status=%d body=%s want 404", tc.method, tc.path, rr.Code, rr.Body.String())
			continue
		}
		errObj, ok := decodeBody(t, rr)["error"].(map[string]any)
		if !ok || errObj["code"] != "not_found" {
			t.Errorf("%s %s error=%v want not_found", tc.method, tc.path, errObj)
		}
	}
}

func TestInvalidUUIDQueryAndBodyReturnBadRequest(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	for _, path := range []string{
		"/api/v1/books?folder=not-a-uuid",
		"/api/v1/search?q=hello&folder=not-a-uuid",
		"/api/v1/search?q=hello&doc_id=not-a-uuid",
		"/api/v1/search?q=hello&book_id=not-a-uuid",
	} {
		rr := e.request(t, "GET", path, nil, cookie)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("GET %s status=%d body=%s want 400", path, rr.Code, rr.Body.String())
			continue
		}
		errObj := decodeBody(t, rr)["error"].(map[string]any)
		if errObj["code"] != "invalid_request" {
			t.Errorf("GET %s error=%v want invalid_request", path, errObj)
		}
	}
	if e.store.lastList != nil {
		t.Fatalf("invalid folder query reached store: %v", e.store.lastList)
	}
	if e.searcher.got != (search.Query{}) {
		t.Fatalf("invalid search query reached searcher: %+v", e.searcher.got)
	}

	bookID := uuid.NewString()
	e.store.bookByID[bookID] = model.Book{ID: bookID, Title: "Book", SourceKind: "pdf"}
	bodyCases := []struct {
		method string
		path   string
		body   any
	}{
		{"POST", "/api/v1/folders", map[string]any{"name": "child", "parent_id": "not-a-uuid"}},
		{"POST", "/api/v1/folders", map[string]any{"name": "child", "parent_id": 123}},
		{"POST", "/api/v1/folders", map[string]any{"name": "child", "parent_id": []any{"x"}}},
		{"POST", "/api/v1/folders", map[string]any{"name": "child", "parent_id": map[string]any{"id": "x"}}},
		{"PATCH", "/api/v1/folders/" + uuid.NewString(), map[string]any{"parent_id": "not-a-uuid"}},
		{"PATCH", "/api/v1/books/" + bookID, map[string]any{"folder_id": "not-a-uuid"}},
	}
	for _, tc := range bodyCases {
		rr := e.request(t, tc.method, tc.path, tc.body, cookie)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("%s %s status=%d body=%s want 400", tc.method, tc.path, rr.Code, rr.Body.String())
			continue
		}
		errObj := decodeBody(t, rr)["error"].(map[string]any)
		if errObj["code"] != "invalid_request" {
			t.Errorf("%s %s error=%v want invalid_request", tc.method, tc.path, errObj)
		}
	}
}

func TestSearchResponseReportsTruncatedTotal(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	bookID := uuid.NewString()
	e.searcher.result = &search.Result{
		Hits: []model.Hit{{
			BookID:      bookID,
			BookTitle:   "Book",
			Page:        1,
			Text:        "aaaa",
			Snippet:     "a",
			MatchOffset: 0,
			MatchLen:    1,
			ViewerURL:   model.ViewerURL(bookID, 1),
			Occurrences: []model.Occurrence{{MatchOffset: 0, MatchLen: 1, Snippet: "a"}},
		}},
		Total:          100,
		TotalTruncated: true,
	}
	rr := e.request(t, "GET", "/api/v1/search?q=a&doc_id="+bookID, nil, cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	body := decodeBody(t, rr)
	if body["total"].(float64) != 100 || body["total_truncated"] != true {
		t.Fatalf("truncation metadata=%v", body)
	}
	hits := body["hits"].([]any)
	if len(hits) != 1 {
		t.Fatalf("hits=%v", hits)
	}
}

func TestSearchLimitClamping(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	for _, tc := range []struct {
		value string
		want  int
	}{
		{"0", 20},
		{"abc", 20},
		{"50", 50},
		{"101", 100},
		{"1000", 100},
	} {
		rr := e.request(t, "GET", "/api/v1/search?q=hello&limit="+tc.value, nil, cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("limit=%s status=%d body=%s", tc.value, rr.Code, rr.Body.String())
		}
		body := decodeBody(t, rr)
		if got := body["limit"].(float64); got != float64(tc.want) {
			t.Fatalf("limit=%s response limit=%v want %d", tc.value, got, tc.want)
		}
		if e.searcher.got.Limit != tc.want {
			t.Fatalf("limit=%s searcher Limit=%d want %d", tc.value, e.searcher.got.Limit, tc.want)
		}
	}
}

func TestCreateFolderDuplicateReturnsConflict(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	e.srv.store = failingStore{Store: e.srv.store, createFolderErr: db.ErrFolderExists}
	rr := e.request(t, "POST", "/api/v1/folders", map[string]any{"name": "dup"}, cookie)
	if rr.Code != http.StatusConflict {
		t.Fatalf("duplicate folder status=%d body=%s want 409", rr.Code, rr.Body.String())
	}
	errObj := decodeBody(t, rr)["error"].(map[string]any)
	if errObj["code"] != "folder_exists" || errObj["message"] != "folder already exists" {
		t.Fatalf("duplicate folder error=%v", errObj)
	}
}

type failingFolderStore struct {
	Store
	updateErr error
}

func (s failingFolderStore) UpdateFolder(context.Context, string, *string, bool, *string) error {
	return s.updateErr
}

func TestUpdateFolderErrors(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{db.ErrNotFound, http.StatusNotFound, "not_found"},
		{db.ErrFolderExists, http.StatusConflict, "folder_exists"},
	} {
		e.srv.store = failingFolderStore{Store: e.store, updateErr: tc.err}
		rr := e.request(t, "PATCH", "/api/v1/folders/"+uuid.NewString(), map[string]any{"name": "x"}, cookie)
		if rr.Code != tc.status {
			t.Errorf("err=%v status=%d body=%s want %d", tc.err, rr.Code, rr.Body.String(), tc.status)
			continue
		}
		if errObj := decodeBody(t, rr)["error"].(map[string]any); errObj["code"] != tc.code {
			t.Errorf("err=%v code=%v want %s", tc.err, errObj["code"], tc.code)
		}
	}
}

func TestDecodeUploadMetadataFolderID(t *testing.T) {
	folderID := uuid.NewString()
	req := httptest.NewRequest("POST", "/api/v1/uploads/x/complete", strings.NewReader(`{"folder_id":"urn:uuid:`+folderID+`"}`))
	req.Header.Set("Content-Type", "application/json")
	meta, err := decodeUploadMetadata(req)
	if err != nil {
		t.Fatalf("valid folder_id: %v", err)
	}
	if meta["folder_id"] != folderID {
		t.Fatalf("folder_id=%v want %s", meta["folder_id"], folderID)
	}
	for _, body := range []string{
		`{"folder_id":"not-a-uuid"}`,
		`{"folder_id":123}`,
		`{"folder_id":["x"]}`,
		`{"folder_id":{"id":"x"}}`,
	} {
		req := httptest.NewRequest("POST", "/api/v1/uploads/x/complete", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		_, err := decodeUploadMetadata(req)
		var ue *uploadError
		if !errors.As(err, &ue) || ue.status != http.StatusBadRequest || ue.code != "invalid_request" {
			t.Errorf("body=%s err=%v want 400 invalid_request", body, err)
		}
	}
}

func TestPasskeyVerifyChallengeIDValidation(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	for _, tc := range []struct {
		path string
		auth bool
	}{
		{"/api/v1/auth/passkeys/register/verify?challenge_id=not-a-uuid", true},
		{"/api/v1/auth/passkeys/login/verify?challenge_id=not-a-uuid", false},
	} {
		c := ""
		if tc.auth {
			c = cookie
		}
		rr := e.request(t, "POST", tc.path, map[string]any{}, c)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("%s status=%d body=%s want 400", tc.path, rr.Code, rr.Body.String())
			continue
		}
		if errObj := decodeBody(t, rr)["error"].(map[string]any); errObj["code"] != "invalid_request" {
			t.Errorf("%s error=%v want invalid_request", tc.path, errObj)
		}
	}
	// Unknown but well-formed challenge IDs keep the existing auth failure codes.
	rr := e.request(t, "POST", "/api/v1/auth/passkeys/register/verify?challenge_id="+uuid.NewString(), map[string]any{}, cookie)
	if rr.Code != http.StatusBadRequest || decodeBody(t, rr)["error"].(map[string]any)["code"] != "registration_failed" {
		t.Fatalf("unknown register challenge: %d %s", rr.Code, rr.Body.String())
	}
	rr = e.request(t, "POST", "/api/v1/auth/passkeys/login/verify?challenge_id="+uuid.NewString(), map[string]any{}, "")
	if rr.Code != http.StatusUnauthorized || decodeBody(t, rr)["error"].(map[string]any)["code"] != "login_failed" {
		t.Fatalf("unknown login challenge: %d %s", rr.Code, rr.Body.String())
	}
}
