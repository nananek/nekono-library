package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/auth"
	"github.com/nananek/nekono-library/server/internal/config"
	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/events"
	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/search"
	"github.com/nananek/nekono-library/server/internal/storage"
	"github.com/nananek/nekono-library/server/internal/web"
)

const (
	sessionCookieName = "library_session"
	uploadChunkSize   = 16 << 20
	maxUploadSize     = 4 << 30
	uploadTTL         = 24 * time.Hour
)

type Store interface {
	ListBooks(ctx context.Context, folder, tag, q, sortBy string, limit, offset int) ([]model.Book, error)
	GetBook(ctx context.Context, id string) (model.Book, error)
	UpdateBook(ctx context.Context, id string, title, author *string, folderSet bool, folderID *string, tags []string) error
	DeleteBook(ctx context.Context, id string) error
	DeleteBookAndListAssets(ctx context.Context, id string) ([]string, error)
	GetPage(ctx context.Context, bookID string, idx int) (model.Page, error)
	ListElements(ctx context.Context, bookID string, pageIdx int) ([]json.RawMessage, error)
	ListPageAnnotationState(ctx context.Context, bookID string, pageIdx int) ([]json.RawMessage, map[string]model.OpWinner, error)
	LatestOpCursor(ctx context.Context, bookID string) (int64, error)
	ListOutlines(ctx context.Context, bookID string) ([]model.OutlineNode, error)
	ListFolders(ctx context.Context) ([]model.Folder, error)
	FolderExists(ctx context.Context, id string) (bool, error)
	CreateFolder(ctx context.Context, parentID *string, name string) (model.Folder, error)
	UpdateFolder(ctx context.Context, id string, name *string, parentSet bool, parentID *string) error
	DeleteFolder(ctx context.Context, id string, recursive bool) error
	ListTags(ctx context.Context) ([]map[string]any, error)
	InsertUpload(ctx context.Context, u model.Upload) error
	GetUpload(ctx context.Context, id string) (model.Upload, error)
	SetUploadPart(ctx context.Context, id string, part int, info model.UploadPartInfo) (int64, error)
	SetUploadMultipartID(ctx context.Context, id, multipartID string) error
	CompleteUpload(ctx context.Context, id string, metadata map[string]any, jobID string) error
	DeleteUpload(ctx context.Context, id string) error
	LockUpload(ctx context.Context, id string) (func(), error)
	RegisterUploadObject(ctx context.Context, uploadID, key string) error
	MarkUploadObjectReclaim(ctx context.Context, uploadID, key string) error
	CommitUploadPart(ctx context.Context, id, partKey string, info model.UploadPartInfo, setMultipartID string, now time.Time) (int64, error)
	BeginUploadFinalizing(ctx context.Context, id string, now time.Time) (model.Upload, error)
	FinishUploadFinalization(ctx context.Context, id string, baseSize int64, abortMultipartID string) error
	BeginUploadCompleting(ctx context.Context, id string, metadata map[string]any, now time.Time) (model.Upload, error)
	RecordUploadFinal(ctx context.Context, id, finalKey, finalSHA string) error
	FinalizeCompletedUpload(ctx context.Context, id string) (string, error)
	RevertUploadCompletingToOpen(ctx context.Context, id string) error
	RevertCompletingToStagedBase(ctx context.Context, id string, baseSize int64) error
	RemoveUpload(ctx context.Context, id string) (model.Upload, error)
	ReclaimUploadObjects(ctx context.Context, uploadID string, limit int, deleteBlob func(context.Context, string) error, abortMultipart func(context.Context, string, string) error) (int, error)
	ReclaimUploadMultipartAborts(ctx context.Context, uploadID string, limit int, abortMultipart func(context.Context, string, string) error) (int, error)
	CreateJob(ctx context.Context, kind string, args any) (string, error)
	GetJob(ctx context.Context, id string) (model.Job, error)
	ListPages(ctx context.Context, bookID string) ([]model.Page, error)
	CountAssetReferences(ctx context.Context, key string) (int, error)
	CountActiveAssetOwners(ctx context.Context, key string) (int, error)
	RecordBookAsset(ctx context.Context, bookID, key string) error
	ListBookAssetKeys(ctx context.Context, bookID string) ([]string, error)
	RegisterBookAsset(ctx context.Context, bookID, key string, ensureBlob func(context.Context) error) error
	ReclaimAssetIfUnused(ctx context.Context, key string, deleteBlob func(context.Context, string) error) (bool, error)
	RegisterDevice(ctx context.Context, id, name string) (model.Device, bool, error)
	ListDevices(ctx context.Context) ([]model.Device, error)
	AppendOps(ctx context.Context, bookID string, ops []model.OpInput) ([]model.OpResult, error)
	ListChanges(ctx context.Context, bookID string, since int64, limit int) ([]model.ChangeOp, int64, bool, error)
}

type Server struct {
	cfg            config.Config
	store          Store
	auth           *auth.Service
	blobs          storage.BlobStore
	searcher       search.Searcher
	hub            *events.Hub
	mux            *http.ServeMux
	static         fs.FS
	pageRenderSem  chan struct{}
	renderPageData func(context.Context, []byte, int) ([]byte, error)
}

type Options struct {
	Config   config.Config
	Store    Store
	Auth     *auth.Service
	Blobs    storage.BlobStore
	Searcher search.Searcher
	Hub      *events.Hub
}

func New(opts Options) *Server {
	renderSlots := runtime.GOMAXPROCS(0) / 2
	if renderSlots < 1 {
		renderSlots = 1
	}
	s := &Server{
		cfg: opts.Config, store: opts.Store, auth: opts.Auth, blobs: opts.Blobs,
		searcher: opts.Searcher, hub: opts.Hub, mux: http.NewServeMux(),
		pageRenderSem:  make(chan struct{}, renderSlots),
		renderPageData: renderImageJPEG,
	}
	s.static = web.FS()
	if s.cfg.DevStaticDir != "" {
		s.static = os.DirFS(s.cfg.DevStaticDir)
	}
	if s.cfg.AppVersion == "" {
		s.cfg.AppVersion = "dev"
	}
	if s.hub == nil {
		s.hub = events.NewHub()
	}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler { return s }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-App-Version", s.cfg.AppVersion)
	w.Header().Set("Access-Control-Expose-Headers", "X-App-Version")
	if methodStateChanging(r.Method) {
		if origin := r.Header.Get("Origin"); origin != "" && origin != s.cfg.Origin {
			writeError(w, http.StatusForbidden, "origin_mismatch", "cross-origin request rejected")
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}

func methodStateChanging(m string) bool {
	switch m {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

func (s *Server) routes() {
	// Auth
	s.mux.HandleFunc("POST /api/v1/auth/password/login", s.handlePasswordLogin)
	s.mux.HandleFunc("POST /api/v1/auth/passkeys/login/options", s.handlePasskeyLoginOptions)
	s.mux.HandleFunc("POST /api/v1/auth/passkeys/login/verify", s.handlePasskeyLoginVerify)
	s.mux.HandleFunc("GET /api/v1/auth/me", s.handleMe)
	s.mux.HandleFunc("GET /api/v1/version", s.handleVersion)
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	s.mux.HandleFunc("POST /api/v1/auth/passkeys/register/options", s.authed(s.handlePasskeyRegisterOptions))
	s.mux.HandleFunc("POST /api/v1/auth/passkeys/register/verify", s.authed(s.handlePasskeyRegisterVerify))
	s.mux.HandleFunc("GET /api/v1/auth/passkeys", s.authed(s.handleListPasskeys))
	s.mux.HandleFunc("POST /api/v1/auth/passkeys", s.authed(s.handlePasskeyRegisterOptions))
	s.mux.HandleFunc("DELETE /api/v1/auth/passkeys/{id}", s.authed(s.handleDeletePasskey))
	s.mux.HandleFunc("GET /api/v1/auth/sessions", s.authed(s.handleListSessions))
	s.mux.HandleFunc("DELETE /api/v1/auth/sessions/{id}", s.authed(s.handleDeleteSession))

	// Library
	s.mux.HandleFunc("GET /api/v1/books", s.authed(s.handleListBooks))
	s.mux.HandleFunc("GET /api/v1/books/{id}", s.authed(s.handleGetBook))
	s.mux.HandleFunc("PATCH /api/v1/books/{id}", s.authed(s.handleUpdateBook))
	s.mux.HandleFunc("DELETE /api/v1/books/{id}", s.authed(s.handleDeleteBook))
	s.mux.HandleFunc("GET /api/v1/books/{id}/pages/{n}", s.authed(s.handleGetPage))
	s.mux.HandleFunc("GET /api/v1/books/{id}/pages/{n}/image", s.authed(s.handlePageImage))
	s.mux.HandleFunc("POST /api/v1/books/{id}/assets", s.authed(s.handleUploadBookAsset))
	s.mux.HandleFunc("GET /api/v1/books/{id}/assets/{sha256}", s.authed(s.handleGetBookAsset))
	s.mux.HandleFunc("GET /api/v1/bench/payload", s.authed(s.handleBenchPayload))
	s.mux.HandleFunc("GET /api/v1/books/{id}/outline", s.authed(s.handleGetOutline))
	s.mux.HandleFunc("GET /api/v1/folders", s.authed(s.handleListFolders))
	s.mux.HandleFunc("POST /api/v1/folders", s.authed(s.handleCreateFolder))
	s.mux.HandleFunc("PATCH /api/v1/folders/{id}", s.authed(s.handleUpdateFolder))
	s.mux.HandleFunc("DELETE /api/v1/folders/{id}", s.authed(s.handleDeleteFolder))
	s.mux.HandleFunc("GET /api/v1/tags", s.authed(s.handleListTags))
	s.mux.HandleFunc("GET /api/v1/search", s.authed(s.handleSearch))

	// Devices and annotation sync
	s.mux.HandleFunc("POST /api/v1/devices", s.authed(s.handleRegisterDevice))
	s.mux.HandleFunc("GET /api/v1/devices", s.authed(s.handleListDevices))
	s.mux.HandleFunc("POST /api/v1/books/{id}/ops", s.authed(s.handlePostOps))
	s.mux.HandleFunc("GET /api/v1/books/{id}/changes", s.authed(s.handleGetChanges))

	// Uploads
	s.mux.HandleFunc("POST /api/v1/uploads", s.authed(s.handleCreateUpload))
	s.mux.HandleFunc("PUT /api/v1/uploads/{id}", s.authed(s.handlePutUpload))
	s.mux.HandleFunc("POST /api/v1/uploads/{id}/complete", s.authed(s.handleCompleteUpload))
	s.mux.HandleFunc("DELETE /api/v1/uploads/{id}", s.authed(s.handleDeleteUpload))

	// Exports / jobs / events
	s.mux.HandleFunc("POST /api/v1/books/{id}/exports", s.authed(s.handleCreateExport))
	s.mux.HandleFunc("GET /api/v1/jobs/{id}", s.authed(s.handleGetJob))
	s.mux.HandleFunc("GET /api/v1/exports/{id}/file", s.authed(s.handleExportFile))
	s.mux.HandleFunc("GET /api/v1/events", s.authed(s.handleEvents))

	s.mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "unknown API endpoint")
	})

	// Static PWA
	s.mux.HandleFunc("/", s.handleStatic)
}

func (s *Server) authed(fn func(http.ResponseWriter, *http.Request, model.Session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := s.session(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "login required")
			return
		}
		fn(w, r, sess)
	}
}

