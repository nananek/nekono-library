package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/webp"
	"io"
	"math"
	"os"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/textsanitize"
)

var (
	ErrInvalidArchive = errors.New("invalid archive")
	ErrInvalidBook    = errors.New("invalid book package")
)

const (
	maxZipEntries      = 10000
	maxZipFileSize     = 1 << 30
	maxScanImagePixels = 200_000_000
	maxMetaSize        = 4 << 20
)

var maxZipTotalUnpacked int64 = 4 << 30

type scanMeta struct {
	Format   string         `json:"format"`
	Title    string         `json:"title"`
	Author   string         `json:"author"`
	Language string         `json:"language"`
	DPI      float64        `json:"dpi"`
	Tags     []string       `json:"tags"`
	Folder   string         `json:"folder"`
	Cover    string         `json:"cover"`
	Pages    []scanPageMeta `json:"pages"`
	Outline  []scanOutline  `json:"outline"`
}

type scanPageMeta struct {
	File     string      `json:"file"`
	TextFile string      `json:"text_file"`
	Text     *string     `json:"text"`
	Words    []modelWord `json:"words"`
	WidthPt  *float64    `json:"width_pt"`
	HeightPt *float64    `json:"height_pt"`
}

type modelWord [6]float64

type scanOutline struct {
	Title    string        `json:"title"`
	Page     int           `json:"page"`
	Children []scanOutline `json:"children"`
}

