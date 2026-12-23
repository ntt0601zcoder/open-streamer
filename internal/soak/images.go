package soak

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
)

// The colours of mark-a.png and mark-b.png, the two images that
// asset-refresh puts in place of the watermark of abr-nv by turns.
var (
	initMarkA = color.RGBA{R: 0xd0, G: 0x30, B: 0x30, A: 0xff}
	initMarkB = color.RGBA{R: 0x30, G: 0x60, B: 0xd0, A: 0xff}
)

// initImage is a PNG of 64 by 32 pixels in one colour.
func initImage(c color.Color) ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return nil, fmt.Errorf("soak: encode a watermark: %w", err)
	}
	return b.Bytes(), nil
}
