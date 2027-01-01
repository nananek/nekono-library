package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/search"
	"github.com/nananek/nekono-library/server/internal/textsanitize"
)

func getOrCreateFolderPathTx(ctx context.Context, tx pgx.Tx, folderPath string) (*string, error) {
	parts := strings.Split(folderPath, "/")
	var parent *string
	var last *string
	for _, raw := range parts {
		name := strings.TrimSpace(textsanitize.String(raw))
		if name == "" {
			continue
		}
		var id string
		if parent == nil {
			err := tx.QueryRow(ctx, `SELECT id::text FROM folders WHERE parent_id IS NULL AND name=$1`, name).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				id = uuid.NewString()
				_, err = tx.Exec(ctx, `INSERT INTO folders(id, parent_id, name, sort_key) VALUES($1::uuid, NULL, $2, $3)`, id, name, name)
			}
			if err != nil {
				return nil, err
			}
		} else {
			err := tx.QueryRow(ctx, `SELECT id::text FROM folders WHERE parent_id=$1::uuid AND name=$2`, *parent, name).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				id = uuid.NewString()
				_, err = tx.Exec(ctx, `INSERT INTO folders(id, parent_id, name, sort_key) VALUES($1::uuid, $2::uuid, $3, $4)`, id, *parent, name, name)
			}
			if err != nil {
				return nil, err
			}
		}
		idCopy := id
		parent = &idCopy
		last = &idCopy
	}
	return last, nil
}

var (
	ErrFolderExists   = errors.New("folder already exists")
	ErrFolderNotFound = errors.New("folder not found")
)

func isPgErrorCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

func isUniqueViolation(err error) bool {
	return isPgErrorCode(err, "23505")
}

func isForeignKeyViolation(err error) bool {
	return isPgErrorCode(err, "23503")
}

