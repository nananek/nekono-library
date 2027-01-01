package auth

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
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

func (f *fakeStore) UpdatePasskeyUsage(_ context.Context, id string, signCount uint32, backupEligible, backupState bool, usedAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.passkeys {
		if f.passkeys[i].ID == id {
			f.passkeys[i].SignCount = signCount
			f.passkeys[i].BackupEligible = backupEligible
			f.passkeys[i].BackupState = backupState
			f.passkeys[i].LastUsedAt = &usedAt
		}
	}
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
	if !ok || c.used || c.kind != kind || !time.Now().Before(c.expires) {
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

func TestRateLimiterPurgesExpiredEntries(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	rl := NewRateLimiter(2, time.Minute)
	rl.now = func() time.Time { return now }
	if !rl.Allow("stale") {
		t.Fatal("initial attempt should be allowed")
	}
	now = now.Add(2 * time.Minute)
	if !rl.Allow("fresh") {
		t.Fatal("attempt after window should be allowed")
	}
	rl.mu.Lock()
	_, stalePresent := rl.entries[rateLimitKeyDigest("stale")]
	_, freshPresent := rl.entries[rateLimitKeyDigest("fresh")]
	rl.mu.Unlock()
	if stalePresent || !freshPresent {
		t.Fatalf("entries after purge: stale=%v fresh=%v", stalePresent, freshPresent)
	}
}

func TestRateLimiterBoundsEntriesAndEvictsOldest(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	rl := NewRateLimiter(2, time.Hour)
	rl.maxEntries = 2
	rl.now = func() time.Time { return now }
	if !rl.Allow("first") {
		t.Fatal("first allowed")
	}
	now = now.Add(time.Second)
	if !rl.Allow("second") {
		t.Fatal("second allowed")
	}
	now = now.Add(time.Second)
	if !rl.Allow("third") {
		t.Fatal("third allowed")
	}
	rl.mu.Lock()
	size := len(rl.entries)
	_, firstPresent := rl.entries[rateLimitKeyDigest("first")]
	_, secondPresent := rl.entries[rateLimitKeyDigest("second")]
	_, thirdPresent := rl.entries[rateLimitKeyDigest("third")]
	rl.mu.Unlock()
	if size > 2 {
		t.Fatalf("entries size=%d want <=2", size)
	}
	if firstPresent || !secondPresent || !thirdPresent {
		t.Fatalf("eviction result: first=%v second=%v third=%v", firstPresent, secondPresent, thirdPresent)
	}
}

func TestRateLimiterDoesNotEvictSaturatedKey(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	rl := NewRateLimiter(2, time.Hour)
	rl.maxEntries = 2
	rl.now = func() time.Time { return now }
	if !rl.Allow("saturated") || !rl.Allow("saturated") {
		t.Fatal("saturate key")
	}
	if rl.Allow("saturated") {
		t.Fatal("saturated key must be blocked")
	}
	now = now.Add(time.Second)
	if !rl.Allow("evictable") {
		t.Fatal("evictable key allowed")
	}
	now = now.Add(time.Second)
	if !rl.Allow("new") {
		t.Fatal("new key allowed")
	}
	rl.mu.Lock()
	size := len(rl.entries)
	_, saturatedPresent := rl.entries[rateLimitKeyDigest("saturated")]
	_, evictablePresent := rl.entries[rateLimitKeyDigest("evictable")]
	_, newPresent := rl.entries[rateLimitKeyDigest("new")]
	rl.mu.Unlock()
	if size > 2 {
		t.Fatalf("entries size=%d want <=2", size)
	}
	if !saturatedPresent || evictablePresent || !newPresent {
		t.Fatalf("eviction result: saturated=%v evictable=%v new=%v", saturatedPresent, evictablePresent, newPresent)
	}
	if rl.Allow("saturated") {
		t.Fatal("saturated key lost its limit after eviction attempt")
	}

	// When every stored key is saturated there is no eviction candidate. New
	// keys must still be bounded by the configured limit via the overflow bucket.
	full := NewRateLimiter(2, time.Hour)
	full.maxEntries = 2
	full.now = func() time.Time { return now }
	for _, key := range []string{"sat-a", "sat-b"} {
		if !full.Allow(key) || !full.Allow(key) {
			t.Fatalf("saturate %s", key)
		}
		if full.Allow(key) {
			t.Fatalf("%s should be blocked", key)
		}
	}
	allowed := 0
	for i := 0; i < 20; i++ {
		if full.Allow("new-key") {
			allowed++
		}
	}
	if allowed != 2 {
		t.Fatalf("all-saturated new-key allowed=%d want 2", allowed)
	}
	if full.Allow("sat-a") || full.Allow("sat-b") {
		t.Fatal("all-saturated existing keys lost their limits")
	}
}

func TestRateLimiterOverflowPerKeyResetAndTransition(t *testing.T) {
	saturate := func(t *testing.T, now *time.Time) *RateLimiter {
		t.Helper()
		rl := NewRateLimiter(2, time.Hour)
		rl.maxEntries = 2
		rl.now = func() time.Time { return *now }
		for _, key := range []string{"sat-a", "sat-b"} {
			if !rl.Allow(key) || !rl.Allow(key) {
				t.Fatalf("saturate %s", key)
			}
			if rl.Allow(key) {
				t.Fatalf("%s should be blocked", key)
			}
		}
		return rl
	}

	t.Run("reset clears overflow attempts", func(t *testing.T) {
		now := time.Unix(1_000_000, 0)
		rl := saturate(t, &now)
		if !rl.Allow("c") || !rl.Allow("c") {
			t.Fatal("c should use its limit in overflow")
		}
		if rl.Allow("c") {
			t.Fatal("c should be blocked on third attempt")
		}
		rl.Reset("c")
		if !rl.Allow("c") {
			t.Fatal("Reset(c) did not clear overflow attempts")
		}
	})

	t.Run("different overflow keys have independent quotas", func(t *testing.T) {
		now := time.Unix(1_000_000, 0)
		rl := saturate(t, &now)
		if !rl.Allow("c") || !rl.Allow("c") || rl.Allow("c") {
			t.Fatal("c should be limited to 2")
		}
		if !rl.Allow("d") {
			t.Fatal("d with zero attempts was rejected by c's overflow quota")
		}
	})

	t.Run("move to free entry keeps same-window overflow counter", func(t *testing.T) {
		now := time.Unix(1_000_000, 0)
		rl := NewRateLimiter(2, time.Hour)
		rl.maxEntries = 2
		rl.now = func() time.Time { return now }
		if !rl.Allow("sat-a") || !rl.Allow("sat-a") {
			t.Fatal("setup sat-a")
		}
		now = now.Add(30 * time.Minute)
		if !rl.Allow("sat-b") || !rl.Allow("sat-b") {
			t.Fatal("setup sat-b")
		}
		if !rl.Allow("c") || !rl.Allow("c") || rl.Allow("c") {
			t.Fatal("setup c overflow limit")
		}
		now = now.Add(31 * time.Minute)
		if rl.Allow("c") {
			t.Fatal("c regained attempts in the same window after an entry slot freed")
		}
	})

	t.Run("overflow key count is bounded", func(t *testing.T) {
		now := time.Unix(1_000_000, 0)
		rl := NewRateLimiter(2, time.Hour)
		rl.maxEntries = 2
		rl.now = func() time.Time { return now }
		if !rl.Allow("sat-a") || !rl.Allow("sat-a") || !rl.Allow("sat-b") || !rl.Allow("sat-b") {
			t.Fatal("setup saturated entries")
		}
		if !rl.Allow("ov-1") || !rl.Allow("ov-2") {
			t.Fatal("first two overflow keys should be tracked")
		}
		if rl.Allow("ov-3") {
			t.Fatal("overflow key beyond the separate bound must be rejected")
		}
		rl.mu.Lock()
		if len(rl.overflow) > 2 {
			t.Fatalf("overflow entries=%d want <=2", len(rl.overflow))
		}
		rl.mu.Unlock()
	})
}

func TestRateLimiterStoresHashedKeys(t *testing.T) {
	rl := NewRateLimiter(2, time.Minute)
	huge := string(bytes.Repeat([]byte("x"), 512<<10))
	if !rl.Allow(huge) {
		t.Fatal("first attempt allowed")
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if len(rl.entries) != 1 {
		t.Fatalf("entries=%d want 1", len(rl.entries))
	}
	for key := range rl.entries {
		if len(key) != sha256.Size {
			t.Fatalf("stored key length=%d want %d", len(key), sha256.Size)
		}
	}
}

func TestPasswordLoginRejectsLongAndUnknownUsernamesWithoutKey(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(t, st)
	ctx := context.Background()
	longName := string(bytes.Repeat([]byte("x"), 4096))
	if _, _, err := svc.LoginPassword(ctx, longName, "wrong", "ua", "192.0.2.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("long username err=%v", err)
	}
	if _, _, err := svc.LoginPassword(ctx, "other", "wrong", "ua", "192.0.2.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unknown username err=%v", err)
	}
	svc.passwordLimiter.mu.Lock()
	defer svc.passwordLimiter.mu.Unlock()
	if len(svc.passwordLimiter.entries) != 0 {
		t.Fatalf("unexpected limiter keys for rejected usernames: %d", len(svc.passwordLimiter.entries))
	}
}

func TestPasswordLoginPasskeyRequiredDoesNotConsumeRateLimit(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(t, st)
	ctx := context.Background()
	if err := st.InsertPasskey(ctx, model.Passkey{
		ID: uuid.NewString(), UserID: svc.UserID(), CredentialID: []byte("cred-1"),
		PublicKey: []byte("pub"), CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, _, err := svc.LoginPassword(ctx, "owner", "wrong", "ua", "192.0.2.1"); !errors.Is(err, ErrPasskeyRequired) {
			t.Fatalf("attempt %d err=%v", i, err)
		}
	}
	if err := svc.ClearPasskeys(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.LoginPassword(ctx, "owner", "secret-pass", "ua", "192.0.2.1"); err != nil {
		t.Fatalf("password login after clear should not be rate limited: %v", err)
	}
}

func TestPasskeyLoginOptionsRateLimit(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(t, st)
	ctx := context.Background()
	if err := st.InsertPasskey(ctx, model.Passkey{ID: uuid.NewString(), UserID: svc.UserID(), CredentialID: []byte("cred")}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ {
		if _, _, err := svc.BeginLogin(ctx, "192.0.2.1"); err != nil {
			t.Fatalf("options %d err=%v", i, err)
		}
	}
	if _, _, err := svc.BeginLogin(ctx, "192.0.2.1"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("options after limit err=%v want ErrRateLimited", err)
	}
	if _, _, err := svc.BeginLogin(ctx, "198.51.100.20"); err != nil {
		t.Fatalf("other source should not be limited: %v", err)
	}
}

func TestPasswordLoginRateLimit(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(t, st)
	ctx := context.Background()
	for i := 0; i < 10; i++ {
		if _, _, err := svc.LoginPassword(ctx, "owner", "wrong", "ua", "192.0.2.1"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("attempt %d err=%v", i, err)
		}
	}
	if _, _, err := svc.LoginPassword(ctx, "owner", "secret-pass", "ua", "192.0.2.1"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected rate limit, got %v", err)
	}
	if _, _, err := svc.LoginPassword(ctx, "owner", "secret-pass", "ua", "192.0.2.2"); err != nil {
		t.Fatalf("different source should not be blocked: %v", err)
	}
}

type softAuthenticator struct {
	key     *ecdsa.PrivateKey
	credID  []byte
	userID  []byte
	rpID    string
	origin  string
	signCnt uint32
}

func newSoftAuthenticator(t *testing.T, rpID, origin string, userID []byte) *softAuthenticator {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	credID := make([]byte, 16)
	if _, err := rand.Read(credID); err != nil {
		t.Fatal(err)
	}
	return &softAuthenticator{key: key, credID: credID, userID: userID, rpID: rpID, origin: origin}
}

func (a *softAuthenticator) coseKey(t *testing.T) []byte {
	t.Helper()
	x := make([]byte, 32)
	y := make([]byte, 32)
	a.key.PublicKey.X.FillBytes(x)
	a.key.PublicKey.Y.FillBytes(y)
	m := map[int]any{1: 2, 3: -7, -1: 1, -2: x, -3: y}
	b, err := cbor.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (a *softAuthenticator) registrationBody(t *testing.T, challenge []byte) []byte {
	t.Helper()
	clientData, _ := json.Marshal(map[string]any{
		"type": "webauthn.create", "challenge": base64.RawURLEncoding.EncodeToString(challenge),
		"origin": a.origin, "crossOrigin": false,
	})
	rpHash := sha256.Sum256([]byte(a.rpID))
	authData := append([]byte{}, rpHash[:]...)
	authData = append(authData, 0x01|0x04|0x40)
	var sc [4]byte
	binary.BigEndian.PutUint32(sc[:], 0)
	authData = append(authData, sc[:]...)
	authData = append(authData, make([]byte, 16)...) // AAGUID
	var idLen [2]byte
	binary.BigEndian.PutUint16(idLen[:], uint16(len(a.credID)))
	authData = append(authData, idLen[:]...)
	authData = append(authData, a.credID...)
	authData = append(authData, a.coseKey(t)...)
	attObj, err := cbor.Marshal(map[string]any{
		"fmt": "none", "attStmt": map[string]any{}, "authData": authData,
	})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"id":    base64.RawURLEncoding.EncodeToString(a.credID),
		"rawId": base64.RawURLEncoding.EncodeToString(a.credID),
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
			"attestationObject": base64.RawURLEncoding.EncodeToString(attObj),
		},
		"clientExtensionResults": map[string]any{},
	})
	return body
}

func (a *softAuthenticator) assertionBody(t *testing.T, challenge []byte) []byte {
	t.Helper()
	a.signCnt++
	clientData, _ := json.Marshal(map[string]any{
		"type": "webauthn.get", "challenge": base64.RawURLEncoding.EncodeToString(challenge),
		"origin": a.origin, "crossOrigin": false,
	})
	rpHash := sha256.Sum256([]byte(a.rpID))
	authData := append([]byte{}, rpHash[:]...)
	authData = append(authData, 0x01|0x04)
	var sc [4]byte
	binary.BigEndian.PutUint32(sc[:], a.signCnt)
	authData = append(authData, sc[:]...)
	cdHash := sha256.Sum256(clientData)
	signed := append(append([]byte{}, authData...), cdHash[:]...)
	digest := sha256.Sum256(signed)
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"id":    base64.RawURLEncoding.EncodeToString(a.credID),
		"rawId": base64.RawURLEncoding.EncodeToString(a.credID),
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
			"authenticatorData": base64.RawURLEncoding.EncodeToString(authData),
			"signature":         base64.RawURLEncoding.EncodeToString(sig),
			"userHandle":        base64.RawURLEncoding.EncodeToString(a.userID),
		},
		"clientExtensionResults": map[string]any{},
	})
	return body
}

