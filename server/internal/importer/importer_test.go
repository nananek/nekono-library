package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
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
func gnEventBytes(kind int, payload []byte) []byte {
	b := pbFieldVarint(1, uint64(kind))
	b = append(b, pbFieldBytes(2, payload)...)
	return b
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

func TestParseGoodNotesSynthetic(t *testing.T) {
	pdfData := buildTwoPagePDF()
	page1ID := []byte("0123456789abcdef")
	page2ID := []byte("fedcba9876543210")
	deletedID := []byte("deletedpageid01")
	attID := []byte("att1")
	var events bytes.Buffer
	// Outer message with repeated field 1 wrapping each event.
	wrap := func(ev []byte) {
		events.Write(pbFieldBytes(1, ev))
	}
	metaPayload := append(pbFieldBytes(1, []byte("My Notes")), pbFieldBytes(2, []byte("Author Name"))...)
	wrap(gnEventBytes(1, metaPayload))
	mkPage := func(id []byte, order int, bgPage int) []byte {
		p := pbFieldBytes(1, id)
		p = append(p, pbFieldVarint(2, uint64(order))...)
		p = append(p, pbFieldDouble(3, 300)...)
		p = append(p, pbFieldDouble(4, 400)...)
		p = append(p, pbFieldVarint(5, uint64(bgPage))...)
		return gnEventBytes(54, p)
	}
	wrap(mkPage(page1ID, 1, 0))
	wrap(mkPage(page2ID, 2, 1))
	wrap(mkPage(deletedID, 0, 0))
	wrap(gnEventBytes(55, pbFieldBytes(1, deletedID)))
	bg1 := append(pbFieldBytes(1, page1ID), pbFieldBytes(2, attID)...)
	bg1 = append(bg1, pbFieldVarint(3, 0)...)
	wrap(gnEventBytes(2, bg1))
	bg2 := append(pbFieldBytes(1, page2ID), pbFieldBytes(2, attID)...)
	bg2 = append(bg2, pbFieldVarint(3, 1)...)
	wrap(gnEventBytes(2, bg2))
	att := append(pbFieldBytes(1, attID), pbFieldBytes(2, []byte("bg.pdf"))...)
	wrap(gnEventBytes(6, att))
	// Outline with LWW update.
	mkOutline := func(title string, pageID []byte, nodeID, sortKey string, lww int) []byte {
		p := pbFieldBytes(1, []byte(title))
		p = append(p, pbFieldBytes(2, pageID)...)
		p = append(p, pbFieldBytes(4, []byte(sortKey))...)
		p = append(p, pbFieldVarint(5, uint64(lww))...)
		p = append(p, pbFieldBytes(7, []byte(nodeID))...)
		return gnEventBytes(65, p)
	}
	wrap(mkOutline("Old Title", page2ID, "n1", "01", 1))
	wrap(mkOutline("第1章", page1ID, "n1", "01", 2))
	wrap(mkOutline("第2章", page2ID, "n2", "02", 1))
	zipPath := writeZip(t, map[string][]byte{
		"index.events.pb":    events.Bytes(),
		"attachments/bg.pdf": pdfData,
		"search/0001.txt":    []byte("手書き認識テスト"),
		"notes/2.rtf":        []byte(`{\rtf1\ansi\deff0 TextBox Hello}`),
	})
	sink := newMemSink()
	book, err := ParseGoodNotes(context.Background(), zipPath, sink)
	if err != nil {
		t.Fatalf("ParseGoodNotes: %v", err)
	}
	if book.Title != "My Notes" || book.Author != "Author Name" {
		t.Fatalf("meta title=%q author=%q", book.Title, book.Author)
	}
	if len(book.Pages) != 2 {
		t.Fatalf("pages=%d", len(book.Pages))
	}
	if !strings.Contains(book.Pages[0].Text, "Page One Text") {
		t.Fatalf("page0 text=%q", book.Pages[0].Text)
	}
	if !strings.Contains(book.Pages[1].Text, "Page Two Text") {
		t.Fatalf("page1 text=%q", book.Pages[1].Text)
	}
	if !strings.Contains(book.Pages[0].Text, "✍ 手書き認識テスト") {
		t.Fatalf("search text missing: %q", book.Pages[0].Text)
	}
	if !strings.Contains(book.Pages[1].Text, "TextBox Hello") {
		t.Fatalf("note text missing: %q", book.Pages[1].Text)
	}
	ref := book.Pages[0].BgRef.(map[string]any)
	if ref["kind"] != "pdf" || ref["page"] != 0 {
		t.Fatalf("bg ref=%+v", ref)
	}
	key := ref["object_key"].(string)
	if !strings.HasPrefix(key, "assets/") || len(sink.files[key]) == 0 {
		t.Fatalf("background asset missing: %q", key)
	}
	if len(book.Outline) != 2 || book.Outline[0].Title != "第1章" || book.Outline[0].PageIdx != 0 || book.Outline[1].Title != "第2章" || book.Outline[1].PageIdx != 1 {
		t.Fatalf("outline=%+v", book.Outline)
	}
	ref2 := book.Pages[1].BgRef.(map[string]any)
	if ref2["page"] != 1 {
		t.Fatalf("page2 bg page=%v", ref2["page"])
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
