//go:build libav

package native

import (
	"errors"
	"testing"

	"github.com/asticode/go-astiav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
)

// The lines FFmpeg's NVENC wrapper logs in a failed open.
const (
	lineB2Max0       = "Max B-frames 2 exceed 0"
	lineB3Max0       = "Max B-frames 3 exceed 0"
	lineB3Max2       = "Max B-frames 3 exceed 2"
	lineNotSupported = "Codec not supported"
	lineNoDevice     = "No capable devices found"
	lineNoMemory     = "OpenEncodeSessionEx failed: out of memory (10): (no details)"
)

// freshCaps forgets the B-frame maxima learned, before the test and after
// it. The test must not be parallel.
func freshCaps(t *testing.T) {
	t.Helper()
	bFrameCaps.reset()
	t.Cleanup(bFrameCaps.reset)
}

// fakeDevice is an NVENC device made of capBFrames' answers: open returns
// the lines and error of asking for b B-frames, and calls records each b.
type fakeDevice struct {
	calls []int
	fail  func(b int) (lines []string, err error)
}

func (d *fakeDevice) open(b int) ([]string, error) {
	d.calls = append(d.calls, b)
	return d.fail(b)
}

// atMost is a device that encodes at most m B-frames, whose refusal of b
// logs line.
func atMost(m int, line string) *fakeDevice {
	return &fakeDevice{fail: func(b int) ([]string, error) {
		if b > m {
			return []string{line, lineNoDevice}, errors.New("invalid")
		}
		return nil, nil
	}}
}

// TestNVENCBFramesCap: an open refused for its B-frames is retried once at
// the maximum the log names, which the codec's later opens then start at;
// no other failure is retried or remembered.
func TestNVENCBFramesCap(t *testing.T) {
	t.Run("retried at 0 and remembered", func(t *testing.T) {
		freshCaps(t)
		d := atMost(0, lineB2Max0)
		b, err := capBFrames(media.CodecH265, 2, d.open)
		require.NoError(t, err)
		assert.Equal(t, 0, b)
		assert.Equal(t, []int{2, 0}, d.calls)

		d.calls = nil
		b, err = capBFrames(media.CodecH265, 2, d.open)
		require.NoError(t, err)
		assert.Equal(t, 0, b)
		assert.Equal(t, []int{0}, d.calls, "the second rung opens at the maximum at once")

		// The maximum is the codec's own.
		other := atMost(3, "")
		b, err = capBFrames(media.CodecH264, 2, other.open)
		require.NoError(t, err)
		assert.Equal(t, 2, b)
		assert.Equal(t, []int{2}, other.calls)
	})
	t.Run("a maximum above 0", func(t *testing.T) {
		freshCaps(t)
		d := atMost(2, lineB3Max2)
		b, err := capBFrames(media.CodecH265, 3, d.open)
		require.NoError(t, err)
		assert.Equal(t, 2, b)
		assert.Equal(t, []int{3, 2}, d.calls)

		d.calls = nil
		b, err = capBFrames(media.CodecH265, 1, d.open)
		require.NoError(t, err)
		assert.Equal(t, 1, b, "fewer than the maximum stays")
		assert.Equal(t, []int{1}, d.calls)
	})
	t.Run("several devices", func(t *testing.T) {
		// libavcodec tries every device: the most any of them encodes.
		freshCaps(t)
		d := &fakeDevice{}
		d.fail = func(b int) ([]string, error) {
			if b > 2 {
				return []string{lineB3Max0, lineB3Max2, "Max B-frames 3 exceed 1"}, errors.New("invalid")
			}
			return nil, nil
		}
		b, err := capBFrames(media.CodecH265, 3, d.open)
		require.NoError(t, err)
		assert.Equal(t, 2, b)
	})
	t.Run("asking 0 is never retried", func(t *testing.T) {
		freshCaps(t)
		bad := errors.New("invalid")
		d := &fakeDevice{fail: func(int) ([]string, error) { return []string{"Max B-frames 0 exceed 0"}, bad }}
		_, err := capBFrames(media.CodecH265, 0, d.open)
		assert.Same(t, bad, err)
		assert.Equal(t, []int{0}, d.calls)
	})
	t.Run("another failure", func(t *testing.T) {
		freshCaps(t)
		bad := errors.New("out of memory")
		d := &fakeDevice{fail: func(int) ([]string, error) { return []string{lineNoMemory}, bad }}
		_, err := capBFrames(media.CodecH265, 2, d.open)
		assert.Same(t, bad, err)
		assert.Equal(t, []int{2}, d.calls)

		d = atMost(3, "")
		b, err := capBFrames(media.CodecH265, 2, d.open)
		require.NoError(t, err)
		assert.Equal(t, 2, b, "the next rung tries its own B-frames")
		assert.Equal(t, []int{2}, d.calls)
	})
	t.Run("lines that name no maximum below", func(t *testing.T) {
		for _, line := range []string{"Max B-frames 2 exceed 2", "Max B-frames 1 exceed 0", "Max B-frames 2 exceed -1", "Max B-frames", ""} {
			freshCaps(t)
			d := atMost(-1, line)
			_, err := capBFrames(media.CodecH265, 2, d.open)
			require.Error(t, err, "%q", line)
			assert.Equal(t, []int{2}, d.calls, "%q", line)
		}
	})
	t.Run("the retry fails too", func(t *testing.T) {
		freshCaps(t)
		busy := errors.New("no session left")
		d := &fakeDevice{fail: func(b int) ([]string, error) {
			if b > 0 {
				return []string{lineB2Max0}, errors.New("invalid")
			}
			return []string{lineNoMemory}, busy
		}}
		_, err := capBFrames(media.CodecH265, 2, d.open)
		assert.Same(t, busy, err)
		assert.Equal(t, []int{2, 0}, d.calls, "one retry")

		d.calls = nil
		_, err = capBFrames(media.CodecH265, 2, d.open)
		require.Error(t, err)
		assert.Equal(t, []int{2, 0}, d.calls, "a failed retry remembers nothing")
	})
}

