package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/auth"
	"github.com/nananek/nekono-library/server/internal/config"
	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/importer"
)

func TestIntegrationAnnotationSyncAPI(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	blobs := integrationS3(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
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
	username := "annotation-it-owner"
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
	srv := New(Options{Config: cfg, Store: store, Auth: svc, Blobs: blobs})
	req := func(method, path string, body any) *httptest.ResponseRecorder {
		var payload []byte
		switch v := body.(type) {
		case nil:
		case []byte:
			payload = v
		default:
			payload, _ = json.Marshal(v)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(payload))
		r.Header.Set("Cookie", cookie)
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}

	// Preseed an element exactly like .goodnotes import does (empty lww_device_id).
	elemImported := uuid.NewString()
	bookID, _, err := store.PersistImportedBook(ctx, db.ImportBookInput{Filename: "notes.goodnotes"}, &importer.ParsedBook{
		Title: "Imported", SourceKind: "goodnotes",
		Pages: []importer.ParsedPage{{
			Idx: 0, WidthPt: 300, HeightPt: 400,
			BgRef: map[string]any{"kind": "image", "object_key": "assets/x", "width_px": 300, "height_px": 400},
		}},
		Elements: []importer.ParsedElement{{
			PageIdx: 0, ElemID: elemImported, Kind: "stroke",
			Data: map[string]any{
				"id": elemImported, "type": "stroke", "tool": "pen",
				"color": []float64{0.1, 0.1, 0.1, 1}, "width": 2.0,
				"points": [][]float64{{10, 20, 1}, {30, 40, 0.5}},
			},
			LWWCounter: 5, LWWHash: "import",
		}},
	}, "annotation-it-sha")
	if err != nil {
		t.Fatal(err)
	}

	// Device registration and validation.
	w := req("POST", "/api/v1/devices", map[string]any{"id": "device-a", "name": "iPad"})
	if w.Code != 201 {
		t.Fatalf("register device-a: %d %s", w.Code, w.Body.String())
	}
	w = req("POST", "/api/v1/devices", map[string]any{"id": "device-b", "name": "Android"})
	if w.Code != 201 {
		t.Fatalf("register device-b: %d %s", w.Code, w.Body.String())
	}
	w = req("POST", "/api/v1/devices", map[string]any{"id": "bad id", "name": "x"})
	if w.Code != 400 {
		t.Fatalf("invalid device id: %d %s", w.Code, w.Body.String())
	}
	elemA := uuid.NewString()
	op1 := upsertOp(uuid.NewString(), elemA, "device-a", 1, "h1", strokeElement(elemA, 2, []float64{10, 20}, []float64{30, 40, 0.5}))
	w = req("POST", "/api/v1/books/"+bookID+"/ops", upsertOp(uuid.NewString(), elemA, "missing-device", 1, "h1", strokeElement(elemA, 2, []float64{0, 0})))
	if w.Code != 400 {
		t.Fatalf("unknown device: %d %s", w.Code, w.Body.String())
	}
	// Invalid element is rejected and nothing is logged.
	bad := strokeElement(elemA, 2, []float64{0, 0})
	bad["color"] = []float64{2, 0, 0, 1}
	w = req("POST", "/api/v1/books/"+bookID+"/ops", upsertOp(uuid.NewString(), elemA, "device-a", 1, "h1", bad))
	if w.Code != 400 || decodeBody(t, w)["error"].(map[string]any)["code"] != "invalid_element" {
		t.Fatalf("invalid element: %d %s", w.Code, w.Body.String())
	}
	w = req("GET", "/api/v1/books/"+bookID+"/changes?since=0", nil)
	if len(decodeBody(t, w)["ops"].([]any)) != 0 {
		t.Fatalf("invalid op was appended: %s", w.Body.String())
	}

	// Apply, then idempotent resend.
	w = req("POST", "/api/v1/books/"+bookID+"/ops", op1)
	if resultList(t, w)[0]["status"] != "applied" {
		t.Fatalf("op1 not applied: %s", w.Body.String())
	}
	w = req("POST", "/api/v1/books/"+bookID+"/ops", op1)
	res := resultList(t, w)
	if res[0]["status"] != "duplicate" {
		t.Fatalf("resend not duplicate: %s", w.Body.String())
	}
	w = req("GET", "/api/v1/books/"+bookID+"/changes?since=0", nil)
	if len(decodeBody(t, w)["ops"].([]any)) != 1 {
		t.Fatalf("duplicate appended: %s", w.Body.String())
	}
	// Snapshot includes imported element and new element with normalized pressure.
	w = req("GET", "/api/v1/books/"+bookID+"/pages/1", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("get page status=%d body=%s", w.Code, w.Body.String())
	}
	page := decodeBody(t, w)
	rawElems, ok := page["elements"].([]any)
	if !ok {
		t.Fatalf("get page response missing elements: %s", w.Body.String())
	}
	elems := rawElems
	if len(elems) != 2 {
		t.Fatalf("snapshot elements=%v", elems)
	}
	foundA := false
	for _, raw := range elems {
		el := raw.(map[string]any)
		if el["id"] == elemA {
			foundA = true
			if el["points"].([]any)[0].([]any)[2].(float64) != 1 {
				t.Fatalf("pressure default missing: %v", el)
			}
		}
	}
	if !foundA {
		t.Fatalf("elemA missing from snapshot: %v", elems)
	}

	// LWW ordering: counter, then hash, then device_id; stale ops do not apply.
	w = req("POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(uuid.NewString(), elemA, "device-a", 2, "h2", strokeElement(elemA, 3, []float64{0, 0})))
	if resultList(t, w)[0]["status"] != "applied" {
		t.Fatalf("counter2 not applied: %s", w.Body.String())
	}
	w = req("POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(uuid.NewString(), elemA, "device-b", 1, "z", strokeElement(elemA, 4, []float64{0, 0})))
	res = resultList(t, w)
	if res[0]["status"] != "stale" || res[0]["winner"].(map[string]any)["counter"].(float64) != 2 {
		t.Fatalf("older counter should be stale: %s", w.Body.String())
	}
	w = req("POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(uuid.NewString(), elemA, "device-b", 2, "h2", strokeElement(elemA, 5, []float64{0, 0})))
	if resultList(t, w)[0]["status"] != "applied" {
		t.Fatalf("device tie-break not applied: %s", w.Body.String())
	}
	w = req("POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(uuid.NewString(), elemA, "device-a", 2, "h2", strokeElement(elemA, 6, []float64{0, 0})))
	if resultList(t, w)[0]["status"] != "stale" {
		t.Fatalf("lower device tie should be stale: %s", w.Body.String())
	}
	// Imported element (device_id '') loses to a device tie and wins on higher counter.
	w = req("POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(uuid.NewString(), elemImported, "device-a", 4, "import", strokeElement(elemImported, 7, []float64{0, 0})))
	if resultList(t, w)[0]["status"] != "stale" {
		t.Fatalf("imported counter5 should beat counter4: %s", w.Body.String())
	}
	w = req("POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(uuid.NewString(), elemImported, "device-a", 5, "import", strokeElement(elemImported, 8, []float64{0, 0})))
	if resultList(t, w)[0]["status"] != "applied" {
		t.Fatalf("device tie should beat imported empty device: %s", w.Body.String())
	}

	// Delete wins, hides from the snapshot, and blocks stale resurrection.
	w = req("POST", "/api/v1/books/"+bookID+"/ops", deleteOp(uuid.NewString(), elemA, "device-a", 3, "h3"))
	if resultList(t, w)[0]["status"] != "applied" {
		t.Fatalf("delete not applied: %s", w.Body.String())
	}
	w = req("POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(uuid.NewString(), elemA, "device-b", 2, "zz", strokeElement(elemA, 9, []float64{0, 0})))
	res = resultList(t, w)
	if res[0]["status"] != "stale" || res[0]["winner"].(map[string]any)["deleted"] != true {
		t.Fatalf("stale resurrection result: %s", w.Body.String())
	}
	w = req("GET", "/api/v1/books/"+bookID+"/pages/1", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("get page after delete status=%d body=%s", w.Code, w.Body.String())
	}
	afterDeleteRaw, ok := decodeBody(t, w)["elements"].([]any)
	if !ok {
		t.Fatalf("get page after delete missing elements: %s", w.Body.String())
	}
	for _, raw := range afterDeleteRaw {
		if raw.(map[string]any)["id"] == elemA {
			t.Fatalf("deleted element still in snapshot")
		}
	}
	// Batch with one invalid element is atomic.
	elemB := uuid.NewString()
	elemC := uuid.NewString()
	badElem := strokeElement(elemC, 2, []float64{0, 0})
	badElem["points"] = []any{[]float64{0, 0, 1.5}}
	w = req("POST", "/api/v1/books/"+bookID+"/ops", []any{
		upsertOp(uuid.NewString(), elemB, "device-a", 1, "h", strokeElement(elemB, 2, []float64{0, 0})),
		upsertOp(uuid.NewString(), elemC, "device-a", 1, "h", badElem),
	})
	if w.Code != 400 {
		t.Fatalf("batch invalid status=%d body=%s", w.Code, w.Body.String())
	}

	// Cursor diff pagination returns all appended ops, including stale ones, in order.
	var allOps []map[string]any
	since := int64(0)
	for {
		w = req("GET", fmt.Sprintf("/api/v1/books/%s/changes?since=%d&limit=2", bookID, since), nil)
		if w.Code != 200 {
			t.Fatalf("changes: %d %s", w.Code, w.Body.String())
		}
		body := decodeBody(t, w)
		chunk := body["ops"].([]any)
		for _, raw := range chunk {
			allOps = append(allOps, raw.(map[string]any))
		}
		next := int64(body["next_cursor"].(float64))
		if next < since {
			t.Fatalf("cursor went backwards: %d -> %d", since, next)
		}
		since = next
		if body["has_more"] != true {
			break
		}
	}
	if len(allOps) != 9 {
		t.Fatalf("expected 9 ops before concurrency, got %d: %v", len(allOps), allOps)
	}
	for i := 1; i < len(allOps); i++ {
		if allOps[i]["cursor"].(float64) <= allOps[i-1]["cursor"].(float64) {
			t.Fatalf("ops not ordered by cursor: %v", allOps)
		}
	}
	lastOp := allOps[len(allOps)-1]
	if lastOp["kind"] != "upsert" || lastOp["element"] == nil {
		t.Fatalf("last op shape=%v", lastOp)
	}
	w = req("GET", fmt.Sprintf("/api/v1/books/%s/changes?since=%d", bookID, since), nil)
	if body := decodeBody(t, w); len(body["ops"].([]any)) != 0 || int64(body["next_cursor"].(float64)) != since {
		t.Fatalf("empty changes page=%v", body)
	}

	// Concurrent appends on the same element serialize; final state is max counter.
	elemD := uuid.NewString()
	const n = 12
	var wg sync.WaitGroup
	statuses := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			op := upsertOp(uuid.NewString(), elemD, "device-a", int64(i+1), "h",
				strokeElement(elemD, float64(i+1), []float64{0, 0}))
			ww := req("POST", "/api/v1/books/"+bookID+"/ops", op)
			if ww.Code != 200 {
				statuses <- fmt.Sprintf("http %d: %s", ww.Code, ww.Body.String())
				return
			}
			rr := decodeBody(t, ww)["results"].([]any)[0].(map[string]any)
			statuses <- rr["status"].(string)
		}(i)
	}
	wg.Wait()
	close(statuses)
	applied := 0
	for st := range statuses {
		switch st {
		case "applied":
			applied++
		case "stale":
		default:
			t.Fatalf("concurrent op result: %s", st)
		}
	}
	if applied < 1 {
		t.Fatalf("no concurrent op applied")
	}
	w = req("GET", "/api/v1/books/"+bookID+"/pages/1", nil)
	foundD := false
	for _, raw := range decodeBody(t, w)["elements"].([]any) {
		el := raw.(map[string]any)
		if el["id"] == elemD {
			foundD = true
			if el["width"].(float64) != float64(n) {
				t.Fatalf("concurrent winner width=%v want %d", el["width"], n)
			}
		}
	}
	if !foundD {
		t.Fatal("concurrent element missing")
	}
	w = req("GET", fmt.Sprintf("/api/v1/books/%s/changes?since=%d&limit=100", bookID, since), nil)
	concurrentOps := decodeBody(t, w)["ops"].([]any)
	if got := len(concurrentOps); got != n {
		t.Fatalf("concurrent op count=%d want %d", got, n)
	}
	since = int64(concurrentOps[len(concurrentOps)-1].(map[string]any)["cursor"].(float64))
	// Concurrent resend of one op_id records only once.
	sameOp := upsertOp(uuid.NewString(), elemB, "device-a", 1, "same", strokeElement(elemB, 2, []float64{0, 0}))
	var wg2 sync.WaitGroup
	sameStatuses := make(chan string, 8)
	for i := 0; i < 8; i++ {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			ww := req("POST", "/api/v1/books/"+bookID+"/ops", sameOp)
			if ww.Code != 200 {
				sameStatuses <- fmt.Sprintf("http %d: %s", ww.Code, ww.Body.String())
				return
			}
			sameStatuses <- decodeBody(t, ww)["results"].([]any)[0].(map[string]any)["status"].(string)
		}()
	}
	wg2.Wait()
	close(sameStatuses)
	sameApplied, sameDuplicate := 0, 0
	for st := range sameStatuses {
		switch st {
		case "applied":
			sameApplied++
		case "duplicate":
			sameDuplicate++
		default:
			t.Fatalf("concurrent duplicate result: %s", st)
		}
	}
	if sameApplied != 1 || sameDuplicate != 7 {
		t.Fatalf("concurrent idempotency applied=%d duplicate=%d", sameApplied, sameDuplicate)
	}
	w = req("GET", fmt.Sprintf("/api/v1/books/%s/changes?since=%d&limit=100", bookID, since), nil)
	if got := len(decodeBody(t, w)["ops"].([]any)); got != 1 {
		t.Fatalf("concurrent duplicate op count=%d want 1", got)
	}
}
