package pdf

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"testing"
)

func testJPEGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 3), uint8(y * 5), 180, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type rawPDFObj struct {
	num    int
	body   []byte
	stream []byte
}

func buildRawPDF(objs []rawPDFObj) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := map[int]int{}
	for _, o := range objs {
		offsets[o.num] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n", o.num)
		if o.stream != nil {
			dict := string(o.body)
			if len(dict) >= 2 && dict[len(dict)-2:] == ">>" {
				dict = dict[:len(dict)-2] + fmt.Sprintf("/Length %d >>", len(o.stream))
			}
			b.WriteString(dict)
			b.WriteString("\nstream\n")
			b.Write(o.stream)
			b.WriteString("\nendstream\nendobj\n")
		} else {
			b.Write(o.body)
			b.WriteString("\nendobj\n")
		}
	}
	maxNum := 0
	for _, o := range objs {
		if o.num > maxNum {
			maxNum = o.num
		}
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", maxNum+1)
	for n := 1; n <= maxNum; n++ {
		if off, ok := offsets[n]; ok {
			fmt.Fprintf(&b, "%010d 00000 n \n", off)
		} else {
			fmt.Fprintf(&b, "0000000000 65535 f \n")
		}
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", maxNum+1, xref)
	return b.Bytes()
}

func buildVectorPagePDF(pageExtra string) []byte {
	return buildRawPDF([]rawPDFObj{
		{num: 1, body: []byte("<< /Type /Catalog /Pages 2 0 R >>")},
		{num: 2, body: []byte("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")},
		{num: 3, body: []byte(fmt.Sprintf("<< /Type /Page /Parent 2 0 R %s /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>", pageExtra))},
		{num: 4, body: []byte("<< >>"), stream: []byte("BT /F1 12 Tf 20 100 Td (Hello) Tj ET\n")},
		{num: 5, body: []byte("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")},
	})
}

func buildJPEGPagePDF(pageExtra string, jpg []byte, imgW, imgH int, pageW, pageH float64) []byte {
	content := fmt.Sprintf("q %.4f 0 0 %.4f 0 0 cm /Im0 Do Q\n", pageW, pageH)
	return buildRawPDF([]rawPDFObj{
		{num: 1, body: []byte("<< /Type /Catalog /Pages 2 0 R >>")},
		{num: 2, body: []byte("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")},
		{num: 3, body: []byte(fmt.Sprintf("<< /Type /Page /Parent 2 0 R %s /Contents 4 0 R /Resources << /XObject << /Im0 5 0 R >> >> >>", pageExtra))},
		{num: 4, body: []byte("<< >>"), stream: []byte(content)},
		{num: 5, body: []byte(fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode >>", imgW, imgH)), stream: jpg},
	})
}

func rasterPage(t *testing.T, data []byte, page int) (*Rasterizer, *RasterPage, PageMeta) {
	t.Helper()
	r, err := NewRasterizer(context.Background(), data)
	if err != nil {
		t.Fatalf("NewRasterizer: %v", err)
	}
	t.Cleanup(r.Close)
	meta, err := r.PageMeta(page)
	if err != nil {
		t.Fatalf("PageMeta: %v", err)
	}
	out, err := r.RenderPage(context.Background(), page)
	if err != nil {
		t.Fatalf("RenderPage: %v", err)
	}
	return r, out, meta
}

func TestRasterVectorPageFallback(t *testing.T) {
	data := buildVectorPagePDF("/MediaBox [0 0 595.28 841.89]")
	_, out, meta := rasterPage(t, data, 0)
	if meta.WidthPt < 595 || meta.WidthPt > 596 || meta.HeightPt < 841 || meta.HeightPt > 843 {
		t.Fatalf("meta=%+v", meta)
	}
	if out.Source != "rendered" || out.ContentType != "image/jpeg" {
		t.Fatalf("source=%q ct=%q", out.Source, out.ContentType)
	}
	if math.Abs(out.DPI-300) > 0.5 {
		t.Fatalf("dpi=%v", out.DPI)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(out.Data))
	if err != nil || format != "jpeg" {
		t.Fatalf("decode config format=%s err=%v", format, err)
	}
	if cfg.Width != out.WidthPx || cfg.Height != out.HeightPx {
		t.Fatalf("config=%dx%d out=%dx%d", cfg.Width, cfg.Height, out.WidthPx, out.HeightPx)
	}
	if math.Abs(float64(out.WidthPx)-595.28*300/72) > 3 || math.Abs(float64(out.HeightPx)-841.89*300/72) > 3 {
		t.Fatalf("dims=%dx%d", out.WidthPx, out.HeightPx)
	}
}

func TestRasterRespectsRotateCropAndUserUnit(t *testing.T) {
	t.Run("rotate", func(t *testing.T) {
		_, out, meta := rasterPage(t, buildVectorPagePDF("/MediaBox [0 0 300 400] /Rotate 90"), 0)
		if meta.WidthPt != 400 || meta.HeightPt != 300 || meta.Rotate != 90 {
			t.Fatalf("meta=%+v", meta)
		}
		if out.WidthPx != 1667 || out.HeightPx != 1250 {
			t.Fatalf("dims=%dx%d", out.WidthPx, out.HeightPx)
		}
	})
	t.Run("cropbox", func(t *testing.T) {
		_, out, meta := rasterPage(t, buildVectorPagePDF("/MediaBox [0 0 300 400] /CropBox [50 60 250 360]"), 0)
		if meta.WidthPt != 200 || meta.HeightPt != 300 {
			t.Fatalf("meta=%+v", meta)
		}
		if out.WidthPx != 833 || out.HeightPx != 1250 {
			t.Fatalf("dims=%dx%d", out.WidthPx, out.HeightPx)
		}
	})
	t.Run("userunit", func(t *testing.T) {
		_, out, meta := rasterPage(t, buildVectorPagePDF("/MediaBox [0 0 100 200] /UserUnit 2"), 0)
		if meta.WidthPt != 200 || meta.HeightPt != 400 || meta.UserUnit != 2 {
			t.Fatalf("meta=%+v", meta)
		}
		if out.WidthPx != 833 || out.HeightPx != 1667 {
			t.Fatalf("dims=%dx%d", out.WidthPx, out.HeightPx)
		}
	})
}

func TestRasterExtractsEmbeddedJPEGAtNativeResolution(t *testing.T) {
	jpg := testJPEGBytes(t, 1240, 1754)
	data := buildJPEGPagePDF("/MediaBox [0 0 595.28 841.89]", jpg, 1240, 1754, 595.28, 841.89)
	_, out, _ := rasterPage(t, data, 0)
	if out.Source != "embedded" || out.ContentType != "image/jpeg" {
		t.Fatalf("source=%q ct=%q", out.Source, out.ContentType)
	}
	if !bytes.Equal(out.Data, jpg) {
		t.Fatalf("embedded JPEG bytes were re-encoded (got %d want %d)", len(out.Data), len(jpg))
	}
	if out.WidthPx != 1240 || out.HeightPx != 1754 {
		t.Fatalf("dims=%dx%d", out.WidthPx, out.HeightPx)
	}
	if math.Abs(out.DPI-150) > 0.5 {
		t.Fatalf("dpi=%v want ~150", out.DPI)
	}
}

func TestRasterRotatesEmbeddedImage(t *testing.T) {
	jpg := testJPEGBytes(t, 1240, 1754)
	data := buildJPEGPagePDF("/MediaBox [0 0 595.28 841.89] /Rotate 90", jpg, 1240, 1754, 595.28, 841.89)
	_, out, meta := rasterPage(t, data, 0)
	if meta.WidthPt < 841 || meta.WidthPt > 843 || meta.HeightPt < 595 || meta.HeightPt > 596 {
		t.Fatalf("meta=%+v", meta)
	}
	if out.Source != "embedded" {
		t.Fatalf("source=%q", out.Source)
	}
	if out.WidthPx != 1754 || out.HeightPx != 1240 {
		t.Fatalf("dims=%dx%d", out.WidthPx, out.HeightPx)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(out.Data))
	if err != nil || format != "jpeg" || cfg.Width != 1754 || cfg.Height != 1240 {
		t.Fatalf("decoded format=%s cfg=%dx%d err=%v", format, cfg.Width, cfg.Height, err)
	}
}