func (s *Server) session(r *http.Request) (model.Session, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return model.Session{}, false
	}
	sess, err := s.auth.Authenticate(r.Context(), c.Value)
	if err != nil {
		return model.Session{}, false
	}
	return sess, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func writeInternalError(w http.ResponseWriter, err error) {
	log.Printf("internal error: %q", err)
	writeError(w, http.StatusInternalServerError, "internal", "internal server error")
}

func decodeJSON(r *http.Request, dst any) error {
	ct := r.Header.Get("Content-Type")
	if ct != "" && !strings.HasPrefix(ct, "application/json") {
		return fmt.Errorf("expected application/json")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

func parseUUIDValue(value string) (string, bool) {
	parsed, err := uuid.Parse(value)
	if err != nil {
		return "", false
	}
	return parsed.String(), true
}

func parseOptionalUUID(value string) (string, bool) {
	if value == "" {
		return "", true
	}
	return parseUUIDValue(value)
}

func requirePathUUID(w http.ResponseWriter, r *http.Request, notFoundMessage string) (string, bool) {
	id, ok := parseUUIDValue(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", notFoundMessage)
		return "", false
	}
	return id, true
}

func (s *Server) setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int((30 * 24 * time.Hour).Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
}

// ---- auth handlers ----

func (s *Server) handlePasswordLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON body")
		return
	}
	if len(in.Username) > auth.MaxUsernameLength {
		writeError(w, http.StatusBadRequest, "invalid_request", "username is too long")
		return
	}
	tok, _, err := s.auth.LoginPassword(r.Context(), in.Username, in.Password, r.UserAgent(), clientSourceIP(r))
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrPasskeyRequired):
			writeError(w, http.StatusForbidden, "passkey_required", "password login is disabled; use a passkey")
		case errors.Is(err, auth.ErrRateLimited):
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many login attempts")
		case errors.Is(err, auth.ErrInvalidCredentials):
			writeError(w, http.StatusUnauthorized, "invalid_credentials", "invalid username or password")
		default:
			log.Printf("password login: %q", err)
			writeError(w, http.StatusInternalServerError, "internal", "login failed")
		}
		return
	}
	s.setSessionCookie(w, tok)
	has, _ := s.auth.HasPasskeys(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true, "user_id": s.auth.UserID(), "username": s.auth.Username(), "has_passkeys": has,
	})
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"version": s.cfg.AppVersion})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	has, err := s.auth.HasPasskeys(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to inspect auth state")
		return
	}
	if sess, ok := s.session(r); ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated": true, "user_id": sess.UserID, "username": s.auth.Username(), "has_passkeys": has,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": false, "has_passkeys": has})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if sess, ok := s.session(r); ok {
		_ = s.auth.Logout(r.Context(), sess.ID)
	}
	s.clearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePasskeyRegisterOptions(w http.ResponseWriter, r *http.Request, _ model.Session) {
	opts, challengeID, err := s.auth.BeginRegistration(r.Context())
	if err != nil {
		log.Printf("passkey begin registration: %q", err)
		writeError(w, http.StatusInternalServerError, "internal", "failed to create registration options")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"challenge_id": challengeID, "options": opts})
}

func (s *Server) handlePasskeyRegisterVerify(w http.ResponseWriter, r *http.Request, _ model.Session) {
	challengeID := r.URL.Query().Get("challenge_id")
	if challengeID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "challenge_id required")
		return
	}
	parsedChallengeID, ok := parseUUIDValue(challengeID)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "challenge_id must be a UUID")
		return
	}
	challengeID = parsedChallengeID
	label := r.URL.Query().Get("label")
	pk, err := s.auth.FinishRegistration(r.Context(), challengeID, r, label)
	if err != nil {
		log.Printf("passkey registration: %q", err)
		writeError(w, http.StatusBadRequest, "registration_failed", "passkey registration failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": pk.ID, "label": pk.Label, "created_at": pk.CreatedAt,
	})
}

func (s *Server) handlePasskeyLoginOptions(w http.ResponseWriter, r *http.Request) {
	opts, challengeID, err := s.auth.BeginLogin(r.Context(), clientSourceIP(r))
	if err != nil {
		if errors.Is(err, auth.ErrRateLimited) {
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many login attempts")
			return
		}
		if errors.Is(err, auth.ErrNotFound) {
			writeError(w, http.StatusConflict, "no_passkeys", "no passkeys registered")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "failed to create login options")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"challenge_id": challengeID, "options": opts})
}

func (s *Server) handlePasskeyLoginVerify(w http.ResponseWriter, r *http.Request) {
	challengeID := r.URL.Query().Get("challenge_id")
	if challengeID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "challenge_id required")
		return
	}
	parsedChallengeID, ok := parseUUIDValue(challengeID)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "challenge_id must be a UUID")
		return
	}
	challengeID = parsedChallengeID
	tok, _, err := s.auth.FinishLogin(r.Context(), challengeID, r, r.UserAgent(), clientSourceIP(r))
	if err != nil {
		if errors.Is(err, auth.ErrRateLimited) {
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many login attempts")
			return
		}
		writeError(w, http.StatusUnauthorized, "login_failed", "passkey login failed")
		return
	}
	s.setSessionCookie(w, tok)
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true, "user_id": s.auth.UserID(), "username": s.auth.Username(), "has_passkeys": true})
}

func (s *Server) handleListPasskeys(w http.ResponseWriter, r *http.Request, _ model.Session) {
	list, err := s.auth.ListPasskeys(r.Context())
	if err != nil {
		writeInternalError(w, err)
		return
	}
	if list == nil {
		list = []model.Passkey{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"passkeys": list})
}

