package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type memSink struct {
	files map[string][]byte
	types map[string]string
}

func newMemSink() *memSink {
	return &memSink{files: map[string][]byte{}, types: map[string]string{}}
}

func (m *memSink) PutBytes(_ context.Context, data []byte, ct string) (string, error) {
	sum := sha256.Sum256(data)
	key := "assets/" + hex.EncodeToString(sum[:])
	cp := append([]byte(nil), data...)
	m.files[key] = cp
	m.types[key] = ct
	return key, nil
}

func makeImage(t *testing.T, format string, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 7), uint8(y * 5), 120, 255})
		}
	}
	var buf bytes.Buffer
	var err error
	if format == "jpeg" {
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80})
	} else {
		err = png.Encode(&buf, img)
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeZip(t *testing.T, files map[string][]byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "book.zip")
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
	f.Close()
	return p
}

func TestParseScanZIPValid(t *testing.T) {
	jpg := makeImage(t, "jpeg", 100, 200)
	pngData := makeImage(t, "png", 200, 100)
	meta := map[string]any{
		"format":   "nekono-library-scan/1",
		"title":    "書名",
		"author":   "著者",
		"language": "ja",
		"dpi":      72,
		"tags":     []string{"民事法"},
		"folder":   "演習/民事",
		"extra":    "keep me",
		"pages": []any{
			map[string]any{
				"file": "pages/0001.jpg", "text_file": "ocr/0001.txt",
				"words":    [][]float64{{0, 4, 10, 20, 30, 10}},
				"width_pt": 100.0, "height_pt": 200.0,
			},
			map[string]any{
				"file": "pages/0002.png",
				"text": "OCR テキストを直接書いてもよい",
			},
		},
		"outline": []any{
			map[string]any{"title": "第1章", "page": 1, "children": []any{
				map[string]any{"title": "節", "page": 2, "children": []any{}},
			}},
		},
	}
	metaBytes, _ := json.Marshal(meta)
	zipPath := writeZip(t, map[string][]byte{
		"meta.json":      metaBytes,
		"pages/0001.jpg": jpg,
		"pages/0002.png": pngData,
		"ocr/0001.txt":   []byte("テスト本文"),
	})
	sink := newMemSink()
	book, err := ParseScanZIP(context.Background(), zipPath, sink)
	if err != nil {
		t.Fatalf("ParseScanZIP: %v", err)
	}
	if book.Title != "書名" || book.Author != "著者" || book.SourceKind != "images" || book.Lang != "ja" {
		t.Fatalf("book meta: %+v", book)
	}
	if len(book.Pages) != 2 {
		t.Fatalf("pages=%d", len(book.Pages))
	}
	if book.Meta["extra"] != "keep me" {
		t.Fatalf("unknown field lost: %+v", book.Meta)
	}
	if book.Pages[0].Text != "テスト本文" || len(book.Pages[0].Words) != 1 {
		t.Fatalf("page0: %+v", book.Pages[0])
	}
	if book.Pages[0].Words[0].Off != 0 || book.Pages[0].Words[0].Len != 4 || book.Pages[0].Words[0].W != 30 {
		t.Fatalf("word: %+v", book.Pages[0].Words[0])
	}
	if book.Pages[1].WidthPt != 200 || book.Pages[1].HeightPt != 100 {
		t.Fatalf("dpi dimensions: %vx%v", book.Pages[1].WidthPt, book.Pages[1].HeightPt)
	}
	if book.Pages[1].Text != "OCR テキストを直接書いてもよい" {
		t.Fatalf("page1 text=%q", book.Pages[1].Text)
	}
	ref0 := book.Pages[0].BgRef.(map[string]any)
	key := ref0["object_key"].(string)
	if !strings.HasPrefix(key, "assets/") || len(sink.files[key]) != len(jpg) {
		t.Fatalf("asset missing: %q", key)
	}
	if book.CoverKey != key {
		t.Fatalf("cover=%q want %q", book.CoverKey, key)
	}
	if len(book.Outline) != 1 || book.Outline[0].Title != "第1章" || book.Outline[0].PageIdx != 0 || len(book.Outline[0].Children) != 1 || book.Outline[0].Children[0].PageIdx != 1 {
		t.Fatalf("outline=%+v", book.Outline)
	}
}

func TestParseScanZIPWebP(t *testing.T) {
	webp, err := base64.StdEncoding.DecodeString("UklGRiYAAABXRUJQVlA4TBoAAAAvD8ACEA8wKMM9tPMf8BALJvOX7g0hov+RCw==")
	if err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(map[string]any{
		"format": "nekono-library-scan/1", "title": "WebP", "dpi": 72,
		"pages": []any{map[string]any{"file": "pages/0001.webp", "text": "webp page"}},
	})
	sink := newMemSink()
	book, err := ParseScanZIP(context.Background(), writeZip(t, map[string][]byte{
		"meta.json":       meta,
		"pages/0001.webp": webp,
	}), sink)
	if err != nil {
		t.Fatalf("ParseScanZIP WebP: %v", err)
	}
	if len(book.Pages) != 1 || book.Pages[0].WidthPt != 16 || book.Pages[0].HeightPt != 12 {
		t.Fatalf("page=%+v", book.Pages)
	}
	ref := book.Pages[0].BgRef.(map[string]any)
	key := ref["object_key"].(string)
	if !bytes.Equal(sink.files[key], webp) {
		t.Fatal("WebP page bytes were not preserved")
	}
}

func TestParseScanZIPRejections(t *testing.T) {
	validMeta := func() map[string]any {
		return map[string]any{
			"format": "nekono-library-scan/1", "title": "T",
			"pages": []any{map[string]any{"file": "pages/1.jpg"}},
		}
	}
	writeMeta := func(m map[string]any) []byte { b, _ := json.Marshal(m); return b }
	img := makeImage(t, "jpeg", 10, 10)
	cases := []struct {
		name  string
		files map[string][]byte
		want  error
	}{
		{
			name:  "missing meta",
			files: map[string][]byte{"pages/1.jpg": img},
			want:  ErrInvalidBook,
		},
		{
			name: "wrong format",
			files: func() map[string][]byte {
				m := validMeta()
				m["format"] = "other/1"
				return map[string][]byte{"meta.json": writeMeta(m), "pages/1.jpg": img}
			}(),
			want: ErrInvalidBook,
		},
		{
			name: "no pages",
			files: func() map[string][]byte {
				m := validMeta()
				m["pages"] = []any{}
				return map[string][]byte{"meta.json": writeMeta(m)}
			}(),
			want: ErrInvalidBook,
		},
		{
			name:  "path traversal",
			files: map[string][]byte{"../evil": []byte("x"), "meta.json": writeMeta(validMeta()), "pages/1.jpg": img},
			want:  ErrInvalidArchive,
		},
		{
			name:  "absolute path",
			files: map[string][]byte{"/abs": []byte("x"), "meta.json": writeMeta(validMeta()), "pages/1.jpg": img},
			want:  ErrInvalidArchive,
		},
		{
			name: "missing page image",
			files: map[string][]byte{
				"meta.json": writeMeta(validMeta()),
			},
			want: ErrInvalidBook,
		},
		{
			name: "corrupt image",
			files: map[string][]byte{
				"meta.json":   writeMeta(validMeta()),
				"pages/1.jpg": []byte("not an image"),
			},
			want: ErrInvalidBook,
		},
		{
			name: "outline out of range",
			files: func() map[string][]byte {
				m := validMeta()
				m["outline"] = []any{map[string]any{"title": "X", "page": 2}}
				return map[string][]byte{"meta.json": writeMeta(m), "pages/1.jpg": img}
			}(),
			want: ErrInvalidBook,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseScanZIP(context.Background(), writeZip(t, tc.files), newMemSink())
			if err == nil || !strings.Contains(err.Error(), tc.want.Error()) {
				t.Fatalf("err=%v want %v", err, tc.want)
			}
		})
	}
}

func TestParseScanZIPSymlinkRejected(t *testing.T) {
	meta, _ := json.Marshal(map[string]any{
		"format": "nekono-library-scan/1", "title": "T",
		"pages": []any{map[string]any{"file": "pages/1.jpg"}},
	})
	p := filepath.Join(t.TempDir(), "sym.zip")
	f, _ := os.Create(p)
	zw := zip.NewWriter(f)
	h := &zip.FileHeader{Name: "link"}
	h.SetMode(os.ModeSymlink | 0o777)
	w, _ := zw.CreateHeader(h)
	_, _ = w.Write([]byte("pages/1.jpg"))
	for name, data := range map[string][]byte{"meta.json": meta, "pages/1.jpg": makeImage(t, "jpeg", 10, 10)} {
		w, _ := zw.Create(name)
		_, _ = w.Write(data)
	}
	zw.Close()
	f.Close()
	if _, err := ParseScanZIP(context.Background(), p, newMemSink()); err == nil || !strings.Contains(err.Error(), ErrInvalidArchive.Error()) {
		t.Fatalf("err=%v", err)
	}
}

