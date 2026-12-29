package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestParseScanZIPSanitizesNULAndInvalidUTF8(t *testing.T) {
	jpg := makeImage(t, "jpeg", 20, 20)
	pngData := makeImage(t, "png", 20, 20)
	meta := map[string]any{
		"format":   "nekono-library-scan/1",
		"title":    "書\x00名",
		"author":   "著\x00者",
		"language": "ja\x00",
		"tags":     []any{"タ\x00グ"},
		"folder":   "演\x00習/民事",
		"extra":    map[string]any{"note": "m\x00eta"},
		"pages": []any{
			map[string]any{
				"file":  "pages/0001.jpg",
				"text":  "A\x00BC",
				"words": [][]float64{{2, 2, 10, 20, 30, 10}},
			},
			map[string]any{
				"file":      "pages/0002.png",
				"text_file": "ocr/0002.txt",
			},
		},
		"outline": []any{
			map[string]any{"title": "第\x00章", "page": 1, "children": []any{
				map[string]any{"title": "節\x00名", "page": 2},
			}},
		},
	}
	metaBytes, _ := json.Marshal(meta)
	zipPath := writeZip(t, map[string][]byte{
		"meta.json":      metaBytes,
		"pages/0001.jpg": jpg,
		"pages/0002.png": pngData,
		"ocr/0002.txt":   []byte("開始\x00\xff終了"),
	})
	book, err := ParseScanZIP(context.Background(), zipPath, newMemSink())
	if err != nil {
		t.Fatalf("ParseScanZIP: %v", err)
	}
	if book.Title != "書 名" || book.Author != "著 者" || book.Lang != "ja " || book.Folder != "演 習/民事" {
		t.Fatalf("book metadata=%+v", book)
	}
	if len(book.Tags) != 1 || book.Tags[0] != "タ グ" {
		t.Fatalf("tags=%q", book.Tags)
	}
	extra := book.Meta["extra"].(map[string]any)
	if extra["note"] != "m eta" {
		t.Fatalf("meta=%+v", book.Meta)
	}
	if len(book.Outline) != 1 || book.Outline[0].Title != "第 章" || book.Outline[0].Children[0].Title != "節 名" {
		t.Fatalf("outline=%+v", book.Outline)
	}
	p0 := book.Pages[0]
	if p0.Text != "A BC" {
		t.Fatalf("page0 text=%q", p0.Text)
	}
	if len(p0.Words) != 1 || p0.Words[0].Off != 2 || p0.Words[0].Len != 2 {
		t.Fatalf("page0 words=%+v", p0.Words)
	}
	if got := string([]rune(p0.Text)[p0.Words[0].Off : p0.Words[0].Off+p0.Words[0].Len]); got != "BC" {
		t.Fatalf("word slice=%q", got)
	}
	p1 := book.Pages[1]
	if !utf8.ValidString(p1.Text) || strings.ContainsRune(p1.Text, 0) {
		t.Fatalf("page1 text invalid: %q", p1.Text)
	}
	if p1.Text != "開始 \uFFFD終了" {
		t.Fatalf("page1 text=%q", p1.Text)
	}
}

