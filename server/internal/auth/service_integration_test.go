package auth

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/db"
)

func TestIntegrationInvalidPasskeyVerifyDoesNotLockOutOwner(t *testing.T) {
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
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(4242424242)`)
	if _, err := store.Pool().Exec(ctx, `TRUNCATE books, folders, tags, book_tags, pages, page_text_revisions,
		ops, elements, outlines, jobs, uploads, users, passkeys, auth_challenges, sessions,
		agent_tokens, approvals, audit_log, devices, assets, book_assets, asset_reservations, asset_reclaim_queue RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}

	hash, err := HashPassword("secret")
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(store, Config{
		Username: "owner", PasswordHash: hash, RPID: "localhost", Origin: "https://localhost",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureOwner(ctx); err != nil {
		t.Fatal(err)
	}

	// Unauthenticated verification attempts with an unknown challenge_id must not
	// consume a per-account lockout budget.
	invalidChallengeID := uuid.NewString()
	for i := 0; i < 10; i++ {
		req := httptest.NewRequest("POST", "https://localhost/api/v1/auth/passkeys/login/verify?challenge_id="+invalidChallengeID, nil)
		if _, _, err := svc.FinishLogin(ctx, invalidChallengeID, req, "attacker"); !errors.Is(err, ErrInvalidChallenge) {
			t.Fatalf("invalid verify %d: err=%v want ErrInvalidChallenge", i, err)
		}
	}

	// The owner can still register a passkey and log in with it.
	opts, challengeID, err := svc.BeginRegistration(ctx)
	if err != nil {
		t.Fatalf("BeginRegistration after invalid attempts: %v", err)
	}
	authn := newSoftAuthenticator(t, "localhost", "https://localhost", []byte(svc.UserID()))
	regReq := httptest.NewRequest("POST", "https://localhost/api/v1/auth/passkeys/register/verify", bytes.NewReader(authn.registrationBody(t, opts.Response.Challenge)))
	regReq.Header.Set("Content-Type", "application/json")
	if _, err := svc.FinishRegistration(ctx, challengeID, regReq, "Owner Key"); err != nil {
		t.Fatalf("FinishRegistration after invalid attempts: %v", err)
	}
	if _, _, err := svc.LoginPassword(ctx, "owner", "secret", "ua", "127.0.0.1"); !errors.Is(err, ErrPasskeyRequired) {
		t.Fatalf("password login must require passkey after registration: err=%v", err)
	}
	loginOpts, loginChallengeID, err := svc.BeginLogin(ctx)
	if err != nil {
		t.Fatalf("BeginLogin after invalid attempts: %v", err)
	}
	loginReq := httptest.NewRequest("POST", "https://localhost/api/v1/auth/passkeys/login/verify", bytes.NewReader(authn.assertionBody(t, loginOpts.Response.Challenge)))
	loginReq.Header.Set("Content-Type", "application/json")
	tok, sess, err := svc.FinishLogin(ctx, loginChallengeID, loginReq, "owner-agent")
	if err != nil {
		t.Fatalf("FinishLogin after invalid attempts: %v", err)
	}
	if tok == "" || sess.ID == "" {
		t.Fatalf("session=%+v token=%q", sess, tok)
	}
}
