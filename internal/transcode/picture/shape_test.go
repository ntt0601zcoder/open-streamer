package picture

import (
	"fmt"
	"image"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shapeCase is one call of Shape and the geometry it gives.
type shapeCase struct {
	name         string
	srcW, srcH   int
	sarN, sarD   int
	w, h         int
	mode         Resize
	minSide      int
	want         Geometry
	displayRatio float64 // the output's display aspect; 0: not checked
}

func runShapes(t *testing.T, cases []shapeCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, err := Shape(tc.srcW, tc.srcH, tc.sarN, tc.sarD, tc.w, tc.h, tc.mode, tc.minSide)
			require.NoError(t, err)
			assert.Equal(t, tc.want, g)
			requireSound(t, g)
			if tc.displayRatio != 0 {
				sar := 1.0
				if !g.Square {
					sar = float64(tc.sarN) / float64(tc.sarD)
				}
				assert.InDelta(t, tc.displayRatio, float64(g.OutW)/float64(g.OutH)*sar, 0.005)
			}
		})
	}
}

// requireSound checks what every geometry holds: even values, a crop
// inside the scaled picture that is the output, and a scaled picture
// inside the padded output.
func requireSound(t *testing.T, g Geometry) {
	t.Helper()
	for _, v := range []int{g.OutW, g.OutH, g.ScaleW, g.ScaleH, g.CropX, g.CropY, g.CropW, g.CropH, g.PadX, g.PadY} {
		require.Zero(t, v%2, "%+v", g)
		require.GreaterOrEqual(t, v, 0, "%+v", g)
	}
	for _, v := range []int{g.OutW, g.OutH, g.ScaleW, g.ScaleH} {
		require.GreaterOrEqual(t, v, 2, "%+v", g)
	}
	if g.CropW != 0 {
		require.Equal(t, [2]int{g.OutW, g.OutH}, [2]int{g.CropW, g.CropH}, "%+v", g)
		require.LessOrEqual(t, g.CropX+g.CropW, g.ScaleW, "%+v", g)
		require.LessOrEqual(t, g.CropY+g.CropH, g.ScaleH, "%+v", g)
		require.Zero(t, g.PadX+g.PadY, "%+v", g)
		return
	}
	require.Zero(t, g.CropX+g.CropY+g.CropH, "%+v", g)
	require.LessOrEqual(t, g.PadX+g.ScaleW, g.OutW, "%+v", g)
	require.LessOrEqual(t, g.PadY+g.ScaleH, g.OutH, "%+v", g)
}

