package web

import (
	"encoding/json"
	"image"
	"image/color"
	_ "image/png"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func readStaticFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := fs.ReadFile(FS(), name)
	if err != nil {
		t.Fatalf("read static %s: %v", name, err)
	}
	return data
}

type manifestIcon struct {
	Src     string `json:"src"`
	Sizes   string `json:"sizes"`
	Type    string `json:"type"`
	Purpose string `json:"purpose"`
}

type webManifest struct {
	Name            string         `json:"name"`
	ShortName       string         `json:"short_name"`
	Description     string         `json:"description"`
	Lang            string         `json:"lang"`
	StartURL        string         `json:"start_url"`
	Scope           string         `json:"scope"`
	Display         string         `json:"display"`
	BackgroundColor string         `json:"background_color"`
	ThemeColor      string         `json:"theme_color"`
	Categories      []string       `json:"categories"`
	Icons           []manifestIcon `json:"icons"`
}

func TestManifestAndBrandingAssets(t *testing.T) {
	var manifest webManifest
	if err := json.Unmarshal(readStaticFile(t, "manifest.webmanifest"), &manifest); err != nil {
		t.Fatalf("invalid manifest JSON: %v", err)
	}
	if manifest.Name != "nekono-library" || manifest.ShortName != "nekono-library" {
		t.Fatalf("brand name mismatch: name=%q short_name=%q", manifest.Name, manifest.ShortName)
	}
	if manifest.Description == "" || manifest.Lang != "ja" || manifest.StartURL != "/" || manifest.Scope != "/" || manifest.Display != "standalone" {
		t.Fatalf("manifest metadata mismatch: %+v", manifest)
	}
	if manifest.BackgroundColor != "#f7f4ee" || manifest.ThemeColor != "#f7f4ee" {
		t.Fatalf("manifest colors mismatch: background=%q theme=%q", manifest.BackgroundColor, manifest.ThemeColor)
	}
	if len(manifest.Categories) == 0 {
		t.Fatal("manifest categories are empty")
	}

	expected := map[string]struct {
		w, h     int
		opaque   bool
		maskable bool
	}{
		"/icons/icon-192.png":          {192, 192, false, false},
		"/icons/icon-512.png":          {512, 512, false, false},
		"/icons/icon-maskable-192.png": {192, 192, true, true},
		"/icons/icon-maskable-512.png": {512, 512, true, true},
		"/icons/apple-touch-icon.png":  {180, 180, true, false},
		"/icons/favicon-32.png":        {32, 32, false, false},
		"/icons/favicon-16.png":        {16, 16, false, false},
	}
	seen := map[string]bool{}
	for _, icon := range manifest.Icons {
		if !strings.HasPrefix(icon.Src, "/") {
			t.Fatalf("icon src must be root-relative: %+v", icon)
		}
		seen[icon.Src] = true
		switch icon.Src {
		case "/icon.svg":
			if icon.Sizes != "any" || icon.Type != "image/svg+xml" || icon.Purpose != "any" {
				t.Fatalf("icon.svg manifest entry mismatch: %+v", icon)
			}
			if !strings.Contains(string(readStaticFile(t, "icon.svg")), "<svg") {
				t.Fatal("icon.svg is not SVG")
			}
		default:
			want, ok := expected[icon.Src]
			if !ok {
				t.Fatalf("unexpected manifest icon %q", icon.Src)
			}
			if icon.Type != "image/png" || icon.Sizes != strconv.Itoa(want.w)+"x"+strconv.Itoa(want.h) {
				t.Fatalf("manifest icon metadata mismatch for %s: %+v", icon.Src, icon)
			}
			wantPurpose := "any"
			if want.maskable {
				wantPurpose = "maskable"
			}
			if icon.Purpose != wantPurpose {
				t.Fatalf("manifest icon %s purpose=%q want=%q", icon.Src, icon.Purpose, wantPurpose)
			}
			name := strings.TrimPrefix(icon.Src, "/")
			f, err := FS().Open(name)
			if err != nil {
				t.Fatalf("open icon %s: %v", name, err)
			}
			img, _, err := image.Decode(f)
			_ = f.Close()
			if err != nil {
				t.Fatalf("decode icon %s: %v", name, err)
			}
			b := img.Bounds()
			if b.Dx() != want.w || b.Dy() != want.h {
				t.Fatalf("%s dimensions=%dx%d want %dx%d", name, b.Dx(), b.Dy(), want.w, want.h)
			}
			bg := color.RGBA{0xf7, 0xf4, 0xee, 0xff}
			if want.opaque {
				for y := 0; y < want.h; y++ {
					for x := 0; x < want.w; x++ {
						if _, _, _, a := img.At(x, y).RGBA(); a != 0xffff {
							t.Fatalf("%s must be opaque at (%d,%d), alpha=%d", name, x, y, a)
						}
					}
				}
			}
			if want.maskable {
				// Every pixel outside the central 80% safe zone must be the solid background.
				marginX := want.w / 10
				marginY := want.h / 10
				for y := 0; y < want.h; y++ {
					for x := 0; x < want.w; x++ {
						if x >= marginX && x < want.w-marginX && y >= marginY && y < want.h-marginY {
							continue
						}
						if got := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA); got != bg {
							t.Fatalf("%s pixel outside safe zone at (%d,%d)=%#v want %#v", name, x, y, got, bg)
						}
					}
				}
			}
			if icon.Src == "/icons/apple-touch-icon.png" {
				if got := color.RGBAModel.Convert(img.At(0, 0)).(color.RGBA); got != bg {
					t.Fatalf("apple touch corner=%#v want %#v", got, bg)
				}
				if got := color.RGBAModel.Convert(img.At(want.w-1, want.h-1)).(color.RGBA); got != bg {
					t.Fatalf("apple touch far corner=%#v want %#v", got, bg)
				}
			}
		}
	}
	for src := range expected {
		if !seen[src] {
			t.Errorf("manifest missing icon %s", src)
		}
	}
}