// opening is one call of a fake NVENC open.
type opening struct {
	codec   media.Codec
	bframes int
	w, h    int
}

// fakeNVENC replaces every NVENC open in the test: fail returns the lines
// and error of one, and an open it lets through opens the codec's software
// encoder in its place, so that pictures encode. No device is opened. The
// test must not be parallel.
func fakeNVENC(t *testing.T, fail func(o opening) ([]string, error)) *[]opening {
	t.Helper()
	freshCaps(t)
	var calls []opening
	old := nvencOpen
	nvencOpen = func(idx int, r Rung, w int, sar, fps astiav.Rational) (*astiav.CodecContext, []string, error) {
		o := opening{r.Codec, r.BFrames, w, r.Height}
		calls = append(calls, o)
		if lines, err := fail(o); err != nil {
			return nil, lines, err
		}
		r.Encoder, r.Preset = codecs.Software(r.Codec), codecs.DefaultPreset(r.Codec, "")
		cc, err := openSoftware(idx, r, w, sar, fps)
		return cc, nil, err
	}
	t.Cleanup(func() { nvencOpen = old })
	return &calls
}

// TestNVENCBFramesCapped: rungs whose B-frames the device does not encode
// stay on NVENC at its maximum, counted once each in Stats.BFramesCapped
// and logged once for the codec; a rung that asks for none, or of a codec
// the device encodes in full, is not counted, and nothing falls back. A
// failed build counts nothing.
func TestNVENCBFramesCapped(t *testing.T) {
	noHEVCB := func(o opening) ([]string, error) {
		if o.codec == media.CodecH265 && o.bframes > 0 {
			return []string{map[int]string{2: lineB2Max0, 3: lineB3Max0}[o.bframes]}, errors.New("invalid")
		}
		return nil, nil
	}
	src := firstSeconds(source(t, "h264_aac.ts"), 2)
	t.Run("ladder", func(t *testing.T) {
		calls := fakeNVENC(t, noHEVCB)
		w := recordWarnings(t)
		p := newPipeline(t, []Rung{
			{Height: 240, BitrateKbps: 600, Encoder: EncoderNVENC},
			{Height: 180, BitrateKbps: 300, Encoder: EncoderNVENC, Codec: media.CodecH265},
			{Height: 180, BitrateKbps: 300, Encoder: EncoderNVENC, Codec: media.CodecH265, BFrames: 3, NoFallback: true},
			{Height: 180, BitrateKbps: 300, Encoder: EncoderNVENC, Codec: media.CodecH265, BFrames: -1},
		}, nil)
		outs := run(t, p, src)
		assert.Equal(t, uint64(2), p.Stats().BFramesCapped)
		assert.Zero(t, p.Stats().EncoderFallbacks)
		assert.Empty(t, w.matching("nvenc open failed"))
		assert.Equal(t, []string{"nvenc: h265: this GPU encodes at most 0 B-frames; rung 1 asked for 2"}, w.matching("B-frames"))
		assert.Equal(t, []opening{
			{media.CodecH264, 2, 320, 240},
			{media.CodecH265, 2, 240, 180},
			{media.CodecH265, 0, 240, 180},
			{media.CodecH265, 0, 240, 180},
			{media.CodecH265, 0, 240, 180},
		}, *calls)
		for i := 1; i < 4; i++ {
			v := rungFrames(outs, i)
			require.NotEmpty(t, v, "rung %d", i)
			for j, f := range v {
				require.Equal(t, media.CodecH265, f.Config.Codec)
				require.Equal(t, f.PTS, f.DTS, "rung %d frame %d", i, j)
			}
		}
	})
	t.Run("a failed build", func(t *testing.T) {
		fakeNVENC(t, func(o opening) ([]string, error) {
			if o.codec == media.CodecAV1 {
				return []string{lineNotSupported}, errors.New("unsupported")
			}
			return noHEVCB(o)
		})
		p := newPipeline(t, []Rung{
			{Height: 180, BitrateKbps: 300, Encoder: EncoderNVENC, Codec: media.CodecH265},
			{Height: 180, BitrateKbps: 300, Encoder: EncoderNVENC, Codec: media.CodecAV1, NoFallback: true},
		}, nil)
		_, err := pushUntilError(p, src)
		var refused *RefusedError
		require.ErrorAs(t, err, &refused)
		assert.Equal(t, 1, refused.Rung)
		assert.Zero(t, p.Stats().BFramesCapped)
	})
	t.Run("capped, then fell back", func(t *testing.T) {
		// The device refuses the B-frames, then has no session left.
		fakeNVENC(t, func(o opening) ([]string, error) {
			if lines, err := noHEVCB(o); err != nil {
				return lines, err
			}
			return []string{lineNoMemory}, errors.New("no session left")
		})
		w := recordWarnings(t)
		p := newPipeline(t, []Rung{{Height: 180, BitrateKbps: 300, Encoder: EncoderNVENC, Codec: media.CodecH265}}, nil)
		outs := run(t, p, src)
		assert.Zero(t, p.Stats().BFramesCapped)
		assert.Equal(t, uint64(1), p.Stats().EncoderFallbacks)
		assert.Empty(t, w.matching("B-frames"))
		reordered := false
		for _, f := range rungFrames(outs, 0) {
			reordered = reordered || f.PTS > f.DTS
		}
		assert.True(t, reordered, "the software encoder keeps the rung's B-frames")
	})
}

