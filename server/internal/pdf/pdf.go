package pdf

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/gen2brain/go-fitz"
	ledpdf "github.com/ledongthuc/pdf"
	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	pcmodel "github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	xdraw "golang.org/x/image/draw"

	"github.com/nananek/nekono-library/server/internal/model"
)

func init() {
	// Avoid reading/creating a per-user config file inside the container.
	pcmodel.ConfigPath = "disable"
}

type Outline struct {
	Title    string
	PageIdx  int
	Children []Outline
}

type Page struct {
	Index    int
	WidthPt  float64
	HeightPt float64
	Text     string
	Words    []model.Word
}

type Doc struct {
	Title     string
	Author    string
	Lang      string
	PageCount int
	Pages     []Page
	Outline   []Outline
}

func Parse(data []byte) (*Doc, error) {
	if len(data) < 5 || string(data[:5]) != "%PDF-" {
		return nil, errors.New("not a PDF")
	}
	ctx, err := api.ReadAndValidate(context.Background(), bytes.NewReader(data), pcmodel.NewDefaultConfiguration())
	if err != nil {
		return nil, fmt.Errorf("validate pdf: %w", err)
	}
	metas, err := readPageMetas(context.Background(), ctx)
	if err != nil {
		return nil, err
	}
	if len(metas) == 0 {
		return nil, errors.New("pdf has no pages")
	}
	out := &Doc{PageCount: len(metas)}
	if info, err := pdfcpu.Info(context.Background(), ctx, "", nil, false); err == nil && info != nil {
		out.Title = strings.TrimSpace(info.Title)
		out.Author = strings.TrimSpace(info.Author)
	}
	if bms, err := pdfcpu.Bookmarks(context.Background(), ctx); err == nil {
		out.Outline = convertBookmarks(bms, len(metas))
	}
	reader, rerr := ledpdf.NewReader(bytes.NewReader(data), int64(len(data)))
	var fdoc *fitz.Document
	if rerr == nil {
		fdoc, _ = fitz.NewFromMemory(data)
	}
	if fdoc != nil {
		defer fdoc.Close()
	}
	for i, d := range metas {
		w, h := d.WidthPt, d.HeightPt
		if w <= 0 || h <= 0 {
			w, h = 595, 842
		}
		pg := Page{Index: i, WidthPt: w, HeightPt: h}
		var chars []ledpdf.Text
		if rerr == nil && i < reader.NumPage() {
			chars = safeContent(reader.Page(i + 1))
		}
		pg.Text, pg.Words = layoutChars(chars, w, h)
		if strings.TrimSpace(pg.Text) == "" && fdoc != nil {
			if t, err := fdoc.Text(i); err == nil && strings.TrimSpace(t) != "" {
				pg.Text = strings.TrimSpace(t)
			}
		}
		out.Pages = append(out.Pages, pg)
	}
	if out.Title == "" && out.Pages != nil {
		// Title is optional; import metadata supplies a filename fallback.
	}
	return out, nil
}

func safeContent(p ledpdf.Page) (out []ledpdf.Text) {
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()
	return extractText(p)
}

func decodePDFString(s string) string {
	if s == "" {
		return s
	}
	b := []byte(s)
	if len(b) >= 2 {
		switch {
		case b[0] == 0xFE && b[1] == 0xFF:
			return decodeUTF16BEWithBOM(s)
		case b[0] == 0xFF && b[1] == 0xFE:
			return decodeUTF16LEWithBOM(s)
		}
	}
	if utf8.ValidString(s) && !hasDisallowedControl(s) && hasNonASCII(s) {
		return s
	}
	best := strings.ToValidUTF8(s, "\uFFFD")
	bestScore := textScore(best)
	if len(b) > 0 && len(b)%2 == 0 {
		be := decodeUTF16(b, binary.BigEndian)
		if score := textScore(be); score >= bestScore {
			best = be
		}
	}
	return best
}

func decodeUTF16BEWithBOM(s string) string {
	b := []byte(s)
	if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF {
		b = b[2:]
	}
	return decodeUTF16(b, binary.BigEndian)
}

