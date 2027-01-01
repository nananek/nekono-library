package jobs

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	fitz "github.com/gen2brain/go-fitz"

	"github.com/nananek/nekono-library/server/internal/importer"
	"github.com/nananek/nekono-library/server/internal/storage"
)

func gnVarint(v uint64) []byte { return binary.AppendUvarint(nil, v) }
func gnTag(num, wire int) []byte {
	return gnVarint(uint64(num<<3 | wire))
}
func gnVarintField(num int, v uint64) []byte {
	return append(gnTag(num, 0), gnVarint(v)...)
}
func gnBytesField(num int, b []byte) []byte {
	out := gnTag(num, 2)
	out = append(out, gnVarint(uint64(len(b)))...)
	return append(out, b...)
}
func gnFloatField(num int, v float32) []byte {
	out := gnTag(num, 5)
	var buf [4]byte
	binary.LittleEndian.PutUint32(buf[:], math.Float32bits(v))
	return append(out, buf[:]...)
}
func gnDelimited(records ...[]byte) []byte {
	var out []byte
	for _, r := range records {
		out = append(out, gnVarint(uint64(len(r)))...)
		out = append(out, r...)
	}
	return out
}
func gnEvent(kind int, obj string, payload []byte) []byte {
	b := gnBytesField(1, []byte(obj))
	return append(b, gnBytesField(kind, payload)...)
}
func gnLWWString(s string, counter uint64) []byte {
	ver := append(gnVarintField(1, counter), gnVarintField(2, 12345)...)
	return append(gnBytesField(1, []byte(s)), gnBytesField(2, ver)...)
}
func gnFrame(x, y, w, h float32) []byte {
	pos := append(gnFloatField(1, x), gnFloatField(2, y)...)
	size := append(gnFloatField(1, w), gnFloatField(2, h)...)
	return append(gnBytesField(1, pos), gnBytesField(2, size)...)
}

