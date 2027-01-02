package importer

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"testing"
)

func f32TestLZ4Literals(raw []byte) []byte {
	var out []byte
	n := len(raw)
	if n < 15 {
		out = append(out, byte(n<<4))
	} else {
		out = append(out, 0xF0)
		rem := n - 15
		for rem >= 255 {
			out = append(out, 255)
			rem -= 255
		}
		out = append(out, byte(rem))
	}
	return append(out, raw...)
}

func f32TestTextBlob(raw []byte) []byte {
	cs := f32TestLZ4Literals(raw)
	blob := make([]byte, 12+len(cs)+4)
	copy(blob, "bv41")
	binary.LittleEndian.PutUint32(blob[4:8], uint32(len(raw)))
	binary.LittleEndian.PutUint32(blob[8:12], uint32(len(cs)))
	copy(blob[12:], cs)
	copy(blob[12+len(cs):], "bv4$")
	return blob
}

func f32TestRunRecord(text string, fontSize float32, font string) []byte {
	style := append(pbFieldBytes(30, []byte(font)), pbFieldFixed32(40, fontSize)...)
	run := append(pbFieldBytes(1, []byte(text)), pbFieldBytes(2, style)...)
	return pbFieldBytes(1, run)
}

func f32TestTextField(rawRuns []byte) []byte {
	blob := f32TestTextBlob(rawRuns)
	return pbFieldBytes(1, pbFieldBytes(2, blob))
}

func f32TestWrapper(textField []byte, outerW, innerW, innerH float32, insets [4]float32) []byte {
	posSub := append(pbFieldFixed32(1, 10), pbFieldFixed32(2, 10)...)
	f20 := pbFieldBytes(20, pbFieldBytes(1, posSub))
	sizeSub := append(pbFieldFixed32(1, outerW), pbFieldFixed32(2, 32)...)
	f21 := pbFieldBytes(21, pbFieldBytes(2, sizeSub))
	inner := append(pbFieldFixed32(1, innerW), pbFieldFixed32(2, innerH)...)
	f32 := pbFieldBytes(2, inner)
	var insetBytes []byte
	for i := range insets {
		insetBytes = append(insetBytes, pbFieldFixed32(i+1, insets[i])...)
	}
	f32 = append(f32, pbFieldBytes(10, insetBytes)...)
	if textField != nil {
		f32 = append(f32, textField...)
	}
	wrapper := pbFieldBytes(1, []byte("6A09E06F-FDE9-442F-ABE4-0BAC67EF647A"))
	wrapper = append(wrapper, f20...)
	wrapper = append(wrapper, f21...)
	wrapper = append(wrapper, pbFieldBytes(32, f32)...)
	return wrapper
}

func f32TestNotes(wrapper []byte) []byte {
	const id = "6A09E06F-FDE9-442F-ABE4-0BAC67EF647A"
	ver := append(pbFieldBytes(1, []byte(id)), pbFieldBytes(2, pbFieldVarint(1, 1))...)
	return pbDelimited(ver, pbFieldBytes(21, wrapper))
}

func TestGoodNotesField32MixedRunStyleSelection(t *testing.T) {
	raw := append(
		f32TestRunRecord("HEAD", 22, "Hiragino Mincho ProN"),
		f32TestRunRecord("body text is much longer", 12, "Hiragino Mincho ProN")...,
	)
	text, style, ok := parseGNTextRuns(raw)
	if !ok {
		t.Fatal("mixed runs rejected")
	}
	if text != "HEADbody text is much longer" {
		t.Fatalf("text=%q", text)
	}
	if style.fontName != "Hiragino Mincho ProN" || !style.hasFontSize || style.fontSize != 12 {
		t.Fatalf("dominant style=%+v", style)
	}

	tie := append(
		f32TestRunRecord("AAAA", 22, "Helvetica"),
		f32TestRunRecord("BBBB", 12, "Helvetica")...,
	)
	_, style, ok = parseGNTextRuns(tie)
	if !ok || style.fontSize != 22 {
		t.Fatalf("tie style=%+v ok=%v", style, ok)
	}
}

