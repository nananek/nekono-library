package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nananek/nekono-library/server/internal/model"
)

var (
	ErrUploadNotOpen = errors.New("upload not open")
	ErrUploadExpired = errors.New("upload expired")
)

func (s *Store) InsertUpload(ctx context.Context, u model.Upload) error {
	meta, _ := json.Marshal(u.Metadata)
	if len(meta) == 0 || string(meta) == "null" {
		meta = []byte("{}")
	}
	parts, _ := json.Marshal(u.Parts)
	if len(parts) == 0 || string(parts) == "null" {
		parts = []byte("{}")
	}
	mode := u.Mode
	if mode == "" {
		if u.MultipartID == "staged" {
			mode = "legacy_staged"
		} else {
			mode = "multipart"
		}
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO uploads(id, state, filename, size, sha256, received, object_key, metadata,
		job_id, expires_at, created_at, chunk_size, multipart_id, parts, mode, version, base_size, final_sha256,
		completed_at, importing_at)
		VALUES($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9::uuid, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)`,
		u.ID, u.State, u.Filename, u.Size, u.SHA256, u.Received, u.ObjectKey, meta, u.JobID,
		u.ExpiresAt, u.CreatedAt, u.ChunkSize, u.MultipartID, parts, mode, u.Version, u.BaseSize, u.FinalSHA256,
		u.CompletedAt, u.ImportingAt)
	return err
}

func scanUpload(row interface{ Scan(...any) error }) (model.Upload, error) {
	var u model.Upload
	var meta, parts []byte
	var size, received, chunk, version, baseSize int64
	err := row.Scan(&u.ID, &u.State, &u.Filename, &size, &u.SHA256, &received, &u.ObjectKey, &meta,
		&u.JobID, &u.ExpiresAt, &u.CreatedAt, &chunk, &u.MultipartID, &parts, &u.Mode, &version, &baseSize, &u.FinalSHA256,
		&u.CompletedAt, &u.ImportingAt)
	if err != nil {
		return u, err
	}
	u.Size = size
	u.Received = received
	u.ChunkSize = chunk
	u.Version = version
	u.BaseSize = baseSize
	if len(meta) > 0 {
		_ = json.Unmarshal(meta, &u.Metadata)
	}
	if len(parts) > 0 {
		_ = json.Unmarshal(parts, &u.Parts)
	}
	if u.Parts == nil {
		u.Parts = map[string]model.UploadPartInfo{}
	}
	return u, nil
}

const uploadCols = `id::text, state, filename, size, sha256, received, object_key, metadata, job_id::text, expires_at, created_at, chunk_size, multipart_id, parts, mode, version, base_size, final_sha256, completed_at, importing_at`

func (s *Store) GetUpload(ctx context.Context, id string) (model.Upload, error) {
	u, err := scanUpload(s.pool.QueryRow(ctx, `SELECT `+uploadCols+` FROM uploads WHERE id=$1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

// LockUpload serializes every lifecycle operation for one upload with a
// session advisory lock. The lock is held across storage I/O so delete,
// expiry cleanup and completion cannot interleave with a writer.
func (s *Store) LockUpload(ctx context.Context, id string) (func(), error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return nil, err
	}
	// Use a dedicated connection instead of the pool: callers hold this lock
	// across storage I/O and still need pooled connections for metadata
	// queries, so pool-backed lock waiters could exhaust the pool.
	conn, err := pgx.Connect(ctx, s.dsn)
	if err != nil {
		return nil, err
	}
	key := "upload:" + parsed.String()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key); err != nil {
		_ = conn.Close(context.Background())
		return nil, err
	}
	unlocked := false
	return func() {
		if unlocked {
			return
		}
		unlocked = true
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key)
		_ = conn.Close(context.Background())
	}, nil
}

func (s *Store) RegisterUploadObject(ctx context.Context, uploadID, key string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
		VALUES($1, $2::uuid, 'pending', now(), now())
		ON CONFLICT (object_key) DO NOTHING`, key, uploadID)
	return err
}

func (s *Store) MarkUploadObjectReclaim(ctx context.Context, uploadID, key string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
		VALUES($1, $2::uuid, 'reclaim', now(), now())
		ON CONFLICT (object_key) DO UPDATE SET upload_id=EXCLUDED.upload_id, state='reclaim', updated_at=now()`, key, uploadID)
	return err
}

