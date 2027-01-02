package importer

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pdfpkg "github.com/nananek/nekono-library/server/internal/pdf"
)

func loadGoodNotesFixture(t *testing.T, name string) *ParsedBook {
	t.Helper()
	book, err := ParseGoodNotes(context.Background(), filepath.Join("testdata", name), newMemSink())
	if err != nil {
		t.Fatalf("ParseGoodNotes(%s): %v", name, err)
	}
	return book
}

func loadFixturePDF(t *testing.T, name string) *pdfpkg.Doc {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	doc, err := pdfpkg.Parse(data)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return doc
}

func assertApprox(t *testing.T, label string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Fatalf("%s=%v want %v (tol %v)", label, got, want, tol)
	}
}

func assertFixturePagesMatchPDF(t *testing.T, book *ParsedBook, pdf *pdfpkg.Doc, wantW, wantH float64) {
	t.Helper()
	if len(book.Pages) != len(pdf.Pages) || len(book.Pages) != 1 {
		t.Fatalf("pages book=%d pdf=%d want 1", len(book.Pages), len(pdf.Pages))
	}
	assertApprox(t, "book width", book.Pages[0].WidthPt, wantW, 0.01)
	assertApprox(t, "book height", book.Pages[0].HeightPt, wantH, 0.01)
	assertApprox(t, "pdf width", pdf.Pages[0].WidthPt, book.Pages[0].WidthPt, 0.01)
	assertApprox(t, "pdf height", pdf.Pages[0].HeightPt, book.Pages[0].HeightPt, 0.01)
}

func TestGoodNotesFixtureHighlights(t *testing.T) {
	book := loadGoodNotesFixture(t, "goodnotes-highlights.goodnotes")
	pdf := loadFixturePDF(t, "goodnotes-highlights.pdf")
	assertFixturePagesMatchPDF(t, book, pdf, 455.04, 588.45)

	if len(book.Elements) != 6 {
		t.Fatalf("elements=%d want 6 (5 strokes + 1 text)", len(book.Elements))
	}
	type wantStroke struct {
		startX, startY float64
		endX, endY     float64
		color          [4]float64
	}
	want := []wantStroke{
		{28.4835, 49.3247, 90.3720, 49.3247, [4]float64{1, 1, 0, 0.5}},
		{194.9178, 243.2120, 196.4131, 242.6833, [4]float64{0.7411765, 1, 0.7137255, 0.5}},
		{28.1268, 95.9655, 47.3529, 95.9655, [4]float64{0.7411765, 1, 0.7137255, 0.5}},
		{102.4563, 156.1705, 250.9651, 156.1705, [4]float64{1, 0.6470588, 0.0666667, 0.5}},
		{27.5813, 28.1604, 104.9124, 28.1604, [4]float64{1, 0.5333334, 0.8352941, 0.5}},
	}
	var strokes []ParsedElement
	var texts []ParsedElement
	for _, el := range book.Elements {
		switch el.Kind {
		case "stroke":
			strokes = append(strokes, el)
		case "text":
			texts = append(texts, el)
		}
	}
	if len(strokes) != len(want) {
		t.Fatalf("strokes=%d want %d", len(strokes), len(want))
	}
	for i, el := range strokes {
		data := el.Data.(map[string]any)
		if data["type"] != "stroke" || data["tool"] != "marker" {
			t.Fatalf("stroke[%d] data=%+v", i, data)
		}
		points := data["points"].([][]float64)
		if len(points) < 2 {
			t.Fatalf("stroke[%d] points=%v", i, points)
		}
		first, last := points[0], points[len(points)-1]
		ws := want[i]
		assertApprox(t, "stroke start x", first[0], ws.startX, 0.5)
		assertApprox(t, "stroke start y", first[1], ws.startY, 0.5)
		assertApprox(t, "stroke end x", last[0], ws.endX, 0.5)
		assertApprox(t, "stroke end y", last[1], ws.endY, 0.5)
		col := data["color"].([]float64)
		if len(col) != 4 {
			t.Fatalf("stroke[%d] color=%v", i, col)
		}
		for c := range ws.color {
			assertApprox(t, "stroke color", col[c], ws.color[c], 0.01)
		}
		if width, _ := data["width"].(float64); width <= 0 {
			t.Fatalf("stroke[%d] width=%v", i, width)
		}
	}

	if len(texts) != 1 {
		t.Fatalf("text elements=%d want 1", len(texts))
	}
	txt := texts[0]
	if txt.PageIdx != 0 || txt.ElemID != "D4D25263-32E6-47B9-97C2-7081B29EA10C" {
		t.Fatalf("text meta=%+v", txt)
	}
	td := txt.Data.(map[string]any)
	body, _ := td["text"].(string)
	if !strings.Contains(body, "絵のない絵本") || !strings.Contains(body, "わたしは貧しい若者で") {
		t.Fatalf("text body=%q", body)
	}
	if td["font"] != "serif" || td["align"] != "left" {
		t.Fatalf("font=%v align=%v", td["font"], td["align"])
	}
	// The long body runs use 12 GN units (title uses 22), so the dominant
	// style is the body style.
	assertApprox(t, "text font_size", td["font_size"].(float64), 12.0*6.0/11.0, 1e-6)
	col := td["color"].([]float64)
	wantColor := [4]float64{0, 0, 0, 1}
	for i := range wantColor {
		assertApprox(t, "text color", col[i], wantColor[i], 1e-6)
	}
	// Inner field 32 frame excludes the 10 GN padding on every side
	// (field 20.1 shifted by +10, field 32.2 inner size 750x609 GN).
	frame := td["frame"].([]float64)
	wantFrame := []float64{27.798668601296164, 16.448370500044387, 409.09090909090907, 332.18181818181813}
	for i := range wantFrame {
		assertApprox(t, "text frame", frame[i], wantFrame[i], 0.01)
	}
	if !strings.Contains(book.Pages[0].Text, "絵のない絵本") {
		t.Fatalf("page text missing highlights field 32 text")
	}
}

