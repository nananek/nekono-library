package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/auth"
	"github.com/nananek/nekono-library/server/internal/config"
	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/search"
	"github.com/nananek/nekono-library/server/internal/storage"
)

type fakeAuthStore struct {
	auth.Store
	mu         sync.Mutex
	passkeys   []model.Passkey
	sessions   map[string]model.Session
	byHash     map[string]string
	challenges map[string]fakeChallenge
}

type fakeChallenge struct {
	kind      string
	challenge []byte
	userID    string
	expires   time.Time
	used      bool
}

func newFakeAuthStore() *fakeAuthStore {
	return &fakeAuthStore{
		sessions: map[string]model.Session{}, byHash: map[string]string{},
		challenges: map[string]fakeChallenge{},
	}
}

func (f *fakeAuthStore) EnsureOwner(context.Context, string, string) error { return nil }
func (f *fakeAuthStore) CountPasskeys(context.Context, string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.passkeys), nil
}
func (f *fakeAuthStore) ListPasskeys(context.Context, string) ([]model.Passkey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.Passkey(nil), f.passkeys...), nil
}
func (f *fakeAuthStore) GetPasskeyByCredential(context.Context, []byte) (model.Passkey, error) {
	return model.Passkey{}, errors.New("not found")
}
func (f *fakeAuthStore) InsertPasskey(_ context.Context, p model.Passkey) error {
	f.mu.Lock()
	f.passkeys = append(f.passkeys, p)
	f.mu.Unlock()
	return nil
}
func (f *fakeAuthStore) UpdatePasskeyUsage(context.Context, string, uint32, bool, bool, time.Time) error {
	return nil
}
func (f *fakeAuthStore) DeletePasskey(context.Context, string, string) error { return nil }
func (f *fakeAuthStore) ClearPasskeys(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.passkeys = nil
	f.sessions = map[string]model.Session{}
	f.byHash = map[string]string{}
	return nil
}
func (f *fakeAuthStore) CreateChallenge(_ context.Context, kind string, ch []byte, userID string, exp time.Time) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := uuid.NewString()
	f.challenges[id] = fakeChallenge{kind: kind, challenge: append([]byte(nil), ch...), userID: userID, expires: exp}
	return id, nil
}
func (f *fakeAuthStore) ConsumeChallenge(_ context.Context, id, kind string) ([]byte, string, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.challenges[id]
	if !ok || c.used || c.kind != kind || !time.Now().Before(c.expires) {
		return nil, "", time.Time{}, errors.New("invalid challenge")
	}
	c.used = true
	f.challenges[id] = c
	return c.challenge, c.userID, c.expires, nil
}
func (f *fakeAuthStore) InsertSession(_ context.Context, s model.Session, tokenHash []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[s.ID] = s
	f.byHash[hex.EncodeToString(tokenHash)] = s.ID
	return nil
}
func (f *fakeAuthStore) SessionByTokenHash(_ context.Context, tokenHash []byte) (model.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.byHash[hex.EncodeToString(tokenHash)]
	if !ok {
		return model.Session{}, errors.New("not found")
	}
	return f.sessions[id], nil
}
func (f *fakeAuthStore) TouchSession(context.Context, string, time.Time) error { return nil }
func (f *fakeAuthStore) RevokeSession(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if ok {
		now := time.Now()
		s.RevokedAt = &now
		f.sessions[id] = s
	}
	return nil
}
func (f *fakeAuthStore) ListSessions(context.Context, string) ([]model.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []model.Session
	for _, s := range f.sessions {
		if s.RevokedAt == nil {
			out = append(out, s)
		}
	}
	return out, nil
}
func (f *fakeAuthStore) RevokeSessionByID(ctx context.Context, _, id string) error {
	return f.RevokeSession(ctx, id)
}

type fakeStore struct {
	Store
	mu sync.Mutex

	books              []model.Book
	bookByID           map[string]model.Book
	pages              map[string]map[int]model.Page
	elements           map[string]map[int][]json.RawMessage
	outlines           map[string][]model.OutlineNode
	folders            []model.Folder
	tags               []map[string]any
	uploads            map[string]model.Upload
	jobs               map[string]model.Job
	lastList           map[string]string
	lastUpdate         map[string]any
	nextJobID          int
	devices            map[string]model.Device
	annotationElements map[string]map[int]map[string]*fakeAnnotationElement
	opLog              []fakeOpRecord
	opByID             map[string]int
	nextCursor         int64
	bookAssets         map[string]map[string]bool
	assets             map[string]string
	uploadQueue        map[string]fakeUploadObject
	uploadAborts       map[string]fakeUploadAbort
	uploadLocks        map[string]*sync.Mutex
	uploadLockMu       sync.Mutex
}

type fakeUploadAbort struct {
	uploadID    string
	objectKey   string
	multipartID string
}

type fakeUploadObject struct {
	uploadID    string
	state       string
	multipartID string
}

type fakeAnnotationElement struct {
	kind      string
	data      json.RawMessage
	lww       model.LWW
	deviceID  string
	deleted   bool
	updatedAt time.Time
}

type fakeOpRecord struct {
	cursor int64
	bookID string
	input  model.OpInput
	ts     time.Time
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		bookByID:           map[string]model.Book{},
		pages:              map[string]map[int]model.Page{},
		elements:           map[string]map[int][]json.RawMessage{},
		outlines:           map[string][]model.OutlineNode{},
		uploads:            map[string]model.Upload{},
		jobs:               map[string]model.Job{},
		devices:            map[string]model.Device{},
		annotationElements: map[string]map[int]map[string]*fakeAnnotationElement{},
		opByID:             map[string]int{},
		bookAssets:         map[string]map[string]bool{},
		assets:             map[string]string{},
		uploadQueue:        map[string]fakeUploadObject{},
		uploadAborts:       map[string]fakeUploadAbort{},
		uploadLocks:        map[string]*sync.Mutex{},
	}
}

func (f *fakeStore) bookHasLegacyPDF(id string) bool {
	for _, p := range f.pages[id] {
		var ref struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(p.BgRef, &ref) == nil && ref.Kind == "pdf" {
			return true
		}
	}
	return false
}
func (f *fakeStore) ListBooks(_ context.Context, folder, tag, q, sortBy string, limit, offset int) ([]model.Book, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastList = map[string]string{"folder": folder, "tag": tag, "q": q, "sort": sortBy, "limit": fmt.Sprint(limit), "offset": fmt.Sprint(offset)}
	out := append([]model.Book(nil), f.books...)
	for i := range out {
		if f.bookHasLegacyPDF(out[i].ID) {
			out[i].LegacyPDFBackground = true
		}
	}
	return out, nil
}
func (f *fakeStore) GetBook(_ context.Context, id string) (model.Book, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.bookByID[id]
	if !ok {
		return b, db.ErrNotFound
	}
	if f.bookHasLegacyPDF(id) {
		b.LegacyPDFBackground = true
	}
	return b, nil
}
func (f *fakeStore) UpdateBook(_ context.Context, id string, title, author *string, folderSet bool, folderID *string, tags []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.bookByID[id]
	if !ok {
		return db.ErrNotFound
	}
	if title != nil {
		b.Title = *title
	}
	if author != nil {
		b.Author = *author
	}
	if folderSet {
		b.FolderID = folderID
	}
	if tags != nil {
		b.Tags = tags
	}
	f.bookByID[id] = b
	f.lastUpdate = map[string]any{"title": title, "tags": tags}
	return nil
}
func (f *fakeStore) DeleteBook(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.bookByID[id]; !ok {
		return db.ErrNotFound
	}
	delete(f.bookByID, id)
	delete(f.bookAssets, id)
	return nil
}

