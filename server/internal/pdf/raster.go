package pdf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"strings"

	"github.com/gen2brain/go-fitz"
	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	pcmodel "github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"

	"github.com/nananek/nekono-library/server/internal/model"
)

// Raster limits protect against pathologically large PDF pages. Normal pages
// are rendered at their metadata-derived size without downscaling.
const (
	MaxPageDimension = 12000
	MaxPagePixels    = 100_000_000
	FallbackPageDPI  = 300.0
)

// RasterPage is the image representation of one PDF page.
type RasterPage struct {
	Data        []byte
	ContentType string
	WidthPx     int
	HeightPx    int
	WidthPt     float64
	HeightPt    float64
	DPI         float64
	Source      string // "embedded" or "rendered"
}

// PageMeta describes the effective displayed page geometry after CropBox,
// UserUnit and Rotate are applied.
type PageMeta struct {
	WidthPt  float64
	HeightPt float64
	Rotate   int
	UserUnit float64
}

// Rasterizer opens a PDF once and can rasterize its pages. Embedded images on
// image-dominant pages are extracted with their original encoded bytes when
// possible; vector/composite pages are rendered at the metadata-derived
// fallback resolution.
type Rasterizer struct {
	data  []byte
	doc   *fitz.Document
	ctx   *pcmodel.Context
	metas []PageMeta
}

func NewRasterizer(ctx context.Context, data []byte) (*Rasterizer, error) {
	if len(data) < 5 || string(data[:5]) != "%PDF-" {
		return nil, errors.New("not a PDF")
	}
	conf := pcmodel.NewDefaultConfiguration()
	conf.Cmd = pcmodel.EXTRACTIMAGES
	conf.Optimize = true
	pc, err := api.ReadValidateAndOptimize(ctx, bytes.NewReader(data), conf, nil)
	if err != nil {
		return nil, fmt.Errorf("read pdf: %w", err)
	}
	doc, err := fitz.NewFromMemory(data)
	if err != nil {
		return nil, fmt.Errorf("open pdf renderer: %w", err)
	}
	r := &Rasterizer{data: data, doc: doc, ctx: pc}
	r.metas, err = readPageMetas(ctx, pc)
	if err != nil {
		doc.Close()
		return nil, err
	}
	return r, nil
}

func (r *Rasterizer) Close() {
	if r.doc != nil {
		_ = r.doc.Close()
		r.doc = nil
	}
}

func (r *Rasterizer) PageCount() int {
	if r.doc == nil {
		return 0
	}
	return r.doc.NumPage()
}

func (r *Rasterizer) PageMeta(page int) (PageMeta, error) {
	if page < 0 || page >= len(r.metas) {
		return PageMeta{}, fmt.Errorf("page %d out of range", page)
	}
	return r.metas[page], nil
}

func readPageMetas(ctx context.Context, pc *pcmodel.Context) ([]PageMeta, error) {
	boundaries, err := pc.PageBoundaries(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("page boundaries: %w", err)
	}
	metas := make([]PageMeta, len(boundaries))
	for i, pb := range boundaries {
		// PageDict resolves inherited page attributes and gives us a dict from
		// which UserUnit can be read.
		d, _, _, derr := pc.PageDict(ctx, i+1, false)
		if derr != nil {
			return nil, fmt.Errorf("page %d dict: %w", i+1, derr)
		}
		userUnit := 1.0
		if d != nil {
			if v, found, verr := pc.DereferenceNumberEntry(d, "UserUnit"); verr == nil && found && v != nil && *v > 0 {
				userUnit = *v
			}
		}
		rect := pb.CropBox()
		if rect == nil {
			rect = pb.MediaBox()
		}
		if rect == nil {
			return nil, fmt.Errorf("page %d has no bounds", i+1)
		}
		w := math.Abs(rect.Width()) * userUnit
		h := math.Abs(rect.Height()) * userUnit
		if w <= 0 || h <= 0 {
			return nil, fmt.Errorf("page %d has invalid dimensions", i+1)
		}
		rot := ((pb.Rot % 360) + 360) % 360
		if rot%180 != 0 {
			w, h = h, w
		}
		metas[i] = PageMeta{WidthPt: w, HeightPt: h, Rotate: rot, UserUnit: userUnit}
	}
	return metas, nil
}

func (r *Rasterizer) RenderPage(ctx context.Context, page int) (*RasterPage, error) {
	if page < 0 || page >= len(r.metas) || page >= r.PageCount() {
		return nil, fmt.Errorf("page %d out of range", page)
	}
	meta := r.metas[page]
	if img, ok, err := r.tryEmbeddedImage(ctx, page, meta); err != nil {
		return nil, err
	} else if ok {
		return img, nil
	}
	return r.renderVectorPage(page, meta)
}

