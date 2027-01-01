package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/model"
)

var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrPasskeyRequired    = errors.New("passkey login required")
	ErrRateLimited        = errors.New("too many login attempts")
	ErrInvalidChallenge   = errors.New("invalid or expired challenge")
	ErrNotFound           = errors.New("not found")
)

const (
	challengeTTL = 5 * time.Minute
	sessionTTL   = 30 * 24 * time.Hour

	// MaxUsernameLength bounds password-login input before it reaches the rate limiter.
	MaxUsernameLength = 256
)

type Store interface {
	EnsureOwner(ctx context.Context, userID, displayName string) error
	CountPasskeys(ctx context.Context, userID string) (int, error)
	ListPasskeys(ctx context.Context, userID string) ([]model.Passkey, error)
	GetPasskeyByCredential(ctx context.Context, credentialID []byte) (model.Passkey, error)
	InsertPasskey(ctx context.Context, p model.Passkey) error
	UpdatePasskeyUsage(ctx context.Context, id string, signCount uint32, backupEligible, backupState bool, usedAt time.Time) error
	DeletePasskey(ctx context.Context, userID, passkeyID string) error
	ClearPasskeys(ctx context.Context, userID string) error
	CreateChallenge(ctx context.Context, kind string, challenge []byte, userID string, expires time.Time) (string, error)
	ConsumeChallenge(ctx context.Context, id, kind string) (challenge []byte, userID string, expires time.Time, err error)
	InsertSession(ctx context.Context, s model.Session, tokenHash []byte) error
	SessionByTokenHash(ctx context.Context, tokenHash []byte) (model.Session, error)
	TouchSession(ctx context.Context, id string, at time.Time) error
	RevokeSession(ctx context.Context, id string) error
	ListSessions(ctx context.Context, userID string) ([]model.Session, error)
	RevokeSessionByID(ctx context.Context, userID, id string) error
}

type Config struct {
	Username     string
	PasswordHash string
	RPID         string
	Origin       string
	RPName       string
}

type Service struct {
	store                   Store
	cfg                     Config
	wa                      *webauthn.WebAuthn
	userID                  string
	passwordLimiter         *RateLimiter
	passkeyChallengeLimiter *RateLimiter
	passkeySourceLimiter    *RateLimiter
	passkeyOptionsLimiter   *RateLimiter
	now                     func() time.Time
}

func NewService(store Store, cfg Config) (*Service, error) {
	if cfg.RPName == "" {
		cfg.RPName = "nekono-library"
	}
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          cfg.RPID,
		RPDisplayName: cfg.RPName,
		RPOrigins:     []string{cfg.Origin},
	})
	if err != nil {
		return nil, err
	}
	uid := uuid.NewSHA1(uuid.NameSpaceOID, []byte("nekono-library:"+cfg.Username)).String()
	return &Service{
		store:                   store,
		cfg:                     cfg,
		wa:                      wa,
		userID:                  uid,
		passwordLimiter:         NewRateLimiter(10, 15*time.Minute),
		passkeyChallengeLimiter: NewRateLimiter(10, 15*time.Minute),
		passkeySourceLimiter:    NewRateLimiter(10, 15*time.Minute),
		passkeyOptionsLimiter:   NewRateLimiter(60, 15*time.Minute),
		now:                     time.Now,
	}, nil
}

func (s *Service) UserID() string   { return s.userID }
func (s *Service) Username() string { return s.cfg.Username }

func (s *Service) EnsureOwner(ctx context.Context) error {
	return s.store.EnsureOwner(ctx, s.userID, s.cfg.Username)
}

func (s *Service) HasPasskeys(ctx context.Context) (bool, error) {
	n, err := s.store.CountPasskeys(ctx, s.userID)
	return n > 0, err
}

func (s *Service) ClearPasskeys(ctx context.Context) error {
	return s.store.ClearPasskeys(ctx, s.userID)
}

func hashToken(tok string) []byte {
	h := sha256.Sum256([]byte(tok))
	return h[:]
}

func newToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func isExpired(now, expires time.Time) bool {
	return !now.Before(expires)
}

func (s *Service) LoginPassword(ctx context.Context, username, password, userAgent, rateKey string) (string, model.Session, error) {
	has, err := s.HasPasskeys(ctx)
	if err != nil {
		return "", model.Session{}, err
	}
	if has {
		return "", model.Session{}, ErrPasskeyRequired
	}
	if len(username) > MaxUsernameLength || username != s.cfg.Username {
		return "", model.Session{}, ErrInvalidCredentials
	}
	key := "pw:" + rateKey + ":" + username
	if !s.passwordLimiter.Allow(key) {
		return "", model.Session{}, ErrRateLimited
	}
	ok, err := VerifyPassword(password, s.cfg.PasswordHash)
	if err != nil || !ok {
		return "", model.Session{}, ErrInvalidCredentials
	}
	s.passwordLimiter.Reset(key)
	return s.createSession(ctx, userAgent)
}

