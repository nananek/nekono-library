package jobs

import (
	"context"
	"encoding/json"
	"image"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"

	fitz "github.com/gen2brain/go-fitz"

	"github.com/nananek/nekono-library/server/internal/importer"
	"github.com/nananek/nekono-library/server/internal/storage"
)

// This optional test validates the annotated export against the real
// GoodNotes sample pair without committing either large file:
//
//	KEISO_GOODNOTES=/path/to/keiso.goodnotes \
//	KEISO_PDF=/path/to/keiso.pdf \
//	go test ./internal/jobs -run TestRealSampleAnnotatedExportCompare -v
//
// KEISO_COMPARE_PAGES accepts comma-separated 1-based page numbers (default:
// every page that has annotation elements). KEISO_COMPARE_DPI defaults to 96.

const (
	realMaskThreshold    = 24
	realMinCoverage      = 0.35
	realMaxCentroidPt    = 3.0
	realMaxColorDiff     = 80.0
	realStrokeWidthTolPt = 5.0
)

type rgb8 struct{ r, g, b uint8 }

type pixelImage struct {
	w, h int
	pix  []rgb8
}

func toPixelImage(img image.Image) *pixelImage {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	out := &pixelImage{w: w, h: h, pix: make([]rgb8, w*h)}
	if rgba, ok := img.(*image.RGBA); ok && rgba.Rect == b {
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				off := rgba.PixOffset(b.Min.X+x, b.Min.Y+y)
				out.pix[y*w+x] = rgb8{rgba.Pix[off], rgba.Pix[off+1], rgba.Pix[off+2]}
			}
		}
		return out
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			out.pix[y*w+x] = rgb8{uint8(r >> 8), uint8(g >> 8), uint8(bl >> 8)}
		}
	}
	return out
}

func renderFitz(doc *fitz.Document, page int, dpi float64) (*pixelImage, error) {
	img, err := doc.ImageDPI(page, dpi)
	if err != nil {
		return nil, err
	}
	return toPixelImage(img), nil
}

func pixelDiff(a, b rgb8) int {
	dr := absInt(int(a.r) - int(b.r))
	dg := absInt(int(a.g) - int(b.g))
	db := absInt(int(a.b) - int(b.b))
	if dg > dr {
		dr = dg
	}
	if db > dr {
		dr = db
	}
	return dr
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func diffMask(a, b *pixelImage, threshold int) []bool {
	m := make([]bool, a.w*a.h)
	for i := range a.pix {
		m[i] = pixelDiff(a.pix[i], b.pix[i]) >= threshold
	}
	return m
}

func dilateMask(m []bool, w, h, radius int) []bool {
	if radius <= 0 {
		return m
	}
	out := make([]bool, len(m))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if !m[y*w+x] {
				continue
			}
			y0, y1 := max(0, y-radius), min(h-1, y+radius)
			x0, x1 := max(0, x-radius), min(w-1, x+radius)
			for yy := y0; yy <= y1; yy++ {
				for xx := x0; xx <= x1; xx++ {
					out[yy*w+xx] = true
				}
			}
		}
	}
	return out
}

type pxRect struct{ x0, y0, x1, y1 int }

func (r pxRect) empty() bool { return r.x1 <= r.x0 || r.y1 <= r.y0 }

func rectInPixels(x, y, w, h, dpi float64, imgW, imgH int) pxRect {
	s := dpi / 72.0
	r := pxRect{
		x0: int(math.Floor(x * s)),
		y0: int(math.Floor(y * s)),
		x1: int(math.Ceil((x + w) * s)),
		y1: int(math.Ceil((y + h) * s)),
	}
	r.x0 = max(0, min(imgW, r.x0))
	r.x1 = max(0, min(imgW, r.x1))
	r.y0 = max(0, min(imgH, r.y0))
	r.y1 = max(0, min(imgH, r.y1))
	return r
}

type maskStats struct {
	count    int
	cx, cy   float64
	coverage float64
	colorDif float64
}