func (s *Store) SetUploadMultipartID(ctx context.Context, id, multipartID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE uploads SET multipart_id=$2 WHERE id=$1::uuid`, id, multipartID)
	return err
}

func (s *Store) SetUploadPart(ctx context.Context, id string, part int, info model.UploadPartInfo) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var partsRaw []byte
	err = tx.QueryRow(ctx, `SELECT parts FROM uploads WHERE id=$1::uuid FOR UPDATE`, id).Scan(&partsRaw)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	parts := map[string]model.UploadPartInfo{}
	if len(partsRaw) > 0 {
		_ = json.Unmarshal(partsRaw, &parts)
	}
	parts[fmt.Sprintf("%d", part)] = info
	var total int64
	for _, p := range parts {
		total += p.Size
	}
	b, _ := json.Marshal(parts)
	if _, err := tx.Exec(ctx, `UPDATE uploads SET parts=$2, received=$3, version=version+1 WHERE id=$1::uuid`, id, b, total); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return total, nil
}

// CommitUploadPart updates part metadata under the upload row lock. The new
// versioned object is activated and any superseded object is moved to the
// durable reclaim queue in the same transaction.
func (s *Store) CommitUploadPart(ctx context.Context, id, partKey string, info model.UploadPartInfo, setMultipartID string, now time.Time) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var state string
	var expiresAt time.Time
	var partsRaw []byte
	var version int64
	err = tx.QueryRow(ctx, `SELECT state, expires_at, parts, version FROM uploads WHERE id=$1::uuid FOR UPDATE`, id).Scan(&state, &expiresAt, &partsRaw, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	if state != "open" {
		return 0, ErrUploadNotOpen
	}
	if now.After(expiresAt) {
		return 0, ErrUploadExpired
	}
	parts := map[string]model.UploadPartInfo{}
	if len(partsRaw) > 0 {
		_ = json.Unmarshal(partsRaw, &parts)
	}
	if old, ok := parts[partKey]; ok && old.Key != "" && old.Key != info.Key {
		if _, err := tx.Exec(ctx, `UPDATE upload_reclaim_queue SET state='reclaim', updated_at=now()
			WHERE object_key=$1 AND state IN ('pending', 'active')`, old.Key); err != nil {
			return 0, err
		}
	}
	if info.Seq == 0 {
		info.Seq = version + 1
	}
	parts[partKey] = info
	var total int64
	for _, p := range parts {
		total += p.Size
	}
	b, _ := json.Marshal(parts)
	if _, err := tx.Exec(ctx, `UPDATE uploads SET parts=$2, received=$3, version=version+1,
		multipart_id=CASE WHEN $4 <> '' THEN $4 ELSE multipart_id END WHERE id=$1::uuid`, id, b, total, setMultipartID); err != nil {
		return 0, err
	}
	if info.Key != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
			VALUES($1, $2::uuid, 'active', now(), now())
			ON CONFLICT (object_key) DO UPDATE SET upload_id=EXCLUDED.upload_id, state='active', updated_at=now()`, info.Key, id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return total, nil
}

type UploadValidationError struct {
	Message string
}

func (e *UploadValidationError) Error() string { return e.Message }

func uploadValidationError(message string) error {
	return &UploadValidationError{Message: message}
}

// UploadIsLegacyStaged identifies staged uploads created before migration
// 005. Their bytes live in one mutable object and their parts have no
// versioned keys or digests, so they cannot be verified or completed safely.
func UploadIsLegacyStaged(u model.Upload) bool {
	if u.Mode == "legacy_staged" {
		return true
	}
	return u.Mode != "chunked" && u.MultipartID == "staged"
}

func UploadUsesLegacyMultipart(u model.Upload) bool {
	return u.Mode != "chunked" && u.Mode != "legacy_staged" && u.MultipartID != "" &&
		u.MultipartID != "staged" && u.MultipartID != "chunked"
}

const defaultUploadChunkSize = int64(16 << 20)

