package api

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nananek/nekono-library/server/internal/model"
)

type failingStore struct {
	Store
	listBooksErr    error
	createFolderErr error
}

func (s failingStore) ListBooks(context.Context, string, string, string, string, int, int) ([]model.Book, error) {
	return nil, s.listBooksErr
}

func (s failingStore) CreateFolder(context.Context, *string, string) (model.Folder, error) {
	return model.Folder{}, s.createFolderErr
}

func TestInternalErrorsAreNotExposed(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	secret := "pg: relation secret_table does not exist"
	e.srv.store = failingStore{
		Store:           e.srv.store,
		listBooksErr:    errors.New(secret),
		createFolderErr: errors.New("duplicate key violates constraint secret_constraint"),
	}

	rr := e.request(t, "GET", "/api/v1/books", nil, cookie)
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("list books status=%d body=%s", rr.Code, rr.Body.String())
	}
	body := decodeBody(t, rr)
	errObj := body["error"].(map[string]any)
	if errObj["code"] != "internal" || errObj["message"] != "internal server error" {
		t.Fatalf("list books error=%v", errObj)
	}
	if strings.Contains(rr.Body.String(), "secret_table") || strings.Contains(rr.Body.String(), "pg:") {
		t.Fatalf("internal error detail leaked: %s", rr.Body.String())
	}

	rr = e.request(t, "POST", "/api/v1/folders", map[string]any{"name": "New"}, cookie)
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("create folder status=%d body=%s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "secret_constraint") || strings.Contains(rr.Body.String(), "duplicate key") {
		t.Fatalf("internal error detail leaked: %s", rr.Body.String())
	}
}

func TestStaticHandlerRejectsInvalidPaths(t *testing.T) {
	e := newTestEnv(t)
	for _, path := range []string{"/../server.go", "/foo/../bar", "/foo/./bar", "/\\secret"} {
		req := httptest.NewRequest("GET", "/", nil)
		req.URL.Path = path
		rr := httptest.NewRecorder()
		e.srv.handleStatic(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Errorf("path %q status=%d want 404", path, rr.Code)
		}
		if strings.Contains(rr.Body.String(), "package ") {
			t.Errorf("path %q served source content", path)
		}
	}
}

func TestUploadOffsetOverflowRejected(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	rr := e.request(t, "POST", "/api/v1/uploads", map[string]any{"filename": "overflow.bin", "size": 10}, cookie)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create upload status=%d body=%s", rr.Code, rr.Body.String())
	}
	uploadID := decodeBody(t, rr)["upload_id"].(string)

	rr = e.request(t, "PUT", "/api/v1/uploads/"+uploadID+"?offset=9223372036854775807", []byte("x"), cookie)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("overflow offset status=%d body=%s", rr.Code, rr.Body.String())
	}
	errObj := decodeBody(t, rr)["error"].(map[string]any)
	if errObj["code"] != "out_of_range" {
		t.Fatalf("overflow offset error=%v", errObj)
	}
}

func TestRenderImageJPEGRejectsExtremeOutputSize(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 1, 20000))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	if _, err := renderImageJPEG(context.Background(), buf.Bytes(), 4000); err == nil {
		t.Fatal("renderImageJPEG accepted an extreme output dimension")
	}
}
