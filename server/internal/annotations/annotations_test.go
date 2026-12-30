package annotations

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/nananek/nekono-library/server/internal/model"
)

func TestValidateElementStrokeDefaultsPressure(t *testing.T) {
	id := uuid.NewString()
	raw := json.RawMessage(`{"id":"` + id + `","type":"stroke","tool":"pen","color":[0.1,0.1,0.1,1],"width":2,"points":[[10,20],[30,40,0.8]]}`)
	kind, canonical, err := ValidateElement(raw, id)
	if err != nil {
		t.Fatalf("ValidateElement: %v", err)
	}
	if kind != "stroke" {
		t.Fatalf("kind=%q", kind)
	}
	var got struct {
		ID     string       `json:"id"`
		Color  [4]float64   `json:"color"`
		Points [][3]float64 `json:"points"`
	}
	if err := json.Unmarshal(canonical, &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != id || got.Points[0][2] != 1 || got.Points[1][2] != 0.8 {
		t.Fatalf("canonical=%s", canonical)
	}
}

func TestValidateElementStrokeTilt(t *testing.T) {
	id := uuid.NewString()
	raw := json.RawMessage(`{"id":"` + id + `","type":"stroke","tool":"pen","color":[0.1,0.1,0.1,1],"width":2,"points":[[10,20,0.8,30,-15],[1,2,1,-45],[1,3]]}`)
	kind, canonical, err := ValidateElement(raw, id)
	if err != nil || kind != "stroke" {
		t.Fatalf("ValidateElement kind=%q err=%v", kind, err)
	}
	var got struct {
		Points [][]float64 `json:"points"`
	}
	if err := json.Unmarshal(canonical, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Points) != 3 || len(got.Points[0]) != 5 || len(got.Points[1]) != 4 || len(got.Points[2]) != 3 {
		t.Fatalf("points=%v canonical=%s", got.Points, canonical)
	}
	if got.Points[0][2] != 0.8 || got.Points[0][3] != 30 || got.Points[0][4] != -15 ||
		got.Points[1][3] != -45 || got.Points[2][2] != 1 {
		t.Fatalf("points=%v", got.Points)
	}
}

func TestValidateElementTextAndImage(t *testing.T) {
	textID := uuid.NewString()
	text := json.RawMessage(`{"id":"` + textID + `","type":"text","frame":[10,20,100,30],"text":"本文","font_size":10,"color":[0,0,0,1]}`)
	kind, canonical, err := ValidateElement(text, textID)
	if err != nil || kind != "text" {
		t.Fatalf("text kind=%q err=%v", kind, err)
	}
	if !strings.Contains(string(canonical), `"align":"left"`) || !strings.Contains(string(canonical), `"font":"sans"`) {
		t.Fatalf("text canonical=%s", canonical)
	}
	serifText := json.RawMessage(`{"id":"` + textID + `","type":"text","frame":[10,20,100,30],"text":"本文","font":"serif","font_size":10,"color":[0,0,0,1],"align":"center"}`)
	kind, canonical, err = ValidateElement(serifText, textID)
	if err != nil || kind != "text" || !strings.Contains(string(canonical), `"font":"serif"`) {
		t.Fatalf("serif text kind=%q err=%v canonical=%s", kind, err, canonical)
	}
	roundedText := json.RawMessage(`{"id":"` + textID + `","type":"text","frame":[10,20,100,30],"text":"本文","font":"rounded","font_size":10,"color":[0,0,0,1]}`)
	kind, canonical, err = ValidateElement(roundedText, textID)
	if err != nil || kind != "text" || !strings.Contains(string(canonical), `"font":"rounded"`) {
		t.Fatalf("rounded text kind=%q err=%v canonical=%s", kind, err, canonical)
	}
	emptyFont := json.RawMessage(`{"id":"` + textID + `","type":"text","frame":[10,20,100,30],"text":"本文","font":"","font_size":10,"color":[0,0,0,1]}`)
	kind, canonical, err = ValidateElement(emptyFont, textID)
	if err != nil || kind != "text" || !strings.Contains(string(canonical), `"font":"sans"`) {
		t.Fatalf("empty font kind=%q err=%v canonical=%s", kind, err, canonical)
	}

	imgID := uuid.NewString()
	att := strings.Repeat("AB", 32)
	img := json.RawMessage(`{"id":"` + imgID + `","type":"image","attachment":"` + att + `","frame":[0,0,50,60]}`)
	kind, canonical, err = ValidateElement(img, imgID)
	if err != nil || kind != "image" {
		t.Fatalf("image kind=%q err=%v", kind, err)
	}
	if !strings.Contains(string(canonical), strings.ToLower(att)) {
		t.Fatalf("image canonical=%s", canonical)
	}
}

func TestValidateElementRejectsInvalid(t *testing.T) {
	id := uuid.NewString()
	other := uuid.NewString()
	cases := map[string]string{
		"not object":       `[]`,
		"wrong id":         `{"id":"` + other + `","type":"stroke","tool":"pen","color":[0,0,0,1],"width":2,"points":[[0,0]]}`,
		"bad tool":         `{"id":"` + id + `","type":"stroke","tool":"brush","color":[0,0,0,1],"width":2,"points":[[0,0]]}`,
		"short color":      `{"id":"` + id + `","type":"stroke","tool":"pen","color":[0,0,1],"width":2,"points":[[0,0]]}`,
		"color range":      `{"id":"` + id + `","type":"stroke","tool":"pen","color":[2,0,0,1],"width":2,"points":[[0,0]]}`,
		"zero width":       `{"id":"` + id + `","type":"stroke","tool":"pen","color":[0,0,0,1],"width":0,"points":[[0,0]]}`,
		"empty points":     `{"id":"` + id + `","type":"stroke","tool":"pen","color":[0,0,0,1],"width":2,"points":[]}`,
		"bad pressure":     `{"id":"` + id + `","type":"stroke","tool":"pen","color":[0,0,0,1],"width":2,"points":[[0,0,1.5]]}`,
		"point null":       `{"id":"` + id + `","type":"stroke","tool":"pen","color":[0,0,0,1],"width":2,"points":[[null,0]]}`,
		"point too long":   `{"id":"` + id + `","type":"stroke","tool":"pen","color":[0,0,0,1],"width":2,"points":[[0,0,1,0,0,0]]}`,
		"bad tilt x":       `{"id":"` + id + `","type":"stroke","tool":"pen","color":[0,0,0,1],"width":2,"points":[[0,0,1,91]]}`,
		"bad tilt y":       `{"id":"` + id + `","type":"stroke","tool":"pen","color":[0,0,0,1],"width":2,"points":[[0,0,1,0,-91]]}`,
		"frame zero width": `{"id":"` + id + `","type":"text","frame":[0,0,0,10],"text":"x","font_size":10,"color":[0,0,0,1]}`,
		"bad align":        `{"id":"` + id + `","type":"text","frame":[0,0,10,10],"text":"x","font_size":10,"color":[0,0,0,1],"align":"justify"}`,
		"bad font":         `{"id":"` + id + `","type":"text","frame":[0,0,10,10],"text":"x","font":"mono","font_size":10,"color":[0,0,0,1]}`,
		"null text":        `{"id":"` + id + `","type":"text","frame":[0,0,10,10],"text":null,"font_size":10,"color":[0,0,0,1]}`,
		"bad attachment":   `{"id":"` + id + `","type":"image","attachment":"abc","frame":[0,0,10,10]}`,
		"unknown field":    `{"id":"` + id + `","type":"image","attachment":"` + strings.Repeat("a", 64) + `","frame":[0,0,10,10],"extra":1}`,
		"unknown type":     `{"id":"` + id + `","type":"shape"}`,
	}
	for name, raw := range cases {
		if kind, _, err := ValidateElement(json.RawMessage(raw), id); err == nil {
			t.Errorf("%s: expected error, got kind=%q", name, kind)
		}
	}
}

func TestCompareLWW(t *testing.T) {
	if model.CompareLWW(2, "a", "d", 1, "z", "z") <= 0 {
		t.Fatal("counter should dominate")
	}
	if model.CompareLWW(2, "b", "a", 2, "a", "z") <= 0 {
		t.Fatal("hash should break counter tie")
	}
	if model.CompareLWW(2, "b", "b", 2, "b", "a") <= 0 {
		t.Fatal("device_id should break hash tie")
	}
	if model.CompareLWW(2, "b", "b", 2, "b", "b") != 0 {
		t.Fatal("identical LWW should compare equal")
	}
}

func TestValidateDeviceID(t *testing.T) {
	for _, good := range []string{"ipad-1", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "A_b:c.1"} {
		if err := ValidateDeviceID(good); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	for _, bad := range []string{"", "-x", "has space", strings.Repeat("a", 65)} {
		if err := ValidateDeviceID(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}