// TestProbeNVENCExitCodes: what decides the exit status of -probe nvenc
// CODEC. The codec's encoder is tried once h264_nvenc opened, both at
// 256×144: unsupported (exit 4) only when its failed open logged "Codec not
// supported" and, of several GPUs, no other failure; any other failure,
// h264_nvenc's own included, is not (exit 3). A success gives the B-frames,
// asked at 3 (AV1: 0).
func TestProbeNVENCExitCodes(t *testing.T) {
	failFor := func(c media.Codec, b int, lines ...string) func(opening) ([]string, error) {
		return func(o opening) ([]string, error) {
			if o.codec == c && o.bframes >= b {
				return lines, errors.New("cannot open")
			}
			return nil, nil
		}
	}
	none := func(opening) ([]string, error) { return nil, nil }
	for _, tc := range []struct {
		name        string
		codec       media.Codec
		fail        func(opening) ([]string, error)
		maxB        int
		unsupported bool
		err         string // what the error starts with, "" for none
	}{
		{"av1 not supported", media.CodecAV1, failFor(media.CodecAV1, 0, lineNotSupported, lineNoDevice), 0, true, "transcode: probe nvenc av1: Codec not supported: "},
		{"av1 not supported by any of two", media.CodecAV1, failFor(media.CodecAV1, 0, lineNotSupported, lineNotSupported, lineNoDevice), 0, true, "transcode: probe nvenc av1: Codec not supported: "},
		{"av1 not supported by one, another fails", media.CodecAV1, failFor(media.CodecAV1, 0, lineNotSupported, lineNoMemory, lineNoDevice), 0, false, "transcode: probe nvenc av1: cannot open"},
		{"av1 one fails, not supported by another", media.CodecAV1, failFor(media.CodecAV1, 0, lineNoMemory, lineNotSupported, lineNoDevice), 0, false, "transcode: probe nvenc av1: cannot open"},
		{"av1 no device", media.CodecAV1, failFor(media.CodecAV1, 0, lineNoDevice), 0, false, "transcode: probe nvenc av1: cannot open"},
		{"h265 size", media.CodecH265, failFor(media.CodecH265, 0, "Provided device doesn't support required NVENC features"), 0, false, "transcode: probe nvenc h265: cannot open"},
		{"h264 fails for av1", media.CodecAV1, failFor(media.CodecH264, 0, lineNotSupported), 0, false, "transcode: probe nvenc: cannot open"},
		{"h264 fails for h264", media.CodecH264, failFor(media.CodecH264, 0, lineNoDevice), 0, false, "transcode: probe nvenc: cannot open"},
		{"h264", media.CodecH264, none, 3, false, ""},
		{"h265", media.CodecH265, none, 3, false, ""},
		{"av1", media.CodecAV1, none, 0, false, ""},
		{"h265 capped", media.CodecH265, failFor(media.CodecH265, 1, lineB3Max0), 0, false, ""},
		{"h265 capped at 2", media.CodecH265, failFor(media.CodecH265, 3, lineB3Max2), 2, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := fakeNVENC(t, tc.fail)
			w := recordWarnings(t)
			maxB, unsupported, err := ProbeNVENCCodec(tc.codec)
			if tc.err == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.err)
			}
			assert.Equal(t, tc.maxB, maxB)
			assert.Equal(t, tc.unsupported, unsupported)
			require.NotEmpty(t, *calls)
			assert.Equal(t, opening{media.CodecH264, 0, 256, 144}, (*calls)[0], "h264_nvenc first, as -probe nvenc opens it")
			for _, o := range *calls {
				assert.Equal(t, [2]int{256, 144}, [2]int{o.w, o.h})
			}
			assert.Empty(t, w.matching("B-frames"), "a probe has no rung to name")
		})
	}
}

