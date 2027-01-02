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

type Result struct {
	Hits    []model.Hit
	Total   int
	HasMore bool
}

type Searcher interface {
	Search(ctx context.Context, q Query) ([]model.Hit, error)
}

// PagedSearcher additionally reports the total number of matching occurrences
// and whether more page-level hits remain.
type PagedSearcher interface {
	SearchPaged(ctx context.Context, q Query) (Result, error)
}

type PG struct {
	pool *pgxpool.Pool
}

func NewPG(pool *pgxpool.Pool) *PG { return &PG{pool: pool} }

func (p *PG) Search(ctx context.Context, q Query) ([]model.Hit, error) {
	res, err := p.SearchPaged(ctx, q)
	return res.Hits, err
}

func (p *PG) SearchPaged(ctx context.Context, q Query) (Result, error) {
	nq := Normalize(q.Query)
	if nq == "" {
		return Result{Hits: []model.Hit{}}, nil
	}
	if q.Limit <= 0 {
		q.Limit = 20
	}
	if q.Limit > 100 {
		q.Limit = 100
	}
	if q.Offset < 0 {
		q.Offset = 0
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
	order := `ORDER BY score DESC, p.idx ASC, b.id ASC`
	if q.BookID != "" {
		args = append(args, q.BookID)
		n := len(args)
		conds = append(conds, fmt.Sprintf(`b.id = $%d`, n))
		order = `ORDER BY p.idx ASC, b.id ASC, score DESC`
	}
	sql := fmt.Sprintf(`
		SELECT b.id, b.title, p.idx, p.text, p.words,
		       pgroonga_score(p.tableoid, p.ctid) AS score
		FROM pages p
		JOIN books b ON b.id = p.book_id
		WHERE %s
		%s`, strings.Join(conds, " AND "), order)
	rows, err := p.pool.Query(ctx, sql, args...)
	if err != nil {
		return Result{}, err
	}
	defer rows.Close()
	result := Result{Hits: []model.Hit{}}
	pageOrdinal := 0
	for rows.Next() {
		var bookID, bookTitle, text string
		var pageIdx int
		var wordsJSON []byte
		var score float64
		if err := rows.Scan(&bookID, &bookTitle, &pageIdx, &text, &wordsJSON, &score); err != nil {
			return Result{}, err
		}
		spans := FindAll(text, q.Query)
		if len(spans) == 0 {
			spans = []Span{{Start: 0, End: 0}}
		}
		result.Total += len(spans)
		inWindow := pageOrdinal >= q.Offset && len(result.Hits) < q.Limit
		if inWindow {
			var words []model.Word
			if len(wordsJSON) > 0 {
				_ = json.Unmarshal(wordsJSON, &words)
			}
			occurrences := make([]model.Occurrence, 0, len(spans))
			for _, sp := range spans {
				snip, _ := Snippet(text, sp.Start, sp.End, 60)
				occ := model.Occurrence{
					MatchOffset: sp.Start,
					MatchLen:    sp.End - sp.Start,
					Snippet:     snip,
				}
				for _, w := range words {
					if w.Off < sp.End && w.Off+w.Len > sp.Start {
						occ.WordBoxes = append(occ.WordBoxes, w)
					}
				}
				occurrences = append(occurrences, occ)
			}
			h := model.Hit{
				BookID:      bookID,
				BookTitle:   bookTitle,
				Page:        model.PageNumberFromIndex(model.PageIndex(pageIdx)),
				Text:        text,
				Snippet:     occurrences[0].Snippet,
				MatchOffset: occurrences[0].MatchOffset,
				MatchLen:    occurrences[0].MatchLen,
				ViewerURL:   model.ViewerURL(bookID, model.PageNumberFromIndex(model.PageIndex(pageIdx))),
				Score:       score,
				WordBoxes:   occurrences[0].WordBoxes,
				Occurrences: occurrences,
			}
			result.Hits = append(result.Hits, h)
		}
		pageOrdinal++
	}
	if err := rows.Err(); err != nil {
		return Result{}, err
	}
	result.HasMore = pageOrdinal > q.Offset+len(result.Hits)
	return result, nil
}

var _ Searcher = (*PG)(nil)
var _ PagedSearcher = (*PG)(nil)