func compareMaskRegion(exp, ref, expDil, refDil []bool, expPx, refPx *pixelImage, w int, region pxRect) (maskStats, error) {
	expCount, refCount, coveredExp, coveredRef := 0, 0, 0, 0
	var sumX, sumY float64
	var colR, colG, colB, colN float64
	for y := region.y0; y < region.y1; y++ {
		for x := region.x0; x < region.x1; x++ {
			i := y*w + x
			if exp[i] {
				expCount++
				sumX += float64(x)
				sumY += float64(y)
				if refDil[i] {
					coveredExp++
				}
				a := expPx.pix[i]
				b := refPx.pix[i]
				colR += math.Abs(float64(a.r) - float64(b.r))
				colG += math.Abs(float64(a.g) - float64(b.g))
				colB += math.Abs(float64(a.b) - float64(b.b))
				colN++
			}
			if ref[i] {
				refCount++
				if expDil[i] {
					coveredRef++
				}
			}
		}
	}
	st := maskStats{count: expCount}
	if expCount > 0 {
		st.cx = sumX / float64(expCount)
		st.cy = sumY / float64(expCount)
		st.colorDif = (colR + colG + colB) / (3 * colN)
	}
	if expCount > 0 && refCount > 0 {
		ce := float64(coveredExp) / float64(expCount)
		cr := float64(coveredRef) / float64(refCount)
		if ce < cr {
			st.coverage = ce
		} else {
			st.coverage = cr
		}
	}
	if expCount == 0 || refCount == 0 {
		return st, errNoMaskPixels
	}
	return st, nil
}

var errNoMaskPixels = &testError{"no annotation mask pixels in region"}

type testError struct{ s string }

func (e *testError) Error() string { return e.s }

func centroidsDistancePt(a, b maskStats, dpi float64) float64 {
	return math.Hypot(a.cx-b.cx, a.cy-b.cy) * 72.0 / dpi
}

func strokeThicknessPt(mask []bool, w, h int, x0, y0, x1, y1, dpi float64) float64 {
	s := dpi / 72.0
	ax, ay, bx, by := x0*s, y0*s, x1*s, y1*s
	mx, my := (ax+bx)/2, (ay+by)/2
	dx, dy := bx-ax, by-ay
	length := math.Hypot(dx, dy)
	if length == 0 {
		return 0
	}
	ux, uy := -dy/length, dx/length
	const step = 0.25
	best := 0.0
	for offset := -30.0; offset <= 30.0; offset += 0.25 {
		run := 0
		for t := -30.0; t <= 30.0; t += step {
			px := int(math.Round(mx + ux*t*s + ux*offset*s))
			py := int(math.Round(my + uy*t*s + uy*offset*s))
			if px < 0 || px >= w || py < 0 || py >= h || !mask[py*w+px] {
				if float64(run)*step > best {
					best = float64(run) * step
				}
				run = 0
				continue
			}
			run++
		}
		if float64(run)*step > best {
			best = float64(run) * step
		}
	}
	return best
}

func normalizeText(s string) string {
	return strings.Join(strings.Fields(s), "")
}