func TestWebAuthnRegisterAndLoginSuccess(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(t, st)
	ctx := context.Background()
	opts, challengeID, err := svc.BeginRegistration(ctx)
	if err != nil {
		t.Fatalf("BeginRegistration: %v", err)
	}
	auth := newSoftAuthenticator(t, "localhost", "https://localhost", []byte(svc.UserID()))
	regReq := httptest.NewRequest("POST", "https://localhost/api/v1/auth/passkeys/register/verify", bytes.NewReader(auth.registrationBody(t, opts.Response.Challenge)))
	regReq.Header.Set("Content-Type", "application/json")
	pk, err := svc.FinishRegistration(ctx, challengeID, regReq, "Test Key")
	if err != nil {
		t.Fatalf("FinishRegistration: %+v", err)
	}
	if pk.Label != "Test Key" || len(pk.CredentialID) != len(auth.credID) || len(pk.PublicKey) == 0 {
		t.Fatalf("stored passkey=%+v", pk)
	}
	if len(st.passkeys) != 1 {
		t.Fatalf("passkeys=%d", len(st.passkeys))
	}
	// Password login must now be disabled.
	if _, _, err := svc.LoginPassword(ctx, "owner", "secret-pass", "ua", "127.0.0.1"); !errors.Is(err, ErrPasskeyRequired) {
		t.Fatalf("expected passkey required, got %v", err)
	}
	loginOpts, loginChallengeID, err := svc.BeginLogin(ctx)
	if err != nil {
		t.Fatalf("BeginLogin: %v", err)
	}
	loginReq := httptest.NewRequest("POST", "https://localhost/api/v1/auth/passkeys/login/verify", bytes.NewReader(auth.assertionBody(t, loginOpts.Response.Challenge)))
	loginReq.Header.Set("Content-Type", "application/json")
	tok, sess, err := svc.FinishLogin(ctx, loginChallengeID, loginReq, "test-agent")
	if err != nil {
		t.Fatalf("FinishLogin: %v", err)
	}
	if tok == "" || sess.ID == "" {
		t.Fatalf("session=%+v token=%q", sess, tok)
	}
	got, err := svc.Authenticate(ctx, tok)
	if err != nil || got.ID != sess.ID {
		t.Fatalf("Authenticate after passkey login: %+v err=%v", got, err)
	}
	if st.passkeys[0].SignCount != 1 || st.passkeys[0].LastUsedAt == nil {
		t.Fatalf("passkey usage not updated: %+v", st.passkeys[0])
	}
}

