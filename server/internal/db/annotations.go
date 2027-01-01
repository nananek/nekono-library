package db

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nananek/nekono-library/server/internal/model"
)

var (
	ErrUnknownDevice = errors.New("unknown device")
	ErrPageNotFound  = errors.New("page not found")
	ErrOpConflict    = errors.New("op_id already used with a different operation")
)

func (s *Store) RegisterDevice(ctx context.Context, id, name string) (model.Device, bool, error) {
	var d model.Device
	var inserted bool
	err := s.pool.QueryRow(ctx, `INSERT INTO devices(id, name, last_seen) VALUES($1, $2, now())
		ON CONFLICT (id) DO UPDATE SET
			name = CASE WHEN EXCLUDED.name <> '' THEN EXCLUDED.name ELSE devices.name END,
			last_seen = now()
		RETURNING id, name, last_seen, (xmax = 0)`, id, name).
		Scan(&d.ID, &d.Name, &d.LastSeen, &inserted)
	return d, inserted, err
}

func (s *Store) ListDevices(ctx context.Context) ([]model.Device, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, last_seen FROM devices ORDER BY last_seen DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Device{}
	for rows.Next() {
		var d model.Device
		if err := rows.Scan(&d.ID, &d.Name, &d.LastSeen); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

type storedOp struct {
	cursor   int64
	bookID   string
	pageIdx  int
	elemID   string
	kind     string
	payload  []byte
	counter  int64
	hash     string
	deviceID string
}

func loadStoredOp(ctx context.Context, tx pgx.Tx, opID string) (storedOp, error) {
	var o storedOp
	err := tx.QueryRow(ctx, `SELECT cursor, book_id::text, page_idx, elem_id::text, kind, payload,
		counter, hash, device_id FROM ops WHERE op_id=$1::uuid`, opID).
		Scan(&o.cursor, &o.bookID, &o.pageIdx, &o.elemID, &o.kind, &o.payload,
			&o.counter, &o.hash, &o.deviceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, ErrNotFound
	}
	return o, err
}

func opMatches(o storedOp, bookID string, in model.OpInput) bool {
	if o.bookID != bookID || o.pageIdx != in.PageIdx || o.elemID != in.ElemID ||
		o.kind != in.Kind || o.counter != in.LWW.Counter || o.hash != in.LWW.Hash ||
		o.deviceID != in.DeviceID {
		return false
	}
	wantPayload := []byte(`{}`)
	if in.Kind == "upsert" {
		wantPayload = in.Element
	}
	return jsonSemanticEqual(o.payload, wantPayload)
}

func jsonSemanticEqual(a, b []byte) bool {
	var av, bv any
	if json.Unmarshal(a, &av) != nil || json.Unmarshal(b, &bv) != nil {
		return false
	}
	return reflect.DeepEqual(av, bv)
}

func imageAttachmentKey(op model.OpInput) string {
	if op.Kind != "upsert" || len(op.Element) == 0 {
		return ""
	}
	var el struct {
		Type       string `json:"type"`
		Attachment string `json:"attachment"`
	}
	if json.Unmarshal(op.Element, &el) != nil {
		return ""
	}
	if el.Type != "image" || el.Attachment == "" {
		return ""
	}
	return "assets/" + strings.ToLower(el.Attachment)
}

// AppendOps atomically validates idempotency and applies element-level LWW.
// Operations are always appended to ops even when they lose LWW; stale results
// report the current winner. The book row lock serializes writers per book.
func (s *Store) AppendOps(ctx context.Context, bookID string, ops []model.OpInput) ([]model.OpResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var lockedBook string
	err = tx.QueryRow(ctx, `SELECT id::text FROM books WHERE id=$1::uuid AND deleted_at IS NULL FOR UPDATE`, bookID).Scan(&lockedBook)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	assetKeySet := map[string]bool{}
	for _, op := range ops {
		if key := imageAttachmentKey(op); key != "" {
			assetKeySet[key] = true
		}
	}
	assetKeys := make([]string, 0, len(assetKeySet))
	for key := range assetKeySet {
		assetKeys = append(assetKeys, key)
	}
	sort.Strings(assetKeys)
	for _, key := range assetKeys {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
			return nil, err
		}
	}

	deviceSet := map[string]bool{}
	pageSet := map[int]bool{}
	for _, op := range ops {
		deviceSet[op.DeviceID] = true
		pageSet[op.PageIdx] = true
	}
	deviceIDs := make([]string, 0, len(deviceSet))
	for id := range deviceSet {
		deviceIDs = append(deviceIDs, id)
	}
	sort.Strings(deviceIDs)
	for _, id := range deviceIDs {
		tag, err := tx.Exec(ctx, `UPDATE devices SET last_seen=now() WHERE id=$1`, id)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 {
			return nil, ErrUnknownDevice
		}
	}
	for pageIdx := range pageSet {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pages WHERE book_id=$1::uuid AND idx=$2)`,
			bookID, pageIdx).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			return nil, ErrPageNotFound
		}
	}

	results := make([]model.OpResult, 0, len(ops))
	for _, op := range ops {
		existing, err := loadStoredOp(ctx, tx, op.OpID)
		if err == nil {
			if !opMatches(existing, bookID, op) {
				return nil, ErrOpConflict
			}
			results = append(results, model.OpResult{OpID: op.OpID, Cursor: existing.cursor, Status: "duplicate"})
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			return nil, err
		}

		payload := []byte(`{}`)
		if op.Kind == "upsert" {
			payload = op.Element
		}
		var cursor int64
		err = tx.QueryRow(ctx, `INSERT INTO ops(op_id, book_id, page_idx, elem_id, kind, payload, counter, hash, device_id)
			VALUES($1::uuid, $2::uuid, $3, $4::uuid, $5, $6, $7, $8, $9)
			ON CONFLICT (op_id) DO NOTHING RETURNING cursor`,
			op.OpID, bookID, op.PageIdx, op.ElemID, op.Kind, payload, op.LWW.Counter, op.LWW.Hash, op.DeviceID).
			Scan(&cursor)
		if errors.Is(err, pgx.ErrNoRows) {
			existing, loadErr := loadStoredOp(ctx, tx, op.OpID)
			if loadErr != nil {
				return nil, loadErr
			}
			if !opMatches(existing, bookID, op) {
				return nil, ErrOpConflict
			}
			results = append(results, model.OpResult{OpID: op.OpID, Cursor: existing.cursor, Status: "duplicate"})
			continue
		}
		if err != nil {
			return nil, err
		}

		var curKind string
		var curData []byte
		var curCounter int64
		var curHash, curDevice string
		var curDeleted bool
		err = tx.QueryRow(ctx, `SELECT kind, data, lww_counter, lww_hash, lww_device_id, deleted
			FROM elements WHERE book_id=$1::uuid AND page_idx=$2 AND elem_id=$3::uuid FOR UPDATE`,
			bookID, op.PageIdx, op.ElemID).
			Scan(&curKind, &curData, &curCounter, &curHash, &curDevice, &curDeleted)
		hasCurrent := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}

		wins := !hasCurrent || model.CompareLWW(op.LWW.Counter, op.LWW.Hash, op.DeviceID,
			curCounter, curHash, curDevice) > 0
		if wins {
			if op.Kind == "upsert" {
				if key := imageAttachmentKey(op); key != "" {
					var state string
					err := tx.QueryRow(ctx, `SELECT state FROM assets WHERE object_key=$1`, key).Scan(&state)
					if errors.Is(err, pgx.ErrNoRows) || (err == nil && state != "active") {
						return nil, ErrAssetNotFound
					}
					if err != nil {
						return nil, err
					}
				}
				var renderOrder int64
				if !hasCurrent || curDeleted {
					if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(render_order), 0) + 1
						FROM elements WHERE book_id=$1::uuid AND page_idx=$2`,
						bookID, op.PageIdx).Scan(&renderOrder); err != nil {
						return nil, err
					}
				}
				_, err = tx.Exec(ctx, `INSERT INTO elements(book_id, page_idx, elem_id, kind, data,
					lww_counter, lww_hash, lww_device_id, render_order, deleted, updated_at)
					VALUES($1::uuid, $2, $3::uuid, $4, $5, $6, $7, $8, $9, false, now())
					ON CONFLICT (book_id, page_idx, elem_id) DO UPDATE SET
						kind=EXCLUDED.kind, data=EXCLUDED.data, lww_counter=EXCLUDED.lww_counter,
						lww_hash=EXCLUDED.lww_hash, lww_device_id=EXCLUDED.lww_device_id,
						render_order=CASE WHEN elements.deleted THEN EXCLUDED.render_order ELSE elements.render_order END,
						deleted=false, updated_at=now()`,
					bookID, op.PageIdx, op.ElemID, op.ElementKind, op.Element,
					op.LWW.Counter, op.LWW.Hash, op.DeviceID, renderOrder)
			} else if hasCurrent {
				_, err = tx.Exec(ctx, `UPDATE elements SET data='{}'::jsonb, deleted=true,
					lww_counter=$4, lww_hash=$5, lww_device_id=$6, updated_at=now()
					WHERE book_id=$1::uuid AND page_idx=$2 AND elem_id=$3::uuid`,
					bookID, op.PageIdx, op.ElemID, op.LWW.Counter, op.LWW.Hash, op.DeviceID)
			} else {
				_, err = tx.Exec(ctx, `INSERT INTO elements(book_id, page_idx, elem_id, kind, data,
					lww_counter, lww_hash, lww_device_id, deleted, updated_at)
					VALUES($1::uuid, $2, $3::uuid, '', '{}'::jsonb, $4, $5, $6, true, now())`,
					bookID, op.PageIdx, op.ElemID, op.LWW.Counter, op.LWW.Hash, op.DeviceID)
			}
			if err != nil {
				return nil, err
			}
			results = append(results, model.OpResult{OpID: op.OpID, Cursor: cursor, Status: "applied"})
			continue
		}

		results = append(results, model.OpResult{
			OpID: op.OpID, Cursor: cursor, Status: "stale",
			Winner: &model.OpWinner{Counter: curCounter, Hash: curHash, DeviceID: curDevice, Deleted: curDeleted},
		})
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return results, nil
}