func (s *Server) handleDeletePasskey(w http.ResponseWriter, r *http.Request, _ model.Session) {
	id, ok := requirePathUUID(w, r, "passkey not found")
	if !ok {
		return
	}
	if err := s.auth.DeletePasskey(r.Context(), id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "passkey not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request, sess model.Session) {
	list, err := s.auth.ListSessions(r.Context())
	if err != nil {
		writeInternalError(w, err)
		return
	}
	items := make([]map[string]any, 0, len(list))
	for _, x := range list {
		items = append(items, map[string]any{
			"id": x.ID, "created_at": x.CreatedAt, "expires_at": x.ExpiresAt,
			"last_seen_at": x.LastSeen, "user_agent": x.UserAgent, "current": x.ID == sess.ID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": items})
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request, sess model.Session) {
	id, ok := requirePathUUID(w, r, "session not found")
	if !ok {
		return
	}
	if err := s.auth.RevokeSession(r.Context(), id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "session not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	if id == sess.ID {
		s.clearSessionCookie(w)
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- library handlers ----

func (s *Server) handleListBooks(w http.ResponseWriter, r *http.Request, _ model.Session) {
	q := r.URL.Query()
	limit := 100
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	offset := 0
	if v := q.Get("cursor"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			offset = n
		}
	}
	folder, ok := parseOptionalUUID(q.Get("folder"))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "folder must be a UUID")
		return
	}
	books, err := s.store.ListBooks(r.Context(), folder, q.Get("tag"), q.Get("q"), q.Get("sort"), limit, offset)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	if books == nil {
		books = []model.Book{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"books": books})
}

func (s *Server) requireActiveBook(w http.ResponseWriter, r *http.Request) (model.Book, string, bool) {
	id, ok := requirePathUUID(w, r, "book not found")
	if !ok {
		return model.Book{}, "", false
	}
	b, err := s.store.GetBook(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "book not found")
			return model.Book{}, "", false
		}
		writeInternalError(w, err)
		return model.Book{}, "", false
	}
	return b, id, true
}

func (s *Server) handleGetBook(w http.ResponseWriter, r *http.Request, _ model.Session) {
	b, _, ok := s.requireActiveBook(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) handleUpdateBook(w http.ResponseWriter, r *http.Request, _ model.Session) {
	_, bookID, ok := s.requireActiveBook(w, r)
	if !ok {
		return
	}
	var raw map[string]json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON body")
		return
	}
	var title, author *string
	if v, ok := raw["title"]; ok {
		var t string
		if err := json.Unmarshal(v, &t); err != nil || strings.TrimSpace(t) == "" {
			writeError(w, http.StatusBadRequest, "invalid_request", "title must be a non-empty string")
			return
		}
		title = &t
	}
	if v, ok := raw["author"]; ok {
		var a string
		if err := json.Unmarshal(v, &a); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "author must be a string")
			return
		}
		author = &a
	}
	folderSet := false
	var folderID *string
	if v, ok := raw["folder_id"]; ok {
		folderSet = true
		if string(v) != "null" {
			var fid string
			if err := json.Unmarshal(v, &fid); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_request", "folder_id must be a string or null")
				return
			}
			parsed, ok := parseUUIDValue(fid)
			if !ok {
				writeError(w, http.StatusBadRequest, "invalid_request", "folder_id must be a UUID")
				return
			}
			folderID = &parsed
		}
	}
	var tags []string
	tagsSet := false
	if v, ok := raw["tags"]; ok {
		tagsSet = true
		if err := json.Unmarshal(v, &tags); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "tags must be an array of strings")
			return
		}
	}
	err := s.store.UpdateBook(r.Context(), bookID, title, author, folderSet, folderID, func() []string {
		if tagsSet {
			return tags
		}
		return nil
	}())
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "book not found")
			return
		}
		if errors.Is(err, db.ErrFolderNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "folder not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	b, err := s.store.GetBook(r.Context(), bookID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "book not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) handleDeleteBook(w http.ResponseWriter, r *http.Request, _ model.Session) {
	_, id, ok := s.requireActiveBook(w, r)
	if !ok {
		return
	}
	keyList, err := s.store.DeleteBookAndListAssets(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "book not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	if len(keyList) > 0 {
		baseCtx := context.WithoutCancel(r.Context())
		syncCtx, cancel := context.WithTimeout(baseCtx, 2*time.Second)
		completed := s.reclaimAssetKeys(syncCtx, keyList)
		cancel()
		if !completed {
			go func() {
				bgCtx, bgCancel := context.WithTimeout(baseCtx, 30*time.Second)
				defer bgCancel()
				s.reclaimAssetKeys(bgCtx, keyList)
			}()
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) reclaimAssetKeys(ctx context.Context, keyList []string) bool {
	if s.blobs == nil {
		return true
	}
	deleteBlob := func(ctx context.Context, key string) error {
		err := s.blobs.Delete(ctx, key)
		if errors.Is(err, storage.ErrNotFound) {
			return nil
		}
		return err
	}
	seen := map[string]struct{}{}
	completed := true
	for _, key := range keyList {
		if key == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if ctx.Err() != nil {
			return false
		}
		if _, err := s.store.ReclaimAssetIfUnused(ctx, key, deleteBlob); err != nil {
			log.Printf("delete book asset %s: %q", key, err)
			if ctx.Err() != nil {
				return false
			}
			completed = false
		}
	}
	return completed
}

func (s *Server) handleGetPage(w http.ResponseWriter, r *http.Request, _ model.Session) {
	_, bookID, ok := s.requireActiveBook(w, r)
	if !ok {
		return
	}
	number, err := strconv.Atoi(r.PathValue("n"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid page number")
		return
	}
	pageIndex, ok := model.PageIndexFromNumberForStorage(model.PageNumber(number))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid page number")
		return
	}
	idx := int(pageIndex)
	p, err := s.store.GetPage(r.Context(), bookID, idx)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "page not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	var pageRef struct {
		Kind string `json:"kind"`
	}
	_ = json.Unmarshal(p.BgRef, &pageRef)
	if pageRef.Kind == "pdf" {
		writeError(w, http.StatusConflict, "legacy_pdf_background", "旧形式の本です。削除して取り込み直してください")
		return
	}
	// Read the cursor before the element state so the snapshot can only be
	// newer than the returned cursor; changes since the cursor may replay an
	// op already present here, which is harmless via LWW.
	cursor, err := s.store.LatestOpCursor(r.Context(), p.BookID)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	elements, lww, err := s.store.ListPageAnnotationState(r.Context(), p.BookID, p.Idx)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	if elements == nil {
		elements = []json.RawMessage{}
	}
	if lww == nil {
		lww = map[string]model.OpWinner{}
	}
	pageNumber := model.PageNumberFromIndex(model.PageIndex(p.Idx))
	writeJSON(w, http.StatusOK, map[string]any{
		"book_id": p.BookID, "idx": pageNumber, "page": pageNumber,
		"width_pt": p.WidthPt, "height_pt": p.HeightPt,
		"text": p.Text, "text_source": p.TextSource, "text_revision": p.TextRevision,
		"words": p.Words, "bg_ref": json.RawMessage(p.BgRef),
		"elements": elements, "element_lww": lww, "annotation_cursor": cursor,
	})
}

type outlineNodeResponse struct {
	ID       string                `json:"id"`
	ParentID *string               `json:"parent_id"`
	Title    string                `json:"title"`
	PageIdx  model.PageNumber      `json:"page_idx"`
	SortKey  string                `json:"sort_key"`
	Children []outlineNodeResponse `json:"children,omitempty"`
}

func outlineResponses(nodes []model.OutlineNode) []outlineNodeResponse {
	out := make([]outlineNodeResponse, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, outlineNodeResponse{
			ID: n.ID, ParentID: n.ParentID, Title: n.Title,
			PageIdx: model.PageNumberFromIndex(model.PageIndex(n.PageIdx)),
			SortKey: n.SortKey, Children: outlineResponses(n.Children),
		})
	}
	return out
}

func (s *Server) handleGetOutline(w http.ResponseWriter, r *http.Request, _ model.Session) {
	_, bookID, ok := s.requireActiveBook(w, r)
	if !ok {
		return
	}
	nodes, err := s.store.ListOutlines(r.Context(), bookID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "book not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	if nodes == nil {
		nodes = []model.OutlineNode{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"outline": outlineResponses(nodes)})
}

