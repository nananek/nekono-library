package search

import "testing"

func TestNormalize(t *testing.T) {
	got := Normalize("国 会 中 心　立法の原則 ABC")
	if got != "国会中心立法の原則abc" {
		t.Fatalf("got %q", got)
	}
}

func TestLocateWithSpacesAndWidth(t *testing.T) {
	text := "第1章 国 会 中 心 立 法 の 原 則 について"
	_, s, e, ok := Locate(text, "国会中心立法の原則")
	if !ok {
		t.Fatal("expected match")
	}
	got := string([]rune(text)[s:e])
	if got != "国 会 中 心 立 法 の 原 則" {
		t.Fatalf("range=%q", got)
	}
}

func TestLocateFullWidthCase(t *testing.T) {
	text := "Ｈｅｌｌｏ　Ｗｏｒｌｄ"
	_, s, e, ok := Locate(text, "hello world")
	if !ok {
		t.Fatal("expected match")
	}
	if got := string([]rune(text)[s:e]); got != "Ｈｅｌｌｏ　Ｗｏｒｌｄ" {
		t.Fatalf("got %q", got)
	}
}

func TestNormalizeDropsNULWithoutShiftingOffsets(t *testing.T) {
	if got := Normalize("A\x00B"); got != "ab" {
		t.Fatalf("got %q", got)
	}
	nt, offsets := NormalizeWithOffsets("A\x00B")
	if nt != "ab" || len(offsets) != 2 || offsets[0] != 0 || offsets[1] != 2 {
		t.Fatalf("nt=%q offsets=%v", nt, offsets)
	}
}

func TestFindAllReturnsEveryNonOverlappingRange(t *testing.T) {
	text := "国 会 中 心 と 国会中心"
	spans := FindAll(text, "国会中心")
	if len(spans) != 2 {
		t.Fatalf("spans=%v", spans)
	}
	runes := []rune(text)
	if got := string(runes[spans[0].Start:spans[0].End]); got != "国 会 中 心" {
		t.Fatalf("first=%q spans=%v", got, spans)
	}
	if got := string(runes[spans[1].Start:spans[1].End]); got != "国会中心" {
		t.Fatalf("second=%q spans=%v", got, spans)
	}
	if spans[0].Start != 0 || spans[0].End != 7 || spans[1].Start != 10 || spans[1].End != 14 {
		t.Fatalf("spans=%v", spans)
	}
	if got := FindAll(text, " "); len(got) != 0 {
		t.Fatalf("whitespace query spans=%v", got)
	}
}

func TestFindAllDeduplicatesNFKCExpansionSpans(t *testing.T) {
	for _, tc := range []struct {
		text  string
		query string
		want  Span
	}{
		{"x㏄y", "c", Span{Start: 1, End: 2}},
		{"A㏄B", "c", Span{Start: 1, End: 2}},
		{"x㎜y", "m", Span{Start: 1, End: 2}},
	} {
		spans := FindAll(tc.text, tc.query)
		if len(spans) != 1 || spans[0] != tc.want {
			t.Fatalf("FindAll(%q, %q) = %v; want [%v]", tc.text, tc.query, spans, tc.want)
		}
	}
	if spans := FindAll("mm", "m"); len(spans) != 2 || spans[0] != (Span{0, 1}) || spans[1] != (Span{1, 2}) {
		t.Fatalf("FindAll(mm, m) = %v", spans)
	}
	spans, truncated := FindAllLimit("aaaa", "a", 2)
	if len(spans) != 2 || !truncated {
		t.Fatalf("FindAllLimit cap: spans=%v truncated=%v", spans, truncated)
	}
}

func TestSnippet(t *testing.T) {
	text := "あいうえおかきくけこさしすせそ"
	snip, off := Snippet(text, 5, 7, 4)
	if off < 0 || off+2 > len([]rune(snip)) {
		t.Fatalf("bad snippet %q off=%d", snip, off)
	}
	if got := string([]rune(snip)[off : off+2]); got != "かき" {
		t.Fatalf("snippet match %q in %q", got, snip)
	}
}
