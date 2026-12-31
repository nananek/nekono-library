package api

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/model"
)

func setupAnnotationEnv(t *testing.T) (*testEnv, string, string) {
	t.Helper()
	e := newTestEnv(t)
	cookie := e.login(t)
	bookID := uuid.NewString()
	e.store.bookByID[bookID] = model.Book{ID: bookID, Title: "Annotated", SourceKind: "pdf", PageCount: 1}
	e.store.books = []model.Book{e.store.bookByID[bookID]}
	e.store.pages[bookID] = map[int]model.Page{0: {BookID: bookID, Idx: 0, WidthPt: 200, HeightPt: 300}}
	rr := e.request(t, "POST", "/api/v1/devices", map[string]any{"id": "device-a", "name": "iPad"}, cookie)
	if rr.Code != 201 {
		t.Fatalf("register device-a: %d %s", rr.Code, rr.Body.String())
	}
	return e, cookie, bookID
}

func strokeElement(id string, width float64, points ...[]float64) map[string]any {
	pts := make([]any, 0, len(points))
	for _, p := range points {
		pts = append(pts, p)
	}
	return map[string]any{
		"id": id, "type": "stroke", "tool": "pen",
		"color": []float64{0.1, 0.2, 0.3, 1.0}, "width": width, "points": pts,
	}
}

func upsertOp(opID, elemID, device string, counter int64, hash string, element any) map[string]any {
	return map[string]any{
		"op_id": opID, "page_idx": 1, "elem_id": elemID, "kind": "upsert",
		"element": element, "lww": map[string]any{"counter": counter, "hash": hash},
		"device_id": device,
	}
}

func deleteOp(opID, elemID, device string, counter int64, hash string) map[string]any {
	return map[string]any{
		"op_id": opID, "page_idx": 1, "elem_id": elemID, "kind": "delete",
		"lww": map[string]any{"counter": counter, "hash": hash}, "device_id": device,
	}
}

