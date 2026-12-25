//go:build libav

package native

import (
	"fmt"
	"image"
	"slices"
	"testing"

	"github.com/asticode/go-astiav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4/fmp4test"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// interlacedFixture is 720×576 at 25 fps, 50 fields a second, top field
// first: 100 pictures.
const interlacedFixture = "h264_aac_interlaced.ts"

// palRung keeps the interlaced fixture's size.
func palRung() []Rung {
	return []Rung{{Width: 720, Height: 576, BitrateKbps: 8000, Preset: "ultrafast"}}
}

// pictures decodes frames and returns every picture, in presentation order,
// freed when the test ends.
func pictures(t *testing.T, frames []media.Frame) []*astiav.Frame {
	t.Helper()
	var out []*astiav.Frame
	decodeEach(t, frames, func(fr *astiav.Frame) {
		c := fr.Clone()
		t.Cleanup(c.Free)
		out = append(out, c)
	})
	return out
}

// framesPTS returns the PTS of decoded pictures, in order.
func framesPTS(frs []*astiav.Frame) []int64 {
	out := make([]int64, len(frs))
	for i, fr := range frs {
		out[i] = fr.Pts()
	}
	return out
}

// comb measures the combing of a picture: how far each line's luma is from
// the mean of its two neighbours, less how far it is from the mean of the
// lines two above and below, which are of its own field. It is above 0 for
// two fields of different moments, and below for a picture of one moment.
func comb(rows [][]byte) float64 {
	abs := func(v int) int { return max(v, -v) }
	sum, n := 0, 0
	for y := 2; y < len(rows)-2; y++ {
		for x := 0; x < len(rows[y]); x += 3 { // a third is enough, and faster under -race
			v := 2 * int(rows[y][x])
			sum += abs(v-int(rows[y-1][x])-int(rows[y+1][x])) - abs(v-int(rows[y-2][x])-int(rows[y+2][x]))
			n++
		}
	}
	return float64(sum) / float64(2*n)
}

// Every picture of the interlaced fixture is above combed, and must come
// out below smooth.
const (
	combed = 0.1
	smooth = -0.3
)

// combs returns the comb of each of frs.
func combs(t *testing.T, frs []*astiav.Frame) []float64 {
	t.Helper()
	out := make([]float64, len(frs))
	for i, fr := range frs {
		out[i] = comb(lumaOf(t, fr))
	}
	return out
}

// deinterlaced runs frs through a deinterlacer of mode, drained at the end,
// and returns its pictures, freed when the test ends.
func deinterlaced(t *testing.T, mode picture.Deinterlace, frs []*astiav.Frame) []*astiav.Frame {
	t.Helper()
	d := newDeinterlacer(mode)
	require.NotNil(t, d)
	defer d.free()
	var out []*astiav.Frame
	for i, fr := range frs {
		got, err := d.push(fr)
		require.NoError(t, err)
		out = append(out, got...)
		require.Len(t, out, i, "one picture is held after push %d", i)
	}
	got, err := d.drain()
	require.NoError(t, err)
	out = append(out, got...)
	for _, fr := range out {
		t.Cleanup(fr.Free)
	}
	return out
}

// TestDeinterlaceGraphString: the graph of each mode is a fixed text; off
// has no deinterlacer and any other value is refused.
func TestDeinterlaceGraphString(t *testing.T) {
	for mode, want := range map[picture.Deinterlace]string{
		picture.DeinterlaceAuto: "bwdif=mode=send_frame:parity=auto:deint=interlaced",
		picture.DeinterlaceTFF:  "bwdif=mode=send_frame:parity=tff:deint=all",
		picture.DeinterlaceBFF:  "bwdif=mode=send_frame:parity=bff:deint=all",
	} {
		d := newDeinterlacer(mode)
		require.NotNil(t, d)
		assert.Equal(t, want, d.desc)
	}
	assert.Nil(t, newDeinterlacer(picture.DeinterlaceOff))
	p := newWMPipeline(t, Config{Rungs: rung120})
	assert.Nil(t, p.video.deint)
	_, err := NewWith(Config{Rungs: rung120, Deinterlace: picture.DeinterlaceBFF + 1})
	require.EqualError(t, err, "transcode: new pipeline: unknown deinterlace mode 4")
}

// TestDeinterlaceInterlacedFixture: every interlaced picture comes out once,
// progressive, without combing, at its PTS and in order, and the rung
// encodes those pictures.
func TestDeinterlaceInterlacedFixture(t *testing.T) {
	src := ofKind(source(t, interlacedFixture), media.KindVideo)
	in := pictures(t, src)
	require.Len(t, in, 100)
	for i, fr := range in {
		require.True(t, fr.Flags().Has(astiav.FrameFlagInterlaced), "picture %d of the fixture", i)
		require.True(t, fr.Flags().Has(astiav.FrameFlagTopFieldFirst), "picture %d of the fixture", i)
	}
	raw := slices.Min(combs(t, in))
	t.Logf("least combing of the source: %.2f", raw)
	require.Greater(t, raw, combed, "the fixture")

	for name, mode := range map[string]picture.Deinterlace{"tff": picture.DeinterlaceTFF, "auto": picture.DeinterlaceAuto} {
		t.Run(name, func(t *testing.T) {
			out := deinterlaced(t, mode, in)
			assert.Equal(t, framesPTS(in), framesPTS(out))
			for i, fr := range out {
				require.False(t, fr.Flags().Has(astiav.FrameFlagInterlaced), "picture %d", i)
				require.Equal(t, keyOf(in[i]), keyOf(fr), "picture %d", i)
			}
			got := slices.Max(combs(t, out))
			t.Logf("most combing, deinterlaced: %.2f", got)
			require.Less(t, got, smooth)

			p := newWMPipeline(t, Config{Rungs: palRung(), Deinterlace: mode})
			v := rungFrames(run(t, p, src), 0)
			requireConforms(t, v)
			assert.Equal(t, ptsSet(src), ptsSet(v))
			assert.Equal(t, keys(src), keys(v))
			got = slices.Max(combs(t, pictures(t, v)))
			t.Logf("most combing of the rung: %.2f", got)
			assert.Less(t, got, smooth)
			assert.Equal(t, Stats{}, p.Stats())
		})
	}
	t.Run("off", func(t *testing.T) {
		v := rungFrames(run(t, newWMPipeline(t, Config{Rungs: palRung()}), src), 0)
		got := slices.Min(combs(t, pictures(t, v)))
		t.Logf("least combing of the rung: %.2f", got)
		assert.Greater(t, got, combed, "off leaves the pictures as they are")
	})
}

// TestDeinterlaceParity: tff and bff take every picture, one not flagged
// interlaced too, in the order they name: the wrong one leaves the picture
// of the other field's moment.
func TestDeinterlaceParity(t *testing.T) {
	in := pictures(t, ofKind(source(t, interlacedFixture), media.KindVideo)[:25])
	for _, fr := range in {
		fr.SetFlags(fr.Flags().Del(astiav.FrameFlagInterlaced).Del(astiav.FrameFlagTopFieldFirst))
	}
	tff := deinterlaced(t, picture.DeinterlaceTFF, in)
	bff := deinterlaced(t, picture.DeinterlaceBFF, in)
	auto := deinterlaced(t, picture.DeinterlaceAuto, in)
	assert.Less(t, slices.Max(combs(t, tff)), smooth)
	for i := range in {
		require.Equal(t, lumaOf(t, in[i]), lumaOf(t, auto[i]), "picture %d is not flagged, so auto leaves it", i)
		if i == 0 {
			continue // from one field alone, nothing before it
		}
		require.NotEqual(t, lumaOf(t, tff[i]), lumaOf(t, bff[i]), "picture %d", i)
	}
}

// TestDeinterlaceAutoSkipsProgressive: a progressive source under auto gives
// the output it gives without a deinterlacer.
func TestDeinterlaceAutoSkipsProgressive(t *testing.T) {
	src := source(t, "h264_aac.ts")
	in := pictures(t, ofKind(src, media.KindVideo)[:30])
	for i, fr := range deinterlaced(t, picture.DeinterlaceAuto, in) {
		require.Equal(t, in[i].Pts(), fr.Pts())
		require.Equal(t, lumaOf(t, in[i]), lumaOf(t, fr), "picture %d is untouched", i)
	}

	rungs := []Rung{{Height: 240, BitrateKbps: 600}}
	plain := run(t, newWMPipeline(t, Config{Rungs: rungs, Audio: &Audio{}}), src)
	p := newWMPipeline(t, Config{Rungs: rungs, Audio: &Audio{}, Deinterlace: picture.DeinterlaceAuto})
	outs := run(t, p, src)
	requireSameRung(t, plain, outs)
	assert.Equal(t, infoOf(t, rungFrames(plain, 0)), infoOf(t, rungFrames(outs, 0)))
	assert.Equal(t, rungFrames(plain, -1), rungFrames(outs, -1), "audio")
	requireConforms(t, rendition(outs, 0))
}

// TestDeinterlaceDrainKeepsLast: a discontinuity returns every picture that
// went in, the held one included, each PTS once, and the next build
// deinterlaces from its first picture.
func TestDeinterlaceDrainKeepsLast(t *testing.T) {
	src := ofKind(source(t, interlacedFixture), media.KindVideo)
	for _, n := range []int{1, 34} {
		t.Run(fmt.Sprintf("%d pictures", n), func(t *testing.T) {
			p := newWMPipeline(t, Config{Rungs: palRung(), Deinterlace: picture.DeinterlaceTFF})
			before := push(t, p, src[:n])
			drained, err := p.Discontinuity()
			require.NoError(t, err)
			before = append(before, drained...)
			assert.Equal(t, ptsSet(src[:n]), ptsSet(rungFrames(before, 0)))

			key := slices.IndexFunc(src[n:], func(f media.Frame) bool { return f.Key }) + n
			require.GreaterOrEqual(t, key, n)
			after := rungFrames(run(t, p, src[n:]), 0)
			assert.Equal(t, ptsSet(src[key:]), ptsSet(after))
			got := combs(t, pictures(t, after))
			t.Logf("combing after the cut: first %.2f, most %.2f", got[0], slices.Max(got))
			assert.Less(t, slices.Max(got), smooth)
			requireConforms(t, append(rungFrames(before, 0), after...))
		})
	}
}

// TestDeinterlaceEpochs: the picture held at an epoch change comes out in
// its own epoch.
func TestDeinterlaceEpochs(t *testing.T) {
	src := source(t, "h264_aac_then_640.ts")
	p := newWMPipeline(t, Config{Rungs: rung120, Deinterlace: picture.DeinterlaceTFF})
	outs := run(t, p, src)
	for epoch := uint32(1); epoch <= 2; epoch++ {
		of := func(frames []media.Frame) []int64 {
			return ptsSet(filterFrames(frames, func(f media.Frame) bool {
				return f.Kind() == media.KindVideo && f.Epoch == epoch
			}))
		}
		want := of(src)
		require.NotEmpty(t, want)
		assert.Equal(t, want, of(rungFrames(outs, 0)), "epoch %d", epoch)
	}
	requireConforms(t, rendition(outs, 0))
}

// TestDeinterlaceRebuilds: a picture of another size within a build builds
// the graph again, and the picture the old one held is not lost.
func TestDeinterlaceRebuilds(t *testing.T) {
	small := pictures(t, videoKeys(source(t, "h264_aac.ts")))[:2]
	large := pictures(t, videoKeys(source(t, "h264_640.ts")))[:2]
	in := []*astiav.Frame{small[0], small[1], large[0], large[1]}
	for i, fr := range in {
		fr.SetPts(int64(i) * 3600)
	}
	out := deinterlaced(t, picture.DeinterlaceTFF, in)
	require.Len(t, out, len(in))
	for i, fr := range out {
		assert.Equal(t, in[i].Pts(), fr.Pts())
		assert.Equal(t, keyOf(in[i]), keyOf(fr), "picture %d", i)
	}
}

// shotLuma returns the luma rows of a shot's JPEG.
func shotLuma(t *testing.T, s picture.Shot) [][]byte {
	t.Helper()
	img, ok := decodeShot(t, s).(*image.YCbCr)
	require.True(t, ok)
	rows := make([][]byte, s.Height)
	for y := range rows {
		rows[y] = img.Y[y*img.YStride:][:s.Width]
	}
	return rows
}

// TestThumbnailAfterDeinterlace: a shot is taken from the deinterlaced
// picture, at a source PTS, with rungs and from keys alone.
func TestThumbnailAfterDeinterlace(t *testing.T) {
	src := ofKind(source(t, interlacedFixture), media.KindVideo)
	for name, rungs := range map[string][]Rung{"with rungs": rung120, "key-only": nil} {
		t.Run(name, func(t *testing.T) {
			shots := func(mode picture.Deinterlace) []picture.Shot {
				p := newWMPipeline(t, Config{
					Rungs: rungs, Deinterlace: mode, Thumbnail: &picture.Thumbnail{IntervalSec: 1, Height: 576, Quality: 90},
				})
				out := shotsOf(t, run(t, p, src))
				require.Len(t, out, 4)
				assert.Equal(t, Stats{Thumbnails: 4}, p.Stats())
				return out
			}
			plain, deint := shots(picture.DeinterlaceOff), shots(picture.DeinterlaceTFF)
			assert.Equal(t, framePTS(videoKeys(src)), shotPTS(deint))
			assert.Equal(t, shotPTS(plain), shotPTS(deint))
			for i := range deint {
				a, b := comb(shotLuma(t, plain[i])), comb(shotLuma(t, deint[i]))
				t.Logf("shot %d: combing %.2f, deinterlaced %.2f", i, a, b)
				assert.Greater(t, a, combed, "shot %d", i)
				assert.Less(t, b, smooth, "shot %d", i)
			}
		})
	}
}

// av1Source returns the frames of the AV1 fixture as the host hands them to
// the pipeline. Its pictures are those of h264_aac.ts.
func av1Source(t *testing.T) []media.Frame {
	t.Helper()
	return fmp4test.AV1Frames(t, "../../../testdata/fixtures/av1_320.obu", 0, renditionDelay)
}

// TestAV1Unit: a decoder is fed an AV1 frame as its OBUs, with the sequence
// header in front on a key alone.
func TestAV1Unit(t *testing.T) {
	src := av1Source(t)
	require.True(t, src[0].Key)
	require.False(t, src[1].Key)
	obus := func(f media.Frame) []byte { return slices.Concat(f.Data...) }
	assert.Equal(t, slices.Concat(src[0].Config.SeqHeader, obus(src[0])), decoderInput(src[0]))
	assert.Equal(t, obus(src[1]), decoderInput(src[1]))
}

// TestDecodeAV1Source: an AV1 source is decoded into an H.264 rung and into
// the shots of a pipeline without rungs, each key decoded alone.
func TestDecodeAV1Source(t *testing.T) {
	src := av1Source(t)
	require.Len(t, src, 50)
	t.Run("rung", func(t *testing.T) {
		rungs := []Rung{{Height: 240, BitrateKbps: 1000}}
		p := newWMPipeline(t, Config{Rungs: rungs})
		outs := run(t, p, src)
		v := rungFrames(outs, 0)
		requireConforms(t, v)
		assert.Equal(t, framePTS(src), ptsSet(v))
		assert.Equal(t, keys(src), keys(v))
		assert.Equal(t, [2]int{320, 240}, [2]int{v[0].Config.Width, v[0].Config.Height})
		assert.Equal(t, Stats{}, p.Stats())

		h264 := ofKind(source(t, "h264_aac.ts"), media.KindVideo)[:50]
		want := decodeRung(t, run(t, newWMPipeline(t, Config{Rungs: rungs}), h264), 0)
		got := decodeRung(t, outs, 0)
		require.Len(t, got, len(src))
		worst := 0.0
		for i := range got {
			worst = max(worst, band(got[i], want[i], got[i].Bounds()))
		}
		t.Logf("worst mean difference to the H.264 clip of the same pictures: %.2f", worst)
		assert.Less(t, worst, 2*rungNoise)
	})
	t.Run("from its second key", func(t *testing.T) {
		p := newWMPipeline(t, Config{Rungs: rung120})
		assert.Equal(t, framePTS(src[25:]), ptsSet(rungFrames(run(t, p, src[3:]), 0)))
	})
	t.Run("damaged", func(t *testing.T) {
		bad := slices.Clone(src)
		bad[30].Data = [][]byte{{0x32, 0x04, 0xff, 0xff, 0xff, 0xff}}
		p := newWMPipeline(t, Config{Rungs: rung120})
		v := rungFrames(run(t, p, bad), 0)
		assert.Positive(t, p.Stats().VideoCorrupt)
		assert.Subset(t, framePTS(src), ptsSet(v))
		assert.Contains(t, ptsSet(v), src[29].PTS)
	})
	t.Run("key-only", func(t *testing.T) {
		p := keyOnly(t)
		shots := shotsOf(t, run(t, p, src))
		assert.Equal(t, keys(src), shotPTS(shots))
		require.Len(t, shots, 2)
		for _, s := range shots {
			decodeShot(t, s)
			assert.Equal(t, [2]int{160, 120}, [2]int{s.Width, s.Height})
		}
		assert.Equal(t, Stats{Thumbnails: 2}, p.Stats())
	})
}
