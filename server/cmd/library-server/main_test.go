package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/auth"
	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/model"
)

func TestHashPasswordCLI(t *testing.T) {
	var out bytes.Buffer
	if err := hashPassword(strings.NewReader("cli-secret\n"), &out); err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	hash := strings.TrimSpace(out.String())
	ok, err := auth.VerifyPassword("cli-secret", hash)
	if err != nil || !ok {
		t.Fatalf("hash not verifiable: ok=%v err=%v hash=%q", ok, err, hash)
	}
	if err := hashPassword(strings.NewReader("\n"), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error for empty password")
	}
}

func TestClearPasskeysCLI(t *testing.T) {
	dsn := os.Getenv("LIBRARY_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("LIBRARY_TEST_DATABASE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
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
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)
	hash, err := auth.HashPassword("cli-pass")
	if err != nil {
		t.Fatal(err)
	}
	username := "cli-owner-" + uuid.NewString()
	t.Setenv("LIBRARY_USERNAME", username)
	t.Setenv("LIBRARY_PASSWORD_HASH", hash)
	t.Setenv("DATABASE_DSN", dsn)
	svc, err := auth.NewService(store, auth.Config{Username: username, PasswordHash: hash, RPID: "localhost", Origin: "https://localhost"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureOwner(ctx); err != nil {
		t.Fatal(err)
	}
	tok, _, err := svc.LoginPassword(ctx, username, "cli-pass", "ua", "127.0.0.1")
	if err != nil {
		t.Fatalf("login before clear: %v", err)
	}
	if err := store.InsertPasskey(ctx, model.Passkey{
		ID: uuid.NewString(), UserID: svc.UserID(), CredentialID: []byte("cli-cred-" + username),
		PublicKey: []byte("pub"), CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := svc.HasPasskeys(ctx); !ok {
		t.Fatal("passkey not inserted")
	}
	if err := runClearPasskeys(); err != nil {
		t.Fatalf("runClearPasskeys: %v", err)
	}
	if ok, err := svc.HasPasskeys(ctx); err != nil || ok {
		t.Fatalf("passkeys remain: ok=%v err=%v", ok, err)
	}
	if _, err := svc.Authenticate(ctx, tok); err == nil {
		t.Fatal("session survived clear-passkeys")
	}
	// Password login works again after clear-passkeys.
	if _, _, err := svc.LoginPassword(ctx, username, "cli-pass", "ua", "127.0.0.1"); err != nil {
		t.Fatalf("password login after clear: %v", err)
	}
}

func TestPlanDropPrivsNonRootSkipsPrivilegeChanges(t *testing.T) {
	t.Setenv("LISTEN_UDS", "/tmp/custom/library.sock")
	t.Setenv("LIBRARY_CACHE", "/tmp/custom-cache")
	plan, err := planDropPrivs(10001, []string{"10001:10001", "--", "/usr/local/bin/library-server", "help"})
	if err != nil {
		t.Fatalf("planDropPrivs: %v", err)
	}
	if plan.drop {
		t.Fatal("non-root process must not attempt privilege changes")
	}
	if len(plan.dirs) != 0 {
		t.Fatalf("non-root dirs=%v", plan.dirs)
	}
	if len(plan.cmd) != 2 || plan.cmd[0] != "/usr/local/bin/library-server" || plan.cmd[1] != "help" {
		t.Fatalf("non-root cmd=%v", plan.cmd)
	}
}

func TestPlanDropPrivsRootPlansOwnershipAndDrop(t *testing.T) {
	t.Setenv("LISTEN_UDS", "/tmp/custom/library.sock")
	t.Setenv("LIBRARY_CACHE", "/tmp/custom-cache")
	plan, err := planDropPrivs(0, []string{"10001:10001", "--", "/usr/local/bin/library-server"})
	if err != nil {
		t.Fatalf("planDropPrivs: %v", err)
	}
	if !plan.drop || plan.uid != 10001 || plan.gid != 10001 {
		t.Fatalf("root plan=%+v", plan)
	}
	wantDirs := []string{"/run/library", "/var/cache/library", "/tmp/custom", "/tmp/custom-cache"}
	if len(plan.dirs) != len(wantDirs) {
		t.Fatalf("root dirs=%v", plan.dirs)
	}
	for i, want := range wantDirs {
		if plan.dirs[i] != want {
			t.Fatalf("root dirs=%v want %v", plan.dirs, wantDirs)
		}
	}
}

func TestPlanDropPrivsValidation(t *testing.T) {
	if _, err := planDropPrivs(0, []string{"10001:10001", "help"}); err == nil {
		t.Fatal("expected usage error without --")
	}
	if _, err := planDropPrivs(0, []string{"10001", "--", "help"}); err == nil {
		t.Fatal("expected error for malformed uid:gid")
	}
	if _, err := planDropPrivs(0, []string{"x:10001", "--", "help"}); err == nil {
		t.Fatal("expected error for non-numeric uid")
	}
}
