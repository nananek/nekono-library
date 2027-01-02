package search

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nananek/nekono-library/server/internal/model"
)

const (
	defaultSearchLimit       = 20
	maxSearchLimit           = 100
	maxTotalScanPages        = 500
	maxOccurrencesPerPage    = 100
	maxTotalOccurrences      = 10000
	searchQueryTimeout       = 10 * time.Second
	searchStatementTimeoutMS = 5000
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
	Hits           []model.Hit
	Total          int
	HasMore        bool
	TotalTruncated bool
}

type Searcher interface {
	Search(ctx context.Context, q Query) ([]model.Hit, error)
}

// PagedSearcher additionally reports the total number of matching occurrences
// and whether more page-level hits remain. Total is capped; TotalTruncated is
// true when the cap was reached.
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
		q.Limit = defaultSearchLimit
	}
	if q.Limit > maxSearchLimit {
		q.Limit = maxSearchLimit
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	ctx, cancel := context.WithTimeout(ctx, searchQueryTimeout)
	defer cancel()

	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL statement_timeout = %d`, searchStatementTimeoutMS)); err != nil {
		return Result{}, err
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
	orderExpr := `pgroonga_score(p.tableoid, p.ctid) DESC, p.idx ASC, b.id ASC`
	if q.BookID != "" {
		args = append(args, q.BookID)
		n := len(args)
		conds = append(conds, fmt.Sprintf(`b.id = $%d`, n))
		orderExpr = `p.idx ASC, b.id ASC`
	}
	where := strings.Join(conds, " AND ")

	result, err := func() (Result, error) {
		total, truncated, err := p.countTotal(ctx, tx, q.Query, where, orderExpr, args)
		if err != nil {
			return Result{}, err
		}
		hits, hasMore, err := p.searchHits(ctx, tx, q, where, orderExpr, args)
		if err != nil {
			return Result{}, err
		}
		return Result{Hits: hits, Total: total, HasMore: hasMore, TotalTruncated: truncated}, nil
	}()
	if err != nil {
		return Result{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Result{}, err
	}
	return result, nil
}

// countTotal scans at most maxTotalScanPages matching texts with a hard SQL
// LIMIT and counts unique occurrences up to maxTotalOccurrences. This keeps
// total bounded even for very common queries.
func (p *PG) countTotal(ctx context.Context, tx pgx.Tx, query, where, orderExpr string, args []any) (int, bool, error) {
	totalArgs := append([]any{}, args...)
	totalArgs = append(totalArgs, maxTotalScanPages+1)
	limitArg := len(totalArgs)
	sql := fmt.Sprintf(`
		SELECT p.text
		FROM pages p
		JOIN books b ON b.id = p.book_id
		WHERE %s
		ORDER BY %s
		LIMIT $%d`, where, orderExpr, limitArg)
	rows, err := tx.Query(ctx, sql, totalArgs...)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	total := 0
	truncated := false
	scanned := 0
	for rows.Next() {
		if scanned >= maxTotalScanPages {
			truncated = true
			break
		}
		var text string
		if err := rows.Scan(&text); err != nil {
			return 0, false, err
		}
		scanned++
		spans, occTruncated := FindAllLimit(text, query, maxOccurrencesPerPage)
		if occTruncated {
			truncated = true
		}
		if len(spans) == 0 {
			spans = []Span{{Start: 0, End: 0}}
		}
		if total+len(spans) > maxTotalOccurrences {
			total = maxTotalOccurrences
			truncated = true
			break
		}
		total += len(spans)
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	return total, truncated, nil
}

func (p *PG) searchHits(ctx context.Context, tx pgx.Tx, q Query, where, orderExpr string, args []any) ([]model.Hit, bool, error) {
	windowArgs := append([]any{}, args...)
	windowArgs = append(windowArgs, q.Limit+1, q.Offset)
	limitArg := len(windowArgs) - 1
	offsetArg := len(windowArgs)
	sql := fmt.Sprintf(`
		SELECT b.id, b.title, p.idx, p.text, p.words,
		       pgroonga_score(p.tableoid, p.ctid) AS score
		FROM pages p
		JOIN books b ON b.id = p.book_id
		WHERE %s
		ORDER BY %s
		LIMIT $%d OFFSET $%d`, where, orderExpr, limitArg, offsetArg)
	rows, err := tx.Query(ctx, sql, windowArgs...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	hits := []model.Hit{}
	hasMore := false
	for rows.Next() {
		if len(hits) >= q.Limit {
			hasMore = true
			break
		}
		var bookID, bookTitle, text string
		var pageIdx int
		var wordsJSON []byte
		var score float64
		if err := rows.Scan(&bookID, &bookTitle, &pageIdx, &text, &wordsJSON, &score); err != nil {
			return nil, false, err
		}
		spans, _ := FindAllLimit(text, q.Query, maxOccurrencesPerPage)
		if len(spans) == 0 {
			spans = []Span{{Start: 0, End: 0}}
		}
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
		page := model.PageNumberFromIndex(model.PageIndex(pageIdx))
		hits = append(hits, model.Hit{
			BookID:      bookID,
			BookTitle:   bookTitle,
			Page:        page,
			Text:        text,
			Snippet:     occurrences[0].Snippet,
			MatchOffset: occurrences[0].MatchOffset,
			MatchLen:    occurrences[0].MatchLen,
			ViewerURL:   model.ViewerURL(bookID, page),
			Score:       score,
			WordBoxes:   occurrences[0].WordBoxes,
			Occurrences: occurrences,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return hits, hasMore, nil
}

var _ Searcher = (*PG)(nil)
var _ PagedSearcher = (*PG)(nil)