func makeJPEGWithOrientation(t *testing.T, orientation int) []byte {
	t.Helper()
	base := makeImage(t, "jpeg", 40, 20)
	// TIFF little-endian IFD0 with Orientation tag.
	var tiff bytes.Buffer
	tiff.WriteString("II")
	binary.Write(&tiff, binary.LittleEndian, uint16(42))
	binary.Write(&tiff, binary.LittleEndian, uint32(8))
	binary.Write(&tiff, binary.LittleEndian, uint16(1))
	binary.Write(&tiff, binary.LittleEndian, uint16(0x0112))
	binary.Write(&tiff, binary.LittleEndian, uint16(3))
	binary.Write(&tiff, binary.LittleEndian, uint32(1))
	binary.Write(&tiff, binary.LittleEndian, uint16(orientation))
	binary.Write(&tiff, binary.LittleEndian, uint16(0))
	binary.Write(&tiff, binary.LittleEndian, uint32(0))
	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	app1 := []byte{0xFF, 0xE1}
	app1 = binary.BigEndian.AppendUint16(app1, uint16(len(payload)+2))
	app1 = append(app1, payload...)
	out := append([]byte{}, base[:2]...)
	out = append(out, app1...)
	out = append(out, base[2:]...)
	return out
}

func TestScanAppliesEXIFOrientation(t *testing.T) {
	data := makeJPEGWithOrientation(t, 6)
	if got := jpegOrientation(data); got != 6 {
		t.Fatalf("orientation=%d", got)
	}
	meta, _ := json.Marshal(map[string]any{
		"format": "nekono-library-scan/1", "title": "T", "dpi": 72,
		"pages": []any{map[string]any{"file": "pages/1.jpg"}},
	})
	zipPath := writeZip(t, map[string][]byte{"meta.json": meta, "pages/1.jpg": data})
	sink := newMemSink()
	book, err := ParseScanZIP(context.Background(), zipPath, sink)
	if err != nil {
		t.Fatal(err)
	}
	// Original is 40x20; orientation 6 swaps to 20x40.
	if book.Pages[0].WidthPt != 20 || book.Pages[0].HeightPt != 40 {
		t.Fatalf("dims=%vx%v", book.Pages[0].WidthPt, book.Pages[0].HeightPt)
	}
	key := book.Pages[0].BgRef.(map[string]any)["object_key"].(string)
	cfg, _, err := image.DecodeConfig(bytes.NewReader(sink.files[key]))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Width != 20 || cfg.Height != 40 {
		t.Fatalf("decoded dims=%dx%d", cfg.Width, cfg.Height)
	}
}

// --- protobuf helpers for goodnotes tests ---

func pbVarint(v uint64) []byte { return binary.AppendUvarint(nil, v) }
func pbTag(num, wire int) []byte {
	return pbVarint(uint64(num<<3 | wire))
}
func pbFieldVarint(num int, v uint64) []byte {
	out := pbTag(num, 0)
	return append(out, pbVarint(v)...)
}
func pbFieldBytes(num int, b []byte) []byte {
	out := pbTag(num, 2)
	out = append(out, pbVarint(uint64(len(b)))...)
	return append(out, b...)
}
func pbFieldDouble(num int, v float64) []byte {
	out := pbTag(num, 1)
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], math.Float64bits(v))
	return append(out, buf[:]...)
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
	add("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 400] /Contents 4 0 R /Resources << /Font << /F1 7 0 R >> >> >>\nendobj\n")
	s1 := "BT /F1 12 Tf 20 360 Td (Page One Text) Tj ET\n"
	add(fmt.Sprintf("4 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", len(s1), s1))
	add("5 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 400] /Contents 6 0 R /Resources << /Font << /F1 7 0 R >> >> >>\nendobj\n")
	s2 := "BT /F1 12 Tf 20 360 Td (Page Two Text) Tj ET\n"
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

func pbFieldFixed32(num int, v float32) []byte {
	out := pbTag(num, 5)
	var buf [4]byte
	binary.LittleEndian.PutUint32(buf[:], math.Float32bits(v))
	return append(out, buf[:]...)
}

func pbDelimited(records ...[]byte) []byte {
	var out []byte
	for _, r := range records {
		out = append(out, pbVarint(uint64(len(r)))...)
		out = append(out, r...)
	}
	return out
}

func lwwString(s string, counter uint64) []byte {
	ver := append(pbFieldVarint(1, counter), pbFieldVarint(2, 12345)...)
	return append(pbFieldBytes(1, []byte(s)), pbFieldBytes(2, ver)...)
}

func gnEventRecord(evType int, objUUID string, payload []byte) []byte {
	b := pbFieldBytes(1, []byte(objUUID))
	b = append(b, pbFieldBytes(evType, payload)...)
	return b
}

func gnFrame(x, y, w, h float32) []byte {
	pos := append(pbFieldFixed32(1, x), pbFieldFixed32(2, y)...)
	size := append(pbFieldFixed32(1, w), pbFieldFixed32(2, h)...)
	return append(pbFieldBytes(1, pos), pbFieldBytes(2, size)...)
}