func TestGoodNotesField32LimitsAndValidation(t *testing.T) {
	validRuns := f32TestRunRecord("A", 12, "Helvetica")
	textField := f32TestTextField(validRuns)
	validWrapper := f32TestWrapper(textField, 120, 100, 100, [4]float32{10, 10, 10, 10})
	sub, err := parsePBFields(validWrapper)
	if err != nil {
		t.Fatal(err)
	}

	data, text, status := parseGNTextField32WithBudget(sub, newGNTextField32Budget())
	if status != gnTextField32OK || text != "A" {
		t.Fatalf("valid status=%v text=%q data=%+v", status, text, data)
	}
	if data["align"] != "left" || data["color"].([]float64)[0] != 0 {
		t.Fatalf("default style=%+v", data)
	}

	limited := &gnTextField32Budget{expanded: zipReadBudget{limit: 1}}
	if _, _, status := parseGNTextField32WithBudget(sub, limited); status != gnTextField32Limit {
		t.Fatalf("expanded budget status=%v want limit", status)
	}
	countLimited := newGNTextField32Budget()
	countLimited.elements = maxGNTextField32Elements
	if _, _, status := parseGNTextField32WithBudget(sub, countLimited); status != gnTextField32Limit {
		t.Fatalf("element budget status=%v want limit", status)
	}

	notes := f32TestNotes(validWrapper)
	elems, texts, warnings := parseGNNotesWithBudget(notes, 0, func(string) (string, bool) { return "", false }, limited)
	if len(elems) != 0 || len(texts) != 0 {
		t.Fatalf("budget-limited elems=%+v texts=%v", elems, texts)
	}
	if len(warnings) == 0 || !strings.Contains(warnings[0], "field 32") {
		t.Fatalf("warnings=%v", warnings)
	}

	// Non-finite geometry and font sizes must be rejected before producing data.
	inf := float32(math.Inf(1))
	infWrapper := f32TestWrapper(textField, inf, 100, 100, [4]float32{10, 10, 10, 10})
	infSub, err := parsePBFields(infWrapper)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, status := parseGNTextField32WithBudget(infSub, newGNTextField32Budget()); status == gnTextField32OK {
		t.Fatal("infinite outer width accepted")
	}
	badSizeRuns := f32TestRunRecord("A", inf, "Helvetica")
	if _, _, ok := parseGNTextRuns(badSizeRuns); ok {
		t.Fatal("infinite font size accepted")
	}

	// The text frame is the inner text box: field 20.1 shifted by left/top
	// insets with field 32.2 inner dimensions, excluding all padding.
	validFrame := data["frame"].([]float64)
	assertApprox(t, "inner frame x", validFrame[0], (10.0+10.0)*6.0/11.0, 1e-6)
	assertApprox(t, "inner frame y", validFrame[1], (10.0+10.0)*6.0/11.0, 1e-6)
	assertApprox(t, "inner frame width", validFrame[2], 100.0*6.0/11.0, 1e-6)
	assertApprox(t, "inner frame height", validFrame[3], 100.0*6.0/11.0, 1e-6)

	// Asymmetric insets only shift x/y by left/top; inner width/height stay
	// field 32.2 values.
	insetWrapper := f32TestWrapper(textField, 120, 100, 100, [4]float32{10, 5, 10, 0})
	insetSub, err := parsePBFields(insetWrapper)
	if err != nil {
		t.Fatal(err)
	}
	insetData, _, status := parseGNTextField32WithBudget(insetSub, newGNTextField32Budget())
	if status != gnTextField32OK {
		t.Fatalf("inset status=%v", status)
	}
	insetFrame := insetData["frame"].([]float64)
	assertApprox(t, "asymmetric inset x", insetFrame[0], (10.0+10.0)*6.0/11.0, 1e-6)
	assertApprox(t, "asymmetric inset y", insetFrame[1], (10.0+5.0)*6.0/11.0, 1e-6)
	assertApprox(t, "asymmetric inset width", insetFrame[2], 100.0*6.0/11.0, 1e-6)
	assertApprox(t, "asymmetric inset height", insetFrame[3], 100.0*6.0/11.0, 0.01)
}