func (s *Server) handleListFolders(w http.ResponseWriter, r *http.Request, _ model.Session) {
	list, err := s.store.ListFolders(r.Context())
	if err != nil {
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": buildFolderTree(list)})
}

type folderNode struct {
	ID       string       `json:"id"`
	ParentID *string      `json:"parent_id"`
	Name     string       `json:"name"`
	SortKey  string       `json:"sort_key"`
	Children []folderNode `json:"children"`
}

func buildFolderTree(list []model.Folder) []folderNode {
	byParent := map[string][]model.Folder{}
	ids := map[string]bool{}
	for _, f := range list {
		ids[f.ID] = true
	}
	for _, f := range list {
		key := ""
		if f.ParentID != nil && ids[*f.ParentID] {
			key = *f.ParentID
		}
		byParent[key] = append(byParent[key], f)
	}
	var build func(key string) []folderNode
	build = func(key string) []folderNode {
		items := byParent[key]
		out := make([]folderNode, 0, len(items))
		for _, f := range items {
			out = append(out, folderNode{
				ID: f.ID, ParentID: f.ParentID, Name: f.Name, SortKey: f.SortKey,
				Children: build(f.ID),
			})
		}
		return out
	}
	return build("")
}

func (s *Server) handleCreateFolder(w http.ResponseWriter, r *http.Request, _ model.Session) {
	var raw map[string]json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON body")
		return
	}
	var name string
	if v, ok := raw["name"]; ok {
		if err := json.Unmarshal(v, &name); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "folder name is required")
			return
		}
	}
	if strings.TrimSpace(name) == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "folder name is required")
		return
	}
	var parentID *string
	if v, ok := raw["parent_id"]; ok {
		var p *string
		if err := json.Unmarshal(v, &p); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "parent_id must be a UUID")
			return
		}
		if p != nil {
			parsed, ok := parseUUIDValue(*p)
			if !ok {
				writeError(w, http.StatusBadRequest, "invalid_request", "parent_id must be a UUID")
				return
			}
			parentID = &parsed
		}
	}
	f, err := s.store.CreateFolder(r.Context(), parentID, name)
	if err != nil {
		if errors.Is(err, db.ErrFolderExists) {
			writeError(w, http.StatusConflict, "folder_exists", "folder already exists")
			return
		}
		if errors.Is(err, db.ErrFolderNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "parent folder not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, f)
}

func (s *Server) handleUpdateFolder(w http.ResponseWriter, r *http.Request, _ model.Session) {
	id, ok := requirePathUUID(w, r, "folder not found")
	if !ok {
		return
	}
	var raw map[string]json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON body")
		return
	}
	var name *string
	if v, ok := raw["name"]; ok {
		var n string
		if err := json.Unmarshal(v, &n); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid name")
			return
		}
		name = &n
	}
	parentSet := false
	var parentID *string
	if v, ok := raw["parent_id"]; ok {
		parentSet = true
		if string(v) != "null" {
			var p string
			if err := json.Unmarshal(v, &p); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_request", "invalid parent_id")
				return
			}
			parsed, ok := parseUUIDValue(p)
			if !ok {
				writeError(w, http.StatusBadRequest, "invalid_request", "parent_id must be a UUID")
				return
			}
			parentID = &parsed
		}
	}
	if err := s.store.UpdateFolder(r.Context(), id, name, parentSet, parentID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "folder not found")
			return
		}
		if errors.Is(err, db.ErrFolderExists) {
			writeError(w, http.StatusConflict, "folder_exists", "folder already exists")
			return
		}
		if errors.Is(err, db.ErrFolderNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "parent folder not found")
			return
		}
		log.Printf("update folder: %q", err)
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid folder update")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeleteFolder(w http.ResponseWriter, r *http.Request, _ model.Session) {
	id, ok := requirePathUUID(w, r, "folder not found")
	if !ok {
		return
	}
	recursive := r.URL.Query().Get("recursive") == "true"
	if err := s.store.DeleteFolder(r.Context(), id, recursive); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "folder not found")
			return
		}
		log.Printf("delete folder: %q", err)
		writeError(w, http.StatusConflict, "folder_not_empty", "folder is not empty or cannot be deleted")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListTags(w http.ResponseWriter, r *http.Request, _ model.Session) {
	tags, err := s.store.ListTags(r.Context())
	if err != nil {
		writeInternalError(w, err)
		return
	}
	if tags == nil {
		tags = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tags": tags})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request, _ model.Session) {
	if s.searcher == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "search is not configured")
		return
	}
	q := r.URL.Query()
	limit := 20
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			if n > 100 {
				n = 100
			}
			limit = n
		}
	}
	offset := 0
	if v := q.Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			offset = n
		}
	}
	folder, ok := parseOptionalUUID(q.Get("folder"))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "folder must be a UUID")
		return
	}
	bookIDParam := "doc_id"
	rawBookID := q.Get("doc_id")
	if rawBookID == "" {
		rawBookID = q.Get("book_id")
		bookIDParam = "book_id"
	}
	bookID, ok := parseOptionalUUID(rawBookID)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", bookIDParam+" must be a UUID")
		return
	}
	query := search.Query{
		Query: q.Get("q"), Folder: folder, Tag: q.Get("tag"), BookID: bookID, Limit: limit, Offset: offset,
	}
	var hits []model.Hit
	total := 0
	hasMore := false
	totalTruncated := false
	if paged, ok := s.searcher.(search.PagedSearcher); ok {
		result, err := paged.SearchPaged(r.Context(), query)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		hits, total, hasMore, totalTruncated = result.Hits, result.Total, result.HasMore, result.TotalTruncated
	} else {
		var err error
		hits, err = s.searcher.Search(r.Context(), query)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		for _, h := range hits {
			if len(h.Occurrences) > 0 {
				total += len(h.Occurrences)
			} else {
				total++
			}
		}
	}
	if hits == nil {
		hits = []model.Hit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"hits": hits, "query": q.Get("q"), "total": total, "total_truncated": totalTruncated,
		"limit": limit, "offset": offset, "has_more": hasMore,
	})
}

// ---- uploads ----

const uploadChunkedMode = "chunked"

type uploadError struct {
	status  int
	code    string
	message string
}

func (e *uploadError) Error() string { return e.message }

func newUploadError(status int, code, message string) error {
	return &uploadError{status: status, code: code, message: message}
}

func uploadUsesLegacyMultipart(u model.Upload) bool {
	return u.Mode != uploadChunkedMode && u.Mode != "legacy_staged" && u.MultipartID != "" &&
		u.MultipartID != uploadStagedMode && u.MultipartID != uploadChunkedMode
}

func uploadIsLegacyStaged(u model.Upload) bool {
	return db.UploadIsLegacyStaged(u)
}

func (s *Server) writeUploadError(w http.ResponseWriter, err error) {
	var ue *uploadError
	if errors.As(err, &ue) {
		writeError(w, ue.status, ue.code, ue.message)
		return
	}
	var ve *db.UploadValidationError
	if errors.As(err, &ve) {
		writeError(w, http.StatusConflict, "incomplete_upload", ve.Message)
		return
	}
	switch {
	case errors.Is(err, db.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "upload not found")
	case errors.Is(err, db.ErrUploadNotOpen):
		writeError(w, http.StatusConflict, "upload_not_open", "upload is not open")
	case errors.Is(err, db.ErrUploadExpired):
		writeError(w, http.StatusGone, "upload_expired", "upload session expired")
	default:
		writeInternalError(w, err)
	}
}

func normalizeUploadID(r *http.Request) (string, bool) {
	return parseUUIDValue(r.PathValue("id"))
}

