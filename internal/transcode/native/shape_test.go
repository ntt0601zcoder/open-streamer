//go:build libav

package native

import (
	"errors"
	"testing"

	"github.com/asticode/go-astiav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// sarFixture is 720×576 with SAR 64:45: a 16:9 display aspect.
const sarFixture = "h264_aac_sar.ts"

// pictureInfo is what a decoder reads from a rung's bitstream: the size,
// the SAR (0/1 when the SPS has none) and the pixel format.
type pictureInfo struct {
	w, h int
	sar  [2]int
	pix  astiav.PixelFormat
}

// decodeEach decodes frames, of one codec, with libavcodec and gives fn every
// picture in presentation order, valid until fn returns.
func decodeEach(t *testing.T, frames []media.Frame, fn func(fr *astiav.Frame)) {
	t.Helper()
	require.NotEmpty(t, frames)
	name, err := videoDecoderName(frames[0].Config.Codec)
	require.NoError(t, err)
	codec := astiav.FindDecoderByName(name)
	require.NotNil(t, codec)
	cc := astiav.AllocCodecContext(codec)
	require.NotNil(t, cc)
	defer cc.Free()
	cc.SetTimeBase(timeBase)
	require.NoError(t, cc.Open(codec, nil))
	pkt := newInPacket()
	defer pkt.free()
	fr := astiav.AllocFrame()
	defer fr.Free()
	receive := func() {
		for {
			err := cc.ReceiveFrame(fr)
			if errors.Is(err, astiav.ErrEagain) || errors.Is(err, astiav.ErrEof) {
				return
			}
			require.NoError(t, err)
			fn(fr)
			fr.Unref()
		}
	}
	for _, f := range frames {
		require.NoError(t, pkt.fill(decoderInput(f), f.PTS, f.DTS))
		require.NoError(t, pkt.send(cc))
		receive()
	}
	require.NoError(t, cc.SendPacket(nil))
	receive()
}

// infoOf decodes a rung's frames and returns what the decoder says of every
// picture, checking that it is the same for all.
func infoOf(t *testing.T, frames []media.Frame) pictureInfo {
	t.Helper()
	var (
		info pictureInfo
		n    int
	)
	decodeEach(t, frames, func(fr *astiav.Frame) {
		sar := fr.SampleAspectRatio()
		got := pictureInfo{fr.Width(), fr.Height(), [2]int{sar.Num(), sar.Den()}, fr.PixelFormat()}
		if n > 0 {
			require.Equal(t, info, got, "picture %d", n)
		}
		info = got
		n++
	})
	require.Equal(t, len(frames), n, "decoded pictures")
	return info
}

// barsPicture is a 320 × h picture without colour, its luma as luma(x, y)
// gives it, with the SAR and the 8-bit 4:2:0 format asked for.
func barsPicture(t *testing.T, h int, sar astiav.Rational, pf astiav.PixelFormat, luma func(x, y int) byte) *astiav.Frame {
	t.Helper()
	const w = 320
	fr := astiav.AllocFrame()
	t.Cleanup(fr.Free)
	fr.SetWidth(w)
	fr.SetHeight(h)
	fr.SetPixelFormat(pf)
	fr.SetSampleAspectRatio(sar)
	require.NoError(t, fr.AllocBuffer(0))
	b := make([]byte, w*h*3/2)
	for i := range b {
		b[i] = 128
	}
	for y := range h {
		for x := range w {
			b[y*w+x] = luma(x, y)
		}
	}
	require.NoError(t, fr.Data().SetBytes(b, 1))
	return fr
}

// lumaOf returns fr's luma plane, 8-bit, as rows.
func lumaOf(t *testing.T, fr *astiav.Frame) [][]byte {
	t.Helper()
	b, err := fr.Data().Bytes(1)
	require.NoError(t, err)
	rows := make([][]byte, fr.Height())
	for y := range rows {
		rows[y] = b[y*fr.Width() : (y+1)*fr.Width()]
	}
	return rows
}

// shaperFor returns a shaper of r for pictures like fr, freed when the test
// ends.
func shaperFor(t *testing.T, r Rung, pix astiav.PixelFormat, fr *astiav.Frame) *shaper {
	t.Helper()
	s, err := newShaper(r, fr)
	require.NoError(t, err)
	s.pix = pix
	t.Cleanup(s.free)
	return &s
}

// shapeOnce shapes fr with a new shaper.
func shapeOnce(t *testing.T, r Rung, pix astiav.PixelFormat, fr *astiav.Frame) *astiav.Frame {
	t.Helper()
	dst, err := shaperFor(t, r, pix, fr).apply(fr)
	require.NoError(t, err)
	t.Cleanup(dst.Free)
	return dst
}

// TestShapeGraphString: the graph of each mode is a fixed text of integers
// and fixed words, and its format is the one of the encoder the rung
// opened: 10-bit for main10, and libx265's after an NVENC fallback.
func TestShapeGraphString(t *testing.T) {
	sd := pictureOf(t, 720, 576)
	sd.SetSampleAspectRatio(astiav.NewRational(64, 45))
	pal := "scale=w=960:h=540:flags=bicubic,pad=w=960:h=720:x=0:y=90:color=black,setsar=1,format=pix_fmts="
	for _, tc := range []struct {
		name string
		rung Rung
		pix  astiav.PixelFormat
		want string
	}{
		{"pad", Rung{Width: 960, Height: 720, Resize: picture.ResizePad}, astiav.PixelFormatYuv420P, pal + "yuv420p"},
		{"pad main10 x265", Rung{Width: 960, Height: 720, Resize: picture.ResizePad}, astiav.PixelFormatYuv420P10Le, pal + "yuv420p10le"},
		{"pad main10 nvenc", Rung{Width: 960, Height: 720, Resize: picture.ResizePad}, astiav.PixelFormatP010Le, pal + "p010le"},
		{"pad not needed", Rung{Width: 1280, Height: 720, Resize: picture.ResizePad}, astiav.PixelFormatYuv420P, "scale=w=1280:h=720:flags=bicubic,setsar=1,format=pix_fmts=yuv420p"},
		{"crop", Rung{Width: 720, Height: 720, Resize: picture.ResizeCrop}, astiav.PixelFormatYuv420P, "scale=w=1280:h=720:flags=bicubic,crop=w=720:h=720:x=280:y=0,setsar=1,format=pix_fmts=yuv420p"},
		{"stretch", Rung{Width: 960, Height: 720, Resize: picture.ResizeStretch}, astiav.PixelFormatYuv420P, "scale=w=960:h=720:flags=bicubic,setsar=1,format=pix_fmts=yuv420p"},
		{"fit", Rung{Width: 960, Height: 720, Resize: picture.ResizeFit}, astiav.PixelFormatYuv420P, "scale=w=960:h=540:flags=bicubic,setsar=1,format=pix_fmts=yuv420p"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := shapeOf(tc.rung, sd)
			require.NoError(t, err)
			assert.Equal(t, tc.want, graphString(g, tc.pix))
			// It runs, and gives the picture it says.
			dst := shapeOnce(t, tc.rung, tc.pix, sd)
			assert.Equal(t, [2]int{g.OutW, g.OutH}, [2]int{dst.Width(), dst.Height()})
			assert.Equal(t, tc.pix, dst.PixelFormat())
		})
	}

	// The format follows the encoder opened, not the one asked for.
	setGPU(t, 63)
	r, err := resolveRung(Rung{
		Codec: media.CodecH265, Profile: "main10", Encoder: EncoderNVENC,
		Width: 960, Height: 720, Resize: picture.ResizePad, BitrateKbps: 800,
	})
	require.NoError(t, err)
	var cache media.ConfigCache
	e, nvErr, err := openRung(0, r, sd, astiav.NewRational(25, 1), &cache)
	require.NoError(t, err)
	require.Error(t, nvErr, "fell back to libx265")
	defer e.release()
	assert.Equal(t, pal+"yuv420p10le", graphString(e.shape.geo, e.shape.pix))
}

