package annotations

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/google/uuid"
)

const maxPoints = 100000

// ValidateDeviceID accepts an opaque client device identifier, not a UUID.
func ValidateDeviceID(id string) error {
	if id == "" || len(id) > 64 {
		return errors.New("device_id must be 1 to 64 characters")
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !alnum {
				return errors.New("device_id must start with a letter or digit")
			}
			continue
		}
		if !alnum && c != '.' && c != '_' && c != ':' && c != '-' {
			return errors.New("device_id contains invalid characters")
		}
	}
	return nil
}

type strokeOut struct {
	ID     string      `json:"id"`
	Type   string      `json:"type"`
	Tool   string      `json:"tool"`
	Color  [4]float64  `json:"color"`
	Width  float64     `json:"width"`
	Points [][]float64 `json:"points"`
}

type textOut struct {
	ID       string     `json:"id"`
	Type     string     `json:"type"`
	Frame    [4]float64 `json:"frame"`
	Text     string     `json:"text"`
	Font     string     `json:"font"`
	FontSize float64    `json:"font_size"`
	Color    [4]float64 `json:"color"`
	Align    string     `json:"align"`
}

type imageOut struct {
	ID         string     `json:"id"`
	Type       string     `json:"type"`
	Attachment string     `json:"attachment"`
	Frame      [4]float64 `json:"frame"`
}

// ValidateElement validates one annotation element and returns its type plus
// canonical JSON. Coordinates are PDF pt with a top-left origin and y down.
// Stroke points are [x, y, pressure?, tiltX?, tiltY?]; pressure defaults to 1
// and tilts default to 0.
func ValidateElement(raw json.RawMessage, elemID string) (string, json.RawMessage, error) {
	elemUUID, err := uuid.Parse(elemID)
	if err != nil {
		return "", nil, fmt.Errorf("elem_id must be a UUID: %w", err)
	}
	fields, err := objectFields(raw)
	if err != nil {
		return "", nil, err
	}
	id, err := requiredString(fields, "id")
	if err != nil {
		return "", nil, err
	}
	parsedID, err := uuid.Parse(id)
	if err != nil {
		return "", nil, fmt.Errorf("element id must be a UUID: %w", err)
	}
	if parsedID != elemUUID {
		return "", nil, errors.New("element id must match elem_id")
	}
	typ, err := requiredString(fields, "type")
	if err != nil {
		return "", nil, err
	}
	canonicalID := elemUUID.String()
	switch typ {
	case "stroke":
		if err := allowFields(fields, "id", "type", "tool", "color", "width", "points"); err != nil {
			return "", nil, err
		}
		tool, err := requiredString(fields, "tool")
		if err != nil {
			return "", nil, err
		}
		if tool != "pen" && tool != "marker" {
			return "", nil, errors.New("tool must be pen or marker")
		}
		color, err := parseColor(fields["color"])
		if err != nil {
			return "", nil, err
		}
		width, err := parseNumber(fields["width"])
		if err != nil {
			return "", nil, fmt.Errorf("width: %w", err)
		}
		if width <= 0 || width > 10000 {
			return "", nil, errors.New("width must be greater than 0 and at most 10000")
		}
		points, err := parsePoints(fields["points"])
		if err != nil {
			return "", nil, err
		}
		out := strokeOut{ID: canonicalID, Type: "stroke", Tool: tool, Color: color, Width: width, Points: points}
		b, err := json.Marshal(out)
		if err != nil {
			return "", nil, err
		}
		return "stroke", b, nil
	case "text":
		if err := allowFields(fields, "id", "type", "frame", "text", "font", "font_size", "color", "align"); err != nil {
			return "", nil, err
		}
		frame, err := parseFrame(fields["frame"])
		if err != nil {
			return "", nil, err
		}
		text, err := requiredString(fields, "text")
		if err != nil {
			return "", nil, err
		}
		font := "sans"
		if rawFont, ok := fields["font"]; ok {
			font, err = decodeString(rawFont)
			if err != nil {
				return "", nil, fmt.Errorf("font: %w", err)
			}
			if font == "" {
				font = "sans"
			}
			if font != "sans" && font != "serif" && font != "rounded" {
				return "", nil, errors.New("font must be sans, serif, or rounded")
			}
		}
		fontSize, err := parseNumber(fields["font_size"])
		if err != nil {
			return "", nil, fmt.Errorf("font_size: %w", err)
		}
		if fontSize <= 0 || fontSize > 10000 {
			return "", nil, errors.New("font_size must be greater than 0 and at most 10000")
		}
		color, err := parseColor(fields["color"])
		if err != nil {
			return "", nil, err
		}
		align := "left"
		if rawAlign, ok := fields["align"]; ok {
			align, err = decodeString(rawAlign)
			if err != nil {
				return "", nil, fmt.Errorf("align: %w", err)
			}
			if align != "left" && align != "center" && align != "right" {
				return "", nil, errors.New("align must be left, center, or right")
			}
		}
		out := textOut{ID: canonicalID, Type: "text", Frame: frame, Text: text, Font: font, FontSize: fontSize, Color: color, Align: align}
		b, err := json.Marshal(out)
		if err != nil {
			return "", nil, err
		}
		return "text", b, nil
	case "image":
		if err := allowFields(fields, "id", "type", "attachment", "frame"); err != nil {
			return "", nil, err
		}
		attachment, err := requiredString(fields, "attachment")
		if err != nil {
			return "", nil, err
		}
		if len(attachment) != 64 {
			return "", nil, errors.New("attachment must be a 64-character sha256 hex digest")
		}
		if _, err := hex.DecodeString(attachment); err != nil {
			return "", nil, errors.New("attachment must be a hex sha256 digest")
		}
		attachment = strings.ToLower(attachment)
		frame, err := parseFrame(fields["frame"])
		if err != nil {
			return "", nil, err
		}
		out := imageOut{ID: canonicalID, Type: "image", Attachment: attachment, Frame: frame}
		b, err := json.Marshal(out)
		if err != nil {
			return "", nil, err
		}
		return "image", b, nil
	default:
		return "", nil, errors.New("element type must be stroke, text, or image")
	}
}

