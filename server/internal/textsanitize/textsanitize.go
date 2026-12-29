package textsanitize

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// NULReplacement is used for NUL runes so rune offsets in extracted text and
// word boxes remain unchanged.
const NULReplacement = " "

// String replaces invalid UTF-8 sequences with U+FFFD and each NUL rune with a
// single ASCII space. Replacing NUL one-for-one keeps rune offsets stable.
func String(s string) string {
	if s == "" {
		return s
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", NULReplacement)
	}
	return s
}

// Value recursively sanitizes strings in JSON-like values.
func Value(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return String(x)
	case map[string]any:
		if x == nil {
			return x
		}
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[String(k)] = Value(val)
		}
		return out
	case []any:
		if x == nil {
			return x
		}
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = Value(val)
		}
		return out
	case []string:
		if x == nil {
			return x
		}
		out := make([]string, len(x))
		for i, val := range x {
			out[i] = String(val)
		}
		return out
	case map[string]string:
		if x == nil {
			return x
		}
		out := make(map[string]string, len(x))
		for k, val := range x {
			out[String(k)] = String(val)
		}
		return out
	case json.RawMessage:
		return JSON(x)
	default:
		return v
	}
}

// JSON sanitizes string values and object keys in arbitrary JSON.
func JSON(raw []byte) json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage(raw)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return json.RawMessage(raw)
	}
	b, err := json.Marshal(Value(v))
	if err != nil {
		return json.RawMessage(raw)
	}
	return b
}
