package importer

import (
	"context"
	"encoding/json"

	"github.com/nananek/nekono-library/server/internal/model"
)

type ParsedPage struct {
	Idx      int
	WidthPt  float64
	HeightPt float64
	BgRef    any
	Text     string
	Words    []model.Word
}

type OutlineInput struct {
	Title    string
	PageIdx  int
	Children []OutlineInput
}

type ParsedBook struct {
	Title      string
	Author     string
	Lang       string
	SourceKind string
	Meta       map[string]any
	Pages      []ParsedPage
	Outline    []OutlineInput
	Tags       []string
	Folder     string
	CoverKey   string
	Warnings   []string
	Elements   []ParsedElement
}

type ParsedElement struct {
	PageIdx    int
	ElemID     string
	Kind       string
	Data       any
	LWWCounter uint64
	LWWHash    string
}

type AssetSink interface {
	// PutBytes stores bytes under assets/<sha256> and returns the object key.
	PutBytes(ctx context.Context, data []byte, contentType string) (string, error)
}

type AssetSinkFunc func(ctx context.Context, data []byte, contentType string) (string, error)

func (f AssetSinkFunc) PutBytes(ctx context.Context, data []byte, contentType string) (string, error) {
	return f(ctx, data, contentType)
}

func rawJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