func TestGoodNotesField32InsetsValidation(t *testing.T) {
	textField := f32TestTextField(f32TestRunRecord("A", 12, "Helvetica"))
	parseWrapper := func(t *testing.T, wrapper []byte) (map[string]any, gnTextField32Status) {
		t.Helper()
		sub, err := parsePBFields(wrapper)
		if err != nil {
			t.Fatal(err)
		}
		data, _, status := parseGNTextField32WithBudget(sub, newGNTextField32Budget())
		return data, status
	}

	// Missing field 32.10: zero insets, inner size used directly.
	posSub := append(pbFieldFixed32(1, 10), pbFieldFixed32(2, 10)...)
	sizeSub := append(pbFieldFixed32(1, 120), pbFieldFixed32(2, 32)...)
	inner := append(pbFieldFixed32(1, 100), pbFieldFixed32(2, 80)...)
	wrapper := pbFieldBytes(1, []byte("6A09E06F-FDE9-442F-ABE4-0BAC67EF647A"))
	wrapper = append(wrapper, pbFieldBytes(20, pbFieldBytes(1, posSub))...)
	wrapper = append(wrapper, pbFieldBytes(21, pbFieldBytes(2, sizeSub))...)
	wrapper = append(wrapper, pbFieldBytes(32, append(pbFieldBytes(2, inner), textField...))...)
	data, status := parseWrapper(t, wrapper)
	if status != gnTextField32OK {
		t.Fatalf("missing insets status=%v", status)
	}
	frame := data["frame"].([]float64)
	assertApprox(t, "missing inset x", frame[0], 10.0*gnCoordScale, 1e-9)
	assertApprox(t, "missing inset y", frame[1], 10.0*gnCoordScale, 1e-9)
	assertApprox(t, "missing inset w", frame[2], 100.0*gnCoordScale, 1e-9)
	assertApprox(t, "missing inset h", frame[3], 80.0*gnCoordScale, 1e-9)

	// Negative inset must be rejected, including on each side.
	for i := range 4 {
		var insets [4]float32
		for j := range insets {
			insets[j] = 10
		}
		insets[i] = -1
		if _, status := parseWrapper(t, f32TestWrapper(textField, 120, 100, 100, insets)); status == gnTextField32OK {
			t.Fatalf("negative inset[%d] accepted", i)
		}
	}
	// Non-finite and oversized insets must be rejected.
	if _, status := parseWrapper(t, f32TestWrapper(textField, 120, 100, 100, [4]float32{float32(math.Inf(1)), 10, 10, 10})); status == gnTextField32OK {
		t.Fatal("infinite inset accepted")
	}
	if _, status := parseWrapper(t, f32TestWrapper(textField, 120, 100, 100, [4]float32{1e9, 10, 10, 10})); status == gnTextField32OK {
		t.Fatal("oversized inset accepted")
	}
}

func TestDecodeGNTextBlobRejectsMalformedHeaders(t *testing.T) {
	blob := make([]byte, 16)
	copy(blob, "bv41")
	binary.LittleEndian.PutUint32(blob[4:8], maxGNTextBlobDecodedSize*2)
	binary.LittleEndian.PutUint32(blob[8:12], 0)
	copy(blob[12:], "bv4$")
	if _, ok := decodeGNTextBlob(blob); ok {
		t.Fatal("oversized empty compressed blob accepted")
	}
	binary.LittleEndian.PutUint32(blob[4:8], 16)
	if _, ok := decodeGNTextBlob(blob); ok {
		t.Fatal("empty compressed payload accepted")
	}
}

func TestGoodNotesField32NestedFieldLimits(t *testing.T) {
	many := bytes.Repeat([]byte{0x0a, 0x00}, maxGNTextField32NestedFields+1)
	if _, _, status := parseGNTextField32WithBudget([]pbField{{Num: 32, Wire: 2, Bytes: many}}, newGNTextField32Budget()); status != gnTextField32Invalid {
		t.Fatalf("field 32 nested amplification status=%v want invalid", status)
	}

	textField := f32TestTextField(f32TestRunRecord("A", 12, "Helvetica"))
	normalF32 := pbFieldBytes(2, append(pbFieldFixed32(1, 100), pbFieldFixed32(2, 100)...))
	normalF32 = append(normalF32, pbFieldBytes(10, append(append(pbFieldFixed32(1, 10), pbFieldFixed32(2, 10)...), append(pbFieldFixed32(3, 10), pbFieldFixed32(4, 10)...)...))...)
	normalF32 = append(normalF32, textField...)
	styleAmp := append([]byte(nil), many...)
	withStyleAmp := append(pbFieldBytes(5, pbFieldBytes(1, styleAmp)), normalF32...)
	sub := []pbField{
		{Num: 20, Wire: 2, Bytes: pbFieldBytes(1, append(pbFieldFixed32(1, 10), pbFieldFixed32(2, 10)...))},
		{Num: 21, Wire: 2, Bytes: pbFieldBytes(2, pbFieldFixed32(1, 120))},
		{Num: 32, Wire: 2, Bytes: withStyleAmp},
	}
	if _, _, status := parseGNTextField32WithBudget(sub, newGNTextField32Budget()); status != gnTextField32Invalid {
		t.Fatalf("field 32.5.1 nested amplification status=%v want invalid", status)
	}
}

