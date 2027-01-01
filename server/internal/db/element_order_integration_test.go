package db_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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
	lockConn, err := store.Pool().Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire lock conn: %v", err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock(4242424242)`); err != nil {
		t.Fatalf("advisory lock: %v", err)
	}
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)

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

func TestIntegrationMigration006BackfillsLegacyRenderOrder(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	adminCfg := cfg.Copy()
	adminCfg.Database = "postgres"
	admin, err := pgx.ConnectConfig(ctx, adminCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)

	dbName := "mig006_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	if _, err := admin.Exec(ctx, `DROP DATABASE IF EXISTS `+dbName+` WITH (FORCE)`); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+dbName); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+dbName+` WITH (FORCE)`)

	caseCfg := cfg.Copy()
	caseCfg.Database = dbName
	conn, err := pgx.ConnectConfig(ctx, caseCfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"migrations/001_init.sql",
		"migrations/002_annotation_sync.sql",
		"migrations/003_book_assets.sql",
		"migrations/004_asset_lifecycle.sql",
		"migrations/005_upload_lifecycle.sql",
	} {
		sqlBytes, readErr := os.ReadFile(name)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if _, execErr := conn.Exec(ctx, string(sqlBytes)); execErr != nil {
			t.Fatalf("apply %s: %v", name, execErr)
		}
	}
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name text PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO schema_migrations(name) VALUES
		('migrations/001_init.sql'), ('migrations/002_annotation_sync.sql'),
		('migrations/003_book_assets.sql'), ('migrations/004_asset_lifecycle.sql'),
		('migrations/005_upload_lifecycle.sql')`); err != nil {
		t.Fatal(err)
	}

	const (
		markerID = "dfaf6424-8c83-5c6b-9d27-361562adb955"
		textID   = "1ef87d1e-fa17-4c3a-baf7-5106c15e6525"
	)
	bookID := uuid.NewString()
	if _, err := conn.Exec(ctx, `INSERT INTO books(id, title, source_kind, sha256, page_count)
		VALUES($1::uuid, 'legacy order', 'goodnotes', $2, 1)`, bookID, "sha-"+uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO pages(book_id, idx, width_pt, height_pt, bg_ref)
		VALUES($1::uuid, 0, 100, 200, '{"kind":"image","object_key":"assets/bg"}'::jsonb)`, bookID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO elements(book_id, page_idx, elem_id, kind, data, lww_counter, lww_hash, deleted, updated_at)
		VALUES
		($1::uuid, 0, $2::uuid, 'stroke', '{"id":"`+markerID+`","type":"stroke"}', 1, '1', false, '2026-01-01 00:00:00+00'),
		($1::uuid, 0, $3::uuid, 'text', '{"id":"`+textID+`","type":"text"}', 1, '1', false, '2026-01-01 00:00:01+00')`,
		bookID, markerID, textID); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}

	store, err := db.Open(ctx, replaceDBName(dsn, dbName))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	rows, err := store.Pool().Query(ctx, `SELECT elem_id::text, render_order FROM elements
		WHERE book_id=$1::uuid AND page_idx=0 ORDER BY render_order`, bookID)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	var orders []int64
	for rows.Next() {
		var id string
		var order int64
		if err := rows.Scan(&id, &order); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		orders = append(orders, order)
	}
	rows.Close()
	if len(ids) != 2 || ids[0] != markerID || ids[1] != textID || orders[0] != 1 || orders[1] != 2 {
		t.Fatalf("backfilled ids=%v orders=%v want marker=1 text=2", ids, orders)
	}

	dev := "mig006-device-" + uuid.NewString()
	if _, _, err := store.RegisterDevice(ctx, dev, "mig006"); err != nil {
		t.Fatal(err)
	}
	updateMarker := []model.OpInput{{
		OpID: uuid.NewString(), PageIdx: 0, ElemID: markerID, Kind: "upsert",
		Element:     json.RawMessage(`{"id":"` + markerID + `","type":"stroke","tool":"marker","width":2}`),
		ElementKind: "stroke", LWW: model.LWW{Counter: 5, Hash: "upd"}, DeviceID: dev,
	}}
	if _, err := store.AppendOps(ctx, bookID, updateMarker); err != nil {
		t.Fatal(err)
	}
	got, err := store.ListElements(ctx, bookID, 0)
	if err != nil || len(got) != 2 || !strings.Contains(string(got[0]), markerID) || !strings.Contains(string(got[1]), textID) {
		t.Fatalf("legacy row update changed order after migration: %s err=%v", got, err)
	}

	newID := "00000000-0000-4000-8000-000000000099"
	newOp := []model.OpInput{{
		OpID: uuid.NewString(), PageIdx: 0, ElemID: newID, Kind: "upsert",
		Element:     json.RawMessage(`{"id":"` + newID + `","type":"stroke"}`),
		ElementKind: "stroke", LWW: model.LWW{Counter: 1, Hash: "new"}, DeviceID: dev,
	}}
	if _, err := store.AppendOps(ctx, bookID, newOp); err != nil {
		t.Fatal(err)
	}
	got, err = store.ListElements(ctx, bookID, 0)
	if err != nil || len(got) != 3 || !strings.Contains(string(got[2]), newID) {
		t.Fatalf("new element not topmost after migration: %s err=%v", got, err)
	}
	readdText := []model.OpInput{
		{OpID: uuid.NewString(), PageIdx: 0, ElemID: textID, Kind: "delete",
			LWW: model.LWW{Counter: 6, Hash: "del"}, DeviceID: dev},
		{OpID: uuid.NewString(), PageIdx: 0, ElemID: textID, Kind: "upsert",
			Element:     json.RawMessage(`{"id":"` + textID + `","type":"text","text":"再追加"}`),
			ElementKind: "text", LWW: model.LWW{Counter: 7, Hash: "readd"}, DeviceID: dev},
	}
	if _, err := store.AppendOps(ctx, bookID, readdText); err != nil {
		t.Fatal(err)
	}
	got, err = store.ListElements(ctx, bookID, 0)
	if err != nil || len(got) != 3 || !strings.Contains(string(got[2]), textID) {
		t.Fatalf("re-added element not topmost after migration: %s err=%v", got, err)
	}
}