func TestRealSampleAnnotatedExportCompare(t *testing.T) {
	gnPath := os.Getenv("KEISO_GOODNOTES")
	if gnPath == "" {
		gnPath = os.Getenv("REAL_GOODNOTES")
	}
	refPath := os.Getenv("KEISO_PDF")
	if refPath == "" {
		refPath = os.Getenv("REAL_PDF")
	}
	if gnPath == "" || refPath == "" {
		t.Skip("set KEISO_GOODNOTES and KEISO_PDF to run the real sample comparison")
	}
	if _, _, err := defaultFontLoader().load("sans"); err != nil {
		t.Skipf("embedded test fonts unavailable: %v", err)
	}
	dpi := 96.0
	if v := strings.TrimSpace(os.Getenv("KEISO_COMPARE_DPI")); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f <= 0 {
			t.Fatalf("invalid KEISO_COMPARE_DPI=%q", v)
		}
		dpi = f
	}
	ctx := context.Background()
	st, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := importer.ParseGoodNotes(ctx, gnPath, blobSink{ctx: ctx, blobs: st})
	if err != nil {
		t.Fatalf("ParseGoodNotes: %v", err)
	}
	if len(parsed.Pages) == 0 {
		t.Fatal("no pages parsed from goodnotes sample")
	}
	elementsByPage := map[int][]json.RawMessage{}
	var decoded []struct {
		Page int
		El   rawExportElement
	}
	for _, el := range parsed.Elements {
		raw, err := json.Marshal(el.Data)
		if err != nil {
			t.Fatal(err)
		}
		elementsByPage[el.PageIdx] = append(elementsByPage[el.PageIdx], raw)
		var re rawExportElement
		if err := json.Unmarshal(raw, &re); err != nil {
			t.Fatal(err)
		}
		decoded = append(decoded, struct {
			Page int
			El   rawExportElement
		}{el.PageIdx, re})
	}
	pages := make([]pageForExport, 0, len(parsed.Pages))
	for _, p := range parsed.Pages {
		bgRef, _ := p.BgRef.(map[string]any)
		pages = append(pages, pageForExport{
			Idx: p.Idx, WidthPt: p.WidthPt, HeightPt: p.HeightPt,
			BgRef: bgRef, Elements: elementsByPage[p.Idx],
		})
	}
	r := &exportRunner{blobs: st, cacheDir: t.TempDir()}
	key, err := r.run(ctx, "job-real", "book-real", "goodnotes", pages, nil)
	if err != nil {
		t.Fatalf("export annotated sample: %v", err)
	}
	exportedPDF := readExport(t, st, key)
	refPDF, err := os.ReadFile(refPath)
	if err != nil {
		t.Fatalf("read reference pdf: %v", err)
	}
	expDoc, err := fitz.NewFromMemory(exportedPDF)
	if err != nil {
		t.Fatalf("open exported pdf: %v", err)
	}
	defer expDoc.Close()
	refDoc, err := fitz.NewFromMemory(refPDF)
	if err != nil {
		t.Fatalf("open reference pdf: %v", err)
	}
	defer refDoc.Close()
	if expDoc.NumPage() != refDoc.NumPage() {
		t.Fatalf("page count exported=%d reference=%d", expDoc.NumPage(), refDoc.NumPage())
	}
	if expDoc.NumPage() != len(parsed.Pages) {
		t.Fatalf("page count exported=%d parsed=%d", expDoc.NumPage(), len(parsed.Pages))
	}
	for i := 0; i < expDoc.NumPage(); i++ {
		eb, err := expDoc.Bound(i)
		if err != nil {
			t.Fatalf("exported bound %d: %v", i+1, err)
		}
		rb, err := refDoc.Bound(i)
		if err != nil {
			t.Fatalf("reference bound %d: %v", i+1, err)
		}
		if absInt(eb.Dx()-rb.Dx()) > 1 || absInt(eb.Dy()-rb.Dy()) > 1 {
			t.Fatalf("page %d size exported=%dx%d reference=%dx%d", i+1, eb.Dx(), eb.Dy(), rb.Dx(), rb.Dy())
		}
	}

	// Known sample values (1-based page numbers).
	knownTexts := []struct {
		page int
		text string
	}{
		{page: 33, text: "真実発見と人権保障"},
		{page: 36, text: "犯罪の証明があったときだけ有罪ら原則無罪"},
		{page: 57, text: "捜査比例の原則も妥当するが、通常はこれらに吸収されるため問題にならない。"},
	}
	foundTexts := make(map[string]int, len(knownTexts))
	var foundMarker bool
	for _, d := range decoded {
		if d.El.Type == "text" {
			normalized := normalizeText(d.El.Text)
			for _, known := range knownTexts {
				if normalized != normalizeText(known.text) {
					continue
				}
				foundTexts[known.text] = d.Page
				if d.Page != known.page-1 {
					t.Errorf("known text %q page index=%d (page %d) want page %d", known.text, d.Page, d.Page+1, known.page)
				}
				if d.Page == 32 {
					if d.El.Font != "serif" {
						t.Errorf("known text font=%q want serif", d.El.Font)
					}
					if math.Abs(d.El.FontSize-6.545) > 0.05 {
						t.Errorf("known text font_size=%v want ~6.545", d.El.FontSize)
					}
					if len(d.El.Color) < 3 || d.El.Color[0] > 0.05 || d.El.Color[1] > 0.05 || d.El.Color[2] > 0.05 {
						t.Errorf("known text color=%v want black", d.El.Color)
					}
					wantFrame := []float64{203.35, 237.30, 69.82, 20.73}
					if len(d.El.Frame) != 4 {
						t.Errorf("known text frame=%v", d.El.Frame)
					} else {
						for i, want := range wantFrame {
							if math.Abs(d.El.Frame[i]-want) > 0.6 {
								t.Errorf("known text frame[%d]=%v want ~%v (full %v)", i, d.El.Frame[i], want, d.El.Frame)
							}
						}
					}
				}
			}
		}
		if d.El.Type == "stroke" && d.El.Tool == "marker" && len(d.El.Points) >= 2 {
			a, b := d.El.Points[0], d.El.Points[len(d.El.Points)-1]
			near := func(p []float64, x, y float64) bool {
				return len(p) >= 2 && math.Abs(p[0]-x) < 1.0 && math.Abs(p[1]-y) < 1.0
			}
			if (near(a, 189.93, 677.28) && near(b, 103.60, 369.43)) || (near(a, 103.60, 369.43) && near(b, 189.93, 677.28)) {
				foundMarker = true
				if math.Abs(d.El.Width-13.09) > 0.5 {
					t.Errorf("known marker width=%v want ~13.09", d.El.Width)
				}
				if len(d.El.Color) < 4 || math.Abs(d.El.Color[3]-0.5) > 0.05 {
					t.Errorf("known marker alpha=%v want ~0.5", d.El.Color)
				}
			}
		}
	}
	for _, known := range knownTexts {
		if _, ok := foundTexts[known.text]; !ok {
			t.Fatalf("known page %d text %q not found in imported elements", known.page, known.text)
		}
	}
	if !foundMarker {
		t.Fatal("known page 33 marker endpoints not found in imported elements")
	}

	// Determine pages to compare.
	var comparePages []int
	if spec := strings.TrimSpace(os.Getenv("KEISO_COMPARE_PAGES")); spec != "" {
		for _, part := range strings.Split(spec, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(part))
			if err != nil || n < 1 || n > len(parsed.Pages) {
				t.Fatalf("invalid KEISO_COMPARE_PAGES entry %q", part)
			}
			comparePages = append(comparePages, n-1)
		}
	} else {
		for idx := range parsed.Pages {
			if len(elementsByPage[idx]) > 0 {
				comparePages = append(comparePages, idx)
			}
		}
	}
	if len(comparePages) == 0 {
		t.Fatal("no annotated pages to compare")
	}
	// Known annotation texts must be present in the exported PDF text layer.
	for _, known := range knownTexts {
		pageIdx := foundTexts[known.text]
		if pageIdx < 0 || pageIdx >= expDoc.NumPage() {
			t.Errorf("known text page %d out of export range", known.page)
			continue
		}
		expText, err := expDoc.Text(pageIdx)
		if err != nil {
			t.Fatalf("extract exported page %d text: %v", pageIdx+1, err)
		}
		if !strings.Contains(normalizeText(expText), normalizeText(known.text)) {
			t.Errorf("exported page %d text missing known annotation text %q: %q", pageIdx+1, known.text, expText)
		}
		if refText, err := refDoc.Text(pageIdx); err == nil && normalizeText(refText) != "" {
			if !strings.Contains(normalizeText(refText), normalizeText(known.text)) {
				t.Logf("reference page %d text did not contain annotation text directly: %q", pageIdx+1, refText)
			}
		}
	}

	minCoverage := realMinCoverage
	maxColor := realMaxColorDiff
	if v := strings.TrimSpace(os.Getenv("KEISO_MIN_COVERAGE")); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 && f <= 1 {
			minCoverage = f
		}
	}
	if v := strings.TrimSpace(os.Getenv("KEISO_MAX_COLOR_DIFF")); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			maxColor = f
		}
	}
	dilateRadius := int(math.Ceil(dpi / 72.0))
	worstCoverage := 1.0
	worstColor := 0.0
	checkedElements := 0
	for _, pageIdx := range comparePages {
		if pageIdx < 0 || pageIdx >= expDoc.NumPage() {
			t.Fatalf("compare page %d out of range", pageIdx+1)
		}
		expImg, err := renderFitz(expDoc, pageIdx, dpi)
		if err != nil {
			t.Fatalf("render exported page %d: %v", pageIdx+1, err)
		}
		refImg, err := renderFitz(refDoc, pageIdx, dpi)
		if err != nil {
			t.Fatalf("render reference page %d: %v", pageIdx+1, err)
		}
		if absInt(expImg.w-refImg.w) > 1 || absInt(expImg.h-refImg.h) > 1 {
			t.Fatalf("page %d raster dims exported=%dx%d reference=%dx%d", pageIdx+1, expImg.w, expImg.h, refImg.w, refImg.h)
		}
		// Plain export of this page provides the background-only baseline.
		bgKey, _ := bgInfo(pages[pageIdx].BgRef)
		bgData, err := r.readBlob(ctx, bgKey)
		if err != nil {
			t.Fatalf("read page %d background: %v", pageIdx+1, err)
		}
		plainPDF, err := buildImagePDF([]imagePage{{Data: bgData, WidthPt: pages[pageIdx].WidthPt, HeightPt: pages[pageIdx].HeightPt}})
		if err != nil {
			t.Fatalf("build plain page %d: %v", pageIdx+1, err)
		}
		plainDoc, err := fitz.NewFromMemory(plainPDF)
		if err != nil {
			t.Fatalf("open plain page %d: %v", pageIdx+1, err)
		}
		plainImg, err := renderFitz(plainDoc, 0, dpi)
		_ = plainDoc.Close()
		if err != nil {
			t.Fatalf("render plain page %d: %v", pageIdx+1, err)
		}
		if plainImg.w != expImg.w || plainImg.h != expImg.h {
			t.Fatalf("plain raster dims=%dx%d want %dx%d", plainImg.w, plainImg.h, expImg.w, expImg.h)
		}
		expMask := diffMask(expImg, plainImg, realMaskThreshold)
		refMask := diffMask(refImg, plainImg, realMaskThreshold)
		expDil := dilateMask(expMask, expImg.w, expImg.h, dilateRadius)
		refDil := dilateMask(refMask, expImg.w, expImg.h, dilateRadius)
		els := elementsByPage[pageIdx]
		for ei, raw := range els {
			el, _, err := parseExportElement(raw)
			if err != nil {
				t.Fatal(err)
			}
			var region pxRect
			switch el.Type {
			case "text", "image":
				x, y, w, h := el.Frame[0], el.Frame[1], el.Frame[2], el.Frame[3]
				pad := 2.0
				region = rectInPixels(x-pad, y-pad, w+2*pad, h+2*pad, dpi, expImg.w, expImg.h)
			case "stroke":
				minX, minY := math.Inf(1), math.Inf(1)
				maxX, maxY := math.Inf(-1), math.Inf(-1)
				for _, p := range el.Points {
					if len(p) < 2 {
						continue
					}
					minX, maxX = math.Min(minX, p[0]), math.Max(maxX, p[0])
					minY, maxY = math.Min(minY, p[1]), math.Max(maxY, p[1])
				}
				if math.IsInf(minX, 0) || math.IsInf(minY, 0) {
					continue
				}
				pad := el.Width/2 + 3
				region = rectInPixels(minX-pad, minY-pad, maxX-minX+2*pad, maxY-minY+2*pad, dpi, expImg.w, expImg.h)
			default:
				continue
			}
			if region.empty() {
				continue
			}
			stStats, err := compareMaskRegion(expMask, refMask, expDil, refDil, expImg, refImg, expImg.w, region)
			if err != nil {
				t.Errorf("page %d element %d (%s): %v", pageIdx+1, ei, el.Type, err)
				continue
			}
			checkedElements++
			if stStats.coverage < worstCoverage {
				worstCoverage = stStats.coverage
			}
			if stStats.colorDif > worstColor {
				worstColor = stStats.colorDif
			}
			// Ref centroid needs separate stats from ref mask; compare via
			// refMask centroid in the same region.
			refStats, _ := compareMaskRegion(refMask, expMask, refDil, expDil, refImg, expImg, expImg.w, region)
			centroidDiff := centroidsDistancePt(stStats, refStats, dpi)
			t.Logf("page %d elem %d type=%s coverage=%.3f colorDiff=%.1f centroidDiffPt=%.2f", pageIdx+1, ei, el.Type, stStats.coverage, stStats.colorDif, centroidDiff)
			if stStats.coverage < minCoverage {
				t.Errorf("page %d element %d (%s) coverage=%.3f < %.3f", pageIdx+1, ei, el.Type, stStats.coverage, minCoverage)
			}
			if stStats.colorDif > maxColor {
				t.Errorf("page %d element %d (%s) colorDiff=%.1f > %.1f", pageIdx+1, ei, el.Type, stStats.colorDif, maxColor)
			}
			if centroidDiff > realMaxCentroidPt {
				t.Errorf("page %d element %d (%s) centroidDiff=%.2fpt > %.1fpt", pageIdx+1, ei, el.Type, centroidDiff, realMaxCentroidPt)
			}
			if el.Type == "stroke" && len(el.Points) >= 2 {
				a, b := el.Points[0], el.Points[len(el.Points)-1]
				expT := strokeThicknessPt(expMask, expImg.w, expImg.h, a[0], a[1], b[0], b[1], dpi)
				refT := strokeThicknessPt(refMask, refImg.w, refImg.h, a[0], a[1], b[0], b[1], dpi)
				t.Logf("page %d elem %d stroke thickness pt exported=%.2f reference=%.2f expected=%.2f", pageIdx+1, ei, expT, refT, el.Width)
				if math.Abs(expT-refT) > realStrokeWidthTolPt {
					t.Errorf("page %d element %d stroke thickness exported=%.2fpt reference=%.2fpt", pageIdx+1, ei, expT, refT)
				}
			}
		}
	}
	if checkedElements == 0 {
		t.Fatal("no annotation elements compared")
	}
	t.Logf("compared %d elements across %d pages; worst coverage=%.3f worst colorDiff=%.1f", checkedElements, len(comparePages), worstCoverage, worstColor)
}
