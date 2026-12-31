package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/model"
)

var (
	testPNGAsset  = mustDecodeBase64("iVBORw0KGgoAAAANSUhEUgAAAAwAAAAICAYAAADN5B7xAAAAF0lEQVR4nGOUm3bnPwMJgIkUxaMaiAUA8RMCn7UKcgoAAAAASUVORK5CYII=")
	testJPEGAsset = mustDecodeBase64("/9j/4AAQSkZJRgABAQAAAQABAAD/2wBDAAUDBAQEAwUEBAQFBQUGBwwIBwcHBw8LCwkMEQ8SEhEPERETFhwXExQaFRERGCEYGh0dHx8fExciJCIeJBweHx7/2wBDAQUFBQcGBw4ICA4eFBEUHh4eHh4eHh4eHh4eHh4eHh4eHh4eHh4eHh4eHh4eHh4eHh4eHh4eHh4eHh4eHh4eHh7/wAARCAAKABADASIAAhEBAxEB/8QAHwAAAQUBAQEBAQEAAAAAAAAAAAECAwQFBgcICQoL/8QAtRAAAgEDAwIEAwUFBAQAAAF9AQIDAAQRBRIhMUEGE1FhByJxFDKBkaEII0KxwRVS0fAkM2JyggkKFhcYGRolJicoKSo0NTY3ODk6Q0RFRkdISUpTVFVWV1hZWmNkZWZnaGlqc3R1dnd4eXqDhIWGh4iJipKTlJWWl5iZmqKjpKWmp6ipqrKztLW2t7i5usLDxMXGx8jJytLT1NXW19jZ2uHi4+Tl5ufo6erx8vP09fb3+Pn6/8QAHwEAAwEBAQEBAQEBAQAAAAAAAAECAwQFBgcICQoL/8QAtREAAgECBAQDBAcFBAQAAQJ3AAECAxEEBSExBhJBUQdhcRMiMoEIFEKRobHBCSMzUvAVYnLRChYkNOEl8RcYGRomJygpKjU2Nzg5OkNERUZHSElKU1RVVldYWVpjZGVmZ2hpanN0dXZ3eHl6goOEhYaHiImKkpOUlZaXmJmaoqOkpaanqKmqsrO0tba3uLm6wsPExcbHyMnK0tPU1dbX2Nna4uPk5ebn6Onq8vP09fb3+Pn6/9oADAMBAAIRAxEAPwDEooor8/P2U//Z")
	testWEBPAsset = mustDecodeBase64("UklGRiYAAABXRUJQVlA4TBoAAAAvD8ACEA8wKMM9tPMf8BALJvOX7g0hov+RCw==")
)

