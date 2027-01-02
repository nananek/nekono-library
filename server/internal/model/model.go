package model

import (
	"encoding/json"
	"fmt"
	"time"
)

type Word struct {
	Off int     `json:"off"`
	Len int     `json:"len"`
	X   float64 `json:"x"`
	Y   float64 `json:"y"`
	W   float64 `json:"w"`
	H   float64 `json:"h"`
}

func (w Word) MarshalJSON() ([]byte, error) {
	return json.Marshal([6]float64{float64(w.Off), float64(w.Len), w.X, w.Y, w.W, w.H})
}

func (w *Word) UnmarshalJSON(b []byte) error {
	var a [6]float64
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	w.Off = int(a[0])
	w.Len = int(a[1])
	w.X, w.Y, w.W, w.H = a[2], a[3], a[4], a[5]
	return nil
}

type Book struct {
	ID                  string    `json:"id"`
	Title               string    `json:"title"`
	Author              string    `json:"author"`
	FolderID            *string   `json:"folder_id"`
	SourceKind          string    `json:"source_kind"`
	SHA256              string    `json:"sha256"`
	PageCount           int       `json:"page_count"`
	CoverPath           string    `json:"cover_path"`
	Lang                string    `json:"lang"`
	Meta                any       `json:"meta"`
	LegacyPDFBackground bool      `json:"legacy_pdf_background,omitempty"`
	Tags                []string  `json:"tags,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

type Page struct {
	BookID       string          `json:"book_id"`
	Idx          int             `json:"idx"`
	WidthPt      float64         `json:"width_pt"`
	HeightPt     float64         `json:"height_pt"`
	BgRef        json.RawMessage `json:"bg_ref"`
	Text         string          `json:"text"`
	SearchText   string          `json:"search_text"`
	TextSource   string          `json:"text_source"`
	TextRevision int             `json:"text_revision"`
	Words        []Word          `json:"words"`
}

type Folder struct {
	ID       string  `json:"id"`
	ParentID *string `json:"parent_id"`
	Name     string  `json:"name"`
	SortKey  string  `json:"sort_key"`
}

type OutlineNode struct {
	ID       string        `json:"id"`
	ParentID *string       `json:"parent_id"`
	Title    string        `json:"title"`
	PageIdx  int           `json:"page_idx"`
	SortKey  string        `json:"sort_key"`
	Children []OutlineNode `json:"children,omitempty"`
}

type Job struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Args       any        `json:"args"`
	State      string     `json:"state"`
	Progress   int        `json:"progress"`
	Error      string     `json:"error,omitempty"`
	Result     any        `json:"result,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

type Upload struct {
	ID          string                    `json:"id"`
	State       string                    `json:"state"`
	Filename    string                    `json:"filename"`
	Size        int64                     `json:"size"`
	SHA256      string                    `json:"sha256"`
	Received    int64                     `json:"received"`
	ObjectKey   string                    `json:"object_key"`
	Metadata    map[string]any            `json:"metadata"`
	JobID       *string                   `json:"job_id"`
	ExpiresAt   time.Time                 `json:"expires_at"`
	CreatedAt   time.Time                 `json:"created_at"`
	ChunkSize   int64                     `json:"chunk_size"`
	MultipartID string                    `json:"-"`
	Parts       map[string]UploadPartInfo `json:"-"`
	Mode        string                    `json:"-"`
	Version     int64                     `json:"-"`
	BaseSize    int64                     `json:"-"`
	FinalSHA256 string                    `json:"-"`
	CompletedAt *time.Time                `json:"completed_at,omitempty"`
	ImportingAt *time.Time                `json:"importing_at,omitempty"`
}

type UploadPartInfo struct {
	ETag   string `json:"etag"`
	Size   int64  `json:"size"`
	Offset int64  `json:"offset"`
	SHA256 string `json:"sha256,omitempty"`
	Key    string `json:"key,omitempty"`
	Seq    int64  `json:"seq,omitempty"`
}

type Passkey struct {
	ID             string     `json:"id"`
	UserID         string     `json:"user_id"`
	CredentialID   []byte     `json:"-"`
	PublicKey      []byte     `json:"-"`
	SignCount      uint32     `json:"sign_count"`
	Transports     string     `json:"transports"`
	AAGUID         []byte     `json:"-"`
	BackupEligible bool       `json:"backup_eligible"`
	BackupState    bool       `json:"backup_state"`
	Label          string     `json:"label"`
	CreatedAt      time.Time  `json:"created_at"`
	LastUsedAt     *time.Time `json:"last_used_at"`
}

type Session struct {
	ID        string     `json:"id"`
	UserID    string     `json:"user_id"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	LastSeen  time.Time  `json:"last_seen_at"`
	RevokedAt *time.Time `json:"revoked_at"`
	UserAgent string     `json:"user_agent"`
}

// PageIndex is a zero-based page index used inside the server (DB pages.idx,
// Go slices). PageNumber is the one-based page number exposed in URLs, API
// paths/JSON, search results, and MCP tools.
type PageIndex int
type PageNumber int

const (
	MaxStoredPageIndex  = 1<<31 - 1
	MaxStoredPageNumber = 1 << 31
)

func PageNumberFromIndex(index PageIndex) PageNumber {
	if index < 0 {
		return 1
	}
	maxInt := int(^uint(0) >> 1)
	if int(index) >= maxInt {
		return PageNumber(maxInt)
	}
	return PageNumber(index) + 1
}

func PageIndexFromNumber(number PageNumber) PageIndex {
	if number <= 1 {
		return 0
	}
	return PageIndex(number) - 1
}

// PageIndexFromNumberForStorage converts a public 1-based page number to the
// zero-based index bound to PostgreSQL integer columns (pages.idx,
// ops.page_idx), rejecting values whose index does not fit in int32.
func PageIndexFromNumberForStorage(number PageNumber) (PageIndex, bool) {
	n := int64(number)
	if n < 1 || n > MaxStoredPageNumber {
		return 0, false
	}
	return PageIndexFromNumber(number), true
}

type Occurrence struct {
	MatchOffset int    `json:"match_offset"`
	MatchLen    int    `json:"match_len"`
	Snippet     string `json:"snippet"`
	WordBoxes   []Word `json:"word_boxes,omitempty"`
}

type Hit struct {
	BookID      string       `json:"book_id"`
	BookTitle   string       `json:"book_title"`
	Page        PageNumber   `json:"page"`
	Text        string       `json:"text"`
	Snippet     string       `json:"snippet"`
	MatchOffset int          `json:"match_offset"`
	MatchLen    int          `json:"match_len"`
	ViewerURL   string       `json:"viewer_url"`
	Score       float64      `json:"score"`
	WordBoxes   []Word       `json:"word_boxes,omitempty"`
	Occurrences []Occurrence `json:"occurrences,omitempty"`
	FolderID    *string      `json:"folder_id,omitempty"`
}

func ViewerURL(bookID string, page PageNumber) string {
	if page < 1 {
		page = 1
	}
	return fmt.Sprintf("#/doc/%s/%d", bookID, page)
}

type Device struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	LastSeen time.Time `json:"last_seen"`
}

type LWW struct {
	Counter int64  `json:"counter"`
	Hash    string `json:"hash"`
}

// CompareLWW orders operations by counter, hash, then device ID. A positive
// result means a wins over b.
func CompareLWW(counterA int64, hashA, deviceA string, counterB int64, hashB, deviceB string) int {
	if counterA != counterB {
		if counterA > counterB {
			return 1
		}
		return -1
	}
	if hashA != hashB {
		if hashA > hashB {
			return 1
		}
		return -1
	}
	if deviceA != deviceB {
		if deviceA > deviceB {
			return 1
		}
		return -1
	}
	return 0
}

type OpInput struct {
	OpID        string
	PageIdx     int
	ElemID      string
	Kind        string
	Element     json.RawMessage
	ElementKind string
	LWW         LWW
	DeviceID    string
}

type OpWinner struct {
	Counter  int64  `json:"counter"`
	Hash     string `json:"hash"`
	DeviceID string `json:"device_id"`
	Deleted  bool   `json:"deleted"`
}

type OpResult struct {
	OpID   string    `json:"op_id"`
	Cursor int64     `json:"cursor"`
	Status string    `json:"status"`
	Winner *OpWinner `json:"winner,omitempty"`
}

type ChangeOp struct {
	Cursor   int64           `json:"cursor"`
	OpID     string          `json:"op_id"`
	PageIdx  int             `json:"page_idx"`
	ElemID   string          `json:"elem_id"`
	Kind     string          `json:"kind"`
	Element  json.RawMessage `json:"element,omitempty"`
	LWW      LWW             `json:"lww"`
	DeviceID string          `json:"device_id"`
	TS       time.Time       `json:"ts"`
}