func (s *Store) ListFolders(ctx context.Context) ([]model.Folder, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text, parent_id::text, name, sort_key FROM folders ORDER BY sort_key, name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Folder
	for rows.Next() {
		var f model.Folder
		if err := rows.Scan(&f.ID, &f.ParentID, &f.Name, &f.SortKey); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) FolderExists(ctx context.Context, id string) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM folders WHERE id=$1::uuid)`, id).Scan(&exists)
	return exists, err
}

func (s *Store) CreateFolder(ctx context.Context, parentID *string, name string) (model.Folder, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return model.Folder{}, errors.New("folder name is required")
	}
	f := model.Folder{ID: uuid.NewString(), ParentID: parentID, Name: name, SortKey: name}
	_, err := s.pool.Exec(ctx, `INSERT INTO folders(id, parent_id, name, sort_key) VALUES($1::uuid, $2::uuid, $3, $4)`,
		f.ID, parentID, f.Name, f.SortKey)
	if err != nil {
		if isUniqueViolation(err) {
			return model.Folder{}, ErrFolderExists
		}
		if isForeignKeyViolation(err) {
			return model.Folder{}, ErrFolderNotFound
		}
		return model.Folder{}, err
	}
	return f, nil
}

func (s *Store) UpdateFolder(ctx context.Context, id string, name *string, parentSet bool, parentID *string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM folders WHERE id=$1::uuid)`, id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	if parentSet && parentID != nil {
		if *parentID == id {
			return errors.New("folder cannot be its own parent")
		}
		// Reject cycles.
		var cycle bool
		if err := tx.QueryRow(ctx, `WITH RECURSIVE d AS (
			SELECT id, parent_id FROM folders WHERE id=$1::uuid
			UNION ALL SELECT f.id, f.parent_id FROM folders f JOIN d ON f.parent_id=d.id
		) SELECT EXISTS(SELECT 1 FROM d WHERE id=$2::uuid)`, *parentID, id).Scan(&cycle); err != nil {
			return err
		}
		if cycle {
			return errors.New("folder cycle detected")
		}
	}
	var nameVal string
	if name != nil {
		nameVal = strings.TrimSpace(*name)
		if nameVal == "" {
			return errors.New("folder name is required")
		}
		tag, err := tx.Exec(ctx, `UPDATE folders SET name=$2, sort_key=$2 WHERE id=$1::uuid`, id, nameVal)
		if err != nil {
			if isUniqueViolation(err) {
				return ErrFolderExists
			}
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
	}
	if parentSet {
		tag, err := tx.Exec(ctx, `UPDATE folders SET parent_id=$2::uuid WHERE id=$1::uuid`, id, parentID)
		if err != nil {
			if isUniqueViolation(err) {
				return ErrFolderExists
			}
			if isForeignKeyViolation(err) {
				return ErrFolderNotFound
			}
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
	}
	if name == nil && !parentSet {
		return nil
	}
	return tx.Commit(ctx)
}

func (s *Store) DeleteFolder(ctx context.Context, id string, recursive bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM folders WHERE id=$1::uuid)`, id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	if !recursive {
		var childFolders, books int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM folders WHERE parent_id=$1::uuid`, id).Scan(&childFolders); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM books WHERE folder_id=$1::uuid AND deleted_at IS NULL`, id).Scan(&books); err != nil {
			return err
		}
		if childFolders > 0 || books > 0 {
			return errors.New("folder is not empty")
		}
		_, err := tx.Exec(ctx, `DELETE FROM folders WHERE id=$1::uuid`, id)
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	// Recursive delete: detach books in the subtree, then remove folders bottom-up.
	if _, err := tx.Exec(ctx, `WITH RECURSIVE d AS (
		SELECT id FROM folders WHERE id=$1::uuid
		UNION ALL SELECT f.id FROM folders f JOIN d ON f.parent_id=d.id
	) UPDATE books SET folder_id=NULL WHERE folder_id IN (SELECT id FROM d)`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `WITH RECURSIVE d AS (
		SELECT id, parent_id FROM folders WHERE id=$1::uuid
		UNION ALL SELECT f.id, f.parent_id FROM folders f JOIN d ON f.parent_id=d.id
	) DELETE FROM folders WHERE id IN (SELECT id FROM d)`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func scanBook(row interface{ Scan(...any) error }) (model.Book, error) {
	var b model.Book
	var meta []byte
	err := row.Scan(&b.ID, &b.Title, &b.Author, &b.FolderID, &b.SourceKind, &b.SHA256,
		&b.PageCount, &b.CoverPath, &b.Lang, &meta, &b.CreatedAt, &b.UpdatedAt)
	if err != nil {
		return b, err
	}
	if len(meta) > 0 {
		var m any
		if json.Unmarshal(meta, &m) == nil {
			b.Meta = m
		}
	}
	return b, nil
}

const bookCols = `id::text, title, author, folder_id::text, source_kind, sha256, page_count, cover_path, lang, meta, created_at, updated_at`

func (s *Store) attachTags(ctx context.Context, b *model.Book) error {
	rows, err := s.pool.Query(ctx, `SELECT t.name FROM book_tags bt JOIN tags t ON t.id=bt.tag_id WHERE bt.book_id=$1::uuid ORDER BY t.name`, b.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		b.Tags = append(b.Tags, name)
	}
	return rows.Err()
}

func (s *Store) bookLegacyPDFBackground(ctx context.Context, id string) (bool, error) {
	var legacy bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pages WHERE book_id=$1::uuid AND bg_ref->>'kind'='pdf')`, id).Scan(&legacy)
	return legacy, err
}

func (s *Store) GetBook(ctx context.Context, id string) (model.Book, error) {
	b, err := scanBook(s.pool.QueryRow(ctx, `SELECT `+bookCols+` FROM books WHERE id=$1::uuid AND deleted_at IS NULL`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	if err != nil {
		return b, err
	}
	if legacy, lerr := s.bookLegacyPDFBackground(ctx, id); lerr == nil {
		b.LegacyPDFBackground = legacy
	}
	if err := s.attachTags(ctx, &b); err != nil {
		return b, err
	}
	return b, nil
}

var ErrAssetNotFound = errors.New("asset not found")

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func countAssetReferences(ctx context.Context, q rowQuerier, key string) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM pages p JOIN books b ON b.id=p.book_id
		 WHERE b.deleted_at IS NULL AND p.bg_ref->>'object_key'=$1)
		+ (SELECT count(*) FROM books b WHERE b.deleted_at IS NULL AND b.cover_path=$1)
		+ (SELECT count(*) FROM elements e JOIN books b ON b.id=e.book_id
		 WHERE b.deleted_at IS NULL AND NOT e.deleted
		   AND e.data->>'attachment' IS NOT NULL
		   AND ('assets/' || lower(e.data->>'attachment')) = lower($1))`, key).Scan(&n)
	return n, err
}

func countActiveAssetOwners(ctx context.Context, q rowQuerier, key string) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT count(*) FROM book_assets ba
		JOIN books b ON b.id=ba.book_id
		WHERE b.deleted_at IS NULL AND ba.object_key=$1`, key).Scan(&n)
	return n, err
}

