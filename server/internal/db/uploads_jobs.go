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

func (s *Store) InsertUpload(ctx context.Context, u model.Upload) error {
	meta, _ := json.Marshal(u.Metadata)
	if len(meta) == 0 || string(meta) == "null" {
		meta = []byte("{}")
	}
	parts, _ := json.Marshal(u.Parts)
	if len(parts) == 0 || string(parts) == "null" {
		parts = []byte("{}")
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO uploads(id, state, filename, size, sha256, received, object_key, metadata,
		job_id, expires_at, created_at, chunk_size, multipart_id, parts)
		VALUES($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9::uuid, $10, $11, $12, $13, $14)`,
		u.ID, u.State, u.Filename, u.Size, u.SHA256, u.Received, u.ObjectKey, meta, u.JobID,
		u.ExpiresAt, u.CreatedAt, u.ChunkSize, u.MultipartID, parts)
	return err
}

func scanUpload(row interface{ Scan(...any) error }) (model.Upload, error) {
	var u model.Upload
	var meta, parts []byte
	var size, received, chunk int64
	err := row.Scan(&u.ID, &u.State, &u.Filename, &size, &u.SHA256, &received, &u.ObjectKey, &meta,
		&u.JobID, &u.ExpiresAt, &u.CreatedAt, &chunk, &u.MultipartID, &parts)
	if err != nil {
		return u, err
	}
	u.Size = size
	u.Received = received
	u.ChunkSize = chunk
	if len(meta) > 0 {
		_ = json.Unmarshal(meta, &u.Metadata)
	}
	if len(parts) > 0 {
		_ = json.Unmarshal(parts, &u.Parts)
	}
	return u, nil
}

const uploadCols = `id::text, state, filename, size, sha256, received, object_key, metadata, job_id::text, expires_at, created_at, chunk_size, multipart_id, parts`

func (s *Store) GetUpload(ctx context.Context, id string) (model.Upload, error) {
	u, err := scanUpload(s.pool.QueryRow(ctx, `SELECT `+uploadCols+` FROM uploads WHERE id=$1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

func (s *Store) SetUploadMultipartID(ctx context.Context, id, multipartID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE uploads SET multipart_id=$2 WHERE id=$1::uuid`, id, multipartID)
	return err
}

func (s *Store) UpdateUploadProgress(ctx context.Context, id string, received int64, multipartID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE uploads SET received=$2,
		multipart_id=CASE WHEN $3 <> '' THEN $3 ELSE multipart_id END WHERE id=$1::uuid`, id, received, multipartID)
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
	if _, err := tx.Exec(ctx, `UPDATE uploads SET parts=$2, received=$3 WHERE id=$1::uuid`, id, b, total); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return total, nil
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

func (s *Store) MarkUploadExpired(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE uploads SET state='expired' WHERE id=$1::uuid`, id)
	return err
}

func (s *Store) ListExpiredUploads(ctx context.Context, before time.Time) ([]model.Upload, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+uploadCols+` FROM uploads WHERE state IN ('open','expired') AND expires_at < $1`, before)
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