func TestParseGoodNotesSynthetic(t *testing.T) {
	pdfData := buildTwoPagePDF()
	pdfSum := sha256.Sum256(pdfData)
	pdfKey := "assets/" + hex.EncodeToString(pdfSum[:])
	imgData := makeImage(t, "png", 30, 30)
	imgSum := sha256.Sum256(imgData)
	imgKey := "assets/" + hex.EncodeToString(imgSum[:])
	docUUID := "DOC-UUID-0000"
	pageUUID1 := "PAGE-UUID-0001"
	pageUUID2 := "PAGE-UUID-0002"
	entryUUID1 := "4F9E602E-0000-4000-8000-9E7B12F3BAFF" // last byte FF -> derived 00 (no carry)
	entryUUID2 := "4F9E602E-0000-4000-8000-9E7B12F3B234"
	deletedEntry := "DELETED-ENTRY-0001"
	elemStroke := "11111111-1111-4111-8111-111111111111"
	elemImage := "22222222-2222-4222-8222-222222222222"
	elemText := "33333333-3333-4333-8333-333333333333"
	attObjA := "ATT-OBJ-A"
	attObjB := "ATT-OBJ-B"
	fileUUID := "file-bg-1"
	imgAttUUID := "att-img-1"

	var events [][]byte
	events = append(events, gnEventRecord(31, docUUID,
		append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, lwwString("My Notes", 1))...)))
	events = append(events, gnEventRecord(60, docUUID,
		append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, lwwString("ja_JP", 1))...)))
	// Two chunk attachment objects pointing at the same 2-page PDF file.
	attPayloadA := append(pbFieldBytes(1, []byte(attObjA)), pbFieldBytes(2, []byte(fileUUID))...)
	attPayloadA = append(attPayloadA, pbFieldVarint(5, uint64(len(pdfData)))...)
	attPayloadA = append(attPayloadA, pbFieldBytes(6, []byte(docUUID))...)
	attPayloadA = append(attPayloadA, pbFieldBytes(12, append(pbFieldVarint(1, 1), pbFieldVarint(2, 1)...))...)
	events = append(events, gnEventRecord(6, attObjA, attPayloadA))
	attPayloadB := append(pbFieldBytes(1, []byte(attObjB)), pbFieldBytes(2, []byte(fileUUID))...)
	attPayloadB = append(attPayloadB, pbFieldVarint(5, uint64(len(pdfData)))...)
	attPayloadB = append(attPayloadB, pbFieldBytes(6, []byte(docUUID))...)
	attPayloadB = append(attPayloadB, pbFieldBytes(12, append(pbFieldVarint(1, 2), pbFieldVarint(2, 1)...))...)
	events = append(events, gnEventRecord(6, attObjB, attPayloadB))
	// Page objects: GoodNotes dims are PDF pt * 11/6.
	mkPageObj := func(pageUUID, attObj string, origPage int) []byte {
		p := append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, []byte(pageUUID))...)
		p = append(p, pbFieldBytes(4, []byte(attObj))...)
		p = append(p, pbFieldVarint(5, uint64(origPage))...)
		dim := append(pbFieldFixed32(1, float32(300*11.0/6.0)), pbFieldFixed32(2, float32(400*11.0/6.0))...)
		p = append(p, pbFieldBytes(8, dim)...)
		return p
	}
	events = append(events, gnEventRecord(2, pageUUID1, mkPageObj(pageUUID1, attObjA, 1)))
	events = append(events, gnEventRecord(2, pageUUID2, mkPageObj(pageUUID2, attObjB, 2)))
	// Page list entries; deleted entry has the lowest order key and must vanish.
	mkEntry := func(entry, pageUUID, order string) []byte {
		p := append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, []byte(entry))...)
		p = append(p, pbFieldBytes(3, lwwString(pageUUID, 1))...)
		p = append(p, pbFieldBytes(4, lwwString(order, 1))...)
		return p
	}
	events = append(events, gnEventRecord(54, entryUUID1, mkEntry(entryUUID1, pageUUID1, "4uZpq002")))
	events = append(events, gnEventRecord(54, entryUUID2, mkEntry(entryUUID2, pageUUID2, "4uZpq001")))
	events = append(events, gnEventRecord(54, deletedEntry, mkEntry(deletedEntry, pageUUID1, "4uZpq000")))
	events = append(events, gnEventRecord(55, deletedEntry,
		append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, []byte(deletedEntry))...)))
	// Outline with LWW title edit.
	mkOutline := func(target, item, title string, counter uint64) []byte {
		p := append(pbFieldBytes(1, []byte(target)), pbFieldBytes(2, []byte(item))...)
		p = append(p, pbFieldBytes(5, lwwString(title, counter))...)
		return p
	}
	events = append(events, gnEventRecord(65, entryUUID1, mkOutline(entryUUID1, "item-1", "Old Title", 1)))
	events = append(events, gnEventRecord(65, entryUUID2, mkOutline(entryUUID2, "item-2", "第2章", 1)))
	events = append(events, gnEventRecord(65, entryUUID1, mkOutline(entryUUID1, "item-1", "第1章", 2)))

	// Notes stream for entryUUID1: adjacent (version, payload) pairs.
	verRecord := func(elemUUID string, counter, hash uint64, att string) []byte {
		ver := append(pbFieldVarint(1, counter), pbFieldVarint(2, hash)...)
		b := append(pbFieldBytes(1, []byte(elemUUID)), pbFieldBytes(2, ver)...)
		if att != "" {
			b = append(b, pbFieldBytes(4, []byte(att))...)
		}
		b = append(b, pbFieldVarint(8, 1)...)
		b = append(b, pbFieldVarint(9, 1)...)
		return b
	}
	// bv41 raw blob with header, pen width 25.2, two raw float pairs (GN coords).
	var blob bytes.Buffer
	blob.WriteString("bv41")
	blob.Write([]byte{1, 2, 3, 4})
	blob.WriteString("vA(f)")
	blob.Write([]byte{0, 2, 0})
	_ = binary.Write(&blob, binary.LittleEndian, float32(25.2))
	blob.Write([]byte{0xFF, 0xFF, 0xFF, 0xFF})
	for _, f := range []float32{110, 110, 132, 110} {
		_ = binary.Write(&blob, binary.LittleEndian, f)
	}
	blob.Write([]byte{0xFE, 0xFF, 0xFF, 0xFF})
	blob.WriteString("bv4$")
	strokePayload := pbFieldBytes(1, []byte(elemStroke))
	strokePayload = append(strokePayload, pbFieldBytes(2, blob.Bytes())...)
	strokeColor := append(pbFieldFixed32(1, 1.0), pbFieldFixed32(4, 1.0)...)
	strokePayload = append(strokePayload, pbFieldBytes(4, strokeColor)...)
	strokeRecord := pbFieldBytes(7, strokePayload)

	imgPayload := pbFieldBytes(1, []byte(elemImage))
	imgPayload = append(imgPayload, pbFieldBytes(2, gnFrame(110, 110, 55, 55))...)
	imgPayload = append(imgPayload, pbFieldBytes(3, gnFrame(110, 110, 55, 55))...)
	imgPayload = append(imgPayload, pbFieldBytes(4, []byte(imgAttUUID))...)
	imageRecord := pbFieldBytes(1, imgPayload)

	textPayload := pbFieldBytes(1, []byte(elemText))
	textPayload = append(textPayload, pbFieldBytes(2, gnFrame(110, 110, 110, 55))...)
	textPayload = append(textPayload, pbFieldBytes(3, gnFrame(110, 110, 110, 55))...)
	textColor := pbFieldFixed32(1, 1.0)
	textPayload = append(textPayload, pbFieldBytes(4, textColor)...)
	textRTF := `{\rtf1\ansi{\fonttbl\f0\fnil\fcharset0 Helvetica;}{\colortbl;\red0\green0\blue255;}\pard\f0\fs24\cf1 Hello Note}`
	textPayload = append(textPayload, pbFieldBytes(6, []byte(textRTF))...)
	textPayload = append(textPayload, pbFieldFixed32(10, 10.0)...)
	textPayload = append(textPayload, pbFieldFixed32(27, 24.0)...)
	textRecord := pbFieldBytes(8, textPayload)

	notesData := pbDelimited(
		verRecord(elemStroke, 3, 99, ""), strokeRecord,
		verRecord(elemImage, 2, 88, imgAttUUID), imageRecord,
		verRecord(elemText, 1, 77, ""), textRecord,
	)
	notesPath1 := "notes/" + deriveUUIDFilename(entryUUID1)
	if !strings.HasSuffix(notesPath1, "BA00") {
		t.Fatalf("unexpected derived notes path %q", notesPath1)
	}
	// Handwriting recognition search file for entryUUID1.
	searchBlock := pbFieldBytes(3, []byte("手書き認識テスト"))
	searchMsg := append(pbFieldBytes(5, []byte(entryUUID1)), pbFieldBytes(6, searchBlock)...)
	searchPath := "search/" + deriveUUIDFilename(entryUUID1)

	zipPath := writeZip(t, map[string][]byte{
		"index.events.pb":           pbDelimited(events...),
		"attachments/" + fileUUID:   pdfData,
		"attachments/" + imgAttUUID: imgData,
		notesPath1:                  notesData,
		searchPath:                  searchMsg,
	})
	sink := newMemSink()
	book, err := ParseGoodNotes(context.Background(), zipPath, sink)
	if err != nil {
		t.Fatalf("ParseGoodNotes: %v", err)
	}
	if book.Title != "My Notes" || book.Author != "" || book.Lang != "ja_JP" {
		t.Fatalf("meta title=%q author=%q lang=%q", book.Title, book.Author, book.Lang)
	}
	if len(book.Pages) != 2 {
		t.Fatalf("pages=%d", len(book.Pages))
	}
	// entryUUID2 has order key 4uZpq001 so it is page 0; entryUUID1 is page 1.
	if !strings.Contains(book.Pages[0].Text, "Page Two Text") || !strings.Contains(book.Pages[1].Text, "Page One Text") {
		t.Fatalf("page texts: %q / %q", book.Pages[0].Text, book.Pages[1].Text)
	}
	if !strings.Contains(book.Pages[1].Text, "Hello Note") || !strings.Contains(book.Pages[1].Text, "✍ 手書き認識テスト") {
		t.Fatalf("page1 extras missing: %q", book.Pages[1].Text)
	}
	if book.Pages[0].WidthPt < 299 || book.Pages[0].WidthPt > 301 || book.Pages[0].HeightPt < 399 || book.Pages[0].HeightPt > 401 {
		t.Fatalf("page0 dims=%vx%v", book.Pages[0].WidthPt, book.Pages[0].HeightPt)
	}
	ref := book.Pages[1].BgRef.(map[string]any)
	pageKey, _ := ref["object_key"].(string)
	if ref["kind"] != "image" || pageKey == "" || len(sink.files[pageKey]) == 0 {
		t.Fatalf("page1 bg_ref=%+v", ref)
	}
	if !strings.HasPrefix(pageKey, "assets/") || ref["source"] == "pdf" {
		t.Fatalf("page1 bg_ref=%+v", ref)
	}
	if len(sink.files[imgKey]) == 0 {
		t.Fatalf("attachment image asset missing: %d", len(sink.files[imgKey]))
	}
	if _, exists := sink.files[pageKey]; !exists {
		t.Fatalf("page1 image asset missing: %s", pageKey)
	}
	if _, exists := sink.files[pdfKey]; exists {
		t.Fatalf("source PDF asset must not be stored: %s", pdfKey)
	}
	if len(sink.files) != 3 {
		t.Fatalf("expected 2 page images + 1 attachment, got %d", len(sink.files))
	}
	if len(book.Outline) != 2 || book.Outline[0].Title != "第2章" || book.Outline[0].PageIdx != 0 || book.Outline[1].Title != "第1章" || book.Outline[1].PageIdx != 1 {
		t.Fatalf("outline=%+v", book.Outline)
	}
	// Notes elements: stroke, image and text box on page index 1 (entryUUID1).
	if len(book.Elements) != 3 {
		t.Fatalf("elements=%d: %+v", len(book.Elements), book.Elements)
	}
	byKind := map[string]ParsedElement{}
	for _, el := range book.Elements {
		if el.PageIdx != 1 {
			t.Fatalf("element page=%d want 1", el.PageIdx)
		}
		byKind[el.Kind] = el
	}
	stroke := byKind["stroke"]
	if stroke.ElemID != elemStroke || stroke.LWWCounter != 3 || stroke.LWWHash != "99" {
		t.Fatalf("stroke meta=%+v", stroke)
	}
	sd := stroke.Data.(map[string]any)
	if sd["type"] != "stroke" || sd["tool"] != "pen" {
		t.Fatalf("stroke data=%+v", sd)
	}
	pts := sd["points"].([][]float64)
	if len(pts) != 2 {
		t.Fatalf("stroke points=%v", pts)
	}
	if math.Abs(pts[0][0]-60) > 0.1 || math.Abs(pts[0][1]-60) > 0.1 {
		t.Fatalf("stroke point0=%v", pts[0])
	}
	if math.Abs(pts[1][0]-72) > 0.1 || pts[0][2] != 1 {
		t.Fatalf("stroke point1=%v", pts[1])
	}
	img := byKind["image"]
	id := img.Data.(map[string]any)
	if id["type"] != "image" || id["attachment"] != hex.EncodeToString(imgSum[:]) {
		t.Fatalf("image data=%+v", id)
	}
	frame := id["frame"].([]float64)
	if len(frame) != 4 || math.Abs(frame[0]-60) > 0.1 || math.Abs(frame[1]-60) > 0.1 || math.Abs(frame[2]-30) > 0.1 || math.Abs(frame[3]-30) > 0.1 {
		t.Fatalf("image frame=%v", frame)
	}
	txt := byKind["text"]
	td := txt.Data.(map[string]any)
	wantFontSize := 24.0 / 2.0 * 6.0 / 11.0
	if td["type"] != "text" || td["text"] != "Hello Note" || td["font"] != "sans" {
		t.Fatalf("text data=%+v", td)
	}
	if got := td["font_size"].(float64); math.Abs(got-wantFontSize) > 1e-6 {
		t.Fatalf("text font_size=%v want %v (field10 must not be used)", got, wantFontSize)
	}
	if col := td["color"].([]float64); len(col) != 4 || col[0] != 0 || col[1] != 0 || col[2] != 1 || col[3] != 1 {
		t.Fatalf("text color=%v", col)
	}
	if td["align"] != "left" {
		t.Fatalf("text align=%v", td["align"])
	}
	tf := td["frame"].([]float64)
	if len(tf) != 4 || math.Abs(tf[0]-60) > 0.1 || math.Abs(tf[1]-60) > 0.1 || math.Abs(tf[2]-60) > 0.1 || math.Abs(tf[3]-30) > 0.1 {
		t.Fatalf("text frame=%v", tf)
	}
}