func countAssetReservations(ctx context.Context, q rowQuerier, key string) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT count(*) FROM asset_reservations WHERE object_key=$1`, key).Scan(&n)
	return n, err
}

func (s *Store) CountAssetReferences(ctx context.Context, key string) (int, error) {
	return countAssetReferences(ctx, s.pool, key)
}

func (s *Store) CountActiveAssetOwners(ctx context.Context, key string) (int, error) {
	return countActiveAssetOwners(ctx, s.pool, key)
}

func (s *Store) EnsureAsset(ctx context.Context, key string) error {
	if key == "" {
		return nil
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO assets(object_key, state) VALUES($1, 'active')
		ON CONFLICT (object_key) DO UPDATE SET state='active', updated_at=now()
		WHERE assets.state <> 'active'`, key)
	return err
}

// ReserveAsset pins an asset for an in-flight import while ensuring the blob is
// present. The blob callback and reservation row are serialized under the same
// per-asset advisory lock used by reclamation.
func (s *Store) ReserveAsset(ctx context.Context, ownerID, key string, ensureBlob func(context.Context) error) error {
	if ownerID == "" {
		return errors.New("reservation owner is required")
	}
	if key == "" {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
		return err
	}
	if ensureBlob != nil {
		if err := ensureBlob(ctx); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO assets(object_key, state) VALUES($1, 'active')
		ON CONFLICT (object_key) DO UPDATE SET state='active', updated_at=now()`, key); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO asset_reservations(owner_id, object_key) VALUES($1, $2)
		ON CONFLICT DO NOTHING`, ownerID, key); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ReleaseAssetReservations(ctx context.Context, ownerID string) error {
	if ownerID == "" {
		return nil
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM asset_reservations WHERE owner_id=$1`, ownerID)
	return err
}

// PurgeStaleAssetReservations removes reservations left by crashed or finished
// imports and durably enqueues their keys for a fresh reclaim check.
func (s *Store) PurgeStaleAssetReservations(ctx context.Context, olderThan time.Time) error {
	_, err := s.pool.Exec(ctx, `WITH purged AS (
		DELETE FROM asset_reservations ar
		WHERE ar.created_at < $1
		   OR NOT EXISTS (SELECT 1 FROM uploads u WHERE u.id::text = ar.owner_id)
		   OR (
			EXISTS (SELECT 1 FROM jobs j WHERE j.kind='import_upload'
				AND j.args->>'upload_id' = ar.owner_id AND j.state IN ('done', 'failed'))
			AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.kind='import_upload'
				AND j.args->>'upload_id' = ar.owner_id AND j.state IN ('pending', 'running'))
		   )
		RETURNING object_key
	)
	INSERT INTO asset_reclaim_queue(object_key, enqueued_at)
	SELECT DISTINCT object_key, now() FROM purged
	ON CONFLICT (object_key) DO UPDATE SET enqueued_at=now()`, olderThan)
	return err
}

func (s *Store) RecordBookAsset(ctx context.Context, bookID, key string) error {
	return s.RegisterBookAsset(ctx, bookID, key, nil)
}

// RegisterBookAsset serializes asset ownership registration with book deletion
// and asset reclamation. The blob callback runs while the book row is locked
// so a racing delete cannot leave an orphan asset behind.
func (s *Store) RegisterBookAsset(ctx context.Context, bookID, key string, ensureBlob func(context.Context) error) error {
	if key == "" {
		return errors.New("asset key is required")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var lockedID string
	err = tx.QueryRow(ctx, `SELECT id::text FROM books WHERE id=$1::uuid AND deleted_at IS NULL FOR SHARE`, bookID).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
		return err
	}
	if ensureBlob != nil {
		if err := ensureBlob(ctx); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO assets(object_key, state) VALUES($1, 'active')
		ON CONFLICT (object_key) DO UPDATE SET state='active', updated_at=now()`, key); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO book_assets(book_id, object_key) VALUES($1::uuid, $2)
		ON CONFLICT DO NOTHING`, bookID, key); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReclaimAssetIfUnused checks references and ownership while holding the
// per-asset advisory lock and deletes the blob before removing its lifecycle
// row. If blob deletion fails the row is left in 'deleting' state for retry.
func (s *Store) ReclaimAssetIfUnused(ctx context.Context, key string, deleteBlob func(context.Context, string) error) (bool, error) {
	if key == "" {
		return false, nil
	}
	owners, err := s.CountActiveAssetOwners(ctx, key)
	if err != nil {
		return false, err
	}
	if owners != 0 {
		_, delErr := s.pool.Exec(ctx, `DELETE FROM asset_reclaim_queue WHERE object_key=$1`, key)
		return false, delErr
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
		return false, err
	}
	refs, err := countAssetReferences(ctx, tx, key)
	if err != nil {
		return false, err
	}
	owners, err = countActiveAssetOwners(ctx, tx, key)
	if err != nil {
		return false, err
	}
	if refs != 0 || owners != 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM asset_reclaim_queue WHERE object_key=$1`, key); err != nil {
			return false, err
		}
		if err := tx.Commit(ctx); err != nil {
			return false, err
		}
		return false, nil
	}
	reservations, err := countAssetReservations(ctx, tx, key)
	if err != nil {
		return false, err
	}
	if reservations != 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO asset_reclaim_queue(object_key, enqueued_at)
			VALUES($1, now()) ON CONFLICT (object_key) DO UPDATE SET enqueued_at=now()`, key); err != nil {
			return false, err
		}
		if err := tx.Commit(ctx); err != nil {
			return false, err
		}
		return false, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO assets(object_key, state, updated_at) VALUES($1, 'deleting', now())
		ON CONFLICT (object_key) DO UPDATE SET state='deleting', updated_at=now()`, key); err != nil {
		return false, err
	}
	if deleteBlob != nil {
		if err := deleteBlob(ctx, key); err != nil {
			if cerr := tx.Commit(ctx); cerr != nil {
				return false, cerr
			}
			return false, err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM assets WHERE object_key=$1`, key); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM asset_reclaim_queue WHERE object_key=$1`, key); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) ListAssetReclaimQueue(ctx context.Context, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT object_key FROM asset_reclaim_queue
		ORDER BY enqueued_at, object_key LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, rows.Err()
}