// TestShapeModes: the geometry of every mode from a 16:9 source with
// square pixels, into the same aspect and into a square; one dimension
// keeps the storage aspect and the source's pixels.
func TestShapeModes(t *testing.T) {
	same := Geometry{OutW: 1280, OutH: 720, ScaleW: 1280, ScaleH: 720, Square: true}
	runShapes(t, []shapeCase{
		{"pad same aspect", 1920, 1080, 1, 1, 1280, 720, ResizePad, 2, same, 16. / 9},
		{"crop same aspect", 1920, 1080, 1, 1, 1280, 720, ResizeCrop, 2, same, 16. / 9},
		{"stretch same aspect", 1920, 1080, 1, 1, 1280, 720, ResizeStretch, 2, same, 16. / 9},
		{"fit same aspect", 1920, 1080, 1, 1, 1280, 720, ResizeFit, 2, same, 16. / 9},
		{"pad into a square", 1920, 1080, 1, 1, 720, 720, ResizePad, 2, Geometry{OutW: 720, OutH: 720, ScaleW: 720, ScaleH: 404, PadY: 158, Square: true}, 1},
		{"crop into a square", 1920, 1080, 1, 1, 720, 720, ResizeCrop, 2, Geometry{OutW: 720, OutH: 720, ScaleW: 1280, ScaleH: 720, CropX: 280, CropW: 720, CropH: 720, Square: true}, 1},
		{"stretch into a square", 1920, 1080, 1, 1, 720, 720, ResizeStretch, 2, Geometry{OutW: 720, OutH: 720, ScaleW: 720, ScaleH: 720, Square: true}, 1},
		{"fit into a square", 1920, 1080, 1, 1, 720, 720, ResizeFit, 2, Geometry{OutW: 720, OutH: 404, ScaleW: 720, ScaleH: 404, Square: true}, 16. / 9},
		{"both sides without a mode pad", 1920, 1080, 1, 1, 720, 720, ResizeAspect, 2, Geometry{OutW: 720, OutH: 720, ScaleW: 720, ScaleH: 404, PadY: 158, Square: true}, 1},

		// A tall source: the other side is computed.
		{"pad a tall source", 1080, 1920, 1, 1, 1280, 720, ResizePad, 2, Geometry{OutW: 1280, OutH: 720, ScaleW: 404, ScaleH: 720, PadX: 438, Square: true}, 16. / 9},
		{"crop a tall source", 1080, 1920, 1, 1, 1280, 720, ResizeCrop, 2, Geometry{OutW: 1280, OutH: 720, ScaleW: 1280, ScaleH: 2276, CropY: 778, CropW: 1280, CropH: 720, Square: true}, 16. / 9},
		{"fit a tall source", 1080, 1920, 1, 1, 1280, 720, ResizeFit, 2, Geometry{OutW: 404, OutH: 720, ScaleW: 404, ScaleH: 720, Square: true}, 9. / 16},

		// An odd half offset is rounded down to even: 2 rows more below.
		{"pad offset is even", 1920, 1080, 1, 1, 720, 406, ResizePad, 2, Geometry{OutW: 720, OutH: 406, ScaleW: 720, ScaleH: 404, Square: true}, 0},
		{"crop offset is even", 1920, 1080, 1, 1, 1278, 720, ResizeCrop, 2, Geometry{OutW: 1278, OutH: 720, ScaleW: 1280, ScaleH: 720, CropW: 1278, CropH: 720, Square: true}, 0},

		{"height only", 1920, 1080, 1, 1, 0, 720, ResizeAspect, 2, Geometry{OutW: 1280, OutH: 720, ScaleW: 1280, ScaleH: 720}, 16. / 9},
		{"height only rounds up", 1920, 1080, 1, 1, 0, 360, ResizeAspect, 2, Geometry{OutW: 640, OutH: 360, ScaleW: 640, ScaleH: 360}, 16. / 9},
		{"height only 480", 1920, 1080, 1, 1, 0, 480, ResizeAspect, 2, Geometry{OutW: 854, OutH: 480, ScaleW: 854, ScaleH: 480}, 16. / 9},
		{"height only, odd tie", 6, 4, 1, 1, 0, 2, ResizeAspect, 2, Geometry{OutW: 4, OutH: 2, ScaleW: 4, ScaleH: 2}, 0},
		{"width only", 1920, 1080, 1, 1, 1280, 0, ResizeAspect, 2, Geometry{OutW: 1280, OutH: 720, ScaleW: 1280, ScaleH: 720}, 16. / 9},
		{"width only 854", 1920, 1080, 1, 1, 854, 0, ResizeAspect, 2, Geometry{OutW: 854, OutH: 480, ScaleW: 854, ScaleH: 480}, 16. / 9},
		{"width only, odd tie", 1920, 1080, 1, 1, 720, 0, ResizeAspect, 2, Geometry{OutW: 720, OutH: 406, ScaleW: 720, ScaleH: 406}, 0},
	})
}

// TestShapeHeightOnlyIsEvenWidth: a height alone gives the width of
// v2.0.0, the nearest even number, half up, at least 2.
func TestShapeHeightOnlyIsEvenWidth(t *testing.T) {
	for _, src := range [][2]int{{1920, 1080}, {320, 240}, {640, 360}, {720, 576}, {1080, 1920}, {853, 480}, {3, 1000}, {4096, 2160}} {
		for h := 2; h <= 1080; h += 2 {
			want := max((src[0]*h+src[1])/(2*src[1])*2, 2)
			g, err := Shape(src[0], src[1], 1, 1, 0, h, ResizeAspect, 2)
			require.NoError(t, err)
			require.Equal(t, [2]int{want, h}, [2]int{g.OutW, g.OutH}, "%v at %d", src, h)
			require.False(t, g.Square)
		}
	}
}

