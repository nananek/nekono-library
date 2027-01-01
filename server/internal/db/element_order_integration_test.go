package db_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/importer"
	"github.com/nananek/nekono-library/server/internal/model"
)

func TestIntegrationElementRenderOrder(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	store, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	const (
		markerID = "dfaf6424-8c83-5c6b-9d27-361562adb955"
		textID   = "1ef87d1e-fa17-4c3a-baf7-5106c15e6525"
	)
	markerData := map[string]any{"id": markerID, "type": "stroke", "tool": "marker"}
	textData := map[string]any{"id": textID, "type": "text", "text": "サル"}
	parsed := &importer.ParsedBook{
		Title: "order", SourceKind: "goodnotes",
		Pages: []importer.ParsedPage{{Idx: 0, WidthPt: 100, HeightPt: 200, BgRef: map[string]any{"kind": "image", "object_key": "assets/bg"}}},
		Elements: []importer.ParsedElement{
			{PageIdx: 0, ElemID: markerID, Kind: "stroke", Data: markerData, LWWCounter: 1, LWWHash: "1"},
			{PageIdx: 0, ElemID: textID, Kind: "text", Data: textData, LWWCounter: 1, LWWHash: "1"},
		},
	}
	bookID, dup, err := store.PersistImportedBook(ctx, db.ImportBookInput{Filename: "order.goodnotes"}, parsed, "sha-"+uuid.NewString())
	if err != nil || dup {
		t.Fatalf("persist: id=%q dup=%v err=%v", bookID, dup, err)
	}
	defer store.Pool().Exec(context.Background(), `DELETE FROM books WHERE id=$1::uuid`, bookID)

	got, err := store.ListElements(ctx, bookID, 0)
	if err != nil {
		t.Fatalf("ListElements: %v", err)
	}
	if len(got) != 2 || !strings.Contains(string(got[0]), markerID) || !strings.Contains(string(got[1]), textID) {
		t.Fatalf("imported order marker->text not preserved: %s", got)
	}
	snapshot, _, err := store.ListPageAnnotationState(ctx, bookID, 0)
	if err != nil || len(snapshot) != 2 || !strings.Contains(string(snapshot[0]), markerID) || !strings.Contains(string(snapshot[1]), textID) {
		t.Fatalf("snapshot order marker->text not preserved: %s err=%v", snapshot, err)
	}

	const deviceID = "render-order-test"
	if _, _, err := store.RegisterDevice(ctx, deviceID, "test"); err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}
	newID := "00000000-0000-4000-8000-000000000001"
	ops := []model.OpInput{{
		OpID: uuid.NewString(), PageIdx: 0, ElemID: newID, Kind: "upsert",
		Element:     json.RawMessage(`{"id":"` + newID + `","type":"stroke","tool":"pen","color":[0,0,0,1],"width":1,"points":[[0,0],[1,1]]}`),
		ElementKind: "stroke", LWW: model.LWW{Counter: 1, Hash: "new"}, DeviceID: deviceID,
	}}
	res, err := store.AppendOps(ctx, bookID, ops)
	if err != nil || len(res) != 1 || res[0].Status != "applied" {
		t.Fatalf("AppendOps new: res=%+v err=%v", res, err)
	}
	got, err = store.ListElements(ctx, bookID, 0)
	if err != nil || len(got) != 3 || !strings.Contains(string(got[0]), markerID) ||
		!strings.Contains(string(got[1]), textID) || !strings.Contains(string(got[2]), newID) {
		t.Fatalf("new op should be topmost while preserving imported order: %s err=%v", got, err)
	}

	// Updating an existing element must keep its render order.
	updateText := []model.OpInput{{
		OpID: uuid.NewString(), PageIdx: 0, ElemID: textID, Kind: "upsert",
		Element:     json.RawMessage(`{"id":"` + textID + `","type":"text","text":"更新"}`),
		ElementKind: "text", LWW: model.LWW{Counter: 2, Hash: "upd"}, DeviceID: deviceID,
	}}
	res, err = store.AppendOps(ctx, bookID, updateText)
	if err != nil || len(res) != 1 || res[0].Status != "applied" {
		t.Fatalf("AppendOps update: res=%+v err=%v", res, err)
	}
	got, err = store.ListElements(ctx, bookID, 0)
	if err != nil || len(got) != 3 || !strings.Contains(string(got[0]), markerID) ||
		!strings.Contains(string(got[1]), textID) || !strings.Contains(string(got[2]), newID) {
		t.Fatalf("live update changed render order: %s err=%v", got, err)
	}
}
