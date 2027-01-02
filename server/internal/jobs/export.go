package jobs

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/webp"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	pcmodel "github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"

	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/storage"
	"github.com/nananek/nekono-library/server/internal/web"
)

func init() {
	pcmodel.ConfigPath = "disable"
}

type imagePage struct {
	Data     []byte
	WidthPt  float64
	HeightPt float64
	Elements []exportElement
}

type exportElement struct {
	Type     string
	Tool     string
	Color    [4]float64
	Width    float64
	Points   [][]float64
	Frame    [4]float64
	Text     string
	Font     string
	FontSize float64
	Align    string
	Image    []byte
}

// buildImagePDF creates an image-and-annotation PDF with one page per entry.
func buildImagePDF(pages []imagePage) ([]byte, error) {
	return buildPDF(pages, defaultFontLoader())
}

func buildPDF(pages []imagePage, fonts *fontLoader) ([]byte, error) {
	if len(pages) == 0 {
		return nil, errors.New("no pages")
	}
	b := &pdfBuilder{next: 3}
	images := &pdfImageManager{b: b, cache: map[string]*pdfImage{}}
	fms := newPDFFontManager(b)
	if fonts != nil {
		fms.loader = fonts
	}
	gs := &pdfGStateManager{b: b, cache: map[string]*pdfGState{}}

	var pageObjs []int
	for _, p := range pages {
		if p.WidthPt <= 0 {
			p.WidthPt = 595
		}
		if p.HeightPt <= 0 {
			p.HeightPt = 842
		}
		bg, err := images.add(p.Data)
		if err != nil {
			return nil, fmt.Errorf("background image: %w", err)
		}
		pageRes := &pdfPageResources{
			xobjects: map[string]int{bg.name: bg.objNum},
			fonts:    map[string]int{},
			gstates:  map[string]int{},
		}
		var content bytes.Buffer
		fmt.Fprintf(&content, "q %s 0 0 %s 0 0 cm /%s Do Q\n",
			pdfNum(p.WidthPt), pdfNum(p.HeightPt), bg.name)
		for i, el := range p.Elements {
			if err := drawExportElement(&content, el, p.WidthPt, p.HeightPt, images, fms, gs, pageRes); err != nil {
				return nil, fmt.Errorf("page annotation %d: %w", i+1, err)
			}
		}
		contentObj := b.allocStream(content.Bytes(), "")
		pageObj := b.allocObj(nil)
		b.set(pageObj, []byte(fmt.Sprintf(
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %s %s] /Resources << %s >> /Contents %d 0 R >>",
			pdfNum(p.WidthPt), pdfNum(p.HeightPt), pageRes.dict(), contentObj)))
		pageObjs = append(pageObjs, pageObj)
	}
	if err := fms.finalize(); err != nil {
		return nil, err
	}
	b.set(1, []byte("<< /Type /Catalog /Pages 2 0 R >>"))
	var kids []string
	for _, n := range pageObjs {
		kids = append(kids, fmt.Sprintf("%d 0 R", n))
	}
	b.set(2, []byte(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(pageObjs))))
	return b.bytes()
}

type pdfBuilder struct {
	next int
	objs map[int][]byte
}

func (b *pdfBuilder) alloc() int {
	if b.objs == nil {
		b.objs = map[int][]byte{}
	}
	n := b.next
	if n < 3 {
		n = 3
	}
	b.next = n + 1
	return n
}

func (b *pdfBuilder) set(num int, body []byte) {
	if b.objs == nil {
		b.objs = map[int][]byte{}
	}
	b.objs[num] = body
}

func (b *pdfBuilder) allocObj(body []byte) int {
	n := b.alloc()
	if body != nil {
		b.set(n, body)
	}
	return n
}

func (b *pdfBuilder) allocStream(data []byte, extraDict string) int {
	if extraDict != "" {
		extraDict = " " + extraDict
	}
	var body bytes.Buffer
	fmt.Fprintf(&body, "<< /Length %d%s >>\nstream\n", len(data), extraDict)
	body.Write(data)
	body.WriteString("\nendstream")
	return b.allocObj(body.Bytes())
}