func TestDetectKind(t *testing.T) {
	dir := t.TempDir()
	pdfPath := filepath.Join(dir, "random-name.bin")
	_ = os.WriteFile(pdfPath, buildTwoPagePDF(), 0o644)
	if k, err := DetectKind(pdfPath); err != nil || k != "pdf" {
		t.Fatalf("pdf kind=%q err=%v", k, err)
	}
	meta, _ := json.Marshal(map[string]any{
		"format": "nekono-library-scan/1", "title": "T",
		"pages": []any{map[string]any{"file": "pages/1.jpg"}},
	})
	scanPath := writeZip(t, map[string][]byte{
		"meta.json": meta, "pages/1.jpg": makeImage(t, "jpeg", 10, 10),
	})
	if k, err := DetectKind(scanPath); err != nil || k != "images" {
		t.Fatalf("scan kind=%q err=%v", k, err)
	}
	gnPath := writeZip(t, map[string][]byte{"index.events.pb": []byte{0x08, 0x01}})
	if k, err := DetectKind(gnPath); err != nil || k != "goodnotes" {
		t.Fatalf("gn kind=%q err=%v", k, err)
	}
	badPath := filepath.Join(dir, "bad.txt")
	_ = os.WriteFile(badPath, []byte("hello"), 0o644)
	if _, err := DetectKind(badPath); err == nil {
		t.Fatal("expected error for unknown content")
	}
}

func TestScanSizeMismatchAddsWarning(t *testing.T) {
	meta, _ := json.Marshal(map[string]any{
		"format": "nekono-library-scan/1", "title": "T", "dpi": 72,
		"pages": []any{map[string]any{
			"file": "pages/1.jpg", "width_pt": 999.0, "height_pt": 50.0,
		}},
	})
	zipPath := writeZip(t, map[string][]byte{
		"meta.json": meta, "pages/1.jpg": makeImage(t, "jpeg", 100, 100),
	})
	book, err := ParseScanZIP(context.Background(), zipPath, newMemSink())
	if err != nil {
		t.Fatal(err)
	}
	if len(book.Warnings) == 0 {
		t.Fatal("expected size mismatch warning")
	}
	// Declared dimensions are kept; only a warning is emitted.
	if book.Pages[0].WidthPt != 999 || book.Pages[0].HeightPt != 50 {
		t.Fatalf("dims=%vx%v", book.Pages[0].WidthPt, book.Pages[0].HeightPt)
	}
}

func TestReadZipBudgetRejectsActualExpansion(t *testing.T) {
	zipPath := writeZip(t, map[string][]byte{"a.txt": []byte("0123456789"), "b.txt": []byte("abcdefghij")})
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	budget := &zipReadBudget{limit: 15}
	if _, err := readZipFileBudget(zr.File[0], 1024, budget); err != nil {
		t.Fatalf("first file: %v", err)
	}
	if _, err := readZipFileBudget(zr.File[1], 1024, budget); err == nil || !strings.Contains(err.Error(), ErrInvalidArchive.Error()) {
		t.Fatalf("expected archive limit error, got %v", err)
	}
}

func TestParseBV41PackedLineApproximation(t *testing.T) {
	var blob bytes.Buffer
	blob.WriteString("bv41")
	blob.Write([]byte{1, 2, 3, 4})
	blob.WriteString("vA(f)")
	blob.Write([]byte{0, 2, 0})
	_ = binary.Write(&blob, binary.LittleEndian, float32(20.0))
	blob.Write([]byte{0xFF, 0xFF, 0xFF, 0xFF})
	_ = binary.Write(&blob, binary.LittleEndian, float32(110))
	_ = binary.Write(&blob, binary.LittleEndian, float32(110))
	blob.Write([]byte{0x08, 0x00, 0x31})
	blob.Write([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	_ = binary.Write(&blob, binary.LittleEndian, float32(220))
	_ = binary.Write(&blob, binary.LittleEndian, float32(110))
	blob.Write([]byte{0xFE, 0xFF, 0xFF, 0xFF})
	blob.WriteString("bv4$")
	pts, width := parseBV41(blob.Bytes())
	if len(pts) < 2 {
		t.Fatalf("packed points=%v", pts)
	}
	if math.Abs(pts[0][0]-110) > 1 || math.Abs(pts[len(pts)-1][0]-220) > 1 {
		t.Fatalf("packed endpoints=%v", pts)
	}
	if math.Abs(width-20) > 0.1 {
		t.Fatalf("width=%v", width)
	}
}

func TestGoodNotesSharedPDFAttachmentReadOnce(t *testing.T) {
	pdfData := buildTwoPagePDF()
	docUUID := "DOC-SHARED"
	attObj := "ATT-SHARED-PDF"
	fileUUID := "shared-pdf-file"
	var events [][]byte
	attPayload := append(pbFieldBytes(1, []byte(attObj)), pbFieldBytes(2, []byte(fileUUID))...)
	attPayload = append(attPayload, pbFieldVarint(5, uint64(len(pdfData)))...)
	attPayload = append(attPayload, pbFieldBytes(6, []byte(docUUID))...)
	attPayload = append(attPayload, pbFieldBytes(12, append(pbFieldVarint(1, 1), pbFieldVarint(2, 2)...))...)
	events = append(events, gnEventRecord(6, attObj, attPayload))
	for i, orig := range []int{1, 2, 1} {
		pageUUID := fmt.Sprintf("PAGE-SHARED-%d", i+1)
		entryUUID := fmt.Sprintf("ENTRY-SHARED-%d", i+1)
		pagePayload := append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, []byte(pageUUID))...)
		pagePayload = append(pagePayload, pbFieldBytes(4, []byte(attObj))...)
		pagePayload = append(pagePayload, pbFieldVarint(5, uint64(orig))...)
		events = append(events, gnEventRecord(2, pageUUID, pagePayload))
		entryPayload := append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, []byte(entryUUID))...)
		entryPayload = append(entryPayload, pbFieldBytes(3, lwwString(pageUUID, 1))...)
		entryPayload = append(entryPayload, pbFieldBytes(4, lwwString(fmt.Sprintf("000%d", i+1), 1))...)
		events = append(events, gnEventRecord(54, entryUUID, entryPayload))
	}
	idxData := pbDelimited(events...)
	zipPath := writeZip(t, map[string][]byte{
		"index.events.pb":         idxData,
		"attachments/" + fileUUID: pdfData,
	})
	oldLimit := maxZipTotalUnpacked
	defer func() { maxZipTotalUnpacked = oldLimit }()
	maxZipTotalUnpacked = int64(len(idxData) + len(pdfData) + 16)
	book, err := ParseGoodNotes(context.Background(), zipPath, newMemSink())
	if err != nil {
		t.Fatalf("ParseGoodNotes with shared PDF: %v", err)
	}
	if len(book.Pages) != 3 {
		t.Fatalf("pages=%d want 3", len(book.Pages))
	}
	if !strings.Contains(book.Pages[0].Text, "Page One") || !strings.Contains(book.Pages[1].Text, "Page Two") || !strings.Contains(book.Pages[2].Text, "Page One") {
		t.Fatalf("unexpected texts: %q / %q / %q", book.Pages[0].Text, book.Pages[1].Text, book.Pages[2].Text)
	}
}

func TestGoodNotesSharedImageAttachmentReadOnce(t *testing.T) {
	imgData := makeImage(t, "png", 20, 20)
	docUUID := "DOC-SHARED-IMG"
	attObj := "ATT-SHARED-IMG"
	fileUUID := "shared-img-file"
	var events [][]byte
	attPayload := append(pbFieldBytes(1, []byte(attObj)), pbFieldBytes(2, []byte(fileUUID))...)
	attPayload = append(attPayload, pbFieldVarint(5, uint64(len(imgData)))...)
	attPayload = append(attPayload, pbFieldBytes(6, []byte(docUUID))...)
	events = append(events, gnEventRecord(6, attObj, attPayload))
	for i := 0; i < 3; i++ {
		pageUUID := fmt.Sprintf("PAGE-IMG-%d", i+1)
		entryUUID := fmt.Sprintf("ENTRY-IMG-%d", i+1)
		pagePayload := append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, []byte(pageUUID))...)
		pagePayload = append(pagePayload, pbFieldBytes(4, []byte(attObj))...)
		pagePayload = append(pagePayload, pbFieldVarint(5, 1)...)
		dim := append(pbFieldFixed32(1, 110), pbFieldFixed32(2, 110)...)
		pagePayload = append(pagePayload, pbFieldBytes(8, dim)...)
		events = append(events, gnEventRecord(2, pageUUID, pagePayload))
		entryPayload := append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, []byte(entryUUID))...)
		entryPayload = append(entryPayload, pbFieldBytes(3, lwwString(pageUUID, 1))...)
		entryPayload = append(entryPayload, pbFieldBytes(4, lwwString(fmt.Sprintf("000%d", i+1), 1))...)
		events = append(events, gnEventRecord(54, entryUUID, entryPayload))
	}
	idxData := pbDelimited(events...)
	zipPath := writeZip(t, map[string][]byte{
		"index.events.pb":         idxData,
		"attachments/" + fileUUID: imgData,
	})
	oldLimit := maxZipTotalUnpacked
	defer func() { maxZipTotalUnpacked = oldLimit }()
	maxZipTotalUnpacked = int64(len(idxData) + len(imgData) + 16)
	sink := newMemSink()
	book, err := ParseGoodNotes(context.Background(), zipPath, sink)
	if err != nil {
		t.Fatalf("ParseGoodNotes with shared image: %v", err)
	}
	if len(book.Pages) != 3 {
		t.Fatalf("pages=%d want 3", len(book.Pages))
	}
	for i, p := range book.Pages {
		ref := p.BgRef.(map[string]any)
		if ref["kind"] != "image" || ref["object_key"] == "" {
			t.Fatalf("page %d bg_ref=%+v", i, ref)
		}
	}
	if len(sink.files) != 1 {
		t.Fatalf("expected one cached image asset, got %d", len(sink.files))
	}
}

