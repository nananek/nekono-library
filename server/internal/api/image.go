package api

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"math"

	xdraw "golang.org/x/image/draw"
)

func renderImageJPEG(data []byte, width int) ([]byte, error) {
	if width <= 0 {
		width = 1200
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode image: %w", err)
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return nil, fmt.Errorf("invalid image dimensions %dx%d", sw, sh)
	}
	th := int(math.Round(float64(sh) * float64(width) / float64(sw)))
	if th < 1 {
		th = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, width, th))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Over, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