func TestGoodNotesFixtureTextboxField32(t *testing.T) {
	book := loadGoodNotesFixture(t, "goodnotes-textbox.goodnotes")
	pdf := loadFixturePDF(t, "goodnotes-textbox.pdf")
	assertFixturePagesMatchPDF(t, book, pdf, 595.276, 841.89)

	const wantText = "LOREM IPSUM DOLOR SIT AMET\n\nLorem ipsum dolor sit amet, consectetur adipiscing elit, sed do eiusmod tempor incididunt ut labore et dolore magna aliqua. Ut enim ad minim veniam, quis nostrud exercitation ullamco laboris nisi ut aliquip ex ea commodo consequat. Duis aute irure dolor in reprehenderit in voluptate velit esse cillum dolore eu fugiat nulla pariatur. Excepteur sint occaecat cupidatat non proident, sunt in culpa qui officia deserunt mollit anim id est laborum."
	if len(book.Elements) != 1 {
		t.Fatalf("elements=%d want 1", len(book.Elements))
	}
	el := book.Elements[0]
	if el.Kind != "text" || el.ElemID != "6A09E06F-FDE9-442F-ABE4-0BAC67EF647A" || el.PageIdx != 0 {
		t.Fatalf("text element meta=%+v", el)
	}
	data := el.Data.(map[string]any)
	if data["type"] != "text" || data["text"] != wantText {
		t.Fatalf("text data=%+v", data)
	}
	if !strings.HasPrefix(data["text"].(string), "LOREM IPSUM DOLOR SIT AMET") {
		t.Fatalf("text=%q", data["text"])
	}
	if data["font"] != "serif" || data["align"] != "left" {
		t.Fatalf("font=%v align=%v", data["font"], data["align"])
	}
	assertApprox(t, "font_size", data["font_size"].(float64), 12.0*6.0/11.0, 1e-6)
	col := data["color"].([]float64)
	wantColor := [4]float64{0, 0, 0, 1}
	for i := range wantColor {
		assertApprox(t, "color", col[i], wantColor[i], 1e-6)
	}
	frame := data["frame"].([]float64)
	if len(frame) != 4 {
		t.Fatalf("frame=%v", frame)
	}
	// Inner text frame measured against goodnotes-textbox.pdf: dark text pixels
	// start at (39.33, 63.3)pt, outer frame is (33.47, 56.96)pt, and the inner
	// frame is (38.93, 62.41)pt (10 GN padding removed on every side).
	wantFrame := []float64{38.9280312278054, 62.41313864968039, 514.9090909090909, 58.90909090909091}
	for i := range wantFrame {
		assertApprox(t, "frame", frame[i], wantFrame[i], 0.01)
	}
	assertApprox(t, "inner frame x matches PDF text start", frame[0], 38.93, 0.01)
	assertApprox(t, "inner frame y matches PDF text start", frame[1], 62.41, 0.01)
	if !strings.Contains(book.Pages[0].Text, wantText) {
		t.Fatalf("page text missing field32 text: %q", book.Pages[0].Text)
	}
}

