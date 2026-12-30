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
func gnDoubleField(num int, v float64) []byte {
	out := gnTag(num, 1)
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], math.Float64bits(v))
	return append(out, buf[:]...)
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

func minimalAnnotatedBackgroundPDF() []byte {
	var b bytes.Buffer
	var offsets []int
	b.WriteString("%PDF-1.4\n")
	add := func(s string) {
		offsets = append(offsets, b.Len())
		b.WriteString(s)
	}
	add("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	add("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	add("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 80 120] /Contents 4 0 R >>\nendobj\n")
	stream := "0.96 0.94 0.90 rg 0 0 80 120 re f\n"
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
	bgPDF := minimalAnnotatedBackgroundPDF()
	imageData := solidPNG(t, 10, 10, color.RGBA{50, 180, 70, 255})
	docUUID := "DOC-UUID-ANNOT"
	pageUUID := "PAGE-UUID-ANNOT"
	entryUUID := "4F9E602E-0000-4000-8000-9E7B12F3BAFF" // derived notes suffix BA00
	attObj := "ATT-OBJ-FILE"
	fileUUID := "file-bg"
	imgAttUUID := "att-img"

	var events [][]byte
	events = append(events, gnEvent(31, docUUID, append(gnBytesField(1, []byte(docUUID)), gnBytesField(2, gnLWWString("注釈の本", 1))...)))
	att := append(gnBytesField(1, []byte(attObj)), gnBytesField(2, []byte(fileUUID))...)
	att = append(att, gnVarintField(5, uint64(len(bgPDF)))...)
	att = append(att, gnBytesField(12, append(gnVarintField(1, 1), gnVarintField(2, 1)...))...)
	events = append(events, gnEvent(6, attObj, att))
	pageObj := append(gnBytesField(1, []byte(docUUID)), gnBytesField(2, []byte(pageUUID))...)
	pageObj = append(pageObj, gnBytesField(4, []byte(attObj))...)
	pageObj = append(pageObj, gnVarintField(5, 1)...)
	dim := append(gnFloatField(1, float32(80*11.0/6.0)), gnFloatField(2, float32(120*11.0/6.0))...)
	pageObj = append(pageObj, gnBytesField(8, dim)...)
	events = append(events, gnEvent(2, pageUUID, pageObj))
	entry := append(gnBytesField(1, []byte(docUUID)), gnBytesField(2, []byte(entryUUID))...)
	entry = append(entry, gnBytesField(3, gnLWWString(pageUUID, 1))...)
	entry = append(entry, gnBytesField(4, gnLWWString("4uZpq001", 1))...)
	events = append(events, gnEvent(54, entryUUID, entry))

	elemStroke := "11111111-1111-4111-8111-111111111111"
	elemText := "33333333-3333-4333-8333-333333333333"
	elemImage := "22222222-2222-4222-8222-222222222222"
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

	textPayload := gnBytesField(1, []byte(elemText))
	textPayload = append(textPayload, gnBytesField(2, gnFrame(pt(10), pt(60), pt(60), pt(20)))...)
	textPayload = append(textPayload, gnBytesField(3, gnFrame(pt(10), pt(60), pt(60), pt(20)))...)
	textRTF := `{\rtf1\ansi{\fonttbl\f0\fnil\fcharset0 Helvetica;}{\colortbl;\red200\green20\blue20;}\pard\qc\f0\fs44\cf1 注釈テスト}`
	textPayload = append(textPayload, gnBytesField(6, []byte(textRTF))...)
	textRecord := gnBytesField(8, textPayload)

	imgPayload := gnBytesField(1, []byte(elemImage))
	imgPayload = append(imgPayload, gnBytesField(2, gnFrame(pt(55), pt(85), pt(15), pt(15)))...)
	imgPayload = append(imgPayload, gnBytesField(3, gnFrame(pt(55), pt(85), pt(15), pt(15)))...)
	imgPayload = append(imgPayload, gnBytesField(4, []byte(imgAttUUID))...)
	imageRecord := gnBytesField(1, imgPayload)

	notes := gnDelimited(
		verRecord(elemStroke, ""), strokeRecord,
		verRecord(elemText, ""), textRecord,
		verRecord(elemImage, imgAttUUID), imageRecord,
	)
	notesName := "notes/4F9E602E-0000-4000-8000-9E7B12F3BA00"
	return writeGoodNotesZip(t, map[string][]byte{
		"index.events.pb":           gnDelimited(events...),
		"attachments/" + fileUUID:   bgPDF,
		"attachments/" + imgAttUUID: imageData,
		notesName:                   notes,
	})
}

func TestGoodNotesImportAnnotatedExportRasterE2E(t *testing.T) {
	if _, _, err := defaultFontLoader().load("sans"); err != nil {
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
	if len(parsed.Pages) != 1 || len(parsed.Elements) != 3 {
		t.Fatalf("parsed pages=%d elements=%d", len(parsed.Pages), len(parsed.Elements))
	}
	var elems []json.RawMessage
	for _, el := range parsed.Elements {
		if el.PageIdx != 0 {
			t.Fatalf("element page=%d want 0", el.PageIdx)
		}
		raw, err := json.Marshal(el.Data)
		if err != nil {
			t.Fatal(err)
		}
		elems = append(elems, raw)
	}
	bgRef, ok := parsed.Pages[0].BgRef.(map[string]any)
	if !ok {
		t.Fatalf("bg ref type=%T", parsed.Pages[0].BgRef)
	}
	// Verify source fixture hash was imported into the blob store.
	if key, _ := bgRef["object_key"].(string); key == "" || !strings.HasPrefix(key, "assets/") {
		t.Fatalf("bg ref=%+v", bgRef)
	}
	pages := []pageForExport{{
		Idx: 0, WidthPt: parsed.Pages[0].WidthPt, HeightPt: parsed.Pages[0].HeightPt,
		BgRef: bgRef, Elements: elems,
	}}
	r := &exportRunner{blobs: st, cacheDir: t.TempDir()}
	key, err := r.run(ctx, "job-gn-e2e", "book-gn-e2e", "goodnotes", pages, nil)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	pdfData := readExport(t, st, key)
	if !bytes.Contains(pdfData, []byte("/Length1")) {
		t.Fatal("annotated export did not embed a font stream")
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
}
