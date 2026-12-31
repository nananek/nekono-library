package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		mode = "multipart"
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO uploads(id, state, filename, size, sha256, received, object_key, metadata,
		job_id, expires_at, created_at, chunk_size, multipart_id, parts, mode, version, base_size)
		VALUES($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9::uuid, $10, $11, $12, $13, $14, $15, $16, $17)`,
		u.ID, u.State, u.Filename, u.Size, u.SHA256, u.Received, u.ObjectKey, meta, u.JobID,
		u.ExpiresAt, u.CreatedAt, u.ChunkSize, u.MultipartID, parts, mode, u.Version, u.BaseSize)
	return err
}

func scanUpload(row interface{ Scan(...any) error }) (model.Upload, error) {
	var u model.Upload
	var meta, parts []byte
	var size, received, chunk, version, baseSize int64
	err := row.Scan(&u.ID, &u.State, &u.Filename, &size, &u.SHA256, &received, &u.ObjectKey, &meta,
		&u.JobID, &u.ExpiresAt, &u.CreatedAt, &chunk, &u.MultipartID, &parts, &u.Mode, &version, &baseSize)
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

const uploadCols = `id::text, state, filename, size, sha256, received, object_key, metadata, job_id::text, expires_at, created_at, chunk_size, multipart_id, parts, mode, version, base_size`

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
	// Use a dedicated connection instead of the pool: callers hold this lock
	// across storage I/O and still need pooled connections for metadata
	// queries, so pool-backed lock waiters could exhaust the pool.
	conn, err := pgx.Connect(ctx, s.dsn)
	if err != nil {
		return nil, err
	}
	key := "upload:" + id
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

func (s *Store) FinishUploadFinalization(ctx context.Context, id string, baseSize int64) error {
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
	meta, _ := json.Marshal(metadata)
	if len(meta) == 0 || string(meta) == "null" {
		meta = []byte("{}")
	}
	if _, err := tx.Exec(ctx, `UPDATE uploads SET state='completing', metadata=$2, version=version+1 WHERE id=$1::uuid`, id, meta); err != nil {
		return u, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
		VALUES($1, $2::uuid, 'pending', now(), now())
		ON CONFLICT (object_key) DO UPDATE SET updated_at=now(),
		state=CASE WHEN upload_reclaim_queue.state='active' THEN 'active' ELSE 'pending' END`, u.ObjectKey, id); err != nil {
		return u, err
	}
	u.State = "completing"
	u.Metadata = metadata
	if err := tx.Commit(ctx); err != nil {
		return u, err
	}
	return u, nil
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
	if _, err := tx.Exec(ctx, `UPDATE uploads SET state='completed', job_id=$2::uuid, version=version+1 WHERE id=$1::uuid`, id, jobID); err != nil {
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
	if _, err := tx.Exec(ctx, `UPDATE uploads SET state='open', version=version+1 WHERE id=$1::uuid`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM upload_reclaim_queue WHERE object_key=$1 AND state='pending'`, u.ObjectKey); err != nil {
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
	if _, err := tx.Exec(ctx, `UPDATE uploads SET state='open', mode='chunked', multipart_id='staged', base_size=$2, version=version+1
		WHERE id=$1::uuid`, id, baseSize); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
		VALUES($1, $2::uuid, 'active', now(), now())
		ON CONFLICT (object_key) DO UPDATE SET upload_id=EXCLUDED.upload_id, state='active', updated_at=now()`, u.ObjectKey, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) CompleteUpload(ctx context.Context, id string, metadata map[string]any, jobID string) error {
	meta, _ := json.Marshal(metadata)
	if len(meta) == 0 || string(meta) == "null" {
		meta = []byte("{}")
	}
	tag, err := s.pool.Exec(ctx, `UPDATE uploads SET state='completed', metadata=$2, job_id=$3::uuid WHERE id=$1::uuid AND state='open'`,
		id, meta, jobID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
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
	keys := map[string]struct{}{u.ObjectKey: {}}
	for _, p := range u.Parts {
		if p.Key != "" {
			keys[p.Key] = struct{}{}
		}
	}
	for key := range keys {
		if _, err := tx.Exec(ctx, `INSERT INTO upload_reclaim_queue(object_key, upload_id, state, enqueued_at, updated_at)
			VALUES($1, $2::uuid, 'reclaim', now(), now())
			ON CONFLICT (object_key) DO UPDATE SET upload_id=EXCLUDED.upload_id, state='reclaim', updated_at=now()`, key, id); err != nil {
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

func (s *Store) ReclaimUploadObjects(ctx context.Context, uploadID string, limit int, deleteBlob func(context.Context, string) error) (int, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT object_key FROM upload_reclaim_queue
		WHERE upload_id=$1::uuid AND state='reclaim' ORDER BY updated_at, object_key LIMIT $2`, uploadID, limit)
	if err != nil {
		return 0, err
	}
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return 0, err
		}
		keys = append(keys, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	count := 0
	var firstErr error
	for _, key := range keys {
		if deleteBlob != nil {
			if err := deleteBlob(ctx, key); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
		}
		if _, err := s.pool.Exec(ctx, `DELETE FROM upload_reclaim_queue WHERE object_key=$1 AND state='reclaim'`, key); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		count++
	}
	return count, firstErr
}

func (s *Store) ReclaimUploadQueue(ctx context.Context, limit int, pendingBefore time.Time, deleteBlob func(context.Context, string) error) (int, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT object_key FROM upload_reclaim_queue
		WHERE state='reclaim' OR (state='pending' AND updated_at < $1)
		ORDER BY updated_at, object_key LIMIT $2`, pendingBefore, limit)
	if err != nil {
		return 0, err
	}
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return 0, err
		}
		keys = append(keys, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	count := 0
	var firstErr error
	for _, key := range keys {
		if deleteBlob != nil {
			if err := deleteBlob(ctx, key); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
		}
		if _, err := s.pool.Exec(ctx, `DELETE FROM upload_reclaim_queue WHERE object_key=$1 AND state IN ('reclaim', 'pending')`, key); err != nil {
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
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	row := tx.QueryRow(ctx, `SELECT `+jobCols+` FROM jobs WHERE state='pending'
		ORDER BY created_at ASC FOR UPDATE SKIP LOCKED LIMIT 1`)
	j, err := scanJob(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE jobs SET state='running', started_at=now() WHERE id=$1::uuid`, j.ID); err != nil {
		return nil, err
	}
	j.State = "running"
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &j, nil
}

func (s *Store) RecoverJobs(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `UPDATE jobs SET state='pending', started_at=NULL WHERE state='running'`)
	return err
}

func (s *Store) UpdateJobProgress(ctx context.Context, id string, progress int) error {
	_, err := s.pool.Exec(ctx, `UPDATE jobs SET progress=$2 WHERE id=$1::uuid`, id, progress)
	return err
}

func (s *Store) FinishJob(ctx context.Context, id, state, errMsg string, result any) error {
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