// TestRungShapesOutput: an anamorphic source through a rung of each kind:
// with both sides the pictures have the size asked for (fit: the part of
// it the picture fills) and square pixels; with one side they keep the
// source's SAR. Every picture comes out at its PTS, and the rungs are
// keyed together.
func TestRungShapesOutput(t *testing.T) {
	src := firstSeconds(source(t, sarFixture), 2)
	rungs := []Rung{
		{Width: 960, Height: 720, Resize: picture.ResizePad, BitrateKbps: 800},
		{Height: 360, BitrateKbps: 400},
		{Width: 360, BitrateKbps: 300},
		{Width: 360, Height: 360, Resize: picture.ResizeCrop, BitrateKbps: 300},
		{Width: 480, Height: 480, Resize: picture.ResizeStretch, BitrateKbps: 300},
		{Width: 640, Height: 640, Resize: picture.ResizeFit, BitrateKbps: 300},
		{Width: 320, Height: 240, BitrateKbps: 200},
	}
	p := newPipeline(t, rungs, nil)
	outs := run(t, p, src)
	yuv := astiav.PixelFormatYuv420P
	srcVideo := ofKind(src, media.KindVideo)
	for i, want := range []pictureInfo{
		{960, 720, [2]int{1, 1}, yuv},
		{450, 360, [2]int{64, 45}, yuv},
		{360, 288, [2]int{64, 45}, yuv},
		{360, 360, [2]int{1, 1}, yuv},
		{480, 480, [2]int{1, 1}, yuv},
		{640, 360, [2]int{1, 1}, yuv},
		{320, 240, [2]int{1, 1}, yuv},
	} {
		v := rungFrames(outs, i)
		require.NotEmpty(t, v, "rung %d", i)
		assert.Equal(t, [2]int{want.w, want.h}, [2]int{v[0].Config.Width, v[0].Config.Height}, "rung %d", i)
		assert.Equal(t, want, infoOf(t, v), "rung %d", i)
		assert.Equal(t, keys(srcVideo), keys(v), "rung %d keys", i)
		assert.Equal(t, ptsSet(srcVideo), ptsSet(v), "rung %d pts", i)
		requireConforms(t, v)
	}
}

