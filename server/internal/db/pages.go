package db

import (
	"context"
	"encoding/json"

	"github.com/nananek/nekono-library/server/internal/model"
)

func (s *Store) ListElements(ctx context.Context, bookID string, pageIdx int) ([]json.RawMessage, error) {
	rows, err := s.pool.Query(ctx, `SELECT data FROM elements
		WHERE book_id=$1::uuid AND page_idx=$2 AND NOT deleted
		ORDER BY render_order ASC, updated_at ASC, elem_id ASC`, bookID, pageIdx)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		out = append(out, json.RawMessage(data))
	}
	return out, rows.Err()
}

func (s *Store) ListPages(ctx context.Context, bookID string) ([]model.Page, error) {
	rows, err := s.pool.Query(ctx, `SELECT book_id::text, idx, width_pt, height_pt, bg_ref, text, search_text, text_source, text_revision, words
		FROM pages WHERE book_id=$1::uuid ORDER BY idx`, bookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Page
	for rows.Next() {
		var p model.Page
		var bg, words []byte
		if err := rows.Scan(&p.BookID, &p.Idx, &p.WidthPt, &p.HeightPt, &bg, &p.Text, &p.SearchText, &p.TextSource, &p.TextRevision, &words); err != nil {
			return nil, err
		}
		p.BgRef = bg
		if len(words) > 0 {
			_ = json.Unmarshal(words, &p.Words)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