func TestParsePDFBookStoresPageImagesInsteadOfSourcePDF(t *testing.T) {
	data := buildTwoPagePDF()
	sum := sha256.Sum256(data)
	sourceKey := "assets/" + hex.EncodeToString(sum[:])
	sink := newMemSink()
	book, err := ParsePDFBook(context.Background(), data, hex.EncodeToString(sum[:]), sink)
	if err != nil {
		t.Fatalf("ParsePDFBook: %v", err)
	}
	if len(book.Pages) != 2 {
		t.Fatalf("pages=%d", len(book.Pages))
	}
	if _, exists := sink.files[sourceKey]; exists {
		t.Fatalf("source PDF asset must not be stored: %s", sourceKey)
	}
	for i, p := range book.Pages {
		ref := p.BgRef.(map[string]any)
		if ref["kind"] != "image" {
			t.Fatalf("page %d bg_ref=%+v", i, ref)
		}
		key, _ := ref["object_key"].(string)
		if key == "" || len(sink.files[key]) == 0 {
			t.Fatalf("page %d image missing: %+v", i, ref)
		}
		if ref["width_px"] != 1250 || ref["height_px"] != 1667 {
			t.Fatalf("page %d pixel dims=%v x %v", i, ref["width_px"], ref["height_px"])
		}
		if dpi, _ := ref["dpi"].(float64); dpi < 299 || dpi > 301 {
			t.Fatalf("page %d dpi=%v", i, ref["dpi"])
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(sink.files[key]))
		if err != nil || format != "jpeg" || cfg.Width != 1250 || cfg.Height != 1667 {
			t.Fatalf("page %d image format=%s cfg=%dx%d err=%v", i, format, cfg.Width, cfg.Height, err)
		}
		if !strings.Contains(p.Text, "Page") {
			t.Fatalf("page %d text=%q", i, p.Text)
		}
	}
	if len(sink.files) != 2 {
		t.Fatalf("expected exactly 2 page image assets, got %d", len(sink.files))
	}
	if book.CoverKey == "" || book.CoverKey == sourceKey {
		t.Fatalf("cover=%q", book.CoverKey)
	}
}

func gnFrameFloat64(x, y, w, h float64) []byte {
	pos := append(pbFieldDouble(1, x), pbFieldDouble(2, y)...)
	size := append(pbFieldDouble(1, w), pbFieldDouble(2, h)...)
	return append(pbFieldBytes(1, pos), pbFieldBytes(2, size)...)
}

func hexEscapedRTF(hexBytes string) string {
	var b strings.Builder
	for i := 0; i+1 < len(hexBytes); i += 2 {
		b.WriteString(`\'`)
		b.WriteString(strings.ToLower(hexBytes[i : i+2]))
	}
	return b.String()
}

const goodNotesPage33Sample = `e1xydGYxXGFuc2lcYW5zaWNwZzEyNTJcY29jb2FydGYyODIyClxjb2NvYXRleHRzY2FsaW5nMVxjb2NvYXBsYXRmb3JtMXtcZm9udHRibFxmMFxmbmlsXGZjaGFyc2V0MTI4IEhpcmFNaW5Qcm9OLVczO30Ke1xjb2xvcnRibDtccmVkMjU1XGdyZWVuMjU1XGJsdWUyNTU7XHJlZDBcZ3JlZW4wXGJsdWUwO30Ke1wqXGV4cGFuZGVkY29sb3J0Ymw7O1xjc3NyZ2JcYzBcYzBcYzA7fQpccGFyZFx0eDU2MFx0eDExMjBcdHgxNjgwXHR4MjI0MFx0eDI4MDBcdHgzMzYwXHR4MzkyMFx0eDQ0ODBcdHg1MDQwXHR4NTYwMFx0eDYxNjBcdHg2NzIwXHNsLTI0MFxwYXJ0aWdodGVuZmFjdG9yMAoKXGYwXGZzMjQgXGNmMiBcJzkwXCc1ZVwnOGVcJ2MwXCc5NFwnYWRcJzhjXCdhOVwnODJcJ2M2XCc5MFwnNmNcJzhjXCdhMFwnOTVcJ2RiXCc4ZlwnZTF9`

func TestGoodNotesRTFSampleCP932(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(goodNotesPage33Sample)
	if err != nil {
		t.Fatal(err)
	}
	if got := rtfToText(string(raw)); got != "真実発見と人権保障" {
		t.Fatalf("page33 text=%q", got)
	}
	if got := extractNotesText(append([]byte{0, 1, 2}, raw...)); got != "真実発見と人権保障" {
		t.Fatalf("extractNotesText page33=%q", got)
	}

	wantTexts := map[string]string{
		`94c68ddf82cc8fd896be82aa82a082c182bd82c682ab82be82af974c8ddf82e78cb491a596b38ddf`:                                                                 "犯罪の証明があったときだけ有罪ら原則無罪",
		`917b8db894e497e182cc8cb491a582e091c3939682b782e982aa814192ca8fed82cd82b182ea82e782c98b7a8efb82b382ea82e982bd82df96e291e882c982c882e782c882a28142`: "捜査比例の原則も妥当するが、通常はこれらに吸収されるため問題にならない。",
	}
	for hexBytes, want := range wantTexts {
		rtf := `{\rtf1\ansi{\fonttbl\f0\fnil\fcharset128 HiraginoMinchoProN-W3;}\fs24 ` + hexEscapedRTF(hexBytes) + `}`
		if got := rtfToText(rtf); got != want {
			t.Fatalf("cp932 text=%q want %q", got, want)
		}
	}
}

func TestGoodNotesRTFMissingColorDefaultsBlack(t *testing.T) {
	rtf := `{\rtf1\ansi{\fonttbl\f0\fnil Helvetica;}\pard\f0\fs24 No Color}`
	data := parseGNTextElementData(t, "38383838-3838-4838-8838-383838383838", rtf, 0, 0)
	assertGNTextStyle(t, data, "No Color", "sans", "left", (24.0/2.0)*6.0/11.0, [4]float64{0, 0, 0, 1})
}

func TestParseGoodNotesType30TitleFallback(t *testing.T) {
	imgData := makeImage(t, "png", 20, 20)
	docUUID := "DOC-TYPE30"
	attObj := "ATT-TYPE30"
	fileUUID := "type30-file"
	pageUUID := "PAGE-TYPE30"
	entryUUID := "ENTRY-TYPE30"
	var events [][]byte
	type30Payload := append(pbFieldBytes(1, []byte(docUUID)),
		pbFieldBytes(2, lwwString("folder/type30 fallback title.goodnotes", 1))...)
	events = append(events, gnEventRecord(30, docUUID, type30Payload))
	attPayload := append(pbFieldBytes(1, []byte(attObj)), pbFieldBytes(2, []byte(fileUUID))...)
	attPayload = append(attPayload, pbFieldVarint(5, uint64(len(imgData)))...)
	attPayload = append(attPayload, pbFieldBytes(6, []byte(docUUID))...)
	events = append(events, gnEventRecord(6, attObj, attPayload))
	pagePayload := append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, []byte(pageUUID))...)
	pagePayload = append(pagePayload, pbFieldBytes(4, []byte(attObj))...)
	pagePayload = append(pagePayload, pbFieldVarint(5, 1)...)
	events = append(events, gnEventRecord(2, pageUUID, pagePayload))
	entryPayload := append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, []byte(entryUUID))...)
	entryPayload = append(entryPayload, pbFieldBytes(3, lwwString(pageUUID, 1))...)
	entryPayload = append(entryPayload, pbFieldBytes(4, lwwString("0001", 1))...)
	events = append(events, gnEventRecord(54, entryUUID, entryPayload))
	zipPath := writeZip(t, map[string][]byte{
		"index.events.pb":         pbDelimited(events...),
		"attachments/" + fileUUID: imgData,
	})
	book, err := ParseGoodNotes(context.Background(), zipPath, newMemSink())
	if err != nil {
		t.Fatalf("ParseGoodNotes type30 fallback: %v", err)
	}
	if book.Title != "type30 fallback title" {
		t.Fatalf("title=%q want %q", book.Title, "type30 fallback title")
	}
}