// TestRungShapesMain10: a main10 rung with both sides gets 10-bit pictures
// from its graph, and says so in its SPS.
func TestRungShapesMain10(t *testing.T) {
	src := firstSeconds(source(t, sarFixture), 1)
	p := newPipeline(t, []Rung{{
		Codec: media.CodecH265, Profile: "main10",
		Width: 960, Height: 720, Resize: picture.ResizePad, BitrateKbps: 800,
	}}, nil)
	v := rungFrames(run(t, p, src), 0)
	require.NotEmpty(t, v)
	assert.Equal(t, uint8(10), h265SPS(t, v[0]).BitDepthLuma)
	assert.Equal(t, pictureInfo{960, 720, [2]int{1, 1}, astiav.PixelFormatYuv420P10Le}, infoOf(t, v))
}

// TestShapePictures: what each mode does to the picture: pad adds black
// around the whole picture, crop keeps the centre, and stretch and fit
// keep everything. The source is dark but for its middle half of columns.
func TestShapePictures(t *testing.T) {
	sq := astiav.NewRational(1, 1)
	yuv := astiav.PixelFormatYuv420P
	fr := barsPicture(t, 160, sq, yuv, func(x, _ int) byte {
		if x >= 80 && x < 240 {
			return 235
		}
		return 100
	})
	at := func(rows [][]byte, x, y int) int { return int(rows[y][x]) }
	const tol = 2

	t.Run("pad", func(t *testing.T) {
		rows := lumaOf(t, shapeOnce(t, Rung{Width: 320, Height: 320, Resize: picture.ResizePad}, yuv, fr))
		for _, y := range []int{0, 79, 240, 319} {
			assert.InDelta(t, 16, at(rows, 160, y), tol, "row %d is a black bar", y)
		}
		for _, y := range []int{82, 160, 237} {
			assert.InDelta(t, 235, at(rows, 160, y), tol, "row %d", y)
			assert.InDelta(t, 100, at(rows, 10, y), tol, "row %d", y)
		}
	})
	t.Run("crop", func(t *testing.T) {
		rows := lumaOf(t, shapeOnce(t, Rung{Width: 160, Height: 160, Resize: picture.ResizeCrop}, yuv, fr))
		for _, x := range []int{3, 80, 156} {
			assert.InDelta(t, 235, at(rows, x, 80), tol, "column %d is of the centre", x)
		}
	})
	t.Run("stretch", func(t *testing.T) {
		rows := lumaOf(t, shapeOnce(t, Rung{Width: 160, Height: 160, Resize: picture.ResizeStretch}, yuv, fr))
		assert.InDelta(t, 100, at(rows, 20, 80), tol)
		assert.InDelta(t, 235, at(rows, 80, 80), tol)
		assert.InDelta(t, 100, at(rows, 140, 80), tol)
	})
	t.Run("fit", func(t *testing.T) {
		dst := shapeOnce(t, Rung{Width: 160, Height: 160, Resize: picture.ResizeFit}, yuv, fr)
		require.Equal(t, [2]int{160, 80}, [2]int{dst.Width(), dst.Height()})
		rows := lumaOf(t, dst)
		assert.InDelta(t, 100, at(rows, 20, 40), tol)
		assert.InDelta(t, 235, at(rows, 80, 0), tol)
	})
}

