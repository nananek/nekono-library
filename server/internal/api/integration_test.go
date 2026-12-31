package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nananek/nekono-library/server/internal/auth"
	"github.com/nananek/nekono-library/server/internal/config"
	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/storage"
)

func integrationS3(t *testing.T) storage.BlobStore {
	t.Helper()
	sock := os.Getenv("LIBRARY_TEST_S3_SOCKET")
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if sock == "" || dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN and LIBRARY_TEST_S3_SOCKET are required")
	}
	endpoint := os.Getenv("LIBRARY_TEST_S3_ENDPOINT")
	if endpoint == "" {
		endpoint = "http://storage"
	}
	ak := os.Getenv("LIBRARY_TEST_S3_ACCESS_KEY")
	if ak == "" {
		ak = "testkey"
	}
	sk := os.Getenv("LIBRARY_TEST_S3_SECRET_KEY")
	if sk == "" {
		sk = "testsecret"
	}
	bucket := os.Getenv("LIBRARY_TEST_S3_BUCKET")
	if bucket == "" {
		bucket = "library"
	}
	st, err := storage.NewS3(sock, endpoint, "library", bucket, ak, sk)
	if err != nil {
		t.Fatalf("NewS3: %v", err)
	}
	if err := st.EnsureBucket(context.Background()); err != nil {
		t.Fatalf("EnsureBucket: %v", err)
	}
	return st
}