func (f *fakeStore) DeleteBookAndListAssets(ctx context.Context, id string) ([]string, error) {
	keys, err := f.ListBookAssetKeys(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := f.DeleteBook(ctx, id); err != nil {
		return nil, err
	}
	return keys, nil
}
func (f *fakeStore) GetPage(_ context.Context, bookID string, idx int) (model.Page, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.pages[bookID]
	if m == nil {
		return model.Page{}, db.ErrNotFound
	}
	p, ok := m[idx]
	if !ok {
		return model.Page{}, db.ErrNotFound
	}
	return p, nil
}
func (f *fakeStore) ListElements(_ context.Context, bookID string, pageIdx int) ([]json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if pages := f.annotationElements[bookID]; pages != nil {
		if elems, ok := pages[pageIdx]; ok {
			ids := make([]string, 0, len(elems))
			for id := range elems {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			out := []json.RawMessage{}
			for _, id := range ids {
				el := elems[id]
				if el.deleted {
					continue
				}
				out = append(out, append(json.RawMessage(nil), el.data...))
			}
			return out, nil
		}
	}
	if m := f.elements[bookID]; m != nil {
		return m[pageIdx], nil
	}
	return nil, nil
}

func (f *fakeStore) ListPageAnnotationState(_ context.Context, bookID string, pageIdx int) ([]json.RawMessage, map[string]model.OpWinner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lww := map[string]model.OpWinner{}
	if pages := f.annotationElements[bookID]; pages != nil {
		if elems, ok := pages[pageIdx]; ok {
			ids := make([]string, 0, len(elems))
			for id := range elems {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			out := []json.RawMessage{}
			for _, id := range ids {
				el := elems[id]
				lww[id] = model.OpWinner{Counter: el.lww.Counter, Hash: el.lww.Hash, DeviceID: el.deviceID, Deleted: el.deleted}
				if el.deleted {
					continue
				}
				out = append(out, append(json.RawMessage(nil), el.data...))
			}
			return out, lww, nil
		}
	}
	if m := f.elements[bookID]; m != nil {
		return m[pageIdx], lww, nil
	}
	return nil, lww, nil
}

func (f *fakeStore) LatestOpCursor(_ context.Context, bookID string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var max int64
	for _, rec := range f.opLog {
		if rec.bookID == bookID && rec.cursor > max {
			max = rec.cursor
		}
	}
	return max, nil
}

func (f *fakeStore) RegisterDevice(_ context.Context, id, name string) (model.Device, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	d, ok := f.devices[id]
	created := !ok
	if ok && name == "" {
		name = d.Name
	}
	d = model.Device{ID: id, Name: name, LastSeen: now}
	f.devices[id] = d
	return d, created, nil
}

func (f *fakeStore) ListDevices(context.Context) ([]model.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]model.Device, 0, len(f.devices))
	for _, d := range f.devices {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func fakeJSONEqual(a, b []byte) bool {
	var av, bv any
	if json.Unmarshal(a, &av) != nil || json.Unmarshal(b, &bv) != nil {
		return false
	}
	return reflect.DeepEqual(av, bv)
}

func fakeOpMatches(rec fakeOpRecord, bookID string, in model.OpInput) bool {
	if rec.bookID != bookID || rec.input.PageIdx != in.PageIdx || rec.input.ElemID != in.ElemID ||
		rec.input.Kind != in.Kind || rec.input.LWW != in.LWW || rec.input.DeviceID != in.DeviceID {
		return false
	}
	want := []byte(`{}`)
	if in.Kind == "upsert" {
		want = in.Element
	}
	got := []byte(`{}`)
	if rec.input.Kind == "upsert" {
		got = rec.input.Element
	}
	return fakeJSONEqual(got, want)
}

func (f *fakeStore) AppendOps(_ context.Context, bookID string, ops []model.OpInput) ([]model.OpResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.bookByID[bookID]; !ok {
		return nil, db.ErrNotFound
	}
	// Validate device and page existence before applying any op (atomic batch).
	for _, op := range ops {
		if _, ok := f.devices[op.DeviceID]; !ok {
			return nil, db.ErrUnknownDevice
		}
		pages := f.pages[bookID]
		if pages == nil {
			return nil, db.ErrPageNotFound
		}
		if _, ok := pages[op.PageIdx]; !ok {
			return nil, db.ErrPageNotFound
		}
	}
	for _, op := range ops {
		d := f.devices[op.DeviceID]
		d.LastSeen = time.Now()
		f.devices[op.DeviceID] = d
	}
	results := make([]model.OpResult, 0, len(ops))
	for _, op := range ops {
		if idx, ok := f.opByID[op.OpID]; ok {
			rec := f.opLog[idx]
			if !fakeOpMatches(rec, bookID, op) {
				return nil, db.ErrOpConflict
			}
			results = append(results, model.OpResult{OpID: op.OpID, Cursor: rec.cursor, Status: "duplicate"})
			continue
		}
		f.nextCursor++
		now := time.Now()
		rec := fakeOpRecord{cursor: f.nextCursor, bookID: bookID, input: op, ts: now}
		f.opByID[op.OpID] = len(f.opLog)
		f.opLog = append(f.opLog, rec)

		if f.annotationElements[bookID] == nil {
			f.annotationElements[bookID] = map[int]map[string]*fakeAnnotationElement{}
		}
		if f.annotationElements[bookID][op.PageIdx] == nil {
			f.annotationElements[bookID][op.PageIdx] = map[string]*fakeAnnotationElement{}
		}
		cur := f.annotationElements[bookID][op.PageIdx][op.ElemID]
		wins := cur == nil || model.CompareLWW(op.LWW.Counter, op.LWW.Hash, op.DeviceID,
			cur.lww.Counter, cur.lww.Hash, cur.deviceID) > 0
		if wins {
			if op.Kind == "upsert" {
				if key := fakeAttachmentKey(op.Element); key != "" {
					if f.assets[key] != "active" {
						return nil, db.ErrAssetNotFound
					}
				}
			}
			if cur == nil {
				cur = &fakeAnnotationElement{}
				f.annotationElements[bookID][op.PageIdx][op.ElemID] = cur
			}
			cur.lww = op.LWW
			cur.deviceID = op.DeviceID
			cur.updatedAt = now
			if op.Kind == "upsert" {
				cur.kind = op.ElementKind
				cur.data = append(json.RawMessage(nil), op.Element...)
				cur.deleted = false
			} else {
				if cur.kind == "" && cur.data == nil {
					cur.kind = ""
				}
				cur.data = json.RawMessage(`{}`)
				cur.deleted = true
			}
			results = append(results, model.OpResult{OpID: op.OpID, Cursor: f.nextCursor, Status: "applied"})
			continue
		}
		results = append(results, model.OpResult{
			OpID: op.OpID, Cursor: f.nextCursor, Status: "stale",
			Winner: &model.OpWinner{Counter: cur.lww.Counter, Hash: cur.lww.Hash, DeviceID: cur.deviceID, Deleted: cur.deleted},
		})
	}
	return results, nil
}

func (f *fakeStore) ListChanges(_ context.Context, bookID string, since int64, limit int) ([]model.ChangeOp, int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.bookByID[bookID]; !ok {
		return nil, 0, false, db.ErrNotFound
	}
	out := []model.ChangeOp{}
	for _, rec := range f.opLog {
		if rec.bookID != bookID || rec.cursor <= since {
			continue
		}
		if len(out) == limit+1 {
			break
		}
		op := model.ChangeOp{
			Cursor: rec.cursor, OpID: rec.input.OpID, PageIdx: rec.input.PageIdx,
			ElemID: rec.input.ElemID, Kind: rec.input.Kind, LWW: rec.input.LWW,
			DeviceID: rec.input.DeviceID, TS: rec.ts,
		}
		if rec.input.Kind == "upsert" {
			op.Element = append(json.RawMessage(nil), rec.input.Element...)
		}
		out = append(out, op)
	}
	hasMore := false
	if len(out) > limit {
		hasMore = true
		out = out[:limit]
	}
	next := since
	if len(out) > 0 {
		next = out[len(out)-1].Cursor
	}
	return out, next, hasMore, nil
}

func (f *fakeStore) ListOutlines(_ context.Context, bookID string) ([]model.OutlineNode, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.outlines[bookID], nil
}
func (f *fakeStore) ListFolders(context.Context) ([]model.Folder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.Folder(nil), f.folders...), nil
}
func (f *fakeStore) FolderExists(_ context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, folder := range f.folders {
		if folder.ID == id {
			return true, nil
		}
	}
	return false, nil
}
func (f *fakeStore) CreateFolder(_ context.Context, parentID *string, name string) (model.Folder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl := model.Folder{ID: uuid.NewString(), ParentID: parentID, Name: name}
	f.folders = append(f.folders, fl)
	return fl, nil
}
func (f *fakeStore) UpdateFolder(context.Context, string, *string, bool, *string) error { return nil }
func (f *fakeStore) DeleteFolder(context.Context, string, bool) error                   { return nil }
func (f *fakeStore) ListTags(context.Context) ([]map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tags, nil
}
func (f *fakeStore) InsertUpload(_ context.Context, u model.Upload) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads[u.ID] = u
	return nil
}
func (f *fakeStore) GetUpload(_ context.Context, id string) (model.Upload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok {
		return u, db.ErrNotFound
	}
	return u, nil
}
func (f *fakeStore) LockUpload(_ context.Context, id string) (func(), error) {
	f.uploadLockMu.Lock()
	m := f.uploadLocks[id]
	if m == nil {
		m = &sync.Mutex{}
		f.uploadLocks[id] = m
	}
	f.uploadLockMu.Unlock()
	m.Lock()
	return m.Unlock, nil
}

func (f *fakeStore) RegisterUploadObject(_ context.Context, uploadID, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.uploadQueue[key]; !ok {
		f.uploadQueue[key] = fakeUploadObject{uploadID: uploadID, state: "pending"}
	}
	return nil
}

func (f *fakeStore) MarkUploadObjectReclaim(_ context.Context, uploadID, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploadQueue[key] = fakeUploadObject{uploadID: uploadID, state: "reclaim"}
	return nil
}

func (f *fakeStore) CommitUploadPart(_ context.Context, id, partKey string, info model.UploadPartInfo, setMultipartID string, now time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok {
		return 0, db.ErrNotFound
	}
	if u.State != "open" {
		return 0, db.ErrUploadNotOpen
	}
	if now.After(u.ExpiresAt) {
		return 0, db.ErrUploadExpired
	}
	if u.Parts == nil {
		u.Parts = map[string]model.UploadPartInfo{}
	}
	if old, ok := u.Parts[partKey]; ok && old.Key != "" && old.Key != info.Key {
		if q, ok := f.uploadQueue[old.Key]; ok {
			q.state = "reclaim"
			f.uploadQueue[old.Key] = q
		}
	}
	u.Version++
	if info.Seq == 0 {
		info.Seq = u.Version
	}
	u.Parts[partKey] = info
	var total int64
	for _, p := range u.Parts {
		total += p.Size
	}
	u.Received = total
	if setMultipartID != "" {
		u.MultipartID = setMultipartID
	}
	if info.Key != "" {
		f.uploadQueue[info.Key] = fakeUploadObject{uploadID: id, state: "active"}
	}
	f.uploads[id] = u
	return total, nil
}

func (f *fakeStore) BeginUploadFinalizing(_ context.Context, id string, now time.Time) (model.Upload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok {
		return u, db.ErrNotFound
	}
	if u.State == "finalizing" {
		return u, nil
	}
	if u.State != "open" {
		return u, db.ErrUploadNotOpen
	}
	if now.After(u.ExpiresAt) {
		return u, db.ErrUploadExpired
	}
	u.State = "finalizing"
	u.Version++
	f.uploads[id] = u
	return u, nil
}

func (f *fakeStore) FinishUploadFinalization(_ context.Context, id string, baseSize int64, abortMultipartID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok {
		return db.ErrNotFound
	}
	if u.State != "finalizing" {
		if u.State == "open" && u.Mode == "chunked" && u.MultipartID == uploadStagedMode && u.BaseSize == baseSize {
			return nil
		}
		return db.ErrUploadNotOpen
	}
	if abortMultipartID != "" {
		key := u.ObjectKey + "\x00" + abortMultipartID
		f.uploadAborts[key] = fakeUploadAbort{uploadID: id, objectKey: u.ObjectKey, multipartID: abortMultipartID}
	}
	u.State = "open"
	u.Mode = "chunked"
	u.MultipartID = uploadStagedMode
	u.BaseSize = baseSize
	u.Version++
	if baseSize > 0 {
		f.uploadQueue[u.ObjectKey] = fakeUploadObject{uploadID: id, state: "active"}
	}
	f.uploads[id] = u
	return nil
}

func (f *fakeStore) BeginUploadCompleting(_ context.Context, id string, metadata map[string]any, now time.Time) (model.Upload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok {
		return u, db.ErrNotFound
	}
	if u.State == "completing" {
		if db.UploadUsesLegacyMultipart(u) {
			if err := db.ValidateLegacyMultipartUpload(u); err != nil {
				return u, err
			}
		} else if err := db.ValidateChunkedUpload(u); err != nil {
			return u, err
		}
		return u, nil
	}
	if u.State != "open" {
		return u, db.ErrUploadNotOpen
	}
	if now.After(u.ExpiresAt) {
		return u, db.ErrUploadExpired
	}
	if db.UploadUsesLegacyMultipart(u) {
		if err := db.ValidateLegacyMultipartUpload(u); err != nil {
			return u, err
		}
	} else if err := db.ValidateChunkedUpload(u); err != nil {
		return u, err
	}
	u.State = "completing"
	u.Metadata = metadata
	u.FinalSHA256 = ""
	u.Version++
	if q, ok := f.uploadQueue[u.ObjectKey]; !ok || q.state != "active" {
		f.uploadQueue[u.ObjectKey] = fakeUploadObject{uploadID: id, state: "pending"}
	}
	f.uploadQueue[storage.UploadFinalKey(id)] = fakeUploadObject{uploadID: id, state: "pending"}
	f.uploads[id] = u
	return u, nil
}

func (f *fakeStore) RecordUploadFinal(_ context.Context, id, finalKey, finalSHA string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok {
		return db.ErrNotFound
	}
	if u.State != "completing" {
		return db.ErrUploadNotOpen
	}
	u.FinalSHA256 = finalSHA
	u.Version++
	f.uploads[id] = u
	f.uploadQueue[finalKey] = fakeUploadObject{uploadID: id, state: "active"}
	return nil
}

func (f *fakeStore) FinalizeCompletedUpload(_ context.Context, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok {
		return "", db.ErrNotFound
	}
	if u.State != "completing" {
		return "", db.ErrUploadNotOpen
	}
	f.nextJobID++
	jobID := uuid.NewString()
	f.jobs[jobID] = model.Job{ID: jobID, Kind: "import_upload", Args: map[string]any{"upload_id": id}, State: "pending", CreatedAt: time.Now()}
	u.State = "completed"
	u.JobID = &jobID
	u.Version++
	f.uploads[id] = u
	f.uploadQueue[u.ObjectKey] = fakeUploadObject{uploadID: id, state: "active"}
	for key, q := range f.uploadQueue {
		if q.uploadID == id && key != u.ObjectKey && (q.state == "active" || q.state == "pending") {
			q.state = "reclaim"
			f.uploadQueue[key] = q
		}
	}
	for _, p := range u.Parts {
		if p.Key != "" && p.Key != u.ObjectKey {
			f.uploadQueue[p.Key] = fakeUploadObject{uploadID: id, state: "reclaim"}
		}
	}
	f.uploadQueue[storage.UploadFinalKey(id)] = fakeUploadObject{uploadID: id, state: "reclaim"}
	return jobID, nil
}

func (f *fakeStore) RevertUploadCompletingToOpen(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok {
		return db.ErrNotFound
	}
	if u.State != "completing" {
		return db.ErrUploadNotOpen
	}
	u.State = "open"
	u.FinalSHA256 = ""
	u.Version++
	f.uploads[id] = u
	if q, ok := f.uploadQueue[u.ObjectKey]; ok && q.state == "pending" {
		delete(f.uploadQueue, u.ObjectKey)
	}
	if q, ok := f.uploadQueue[storage.UploadFinalKey(id)]; ok && q.state == "pending" {
		delete(f.uploadQueue, storage.UploadFinalKey(id))
	}
	return nil
}

func (f *fakeStore) RevertCompletingToStagedBase(_ context.Context, id string, baseSize int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok {
		return db.ErrNotFound
	}
	if u.State != "completing" {
		return db.ErrUploadNotOpen
	}
	u.State = "open"
	u.Mode = "chunked"
	u.MultipartID = uploadStagedMode
	u.BaseSize = baseSize
	u.FinalSHA256 = ""
	u.Version++
	f.uploads[id] = u
	f.uploadQueue[u.ObjectKey] = fakeUploadObject{uploadID: id, state: "active"}
	if q, ok := f.uploadQueue[storage.UploadFinalKey(id)]; ok && q.state == "pending" {
		delete(f.uploadQueue, storage.UploadFinalKey(id))
	}
	return nil
}

func (f *fakeStore) RemoveUpload(_ context.Context, id string) (model.Upload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok {
		return u, db.ErrNotFound
	}
	for key, q := range f.uploadQueue {
		if q.uploadID == id && (q.state == "active" || q.state == "pending") {
			q.state = "reclaim"
			f.uploadQueue[key] = q
		}
	}
	keys := map[string]string{u.ObjectKey: "", storage.UploadFinalKey(id): ""}
	if db.UploadUsesLegacyMultipart(u) && u.MultipartID != "" {
		keys[u.ObjectKey] = u.MultipartID
	}
	for _, p := range u.Parts {
		if p.Key != "" {
			keys[p.Key] = ""
		}
	}
	for key, multipartID := range keys {
		f.uploadQueue[key] = fakeUploadObject{uploadID: id, state: "reclaim", multipartID: multipartID}
	}
	delete(f.uploads, id)
	return u, nil
}

func (f *fakeStore) ReclaimUploadObjects(ctx context.Context, uploadID string, limit int, deleteBlob func(context.Context, string) error, abortMultipart func(context.Context, string, string) error) (int, error) {
	f.mu.Lock()
	type item struct{ key, multipartID string }
	var items []item
	for key, q := range f.uploadQueue {
		if q.uploadID == uploadID && q.state == "reclaim" {
			items = append(items, item{key: key, multipartID: q.multipartID})
		}
	}
	f.mu.Unlock()
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	count := 0
	var firstErr error
	for _, it := range items {
		ok := true
		if it.multipartID != "" {
			if abortMultipart == nil {
				ok = false
			} else if err := abortMultipart(ctx, it.key, it.multipartID); err != nil {
				ok = false
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		if deleteBlob != nil {
			if err := deleteBlob(ctx, it.key); err != nil {
				ok = false
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		if !ok {
			continue
		}
		f.mu.Lock()
		if q, exists := f.uploadQueue[it.key]; exists && q.state == "reclaim" {
			delete(f.uploadQueue, it.key)
		}
		f.mu.Unlock()
		count++
	}
	return count, firstErr
}

func (f *fakeStore) ReclaimUploadMultipartAborts(ctx context.Context, uploadID string, limit int, abortMultipart func(context.Context, string, string) error) (int, error) {
	f.mu.Lock()
	var keys []string
	var items []fakeUploadAbort
	for key, it := range f.uploadAborts {
		if uploadID == "" || it.uploadID == uploadID {
			keys = append(keys, key)
			items = append(items, it)
		}
	}
	f.mu.Unlock()
	if limit > 0 && len(items) > limit {
		keys = keys[:limit]
		items = items[:limit]
	}
	count := 0
	var firstErr error
	for i, it := range items {
		if err := abortMultipart(ctx, it.objectKey, it.multipartID); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		f.mu.Lock()
		delete(f.uploadAborts, keys[i])
		f.mu.Unlock()
		count++
	}
	return count, firstErr
}

func (f *fakeStore) SetUploadPart(_ context.Context, id string, part int, info model.UploadPartInfo) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok {
		return 0, db.ErrNotFound
	}
	if u.Parts == nil {
		u.Parts = map[string]model.UploadPartInfo{}
	}
	u.Parts[fmt.Sprint(part)] = info
	var total int64
	for _, p := range u.Parts {
		total += p.Size
	}
	u.Received = total
	f.uploads[id] = u
	return total, nil
}
func (f *fakeStore) SetUploadMultipartID(_ context.Context, id, multipartID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok {
		return db.ErrNotFound
	}
	u.MultipartID = multipartID
	f.uploads[id] = u
	return nil
}
func (f *fakeStore) CompleteUpload(_ context.Context, id string, metadata map[string]any, jobID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok || u.State != "open" {
		return db.ErrNotFound
	}
	u.State = "completed"
	u.Metadata = metadata
	u.JobID = &jobID
	f.uploads[id] = u
	return nil
}
func (f *fakeStore) DeleteUpload(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.uploads, id)
	return nil
}
func (f *fakeStore) CreateJob(_ context.Context, kind string, args any) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextJobID++
	id := uuid.NewString()
	f.jobs[id] = model.Job{ID: id, Kind: kind, Args: args, State: "pending", CreatedAt: time.Now()}
	return id, nil
}
func (f *fakeStore) GetJob(_ context.Context, id string) (model.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[id]
	if !ok {
		return j, db.ErrNotFound
	}
	return j, nil
}
func fakeAttachmentKey(raw []byte) string {
	var el struct {
		Attachment string `json:"attachment"`
	}
	if json.Unmarshal(raw, &el) != nil {
		return ""
	}
	att := strings.ToLower(strings.TrimSpace(el.Attachment))
	if att == "" {
		return ""
	}
	return "assets/" + att
}

func (f *fakeStore) CountAssetReferences(_ context.Context, key string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for id, pages := range f.pages {
		if _, active := f.bookByID[id]; !active {
			continue
		}
		for _, p := range pages {
			var ref map[string]any
			if json.Unmarshal(p.BgRef, &ref) == nil && ref["object_key"] == key {
				n++
			}
		}
	}
	for _, b := range f.bookByID {
		if b.CoverPath == key {
			n++
		}
	}
	for id := range f.bookByID {
		if pages := f.annotationElements[id]; pages != nil {
			for _, elems := range pages {
				for _, el := range elems {
					if !el.deleted && fakeAttachmentKey(el.data) == key {
						n++
					}
				}
			}
		}
		if pages := f.elements[id]; pages != nil {
			for _, elems := range pages {
				for _, raw := range elems {
					if fakeAttachmentKey(raw) == key {
						n++
					}
				}
			}
		}
	}
	return n, nil
}

func (f *fakeStore) CountActiveAssetOwners(_ context.Context, key string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for id, keys := range f.bookAssets {
		if _, active := f.bookByID[id]; active && keys[key] {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) RecordBookAsset(_ context.Context, bookID, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.bookByID[bookID]; !ok {
		return db.ErrNotFound
	}
	if f.bookAssets[bookID] == nil {
		f.bookAssets[bookID] = map[string]bool{}
	}
	f.bookAssets[bookID][key] = true
	f.assets[key] = "active"
	return nil
}

func (f *fakeStore) RegisterBookAsset(ctx context.Context, bookID, key string, ensureBlob func(context.Context) error) error {
	f.mu.Lock()
	_, ok := f.bookByID[bookID]
	f.mu.Unlock()
	if !ok {
		return db.ErrNotFound
	}
	if ensureBlob != nil {
		if err := ensureBlob(ctx); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.bookByID[bookID]; !ok {
		return db.ErrNotFound
	}
	if f.bookAssets[bookID] == nil {
		f.bookAssets[bookID] = map[string]bool{}
	}
	f.bookAssets[bookID][key] = true
	f.assets[key] = "active"
	return nil
}

func (f *fakeStore) ReclaimAssetIfUnused(ctx context.Context, key string, deleteBlob func(context.Context, string) error) (bool, error) {
	refs, err := f.CountAssetReferences(ctx, key)
	if err != nil || refs != 0 {
		return false, err
	}
	owners, err := f.CountActiveAssetOwners(ctx, key)
	if err != nil || owners != 0 {
		return false, err
	}
	if deleteBlob != nil {
		if err := deleteBlob(ctx, key); err != nil {
			return false, err
		}
	}
	f.mu.Lock()
	delete(f.assets, key)
	f.mu.Unlock()
	return true, nil
}

func (f *fakeStore) ListBookAssetKeys(_ context.Context, bookID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := map[string]bool{}
	for key := range f.bookAssets[bookID] {
		keys[key] = true
	}
	if b, ok := f.bookByID[bookID]; ok && b.CoverPath != "" {
		keys[b.CoverPath] = true
	}
	for _, p := range f.pages[bookID] {
		var ref map[string]any
		if json.Unmarshal(p.BgRef, &ref) == nil {
			if key, _ := ref["object_key"].(string); key != "" {
				keys[key] = true
			}
		}
	}
	for _, elems := range f.elements[bookID] {
		for _, raw := range elems {
			if key := fakeAttachmentKey(raw); key != "" {
				keys[key] = true
			}
		}
	}
	for _, pages := range f.annotationElements[bookID] {
		for _, el := range pages {
			if !el.deleted {
				if key := fakeAttachmentKey(el.data); key != "" {
					keys[key] = true
				}
			}
		}
	}
	out := make([]string, 0, len(keys))
	for key := range keys {
		out = append(out, key)
	}
	sort.Strings(out)
	return out, nil
}

func (f *fakeStore) ListPages(_ context.Context, bookID string) ([]model.Page, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []model.Page
	for _, p := range f.pages[bookID] {
		out = append(out, p)
	}
	return out, nil
}

type fakeSearcher struct {
	got    search.Query
	hits   []model.Hit
	result *search.Result
}

func (f *fakeSearcher) Search(_ context.Context, q search.Query) ([]model.Hit, error) {
	f.got = q
	return f.hits, nil
}

func (f *fakeSearcher) SearchPaged(_ context.Context, q search.Query) (search.Result, error) {
	f.got = q
	if f.result != nil {
		return *f.result, nil
	}
	return search.Result{Hits: f.hits, Total: len(f.hits)}, nil
}

type testEnv struct {
	srv       *Server
	store     *fakeStore
	authStore *fakeAuthStore
	blobs     *storage.Local
	searcher  *fakeSearcher
	cookie    string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	store := newFakeStore()
	authStore := newFakeAuthStore()
	blobs, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("secret")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Username: "owner", PasswordHash: hash, RPID: "localhost", Origin: "https://localhost",
		CacheDir: t.TempDir(),
	}
	svc, err := auth.NewService(authStore, auth.Config{
		Username: cfg.Username, PasswordHash: cfg.PasswordHash, RPID: cfg.RPID, Origin: cfg.Origin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureOwner(context.Background()); err != nil {
		t.Fatal(err)
	}
	searcher := &fakeSearcher{}
	srv := New(Options{Config: cfg, Store: store, Auth: svc, Blobs: blobs, Searcher: searcher})
	return &testEnv{srv: srv, store: store, authStore: authStore, blobs: blobs, searcher: searcher}
}

func (e *testEnv) request(t *testing.T, method, path string, body any, cookie string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		switch v := body.(type) {
		case []byte:
			r = bytes.NewReader(v)
		case string:
			r = bytes.NewReader([]byte(v))
		default:
			b, _ := json.Marshal(v)
			r = bytes.NewReader(b)
		}
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	rr := httptest.NewRecorder()
	e.srv.ServeHTTP(rr, req)
	return rr
}

func (e *testEnv) login(t *testing.T) string {
	t.Helper()
	rr := e.request(t, "POST", "/api/v1/auth/password/login", map[string]string{"username": "owner", "password": "secret"}, "")
	if rr.Code != 200 {
		t.Fatalf("login status=%d body=%s", rr.Code, rr.Body.String())
	}
	for _, c := range rr.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c.Name + "=" + c.Value
		}
	}
	t.Fatal("no session cookie")
	return ""
}

func decodeBody(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode body %q: %v", rr.Body.String(), err)
	}
	return out
}

func TestStaticServesPWA(t *testing.T) {
	e := newTestEnv(t)
	rr := e.request(t, "GET", "/", nil, "")
	if rr.Code != 200 || !bytes.Contains(rr.Body.Bytes(), []byte(`id="app"`)) {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("content-type=%q", ct)
	}
	rr = e.request(t, "GET", "/app.js", nil, "")
	if rr.Code != 200 || !bytes.Contains(rr.Body.Bytes(), []byte("api/v1/auth/password/login")) {
		t.Fatalf("app.js status=%d", rr.Code)
	}
	js := rr.Body.String()
	for _, want := range []string{"/api/v1/search", "viewer_url", "snippet"} {
		if !strings.Contains(js, want) {
			t.Errorf("PWA app.js lacks search integration %q", want)
		}
	}
	rr = e.request(t, "GET", "/sw.js", nil, "")
	if rr.Code != 200 {
		t.Fatalf("sw.js status=%d", rr.Code)
	}
	sw := rr.Body.String()
	if !strings.Contains(sw, "nekono-shell-v10") {
		t.Errorf("sw.js should bump shell cache to v10")
	}
	if !strings.Contains(sw, "networkFirst") || !strings.Contains(sw, "isShellRequest") {
		t.Errorf("sw.js should serve the app shell network-first")
	}
	if strings.Contains(sw, "/pages/") || strings.Contains(sw, "PAGE_IMAGE") {
		t.Errorf("sw.js must not cache authenticated page images")
	}
	for _, want := range []string{"updateViaCache: 'none'", "SHELL_CACHE_PREFIX", "deleteShellCaches", "searchParams.set('_v'", "init.cache = 'no-store'"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js missing service worker update marker %q", want)
		}
	}
}

func TestAppVersionHeaderAndIndex(t *testing.T) {
	e := newTestEnv(t)
	if got := e.srv.cfg.AppVersion; got != "dev" {
		t.Fatalf("default app version=%q", got)
	}
	// Default dev version is injected into the shell and exposed on all responses.
	rr := e.request(t, "GET", "/", nil, "")
	if rr.Code != 200 {
		t.Fatalf("index status=%d", rr.Code)
	}
	if rr.Header().Get("X-App-Version") != "dev" {
		t.Fatalf("index X-App-Version=%q", rr.Header().Get("X-App-Version"))
	}
	if exp := rr.Header().Get("Access-Control-Expose-Headers"); !strings.Contains(exp, "X-App-Version") {
		t.Fatalf("expose headers=%q", exp)
	}
	if cc := rr.Header().Get("Cache-Control"); !strings.Contains(cc, "no-cache") {
		t.Fatalf("index cache-control=%q", cc)
	}
	if !bytes.Contains(rr.Body.Bytes(), []byte(`<meta name="app-version" content="dev">`)) {
		t.Fatalf("index missing injected app version: %s", rr.Body.String())
	}
	if bytes.Contains(rr.Body.Bytes(), []byte("__APP_VERSION__")) {
		t.Fatal("index placeholder was not replaced")
	}
	for _, path := range []string{"/app.js", "/styles.css", "/sw.js", "/manifest.webmanifest"} {
		rr = e.request(t, "GET", path, nil, "")
		if rr.Code != 200 {
			t.Fatalf("%s status=%d", path, rr.Code)
		}
		if cc := rr.Header().Get("Cache-Control"); !strings.Contains(cc, "no-cache") {
			t.Errorf("%s cache-control=%q", path, cc)
		}
		if rr.Header().Get("X-App-Version") != "dev" {
			t.Errorf("%s X-App-Version=%q", path, rr.Header().Get("X-App-Version"))
		}
	}

	e.srv.cfg.AppVersion = "abc1234"
	rr = e.request(t, "GET", "/api/v1/version", nil, "")
	if rr.Code != 200 {
		t.Fatalf("version status=%d body=%s", rr.Code, rr.Body.String())
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("version cache-control=%q", rr.Header().Get("Cache-Control"))
	}
	if rr.Header().Get("X-App-Version") != "abc1234" {
		t.Fatalf("version header=%q", rr.Header().Get("X-App-Version"))
	}
	if got := decodeBody(t, rr)["version"]; got != "abc1234" {
		t.Fatalf("version body=%v", got)
	}
	rr = e.request(t, "GET", "/", nil, "")
	if !bytes.Contains(rr.Body.Bytes(), []byte(`<meta name="app-version" content="abc1234">`)) {
		t.Fatalf("index did not inject configured version")
	}
	if rr.Header().Get("X-App-Version") != "abc1234" {
		t.Fatalf("index version header=%q", rr.Header().Get("X-App-Version"))
	}
	// Error responses also carry the version header.
	rr = e.request(t, "GET", "/api/v1/unknown", nil, "")
	if rr.Code != 404 || rr.Header().Get("X-App-Version") != "abc1234" {
		t.Fatalf("unknown endpoint status=%d header=%q", rr.Code, rr.Header().Get("X-App-Version"))
	}
}

func TestAuthFlow(t *testing.T) {
	e := newTestEnv(t)
	rr := e.request(t, "GET", "/api/v1/auth/me", nil, "")
	if rr.Code != 200 || decodeBody(t, rr)["authenticated"] != false {
		t.Fatalf("me: %d %s", rr.Code, rr.Body.String())
	}
	// Origin check.
	req := httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
	req.Header.Set("Origin", "https://evil.example")
	rr = httptest.NewRecorder()
	e.srv.ServeHTTP(rr, req)
	if rr.Code != 403 {
		t.Fatalf("origin mismatch status=%d", rr.Code)
	}
	// Wrong password.
	rr = e.request(t, "POST", "/api/v1/auth/password/login", map[string]string{"username": "owner", "password": "bad"}, "")
	if rr.Code != 401 {
		t.Fatalf("wrong password status=%d", rr.Code)
	}
	body := decodeBody(t, rr)
	if body["error"].(map[string]any)["code"] != "invalid_credentials" {
		t.Fatalf("error body=%v", body)
	}
	// Correct password sets secure HttpOnly cookie.
	rr = e.request(t, "POST", "/api/v1/auth/password/login", map[string]string{"username": "owner", "password": "secret"}, "")
	if rr.Code != 200 {
		t.Fatalf("login status=%d body=%s", rr.Code, rr.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range rr.Result().Cookies() {
		if c.Name == sessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || !sessionCookie.HttpOnly || !sessionCookie.Secure || sessionCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie attributes: %+v", sessionCookie)
	}
	cookie := sessionCookie.Name + "=" + sessionCookie.Value
	rr = e.request(t, "GET", "/api/v1/books", nil, "")
	if rr.Code != 401 {
		t.Fatalf("unauthenticated books status=%d", rr.Code)
	}
	rr = e.request(t, "GET", "/api/v1/auth/me", nil, cookie)
	b := decodeBody(t, rr)
	if b["authenticated"] != true || b["username"] != "owner" {
		t.Fatalf("me authed=%v", b)
	}
	rr = e.request(t, "POST", "/api/v1/auth/logout", nil, cookie)
	if rr.Code != 200 {
		t.Fatalf("logout status=%d", rr.Code)
	}
	rr = e.request(t, "GET", "/api/v1/auth/me", nil, cookie)
	if decodeBody(t, rr)["authenticated"] != false {
		t.Fatal("session survived logout")
	}
}

func TestPasswordLoginBlockedWhenPasskeyExists(t *testing.T) {
	e := newTestEnv(t)
	e.authStore.mu.Lock()
	e.authStore.passkeys = append(e.authStore.passkeys, model.Passkey{ID: uuid.NewString(), UserID: "x", CredentialID: []byte("c1")})
	e.authStore.mu.Unlock()
	rr := e.request(t, "GET", "/api/v1/auth/me", nil, "")
	if decodeBody(t, rr)["has_passkeys"] != true {
		t.Fatalf("me body=%s", rr.Body.String())
	}
	rr = e.request(t, "POST", "/api/v1/auth/password/login", map[string]string{"username": "owner", "password": "secret"}, "")
	if rr.Code != 403 || decodeBody(t, rr)["error"].(map[string]any)["code"] != "passkey_required" {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestPasswordLoginFormAttributes(t *testing.T) {
	e := newTestEnv(t)
	// The PWA login screen must expose a password-manager friendly form.
	rr := e.request(t, "GET", "/app.js", nil, "")
	if rr.Code != 200 {
		t.Fatalf("app.js status=%d", rr.Code)
	}
	body := rr.Body.String()
	for _, want := range []string{
		`id="username"`, `name="username"`, `type="text"`, `autocomplete="username"`,
		`id="password"`, `name="password"`, `type="password"`, `autocomplete="current-password"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("login form lacks %q", want)
		}
	}
}

func TestLibraryEndpoints(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	bookID := uuid.NewString()
	book := model.Book{ID: bookID, Title: "Book", Author: "A", SourceKind: "pdf", PageCount: 2, Tags: []string{"t1"}}
	e.store.bookByID[bookID] = book
	e.store.books = []model.Book{book}
	folder1 := uuid.NewString()
	folder2 := uuid.NewString()
	e.store.folders = []model.Folder{{ID: folder1, Name: "Root"}, {ID: folder2, ParentID: strptr(folder1), Name: "Child"}}
	e.store.tags = []map[string]any{{"id": "t1", "name": "tag1", "count": 1}}
	page := model.Page{BookID: bookID, Idx: 0, WidthPt: 200, HeightPt: 300, Text: "hello", TextSource: "pdf", TextRevision: 1,
		BgRef: json.RawMessage(`{"kind":"image","object_key":"assets/abc"}`), Words: []model.Word{{Off: 0, Len: 5, X: 1, Y: 2, W: 3, H: 4}}}
	e.store.pages[bookID] = map[int]model.Page{0: page}
	e.store.elements[bookID] = map[int][]json.RawMessage{0: {json.RawMessage(`{"id":"e1","type":"stroke"}`)}}
	e.store.outlines[bookID] = []model.OutlineNode{{ID: "n1", Title: "Chapter", PageIdx: 0, Children: []model.OutlineNode{{ID: "n2", Title: "Section", PageIdx: 1}}}}

	rr := e.request(t, "GET", "/api/v1/books?folder="+folder1+"&tag=tag1&q=hello&limit=5", nil, cookie)
	if rr.Code != 200 {
		t.Fatalf("books status=%d body=%s", rr.Code, rr.Body.String())
	}
	if e.store.lastList["folder"] != folder1 || e.store.lastList["tag"] != "tag1" || e.store.lastList["q"] != "hello" || e.store.lastList["limit"] != "5" {
		t.Fatalf("list args=%v", e.store.lastList)
	}
	rr = e.request(t, "GET", "/api/v1/books/"+bookID, nil, cookie)
	if rr.Code != 200 || decodeBody(t, rr)["title"] != "Book" {
		t.Fatalf("get book status=%d body=%s", rr.Code, rr.Body.String())
	}
	rr = e.request(t, "GET", "/api/v1/books/unknown", nil, cookie)
	if rr.Code != 404 || decodeBody(t, rr)["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("404 body=%s", rr.Body.String())
	}
	rr = e.request(t, "PATCH", "/api/v1/books/"+bookID, map[string]any{"title": "Renamed", "tags": []string{"new"}}, cookie)
	if rr.Code != 200 || decodeBody(t, rr)["title"] != "Renamed" {
		t.Fatalf("patch status=%d body=%s", rr.Code, rr.Body.String())
	}
	rr = e.request(t, "GET", "/api/v1/books/"+bookID+"/pages/1", nil, cookie)
	if rr.Code != 200 {
		t.Fatalf("page status=%d body=%s", rr.Code, rr.Body.String())
	}
	pb := decodeBody(t, rr)
	if pb["text"] != "hello" || pb["width_pt"].(float64) != 200 {
		t.Fatalf("page body=%v", pb)
	}
	if pb["page"].(float64) != 1 || pb["idx"].(float64) != 1 {
		t.Fatalf("page numbers must be 1-based: %v", pb)
	}
	if els, ok := pb["elements"].([]any); !ok || len(els) != 1 {
		t.Fatalf("page elements=%v", pb["elements"])
	}
	rr = e.request(t, "GET", "/api/v1/books/"+bookID+"/pages/0", nil, cookie)
	if rr.Code != 400 {
		t.Fatalf("page 0 status=%d body=%s", rr.Code, rr.Body.String())
	}
	rr = e.request(t, "GET", "/api/v1/books/"+bookID+"/pages/abc", nil, cookie)
	if rr.Code != 400 {
		t.Fatalf("invalid page status=%d body=%s", rr.Code, rr.Body.String())
	}
	for _, path := range []string{
		"/api/v1/books/" + bookID + "/pages/2147483649",
		"/api/v1/books/" + bookID + "/pages/2147483649/image?w=100",
	} {
		rr = e.request(t, "GET", path, nil, cookie)
		if rr.Code != 400 || decodeBody(t, rr)["error"].(map[string]any)["code"] != "invalid_request" {
			t.Fatalf("huge page %s status=%d body=%s", path, rr.Code, rr.Body.String())
		}
	}
	rr = e.request(t, "GET", "/api/v1/books/"+bookID+"/pages/2147483648", nil, cookie)
	if rr.Code != 404 {
		t.Fatalf("max storable page status=%d body=%s want 404", rr.Code, rr.Body.String())
	}
	rr = e.request(t, "GET", "/api/v1/books/"+bookID+"/outline", nil, cookie)
	outlineBody := decodeBody(t, rr)
	if rr.Code != 200 || len(outlineBody["outline"].([]any)) != 1 {
		t.Fatalf("outline body=%s", rr.Body.String())
	}
	outlineNode := outlineBody["outline"].([]any)[0].(map[string]any)
	if outlineNode["page_idx"].(float64) != 1 {
		t.Fatalf("outline page_idx=%v want 1", outlineNode["page_idx"])
	}
	outlineChild := outlineNode["children"].([]any)[0].(map[string]any)
	if outlineChild["page_idx"].(float64) != 2 {
		t.Fatalf("outline child page_idx=%v want 2", outlineChild["page_idx"])
	}
	// Page image from blob storage.
	rr = e.request(t, "GET", "/api/v1/books/"+bookID+"/pages/1/image?w=100", nil, cookie)
	if rr.Code != 404 {
		t.Fatalf("missing blob expected 404, got %d", rr.Code)
	}
	imgData := testJPEG(t, 160, 80)
	if err := e.blobs.Put(context.Background(), "assets/abc", bytes.NewReader(imgData), int64(len(imgData)), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	rr = e.request(t, "GET", "/api/v1/books/"+bookID+"/pages/1/image?w=80", nil, cookie)
	if rr.Code != 200 || rr.Header().Get("ETag") == "" {
		t.Fatalf("image status=%d etag=%q body=%s", rr.Code, rr.Header().Get("ETag"), rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("content-type=%q", ct)
	}
	if timing := rr.Header().Get("Server-Timing"); !strings.Contains(timing, "db;dur=") || !strings.Contains(timing, "cache;dur=") || !strings.Contains(timing, "read;dur=") || !strings.Contains(timing, "queue;dur=") || !strings.Contains(timing, "render;dur=") {
		t.Fatalf("missing Server-Timing components: %q", timing)
	}
	img, format, err := image.Decode(bytes.NewReader(rr.Body.Bytes()))
	if err != nil || format != "jpeg" || img.Bounds().Dx() != 80 || img.Bounds().Dy() != 40 {
		t.Fatalf("resized image format=%s bounds=%v err=%v", format, img.Bounds(), err)
	}
	cachePath := filepath.Join(e.srv.cfg.CacheDir, "pages", "abc_img_w80.jpg")
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("cache not written: %v", err)
	}
	etag := rr.Header().Get("ETag")
	req := httptest.NewRequest("GET", "/api/v1/books/"+bookID+"/pages/1/image?w=80", nil)
	req.Header.Set("Cookie", cookie)
	req.Header.Set("If-None-Match", etag)
	rr2 := httptest.NewRecorder()
	e.srv.ServeHTTP(rr2, req)
	if rr2.Code != 304 {
		t.Fatalf("expected 304, got %d", rr2.Code)
	}

	// Folders and tags.
	rr = e.request(t, "GET", "/api/v1/folders", nil, cookie)
	if rr.Code != 200 {
		t.Fatalf("folders status=%d", rr.Code)
	}
	rootTree := decodeBody(t, rr)["folders"].([]any)
	if len(rootTree) != 1 || len(rootTree[0].(map[string]any)["children"].([]any)) != 1 {
		t.Fatalf("folder tree=%v", rootTree)
	}
	rr = e.request(t, "POST", "/api/v1/folders", map[string]any{"name": "New"}, cookie)
	if rr.Code != 201 {
		t.Fatalf("create folder status=%d body=%s", rr.Code, rr.Body.String())
	}
	rr = e.request(t, "GET", "/api/v1/tags", nil, cookie)
	if rr.Code != 200 || len(decodeBody(t, rr)["tags"].([]any)) != 1 {
		t.Fatalf("tags body=%s", rr.Body.String())
	}
	// Search.
	e.searcher.hits = []model.Hit{{BookID: bookID, BookTitle: "Book", Page: 1, Text: "hello", Snippet: "hello", MatchOffset: 0, MatchLen: 5, ViewerURL: model.ViewerURL(bookID, 1)}}
	rr = e.request(t, "GET", "/api/v1/search?q=hello&folder="+folder1+"&tag=tag1&doc_id="+bookID+"&limit=7&offset=3", nil, cookie)
	searchBody := decodeBody(t, rr)
	if rr.Code != 200 || len(searchBody["hits"].([]any)) != 1 {
		t.Fatalf("search status=%d body=%s", rr.Code, rr.Body.String())
	}
	if searchBody["total"].(float64) != 1 || searchBody["total_truncated"] != false || searchBody["limit"].(float64) != 7 || searchBody["offset"].(float64) != 3 || searchBody["has_more"] != false {
		t.Fatalf("search paging metadata=%v", searchBody)
	}
	hit := searchBody["hits"].([]any)[0].(map[string]any)
	if hit["page"].(float64) != 1 || hit["viewer_url"] != "#/doc/"+bookID+"/1" {
		t.Fatalf("search hit page/viewer_url=%v", hit)
	}
	if e.searcher.got.Query != "hello" || e.searcher.got.Folder != folder1 || e.searcher.got.Tag != "tag1" || e.searcher.got.BookID != bookID || e.searcher.got.Limit != 7 || e.searcher.got.Offset != 3 {
		t.Fatalf("search query=%+v", e.searcher.got)
	}
	// Delete book.
	rr = e.request(t, "DELETE", "/api/v1/books/"+bookID, nil, cookie)
	if rr.Code != 204 {
		t.Fatalf("delete book status=%d", rr.Code)
	}
}

func TestThumbnailCache(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	bookID := uuid.NewString()
	sha := strings.Repeat("ab", 32)
	e.store.bookByID[bookID] = model.Book{ID: bookID, Title: "Thumb", SourceKind: "images", SHA256: sha, PageCount: 1}
	e.store.books = []model.Book{e.store.bookByID[bookID]}
	e.store.pages[bookID] = map[int]model.Page{
		0: {BookID: bookID, Idx: 0, WidthPt: 300, HeightPt: 200, BgRef: json.RawMessage(`{"kind":"image","object_key":"assets/thumb"}`)},
	}
	imgData := testJPEG(t, 300, 200)
	if err := e.blobs.Put(context.Background(), "assets/thumb", bytes.NewReader(imgData), int64(len(imgData)), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	rr := e.request(t, "GET", "/api/v1/books/"+bookID+"/pages/1/image?w=400", nil, cookie)
	if rr.Code != 200 {
		t.Fatalf("thumb 400 status=%d body=%s", rr.Code, rr.Body.String())
	}
	if cc := rr.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("cache-control=%q", cc)
	}
	etag := rr.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing etag")
	}
	thumbPath := filepath.Join(e.srv.cfg.CacheDir, "thumbs", sha+"_w400.jpg")
	if _, err := os.Stat(thumbPath); err != nil {
		t.Fatalf("thumb cache not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.srv.cfg.CacheDir, "pages", "thumb_img_w400.jpg")); !os.IsNotExist(err) {
		t.Fatalf("thumbnail should not use pages cache: %v", err)
	}
	firstBody := append([]byte(nil), rr.Body.Bytes()...)
	// A later request must be served from the thumbnail cache without re-reading the blob.
	changed := testJPEG(t, 50, 50)
	if err := e.blobs.Put(context.Background(), "assets/thumb", bytes.NewReader(changed), int64(len(changed)), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	rr = e.request(t, "GET", "/api/v1/books/"+bookID+"/pages/1/image?w=400", nil, cookie)
	if rr.Code != 200 || !bytes.Equal(rr.Body.Bytes(), firstBody) {
		t.Fatalf("thumb cache reuse failed: status=%d len=%d want=%d", rr.Code, rr.Body.Len(), len(firstBody))
	}
	req := httptest.NewRequest("GET", "/api/v1/books/"+bookID+"/pages/1/image?w=400", nil)
	req.Header.Set("Cookie", cookie)
	req.Header.Set("If-None-Match", etag)
	rr2 := httptest.NewRecorder()
	e.srv.ServeHTTP(rr2, req)
	if rr2.Code != http.StatusNotModified {
		t.Fatalf("expected 304, got %d", rr2.Code)
	}
	rr = e.request(t, "GET", "/api/v1/books/"+bookID+"/pages/1/image?w=120", nil, cookie)
	if rr.Code != 200 {
		t.Fatalf("thumb 120 status=%d", rr.Code)
	}
	if _, err := os.Stat(filepath.Join(e.srv.cfg.CacheDir, "thumbs", sha+"_w120.jpg")); err != nil {
		t.Fatalf("thumb 120 cache not written: %v", err)
	}
}

func strptr(s string) *string { return &s }

func testJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 5), uint8(y * 7), 120, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestUploadFlow(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	data := []byte("hello")
	rr := e.request(t, "POST", "/api/v1/uploads", map[string]any{"filename": "book.pdf", "size": len(data)}, cookie)
	if rr.Code != 201 {
		t.Fatalf("create upload status=%d body=%s", rr.Code, rr.Body.String())
	}
	body := decodeBody(t, rr)
	uploadID := body["upload_id"].(string)
	if body["chunk_size"].(float64) <= 0 || uploadID == "" {
		t.Fatalf("create upload body=%v", body)
	}
	// Out-of-range chunk is rejected with the out_of_range error code.
	rr = e.request(t, "PUT", "/api/v1/uploads/"+uploadID+"?offset=0", []byte("toolong"), cookie)
	if rr.Code != 400 || decodeBody(t, rr)["error"].(map[string]any)["code"] != "out_of_range" {
		t.Fatalf("out of range status=%d body=%s", rr.Code, rr.Body.String())
	}
	// Correct chunk.
	rr = e.request(t, "PUT", "/api/v1/uploads/"+uploadID+"?offset=0", data, cookie)
	if rr.Code != 200 {
		t.Fatalf("put chunk status=%d body=%s", rr.Code, rr.Body.String())
	}
	if decodeBody(t, rr)["received"].(float64) != float64(len(data)) {
		t.Fatalf("put response=%s", rr.Body.String())
	}
	// Complete.
	rr = e.request(t, "POST", "/api/v1/uploads/"+uploadID+"/complete", map[string]any{
		"title": "My Book", "author": "Me", "folder_path": "a/b", "tags": []string{"x", "y"},
	}, cookie)
	if rr.Code != 202 {
		t.Fatalf("complete status=%d body=%s", rr.Code, rr.Body.String())
	}
	comp := decodeBody(t, rr)
	jobID := comp["job_id"].(string)
	if jobID == "" {
		t.Fatal("no job id")
	}
	e.store.mu.Lock()
	u := e.store.uploads[uploadID]
	j := e.store.jobs[jobID]
	e.store.mu.Unlock()
	if u.State != "completed" || u.JobID == nil || *u.JobID != jobID || u.Metadata["title"] != "My Book" {
		t.Fatalf("upload state=%+v", u)
	}
	if j.Kind != "import_upload" {
		t.Fatalf("job kind=%q", j.Kind)
	}
	// Multipart completed into storage object uploads/<id>.
	rc, err := e.blobs.Get(context.Background(), "uploads/"+uploadID)
	if err != nil {
		t.Fatalf("object not in storage: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, data) {
		t.Fatalf("object data=%q", got)
	}
	// DELETE a second upload.
	rr = e.request(t, "POST", "/api/v1/uploads", map[string]any{"filename": "x.bin", "size": 3}, cookie)
	id2 := decodeBody(t, rr)["upload_id"].(string)
	rr = e.request(t, "DELETE", "/api/v1/uploads/"+id2, nil, cookie)
	if rr.Code != 204 {
		t.Fatalf("delete upload status=%d body=%s", rr.Code, rr.Body.String())
	}
	e.store.mu.Lock()
	_, exists := e.store.uploads[id2]
	e.store.mu.Unlock()
	if exists {
		t.Fatal("upload row not deleted")
	}
}

func TestUploadArbitraryOffsetsStaged(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	rr := e.request(t, "POST", "/api/v1/uploads", map[string]any{"filename": "split.pdf", "size": 10}, cookie)
	if rr.Code != 201 {
		t.Fatalf("create status=%d body=%s", rr.Code, rr.Body.String())
	}
	uploadID := decodeBody(t, rr)["upload_id"].(string)
	// Out-of-order and unaligned small chunks are accepted via local staging.
	rr = e.request(t, "PUT", "/api/v1/uploads/"+uploadID+"?offset=5", []byte("world"), cookie)
	if rr.Code != 200 {
		t.Fatalf("put 5 status=%d body=%s", rr.Code, rr.Body.String())
	}
	rr = e.request(t, "PUT", "/api/v1/uploads/"+uploadID+"?offset=0", []byte("hello"), cookie)
	if rr.Code != 200 {
		t.Fatalf("put 0 status=%d body=%s", rr.Code, rr.Body.String())
	}
	rr = e.request(t, "POST", "/api/v1/uploads/"+uploadID+"/complete", map[string]any{"title": "Split"}, cookie)
	if rr.Code != 202 {
		t.Fatalf("complete status=%d body=%s", rr.Code, rr.Body.String())
	}
	rc, err := e.blobs.Get(context.Background(), "uploads/"+uploadID)
	if err != nil {
		t.Fatalf("object missing: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "helloworld" {
		t.Fatalf("got %q", got)
	}
	// Missing range rejected.
	rr = e.request(t, "POST", "/api/v1/uploads", map[string]any{"filename": "gap.pdf", "size": 10}, cookie)
	gapID := decodeBody(t, rr)["upload_id"].(string)
	_ = e.request(t, "PUT", "/api/v1/uploads/"+gapID+"?offset=0", []byte("abc"), cookie)
	_ = e.request(t, "PUT", "/api/v1/uploads/"+gapID+"?offset=6", []byte("defg"), cookie)
	rr = e.request(t, "POST", "/api/v1/uploads/"+gapID+"/complete", map[string]any{}, cookie)
	if rr.Code != 409 {
		t.Fatalf("gap complete status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestUploadSwitchesFromMultipartToStagedObject(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	id := uuid.NewString()
	key := storage.UploadKey(id)
	mp, err := e.blobs.CreateMultipartUpload(context.Background(), key, "")
	if err != nil {
		t.Fatal(err)
	}
	e.store.uploads[id] = model.Upload{
		ID: id, State: "open", Filename: "mix.bin", Size: 20, ObjectKey: key,
		ChunkSize: 10, MultipartID: mp, ExpiresAt: time.Now().Add(time.Hour),
		Metadata: map[string]any{}, Parts: map[string]model.UploadPartInfo{},
	}
	for _, step := range []struct {
		off  int64
		data string
	}{
		{0, "0123456789"},
		{10, "abcde"},
		{15, "fghij"},
		{0, "AB"}, // retry an overlapping range already covered by the former multipart part
	} {
		rr := e.request(t, "PUT", "/api/v1/uploads/"+id+"?offset="+fmt.Sprint(step.off), []byte(step.data), cookie)
		if rr.Code != 200 {
			t.Fatalf("put offset %d status=%d body=%s", step.off, rr.Code, rr.Body.String())
		}
	}
	e.store.mu.Lock()
	mid := e.store.uploads[id].MultipartID
	e.store.mu.Unlock()
	if mid != uploadStagedMode {
		t.Fatalf("expected staged mode after unaligned chunk, got %q", mid)
	}
	rr := e.request(t, "POST", "/api/v1/uploads/"+id+"/complete", map[string]any{"title": "Mix"}, cookie)
	if rr.Code != 202 {
		t.Fatalf("complete status=%d body=%s", rr.Code, rr.Body.String())
	}
	rc, err := e.blobs.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("object missing: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "AB23456789abcdefghij" {
		t.Fatalf("object=%q", got)
	}
}

func TestUploadSequentialStagedAppend(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	rr := e.request(t, "POST", "/api/v1/uploads", map[string]any{"filename": "seq.bin", "size": 10}, cookie)
	if rr.Code != 201 {
		t.Fatalf("create status=%d body=%s", rr.Code, rr.Body.String())
	}
	id := decodeBody(t, rr)["upload_id"].(string)
	// Both chunks are shorter than chunk_size and non-final, forcing staged mode.
	if rr = e.request(t, "PUT", "/api/v1/uploads/"+id+"?offset=0", []byte("hello"), cookie); rr.Code != 200 {
		t.Fatalf("put0 status=%d body=%s", rr.Code, rr.Body.String())
	}
	if rr = e.request(t, "PUT", "/api/v1/uploads/"+id+"?offset=5", []byte("world"), cookie); rr.Code != 200 {
		t.Fatalf("put5 status=%d body=%s", rr.Code, rr.Body.String())
	}
	if rr = e.request(t, "POST", "/api/v1/uploads/"+id+"/complete", map[string]any{"title": "Seq"}, cookie); rr.Code != 202 {
		t.Fatalf("complete status=%d body=%s", rr.Code, rr.Body.String())
	}
	rc, err := e.blobs.Get(context.Background(), "uploads/"+id)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "helloworld" {
		t.Fatalf("object=%q", got)
	}
}

func TestUploadIncompleteRejected(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	id := uuid.NewString()
	key := storage.UploadKey(id)
	mp, err := e.blobs.CreateMultipartUpload(context.Background(), key, "")
	if err != nil {
		t.Fatal(err)
	}
	e.store.uploads[id] = model.Upload{
		ID: id, State: "open", Filename: "x", Size: 10, ObjectKey: key,
		ChunkSize: 5, MultipartID: mp, ExpiresAt: time.Now().Add(time.Hour),
		Metadata: map[string]any{}, Parts: map[string]model.UploadPartInfo{"1": {Size: 5, ETag: "e"}},
	}
	rr := e.request(t, "POST", "/api/v1/uploads/"+id+"/complete", map[string]any{}, cookie)
	if rr.Code != 409 || decodeBody(t, rr)["error"].(map[string]any)["code"] != "incomplete_upload" {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestExportEndpoints(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	bookID := uuid.NewString()
	e.store.bookByID[bookID] = model.Book{ID: bookID, Title: "B", SourceKind: "pdf"}
	rr := e.request(t, "POST", "/api/v1/books/"+bookID+"/exports", map[string]any{"annotations": true}, cookie)
	if rr.Code != 202 {
		t.Fatalf("annotations true status=%d body=%s", rr.Code, rr.Body.String())
	}
	annotatedJobID := decodeBody(t, rr)["job_id"].(string)
	e.store.mu.Lock()
	annotatedArgs, _ := e.store.jobs[annotatedJobID].Args.(map[string]any)
	e.store.mu.Unlock()
	if annotatedArgs["annotations"] != true {
		t.Fatalf("annotated export args=%v want annotations=true", annotatedArgs)
	}
	rr = e.request(t, "POST", "/api/v1/books/"+bookID+"/exports", map[string]any{"annotations": false}, cookie)
	if rr.Code != 202 {
		t.Fatalf("create export status=%d body=%s", rr.Code, rr.Body.String())
	}
	jobID := decodeBody(t, rr)["job_id"].(string)
	// Not done yet.
	rr = e.request(t, "GET", "/api/v1/exports/"+jobID+"/file", nil, cookie)
	if rr.Code != 404 {
		t.Fatalf("export not ready status=%d", rr.Code)
	}
	e.store.mu.Lock()
	j := e.store.jobs[jobID]
	j.State = "done"
	e.store.jobs[jobID] = j
	e.store.mu.Unlock()
	pdfData := []byte("%PDF-1.4 fake")
	if err := e.blobs.Put(context.Background(), storage.ExportKey(jobID), bytes.NewReader(pdfData), int64(len(pdfData)), "application/pdf"); err != nil {
		t.Fatal(err)
	}
	rr = e.request(t, "GET", "/api/v1/exports/"+jobID+"/file", nil, cookie)
	if rr.Code != 200 || !bytes.Equal(rr.Body.Bytes(), pdfData) || rr.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("export file status=%d ct=%q", rr.Code, rr.Header().Get("Content-Type"))
	}
	rr = e.request(t, "GET", "/api/v1/jobs/"+jobID, nil, cookie)
	if rr.Code != 200 || decodeBody(t, rr)["state"] != "done" {
		t.Fatalf("job status=%d body=%s", rr.Code, rr.Body.String())
	}
}

var _ = multipart.NewWriter
var _ = sha256.Sum256
var _ = filepath.Join
var _ = os.TempDir

func TestDeletedAndMissingBookScopedEndpointsReturnNotFound(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	ctx := context.Background()
	bookID := uuid.NewString()
	sha := strings.Repeat("f", 64)
	assetKey := "assets/" + sha
	imgData := testJPEG(t, 80, 40)
	if err := e.blobs.Put(ctx, assetKey, bytes.NewReader(imgData), int64(len(imgData)), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	e.store.bookByID[bookID] = model.Book{
		ID: bookID, Title: "Scoped", SourceKind: "images", CoverPath: assetKey, PageCount: 1,
	}
	e.store.pages[bookID] = map[int]model.Page{
		0: {BookID: bookID, Idx: 0, WidthPt: 100, HeightPt: 50,
			BgRef: json.RawMessage(`{"kind":"image","object_key":"` + assetKey + `"}`)},
	}
	e.store.outlines[bookID] = []model.OutlineNode{{ID: "n1", Title: "Chapter"}}
	imageRR := e.request(t, "GET", "/api/v1/books/"+bookID+"/pages/1/image?w=80", nil, cookie)
	if imageRR.Code != http.StatusOK {
		t.Fatalf("setup page image status=%d body=%s", imageRR.Code, imageRR.Body.String())
	}
	etag := imageRR.Header().Get("ETag")
	if rr := e.request(t, "GET", "/api/v1/books/"+bookID+"/assets/"+sha, nil, cookie); rr.Code != http.StatusOK {
		t.Fatalf("setup asset status=%d", rr.Code)
	}
	if rr := e.request(t, "DELETE", "/api/v1/books/"+bookID, nil, cookie); rr.Code != http.StatusNoContent {
		t.Fatalf("delete book status=%d body=%s", rr.Code, rr.Body.String())
	}
	for _, path := range []string{
		"/api/v1/books/" + bookID + "/pages/1",
		"/api/v1/books/" + bookID + "/pages/1/image?w=80",
		"/api/v1/books/" + bookID + "/outline",
		"/api/v1/books/" + bookID + "/assets/" + sha,
	} {
		rr := e.request(t, "GET", path, nil, cookie)
		if rr.Code != http.StatusNotFound && rr.Code != http.StatusGone {
			t.Fatalf("deleted book %s status=%d body=%s", path, rr.Code, rr.Body.String())
		}
	}
	// Cached page images must not be served even for a conditional request.
	req := httptest.NewRequest("GET", "/api/v1/books/"+bookID+"/pages/1/image?w=80", nil)
	req.Header.Set("Cookie", cookie)
	req.Header.Set("If-None-Match", etag)
	rr2 := httptest.NewRecorder()
	e.srv.ServeHTTP(rr2, req)
	if rr2.Code != http.StatusNotFound {
		t.Fatalf("deleted cached page image status=%d want 404", rr2.Code)
	}
	missingID := uuid.NewString()
	for _, path := range []string{
		"/api/v1/books/" + missingID + "/pages/1",
		"/api/v1/books/" + missingID + "/pages/1/image?w=80",
		"/api/v1/books/" + missingID + "/outline",
		"/api/v1/books/" + missingID + "/assets/" + sha,
	} {
		rr := e.request(t, "GET", path, nil, cookie)
		if rr.Code != http.StatusNotFound && rr.Code != http.StatusGone {
			t.Fatalf("missing book %s status=%d body=%s", path, rr.Code, rr.Body.String())
		}
	}
}

func TestDeleteBookPreservesAnnotationAssetsAndRemovesOrphans(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	ctx := context.Background()
	pngSum := sha256.Sum256(testPNGAsset)
	pngSha := hex.EncodeToString(pngSum[:])
	pngKey := "assets/" + pngSha
	if err := e.blobs.Put(ctx, pngKey, bytes.NewReader(testPNGAsset), int64(len(testPNGAsset)), "image/png"); err != nil {
		t.Fatal(err)
	}

	bookA := uuid.NewString()
	e.store.bookByID[bookA] = model.Book{
		ID: bookA, Title: "A", SourceKind: "images", CoverPath: pngKey, PageCount: 1,
	}
	e.store.pages[bookA] = map[int]model.Page{
		0: {BookID: bookA, Idx: 0, WidthPt: 12, HeightPt: 8,
			BgRef: json.RawMessage(`{"kind":"image","object_key":"` + pngKey + `"}`)},
	}

	bookB := uuid.NewString()
	e.store.bookByID[bookB] = model.Book{ID: bookB, Title: "B", SourceKind: "goodnotes", PageCount: 1}
	if rr := doAssetRequest(t, e, "POST", "/api/v1/books/"+bookB+"/assets", testPNGAsset, "image/png", cookie); rr.Code != http.StatusCreated {
		t.Fatalf("upload asset to B status=%d body=%s", rr.Code, rr.Body.String())
	}
	elemID := uuid.NewString()
	elemData, _ := json.Marshal(map[string]any{
		"id": elemID, "type": "image", "attachment": pngSha, "frame": []float64{1, 1, 10, 10},
	})
	e.store.annotationElements[bookB] = map[int]map[string]*fakeAnnotationElement{
		0: {elemID: {kind: "image", data: elemData}},
	}
	if rr := e.request(t, "DELETE", "/api/v1/books/"+bookA, nil, cookie); rr.Code != http.StatusNoContent {
		t.Fatalf("delete A status=%d body=%s", rr.Code, rr.Body.String())
	}
	rc, err := e.blobs.Get(ctx, pngKey)
	if err != nil {
		t.Fatalf("asset referenced by B annotation was deleted: %v", err)
	}
	rc.Close()

	bookC := uuid.NewString()
	e.store.bookByID[bookC] = model.Book{ID: bookC, Title: "C", SourceKind: "goodnotes", PageCount: 1}
	if rr := doAssetRequest(t, e, "POST", "/api/v1/books/"+bookC+"/assets", testWEBPAsset, "image/webp", cookie); rr.Code != http.StatusCreated {
		t.Fatalf("upload asset to C status=%d body=%s", rr.Code, rr.Body.String())
	}
	webpSum := sha256.Sum256(testWEBPAsset)
	webpKey := "assets/" + hex.EncodeToString(webpSum[:])
	if rr := e.request(t, "DELETE", "/api/v1/books/"+bookC, nil, cookie); rr.Code != http.StatusNoContent {
		t.Fatalf("delete C status=%d body=%s", rr.Code, rr.Body.String())
	}
	if _, err := e.blobs.Get(ctx, webpKey); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("orphan asset from deleted C still exists: err=%v", err)
	}
}

func TestLegacyPDFBackgroundRejectedAndDeletedWithAssets(t *testing.T) {
	e := newTestEnv(t)
	cookie := e.login(t)
	ctx := context.Background()
	legacyKey := "assets/legacy-pdf"
	pdfData := []byte("%PDF-1.4 fake legacy pdf")
	if err := e.blobs.Put(ctx, legacyKey, bytes.NewReader(pdfData), int64(len(pdfData)), "application/pdf"); err != nil {
		t.Fatal(err)
	}
	bookID := uuid.NewString()
	otherID := uuid.NewString()
	e.store.bookByID[bookID] = model.Book{
		ID: bookID, Title: "Legacy PDF", SourceKind: "pdf", PageCount: 1,
		CoverPath: legacyKey, LegacyPDFBackground: true,
	}
	e.store.bookByID[otherID] = model.Book{
		ID: otherID, Title: "Other", SourceKind: "pdf", PageCount: 1, CoverPath: legacyKey,
	}
	legacyBg := json.RawMessage(`{"kind":"pdf","object_key":"assets/legacy-pdf","page":0}`)
	e.store.pages[bookID] = map[int]model.Page{0: {BookID: bookID, Idx: 0, WidthPt: 200, HeightPt: 300, BgRef: legacyBg}}
	e.store.pages[otherID] = map[int]model.Page{0: {BookID: otherID, Idx: 0, WidthPt: 200, HeightPt: 300, BgRef: legacyBg}}
	e.store.books = []model.Book{e.store.bookByID[bookID], e.store.bookByID[otherID]}

	rr := e.request(t, "GET", "/api/v1/books/"+bookID, nil, cookie)
	if rr.Code != 200 || decodeBody(t, rr)["legacy_pdf_background"] != true {
		t.Fatalf("get book status=%d body=%s", rr.Code, rr.Body.String())
	}
	rr = e.request(t, "GET", "/api/v1/books", nil, cookie)
	listBody := decodeBody(t, rr)
	foundLegacy := false
	for _, raw := range listBody["books"].([]any) {
		b := raw.(map[string]any)
		if b["id"] == bookID && b["legacy_pdf_background"] == true {
			foundLegacy = true
		}
	}
	if !foundLegacy {
		t.Fatalf("legacy book flag missing from list: %s", rr.Body.String())
	}
	for _, path := range []string{
		"/api/v1/books/" + bookID + "/pages/1",
		"/api/v1/books/" + bookID + "/pages/1/image?w=450",
	} {
		rr = e.request(t, "GET", path, nil, cookie)
		if rr.Code != http.StatusConflict {
			t.Fatalf("%s status=%d want 409 body=%s", path, rr.Code, rr.Body.String())
		}
		errBody := decodeBody(t, rr)["error"].(map[string]any)
		if errBody["code"] != "legacy_pdf_background" || !strings.Contains(errBody["message"].(string), "旧形式の本です。削除して取り込み直してください") {
			t.Fatalf("%s error=%v", path, errBody)
		}
	}

	// Deleting one of two books sharing the asset keeps it; deleting the last removes it.
	rr = e.request(t, "DELETE", "/api/v1/books/"+bookID, nil, cookie)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", rr.Code, rr.Body.String())
	}
	rc, err := e.blobs.Get(ctx, legacyKey)
	if err != nil {
		t.Fatalf("shared asset should remain: %v", err)
	}
	rc.Close()
	rr = e.request(t, "DELETE", "/api/v1/books/"+otherID, nil, cookie)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", rr.Code, rr.Body.String())
	}
	if rc, err := e.blobs.Get(ctx, legacyKey); err == nil {
		rc.Close()
		t.Fatal("legacy PDF asset should be deleted with the last referencing book")
	}
}