// TestShapeRanges: every rung is encoded and signalled in limited range, so
// a full-range source is converted: white (255) comes out as 235, in the
// bars' range, and a limited source stays as it is.
func TestShapeRanges(t *testing.T) {
	sq := astiav.NewRational(1, 1)
	white := func(v byte) func(int, int) byte { return func(int, int) byte { return v } }
	pad := Rung{Width: 160, Height: 160, Resize: picture.ResizePad}
	for _, tc := range []struct {
		name string
		rung Rung
		pf   astiav.PixelFormat
		cr   astiav.ColorRange
		luma byte
	}{
		{"one side, yuvj420p", Rung{Height: 120}, astiav.PixelFormatYuvj420P, astiav.ColorRangeJpeg, 255},
		{"both, yuvj420p", pad, astiav.PixelFormatYuvj420P, astiav.ColorRangeJpeg, 255},
		{"both, yuvj420p untagged", pad, astiav.PixelFormatYuvj420P, astiav.ColorRangeUnspecified, 255},
		{"both, yuv420p tagged full", pad, astiav.PixelFormatYuv420P, astiav.ColorRangeJpeg, 255},
		{"both, limited", pad, astiav.PixelFormatYuv420P, astiav.ColorRangeMpeg, 235},
		{"both, untagged", pad, astiav.PixelFormatYuv420P, astiav.ColorRangeUnspecified, 235},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fr := barsPicture(t, 240, sq, tc.pf, white(tc.luma))
			fr.SetColorRange(tc.cr)
			dst := shapeOnce(t, tc.rung, astiav.PixelFormatYuv420P, fr)
			rows := lumaOf(t, dst)
			assert.InDelta(t, 235, int(rows[60][80]), 1)
			if tc.rung.Width != 0 {
				assert.InDelta(t, 16, int(rows[5][80]), 1, "the bar")
			}
		})
	}
}

// TestShapeRebuilds: a shaper keeps its scaler or graph for pictures of one
// kind, and builds another when their format or SAR changes, at the same
// output size with both sides.
func TestShapeRebuilds(t *testing.T) {
	sq := astiav.NewRational(1, 1)
	dark := func(int, int) byte { return 100 }
	a := barsPicture(t, 240, sq, astiav.PixelFormatYuv420P, dark)
	wide := barsPicture(t, 240, astiav.NewRational(4, 3), astiav.PixelFormatYuv420P, dark)
	for _, r := range []Rung{{Height: 120}, {Width: 160, Height: 120, Resize: picture.ResizePad}} {
		s := shaperFor(t, r, astiav.PixelFormatYuv420P, a)
		for i, fr := range []*astiav.Frame{a, a, wide, a} {
			sws, graph := s.sws, s.graph
			fr.SetPts(int64(i) * 3600)
			dst, err := s.apply(fr)
			require.NoError(t, err)
			assert.Equal(t, [2]int{160, 120}, [2]int{dst.Width(), dst.Height()})
			assert.Equal(t, int64(i)*3600, dst.Pts())
			dst.Free()
			assert.Equal(t, i == 1, sws == s.sws && graph == s.graph, "picture %d keeps what was built", i)
		}
	}
	// 4:3 pixels make the padded picture 16:9: 160×90.
	s := shaperFor(t, Rung{Width: 160, Height: 120, Resize: picture.ResizePad}, astiav.PixelFormatYuv420P, wide)
	dst, err := s.apply(wide)
	require.NoError(t, err)
	defer dst.Free()
	assert.Equal(t, 90, s.geo.ScaleH)
	assert.InDelta(t, 16, int(lumaOf(t, dst)[5][80]), 2)
}

// TestShapeNoSize: a picture without a size is an error, not a build.
func TestShapeNoSize(t *testing.T) {
	fr := astiav.AllocFrame()
	defer fr.Free()
	_, err := shaperFor(t, Rung{Height: 120}, astiav.PixelFormatYuv420P, pictureOf(t, 320, 240)).apply(fr)
	require.ErrorContains(t, err, "video shape: picture: shape: source 0x0 has no size")
	var cache media.ConfigCache
	_, _, err = openRung(2, Rung{Height: 120}, fr, astiav.NewRational(25, 1), &cache)
	require.ErrorContains(t, err, "rung 2: video shape: picture: shape: source 0x0 has no size")
}