func (s *Server) handleCreateUpload(w http.ResponseWriter, r *http.Request, _ model.Session) {
	var in struct {
		Filename string `json:"filename"`
		Size     int64  `json:"size"`
		SHA256   string `json:"sha256"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON body")
		return
	}
	in.Filename = strings.TrimSpace(in.Filename)
	if in.Filename == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "filename required")
		return
	}
	if in.Size <= 0 || in.Size > maxUploadSize {
		writeError(w, http.StatusBadRequest, "invalid_size", "size must be between 1 and 4GiB")
		return
	}
	if in.SHA256 != "" {
		if len(in.SHA256) != 64 {
			writeError(w, http.StatusBadRequest, "invalid_request", "sha256 must be 64 hex characters")
			return
		}
		if _, err := hexDecode(in.SHA256); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "sha256 must be hex")
			return
		}
	}
	id := uuid.NewString()
	key := storage.UploadKey(id)
	now := time.Now()
	u := model.Upload{
		ID: id, State: "open", Filename: in.Filename, Size: in.Size, SHA256: strings.ToLower(in.SHA256),
		Received: 0, ObjectKey: key, Metadata: map[string]any{}, ExpiresAt: now.Add(uploadTTL),
		CreatedAt: now, ChunkSize: uploadChunkSize, MultipartID: uploadChunkedMode, Mode: uploadChunkedMode,
		Parts: map[string]model.UploadPartInfo{},
	}
	if err := s.store.InsertUpload(r.Context(), u); err != nil {
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"upload_id": id, "chunk_size": uploadChunkSize, "expires_at": u.ExpiresAt,
	})
}

func hexDecode(s string) ([]byte, error) {
	out := make([]byte, len(s)/2)
	for i := 0; i < len(out); i++ {
		a, b := hexVal(s[2*i]), hexVal(s[2*i+1])
		if a < 0 || b < 0 {
			return nil, errors.New("invalid hex")
		}
		out[i] = byte(a<<4 | b)
	}
	return out, nil
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

const uploadStagedMode = "staged"

func (s *Server) handlePutUpload(w http.ResponseWriter, r *http.Request, _ model.Session) {
	id, ok := normalizeUploadID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "upload not found")
		return
	}
	unlock, err := s.store.LockUpload(r.Context(), id)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	defer unlock()
	u, err := s.store.GetUpload(r.Context(), id)
	if err != nil {
		s.writeUploadError(w, err)
		return
	}
	if u.State == "finalizing" {
		if err := s.finalizeLegacyMultipart(r.Context(), u); err != nil {
			s.writeUploadError(w, err)
			return
		}
		u, err = s.store.GetUpload(r.Context(), id)
		if err != nil {
			s.writeUploadError(w, err)
			return
		}
	}
	if u.State != "open" {
		writeError(w, http.StatusConflict, "upload_not_open", "upload is not open")
		return
	}
	if uploadIsLegacyStaged(u) {
		writeError(w, http.StatusConflict, "incomplete_upload", "upload requires re-upload")
		return
	}
	if time.Now().After(u.ExpiresAt) {
		writeError(w, http.StatusGone, "upload_expired", "upload session expired")
		return
	}
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		writeError(w, http.StatusBadRequest, "invalid_offset", "offset query parameter required")
		return
	}
	if u.ChunkSize <= 0 {
		u.ChunkSize = uploadChunkSize
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, u.ChunkSize+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read_error", "failed to read request body")
		return
	}
	if int64(len(data)) == 0 {
		writeError(w, http.StatusBadRequest, "empty_chunk", "empty chunk")
		return
	}
	if int64(len(data)) > u.ChunkSize {
		writeError(w, http.StatusRequestEntityTooLarge, "chunk_too_large", "chunk is larger than chunk_size")
		return
	}
	if offset > u.Size || int64(len(data)) > u.Size-offset {
		writeError(w, http.StatusBadRequest, "out_of_range", "chunk exceeds declared file size")
		return
	}
	aligned := offset%u.ChunkSize == 0 && (int64(len(data)) == u.ChunkSize || offset+int64(len(data)) == u.Size)
	if uploadUsesLegacyMultipart(u) && !aligned {
		if err := s.finalizeLegacyMultipart(r.Context(), u); err != nil {
			s.writeUploadError(w, err)
			return
		}
		u, err = s.store.GetUpload(r.Context(), id)
		if err != nil {
			s.writeUploadError(w, err)
			return
		}
	}
	sum := sha256.Sum256(data)
	sha := fmt.Sprintf("%x", sum)
	var received int64
	if uploadUsesLegacyMultipart(u) {
		if u.MultipartID == "" {
			writeError(w, http.StatusConflict, "upload_broken", "multipart upload is missing")
			return
		}
		part := int(offset/u.ChunkSize) + 1
		etag, err := s.blobs.UploadPart(r.Context(), u.ObjectKey, u.MultipartID, int32(part), bytes.NewReader(data), int64(len(data)))
		if err != nil {
			log.Printf("upload part: %q", err)
			writeError(w, http.StatusInternalServerError, "storage_error", "failed to store chunk")
			return
		}
		received, err = s.store.CommitUploadPart(r.Context(), id, strconv.Itoa(part), model.UploadPartInfo{
			ETag: etag, Size: int64(len(data)), Offset: offset, SHA256: sha,
		}, "", time.Now())
		if err != nil {
			s.writeUploadError(w, err)
			return
		}
	} else {
		versionKey := storage.UploadVersionKey(id, uuid.NewString())
		if err := s.store.RegisterUploadObject(r.Context(), id, versionKey); err != nil {
			writeInternalError(w, err)
			return
		}
		if err := s.blobs.Put(r.Context(), versionKey, bytes.NewReader(data), int64(len(data)), "application/octet-stream"); err != nil {
			log.Printf("stage upload chunk: %q", err)
			reclaimCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
			_ = s.store.MarkUploadObjectReclaim(reclaimCtx, id, versionKey)
			cancel()
			s.reclaimUploadObjects(r.Context(), id)
			writeError(w, http.StatusInternalServerError, "storage_error", "failed to store chunk")
			return
		}
		var partKey string
		if aligned {
			part := int(offset/u.ChunkSize) + 1
			partKey = strconv.Itoa(part)
		} else {
			if offset >= int64(^uint(0)>>1) {
				reclaimCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
				_ = s.store.MarkUploadObjectReclaim(reclaimCtx, id, versionKey)
				cancel()
				s.reclaimUploadObjects(r.Context(), id)
				writeError(w, http.StatusBadRequest, "invalid_offset", "offset is too large")
				return
			}
			partKey = strconv.Itoa(-int(offset + 1))
		}
		setMultipartID := ""
		if !aligned && u.MultipartID != uploadStagedMode {
			setMultipartID = uploadStagedMode
		}
		received, err = s.store.CommitUploadPart(r.Context(), id, partKey, model.UploadPartInfo{
			ETag: "staged", Size: int64(len(data)), Offset: offset, SHA256: sha, Key: versionKey,
		}, setMultipartID, time.Now())
		if err != nil {
			reclaimCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
			_ = s.store.MarkUploadObjectReclaim(reclaimCtx, id, versionKey)
			cancel()
			s.reclaimUploadObjects(r.Context(), id)
			s.writeUploadError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"upload_id": id, "received": received, "size": u.Size})
}

// finalizeLegacyMultipart converts an in-progress S3 multipart upload into a
// staged base object before a non-aligned chunk is accepted. The upload row
// is committed to the persistent finalizing state first so retries resume
// idempotently after DB or process failures.
func (s *Server) finalizeLegacyMultipart(ctx context.Context, u model.Upload) error {
	latest, err := s.store.BeginUploadFinalizing(ctx, u.ID, time.Now())
	if err != nil {
		return err
	}
	u = latest
	if u.Size <= 0 || u.Size > maxUploadSize {
		return newUploadError(http.StatusConflict, "invalid_offset", "upload size out of range")
	}
	chunk := u.ChunkSize
	if chunk <= 0 {
		chunk = uploadChunkSize
	}
	maxAllowedPart64 := (u.Size + chunk - 1) / chunk
	if maxAllowedPart64 > 1<<20 {
		return newUploadError(http.StatusConflict, "invalid_offset", "multipart part count out of range")
	}
	maxAllowedPart := int(maxAllowedPart64)
	maxPart := 0
	for k := range u.Parts {
		n, err := strconv.Atoi(k)
		if err != nil || n < 1 {
			if n, err := strconv.Atoi(k); err == nil && n < 0 {
				return newUploadError(http.StatusConflict, "invalid_offset", "multipart parts are not contiguous")
			}
			continue
		}
		if n > maxAllowedPart {
			return newUploadError(http.StatusConflict, "invalid_offset", "multipart part number out of range")
		}
		if n > maxPart {
			maxPart = n
		}
	}
	if maxPart == 0 && len(u.Parts) > 0 {
		return newUploadError(http.StatusConflict, "invalid_offset", "no contiguous multipart parts available")
	}
	parts := make([]storage.CompletedPart, 0, maxPart)
	var expectedSize int64
	for i := 1; i <= maxPart; i++ {
		info, ok := u.Parts[strconv.Itoa(i)]
		if !ok {
			return newUploadError(http.StatusConflict, "invalid_offset", "multipart parts are not contiguous; cannot switch to arbitrary offsets")
		}
		if info.Offset != int64(i-1)*chunk || info.Size <= 0 {
			return newUploadError(http.StatusConflict, "invalid_offset", "multipart parts are not contiguous; cannot switch to arbitrary offsets")
		}
		expectedSize += info.Size
		parts = append(parts, storage.CompletedPart{PartNumber: int32(i), ETag: info.ETag})
	}
	if maxPart > 0 {
		completeErr := s.blobs.CompleteMultipartUpload(ctx, u.ObjectKey, u.MultipartID, parts)
		if completeErr != nil {
			st, statErr := s.blobs.Stat(ctx, u.ObjectKey)
			if statErr != nil || st.Size != expectedSize {
				log.Printf("complete multipart prefix: %q", completeErr)
				return newUploadError(http.StatusInternalServerError, "storage_error", "failed to finalize multipart upload")
			}
		}
		st, err := s.blobs.Stat(ctx, u.ObjectKey)
		if err != nil || st.Size != expectedSize {
			log.Printf("finalize multipart prefix size: %v stat=%+v", err, st)
			return newUploadError(http.StatusInternalServerError, "storage_error", "failed to finalize multipart upload")
		}
	}
	abortMultipartID := ""
	if maxPart == 0 && u.MultipartID != "" && u.MultipartID != uploadStagedMode && u.MultipartID != uploadChunkedMode {
		abortMultipartID = u.MultipartID
	}
	if err := s.store.FinishUploadFinalization(ctx, u.ID, expectedSize, abortMultipartID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			compCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			if expectedSize > 0 {
				_ = s.store.MarkUploadObjectReclaim(compCtx, u.ID, u.ObjectKey)
			}
			cancel()
		}
		return err
	}
	if abortMultipartID != "" {
		s.retryUploadMultipartAborts(ctx, u.ID)
	}
	return nil
}

func (s *Server) deleteUploadBlob(ctx context.Context, key string) error {
	err := s.blobs.Delete(ctx, key)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	return err
}

func (s *Server) abortUploadMultipart(ctx context.Context, key, multipartID string) error {
	err := s.blobs.AbortMultipartUpload(ctx, key, multipartID)
	if storage.IsMissingMultipartUpload(err) {
		return nil
	}
	return err
}

func (s *Server) reclaimUploadObjects(ctx context.Context, uploadID string) {
	reclaimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if _, err := s.store.ReclaimUploadObjects(reclaimCtx, uploadID, 1000, s.deleteUploadBlob, s.abortUploadMultipart); err != nil {
		log.Printf("reclaim upload objects %s: %q", uploadID, err)
	}
}

func (s *Server) retryUploadMultipartAborts(ctx context.Context, uploadID string) {
	reclaimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if _, err := s.store.ReclaimUploadMultipartAborts(reclaimCtx, uploadID, 1000, s.abortUploadMultipart); err != nil {
		log.Printf("retry upload multipart abort %s: %q", uploadID, err)
	}
}

func validateChunkedPartSpans(u model.Upload) error {
	if err := db.ValidateChunkedUpload(u); err != nil {
		var ve *db.UploadValidationError
		if errors.As(err, &ve) {
			return newUploadError(http.StatusConflict, "incomplete_upload", ve.Message)
		}
		return err
	}
	return nil
}

func (s *Server) verifyVersionedPart(ctx context.Context, info model.UploadPartInfo) error {
	rc, err := s.blobs.Get(ctx, info.Key)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return newUploadError(http.StatusConflict, "incomplete_upload", "staged upload part is missing")
		}
		log.Printf("read upload part: %q", err)
		return newUploadError(http.StatusInternalServerError, "storage_error", "failed to read upload part")
	}
	h := sha256.New()
	n, copyErr := io.Copy(h, rc)
	rc.Close()
	if copyErr != nil {
		log.Printf("read upload part: %q", copyErr)
		return newUploadError(http.StatusInternalServerError, "storage_error", "failed to read upload part")
	}
	if n != info.Size || !strings.EqualFold(info.SHA256, fmt.Sprintf("%x", h.Sum(nil))) {
		return newUploadError(http.StatusConflict, "incomplete_upload", "upload part digest mismatch")
	}
	return nil
}

type byteRange struct{ off, size int64 }

func rangeFullyCovered(off, size int64, ranges []byteRange) bool {
	if size <= 0 {
		return true
	}
	needStart, needEnd := off, off+size
	cur := needStart
	for _, r := range ranges {
		if r.off > cur {
			return false
		}
		end := r.off + r.size
		if end > cur {
			cur = end
		}
		if cur >= needEnd {
			return true
		}
	}
	return cur >= needEnd
}

func decodeUploadMetadata(r *http.Request) (map[string]any, error) {
	var meta map[string]any
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &meta); err != nil && !errors.Is(err, io.EOF) {
			return nil, newUploadError(http.StatusBadRequest, "invalid_json", "invalid JSON body")
		}
	}
	if meta == nil {
		meta = map[string]any{}
	}
	if v, ok := meta["title"]; ok {
		if _, ok := v.(string); !ok {
			return nil, newUploadError(http.StatusBadRequest, "invalid_request", "title must be a string")
		}
	}
	if v, ok := meta["author"]; ok {
		if _, ok := v.(string); !ok {
			return nil, newUploadError(http.StatusBadRequest, "invalid_request", "author must be a string")
		}
	}
	if v, ok := meta["tags"]; ok {
		if arr, ok := v.([]any); ok {
			for _, x := range arr {
				if _, ok := x.(string); !ok {
					return nil, newUploadError(http.StatusBadRequest, "invalid_request", "tags must be strings")
				}
			}
		} else if _, ok := v.(string); !ok {
			return nil, newUploadError(http.StatusBadRequest, "invalid_request", "tags must be an array of strings")
		}
	}
	if v, ok := meta["folder_id"]; ok {
		folderID, ok := v.(string)
		if !ok {
			return nil, newUploadError(http.StatusBadRequest, "invalid_request", "folder_id must be a UUID")
		}
		parsed, ok := parseUUIDValue(folderID)
		if !ok {
			return nil, newUploadError(http.StatusBadRequest, "invalid_request", "folder_id must be a UUID")
		}
		meta["folder_id"] = parsed
	}
	return meta, nil
}

func (s *Server) handleCompleteUpload(w http.ResponseWriter, r *http.Request, _ model.Session) {
	id, ok := normalizeUploadID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "upload not found")
		return
	}
	unlock, err := s.store.LockUpload(r.Context(), id)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	defer unlock()
	u, err := s.store.GetUpload(r.Context(), id)
	if err != nil {
		s.writeUploadError(w, err)
		return
	}
	if u.State == "finalizing" {
		if err := s.finalizeLegacyMultipart(r.Context(), u); err != nil {
			s.writeUploadError(w, err)
			return
		}
		u, err = s.store.GetUpload(r.Context(), id)
		if err != nil {
			s.writeUploadError(w, err)
			return
		}
	}
	if u.State != "open" && u.State != "completing" {
		writeError(w, http.StatusConflict, "upload_not_open", "upload is not open")
		return
	}
	if uploadIsLegacyStaged(u) {
		writeError(w, http.StatusConflict, "incomplete_upload", "upload requires re-upload")
		return
	}
	if u.State == "open" && time.Now().After(u.ExpiresAt) {
		writeError(w, http.StatusGone, "upload_expired", "upload session expired")
		return
	}
	var meta map[string]any
	if u.State == "open" {
		meta, err = decodeUploadMetadata(r)
		if err != nil {
			s.writeUploadError(w, err)
			return
		}
		if folderID, ok := meta["folder_id"].(string); ok {
			exists, err := s.store.FolderExists(r.Context(), folderID)
			if err != nil {
				writeInternalError(w, err)
				return
			}
			if !exists {
				writeError(w, http.StatusNotFound, "not_found", "folder not found")
				return
			}
		}
	} else {
		meta = u.Metadata
	}
	var jobID string
	if uploadUsesLegacyMultipart(u) {
		jobID, err = s.completeLegacyMultipart(r.Context(), u, meta)
	} else {
		jobID, err = s.completeChunkedUpload(r.Context(), u, meta)
	}
	if err != nil {
		s.writeUploadError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"upload_id": id, "job_id": jobID, "state": "pending"})
}

func (s *Server) verifyObjectDigest(ctx context.Context, key string, size int64, wantSHA string) (bool, error) {
	rc, err := s.blobs.Get(ctx, key)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	h := sha256.New()
	n, copyErr := io.Copy(h, rc)
	rc.Close()
	if copyErr != nil {
		return false, copyErr
	}
	if n != size || !strings.EqualFold(wantSHA, fmt.Sprintf("%x", h.Sum(nil))) {
		return false, nil
	}
	return true, nil
}

func (s *Server) completeChunkedUpload(ctx context.Context, u model.Upload, meta map[string]any) (string, error) {
	id := u.ID
	// Validation and the transition to completing share one row lock so a
	// concurrent metadata change cannot leave a hole for the assembly step.
	latest, err := s.store.BeginUploadCompleting(ctx, id, meta, time.Now())
	if err != nil {
		return "", err
	}
	u = latest
	if u.State != "completing" {
		return "", db.ErrUploadNotOpen
	}
	finalKey := storage.UploadFinalKey(id)
	revertOpen := func() {
		revertCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := s.store.RevertUploadCompletingToOpen(revertCtx, id); err != nil && !errors.Is(err, db.ErrNotFound) {
			log.Printf("revert upload completing %s: %q", id, err)
		}
	}
	// If a previous attempt already produced and receipted a final object,
	// reuse it without needing the original base object again.
	candidateOK := false
	if u.FinalSHA256 != "" {
		ok, err := s.verifyObjectDigest(ctx, u.ObjectKey, u.Size, u.FinalSHA256)
		if err != nil {
			log.Printf("verify upload final candidate: %q", err)
			return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to verify upload")
		}
		if ok {
			candidateOK = true
		}
		if !candidateOK {
			ok, err = s.verifyObjectDigest(ctx, finalKey, u.Size, u.FinalSHA256)
			if err != nil {
				log.Printf("verify upload final receipt: %q", err)
				return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to verify upload")
			}
			if ok {
				rc, err := s.blobs.Get(ctx, finalKey)
				if err != nil {
					log.Printf("read upload final receipt: %q", err)
					return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to finalize upload")
				}
				putErr := s.blobs.Put(ctx, u.ObjectKey, rc, u.Size, "application/octet-stream")
				rc.Close()
				if putErr != nil {
					log.Printf("materialize upload final object: %q", putErr)
					return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to finalize upload")
				}
				candidateOK = true
			}
		}
	}
	if !candidateOK {
		if u.BaseSize > 0 {
			st, err := s.blobs.Stat(ctx, u.ObjectKey)
			if err != nil || st.Size != u.BaseSize {
				return "", newUploadError(http.StatusConflict, "incomplete_upload", "staged upload is missing or has wrong size")
			}
		}
		for _, p := range u.Parts {
			if p.Key == "" {
				continue
			}
			if err := s.verifyVersionedPart(ctx, p); err != nil {
				revertOpen()
				return "", err
			}
		}
		tmp, err := os.CreateTemp("", "library-upload-build-*")
		if err != nil {
			return "", err
		}
		tmpName := tmp.Name()
		defer os.Remove(tmpName)
		defer tmp.Close()
		if err := tmp.Truncate(u.Size); err != nil {
			return "", err
		}
		versionedRanges := make([]byteRange, 0, len(u.Parts))
		for _, p := range u.Parts {
			if p.Key != "" {
				versionedRanges = append(versionedRanges, byteRange{p.Offset, p.Size})
			}
		}
		sort.Slice(versionedRanges, func(i, j int) bool { return versionedRanges[i].off < versionedRanges[j].off })
		if u.BaseSize > 0 {
			rc, err := s.blobs.Get(ctx, u.ObjectKey)
			if err != nil {
				revertOpen()
				return "", newUploadError(http.StatusConflict, "incomplete_upload", "staged upload is missing or has wrong size")
			}
			n, copyErr := io.Copy(tmp, rc)
			rc.Close()
			if copyErr != nil {
				log.Printf("read staged base: %q", copyErr)
				return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to read upload")
			}
			if n != u.BaseSize {
				revertOpen()
				return "", newUploadError(http.StatusConflict, "incomplete_upload", "staged upload is missing or has wrong size")
			}
			for _, p := range u.Parts {
				if p.Key != "" || p.Size <= 0 {
					continue
				}
				if rangeFullyCovered(p.Offset, p.Size, versionedRanges) {
					continue
				}
				if len(p.SHA256) != 64 {
					revertOpen()
					return "", newUploadError(http.StatusConflict, "incomplete_upload", "upload part digest is missing")
				}
				h := sha256.New()
				sr := io.NewSectionReader(tmp, p.Offset, p.Size)
				if _, err := io.Copy(h, sr); err != nil {
					return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to read upload")
				}
				if !strings.EqualFold(p.SHA256, fmt.Sprintf("%x", h.Sum(nil))) {
					revertOpen()
					return "", newUploadError(http.StatusConflict, "incomplete_upload", "upload part digest mismatch")
				}
			}
		}
		parts := make([]model.UploadPartInfo, 0, len(u.Parts))
		for _, p := range u.Parts {
			if p.Key != "" {
				parts = append(parts, p)
			}
		}
		sort.Slice(parts, func(i, j int) bool {
			if parts[i].Seq != parts[j].Seq {
				return parts[i].Seq < parts[j].Seq
			}
			if parts[i].Offset != parts[j].Offset {
				return parts[i].Offset < parts[j].Offset
			}
			return parts[i].Key < parts[j].Key
		})
		for _, p := range parts {
			rc, err := s.blobs.Get(ctx, p.Key)
			if err != nil {
				revertOpen()
				if errors.Is(err, storage.ErrNotFound) {
					return "", newUploadError(http.StatusConflict, "incomplete_upload", "staged upload part is missing")
				}
				return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to read upload part")
			}
			data, copyErr := io.ReadAll(io.LimitReader(rc, p.Size+1))
			rc.Close()
			if copyErr != nil {
				return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to read upload part")
			}
			if int64(len(data)) != p.Size || !strings.EqualFold(p.SHA256, fmt.Sprintf("%x", sha256.Sum256(data))) {
				revertOpen()
				return "", newUploadError(http.StatusConflict, "incomplete_upload", "upload part digest mismatch")
			}
			if _, err := tmp.WriteAt(data, p.Offset); err != nil {
				return "", err
			}
		}
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
		h := sha256.New()
		n, err := io.Copy(h, tmp)
		if err != nil {
			return "", err
		}
		if n != u.Size {
			revertOpen()
			return "", newUploadError(http.StatusConflict, "incomplete_upload", "received size does not match declared size")
		}
		finalSHA := fmt.Sprintf("%x", h.Sum(nil))
		if u.SHA256 != "" && !strings.EqualFold(u.SHA256, finalSHA) {
			revertOpen()
			return "", newUploadError(http.StatusConflict, "incomplete_upload", "uploaded content digest mismatch")
		}
		if err := s.store.RecordUploadFinal(ctx, id, finalKey, finalSHA); err != nil {
			return "", err
		}
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
		if err := s.blobs.Put(ctx, finalKey, tmp, u.Size, "application/octet-stream"); err != nil {
			log.Printf("stage final upload object: %q", err)
			return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to finalize upload")
		}
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
		if err := s.blobs.Put(ctx, u.ObjectKey, tmp, u.Size, "application/octet-stream"); err != nil {
			log.Printf("finalize upload object: %q", err)
			return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to finalize upload")
		}
	}
	jobID, err := s.store.FinalizeCompletedUpload(ctx, id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			compCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_ = s.store.MarkUploadObjectReclaim(compCtx, id, u.ObjectKey)
			cancel()
			s.reclaimUploadObjects(ctx, id)
			return "", db.ErrNotFound
		}
		return "", err
	}
	s.reclaimUploadObjects(ctx, id)
	return jobID, nil
}

func (s *Server) completeLegacyMultipart(ctx context.Context, u model.Upload, meta map[string]any) (string, error) {
	if u.Size <= 0 || u.Size > maxUploadSize {
		return "", newUploadError(http.StatusConflict, "incomplete_upload", "upload size is invalid")
	}
	chunk := u.ChunkSize
	if chunk <= 0 {
		chunk = uploadChunkSize
	}
	required64 := (u.Size + chunk - 1) / chunk
	if required64 < 1 {
		required64 = 1
	}
	if required64 > 1<<20 {
		return "", newUploadError(http.StatusConflict, "incomplete_upload", "upload part count is invalid")
	}
	required := int(required64)
	type legacyPart struct {
		info model.UploadPartInfo
		size int64
		off  int64
	}
	legacyParts := make([]legacyPart, 0, required)
	var total int64
	for i := 1; i <= required; i++ {
		info, ok := u.Parts[strconv.Itoa(i)]
		if !ok {
			return "", newUploadError(http.StatusConflict, "incomplete_upload", fmt.Sprintf("part %d is missing", i))
		}
		wantSize := chunk
		if i == required {
			wantSize = u.Size - int64(required-1)*chunk
		}
		wantOff := int64(i-1) * chunk
		if info.Size != wantSize {
			return "", newUploadError(http.StatusConflict, "incomplete_upload", fmt.Sprintf("part %d has wrong size", i))
		}
		if info.Offset != wantOff {
			return "", newUploadError(http.StatusConflict, "incomplete_upload", "uploaded byte ranges are not contiguous")
		}
		if len(info.SHA256) != 64 {
			return "", newUploadError(http.StatusConflict, "incomplete_upload", fmt.Sprintf("part %d digest is missing", i))
		}
		total += info.Size
		legacyParts = append(legacyParts, legacyPart{info: info, size: info.Size, off: wantOff})
	}
	if total != u.Size {
		return "", newUploadError(http.StatusConflict, "incomplete_upload", "received size does not match declared size")
	}
	if u.MultipartID == "" || u.MultipartID == uploadStagedMode || u.MultipartID == uploadChunkedMode {
		return "", newUploadError(http.StatusConflict, "upload_broken", "multipart upload is missing")
	}
	id := u.ID
	if u.State == "open" {
		latest, err := s.store.BeginUploadCompleting(ctx, id, meta, time.Now())
		if err != nil {
			return "", err
		}
		u = latest
	} else if u.State != "completing" {
		return "", db.ErrUploadNotOpen
	}
	parts := make([]storage.CompletedPart, 0, len(legacyParts))
	for i, lp := range legacyParts {
		parts = append(parts, storage.CompletedPart{PartNumber: int32(i + 1), ETag: lp.info.ETag})
	}
	completeErr := s.blobs.CompleteMultipartUpload(ctx, u.ObjectKey, u.MultipartID, parts)
	if completeErr != nil {
		st, statErr := s.blobs.Stat(ctx, u.ObjectKey)
		if statErr != nil || st.Size != u.Size {
			log.Printf("complete multipart upload: %q", completeErr)
			return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to complete upload")
		}
	}
	revertBase := func() {
		revertCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := s.store.RevertCompletingToStagedBase(revertCtx, id, u.Size); err != nil && !errors.Is(err, db.ErrNotFound) {
			log.Printf("revert completing upload %s: %q", id, err)
		}
	}
	rc, err := s.blobs.Get(ctx, u.ObjectKey)
	if err != nil {
		log.Printf("read completed upload: %q", err)
		return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to verify upload")
	}
	fullHash := sha256.New()
	var verified int64
	for _, lp := range legacyParts {
		partHash := sha256.New()
		n, copyErr := io.CopyN(io.MultiWriter(fullHash, partHash), rc, lp.size)
		if copyErr != nil {
			rc.Close()
			if errors.Is(copyErr, io.EOF) || errors.Is(copyErr, io.ErrUnexpectedEOF) {
				revertBase()
				return "", newUploadError(http.StatusConflict, "incomplete_upload", "uploaded content digest mismatch")
			}
			log.Printf("verify completed upload: %q", copyErr)
			return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to verify upload")
		}
		verified += n
		if !strings.EqualFold(lp.info.SHA256, fmt.Sprintf("%x", partHash.Sum(nil))) {
			rc.Close()
			revertBase()
			return "", newUploadError(http.StatusConflict, "incomplete_upload", "upload part digest mismatch")
		}
	}
	var extra [1]byte
	if n, err := rc.Read(extra[:]); n > 0 || (err != nil && !errors.Is(err, io.EOF)) {
		rc.Close()
		if n > 0 {
			revertBase()
			return "", newUploadError(http.StatusConflict, "incomplete_upload", "received size does not match declared size")
		}
		log.Printf("verify completed upload tail: %q", err)
		return "", newUploadError(http.StatusInternalServerError, "storage_error", "failed to verify upload")
	}
	rc.Close()
	if verified != u.Size {
		revertBase()
		return "", newUploadError(http.StatusConflict, "incomplete_upload", "received size does not match declared size")
	}
	if u.SHA256 != "" && !strings.EqualFold(u.SHA256, fmt.Sprintf("%x", fullHash.Sum(nil))) {
		revertBase()
		return "", newUploadError(http.StatusConflict, "incomplete_upload", "uploaded content digest mismatch")
	}
	jobID, err := s.store.FinalizeCompletedUpload(ctx, id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			compCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_ = s.store.MarkUploadObjectReclaim(compCtx, id, u.ObjectKey)
			cancel()
			s.reclaimUploadObjects(ctx, id)
			return "", db.ErrNotFound
		}
		return "", err
	}
	s.reclaimUploadObjects(ctx, id)
	return jobID, nil
}

func (s *Server) handleDeleteUpload(w http.ResponseWriter, r *http.Request, _ model.Session) {
	id, ok := normalizeUploadID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "upload not found")
		return
	}
	unlock, err := s.store.LockUpload(r.Context(), id)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	defer unlock()
	if _, err := s.store.GetUpload(r.Context(), id); err != nil {
		s.writeUploadError(w, err)
		return
	}
	if _, err := s.store.RemoveUpload(r.Context(), id); err != nil {
		s.writeUploadError(w, err)
		return
	}
	// Reclaim also retries any queued legacy multipart abort; failures stay
	// in the durable queue for the worker.
	s.reclaimUploadObjects(r.Context(), id)
	s.retryUploadMultipartAborts(r.Context(), id)
	w.WriteHeader(http.StatusNoContent)
}

// ---- exports/jobs/events ----

func (s *Server) handleCreateExport(w http.ResponseWriter, r *http.Request, _ model.Session) {
	_, bookID, ok := s.requireActiveBook(w, r)
	if !ok {
		return
	}
	var in struct {
		Annotations bool `json:"annotations"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &in); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON body")
			return
		}
	}
	jobID, err := s.store.CreateJob(r.Context(), "export_pdf", map[string]any{"book_id": bookID, "annotations": in.Annotations})
	if err != nil {
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "state": "pending"})
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request, _ model.Session) {
	id, ok := requirePathUUID(w, r, "job not found")
	if !ok {
		return
	}
	j, err := s.store.GetJob(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "job not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) handleExportFile(w http.ResponseWriter, r *http.Request, _ model.Session) {
	id, ok := requirePathUUID(w, r, "export not found")
	if !ok {
		return
	}
	j, err := s.store.GetJob(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "export not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	if j.Kind != "export_pdf" || j.State != "done" {
		writeError(w, http.StatusNotFound, "not_ready", "export file is not ready")
		return
	}
	key := storage.ExportKey(id)
	info, err := s.blobs.Stat(r.Context(), key)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "export file not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	rc, err := s.blobs.Get(r.Context(), key)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="nekono-library-%s.pdf"`, id))
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size, 10))
	_, _ = io.Copy(w, rc)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request, _ model.Session) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	ch := s.hub.Subscribe()
	defer s.hub.Unsubscribe(ch)
	fmt.Fprint(w, "event: hello\ndata: {}\n\n")
	flusher.Flush()
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			_, _ = w.Write(msg)
			flusher.Flush()
		case <-ticker.C:
			_, _ = io.WriteString(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// ---- page image ----

func (s *Server) handlePageImage(w http.ResponseWriter, r *http.Request, _ model.Session) {
	started := time.Now()
	book, bookID, ok := s.requireActiveBook(w, r)
	if !ok {
		return
	}
	number, err := strconv.Atoi(r.PathValue("n"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid page number")
		return
	}
	pageIndex, ok := model.PageIndexFromNumberForStorage(model.PageNumber(number))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid page number")
		return
	}
	idx := int(pageIndex)
	wPx := 1200
	if v := r.URL.Query().Get("w"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			wPx = n
		}
	}
	if wPx < 64 {
		wPx = 64
	}
	if wPx > 4000 {
		wPx = 4000
	}
	dbStart := time.Now()
	p, err := s.store.GetPage(r.Context(), bookID, idx)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "page not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	var ref struct {
		Kind      string `json:"kind"`
		ObjectKey string `json:"object_key"`
		Page      int    `json:"page"`
	}
	if err := json.Unmarshal(p.BgRef, &ref); err != nil || ref.ObjectKey == "" {
		writeError(w, http.StatusNotFound, "no_background", "page has no background")
		return
	}
	if ref.Kind == "pdf" {
		writeError(w, http.StatusConflict, "legacy_pdf_background", "旧形式の本です。削除して取り込み直してください")
		return
	}
	if r.Context().Err() != nil {
		return
	}
	dbDur := time.Since(dbStart)
	base := filepath.Base(ref.ObjectKey)
	cacheControl := "private, max-age=31536000, immutable"
	var cacheDir, cacheKey, etag string
	if idx == 0 && (wPx == 120 || wPx == 400) {
		thumbKey := strings.ToLower(strings.TrimSpace(book.SHA256))
		if thumbKey == "" || strings.ContainsAny(thumbKey, "/\\") {
			thumbKey = book.ID
		}
		cacheDir = filepath.Join(s.cfg.CacheDir, "thumbs")
		cacheKey = fmt.Sprintf("%s_w%d.jpg", thumbKey, wPx)
		etag = fmt.Sprintf(`"thumb_%s_w%d"`, thumbKey, wPx)
	} else {
		switch ref.Kind {
		case "image":
			cacheDir = filepath.Join(s.cfg.CacheDir, "pages")
			cacheKey = fmt.Sprintf("%s_img_w%d.jpg", base, wPx)
			etag = fmt.Sprintf(`"%s_img_w%d"`, base, wPx)
		default:
			writeError(w, http.StatusNotFound, "no_background", "unsupported background kind")
			return
		}
	}
	if r.Header.Get("If-None-Match") == etag || r.URL.Query().Get("v") == strings.Trim(etag, `"`) {
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", cacheControl)
		w.Header().Set("Server-Timing", fmt.Sprintf("total;dur=%.2f, db;dur=%.2f, cache;dur=0.00", float64(time.Since(started).Microseconds())/1000, float64(dbDur.Microseconds())/1000))
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	_ = os.MkdirAll(cacheDir, 0o755)
	cacheStart := time.Now()
	cachePath := filepath.Join(cacheDir, cacheKey)
	data, err := os.ReadFile(cachePath)
	cacheDur := time.Since(cacheStart)
	var readDur, queueDur, renderDur time.Duration
	if err != nil || len(data) == 0 {
		switch ref.Kind {
		case "image":
			if r.Context().Err() != nil {
				return
			}
			readStart := time.Now()
			src, err := s.readBlob(r.Context(), ref.ObjectKey)
			readDur = time.Since(readStart)
			if err != nil {
				if r.Context().Err() != nil {
					return
				}
				if errors.Is(err, storage.ErrNotFound) {
					writeError(w, http.StatusNotFound, "not_found", "background image not found")
					return
				}
				writeInternalError(w, err)
				return
			}
			if r.Context().Err() != nil {
				return
			}
			queueStart := time.Now()
			releaseRender, err := s.acquirePageRenderSlot(r.Context())
			queueDur = time.Since(queueStart)
			if err != nil {
				return
			}
			renderStart := time.Now()
			data, err = s.renderPageData(r.Context(), src, wPx)
			renderDur = time.Since(renderStart)
			releaseRender()
			if err != nil {
				if r.Context().Err() != nil {
					return
				}
				log.Printf("render scan image %s/%d: %q", bookID, idx, err)
				writeError(w, http.StatusInternalServerError, "render_failed", "failed to render page")
				return
			}
		default:
			writeError(w, http.StatusNotFound, "no_background", "unsupported background kind")
			return
		}
		if r.Context().Err() != nil {
			return
		}
		tmp := cachePath + ".tmp-" + uuid.NewString()
		if err := os.WriteFile(tmp, data, 0o644); err == nil {
			_ = os.Rename(tmp, cachePath)
		}
	}
	if r.Context().Err() != nil {
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("Server-Timing", fmt.Sprintf("total;dur=%.2f, db;dur=%.2f, cache;dur=%.2f, read;dur=%.2f, queue;dur=%.2f, render;dur=%.2f",
		float64(time.Since(started).Microseconds())/1000,
		float64(dbDur.Microseconds())/1000,
		float64(cacheDur.Microseconds())/1000,
		float64(readDur.Microseconds())/1000,
		float64(queueDur.Microseconds())/1000,
		float64(renderDur.Microseconds())/1000))
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(data)
}

func (s *Server) acquirePageRenderSlot(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.pageRenderSem == nil {
		return func() {}, nil
	}
	select {
	case s.pageRenderSem <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-s.pageRenderSem
			return nil, err
		}
		return func() { <-s.pageRenderSem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Server) readBlob(ctx context.Context, key string) ([]byte, error) {
	rc, err := s.blobs.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// ---- static PWA ----

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	if !fs.ValidPath(name) || strings.Contains(name, "\\") {
		http.NotFound(w, r)
		return
	}
	f, err := s.static.Open(name)
	if err != nil {
		// Unknown non-asset paths fall back to the SPA shell.
		if !strings.Contains(filepath.Base(name), ".") {
			name = "index.html"
			f, err = s.static.Open(name)
			if err != nil {
				http.NotFound(w, r)
				return
			}
		} else {
			http.NotFound(w, r)
			return
		}
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || stat.IsDir() {
		http.NotFound(w, r)
		return
	}
	ext := filepath.Ext(name)
	ct := mime.TypeByExtension(ext)
	switch ext {
	case ".js":
		ct = "text/javascript; charset=utf-8"
	case ".css":
		ct = "text/css; charset=utf-8"
	case ".html":
		ct = "text/html; charset=utf-8"
	case ".webmanifest":
		ct = "application/manifest+json"
	case ".svg":
		ct = "image/svg+xml"
	}
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if ext == ".html" || ext == ".js" || ext == ".css" || ext == ".webmanifest" || name == "sw.js" {
		w.Header().Set("Cache-Control", "no-cache")
	}
	data, err := io.ReadAll(f)
	if err != nil {
		http.Error(w, "read error", http.StatusInternalServerError)
		return
	}
	if name == "index.html" {
		data = bytes.ReplaceAll(data, []byte("__APP_VERSION__"), []byte(html.EscapeString(s.cfg.AppVersion)))
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(data)
}