// ValidateChunkedUpload checks span continuity, declared size and digest
// presence using only persistent metadata.
func ValidateChunkedUpload(u model.Upload) error {
	if UploadIsLegacyStaged(u) {
		return uploadValidationError("upload requires re-upload")
	}
	type span struct{ off, size int64 }
	spans := make([]span, 0, len(u.Parts))
	for _, p := range u.Parts {
		if p.Size < 0 || p.Offset < 0 || p.Offset > u.Size || p.Size > u.Size-p.Offset {
			return uploadValidationError("uploaded byte ranges are invalid")
		}
		if p.Key != "" && p.Size <= 0 {
			return uploadValidationError("uploaded byte ranges are invalid")
		}
		if p.Size > 0 && len(p.SHA256) != 64 {
			return uploadValidationError("uploaded part digest is missing")
		}
		if p.Key == "" && p.Size > 0 && u.BaseSize <= 0 {
			return uploadValidationError("staged upload is missing or has wrong size")
		}
		if p.Size > 0 {
			spans = append(spans, span{p.Offset, p.Size})
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].off < spans[j].off })
	var cur int64
	for _, sp := range spans {
		if sp.off > cur {
			return uploadValidationError("uploaded byte ranges are not contiguous")
		}
		end := sp.off + sp.size
		if end > cur {
			cur = end
		}
	}
	if cur != u.Size {
		return uploadValidationError("received size does not match declared size")
	}
	return nil
}

func ValidateLegacyMultipartUpload(u model.Upload) error {
	if u.Size <= 0 || u.Size > 4<<30 {
		return uploadValidationError("upload size is invalid")
	}
	chunk := u.ChunkSize
	if chunk <= 0 {
		chunk = defaultUploadChunkSize
	}
	required64 := (u.Size + chunk - 1) / chunk
	if required64 < 1 {
		required64 = 1
	}
	if required64 > 1<<20 {
		return uploadValidationError("upload part count is invalid")
	}
	required := int(required64)
	var total int64
	for i := 1; i <= required; i++ {
		info, ok := u.Parts[fmt.Sprintf("%d", i)]
		if !ok {
			return uploadValidationError(fmt.Sprintf("part %d is missing", i))
		}
		wantSize := chunk
		if i == required {
			wantSize = u.Size - int64(required-1)*chunk
		}
		wantOff := int64(i-1) * chunk
		if info.Size != wantSize {
			return uploadValidationError(fmt.Sprintf("part %d has wrong size", i))
		}
		if info.Offset != wantOff {
			return uploadValidationError("uploaded byte ranges are not contiguous")
		}
		if len(info.SHA256) != 64 {
			return uploadValidationError(fmt.Sprintf("part %d digest is missing", i))
		}
		total += info.Size
	}
	if total != u.Size {
		return uploadValidationError("received size does not match declared size")
	}
	return nil
}

func validateUploadForComplete(u model.Upload) error {
	if UploadUsesLegacyMultipart(u) {
		return ValidateLegacyMultipartUpload(u)
	}
	return ValidateChunkedUpload(u)
}

