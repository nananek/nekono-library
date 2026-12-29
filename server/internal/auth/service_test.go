package auth

import (
	"context"
	"encoding/hex"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/model"
)

type fakeStore struct {
	mu         sync.Mutex
	userID     string
	passkeys   []model.Passkey
	sessions   map[string]model.Session
	sessByHash map[string]string
	challenges map[string]fakeChallenge
}

type fakeChallenge struct {
	kind      string
	challenge []byte
	userID    string
	expires   time.Time
	used      bool
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		sessions:   map[string]model.Session{},
		sessByHash: map[string]string{},
		challenges: map[string]fakeChallenge{},
	}
}

func (f *fakeStore) EnsureOwner(_ context.Context, userID, _ string) error {
	f.mu.Lock()
	f.userID = userID
	f.mu.Unlock()
	return nil
}

func (f *fakeStore) CountPasskeys(_ context.Context, _ string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.passkeys), nil
}

func (f *fakeStore) ListPasskeys(_ context.Context, _ string) ([]model.Passkey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.Passkey(nil), f.passkeys...), nil
}

func (f *fakeStore) GetPasskeyByCredential(_ context.Context, credentialID []byte) (model.Passkey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.passkeys {
		if string(p.CredentialID) == string(credentialID) {
			return p, nil
		}
	}
	return model.Passkey{}, ErrNotFound
}

func (f *fakeStore) InsertPasskey(_ context.Context, p model.Passkey) error {
	f.mu.Lock()
	f.passkeys = append(f.passkeys, p)
	f.mu.Unlock()
	return nil
}

func (f *fakeStore) UpdatePasskeyUsage(_ context.Context, _ string, _ uint32, _, _ bool, _ time.Time) error {
	return nil
}

func (f *fakeStore) DeletePasskey(_ context.Context, userID, passkeyID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, p := range f.passkeys {
		if p.ID == passkeyID && p.UserID == userID {
			f.passkeys = append(f.passkeys[:i], f.passkeys[i+1:]...)
			return nil
		}
	}
	return ErrNotFound
}

func (f *fakeStore) ClearPasskeys(_ context.Context, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.passkeys = nil
	f.sessions = map[string]model.Session{}
	f.sessByHash = map[string]string{}
	f.challenges = map[string]fakeChallenge{}
	return nil
}

func (f *fakeStore) CreateChallenge(_ context.Context, kind string, challenge []byte, userID string, expires time.Time) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := uuid.NewString()
	f.challenges[id] = fakeChallenge{kind: kind, challenge: append([]byte(nil), challenge...), userID: userID, expires: expires}
	return id, nil
}

func (f *fakeStore) ConsumeChallenge(_ context.Context, id, kind string) ([]byte, string, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.challenges[id]
	if !ok || c.used || c.kind != kind || time.Now().After(c.expires) {
		return nil, "", time.Time{}, ErrInvalidChallenge
	}
	c.used = true
	f.challenges[id] = c
	return c.challenge, c.userID, c.expires, nil
}

func (f *fakeStore) InsertSession(_ context.Context, s model.Session, tokenHash []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[s.ID] = s
	f.sessByHash[hex.EncodeToString(tokenHash)] = s.ID
	return nil
}

func (f *fakeStore) SessionByTokenHash(_ context.Context, tokenHash []byte) (model.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.sessByHash[hex.EncodeToString(tokenHash)]
	if !ok {
		return model.Session{}, ErrNotFound
	}
	return f.sessions[id], nil
}

func (f *fakeStore) TouchSession(_ context.Context, id string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if ok {
		s.LastSeen = at
		f.sessions[id] = s
	}
	return nil
}

func (f *fakeStore) RevokeSession(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if !ok {
		return ErrNotFound
	}
	now := time.Now()
	s.RevokedAt = &now
	f.sessions[id] = s
	return nil
}

