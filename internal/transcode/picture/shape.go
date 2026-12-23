package picture

import (
	"errors"
	"fmt"
	"image"
	"math"
)

// maxCover is the largest side ResizeCrop scales a picture to, unless the
// output's own side is larger. Only a source whose SAR is absurd reaches
// it: its picture is distorted, where a scaler would refuse the size and
// the transcoder would fail at every build.
const maxCover = 16384

// minScale is the smallest side a picture is scaled to.
const minScale = 2

// Geometry is how a rung shapes a picture: scale to ScaleW×ScaleH, then
// crop CropW×CropH at (CropX, CropY) or pad to OutW×OutH at (PadX, PadY).
// Every value is even. Square is true when the output has square pixels;
// otherwise the source's SAR is kept. Clamped is true when a computed side
// of the output was raised to the minimum side.
type Geometry struct {
	OutW, OutH, ScaleW, ScaleH int
	CropX, CropY, CropW, CropH int // CropW 0: no crop
	PadX, PadY                 int // pad only when Out differs from Scale and no crop
	Square, Clamped            bool
}

// Shape computes how a picture of srcW × srcH stored pixels and sample
// aspect ratio sarNum:sarDen (a value of 0 or less in it means 1:1) becomes
// a rung's.
//
// With one of w and h (the other is 0) and ResizeAspect, the other side
// keeps the stored aspect, rounded to the nearest even number (half up),
// and the output keeps the source's SAR, so its display aspect is the
// source's. With both, mode works on the source's display aspect and the
// output has square pixels: ResizePad scales the picture to fit inside
// w × h and centres it, ResizeCrop scales it to cover w × h and cuts the
// centre out, ResizeStretch scales it to w × h, and ResizeFit is the
// picture ResizePad pads, alone; ResizeAspect is then ResizePad. Offsets
// are even, so that chroma stays aligned.
//
// w and h must be 0 or even. minSide is the codec's minimum side: a side
// of the output that was computed, not given, and is below it is raised to
// it (rounded up to even), and Clamped is set. The picture is then
// squeezed, never refused. A side that w or h gives is taken as it is. With
// a minSide of 0 nothing is raised, and a computed side may be 0: the size
// a rung would have without its codec's minimum.
//
// Shape fails only on a source without a size, a mode other than
// ResizeAspect without both sides, no side at all, or an unknown mode.
func Shape(srcW, srcH, sarNum, sarDen, w, h int, mode Resize, minSide int) (Geometry, error) {
	if srcW <= 0 || srcH <= 0 {
		return Geometry{}, fmt.Errorf("picture: shape: source %dx%d has no size", srcW, srcH)
	}
	switch mode {
	case ResizeAspect:
		if w <= 0 && h <= 0 {
			return Geometry{}, errors.New("picture: shape: no width and no height")
		}
		if w <= 0 || h <= 0 {
			return oneSide(srcW, srcH, w, h, minSide), nil
		}
		mode = ResizePad
	case ResizePad, ResizeCrop, ResizeStretch, ResizeFit:
		if w <= 0 || h <= 0 {
			return Geometry{}, fmt.Errorf("picture: shape: a resize mode needs a width and a height, got %dx%d", w, h)
		}
	default:
		return Geometry{}, fmt.Errorf("picture: shape: unknown resize mode %d", mode)
	}
	if sarNum <= 0 || sarDen <= 0 {
		sarNum, sarDen = 1, 1
	}
	// The display aspect is dw:dh. The products of real sizes are exact in
	// a float64.
	dw, dh := float64(srcW)*float64(sarNum), float64(srcH)*float64(sarDen)
	g := Geometry{OutW: w, OutH: h, ScaleW: w, ScaleH: h, Square: true}
	// wide: at height h, the picture is at least w wide.
	wide := float64(h)*dw >= float64(w)*dh
	switch mode {
	case ResizeStretch, ResizeAspect:
	case ResizePad, ResizeFit:
		if wide {
			g.ScaleH = evenInside(float64(w) * dh / dw)
		} else {
			g.ScaleW = evenInside(float64(h) * dw / dh)
		}
		if mode == ResizePad {
			g.PadX, g.PadY = evenHalf(w-g.ScaleW), evenHalf(h-g.ScaleH)
			break
		}
		if wide {
			g.ScaleH, g.Clamped = atLeast(g.ScaleH, minSide)
		} else {
			g.ScaleW, g.Clamped = atLeast(g.ScaleW, minSide)
		}
		g.OutW, g.OutH = g.ScaleW, g.ScaleH
	case ResizeCrop:
		if wide {
			g.ScaleW = evenCover(float64(h)*dw/dh, w)
		} else {
			g.ScaleH = evenCover(float64(w)*dh/dw, h)
		}
		if g.ScaleW != w || g.ScaleH != h {
			g.CropW, g.CropH = w, h
			g.CropX, g.CropY = evenHalf(g.ScaleW-w), evenHalf(g.ScaleH-h)
		}
	}
	return g, nil
}

// Kept returns the part of a srcW × srcH picture that g leaves in the
// output, in the picture's own pixels: all of it, or with a crop the part
// inside the cut, rounded inwards to even sides, so that what is drawn there
// is whole after the scale.
func (g Geometry) Kept(srcW, srcH int) image.Rectangle {
	if g.CropW == 0 {
		return image.Rect(0, 0, srcW, srcH)
	}
	in := func(from, size, scaled, src int) (a, b int) {
		a = (from*src + scaled - 1) / scaled
		return (a + 1) &^ 1, (from + size) * src / scaled &^ 1
	}
	x0, x1 := in(g.CropX, g.CropW, g.ScaleW, srcW)
	y0, y1 := in(g.CropY, g.CropH, g.ScaleH, srcH)
	return image.Rectangle{Min: image.Pt(x0, y0), Max: image.Pt(x1, y1)}
}

// oneSide is the geometry of a rung with one side, the other of w and h
// being 0: the other side keeps the stored aspect, and the source's SAR
// stays.
func oneSide(srcW, srcH, w, h, minSide int) Geometry {
	var clamped bool
	if w <= 0 {
		w, clamped = atLeast(evenNearest(float64(srcW)*float64(h)/float64(srcH)), minSide)
	} else {
		h, clamped = atLeast(evenNearest(float64(srcH)*float64(w)/float64(srcW)), minSide)
	}
	return Geometry{OutW: w, OutH: h, ScaleW: w, ScaleH: h, Clamped: clamped}
}

// evenNearest rounds x to the nearest even number, half (an odd x) up.
func evenNearest(x float64) int { return int(math.Floor((x+1)/2)) * 2 }

// evenInside rounds x, a side that must stay inside an even one, to the
// nearest even number, half down, and at least minScale.
func evenInside(x float64) int { return max(int(math.Ceil((x-1)/2))*2, minScale) }

// evenCover rounds x, a side that must cover the even side out, to the
// nearest even number, half up, at least out and at most maxCover, or out
// when that is larger.
func evenCover(x float64, out int) int {
	return max(evenNearest(min(x, maxCover)), out)
}

// evenHalf returns half of the even number d, rounded down to even.
func evenHalf(d int) int { return d / 2 &^ 1 }

// atLeast returns the even side v, or minSide rounded up to even when v is
// below that; clamped is then true.
func atLeast(v, minSide int) (side int, clamped bool) {
	low := (minSide + 1) &^ 1
	if v < low {
		return low, true
	}
	return v, false
}
