package pdf

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/jpeg"
	"os"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	ledpdf "github.com/ledongthuc/pdf"
	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	pcmodel "github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

func buildMinimalPDF() []byte {
	var b bytes.Buffer
	var offsets []int
	b.WriteString("%PDF-1.4\n")
	add := func(s string) {
		offsets = append(offsets, b.Len())
		b.WriteString(s)
	}
	add("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	add("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	add("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 300] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>\nendobj\n")
	stream := "BT /F1 12 Tf 20 250 Td (Hello World) Tj ET\n"
	add(fmt.Sprintf("4 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", len(stream), stream))
	add("5 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>\nendobj\n")
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 6\n0000000000 65535 f \n")
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	return b.Bytes()
}

func TestParseExtractsTextWordsAndSize(t *testing.T) {
	doc, err := Parse(buildMinimalPDF())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if doc.PageCount != 1 || len(doc.Pages) != 1 {
		t.Fatalf("pages=%d", doc.PageCount)
	}
	p := doc.Pages[0]
	if p.WidthPt < 199 || p.WidthPt > 201 || p.HeightPt < 299 || p.HeightPt > 301 {
		t.Fatalf("size=%vx%v", p.WidthPt, p.HeightPt)
	}
	if !strings.Contains(p.Text, "Hello") || !strings.Contains(p.Text, "World") {
		t.Fatalf("text=%q", p.Text)
	}
	if len(p.Words) == 0 {
		t.Fatal("expected word boxes")
	}
	w := p.Words[0]
	if w.X < 0 || w.X > p.WidthPt || w.Y < 0 || w.Y > p.HeightPt || w.W <= 0 || w.H <= 0 {
		t.Fatalf("bad word box: %+v page=%vx%v", w, p.WidthPt, p.HeightPt)
	}
}

func TestRenderJPEG(t *testing.T) {
	data, err := RenderJPEG(buildMinimalPDF(), 0, 100)
	if err != nil {
		t.Fatalf("RenderJPEG: %v", err)
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if format != "jpeg" {
		t.Fatalf("format=%s", format)
	}
	if img.Bounds().Dx() != 100 {
		t.Fatalf("width=%d", img.Bounds().Dx())
	}
	if _, err := RenderJPEG(buildMinimalPDF(), 3, 100); err == nil {
		t.Fatal("expected out of range error")
	}
}

func buildTwoPagePDF() []byte {
	var b bytes.Buffer
	var offsets []int
	b.WriteString("%PDF-1.4\n")
	add := func(s string) {
		offsets = append(offsets, b.Len())
		b.WriteString(s)
	}
	add("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	add("2 0 obj\n<< /Type /Pages /Kids [3 0 R 5 0 R] /Count 2 >>\nendobj\n")
	add("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 300] /Contents 4 0 R /Resources << /Font << /F1 7 0 R >> >> >>\nendobj\n")
	s1 := "BT /F1 12 Tf 20 250 Td (Page One) Tj ET\n"
	add(fmt.Sprintf("4 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", len(s1), s1))
	add("5 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 300] /Contents 6 0 R /Resources << /Font << /F1 7 0 R >> >> >>\nendobj\n")
	s2 := "BT /F1 12 Tf 20 250 Td (Page Two) Tj ET\n"
	add(fmt.Sprintf("6 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", len(s2), s2))
	add("7 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>\nendobj\n")
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 8\n0000000000 65535 f \n")
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 8 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	return b.Bytes()
}

func rawUTF16BE(s string) string {
	u := utf16.Encode([]rune(s))
	b := make([]byte, len(u)*2)
	for i, v := range u {
		b[2*i] = byte(v >> 8)
		b[2*i+1] = byte(v)
	}
	return string(b)
}

func TestDecodePDFString(t *testing.T) {
	rawJP := string([]byte{0x53, 0xF8, 0x6C, 0xD5, 0x8A, 0x66, 0x9A, 0x13})
	utf16BEJP := string([]byte{0xFE, 0xFF, 0x53, 0xF8, 0x6C, 0xD5, 0x8A, 0x66, 0x9A, 0x13})
	utf16LEJP := string([]byte{0xFF, 0xFE, 0xF8, 0x53, 0xD5, 0x6C, 0x66, 0x8A, 0x13, 0x9A})
	utf16BEMixed := string([]byte{0xFE, 0xFF, 0x00, 'A', 0x53, 0xF8, 0x6C, 0xD5})
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"raw utf-16be cjk", rawJP, "司法試験"},
		{"raw utf-16be full stop", string([]byte{0x30, 0x02}), "。"},
		{"raw utf-16be one", string([]byte{0x4E, 0x00}), "一"},
		{"raw utf-16be ascii with nul", string([]byte{0x00, 'A', 0x00, 'B'}), "AB"},
		{"raw utf-16be sentence", rawUTF16BE("とができなかったこと"), "とができなかったこと"},
		{"raw utf-16be url", rawUTF16BE("https://example.com"), "https://example.com"},
		{"raw utf-16be symbols", rawUTF16BE("=百選No.37①★☆ⅱ"), "=百選No.37①★☆ⅱ"},
		{"ascii", "Hello World", "Hello World"},
		{"ascii even length", "AB", "AB"},
		{"ascii even length cjk-range bytes", "NZ", "NZ"},
		{"ascii with control", "A\x02BC", "A\x02BC"},
		{"utf-8 japanese", "司法試験", "司法試験"},
		{"utf-16be bom", utf16BEJP, "司法試験"},
		{"utf-16le bom", utf16LEJP, "司法試験"},
		{"utf-16be bom mixed ascii cjk", utf16BEMixed, "A司法"},
		{"nul preserved", "A\x00BC", "A\x00BC"},
		{"invalid fallback", "ok\xff", "ok\uFFFD"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decodePDFString(tc.in)
			if got != tc.want {
				t.Fatalf("decodePDFString(% x) = %q, want %q", []byte(tc.in), got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("result is not valid UTF-8: %q", got)
			}
		})
	}
}

func TestLayoutCharsDecodesMixedEncodingsAndKeepsWordOffsets(t *testing.T) {
	rawJP := string([]byte{0x53, 0xF8, 0x6C, 0xD5, 0x8A, 0x66, 0x9A, 0x13})
	chars := []ledpdf.Text{
		{Font: "F", FontSize: 10, X: 10, Y: 100, W: 18, S: "ABC"},
		{Font: "F", FontSize: 10, X: 28, Y: 100, W: 3, S: " "},
		{Font: "F", FontSize: 10, X: 31, Y: 100, W: 48, S: rawJP},
		{Font: "F", FontSize: 10, X: 79, Y: 100, W: 3, S: " "},
		{Font: "F", FontSize: 10, X: 82, Y: 100, W: 36, S: "日本語"},
	}
	text, words := layoutChars(chars, 595, 842)
	wantText := "ABC 司法試験 日本語"
	if text != wantText {
		t.Fatalf("text=%q want=%q", text, wantText)
	}
	if strings.ContainsRune(text, utf8.RuneError) {
		t.Fatalf("text contains replacement rune: %q", text)
	}
	wantWords := []struct {
		text     string
		off, len int
	}{
		{"ABC", 0, 3},
		{"司法試験", 4, 4},
		{"日本語", 9, 3},
	}
	if len(words) != len(wantWords) {
		t.Fatalf("words=%+v", words)
	}
	runes := []rune(text)
	for i, ww := range wantWords {
		w := words[i]
		if w.Off != ww.off || w.Len != ww.len {
			t.Fatalf("word[%d]=%+v want off=%d len=%d", i, w, ww.off, ww.len)
		}
		if w.Off < 0 || w.Off+w.Len > len(runes) {
			t.Fatalf("word[%d] out of range: %+v textRunes=%d", i, w, len(runes))
		}
		if got := string(runes[w.Off : w.Off+w.Len]); got != ww.text {
			t.Fatalf("word[%d] slice=%q want=%q", i, got, ww.text)
		}
	}
}

func TestLayoutCharsPreservesNULForSanitizer(t *testing.T) {
	text, words := layoutChars([]ledpdf.Text{
		{Font: "F", FontSize: 12, X: 20, Y: 250, W: 30, S: "A\x00BC"},
	}, 200, 300)
	if text != "A\x00BC" {
		t.Fatalf("text=%q", text)
	}
	if len(words) != 1 || words[0].Off != 0 || words[0].Len != 4 {
		t.Fatalf("words=%+v", words)
	}
}

func TestParseRashomonFixture(t *testing.T) {
	data, err := os.ReadFile("testdata/rashomon.pdf")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	doc, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if doc.PageCount < 1 || doc.PageCount > 3 {
		t.Fatalf("pages=%d", doc.PageCount)
	}
	var all strings.Builder
	for _, p := range doc.Pages {
		if !utf8.ValidString(p.Text) {
			t.Fatalf("page %d text is not valid UTF-8", p.Index)
		}
		if strings.ContainsRune(p.Text, utf8.RuneError) {
			t.Fatalf("page %d text contains U+FFFD: %q", p.Index, p.Text)
		}
		for _, r := range p.Text {
			if (r <= 0x1F && r != '\t' && r != '\n' && r != '\r') || (r >= 0x7F && r <= 0x9F) {
				t.Fatalf("page %d contains forbidden control U+%04X: %q", p.Index, r, p.Text)
			}
		}
		runes := []rune(p.Text)
		if len(p.Words) == 0 {
			t.Fatalf("page %d has no words", p.Index)
		}
		for _, w := range p.Words {
			if w.Off < 0 || w.Len <= 0 || w.Off+w.Len > len(runes) {
				t.Fatalf("page %d bad word range: %+v runes=%d", p.Index, w, len(runes))
			}
		}
		all.WriteString(p.Text)
		all.WriteByte('\n')
	}
	text := all.String()
	normalized := strings.NewReplacer("\r", "", "\n", "").Replace(text)
	for _, want := range []string{
		"羅生門",
		"芥川龍之介",
		"ある日の暮方の事である。一人の下人が、羅生門の下で雨やみを待っていた。",
		"広い門の下には、この男のほかに誰もいない。",
		"しかし、この男は、その災を蒙った一人であった。",
	} {
		if !strings.Contains(normalized, want) {
			t.Fatalf("extracted text missing %q: %q", want, normalized)
		}
	}
}

func buildUniJISUTF16PDF(lines []string) []byte {
	var b bytes.Buffer
	var offsets []int
	b.WriteString("%PDF-1.4\n")
	add := func(s string) {
		offsets = append(offsets, b.Len())
		b.WriteString(s)
	}
	add("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	add("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	add("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 600 842] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>\nendobj\n")
	var stream strings.Builder
	y := 790
	for _, line := range lines {
		fmt.Fprintf(&stream, "BT /F1 12 Tf 50 %d Td <%X> Tj ET\n", y, rawUTF16BE(line))
		y -= 22
	}
	s := stream.String()
	add(fmt.Sprintf("4 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", len(s), s))
	add("5 0 obj\n<< /Type /Font /Subtype /Type0 /BaseFont /HeiseiMin-W3 /Encoding /UniJIS-UTF16-H /DescendantFonts [6 0 R] >>\nendobj\n")
	add("6 0 obj\n<< /Type /Font /Subtype /CIDFontType0 /BaseFont /HeiseiMin-W3 /CIDSystemInfo << /Registry (Adobe) /Ordering (Japan1) /Supplement 6 >> /FontDescriptor 7 0 R /DW 1000 >>\nendobj\n")
	add("7 0 obj\n<< /Type /FontDescriptor /FontName /HeiseiMin-W3 /Flags 6 /FontBBox [-123 -257 1001 910] /ItalicAngle 0 /Ascent 880 /Descent -120 /CapHeight 718 /StemV 93 >>\nendobj\n")
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 8\n0000000000 65535 f \n")
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 8 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	return b.Bytes()
}

func TestParseUniJISUTF16Encoding(t *testing.T) {
	lines := []string{
		"とができなかったこと",
		"https://example.com",
		"=百選No.37①★☆ⅱ",
	}
	doc, err := Parse(buildUniJISUTF16PDF(lines))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(doc.Pages) != 1 {
		t.Fatalf("pages=%d", len(doc.Pages))
	}
	text := strings.ReplaceAll(doc.Pages[0].Text, "\n", "")
	for _, want := range lines {
		if !strings.Contains(text, want) {
			t.Fatalf("text missing %q: %q", want, text)
		}
	}
	if strings.ContainsRune(text, utf8.RuneError) {
		t.Fatalf("text contains U+FFFD: %q", text)
	}
}

func TestParseOutline(t *testing.T) {
	data := buildTwoPagePDF()
	pcmodel.ConfigPath = "disable"
	ctx, err := api.ReadAndValidate(context.Background(), bytes.NewReader(data), pcmodel.NewDefaultConfiguration())
	if err != nil {
		t.Fatalf("ReadAndValidate: %v", err)
	}
	bms := []pdfcpu.Bookmark{
		{Title: "第1章", PageFrom: 1, Kids: []pdfcpu.Bookmark{{Title: "節", PageFrom: 2}}},
		{Title: "第2章", PageFrom: 2},
	}
	if err := pdfcpu.AddBookmarks(context.Background(), ctx, bms, true); err != nil {
		t.Fatalf("AddBookmarks: %v", err)
	}
	var out bytes.Buffer
	if err := api.WriteContext(context.Background(), ctx, &out); err != nil {
		t.Fatalf("WriteContext: %v", err)
	}
	doc, err := Parse(out.Bytes())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(doc.Outline) != 2 {
		t.Fatalf("outline=%+v", doc.Outline)
	}
	if doc.Outline[0].Title != "第1章" || doc.Outline[0].PageIdx != 0 {
		t.Fatalf("outline[0]=%+v", doc.Outline[0])
	}
	if len(doc.Outline[0].Children) != 1 || doc.Outline[0].Children[0].PageIdx != 1 {
		t.Fatalf("children=%+v", doc.Outline[0].Children)
	}
	if doc.Outline[1].Title != "第2章" || doc.Outline[1].PageIdx != 1 {
		t.Fatalf("outline[1]=%+v", doc.Outline[1])
	}
}