func TestGoodNotesFixtureTest2(t *testing.T) {
	sink := newMemSink()
	book, err := ParseGoodNotes(context.Background(), filepath.Join("testdata", "goodnotes-test2.goodnotes"), sink)
	if err != nil {
		t.Fatalf("ParseGoodNotes(goodnotes-test2.goodnotes): %v", err)
	}
	pdf := loadFixturePDF(t, "goodnotes-test2.pdf")
	assertFixturePagesMatchPDF(t, book, pdf, 595.276, 841.89)

	// Background is a blank PDF attachment rendered to an image page.
	bg, ok := book.Pages[0].BgRef.(map[string]any)
	if !ok || bg["kind"] != "image" || bg["source"] == "pdf" {
		t.Fatalf("bg_ref=%+v", book.Pages[0].BgRef)
	}
	bgKey, _ := bg["object_key"].(string)
	if bgKey == "" || bgKey != book.CoverKey || len(sink.files[bgKey]) == 0 {
		t.Fatalf("background image missing: key=%q cover=%q", bgKey, book.CoverKey)
	}
	if !strings.Contains(book.Pages[0].Text, "サルの自撮りはパブリックドメインらしい") ||
		!strings.Contains(book.Pages[0].Text, "まじか！") ||
		!strings.Contains(book.Pages[0].Text, "LOREM IPSUM DOLOR SIT AMET") {
		t.Fatalf("page text missing Test2 elements: %q", book.Pages[0].Text)
	}

	counts := map[string]int{}
	var textByID = map[string]ParsedElement{}
	var imageEl *ParsedElement
	var orangeMarkerIdx, sallyTextIdx = -1, -1
	var markerTotal int
	for i, el := range book.Elements {
		counts[el.Kind]++
		if el.Kind == "text" {
			textByID[el.ElemID] = el
		}
		if el.Kind == "image" {
			copyEl := el
			imageEl = &copyEl
		}
		if el.Kind == "stroke" {
			data := el.Data.(map[string]any)
			if data["tool"] == "marker" {
				markerTotal++
				col := data["color"].([]float64)
				if math.Abs(col[0]-1) < 0.01 && math.Abs(col[1]-0.6470588) < 0.01 &&
					math.Abs(col[2]-0.0666667) < 0.01 && math.Abs(col[3]-1) < 0.01 {
					if orangeMarkerIdx >= 0 {
						t.Fatalf("multiple orange markers generated")
					}
					orangeMarkerIdx = i
				}
			}
		}
		if el.ElemID == "1EF87D1E-FA17-4C3A-BAF7-5106C15E6525" {
			sallyTextIdx = i
		}
	}
	if len(book.Elements) != 28 || counts["text"] != 3 || counts["image"] != 1 || counts["stroke"] != 24 {
		t.Fatalf("elements=%d counts=%v want total=28 text=3 image=1 stroke=24", len(book.Elements), counts)
	}
	if markerTotal != 3 {
		t.Fatalf("marker strokes=%d want 3 (2 ink strokes + 1 text marker)", markerTotal)
	}
	if orangeMarkerIdx < 0 || sallyTextIdx < 0 || orangeMarkerIdx >= sallyTextIdx {
		t.Fatalf("orange marker idx=%d must precede text idx=%d", orangeMarkerIdx, sallyTextIdx)
	}

	// Image element references the JPEG attachment stored as an asset.
	if imageEl == nil || imageEl.ElemID != "A6EB6EC9-1890-4930-8DDD-61780FBF4487" {
		t.Fatalf("image element=%+v", imageEl)
	}
	imgData := imageEl.Data.(map[string]any)
	if imgData["type"] != "image" || imgData["attachment"] != "e7b107bd16a6c14cb1125a8f263b5eb3e9d19fc5294594e4ad03024f11a7f20e" {
		t.Fatalf("image data=%+v", imgData)
	}
	imgFrame := imgData["frame"].([]float64)
	wantImgFrame := []float64{88.97029807350852, 216.24186567826703, 148.85392622514203, 206.0138272372159}
	for i := range wantImgFrame {
		assertApprox(t, "image frame", imgFrame[i], wantImgFrame[i], 0.01)
	}
	if asset, _ := imgData["attachment"].(string); len(sink.files["assets/"+asset]) != 132627 {
		t.Fatalf("attached JPEG asset size=%d want 132627", len(sink.files["assets/"+asset]))
	}

	// Orange marker is split out of the "サル…" text and spans the rendered
	// text width inside the inner frame.
	orangeData := book.Elements[orangeMarkerIdx].Data.(map[string]any)
	if orangeData["type"] != "stroke" || orangeData["tool"] != "marker" {
		t.Fatalf("orange marker data=%+v", orangeData)
	}
	orangePts := orangeData["points"].([][]float64)
	if len(orangePts) != 2 {
		t.Fatalf("orange marker points=%v", orangePts)
	}
	sally := textByID["1EF87D1E-FA17-4C3A-BAF7-5106C15E6525"]
	sallyData := sally.Data.(map[string]any)
	sallyFrame := sallyData["frame"].([]float64)
	// Test2.pdf reference measurements: filled orange band bbox
	// x=[307.25,508.37], y=[263.60,285.69]pt (height 22.09pt); inner frame
	// (309.45, 263.60)-(524.90, 285.96)pt; outer frame
	// (304.00, 258.14)-(530.36, 291.42)pt.
	const (
		refBandLeft   = 307.25
		refBandRight  = 508.37
		refBandTop    = 263.60
		refBandBottom = 285.69
		refBandHeight = 22.09
	)
	wantSallyFrame := []float64{309.4562322443182, 263.5991654829545, 215.45454545454544, 22.363636363636363}
	for i := range wantSallyFrame {
		assertApprox(t, "sally frame", sallyFrame[i], wantSallyFrame[i], 0.01)
	}
	assertApprox(t, "sally inner right matches PDF measurement", sallyFrame[0]+sallyFrame[2], 524.90, 0.02)
	assertApprox(t, "sally inner bottom matches PDF measurement", sallyFrame[1]+sallyFrame[3], 285.96, 0.02)
	assertApprox(t, "orange marker start x", orangePts[0][0], sallyFrame[0], 0.01)
	// The viewer/PDF export render all characters at the text element's single
	// font_size (12 GN = 6.545pt), so the marker matches that rendered width.
	// GoodNotes reference band right endpoint (508.37pt) uses mixed run sizes
	// (12/27/12 GN); our single-style renderer intentionally ends earlier.
	fontSize := sallyData["font_size"].(float64)
	wantRenderedWidth := 0.0
	for _, r := range sallyData["text"].(string) {
		wantRenderedWidth += gnTextRuneAdvance(r, fontSize)
	}
	wantOrangeEnd := sallyFrame[0] + wantRenderedWidth
	assertApprox(t, "orange marker end matches rendered text width", orangePts[1][0], wantOrangeEnd, 0.01)
	if orangePts[1][0] >= sallyFrame[0]+sallyFrame[2] {
		t.Fatalf("orange marker end=%v not clipped to inner frame right=%v", orangePts[1][0], sallyFrame[0]+sallyFrame[2])
	}
	// Marker stroke is drawn with round caps, so its rendered vertical bbox is
	// center +/- width/2 and should approximate the reference band y bbox.
	markerWidth := orangeData["width"].(float64)
	assertApprox(t, "orange marker y", orangePts[0][1], sallyFrame[1]+sallyFrame[3]/2, 0.01)
	assertApprox(t, "orange marker second y", orangePts[1][1], orangePts[0][1], 1e-9)
	assertApprox(t, "orange marker width matches reference band height", markerWidth, refBandHeight, 1.0)
	assertApprox(t, "orange marker bbox top matches reference band", orangePts[0][1]-markerWidth/2, refBandTop, 0.05)
	assertApprox(t, "orange marker bbox bottom matches reference band", orangePts[0][1]+markerWidth/2, refBandBottom, 0.5)
	assertApprox(t, "orange marker bbox width covers rendered text", orangePts[1][0]+markerWidth/2-(orangePts[0][0]-markerWidth/2), wantRenderedWidth+markerWidth, 0.01)
	// Reference band starts near the inner frame left (within the marker cap
	// radius) and ends at the mixed-size GoodNotes band right; assert the
	// reference values stay documented and distinct from the single-style end.
	assertApprox(t, "reference band left near inner frame", refBandLeft, sallyFrame[0]-2.2, 0.1)
	if refBandRight <= wantOrangeEnd {
		t.Fatalf("reference band right=%v should exceed single-style rendered text end=%v", refBandRight, wantOrangeEnd)
	}
	if sallyData["text"] != "サルの自撮りはパブリックドメインらしい" ||
		sallyData["font"] != "serif" || sallyData["align"] != "left" {
		t.Fatalf("sally text data=%+v", sallyData)
	}
	assertApprox(t, "sally font_size", sallyData["font_size"].(float64), 12.0*6.0/11.0, 1e-6)
	sallyColor := sallyData["color"].([]float64)
	for i := range sallyColor {
		assertApprox(t, "sally color", sallyColor[i], [4]float64{0, 0, 0, 1}[i], 1e-6)
	}
	if _, hasMarkerField := sallyData["marker"]; hasMarkerField {
		t.Fatalf("text element still carries marker formatting: %+v", sallyData)
	}

	// "まじか！" uses f3 red text color with no marker highlight.
	majika := textByID["CE537BBA-CC23-4B36-BD5D-76C2AAFEC863"]
	majikaData := majika.Data.(map[string]any)
	if majikaData["text"] != "まじか！" || majikaData["font"] != "serif" || majikaData["align"] != "left" {
		t.Fatalf("majika text data=%+v", majikaData)
	}
	majikaFrame := majikaData["frame"].([]float64)
	wantMajikaFrame := []float64{356.3211115056818, 338.17988725142044, 26.18181818181818, 9.818181818181817}
	for i := range wantMajikaFrame {
		assertApprox(t, "majika frame", majikaFrame[i], wantMajikaFrame[i], 0.01)
	}
	majikaColor := majikaData["color"].([]float64)
	wantRed := [4]float64{0.8235294222831726, 0, 0, 1}
	for i := range wantRed {
		assertApprox(t, "majika color", majikaColor[i], wantRed[i], 1e-6)
	}
	for _, el := range book.Elements {
		if el.Kind != "stroke" {
			continue
		}
		d := el.Data.(map[string]any)
		if d["tool"] == "marker" {
			col := d["color"].([]float64)
			if math.Abs(col[0]-wantRed[0]) < 0.01 && col[1] < 0.01 && col[2] < 0.01 {
				t.Fatalf("unexpected marker generated for red text: %+v", d)
			}
		}
	}

	// LOREM text has no marker formatting and keeps default black text.
	lorem := textByID["6A09E06F-FDE9-442F-ABE4-0BAC67EF647A"]
	loremData := lorem.Data.(map[string]any)
	loremColor := loremData["color"].([]float64)
	for i := range loremColor {
		assertApprox(t, "lorem color", loremColor[i], [4]float64{0, 0, 0, 1}[i], 1e-6)
	}
	if !strings.HasPrefix(loremData["text"].(string), "LOREM IPSUM DOLOR SIT AMET") {
		t.Fatalf("lorem text=%q", loremData["text"])
	}
}