func minimalAnnotatedBackgroundPDF(widthPt, heightPt int, colorOp string) []byte {
	var b bytes.Buffer
	var offsets []int
	b.WriteString("%PDF-1.4\n")
	add := func(s string) {
		offsets = append(offsets, b.Len())
		b.WriteString(s)
	}
	add("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	add("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	add(fmt.Sprintf("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] /Contents 4 0 R >>\nendobj\n", widthPt, heightPt))
	stream := fmt.Sprintf("%s 0 0 %d %d re f\n", colorOp, widthPt, heightPt)
	add(fmt.Sprintf("4 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", len(stream), stream))
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 5\n0000000000 65535 f \n")
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 5 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	return b.Bytes()
}

func writeGoodNotesZip(t *testing.T, files map[string][]byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "annotated.goodnotes")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

func buildSyntheticAnnotatedGoodNotes(t *testing.T) string {
	t.Helper()
	const (
		page0W, page0H = 80, 120
		page1W, page1H = 100, 140
	)
	bgPDF := minimalAnnotatedBackgroundPDF(page0W, page0H, "0.96 0.94 0.90 rg")
	bgPDF2 := minimalAnnotatedBackgroundPDF(page1W, page1H, "0.88 0.94 0.98 rg")
	imageData := solidPNG(t, 10, 10, color.RGBA{50, 180, 70, 255})
	docUUID := "DOC-UUID-ANNOT"
	pageUUID := "PAGE-UUID-ANNOT"
	entryUUID := "4F9E602E-0000-4000-8000-9E7B12F3BAFF" // derived notes suffix BA00
	attObj := "ATT-OBJ-FILE"
	fileUUID := "file-bg"
	imgAttUUID := "att-img"
	pageUUID2 := "PAGE-UUID-ANNOT-2"
	entryUUID2 := "4F9E602E-0000-4000-8000-9E7B12F3BB01"
	attObj2 := "ATT-OBJ-FILE2"
	fileUUID2 := "file-bg2"

	var events [][]byte
	events = append(events, gnEvent(31, docUUID, append(gnBytesField(1, []byte(docUUID)), gnBytesField(2, gnLWWString("注釈の本", 1))...)))
	att := append(gnBytesField(1, []byte(attObj)), gnBytesField(2, []byte(fileUUID))...)
	att = append(att, gnVarintField(5, uint64(len(bgPDF)))...)
	att = append(att, gnBytesField(12, append(gnVarintField(1, 1), gnVarintField(2, 1)...))...)
	events = append(events, gnEvent(6, attObj, att))
	pageObj := append(gnBytesField(1, []byte(docUUID)), gnBytesField(2, []byte(pageUUID))...)
	pageObj = append(pageObj, gnBytesField(4, []byte(attObj))...)
	pageObj = append(pageObj, gnVarintField(5, 1)...)
	dim := append(gnFloatField(1, float32(page0W*11.0/6.0)), gnFloatField(2, float32(page0H*11.0/6.0))...)
	pageObj = append(pageObj, gnBytesField(8, dim)...)
	events = append(events, gnEvent(2, pageUUID, pageObj))
	entry := append(gnBytesField(1, []byte(docUUID)), gnBytesField(2, []byte(entryUUID))...)
	entry = append(entry, gnBytesField(3, gnLWWString(pageUUID, 1))...)
	entry = append(entry, gnBytesField(4, gnLWWString("4uZpq001", 1))...)
	events = append(events, gnEvent(54, entryUUID, entry))

	att2 := append(gnBytesField(1, []byte(attObj2)), gnBytesField(2, []byte(fileUUID2))...)
	att2 = append(att2, gnVarintField(5, uint64(len(bgPDF2)))...)
	att2 = append(att2, gnBytesField(12, append(gnVarintField(1, 1), gnVarintField(2, 1)...))...)
	events = append(events, gnEvent(6, attObj2, att2))
	pageObj2 := append(gnBytesField(1, []byte(docUUID)), gnBytesField(2, []byte(pageUUID2))...)
	pageObj2 = append(pageObj2, gnBytesField(4, []byte(attObj2))...)
	pageObj2 = append(pageObj2, gnVarintField(5, 1)...)
	dim2 := append(gnFloatField(1, float32(page1W*11.0/6.0)), gnFloatField(2, float32(page1H*11.0/6.0))...)
	pageObj2 = append(pageObj2, gnBytesField(8, dim2)...)
	events = append(events, gnEvent(2, pageUUID2, pageObj2))
	entry2 := append(gnBytesField(1, []byte(docUUID)), gnBytesField(2, []byte(entryUUID2))...)
	entry2 = append(entry2, gnBytesField(3, gnLWWString(pageUUID2, 1))...)
	entry2 = append(entry2, gnBytesField(4, gnLWWString("4uZpq002", 1))...)
	events = append(events, gnEvent(54, entryUUID2, entry2))

	elemStroke := "11111111-1111-4111-8111-111111111111"
	elemText := "33333333-3333-4333-8333-333333333333"
	elemImage := "22222222-2222-4222-8222-222222222222"
	elemMarker := "44444444-4444-4444-8444-444444444444"
	verRecord := func(elemID string, att string) []byte {
		ver := append(gnVarintField(1, 1), gnVarintField(2, 7)...)
		b := append(gnBytesField(1, []byte(elemID)), gnBytesField(2, ver)...)
		if att != "" {
			b = append(b, gnBytesField(4, []byte(att))...)
		}
		return b
	}
	scale := 11.0 / 6.0
	pt := func(v float64) float32 { return float32(v * scale) }

	// Pen stroke: PDF pt (20,30)->(45,30), width 4pt.
	var blob bytes.Buffer
	blob.WriteString("bv41")
	blob.Write([]byte{1, 2, 3, 4})
	blob.WriteString("vA(f)")
	blob.Write([]byte{0, 2, 0})
	_ = binary.Write(&blob, binary.LittleEndian, float32(4.0*scale))
	blob.Write([]byte{0xFF, 0xFF, 0xFF, 0xFF})
	for _, f := range []float32{pt(20), pt(30), pt(45), pt(30)} {
		_ = binary.Write(&blob, binary.LittleEndian, f)
	}
	blob.Write([]byte{0xFE, 0xFF, 0xFF, 0xFF})
	blob.WriteString("bv4$")
	strokePayload := gnBytesField(1, []byte(elemStroke))
	strokePayload = append(strokePayload, gnBytesField(2, blob.Bytes())...)
	strokeColor := append(gnFloatField(1, 0.1), gnFloatField(2, 0.25)...)
	strokeColor = append(strokeColor, gnFloatField(3, 0.8)...)
	strokeColor = append(strokeColor, gnFloatField(4, 1.0)...)
	strokePayload = append(strokePayload, gnBytesField(4, strokeColor)...)
	strokeRecord := gnBytesField(7, strokePayload)

	// Translucent marker stroke: PDF pt (20,45)->(60,45), width 8pt, alpha 0.5.
	var markerBlob bytes.Buffer
	markerBlob.WriteString("bv41")
	markerBlob.Write([]byte{1, 2, 3, 4})
	markerBlob.WriteString("vA(f)")
	markerBlob.Write([]byte{0, 2, 0})
	_ = binary.Write(&markerBlob, binary.LittleEndian, float32(8.0*scale))
	markerBlob.Write([]byte{0xFF, 0xFF, 0xFF, 0xFF})
	for _, f := range []float32{pt(20), pt(45), pt(60), pt(45)} {
		_ = binary.Write(&markerBlob, binary.LittleEndian, f)
	}
	markerBlob.Write([]byte{0xFE, 0xFF, 0xFF, 0xFF})
	markerBlob.WriteString("bv4$")
	markerPayload := gnBytesField(1, []byte(elemMarker))
	markerPayload = append(markerPayload, gnBytesField(2, markerBlob.Bytes())...)
	markerColor := append(gnFloatField(1, 1.0), gnFloatField(2, 0.85)...)
	markerColor = append(markerColor, gnFloatField(3, 0.1)...)
	markerColor = append(markerColor, gnFloatField(4, 0.5)...)
	markerPayload = append(markerPayload, gnBytesField(4, markerColor)...)
	markerRecord := gnBytesField(7, markerPayload)

	textPayload := gnBytesField(1, []byte(elemText))
	textPayload = append(textPayload, gnBytesField(2, gnFrame(pt(10), pt(60), pt(60), pt(20)))...)
	textPayload = append(textPayload, gnBytesField(3, gnFrame(pt(10), pt(60), pt(60), pt(20)))...)
	textRTF := `{\rtf1\ansi{\fonttbl\f0\fnil\fcharset128 HiraginoMinchoProN-W3;}{\colortbl;\red200\green20\blue20;}\pard\qc\f0\fs44\cf1 \u27880?\u37320?\u12486?\u12473?\u12488?}`
	textPayload = append(textPayload, gnBytesField(6, []byte(textRTF))...)
	textRecord := gnBytesField(8, textPayload)

	imgPayload := gnBytesField(1, []byte(elemImage))
	imgPayload = append(imgPayload, gnBytesField(2, gnFrame(pt(55), pt(85), pt(15), pt(15)))...)
	imgPayload = append(imgPayload, gnBytesField(3, gnFrame(pt(55), pt(85), pt(15), pt(15)))...)
	imgPayload = append(imgPayload, gnBytesField(4, []byte(imgAttUUID))...)
	imageRecord := gnBytesField(1, imgPayload)

	notes := gnDelimited(
		verRecord(elemStroke, ""), strokeRecord,
		verRecord(elemMarker, ""), markerRecord,
		verRecord(elemText, ""), textRecord,
		verRecord(elemImage, imgAttUUID), imageRecord,
	)
	notesName := "notes/4F9E602E-0000-4000-8000-9E7B12F3BA00"
	return writeGoodNotesZip(t, map[string][]byte{
		"index.events.pb":           gnDelimited(events...),
		"attachments/" + fileUUID:   bgPDF,
		"attachments/" + fileUUID2:  bgPDF2,
		"attachments/" + imgAttUUID: imageData,
		notesName:                   notes,
	})
}

func TestGoodNotesImportAnnotatedExportRasterE2E(t *testing.T) {
	if _, _, err := defaultFontLoader().load("serif"); err != nil {
		t.Skipf("embedded test fonts unavailable: %v", err)
	}
	ctx := context.Background()
	zipPath := buildSyntheticAnnotatedGoodNotes(t)
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sink := blobSink{ctx: ctx, blobs: st}
	parsed, err := importer.ParseGoodNotes(ctx, zipPath, sink)
	if err != nil {
		t.Fatalf("ParseGoodNotes: %v", err)
	}
	if len(parsed.Pages) != 2 || len(parsed.Elements) != 4 {
		t.Fatalf("parsed pages=%d elements=%d", len(parsed.Pages), len(parsed.Elements))
	}
	if math.Abs(parsed.Pages[0].WidthPt-80) > 0.01 || math.Abs(parsed.Pages[0].HeightPt-120) > 0.01 {
		t.Fatalf("page0 dims=%vx%v", parsed.Pages[0].WidthPt, parsed.Pages[0].HeightPt)
	}
	if math.Abs(parsed.Pages[1].WidthPt-100) > 0.01 || math.Abs(parsed.Pages[1].HeightPt-140) > 0.01 {
		t.Fatalf("page1 dims=%vx%v", parsed.Pages[1].WidthPt, parsed.Pages[1].HeightPt)
	}
	elemsByPage := map[int][]json.RawMessage{}
	markerFound := false
	for _, el := range parsed.Elements {
		if el.PageIdx != 0 {
			t.Fatalf("element page=%d want 0", el.PageIdx)
		}
		data, ok := el.Data.(map[string]any)
		if !ok {
			t.Fatalf("element data=%T", el.Data)
		}
		if data["type"] == "stroke" && data["tool"] == "marker" {
			markerFound = true
			col, _ := data["color"].([]float64)
			if len(col) != 4 || math.Abs(col[3]-0.5) > 1e-6 {
				t.Fatalf("marker color=%v", data["color"])
			}
			if width, _ := data["width"].(float64); math.Abs(width-8) > 0.01 {
				t.Fatalf("marker width=%v", data["width"])
			}
		}
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		elemsByPage[el.PageIdx] = append(elemsByPage[el.PageIdx], raw)
	}
	if !markerFound {
		t.Fatal("synthetic marker annotation missing from imported elements")
	}
	pages := make([]pageForExport, 0, len(parsed.Pages))
	for i, page := range parsed.Pages {
		bgRef, ok := page.BgRef.(map[string]any)
		if !ok {
			t.Fatalf("page %d bg ref type=%T", i, page.BgRef)
		}
		// Verify source fixture hash was imported into the blob store.
		if key, _ := bgRef["object_key"].(string); key == "" || !strings.HasPrefix(key, "assets/") {
			t.Fatalf("page %d bg ref=%+v", i, bgRef)
		}
		pages = append(pages, pageForExport{
			Idx: page.Idx, WidthPt: page.WidthPt, HeightPt: page.HeightPt,
			BgRef: bgRef, Elements: elemsByPage[i],
		})
	}
	r := &exportRunner{blobs: st, cacheDir: t.TempDir()}
	key, err := r.run(ctx, "job-gn-e2e", "book-gn-e2e", "goodnotes", pages, nil)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	pdfData := readExport(t, st, key)
	if !bytes.Contains(pdfData, []byte("/Length1")) {
		t.Fatal("annotated export did not embed a font stream")
	}
	doc, err := fitz.NewFromMemory(pdfData)
	if err != nil {
		t.Fatalf("open exported pdf: %v", err)
	}
	defer doc.Close()
	if doc.NumPage() != 2 {
		t.Fatalf("exported pages=%d want 2", doc.NumPage())
	}
	b0, err := doc.Bound(0)
	if err != nil {
		t.Fatalf("bound page 0: %v", err)
	}
	b1, err := doc.Bound(1)
	if err != nil {
		t.Fatalf("bound page 1: %v", err)
	}
	if math.Abs(float64(b0.Dx()-80)) > 1 || math.Abs(float64(b0.Dy()-120)) > 1 {
		t.Fatalf("exported page0 bound=%dx%d want 80x120", b0.Dx(), b0.Dy())
	}
	if math.Abs(float64(b1.Dx()-100)) > 1 || math.Abs(float64(b1.Dy()-140)) > 1 {
		t.Fatalf("exported page1 bound=%dx%d want 100x140", b1.Dx(), b1.Dy())
	}
	text0, err := doc.Text(0)
	if err != nil {
		t.Fatalf("extract page0 text: %v", err)
	}
	if !strings.Contains(strings.Join(strings.Fields(text0), ""), "注釈テスト") {
		t.Fatalf("exported page0 text=%q want annotation text", text0)
	}

	img := rasterizeAtDPI(t, pdfData, 0, 144)
	if img.Bounds().Dx() != 160 || img.Bounds().Dy() != 240 {
		t.Fatalf("raster size=%v", img.Bounds())
	}
	sx := func(pt float64) int { return int(math.Round(pt * 2)) }
	// Background is the GoodNotes PDF page color converted to an image.
	br, bgc, bb := rgbAt(img, sx(5), sx(5))
	if br < 220 || bgc < 215 || bb < 205 {
		t.Fatalf("background=(%d,%d,%d) want light beige", br, bgc, bb)
	}
	// Imported pen stroke is blue at y=30pt.
	pr, pg, pb := rgbAt(img, sx(32), sx(30))
	if !(pb > pr+60 && pb > pg+50) {
		t.Fatalf("stroke pixel=(%d,%d,%d) want blue", pr, pg, pb)
	}
	// Imported marker stroke is translucent yellow over beige at y=45pt:
	// blue drops from the background but stays well above opaque yellow.
	mr, mg, mb := rgbAt(img, sx(40), sx(45))
	if !(mr > 225 && mg > 195 && mb > 60 && mb < 190 && bb-mb > 40) {
		t.Fatalf("marker pixel=(%d,%d,%d) background blue=%d want translucent yellow", mr, mg, mb, bb)
	}
	// Imported text is dark red glyphs in its frame.
	red := 0
	for y := sx(60); y < sx(80); y++ {
		for x := sx(10); x < sx(70); x++ {
			r, g, b := rgbAt(img, x, y)
			if r > g+40 && r > b+40 {
				red++
			}
		}
	}
	if red < 30 {
		t.Fatalf("text red pixels=%d want >= 30", red)
	}
	// Imported image annotation is green in frame [55,85,15,15].
	ir, ig, ib := rgbAt(img, sx(62), sx(92))
	if !(ig > ir+50 && ig > ib+40) {
		t.Fatalf("image annotation pixel=(%d,%d,%d) want green", ir, ig, ib)
	}
	// Second page keeps its own dimensions and light blue background.
	img2 := rasterizeAtDPI(t, pdfData, 1, 144)
	if img2.Bounds().Dx() != 200 || img2.Bounds().Dy() != 280 {
		t.Fatalf("page1 raster size=%v want 200x280", img2.Bounds())
	}
	r2, g2, b2 := rgbAt(img2, sx(5), sx(5))
	if !(b2 > r2+10 && g2 > r2+5) {
		t.Fatalf("page1 background=(%d,%d,%d) want light blue", r2, g2, b2)
	}
}