func (s *Store) LatestOpCursor(ctx context.Context, bookID string) (int64, error) {
	var cursor int64
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(MAX(cursor), 0) FROM ops WHERE book_id=$1::uuid`, bookID).Scan(&cursor)
	return cursor, err
}

// ListPageAnnotationState returns the live element snapshot for a page and the
// current LWW metadata for every element on that page, including tombstones.
func (s *Store) ListPageAnnotationState(ctx context.Context, bookID string, pageIdx int) ([]json.RawMessage, map[string]model.OpWinner, error) {
	rows, err := s.pool.Query(ctx, `SELECT elem_id::text, data, lww_counter, lww_hash, lww_device_id, deleted
		FROM elements WHERE book_id=$1::uuid AND page_idx=$2
		ORDER BY render_order ASC, updated_at ASC, elem_id ASC`, bookID, pageIdx)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	elements := []json.RawMessage{}
	lww := map[string]model.OpWinner{}
	for rows.Next() {
		var elemID string
		var data []byte
		var counter int64
		var hash, deviceID string
		var deleted bool
		if err := rows.Scan(&elemID, &data, &counter, &hash, &deviceID, &deleted); err != nil {
			return nil, nil, err
		}
		lww[elemID] = model.OpWinner{Counter: counter, Hash: hash, DeviceID: deviceID, Deleted: deleted}
		if deleted {
			continue
		}
		elements = append(elements, json.RawMessage(data))
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return elements, lww, nil
}

func (s *Store) ListChanges(ctx context.Context, bookID string, since int64, limit int) ([]model.ChangeOp, int64, bool, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM books WHERE id=$1::uuid AND deleted_at IS NULL)`, bookID).Scan(&exists); err != nil {
		return nil, 0, false, err
	}
	if !exists {
		return nil, 0, false, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `SELECT cursor, op_id::text, page_idx, elem_id::text, kind, payload,
		counter, hash, device_id, ts
		FROM ops WHERE book_id=$1::uuid AND cursor > $2 ORDER BY cursor ASC LIMIT $3`, bookID, since, limit+1)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	out := []model.ChangeOp{}
	for rows.Next() {
		var op model.ChangeOp
		var payload []byte
		if err := rows.Scan(&op.Cursor, &op.OpID, &op.PageIdx, &op.ElemID, &op.Kind, &payload,
			&op.LWW.Counter, &op.LWW.Hash, &op.DeviceID, &op.TS); err != nil {
			return nil, 0, false, err
		}
		if op.Kind == "upsert" {
			op.Element = append(json.RawMessage(nil), payload...)
		}
		out = append(out, op)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	hasMore := false
	if len(out) > limit {
		hasMore = true
		out = out[:limit]
	}
	next := since
	if len(out) > 0 {
		next = out[len(out)-1].Cursor
	}
	return out, next, hasMore, nil
}