func (b *pdfBuilder) allocFlateStream(data []byte, extraDict string) (int, error) {
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	if _, err := zw.Write(data); err != nil {
		return 0, err
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	if extraDict != "" {
		extraDict = " " + extraDict
	}
	var body bytes.Buffer
	fmt.Fprintf(&body, "<< /Length %d /Filter /FlateDecode%s >>\nstream\n", compressed.Len(), extraDict)
	body.Write(compressed.Bytes())
	body.WriteString("\nendstream")
	return b.allocObj(body.Bytes()), nil
}

func (b *pdfBuilder) bytes() ([]byte, error) {
	maxNum := b.next - 1
	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	offsets := make([]int, maxNum+1)
	for n := 1; n <= maxNum; n++ {
		body, ok := b.objs[n]
		if !ok {
			return nil, fmt.Errorf("missing pdf object %d", n)
		}
		offsets[n] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n", n)
		out.Write(body)
		out.WriteString("\nendobj\n")
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", maxNum+1)
	for n := 1; n <= maxNum; n++ {
		fmt.Fprintf(&out, "%010d 00000 n \n", offsets[n])
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", maxNum+1, xref)
	return out.Bytes(), nil
}

type pdfPageResources struct {
	xobjects map[string]int
	fonts    map[string]int
	gstates  map[string]int
}

func (r *pdfPageResources) dict() string {
	var parts []string
	if len(r.xobjects) > 0 {
		parts = append(parts, "/XObject << "+pdfResourceDict(r.xobjects)+" >>")
	}
	if len(r.fonts) > 0 {
		parts = append(parts, "/Font << "+pdfResourceDict(r.fonts)+" >>")
	}
	if len(r.gstates) > 0 {
		parts = append(parts, "/ExtGState << "+pdfResourceDict(r.gstates)+" >>")
	}
	return strings.Join(parts, " ")
}

func pdfResourceDict(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "/%s %d 0 R", k, m[k])
	}
	return b.String()
}

func pdfNum(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "0"
	}
	if math.Abs(v) < 0.00005 {
		v = 0
	}
	s := strconv.FormatFloat(v, 'f', 4, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}

// ---- images ----

type pdfImage struct {
	name   string
	objNum int
}

type pdfImageManager struct {
	b      *pdfBuilder
	cache  map[string]*pdfImage
	nextID int
}

func (m *pdfImageManager) add(data []byte) (*pdfImage, error) {
	if len(data) == 0 {
		return nil, errors.New("empty image")
	}
	sum := sha256.Sum256(data)
	key := hex.EncodeToString(sum[:])
	if im, ok := m.cache[key]; ok {
		return im, nil
	}
	m.nextID++
	name := fmt.Sprintf("Im%d", m.nextID)
	img, err := m.embed(data, name)
	if err != nil {
		return nil, err
	}
	m.cache[key] = img
	return img, nil
}

const maxEmbeddedImagePixels = 100_000_000

func (m *pdfImageManager) embed(data []byte, name string) (*pdfImage, error) {
	ct := detectImageType(data)
	if ct == "" {
		return nil, errors.New("unsupported image format")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxEmbeddedImagePixels {
		return nil, errors.New("invalid image dimensions")
	}
	if ct == "image/jpeg" {
		if format != "jpeg" {
			return nil, errors.New("invalid jpeg")
		}
		colorSpace, decode, err := jpegPDFColorSpace(data)
		if err != nil {
			return nil, err
		}
		extra := ""
		if decode {
			extra = " /Decode [1 0 1 0 1 0 1 0]"
		}
		num := m.b.allocStream(data, fmt.Sprintf(
			"/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace %s /BitsPerComponent 8 /Filter /DCTDecode%s",
			cfg.Width, cfg.Height, colorSpace, extra))
		return &pdfImage{name: name, objNum: num}, nil
	}
	wantFormat := "png"
	if ct == "image/webp" {
		wantFormat = "webp"
	}
	if format != wantFormat {
		return nil, errors.New("invalid image format")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 || int64(w)*int64(h) > maxEmbeddedImagePixels {
		return nil, errors.New("invalid image dimensions")
	}
	pixelCount := int64(w) * int64(h)
	rgb := make([]byte, 0, int(pixelCount*3))
	alpha := make([]byte, 0, int(pixelCount))
	opaque := true
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, a := img.At(x, y).RGBA()
			rgb = append(rgb, byte(r>>8), byte(g>>8), byte(b>>8))
			ab := byte(a >> 8)
			alpha = append(alpha, ab)
			if ab != 0xFF {
				opaque = false
			}
		}
	}
	extra := ""
	alphaNum := 0
	if !opaque {
		var err error
		alphaNum, err = m.b.allocFlateStream(alpha, fmt.Sprintf(
			"/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceGray /BitsPerComponent 8",
			w, h))
		if err != nil {
			return nil, err
		}
		extra = fmt.Sprintf(" /SMask %d 0 R", alphaNum)
	}
	num, err := m.b.allocFlateStream(rgb, fmt.Sprintf(
		"/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8%s",
		w, h, extra))
	if err != nil {
		return nil, err
	}
	return &pdfImage{name: name, objNum: num}, nil
}

// jpegPDFColorSpace chooses the PDF color space from the JPEG frame header.
// Adobe APP14 transform=0 4-component streams store inverted CMYK samples and
// need the complementary Decode array; transform=2 (YCCK) streams already
// decode to direct CMYK ink values and must not be inverted again.
func jpegPDFColorSpace(data []byte) (colorSpace string, decode bool, err error) {
	if len(data) < 2 || data[0] != 0xFF || data[1] != 0xD8 {
		return "", false, errors.New("invalid jpeg")
	}
	components := 0
	adobe := false
	var adobeTransform byte
	i := 2
	for i+2 <= len(data) {
		if data[i] != 0xFF {
			i++
			continue
		}
		marker := data[i+1]
		if marker == 0xFF {
			i++
			continue
		}
		if marker == 0x00 {
			// Extraneous FF00 bytes in the header are skipped, matching
			// Go's image/jpeg decoder and libjpeg marker resynchronization.
			i += 2
			continue
		}
		if marker == 0xD8 || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			i += 2
			continue
		}
		if marker == 0xD9 || marker == 0xDA {
			break
		}
		if i+4 > len(data) {
			break
		}
		segLen := int(binary.BigEndian.Uint16(data[i+2 : i+4]))
		if segLen < 2 || i+2+segLen > len(data) {
			break
		}
		seg := data[i+4 : i+2+segLen]
		switch {
		case marker == 0xEE && len(seg) >= 12 && string(seg[:5]) == "Adobe":
			adobe = true
			adobeTransform = seg[11]
		case marker >= 0xC0 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC:
			if components != 0 {
				return "", false, errors.New("multiple jpeg frame headers")
			}
			if len(seg) < 6 {
				return "", false, errors.New("invalid jpeg frame header")
			}
			components = int(seg[5])
		}
		i += 2 + segLen
	}
	switch components {
	case 1:
		return "/DeviceGray", false, nil
	case 3:
		return "/DeviceRGB", false, nil
	case 4:
		if adobe {
			switch adobeTransform {
			case 0:
				return "/DeviceCMYK", true, nil
			case 2:
				return "/DeviceCMYK", false, nil
			default:
				return "", false, errors.New("unsupported Adobe APP14 transform")
			}
		}
		return "/DeviceCMYK", false, nil
	default:
		return "", false, errors.New("invalid jpeg component count")
	}
}