func decodeUTF16LEWithBOM(s string) string {
	b := []byte(s)
	if len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE {
		b = b[2:]
	}
	return decodeUTF16(b, binary.LittleEndian)
}

func decodeUTF16(b []byte, order binary.ByteOrder) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = order.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u))
}

func hasNonASCII(s string) bool {
	for _, r := range s {
		if r >= utf8.RuneSelf {
			return true
		}
	}
	return false
}

func hasDisallowedControl(s string) bool {
	for _, r := range s {
		if isDisallowedControl(r) {
			return true
		}
	}
	return false
}

func isDisallowedControl(r rune) bool {
	if r == '\t' || r == '\n' || r == '\r' {
		return false
	}
	return (r >= 0x00 && r <= 0x1F) || (r >= 0x7F && r <= 0x9F)
}

func isKanaOrCJKPunctuation(r rune) bool {
	return r >= 0x3000 && r <= 0x30FF
}

func isHanTextRune(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFF00 && r <= 0xFFEF)
}

func textScore(s string) int {
	score := 0
	for _, r := range s {
		switch {
		case r == utf8.RuneError:
			score -= 1000
		case r == '\t' || r == '\n' || r == '\r':
		case isDisallowedControl(r):
			score -= 2
		case !unicode.IsPrint(r):
			score -= 1000
		case isKanaOrCJKPunctuation(r):
			score += 7
		case isHanTextRune(r):
			score += 5
		case unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsPunct(r) || unicode.IsSymbol(r):
			score += 3
		}
	}
	return score
}

func convertBookmarks(bms []pdfcpu.Bookmark, pageCount int) []Outline {
	out := make([]Outline, 0, len(bms))
	for _, b := range bms {
		idx := int(model.PageIndexFromNumber(model.PageNumber(b.PageFrom)))
		if idx < 0 {
			idx = 0
		}
		if idx >= pageCount {
			idx = pageCount - 1
		}
		out = append(out, Outline{Title: b.Title, PageIdx: idx, Children: convertBookmarks(b.Kids, pageCount)})
	}
	return out
}

type charCluster struct {
	ch  ledpdf.Text
	run []rune
}

