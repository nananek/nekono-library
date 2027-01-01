package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nananek/nekono-library/server/internal/model"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

var ErrNotFound = errors.New("not found")

type Store struct {
	pool *pgxpool.Pool
	dsn  string

	jobLocksMu sync.Mutex
	jobLocks   map[string]*pgx.Conn
}

func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool, dsn: dsn}, nil
}

func (s *Store) Close() {
	s.jobLocksMu.Lock()
	locks := s.jobLocks
	s.jobLocks = nil
	s.jobLocksMu.Unlock()
	if len(locks) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		for id, conn := range locks {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, "job:"+id)
			_ = conn.Close(context.Background())
		}
		cancel()
	}
	s.pool.Close()
}
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

const migrationAdvisoryLock int64 = 4242424243

func (s *Store) Migrate(ctx context.Context) error {
	lockConn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationAdvisoryLock); err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, migrationAdvisoryLock)

	_, err = s.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name text PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`)
	if err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	entries, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(entries)
	for _, name := range entries {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE name=$1)`, name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		sqlBytes, err := migrationFS.ReadFile(name)
		if err != nil {
			return err
		}
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sqlBytes)); err != nil {
			tx.Rollback(ctx)
			return fmt.Errorf("migration %s: %w", name, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations(name) VALUES($1)`, name); err != nil {
			tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

// ---- auth store ----

func (s *Store) EnsureOwner(ctx context.Context, userID, displayName string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO users(id, display_name) VALUES($1::uuid, $2)
		ON CONFLICT (id) DO UPDATE SET display_name = EXCLUDED.display_name`, userID, displayName)
	return err
}

func (s *Store) CountPasskeys(ctx context.Context, userID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM passkeys WHERE user_id=$1::uuid`, userID).Scan(&n)
	return n, err
}

func (s *Store) ListPasskeys(ctx context.Context, userID string) ([]model.Passkey, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text, user_id::text, credential_id, public_key, sign_count,
		transports, aaguid, backup_eligible, backup_state, label, created_at, last_used_at
		FROM passkeys WHERE user_id=$1::uuid ORDER BY created_at ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Passkey
	for rows.Next() {
		var p model.Passkey
		var sc int64
		if err := rows.Scan(&p.ID, &p.UserID, &p.CredentialID, &p.PublicKey, &sc,
			&p.Transports, &p.AAGUID, &p.BackupEligible, &p.BackupState, &p.Label, &p.CreatedAt, &p.LastUsedAt); err != nil {
			return nil, err
		}
		p.SignCount = uint32(sc)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) GetPasskeyByCredential(ctx context.Context, credentialID []byte) (model.Passkey, error) {
	var p model.Passkey
	var sc int64
	err := s.pool.QueryRow(ctx, `SELECT id::text, user_id::text, credential_id, public_key, sign_count,
		transports, aaguid, backup_eligible, backup_state, label, created_at, last_used_at
		FROM passkeys WHERE credential_id=$1`, credentialID).Scan(&p.ID, &p.UserID, &p.CredentialID,
		&p.PublicKey, &sc, &p.Transports, &p.AAGUID, &p.BackupEligible, &p.BackupState, &p.Label, &p.CreatedAt, &p.LastUsedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	p.SignCount = uint32(sc)
	return p, err
}

func (s *Store) InsertPasskey(ctx context.Context, p model.Passkey) error {
	if p.AAGUID == nil {
		p.AAGUID = []byte{}
	}
	if p.CredentialID == nil {
		return errors.New("credential_id is required")
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO passkeys(id, user_id, credential_id, public_key, sign_count,
		transports, aaguid, backup_eligible, backup_state, label, created_at)
		VALUES($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		p.ID, p.UserID, p.CredentialID, p.PublicKey, int64(p.SignCount), p.Transports, p.AAGUID,
		p.BackupEligible, p.BackupState, p.Label, p.CreatedAt)
	return err
}

func (s *Store) UpdatePasskeyUsage(ctx context.Context, id string, signCount uint32, backupEligible, backupState bool, usedAt time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE passkeys SET sign_count=$2, backup_eligible=$3, backup_state=$4, last_used_at=$5
		WHERE id=$1::uuid`, id, int64(signCount), backupEligible, backupState, usedAt)
	return err
}

