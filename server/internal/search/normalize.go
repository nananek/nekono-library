package search

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// NormalizeWithOffsets returns the NFKC, lower-cased, whitespace-free form of s
// and a mapping from each normalized rune index to its source rune index in s.
func NormalizeWithOffsets(s string) (string, []int) {
	var b strings.Builder
	offsets := make([]int, 0, len(s))
	origIdx := 0
	for _, r := range s {
		if r == 0 {
			// Treat NUL like the space used when sanitizing stored text.
			origIdx++
			continue
		}
		transformed := strings.ToLower(norm.NFKC.String(string(r)))
		for _, tr := range transformed {
			if unicode.IsSpace(tr) {
				continue
			}
			b.WriteRune(tr)
			offsets = append(offsets, origIdx)
		}
		origIdx++
	}
	return b.String(), offsets
}

func Normalize(s string) string {
	n, _ := NormalizeWithOffsets(s)
	return n
}

// OriginalRange maps a normalized rune range to a rune range in the original text.
func OriginalRange(offsets []int, start, end int, origLen int) (int, int) {
	if len(offsets) == 0 {
		return 0, 0
	}
	if start < 0 {
		start = 0
	}
	if end > len(offsets) {
		end = len(offsets)
	}
	if start >= len(offsets) || start >= end {
		return offsets[len(offsets)-1], offsets[len(offsets)-1]
	}
	os := offsets[start]
	oe := offsets[end-1] + 1
	if oe > origLen {
		oe = origLen
	}
	return os, oe
}

type Span struct {
	Start int
	End   int
}

// FindAll returns non-overlapping matches of the normalized query in text as
// rune ranges in the original text, in source order.
func FindAll(text, query string) []Span {
	spans, _ := FindAllLimit(text, query, 0)
	return spans
}

// FindAllLimit is FindAll with an optional cap on the number of returned
// spans. A limit <= 0 means no cap. The boolean reports whether a distinct
// match was omitted because of the cap.
func FindAllLimit(text, query string, limit int) ([]Span, bool) {
	nq := Normalize(query)
	if nq == "" {
		return nil, false
	}
	nt, offsets := NormalizeWithOffsets(text)
	origRunes := utf8.RuneCountInString(text)
	var spans []Span
	from := 0
	for from <= len(nt) {
		rel := strings.Index(nt[from:], nq)
		if rel < 0 {
			break
		}
		bi := from + rel
		rs := utf8.RuneCountInString(nt[:bi])
		re := rs + utf8.RuneCountInString(nq)
		os, oe := OriginalRange(offsets, rs, re, origRunes)
		from = bi + len(nq)
		// NFKC can expand one source rune into multiple normalized runes; those
		// matches map back to the same or an overlapping original span.
		if len(spans) > 0 && os < spans[len(spans)-1].End {
			continue
		}
		if limit > 0 && len(spans) >= limit {
			return spans, true
		}
		spans = append(spans, Span{Start: os, End: oe})
	}
	return spans, false
}

// Locate finds normalized query in text and returns the rune range in the original text.
func Locate(text, query string) (normText string, start, end int, ok bool) {
	nq := Normalize(query)
	if nq == "" {
		return "", 0, 0, false
	}
	nt, offsets := NormalizeWithOffsets(text)
	bi := strings.Index(nt, nq)
	if bi < 0 {
		return nt, 0, 0, false
	}
	// Convert byte index of normalized string to rune indices.
	rs := len([]rune(nt[:bi]))
	re := rs + len([]rune(nq))
	origRunes := len([]rune(text))
	os, oe := OriginalRange(offsets, rs, re, origRunes)
	return nt, os, oe, true
}

// Snippet returns a short excerpt around the match and the match offset in the snippet.
func Snippet(text string, matchStart, matchEnd int, width int) (string, int) {
	runes := []rune(text)
	if matchStart < 0 {
		matchStart = 0
	}
	if matchEnd > len(runes) {
		matchEnd = len(runes)
	}
	if width <= 0 {
		width = 40
	}
	start := matchStart - width/3
	if start < 0 {
		start = 0
	}
	end := matchEnd + width
	if end > len(runes) {
		end = len(runes)
	}
	prefix := ""
	if start > 0 {
		prefix = "…"
	}
	suffix := ""
	if end < len(runes) {
		suffix = "…"
	}
	return prefix + string(runes[start:end]) + suffix, matchStart - start + len([]rune(prefix))
}

// EscapeLike escapes LIKE wildcards for use with ESCAPE '\'.
func EscapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}