func layoutChars(chars []ledpdf.Text, pageW, pageH float64) (string, []model.Word) {
	if len(chars) == 0 {
		return "", nil
	}
	var list []charCluster
	for _, c := range chars {
		if c.S == "" {
			continue
		}
		decoded := decodePDFString(c.S)
		if decoded == "" {
			continue
		}
		list = append(list, charCluster{ch: c, run: []rune(decoded)})
	}
	if len(list) == 0 {
		return "", nil
	}
	sort.SliceStable(list, func(i, j int) bool {
		dy := list[i].ch.Y - list[j].ch.Y
		if math.Abs(dy) > math.Max(1, math.Min(list[i].ch.FontSize, list[j].ch.FontSize)*0.3) {
			return list[i].ch.Y > list[j].ch.Y
		}
		return list[i].ch.X < list[j].ch.X
	})
	var lines [][]charCluster
	for _, c := range list {
		fs := c.ch.FontSize
		if fs <= 0 {
			fs = 10
		}
		placed := false
		if len(lines) > 0 {
			line := lines[len(lines)-1]
			ref := line[0].ch
			rfs := ref.FontSize
			if rfs <= 0 {
				rfs = fs
			}
			if math.Abs(c.ch.Y-ref.Y) <= math.Max(2, math.Max(fs, rfs)*0.5) {
				lines[len(lines)-1] = append(line, c)
				placed = true
			}
		}
		if !placed {
			lines = append(lines, []charCluster{c})
		}
	}
	var b strings.Builder
	runeCount := 0
	var words []model.Word
	appendStr := func(s string) {
		b.WriteString(s)
		runeCount += utf8.RuneCountInString(s)
	}
	for li, line := range lines {
		sort.SliceStable(line, func(i, j int) bool { return line[i].ch.X < line[j].ch.X })
		if li > 0 && b.Len() > 0 {
			appendStr("\n")
		}
		var active bool
		wordStart := 0
		var wx0, wy0, wx1, wy1 float64
		prevEndX := 0.0
		hasPrev := false
		flushWord := func() {
			if !active {
				return
			}
			length := runeCount - wordStart
			if length > 0 {
				top := wy0
				if top < 0 {
					top = 0
				}
				h := wy1 - wy0
				if h <= 0 {
					h = 10
				}
				words = append(words, model.Word{
					Off: wordStart, Len: length,
					X: wx0, Y: top, W: math.Max(0, wx1-wx0), H: h,
				})
			}
			active = false
		}
		for ci, c := range line {
			fs := c.ch.FontSize
			if fs <= 0 {
				fs = 10
			}
			if c.ch.W <= 0 {
				c.ch.W = fs * 0.5 * float64(len(c.run))
			}
			isSpace := true
			for _, r := range c.run {
				if !unicode.IsSpace(r) {
					isSpace = false
					break
				}
			}
			if isSpace {
				flushWord()
				if ci > 0 && b.Len() > 0 {
					last := b.String()[b.Len()-1]
					if last != ' ' && last != '\n' {
						appendStr(" ")
					}
				}
				hasPrev = true
				prevEndX = c.ch.X + c.ch.W
				continue
			}
			gap := 0.0
			if hasPrev {
				gap = c.ch.X - prevEndX
			}
			if hasPrev && gap > math.Max(1.0, fs*0.28) {
				flushWord()
				if b.Len() > 0 {
					last := b.String()[b.Len()-1]
					if last != ' ' && last != '\n' {
						appendStr(" ")
					}
				}
			}
			charTop := pageH - (c.ch.Y + fs)
			charBottom := pageH - c.ch.Y
			if !active {
				active = true
				wordStart = runeCount
				wx0 = c.ch.X
				wx1 = c.ch.X + c.ch.W
				wy0 = charTop
				wy1 = charBottom
			} else {
				wx0 = math.Min(wx0, c.ch.X)
				wx1 = math.Max(wx1, c.ch.X+c.ch.W)
				wy0 = math.Min(wy0, charTop)
				wy1 = math.Max(wy1, charBottom)
			}
			appendStr(string(c.run))
			hasPrev = true
			prevEndX = c.ch.X + c.ch.W
		}
		flushWord()
	}
	// Clamp boxes to page bounds.
	for i := range words {
		if words[i].X < 0 {
			words[i].X = 0
		}
		if words[i].Y < 0 {
			words[i].Y = 0
		}
		if words[i].W < 0 {
			words[i].W = 0
		}
		if words[i].H < 0 {
			words[i].H = 0
		}
		if pageW > 0 && words[i].X > pageW {
			words[i].X = pageW
		}
	}
	return b.String(), words
}

// RenderJPEG renders a single page (0-based) at the requested pixel width.
func RenderJPEG(data []byte, page int, width int) ([]byte, error) {
	if width <= 0 {
		width = 1200
	}
	if width > 4000 {
		width = 4000
	}
	doc, err := fitz.NewFromMemory(data)
	if err != nil {
		return nil, fmt.Errorf("open pdf: %w", err)
	}
	defer doc.Close()
	n := doc.NumPage()
	if page < 0 || page >= n {
		return nil, fmt.Errorf("page %d out of range", page)
	}
	bound, err := doc.Bound(page)
	if err != nil {
		return nil, fmt.Errorf("page bound: %w", err)
	}
	widthPt := float64(bound.Dx())
	if widthPt <= 0 {
		widthPt = 595
	}
	dpi := float64(width) * 72.0 / widthPt
	if dpi < 18 {
		dpi = 18
	}
	if dpi > 600 {
		dpi = 600
	}
	img, err := doc.ImageDPI(page, dpi)
	if err != nil {
		return nil, fmt.Errorf("render page: %w", err)
	}
	if img.Bounds().Dx() != width && width > 0 {
		nh := int(math.Round(float64(img.Bounds().Dy()) * float64(width) / float64(img.Bounds().Dx())))
		if nh < 1 {
			nh = 1
		}
		dst := image.NewRGBA(image.Rect(0, 0, width, nh))
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), xdraw.Over, nil)
		img = dst
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