func (s *Store) DeletePasskey(ctx context.Context, userID, passkeyID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM passkeys WHERE user_id=$1::uuid AND id=$2::uuid`, userID, passkeyID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ClearPasskeys(ctx context.Context, userID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM passkeys WHERE user_id=$1::uuid`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id=$1::uuid`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM auth_challenges`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) CreateChallenge(ctx context.Context, kind string, challenge []byte, userID string, expires time.Time) (string, error) {
	idStr := uuid.NewString()
	_, err := s.pool.Exec(ctx, `INSERT INTO auth_challenges(id, kind, challenge, user_id, expires_at)
		VALUES($1::uuid, $2, $3, $4::uuid, $5)`, idStr, kind, challenge, userID, expires)
	return idStr, err
}

func (s *Store) ConsumeChallenge(ctx context.Context, id, kind string) ([]byte, string, time.Time, error) {
	var ch []byte
	var uid *string
	var exp time.Time
	err := s.pool.QueryRow(ctx, `UPDATE auth_challenges SET used_at=now()
		WHERE id=$1::uuid AND kind=$2 AND used_at IS NULL AND expires_at > now()
		RETURNING challenge, user_id::text, expires_at`, id, kind).Scan(&ch, &uid, &exp)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", time.Time{}, ErrNotFound
	}
	if err != nil {
		return nil, "", time.Time{}, err
	}
	outUID := ""
	if uid != nil {
		outUID = *uid
	}
	return ch, outUID, exp, nil
}

// PurgeExpiredAuth deletes challenges and sessions whose expires_at has passed.
// The boundary matches the validity queries: expires_at <= now is expired.
func (s *Store) PurgeExpiredAuth(ctx context.Context, now time.Time) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM auth_challenges WHERE expires_at <= $1`, now); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= $1`, now)
	return err
}

func (s *Store) InsertSession(ctx context.Context, sess model.Session, tokenHash []byte) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO sessions(id, token_hash, user_id, created_at, expires_at, last_seen_at, user_agent)
		VALUES($1::uuid, $2, $3::uuid, $4, $5, $6, $7)`,
		sess.ID, tokenHash, sess.UserID, sess.CreatedAt, sess.ExpiresAt, sess.LastSeen, sess.UserAgent)
	return err
}

func (s *Store) SessionByTokenHash(ctx context.Context, tokenHash []byte) (model.Session, error) {
	var sess model.Session
	err := s.pool.QueryRow(ctx, `SELECT id::text, user_id::text, created_at, expires_at, last_seen_at, revoked_at, user_agent
		FROM sessions WHERE token_hash=$1`, tokenHash).Scan(&sess.ID, &sess.UserID, &sess.CreatedAt,
		&sess.ExpiresAt, &sess.LastSeen, &sess.RevokedAt, &sess.UserAgent)
	if errors.Is(err, pgx.ErrNoRows) {
		return sess, ErrNotFound
	}
	return sess, err
}

func (s *Store) TouchSession(ctx context.Context, id string, at time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE sessions SET last_seen_at=$2 WHERE id=$1::uuid`, id, at)
	return err
}

func (s *Store) RevokeSession(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE sessions SET revoked_at=now() WHERE id=$1::uuid`, id)
	return err
}

func (s *Store) ListSessions(ctx context.Context, userID string) ([]model.Session, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text, user_id::text, created_at, expires_at, last_seen_at, revoked_at, user_agent
		FROM sessions WHERE user_id=$1::uuid AND revoked_at IS NULL AND expires_at > now() ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Session
	for rows.Next() {
		var sess model.Session
		if err := rows.Scan(&sess.ID, &sess.UserID, &sess.CreatedAt, &sess.ExpiresAt, &sess.LastSeen, &sess.RevokedAt, &sess.UserAgent); err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

func (s *Store) RevokeSessionByID(ctx context.Context, userID, id string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE sessions SET revoked_at=now() WHERE user_id=$1::uuid AND id=$2::uuid`, userID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// GetFolderPath turns "a/b/c" into folder IDs, creating missing folders.
func (s *Store) GetOrCreateFolderPath(ctx context.Context, folderPath string) (*string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	id, err := getOrCreateFolderPathTx(ctx, tx, folderPath)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return id, nil
}