// TestRungClampLogsOnce: a computed side below the codec's minimum is
// raised to it, so the encoder opens, and logged once for the rung,
// whatever the number of pictures and source changes. libx265 opens 64×64;
// hevc_nvenc may not (TestNVENCDeviceHEVCSmall).
func TestRungClampLogsOnce(t *testing.T) {
	w := recordWarnings(t)
	src := source(t, "h264_aac_then_640.ts")
	p := newPipeline(t, []Rung{
		{Codec: media.CodecH265, Width: 64, BitrateKbps: 100},
		{Width: 64, BitrateKbps: 100},
	}, nil)
	outs := run(t, p, src)
	v := rungFrames(outs, 0)
	require.NotEmpty(t, v)
	assert.Equal(t, ptsSet(ofKind(src, media.KindVideo)), ptsSet(v))
	epochs := map[uint32]bool{}
	for _, f := range v {
		epochs[f.Epoch] = true
		require.Equal(t, [2]int{64, 64}, [2]int{f.Config.Width, f.Config.Height})
	}
	assert.Len(t, epochs, 2, "the source changed")
	assert.Equal(t, []string{"transcode: rung 0: height 48 raised to 64, the h265 minimum"}, w.matching("raised to"))
	// H.264's minimum is 2: the same rung keeps its height.
	avc := rungFrames(outs, 1)
	require.NotEmpty(t, avc)
	assert.Equal(t, [2]int{64, 48}, [2]int{avc[0].Config.Width, avc[0].Config.Height})
}

// TestClampText: the side raised is the one named, with its size without
// the minimum.
func TestClampText(t *testing.T) {
	for _, tc := range []struct {
		w, h int
		rung Rung
		want string
	}{
		{1920, 1080, Rung{Codec: media.CodecH265, Width: 64}, "rung 1: height 36 raised to 64, the h265 minimum"},
		{1080, 1920, Rung{Codec: media.CodecAV1, Height: 64}, "rung 1: width 36 raised to 64, the av1 minimum"},
		{2520, 1080, Rung{Codec: media.CodecH265, Width: 64, Height: 64, Resize: picture.ResizeFit}, "rung 1: height 28 raised to 64, the h265 minimum"},
		{1920, 2, Rung{Codec: media.CodecH264, Width: 64}, "rung 1: height 0 raised to 2, the h264 minimum"},
	} {
		fr := pictureOf(t, tc.w, tc.h)
		g, err := shapeOf(tc.rung, fr)
		require.NoError(t, err)
		require.True(t, g.Clamped)
		assert.Equal(t, tc.want, clampText(1, tc.rung, fr, g))
	}
}

// TestShaperKeepsSize: a picture of another size within a build is shaped
// to the size the encoder was opened at. With both sides it is shaped as
// the mode says; where the output's size would change with it (one side,
// fit) it is scaled to the encoder's.
func TestShaperKeepsSize(t *testing.T) {
	small, wide := pictureOf(t, 320, 240), pictureOf(t, 640, 360)
	for _, tc := range []struct {
		name string
		rung Rung
		want picture.Geometry // for the wide picture
	}{
		{"height", Rung{Height: 120}, picture.Geometry{OutW: 160, OutH: 120, ScaleW: 160, ScaleH: 120}},
		{"fit", Rung{Width: 160, Height: 160, Resize: picture.ResizeFit}, picture.Geometry{OutW: 160, OutH: 120, ScaleW: 160, ScaleH: 120, Square: true}},
		{"pad", Rung{Width: 160, Height: 160, Resize: picture.ResizePad}, picture.Geometry{OutW: 160, OutH: 160, ScaleW: 160, ScaleH: 90, PadY: 34, Square: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := shaperFor(t, tc.rung, astiav.PixelFormatYuv420P, small)
			size := [2]int{s.geo.OutW, s.geo.OutH}
			for _, fr := range []*astiav.Frame{small, wide} {
				dst, err := s.apply(fr)
				require.NoError(t, err)
				assert.Equal(t, size, [2]int{dst.Width(), dst.Height()})
				dst.Free()
			}
			assert.Equal(t, tc.want, s.geo)
		})
	}
}

// TestShapeWithWatermark: a watermark set in the middle of a build changes
// the pictures' way to the graph, not the encoder or its size.
func TestShapeWithWatermark(t *testing.T) {
	src := firstSeconds(source(t, sarFixture), 2)
	p := newPipeline(t, []Rung{{Width: 480, Height: 480, Resize: picture.ResizePad, BitrateKbps: 400}}, nil)
	half := len(src) / 2
	outs := push(t, p, src[:half])
	require.NoError(t, p.SetWatermark(&picture.Watermark{Image: magenta64(t), SizePct: 20}))
	outs = append(outs, run(t, p, src[half:])...)
	v := rungFrames(outs, 0)
	assert.Equal(t, ptsSet(ofKind(src, media.KindVideo)), ptsSet(v))
	assert.Equal(t, pictureInfo{480, 480, [2]int{1, 1}, astiav.PixelFormatYuv420P}, infoOf(t, v))
	for _, f := range v {
		require.Same(t, v[0].Config, f.Config)
	}
}