func detectImageType(data []byte) string {
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg"
	}
	if len(data) >= 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n" {
		return "image/png"
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp"
	}
	return ""
}

// ---- graphics states ----

type pdfGState struct {
	name   string
	objNum int
}

type pdfGStateManager struct {
	b      *pdfBuilder
	cache  map[string]*pdfGState
	nextID int
}

func (m *pdfGStateManager) get(alpha float64, multiply bool) *pdfGState {
	if alpha < 0 {
		alpha = 0
	}
	if alpha > 1 {
		alpha = 1
	}
	bm := ""
	key := fmt.Sprintf("a=%.4f", alpha)
	if multiply {
		key += ";bm=multiply"
		bm = " /BM /Multiply"
	}
	if gs, ok := m.cache[key]; ok {
		return gs
	}
	m.nextID++
	name := fmt.Sprintf("GS%d", m.nextID)
	num := m.b.allocObj([]byte(fmt.Sprintf("<< /Type /ExtGState /ca %s /CA %s%s >>",
		pdfNum(alpha), pdfNum(alpha), bm)))
	gs := &pdfGState{name: name, objNum: num}
	m.cache[key] = gs
	return gs
}

// ---- drawing ----

func drawExportElement(out *bytes.Buffer, el exportElement, pageW, pageH float64, images *pdfImageManager, fonts *pdfFontManager, gs *pdfGStateManager, res *pdfPageResources) error {
	switch el.Type {
	case "stroke":
		return drawStroke(out, el, pageH, gs, res)
	case "text":
		return drawText(out, el, pageW, pageH, fonts, gs, res)
	case "image":
		if len(el.Image) == 0 {
			return errors.New("image element has no data")
		}
		im, err := images.add(el.Image)
		if err != nil {
			return err
		}
		res.xobjects[im.name] = im.objNum
		x, y, w, h := el.Frame[0], el.Frame[1], el.Frame[2], el.Frame[3]
		if w <= 0 || h <= 0 {
			return nil
		}
		fmt.Fprintf(out, "q %s 0 0 %s %s %s cm /%s Do Q\n",
			pdfNum(w), pdfNum(h), pdfNum(x), pdfNum(pageH-y-h), im.name)
		return nil
	default:
		return fmt.Errorf("unsupported annotation type %q", el.Type)
	}
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func elementColor(el exportElement, defaultAlpha float64) (r, g, b, a float64) {
	r, g, b, a = el.Color[0], el.Color[1], el.Color[2], el.Color[3]
	if math.IsNaN(r) || math.IsNaN(g) || math.IsNaN(b) {
		r, g, b = 0, 0, 0
	}
	if math.IsNaN(a) {
		a = defaultAlpha
	}
	return clamp01(r), clamp01(g), clamp01(b), clamp01(a)
}

func pointPressure(p []float64) float64 {
	if len(p) >= 3 {
		return clamp01(p[2])
	}
	return 1
}

func pointTilt(p []float64) float64 {
	var tx, ty float64
	if len(p) >= 4 {
		tx = p[3]
	}
	if len(p) >= 5 {
		ty = p[4]
	}
	return math.Min(1, math.Hypot(tx/90, ty/90))
}

func drawStroke(out *bytes.Buffer, el exportElement, pageH float64, gs *pdfGStateManager, res *pdfPageResources) error {
	pts := make([][]float64, 0, len(el.Points))
	for _, p := range el.Points {
		if len(p) < 2 || math.IsNaN(p[0]) || math.IsNaN(p[1]) {
			continue
		}
		pts = append(pts, p)
	}
	if len(pts) == 0 {
		return nil
	}
	baseWidth := el.Width
	if math.IsNaN(baseWidth) || baseWidth <= 0 {
		baseWidth = 1
	}
	isMarker := el.Tool == "marker"
	defaultAlpha := 1.0
	if isMarker {
		defaultAlpha = 0.5
	}
	r, g, b, alpha := elementColor(el, defaultAlpha)
	gstate := gs.get(alpha, isMarker)
	res.gstates[gstate.name] = gstate.objNum
	widthAt := func(p []float64) float64 {
		if isMarker {
			return baseWidth
		}
		return math.Max(0.1, baseWidth*(0.4+0.6*pointPressure(p))*(1+0.25*pointTilt(p)))
	}
	toPDF := func(x, y float64) (float64, float64) { return x, pageH - y }
	circle := func(x, y, radius float64) {
		k := 0.5522847498307936 * radius
		cx, cy := toPDF(x, y)
		fmt.Fprintf(out, "q /%s gs %s %s %s rg %s %s m ",
			gstate.name, pdfNum(r), pdfNum(g), pdfNum(b), pdfNum(cx+radius), pdfNum(cy))
		fmt.Fprintf(out, "%s %s %s %s %s %s c ", pdfNum(cx+radius), pdfNum(cy+k), pdfNum(cx+k), pdfNum(cy+radius), pdfNum(cx), pdfNum(cy+radius))
		fmt.Fprintf(out, "%s %s %s %s %s %s c ", pdfNum(cx-k), pdfNum(cy+radius), pdfNum(cx-radius), pdfNum(cy+k), pdfNum(cx-radius), pdfNum(cy))
		fmt.Fprintf(out, "%s %s %s %s %s %s c ", pdfNum(cx-radius), pdfNum(cy-k), pdfNum(cx-k), pdfNum(cy-radius), pdfNum(cx), pdfNum(cy-radius))
		fmt.Fprintf(out, "%s %s %s %s %s %s c f Q\n", pdfNum(cx+k), pdfNum(cy-radius), pdfNum(cx+radius), pdfNum(cy-k), pdfNum(cx+radius), pdfNum(cy))
	}
	if len(pts) == 1 {
		w := widthAt(pts[0])
		circle(pts[0][0], pts[0][1], math.Max(0.15, w/2))
		return nil
	}
	fmt.Fprintf(out, "q /%s gs %s %s %s RG 1 J 1 j\n", gstate.name, pdfNum(r), pdfNum(g), pdfNum(b))
	drawQuad := func(a, ctrl, bPoint []float64, width float64) {
		ax, ay := toPDF(a[0], a[1])
		cx, cy := toPDF(ctrl[0], ctrl[1])
		bx, by := toPDF(bPoint[0], bPoint[1])
		c1x, c1y := ax+2.0/3.0*(cx-ax), ay+2.0/3.0*(cy-ay)
		c2x, c2y := bx+2.0/3.0*(cx-bx), by+2.0/3.0*(cy-by)
		fmt.Fprintf(out, "%s w %s %s m %s %s %s %s %s %s c S\n",
			pdfNum(width), pdfNum(ax), pdfNum(ay),
			pdfNum(c1x), pdfNum(c1y), pdfNum(c2x), pdfNum(c2y), pdfNum(bx), pdfNum(by))
	}
	if len(pts) == 2 {
		mid := []float64{(pts[0][0] + pts[1][0]) / 2, (pts[0][1] + pts[1][1]) / 2}
		drawQuad(pts[0], mid, pts[1], widthAt(pts[0]))
	} else {
		prev := pts[0]
		for i := 1; i < len(pts)-1; i++ {
			next := pts[i+1]
			mid := []float64{(pts[i][0] + next[0]) / 2, (pts[i][1] + next[1]) / 2}
			drawQuad(prev, pts[i], mid, widthAt(pts[i]))
			prev = mid
		}
		drawQuad(prev, pts[len(pts)-2], pts[len(pts)-1], widthAt(pts[len(pts)-2]))
	}
	out.WriteString("Q\n")
	return nil
}

func drawText(out *bytes.Buffer, el exportElement, pageW, pageH float64, fonts *pdfFontManager, gs *pdfGStateManager, res *pdfPageResources) error {
	if el.Text == "" {
		return nil
	}
	kind := el.Font
	if kind != "serif" && kind != "rounded" {
		kind = "sans"
	}
	pf, err := fonts.get(kind)
	if err != nil {
		return err
	}
	res.fonts[pf.resName] = pf.objNum
	fontSize := el.FontSize
	if math.IsNaN(fontSize) || fontSize <= 0 {
		fontSize = 12
	}
	x, y, w, h := el.Frame[0], el.Frame[1], el.Frame[2], el.Frame[3]
	if w <= 0 || h <= 0 {
		return nil
	}
	r, g, b, alpha := elementColor(el, 1)
	gstate := gs.get(alpha, false)
	res.gstates[gstate.name] = gstate.objNum
	lines := wrapAnnotationText(el.Text, w, fontSize, pf)
	lineHeight := fontSize * 1.25
	ascent := pf.ascentEm * fontSize
	var textBuf bytes.Buffer
	fmt.Fprintf(&textBuf, "q %s %s %s %s re W n\n", pdfNum(x), pdfNum(pageH-y-h), pdfNum(w), pdfNum(h))
	fmt.Fprintf(&textBuf, "/%s gs %s %s %s rg\n", gstate.name, pdfNum(r), pdfNum(g), pdfNum(b))
	for i, line := range lines {
		if line == "" {
			continue
		}
		lineW := pf.measure(line, fontSize)
		drawX := x
		switch el.Align {
		case "center":
			drawX = x + (w-lineW)/2
		case "right":
			drawX = x + w - lineW
		}
		baselineTop := y + float64(i)*lineHeight + ascent
		baseY := pageH - baselineTop
		encoded, err := pf.encodeText(line)
		if err != nil {
			return err
		}
		if encoded == "" {
			continue
		}
		fmt.Fprintf(&textBuf, "BT /%s %s Tf 1 0 0 1 %s %s Tm <%s> Tj ET\n",
			pf.resName, pdfNum(fontSize), pdfNum(drawX), pdfNum(baseY), encoded)
	}
	textBuf.WriteString("Q\n")
	out.Write(textBuf.Bytes())
	return nil
}

func wrapAnnotationText(text string, maxWidth, fontSize float64, pf *embeddedPDFFont) []string {
	var lines []string
	for _, paragraph := range strings.Split(text, "\n") {
		if paragraph == "" {
			lines = append(lines, "")
			continue
		}
		line := ""
		for _, r := range paragraph {
			candidate := line + string(r)
			if line != "" && pf.measure(candidate, fontSize) > maxWidth {
				lines = append(lines, line)
				line = string(r)
			} else {
				line = candidate
			}
		}
		lines = append(lines, line)
	}
	return lines
}

// ---- embedded TrueType fonts ----

type fontLoader struct {
	fsys fs.FS
	dirs []string
}

func defaultFontLoader() *fontLoader {
	dirs := []string{"/fonts"}
	if d := strings.TrimSpace(os.Getenv("LIBRARY_FONT_DIR")); d != "" {
		dirs = append([]string{d}, dirs...)
	}
	return &fontLoader{fsys: web.FS(), dirs: dirs}
}

func fontFileForKind(kind string) (filename, baseName string) {
	switch kind {
	case "serif":
		return "NotoSerifJP.ttf", "NotoSerifJP"
	case "rounded":
		return "MPLUSRounded1c-Regular.ttf", "MPLUSRounded1c-Regular"
	default:
		return "NotoSansJP.ttf", "NotoSansJP"
	}
}

func (l *fontLoader) load(kind string) (string, []byte, error) {
	filename, baseName := fontFileForKind(kind)
	if l != nil && l.fsys != nil {
		if data, err := fs.ReadFile(l.fsys, "fonts/"+filename); err == nil && len(data) > 0 {
			return baseName, data, nil
		}
	}
	if l != nil {
		for _, dir := range l.dirs {
			if dir == "" {
				continue
			}
			if data, err := os.ReadFile(filepath.Join(dir, filename)); err == nil && len(data) > 0 {
				return baseName, data, nil
			}
		}
	}
	return "", nil, fmt.Errorf("font_missing: %s font %s is not embedded and not found in font directories", kind, filename)
}

type pdfFontManager struct {
	b      *pdfBuilder
	loader *fontLoader
	fonts  map[string]*embeddedPDFFont
	nextID int
}

func newPDFFontManager(b *pdfBuilder) *pdfFontManager {
	return &pdfFontManager{b: b, loader: defaultFontLoader(), fonts: map[string]*embeddedPDFFont{}}
}

func (m *pdfFontManager) get(kind string) (*embeddedPDFFont, error) {
	if f, ok := m.fonts[kind]; ok {
		return f, nil
	}
	name, data, err := m.loader.load(kind)
	if err != nil {
		return nil, err
	}
	sf, err := sfnt.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("parse font %s: %w", name, err)
	}
	var buf sfnt.Buffer
	metrics, err := sf.Metrics(&buf, fixed.I(int(sf.UnitsPerEm())), font.HintingNone)
	if err != nil {
		return nil, fmt.Errorf("font metrics %s: %w", name, err)
	}
	bounds, err := sf.Bounds(&buf, fixed.I(int(sf.UnitsPerEm())), font.HintingNone)
	if err != nil {
		return nil, fmt.Errorf("font bounds %s: %w", name, err)
	}
	units := float64(sf.UnitsPerEm())
	m.nextID++
	f := &embeddedPDFFont{
		kind:        kind,
		name:        name,
		data:        data,
		sfnt:        sf,
		units:       units,
		ascentEm:    float64(metrics.Ascent) / 64 / units,
		descentEm:   float64(metrics.Descent) / 64 / units,
		capHeightEm: float64(metrics.CapHeight) / 64 / units,
		bbox: [4]float64{
			float64(bounds.Min.X) / 64 / units * 1000,
			-float64(bounds.Max.Y) / 64 / units * 1000,
			float64(bounds.Max.X) / 64 / units * 1000,
			-float64(bounds.Min.Y) / 64 / units * 1000,
		},
		resName:  fmt.Sprintf("F%d", m.nextID),
		objNum:   m.b.alloc(),
		advances: map[sfnt.GlyphIndex]float64{},
		used:     map[sfnt.GlyphIndex]rune{},
	}
	m.fonts[kind] = f
	return f, nil
}