func TestIndexAndServiceWorkerBrandingReferences(t *testing.T) {
	index := string(readStaticFile(t, "index.html"))
	for _, want := range []string{
		`<title>nekono-library</title>`,
		`<meta name="theme-color" content="#f7f4ee">`,
		`<meta name="apple-mobile-web-app-capable" content="yes">`,
		`<meta name="mobile-web-app-capable" content="yes">`,
		`<meta name="apple-mobile-web-app-title" content="nekono-library">`,
		`<link rel="manifest" href="/manifest.webmanifest">`,
		`<link rel="apple-touch-icon" href="/icons/apple-touch-icon.png" sizes="180x180">`,
	} {
		if !strings.Contains(index, want) {
			t.Errorf("index.html missing %s", want)
		}
	}
	if n := strings.Count(index, `rel="manifest"`); n != 1 {
		t.Errorf("index.html manifest links=%d want 1", n)
	}
	if n := strings.Count(index, `/icon.svg`); n != 1 {
		t.Errorf("index.html icon.svg references=%d want 1", n)
	}
	refs := regexp.MustCompile(`(?:href|src)="(/[^"#?]+)"`).FindAllStringSubmatch(index, -1)
	for _, m := range refs {
		name := strings.TrimPrefix(m[1], "/")
		if m[1] == "/" {
			continue
		}
		if _, err := FS().Open(name); err != nil {
			t.Errorf("index.html references missing static file %s: %v", m[1], err)
		}
	}
	for _, want := range []string{"/icons/favicon-32.png", "/icons/favicon-16.png", "/icon.svg"} {
		if !strings.Contains(index, want) {
			t.Errorf("index.html missing icon reference %s", want)
		}
	}

	var manifest webManifest
	if err := json.Unmarshal(readStaticFile(t, "manifest.webmanifest"), &manifest); err != nil {
		t.Fatalf("invalid manifest JSON: %v", err)
	}
	sw := string(readStaticFile(t, "sw.js"))
	if !strings.Contains(sw, "nekono-shell-v10") {
		t.Error("sw.js should use shell cache v10")
	}
	for _, want := range []string{"networkFirst", "cacheFirst", "isShellRequest", "request.mode === 'navigate'", "endsWith('.webmanifest')", "SHELL_CACHE_PREFIX", "key.startsWith(SHELL_CACHE_PREFIX)", "searchParams.has('_v')", "oldShells"} {
		if !strings.Contains(sw, want) {
			t.Errorf("sw.js missing network-first shell handling marker %q", want)
		}
	}
	if strings.Contains(sw, "keys.filter((k) => k !== CACHE)") {
		t.Error("sw.js must only remove old shell caches, not every cache")
	}
	for _, path := range []string{"/", "/index.html", "/app.js", "/annotations.js", "/styles.css", "/manifest.webmanifest", "/icon.svg"} {
		if !strings.Contains(sw, "'"+path+"'") {
			t.Errorf("sw.js precache missing %s", path)
		}
	}
	for _, icon := range manifest.Icons {
		if !strings.Contains(sw, "'"+icon.Src+"'") {
			t.Errorf("sw.js precache missing manifest icon %s", icon.Src)
		}
	}
}

func TestStaticJSAvoidsInsecureRandomAndDynamicAnnotationsHTML(t *testing.T) {
	app := string(readStaticFile(t, "app.js"))
	if strings.Contains(app, "Math.random") {
		t.Error("app.js must not use Math.random")
	}
	for _, want := range []string{"escapeHtml", "safeViewerHref", "crypto.getRandomValues"} {
		if !strings.Contains(app, want) {
			t.Errorf("app.js missing %s", want)
		}
	}
	annotations := string(readStaticFile(t, "annotations.js"))
	if strings.Contains(annotations, "Math.random") {
		t.Error("annotations.js must not use Math.random")
	}
	for _, line := range strings.Split(annotations, "\n") {
		if strings.Contains(line, "innerHTML") && strings.Contains(line, "${") {
			t.Errorf("annotations.js innerHTML must not interpolate dynamic HTML: %s", strings.TrimSpace(line))
		}
	}
}