// TestNVENCCodecOptions: each codec's NVENC options: HEVC's are H.264's
// with its own profile, AV1 has no profile and no access unit delimiters.
// Every one is known to the encoder of the pinned build.
func TestNVENCCodecOptions(t *testing.T) {
	h264 := nvencOptions(Rung{Codec: media.CodecH264, Preset: "p4"})
	with := func(profile string) [][2]string {
		out := make([][2]string, 0, len(h264))
		for _, o := range h264 {
			if o[0] == "profile" {
				o[1] = profile
			}
			out = append(out, o)
		}
		return out
	}
	assert.Equal(t, with("main"), nvencOptions(Rung{Codec: media.CodecH265, Preset: "p4"}))
	assert.Equal(t, append(with("main10"), [2]string{"level", "5.1"}),
		nvencOptions(Rung{Codec: media.CodecH265, Preset: "p4", Profile: "main10", Level: "5.1"}))
	assert.Equal(t, [][2]string{
		{"preset", "p5"},
		{"tune", "hq"},
		{"rc", "vbr"},
		{"forced-idr", "1"},
		{"no-scenecut", "1"},
		{"rc-lookahead", "0"},
		{"strict_gop", "1"},
		{"delay", "0"},
		{"b_ref_mode", "disabled"},
	}, nvencOptions(Rung{Codec: media.CodecAV1, Preset: "p5", Profile: "main"}))

	for _, r := range []Rung{
		{Codec: media.CodecH264, Preset: "p4", Level: "4.1"},
		{Codec: media.CodecH265, Preset: "p4", Profile: "main10", Level: "4.1"},
		{Codec: media.CodecAV1, Preset: "p4"},
	} {
		codec := astiav.FindEncoderByName(nvencLib(r.Codec))
		require.NotNil(t, codec, "%s", r.Codec)
		cc := astiav.AllocCodecContext(codec)
		require.NotNil(t, cc)
		for _, o := range nvencOptions(r) {
			assert.NoError(t, cc.PrivateData().Options().Set(o[0], o[1], 0), "%s %s=%s", r.Codec, o[0], o[1])
		}
		cc.Free()
	}
}