func TestIntegrationUploadRestartWithS3(t *testing.T) {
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
	username := "api-it-owner"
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
	newServer := func(cacheDir string) *Server {
		c := cfg
		c.CacheDir = cacheDir
		return New(Options{Config: c, Store: store, Auth: svc, Blobs: blobs})
	}
	req := func(srv *Server, method, path string, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("Cookie", cookie)
		if strings.HasSuffix(path, "/complete") || path == "/api/v1/uploads" || strings.HasPrefix(path, "/api/v1/books") {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}

	// 0) Sequential staged append offset=0 -> offset=5 via the real S3 client (F14).
	srv0 := newServer(t.TempDir())
	w := req(srv0, "POST", "/api/v1/uploads", []byte(`{"filename":"seq.bin","size":10}`))
	if w.Code != 201 {
		t.Fatalf("create sequential upload: %d %s", w.Code, w.Body.String())
	}
	var seqUp struct {
		ID string `json:"upload_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &seqUp); err != nil {
		t.Fatal(err)
	}
	if w := req(srv0, "PUT", "/api/v1/uploads/"+seqUp.ID+"?offset=0", []byte("hello")); w.Code != 200 {
		t.Fatalf("put sequential offset0: %d %s", w.Code, w.Body.String())
	}
	if w := req(srv0, "PUT", "/api/v1/uploads/"+seqUp.ID+"?offset=5", []byte("world")); w.Code != 200 {
		t.Fatalf("put sequential offset5: %d %s", w.Code, w.Body.String())
	}
	if w := req(srv0, "POST", "/api/v1/uploads/"+seqUp.ID+"/complete", []byte(`{"title":"Sequential"}`)); w.Code != 202 {
		t.Fatalf("complete sequential: %d %s", w.Code, w.Body.String())
	}
	rc, err := blobs.Get(ctx, storage.UploadKey(seqUp.ID))
	if err != nil {
		t.Fatalf("sequential object missing: %v", err)
	}
	seqBytes, _ := io.ReadAll(rc)
	rc.Close()
	if string(seqBytes) != "helloworld" {
		t.Fatalf("sequential object=%q", seqBytes)
	}

	// 1) Arbitrary-offset upload survives a "restart" with a fresh, empty app cache.
	srv1 := newServer(t.TempDir())
	w = req(srv1, "POST", "/api/v1/uploads", []byte(`{"filename":"split.bin","size":10}`))
	if w.Code != 201 {
		t.Fatalf("create staged upload: %d %s", w.Code, w.Body.String())
	}
	var up struct {
		ID string `json:"upload_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &up); err != nil {
		t.Fatal(err)
	}
	if w := req(srv1, "PUT", "/api/v1/uploads/"+up.ID+"?offset=5", []byte("world")); w.Code != 200 {
		t.Fatalf("put offset5: %d %s", w.Code, w.Body.String())
	}
	// New server instance with a different empty cache directory (simulated restart).
	srv2 := newServer(t.TempDir())
	if w := req(srv2, "PUT", "/api/v1/uploads/"+up.ID+"?offset=0", []byte("hello")); w.Code != 200 {
		t.Fatalf("put offset0 after restart: %d %s", w.Code, w.Body.String())
	}
	if w := req(srv2, "POST", "/api/v1/uploads/"+up.ID+"/complete", []byte(`{"title":"Staged","tags":["it"]}`)); w.Code != 202 {
		t.Fatalf("complete staged after restart: %d %s", w.Code, w.Body.String())
	}
	rc, err = blobs.Get(ctx, storage.UploadKey(up.ID))
	if err != nil {
		t.Fatalf("staged object missing in S3: %v", err)
	}
	staged, _ := io.ReadAll(rc)
	rc.Close()
	if string(staged) != "helloworld" {
		t.Fatalf("staged object=%q", staged)
	}

	// 2) Normal chunk-aligned S3 multipart upload survives a restart.
	srv3 := newServer(t.TempDir())
	chunk := bytes.Repeat([]byte("m"), uploadChunkSize)
	w = req(srv3, "POST", "/api/v1/uploads", []byte(`{"filename":"big.bin","size":`+strconv.Itoa(uploadChunkSize+5)+`}`))
	if w.Code != 201 {
		t.Fatalf("create multipart upload: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &up); err != nil {
		t.Fatal(err)
	}
	if w := req(srv3, "PUT", "/api/v1/uploads/"+up.ID+"?offset=0", chunk); w.Code != 200 {
		t.Fatalf("put chunk1: %d %s", w.Code, w.Body.String())
	}
	u, err := store.GetUpload(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.MultipartID == "" || u.MultipartID == uploadStagedMode {
		t.Fatalf("expected S3 multipart mode, got %q", u.MultipartID)
	}
	srv4 := newServer(t.TempDir())
	if w := req(srv4, "PUT", "/api/v1/uploads/"+up.ID+"?offset="+strconv.Itoa(uploadChunkSize), []byte("tail!")); w.Code != 200 {
		t.Fatalf("put chunk2 after restart: %d %s", w.Code, w.Body.String())
	}
	if w := req(srv4, "POST", "/api/v1/uploads/"+up.ID+"/complete", []byte(`{"title":"Big"}`)); w.Code != 202 {
		t.Fatalf("complete multipart after restart: %d %s", w.Code, w.Body.String())
	}
	rc, err = blobs.Get(ctx, storage.UploadKey(up.ID))
	if err != nil {
		t.Fatalf("multipart object missing in S3: %v", err)
	}
	big, _ := io.ReadAll(rc)
	rc.Close()
	if len(big) != uploadChunkSize+5 || string(big[len(big)-5:]) != "tail!" || big[0] != 'm' || big[uploadChunkSize-1] != 'm' {
		t.Fatalf("multipart object size=%d tail=%q", len(big), big[max(0, len(big)-5):])
	}
	// 3) Multipart -> staged switch with S3, overlapping retry, and restart.
	size3 := uploadChunkSize + 5
	srv5 := newServer(t.TempDir())
	w = req(srv5, "POST", "/api/v1/uploads", []byte(`{"filename":"switch.bin","size":`+strconv.Itoa(size3)+`}`))
	if w.Code != 201 {
		t.Fatalf("create switch upload: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &up); err != nil {
		t.Fatal(err)
	}
	if w := req(srv5, "PUT", "/api/v1/uploads/"+up.ID+"?offset=0", chunk); w.Code != 200 {
		t.Fatalf("put aligned part: %d %s", w.Code, w.Body.String())
	}
	// Nonaligned chunk after a multipart part forces conversion to staged object.
	if w := req(srv5, "PUT", "/api/v1/uploads/"+up.ID+"?offset="+strconv.Itoa(uploadChunkSize+2), []byte("xyz")); w.Code != 200 {
		t.Fatalf("put nonaligned after part: %d %s", w.Code, w.Body.String())
	}
	u, err = store.GetUpload(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.MultipartID != uploadStagedMode {
		t.Fatalf("expected staged mode after conversion, got %q", u.MultipartID)
	}
	srv6 := newServer(t.TempDir())
	if w := req(srv6, "PUT", "/api/v1/uploads/"+up.ID+"?offset="+strconv.Itoa(uploadChunkSize), []byte("42")); w.Code != 200 {
		t.Fatalf("put gap after conversion restart: %d %s", w.Code, w.Body.String())
	}
	// Retry an overlapping range covered by the former multipart part.
	if w := req(srv6, "PUT", "/api/v1/uploads/"+up.ID+"?offset=0", []byte("MMMMM")); w.Code != 200 {
		t.Fatalf("put overlapping retry: %d %s", w.Code, w.Body.String())
	}
	if w := req(srv6, "POST", "/api/v1/uploads/"+up.ID+"/complete", []byte(`{"title":"Switch"}`)); w.Code != 202 {
		t.Fatalf("complete converted upload: %d %s", w.Code, w.Body.String())
	}
	rc, err = blobs.Get(ctx, storage.UploadKey(up.ID))
	if err != nil {
		t.Fatalf("converted object missing: %v", err)
	}
	converted, _ := io.ReadAll(rc)
	rc.Close()
	if len(converted) != size3 || string(converted[:5]) != "MMMMM" || string(converted[size3-5:]) != "42xyz" {
		t.Fatalf("converted object size=%d prefix=%q tail=%q", len(converted), converted[:min(5, len(converted))], converted[max(0, len(converted)-5):])
	}

}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