func resultList(t *testing.T, rr *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	if rr.Code != 200 {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	body := decodeBody(t, rr)
	raw, ok := body["results"].([]any)
	if !ok {
		t.Fatalf("missing results: %s", rr.Body.String())
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		out = append(out, item.(map[string]any))
	}
	return out
}

func pageElements(t *testing.T, e *testEnv, cookie, bookID string) []any {
	t.Helper()
	rr := e.request(t, "GET", "/api/v1/books/"+bookID+"/pages/1", nil, cookie)
	if rr.Code != 200 {
		t.Fatalf("get page: %d %s", rr.Code, rr.Body.String())
	}
	return decodeBody(t, rr)["elements"].([]any)
}

func TestDeviceRegistrationAndValidation(t *testing.T) {
	e := newTestEnv(t)
	bookID := uuid.NewString()
	rr := e.request(t, "POST", "/api/v1/devices", map[string]any{"id": "dev-1", "name": "iPad"}, "")
	if rr.Code != 401 {
		t.Fatalf("unauth register=%d", rr.Code)
	}
	cookie := e.login(t)
	rr = e.request(t, "POST", "/api/v1/devices", map[string]any{"id": "-bad", "name": "x"}, cookie)
	if rr.Code != 400 || decodeBody(t, rr)["error"].(map[string]any)["code"] != "invalid_device_id" {
		t.Fatalf("bad device id: %d %s", rr.Code, rr.Body.String())
	}
	rr = e.request(t, "POST", "/api/v1/devices", map[string]any{"id": "dev-1", "name": "iPad"}, cookie)
	if rr.Code != 201 || decodeBody(t, rr)["id"] != "dev-1" {
		t.Fatalf("register: %d %s", rr.Code, rr.Body.String())
	}
	rr = e.request(t, "POST", "/api/v1/devices", map[string]any{"id": "dev-1", "name": "iPad Pro"}, cookie)
	if rr.Code != 200 || decodeBody(t, rr)["name"] != "iPad Pro" {
		t.Fatalf("update register: %d %s", rr.Code, rr.Body.String())
	}
	rr = e.request(t, "GET", "/api/v1/devices", nil, cookie)
	if rr.Code != 200 || len(decodeBody(t, rr)["devices"].([]any)) != 1 {
		t.Fatalf("list devices: %d %s", rr.Code, rr.Body.String())
	}
	// Ops for an unregistered device are rejected.
	e.store.bookByID[bookID] = model.Book{ID: bookID, SourceKind: "pdf"}
	e.store.pages[bookID] = map[int]model.Page{0: {BookID: bookID, Idx: 0}}
	elemID := uuid.NewString()
	rr = e.request(t, "POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(uuid.NewString(), elemID, "unknown-device", 1, "h1", strokeElement(elemID, 2, []float64{0, 0})), cookie)
	if rr.Code != 400 || decodeBody(t, rr)["error"].(map[string]any)["code"] != "unknown_device" {
		t.Fatalf("unknown device: %d %s", rr.Code, rr.Body.String())
	}
}

func TestPostOpsIdempotencyLWWDeleteAndSnapshot(t *testing.T) {
	e, cookie, bookID := setupAnnotationEnv(t)
	elemID := uuid.NewString()
	opID := uuid.NewString()
	body := upsertOp(opID, elemID, "device-a", 1, "h1", strokeElement(elemID, 2.0, []float64{10, 20}, []float64{30, 40, 0.5}))
	rr := e.request(t, "POST", "/api/v1/books/"+bookID+"/ops", body, cookie)
	res := resultList(t, rr)
	if len(res) != 1 || res[0]["status"] != "applied" || res[0]["cursor"].(float64) <= 0 {
		t.Fatalf("first append: %s", rr.Body.String())
	}
	cursor := res[0]["cursor"].(float64)

	// A zero-based 0 page_idx is rejected: the public value is 1-based.
	zeroPage := upsertOp(uuid.NewString(), elemID, "device-a", 2, "h0", strokeElement(elemID, 2.0, []float64{0, 0}))
	zeroPage["page_idx"] = 0
	rr = e.request(t, "POST", "/api/v1/books/"+bookID+"/ops", zeroPage, cookie)
	if rr.Code != 400 || decodeBody(t, rr)["error"].(map[string]any)["code"] != "invalid_request" {
		t.Fatalf("page_idx=0 should be rejected: %d %s", rr.Code, rr.Body.String())
	}
	// Values whose zero-based index exceeds PostgreSQL int4 are rejected before storage.
	hugePage := upsertOp(uuid.NewString(), elemID, "device-a", 2, "hhuge", strokeElement(elemID, 2.0, []float64{0, 0}))
	hugePage["page_idx"] = 2147483649
	rr = e.request(t, "POST", "/api/v1/books/"+bookID+"/ops", hugePage, cookie)
	if rr.Code != 400 || decodeBody(t, rr)["error"].(map[string]any)["code"] != "invalid_request" {
		t.Fatalf("huge page_idx should be rejected: %d %s", rr.Code, rr.Body.String())
	}

	// Page snapshot comes from the current elements state and defaults pressure to 1.
	rr = e.request(t, "GET", "/api/v1/books/"+bookID+"/pages/1", nil, cookie)
	if rr.Code != 200 {
		t.Fatalf("get page: %d %s", rr.Code, rr.Body.String())
	}
	pageBody := decodeBody(t, rr)
	if pageBody["annotation_cursor"].(float64) != cursor {
		t.Fatalf("annotation_cursor=%v want %v", pageBody["annotation_cursor"], cursor)
	}
	lwwMap := pageBody["element_lww"].(map[string]any)
	elLWW := lwwMap[elemID].(map[string]any)
	if elLWW["counter"].(float64) != 1 || elLWW["hash"] != "h1" || elLWW["device_id"] != "device-a" || elLWW["deleted"] != false {
		t.Fatalf("element_lww=%v", lwwMap)
	}
	elems := pageBody["elements"].([]any)
	if len(elems) != 1 {
		t.Fatalf("elements=%v", elems)
	}
	el := elems[0].(map[string]any)
	if el["id"] != elemID || el["type"] != "stroke" {
		t.Fatalf("element=%v", el)
	}
	pts := el["points"].([]any)
	if pts[0].([]any)[2].(float64) != 1 {
		t.Fatalf("pressure default missing: %v", pts)
	}

	// Exact resend is idempotent and does not append a second op.
	rr = e.request(t, "POST", "/api/v1/books/"+bookID+"/ops", body, cookie)
	res = resultList(t, rr)
	if res[0]["status"] != "duplicate" || res[0]["cursor"].(float64) != cursor {
		t.Fatalf("duplicate=%v", res)
	}
	// Reusing op_id for a different operation is a conflict.
	rr = e.request(t, "POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(opID, elemID, "device-a", 2, "h1", strokeElement(elemID, 3.0, []float64{0, 0})), cookie)
	if rr.Code != 409 || decodeBody(t, rr)["error"].(map[string]any)["code"] != "op_conflict" {
		t.Fatalf("op conflict: %d %s", rr.Code, rr.Body.String())
	}

	// Newer op wins, stale op is recorded in the log but does not overwrite.
	elemID2 := uuid.NewString()
	rr = e.request(t, "POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(uuid.NewString(), elemID2, "device-a", 5, "b", strokeElement(elemID2, 9.0, []float64{0, 0})), cookie)
	if resultList(t, rr)[0]["status"] != "applied" {
		t.Fatal("newer op not applied")
	}
	// Same counter/hash, higher device_id wins.
	e.request(t, "POST", "/api/v1/devices", map[string]any{"id": "device-b", "name": "Android"}, cookie)
	rr = e.request(t, "POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(uuid.NewString(), elemID2, "device-b", 5, "b", strokeElement(elemID2, 11.0, []float64{0, 0})), cookie)
	if resultList(t, rr)[0]["status"] != "applied" {
		t.Fatal("device tie-break not applied")
	}
	rr = e.request(t, "POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(uuid.NewString(), elemID2, "device-a", 5, "c", strokeElement(elemID2, 12.0, []float64{0, 0})), cookie)
	if resultList(t, rr)[0]["status"] != "applied" {
		t.Fatalf("expected higher hash to win: %s", rr.Body.String())
	}
	rr = e.request(t, "POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(uuid.NewString(), elemID2, "device-a", 5, "b", strokeElement(elemID2, 13.0, []float64{0, 0})), cookie)
	res = resultList(t, rr)
	if res[0]["status"] != "stale" || res[0]["winner"].(map[string]any)["hash"] != "c" {
		t.Fatalf("expected stale with winner: %s", rr.Body.String())
	}

	// Delete wins and hides the element; a stale upsert cannot resurrect it.
	rr = e.request(t, "POST", "/api/v1/books/"+bookID+"/ops",
		deleteOp(uuid.NewString(), elemID, "device-a", 2, "h1"), cookie)
	if resultList(t, rr)[0]["status"] != "applied" {
		t.Fatal("delete not applied")
	}
	rr = e.request(t, "POST", "/api/v1/books/"+bookID+"/ops",
		upsertOp(uuid.NewString(), elemID, "device-a", 1, "z", strokeElement(elemID, 4.0, []float64{0, 0})), cookie)
	res = resultList(t, rr)
	if res[0]["status"] != "stale" || res[0]["winner"].(map[string]any)["deleted"] != true {
		t.Fatalf("stale after delete: %s", rr.Body.String())
	}
	elems = pageElements(t, e, cookie, bookID)
	if len(elems) != 1 || elems[0].(map[string]any)["id"] != elemID2 {
		t.Fatalf("deleted element still in snapshot: %v", elems)
	}
}

func TestPostOpsBatchValidationAndChangesCursor(t *testing.T) {
	e, cookie, bookID := setupAnnotationEnv(t)
	elemA := uuid.NewString()
	elemB := uuid.NewString()
	opA := uuid.NewString()
	opB := uuid.NewString()
	// Invalid element rejects the whole batch: valid op must not be appended.
	badElem := map[string]any{
		"id": elemB, "type": "stroke", "tool": "pen",
		"color": []float64{2, 0, 0, 1}, "width": 2, "points": [][]float64{{0, 0}},
	}
	rr := e.request(t, "POST", "/api/v1/books/"+bookID+"/ops", []any{
		upsertOp(opA, elemA, "device-a", 1, "h", strokeElement(elemA, 2, []float64{0, 0})),
		upsertOp(opB, elemB, "device-a", 1, "h", badElem),
	}, cookie)
	if rr.Code != 400 || decodeBody(t, rr)["error"].(map[string]any)["code"] != "invalid_element" {
		t.Fatalf("invalid element: %d %s", rr.Code, rr.Body.String())
	}
	if len(pageElements(t, e, cookie, bookID)) != 0 {
		t.Fatal("partial batch was applied")
	}
	rr = e.request(t, "GET", "/api/v1/books/"+bookID+"/changes?since=0", nil, cookie)
	if rr.Code != 200 || len(decodeBody(t, rr)["ops"].([]any)) != 0 {
		t.Fatalf("ops after rejected batch: %d %s", rr.Code, rr.Body.String())
	}

	// Append three ops (two upserts and one delete) and page through changes.
	rr = e.request(t, "POST", "/api/v1/books/"+bookID+"/ops", []any{
		upsertOp(opA, elemA, "device-a", 1, "h", strokeElement(elemA, 2, []float64{0, 0})),
		upsertOp(opB, elemB, "device-a", 2, "h", strokeElement(elemB, 2, []float64{1, 1})),
		deleteOp(uuid.NewString(), elemA, "device-a", 3, "h"),
	}, cookie)
	if res := resultList(t, rr); len(res) != 3 {
		t.Fatalf("batch results=%v", res)
	}
	rr = e.request(t, "GET", "/api/v1/books/"+bookID+"/changes?since=0&limit=2", nil, cookie)
	if rr.Code != 200 {
		t.Fatalf("changes page1: %d %s", rr.Code, rr.Body.String())
	}
	page1 := decodeBody(t, rr)
	ops1 := page1["ops"].([]any)
	if len(ops1) != 2 || page1["has_more"] != true || page1["next_cursor"].(float64) <= 0 {
		t.Fatalf("changes page1=%v", page1)
	}
	first := ops1[0].(map[string]any)
	if first["kind"] != "upsert" || first["element"] == nil || first["lww"].(map[string]any)["counter"].(float64) != 1 {
		t.Fatalf("change op shape=%v", first)
	}
	if first["page_idx"].(float64) != 1 {
		t.Fatalf("change op page_idx=%v want 1", first["page_idx"])
	}
	next := int64(page1["next_cursor"].(float64))
	rr = e.request(t, "GET", fmt.Sprintf("/api/v1/books/%s/changes?since=%d&limit=2", bookID, next), nil, cookie)
	page2 := decodeBody(t, rr)
	ops2 := page2["ops"].([]any)
	if len(ops2) != 1 || page2["has_more"] != false || ops2[0].(map[string]any)["kind"] != "delete" {
		t.Fatalf("changes page2=%v", page2)
	}
	if _, ok := ops2[0].(map[string]any)["element"]; ok {
		t.Fatalf("delete change should omit element: %v", ops2[0])
	}
	last := int64(page2["next_cursor"].(float64))
	rr = e.request(t, "GET", fmt.Sprintf("/api/v1/books/%s/changes?since=%d", bookID, last), nil, cookie)
	empty := decodeBody(t, rr)
	if len(empty["ops"].([]any)) != 0 || int64(empty["next_cursor"].(float64)) != last {
		t.Fatalf("changes empty=%v", empty)
	}
	rr = e.request(t, "GET", "/api/v1/books/"+bookID+"/changes?since=-1", nil, cookie)
	if rr.Code != 400 {
		t.Fatalf("invalid since status=%d", rr.Code)
	}
	rr = e.request(t, "GET", "/api/v1/books/"+uuid.NewString()+"/changes", nil, cookie)
	if rr.Code != 404 {
		t.Fatalf("missing book changes status=%d", rr.Code)
	}
}

func TestConcurrentOpsAPI(t *testing.T) {
	e, cookie, bookID := setupAnnotationEnv(t)
	elemID := uuid.NewString()
	const n = 20
	var wg sync.WaitGroup
	statuses := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body, _ := json.Marshal(upsertOp(uuid.NewString(), elemID, "device-a", int64(i+1), "h",
				strokeElement(elemID, float64(i+1), []float64{0, 0})))
			rr := e.request(t, "POST", "/api/v1/books/"+bookID+"/ops", body, cookie)
			if rr.Code != 200 {
				statuses <- fmt.Sprintf("http %d: %s", rr.Code, rr.Body.String())
				return
			}
			bodyMap := decodeBody(t, rr)
			statuses <- bodyMap["results"].([]any)[0].(map[string]any)["status"].(string)
		}(i)
	}
	wg.Wait()
	close(statuses)
	applied := 0
	for st := range statuses {
		if st == "applied" {
			applied++
		} else if st != "stale" {
			t.Fatalf("unexpected op result: %s", st)
		}
	}
	if applied < 1 {
		t.Fatalf("applied=%d want at least 1", applied)
	}
	elems := pageElements(t, e, cookie, bookID)
	if len(elems) != 1 || elems[0].(map[string]any)["width"].(float64) != float64(n) {
		t.Fatalf("winner element=%v", elems)
	}
	rr := e.request(t, "GET", "/api/v1/books/"+bookID+"/changes?since=0&limit=100", nil, cookie)
	if rr.Code != 200 || len(decodeBody(t, rr)["ops"].([]any)) != n {
		t.Fatalf("ops count after concurrency: %d %s", rr.Code, rr.Body.String())
	}
}