// TestNVENCCodecFallsBack: an NVENC rung of each codec that cannot open
// (GPU 63 does not exist) is encoded by the codec's software encoder,
// counted once, and not counted as capped; with NoFallback the build is
// refused. No NVENC session is opened.
func TestNVENCCodecFallsBack(t *testing.T) {
	setGPU(t, 63)
	freshCaps(t)
	src := firstSeconds(source(t, "h264_aac.ts"), 2)
	srcVideo := ofKind(src, media.KindVideo)
	for _, tc := range []struct {
		name string
		rung Rung
		lib  string
	}{
		{"h264", Rung{Codec: media.CodecH264}, "libx264"},
		{"h265", Rung{Codec: media.CodecH265, Preset: "p7"}, "libx265"},
		{"h265 main10", Rung{Codec: media.CodecH265, Profile: "main10"}, "libx265"},
		{"av1", Rung{Codec: media.CodecAV1, Preset: "p1"}, "libsvtav1"},
	} {
		r := tc.rung
		r.Height, r.BitrateKbps, r.Encoder = 240, 600, EncoderNVENC
		t.Run(tc.name, func(t *testing.T) {
			w := recordWarnings(t)
			p := newPipeline(t, []Rung{r}, nil)
			v := rungFrames(run(t, p, src), 0)
			assert.Equal(t, uint64(1), p.Stats().EncoderFallbacks)
			assert.Zero(t, p.Stats().BFramesCapped)
			assert.Len(t, w.matching("nvenc open failed, using "+tc.lib), 1)
			require.NotEmpty(t, v)
			assert.Equal(t, r.Codec, v[0].Config.Codec)
			if r.Profile == "main10" {
				assert.Equal(t, uint8(10), h265SPS(t, v[0]).BitDepthLuma)
			}
			assert.Equal(t, keys(srcVideo), keys(v))
			assert.Equal(t, ptsSet(srcVideo), ptsSet(v))
			requireConforms(t, v)
		})
		t.Run(tc.name+" no_fallback", func(t *testing.T) {
			r := r
			r.NoFallback = true
			before := openRungs.Load()
			p := newPipeline(t, []Rung{r}, nil)
			_, err := pushUntilError(p, src)
			var refused *RefusedError
			require.ErrorAs(t, err, &refused)
			assert.Zero(t, refused.Rung)
			assert.Zero(t, p.Stats().EncoderFallbacks)
			assert.Zero(t, p.Stats().BFramesCapped)
			assert.Equal(t, before, openRungs.Load())
		})
	}

	// One warning for a build names every software encoder it uses.
	w := recordWarnings(t)
	p := newPipeline(t, []Rung{
		{Height: 120, BitrateKbps: 150, Encoder: EncoderNVENC},
		{Height: 120, BitrateKbps: 150, Encoder: EncoderNVENC, Codec: media.CodecH265},
		{Height: 180, BitrateKbps: 300, Encoder: EncoderNVENC},
	}, nil)
	run(t, p, src)
	assert.Equal(t, uint64(3), p.Stats().EncoderFallbacks)
	assert.Equal(t, []string{"transcode: nvenc open failed, using libx264, libx265"}, w.matching("nvenc open failed"))
}

