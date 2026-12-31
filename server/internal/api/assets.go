package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"strconv"
	"strings"

	_ "golang.org/x/image/webp"

	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/storage"
)

const (
	maxAssetSize   = 20 << 20
	maxAssetPixels = 50_000_000
)

func detectAssetImageType(data []byte) (contentType, format string, ok bool) {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte("\x89PNG\r\n\x1a\n")):
		return "image/png", "png", true
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return "image/jpeg", "jpeg", true
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp", "webp", true
	default:
		return "", "", false
	}
}

func validateAssetImage(data []byte) (contentType string, width, height int, err error) {
	ct, wantFormat, ok := detectAssetImageType(data)
	if !ok {
		return "", 0, 0, errors.New("unsupported_image")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || format != wantFormat {
		return "", 0, 0, errors.New("invalid_image")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxAssetPixels {
		return "", 0, 0, errors.New("invalid_image")
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil || format != wantFormat {
		return "", 0, 0, errors.New("invalid_image")
	}
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return "", 0, 0, errors.New("invalid_image")
	}
	return ct, b.Dx(), b.Dy(), nil
}

func (s *Server) handleUploadBookAsset(w http.ResponseWriter, r *http.Request, _ model.Session) {
	bookID := r.PathValue("id")
	if _, err := s.store.GetBook(r.Context(), bookID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "book not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAssetSize)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "asset_too_large", "image asset is too large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "failed to read image body")
		return
	}
	if len(data) == 0 {
		writeError(w, http.StatusBadRequest, "empty_asset", "image body is empty")
		return
	}
	ct, width, height, err := validateAssetImage(data)
	if err != nil {
		if err.Error() == "unsupported_image" {
			writeError(w, http.StatusUnsupportedMediaType, "unsupported_image", "image must be PNG, JPEG, or WebP")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_image", "image could not be decoded")
		return
	}
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	key := storage.AssetKey(sha)
	if _, err := s.blobs.Stat(r.Context(), key); errors.Is(err, storage.ErrNotFound) {
		if err := s.blobs.Put(r.Context(), key, bytes.NewReader(data), int64(len(data)), ct); err != nil {
			writeError(w, http.StatusInternalServerError, "storage_error", "failed to store image asset")
			return
		}
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"attachment":   sha,
		"width_px":     width,
		"height_px":    height,
		"content_type": ct,
	})
}

func (s *Server) handleGetBookAsset(w http.ResponseWriter, r *http.Request, _ model.Session) {
	bookID := r.PathValue("id")
	sha := strings.ToLower(r.PathValue("sha256"))
	if len(sha) != 64 {
		writeError(w, http.StatusBadRequest, "invalid_attachment", "attachment must be a sha256 hex digest")
		return
	}
	if _, err := hex.DecodeString(sha); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_attachment", "attachment must be a sha256 hex digest")
		return
	}
	if _, err := s.store.GetBook(r.Context(), bookID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "book not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	key := storage.AssetKey(sha)
	if _, err := s.blobs.Stat(r.Context(), key); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "asset not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	etag := `"` + sha + `"`
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	rc, err := s.blobs.Get(r.Context(), key)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "asset not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	ct, _, _, err := validateAssetImage(data)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "invalid_asset", "stored asset is not a supported image")
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(data)
}
