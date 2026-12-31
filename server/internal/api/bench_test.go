package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/storage"
)

func TestBenchPayloadEndpoint(t *testing.T) {
	e := newTestEnv(t)

	rr := e.request(t, "GET", "/api/v1/bench/payload?bytes=1048576", nil, "")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d want 401", rr.Code)
	}

	cookie := e.login(t)
	rr = e.request(t, "GET", "/api/v1/bench/payload?bytes=1048576", nil, cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("bench status=%d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("content-type=%q", got)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cache-control=%q", got)
	}
	if got := rr.Header().Get("Content-Length"); got != "1048576" {
		t.Fatalf("content-length=%q", got)
	}
	if got := rr.Header().Get("ETag"); got != "" {
		t.Fatalf("etag must be absent, got %q", got)
	}
	body := rr.Body.Bytes()
	if len(body) != 1<<20 {
		t.Fatalf("body length=%d want %d", len(body), 1<<20)
	}
	if bytes.Equal(body[:256], body[256:512]) || bytes.Count(body[:1024], []byte{0}) > 512 {
		t.Fatal("payload does not look like pseudo-random data")
	}

	rr = e.request(t, "GET", "/api/v1/bench/payload", nil, cookie)
	if rr.Code != http.StatusOK || rr.Body.Len() != 1<<20 {
		t.Fatalf("default bench status=%d len=%d", rr.Code, rr.Body.Len())
	}

	rr = e.request(t, "GET", "/api/v1/bench/payload?bytes=16777216", nil, cookie)
	if rr.Code != http.StatusOK || rr.Body.Len() != 4<<20 {
		t.Fatalf("max bench status=%d len=%d want %d", rr.Code, rr.Body.Len(), 4<<20)
	}

	for _, raw := range []string{"0", "-1", "abc"} {
		rr = e.request(t, "GET", "/api/v1/bench/payload?bytes="+raw, nil, cookie)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("bytes=%s status=%d want 400 body=%s", raw, rr.Code, rr.Body.String())
		}
	}
}

func TestRenderImageJPEGHonorsCancellation(t *testing.T) {
	data := testJPEG(t, 64, 64)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := renderImageJPEG(ctx, data, 1600); err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("renderImageJPEG canceled err=%v", err)
	}
}

type cancelOnGetBlobStore struct {
	storage.BlobStore
	cancel context.CancelFunc
}

func (s *cancelOnGetBlobStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	s.cancel()
	return s.BlobStore.Get(ctx, key)
}

func TestPageImageCanceledRequestDoesNotWriteCache(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	bookID := uuid.NewString()
	e.store.bookByID[bookID] = model.Book{ID: bookID, Title: "Cancel", SourceKind: "images", PageCount: 1}
	e.store.pages[bookID] = map[int]model.Page{
		0: {BookID: bookID, Idx: 0, WidthPt: 300, HeightPt: 200, BgRef: json.RawMessage(`{"kind":"image","object_key":"assets/cancel"}`)},
	}
	imgData := testJPEG(t, 160, 120)
	if err := e.blobs.Put(context.Background(), "assets/cancel", bytes.NewReader(imgData), int64(len(imgData)), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.srv.blobs = &cancelOnGetBlobStore{BlobStore: e.blobs, cancel: cancel}
	req := httptest.NewRequest("GET", "/api/v1/books/"+bookID+"/pages/1/image?w=1600", nil).WithContext(ctx)
	req.Header.Set("Cookie", cookie)
	rr := httptest.NewRecorder()
	e.srv.ServeHTTP(rr, req)
	cachePath := filepath.Join(e.srv.cfg.CacheDir, "pages", "cancel_img_w1600.jpg")
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Fatalf("canceled request wrote cache file: err=%v", err)
	}
}

func TestPageImageCanceledWaiterSkipsQueuedRender(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	bookID := uuid.NewString()
	e.store.bookByID[bookID] = model.Book{ID: bookID, Title: "Queue", SourceKind: "images", PageCount: 1}
	e.store.pages[bookID] = map[int]model.Page{
		0: {BookID: bookID, Idx: 0, WidthPt: 300, HeightPt: 200, BgRef: json.RawMessage(`{"kind":"image","object_key":"assets/queue"}`)},
	}
	imgData := testJPEG(t, 1600, 1200)
	if err := e.blobs.Put(context.Background(), "assets/queue", bytes.NewReader(imgData), int64(len(imgData)), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	e.srv.pageRenderSem = make(chan struct{}, 1)
	firstStarted := make(chan struct{})
	unblockFirst := make(chan struct{})
	var renderCalls atomic.Int32
	e.srv.renderPageData = func(ctx context.Context, data []byte, width int) ([]byte, error) {
		if renderCalls.Add(1) == 1 {
			close(firstStarted)
			select {
			case <-unblockFirst:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return renderImageJPEG(ctx, data, width)
	}

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest("GET", "/api/v1/books/"+bookID+"/pages/1/image?w=1600", nil)
		req.Header.Set("Cookie", cookie)
		rr := httptest.NewRecorder()
		e.srv.ServeHTTP(rr, req)
		firstDone <- rr
	}()
	select {
	case <-firstStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("first render did not start")
	}

	ctx, cancel := context.WithCancel(context.Background())
	secondDone := make(chan struct{}, 1)
	go func() {
		req := httptest.NewRequest("GET", "/api/v1/books/"+bookID+"/pages/1/image?w=450", nil).WithContext(ctx)
		req.Header.Set("Cookie", cookie)
		rr := httptest.NewRecorder()
		e.srv.ServeHTTP(rr, req)
		secondDone <- struct{}{}
	}()
	time.Sleep(100 * time.Millisecond)
	select {
	case <-secondDone:
		t.Fatal("queued request returned before its slot was available")
	default:
	}
	cancel()
	select {
	case <-secondDone:
	case <-time.After(2 * time.Second):
		t.Fatal("canceled queued request did not return")
	}
	if got := renderCalls.Load(); got != 1 {
		t.Fatalf("canceled queued request called render: calls=%d", got)
	}
	if _, err := os.Stat(filepath.Join(e.srv.cfg.CacheDir, "pages", "queue_img_w450.jpg")); !os.IsNotExist(err) {
		t.Fatalf("canceled queued request wrote cache file: err=%v", err)
	}

	close(unblockFirst)
	select {
	case rr := <-firstDone:
		if rr.Code != http.StatusOK {
			t.Fatalf("first render status=%d body=%s", rr.Code, rr.Body.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first render did not finish")
	}
	if got := renderCalls.Load(); got != 1 {
		t.Fatalf("unexpected render calls=%d", got)
	}
}