// deviceMaxB returns the B-frames the GPU's NVENC encodes for codec, as the
// bundled ostranscoder's probe says (testpeer.NVENCCodec); it skips the test
// without the opt-in, before it looks for an ostranscoder, or where the GPU
// has no encoder of the codec.
func deviceMaxB(t *testing.T, codec string) int {
	t.Helper()
	if !testpeer.NVENCOptedIn() {
		t.Skip(testpeer.NVENCOptIn)
	}
	return testpeer.NVENCCodec(t, testpeer.OSTranscoder(t), codec)
}

// TestNVENCDeviceHEVC (opt-in): H.265 rungs of the default B-frames, Main
// and Main 10, stay on NVENC. On a GPU without HEVC B-frames each is capped
// to none and counted; on one with them neither is.
func TestNVENCDeviceHEVC(t *testing.T) {
	maxB := deviceMaxB(t, codecs.H265)
	// The maximum comes from a warning, which this package's TestMain
	// silences and the child's main does not.
	logTo(t)
	src := source(t, "h264_aac_640.ts")
	srcVideo := ofKind(src, media.KindVideo)
	for _, tc := range []struct {
		profile  string
		bitDepth uint8
	}{{"main", 8}, {"main10", 10}} {
		t.Run(tc.profile, func(t *testing.T) {
			freshCaps(t)
			w := recordWarnings(t)
			p := newPipeline(t, []Rung{{
				Height: 360, BitrateKbps: 1000, Encoder: EncoderNVENC, NoFallback: true,
				Codec: media.CodecH265, Profile: tc.profile,
			}}, nil)
			v := rungFrames(run(t, p, src), 0)
			st := p.Stats()
			assert.Zero(t, st.EncoderFallbacks)
			require.NotEmpty(t, v)
			cfg := v[0].Config
			require.Equal(t, media.CodecH265, cfg.Codec)
			assert.Equal(t, [2]int{640, 360}, [2]int{cfg.Width, cfg.Height})
			sps := h265SPS(t, v[0])
			assert.Equal(t, tc.bitDepth, sps.BitDepthLuma)
			assert.Equal(t, map[uint8]uint8{8: 1, 10: 2}[tc.bitDepth], sps.ProfileIDC, "Main or Main 10")
			assert.Equal(t, keys(srcVideo), keys(v))
			assert.Equal(t, ptsSet(srcVideo), ptsSet(v))
			requireNoParamSets(t, v)
			requireConforms(t, v)
			reordered := 0
			for _, f := range v {
				if f.PTS != f.DTS {
					reordered++
				}
			}
			if maxB < 2 {
				assert.Equal(t, uint64(1), st.BFramesCapped)
				assert.Len(t, w.matching("nvenc: h265: this GPU encodes at most "), 1)
			} else {
				assert.Zero(t, st.BFramesCapped)
			}
			if maxB == 0 {
				assert.Zero(t, reordered, "frames with DTS ≠ PTS")
			} else {
				assert.Positive(t, reordered)
			}
			t.Logf("max b-frames %d: %d frames, %d reordered, capped %d", maxB, len(v), reordered, st.BFramesCapped)
		})
	}
}