func TestDecodeGNTextBlobFailedAttemptChargesBudget(t *testing.T) {
	// Header declares 64 bytes; LZ4 literals produce only 1 byte so decoding
	// fails at the final length check. Each attempt must still charge 64 bytes.
	blob := make([]byte, 12+2+4)
	copy(blob, "bv41")
	binary.LittleEndian.PutUint32(blob[4:8], 64)
	binary.LittleEndian.PutUint32(blob[8:12], 2)
	blob[12] = 0x10
	blob[13] = 'A'
	copy(blob[14:], "bv4$")

	budget := &gnTextField32Budget{expanded: zipReadBudget{limit: 128}}
	for i := 0; i < 2; i++ {
		if _, status := decodeGNTextBlobWithBudget(blob, budget); status != gnBlobInvalid {
			t.Fatalf("attempt %d status=%v want invalid", i, status)
		}
		if budget.expanded.used != int64((i+1)*64) {
			t.Fatalf("attempt %d used=%d want %d", i, budget.expanded.used, (i+1)*64)
		}
	}
	if _, status := decodeGNTextBlobWithBudget(blob, budget); status != gnBlobLimit {
		t.Fatalf("exhausted budget status=%v want limit", status)
	}
}

func f32TestColorField(num int, rgba [4]float32) []byte {
	body := append(pbFieldFixed32(1, rgba[0]), pbFieldFixed32(2, rgba[1])...)
	body = append(body, pbFieldFixed32(3, rgba[2])...)
	body = append(body, pbFieldFixed32(4, rgba[3])...)
	return pbFieldBytes(num, body)
}

func f32TestStyledRunRecord(text string, fontSize float32, font string, textColor, markerColor [4]float32, hasText, hasMarker bool) []byte {
	var style []byte
	if hasText {
		style = append(style, f32TestColorField(3, textColor)...)
	}
	if hasMarker {
		style = append(style, f32TestColorField(5, markerColor)...)
	}
	style = append(style, pbFieldBytes(30, []byte(font))...)
	style = append(style, pbFieldFixed32(40, fontSize)...)
	run := append(pbFieldBytes(1, []byte(text)), pbFieldBytes(2, style)...)
	return pbFieldBytes(1, run)
}

func TestGoodNotesField32TextColorAndPartialMarker(t *testing.T) {
	red := [4]float32{0.8, 0, 0, 1}
	orange := [4]float32{1.0, 0.5, 0, 1}
	raw := append(
		f32TestStyledRunRecord("AB", 12, "Hiragino Mincho ProN", red, orange, true, true),
		f32TestStyledRunRecord("CD", 12, "Hiragino Mincho ProN", red, orange, true, false)...,
	)
	text, style, spans, runeFontSizes, totalRunes, ok := parseGNTextFieldRuns(raw)
	if !ok || text != "ABCD" || totalRunes != 4 {
		t.Fatalf("runs ok=%v text=%q total=%d", ok, text, totalRunes)
	}
	if !style.hasTextColor {
		t.Fatalf("text color present=%v", style.hasTextColor)
	}
	assertApprox(t, "text color red", style.textColor[0], 0.8, 1e-6)
	assertApprox(t, "text color alpha", style.textColor[3], 1, 1e-6)
	if len(spans) != 1 || spans[0].startRune != 0 || spans[0].endRune != 2 {
		t.Fatalf("spans=%+v", spans)
	}
	fontSize := 12.0 * gnCoordScale
	markers := buildGNTextMarkers("6A09E06F-FDE9-442F-ABE4-0BAC67EF647A", []float64{10, 20, 100, 20}, text, fontSize, spans, runeFontSizes, totalRunes)
	if len(markers) != 1 {
		t.Fatalf("markers=%+v", markers)
	}
	pts := markers[0]["points"].([][]float64)
	assertApprox(t, "partial marker start", pts[0][0], 10, 1e-9)
	assertApprox(t, "partial marker end", pts[1][0], 10+2*0.5*fontSize, 1e-9)
	assertApprox(t, "partial marker y", pts[0][1], 30, 1e-9)
}