func (r *Rasterizer) candidateImageObjNrs(page int) []int {
	if r.ctx == nil || r.ctx.Optimize == nil || page < 0 || page >= len(r.ctx.Optimize.PageImages) {
		return nil
	}
	set := r.ctx.Optimize.PageImages[page]
	if len(set) == 0 {
		return nil
	}
	out := make([]int, 0, len(set))
	for objNr, present := range set {
		if present {
			out = append(out, objNr)
		}
	}
	return out
}

func (r *Rasterizer) tryEmbeddedImage(ctx context.Context, page int, meta PageMeta) (*RasterPage, bool, error) {
	objNrs := r.candidateImageObjNrs(page)
	if len(objNrs) != 1 {
		return nil, false, nil
	}
	objNr := objNrs[0]
	ioObj := r.ctx.Optimize.ImageObjects[objNr]
	if ioObj == nil || ioObj.ImageDict == nil {
		return nil, false, nil
	}
	sd := ioObj.ImageDict
	wI, foundW, errW := r.ctx.DereferenceIntegerEntry(sd.Dict, "Width")
	hI, foundH, errH := r.ctx.DereferenceIntegerEntry(sd.Dict, "Height")
	if errW != nil || errH != nil || !foundW || !foundH || wI == nil || hI == nil {
		return nil, false, nil
	}
	imgW, imgH := wI.Value(), hI.Value()
	if imgW <= 0 || imgH <= 0 {
		return nil, false, nil
	}
	// Only treat pages whose single image plausibly covers the page as
	// image-dominant. Small logos on text pages fall through to rendering.
	unrotW, unrotH := meta.WidthPt, meta.HeightPt
	if meta.Rotate%180 != 0 {
		unrotW, unrotH = unrotH, unrotW
	}
	ratioPage := unrotW / unrotH
	ratioImg := float64(imgW) / float64(imgH)
	if ratioPage <= 0 || ratioImg <= 0 {
		return nil, false, nil
	}
	aspectOK := math.Abs(ratioImg-ratioPage) <= math.Max(0.03, ratioPage*0.06)
	minPixelsW := int(unrotW * 0.5) // at 72 dpi half-scale; filters tiny logos
	minPixelsH := int(unrotH * 0.5)
	if !aspectOK || imgW < minPixelsW || imgH < minPixelsH {
		return nil, false, nil
	}
	// Respect a CropBox that differs from the MediaBox by rendering through
	// MuPDF instead of returning the uncropped source image.
	if r.pageCropped(page) {
		return nil, false, nil
	}
	// Avoid extracting images with enormous dimensions; fall back to capped
	// rendering for memory safety.
	if imgW > MaxPageDimension*4 || imgH > MaxPageDimension*4 || int64(imgW)*int64(imgH) > int64(MaxPagePixels)*4 {
		return nil, false, nil
	}
	images, err := pdfcpu.ExtractPageImages(ctx, r.ctx, page+1, false)
	if err != nil && !errors.Is(err, pdfcpu.ErrUnsupportedResource) {
		return nil, false, nil
	}
	var extracted *pcmodel.Image
	if im, ok := images[objNr]; ok && !im.Thumb {
		imCopy := im
		extracted = &imCopy
	} else {
		for nr, im := range images {
			if im.Thumb || nr != objNr {
				continue
			}
			imCopy := im
			extracted = &imCopy
			break
		}
	}
	if extracted == nil || extracted.Reader == nil {
		return nil, false, nil
	}
	data, err := io.ReadAll(extracted.Reader)
	if err != nil || len(data) == 0 {
		return nil, false, nil
	}
	format := strings.ToLower(extracted.FileType)
	var contentType string
	switch format {
	case "jpg", "jpeg":
		contentType = "image/jpeg"
	case "png":
		contentType = "image/png"
	default:
		return nil, false, nil
	}
	pw, ph := imgW, imgH
	if meta.Rotate%180 != 0 {
		pw, ph = ph, pw
	}
	if pw > MaxPageDimension || ph > MaxPageDimension || int64(pw)*int64(ph) > int64(MaxPagePixels) {
		return nil, false, nil
	}
	dpi := effectiveDPI(unrotW, unrotH, imgW, imgH)
	if meta.Rotate != 0 {
		rotated, err := rotateEncodedImage(data, format, meta.Rotate)
		if err != nil {
			return nil, false, nil
		}
		data = rotated
	}
	return &RasterPage{
		Data:        data,
		ContentType: contentType,
		WidthPx:     pw,
		HeightPx:    ph,
		WidthPt:     meta.WidthPt,
		HeightPt:    meta.HeightPt,
		DPI:         dpi,
		Source:      "embedded",
	}, true, nil
}