func (s *Store) BeginUploadFinalizing(ctx context.Context, id string, now time.Time) (model.Upload, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.Upload{}, err
	}
	defer tx.Rollback(ctx)
	u, err := scanUpload(tx.QueryRow(ctx, `SELECT `+uploadCols+` FROM uploads WHERE id=$1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNotFound
	}
	if err != nil {
		return u, err
	}
	if u.State == "finalizing" {
		if err := tx.Commit(ctx); err != nil {
			return u, err
		}
		return u, nil
	}
	if u.State != "open" {
		return u, ErrUploadNotOpen
	}
	if now.After(u.ExpiresAt) {
		return u, ErrUploadExpired
	}
	if _, err := tx.Exec(ctx, `UPDATE uploads SET state='finalizing', version=version+1 WHERE id=$1::uuid`, id); err != nil {
		return u, err
	}
	u.State = "finalizing"
	if err := tx.Commit(ctx); err != nil {
		return u, err
	}
	return u, nil
}

func (s *Store) FinishUploadFinalization(ctx context.Context, id string, baseSize int64, abortMultipartID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	u, err := scanUpload(tx.QueryRow(ctx, `SELECT `+uploadCols+` FROM uploads WHERE id=$1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if u.State != "finalizing" {
		if u.State == "open" && u.Mode == "chunked" && u.MultipartID == "staged" && u.BaseSize == baseSize {
			return nil
		}
		return ErrUploadNotOpen
	}
	if abortMultipartID != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO upload_multipart_aborts(object_key, multipart_id, upload_id, created_at, updated_at)
			VALUES($1, $2, $3::uuid, now(), now())
			ON CONFLICT (object_key, multipart_id) DO UPDATE SET upload_id=EXCLUDED.upload_id, updated_at=now()`,
			u.ObjectKey, abortMultipartID, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE uploads SET state='open', mode='chunked', multipart_id='staged', base_size=$2, version=version+1
		WHERE id=$1::uuid`, id, baseSize); err != nil {
		return err
	}
	if baseSize > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
			VALUES($1, $2::uuid, 'active', now(), now())
			ON CONFLICT (object_key) DO UPDATE SET upload_id=EXCLUDED.upload_id, state='active', updated_at=now()`, u.ObjectKey, id); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) BeginUploadCompleting(ctx context.Context, id string, metadata map[string]any, now time.Time) (model.Upload, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.Upload{}, err
	}
	defer tx.Rollback(ctx)
	u, err := scanUpload(tx.QueryRow(ctx, `SELECT `+uploadCols+` FROM uploads WHERE id=$1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNotFound
	}
	if err != nil {
		return u, err
	}
	if u.State == "completing" {
		if err := validateUploadForComplete(u); err != nil {
			return u, err
		}
		if err := tx.Commit(ctx); err != nil {
			return u, err
		}
		return u, nil
	}
	if u.State != "open" {
		return u, ErrUploadNotOpen
	}
	if now.After(u.ExpiresAt) {
		return u, ErrUploadExpired
	}
	if err := validateUploadForComplete(u); err != nil {
		return u, err
	}
	meta, _ := json.Marshal(metadata)
	if len(meta) == 0 || string(meta) == "null" {
		meta = []byte("{}")
	}
	if _, err := tx.Exec(ctx, `UPDATE uploads SET state='completing', metadata=$2, final_sha256='', version=version+1 WHERE id=$1::uuid`, id, meta); err != nil {
		return u, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
		VALUES($1, $2::uuid, 'pending', now(), now())
		ON CONFLICT (object_key) DO UPDATE SET updated_at=now(),
		state=CASE WHEN upload_reclaim_queue.state='active' THEN 'active' ELSE 'pending' END`, u.ObjectKey, id); err != nil {
		return u, err
	}
	finalKey := "uploads/" + id + ".v-final"
	if _, err := tx.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
		VALUES($1, $2::uuid, 'pending', now(), now())
		ON CONFLICT (object_key) DO UPDATE SET updated_at=now(),
		state=CASE WHEN upload_reclaim_queue.state='active' THEN 'active' ELSE 'pending' END`, finalKey, id); err != nil {
		return u, err
	}
	u.State = "completing"
	u.Metadata = metadata
	if err := tx.Commit(ctx); err != nil {
		return u, err
	}
	return u, nil
}