func TestGoodNotesField32MarkerSpanTrimmedText(t *testing.T) {
	orange := [4]float32{1, 0.5, 0, 1}
	black := [4]float32{0, 0, 0, 1}
	raw := append(
		f32TestStyledRunRecord("  ", 12, "Helvetica", black, orange, false, true),
		f32TestStyledRunRecord("AB", 12, "Helvetica", black, orange, false, false)...,
	)
	raw = append(raw, f32TestStyledRunRecord("CD", 12, "Helvetica", black, orange, false, true)...)
	text, _, spans, runeFontSizes, totalRunes, ok := parseGNTextFieldRuns(raw)
	if !ok || text != "ABCD" {
		t.Fatalf("text=%q ok=%v", text, ok)
	}
	if len(spans) != 1 || spans[0].startRune != 2 || spans[0].endRune != 4 {
		t.Fatalf("trimmed spans=%+v total=%d", spans, totalRunes)
	}
	fontSize := 12.0 * gnCoordScale
	markers := buildGNTextMarkers("6A09E06F-FDE9-442F-ABE4-0BAC67EF647A", []float64{10, 20, 100, 20}, text, fontSize, spans, runeFontSizes, totalRunes)
	if len(markers) != 1 {
		t.Fatalf("markers=%d want 1: %+v", len(markers), markers)
	}
	pts := markers[0]["points"].([][]float64)
	assertApprox(t, "trimmed marker start", pts[0][0], 10+2*0.5*fontSize, 0.01)
	assertApprox(t, "trimmed marker end", pts[1][0], 10+4*0.5*fontSize, 0.01)
}

func TestGoodNotesField32MarkerUsesRenderedFontSize(t *testing.T) {
	orange := [4]float32{1, 0.5, 0, 1}
	black := [4]float32{0, 0, 0, 1}
	raw := append(
		f32TestStyledRunRecord("AB", 12, "Helvetica", black, orange, false, true),
		f32TestStyledRunRecord("あい", 24, "Hiragino Mincho ProN", black, orange, false, true)...,
	)
	text, style, spans, runeFontSizes, totalRunes, ok := parseGNTextFieldRuns(raw)
	if !ok || text != "ABあい" || totalRunes != 4 {
		t.Fatalf("text=%q total=%d ok=%v", text, totalRunes, ok)
	}
	fontSize := style.fontSize * gnCoordScale
	markers := buildGNTextMarkers("6A09E06F-FDE9-442F-ABE4-0BAC67EF647A", []float64{10, 20, 500, 20}, text, fontSize, spans, runeFontSizes, totalRunes)
	if len(markers) != 1 {
		t.Fatalf("markers=%+v", markers)
	}
	pts := markers[0]["points"].([][]float64)
	// Viewer/export render all characters at the text element's single
	// dominant font_size, so the marker uses that size too (mixed runs ignored).
	wantWidth := 2*0.5*fontSize + 2*1.0*fontSize
	assertApprox(t, "full marker start", pts[0][0], 10, 1e-9)
	assertApprox(t, "full marker end matches rendered width", pts[1][0], 10+wantWidth, 1e-9)

	// A single uniform run size is still clamped to the inner frame edge.
	rawLong := f32TestStyledRunRecord("ああああ", 24, "Hiragino Mincho ProN", black, orange, false, true)
	text, _, spans, runeFontSizes, totalRunes, ok = parseGNTextFieldRuns(rawLong)
	if !ok {
		t.Fatal("long runs rejected")
	}
	markers = buildGNTextMarkers("6A09E06F-FDE9-442F-ABE4-0BAC67EF647A", []float64{10, 20, 30, 20}, text, fontSize, spans, runeFontSizes, totalRunes)
	if len(markers) != 1 {
		t.Fatalf("long markers=%+v", markers)
	}
	pts = markers[0]["points"].([][]float64)
	assertApprox(t, "clamped marker end", pts[1][0], 40, 1e-9)
}