func TestPasskeyVerifySourceRateLimitAcrossFreshChallenges(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(t, st)
	ctx := context.Background()
	opts, challengeID, err := svc.BeginRegistration(ctx)
	if err != nil {
		t.Fatalf("BeginRegistration: %v", err)
	}
	authn := newSoftAuthenticator(t, "localhost", "https://localhost", []byte(svc.UserID()))
	regReq := httptest.NewRequest("POST", "https://localhost/api/v1/auth/passkeys/register/verify", bytes.NewReader(authn.registrationBody(t, opts.Response.Challenge)))
	regReq.Header.Set("Content-Type", "application/json")
	if _, err := svc.FinishRegistration(ctx, challengeID, regReq, "Key"); err != nil {
		t.Fatalf("FinishRegistration: %v", err)
	}
	for i := 0; i < 10; i++ {
		_, loginID, err := svc.BeginLogin(ctx, "192.0.2.33")
		if err != nil {
			t.Fatalf("BeginLogin %d: %v", i, err)
		}
		req := httptest.NewRequest("POST", "https://localhost/api/v1/auth/passkeys/login/verify", bytes.NewReader([]byte(`{}`)))
		req.Header.Set("Content-Type", "application/json")
		if _, _, err := svc.FinishLogin(ctx, loginID, req, "ua", "192.0.2.33"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("verify %d err=%v want ErrInvalidCredentials", i, err)
		}
	}
	_, loginID, err := svc.BeginLogin(ctx, "192.0.2.33")
	if err != nil {
		t.Fatalf("BeginLogin after failures: %v", err)
	}
	req := httptest.NewRequest("POST", "https://localhost/api/v1/auth/passkeys/login/verify", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Content-Type", "application/json")
	if _, _, err := svc.FinishLogin(ctx, loginID, req, "ua", "192.0.2.33"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("verify after 10 failures err=%v want ErrRateLimited", err)
	}

	// A different source is not locked out and can complete a valid login.
	loginOpts, loginID, err := svc.BeginLogin(ctx, "198.51.100.20")
	if err != nil {
		t.Fatalf("BeginLogin other source: %v", err)
	}
	loginReq := httptest.NewRequest("POST", "https://localhost/api/v1/auth/passkeys/login/verify", bytes.NewReader(authn.assertionBody(t, loginOpts.Response.Challenge)))
	loginReq.Header.Set("Content-Type", "application/json")
	if tok, sess, err := svc.FinishLogin(ctx, loginID, loginReq, "owner-agent", "198.51.100.20"); err != nil || tok == "" || sess.ID == "" {
		t.Fatalf("FinishLogin other source: tok=%q sess=%+v err=%v", tok, sess, err)
	}
}