func objectFields(raw json.RawMessage) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("element must be a JSON object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil, fmt.Errorf("element JSON: %w", err)
	}
	if fields == nil {
		return nil, errors.New("element must be a JSON object")
	}
	return fields, nil
}

func allowFields(fields map[string]json.RawMessage, allowed ...string) error {
	ok := make(map[string]bool, len(allowed))
	for _, name := range allowed {
		ok[name] = true
	}
	for name := range fields {
		if !ok[name] {
			return fmt.Errorf("unknown element field %q", name)
		}
	}
	return nil
}

func requiredString(fields map[string]json.RawMessage, name string) (string, error) {
	raw, ok := fields[name]
	if !ok {
		return "", fmt.Errorf("%s is required", name)
	}
	s, err := decodeString(raw)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return s, nil
}

func decodeString(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", errors.New("must be a string")
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", err
	}
	return s, nil
}

func decodeNumber(raw json.RawMessage) (float64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, errors.New("must be a number")
	}
	first := trimmed[0]
	if first != '-' && (first < '0' || first > '9') {
		return 0, errors.New("must be a number")
	}
	var n float64
	if err := json.Unmarshal(trimmed, &n); err != nil {
		return 0, errors.New("must be a number")
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, errors.New("must be finite")
	}
	return n, nil
}

func parseNumber(raw json.RawMessage) (float64, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return 0, errors.New("is required")
	}
	return decodeNumber(raw)
}

func parseNumberArray(raw json.RawMessage, want int) ([]float64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, errors.New("must be an array")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, err
	}
	if len(items) != want {
		return nil, fmt.Errorf("must have %d numbers", want)
	}
	out := make([]float64, want)
	for i, item := range items {
		n, err := decodeNumber(item)
		if err != nil {
			return nil, fmt.Errorf("item %d: %w", i, err)
		}
		out[i] = n
	}
	return out, nil
}

