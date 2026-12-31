package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type Local struct {
	root string
}

func NewLocal(root string) (*Local, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	return &Local{root: root}, nil
}

func (l *Local) path(key string) (string, error) {
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	p := filepath.Join(l.root, filepath.FromSlash(key))
	rel, err := filepath.Rel(l.root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("invalid object key %q", key)
	}
	return p, nil
}

func (l *Local) Put(_ context.Context, key string, r io.Reader, size int64, _ string) error {
	p, err := l.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	n, err := io.Copy(tmp, r)
	if err != nil {
		tmp.Close()
		return err
	}
	if size >= 0 && n != size {
		tmp.Close()
		return fmt.Errorf("size mismatch: wrote %d, expected %d", n, size)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, p)
}

func (l *Local) Get(_ context.Context, key string) (io.ReadCloser, error) {
	p, err := l.path(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if os.IsNotExist(err) {
		return nil, ErrNotFound
	}
	return f, err
}

func (l *Local) Delete(_ context.Context, key string) error {
	p, err := l.path(key)
	if err != nil {
		return err
	}
	err = os.Remove(p)
	if os.IsNotExist(err) {
		return ErrNotFound
	}
	return err
}

func (l *Local) Stat(_ context.Context, key string) (Info, error) {
	p, err := l.path(key)
	if err != nil {
		return Info{}, err
	}
	st, err := os.Stat(p)
	if os.IsNotExist(err) {
		return Info{}, ErrNotFound
	}
	if err != nil {
		return Info{}, err
	}
	return Info{
		Size:    st.Size(),
		ModTime: st.ModTime(),
		ETag:    fmt.Sprintf(`"%x-%x"`, st.ModTime().UnixNano(), st.Size()),
	}, nil
}

type localMultipart struct {
	dir string
}

func (l *Local) CreateMultipartUpload(_ context.Context, key, _ string) (string, error) {
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b[:])
	dir := filepath.Join(l.root, ".multipart", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	meta := filepath.Join(dir, "key")
	if err := os.WriteFile(meta, []byte(key), 0o600); err != nil {
		return "", err
	}
	return id, nil
}

func (l *Local) partPath(uploadID string, part int32) string {
	return filepath.Join(l.root, ".multipart", uploadID, fmt.Sprintf("part-%05d", part))
}

func (l *Local) UploadPart(_ context.Context, _ string, uploadID string, partNumber int32, r io.Reader, size int64) (string, error) {
	if partNumber < 1 {
		return "", fmt.Errorf("invalid part number %d", partNumber)
	}
	p := l.partPath(uploadID, partNumber)
	if _, err := os.Stat(filepath.Dir(p)); err != nil {
		return "", fmt.Errorf("unknown multipart upload: %w", err)
	}
	f, err := os.Create(p)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(f, r)
	if err == nil && size >= 0 && n != size {
		err = fmt.Errorf("part size mismatch: wrote %d, expected %d", n, size)
	}
	if err != nil {
		f.Close()
		os.Remove(p)
		return "", err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", n), nil
}

func (l *Local) CompleteMultipartUpload(ctx context.Context, key, uploadID string, parts []CompletedPart) error {
	if _, err := l.path(key); err != nil {
		return err
	}
	dir := filepath.Join(l.root, ".multipart", uploadID)
	b, err := os.ReadFile(filepath.Join(dir, "key"))
	if err != nil {
		return fmt.Errorf("unknown multipart upload: %w", err)
	}
	if string(b) != key {
		return fmt.Errorf("multipart key mismatch")
	}
	sorted := append([]CompletedPart(nil), parts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].PartNumber < sorted[j].PartNumber })
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		for _, part := range sorted {
			f, err := os.Open(l.partPath(uploadID, part.PartNumber))
			if err != nil {
				pw.CloseWithError(err)
				return
			}
			_, err = io.Copy(pw, f)
			f.Close()
			if err != nil {
				pw.CloseWithError(err)
				return
			}
		}
	}()
	if err := l.Put(ctx, key, pr, -1, ""); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func (l *Local) AbortMultipartUpload(_ context.Context, _ string, uploadID string) error {
	return os.RemoveAll(filepath.Join(l.root, ".multipart", uploadID))
}

func (l *Local) Parts(uploadID string) ([]int32, error) {
	dir := filepath.Join(l.root, ".multipart", uploadID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []int32
	for _, e := range entries {
		if len(e.Name()) > 5 && e.Name()[:5] == "part-" {
			n, err := strconv.Atoi(e.Name()[5:])
			if err == nil {
				out = append(out, int32(n))
			}
		}
	}
	return out, nil
}

var _ BlobStore = (*Local)(nil)