func buildPDFWithRawText(text string) []byte {
	var b bytes.Buffer
	var offsets []int
	b.WriteString("%PDF-1.4\n")
	add := func(s string) {
		offsets = append(offsets, b.Len())
		b.WriteString(s)
	}
	add("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	add("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	add("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 400] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>\nendobj\n")
	stream := "BT /F1 12 Tf 20 360 Td (" + text + ") Tj ET\n"
	add(fmt.Sprintf("4 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", len(stream), stream))
	add("5 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>\nendobj\n")
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 6\n0000000000 65535 f \n")
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	return b.Bytes()
}

func TestParsePDFBookSanitizesNULPreservingWordOffsets(t *testing.T) {
	data := buildPDFWithRawText("A\x00BC")
	book, err := ParsePDFBook(context.Background(), data, "sha", newMemSink())
	if err != nil {
		t.Fatalf("ParsePDFBook: %v", err)
	}
	if len(book.Pages) != 1 {
		t.Fatalf("pages=%d", len(book.Pages))
	}
	p := book.Pages[0]
	if strings.ContainsRune(p.Text, 0) || !utf8.ValidString(p.Text) {
		t.Fatalf("text not sanitized: %q", p.Text)
	}
	if p.Text != "A BC" {
		t.Fatalf("text=%q", p.Text)
	}
	if len(p.Words) != 1 || p.Words[0].Off != 0 || p.Words[0].Len != 4 {
		t.Fatalf("words=%+v", p.Words)
	}
}

func TestParseGoodNotesSanitizesNUL(t *testing.T) {
	imgData := makeImage(t, "png", 30, 30)
	docUUID := "DOC-NUL"
	pageUUID := "PAGE-NUL-1"
	entryUUID := "4F9E602E-0000-4000-8000-9E7B12F3BAFF"
	attObj := "ATT-NUL"
	fileUUID := "file-nul"
	elemText := "33333333-3333-4333-8333-333333333333"

	var events [][]byte
	events = append(events, gnEventRecord(31, docUUID,
		append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, lwwString("タイトル\x00名", 1))...)))
	events = append(events, gnEventRecord(60, docUUID,
		append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, lwwString("ja_JP", 1))...)))
	attPayload := append(pbFieldBytes(1, []byte(attObj)), pbFieldBytes(2, []byte(fileUUID))...)
	attPayload = append(attPayload, pbFieldVarint(5, uint64(len(imgData)))...)
	attPayload = append(attPayload, pbFieldBytes(6, []byte(docUUID))...)
	events = append(events, gnEventRecord(6, attObj, attPayload))
	pagePayload := append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, []byte(pageUUID))...)
	pagePayload = append(pagePayload, pbFieldBytes(4, []byte(attObj))...)
	pagePayload = append(pagePayload, pbFieldVarint(5, 1)...)
	dim := append(pbFieldFixed32(1, 110), pbFieldFixed32(2, 110)...)
	pagePayload = append(pagePayload, pbFieldBytes(8, dim)...)
	events = append(events, gnEventRecord(2, pageUUID, pagePayload))
	entryPayload := append(pbFieldBytes(1, []byte(docUUID)), pbFieldBytes(2, []byte(entryUUID))...)
	entryPayload = append(entryPayload, pbFieldBytes(3, lwwString(pageUUID, 1))...)
	entryPayload = append(entryPayload, pbFieldBytes(4, lwwString("0001", 1))...)
	events = append(events, gnEventRecord(54, entryUUID, entryPayload))
	outlinePayload := append(pbFieldBytes(1, []byte(entryUUID)), pbFieldBytes(2, []byte("item-nul"))...)
	outlinePayload = append(outlinePayload, pbFieldBytes(5, lwwString("章\x00名", 1))...)
	events = append(events, gnEventRecord(65, entryUUID, outlinePayload))

	ver := append(pbFieldVarint(1, 1), pbFieldVarint(2, 77)...)
	verRecord := append(pbFieldBytes(1, []byte(elemText)), pbFieldBytes(2, ver)...)
	textPayload := pbFieldBytes(1, []byte(elemText))
	textPayload = append(textPayload, pbFieldBytes(2, gnFrame(110, 110, 110, 55))...)
	textPayload = append(textPayload, pbFieldBytes(3, gnFrame(110, 110, 110, 55))...)
	textPayload = append(textPayload, pbFieldBytes(4, pbFieldFixed32(1, 1.0))...)
	textPayload = append(textPayload, pbFieldBytes(6, []byte("{\\rtf1\\ansi Hello\\'00Note}"))...)
	textPayload = append(textPayload, pbFieldFixed32(10, 12.0)...)
	textRecord := pbFieldBytes(8, textPayload)
	notesData := pbDelimited(verRecord, textRecord)
	notesPath := "notes/" + deriveUUIDFilename(entryUUID)
	searchBlock := pbFieldBytes(3, []byte("手書き\x00認識"))
	searchMsg := append(pbFieldBytes(5, []byte(entryUUID)), pbFieldBytes(6, searchBlock)...)
	searchPath := "search/" + deriveUUIDFilename(entryUUID)

	zipPath := writeZip(t, map[string][]byte{
		"index.events.pb":         pbDelimited(events...),
		"attachments/" + fileUUID: imgData,
		notesPath:                 notesData,
		searchPath:                searchMsg,
	})
	book, err := ParseGoodNotes(context.Background(), zipPath, newMemSink())
	if err != nil {
		t.Fatalf("ParseGoodNotes: %v", err)
	}
	if book.Title != "タイトル 名" {
		t.Fatalf("title=%q", book.Title)
	}
	if len(book.Outline) != 1 || book.Outline[0].Title != "章 名" {
		t.Fatalf("outline=%+v", book.Outline)
	}
	if len(book.Pages) != 1 {
		t.Fatalf("pages=%d", len(book.Pages))
	}
	if strings.ContainsRune(book.Pages[0].Text, 0) || !strings.Contains(book.Pages[0].Text, "Hello Note") ||
		!strings.Contains(book.Pages[0].Text, "✍ 手書き 認識") {
		t.Fatalf("page text=%q", book.Pages[0].Text)
	}
	if len(book.Elements) != 1 {
		t.Fatalf("elements=%+v", book.Elements)
	}
	data := book.Elements[0].Data.(map[string]any)
	if data["text"] != "Hello Note" {
		t.Fatalf("element text=%q", data["text"])
	}
}
