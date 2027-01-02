package jobs

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"
)

func solidGrayJPEG(t *testing.T, v uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 16, 16))
	for i := range img.Pix {
		img.Pix[i] = v
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func solidRGBJPEG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type jpegBitWriter struct {
	buf   []byte
	cur   byte
	nbits uint
}

func (w *jpegBitWriter) write(v uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		w.cur = (w.cur << 1) | byte((v>>uint(i))&1)
		w.nbits++
		if w.nbits == 8 {
			w.buf = append(w.buf, w.cur)
			w.cur = 0
			w.nbits = 0
		}
	}
}

func (w *jpegBitWriter) bytes() []byte {
	if w.nbits > 0 {
		rem := 8 - w.nbits
		w.buf = append(w.buf, (w.cur<<rem)|byte((1<<rem)-1))
		w.cur = 0
		w.nbits = 0
	}
	var out []byte
	for _, b := range w.buf {
		out = append(out, b)
		if b == 0xFF {
			out = append(out, 0x00)
		}
	}
	return out
}

// solidCMYKJPEG builds a minimal valid 8x8 baseline 4-component JPEG with one
// DC-only block per component. The stored component samples are written as-is.
// A non-negative transform writes an Adobe APP14 segment with that transform
// byte (0 for inverted CMYK, 2 for YCCK); a negative transform omits APP14.
func solidCMYKJPEG(t *testing.T, samples [4]uint8, transform int) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.Write([]byte{0xFF, 0xD8})
	appendSeg := func(marker byte, payload []byte) {
		buf.WriteByte(0xFF)
		buf.WriteByte(marker)
		var l [2]byte
		binary.BigEndian.PutUint16(l[:], uint16(len(payload)+2))
		buf.Write(l[:])
		buf.Write(payload)
	}
	if transform >= 0 {
		payload := append([]byte("Adobe"), 0x00, 0x64, 0, 0, 0, 0, byte(transform))
		appendSeg(0xEE, payload)
	}
	dqt := make([]byte, 1+64)
	for i := 1; i < len(dqt); i++ {
		dqt[i] = 1
	}
	appendSeg(0xDB, dqt)
	sof := []byte{8, 0, 8, 0, 8, 4}
	for i := 1; i <= 4; i++ {
		sof = append(sof, byte(i), 0x11, 0)
	}
	appendSeg(0xC0, sof)
	dc := []byte{0x00}
	dcCounts := make([]byte, 16)
	dcCounts[3] = 12 // categories 0..11 as length-4 canonical codes 0000..1011
	dc = append(dc, dcCounts...)
	for i := 0; i < 12; i++ {
		dc = append(dc, byte(i))
	}
	ac := []byte{0x10}
	acCounts := make([]byte, 16)
	acCounts[0] = 1
	ac = append(ac, acCounts...)
	ac = append(ac, 0)
	appendSeg(0xC4, append(dc, ac...))
	appendSeg(0xDA, []byte{4, 1, 0, 2, 0, 3, 0, 4, 0, 0, 63, 0})

	var bits jpegBitWriter
	for _, s := range samples {
		// A constant 8x8 block has DC coefficient 8*(sample-128) before
		// quantization; the quantization table is all ones.
		dcValue := 8 * (int(s) - 128)
		mag := dcValue
		if mag < 0 {
			mag = -mag
		}
		cat := 0
		for v := mag; v != 0; v >>= 1 {
			cat++
		}
		if cat > 11 {
			t.Fatalf("sample %d has unsupported DC category %d", s, cat)
		}
		// Categories 0..11 use length-4 canonical codes 0000..1011.
		bits.write(uint32(cat), 4)
		if cat > 0 {
			amp := dcValue
			if dcValue < 0 {
				amp = dcValue + (1 << cat) - 1
			}
			bits.write(uint32(amp), cat)
		}
		// AC EOB symbol 0 has canonical code 0.
		bits.write(0, 1)
	}
	buf.Write(bits.bytes())
	buf.Write([]byte{0xFF, 0xD9})
	return buf.Bytes()
}

func dctImageDicts(t *testing.T, pdf []byte) []string {
	t.Helper()
	const marker = "/Type /XObject /Subtype /Image "
	var dicts []string
	rest := pdf
	for {
		idx := bytes.Index(rest, []byte(marker))
		if idx < 0 {
			break
		}
		start := bytes.LastIndex(rest[:idx], []byte("<<"))
		if start < 0 {
			t.Fatal("unexpected image dictionary offset")
		}
		endRel := bytes.Index(rest[idx:], []byte(">>"))
		if endRel < 0 {
			t.Fatal("unterminated image dictionary")
		}
		end := idx + endRel + 2
		dict := string(rest[start:end])
		if strings.Contains(dict, "/Filter /DCTDecode") {
			dicts = append(dicts, dict)
		}
		rest = rest[end:]
	}
	return dicts
}

