package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/annotations"
	"github.com/nananek/nekono-library/server/internal/db"
	"github.com/nananek/nekono-library/server/internal/model"
)

const (
	maxOpsBody   = 16 << 20
	maxBatchOps  = 1000
	defaultLimit = 200
	maxChanges   = 1000
)

type requestError struct {
	status  int
	code    string
	message string
}

func (e *requestError) Error() string { return e.message }

func badRequest(code, message string) error {
	return &requestError{status: http.StatusBadRequest, code: code, message: message}
}

type opWire struct {
	OpID     *string         `json:"op_id"`
	PageIdx  *int            `json:"page_idx"`
	ElemID   *string         `json:"elem_id"`
	Kind     *string         `json:"kind"`
	Element  json.RawMessage `json:"element"`
	LWW      *lwwWire        `json:"lww"`
	DeviceID *string         `json:"device_id"`
}

type lwwWire struct {
	Counter *int64  `json:"counter"`
	Hash    *string `json:"hash"`
}

func decodeStrict(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing JSON")
	}
	return nil
}

func (s *Server) handleRegisterDevice(w http.ResponseWriter, r *http.Request, _ model.Session) {
	var in struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON body")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if len(in.Name) > 200 {
		writeError(w, http.StatusBadRequest, "invalid_request", "name must be at most 200 characters")
		return
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = uuid.NewString()
	} else if err := annotations.ValidateDeviceID(id); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_device_id", "invalid device_id")
		return
	}
	dev, created, err := s.store.RegisterDevice(r.Context(), id, in.Name)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, dev)
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request, _ model.Session) {
	devices, err := s.store.ListDevices(r.Context())
	if err != nil {
		writeInternalError(w, err)
		return
	}
	if devices == nil {
		devices = []model.Device{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": devices})
}

func parseOpsRequest(r *http.Request) ([]model.OpInput, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxOpsBody+1))
	if err != nil {
		return nil, badRequest("invalid_request", "failed to read request body")
	}
	if len(body) > maxOpsBody {
		return nil, &requestError{status: http.StatusRequestEntityTooLarge, code: "payload_too_large", message: "request body exceeds 16MiB"}
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, badRequest("invalid_json", "request body is empty")
	}
	var rawOps []json.RawMessage
	switch trimmed[0] {
	case '{':
		rawOps = []json.RawMessage{trimmed}
	case '[':
		if err := json.Unmarshal(trimmed, &rawOps); err != nil {
			return nil, badRequest("invalid_json", "invalid JSON body")
		}
	default:
		return nil, badRequest("invalid_json", "expected an operation object or array")
	}
	if len(rawOps) == 0 {
		return nil, badRequest("invalid_request", "ops must not be empty")
	}
	if len(rawOps) > maxBatchOps {
		return nil, badRequest("invalid_request", "too many operations in one request")
	}
	ops := make([]model.OpInput, 0, len(rawOps))
	for _, raw := range rawOps {
		op, err := parseOp(raw)
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, nil
}

func parseOp(raw json.RawMessage) (model.OpInput, error) {
	var wire opWire
	if err := decodeStrict(raw, &wire); err != nil {
		return model.OpInput{}, badRequest("invalid_json", "invalid JSON body")
	}
	if wire.OpID == nil || strings.TrimSpace(*wire.OpID) == "" {
		return model.OpInput{}, badRequest("invalid_request", "op_id is required")
	}
	opUUID, err := uuid.Parse(*wire.OpID)
	if err != nil {
		return model.OpInput{}, badRequest("invalid_request", "op_id must be a UUID")
	}
	if wire.PageIdx == nil {
		return model.OpInput{}, badRequest("invalid_request", "page_idx is required")
	}
	pageIndex, ok := model.PageIndexFromNumberForStorage(model.PageNumber(*wire.PageIdx))
	if !ok {
		return model.OpInput{}, badRequest("invalid_request", "page_idx must be a valid page number")
	}
	if wire.ElemID == nil || strings.TrimSpace(*wire.ElemID) == "" {
		return model.OpInput{}, badRequest("invalid_request", "elem_id is required")
	}
	elemUUID, err := uuid.Parse(*wire.ElemID)
	if err != nil {
		return model.OpInput{}, badRequest("invalid_request", "elem_id must be a UUID")
	}
	if wire.Kind == nil {
		return model.OpInput{}, badRequest("invalid_request", "kind is required")
	}
	if *wire.Kind != "upsert" && *wire.Kind != "delete" {
		return model.OpInput{}, badRequest("invalid_request", "kind must be upsert or delete")
	}
	if wire.DeviceID == nil || *wire.DeviceID == "" {
		return model.OpInput{}, badRequest("invalid_device_id", "device_id is required")
	}
	if err := annotations.ValidateDeviceID(*wire.DeviceID); err != nil {
		return model.OpInput{}, badRequest("invalid_device_id", "invalid device_id")
	}
	if wire.LWW == nil || wire.LWW.Counter == nil || wire.LWW.Hash == nil {
		return model.OpInput{}, badRequest("invalid_request", "lww.counter and lww.hash are required")
	}
	if *wire.LWW.Counter < 0 {
		return model.OpInput{}, badRequest("invalid_request", "lww.counter must not be negative")
	}
	if *wire.LWW.Hash == "" || len(*wire.LWW.Hash) > 256 {
		return model.OpInput{}, badRequest("invalid_request", "lww.hash must be 1 to 256 characters")
	}
	op := model.OpInput{
		OpID:     opUUID.String(),
		PageIdx:  int(pageIndex),
		ElemID:   elemUUID.String(),
		Kind:     *wire.Kind,
		LWW:      model.LWW{Counter: *wire.LWW.Counter, Hash: *wire.LWW.Hash},
		DeviceID: *wire.DeviceID,
	}
	switch op.Kind {
	case "upsert":
		if len(bytes.TrimSpace(wire.Element)) == 0 || bytes.Equal(bytes.TrimSpace(wire.Element), []byte("null")) {
			return model.OpInput{}, badRequest("invalid_element", "element is required for upsert")
		}
		kind, canonical, err := annotations.ValidateElement(wire.Element, op.ElemID)
		if err != nil {
			return model.OpInput{}, badRequest("invalid_element", "invalid annotation element")
		}
		op.ElementKind = kind
		op.Element = canonical
	case "delete":
		if trimmed := bytes.TrimSpace(wire.Element); len(trimmed) != 0 && !bytes.Equal(trimmed, []byte("null")) {
			return model.OpInput{}, badRequest("invalid_element", "element must be omitted or null for delete")
		}
	}
	return op, nil
}

func (s *Server) handlePostOps(w http.ResponseWriter, r *http.Request, _ model.Session) {
	bookID := r.PathValue("id")
	if _, err := uuid.Parse(bookID); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "book not found")
		return
	}
	if _, ok := s.requireActiveBook(w, r); !ok {
		return
	}
	ops, err := parseOpsRequest(r)
	if err != nil {
		var re *requestError
		if errors.As(err, &re) {
			writeError(w, re.status, re.code, re.message)
		} else {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid request")
		}
		return
	}
	results, err := s.store.AppendOps(r.Context(), bookID, ops)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			writeError(w, http.StatusNotFound, "not_found", "book not found")
		case errors.Is(err, db.ErrUnknownDevice):
			writeError(w, http.StatusBadRequest, "unknown_device", "device_id is not registered")
		case errors.Is(err, db.ErrPageNotFound):
			writeError(w, http.StatusNotFound, "page_not_found", "page not found")
		case errors.Is(err, db.ErrAssetNotFound):
			writeError(w, http.StatusNotFound, "asset_not_found", "attachment asset not found")
		case errors.Is(err, db.ErrOpConflict):
			writeError(w, http.StatusConflict, "op_conflict", "op_id already exists with different content")
		default:
			writeInternalError(w, err)
		}
		return
	}
	if results == nil {
		results = []model.OpResult{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *Server) handleGetChanges(w http.ResponseWriter, r *http.Request, _ model.Session) {
	bookID := r.PathValue("id")
	if _, err := uuid.Parse(bookID); err != nil {
		writeError(w, http.StatusNotFound, "not_found", "book not found")
		return
	}
	if _, ok := s.requireActiveBook(w, r); !ok {
		return
	}
	q := r.URL.Query()
	var since int64
	if v := q.Get("since"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid_request", "since must be a non-negative cursor")
			return
		}
		since = n
	}
	limit := defaultLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > maxChanges {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 1000")
			return
		}
		limit = n
	}
	ops, next, hasMore, err := s.store.ListChanges(r.Context(), bookID, since, limit)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "book not found")
			return
		}
		writeInternalError(w, err)
		return
	}
	type changeOpResponse struct {
		Cursor   int64            `json:"cursor"`
		OpID     string           `json:"op_id"`
		PageIdx  model.PageNumber `json:"page_idx"`
		ElemID   string           `json:"elem_id"`
		Kind     string           `json:"kind"`
		Element  json.RawMessage  `json:"element,omitempty"`
		LWW      model.LWW        `json:"lww"`
		DeviceID string           `json:"device_id"`
		TS       time.Time        `json:"ts"`
	}
	out := make([]changeOpResponse, 0, len(ops))
	for _, op := range ops {
		out = append(out, changeOpResponse{
			Cursor: op.Cursor, OpID: op.OpID,
			PageIdx: model.PageNumberFromIndex(model.PageIndex(op.PageIdx)),
			ElemID:  op.ElemID, Kind: op.Kind, Element: op.Element,
			LWW: op.LWW, DeviceID: op.DeviceID, TS: op.TS,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"book_id": bookID, "ops": out, "next_cursor": next, "has_more": hasMore,
	})
}
