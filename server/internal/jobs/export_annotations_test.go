package jobs

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"math"
	"strings"
	"testing"
	"testing/fstest"

	fitz "github.com/gen2brain/go-fitz"

	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/storage"
)

func solidPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func rasterizeAtDPI(t *testing.T, pdfData []byte, page int, dpi float64) *image.RGBA {
	t.Helper()
	doc, err := fitz.NewFromMemory(pdfData)
	if err != nil {
		t.Fatalf("open pdf: %v", err)
	}
	defer doc.Close()
	img, err := doc.ImageDPI(page, dpi)
	if err != nil {
		t.Fatalf("render page %d: %v", page, err)
	}
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			out.Set(x, y, img.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return out
}

func rgbAt(img *image.RGBA, x, y int) (int, int, int) {
	r, g, b, _ := img.At(x, y).RGBA()
	return int(r >> 8), int(g >> 8), int(b >> 8)
}

func TestExportAnnotatedPDFCompositesElements(t *testing.T) {
	if _, _, err := defaultFontLoader().load("sans"); err != nil {
		t.Skipf("embedded test fonts unavailable: %v", err)
	}
	if _, _, err := defaultFontLoader().load("serif"); err != nil {
		t.Skipf("embedded test fonts unavailable: %v", err)
	}
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	bg := solidPNG(t, 200, 300, color.RGBA{240, 235, 225, 255})
	putBlob(t, st, "assets/bg", bg)
	attachment := solidPNG(t, 12, 12, color.RGBA{220, 40, 40, 255})
	putBlob(t, st, "assets/"+strings.Repeat("a", 64), attachment)

	elem := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	elems := []json.RawMessage{
		elem(map[string]any{
			"id": "11111111-1111-4111-8111-111111111111", "type": "stroke", "tool": "pen",
			"color": []float64{0.1, 0.2, 0.8, 1}, "width": 6.0,
			"points": [][]float64{{30, 40, 1}, {170, 40, 1}},
		}),
		elem(map[string]any{
			"id": "22222222-2222-4222-8222-222222222222", "type": "stroke", "tool": "marker",
			"color": []float64{1, 0.9, 0.2, 0.5}, "width": 10.0,
			"points": [][]float64{{30, 90, 1}, {170, 90, 1}},
		}),
		elem(map[string]any{
			"id": "33333333-3333-4333-8333-333333333333", "type": "text",
			"frame": []float64{20, 120, 160, 40}, "text": "注釈テスト",
			"font": "serif", "font_size": 18.0,
			"color": []float64{0.6, 0.1, 0.1, 1}, "align": "left",
		}),
		elem(map[string]any{
			"id": "44444444-4444-4444-8444-444444444444", "type": "image",
			"attachment": strings.Repeat("a", 64), "frame": []float64{150, 210, 30, 30},
		}),
	}
	pages := []pageForExport{{
		Idx: 0, WidthPt: 200, HeightPt: 300,
		BgRef:    map[string]any{"kind": "image", "object_key": "assets/bg"},
		Elements: elems,
	}}
	outlines := []model.OutlineNode{{ID: "n1", Title: "注釈ページ", PageIdx: 0}}
	r := &exportRunner{blobs: st, cacheDir: t.TempDir()}
	key, err := r.run(ctx, "job-annotated", "book-annotated", "goodnotes", pages, outlines)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	pdfData := readExport(t, st, key)
	// pdfcpu rewrites the dictionaries into compressed object streams, so the
	// embedded font is visible as a Flate stream with /Length1 and the PDF size
	// grows by the font data.
	if !bytes.Contains(pdfData, []byte("/Length1")) || len(pdfData) < 1_000_000 {
		t.Fatalf("embedded font stream missing from PDF (len=%d)", len(pdfData))
	}
	doc, err := fitz.NewFromMemory(pdfData)
	if err != nil {
		t.Fatalf("open generated pdf: %v", err)
	}
	defer doc.Close()
	if doc.NumPage() != 1 {
		t.Fatalf("pages=%d", doc.NumPage())
	}
	text, err := doc.Text(0)
	if err != nil {
		t.Fatalf("extract text: %v", err)
	}
	if !strings.Contains(strings.ReplaceAll(text, " ", ""), "注釈テスト") {
		t.Fatalf("extracted text=%q", text)
	}

	const dpi = 144.0
	img := rasterizeAtDPI(t, pdfData, 0, dpi)
	if img.Bounds().Dx() != 400 || img.Bounds().Dy() != 600 {
		t.Fatalf("raster size=%v", img.Bounds())
	}
	sx := func(pt float64) int { return int(math.Round(pt * dpi / 72)) }

	// Background is preserved outside annotations.
	br, bgc, bb := rgbAt(img, sx(100), sx(250))
	if math.Abs(float64(br-240)) > 4 || math.Abs(float64(bgc-235)) > 4 || math.Abs(float64(bb-225)) > 4 {
		t.Fatalf("background pixel=(%d,%d,%d)", br, bgc, bb)
	}
	// Pen stroke at expected position is blue-ish.
	pr, pg, pb := rgbAt(img, sx(100), sx(40))
	if !(pb > pr+60 && pb > pg+40) {
		t.Fatalf("pen pixel=(%d,%d,%d) want blue", pr, pg, pb)
	}
	// Marker is translucent yellow over the beige background: blue drops but
	// red/green stay high.
	mr, mg, mb := rgbAt(img, sx(100), sx(90))
	if !(mr > 225 && mg > 215 && mb < 180) {
		t.Fatalf("marker pixel=(%d,%d,%d)", mr, mg, mb)
	}
	// Text region has dark red glyph pixels.
	dark := 0
	for y := sx(120); y < sx(160); y++ {
		for x := sx(20); x < sx(180); x++ {
			r, g, b := rgbAt(img, x, y)
			if r < 210 && g < 150 && b < 150 {
				dark++
			}
		}
	}
	if dark < 80 {
		t.Fatalf("text glyph pixels=%d want >= 80", dark)
	}
	// Image annotation is drawn in its frame.
	ir, ig, ib := rgbAt(img, sx(165), sx(225))
	if !(ir > 180 && ig < 100 && ib < 100) {
		t.Fatalf("image annotation pixel=(%d,%d,%d) want red", ir, ig, ib)
	}
}

func halfPNG(t *testing.T, w, h int, top, bottom color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		c := top
		if y >= h/2 {
			c = bottom
		}
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExportAnnotationCoordinateOrientation(t *testing.T) {
	if _, _, err := defaultFontLoader().load("sans"); err != nil {
		t.Skipf("embedded test fonts unavailable: %v", err)
	}
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bg := halfPNG(t, 200, 300, color.RGBA{235, 210, 190, 255}, color.RGBA{190, 220, 235, 255})
	putBlob(t, st, "assets/orient-bg", bg)
	magenta := solidPNG(t, 12, 12, color.RGBA{220, 50, 200, 255})
	cyan := solidPNG(t, 12, 12, color.RGBA{40, 190, 210, 255})
	putBlob(t, st, "assets/"+strings.Repeat("b", 64), magenta)
	putBlob(t, st, "assets/"+strings.Repeat("c", 64), cyan)

	elem := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	elems := []json.RawMessage{
		elem(map[string]any{
			"id": "11111111-1111-4111-8111-111111111111", "type": "stroke", "tool": "pen",
			"color": []float64{0.1, 0.2, 0.9, 1}, "width": 4.0,
			"points": [][]float64{{20, 70, 1}, {180, 70, 1}},
		}),
		elem(map[string]any{
			"id": "22222222-2222-4222-8222-222222222222", "type": "stroke", "tool": "pen",
			"color": []float64{0.9, 0.1, 0.1, 1}, "width": 4.0,
			"points": [][]float64{{20, 200, 1}, {180, 200, 1}},
		}),
		elem(map[string]any{
			"id": "33333333-3333-4333-8333-333333333333", "type": "text",
			"frame": []float64{20, 20, 160, 25}, "text": "上部TOP",
			"font": "sans", "font_size": 16.0,
			"color": []float64{0, 0, 0, 1}, "align": "left",
		}),
		elem(map[string]any{
			"id": "44444444-4444-4444-8444-444444444444", "type": "text",
			"frame": []float64{20, 245, 160, 25}, "text": "下部BOTTOM",
			"font": "sans", "font_size": 16.0,
			"color": []float64{0.05, 0.45, 0.1, 1}, "align": "left",
		}),
		elem(map[string]any{
			"id": "55555555-5555-4555-8555-555555555555", "type": "image",
			"attachment": strings.Repeat("b", 64), "frame": []float64{165, 85, 18, 18},
		}),
		elem(map[string]any{
			"id": "66666666-6666-4666-8666-666666666666", "type": "image",
			"attachment": strings.Repeat("c", 64), "frame": []float64{165, 210, 18, 18},
		}),
	}
	r := &exportRunner{blobs: st, cacheDir: t.TempDir()}
	key, err := r.run(context.Background(), "job-orient", "book-orient", "goodnotes", []pageForExport{{
		Idx: 0, WidthPt: 200, HeightPt: 300,
		BgRef:    map[string]any{"kind": "image", "object_key": "assets/orient-bg"},
		Elements: elems,
	}}, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	img := rasterizeAtDPI(t, readExport(t, st, key), 0, 144)
	sx := func(pt float64) int { return int(math.Round(pt * 2)) }

	// Background image must stay upright: top half is warm, bottom half cool.
	tr, tg, tb := rgbAt(img, sx(100), sx(30))
	if math.Abs(float64(tr-235)) > 4 || math.Abs(float64(tg-210)) > 4 || math.Abs(float64(tb-190)) > 4 {
		t.Fatalf("background top=(%d,%d,%d) want warm half", tr, tg, tb)
	}
	br, bgc, bb := rgbAt(img, sx(100), sx(280))
	if math.Abs(float64(br-190)) > 4 || math.Abs(float64(bgc-220)) > 4 || math.Abs(float64(bb-235)) > 4 {
		t.Fatalf("background bottom=(%d,%d,%d) want cool half", br, bgc, bb)
	}

	// Top blue stroke at y=70pt, bottom red stroke at y=200pt.
	pr, pg, pb := rgbAt(img, sx(100), sx(70))
	if !(pb > pr+60 && pb > pg+50) {
		t.Fatalf("top stroke pixel=(%d,%d,%d) want blue", pr, pg, pb)
	}
	mr, mg, mb := rgbAt(img, sx(100), sx(200))
	if !(mr > mg+60 && mr > mb+60) {
		t.Fatalf("bottom stroke pixel=(%d,%d,%d) want red", mr, mg, mb)
	}
	// The mirrored positions must not carry the other stroke color.
	if r, g, b := rgbAt(img, sx(100), sx(230)); b > r+60 && b > g+50 {
		t.Fatalf("bottom mirror has blue stroke pixel=(%d,%d,%d)", r, g, b)
	}

	// Top text is black, bottom text is green, each inside its own frame.
	countColors := func(y0, y1 float64) (black, green int) {
		for y := sx(y0); y < sx(y1); y++ {
			for x := sx(20); x < sx(180); x++ {
				r, g, b := rgbAt(img, x, y)
				if r < 60 && g < 60 && b < 60 {
					black++
				}
				if g > r+35 && g > b+35 {
					green++
				}
			}
		}
		return
	}
	topBlack, topGreen := countColors(20, 45)
	if topBlack < 40 || topGreen > 2 {
		t.Fatalf("top text frame black=%d green=%d", topBlack, topGreen)
	}
	bottomBlack, bottomGreen := countColors(245, 270)
	if bottomGreen < 40 || bottomBlack > 2 {
		t.Fatalf("bottom text frame black=%d green=%d", bottomBlack, bottomGreen)
	}

	// Images: magenta near the top, cyan near the bottom.
	ir, ig, ib := rgbAt(img, sx(174), sx(94))
	if !(ir > 180 && ib > 150 && ig < 110) {
		t.Fatalf("top image pixel=(%d,%d,%d) want magenta", ir, ig, ib)
	}
	cr, cg, cb := rgbAt(img, sx(174), sx(219))
	if !(cg > 150 && cb > 150 && cr < 110) {
		t.Fatalf("bottom image pixel=(%d,%d,%d) want cyan", cr, cg, cb)
	}
}

func TestExportPage33KnownFrameStaysNearTop(t *testing.T) {
	if _, _, err := defaultFontLoader().load("serif"); err != nil {
		t.Skipf("embedded test fonts unavailable: %v", err)
	}
	bg := solidPNG(t, 595, 842, color.RGBA{255, 255, 255, 255})
	out, err := buildImagePDF([]imagePage{{
		Data: bg, WidthPt: 595, HeightPt: 842,
		Elements: []exportElement{{
			Type: "text", Frame: [4]float64{203.35, 237.30, 69.82, 20.73},
			Text: "真実発見と人権保障", Font: "serif", FontSize: 6.545,
			Color: [4]float64{0, 0, 0, 1}, Align: "left",
		}},
	}})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	img := rasterizeAtDPI(t, out, 0, 144)
	sx := func(pt float64) int { return int(math.Round(pt * 2)) }
	countDark := func(x0, y0, x1, y1 float64) int {
		n := 0
		for y := sx(y0); y < sx(y1); y++ {
			for x := sx(x0); x < sx(x1); x++ {
				if y < 0 || y >= img.Bounds().Dy() || x < 0 || x >= img.Bounds().Dx() {
					continue
				}
				r, g, b := rgbAt(img, x, y)
				if r < 160 && g < 160 && b < 160 {
					n++
				}
			}
		}
		return n
	}
	topInk := countDark(202, 236, 275, 260)
	// Mirrored around the vertical center: frame y=842-(237.30+20.73)=583.97.
	mirroredInk := countDark(202, 583, 275, 606)
	if topInk < 60 {
		t.Fatalf("known frame top ink=%d want >= 60", topInk)
	}
	if mirroredInk > 2 {
		t.Fatalf("known frame ink appears at mirrored bottom location: %d pixels", mirroredInk)
	}
}

func TestExportAnnotatedPDFWebPImagePreservesTransparency(t *testing.T) {
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// 16x12 lossless WebP: left half opaque magenta, right half transparent.
	webpData, err := base64.StdEncoding.DecodeString("UklGRiYAAABXRUJQVlA4TBoAAAAvD8ACEA8wKMM9tPMf8BALJvOX7g0hov+RCw==")
	if err != nil {
		t.Fatal(err)
	}
	bg := solidPNG(t, 100, 80, color.RGBA{240, 235, 225, 255})
	putBlob(t, st, "assets/webp-bg", bg)
	putBlob(t, st, "assets/"+strings.Repeat("d", 64), webpData)
	r := &exportRunner{blobs: st, cacheDir: t.TempDir()}
	key, err := r.run(context.Background(), "job-webp", "book-webp", "goodnotes", []pageForExport{{
		Idx: 0, WidthPt: 100, HeightPt: 80,
		BgRef: map[string]any{"kind": "image", "object_key": "assets/webp-bg"},
		Elements: []json.RawMessage{json.RawMessage(`{
			"id":"77777777-7777-4777-8777-777777777777","type":"image",
			"attachment":"` + strings.Repeat("d", 64) + `","frame":[20,20,48,36]
		}`)},
	}}, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	img := rasterizeAtDPI(t, readExport(t, st, key), 0, 144)
	sx := func(pt float64) int { return int(math.Round(pt * 2)) }
	// Left half of the WebP image is opaque magenta.
	r0, g0, b0 := rgbAt(img, sx(28), sx(30))
	if !(r0 > 180 && b0 > 140 && g0 < 120) {
		t.Fatalf("opaque WebP pixel=(%d,%d,%d) want magenta", r0, g0, b0)
	}
	// Right half is transparent, so the beige page background shows through.
	r1, g1, b1 := rgbAt(img, sx(56), sx(30))
	if math.Abs(float64(r1-240)) > 4 || math.Abs(float64(g1-235)) > 4 || math.Abs(float64(b1-225)) > 4 {
		t.Fatalf("transparent WebP pixel=(%d,%d,%d) want background beige", r1, g1, b1)
	}
}

func TestExportMissingFontFailsOnlyWhenTextNeeded(t *testing.T) {
	emptyLoader := &fontLoader{fsys: fstest.MapFS{}, dirs: []string{t.TempDir()}}
	bg := solidPNG(t, 20, 20, color.RGBA{255, 255, 255, 255})
	strokePage := imagePage{
		Data: bg, WidthPt: 50, HeightPt: 50,
		Elements: []exportElement{{
			Type: "stroke", Tool: "pen", Color: [4]float64{0, 0, 0, 1}, Width: 2,
			Points: [][]float64{{5, 5, 1}, {20, 20, 1}},
		}},
	}
	if _, err := buildPDF([]imagePage{strokePage}, emptyLoader); err != nil {
		t.Fatalf("stroke-only export should not need fonts: %v", err)
	}
	textPage := imagePage{
		Data: bg, WidthPt: 50, HeightPt: 50,
		Elements: []exportElement{{
			Type: "text", Frame: [4]float64{2, 2, 40, 12}, Text: "あ",
			Font: "sans", FontSize: 10, Color: [4]float64{0, 0, 0, 1},
		}},
	}
	if _, err := buildPDF([]imagePage{textPage}, emptyLoader); err == nil || !strings.Contains(err.Error(), "font_missing") {
		t.Fatalf("text export without fonts err=%v want font_missing", err)
	}
}
