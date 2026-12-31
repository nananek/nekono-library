package api

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"math"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	maxRenderedImageWidth = 4000
	maxRenderedImageDim   = 20000
	maxRenderedImagePix   = 50_000_000
)

func renderImageJPEG(ctx context.Context, data []byte, width int) ([]byte, error) {
	if width <= 0 {
		width = 1200
	}
	if width > maxRenderedImageWidth {
		width = maxRenderedImageWidth
	}
	if err := ctx.Err(); err != nil {
		return nil, err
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
	thF := math.Round(float64(sh) * float64(width) / float64(sw))
	if !math.IsNaN(thF) && !math.IsInf(thF, 0) && thF < 1 {
		thF = 1
	}
	if math.IsNaN(thF) || math.IsInf(thF, 0) || thF > maxRenderedImageDim || float64(width)*thF > maxRenderedImagePix {
		return nil, fmt.Errorf("rendered image dimensions out of range: %dx%.0f", width, thF)
	}
	th := int(thF)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dst := image.NewRGBA(image.Rect(0, 0, width, th))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Over, nil)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
