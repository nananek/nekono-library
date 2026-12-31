package search

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nananek/nekono-library/server/internal/model"
)

type Query struct {
	Query  string
	Folder string
	Tag    string
	BookID string
	Limit  int
	Offset int
}

type Searcher interface {
	Search(ctx context.Context, q Query) ([]model.Hit, error)
}

type PG struct {
	pool *pgxpool.Pool
}

func NewPG(pool *pgxpool.Pool) *PG { return &PG{pool: pool} }

func (p *PG) Search(ctx context.Context, q Query) ([]model.Hit, error) {
	nq := Normalize(q.Query)
	if nq == "" {
		return []model.Hit{}, nil
	}
	if q.Limit <= 0 {
		q.Limit = 20
	}
	if q.Limit > 100 {
		q.Limit = 100
	}
	args := []any{"%" + EscapeLike(nq) + "%"}
	var conds []string
	conds = append(conds, `b.deleted_at IS NULL`, `p.search_text LIKE $1 ESCAPE '\'`)
	if q.Folder != "" {
		args = append(args, q.Folder)
		n := len(args)
		conds = append(conds, fmt.Sprintf(`b.folder_id IN (
			WITH RECURSIVE d AS (
				SELECT id FROM folders WHERE id = $%d
				UNION ALL
				SELECT f.id FROM folders f JOIN d ON f.parent_id = d.id
			) SELECT id FROM d)`, n))
	}
	if q.Tag != "" {
		args = append(args, q.Tag)
		n := len(args)
		conds = append(conds, fmt.Sprintf(`EXISTS (
			SELECT 1 FROM book_tags bt JOIN tags t ON t.id = bt.tag_id
			WHERE bt.book_id = b.id AND t.name = $%d)`, n))
	}
	if q.BookID != "" {
		args = append(args, q.BookID)
		n := len(args)
		conds = append(conds, fmt.Sprintf(`b.id = $%d`, n))
	}
	args = append(args, q.Offset, q.Limit)
	offN := len(args) - 1
	limN := len(args)
	sql := fmt.Sprintf(`
		SELECT b.id, b.title, p.idx, p.text, p.words,
		       pgroonga_score(p.tableoid, p.ctid) AS score
		FROM pages p
		JOIN books b ON b.id = p.book_id
		WHERE %s
		ORDER BY score DESC, p.idx ASC, b.id ASC
		OFFSET $%d LIMIT $%d`, strings.Join(conds, " AND "), offN, limN)
	rows, err := p.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []model.Hit
	for rows.Next() {
		var h model.Hit
		var pageIdx int
		var text string
		var wordsJSON []byte
		if err := rows.Scan(&h.BookID, &h.BookTitle, &pageIdx, &text, &wordsJSON, &h.Score); err != nil {
			return nil, err
		}
		h.Page = model.PageNumberFromIndex(model.PageIndex(pageIdx))
		_, s, e, ok := Locate(text, q.Query)
		if !ok {
			// The normalized query may match a different substring than Locate if NFKC
			// expanded inside the match. Fall back to the start.
			s, e = 0, 0
		}
		h.Text = text
		h.MatchOffset = s
		h.MatchLen = e - s
		h.Snippet, _ = Snippet(text, s, e, 60)
		h.ViewerURL = model.ViewerURL(h.BookID, h.Page)
		var words []model.Word
		if len(wordsJSON) > 0 {
			_ = json.Unmarshal(wordsJSON, &words)
		}
		for _, w := range words {
			if w.Off < e && w.Off+w.Len > s {
				h.WordBoxes = append(h.WordBoxes, w)
			}
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

var _ Searcher = (*PG)(nil)
