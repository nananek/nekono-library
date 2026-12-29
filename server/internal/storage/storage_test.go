package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateKey(t *testing.T) {
	good := []string{"assets/abc", "exports/job-1.pdf", "uploads/1234"}
	for _, k := range good {
		if err := ValidateKey(k); err != nil {
			t.Errorf("key %q rejected: %v", k, err)
		}
	}
	bad := []string{"", "/absolute", "assets/../etc", "assets/", "assets//x", "a b", "assets/..", "x/y/"}
	for _, k := range bad {
		if err := ValidateKey(k); err == nil {
			t.Errorf("key %q accepted", k)
		}
	}
}

func TestLocalPutGetDeleteStat(t *testing.T) {
	dir := t.TempDir()
	st, err := NewLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	data := []byte("hello blob")
	if err := st.Put(ctx, "assets/abc", bytes.NewReader(data), int64(len(data)), "text/plain"); err != nil {
		t.Fatal(err)
	}
	info, err := st.Stat(ctx, "assets/abc")
	if err != nil || info.Size != int64(len(data)) {
		t.Fatalf("stat info=%+v err=%v", info, err)
	}
	rc, err := st.Get(ctx, "assets/abc")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, data) {
		t.Fatalf("got %q", got)
	}
	if err := st.Put(ctx, "assets/short", bytes.NewReader([]byte("x")), 5, ""); err == nil {
		t.Fatal("expected size mismatch")
	}
	if err := st.Delete(ctx, "assets/abc"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Get(ctx, "assets/abc"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected not found, got %v", err)
	}
	if _, err := st.Get(ctx, "../escape"); err == nil {
		t.Fatal("expected invalid key rejection")
	}
}

func TestLocalMultipart(t *testing.T) {
	st, _ := NewLocal(t.TempDir())
	ctx := context.Background()
	key := "uploads/u1"
	uid, err := st.CreateMultipartUpload(ctx, key, "")
	if err != nil {
		t.Fatal(err)
	}
	etag1, err := st.UploadPart(ctx, key, uid, 1, strings.NewReader("hello "), 6)
	if err != nil {
		t.Fatal(err)
	}
	etag2, err := st.UploadPart(ctx, key, uid, 2, strings.NewReader("world"), 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteMultipartUpload(ctx, key, uid, []CompletedPart{
		{PartNumber: 2, ETag: etag2}, {PartNumber: 1, ETag: etag1},
	}); err != nil {
		t.Fatal(err)
	}
	rc, err := st.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "hello world" {
		t.Fatalf("got %q", b)
	}
	// Multipart temp dir is cleaned up.
	if _, err := os.Stat(filepath.Join(st.root, ".multipart", uid)); !os.IsNotExist(err) {
		t.Fatalf("multipart dir still exists: %v", err)
	}
}

func TestLocalAbortMultipart(t *testing.T) {
	st, _ := NewLocal(t.TempDir())
	ctx := context.Background()
	key := "uploads/u2"
	uid, err := st.CreateMultipartUpload(ctx, key, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UploadPart(ctx, key, uid, 1, strings.NewReader("x"), 1); err != nil {
		t.Fatal(err)
	}
	if err := st.AbortMultipartUpload(ctx, key, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Get(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected not found, got %v", err)
	}
}