func (s *Store) ListDeletingAssets(ctx context.Context, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT object_key FROM assets
		WHERE state='deleting' ORDER BY updated_at, object_key LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, rows.Err()
}

func (s *Store) ListBookAssetKeys(ctx context.Context, bookID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT key FROM (
		SELECT object_key AS key FROM book_assets WHERE book_id=$1::uuid
		UNION ALL
		SELECT cover_path FROM books WHERE id=$1::uuid AND deleted_at IS NULL AND cover_path <> ''
		UNION ALL
		SELECT COALESCE(p.bg_ref->>'object_key', '') FROM pages p
			JOIN books b ON b.id=p.book_id AND b.deleted_at IS NULL
			WHERE p.book_id=$1::uuid
		UNION ALL
		SELECT COALESCE('assets/' || lower(e.data->>'attachment'), '') FROM elements e
			JOIN books b ON b.id=e.book_id AND b.deleted_at IS NULL
			WHERE e.book_id=$1::uuid AND NOT e.deleted
		UNION ALL
		SELECT COALESCE('assets/' || lower(o.payload->>'attachment'), '') FROM ops o
			JOIN books b ON b.id=o.book_id AND b.deleted_at IS NULL
			WHERE o.book_id=$1::uuid AND o.kind='upsert'
	) keys WHERE key <> '' ORDER BY key`, bookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, rows.Err()
}

func (s *Store) GetBookBySHA(ctx context.Context, sha string) (model.Book, error) {
	b, err := scanBook(s.pool.QueryRow(ctx, `SELECT `+bookCols+` FROM books WHERE sha256=$1 AND deleted_at IS NULL`, sha))
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	if err != nil {
		return b, err
	}
	if legacy, lerr := s.bookLegacyPDFBackground(ctx, b.ID); lerr == nil {
		b.LegacyPDFBackground = legacy
	}
	if err := s.attachTags(ctx, &b); err != nil {
		return b, err
	}
	return b, nil
}

func (s *Store) ListBooks(ctx context.Context, folder, tag, q, sortBy string, limit, offset int) ([]model.Book, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	args := []any{}
	var conds []string
	conds = append(conds, `b.deleted_at IS NULL`)
	if folder != "" {
		args = append(args, folder)
		n := len(args)
		conds = append(conds, fmt.Sprintf(`b.folder_id IN (
			WITH RECURSIVE d AS (SELECT id FROM folders WHERE id=$%d::uuid
			UNION ALL SELECT f.id FROM folders f JOIN d ON f.parent_id=d.id)
			SELECT id FROM d)`, n))
	}
	if tag != "" {
		args = append(args, tag)
		n := len(args)
		conds = append(conds, fmt.Sprintf(`EXISTS (SELECT 1 FROM book_tags bt JOIN tags t ON t.id=bt.tag_id WHERE bt.book_id=b.id AND t.name=$%d)`, n))
	}
	if q != "" {
		args = append(args, "%"+q+"%")
		n := len(args)
		nq := search.Normalize(q)
		args = append(args, "%"+search.EscapeLike(nq)+"%")
		m := len(args)
		conds = append(conds, fmt.Sprintf(`(b.title ILIKE $%d OR b.author ILIKE $%d OR EXISTS (SELECT 1 FROM pages p WHERE p.book_id=b.id AND p.search_text LIKE $%d ESCAPE '\'))`, n, n, m))
	}
	order := "b.created_at DESC, b.id"
	switch sortBy {
	case "title":
		order = "b.title ASC, b.id"
	case "updated":
		order = "b.updated_at DESC, b.id"
	case "created":
		order = "b.created_at DESC, b.id"
	}
	args = append(args, limit, offset)
	sql := fmt.Sprintf(`SELECT %s FROM books b WHERE %s ORDER BY %s LIMIT $%d OFFSET $%d`,
		prefixCols("b."), strings.Join(conds, " AND "), order, len(args)-1, len(args))
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Book
	for rows.Next() {
		b, err := scanBook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if legacy, lerr := s.bookLegacyPDFBackground(ctx, out[i].ID); lerr == nil {
			out[i].LegacyPDFBackground = legacy
		}
		if err := s.attachTags(ctx, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func prefixCols(p string) string {
	cols := []string{"id::text", "title", "author", "folder_id::text", "source_kind", "sha256", "page_count", "cover_path", "lang", "meta", "created_at", "updated_at"}
	for i, c := range cols {
		if strings.Contains(c, "::text") {
			parts := strings.SplitN(c, "::text", 2)
			cols[i] = p + parts[0] + "::text"
		} else {
			cols[i] = p + c
		}
	}
	return strings.Join(cols, ", ")
}

func (s *Store) UpdateBook(ctx context.Context, id string, title, author *string, folderSet bool, folderID *string, tags []string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var lockedID string
	err = tx.QueryRow(ctx, `SELECT id::text FROM books WHERE id=$1::uuid AND deleted_at IS NULL FOR UPDATE`, id).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if title != nil {
		tag, err := tx.Exec(ctx, `UPDATE books SET title=$2, updated_at=now() WHERE id=$1::uuid AND deleted_at IS NULL`, id, *title)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
	}
	if author != nil {
		tag, err := tx.Exec(ctx, `UPDATE books SET author=$2, updated_at=now() WHERE id=$1::uuid AND deleted_at IS NULL`, id, *author)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
	}
	if folderSet {
		tag, err := tx.Exec(ctx, `UPDATE books SET folder_id=$2::uuid, updated_at=now() WHERE id=$1::uuid AND deleted_at IS NULL`, id, folderID)
		if err != nil {
			if isForeignKeyViolation(err) {
				return ErrFolderNotFound
			}
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
	}
	if tags != nil {
		if _, err := tx.Exec(ctx, `DELETE FROM book_tags WHERE book_id=$1::uuid`, id); err != nil {
			return err
		}
		for _, raw := range tags {
			name := strings.TrimSpace(raw)
			if name == "" {
				continue
			}
			var tid string
			err := tx.QueryRow(ctx, `SELECT id::text FROM tags WHERE name=$1`, name).Scan(&tid)
			if errors.Is(err, pgx.ErrNoRows) {
				tid = uuid.NewString()
				_, err = tx.Exec(ctx, `INSERT INTO tags(id, name) VALUES($1::uuid, $2)`, tid, name)
			}
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO book_tags(book_id, tag_id) VALUES($1::uuid, $2::uuid) ON CONFLICT DO NOTHING`, id, tid); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) DeleteBook(ctx context.Context, id string) error {
	_, err := s.DeleteBookAndListAssets(ctx, id)
	return err
}

// DeleteBookAndListAssets soft-deletes the book, collects every owned or
// referenced asset key, and removes ownership rows in one transaction while
// holding the books row lock.
func (s *Store) DeleteBookAndListAssets(ctx context.Context, id string) ([]string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE books SET deleted_at=now(), updated_at=now() WHERE id=$1::uuid AND deleted_at IS NULL`, id)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	var lockedID string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM books WHERE id=$1::uuid FOR UPDATE`, id).Scan(&lockedID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT key FROM (
		SELECT object_key AS key FROM book_assets WHERE book_id=$1::uuid
		UNION ALL
		SELECT cover_path FROM books WHERE id=$1::uuid AND cover_path <> ''
		UNION ALL
		SELECT COALESCE(p.bg_ref->>'object_key', '') FROM pages p WHERE p.book_id=$1::uuid
		UNION ALL
		SELECT COALESCE('assets/' || lower(e.data->>'attachment'), '') FROM elements e
			WHERE e.book_id=$1::uuid AND NOT e.deleted AND e.data->>'attachment' IS NOT NULL
		UNION ALL
		SELECT COALESCE('assets/' || lower(o.payload->>'attachment'), '') FROM ops o
			WHERE o.book_id=$1::uuid AND o.kind='upsert' AND o.payload->>'attachment' IS NOT NULL
	) keys WHERE key <> '' ORDER BY key`, id)
	if err != nil {
		return nil, err
	}
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return nil, err
		}
		keys = append(keys, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM book_assets WHERE book_id=$1::uuid`, id); err != nil {
		return nil, err
	}
	for _, key := range keys {
		if _, err := tx.Exec(ctx, `INSERT INTO asset_reclaim_queue(object_key, enqueued_at)
			VALUES($1, now()) ON CONFLICT (object_key) DO UPDATE SET enqueued_at=now()`, key); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return keys, nil
}

func (s *Store) ListTags(ctx context.Context) ([]map[string]any, error) {
	rows, err := s.pool.Query(ctx, `SELECT t.id::text, t.name, count(bt.book_id) FILTER (WHERE b.deleted_at IS NULL)
		FROM tags t LEFT JOIN book_tags bt ON bt.tag_id=t.id
		LEFT JOIN books b ON b.id=bt.book_id
		GROUP BY t.id, t.name ORDER BY t.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var id, name string
		var n int
		if err := rows.Scan(&id, &name, &n); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "name": name, "count": n})
	}
	return out, rows.Err()
}

func (s *Store) GetPage(ctx context.Context, bookID string, idx int) (model.Page, error) {
	var p model.Page
	var bg, words []byte
	err := s.pool.QueryRow(ctx, `SELECT p.book_id::text, p.idx, p.width_pt, p.height_pt, p.bg_ref, p.text,
		p.search_text, p.text_source, p.text_revision, p.words
		FROM pages p JOIN books b ON b.id=p.book_id AND b.deleted_at IS NULL
		WHERE p.book_id=$1::uuid AND p.idx=$2`, bookID, idx).Scan(
		&p.BookID, &p.Idx, &p.WidthPt, &p.HeightPt, &bg, &p.Text, &p.SearchText, &p.TextSource, &p.TextRevision, &words)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.BgRef = bg
	if len(words) > 0 {
		_ = json.Unmarshal(words, &p.Words)
	}
	return p, nil
}

func (s *Store) ListOutlines(ctx context.Context, bookID string) ([]model.OutlineNode, error) {
	var active bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM books WHERE id=$1::uuid AND deleted_at IS NULL)`, bookID).Scan(&active); err != nil {
		return nil, err
	}
	if !active {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `SELECT node_id::text, parent_id::text, title, page_idx, sort_key
		FROM outlines WHERE book_id=$1::uuid ORDER BY sort_key, node_id`, bookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var flat []model.OutlineNode
	for rows.Next() {
		var n model.OutlineNode
		if err := rows.Scan(&n.ID, &n.ParentID, &n.Title, &n.PageIdx, &n.SortKey); err != nil {
			return nil, err
		}
		flat = append(flat, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	byParent := map[string][]model.OutlineNode{}
	ids := map[string]bool{}
	for _, n := range flat {
		ids[n.ID] = true
	}
	for _, n := range flat {
		key := ""
		if n.ParentID != nil && ids[*n.ParentID] {
			key = *n.ParentID
		}
		byParent[key] = append(byParent[key], n)
	}
	var build func(key string) []model.OutlineNode
	build = func(key string) []model.OutlineNode {
		nodes := byParent[key]
		for i := range nodes {
			nodes[i].Children = build(nodes[i].ID)
		}
		return nodes
	}
	out := build("")
	if out == nil {
		out = []model.OutlineNode{}
	}
	return out, nil
}
