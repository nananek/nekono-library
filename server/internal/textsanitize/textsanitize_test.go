package textsanitize

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStringReplacesNULOneForOne(t *testing.T) {
	in := "A\x00B\x00\x00C"
	got := String(in)
	if got != "A B  C" {
		t.Fatalf("got %q", got)
	}
	if utf8.RuneCountInString(got) != utf8.RuneCountInString(in) {
		t.Fatalf("rune count changed: %d -> %d", utf8.RuneCountInString(in), utf8.RuneCountInString(got))
	}
	if strings.ContainsRune(got, 0) {
		t.Fatal("NUL remained")
	}
}

func TestStringReplacesInvalidUTF8(t *testing.T) {
	in := string([]byte{'a', 0xff, 0xfe, 'b', 0})
	got := String(in)
	if !utf8.ValidString(got) {
		t.Fatalf("still invalid: %q", got)
	}
	if got != "a\uFFFDb " {
		t.Fatalf("got %q", got)
	}
}

func TestValueRecursesIntoMapsAndSlices(t *testing.T) {
	in := map[string]any{
		"k\x00ey": "v\x00al",
		"nested":  []any{map[string]any{"s": "x\x00y"}, []string{"p\x00q"}},
	}
	got, ok := Value(in).(map[string]any)
	if !ok {
		t.Fatalf("type=%T", Value(in))
	}
	if _, exists := got["k\x00ey"]; exists {
		t.Fatal("raw key remained")
	}
	if got["k ey"] != "v al" {
		t.Fatalf("got=%+v", got)
	}
	nested := got["nested"].([]any)
	obj := nested[0].(map[string]any)
	if obj["s"] != "x y" {
		t.Fatalf("nested=%+v", obj)
	}
	if nested[1].([]string)[0] != "p q" {
		t.Fatalf("slice=%+v", nested[1])
	}
}

func TestJSONSanitizesEscapedNUL(t *testing.T) {
	raw := []byte(`{"k\u0000ey":"v\u0000al","n":[1,"x\u0000y"]}`)
	out := JSON(raw)
	var v any
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatalf("unmarshal %s: %v", out, err)
	}
	if strings.ContainsRune(string(out), 0) {
		t.Fatal("raw NUL in JSON output")
	}
	m := v.(map[string]any)
	if m["k ey"] != "v al" {
		t.Fatalf("got=%+v", m)
	}
	if m["n"].([]any)[1] != "x y" {
		t.Fatalf("n=%+v", m["n"])
	}
}
