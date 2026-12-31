package api

import (
	"bytes"
	"context"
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
	tok, _, err := s.auth.LoginPassword(r.Context(), in.Username, in.Password, r.UserAgent(), r.RemoteAddr)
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
	opts, challengeID, err := s.auth.BeginLogin(r.Context())
	if err != nil {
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
	tok, _, err := s.auth.FinishLogin(r.Context(), challengeID, r, r.UserAgent())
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
	id := r.PathValue("id")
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
	id := r.PathValue("id")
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
	books, err := s.store.ListBooks(r.Context(), q.Get("folder"), q.Get("tag"), q.Get("q"), q.Get("sort"), limit, offset)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	if books == nil {
		books = []model.Book{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"books": books})
}

func (s *Server) requireActiveBook(w http.ResponseWriter, r *http.Request) (model.Book, bool) {
	b, err := s.store.GetBook(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "book not found")
			return model.Book{}, false
		}
		writeInternalError(w, err)
		return model.Book{}, false
	}
	return b, true
}

func (s *Server) handleGetBook(w http.ResponseWriter, r *http.Request, _ model.Session) {
	b, ok := s.requireActiveBook(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) handleUpdateBook(w http.ResponseWriter, r *http.Request, _ model.Session) {
	if _, ok := s.requireActiveBook(w, r); !ok {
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
			folderID = &fid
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
	err := s.store.UpdateBook(r.Context(), r.PathValue("id"), title, author, folderSet, folderID, func() []string {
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
		writeInternalError(w, err)
		return
	}
	b, err := s.store.GetBook(r.Context(), r.PathValue("id"))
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
	id := r.PathValue("id")
	if _, ok := s.requireActiveBook(w, r); !ok {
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
	if _, ok := s.requireActiveBook(w, r); !ok {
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
	p, err := s.store.GetPage(r.Context(), r.PathValue("id"), idx)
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
	if _, ok := s.requireActiveBook(w, r); !ok {
		return
	}
	nodes, err := s.store.ListOutlines(r.Context(), r.PathValue("id"))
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
	var in struct {
		ParentID *string `json:"parent_id"`
		Name     string  `json:"name"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "folder name is required")
		return
	}
	f, err := s.store.CreateFolder(r.Context(), in.ParentID, in.Name)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, f)
}

func (s *Server) handleUpdateFolder(w http.ResponseWriter, r *http.Request, _ model.Session) {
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
			parentID = &p
		}
	}
	if err := s.store.UpdateFolder(r.Context(), r.PathValue("id"), name, parentSet, parentID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "folder not found")
			return
		}
		log.Printf("update folder: %q", err)
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid folder update")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeleteFolder(w http.ResponseWriter, r *http.Request, _ model.Session) {
	recursive := r.URL.Query().Get("recursive") == "true"
	if err := s.store.DeleteFolder(r.Context(), r.PathValue("id"), recursive); err != nil {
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
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}
	bookID := q.Get("doc_id")
	if bookID == "" {
		bookID = q.Get("book_id")
	}
	hits, err := s.searcher.Search(r.Context(), search.Query{
		Query: q.Get("q"), Folder: q.Get("folder"), Tag: q.Get("tag"), BookID: bookID, Limit: limit,
	})
	if err != nil {
		writeInternalError(w, err)
		return
	}
	if hits == nil {
		hits = []model.Hit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits, "query": q.Get("q")})
}

// ---- uploads ----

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
	multipartID, err := s.blobs.CreateMultipartUpload(r.Context(), key, "application/octet-stream")
	if err != nil {
		log.Printf("create multipart upload: %q", err)
		writeError(w, http.StatusInternalServerError, "storage_error", "failed to start upload")
		return
	}
	now := time.Now()
	u := model.Upload{
		ID: id, State: "open", Filename: in.Filename, Size: in.Size, SHA256: strings.ToLower(in.SHA256),
		Received: 0, ObjectKey: key, Metadata: map[string]any{}, ExpiresAt: now.Add(uploadTTL),
		CreatedAt: now, ChunkSize: uploadChunkSize, MultipartID: multipartID,
	}
	if err := s.store.InsertUpload(r.Context(), u); err != nil {
		_ = s.blobs.AbortMultipartUpload(r.Context(), key, multipartID)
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
	id := r.PathValue("id")
	u, err := s.store.GetUpload(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "upload not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	if u.State != "open" {
		writeError(w, http.StatusConflict, "upload_not_open", "upload is not open")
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
	if u.MultipartID != uploadStagedMode && !aligned {
		// Switch to a single staged object at uploads/<id> for arbitrary offsets.
		// Existing multipart parts are first completed into the object so no data
		// lives outside the object store.
		if len(u.Parts) > 0 {
			if err := s.finalizeMultipartPrefix(r.Context(), u); err != nil {
				log.Printf("finalize multipart prefix: %q", err)
				writeError(w, http.StatusConflict, "invalid_offset", "multipart parts are not contiguous")
				return
			}
		} else if u.MultipartID != "" {
			_ = s.blobs.AbortMultipartUpload(r.Context(), u.ObjectKey, u.MultipartID)
		}
		if err := s.store.SetUploadMultipartID(r.Context(), id, uploadStagedMode); err != nil {
			writeInternalError(w, err)
			return
		}
		u.MultipartID = uploadStagedMode
	}
	var received int64
	if u.MultipartID == uploadStagedMode {
		if err := s.writeStagedObject(r.Context(), u.ObjectKey, offset, data); err != nil {
			log.Printf("stage upload chunk: %q", err)
			writeError(w, http.StatusInternalServerError, "storage_error", "failed to store chunk")
			return
		}
		// Negative part keys keep staged chunks separate from multipart part keys.
		if offset >= int64(^uint(0)>>1) {
			writeError(w, http.StatusBadRequest, "invalid_offset", "offset is too large")
			return
		}
		partKey := -int(offset + 1)
		received, err = s.store.SetUploadPart(r.Context(), id, partKey, model.UploadPartInfo{
			ETag: "staged", Size: int64(len(data)), Offset: offset,
		})
	} else {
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
		received, err = s.store.SetUploadPart(r.Context(), id, part, model.UploadPartInfo{
			ETag: etag, Size: int64(len(data)), Offset: offset,
		})
	}
	if err != nil {
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"upload_id": id, "received": received, "size": u.Size})
}

// finalizeMultipartPrefix completes uploaded S3 multipart parts into uploads/<id>
// so a later arbitrary-offset chunk can continue from the object store.
func (s *Server) finalizeMultipartPrefix(ctx context.Context, u model.Upload) error {
	if u.Size <= 0 || u.Size > maxUploadSize {
		return errors.New("upload size out of range")
	}
	chunk := u.ChunkSize
	if chunk <= 0 {
		chunk = uploadChunkSize
	}
	maxAllowedPart64 := (u.Size + chunk - 1) / chunk
	if maxAllowedPart64 > 1<<20 {
		return errors.New("multipart part count out of range")
	}
	maxAllowedPart := int(maxAllowedPart64)
	maxPart := 0
	for k := range u.Parts {
		n, err := strconv.Atoi(k)
		if err != nil || n < 1 {
			continue
		}
		if n > maxAllowedPart {
			return errors.New("multipart part number out of range")
		}
		if n > maxPart {
			maxPart = n
		}
	}
	if maxPart == 0 {
		return errors.New("no contiguous multipart parts available")
	}
	parts := make([]storage.CompletedPart, 0, maxPart)
	for i := 1; i <= maxPart; i++ {
		info, ok := u.Parts[strconv.Itoa(i)]
		if !ok {
			return errors.New("multipart parts are not contiguous; cannot switch to arbitrary offsets")
		}
		parts = append(parts, storage.CompletedPart{PartNumber: int32(i), ETag: info.ETag})
	}
	if err := s.blobs.CompleteMultipartUpload(ctx, u.ObjectKey, u.MultipartID, parts); err != nil {
		return fmt.Errorf("complete multipart prefix: %w", err)
	}
	return nil
}

func (s *Server) writeStagedObject(ctx context.Context, key string, offset int64, data []byte) error {
	info, statErr := s.blobs.Stat(ctx, key)
	if errors.Is(statErr, storage.ErrNotFound) && offset == 0 {
		return s.blobs.Put(ctx, key, bytes.NewReader(data), int64(len(data)), "application/octet-stream")
	}
	if statErr != nil && !errors.Is(statErr, storage.ErrNotFound) {
		return statErr
	}
	// Append path for the common sequential pattern. The body passed to
	// BlobStore.Put must be seekable (S3 PutObject over plain HTTP computes a
	// seekable input checksum), so stage old+new in a seekable temp file.
	if statErr == nil && info.Size == offset {
		tmp, err := os.CreateTemp("", "library-upload-*")
		if err != nil {
			return err
		}
		tmpName := tmp.Name()
		defer os.Remove(tmpName)
		defer tmp.Close()
		rc, err := s.blobs.Get(ctx, key)
		if err != nil {
			return err
		}
		n, copyErr := io.Copy(tmp, rc)
		rc.Close()
		if copyErr != nil {
			return copyErr
		}
		if _, err := tmp.Write(data); err != nil {
			return err
		}
		size := n + int64(len(data))
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return err
		}
		return s.blobs.Put(ctx, key, tmp, size, "application/octet-stream")
	}
	tmp, err := os.CreateTemp("", "library-upload-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	defer tmp.Close()
	var oldSize int64
	rc, err := s.blobs.Get(ctx, key)
	if err == nil {
		oldSize, err = io.Copy(tmp, rc)
		rc.Close()
		if err != nil {
			return err
		}
	} else if !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	if _, err := tmp.WriteAt(data, offset); err != nil {
		return err
	}
	newSize := oldSize
	if offset+int64(len(data)) > newSize {
		newSize = offset + int64(len(data))
	}
	if err := tmp.Truncate(newSize); err != nil {
		return err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return s.blobs.Put(ctx, key, tmp, newSize, "application/octet-stream")
}

func (s *Server) handleCompleteUpload(w http.ResponseWriter, r *http.Request, _ model.Session) {
	id := r.PathValue("id")
	u, err := s.store.GetUpload(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "upload not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	if u.State != "open" {
		writeError(w, http.StatusConflict, "upload_not_open", "upload is not open")
		return
	}
	if time.Now().After(u.ExpiresAt) {
		writeError(w, http.StatusGone, "upload_expired", "upload session expired")
		return
	}
	var meta map[string]any
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &meta); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON body")
			return
		}
	}
	if meta == nil {
		meta = map[string]any{}
	}
	// Validate metadata types.
	if v, ok := meta["title"]; ok {
		if _, ok := v.(string); !ok {
			writeError(w, http.StatusBadRequest, "invalid_request", "title must be a string")
			return
		}
	}
	if v, ok := meta["author"]; ok {
		if _, ok := v.(string); !ok {
			writeError(w, http.StatusBadRequest, "invalid_request", "author must be a string")
			return
		}
	}
	if v, ok := meta["tags"]; ok {
		if arr, ok := v.([]any); ok {
			for _, x := range arr {
				if _, ok := x.(string); !ok {
					writeError(w, http.StatusBadRequest, "invalid_request", "tags must be strings")
					return
				}
			}
		} else if _, ok := v.(string); !ok {
			writeError(w, http.StatusBadRequest, "invalid_request", "tags must be an array of strings")
			return
		}
	}
	if u.MultipartID == uploadStagedMode {
		type span struct{ off, size int64 }
		spans := make([]span, 0, len(u.Parts))
		for _, p := range u.Parts {
			if p.Size < 0 || p.Offset < 0 || p.Offset > u.Size || p.Size > u.Size-p.Offset {
				writeError(w, http.StatusConflict, "incomplete_upload", "uploaded byte ranges are invalid")
				return
			}
			if p.Size > 0 {
				spans = append(spans, span{p.Offset, p.Size})
			}
		}
		sort.Slice(spans, func(i, j int) bool { return spans[i].off < spans[j].off })
		var cur int64
		for _, sp := range spans {
			if sp.off > cur {
				writeError(w, http.StatusConflict, "incomplete_upload", "uploaded byte ranges are not contiguous")
				return
			}
			end := sp.off + sp.size
			if end > cur {
				cur = end
			}
		}
		if cur != u.Size {
			writeError(w, http.StatusConflict, "incomplete_upload", "received size does not match declared size")
			return
		}
		st, err := s.blobs.Stat(r.Context(), u.ObjectKey)
		if err != nil || st.Size != u.Size {
			writeError(w, http.StatusConflict, "incomplete_upload", "staged upload is missing or has wrong size")
			return
		}
	} else {
		if u.Size <= 0 || u.Size > maxUploadSize {
			writeError(w, http.StatusConflict, "incomplete_upload", "upload size is invalid")
			return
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
			writeError(w, http.StatusConflict, "incomplete_upload", "upload part count is invalid")
			return
		}
		required := int(required64)
		parts := make([]storage.CompletedPart, 0, required)
		var total int64
		for i := 1; i <= required; i++ {
			info, ok := u.Parts[strconv.Itoa(i)]
			if !ok {
				writeError(w, http.StatusConflict, "incomplete_upload", fmt.Sprintf("part %d is missing", i))
				return
			}
			if i < required && info.Size != chunk {
				writeError(w, http.StatusConflict, "incomplete_upload", fmt.Sprintf("part %d has wrong size", i))
				return
			}
			total += info.Size
			parts = append(parts, storage.CompletedPart{PartNumber: int32(i), ETag: info.ETag})
		}
		if total != u.Size {
			writeError(w, http.StatusConflict, "incomplete_upload", "received size does not match declared size")
			return
		}
		if err := s.blobs.CompleteMultipartUpload(r.Context(), u.ObjectKey, u.MultipartID, parts); err != nil {
			log.Printf("complete multipart upload: %q", err)
			writeError(w, http.StatusInternalServerError, "storage_error", "failed to complete upload")
			return
		}
	}
	jobID, err := s.store.CreateJob(r.Context(), "import_upload", map[string]any{"upload_id": id})
	if err != nil {
		writeInternalError(w, err)
		return
	}
	if err := s.store.CompleteUpload(r.Context(), id, meta, jobID); err != nil {
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"upload_id": id, "job_id": jobID, "state": "pending"})
}

func (s *Server) handleDeleteUpload(w http.ResponseWriter, r *http.Request, _ model.Session) {
	id := r.PathValue("id")
	u, err := s.store.GetUpload(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "upload not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	if u.MultipartID != "" && u.MultipartID != uploadStagedMode {
		_ = s.blobs.AbortMultipartUpload(r.Context(), u.ObjectKey, u.MultipartID)
	}
	_ = s.blobs.Delete(r.Context(), u.ObjectKey)
	if err := s.store.DeleteUpload(r.Context(), id); err != nil {
		writeInternalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- exports/jobs/events ----

func (s *Server) handleCreateExport(w http.ResponseWriter, r *http.Request, _ model.Session) {
	var in struct {
		Annotations bool `json:"annotations"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &in); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON body")
			return
		}
	}
	bookID := r.PathValue("id")
	if _, ok := s.requireActiveBook(w, r); !ok {
		return
	}
	jobID, err := s.store.CreateJob(r.Context(), "export_pdf", map[string]any{"book_id": bookID, "annotations": in.Annotations})
	if err != nil {
		writeInternalError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "state": "pending"})
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request, _ model.Session) {
	j, err := s.store.GetJob(r.Context(), r.PathValue("id"))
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
	id := r.PathValue("id")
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
	bookID := r.PathValue("id")
	book, ok := s.requireActiveBook(w, r)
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
