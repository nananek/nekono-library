package importer

import (
	"bytes"
	"math"
	"sort"
	"strings"
)

func bv41IsSmooth(pts [][2]float64, thresh float64) bool {
	if len(pts) < 2 {
		return false
	}
	d := make([]float64, 0, len(pts)-1)
	for i := 0; i+1 < len(pts); i++ {
		dx := pts[i][0] - pts[i+1][0]
		dy := pts[i][1] - pts[i+1][1]
		d = append(d, math.Sqrt(dx*dx+dy*dy))
	}
	sort.Float64s(d)
	var median float64
	if len(d)%2 == 1 {
		median = d[len(d)/2]
	} else {
		median = (d[len(d)/2-1] + d[len(d)/2]) / 2.0
	}
	return median < thresh
}

func extractNotesText(data []byte) string {
	var parts []string
	if idx := bytes.Index(data, []byte(`{\rtf`)); idx >= 0 {
		for i := idx; i < len(data); i++ {
			if data[i] == '{' && i+4 < len(data) && string(data[i:i+5]) == `{\rtf` {
				block := extractBalancedRTF(data[i:])
				if block != "" {
					if t := rtfToText(block); strings.TrimSpace(t) != "" {
						parts = append(parts, strings.TrimSpace(t))
					}
				}
				i += len(block) - 1
			}
		}
	}
	if len(parts) == 0 {
		for _, s := range extractReadableStrings(data) {
			s = strings.TrimSpace(s)
			if s == "" || strings.Contains(s, `\rtf`) {
				continue
			}
			if len([]rune(s)) >= 2 {
				parts = append(parts, s)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func extractBalancedRTF(b []byte) string {
	depth := 0
	start := -1
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 && start >= 0 {
					return string(b[start : i+1])
				}
			}
		}
	}
	if start >= 0 {
		return string(b[start:])
	}
	return ""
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

func rtfToText(rtf string) string {
	txt, _ := decodeRTFText(rtf)
	return txt
}