func TestGoodNotesField32MultilineMarkerResetsAndWraps(t *testing.T) {
	orange := [4]float32{1, 0.5, 0, 1}
	black := [4]float32{0, 0, 0, 1}
	fontSize := 12.0 * gnCoordScale
	frame := []float64{10, 20, 100, 40}

	// Explicit newline: marker only on the second line starts at frame left.
	raw := append(
		f32TestStyledRunRecord("AAAA\n", 12, "Helvetica", black, orange, false, false),
		f32TestStyledRunRecord("BB", 12, "Helvetica", black, orange, false, true)...,
	)
	text, _, spans, sizes, total, ok := parseGNTextFieldRuns(raw)
	if !ok || text != "AAAA\nBB" {
		t.Fatalf("newline runs ok=%v text=%q", ok, text)
	}
	markers := buildGNTextMarkers("6A09E06F-FDE9-442F-ABE4-0BAC67EF647A", frame, text, fontSize, spans, sizes, total)
	if len(markers) != 1 {
		t.Fatalf("newline markers=%+v", markers)
	}
	pts := markers[0]["points"].([][]float64)
	assertApprox(t, "second line marker start x", pts[0][0], frame[0], 1e-9)
	assertApprox(t, "second line marker end x", pts[1][0], frame[0]+2*0.5*fontSize, 1e-9)
	lineHeight := fontSize * 1.25
	assertApprox(t, "second line marker y", pts[0][1], frame[1]+lineHeight+lineHeight/2, 1e-9)

	// Auto-wrap: "AAAAAA" fills line 1 at width 20pt, so "BB" wraps to line 2.
	rawWrap := append(
		f32TestStyledRunRecord("AAAAAA", 12, "Helvetica", black, orange, false, false),
		f32TestStyledRunRecord("BB", 12, "Helvetica", black, orange, false, true)...,
	)
	text, _, spans, sizes, total, ok = parseGNTextFieldRuns(rawWrap)
	if !ok || text != "AAAAAABB" {
		t.Fatalf("wrap runs ok=%v text=%q", ok, text)
	}
	wrapFrame := []float64{10, 20, 20, 40}
	markers = buildGNTextMarkers("6A09E06F-FDE9-442F-ABE4-0BAC67EF647A", wrapFrame, text, fontSize, spans, sizes, total)
	if len(markers) != 1 {
		t.Fatalf("wrapped markers=%+v", markers)
	}
	pts = markers[0]["points"].([][]float64)
	assertApprox(t, "wrapped marker start x", pts[0][0], wrapFrame[0], 1e-9)
	assertApprox(t, "wrapped marker end x", pts[1][0], wrapFrame[0]+2*0.5*fontSize, 1e-9)
	assertApprox(t, "wrapped marker y", pts[0][1], wrapFrame[1]+lineHeight+lineHeight/2, 1e-9)

	// A span crossing a wrap produces one marker per line.
	rawCross := f32TestStyledRunRecord("AAAAAABB", 12, "Helvetica", black, orange, false, true)
	text, _, spans, sizes, total, ok = parseGNTextFieldRuns(rawCross)
	if !ok {
		t.Fatal("cross-wrap run rejected")
	}
	markers = buildGNTextMarkers("6A09E06F-FDE9-442F-ABE4-0BAC67EF647A", wrapFrame, text, fontSize, spans, sizes, total)
	if len(markers) != 2 {
		t.Fatalf("cross-wrap markers=%d want 2: %+v", len(markers), markers)
	}
	p0 := markers[0]["points"].([][]float64)
	p1 := markers[1]["points"].([][]float64)
	assertApprox(t, "cross-wrap line1 end", p0[1][0], wrapFrame[0]+6*0.5*fontSize, 1e-9)
	assertApprox(t, "cross-wrap line2 start", p1[0][0], wrapFrame[0], 1e-9)
	if p1[0][1] <= p0[0][1] {
		t.Fatalf("cross-wrap marker y did not advance: line1=%v line2=%v", p0[0][1], p1[0][1])
	}
}

func TestGoodNotesField32MarkerCountUsesElementBudget(t *testing.T) {
	orange := [4]float32{1, 0.5, 0, 1}
	black := [4]float32{0, 0, 0, 1}
	var raw []byte
	for i := 0; i < 20; i++ {
		raw = append(raw, f32TestStyledRunRecord("A", 12, "Helvetica", black, orange, false, true)...)
		raw = append(raw, f32TestStyledRunRecord("B", 12, "Helvetica", black, orange, false, false)...)
	}
	textField := f32TestTextField(raw)
	wrapper := f32TestWrapper(textField, 120, 100, 100, [4]float32{10, 10, 10, 10})
	notes := f32TestNotes(wrapper)
	budget := newGNTextField32Budget()
	budget.elements = maxGNTextField32Elements - 5
	elems, _, warnings := parseGNNotesWithBudget(notes, 0, func(string) (string, bool) { return "", false }, budget)
	if len(elems) != 5 {
		t.Fatalf("budgeted elements=%d want 1 text + 4 markers", len(elems))
	}
	markers := 0
	for _, el := range elems {
		if el.Kind == "stroke" {
			markers++
		}
	}
	if markers != 4 {
		t.Fatalf("markers=%d want 4", markers)
	}
	if len(warnings) == 0 || !strings.Contains(warnings[0], "field 32 markers truncated") {
		t.Fatalf("warnings=%v", warnings)
	}
}