func parseGNTextElementData(t *testing.T, elemID, rtf string, field10, field27 float64) map[string]any {
	t.Helper()
	ver := append(pbFieldBytes(1, []byte(elemID)), pbFieldBytes(2, append(pbFieldVarint(1, 1), pbFieldVarint(2, 55)...))...)
	payload := pbFieldBytes(1, []byte(elemID))
	payload = append(payload, pbFieldBytes(2, gnFrameFloat64(203.35, 237.30, 69.82, 20.73))...)
	payload = append(payload, pbFieldBytes(3, gnFrameFloat64(208.81, 242.76, 58.91, 9.82))...)
	// Field 4 is a partial GoodNotes color structure in real samples and must
	// not be used for text color.
	weirdColor := append(pbFieldFixed32(1, 1.0), pbFieldFixed32(4, 1.0)...)
	payload = append(payload, pbFieldBytes(4, weirdColor)...)
	payload = append(payload, pbFieldBytes(6, []byte(rtf))...)
	if field10 > 0 {
		payload = append(payload, pbFieldFixed32(10, float32(field10))...)
	}
	if field27 > 0 {
		payload = append(payload, pbFieldFixed32(27, float32(field27))...)
	}
	notes := pbDelimited(ver, pbFieldBytes(8, payload))
	elems, _ := parseGNNotes(notes, 0, func(string) (string, bool) { return "", false })
	if len(elems) != 1 {
		t.Fatalf("elements=%+v", elems)
	}
	data, ok := elems[0].Data.(map[string]any)
	if !ok {
		t.Fatalf("data=%T", elems[0].Data)
	}
	return data
}

func assertGNTextStyle(t *testing.T, data map[string]any, wantText, wantFont, wantAlign string, wantSize float64, wantColor [4]float64) {
	t.Helper()
	if data["text"] != wantText {
		t.Fatalf("text=%v want %q", data["text"], wantText)
	}
	if data["font"] != wantFont {
		t.Fatalf("font=%v want %q", data["font"], wantFont)
	}
	if data["align"] != wantAlign {
		t.Fatalf("align=%v want %q", data["align"], wantAlign)
	}
	if got := data["font_size"].(float64); math.Abs(got-wantSize) > 1e-6 {
		t.Fatalf("font_size=%v want %v", got, wantSize)
	}
	col, _ := data["color"].([]float64)
	if len(col) != 4 {
		t.Fatalf("color=%v", data["color"])
	}
	for i := range wantColor {
		if math.Abs(col[i]-wantColor[i]) > 1e-6 {
			t.Fatalf("color=%v want %v", col, wantColor)
		}
	}
}

func TestGoodNotesTextStyleFromRTFSamples(t *testing.T) {
	wantSize := (24.0 / 2.0) * 6.0 / 11.0
	black := [4]float64{0, 0, 0, 1}
	page33, err := base64.StdEncoding.DecodeString(goodNotesPage33Sample)
	if err != nil {
		t.Fatal(err)
	}
	data := parseGNTextElementData(t, "33333333-3333-4333-8333-333333333333", string(page33), 10, 24)
	assertGNTextStyle(t, data, "真実発見と人権保障", "serif", "left", wantSize, black)
	frame := data["frame"].([]float64)
	wantFrame := []float64{203.35 * 6.0 / 11.0, 237.30 * 6.0 / 11.0, 69.82 * 6.0 / 11.0, 20.73 * 6.0 / 11.0}
	for i := range wantFrame {
		if math.Abs(frame[i]-wantFrame[i]) > 1e-6 {
			t.Fatalf("page33 frame=%v want %v", frame, wantFrame)
		}
	}

	samples := []struct {
		id   string
		hex  string
		want string
	}{
		{
			id:   "34343434-3434-4434-8434-343434343434",
			hex:  `94c68ddf82cc8fd896be82aa82a082c182bd82c682ab82be82af974c8ddf82e78cb491a596b38ddf`,
			want: "犯罪の証明があったときだけ有罪ら原則無罪",
		},
		{
			id:   "35353535-3535-4535-8535-353535353535",
			hex:  `917b8db894e497e182cc8cb491a582e091c3939682b782e982aa814192ca8fed82cd82b182ea82e782c98b7a8efb82b382ea82e982bd82df96e291e882c982c882e782c882a28142`,
			want: "捜査比例の原則も妥当するが、通常はこれらに吸収されるため問題にならない。",
		},
	}
	for _, sample := range samples {
		rtf := `{\rtf1\ansi{\fonttbl\f0\fnil\fcharset128 HiraMinProN-W3;}{\colortbl;\red255\green255\blue255;\red0\green0\blue0;}\pard\f0\fs24\cf2 ` + hexEscapedRTF(sample.hex) + `}`
		data := parseGNTextElementData(t, sample.id, rtf, 10, 24)
		assertGNTextStyle(t, data, sample.want, "serif", "left", wantSize, black)
	}

	// Without \fs, field 27 is the half-point fallback; field 10 is padding.
	noFS := `{\rtf1\ansi{\fonttbl\f0\fnil\fcharset0 Helvetica;}No FS}`
	data = parseGNTextElementData(t, "36363636-3636-4636-8636-363636363636", noFS, 10, 24)
	assertGNTextStyle(t, data, "No FS", "sans", "left", wantSize, black)
}

func TestGoodNotesTextStyleColorsAlignmentAndFonts(t *testing.T) {
	cases := []struct {
		name      string
		rtf       string
		wantText  string
		wantFont  string
		wantAlign string
		wantSize  float64
		wantColor [4]float64
	}{
		{
			name:      "red center sans",
			rtf:       `{\rtf1\ansi{\fonttbl\f0\fnil Helvetica;}{\colortbl;\red255\green0\blue0;}\pard\qc\f0\fs32\cf1 中央}`,
			wantText:  "中央",
			wantFont:  "sans",
			wantAlign: "center",
			wantSize:  (32.0 / 2.0) * 6.0 / 11.0,
			wantColor: [4]float64{1, 0, 0, 1},
		},
		{
			name:      "blue right serif",
			rtf:       `{\rtf1\ansi{\fonttbl\f0\fnil HiraMinProN-W3;}{\colortbl;\red0\green128\blue255;}\pard\qr\f0\fs20\cf1 右}`,
			wantText:  "右",
			wantFont:  "serif",
			wantAlign: "right",
			wantSize:  (20.0 / 2.0) * 6.0 / 11.0,
			wantColor: [4]float64{0, 128.0 / 255.0, 1, 1},
		},
		{
			name:      "justified is left",
			rtf:       `{\rtf1\ansi{\fonttbl\f0\fnil Hiragino Kaku Gothic ProN;}\pard\qj\f0\fs24 両端}`,
			wantText:  "両端",
			wantFont:  "sans",
			wantAlign: "left",
			wantSize:  24.0 / 2.0 * 6.0 / 11.0,
			wantColor: [4]float64{0, 0, 0, 1},
		},
		{
			name:      "default black left",
			rtf:       `{\rtf1\ansi{\fonttbl\f0\fnil Times New Roman;}\f0\fs24 Plain}`,
			wantText:  "Plain",
			wantFont:  "serif",
			wantAlign: "left",
			wantSize:  24.0 / 2.0 * 6.0 / 11.0,
			wantColor: [4]float64{0, 0, 0, 1},
		},
		{
			name:      "rounded font",
			rtf:       `{\rtf1\ansi{\fonttbl\f0\fnil HiraMaruProN-W4;}\f0\fs24 丸}`,
			wantText:  "丸",
			wantFont:  "rounded",
			wantAlign: "left",
			wantSize:  24.0 / 2.0 * 6.0 / 11.0,
			wantColor: [4]float64{0, 0, 0, 1},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := parseGNTextElementData(t, "37373737-3737-4737-8737-373737373737", tc.rtf, 10, 24)
			assertGNTextStyle(t, data, tc.wantText, tc.wantFont, tc.wantAlign, tc.wantSize, tc.wantColor)
		})
	}

	for name, want := range map[string]string{
		"HiraMinProN-W3":            "serif",
		"Hiragino Mincho ProN":      "serif",
		"ヒラギノ明朝 ProN":               "serif",
		"ヒラギノ明朝":                    "serif",
		"Times New Roman":           "serif",
		"Noto Serif JP":             "serif",
		"HiraMaru":                  "rounded",
		"HiraMaruProN-W4":           "rounded",
		"Hiragino Maru Gothic ProN": "rounded",
		"ヒラギノ丸ゴ ProN":               "rounded",
		"丸ゴシック":                     "rounded",
		"M PLUS Rounded 1c":         "rounded",
		"Noto Sans JP":              "sans",
		"Helvetica":                 "sans",
		"Hiragino Sans":             "sans",
		"Hiragino Kaku Gothic ProN": "sans",
		"":                          "sans",
	} {
		if got := rtfFontFamily(name); got != want {
			t.Fatalf("rtfFontFamily(%q)=%q want %q", name, got, want)
		}
	}
}

