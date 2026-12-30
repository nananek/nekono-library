package api

import (
	"net/http"
	"strconv"

	"github.com/nananek/nekono-library/server/internal/model"
)

const (
	defaultBenchPayloadBytes = 1 << 20
	maxBenchPayloadBytes     = 4 << 20
)

var benchPayload = makeBenchPayload(maxBenchPayloadBytes)

func makeBenchPayload(n int) []byte {
	b := make([]byte, n)
	state := uint64(0x9e3779b97f4a7c15)
	for i := range b {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		b[i] = byte(state >> 24)
	}
	return b
}

func (s *Server) handleBenchPayload(w http.ResponseWriter, r *http.Request, _ model.Session) {
	size := defaultBenchPayloadBytes
	if raw := r.URL.Query().Get("bytes"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_request", "bytes must be a positive integer")
			return
		}
		size = n
	}
	if size > maxBenchPayloadBytes {
		size = maxBenchPayloadBytes
	}
	if r.Context().Err() != nil {
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(size))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(benchPayload[:size])
}