func ParseScanZIP(ctx context.Context, zipPath string, sink AssetSink) (*ParsedBook, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("%w: open zip: %v", ErrInvalidArchive, err)
	}
	defer zr.Close()
	if len(zr.File) > maxZipEntries {
		return nil, fmt.Errorf("%w: too many entries", ErrInvalidArchive)
	}
	entries := make(map[string]*zip.File, len(zr.File))
	var total uint64
	for _, f := range zr.File {
		name := f.Name
		if strings.ContainsRune(name, '\x00') || strings.HasPrefix(name, "/") || path.IsAbs(name) || strings.Contains(name, "\\") {
			return nil, fmt.Errorf("%w: bad path %q", ErrInvalidArchive, name)
		}
		for _, seg := range strings.Split(name, "/") {
			if seg == ".." {
				return nil, fmt.Errorf("%w: path traversal %q", ErrInvalidArchive, name)
			}
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: symlink %q", ErrInvalidArchive, name)
		}
		if f.FileInfo().IsDir() || strings.HasSuffix(name, "/") {
			continue
		}
		if strings.Contains(name, "//") || strings.HasPrefix(name, "./") {
			return nil, fmt.Errorf("%w: non-canonical path %q", ErrInvalidArchive, name)
		}
		if _, dup := entries[name]; dup {
			return nil, fmt.Errorf("%w: duplicate entry %q", ErrInvalidArchive, name)
		}
		if f.UncompressedSize64 > maxZipFileSize {
			return nil, fmt.Errorf("%w: file too large %q", ErrInvalidArchive, name)
		}
		total += f.UncompressedSize64
		if total > uint64(maxZipTotalUnpacked) {
			return nil, fmt.Errorf("%w: archive too large", ErrInvalidArchive)
		}
		entries[name] = f
	}
	budget := &zipReadBudget{limit: maxZipTotalUnpacked}
	metaFile, ok := entries["meta.json"]
	if !ok {
		return nil, fmt.Errorf("%w: meta.json missing", ErrInvalidBook)
	}
	metaBytes, err := readZipFileBudget(metaFile, maxMetaSize, budget)
	if err != nil {
		return nil, err
	}
	var raw map[string]any
	if err := json.Unmarshal(metaBytes, &raw); err != nil {
		return nil, fmt.Errorf("%w: meta.json: %v", ErrInvalidBook, err)
	}
	var meta scanMeta
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		return nil, fmt.Errorf("%w: meta.json: %v", ErrInvalidBook, err)
	}
	meta.Title = textsanitize.String(meta.Title)
	meta.Author = textsanitize.String(meta.Author)
	meta.Language = textsanitize.String(meta.Language)
	meta.Folder = textsanitize.String(meta.Folder)
	for i := range meta.Tags {
		meta.Tags[i] = textsanitize.String(meta.Tags[i])
	}
	if v, ok := textsanitize.Value(raw).(map[string]any); ok {
		raw = v
	}
	if meta.Format != "nekono-library-scan/1" {
		return nil, fmt.Errorf("%w: unsupported format %q", ErrInvalidBook, meta.Format)
	}
	if strings.TrimSpace(meta.Title) == "" {
		return nil, fmt.Errorf("%w: title required", ErrInvalidBook)
	}
	if len(meta.Pages) == 0 {
		return nil, fmt.Errorf("%w: pages required", ErrInvalidBook)
	}
	dpi := meta.DPI
	if dpi <= 0 {
		dpi = 72
	}
	book := &ParsedBook{
		Title:      meta.Title,
		Author:     meta.Author,
		Lang:       meta.Language,
		SourceKind: "images",
		Meta:       raw,
		Tags:       meta.Tags,
		Folder:     meta.Folder,
	}
	imageKeys := map[string]string{}
	for i, pm := range meta.Pages {
		f, ok := entries[pm.File]
		if !ok {
			return nil, fmt.Errorf("%w: page %d image %q missing", ErrInvalidBook, i+1, pm.File)
		}
		rawImg, err := readZipFileBudget(f, maxZipFileSize, budget)
		if err != nil {
			return nil, err
		}
		key, width, height, err := processScanImage(ctx, pm.File, rawImg, sink)
		if err != nil {
			return nil, fmt.Errorf("%w: page %d: %v", ErrInvalidBook, i+1, err)
		}
		imageKeys[pm.File] = key
		var text string
		hasText := pm.Text != nil
		hasTextFile := pm.TextFile != ""
		if hasText && hasTextFile {
			return nil, fmt.Errorf("%w: page %d has both text and text_file", ErrInvalidBook, i+1)
		}
		if hasTextFile {
			tf, ok := entries[pm.TextFile]
			if !ok {
				return nil, fmt.Errorf("%w: page %d text_file %q missing", ErrInvalidBook, i+1, pm.TextFile)
			}
			b, err := readZipFileBudget(tf, maxZipFileSize, budget)
			if err != nil {
				return nil, err
			}
			text = textsanitize.String(string(b))
		} else if hasText {
			text = textsanitize.String(*pm.Text)
		}
		words := make([]model.Word, 0, len(pm.Words))
		runeLen := utf8.RuneCountInString(text)
		for _, w := range pm.Words {
			word := model.Word{Off: int(w[0]), Len: int(w[1]), X: w[2], Y: w[3], W: w[4], H: w[5]}
			if word.Off < 0 || word.Len < 0 || word.Off+word.Len > runeLen {
				return nil, fmt.Errorf("%w: page %d has word outside text", ErrInvalidBook, i+1)
			}
			words = append(words, word)
		}
		expectedW := float64(width) * 72.0 / dpi
		expectedH := float64(height) * 72.0 / dpi
		wp := expectedW
		hp := expectedH
		if pm.WidthPt != nil && *pm.WidthPt > 0 {
			wp = *pm.WidthPt
		}
		if pm.HeightPt != nil && *pm.HeightPt > 0 {
			hp = *pm.HeightPt
		}
		if (pm.WidthPt != nil && *pm.WidthPt > 0 && math.Abs(wp-expectedW) > math.Max(0.5, expectedW*0.01)) ||
			(pm.HeightPt != nil && *pm.HeightPt > 0 && math.Abs(hp-expectedH) > math.Max(0.5, expectedH*0.01)) {
			book.Warnings = append(book.Warnings, fmt.Sprintf("page %d (%s): declared size %.2fx%.2f pt differs from image size %.2fx%.2f pt", i+1, pm.File, wp, hp, expectedW, expectedH))
		}
		book.Pages = append(book.Pages, ParsedPage{
			Idx:      i,
			WidthPt:  wp,
			HeightPt: hp,
			BgRef: map[string]any{
				"kind":       "image",
				"object_key": key,
				"width_px":   width,
				"height_px":  height,
				"dpi":        dpi,
			},
			Text:  text,
			Words: words,
		})
	}
	coverFile := meta.Cover
	if coverFile == "" {
		coverFile = meta.Pages[0].File
	}
	if key, ok := imageKeys[coverFile]; ok {
		book.CoverKey = key
	} else {
		f, ok := entries[coverFile]
		if !ok {
			return nil, fmt.Errorf("%w: cover %q missing", ErrInvalidBook, coverFile)
		}
		rawImg, err := readZipFileBudget(f, maxZipFileSize, budget)
		if err != nil {
			return nil, err
		}
		key, _, _, err := processScanImage(ctx, coverFile, rawImg, sink)
		if err != nil {
			return nil, fmt.Errorf("%w: cover: %v", ErrInvalidBook, err)
		}
		book.CoverKey = key
	}
	outline, err := convertScanOutline(meta.Outline, len(meta.Pages))
	if err != nil {
		return nil, err
	}
	book.Outline = outline
	return sanitizeParsedBook(book), nil
}