func TestBuildImagePDFJPEGColorSpaces(t *testing.T) {
	grayJPEG := solidGrayJPEG(t, 128)
	rgbJPEG := solidRGBJPEG(t, color.RGBA{220, 40, 40, 255})
	// Adobe CMYK stores inverted samples: stored C=240 -> ~6% ink,
	// M/Y=16 -> ~94% ink, K=240 -> ~6% ink, i.e. a red tone.
	adobeCMYK := solidCMYKJPEG(t, [4]uint8{240, 16, 16, 240}, 0)
	// Non-Adobe CMYK stores ink amounts directly; C=16, M/Y=240, K=16 is red.
	plainCMYK := solidCMYKJPEG(t, [4]uint8{16, 240, 240, 16}, -1)
	// YCCK (Adobe APP14 transform=2): YCbCr encoding of red (Y=76, Cb=85,
	// Cr=255) with K=0. It decodes directly to CMYK ink values.
	ycck := solidCMYKJPEG(t, [4]uint8{76, 85, 255, 0}, 2)

	cases := []struct {
		name      string
		data      []byte
		color     string
		decode    bool
		checkFunc func(t *testing.T, r, g, b int)
	}{
		{
			name: "gray", data: grayJPEG, color: "/ColorSpace /DeviceGray",
			checkFunc: func(t *testing.T, r, g, b int) {
				if r < 118 || r > 138 || g < 118 || g > 138 || b < 118 || b > 138 {
					t.Fatalf("gray raster=%d,%d,%d want ~128", r, g, b)
				}
			},
		},
		{
			name: "rgb", data: rgbJPEG, color: "/ColorSpace /DeviceRGB",
			checkFunc: func(t *testing.T, r, g, b int) {
				if r < 195 || g > 70 || b > 70 {
					t.Fatalf("rgb raster=%d,%d,%d want ~220,40,40", r, g, b)
				}
			},
		},
		{
			name: "cmyk-adobe", data: adobeCMYK, color: "/ColorSpace /DeviceCMYK", decode: true,
			checkFunc: func(t *testing.T, r, g, b int) {
				if r < 190 || g > 80 || b > 80 {
					t.Fatalf("adobe cmyk raster=%d,%d,%d want red tone", r, g, b)
				}
			},
		},
		{
			name: "cmyk-plain", data: plainCMYK, color: "/ColorSpace /DeviceCMYK", decode: false,
			checkFunc: func(t *testing.T, r, g, b int) {
				if r < 190 || g > 80 || b > 80 {
					t.Fatalf("plain cmyk raster=%d,%d,%d want red tone", r, g, b)
				}
			},
		},
		{
			name: "ycck-adobe", data: ycck, color: "/ColorSpace /DeviceCMYK", decode: false,
			checkFunc: func(t *testing.T, r, g, b int) {
				if r < 170 || g > 90 || b > 90 {
					t.Fatalf("ycck raster=%d,%d,%d want red tone", r, g, b)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := buildImagePDF([]imagePage{{
				Data: tc.data, WidthPt: 64, HeightPt: 64,
			}})
			if err != nil {
				t.Fatalf("buildImagePDF: %v", err)
			}
			if !bytes.Contains(out, tc.data) {
				t.Fatal("original DCT stream is not preserved verbatim")
			}
			dicts := dctImageDicts(t, out)
			if len(dicts) != 1 {
				t.Fatalf("DCT image dicts=%d want 1: %v", len(dicts), dicts)
			}
			dict := dicts[0]
			if !strings.Contains(dict, tc.color) {
				t.Fatalf("image dict %q missing %q", dict, tc.color)
			}
			hasDecode := strings.Contains(dict, "/Decode")
			if tc.decode {
				if !strings.Contains(dict, "/Decode [1 0 1 0 1 0 1 0]") {
					t.Fatalf("image dict %q missing Adobe CMYK Decode array", dict)
				}
			} else if hasDecode {
				t.Fatalf("image dict %q must not contain Decode", dict)
			}
			img := rasterizeAtDPI(t, out, 0, 72)
			r, g, b := rgbAt(img, img.Bounds().Dx()/2, img.Bounds().Dy()/2)
			tc.checkFunc(t, r, g, b)
		})
	}
}

func TestBuildAnnotationPDFJPEGColorSpace(t *testing.T) {
	bg := solidRGBJPEG(t, color.RGBA{30, 120, 220, 255})
	cases := []struct {
		name      string
		data      []byte
		color     string
		decode    bool
		checkFunc func(t *testing.T, r, g, b int)
	}{
		{
			name: "gray", data: solidGrayJPEG(t, 200), color: "/ColorSpace /DeviceGray",
			checkFunc: func(t *testing.T, r, g, b int) {
				if r < 188 || r > 212 || g < 188 || g > 212 || b < 188 || b > 212 {
					t.Fatalf("gray annotation raster=%d,%d,%d want ~200", r, g, b)
				}
			},
		},
		{
			name: "cmyk-adobe", data: solidCMYKJPEG(t, [4]uint8{240, 16, 16, 240}, 0),
			color: "/ColorSpace /DeviceCMYK", decode: true,
			checkFunc: func(t *testing.T, r, g, b int) {
				if r < 190 || g > 80 || b > 80 {
					t.Fatalf("cmyk annotation raster=%d,%d,%d want red tone", r, g, b)
				}
			},
		},
		{
			name: "ycck-adobe", data: solidCMYKJPEG(t, [4]uint8{76, 85, 255, 0}, 2),
			color: "/ColorSpace /DeviceCMYK", decode: false,
			checkFunc: func(t *testing.T, r, g, b int) {
				if r < 170 || g > 90 || b > 90 {
					t.Fatalf("ycck annotation raster=%d,%d,%d want red tone", r, g, b)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := buildImagePDF([]imagePage{{
				Data: bg, WidthPt: 100, HeightPt: 100,
				Elements: []exportElement{{
					Type: "image", Image: tc.data, Frame: [4]float64{0, 0, 100, 100},
				}},
			}})
			if err != nil {
				t.Fatalf("buildImagePDF: %v", err)
			}
			if !bytes.Contains(out, bg) || !bytes.Contains(out, tc.data) {
				t.Fatal("original DCT streams are not preserved verbatim")
			}
			dicts := dctImageDicts(t, out)
			if len(dicts) != 2 {
				t.Fatalf("DCT image dicts=%d want 2: %v", len(dicts), dicts)
			}
			var sawBackground, sawAnnotation bool
			for _, d := range dicts {
				if strings.Contains(d, "/ColorSpace /DeviceRGB") && !strings.Contains(d, "/Decode") {
					sawBackground = true
				}
				if strings.Contains(d, tc.color) {
					if tc.decode != strings.Contains(d, "/Decode [1 0 1 0 1 0 1 0]") {
						t.Fatalf("annotation dict %q decode mismatch, want decode=%v", d, tc.decode)
					}
					if !tc.decode && strings.Contains(d, "/Decode") {
						t.Fatalf("annotation dict %q must not contain Decode", d)
					}
					sawAnnotation = true
				}
			}
			if !sawBackground || !sawAnnotation {
				t.Fatalf("image dicts=%v want one DeviceRGB background and one annotation %s", dicts, tc.color)
			}
			img := rasterizeAtDPI(t, out, 0, 72)
			r, g, b := rgbAt(img, img.Bounds().Dx()/2, img.Bounds().Dy()/2)
			tc.checkFunc(t, r, g, b)
		})
	}
}

func TestJPEGPDFColorSpaceHeaderResyncAndValidation(t *testing.T) {
	adobeCMYK := solidCMYKJPEG(t, [4]uint8{240, 16, 16, 240}, 0)
	idx := bytes.Index(adobeCMYK, []byte{0xFF, 0xEE})
	if idx < 0 {
		t.Fatal("fixture missing APP14")
	}
	withFF00 := make([]byte, 0, len(adobeCMYK)+4)
	withFF00 = append(withFF00, adobeCMYK[:idx]...)
	withFF00 = append(withFF00, 0xFF, 0x00, 0x00, 0x10)
	withFF00 = append(withFF00, adobeCMYK[idx:]...)
	if cs, dec, err := jpegPDFColorSpace(withFF00); err != nil || cs != "/DeviceCMYK" || !dec {
		t.Fatalf("extraneous FF00 header: cs=%q decode=%v err=%v, want DeviceCMYK true nil", cs, dec, err)
	}

	insertSecondSOF := func(jpg []byte, ncomp int) []byte {
		t.Helper()
		sofi := bytes.Index(jpg, []byte{0xFF, 0xC0})
		if sofi < 0 {
			t.Fatal("fixture missing SOF0")
		}
		segLen := int(binary.BigEndian.Uint16(jpg[sofi+2 : sofi+4]))
		end := sofi + 2 + segLen
		sof := []byte{0xFF, 0xC0, byte((8 + 3*ncomp) >> 8), byte(8 + 3*ncomp), 8, 0, 8, 0, 8, byte(ncomp)}
		for i := 1; i <= ncomp; i++ {
			sof = append(sof, byte(i), 0x11, 0)
		}
		out := make([]byte, 0, len(jpg)+len(sof))
		out = append(out, jpg[:end]...)
		out = append(out, sof...)
		out = append(out, jpg[end:]...)
		return out
	}
	rgb := solidRGBJPEG(t, color.RGBA{220, 40, 40, 255})
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"rgb_then_cmyk", insertSecondSOF(rgb, 4)},
		{"cmyk_then_rgb", insertSecondSOF(adobeCMYK, 3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := jpegPDFColorSpace(tc.data); err == nil {
				t.Fatal("duplicate SOF headers must be rejected")
			}
			if _, err := buildImagePDF([]imagePage{{Data: tc.data, WidthPt: 64, HeightPt: 64}}); err == nil {
				t.Fatal("buildImagePDF must reject duplicate SOF headers")
			}
		})
	}

	unsupported := solidCMYKJPEG(t, [4]uint8{240, 16, 16, 240}, 1)
	if _, _, err := jpegPDFColorSpace(unsupported); err == nil {
		t.Fatal("unsupported Adobe APP14 transform must be rejected")
	}
}
