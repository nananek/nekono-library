package jobs

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"github.com/nananek/nekono-library/server/internal/model"
	pdfpkg "github.com/nananek/nekono-library/server/internal/pdf"
	"github.com/nananek/nekono-library/server/internal/storage"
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

func buildTextPDF(texts []string) []byte {
	var b bytes.Buffer
	n := len(texts)
	fontNum := 3 + 2*n
	var kids []string
	for i := 0; i < n; i++ {
		kids = append(kids, fmt.Sprintf("%d 0 R", 3+2*i))
	}
	type object struct {
		num    int
		body   string
		stream string
	}
	var objs []object
	objs = append(objs,
		object{num: 1, body: "<< /Type /Catalog /Pages 2 0 R >>"},
		object{num: 2, body: fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n)},
	)
	for i, text := range texts {
		pageNum := 3 + 2*i
		contentNum := 4 + 2*i
		objs = append(objs,
			object{num: pageNum, body: fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 400] /Contents %d 0 R /Resources << /Font << /F1 %d 0 R >> >> >>", contentNum, fontNum)},
			object{num: contentNum, stream: fmt.Sprintf("BT /F1 12 Tf 20 350 Td (%s) Tj ET\n", text)},
		)
	}
	objs = append(objs, object{num: fontNum, body: "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"})
	for i := 0; i < len(objs); i++ {
		for j := i + 1; j < len(objs); j++ {
			if objs[j].num < objs[i].num {
				objs[i], objs[j] = objs[j], objs[i]
			}
		}
	}
	b.WriteString("%PDF-1.4\n")
	maxNum := 0
	for _, o := range objs {
		if o.num > maxNum {
			maxNum = o.num
		}
	}
	offsets := make([]int, maxNum+1)
	for _, o := range objs {
		offsets[o.num] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n", o.num)
		if o.stream != "" {
			fmt.Fprintf(&b, "<< /Length %d >>\nstream\n%sendstream\n", len(o.stream), o.stream)
		} else {
			b.WriteString(o.body)
		}
		b.WriteString("\nendobj\n")
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", maxNum+1)
	for i := 1; i <= maxNum; i++ {
		fmt.Fprintf(&b, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", maxNum+1, xref)
	return b.Bytes()
}

func putBlob(t *testing.T, st storage.BlobStore, key string, data []byte) {
	t.Helper()
	if err := st.Put(context.Background(), key, bytes.NewReader(data), int64(len(data)), "application/octet-stream"); err != nil {
		t.Fatal(err)
	}
}

func readExport(t *testing.T, st storage.BlobStore, key string) []byte {
	t.Helper()
	rc, err := st.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(rc); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExportGoodNotesPageOrderAndOutlines(t *testing.T) {
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	putBlob(t, st, "assets/p1", testImage(t, "jpeg", 60, 80))
	putBlob(t, st, "assets/p2", testImage(t, "png", 40, 50))
	putBlob(t, st, "assets/p3", testImage(t, "jpeg", 70, 90))
	pages := []pageForExport{
		{Idx: 0, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "image", "object_key": "assets/p2"}},
		{Idx: 1, WidthPt: 100, HeightPt: 150, BgRef: map[string]any{"kind": "image", "object_key": "assets/p3"}},
		{Idx: 2, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "image", "object_key": "assets/p1"}},
		{Idx: 3, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "image", "object_key": "assets/p1"}},
		{Idx: 4, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "image", "object_key": "assets/p2"}},
	}
	outlines := []model.OutlineNode{
		{ID: "n1", Title: "Section B", PageIdx: 0, Children: []model.OutlineNode{{ID: "n2", Title: "Page A", PageIdx: 2}}},
		{ID: "n3", Title: "Page C", PageIdx: 4},
	}
	r := &exportRunner{blobs: st, cacheDir: t.TempDir()}
	key, err := r.run(context.Background(), "job-gn", "book-gn", "goodnotes", pages, outlines)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if key != storage.ExportKey("job-gn") {
		t.Fatalf("key=%q", key)
	}
	doc, err := pdfpkg.Parse(readExport(t, st, key))
	if err != nil {
		t.Fatalf("parse export: %v", err)
	}
	if doc.PageCount != 5 {
		t.Fatalf("page count=%d want 5", doc.PageCount)
	}
	if len(doc.Outline) != 2 || doc.Outline[0].Title != "Section B" || doc.Outline[0].PageIdx != 0 {
		t.Fatalf("outline=%+v", doc.Outline)
	}
	if len(doc.Outline[0].Children) != 1 || doc.Outline[0].Children[0].Title != "Page A" || doc.Outline[0].Children[0].PageIdx != 2 {
		t.Fatalf("outline child=%+v", doc.Outline[0].Children)
	}
	if doc.Outline[1].Title != "Page C" || doc.Outline[1].PageIdx != 4 {
		t.Fatalf("outline[1]=%+v", doc.Outline[1])
	}
}

