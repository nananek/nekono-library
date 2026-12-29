package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestIntegrationS3UDS(t *testing.T) {
	sock := os.Getenv("LIBRARY_TEST_S3_SOCKET")
	if sock == "" {
		t.Skip("LIBRARY_TEST_S3_SOCKET is not set")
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := NewS3(sock, endpoint, "library", bucket, ak, sk)
	if err != nil {
		t.Fatalf("NewS3: %v", err)
	}
	if err := st.EnsureBucket(ctx); err != nil {
		t.Fatalf("EnsureBucket: %v", err)
	}
	key := "assets/test-s3-integration"
	// Clean leftover from reruns.
	_ = st.Delete(ctx, key)
	data := []byte("s3 blob data")
	if err := st.Put(ctx, key, bytes.NewReader(data), int64(len(data)), "application/pdf"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	info, err := st.Stat(ctx, key)
	if err != nil || info.Size != int64(len(data)) || info.ETag == "" {
		t.Fatalf("Stat info=%+v err=%v", info, err)
	}
	rc, err := st.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, data) {
		t.Fatalf("Get=%q", got)
	}
	// Non-seekable bodies are spooled internally so S3 PutObject over plain HTTP
	// (UDS) still works with Content-Length without TLS trailing checksums.
	type nonSeekable struct{ io.Reader }
	nsData := []byte("non-seekable body")
	nsKey := "assets/test-s3-nonseekable"
	if err := st.Put(ctx, nsKey, nonSeekable{strings.NewReader(string(nsData))}, int64(len(nsData)), "application/octet-stream"); err != nil {
		t.Fatalf("Put non-seekable: %v", err)
	}
	rc, err = st.Get(ctx, nsKey)
	if err != nil {
		t.Fatalf("Get non-seekable: %v", err)
	}
	nsGot, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(nsGot, nsData) {
		t.Fatalf("nonseekable Get=%q", nsGot)
	}
	_ = st.Delete(ctx, nsKey)

	// Multipart upload.
	mpKey := "uploads/test-s3-multipart"
	uid, err := st.CreateMultipartUpload(ctx, mpKey, "application/octet-stream")
	if err != nil {
		t.Fatalf("CreateMultipartUpload: %v", err)
	}
	part1 := strings.Repeat("a", 5<<20)
	e1, err := st.UploadPart(ctx, mpKey, uid, 1, strings.NewReader(part1), int64(len(part1)))
	if err != nil {
		t.Fatalf("UploadPart 1: %v", err)
	}
	e2, err := st.UploadPart(ctx, mpKey, uid, 2, strings.NewReader("world"), 5)
	if err != nil {
		t.Fatalf("UploadPart 2: %v", err)
	}
	if err := st.CompleteMultipartUpload(ctx, mpKey, uid, []CompletedPart{{PartNumber: 1, ETag: e1}, {PartNumber: 2, ETag: e2}}); err != nil {
		t.Fatalf("CompleteMultipartUpload: %v", err)
	}
	rc, err = st.Get(ctx, mpKey)
	if err != nil {
		t.Fatalf("Get multipart: %v", err)
	}
	got, _ = io.ReadAll(rc)
	rc.Close()
	if string(got) != part1+"world" {
		t.Fatalf("multipart data=%q", got)
	}
	if err := st.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := st.Get(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if err := st.Delete(ctx, mpKey); err != nil {
		t.Fatalf("Delete multipart: %v", err)
	}
	if err := st.Put(ctx, "../bad", bytes.NewReader(data), -1, ""); err == nil {
		t.Fatal("expected invalid key error")
	}
}