// TestShapeAnamorphic: the two-dimension modes work on the display aspect
// (720×576 with SAR 64:45 is 16:9) and give square pixels; a source
// without a SAR has square ones; one dimension keeps the storage aspect
// and the SAR, so the display aspect stays the source's.
func TestShapeAnamorphic(t *testing.T) {
	runShapes(t, []shapeCase{
		{"pad 16:9", 720, 576, 64, 45, 1280, 720, ResizePad, 2, Geometry{OutW: 1280, OutH: 720, ScaleW: 1280, ScaleH: 720, Square: true}, 16. / 9},
		{"pad 4:3", 720, 576, 64, 45, 960, 720, ResizePad, 2, Geometry{OutW: 960, OutH: 720, ScaleW: 960, ScaleH: 540, PadY: 90, Square: true}, 4. / 3},
		{"crop square", 720, 576, 64, 45, 720, 720, ResizeCrop, 2, Geometry{OutW: 720, OutH: 720, ScaleW: 1280, ScaleH: 720, CropX: 280, CropW: 720, CropH: 720, Square: true}, 1},
		{"fit 4:3", 720, 576, 64, 45, 960, 720, ResizeFit, 2, Geometry{OutW: 960, OutH: 540, ScaleW: 960, ScaleH: 540, Square: true}, 16. / 9},
		{"stretch", 720, 576, 64, 45, 960, 720, ResizeStretch, 2, Geometry{OutW: 960, OutH: 720, ScaleW: 960, ScaleH: 720, Square: true}, 4. / 3},
		{"height only", 720, 576, 64, 45, 0, 360, ResizeAspect, 2, Geometry{OutW: 450, OutH: 360, ScaleW: 450, ScaleH: 360}, 16. / 9},
		{"width only", 720, 576, 64, 45, 360, 0, ResizeAspect, 2, Geometry{OutW: 360, OutH: 288, ScaleW: 360, ScaleH: 288}, 16. / 9},
		{"no sar", 720, 576, 0, 1, 720, 576, ResizePad, 2, Geometry{OutW: 720, OutH: 576, ScaleW: 720, ScaleH: 576, Square: true}, 1.25},
		{"zero sar", 720, 576, 0, 0, 720, 576, ResizePad, 2, Geometry{OutW: 720, OutH: 576, ScaleW: 720, ScaleH: 576, Square: true}, 1.25},
		{"negative sar", 720, 576, 64, -45, 720, 576, ResizeCrop, 2, Geometry{OutW: 720, OutH: 576, ScaleW: 720, ScaleH: 576, Square: true}, 1.25},
	})
}

// TestShapeClampsToMinSide: a computed output side below the codec's
// minimum is raised to it, rounded up to even, and Clamped is set; a
// scaled side inside a padded picture is no output side.
func TestShapeClampsToMinSide(t *testing.T) {
	runShapes(t, []shapeCase{
		{"width only", 1920, 1080, 1, 1, 64, 0, ResizeAspect, 64, Geometry{OutW: 64, OutH: 64, ScaleW: 64, ScaleH: 64, Clamped: true}, 0},
		{"width only, minimum 2", 1920, 1080, 1, 1, 64, 0, ResizeAspect, 2, Geometry{OutW: 64, OutH: 36, ScaleW: 64, ScaleH: 36}, 0},
		{"width only of a line, minimum 2", 1920, 2, 1, 1, 64, 0, ResizeAspect, 2, Geometry{OutW: 64, OutH: 2, ScaleW: 64, ScaleH: 2, Clamped: true}, 0},
		{"height only", 1080, 1920, 1, 1, 0, 64, ResizeAspect, 64, Geometry{OutW: 64, OutH: 64, ScaleW: 64, ScaleH: 64, Clamped: true}, 0},
		{"at the minimum", 1920, 1920, 1, 1, 64, 0, ResizeAspect, 64, Geometry{OutW: 64, OutH: 64, ScaleW: 64, ScaleH: 64}, 0},
		{"fit 21:9", 2520, 1080, 1, 1, 64, 64, ResizeFit, 64, Geometry{OutW: 64, OutH: 64, ScaleW: 64, ScaleH: 64, Square: true, Clamped: true}, 0},
		{"fit a tall source", 1080, 2520, 1, 1, 64, 64, ResizeFit, 64, Geometry{OutW: 64, OutH: 64, ScaleW: 64, ScaleH: 64, Square: true, Clamped: true}, 0},
		{"an odd minimum", 1920, 1080, 1, 1, 64, 0, ResizeAspect, 65, Geometry{OutW: 64, OutH: 66, ScaleW: 64, ScaleH: 66, Clamped: true}, 0},
		{"pad 21:9", 2520, 1080, 1, 1, 64, 64, ResizePad, 64, Geometry{OutW: 64, OutH: 64, ScaleW: 64, ScaleH: 28, PadY: 18, Square: true}, 0},
		{"pad a line", 1920, 2, 1, 1, 64, 64, ResizePad, 64, Geometry{OutW: 64, OutH: 64, ScaleW: 64, ScaleH: 2, PadY: 30, Square: true}, 0},
	})
	// Without a minimum the size is what a clamp raised.
	for _, tc := range []struct {
		srcH, want int
	}{{1080, 36}, {2, 0}} {
		g, err := Shape(1920, tc.srcH, 1, 1, 64, 0, ResizeAspect, 0)
		require.NoError(t, err)
		assert.Equal(t, Geometry{OutW: 64, OutH: tc.want, ScaleW: 64, ScaleH: tc.want}, g)
	}
}

