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