func (m *pdfFontManager) finalize() error {
	kinds := make([]string, 0, len(m.fonts))
	for k := range m.fonts {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		if err := m.fonts[k].finalize(m.b); err != nil {
			return err
		}
	}
	return nil
}

type embeddedPDFFont struct {
	kind        string
	name        string
	data        []byte
	sfnt        *sfnt.Font
	units       float64
	ascentEm    float64
	descentEm   float64
	capHeightEm float64
	bbox        [4]float64
	resName     string
	objNum      int
	advances    map[sfnt.GlyphIndex]float64
	used        map[sfnt.GlyphIndex]rune
}

func (f *embeddedPDFFont) glyphIndex(r rune) (sfnt.GlyphIndex, error) {
	var buf sfnt.Buffer
	gid, err := f.sfnt.GlyphIndex(&buf, r)
	if err != nil {
		return 0, err
	}
	return gid, nil
}

func (f *embeddedPDFFont) advanceEm(gid sfnt.GlyphIndex) (float64, error) {
	if w, ok := f.advances[gid]; ok {
		return w, nil
	}
	ppem := fixed.I(int(f.sfnt.UnitsPerEm()))
	var buf sfnt.Buffer
	adv, err := f.sfnt.GlyphAdvance(&buf, gid, ppem, font.HintingNone)
	if err != nil {
		return 0, err
	}
	w := float64(adv) / 64 / f.units
	f.advances[gid] = w
	return w, nil
}