func TestGoodNotesRTFDominantRunStyle(t *testing.T) {
	firstLonger := `{\rtf1\ansi{\fonttbl\f0\fnil Helvetica;}{\colortbl;\red255\green0\blue0;\red0\green0\blue255;}\pard\qc\f0\fs24\cf1 FIRST\f0\fs36\cf2 X}`
	_, style := decodeRTFText(firstLonger)
	if style.Align != "center" || style.FontSizeHalf != 24 || style.Color != [4]float64{1, 0, 0, 1} {
		t.Fatalf("first longer style=%+v", style)
	}
	secondLonger := `{\rtf1\ansi{\fonttbl\f0\fnil Helvetica;}{\colortbl;\red255\green0\blue0;\red0\green0\blue255;}\pard\ql\f0\fs24\cf1 A\qr\fs36\cf2 SECOND}`
	_, style = decodeRTFText(secondLonger)
	if style.Align != "right" || style.FontSizeHalf != 36 || style.Color != [4]float64{0, 0, 1, 1} {
		t.Fatalf("second longer style=%+v", style)
	}
	tie := `{\rtf1\ansi{\fonttbl\f0\fnil Helvetica;}{\colortbl;\red255\green0\blue0;\red0\green0\blue255;}\f0\fs24\cf1 AB\fs36\cf2 CD}`
	_, style = decodeRTFText(tie)
	if style.FontSizeHalf != 24 || style.Color != [4]float64{1, 0, 0, 1} {
		t.Fatalf("tie style=%+v", style)
	}
}