func (f *fakeStore) ListSessions(_ context.Context, userID string) ([]model.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []model.Session
	for _, s := range f.sessions {
		if s.UserID == userID && s.RevokedAt == nil {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeStore) RevokeSessionByID(_ context.Context, userID, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if !ok || s.UserID != userID {
		return ErrNotFound
	}
	now := time.Now()
	s.RevokedAt = &now
	f.sessions[id] = s
	return nil
}

func newTestService(t *testing.T, st Store) *Service {
	t.Helper()
	hash, err := HashPassword("secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(st, Config{Username: "owner", PasswordHash: hash, RPID: "localhost", Origin: "https://localhost"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureOwner(context.Background()); err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestPasswordLoginAndSessions(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(t, st)
	ctx := context.Background()
	if _, _, err := svc.LoginPassword(ctx, "owner", "wrong", "ua", "127.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password err=%v", err)
	}
	if _, _, err := svc.LoginPassword(ctx, "other", "secret-pass", "ua", "127.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong user err=%v", err)
	}
	tok, sess, err := svc.LoginPassword(ctx, "owner", "secret-pass", "test-agent", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if tok == "" || sess.ID == "" || sess.UserAgent != "test-agent" {
		t.Fatalf("session=%+v", sess)
	}
	if _, ok := st.sessByHash[tok]; ok {
		t.Fatal("plain token must not be stored")
	}
	got, err := svc.Authenticate(ctx, tok)
	if err != nil || got.ID != sess.ID {
		t.Fatalf("Authenticate: %+v err=%v", got, err)
	}
	sessions, err := svc.ListSessions(ctx)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions=%v err=%v", sessions, err)
	}
	if err := svc.RevokeSession(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, tok); err == nil {
		t.Fatal("revoked session accepted")
	}
}

func TestPasskeyRequiredWhenPasskeyExists(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(t, st)
	ctx := context.Background()
	if err := st.InsertPasskey(ctx, model.Passkey{
		ID: uuid.NewString(), UserID: svc.UserID(), CredentialID: []byte("cred-1"),
		PublicKey: []byte("pub"), CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	has, err := svc.HasPasskeys(ctx)
	if err != nil || !has {
		t.Fatalf("HasPasskeys=%v err=%v", has, err)
	}
	if _, _, err := svc.LoginPassword(ctx, "owner", "secret-pass", "ua", "127.0.0.1"); !errors.Is(err, ErrPasskeyRequired) {
		t.Fatalf("expected passkey required, got %v", err)
	}
	// ClearPasskeys restores password login.
	if err := svc.ClearPasskeys(ctx); err != nil {
		t.Fatal(err)
	}
	if has, _ := svc.HasPasskeys(ctx); has {
		t.Fatal("passkeys not cleared")
	}
	if _, _, err := svc.LoginPassword(ctx, "owner", "secret-pass", "ua", "127.0.0.1"); err != nil {
		t.Fatalf("password login after clear: %v", err)
	}
}

func TestPasskeyChallengeFlows(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(t, st)
	ctx := context.Background()
	opts, challengeID, err := svc.BeginRegistration(ctx)
	if err != nil {
		t.Fatalf("BeginRegistration: %v", err)
	}
	if opts == nil || challengeID == "" {
		t.Fatal("missing options/challenge")
	}
	c := st.challenges[challengeID]
	if c.kind != "register" || len(c.challenge) == 0 {
		t.Fatalf("challenge=%+v", c)
	}
	// Challenge is single-use.
	if _, err := svc.FinishRegistration(ctx, challengeID, nil, ""); err == nil {
		t.Fatal("expected error with nil request")
	}
	_, _, _, err = st.ConsumeChallenge(ctx, challengeID, "register")
	if err == nil {
		t.Fatal("challenge should have been consumed")
	}
	if _, _, err := svc.BeginLogin(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("BeginLogin without passkey err=%v", err)
	}
	if err := st.InsertPasskey(ctx, model.Passkey{ID: uuid.NewString(), UserID: svc.UserID(), CredentialID: []byte("cred")}); err != nil {
		t.Fatal(err)
	}
	loginOpts, loginChallengeID, err := svc.BeginLogin(ctx)
	if err != nil || loginOpts == nil || loginChallengeID == "" {
		t.Fatalf("BeginLogin: %v", err)
	}
	if st.challenges[loginChallengeID].kind != "login" {
		t.Fatalf("wrong challenge kind")
	}
}

func TestRateLimiter(t *testing.T) {
	rl := NewRateLimiter(2, time.Minute)
	if !rl.Allow("k") || !rl.Allow("k") {
		t.Fatal("first two allowed")
	}
	if rl.Allow("k") {
		t.Fatal("third should be blocked")
	}
	if !rl.Allow("other") {
		t.Fatal("other key allowed")
	}
	rl.Reset("k")
	if !rl.Allow("k") {
		t.Fatal("reset failed")
	}
}
