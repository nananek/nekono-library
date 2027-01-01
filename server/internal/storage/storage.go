package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

var ErrNotFound = errors.New("blob not found")

type Info struct {
	Size    int64
	ModTime time.Time
	ETag    string
}

type CompletedPart struct {
	PartNumber int32
	ETag       string
}

type BlobStore interface {
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
	Stat(ctx context.Context, key string) (Info, error)
	CreateMultipartUpload(ctx context.Context, key, contentType string) (string, error)
	UploadPart(ctx context.Context, key, uploadID string, partNumber int32, r io.Reader, size int64) (string, error)
	CompleteMultipartUpload(ctx context.Context, key, uploadID string, parts []CompletedPart) error
	AbortMultipartUpload(ctx context.Context, key, uploadID string) error
}

var keyRe = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

func ValidateKey(key string) error {
	if key == "" || len(key) > 512 {
		return fmt.Errorf("invalid object key length")
	}
	if strings.HasSuffix(key, "/") || strings.HasPrefix(key, "/") || strings.Contains(key, "..") {
		return fmt.Errorf("invalid object key %q", key)
	}
	if !keyRe.MatchString(key) {
		return fmt.Errorf("invalid object key %q", key)
	}
	return nil
}

func AssetKey(sha string) string                   { return "assets/" + sha }
func ExportKey(jobID string) string                { return "exports/" + jobID + ".pdf" }
func UploadKey(uploadID string) string             { return "uploads/" + uploadID }
func UploadVersionKey(uploadID, ver string) string { return "uploads/" + uploadID + ".v-" + ver }
func UploadFinalKey(uploadID string) string        { return "uploads/" + uploadID + ".v-final" }

// IsMissingMultipartUpload reports whether an abort error means the
// multipart upload no longer exists, which is equivalent to a successful
// idempotent abort.
func IsMissingMultipartUpload(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNotFound) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "nosuchupload") || strings.Contains(msg, "no such upload") ||
		strings.Contains(msg, "notfound") || strings.Contains(msg, "not found") ||
		strings.Contains(msg, "nosuchkey") || strings.Contains(msg, "404")
}