func (r *Rasterizer) pageCropped(page int) bool {
	if r.ctx == nil {
		return false
	}
	_, _, attrs, err := r.ctx.PageDict(context.Background(), page+1, false)
	if err != nil || attrs == nil || attrs.MediaBox == nil || attrs.CropBox == nil {
		return false
	}
	const eps = 0.01
	return math.Abs(attrs.MediaBox.LL.X-attrs.CropBox.LL.X) > eps ||
		math.Abs(attrs.MediaBox.LL.Y-attrs.CropBox.LL.Y) > eps ||
		math.Abs(attrs.MediaBox.UR.X-attrs.CropBox.UR.X) > eps ||
		math.Abs(attrs.MediaBox.UR.Y-attrs.CropBox.UR.Y) > eps
}

func effectiveDPI(wPt, hPt float64, wPx, hPx int) float64 {
	dx := float64(wPx) * 72.0 / wPt
	dy := float64(hPx) * 72.0 / hPt
	if dx <= 0 || dy <= 0 {
		return FallbackPageDPI
	}
	return math.Round(((dx+dy)/2)*100) / 100
}

func (r *Rasterizer) renderVectorPage(page int, meta PageMeta) (*RasterPage, error) {
	if r.doc == nil {
		return nil, errors.New("renderer is closed")
	}
	targetWF := meta.WidthPt * FallbackPageDPI / 72.0
	targetHF := meta.HeightPt * FallbackPageDPI / 72.0
	if math.IsNaN(targetWF) || math.IsNaN(targetHF) || math.IsInf(targetWF, 0) || math.IsInf(targetHF, 0) || targetWF < 0.5 || targetHF < 0.5 {
		return nil, fmt.Errorf("page %d has invalid pixel dimensions", model.PageNumberFromIndex(model.PageIndex(page)))
	}
	scale := 1.0
	if targetWF > MaxPageDimension || targetHF > MaxPageDimension {
		s := math.Min(float64(MaxPageDimension)/targetWF, float64(MaxPageDimension)/targetHF)
		scale = math.Min(scale, s)
	}
	if targetWF*targetHF*scale*scale > MaxPagePixels {
		s := math.Sqrt(float64(MaxPagePixels) / (targetWF * targetHF))
		scale = math.Min(scale, s)
	}
	if scale <= 0 || math.IsNaN(scale) || math.IsInf(scale, 0) {
		return nil, fmt.Errorf("page %d has invalid pixel dimensions", model.PageNumberFromIndex(model.PageIndex(page)))
	}
	tw := max(1, int(math.Round(targetWF*scale)))
	th := max(1, int(math.Round(targetHF*scale)))
	dpi := FallbackPageDPI * scale
	img, err := r.doc.ImageDPI(page, dpi)
	if err != nil {
		return nil, fmt.Errorf("render page %d: %w", model.PageNumberFromIndex(model.PageIndex(page)), err)
	}
	// MuPDF honors CropBox, Rotate and UserUnit, but guard against tiny
	// rounding differences by normalizing to the computed target box.
	if img.Bounds().Dx() != tw || img.Bounds().Dy() != th {
		img = cropOrPad(img, tw, th)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return &RasterPage{
		Data:        buf.Bytes(),
		ContentType: "image/jpeg",
		WidthPx:     tw,
		HeightPx:    th,
		WidthPt:     meta.WidthPt,
		HeightPt:    meta.HeightPt,
		DPI:         math.Round(dpi*100) / 100,
		Source:      "rendered",
	}, nil
}

func cropOrPad(src *image.RGBA, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), src, src.Bounds().Min, draw.Src)
	return dst
}

func rotateEncodedImage(data []byte, format string, rotate int) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	rot := ((rotate % 360) + 360) % 360
	if rot == 0 {
		return data, nil
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	var dst *image.RGBA
	switch rot {
	case 90:
		dst = image.NewRGBA(image.Rect(0, 0, sh, sw))
		for y := 0; y < sh; y++ {
			for x := 0; x < sw; x++ {
				dst.Set(sh-1-y, x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	case 180:
		dst = image.NewRGBA(image.Rect(0, 0, sw, sh))
		for y := 0; y < sh; y++ {
			for x := 0; x < sw; x++ {
				dst.Set(sw-1-x, sh-1-y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	case 270:
		dst = image.NewRGBA(image.Rect(0, 0, sh, sw))
		for y := 0; y < sh; y++ {
			for x := 0; x < sw; x++ {
				dst.Set(y, sw-1-x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	default:
		return data, nil
	}
	var buf bytes.Buffer
	if format == "png" {
		if err := png.Encode(&buf, dst); err != nil {
			return nil, err
		}
	} else {
		if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 90}); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}
