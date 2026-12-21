//go:build libav

package native

import (
	"fmt"
	"testing"

	"github.com/asticode/go-astiav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
)

func TestVideoDecoderName(t *testing.T) {
	for c, want := range map[media.Codec]string{media.CodecH264: "h264", media.CodecH265: "hevc"} {
		got, err := videoDecoderName(c)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	_, err := videoDecoderName(media.CodecAV1)
	assert.EqualError(t, err, "codec av1: no decoder")
	_, err = videoDecoderName(media.CodecAAC)
	assert.EqualError(t, err, "codec aac is not video")
	_, err = videoDecoderName(99)
	assert.EqualError(t, err, "unknown codec 99")
}

// pushKeyed feeds frames as a host that keys at the PTS of force, and
// returns the outputs.
func pushKeyed(t *testing.T, p *Pipeline, frames []media.Frame, force map[int64]bool) []Output {
	t.Helper()
	var out []Output
	for _, f := range frames {
		o, err := p.PushKeyed(f, f.Kind() == media.KindVideo && force[f.PTS])
		require.NoError(t, err)
		out = append(out, o...)
	}
	return out
}

// flushed returns the outputs of a flush.
func flushed(t *testing.T, p *Pipeline) []Output {
	t.Helper()
	out, err := p.Flush()
	require.NoError(t, err)
	return out
}

// everyNth returns the PTS of every nth frame in presentation order, from
// the first, ascending, and their set.
func everyNth(frames []media.Frame, n int) ([]int64, map[int64]bool) {
	var list []int64
	set := map[int64]bool{}
	for i, pts := range ptsSet(frames) {
		if i%n == 0 {
			list = append(list, pts)
			set[pts] = true
		}
	}
	return list, set
}

// softwareRungs is one rung per software encoder.
func softwareRungs() []Rung {
	return []Rung{
		{Height: 240, BitrateKbps: 400, Codec: media.CodecH264},
		{Height: 240, BitrateKbps: 400, Codec: media.CodecH265},
		{Height: 240, BitrateKbps: 400, Codec: media.CodecAV1},
	}
}

// TestRungFramerate: a rung slower than the source keeps its pictures
// evenly, at their source PTS, with its encoder opened at the rung's rate,
// which H.265 signals; a rung faster than the source encodes every
// picture once, at the source's rate.
func TestRungFramerate(t *testing.T) {
	for _, tc := range []struct {
		fixture  string
		gop      int // the source's, in pictures
		num, den int
		fps      [2]int // the encoder's
		step     int    // every step-th picture of a GOP is kept
	}{
		{"h264_aac_50fps.ts", 50, 25, 1, [2]int{25, 1}, 2},
		{"h264_aac_50fps.ts", 50, 25, 2, [2]int{25, 2}, 4},
		{"h264_aac.ts", 25, 60, 1, [2]int{25, 1}, 1},
		{"h264_aac.ts", 25, 25, 1, [2]int{25, 1}, 1},
	} {
		t.Run(fmt.Sprintf("%s at %d/%d", tc.fixture, tc.num, tc.den), func(t *testing.T) {
			src := source(t, tc.fixture)
			rungs := softwareRungs()
			for i := range rungs {
				rungs[i].FPSNum, rungs[i].FPSDen = tc.num, tc.den
			}
			p := newPipeline(t, rungs, &Audio{})
			outs := push(t, p, src)
			require.Len(t, p.video.encs, len(rungs))
			for i, e := range p.video.encs {
				got := e.cc.Framerate()
				assert.Equal(t, tc.fps, [2]int{got.Num(), got.Den()}, "rung %d encoder", i)
			}
			outs = append(outs, flushed(t, p)...)

			video := ofKind(src, media.KindVideo)
			var want []int64
			for i, pts := range ptsSet(video) {
				if i%tc.gop%tc.step == 0 {
					want = append(want, pts)
				}
			}
			for i, r := range rungs {
				v := rungFrames(outs, i)
				assert.Equal(t, want, ptsSet(v), "%s: the pictures kept", codecs.Name(r.Codec))
				assert.Equal(t, keys(video), keys(v), "%s: keys", codecs.Name(r.Codec))
				requireConforms(t, rendition(outs, i))
			}
			// libx264 signals its time base, 1/90000, with fixed_frame_rate 0.
			assert.Equal(t, int64(media.ClockRate*tc.fps[1]/tc.fps[0]), h265SPS(t, rungFrames(outs, 1)[0]).FrameDuration, "the H.265 SPS timing")
			requireStep(t, rungFrames(outs, -1))
			assert.Equal(t, Stats{}, p.Stats())
		})
	}
}

// TestForcedKeysFromHost: with PushKeyed the rungs key exactly at the
// pictures the host forces and at the first, never at the source's other
// keys; rungs of 50 and 25 fps key at the same PTS, also where the slower
// one would not have kept the picture.
func TestForcedKeysFromHost(t *testing.T) {
	t.Run("not the source keys", func(t *testing.T) {
		src := source(t, "h264_aac.ts")
		video := ofKind(src, media.KindVideo)
		want, force := everyNth(video, 50)
		require.NotEqual(t, keys(video), want)
		p := newPipeline(t, softwareRungs(), nil)
		outs := append(pushKeyed(t, p, src, force), flushed(t, p)...)
		for i, r := range p.video.rungs {
			v := rungFrames(outs, i)
			assert.Equal(t, want, keys(v), codecs.Name(r.Codec))
			assert.Len(t, v, len(video), codecs.Name(r.Codec))
			requireConforms(t, v)
			for _, f := range v {
				if r.Codec == media.CodecH264 {
					require.Equal(t, f.Key, hasIDR(f), "pts %d", f.PTS)
				}
			}
		}
	})
	t.Run("rungs of two rates", func(t *testing.T) {
		src := source(t, "h264_aac_50fps.ts")
		// 33 pictures: every other key falls on a picture the rungs at
		// 25 fps would drop.
		want, force := everyNth(ofKind(src, media.KindVideo), 33)
		software := softwareRungs()
		rungs := make([]Rung, 0, 2*len(software))
		for _, r := range software {
			for _, fps := range []int{50, 25} {
				r.FPSNum, r.FPSDen = fps, 1
				rungs = append(rungs, r)
			}
		}
		p := newPipeline(t, rungs, nil)
		outs := append(pushKeyed(t, p, src, force), flushed(t, p)...)
		for i, r := range rungs {
			v := rungFrames(outs, i)
			assert.Equal(t, want, keys(v), "%s at %d fps", codecs.Name(r.Codec), r.FPSNum)
			requireConforms(t, v)
		}
	})
}

// long returns the video of h264_aac.ts n times over, its timestamps going
// on: n × 6 s at 25 fps in one epoch.
func long(t *testing.T, n int) []media.Frame {
	t.Helper()
	src := ofKind(source(t, "h264_aac.ts"), media.KindVideo)
	out := make([]media.Frame, 0, n*len(src))
	for i := range n {
		for _, f := range src {
			f.PTS += int64(i) * 6 * media.ClockRate
			f.DTS += int64(i) * 6 * media.ClockRate
			out = append(out, f)
		}
	}
	return out
}

// requireOwnKeys checks that each rung, given 12 s without a forced key at
// an interval of 2 s, keys at its first picture and then first at twice the
// interval.
func requireOwnKeys(t *testing.T, rungs []Rung) {
	t.Helper()
	const interval = 2 * media.ClockRate
	p, err := NewWith(Config{Rungs: rungs, KeyframeTicks: interval})
	require.NoError(t, err)
	t.Cleanup(p.Close)
	src := long(t, 2)
	outs := append(pushKeyed(t, p, src, nil), flushed(t, p)...)
	for i, r := range rungs {
		name := fmt.Sprintf("%s at %d/%d fps", codecs.Name(r.Codec), r.FPSNum, r.FPSDen)
		k := keys(rungFrames(outs, i))
		require.Greater(t, len(k), 1, "%s: the encoder's own interval is not the 600 frames of before", name)
		assert.Equal(t, src[0].PTS, k[0], name)
		assert.Equal(t, int64(2*interval), k[1]-k[0], name)
	}
}

// TestKeyintWithInterval: with a keyframe interval, no encoder adds a key of
// its own before twice the interval of its own pictures.
func TestKeyintWithInterval(t *testing.T) {
	software := softwareRungs()
	rungs := make([]Rung, 0, 2*len(software))
	for _, r := range software {
		rungs = append(rungs, r)
		r.FPSNum, r.FPSDen = 25, 2
		rungs = append(rungs, r)
	}
	requireOwnKeys(t, rungs)
}

// requireOnlyForced checks that rungs of each codec and encoder of rungs, at
// the shortest interval and down to the slowest rate, key only where the
// host forces them.
func requireOnlyForced(t *testing.T, rungs []Rung) {
	t.Helper()
	src := long(t, 1)
	want, force := everyNth(src, 25)
	rates := [][2]int{{0, 0}, {24000, 1001}, {7, 1}, {1, 1}}
	ladder := make([]Rung, 0, len(rungs)*len(rates))
	for _, r := range rungs {
		for _, fps := range rates {
			r.FPSNum, r.FPSDen = fps[0], fps[1]
			ladder = append(ladder, r)
		}
	}
	p, err := NewWith(Config{Rungs: ladder, KeyframeTicks: media.ClockRate})
	require.NoError(t, err)
	t.Cleanup(p.Close)
	outs := append(pushKeyed(t, p, src, force), flushed(t, p)...)
	for i, r := range ladder {
		v := rungFrames(outs, i)
		name := fmt.Sprintf("%s at %d/%d fps", codecs.Name(r.Codec), r.FPSNum, r.FPSDen)
		assert.Equal(t, want, keys(v), name)
		requireConforms(t, v)
	}
	assert.Equal(t, Stats{}, p.Stats())
}

// TestKeyintKeepsForced: the encoders' own interval never adds a key between
// the host's.
func TestKeyintKeepsForced(t *testing.T) {
	requireOnlyForced(t, softwareRungs())
}

// TestOwnGOP: the encoders' own keyframe interval.
func TestOwnGOP(t *testing.T) {
	for _, tc := range []struct {
		ticks    int64
		num, den int
		want     int
	}{
		{0, 25, 1, 600},
		{2 * 90000, 25, 1, 100},
		{2 * 90000, 30000, 1001, 120}, // 59.94, up to 60
		{10 * 90000, 120, 1, 2400},
		{90000, 2, 1, 4},
		{90000, 1, 1, 4},   // not 2: minGOP
		{90000, 25, 2, 26}, // 12.5, up to 13
	} {
		assert.Equal(t, tc.want, ownGOP(tc.ticks, astiav.NewRational(tc.num, tc.den)), "%d ticks at %d/%d", tc.ticks, tc.num, tc.den)
	}
}

// TestNewWithKeyframeTicks: a negative interval is refused.
func TestNewWithKeyframeTicks(t *testing.T) {
	_, err := NewWith(Config{Rungs: []Rung{{Height: 120, BitrateKbps: 150}}, KeyframeTicks: -1})
	require.EqualError(t, err, "transcode: new pipeline: keyframe interval -1 ticks is negative")
}