// TestNVENCDeviceKeyint (opt-in): with a keyframe interval, NVENC rungs key
// where the host forces them, at any rate, and otherwise only at twice the
// interval, as the software encoders do. The rungs have the most B-frames
// the GPU encodes, so that the shortest interval holds a run of them.
func TestNVENCDeviceKeyint(t *testing.T) {
	maxB264, maxB := deviceMaxB(t, codecs.H264), deviceMaxB(t, codecs.H265)
	logTo(t)
	rungs := []Rung{
		{Height: 240, BitrateKbps: 400, Encoder: EncoderNVENC, NoFallback: true, Codec: media.CodecH264, BFrames: maxB264},
		{Height: 240, BitrateKbps: 400, Encoder: EncoderNVENC, NoFallback: true, Codec: media.CodecH265, BFrames: -1},
	}
	if maxB > 0 {
		rungs[1].BFrames = maxB
	}
	for _, r := range rungs {
		t.Run(codecs.Name(r.Codec), func(t *testing.T) {
			requireOwnKeys(t, []Rung{r})
			requireOnlyForced(t, []Rung{r})
		})
	}
}

// TestNVENCDeviceHEVCSmall (opt-in): a side raised to H.265's minimum may
// still be below the GPU's own, which only its open tells. An H.265 rung
// clamped to 64×64 then falls back to libx265 (a GTX 1650's hevc_nvenc
// opens 66×64 and not 64×64) and is encoded all the same; on a GPU that
// opens it, it stays on NVENC.
func TestNVENCDeviceHEVCSmall(t *testing.T) {
	deviceMaxB(t, codecs.H265)
	logTo(t)
	freshCaps(t)
	src := source(t, "h264_aac.ts")
	rung := Rung{Width: 64, BitrateKbps: 100, Encoder: EncoderNVENC, Codec: media.CodecH265}

	// Whether the GPU opens the size, from the open's own error.
	r, err := resolveRung(rung)
	require.NoError(t, err)
	var cache media.ConfigCache
	e, refusal, err := openRung(0, r, pictureOf(t, 320, 240), astiav.NewRational(25, 1), &cache)
	require.NoError(t, err)
	e.release()
	var fallbacks uint64
	if refusal != nil {
		fallbacks = 1
		require.ErrorContains(t, refusal, "open hevc_nvenc 64x64: ")
		// It is the size that is refused: a larger picture opens.
		r.Width = 320
		e, nvErr, err := openRung(0, r, pictureOf(t, 320, 240), astiav.NewRational(25, 1), &cache)
		require.NoError(t, err)
		e.release()
		require.NoError(t, nvErr)
	}
	t.Logf("hevc_nvenc at 64x64: %v", refusal)

	w := recordWarnings(t)
	p := newPipeline(t, []Rung{rung}, nil)
	v := rungFrames(run(t, p, src), 0)
	assert.Equal(t, fallbacks, p.Stats().EncoderFallbacks)
	assert.Len(t, w.matching("nvenc open failed, using libx265"), int(fallbacks))
	assert.Equal(t, []string{"transcode: rung 0: height 48 raised to 64, the h265 minimum"}, w.matching("raised to"))
	assert.Equal(t, ptsSet(ofKind(src, media.KindVideo)), ptsSet(v))
	assert.Equal(t, pictureInfo{64, 64, [2]int{1, 1}, astiav.PixelFormatYuv420P}, infoOf(t, v))
	for _, f := range v {
		require.Equal(t, media.CodecH265, f.Config.Codec)
	}
	requireConforms(t, v)
}

// TestNVENCDeviceAV1 (opt-in): an AV1 rung encodes on a GPU with AV1 NVENC,
// without a fallback; the test skips on one without.
func TestNVENCDeviceAV1(t *testing.T) {
	deviceMaxB(t, codecs.AV1)
	src := source(t, "h264_aac_640.ts")
	p := newPipeline(t, []Rung{{Height: 360, BitrateKbps: 1000, Encoder: EncoderNVENC, NoFallback: true, Codec: media.CodecAV1}}, nil)
	v := rungFrames(run(t, p, src), 0)
	assert.Zero(t, p.Stats().EncoderFallbacks)
	assert.Zero(t, p.Stats().BFramesCapped)
	require.NotEmpty(t, v)
	require.Equal(t, media.CodecAV1, v[0].Config.Codec)
	assert.Equal(t, keys(ofKind(src, media.KindVideo)), keys(v))
	requireNoParamSets(t, v)
	requireConforms(t, v)
}