func mustDecodeBase64(s string) []byte {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

func doAssetRequest(t *testing.T, e *testEnv, method, path string, body []byte, contentType, cookie string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	rr := httptest.NewRecorder()
	e.srv.ServeHTTP(rr, req)
	return rr
}

func TestBookAssetsUploadFetchAndValidation(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	bookID := uuid.NewString()
	e.store.bookByID[bookID] = model.Book{ID: bookID, Title: "Assets", SourceKind: "goodnotes"}

	// Authentication is required for both upload and fetch.
	rr := doAssetRequest(t, e, "POST", "/api/v1/books/"+bookID+"/assets", testPNGAsset, "image/png", "")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated upload status=%d body=%s", rr.Code, rr.Body.String())
	}
	missingSha := strings.Repeat("0", 64)
	rr = doAssetRequest(t, e, "GET", "/api/v1/books/"+bookID+"/assets/"+missingSha, nil, "", "")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated fetch status=%d", rr.Code)
	}

	cases := []struct {
		name   string
		data   []byte
		ct     string
		wantCT string
		wantW  int
		wantH  int
	}{
		{"png", testPNGAsset, "image/png", "image/png", 12, 8},
		{"jpeg", testJPEGAsset, "image/jpeg", "image/jpeg", 16, 10},
		{"webp", testWEBPAsset, "image/webp", "image/webp", 16, 12},
		// Magic sniffing accepts a valid image even when the header is generic.
		{"png-generic-header", testPNGAsset, "application/octet-stream", "image/png", 12, 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := doAssetRequest(t, e, "POST", "/api/v1/books/"+bookID+"/assets", tc.data, tc.ct, cookie)
			if rr.Code != http.StatusCreated {
				t.Fatalf("upload status=%d body=%s", rr.Code, rr.Body.String())
			}
			body := decodeBody(t, rr)
			sum := sha256.Sum256(tc.data)
			wantSha := hex.EncodeToString(sum[:])
			if body["attachment"] != wantSha || body["content_type"] != tc.wantCT ||
				int(body["width_px"].(float64)) != tc.wantW || int(body["height_px"].(float64)) != tc.wantH {
				t.Fatalf("upload body=%v want sha=%s ct=%s %dx%d", body, wantSha, tc.wantCT, tc.wantW, tc.wantH)
			}
			rc, err := e.blobs.Get(context.Background(), "assets/"+wantSha)
			if err != nil {
				t.Fatalf("stored asset missing: %v", err)
			}
			var stored bytes.Buffer
			_, _ = stored.ReadFrom(rc)
			rc.Close()
			if !bytes.Equal(stored.Bytes(), tc.data) {
				t.Fatal("stored asset bytes differ from upload")
			}
			fetchPath := "/api/v1/books/" + bookID + "/assets/" + wantSha
			rr = doAssetRequest(t, e, "GET", fetchPath, nil, "", cookie)
			if rr.Code != http.StatusOK || !bytes.Equal(rr.Body.Bytes(), tc.data) {
				t.Fatalf("fetch status=%d len=%d want=%d", rr.Code, rr.Body.Len(), len(tc.data))
			}
			if ct := rr.Header().Get("Content-Type"); ct != tc.wantCT {
				t.Fatalf("fetch content-type=%q want %q", ct, tc.wantCT)
			}
			if cc := rr.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
				t.Fatalf("cache-control=%q", cc)
			}
			if rr.Header().Get("X-Content-Type-Options") != "nosniff" || rr.Header().Get("ETag") == "" {
				t.Fatalf("security/cache headers missing: %v", rr.Header())
			}
			req := httptest.NewRequest("GET", fetchPath, nil)
			req.Header.Set("Cookie", cookie)
			req.Header.Set("If-None-Match", rr.Header().Get("ETag"))
			notModified := httptest.NewRecorder()
			e.srv.ServeHTTP(notModified, req)
			if notModified.Code != http.StatusNotModified {
				t.Fatalf("conditional fetch status=%d want 304", notModified.Code)
			}
		})
	}

	// Unknown book and malformed/missing attachment.
	rr = doAssetRequest(t, e, "POST", "/api/v1/books/"+uuid.NewString()+"/assets", testPNGAsset, "image/png", cookie)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("missing book upload status=%d", rr.Code)
	}
	rr = doAssetRequest(t, e, "GET", "/api/v1/books/"+bookID+"/assets/not-a-sha", nil, "", cookie)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid sha status=%d body=%s", rr.Code, rr.Body.String())
	}
	rr = doAssetRequest(t, e, "GET", "/api/v1/books/"+bookID+"/assets/"+missingSha, nil, "", cookie)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("missing asset status=%d body=%s", rr.Code, rr.Body.String())
	}

	// Unsupported and malformed images.
	rr = doAssetRequest(t, e, "POST", "/api/v1/books/"+bookID+"/assets", []byte("plain text"), "text/plain", cookie)
	if rr.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("unsupported status=%d body=%s", rr.Code, rr.Body.String())
	}
	corruptPNG := append([]byte("\x89PNG\r\n\x1a\n"), []byte("not a png body")...)
	rr = doAssetRequest(t, e, "POST", "/api/v1/books/"+bookID+"/assets", corruptPNG, "image/png", cookie)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("corrupt png status=%d body=%s", rr.Code, rr.Body.String())
	}
	rr = doAssetRequest(t, e, "POST", "/api/v1/books/"+bookID+"/assets", nil, "image/png", cookie)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("empty body status=%d body=%s", rr.Code, rr.Body.String())
	}
	// Size limit.
	tooLarge := bytes.Repeat([]byte{0}, maxAssetSize+1)
	tooLarge[0] = 0xFF
	rr = doAssetRequest(t, e, "POST", "/api/v1/books/"+bookID+"/assets", tooLarge, "image/jpeg", cookie)
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too large status=%d body=%s", rr.Code, rr.Body.String())
	}
}