func (s *Service) createSession(ctx context.Context, userAgent string) (string, model.Session, error) {
	tok, err := newToken()
	if err != nil {
		return "", model.Session{}, err
	}
	now := s.now()
	sess := model.Session{
		ID:        uuid.NewString(),
		UserID:    s.userID,
		CreatedAt: now,
		ExpiresAt: now.Add(sessionTTL),
		LastSeen:  now,
		UserAgent: userAgent,
	}
	if err := s.store.InsertSession(ctx, sess, hashToken(tok)); err != nil {
		return "", model.Session{}, err
	}
	return tok, sess, nil
}

func (s *Service) Authenticate(ctx context.Context, token string) (model.Session, error) {
	if token == "" {
		return model.Session{}, ErrInvalidCredentials
	}
	sess, err := s.store.SessionByTokenHash(ctx, hashToken(token))
	if err != nil {
		return model.Session{}, err
	}
	now := s.now()
	if sess.RevokedAt != nil || isExpired(now, sess.ExpiresAt) {
		return model.Session{}, ErrInvalidCredentials
	}
	if err := s.store.TouchSession(ctx, sess.ID, now); err == nil {
		sess.LastSeen = now
	}
	return sess, nil
}

func (s *Service) Logout(ctx context.Context, sessionID string) error {
	return s.store.RevokeSession(ctx, sessionID)
}

func (s *Service) ListSessions(ctx context.Context) ([]model.Session, error) {
	return s.store.ListSessions(ctx, s.userID)
}

func (s *Service) RevokeSession(ctx context.Context, id string) error {
	return s.store.RevokeSessionByID(ctx, s.userID, id)
}

func (s *Service) ListPasskeys(ctx context.Context) ([]model.Passkey, error) {
	return s.store.ListPasskeys(ctx, s.userID)
}

func (s *Service) DeletePasskey(ctx context.Context, id string) error {
	return s.store.DeletePasskey(ctx, s.userID, id)
}

type webauthnUser struct {
	id          []byte
	name        string
	displayName string
	creds       []webauthn.Credential
}

func (u *webauthnUser) WebAuthnID() []byte                         { return u.id }
func (u *webauthnUser) WebAuthnName() string                       { return u.name }
func (u *webauthnUser) WebAuthnDisplayName() string                { return u.displayName }
func (u *webauthnUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (s *Service) waUser(ctx context.Context) (*webauthnUser, []model.Passkey, error) {
	passkeys, err := s.store.ListPasskeys(ctx, s.userID)
	if err != nil {
		return nil, nil, err
	}
	u := &webauthnUser{id: []byte(s.userID), name: s.cfg.Username, displayName: s.cfg.Username}
	for _, p := range passkeys {
		u.creds = append(u.creds, toCredential(p))
	}
	return u, passkeys, nil
}

func transportsFromString(s string) []protocol.AuthenticatorTransport {
	if s == "" {
		return nil
	}
	var out []protocol.AuthenticatorTransport
	for _, part := range strings.Split(s, ",") {
		if part != "" {
			out = append(out, protocol.AuthenticatorTransport(part))
		}
	}
	return out
}

func transportsToString(ts []protocol.AuthenticatorTransport) string {
	parts := make([]string, 0, len(ts))
	for _, t := range ts {
		parts = append(parts, string(t))
	}
	return strings.Join(parts, ",")
}

func toCredential(p model.Passkey) webauthn.Credential {
	return webauthn.Credential{
		ID:        p.CredentialID,
		PublicKey: p.PublicKey,
		Transport: transportsFromString(p.Transports),
		Flags: webauthn.CredentialFlags{
			BackupEligible: p.BackupEligible,
			BackupState:    p.BackupState,
		},
		Authenticator: webauthn.Authenticator{
			AAGUID:    p.AAGUID,
			SignCount: p.SignCount,
		},
	}
}

func (s *Service) BeginRegistration(ctx context.Context) (*protocol.CredentialCreation, string, error) {
	u, _, err := s.waUser(ctx)
	if err != nil {
		return nil, "", err
	}
	opts, sd, err := s.wa.BeginRegistration(u,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			UserVerification: protocol.VerificationRequired,
			ResidentKey:      protocol.ResidentKeyRequirementPreferred,
		}),
	)
	if err != nil {
		return nil, "", err
	}
	id, err := s.store.CreateChallenge(ctx, "register", []byte(sd.Challenge), s.userID, s.now().Add(challengeTTL))
	if err != nil {
		return nil, "", err
	}
	return opts, id, nil
}

