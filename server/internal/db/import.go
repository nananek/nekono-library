package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nananek/nekono-library/server/internal/importer"
	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/search"
	"github.com/nananek/nekono-library/server/internal/storage"
	"github.com/nananek/nekono-library/server/internal/textsanitize"
)

type ImportBookInput struct {
	Title         string
	Author        string
	FolderID      string
	FolderPath    string
	Tags          []string
	Filename      string
	ReservationID string
	VerifyAsset   func(context.Context, string) error
}

func (s *Store) PersistImportedBook(ctx context.Context, input ImportBookInput, parsed *importer.ParsedBook, sha string) (bookID string, duplicate bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback(ctx)

	var existing string
	err = tx.QueryRow(ctx, `SELECT id::text FROM books WHERE sha256=$1 AND deleted_at IS NULL`, sha).Scan(&existing)
	if err == nil {
		if input.ReservationID != "" {
			if _, err := tx.Exec(ctx, `DELETE FROM asset_reservations WHERE owner_id=$1`, input.ReservationID); err != nil {
				return "", false, err
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return "", false, err
		}
		return existing, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, err
	}
	if len(parsed.Pages) == 0 {
		return "", false, errors.New("imported book has no pages")
	}
	folderID := strings.TrimSpace(textsanitize.String(input.FolderID))
	if folderID == "" {
		path := textsanitize.String(input.FolderPath)
		if path == "" {
			path = textsanitize.String(parsed.Folder)
		}
		if strings.TrimSpace(path) != "" {
			fid, err := getOrCreateFolderPathTx(ctx, tx, path)
			if err != nil {
				return "", false, err
			}
			if fid != nil {
				folderID = *fid
			}
		}
	}
	var folderVal *string
	if folderID != "" {
		folderVal = &folderID
	}
	title := strings.TrimSpace(textsanitize.String(input.Title))
	if title == "" {
		title = strings.TrimSpace(textsanitize.String(parsed.Title))
	}
	if title == "" {
		base := filepath.Base(textsanitize.String(input.Filename))
		title = strings.TrimSuffix(base, filepath.Ext(base))
	}
	if strings.TrimSpace(title) == "" {
		title = "Untitled"
	}
	author := strings.TrimSpace(textsanitize.String(input.Author))
	if author == "" {
		author = textsanitize.String(parsed.Author)
	}
	bookID = uuid.NewString()
	meta := parsed.Meta
	if meta == nil {
		meta = map[string]any{}
	}
	metaJSON, _ := json.Marshal(textsanitize.Value(meta))
	lang := textsanitize.String(parsed.Lang)
	_, err = tx.Exec(ctx, `INSERT INTO books(id, title, author, folder_id, source_kind, sha256, page_count, cover_path, lang, meta)
		VALUES($1::uuid, $2, $3, $4::uuid, $5, $6, $7, $8, $9, $10)`,
		bookID, title, author, folderVal, parsed.SourceKind, sha, len(parsed.Pages), parsed.CoverKey, lang, metaJSON)
	if err != nil {
		return "", false, err
	}
	textSource := "pdf"
	if parsed.SourceKind == "images" {
		textSource = "ocr"
	} else if parsed.SourceKind == "goodnotes" {
		textSource = "goodnotes"
	}
	for _, p := range parsed.Pages {
		bg, _ := json.Marshal(textsanitize.Value(p.BgRef))
		if len(bg) == 0 || string(bg) == "null" {
			bg = []byte("{}")
		}
		words := p.Words
		if words == nil {
			words = []model.Word{}
		}
		wordsJSON, _ := json.Marshal(words)
		text := textsanitize.String(p.Text)
		searchText := search.Normalize(text)
		_, err = tx.Exec(ctx, `INSERT INTO pages(book_id, idx, width_pt, height_pt, bg_ref, text, search_text, text_source, text_revision, words)
			VALUES($1::uuid, $2, $3, $4, $5, $6, $7, $8, 1, $9)`,
			bookID, p.Idx, p.WidthPt, p.HeightPt, bg, text, searchText, textSource, wordsJSON)
		if err != nil {
			return "", false, fmt.Errorf("insert page %d: %w", p.Idx, err)
		}
		_, err = tx.Exec(ctx, `INSERT INTO page_text_revisions(book_id, page_idx, revision, text, search_text, words, source, created_by)
			VALUES($1::uuid, $2, 1, $3, $4, $5, $6, 'import')`,
			bookID, p.Idx, text, searchText, wordsJSON, textSource)
		if err != nil {
			return "", false, err
		}
	}
	if err := insertOutlineTx(ctx, tx, bookID, parsed.Outline, nil, "0000"); err != nil {
		return "", false, err
	}
	pageRenderOrder := map[int]int64{}
	for _, el := range parsed.Elements {
		if el.ElemID == "" {
			continue
		}
		data, _ := json.Marshal(textsanitize.Value(el.Data))
		if len(data) == 0 || string(data) == "null" {
			data = []byte("{}")
		}
		pageRenderOrder[el.PageIdx]++
		if _, err := tx.Exec(ctx, `INSERT INTO elements(book_id, page_idx, elem_id, kind, data, lww_counter, lww_hash, render_order, deleted, updated_at)
			VALUES($1::uuid, $2, $3::uuid, $4, $5, $6, $7, $8, false, now())
			ON CONFLICT (book_id, page_idx, elem_id) DO UPDATE SET kind=EXCLUDED.kind, data=EXCLUDED.data,
			lww_counter=EXCLUDED.lww_counter, lww_hash=EXCLUDED.lww_hash, render_order=EXCLUDED.render_order,
			deleted=false, updated_at=now()`,
			bookID, el.PageIdx, el.ElemID, el.Kind, data, int64(el.LWWCounter), el.LWWHash, pageRenderOrder[el.PageIdx]); err != nil {
			return "", false, fmt.Errorf("insert element %s: %w", el.ElemID, err)
		}
	}
	allTags := append([]string{}, input.Tags...)
	allTags = append(allTags, parsed.Tags...)
	seen := map[string]bool{}
	for _, raw := range allTags {
		name := strings.TrimSpace(textsanitize.String(raw))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		var tid string
		err := tx.QueryRow(ctx, `SELECT id::text FROM tags WHERE name=$1`, name).Scan(&tid)
		if errors.Is(err, pgx.ErrNoRows) {
			tid = uuid.NewString()
			_, err = tx.Exec(ctx, `INSERT INTO tags(id, name) VALUES($1::uuid, $2)`, tid, name)
		}
		if err != nil {
			return "", false, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO book_tags(book_id, tag_id) VALUES($1::uuid, $2::uuid) ON CONFLICT DO NOTHING`, bookID, tid); err != nil {
			return "", false, err
		}
	}
	assetKeys := map[string]struct{}{}
	addAssetKey := func(key string) {
		key = textsanitize.String(key)
		if key != "" && storage.ValidateKey(key) == nil {
			assetKeys[key] = struct{}{}
		}
	}
	addAssetKey(parsed.CoverKey)
	for _, p := range parsed.Pages {
		addAssetKey(objectKeyFromValue(textsanitize.Value(p.BgRef)))
	}
	for _, el := range parsed.Elements {
		addAssetKey(attachmentKeyFromValue(textsanitize.Value(el.Data)))
	}
	sortedKeys := make([]string, 0, len(assetKeys))
	for key := range assetKeys {
		sortedKeys = append(sortedKeys, key)
	}
	sort.Strings(sortedKeys)
	for _, key := range sortedKeys {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
			return "", false, err
		}
		if input.VerifyAsset != nil {
			if err := input.VerifyAsset(ctx, key); err != nil {
				return "", false, err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO assets(object_key, state) VALUES($1, 'active')
			ON CONFLICT (object_key) DO UPDATE SET state='active', updated_at=now()`, key); err != nil {
			return "", false, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO book_assets(book_id, object_key) VALUES($1::uuid, $2)
			ON CONFLICT DO NOTHING`, bookID, key); err != nil {
			return "", false, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM asset_reclaim_queue WHERE object_key=$1`, key); err != nil {
			return "", false, err
		}
	}
	if input.ReservationID != "" {
		if _, err := tx.Exec(ctx, `DELETE FROM asset_reservations WHERE owner_id=$1`, input.ReservationID); err != nil {
			return "", false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", false, err
	}
	return bookID, false, nil
}

func objectKeyFromValue(v any) string {
	switch m := v.(type) {
	case map[string]any:
		key, _ := m["object_key"].(string)
		return strings.TrimSpace(key)
	case map[string]string:
		return strings.TrimSpace(m["object_key"])
	}
	return ""
}

func attachmentKeyFromValue(v any) string {
	var attachment string
	switch m := v.(type) {
	case map[string]any:
		attachment, _ = m["attachment"].(string)
	case map[string]string:
		attachment = m["attachment"]
	}
	attachment = strings.ToLower(strings.TrimSpace(attachment))
	if attachment == "" {
		return ""
	}
	return storage.AssetKey(attachment)
}

func insertOutlineTx(ctx context.Context, tx pgx.Tx, bookID string, nodes []importer.OutlineInput, parentID *string, prefix string) error {
	for i, n := range nodes {
		id := uuid.NewString()
		sortKey := fmt.Sprintf("%s-%04d", prefix, i)
		pageIdx := n.PageIdx
		if pageIdx < 0 {
			pageIdx = 0
		}
		if _, err := tx.Exec(ctx, `INSERT INTO outlines(book_id, node_id, parent_id, title, page_idx, sort_key)
			VALUES($1::uuid, $2::uuid, $3::uuid, $4, $5, $6)`, bookID, id, parentID, textsanitize.String(n.Title), pageIdx, sortKey); err != nil {
			return err
		}
		if len(n.Children) > 0 {
			childParent := id
			if err := insertOutlineTx(ctx, tx, bookID, n.Children, &childParent, sortKey); err != nil {
				return err
			}
		}
	}
	return nil
}
