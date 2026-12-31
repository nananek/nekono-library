package importer

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"
)

func loadGoodNotesFixture(t *testing.T, name string) *ParsedBook {
	t.Helper()
	book, err := ParseGoodNotes(context.Background(), filepath.Join("testdata", name), newMemSink())
	if err != nil {
		t.Fatalf("ParseGoodNotes(%s): %v", name, err)
	}
	return book
}

func assertApprox(t *testing.T, label string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Fatalf("%s=%v want %v (tol %v)", label, got, want, tol)
	}
}

func TestGoodNotesFixtureHighlights(t *testing.T) {
	book := loadGoodNotesFixture(t, "goodnotes-highlights.goodnotes")
	if len(book.Pages) != 1 {
		t.Fatalf("pages=%d want 1", len(book.Pages))
	}
	assertApprox(t, "width", book.Pages[0].WidthPt, 455.04, 0.01)
	assertApprox(t, "height", book.Pages[0].HeightPt, 588.45, 0.01)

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
	for _, el := range book.Elements {
		if el.Kind == "stroke" {
			strokes = append(strokes, el)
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
}

func TestGoodNotesFixtureTextboxField32(t *testing.T) {
	book := loadGoodNotesFixture(t, "goodnotes-textbox.goodnotes")
	if len(book.Pages) != 1 {
		t.Fatalf("pages=%d want 1", len(book.Pages))
	}
	assertApprox(t, "width", book.Pages[0].WidthPt, 595.276, 0.01)
	assertApprox(t, "height", book.Pages[0].HeightPt, 841.89, 0.01)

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
	wantFrame := []float64{33.47348577325994, 56.95859319513494, 525.8181818181818, 69.81818181818181}
	for i := range wantFrame {
		assertApprox(t, "frame", frame[i], wantFrame[i], 0.01)
	}
	if !strings.Contains(book.Pages[0].Text, wantText) {
		t.Fatalf("page text missing field32 text: %q", book.Pages[0].Text)
	}
}