func parseColor(raw json.RawMessage) ([4]float64, error) {
	var out [4]float64
	if len(bytes.TrimSpace(raw)) == 0 {
		return out, errors.New("color is required")
	}
	vals, err := parseNumberArray(raw, 4)
	if err != nil {
		return out, fmt.Errorf("color: %w", err)
	}
	for i, v := range vals {
		if v < 0 || v > 1 {
			return out, fmt.Errorf("color[%d] must be between 0 and 1", i)
		}
		out[i] = v
	}
	return out, nil
}

func parseFrame(raw json.RawMessage) ([4]float64, error) {
	var out [4]float64
	if len(bytes.TrimSpace(raw)) == 0 {
		return out, errors.New("frame is required")
	}
	vals, err := parseNumberArray(raw, 4)
	if err != nil {
		return out, fmt.Errorf("frame: %w", err)
	}
	if vals[2] <= 0 || vals[3] <= 0 {
		return out, errors.New("frame width and height must be greater than 0")
	}
	for i, v := range vals {
		out[i] = v
	}
	return out, nil
}

func parsePoints(raw json.RawMessage) ([][]float64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, errors.New("points is required and must be an array")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, fmt.Errorf("points: %w", err)
	}
	if len(items) == 0 {
		return nil, errors.New("points must not be empty")
	}
	if len(items) > maxPoints {
		return nil, fmt.Errorf("points exceeds maximum of %d", maxPoints)
	}
	out := make([][]float64, 0, len(items))
	for i, item := range items {
		it := bytes.TrimSpace(item)
		if len(it) == 0 || it[0] != '[' {
			return nil, fmt.Errorf("points[%d] must be an array", i)
		}
		var parts []json.RawMessage
		if err := json.Unmarshal(it, &parts); err != nil {
			return nil, fmt.Errorf("points[%d]: %w", i, err)
		}
		if len(parts) < 2 || len(parts) > 5 {
			return nil, fmt.Errorf("points[%d] must have 2 to 5 numbers", i)
		}
		x, err := decodeNumber(parts[0])
		if err != nil {
			return nil, fmt.Errorf("points[%d][0]: %w", i, err)
		}
		y, err := decodeNumber(parts[1])
		if err != nil {
			return nil, fmt.Errorf("points[%d][1]: %w", i, err)
		}
		pressure := 1.0
		if len(parts) >= 3 {
			pressure, err = decodeNumber(parts[2])
			if err != nil {
				return nil, fmt.Errorf("points[%d][2]: %w", i, err)
			}
			if pressure < 0 || pressure > 1 {
				return nil, fmt.Errorf("points[%d][2] pressure must be between 0 and 1", i)
			}
		}
		tiltX := 0.0
		if len(parts) >= 4 {
			tiltX, err = decodeNumber(parts[3])
			if err != nil {
				return nil, fmt.Errorf("points[%d][3]: %w", i, err)
			}
			if tiltX < -90 || tiltX > 90 {
				return nil, fmt.Errorf("points[%d][3] tiltX must be between -90 and 90", i)
			}
		}
		tiltY := 0.0
		if len(parts) >= 5 {
			tiltY, err = decodeNumber(parts[4])
			if err != nil {
				return nil, fmt.Errorf("points[%d][4]: %w", i, err)
			}
			if tiltY < -90 || tiltY > 90 {
				return nil, fmt.Errorf("points[%d][4] tiltY must be between -90 and 90", i)
			}
		}
		var point []float64
		switch len(parts) {
		case 2, 3:
			point = []float64{x, y, pressure}
		case 4:
			point = []float64{x, y, pressure, tiltX}
		case 5:
			point = []float64{x, y, pressure, tiltX, tiltY}
		}
		out = append(out, point)
	}
	return out, nil
}