func (f *embeddedPDFFont) measure(s string, fontSize float64) float64 {
	total := 0.0
	for _, r := range s {
		gid, err := f.glyphIndex(r)
		if err != nil {
			continue
		}
		w, err := f.advanceEm(gid)
		if err != nil {
			continue
		}
		total += w * fontSize
	}
	return total
}

func (f *embeddedPDFFont) encodeText(s string) (string, error) {
	var b strings.Builder
	for _, r := range s {
		gid, err := f.glyphIndex(r)
		if err != nil {
			return "", err
		}
		if gid > 0xFFFF {
			return "", fmt.Errorf("glyph id %d out of range", gid)
		}
		if _, exists := f.used[gid]; !exists {
			f.used[gid] = r
		}
		fmt.Fprintf(&b, "%04X", uint16(gid))
	}
	return b.String(), nil
}

func (f *embeddedPDFFont) finalize(b *pdfBuilder) error {
	// Ensure ToUnicode and widths are deterministic.
	used := make([]int, 0, len(f.used))
	for gid := range f.used {
		used = append(used, int(gid))
	}
	sort.Ints(used)
	var widths strings.Builder
	widths.WriteByte('[')
	for i, g := range used {
		w, err := f.advanceEm(sfnt.GlyphIndex(g))
		if err != nil {
			return err
		}
		if i > 0 {
			widths.WriteByte(' ')
		}
		fmt.Fprintf(&widths, "%d [%d]", g, int(math.Round(w*1000)))
	}
	widths.WriteByte(']')
	var cmap strings.Builder
	cmap.WriteString("/CIDInit /ProcSet findresource begin\n")
	fmt.Fprintf(&cmap, "12 dict begin\nbegincmap\n/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n")
	fmt.Fprintf(&cmap, "/CMapName /%s-Identity-UCS def\n/CMapType 2 def\n", f.name)
	cmap.WriteString("1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	const chunk = 100
	for start := 0; start < len(used); start += chunk {
		end := start + chunk
		if end > len(used) {
			end = len(used)
		}
		fmt.Fprintf(&cmap, "%d beginbfchar\n", end-start)
		for _, g := range used[start:end] {
			r := f.used[sfnt.GlyphIndex(g)]
			var utf16s []uint16
			if r <= 0xFFFF {
				utf16s = []uint16{uint16(r)}
			} else {
				utf16s = utf16.Encode([]rune{r})
			}
			var hexStr strings.Builder
			for _, u := range utf16s {
				fmt.Fprintf(&hexStr, "%04X", u)
			}
			fmt.Fprintf(&cmap, "<%04X> <%s>\n", g, hexStr.String())
		}
		cmap.WriteString("endbfchar\n")
	}
	cmap.WriteString("endcmap\nCMapName currentdict /CMap defineresource pop\nend\nend\n")
	cmapObj, err := b.allocFlateStream([]byte(cmap.String()), "")
	if err != nil {
		return err
	}
	fontFileObj, err := b.allocFlateStream(f.data, fmt.Sprintf("/Length1 %d", len(f.data)))
	if err != nil {
		return err
	}
	capHeight := f.capHeightEm
	if capHeight <= 0 {
		capHeight = f.ascentEm * 0.7
	}
	scale := func(v float64) int { return int(math.Round(v * 1000)) }
	flags := 4
	descriptorObj := b.allocObj([]byte(fmt.Sprintf(
		"<< /Type /FontDescriptor /FontName /%s /Flags %d /FontBBox [%d %d %d %d] /ItalicAngle 0 /Ascent %d /Descent %d /CapHeight %d /StemV 80 /FontFile2 %d 0 R >>",
		f.name, flags,
		scale(f.bbox[0]/1000), scale(f.bbox[1]/1000), scale(f.bbox[2]/1000), scale(f.bbox[3]/1000),
		scale(f.ascentEm), scale(-f.descentEm), scale(capHeight), fontFileObj)))
	cidObj := b.allocObj([]byte(fmt.Sprintf(
		"<< /Type /Font /Subtype /CIDFontType2 /BaseFont /%s /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /FontDescriptor %d 0 R /CIDToGIDMap /Identity /DW 1000 /W %s >>",
		f.name, descriptorObj, widths.String())))
	b.set(f.objNum, []byte(fmt.Sprintf(
		"<< /Type /Font /Subtype /Type0 /BaseFont /%s /Encoding /Identity-H /DescendantFonts [%d 0 R] /ToUnicode %d 0 R >>",
		f.name, cidObj, cmapObj)))
	return nil
}

// ---- element JSON ----

type rawExportElement struct {
	ID         string      `json:"id"`
	Type       string      `json:"type"`
	Tool       string      `json:"tool"`
	Color      []float64   `json:"color"`
	Width      float64     `json:"width"`
	Points     [][]float64 `json:"points"`
	Frame      []float64   `json:"frame"`
	Text       string      `json:"text"`
	Font       string      `json:"font"`
	FontSize   float64     `json:"font_size"`
	Align      string      `json:"align"`
	Attachment string      `json:"attachment"`
}

func parseExportElement(raw json.RawMessage) (exportElement, string, error) {
	var r rawExportElement
	if err := json.Unmarshal(raw, &r); err != nil {
		return exportElement{}, "", fmt.Errorf("decode annotation: %w", err)
	}
	el := exportElement{
		Type: r.Type, Tool: r.Tool, Width: r.Width, Points: r.Points,
		Text: r.Text, Font: r.Font, FontSize: r.FontSize, Align: r.Align,
		Color: [4]float64{0, 0, 0, 1},
	}
	if len(r.Color) == 4 {
		copy(el.Color[:], r.Color)
	} else if len(r.Color) == 3 {
		copy(el.Color[:3], r.Color)
		el.Color[3] = 1
	}
	if len(r.Frame) == 4 {
		copy(el.Frame[:], r.Frame)
	}
	return el, r.Attachment, nil
}

type exportRunner struct {
	blobs      storage.BlobStore
	cacheDir   string
	fontLoader *fontLoader
}

func (r *exportRunner) run(ctx context.Context, jobID string, bookID string, sourceKind string, pages []pageForExport, outlines []model.OutlineNode) (string, error) {
	if err := os.MkdirAll(filepath.Join(r.cacheDir, "exports"), 0o755); err != nil {
		return "", err
	}
	pages = append([]pageForExport(nil), pages...)
	sort.SliceStable(pages, func(i, j int) bool { return pages[i].Idx < pages[j].Idx })
	if len(pages) == 0 {
		return "", errors.New("book has no pages")
	}
	ip := make([]imagePage, 0, len(pages))
	imageCache := map[string][]byte{}
	for _, p := range pages {
		kind, _ := bgKind(p.BgRef)
		if kind == "pdf" {
			return "", errors.New("legacy_pdf_background: 旧形式の本です。削除して取り込み直してください")
		}
		key, _ := bgInfo(p.BgRef)
		if key == "" {
			return "", fmt.Errorf("page %d has no image", p.Idx)
		}
		data, err := r.readBlob(ctx, key)
		if err != nil {
			return "", fmt.Errorf("page %d image: %w", p.Idx, err)
		}
		ipage := imagePage{Data: data, WidthPt: p.WidthPt, HeightPt: p.HeightPt}
		for _, raw := range p.Elements {
			el, attachment, err := parseExportElement(raw)
			if err != nil {
				return "", fmt.Errorf("page %d annotation: %w", p.Idx, err)
			}
			if el.Type == "image" {
				if len(attachment) != 64 {
					return "", fmt.Errorf("page %d image annotation has invalid attachment", p.Idx)
				}
				imgKey := storage.AssetKey(strings.ToLower(attachment))
				imgData, ok := imageCache[imgKey]
				if !ok {
					imgData, err = r.readBlob(ctx, imgKey)
					if err != nil {
						return "", fmt.Errorf("page %d image annotation: %w", p.Idx, err)
					}
					imageCache[imgKey] = imgData
				}
				el.Image = imgData
			}
			ipage.Elements = append(ipage.Elements, el)
		}
		ip = append(ip, ipage)
	}
	var out []byte
	var err error
	if r.fontLoader != nil {
		out, err = buildPDF(ip, r.fontLoader)
	} else {
		out, err = buildImagePDF(ip)
	}
	if err != nil {
		return "", err
	}
	out, err = applyOutlines(ctx, out, outlines, len(pages))
	if err != nil {
		return "", fmt.Errorf("write outlines: %w", err)
	}
	key := storage.ExportKey(jobID)
	if err := r.blobs.Put(ctx, key, bytes.NewReader(out), int64(len(out)), "application/pdf"); err != nil {
		return "", err
	}
	return key, nil
}

func (r *exportRunner) readBlob(ctx context.Context, key string) ([]byte, error) {
	rc, err := r.blobs.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func buildBookmarks(nodes []model.OutlineNode, pageCount int) []pdfcpu.Bookmark {
	if pageCount <= 0 {
		return nil
	}
	var out []pdfcpu.Bookmark
	for _, n := range nodes {
		page := n.PageIdx
		if page < 0 {
			page = 0
		}
		if page >= pageCount {
			page = pageCount - 1
		}
		title := n.Title
		if strings.TrimSpace(title) == "" {
			title = "Untitled"
		}
		bm := pdfcpu.Bookmark{Title: title, PageFrom: int(model.PageNumberFromIndex(model.PageIndex(page)))}
		if len(n.Children) > 0 {
			bm.Kids = buildBookmarks(n.Children, pageCount)
		}
		out = append(out, bm)
	}
	return out
}

func applyOutlines(ctx context.Context, data []byte, outlines []model.OutlineNode, pageCount int) ([]byte, error) {
	if pageCount <= 0 {
		return nil, errors.New("no pages")
	}
	pdfCtx, err := api.ReadAndValidate(ctx, bytes.NewReader(data), pcmodel.NewDefaultConfiguration())
	if err != nil {
		return nil, err
	}
	bms := buildBookmarks(outlines, pageCount)
	if len(bms) > 0 {
		if err := pdfcpu.AddBookmarks(ctx, pdfCtx, bms, true); err != nil {
			return nil, err
		}
	} else {
		if _, err := pdfcpu.RemoveBookmarks(ctx, pdfCtx); err != nil && !errors.Is(err, pdfcpu.ErrNoBookmarks) {
			return nil, err
		}
	}
	var buf bytes.Buffer
	if err := api.WriteContext(ctx, pdfCtx, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type pageForExport struct {
	Idx      int
	WidthPt  float64
	HeightPt float64
	BgRef    map[string]any
	Elements []json.RawMessage
}

func bgInfo(ref map[string]any) (string, int) {
	if ref == nil {
		return "", 0
	}
	key, _ := ref["object_key"].(string)
	page := 0
	if f, ok := ref["page"].(float64); ok {
		page = int(f)
	}
	return key, page
}

func bgKind(ref map[string]any) (string, int) {
	if ref == nil {
		return "", 0
	}
	k, _ := ref["kind"].(string)
	page := 0
	if f, ok := ref["page"].(float64); ok {
		page = int(f)
	}
	return k, page
}