func TestExportGoodNotesOnlyReferencedPagesRepro(t *testing.T) {
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	putBlob(t, st, "assets/p1", testImage(t, "jpeg", 60, 80))
	putBlob(t, st, "assets/p2", testImage(t, "png", 40, 50))
	pages := []pageForExport{
		{Idx: 0, WidthPt: 210, HeightPt: 310, BgRef: map[string]any{"kind": "image", "object_key": "assets/p1"}},
		{Idx: 1, WidthPt: 320, HeightPt: 420, BgRef: map[string]any{"kind": "image", "object_key": "assets/p2"}},
	}
	r := &exportRunner{blobs: st, cacheDir: t.TempDir()}
	key, err := r.run(context.Background(), "job-repro", "book-repro", "goodnotes", pages, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := pdfpkg.Parse(readExport(t, st, key))
	if err != nil {
		t.Fatal(err)
	}
	if doc.PageCount != 2 {
		t.Fatalf("page count=%d want 2", doc.PageCount)
	}
	if doc.Pages[0].WidthPt != 210 || doc.Pages[1].WidthPt != 320 {
		t.Fatalf("page dims=%v / %v", doc.Pages[0].WidthPt, doc.Pages[1].WidthPt)
	}
}

func TestExportImagesWithOutlines(t *testing.T) {
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	putBlob(t, st, "assets/i1", testImage(t, "png", 30, 40))
	putBlob(t, st, "assets/i2", testImage(t, "jpeg", 50, 60))
	pages := []pageForExport{
		{Idx: 0, WidthPt: 150, HeightPt: 200, BgRef: map[string]any{"kind": "image", "object_key": "assets/i1"}},
		{Idx: 1, WidthPt: 200, HeightPt: 300, BgRef: map[string]any{"kind": "image", "object_key": "assets/i2"}},
	}
	outlines := []model.OutlineNode{{ID: "n1", Title: "Scan Start", PageIdx: 1}}
	r := &exportRunner{blobs: st, cacheDir: t.TempDir()}
	key, err := r.run(context.Background(), "job-img", "book-img", "images", pages, outlines)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := pdfpkg.Parse(readExport(t, st, key))
	if err != nil {
		t.Fatal(err)
	}
	if doc.PageCount != 2 {
		t.Fatalf("page count=%d", doc.PageCount)
	}
	if len(doc.Outline) != 1 || doc.Outline[0].Title != "Scan Start" || doc.Outline[0].PageIdx != 1 {
		t.Fatalf("outline=%+v", doc.Outline)
	}
}

func TestExportReplacesOutlineWithDBTree(t *testing.T) {
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	putBlob(t, st, "assets/orig", testImage(t, "jpeg", 60, 80))
	pages := []pageForExport{
		{Idx: 0, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "image", "object_key": "assets/orig"}},
		{Idx: 1, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "image", "object_key": "assets/orig"}},
	}
	outlines := []model.OutlineNode{{ID: "db1", Title: "DB Outline", PageIdx: 1}}
	r := &exportRunner{blobs: st, cacheDir: t.TempDir()}
	key, err := r.run(context.Background(), "job-pdf", "book-pdf", "pdf", pages, outlines)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	doc, err := pdfpkg.Parse(readExport(t, st, key))
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Outline) != 1 || doc.Outline[0].Title != "DB Outline" || doc.Outline[0].PageIdx != 1 {
		t.Fatalf("outline=%+v", doc.Outline)
	}
	// Empty DB outline removes bookmarks from the generated PDF.
	key2, err := r.run(context.Background(), "job-pdf2", "book-pdf", "pdf", pages, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc2, err := pdfpkg.Parse(readExport(t, st, key2))
	if err != nil {
		t.Fatal(err)
	}
	if len(doc2.Outline) != 0 {
		t.Fatalf("expected bookmarks removed, got %+v", doc2.Outline)
	}
}

func TestExportRejectsLegacyPDFBackground(t *testing.T) {
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pages := []pageForExport{{Idx: 0, WidthPt: 300, HeightPt: 400,
		BgRef: map[string]any{"kind": "pdf", "object_key": "assets/bg3", "page": float64(5)}}}
	r := &exportRunner{blobs: st, cacheDir: t.TempDir()}
	if _, err := r.run(context.Background(), "job-bad", "book", "goodnotes", pages, nil); err == nil || !strings.Contains(err.Error(), "legacy_pdf_background") {
		t.Fatalf("expected legacy_pdf_background error, got %v", err)
	}
}