// RecordUploadFinal persists the verified final-object receipt before the
// base object is overwritten. Retries can then validate and reuse the
// versioned final object without depending on the original base bytes.
func (s *Store) RecordUploadFinal(ctx context.Context, id, finalKey, finalSHA string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	u, err := scanUpload(tx.QueryRow(ctx, `SELECT `+uploadCols+` FROM uploads WHERE id=$1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if u.State != "completing" {
		return ErrUploadNotOpen
	}
	if _, err := tx.Exec(ctx, `UPDATE uploads SET final_sha256=$2, version=version+1 WHERE id=$1::uuid`, id, finalSHA); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
		VALUES($1, $2::uuid, 'active', now(), now())
		ON CONFLICT (object_key) DO UPDATE SET upload_id=EXCLUDED.upload_id, state='active', updated_at=now()`, finalKey, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) FinalizeCompletedUpload(ctx context.Context, id string) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	u, err := scanUpload(tx.QueryRow(ctx, `SELECT `+uploadCols+` FROM uploads WHERE id=$1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if u.State != "completing" {
		return "", ErrUploadNotOpen
	}
	jobID := uuid.NewString()
	args, _ := json.Marshal(map[string]any{"upload_id": id})
	if _, err := tx.Exec(ctx, `INSERT INTO jobs(id, kind, args, state) VALUES($1::uuid, 'import_upload', $2, 'pending')`, jobID, args); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE uploads SET state='completed', job_id=$2::uuid, completed_at=now(), importing_at=NULL, version=version+1 WHERE id=$1::uuid`, id, jobID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
		VALUES($1, $2::uuid, 'active', now(), now())
		ON CONFLICT (object_key) DO UPDATE SET upload_id=EXCLUDED.upload_id, state='active', updated_at=now()`, u.ObjectKey, id); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE upload_reclaim_queue SET state='reclaim', updated_at=now()
		WHERE upload_id=$1::uuid AND object_key <> $2 AND state IN ('active', 'pending')`, id, u.ObjectKey); err != nil {
		return "", err
	}
	for _, p := range u.Parts {
		if p.Key == "" || p.Key == u.ObjectKey {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
			VALUES($1, $2::uuid, 'reclaim', now(), now())
			ON CONFLICT (object_key) DO UPDATE SET state='reclaim', updated_at=now()`, p.Key, id); err != nil {
			return "", err
		}
	}
	finalKey := "uploads/" + id + ".v-final"
	if _, err := tx.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
		VALUES($1, $2::uuid, 'reclaim', now(), now())
		ON CONFLICT (object_key) DO UPDATE SET state='reclaim', updated_at=now()`, finalKey, id); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return jobID, nil
}

func (s *Store) RevertUploadCompletingToOpen(ctx context.Context, id string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	u, err := scanUpload(tx.QueryRow(ctx, `SELECT `+uploadCols+` FROM uploads WHERE id=$1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if u.State != "completing" {
		return ErrUploadNotOpen
	}
	if _, err := tx.Exec(ctx, `UPDATE uploads SET state='open', final_sha256='', version=version+1 WHERE id=$1::uuid`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM upload_reclaim_queue WHERE object_key=$1 AND state='pending'`, u.ObjectKey); err != nil {
		return err
	}
	finalKey := "uploads/" + id + ".v-final"
	if _, err := tx.Exec(ctx, `DELETE FROM upload_reclaim_queue WHERE object_key=$1 AND state='pending'`, finalKey); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) RevertCompletingToStagedBase(ctx context.Context, id string, baseSize int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	u, err := scanUpload(tx.QueryRow(ctx, `SELECT `+uploadCols+` FROM uploads WHERE id=$1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if u.State != "completing" {
		return ErrUploadNotOpen
	}
	if _, err := tx.Exec(ctx, `UPDATE uploads SET state='open', mode='chunked', multipart_id='staged', base_size=$2, final_sha256='', version=version+1
		WHERE id=$1::uuid`, id, baseSize); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
		VALUES($1, $2::uuid, 'active', now(), now())
		ON CONFLICT (object_key) DO UPDATE SET upload_id=EXCLUDED.upload_id, state='active', updated_at=now()`, u.ObjectKey, id); err != nil {
		return err
	}
	finalKey := "uploads/" + id + ".v-final"
	if _, err := tx.Exec(ctx, `DELETE FROM upload_reclaim_queue WHERE object_key=$1 AND state='pending'`, finalKey); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) CompleteUpload(ctx context.Context, id string, metadata map[string]any, jobID string) error {
	meta, _ := json.Marshal(metadata)
	if len(meta) == 0 || string(meta) == "null" {
		meta = []byte("{}")
	}
	tag, err := s.pool.Exec(ctx, `UPDATE uploads SET state='completed', metadata=$2, job_id=$3::uuid,
		completed_at=now(), importing_at=NULL WHERE id=$1::uuid AND state='open'`,
		id, meta, jobID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// BeginUploadImporting leases a finalized upload to the import worker. The
// completed timestamp is preserved, while importing_at is refreshed so a
// live import is never mistaken for a crashed one by stale-upload cleanup.
func (s *Store) BeginUploadImporting(ctx context.Context, id string) (model.Upload, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.Upload{}, err
	}
	defer tx.Rollback(ctx)
	u, err := scanUpload(tx.QueryRow(ctx, `SELECT `+uploadCols+` FROM uploads WHERE id=$1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNotFound
	}
	if err != nil {
		return u, err
	}
	now := time.Now()
	switch u.State {
	case "completed":
		if u.CompletedAt == nil {
			u.CompletedAt = &now
		}
		u.State = "importing"
		u.ImportingAt = &now
		if _, err := tx.Exec(ctx, `UPDATE uploads SET state='importing', completed_at=COALESCE(completed_at, $2), importing_at=$2, version=version+1
			WHERE id=$1::uuid`, id, now); err != nil {
			return u, err
		}
	case "importing":
		u.ImportingAt = &now
		if _, err := tx.Exec(ctx, `UPDATE uploads SET importing_at=$2, version=version+1 WHERE id=$1::uuid`, id, now); err != nil {
			return u, err
		}
	default:
		return u, ErrUploadNotOpen
	}
	if err := tx.Commit(ctx); err != nil {
		return u, err
	}
	return u, nil
}

func (s *Store) DeleteUpload(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM uploads WHERE id=$1::uuid`, id)
	return err
}

// RemoveUpload locks and deletes the upload row while durably moving every
// owned object to the reclaim queue in the same transaction.
func (s *Store) RemoveUpload(ctx context.Context, id string) (model.Upload, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return model.Upload{}, err
	}
	defer tx.Rollback(ctx)
	u, err := scanUpload(tx.QueryRow(ctx, `SELECT `+uploadCols+` FROM uploads WHERE id=$1::uuid FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNotFound
	}
	if err != nil {
		return u, err
	}
	if _, err := tx.Exec(ctx, `UPDATE upload_reclaim_queue SET state='reclaim', updated_at=now()
		WHERE upload_id=$1::uuid AND state IN ('pending', 'active')`, id); err != nil {
		return u, err
	}
	keys := map[string]string{u.ObjectKey: "", "uploads/" + id + ".v-final": ""}
	if UploadUsesLegacyMultipart(u) && u.MultipartID != "" {
		keys[u.ObjectKey] = u.MultipartID
	}
	for _, p := range u.Parts {
		if p.Key != "" {
			keys[p.Key] = ""
		}
	}
	for key, multipartID := range keys {
		if _, err := tx.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at, multipart_id)
			VALUES($1, $2::uuid, 'reclaim', now(), now(), $3)
			ON CONFLICT (object_key) DO UPDATE SET upload_id=EXCLUDED.upload_id, state='reclaim', updated_at=now(),
			multipart_id=CASE WHEN $3 <> '' THEN $3 ELSE upload_reclaim_queue.multipart_id END`, key, id, multipartID); err != nil {
			return u, err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM uploads WHERE id=$1::uuid`, id); err != nil {
		return u, err
	}
	if err := tx.Commit(ctx); err != nil {
		return u, err
	}
	return u, nil
}

func (s *Store) ReclaimUploadObjects(ctx context.Context, uploadID string, limit int, deleteBlob func(context.Context, string) error, abortMultipart func(context.Context, string, string) error) (int, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT object_key, multipart_id FROM upload_reclaim_queue
		WHERE upload_id=$1::uuid AND state='reclaim' ORDER BY updated_at, object_key LIMIT $2`, uploadID, limit)
	if err != nil {
		return 0, err
	}
	type item struct{ key, multipartID string }
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.key, &it.multipartID); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	count := 0
	var firstErr error
	for _, it := range items {
		ok := true
		if it.multipartID != "" {
			if abortMultipart == nil {
				ok = false
			} else if err := abortMultipart(ctx, it.key, it.multipartID); err != nil {
				ok = false
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		if deleteBlob != nil {
			if err := deleteBlob(ctx, it.key); err != nil {
				ok = false
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		if !ok {
			continue
		}
		if _, err := s.pool.Exec(ctx, `DELETE FROM upload_reclaim_queue WHERE object_key=$1 AND state='reclaim'`, it.key); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		count++
	}
	return count, firstErr
}

func (s *Store) ReclaimUploadQueue(ctx context.Context, limit int, pendingBefore time.Time, deleteBlob func(context.Context, string) error, abortMultipart func(context.Context, string, string) error) (int, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT object_key, multipart_id FROM upload_reclaim_queue
		WHERE state='reclaim' OR (state='pending' AND updated_at < $1)
		ORDER BY updated_at, object_key LIMIT $2`, pendingBefore, limit)
	if err != nil {
		return 0, err
	}
	type item struct{ key, multipartID string }
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.key, &it.multipartID); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	count := 0
	var firstErr error
	for _, it := range items {
		ok := true
		if it.multipartID != "" {
			if abortMultipart == nil {
				ok = false
			} else if err := abortMultipart(ctx, it.key, it.multipartID); err != nil {
				ok = false
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		if deleteBlob != nil {
			if err := deleteBlob(ctx, it.key); err != nil {
				ok = false
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		if !ok {
			continue
		}
		if _, err := s.pool.Exec(ctx, `DELETE FROM upload_reclaim_queue WHERE object_key=$1 AND state IN ('reclaim', 'pending')`, it.key); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		count++
	}
	return count, firstErr
}

func (s *Store) ReclaimUploadMultipartAborts(ctx context.Context, uploadID string, limit int, abortMultipart func(context.Context, string, string) error) (int, error) {
	if abortMultipart == nil {
		return 0, errors.New("abort callback required")
	}
	if limit <= 0 {
		limit = 100
	}
	var (
		rows pgx.Rows
		err  error
	)
	if uploadID != "" {
		rows, err = s.pool.Query(ctx, `SELECT object_key, multipart_id FROM upload_multipart_aborts
			WHERE upload_id=$1::uuid ORDER BY updated_at, object_key, multipart_id LIMIT $2`, uploadID, limit)
	} else {
		rows, err = s.pool.Query(ctx, `SELECT object_key, multipart_id FROM upload_multipart_aborts
			ORDER BY updated_at, object_key, multipart_id LIMIT $1`, limit)
	}
	if err != nil {
		return 0, err
	}
	type item struct{ key, multipartID string }
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.key, &it.multipartID); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	count := 0
	var firstErr error
	for _, it := range items {
		if err := abortMultipart(ctx, it.key, it.multipartID); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if _, err := s.pool.Exec(ctx, `DELETE FROM upload_multipart_aborts WHERE object_key=$1 AND multipart_id=$2`, it.key, it.multipartID); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		count++
	}
	return count, firstErr
}

func (s *Store) ListExpiredUploads(ctx context.Context, before time.Time) ([]model.Upload, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+uploadCols+` FROM uploads
		WHERE state IN ('open','expired','finalizing','completing') AND expires_at < $1`, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Upload
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ListStaleCompletedUploads returns completed uploads that never started
// importing and importing uploads whose worker stopped without cleanup.
func (s *Store) ListStaleCompletedUploads(ctx context.Context, before time.Time) ([]model.Upload, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+uploadCols+` FROM uploads
		WHERE state IN ('completed','importing')
		AND COALESCE(importing_at, completed_at, created_at) < $1`, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Upload
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) CreateJob(ctx context.Context, kind string, args any) (string, error) {
	id := uuid.NewString()
	b, _ := json.Marshal(args)
	if len(b) == 0 || string(b) == "null" {
		b = []byte("{}")
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO jobs(id, kind, args, state) VALUES($1::uuid, $2, $3, 'pending')`, id, kind, b)
	return id, err
}

func scanJob(row interface{ Scan(...any) error }) (model.Job, error) {
	var j model.Job
	var args, result []byte
	err := row.Scan(&j.ID, &j.Kind, &args, &j.State, &j.Progress, &j.Error, &result, &j.CreatedAt, &j.StartedAt, &j.FinishedAt)
	if err != nil {
		return j, err
	}
	if len(args) > 0 {
		var a any
		if json.Unmarshal(args, &a) == nil {
			j.Args = a
		}
	}
	if len(result) > 0 {
		var r any
		if json.Unmarshal(result, &r) == nil {
			j.Result = r
		}
	}
	return j, nil
}

const jobCols = `id::text, kind, args, state, progress, error, result, created_at, started_at, finished_at`

func (s *Store) GetJob(ctx context.Context, id string) (model.Job, error) {
	j, err := scanJob(s.pool.QueryRow(ctx, `SELECT `+jobCols+` FROM jobs WHERE id=$1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return j, ErrNotFound
	}
	return j, err
}

func (s *Store) ClaimJob(ctx context.Context) (*model.Job, error) {
	conn, err := pgx.Connect(ctx, s.dsn)
	if err != nil {
		return nil, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		_ = conn.Close(context.Background())
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.Background())
			_ = conn.Close(context.Background())
		}
	}()
	row := tx.QueryRow(ctx, `SELECT `+jobCols+` FROM jobs WHERE state='pending'
		ORDER BY created_at ASC FOR UPDATE SKIP LOCKED LIMIT 1`)
	j, err := scanJob(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, "job:"+j.ID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE jobs SET state='running', started_at=now() WHERE id=$1::uuid`, j.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	committed = true
	s.registerJobLock(j.ID, conn)
	j.State = "running"
	return &j, nil
}

func (s *Store) registerJobLock(jobID string, conn *pgx.Conn) {
	s.jobLocksMu.Lock()
	if s.jobLocks == nil {
		s.jobLocks = map[string]*pgx.Conn{}
	}
	old := s.jobLocks[jobID]
	s.jobLocks[jobID] = conn
	s.jobLocksMu.Unlock()
	if old != nil && old != conn {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = old.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, "job:"+jobID)
		cancel()
		_ = old.Close(context.Background())
	}
}

// ReleaseJobLock releases the session advisory lock held while this process
// processes a job. Closing a crashed worker's connection releases it as well.
func (s *Store) ReleaseJobLock(jobID string) {
	s.jobLocksMu.Lock()
	conn := s.jobLocks[jobID]
	delete(s.jobLocks, jobID)
	s.jobLocksMu.Unlock()
	if conn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, "job:"+jobID)
	cancel()
	_ = conn.Close(context.Background())
}

func (s *Store) RecoverJobs(ctx context.Context) error {
	rows, err := s.pool.Query(ctx, `SELECT id::text FROM jobs WHERE state='running'`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		conn, err := pgx.Connect(ctx, s.dsn)
		if err != nil {
			return err
		}
		key := "job:" + id
		var acquired bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, key).Scan(&acquired); err != nil {
			_ = conn.Close(context.Background())
			return err
		}
		if acquired {
			_, updateErr := conn.Exec(ctx, `UPDATE jobs SET state='pending', started_at=NULL WHERE id=$1::uuid AND state='running'`, id)
			if updateErr != nil {
				_ = conn.Close(context.Background())
				return updateErr
			}
			unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, _ = conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key)
			cancel()
		}
		_ = conn.Close(context.Background())
	}
	return nil
}

func (s *Store) UpdateJobProgress(ctx context.Context, id string, progress int) error {
	_, err := s.pool.Exec(ctx, `UPDATE jobs SET progress=$2 WHERE id=$1::uuid`, id, progress)
	return err
}

func (s *Store) FinishJob(ctx context.Context, id, state, errMsg string, result any) error {
	defer s.ReleaseJobLock(id)
	if state != "done" && state != "failed" {
		return errors.New("invalid final job state")
	}
	b, _ := json.Marshal(result)
	if len(b) == 0 || string(b) == "null" {
		b = []byte("{}")
	}
	if state == "done" {
		_, err := s.pool.Exec(ctx, `UPDATE jobs SET state='done', progress=100, error='', result=$2, finished_at=now() WHERE id=$1::uuid`, id, b)
		return err
	}
	_, err := s.pool.Exec(ctx, `UPDATE jobs SET state='failed', error=$2, result=$3, finished_at=now() WHERE id=$1::uuid`, id, errMsg, b)
	return err
}

func (s *Store) OldDoneExportJobs(ctx context.Context, before time.Time) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text FROM jobs WHERE kind='export_pdf' AND state='done' AND finished_at < $1`, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