func TestGoodNotesRTFUnicodeAndCharsetFallback(t *testing.T) {
	cases := []struct {
		name string
		rtf  string
		want string
	}{
		{
			name: "cp1252",
			rtf:  `{\rtf1\ansi{\fonttbl\f0\fnil\fcharset0 Helvetica;}Caf\'e9}`,
			want: "Café",
		},
		{
			name: "unicode snowman and negative",
			rtf:  `{\rtf1\ansi \u9731? \u-10179?\u-8704?}`,
			want: "☃ 😀",
		},
		{
			name: "lone surrogate",
			rtf:  `{\rtf1\ansi \u-10179?}`,
			want: "\uFFFD",
		},
		{
			name: "controls and escapes",
			rtf:  `{\rtf1\ansi A\par B\line C\tab D\\E\{F\}}`,
			want: "A\nB\nC\tD\\E{F}",
		},
		{
			name: "unknown charset cp932 fallback",
			rtf:  `{\rtf1\ansi{\fonttbl\f0\fnil\fcharset999 Unknown;}` + hexEscapedRTF("905e8ec094ad8ca982c6906c8ca095db8fe1") + `}`,
			want: "真実発見と人権保障",
		},
		{
			name: "no font table cp932 fallback",
			rtf:  `{\rtf1\ansi ` + hexEscapedRTF("905e8ec094ad8ca982c6906c8ca095db8fe1") + `}`,
			want: "真実発見と人権保障",
		},
		{
			name: "unknown charset cp1252 fallback",
			rtf:  `{\rtf1\ansi{\fonttbl\f0\fnil\fcharset999 Unknown;}Caf\'e9}`,
			want: "Café",
		},
		{
			name: "font switching",
			rtf:  `{\rtf1\ansi{\fonttbl\f0\fnil\fcharset0 Helvetica;\f1\fnil\fcharset128 Hiragino;}Caf\'e9 \f1 ` + hexEscapedRTF("905e8ec094ad8ca982c6906c8ca095db8fe1") + `}`,
			want: "Café 真実発見と人権保障",
		},
		{
			name: "utf8 fallback",
			rtf:  "{\\rtf1\\ansi 日本語の本文}",
			want: "日本語の本文",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rtfToText(tc.rtf); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

func TestParseGNFrameFieldPriorityAndCenterFallback(t *testing.T) {
	sub := append(
		pbFieldBytes(2, gnFrameFloat64(203.35, 237.30, 69.82, 20.73)),
		pbFieldBytes(3, gnFrameFloat64(208.81, 242.76, 58.91, 9.82))...,
	)
	subFields, err := parsePBFields(sub)
	if err != nil {
		t.Fatal(err)
	}
	frame, ok := parseGNFrame(subFields)
	if !ok || len(frame) != 4 {
		t.Fatalf("parseGNFrame=%v ok=%v", frame, ok)
	}
	want := []float64{203.35 * 6.0 / 11.0, 237.30 * 6.0 / 11.0, 69.82 * 6.0 / 11.0, 20.73 * 6.0 / 11.0}
	for i := range want {
		if math.Abs(frame[i]-want[i]) > 1e-6 {
			t.Fatalf("field2 frame[%d]=%v want %v (all=%v)", i, frame[i], want[i], frame)
		}
	}

	centerOnly := pbFieldBytes(3, gnFrameFloat64(208.81, 242.76, 58.91, 9.82))
	centerFields, err := parsePBFields(centerOnly)
	if err != nil {
		t.Fatal(err)
	}
	frame, ok = parseGNFrame(centerFields)
	if !ok || len(frame) != 4 {
		t.Fatalf("field3 frame=%v ok=%v", frame, ok)
	}
	want = []float64{(208.81 - 58.91/2) * 6.0 / 11.0, (242.76 - 9.82/2) * 6.0 / 11.0, 58.91 * 6.0 / 11.0, 9.82 * 6.0 / 11.0}
	for i := range want {
		if math.Abs(frame[i]-want[i]) > 1e-6 {
			t.Fatalf("field3 frame[%d]=%v want %v (all=%v)", i, frame[i], want[i], frame)
		}
	}
}

const (
	bv41Page38None2617 = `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`
	bv41Page38None802  = `YnY0MdoDAAASAwAA8wF0cGwA2gMAAHZBKHYpQSh1BAAADAAABAAEEAAECABwdikAAgAHAAEAFwECAPEMAwAAAOaWA0QUC0NDTa5IPyQAAABMHAREeBJHEAD1fGtEBERVCUlD4udNPwhgBERuY0pDdiFTP6CeBERw60xDPH1ZPzfdBERzc09DA9lfP07zBETp1FBDHDVoP2YJBURfNlJDNJFwP30fBUTsXFND0fZ1P5Q1BUR4g1RDblx7P6BABUQcb1VD0G+BPyJRBURAz1ZDajGFP8FABURmL1hDP6gxPwYAAAAHAAUCABAgxQBjAAIAAgADBgATAAwADwoAF/AlDAAAAFZqA0RIZ0NDKBMERBpFSUO7awRE9TdNQ666BEQNCFFDSuQERHSfU0PIAAVEe5lVQ3cA8WRUAAAAPZADRGGMREMitQNE47NFQ+fWA0QD4UZDV+0DRBOpR0MPAwREMnRIQzoTBET8RUlD22IEREbpR0NSSwREeRBHQ+syBESCOkZD8Q8ERM8HRUMu6gNEOtpDQ3XDA0TcrkJDDy0ERK6aSkNYTARE/elLmADxTPc3TUMEsQRESVdLQ+qQBER1EkpDOnUEROrHSEO0iQRE7HZOQ+KnBET6uk9DrboERAoIUUNvEwVE4jtPQ13yBETI6U1DKdEERDObTEM8xwREc+ZRQ9/UBETuw1LoAPhxcp9TQ0xJBUT7P1JD4zkFRCJsUUNJKwVEbpdQQ+vvBEQHRVRDEvoERMbsVEOsAAVE1JZVQ551BUTsfVRDgWgFRAvHU0MRWgVEIBJTQwkKBUSfeFZDsBAFRHtZV0NwFAVELztYQw6HBURSd1dDj44FRNpQVkP5fwVEFDpVQzwAAABoAoj07DVAjT2jvpgCiC539L6tgipAeAKIqwwyQO93wb48AIi5iaW+rDY2QIgCiKDaOkCuLYm+PAAAOABIOA0yQJgCiL+IN0BsNp6+PACI7zGJvpTZOkCoAogkND9AUOhdvjwAiHE0nr4/iDdAuAKIMtBEQBVV3j48AICcQlO+Aoo+QIACBoYDBQIAUAABAAEAYnY0JA==`
	bv41Page39Raw322   = `YnY0MXoBAAAyAQAA8wZ0cGwAegEAAHZ1QSh2KUEoUyh1dSkIAAAKAOB2QShmKQACAAAAwEESAAEAHwECABDxKgAAzGQBRDUEHUQRAAAASSMDREBmHESzAwRE2j0cROidBEQYIhxE/MUFRJXqG0QP7gZEErMbRJqUBwgAMSQ7CAgA8UQuzwhE5qwbRDdjCUS7phtEFvEJRJCgG0T0fgpEZZobRKgGC0QOjhtEXI4LRLiBG0QPFgxEjXsbRMKdDERidRtESh8NRDdvG0TToA1EDGkbRIYoDggAIjqwCAAxwjEPEAAiS7MIADHTNBAQACJbtggAMY4rERAAIsCgCAAxxw8SEAAizn4IACJU2wgAMdo3ExgAIt+BCAAi5MsIAPAP5vATRN89G0T4JRRE9P8aRD4CFEQeHRpEAQAAAAAAYnY0JA==`
)

func decodeBV41Sample(t *testing.T, b64 string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("base64: %v", err)
	}
	return b
}

func gnStrokeNotesForBlob(elemID string, blob []byte) []byte {
	ver := append(pbFieldBytes(1, []byte(elemID)), pbFieldBytes(2, append(pbFieldVarint(1, 1), pbFieldVarint(2, 55)...))...)
	payload := pbFieldBytes(1, []byte(elemID))
	payload = append(payload, pbFieldBytes(2, blob)...)
	color := append(pbFieldFixed32(1, 0.2), pbFieldFixed32(2, 0.3)...)
	color = append(color, pbFieldFixed32(3, 0.4)...)
	color = append(color, pbFieldFixed32(4, 1.0)...)
	payload = append(payload, pbFieldBytes(4, color)...)
	return pbDelimited(ver, pbFieldBytes(7, payload))
}

func makeBV41Blob(width float32, body ...float32) []byte {
	var blob bytes.Buffer
	blob.WriteString("bv41")
	blob.Write([]byte{0x18, 0x0e, 0x00, 0x00})
	blob.WriteString("vA(f)")
	blob.Write([]byte{0, 2, 0})
	_ = binary.Write(&blob, binary.LittleEndian, width)
	for _, v := range body {
		_ = binary.Write(&blob, binary.LittleEndian, v)
	}
	blob.WriteString("bv4$")
	return blob.Bytes()
}

func TestParseBV41RealSamples(t *testing.T) {
	noneBlobs := []struct {
		name string
		b64  string
	}{
		{"2617B", bv41Page38None2617},
		{"802B", bv41Page38None802},
	}
	for _, tc := range noneBlobs {
		t.Run("page38_"+tc.name, func(t *testing.T) {
			blob := decodeBV41Sample(t, tc.b64)
			if len(blob) < 400 {
				t.Fatalf("unexpected sample length %d", len(blob))
			}
			pts, _ := parseBV41(blob)
			if len(pts) != 0 {
				t.Fatalf("None blob produced points: %v", pts)
			}
			elems, _ := parseGNNotes(gnStrokeNotesForBlob("44444444-4444-4444-8444-444444444444", blob), 0, func(string) (string, bool) { return "", false })
			if len(elems) != 0 {
				t.Fatalf("None blob must not produce an element: %+v", elems)
			}
		})
	}

	blob := decodeBV41Sample(t, bv41Page39Raw322)
	pts, width := parseBV41(blob)
	if math.Abs(width-24.0) > 1e-4 {
		t.Fatalf("page39 width=%v", width)
	}
	if len(pts) != 19 {
		t.Fatalf("page39 points=%d want 19: %v", len(pts), pts)
	}
	wantFirst := [2]float64{517.574951171875, 628.0657348632812}
	wantLast := [2]float64{592.0350341796875, 616.4549560546875}
	if math.Abs(pts[0][0]-wantFirst[0]) > 1e-4 || math.Abs(pts[0][1]-wantFirst[1]) > 1e-4 {
		t.Fatalf("page39 first=%v want %v", pts[0], wantFirst)
	}
	if math.Abs(pts[len(pts)-1][0]-wantLast[0]) > 1e-4 || math.Abs(pts[len(pts)-1][1]-wantLast[1]) > 1e-4 {
		t.Fatalf("page39 last=%v want %v", pts[len(pts)-1], wantLast)
	}
	maxManhattan := 0.0
	for i, p := range pts {
		if p[0] < 10 || p[0] > 1300 || p[1] < 10 || p[1] > 1300 {
			t.Fatalf("page39 point %d out of range: %v", i, p)
		}
		if i > 0 {
			step := math.Abs(p[0]-pts[i-1][0]) + math.Abs(p[1]-pts[i-1][1])
			if step > maxManhattan {
				maxManhattan = step
			}
			if step > 50 {
				t.Fatalf("page39 abnormal jump at %d: %v -> %v (step=%v)", i, pts[i-1], p, step)
			}
		}
	}
	if maxManhattan > 50 || !bv41IsSmooth(pts, 40) {
		t.Fatalf("page39 segment not smooth: maxManhattan=%v smooth=%v", maxManhattan, bv41IsSmooth(pts, 40))
	}
	elems, _ := parseGNNotes(gnStrokeNotesForBlob("45454545-4545-4545-8545-454545454545", blob), 0, func(string) (string, bool) { return "", false })
	if len(elems) != 1 {
		t.Fatalf("page39 elements=%+v", elems)
	}
	data := elems[0].Data.(map[string]any)
	outPts := data["points"].([][]float64)
	if len(outPts) != 19 {
		t.Fatalf("page39 output points=%d", len(outPts))
	}
	if math.Abs(outPts[0][0]-wantFirst[0]*6.0/11.0) > 1e-4 || math.Abs(outPts[0][1]-wantFirst[1]*6.0/11.0) > 1e-4 {
		t.Fatalf("page39 output first=%v", outPts[0])
	}
	if math.Abs(data["width"].(float64)-24.0*6.0/11.0) > 1e-4 {
		t.Fatalf("page39 output width=%v", data["width"])
	}
}

func TestBV41IsSmoothBoundary(t *testing.T) {
	if bv41IsSmooth(nil, 40) {
		t.Fatal("empty points must not be smooth")
	}
	if bv41IsSmooth([][2]float64{{0, 0}}, 40) {
		t.Fatal("single point must not be smooth")
	}
	pts := [][2]float64{{0, 0}, {10, 0}, {30, 0}}
	if bv41IsSmooth(pts, 15) {
		t.Fatal("median 15 at threshold 15 must be false")
	}
	if !bv41IsSmooth(pts, 15.1) {
		t.Fatal("median 15 below threshold 15.1 must be true")
	}
}

func TestParseBV41RejectsOutOfRangeAndDegenerateRuns(t *testing.T) {
	// Floating-point values resembling a zigzag from a degenerate blob must
	// not be accepted just because each 4-byte word is a finite float.
	bad := makeBV41Blob(20, 1.04, 506.09, 1.02, 228.16, 2.0, 508.44, 1.5, 230.81)
	if pts, _ := parseBV41(bad); len(pts) >= 2 {
		t.Fatalf("out-of-range blob produced points: %v", pts)
	}
	// A valid continuous segment after leading out-of-range values is retained
	// and starts at the valid point.
	good := makeBV41Blob(20, 1928.0, 700.0, 0.0, 0.0, 200.0, 300.0, 210.0, 305.0, 220.0, 310.0)
	pts, _ := parseBV41(good)
	if len(pts) < 2 {
		t.Fatalf("valid synthetic segment rejected: %v", pts)
	}
	for i, p := range pts {
		if p[0] < 10 || p[0] > 1300 || p[1] < 10 || p[1] > 1300 {
			t.Fatalf("synthetic point %d out of range: %v", i, p)
		}
	}
	first := pts[0]
	if math.Abs(first[0]-200) > 1e-3 || math.Abs(first[1]-300) > 1e-3 {
		t.Fatalf("synthetic first=%v want (200,300)", first)
	}
	// A raw segment with only one point is not emitted as an element.
	onePoint := makeBV41Blob(20, 200.0, 300.0)
	if pts, _ := parseBV41(onePoint); len(pts) >= 2 {
		t.Fatalf("single-point blob should yield no drawable segment: %v", pts)
	}
}

func TestParseGoodNotesMarkerPackedCoordinates(t *testing.T) {
	elemID := "44444444-4444-4444-8444-444444444444"
	var blob bytes.Buffer
	blob.WriteString("bv41")
	blob.Write([]byte{1, 2, 3, 4})
	blob.WriteString("vA(f)")
	blob.Write([]byte{0, 2, 0})
	_ = binary.Write(&blob, binary.LittleEndian, float32(24.0))
	blob.Write([]byte{0xFF, 0xFF, 0xFF, 0xFF})
	_ = binary.Write(&blob, binary.LittleEndian, float32(189.931900))
	_ = binary.Write(&blob, binary.LittleEndian, float32(677.281738))
	blob.Write([]byte{0x08, 0x00, 0x31})
	blob.Write(make([]byte, 12))
	_ = binary.Write(&blob, binary.LittleEndian, float32(210.0))
	_ = binary.Write(&blob, binary.LittleEndian, float32(690.0))
	blob.Write([]byte{0xFE, 0xFF, 0xFF, 0xFF})
	blob.WriteString("bv4$")

	ver := append(pbFieldBytes(1, []byte(elemID)), pbFieldBytes(2, append(pbFieldVarint(1, 1), pbFieldVarint(2, 55)...))...)
	strokePayload := pbFieldBytes(1, []byte(elemID))
	strokePayload = append(strokePayload, pbFieldBytes(2, blob.Bytes())...)
	color := append(pbFieldFixed32(1, 0.2), pbFieldFixed32(2, 0.3)...)
	color = append(color, pbFieldFixed32(3, 0.4)...)
	color = append(color, pbFieldFixed32(4, 0.5)...)
	strokePayload = append(strokePayload, pbFieldBytes(4, color)...)
	notesData := pbDelimited(ver, pbFieldBytes(7, strokePayload))

	elems, _ := parseGNNotes(notesData, 0, func(string) (string, bool) { return "", false })
	if len(elems) != 1 {
		t.Fatalf("elements=%+v", elems)
	}
	data, ok := elems[0].Data.(map[string]any)
	if !ok {
		t.Fatalf("data=%T", elems[0].Data)
	}
	if data["tool"] != "marker" {
		t.Fatalf("tool=%v", data["tool"])
	}
	width, _ := data["width"].(float64)
	if math.Abs(width-24.0*6.0/11.0) > 0.01 {
		t.Fatalf("width=%v want %v", width, 24.0*6.0/11.0)
	}
	col, _ := data["color"].([]float64)
	if len(col) != 4 || math.Abs(col[3]-0.5) > 1e-6 {
		t.Fatalf("color=%v", col)
	}
	pts, _ := data["points"].([][]float64)
	if len(pts) < 2 {
		t.Fatalf("points=%v", pts)
	}
	if math.Abs(pts[0][0]-103.60) > 0.05 || math.Abs(pts[0][1]-369.43) > 0.05 {
		t.Fatalf("point0=%v want x~103.60 y~369.43 (all=%v)", pts[0], pts)
	}
}