func convertScanOutline(in []scanOutline, pageCount int) ([]OutlineInput, error) {
	out := make([]OutlineInput, 0, len(in))
	for _, n := range in {
		if n.Page < 1 || n.Page > pageCount {
			return nil, fmt.Errorf("%w: outline page %d out of range", ErrInvalidBook, n.Page)
		}
		children, err := convertScanOutline(n.Children, pageCount)
		if err != nil {
			return nil, err
		}
		out = append(out, OutlineInput{Title: n.Title, PageIdx: int(model.PageIndexFromNumber(model.PageNumber(n.Page))), Children: children})
	}
	return out, nil
}

type zipReadBudget struct {
	used  int64
	limit int64
}

func (b *zipReadBudget) allows(n int64) bool {
	if b == nil || b.limit <= 0 {
		return true
	}
	if n < 0 || b.used > b.limit-n {
		return false
	}
	return true
}

func (b *zipReadBudget) tryConsume(n int64) bool {
	if b == nil || b.limit <= 0 {
		return true
	}
	if n < 0 || b.used > b.limit-n {
		return false
	}
	b.used += n
	return true
}

func readZipFileBudget(f *zip.File, limit int64, budget *zipReadBudget) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
	}
	defer rc.Close()
	if int64(f.UncompressedSize64) > limit {
		return nil, fmt.Errorf("%w: file too large %q", ErrInvalidArchive, f.Name)
	}
	readLimit := limit
	if budget != nil && budget.limit > 0 {
		remaining := budget.limit - budget.used
		if remaining < 0 {
			remaining = 0
		}
		if remaining < readLimit {
			readLimit = remaining
		}
	}
	data, err := io.ReadAll(io.LimitReader(rc, readLimit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read %q: %v", ErrInvalidArchive, f.Name, err)
	}
	if budget != nil && budget.limit > 0 && budget.used+int64(len(data)) > budget.limit {
		return nil, fmt.Errorf("%w: archive expands beyond size limit", ErrInvalidArchive)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: file too large %q", ErrInvalidArchive, f.Name)
	}
	if budget != nil {
		budget.used += int64(len(data))
	}
	return data, nil
}

func processScanImage(ctx context.Context, name string, raw []byte, sink AssetSink) (string, int, int, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return "", 0, 0, fmt.Errorf("decode config: %w", err)
	}
	if format != "jpeg" && format != "png" && format != "webp" {
		return "", 0, 0, fmt.Errorf("unsupported image format %s", format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxScanImagePixels {
		return "", 0, 0, fmt.Errorf("image dimensions out of range: %dx%d", cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", 0, 0, fmt.Errorf("decode: %w", err)
	}
	orientation := 1
	if format == "jpeg" {
		orientation = jpegOrientation(raw)
	}
	w, h := cfg.Width, cfg.Height
	if orientation >= 5 {
		w, h = h, w
	}
	outBytes := raw
	contentType := "image/" + format
	if orientation > 1 {
		img = applyOrientation(img, orientation)
		outBytes, err = encodeImage(img, format)
		if err != nil {
			return "", 0, 0, err
		}
	}
	key, err := sink.PutBytes(ctx, outBytes, contentType)
	if err != nil {
		return "", 0, 0, err
	}
	return key, w, h, nil
}
