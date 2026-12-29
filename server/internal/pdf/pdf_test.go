package pdf

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/jpeg"
	"strings"
	"testing"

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
