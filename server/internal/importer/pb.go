package importer

import (
	"encoding/binary"
	"errors"
	"math"
	"unicode/utf8"

	"github.com/nananek/nekono-library/server/internal/textsanitize"
)

type pbField struct {
	Num     int
	Wire    int
	Varint  uint64
	Bytes   []byte
	Fixed32 uint32
	Fixed64 uint64
}

func parsePBFields(data []byte) ([]pbField, error) {
	var fields []pbField
	i := 0
	for i < len(data) {
		tag, n := binary.Uvarint(data[i:])
		if n <= 0 {
			return nil, errors.New("bad varint tag")
		}
		i += n
		num := int(tag >> 3)
		wire := int(tag & 7)
		if num <= 0 {
			return nil, errors.New("bad field number")
		}
		f := pbField{Num: num, Wire: wire}
		switch wire {
		case 0:
			v, n := binary.Uvarint(data[i:])
			if n <= 0 {
				return nil, errors.New("bad varint")
			}
			f.Varint = v
			i += n
		case 1:
			if i+8 > len(data) {
				return nil, errors.New("truncated fixed64")
			}
			f.Fixed64 = binary.LittleEndian.Uint64(data[i : i+8])
			i += 8
		case 2:
			l, n := binary.Uvarint(data[i:])
			if n <= 0 || l > uint64(len(data)-i-n) {
				return nil, errors.New("bad length")
			}
			i += n
			f.Bytes = data[i : i+int(l)]
			i += int(l)
		case 5:
			if i+4 > len(data) {
				return nil, errors.New("truncated fixed32")
			}
			f.Fixed32 = binary.LittleEndian.Uint32(data[i : i+4])
			i += 4
		default:
			return nil, errors.New("unsupported wire type")
		}
		fields = append(fields, f)
	}
	return fields, nil
}

func (f pbField) asDouble() (float64, bool) {
	switch f.Wire {
	case 1:
		return math.Float64frombits(f.Fixed64), true
	case 5:
		return float64(math.Float32frombits(f.Fixed32)), true
	case 0:
		return float64(f.Varint), true
	}
	return 0, false
}

func (f pbField) asString() (string, bool) {
	if f.Wire != 2 || len(f.Bytes) == 0 || !utf8.Valid(f.Bytes) {
		return "", false
	}
	s := textsanitize.String(string(f.Bytes))
	if !isPrintableUTF8([]byte(s)) {
		return "", false
	}
	return s, true
}

func isPrintableUTF8(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	s := string(b)
	if !utf8Valid(s) {
		return false
	}
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' {
			continue
		}
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func utf8Valid(s string) bool {
	return len(s) > 0 && utf8.ValidString(s)
}

func fieldByNum(fs []pbField, num int) []pbField {
	var out []pbField
	for _, f := range fs {
		if f.Num == num {
			out = append(out, f)
		}
	}
	return out
}

func firstField(fs []pbField, num int) *pbField {
	for i := range fs {
		if fs[i].Num == num {
			return &fs[i]
		}
	}
	return nil
}

func firstString(fs []pbField, num int) string {
	for _, f := range fs {
		if f.Num == num {
			if s, ok := f.asString(); ok {
				return s
			}
		}
	}
	return ""
}

func firstNum(fs []pbField, num int) (float64, bool) {
	for _, f := range fs {
		if f.Num == num {
			if v, ok := f.asDouble(); ok {
				return v, true
			}
		}
	}
	return 0, false
}

func extractReadableStrings(data []byte) []string {
	fs, err := parsePBFields(data)
	if err != nil {
		return nil
	}
	var out []string
	var walk func([]pbField, int)
	walk = func(fs []pbField, depth int) {
		if depth > 8 {
			return
		}
		for _, f := range fs {
			if f.Wire != 2 || len(f.Bytes) == 0 {
				continue
			}
			if s, ok := f.asString(); ok {
				if len([]rune(s)) >= 1 {
					out = append(out, s)
				}
				continue
			}
			if sub, err := parsePBFields(f.Bytes); err == nil && len(sub) > 0 {
				walk(sub, depth+1)
			}
		}
	}
	walk(fs, 0)
	return out
}
