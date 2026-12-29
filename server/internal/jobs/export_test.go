package jobs

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	pdfpkg "github.com/nananek/nekono-library/server/internal/pdf"
)

func testImage(t *testing.T, format string, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 200, 255})
		}
	}
	var buf bytes.Buffer
	var err error
	if format == "jpeg" {
		err = jpeg.Encode(&buf, img, nil)
	} else {
		err = png.Encode(&buf, img)
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBuildImagePDF(t *testing.T) {
	out, err := buildImagePDF([]imagePage{
		{Data: testImage(t, "jpeg", 50, 70), WidthPt: 250, HeightPt: 350},
		{Data: testImage(t, "png", 30, 40), WidthPt: 150, HeightPt: 200},
	})
	if err != nil {
		t.Fatalf("buildImagePDF: %v", err)
	}
	if !bytes.HasPrefix(out, []byte("%PDF-")) {
		t.Fatalf("not a PDF: %q", out[:min(20, len(out))])
	}
	doc, err := pdfpkg.Parse(out)
	if err != nil {
		t.Fatalf("parse generated pdf: %v", err)
	}
	if doc.PageCount != 2 {
		t.Fatalf("pages=%d", doc.PageCount)
	}
	if doc.Pages[0].WidthPt != 250 || doc.Pages[0].HeightPt != 350 {
		t.Fatalf("page0 dims=%vx%v", doc.Pages[0].WidthPt, doc.Pages[0].HeightPt)
	}
	if doc.Pages[1].WidthPt != 150 || doc.Pages[1].HeightPt != 200 {
		t.Fatalf("page1 dims=%vx%v", doc.Pages[1].WidthPt, doc.Pages[1].HeightPt)
	}
	if _, err := buildImagePDF(nil); err == nil {
		t.Fatal("expected error for empty pages")
	}
	if _, err := buildImagePDF([]imagePage{{Data: []byte("bad")}}); err == nil {
		t.Fatal("expected error for bad image")
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
