package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	pdfpkg "github.com/nananek/nekono-library/server/internal/pdf"
)

// DetectKind determines the file type from content, never from the file name.
func DetectKind(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	head := make([]byte, 8)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	if bytes.HasPrefix(head, []byte("%PDF-")) {
		return "pdf", nil
	}
	if bytes.HasPrefix(head, []byte("PK\x03\x04")) || bytes.HasPrefix(head, []byte("PK\x05\x06")) {
		zr, err := zip.OpenReader(path)
		if err != nil {
			return "", fmt.Errorf("%w: open zip: %v", ErrInvalidArchive, err)
		}
		defer zr.Close()
		hasIndex := false
		hasScanMeta := false
		for _, zf := range zr.File {
			if zf.Name == "index.events.pb" {
				hasIndex = true
			}
			if zf.Name == "meta.json" {
				rc, err := zf.Open()
				if err != nil {
					continue
				}
				b, _ := io.ReadAll(io.LimitReader(rc, maxMetaSize))
				rc.Close()
				var m struct {
					Format string `json:"format"`
				}
				if json.Unmarshal(b, &m) == nil && m.Format == "nekono-library-scan/1" {
					hasScanMeta = true
				}
			}
		}
		if hasScanMeta {
			return "images", nil
		}
		if hasIndex {
			return "goodnotes", nil
		}
		return "", errors.New("zip is neither a goodnotes notebook nor a scan package")
	}
	return "", errors.New("unsupported file content")
}

func imageBackgroundRef(key string, img *pdfpkg.RasterPage) map[string]any {
	return map[string]any{
		"kind":         "image",
		"object_key":   key,
		"width_px":     img.WidthPx,
		"height_px":    img.HeightPx,
		"dpi":          img.DPI,
		"image_source": img.Source,
	}
}

func ParsePDFBook(ctx context.Context, data []byte, sha string, sink AssetSink) (*ParsedBook, error) {
	doc, err := pdfpkg.Parse(data)
	if err != nil {
		return nil, err
	}
	raster, err := pdfpkg.NewRasterizer(ctx, data)
	if err != nil {
		return nil, err
	}
	defer raster.Close()
	book := &ParsedBook{
		Title:      doc.Title,
		Author:     doc.Author,
		Lang:       doc.Lang,
		SourceKind: "pdf",
		Meta:       map[string]any{"sha256": sha},
	}
	for i, p := range doc.Pages {
		img, err := raster.RenderPage(ctx, i)
		if err != nil {
			return nil, fmt.Errorf("render page %d: %w", i+1, err)
		}
		key, err := sink.PutBytes(ctx, img.Data, img.ContentType)
		if err != nil {
			return nil, fmt.Errorf("store page %d image: %w", i+1, err)
		}
		if i == 0 {
			book.CoverKey = key
		}
		book.Pages = append(book.Pages, ParsedPage{
			Idx:      i,
			WidthPt:  img.WidthPt,
			HeightPt: img.HeightPt,
			BgRef:    imageBackgroundRef(key, img),
			Text:     p.Text,
			Words:    p.Words,
		})
	}
	book.Outline = convertPDFOutline(doc.Outline)
	return sanitizeParsedBook(book), nil
}

func convertPDFOutline(in []pdfpkg.Outline) []OutlineInput {
	out := make([]OutlineInput, 0, len(in))
	for _, n := range in {
		out = append(out, OutlineInput{
			Title:    n.Title,
			PageIdx:  n.PageIdx,
			Children: convertPDFOutline(n.Children),
		})
	}
	return out
}
