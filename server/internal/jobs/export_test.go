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

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	pcmodel "github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"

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

func TestExportGoodNotesPageExtractionOrderAndOutlines(t *testing.T) {
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	putBlob(t, st, "assets/bg3", buildTextPDF([]string{"Page A", "Page B", "Page C"}))
	putBlob(t, st, "assets/img", testImage(t, "png", 20, 30))
	pages := []pageForExport{
		{Idx: 0, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "pdf", "object_key": "assets/bg3", "page": float64(1)}},
		{Idx: 1, WidthPt: 100, HeightPt: 150, BgRef: map[string]any{"kind": "image", "object_key": "assets/img"}},
		{Idx: 2, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "pdf", "object_key": "assets/bg3", "page": float64(0)}},
		{Idx: 3, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "pdf", "object_key": "assets/bg3", "page": float64(0)}},
		{Idx: 4, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "pdf", "object_key": "assets/bg3", "page": float64(2)}},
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
	wantTexts := []string{"Page B", "", "Page A", "Page A", "Page C"}
	for i, want := range wantTexts {
		if !strings.Contains(doc.Pages[i].Text, want) {
			t.Fatalf("page %d text=%q want contains %q", i, doc.Pages[i].Text, want)
		}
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
	putBlob(t, st, "assets/bg3", buildTextPDF([]string{"Page A", "Page B", "Page C"}))
	pages := []pageForExport{
		{Idx: 0, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "pdf", "object_key": "assets/bg3", "page": float64(0)}},
		{Idx: 1, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "pdf", "object_key": "assets/bg3", "page": float64(1)}},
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
	if !strings.Contains(doc.Pages[0].Text, "Page A") || !strings.Contains(doc.Pages[1].Text, "Page B") {
		t.Fatalf("texts=%q / %q", doc.Pages[0].Text, doc.Pages[1].Text)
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

func pdfWithBookmark(t *testing.T, title string) []byte {
	t.Helper()
	data := buildTextPDF([]string{"One", "Two"})
	ctx, err := api.ReadAndValidate(context.Background(), bytes.NewReader(data), pcmodel.NewDefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	if err := pdfcpu.AddBookmarks(context.Background(), ctx, []pdfcpu.Bookmark{{Title: title, PageFrom: 1}}, true); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := api.WriteContext(context.Background(), ctx, &out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestExportPDFReplacesOutlineWithDBTree(t *testing.T) {
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	putBlob(t, st, "assets/orig", pdfWithBookmark(t, "Old Bookmark"))
	pages := []pageForExport{
		{Idx: 0, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "pdf", "object_key": "assets/orig", "page": float64(0)}},
		{Idx: 1, WidthPt: 300, HeightPt: 400, BgRef: map[string]any{"kind": "pdf", "object_key": "assets/orig", "page": float64(1)}},
	}
	outlines := []model.OutlineNode{{ID: "db1", Title: "DB Outline", PageIdx: 1}}
	r := &exportRunner{blobs: st, cacheDir: t.TempDir()}
	key, err := r.run(context.Background(), "job-pdf", "book-pdf", "pdf", pages, outlines)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := pdfpkg.Parse(readExport(t, st, key))
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Outline) != 1 || doc.Outline[0].Title != "DB Outline" || doc.Outline[0].PageIdx != 1 {
		t.Fatalf("outline=%+v", doc.Outline)
	}
	// Empty DB outline removes the source bookmark as DB is the source of truth.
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

func TestExportGoodNotesInvalidPageFails(t *testing.T) {
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	putBlob(t, st, "assets/bg3", buildTextPDF([]string{"Page A"}))
	pages := []pageForExport{{Idx: 0, WidthPt: 300, HeightPt: 400,
		BgRef: map[string]any{"kind": "pdf", "object_key": "assets/bg3", "page": float64(5)}}}
	r := &exportRunner{blobs: st, cacheDir: t.TempDir()}
	if _, err := r.run(context.Background(), "job-bad", "book", "goodnotes", pages, nil); err == nil {
		t.Fatal("expected error for out of range background page")
	}
}
