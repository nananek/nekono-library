package db_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nananek/nekono-library/server/internal/db"
)

const old003WithAssetsSQL = `
CREATE TABLE IF NOT EXISTS assets (
    object_key text PRIMARY KEY,
    state text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'deleting')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS assets_state_idx ON assets (state);
INSERT INTO assets(object_key)
SELECT DISTINCT key FROM (
    SELECT bg_ref->>'object_key' AS key FROM pages WHERE COALESCE(bg_ref->>'object_key', '') <> ''
    UNION
    SELECT cover_path AS key FROM books WHERE cover_path <> ''
    UNION
    SELECT 'assets/' || lower(data->>'attachment') AS key FROM elements
        WHERE NOT deleted AND data->>'attachment' IS NOT NULL AND data->>'attachment' <> ''
) referenced WHERE key <> ''
ON CONFLICT (object_key) DO NOTHING;
CREATE TABLE IF NOT EXISTS book_assets (
    book_id uuid NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    object_key text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (book_id, object_key)
);
CREATE INDEX IF NOT EXISTS book_assets_object_key_idx ON book_assets (object_key);
`

func applyBaseMigrations(t *testing.T, ctx context.Context, conn *pgx.Conn) {
	t.Helper()
	for _, name := range []string{"migrations/001_init.sql", "migrations/002_annotation_sync.sql"} {
		sqlBytes, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, string(sqlBytes)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
}

func mark003Applied(t *testing.T, ctx context.Context, conn *pgx.Conn) {
	t.Helper()
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name text PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO schema_migrations(name) VALUES
		('migrations/001_init.sql'),
		('migrations/002_annotation_sync.sql'),
		('migrations/003_book_assets.sql')
		ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationMigrationUpgradePaths(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	adminCfg := cfg.Copy()
	adminCfg.Database = "postgres"
	admin, err := pgx.ConnectConfig(ctx, adminCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)

	cases := []struct {
		name  string
		setup func(*testing.T, context.Context, *pgx.Conn)
	}{
		{
			name:  "fresh",
			setup: func(*testing.T, context.Context, *pgx.Conn) {},
		},
		{
			name: "initial_003_without_assets",
			setup: func(t *testing.T, ctx context.Context, conn *pgx.Conn) {
				applyBaseMigrations(t, ctx, conn)
				sqlBytes, err := os.ReadFile("migrations/003_book_assets.sql")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := conn.Exec(ctx, string(sqlBytes)); err != nil {
					t.Fatalf("apply initial 003: %v", err)
				}
				mark003Applied(t, ctx, conn)
				bookID := uuid.NewString()
				if _, err := conn.Exec(ctx, `INSERT INTO books(id, title, source_kind, sha256, page_count)
					VALUES($1::uuid, 'Legacy', 'images', 'legacy-sha', 1)`, bookID); err != nil {
					t.Fatal(err)
				}
				if _, err := conn.Exec(ctx, `INSERT INTO pages(book_id, idx, width_pt, height_pt, bg_ref)
					VALUES($1::uuid, 0, 10, 10, '{"kind":"image","object_key":"assets/legacy"}'::jsonb)`, bookID); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "old_003_with_assets",
			setup: func(t *testing.T, ctx context.Context, conn *pgx.Conn) {
				applyBaseMigrations(t, ctx, conn)
				if _, err := conn.Exec(ctx, old003WithAssetsSQL); err != nil {
					t.Fatalf("apply old 003: %v", err)
				}
				mark003Applied(t, ctx, conn)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbName := "mig_go_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
			if _, err := admin.Exec(ctx, `DROP DATABASE IF EXISTS `+dbName+` WITH (FORCE)`); err != nil {
				t.Fatal(err)
			}
			if _, err := admin.Exec(ctx, `CREATE DATABASE `+dbName); err != nil {
				t.Fatal(err)
			}
			defer admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+dbName+` WITH (FORCE)`)

			caseCfg := cfg.Copy()
			caseCfg.Database = dbName
			conn, err := pgx.ConnectConfig(ctx, caseCfg)
			if err != nil {
				t.Fatal(err)
			}
			tc.setup(t, ctx, conn)
			if err := conn.Close(ctx); err != nil {
				t.Fatal(err)
			}

			store, err := db.Open(ctx, replaceDBName(dsn, dbName))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if err := store.Migrate(ctx); err != nil {
				t.Fatalf("Migrate: %v", err)
			}
			if err := store.Migrate(ctx); err != nil {
				t.Fatalf("Migrate idempotent rerun: %v", err)
			}
			var hasAssets, hasBookAssets, hasReservations, hasQueue, has004 bool
			if err := store.Pool().QueryRow(ctx, `SELECT
				to_regclass('assets') IS NOT NULL,
				to_regclass('book_assets') IS NOT NULL,
				to_regclass('asset_reservations') IS NOT NULL,
				to_regclass('asset_reclaim_queue') IS NOT NULL,
				EXISTS(SELECT 1 FROM schema_migrations WHERE name='migrations/004_asset_lifecycle.sql')`).
				Scan(&hasAssets, &hasBookAssets, &hasReservations, &hasQueue, &has004); err != nil {
				t.Fatal(err)
			}
			if !hasAssets || !hasBookAssets || !hasReservations || !hasQueue || !has004 {
				t.Fatalf("tables/assets=%v book_assets=%v reservations=%v queue=%v migration004=%v",
					hasAssets, hasBookAssets, hasReservations, hasQueue, has004)
			}
			if tc.name == "initial_003_without_assets" {
				var backfilled int
				if err := store.Pool().QueryRow(ctx, `SELECT count(*) FROM assets WHERE object_key='assets/legacy'`).Scan(&backfilled); err != nil {
					t.Fatal(err)
				}
				if backfilled != 1 {
					t.Fatalf("assets backfill count=%d want 1", backfilled)
				}
			}
		})
	}
}

func TestIntegrationMigration005MarksLegacyStagedUploads(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	adminCfg := cfg.Copy()
	adminCfg.Database = "postgres"
	admin, err := pgx.ConnectConfig(ctx, adminCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	dbName := "mig005_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	if _, err := admin.Exec(ctx, `DROP DATABASE IF EXISTS `+dbName+` WITH (FORCE)`); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+dbName); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+dbName+` WITH (FORCE)`)
	caseCfg := cfg.Copy()
	caseCfg.Database = dbName
	conn, err := pgx.ConnectConfig(ctx, caseCfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"migrations/001_init.sql",
		"migrations/002_annotation_sync.sql",
		"migrations/003_book_assets.sql",
		"migrations/004_asset_lifecycle.sql",
	} {
		sqlBytes, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, string(sqlBytes)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name text PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO schema_migrations(name) VALUES
		('migrations/001_init.sql'), ('migrations/002_annotation_sync.sql'),
		('migrations/003_book_assets.sql'), ('migrations/004_asset_lifecycle.sql')
		ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err := conn.Exec(ctx, `INSERT INTO uploads(id, state, filename, size, object_key, expires_at, chunk_size, multipart_id, parts)
		VALUES($1::uuid, 'open', 'legacy.bin', 10, 'uploads/' || $1::text, now() + interval '1 hour', 1024, 'staged',
		'{"-1":{"etag":"staged","size":5,"offset":0},"-6":{"etag":"staged","size":5,"offset":5}}'::jsonb)`, id); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(ctx, replaceDBName(dsn, dbName))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	var mode string
	var baseSize int64
	if err := store.Pool().QueryRow(ctx, `SELECT mode, base_size FROM uploads WHERE id=$1::uuid`, id).Scan(&mode, &baseSize); err != nil {
		t.Fatal(err)
	}
	if mode != "legacy_staged" || baseSize != 0 {
		t.Fatalf("legacy staged upload mode=%q base_size=%d want legacy_staged/0", mode, baseSize)
	}
}