// TestShapeAbsurdSAR: whatever SAR a stream claims, no mode asks for a
// picture too large to scale to: a cover stops at maxCover, distorted.
func TestShapeAbsurdSAR(t *testing.T) {
	for _, sar := range [][2]int{{math.MaxInt32, 1}, {1, math.MaxInt32}, {65535, 1}, {1, 65535}, {math.MaxInt32, math.MaxInt32}, {1919, 1}} {
		for _, mode := range []Resize{ResizePad, ResizeCrop, ResizeStretch, ResizeFit} {
			t.Run(fmt.Sprintf("%d:%d mode %d", sar[0], sar[1], mode), func(t *testing.T) {
				g, err := Shape(1920, 1080, sar[0], sar[1], 1280, 720, mode, 64)
				require.NoError(t, err)
				requireSound(t, g)
				assert.LessOrEqual(t, g.ScaleW, maxCover)
				assert.LessOrEqual(t, g.ScaleH, maxCover)
			})
		}
	}
	// An output larger than maxCover is still covered.
	g, err := Shape(1920, 1080, 65535, 1, 20000, 720, ResizeCrop, 2)
	require.NoError(t, err)
	requireSound(t, g)
	assert.Equal(t, 20000, g.ScaleW)
}

// TestShapeRefuses: a picture without a size, and a rung without the sides
// its mode needs.
func TestShapeRefuses(t *testing.T) {
	for _, tc := range []struct {
		name             string
		srcW, srcH, w, h int
		mode             Resize
		err              string
	}{
		{"source width 0", 0, 1080, 1280, 720, ResizePad, "picture: shape: source 0x1080 has no size"},
		{"source height 0", 1920, 0, 0, 720, ResizeAspect, "picture: shape: source 1920x0 has no size"},
		{"pad without a width", 1920, 1080, 0, 720, ResizePad, "picture: shape: a resize mode needs a width and a height, got 0x720"},
		{"crop without a height", 1920, 1080, 1280, 0, ResizeCrop, "picture: shape: a resize mode needs a width and a height, got 1280x0"},
		{"stretch without a height", 1920, 1080, 1280, 0, ResizeStretch, "picture: shape: a resize mode needs a width and a height, got 1280x0"},
		{"fit without both", 1920, 1080, 0, 0, ResizeFit, "picture: shape: a resize mode needs a width and a height, got 0x0"},
		{"no side", 1920, 1080, 0, 0, ResizeAspect, "picture: shape: no width and no height"},
		{"unknown mode", 1920, 1080, 1280, 720, Resize(9), "picture: shape: unknown resize mode 9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := Shape(tc.srcW, tc.srcH, 1, 1, tc.w, tc.h, tc.mode, 2)
			require.EqualError(t, err, tc.err)
			assert.Zero(t, g)
		})
	}
}

// Kept is all of the picture but with a crop, and then what the crop leaves,
// in the source's pixels.
func TestKept(t *testing.T) {
	for _, c := range []struct {
		name                   string
		srcW, srcH, sarN, sarD int
		w, h                   int
		mode                   Resize
		want                   image.Rectangle
	}{
		{"one side", 640, 360, 1, 1, 0, 240, ResizeAspect, image.Rect(0, 0, 640, 360)},
		{"pad", 640, 360, 1, 1, 240, 240, ResizePad, image.Rect(0, 0, 640, 360)},
		{"stretch", 640, 360, 1, 1, 240, 240, ResizeStretch, image.Rect(0, 0, 640, 360)},
		{"fit", 640, 360, 1, 1, 240, 240, ResizeFit, image.Rect(0, 0, 640, 360)},
		{"crop to the source's aspect", 640, 360, 1, 1, 320, 180, ResizeCrop, image.Rect(0, 0, 640, 360)},
		{"crop to a square", 640, 360, 1, 1, 240, 240, ResizeCrop, image.Rect(140, 0, 498, 360)},
		{"crop to portrait", 1920, 1080, 1, 1, 1080, 1920, ResizeCrop, image.Rect(656, 0, 1262, 1080)},
		{"crop the top and the bottom", 640, 360, 1, 1, 640, 160, ResizeCrop, image.Rect(0, 100, 640, 260)},
		{"a source with wide pixels", 720, 576, 16, 11, 576, 576, ResizeCrop, image.Rect(164, 0, 556, 576)},
	} {
		g, err := Shape(c.srcW, c.srcH, c.sarN, c.sarD, c.w, c.h, c.mode, 0)
		if err != nil {
			t.Fatal(c.name, err)
		}
		if got := g.Kept(c.srcW, c.srcH); got != c.want {
			t.Errorf("%s: %v, want %v of %+v", c.name, got, c.want, g)
		}
	}
}
