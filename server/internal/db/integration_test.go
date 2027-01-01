package db_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/auth"
	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/importer"
	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/search"
)

func TestIntegrationStoreAuthImportAndSearch(t *testing.T) {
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
	// Idempotent reruns against the same test database.
	_, err = store.Pool().Exec(ctx, `TRUNCATE books, folders, tags, book_tags, pages, page_text_revisions,
		elements, ops, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations, asset_reclaim_queue RESTART IDENTITY CASCADE`)
	if err != nil {
		t.Fatalf("truncate: %v", err)
	}

	// --- auth ---
	hash, err := auth.HashPassword("secret")
	if err != nil {
		t.Fatal(err)
	}
	svc, err := auth.NewService(store, auth.Config{Username: "owner", PasswordHash: hash, RPID: "localhost", Origin: "https://localhost"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureOwner(ctx); err != nil {
		t.Fatalf("ensure owner: %v", err)
	}
	tok, sess, err := svc.LoginPassword(ctx, "owner", "secret", "test-agent", "127.0.0.1")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	gotSess, err := svc.Authenticate(ctx, tok)
	if err != nil || gotSess.ID != sess.ID {
		t.Fatalf("authenticate: %+v err=%v", gotSess, err)
	}
	if err := store.InsertPasskey(ctx, model.Passkey{
		ID: uuid.NewString(), UserID: svc.UserID(), CredentialID: []byte("cred-1"), PublicKey: []byte("pub"),
		Transports: "internal", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("insert passkey: %v", err)
	}
	if _, _, err := svc.LoginPassword(ctx, "owner", "secret", "ua", "127.0.0.1"); !errors.Is(err, auth.ErrPasskeyRequired) {
		t.Fatalf("expected passkey required, got %v", err)
	}
	if err := svc.ClearPasskeys(ctx); err != nil {
		t.Fatalf("clear passkeys: %v", err)
	}
	if _, err := svc.Authenticate(ctx, tok); err == nil {
		t.Fatal("session should be cleared by clear-passkeys")
	}
	if _, _, err := svc.LoginPassword(ctx, "owner", "secret", "ua", "127.0.0.1"); err != nil {
		t.Fatalf("password login after clear: %v", err)
	}

	// --- import ---
	p1 := &importer.ParsedBook{
		Title: "憲法", Author: "著者", SourceKind: "pdf", Tags: []string{"民事法"}, Folder: "演習/民事",
		CoverKey: "assets/sha1", Meta: map[string]any{"k": "v"},
		Pages: []importer.ParsedPage{{
			Idx: 0, WidthPt: 100, HeightPt: 200,
			BgRef: map[string]any{"kind": "pdf", "object_key": "assets/sha1", "page": 0},
			Text:  "国 会 中 心 立 法 の 原 則 ＡＢＣ",
			Words: []model.Word{{Off: 0, Len: 2, X: 1, Y: 2, W: 3, H: 4}},
		}},
		Outline: []importer.OutlineInput{{Title: "第1章", PageIdx: 0, Children: []importer.OutlineInput{{Title: "節", PageIdx: 0}}}},
		Elements: []importer.ParsedElement{{
			PageIdx: 0, ElemID: "11111111-1111-4111-8111-111111111111", Kind: "stroke",
			Data:       map[string]any{"id": "11111111-1111-4111-8111-111111111111", "type": "stroke", "tool": "pen", "width": 2.0},
			LWWCounter: 7, LWWHash: "123",
		}},
	}
	book1, dup, err := store.PersistImportedBook(ctx, db.ImportBookInput{Filename: "a.pdf"}, p1, "sha-one")
	if err != nil || dup || book1 == "" {
		t.Fatalf("persist book1: id=%q dup=%v err=%v", book1, dup, err)
	}
	book1dup, dup, err := store.PersistImportedBook(ctx, db.ImportBookInput{Title: "Duplicate"}, p1, "sha-one")
	if err != nil || !dup || book1dup != book1 {
		t.Fatalf("duplicate persist: id=%q dup=%v err=%v", book1dup, dup, err)
	}
	b1, err := store.GetBook(ctx, book1)
	if err != nil {
		t.Fatalf("get book1: %v", err)
	}
	if b1.Title != "憲法" || b1.Author != "著者" || b1.FolderID == nil || b1.PageCount != 1 || len(b1.Tags) != 1 || b1.Tags[0] != "民事法" {
		t.Fatalf("book1=%+v", b1)
	}
	if b1.Meta == nil || b1.Meta.(map[string]any)["k"] != "v" {
		t.Fatalf("book meta=%v", b1.Meta)
	}
	pg, err := store.GetPage(ctx, book1, 0)
	if err != nil {
		t.Fatalf("get page: %v", err)
	}
	if pg.SearchText != "国会中心立法の原則abc" {
		t.Fatalf("search_text=%q", pg.SearchText)
	}
	if len(pg.Words) != 1 || pg.Words[0].W != 3 {
		t.Fatalf("words=%+v", pg.Words)
	}
	if string(pg.BgRef) == "" || !strings.Contains(string(pg.BgRef), "assets/sha1") {
		t.Fatalf("bg_ref=%s", pg.BgRef)
	}
	elems, err := store.ListElements(ctx, book1, 0)
	if err != nil || len(elems) != 1 || !strings.Contains(string(elems[0]), `"type"`) || !strings.Contains(string(elems[0]), `"stroke"`) {
		t.Fatalf("elements=%s err=%v", elems, err)
	}
	outline, err := store.ListOutlines(ctx, book1)
	if err != nil || len(outline) != 1 || len(outline[0].Children) != 1 {
		t.Fatalf("outline=%+v err=%v", outline, err)
	}

	p2 := &importer.ParsedBook{
		Title: "別の本", SourceKind: "pdf", Tags: []string{"other"}, Folder: "別フォルダ",
		Pages: []importer.ParsedPage{{Idx: 0, WidthPt: 10, HeightPt: 10, BgRef: map[string]any{"kind": "pdf", "object_key": "assets/sha2", "page": 0}, Text: "別の文書 テスト"}},
	}
	book2, _, err := store.PersistImportedBook(ctx, db.ImportBookInput{Filename: "b.pdf"}, p2, "sha-two")
	if err != nil {
		t.Fatal(err)
	}

	// folder tree contains nested folder.
	folders, err := store.ListFolders(ctx)
	if err != nil || len(folders) < 2 {
		t.Fatalf("folders=%+v err=%v", folders, err)
	}
	// Books filter by folder, tag, q.
	list, err := store.ListBooks(ctx, *b1.FolderID, "", "", "", 10, 0)
	if err != nil || len(list) != 1 || list[0].ID != book1 {
		t.Fatalf("list by folder=%+v err=%v", list, err)
	}
	list, err = store.ListBooks(ctx, "", "other", "", "", 10, 0)
	if err != nil || len(list) != 1 || list[0].ID != book2 {
		t.Fatalf("list by tag=%+v err=%v", list, err)
	}
	list, err = store.ListBooks(ctx, "", "", "国会中心", "", 10, 0)
	if err != nil || len(list) != 1 || list[0].ID != book1 {
		t.Fatalf("list by q=%+v err=%v", list, err)
	}
	// Update book.
	newTitle := "改題"
	newTags := []string{"tagA", "tagB"}
	if err := store.UpdateBook(ctx, book1, &newTitle, nil, false, nil, newTags); err != nil {
		t.Fatalf("update book: %v", err)
	}
	b1, _ = store.GetBook(ctx, book1)
	if b1.Title != "改題" || len(b1.Tags) != 2 {
		t.Fatalf("updated book=%+v", b1)
	}

	// --- search (PGroonga) ---
	srch := search.NewPG(store.Pool())
	hits, err := srch.Search(ctx, search.Query{Query: "国会中心立法", Limit: 10})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) != 1 || hits[0].BookID != book1 || hits[0].Page != 1 || hits[0].ViewerURL != model.ViewerURL(book1, 1) {
		t.Fatalf("hits=%+v", hits)
	}
	if hits[0].MatchOffset != 0 || !strings.Contains(hits[0].Snippet, "国 会 中 心") || len(hits[0].WordBoxes) == 0 {
		t.Fatalf("hit details=%+v", hits[0])
	}
	hits, err = srch.Search(ctx, search.Query{Query: "abc", Limit: 10})
	if err != nil || len(hits) != 1 || hits[0].BookID != book1 {
		t.Fatalf("fullwidth/case search hits=%+v err=%v", hits, err)
	}
	hits, err = srch.Search(ctx, search.Query{Query: "別の文書", Limit: 10})
	if err != nil || len(hits) != 1 || hits[0].BookID != book2 {
		t.Fatalf("second search hits=%+v err=%v", hits, err)
	}
	hits, err = srch.Search(ctx, search.Query{Query: "国会中心立法", Folder: *b1.FolderID, Limit: 10})
	if err != nil || len(hits) != 1 {
		t.Fatalf("folder filter hits=%+v err=%v", hits, err)
	}
	hits, err = srch.Search(ctx, search.Query{Query: "国会中心立法", Tag: "other", Limit: 10})
	if err != nil || len(hits) != 0 {
		t.Fatalf("tag filter hits=%+v err=%v", hits, err)
	}
	hits, err = srch.Search(ctx, search.Query{Query: "別の文書", BookID: book2, Limit: 10})
	if err != nil || len(hits) != 1 {
		t.Fatalf("book filter hits=%+v err=%v", hits, err)
	}
	// Soft delete removes from search/list.
	if err := store.DeleteBook(ctx, book2); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetBook(ctx, book2); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("deleted book err=%v", err)
	}
	hits, err = srch.Search(ctx, search.Query{Query: "別の文書", Limit: 10})
	if err != nil || len(hits) != 0 {
		t.Fatalf("deleted book still searched: %+v err=%v", hits, err)
	}

	// --- folders CRUD ---
	root, err := store.CreateFolder(ctx, nil, "親")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateFolder(ctx, nil, "親"); !errors.Is(err, db.ErrFolderExists) {
		t.Fatalf("duplicate folder err=%v want ErrFolderExists", err)
	}
	missingFolderName := "存在しない"
	if err := store.UpdateFolder(ctx, uuid.NewString(), &missingFolderName, false, nil); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("update missing folder err=%v want ErrNotFound", err)
	}
	child, err := store.CreateFolder(ctx, &root.ID, "子")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteFolder(ctx, root.ID, false); err == nil {
		t.Fatal("expected non-empty folder delete to fail")
	}
	newName := "子改名"
	if err := store.UpdateFolder(ctx, child.ID, &newName, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteFolder(ctx, root.ID, true); err != nil {
		t.Fatalf("recursive delete: %v", err)
	}
	firstPathID, err := store.GetOrCreateFolderPath(ctx, "deep/a/b")
	if err != nil {
		t.Fatalf("get-or-create folder path: %v", err)
	}
	secondPathID, err := store.GetOrCreateFolderPath(ctx, "deep/a/b")
	if err != nil {
		t.Fatalf("reuse folder path: %v", err)
	}
	if firstPathID == nil || secondPathID == nil || *firstPathID != *secondPathID {
		t.Fatalf("folder path reuse first=%v second=%v", firstPathID, secondPathID)
	}

	// --- uploads and jobs ---
	now := time.Now()
	up := model.Upload{
		ID: uuid.NewString(), State: "open", Filename: "x.pdf", Size: 10, ObjectKey: "uploads/" + uuid.NewString(),
		Metadata: map[string]any{"title": "X"}, ExpiresAt: now.Add(time.Hour), CreatedAt: now, ChunkSize: 5,
	}
	if err := store.InsertUpload(ctx, up); err != nil {
		t.Fatalf("insert upload: %v", err)
	}
	total, err := store.SetUploadPart(ctx, up.ID, 1, model.UploadPartInfo{ETag: "e1", Size: 5})
	if err != nil || total != 5 {
		t.Fatalf("set part 1 total=%d err=%v", total, err)
	}
	total, err = store.SetUploadPart(ctx, up.ID, 2, model.UploadPartInfo{ETag: "e2", Size: 5})
	if err != nil || total != 10 {
		t.Fatalf("set part 2 total=%d err=%v", total, err)
	}
	jobID, err := store.CreateJob(ctx, "import_upload", map[string]any{"upload_id": up.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteUpload(ctx, up.ID, map[string]any{"title": "X"}, jobID); err != nil {
		t.Fatalf("complete upload: %v", err)
	}
	up2, err := store.GetUpload(ctx, up.ID)
	if err != nil || up2.State != "completed" || up2.Received != 10 || up2.JobID == nil || *up2.JobID != jobID || len(up2.Parts) != 2 {
		t.Fatalf("upload2=%+v err=%v", up2, err)
	}
	claimed, err := store.ClaimJob(ctx)
	if err != nil || claimed == nil || claimed.ID != jobID || claimed.State != "running" {
		t.Fatalf("claimed=%+v err=%v", claimed, err)
	}
	if err := store.FinishJob(ctx, jobID, "done", "", map[string]any{"book_id": book1}); err != nil {
		t.Fatal(err)
	}
	job, err := store.GetJob(ctx, jobID)
	if err != nil || job.State != "done" || job.Progress != 100 || job.Result.(map[string]any)["book_id"] != book1 {
		t.Fatalf("job=%+v err=%v", job, err)
	}
	if err := store.DeleteUpload(ctx, up.ID); err != nil {
		t.Fatal(err)
	}
	expired := model.Upload{
		ID: uuid.NewString(), State: "open", Filename: "old", Size: 1, ObjectKey: "uploads/old",
		ExpiresAt: now.Add(-time.Hour), CreatedAt: now.Add(-2 * time.Hour), ChunkSize: 16 << 20,
	}
	if err := store.InsertUpload(ctx, expired); err != nil {
		t.Fatal(err)
	}
	expList, err := store.ListExpiredUploads(ctx, now.Add(-time.Minute))
	if err != nil || len(expList) != 1 || expList[0].ID != expired.ID {
		t.Fatalf("expired=%+v err=%v", expList, err)
	}
}

func TestIntegrationConcurrentMigrate(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	admin, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	dbName := "migtest_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Pool().Exec(ctx, `CREATE DATABASE `+dbName); err != nil {
		t.Fatalf("create database: %v", err)
	}
	defer admin.Pool().Exec(context.Background(), `DROP DATABASE IF EXISTS `+dbName+` WITH (FORCE)`)
	newDSN := replaceDBName(dsn, dbName)
	s1, err := db.Open(ctx, newDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	s2, err := db.Open(ctx, newDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	start := make(chan struct{})
	for i, st := range []*db.Store{s1, s2} {
		wg.Add(1)
		go func(i int, st *db.Store) {
			defer wg.Done()
			<-start
			errs[i] = st.Migrate(ctx)
		}(i, st)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent migrate %d: %v", i, err)
		}
	}
	var exists bool
	if err := s1.Pool().QueryRow(ctx, `SELECT to_regclass('public.books') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		t.Fatalf("books table missing after migrate: exists=%v err=%v", exists, err)
	}
	var extensions int
	if err := s1.Pool().QueryRow(ctx, `SELECT count(*) FROM pg_extension WHERE extname='pgroonga'`).Scan(&extensions); err != nil || extensions != 1 {
		t.Fatalf("pgroonga extension count=%d err=%v", extensions, err)
	}
}

func replaceDBName(dsn, dbName string) string {
	fields := strings.Fields(dsn)
	out := make([]string, 0, len(fields))
	replaced := false
	for _, f := range fields {
		if strings.HasPrefix(f, "dbname=") {
			out = append(out, "dbname="+dbName)
			replaced = true
		} else {
			out = append(out, f)
		}
	}
	if !replaced {
		out = append(out, "dbname="+dbName)
	}
	return strings.Join(out, " ")
}

func TestIntegrationPersistNUlIsSanitized(t *testing.T) {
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
	if _, err := store.Pool().Exec(ctx, `TRUNCATE books, folders, tags, book_tags, pages, page_text_revisions,
		elements, ops, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations, asset_reclaim_queue RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	parsed := &importer.ParsedBook{
		Title:      "元\x00題",
		Author:     "著\x00者",
		Lang:       "ja\x00",
		SourceKind: "pdf",
		Folder:     "演\x00習/民事",
		Tags:       []string{"タ\x00グ"},
		Meta: map[string]any{
			"k\x00ey": "m\x00eta",
			"nested":  map[string]any{"list": []any{"x\x00y"}},
		},
		Pages: []importer.ParsedPage{
			{
				Idx: 0, WidthPt: 100, HeightPt: 200,
				BgRef: map[string]any{"kind": "pdf", "object_key": "assets/\x00sha", "page": 0},
				Text:  "A\x00BC",
				Words: []model.Word{{Off: 2, Len: 2, X: 1, Y: 2, W: 3, H: 4}},
			},
			{
				Idx: 1, WidthPt: 100, HeightPt: 200,
				BgRef: map[string]any{"kind": "pdf", "object_key": "assets/sha", "page": 1},
				Text:  "X\xffY",
			},
		},
		Outline: []importer.OutlineInput{{
			Title: "章\x00名", PageIdx: 0,
			Children: []importer.OutlineInput{{Title: "節\x00名", PageIdx: 1}},
		}},
		Elements: []importer.ParsedElement{{
			PageIdx: 0, ElemID: "11111111-1111-4111-8111-111111111111", Kind: "text",
			Data:       map[string]any{"id": "11111111-1111-4111-8111-111111111111", "type": "text", "text": "注\x00釈"},
			LWWCounter: 1, LWWHash: "1",
		}},
	}
	bookID, dup, err := store.PersistImportedBook(ctx, db.ImportBookInput{
		FolderPath: "指\x00定/棚", Tags: []string{"入\x00力"}, Filename: "f\x00ile.pdf",
	}, parsed, "sha-nul")
	if err != nil || dup || bookID == "" {
		t.Fatalf("persist: id=%q dup=%v err=%v", bookID, dup, err)
	}
	book, err := store.GetBook(ctx, bookID)
	if err != nil {
		t.Fatalf("get book: %v", err)
	}
	if book.Title != "元 題" || book.Author != "著 者" || book.Lang != "ja " {
		t.Fatalf("book metadata=%+v", book)
	}
	if len(book.Tags) != 2 || book.Tags[0] != "タ グ" || book.Tags[1] != "入 力" {
		t.Fatalf("tags=%q", book.Tags)
	}
	meta := book.Meta.(map[string]any)
	if meta["k ey"] != "m eta" {
		t.Fatalf("meta=%+v", meta)
	}
	nested := meta["nested"].(map[string]any)["list"].([]any)
	if nested[0] != "x y" {
		t.Fatalf("nested meta=%+v", meta)
	}
	page, err := store.GetPage(ctx, bookID, 0)
	if err != nil {
		t.Fatalf("get page: %v", err)
	}
	if page.Text != "A BC" || page.SearchText != "abc" {
		t.Fatalf("page text=%q search=%q", page.Text, page.SearchText)
	}
	if len(page.Words) != 1 || page.Words[0].Off != 2 || page.Words[0].Len != 2 {
		t.Fatalf("words=%+v", page.Words)
	}
	if got := string([]rune(page.Text)[page.Words[0].Off : page.Words[0].Off+page.Words[0].Len]); got != "BC" {
		t.Fatalf("word slice=%q", got)
	}
	page1, err := store.GetPage(ctx, bookID, 1)
	if err != nil {
		t.Fatalf("get page1: %v", err)
	}
	if page1.Text != "X\uFFFDY" {
		t.Fatalf("page1 text=%q", page1.Text)
	}
	var revText, revSearch string
	if err := store.Pool().QueryRow(ctx, `SELECT text, search_text FROM page_text_revisions
		WHERE book_id=$1::uuid AND page_idx=0 AND revision=1`, bookID).Scan(&revText, &revSearch); err != nil {
		t.Fatalf("get revision: %v", err)
	}
	if revText != "A BC" || revSearch != "abc" {
		t.Fatalf("revision text=%q search=%q", revText, revSearch)
	}
	outline, err := store.ListOutlines(ctx, bookID)
	if err != nil || len(outline) != 1 || outline[0].Title != "章 名" || len(outline[0].Children) != 1 || outline[0].Children[0].Title != "節 名" {
		t.Fatalf("outline=%+v err=%v", outline, err)
	}
	elems, err := store.ListElements(ctx, bookID, 0)
	if err != nil || len(elems) != 1 || !strings.Contains(string(elems[0]), `"注 釈"`) || strings.Contains(string(elems[0]), `\u0000`) {
		t.Fatalf("elements=%s err=%v", elems, err)
	}
	folders, err := store.ListFolders(ctx)
	if err != nil {
		t.Fatalf("list folders: %v", err)
	}
	found := false
	for _, f := range folders {
		if strings.ContainsRune(f.Name, 0) {
			t.Fatalf("folder name still contains NUL: %q", f.Name)
		}
		if f.Name == "棚" {
			found = true
		}
	}
	if !found {
		t.Fatalf("folders=%+v", folders)
	}
}

func TestIntegrationAssetReferencesIncludeAnnotationsAndDeletedBooksAreHidden(t *testing.T) {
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
		t.Fatal(err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock(4242424242)`); err != nil {
		t.Fatal(err)
	}
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)
	if _, err := store.Pool().Exec(ctx, `TRUNCATE books, folders, tags, book_tags, pages, page_text_revisions,
		elements, ops, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations, asset_reclaim_queue RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	sharedSha := strings.Repeat("a", 64)
	sharedKey := "assets/" + sharedSha
	otherKey := "assets/other"
	elemID := "11111111-1111-4111-8111-111111111111"
	bookA, _, err := store.PersistImportedBook(ctx, db.ImportBookInput{Filename: "a.zip"}, &importer.ParsedBook{
		Title: "A", SourceKind: "images",
		Pages: []importer.ParsedPage{{
			Idx: 0, WidthPt: 10, HeightPt: 10,
			BgRef: map[string]any{"kind": "image", "object_key": sharedKey},
		}},
		Outline: []importer.OutlineInput{{Title: "A outline", PageIdx: 0}},
	}, "asset-ref-a")
	if err != nil {
		t.Fatal(err)
	}
	bookB, _, err := store.PersistImportedBook(ctx, db.ImportBookInput{Filename: "b.zip"}, &importer.ParsedBook{
		Title: "B", SourceKind: "images",
		Pages: []importer.ParsedPage{{
			Idx: 0, WidthPt: 10, HeightPt: 10,
			BgRef: map[string]any{"kind": "image", "object_key": otherKey},
		}},
		Elements: []importer.ParsedElement{{
			PageIdx: 0, ElemID: elemID, Kind: "image",
			Data: map[string]any{
				"id": elemID, "type": "image", "attachment": sharedSha, "frame": []float64{1, 1, 10, 10},
			},
			LWWCounter: 1, LWWHash: "h",
		}},
	}, "asset-ref-b")
	if err != nil {
		t.Fatal(err)
	}

	refs, err := store.CountAssetReferences(ctx, sharedKey)
	if err != nil || refs != 2 {
		t.Fatalf("shared refs=%d err=%v want 2 (page + annotation)", refs, err)
	}
	keys, err := store.ListBookAssetKeys(ctx, bookB)
	if err != nil {
		t.Fatal(err)
	}
	foundShared := false
	for _, key := range keys {
		if key == sharedKey {
			foundShared = true
		}
	}
	if !foundShared {
		t.Fatalf("ListBookAssetKeys(B)=%v missing annotation attachment %s", keys, sharedKey)
	}
	if _, err := store.GetPage(ctx, bookA, 0); err != nil {
		t.Fatalf("get page before delete: %v", err)
	}
	if outline, err := store.ListOutlines(ctx, bookA); err != nil || len(outline) != 1 {
		t.Fatalf("outline before delete=%+v err=%v", outline, err)
	}
	if err := store.DeleteBook(ctx, bookA); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetPage(ctx, bookA, 0); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("deleted book page err=%v want ErrNotFound", err)
	}
	if _, err := store.ListOutlines(ctx, bookA); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("deleted book outline err=%v want ErrNotFound", err)
	}
	refs, err = store.CountAssetReferences(ctx, sharedKey)
	if err != nil || refs != 1 {
		t.Fatalf("shared refs after deleting A=%d err=%v want 1 (B annotation)", refs, err)
	}
	owners, err := store.CountActiveAssetOwners(ctx, sharedKey)
	if err != nil || owners != 1 {
		t.Fatalf("shared owners after deleting A=%d err=%v want 1", owners, err)
	}
	if err := store.DeleteBook(ctx, bookB); err != nil {
		t.Fatal(err)
	}
	refs, err = store.CountAssetReferences(ctx, sharedKey)
	if err != nil || refs != 0 {
		t.Fatalf("shared refs after deleting B=%d err=%v want 0", refs, err)
	}
	owners, err = store.CountActiveAssetOwners(ctx, sharedKey)
	if err != nil || owners != 0 {
		t.Fatalf("shared owners after deleting B=%d err=%v want 0", owners, err)
	}
}

func TestIntegrationRecoverJobsSkipsLiveWorker(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	store1, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	closed1 := false
	t.Cleanup(func() {
		if !closed1 {
			store1.Close()
		}
	})
	store2, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	if err := store2.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	lockConn, err := store2.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock(4242424242)`); err != nil {
		t.Fatal(err)
	}
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)
	if _, err := store2.Pool().Exec(ctx, `TRUNCATE jobs CASCADE`); err != nil {
		t.Fatalf("truncate jobs: %v", err)
	}
	jobID, err := store1.CreateJob(ctx, "export_pdf", map[string]any{"book_id": uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store1.ClaimJob(ctx)
	if err != nil || claimed == nil || claimed.ID != jobID || claimed.State != "running" {
		t.Fatalf("claim job: claimed=%+v err=%v", claimed, err)
	}
	// Another live worker process running startup recovery must not steal the job.
	if err := store2.RecoverJobs(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := store2.GetJob(ctx, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.State != "running" {
		t.Fatalf("RecoverJobs requeued live worker job: state=%q want running", job.State)
	}
	// Explicit release simulates a worker stopping cleanly.
	store1.ReleaseJobLock(jobID)
	if err := store2.RecoverJobs(ctx); err != nil {
		t.Fatal(err)
	}
	job, err = store2.GetJob(ctx, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.State != "pending" {
		t.Fatalf("RecoverJobs did not recover stopped worker job: state=%q want pending", job.State)
	}
	// Closing the claiming store simulates a crashed process; the session lock
	// disappears and the next startup recovery reclaims the job.
	claimed, err = store1.ClaimJob(ctx)
	if err != nil || claimed == nil || claimed.ID != jobID {
		t.Fatalf("re-claim job: claimed=%+v err=%v", claimed, err)
	}
	store1.Close()
	closed1 = true
	if err := store2.RecoverJobs(ctx); err != nil {
		t.Fatal(err)
	}
	job, err = store2.GetJob(ctx, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.State != "pending" {
		t.Fatalf("RecoverJobs did not recover crashed worker job: state=%q want pending", job.State)
	}
}
