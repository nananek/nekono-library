package search_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/importer"
	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/search"
)

func TestIntegrationSearchNFKCExpansionMapping(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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
	defer func() {
		_, _ = lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)
	}()
	if _, err := store.Pool().Exec(ctx, `TRUNCATE books, folders, tags, book_tags, pages, page_text_revisions,
		elements, ops, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations,
		asset_reclaim_queue, upload_reclaim_queue RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	bookID, _, err := store.PersistImportedBook(ctx, db.ImportBookInput{Filename: "nfkc.pdf"}, &importer.ParsedBook{
		Title: "NFKC", SourceKind: "images",
		Pages: []importer.ParsedPage{{
			Idx: 0, WidthPt: 100, HeightPt: 200,
			BgRef: map[string]any{"kind": "image", "object_key": "assets/nfkc"},
			Text:  "x㏄y",
			Words: []model.Word{{Off: 0, Len: 3, X: 4, Y: 8, W: 30, H: 16}},
		}},
	}, "sha-nfkc-occ")
	if err != nil {
		t.Fatal(err)
	}
	var pageText, pageSearch string
	if err := store.Pool().QueryRow(ctx, `SELECT text, search_text FROM pages WHERE book_id=$1::uuid`, bookID).Scan(&pageText, &pageSearch); err != nil {
		t.Fatal(err)
	}
	if pageText != "x㏄y" || pageSearch != "xccy" {
		t.Fatalf("stored page text=%q search_text=%q", pageText, pageSearch)
	}
	res, err := search.NewPG(store.Pool()).SearchPaged(ctx, search.Query{Query: "xccy", BookID: bookID, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || len(res.Hits) != 1 || len(res.Hits[0].Occurrences) != 1 {
		t.Fatalf("unexpected NFKC result: total=%d hits=%d result=%+v", res.Total, len(res.Hits), res)
	}
	occ := res.Hits[0].Occurrences[0]
	if occ.MatchOffset != 0 || occ.MatchLen != 3 || len(occ.WordBoxes) != 1 {
		t.Fatalf("occurrence=%+v", occ)
	}

	truncatedID, _, err := store.PersistImportedBook(ctx, db.ImportBookInput{Filename: "truncated.pdf"}, &importer.ParsedBook{
		Title: "Truncated", SourceKind: "images",
		Pages: []importer.ParsedPage{{
			Idx: 0, WidthPt: 100, HeightPt: 200,
			BgRef: map[string]any{"kind": "image", "object_key": "assets/truncated"},
			Text:  strings.Repeat("term", 101),
		}},
	}, "sha-truncated-occ")
	if err != nil {
		t.Fatal(err)
	}
	truncated, err := search.NewPG(store.Pool()).SearchPaged(ctx, search.Query{Query: "term", BookID: truncatedID, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if truncated.Total != 100 || !truncated.TotalTruncated || len(truncated.Hits) != 1 || len(truncated.Hits[0].Occurrences) != 100 {
		t.Fatalf("truncated result total=%d truncated=%v hits=%d", truncated.Total, truncated.TotalTruncated, len(truncated.Hits))
	}
}