func (s *Service) FinishRegistration(ctx context.Context, challengeID string, r *http.Request, label string) (model.Passkey, error) {
	challenge, userID, expires, err := s.store.ConsumeChallenge(ctx, challengeID, "register")
	if err != nil {
		return model.Passkey{}, ErrInvalidChallenge
	}
	if userID != s.userID || isExpired(s.now(), expires) {
		return model.Passkey{}, ErrInvalidChallenge
	}
	u, _, err := s.waUser(ctx)
	if err != nil {
		return model.Passkey{}, err
	}
	sd := &webauthn.SessionData{
		Challenge:        string(challenge),
		RelyingPartyID:   s.cfg.RPID,
		Origin:           s.cfg.Origin,
		UserID:           u.WebAuthnID(),
		Expires:          expires,
		UserVerification: protocol.VerificationRequired,
		CredParams:       webauthn.CredentialParametersDefault(),
	}
	cred, err := s.wa.FinishRegistration(u, *sd, r)
	if err != nil {
		return model.Passkey{}, err
	}
	now := s.now()
	p := model.Passkey{
		ID:             uuid.NewString(),
		UserID:         s.userID,
		CredentialID:   cred.ID,
		PublicKey:      cred.PublicKey,
		SignCount:      cred.Authenticator.SignCount,
		Transports:     transportsToString(cred.Transport),
		AAGUID:         cred.Authenticator.AAGUID,
		BackupEligible: cred.Flags.BackupEligible,
		BackupState:    cred.Flags.BackupState,
		Label:          label,
		CreatedAt:      now,
	}
	if err := s.store.InsertPasskey(ctx, p); err != nil {
		return model.Passkey{}, err
	}
	return p, nil
}

func (s *Service) BeginLogin(ctx context.Context, source ...string) (*protocol.CredentialAssertion, string, error) {
	if len(source) > 0 && source[0] != "" {
		if !s.passkeyOptionsLimiter.Allow("opt:" + source[0]) {
			return nil, "", ErrRateLimited
		}
	}
	u, passkeys, err := s.waUser(ctx)
	if err != nil {
		return nil, "", err
	}
	if len(passkeys) == 0 {
		return nil, "", ErrNotFound
	}
	opts, sd, err := s.wa.BeginLogin(u, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, "", err
	}
	id, err := s.store.CreateChallenge(ctx, "login", []byte(sd.Challenge), s.userID, s.now().Add(challengeTTL))
	if err != nil {
		return nil, "", err
	}
	return opts, id, nil
}

func (s *Service) FinishLogin(ctx context.Context, challengeID string, r *http.Request, userAgent string, source ...string) (string, model.Session, error) {
	challenge, userID, expires, err := s.store.ConsumeChallenge(ctx, challengeID, "login")
	if err != nil {
		return "", model.Session{}, ErrInvalidChallenge
	}
	if userID != s.userID || isExpired(s.now(), expires) {
		return "", model.Session{}, ErrInvalidChallenge
	}
	sourceKey := "unknown"
	if len(source) > 0 && source[0] != "" {
		sourceKey = source[0]
	}
	challengeKey := "challenge:" + challengeID
	if !s.passkeyChallengeLimiter.Allow(challengeKey) {
		return "", model.Session{}, ErrRateLimited
	}
	passkeySourceKey := "source:" + sourceKey
	if !s.passkeySourceLimiter.Allow(passkeySourceKey) {
		return "", model.Session{}, ErrRateLimited
	}
	u, passkeys, err := s.waUser(ctx)
	if err != nil {
		return "", model.Session{}, err
	}
	var allowed [][]byte
	for _, p := range passkeys {
		allowed = append(allowed, p.CredentialID)
	}
	sd := &webauthn.SessionData{
		Challenge:            string(challenge),
		RelyingPartyID:       s.cfg.RPID,
		Origin:               s.cfg.Origin,
		UserID:               u.WebAuthnID(),
		Expires:              expires,
		AllowedCredentialIDs: allowed,
		UserVerification:     protocol.VerificationRequired,
	}
	cred, err := s.wa.FinishLogin(u, *sd, r)
	if err != nil {
		return "", model.Session{}, ErrInvalidCredentials
	}
	if pk, err := s.store.GetPasskeyByCredential(ctx, cred.ID); err == nil {
		_ = s.store.UpdatePasskeyUsage(ctx, pk.ID, cred.Authenticator.SignCount, cred.Flags.BackupEligible, cred.Flags.BackupState, s.now())
	}
	s.passkeyChallengeLimiter.Reset(challengeKey)
	s.passkeySourceLimiter.Reset(passkeySourceKey)
	return s.createSession(ctx, userAgent)
}
