//go:build libav

package native

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/asticode/go-astiav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/pkg/h26x"
)

// nvencOptIn is the reason a device test skips when neither OS_NVENC nor
// OS_REQUIRE_NVENC is "1": the same text as the e2e NVENC scenarios'
// (NVENCOptIn). This file does not import that package:
// scripts/test-ci-peers.sh picks its packages by the name in test files,
// and this one builds only with -tags libav.
const nvencOptIn = "NVENC tests are opt-in: set OS_NVENC=1 (make test-nvenc does)"

// nvencOrSkip skips the test unless OS_NVENC=1 or OS_REQUIRE_NVENC=1 (the
// probe opens an NVENC session, which an ordinary run on the GPU host must
// not do); opted in, it skips when no NVENC device can be opened, or fails
// when OS_REQUIRE_NVENC=1.
func nvencOrSkip(t *testing.T) {
	t.Helper()
	requireNVENC := os.Getenv("OS_REQUIRE_NVENC") == "1"
	if !requireNVENC && os.Getenv("OS_NVENC") != "1" {
		t.Skip(nvencOptIn)
	}
	if err := ProbeNVENC(); err != nil {
		if requireNVENC {
			t.Fatalf("OS_REQUIRE_NVENC=1 but no NVENC device: %v", err)
		}
		t.Skipf("no NVENC device: %v", err)
	}
}

// setGPU makes every NVENC open in the test ask for GPU n. The test must
// not be parallel.
func setGPU(t *testing.T, n int) {
	t.Helper()
	old := nvencGPU
	nvencGPU = n
	t.Cleanup(func() { nvencGPU = old })
}

// warnings records the slog warnings logged while the test runs. The test
// must not be parallel.
type warnings struct {
	mu   sync.Mutex
	msgs []string
}

func (w *warnings) Enabled(context.Context, slog.Level) bool { return true }

func (w *warnings) Handle(_ context.Context, r slog.Record) error {
	if r.Level == slog.LevelWarn {
		w.mu.Lock()
		w.msgs = append(w.msgs, r.Message)
		w.mu.Unlock()
	}
	return nil
}

func (w *warnings) WithAttrs([]slog.Attr) slog.Handler { return w }
func (w *warnings) WithGroup(string) slog.Handler      { return w }

// matching returns the recorded warnings that contain s.
func (w *warnings) matching(s string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, m := range w.msgs {
		if strings.Contains(m, s) {
			out = append(out, m)
		}
	}
	return out
}

func recordWarnings(t *testing.T) *warnings {
	t.Helper()
	w := &warnings{}
	old := slog.Default()
	slog.SetDefault(slog.New(w))
	t.Cleanup(func() { slog.SetDefault(old) })
	return w
}

// hasX264SEI reports whether the frame has a SEI NAL unit naming x264, as
// libx264 writes in its first keyframe.
func hasX264SEI(f media.Frame) bool {
	for _, n := range f.Data {
		if len(n) > 0 && n[0]&0x1f == 6 && bytes.Contains(n, []byte("x264")) {
			return true
		}
	}
	return false
}

// spsOf parses the first SPS of the frame's Config.
func spsOf(t *testing.T, f media.Frame) *h26x.SPS {
	t.Helper()
	require.NotNil(t, f.Config)
	require.NotEmpty(t, f.Config.SPS)
	sps, err := h26x.ParseSPS(h26x.H264, f.Config.SPS[0])
	require.NoError(t, err)
	return sps
}

func ptsSet(frames []media.Frame) []int64 {
	out := make([]int64, 0, len(frames))
	for _, f := range frames {
		out = append(out, f.PTS)
	}
	slices.Sort(out)
	return out
}

func TestResolveRungEncoder(t *testing.T) {
	cases := []struct {
		name    string
		in      Rung
		enc     string
		preset  string
		bframes int
		err     string
	}{
		{name: "empty is x264", in: Rung{}, enc: EncoderX264, preset: "veryfast", bframes: 2},
		{name: "x264 named", in: Rung{Encoder: "x264", Preset: "slow", BFrames: 3}, enc: EncoderX264, preset: "slow", bframes: 3},
		{name: "x264 no b-frames", in: Rung{BFrames: -1}, enc: EncoderX264, preset: "veryfast", bframes: 0},
		{name: "x264 unknown preset", in: Rung{Preset: "no-such-preset"}, err: `x264 preset "no-such-preset" is not one of ultrafast, superfast, veryfast, faster, fast, medium, slow, slower, veryslow`},
		{name: "x264 b-frames 4", in: Rung{BFrames: 4}, err: "b-frames 4 is outside [-1, 3]"},
		{name: "nvenc default preset", in: Rung{Encoder: "nvenc"}, enc: EncoderNVENC, preset: "p4", bframes: 2},
		{name: "nvenc p1", in: Rung{Encoder: "nvenc", Preset: "p1"}, enc: EncoderNVENC, preset: "p1", bframes: 2},
		{name: "nvenc p7", in: Rung{Encoder: "nvenc", Preset: "p7"}, enc: EncoderNVENC, preset: "p7", bframes: 2},
		{name: "nvenc x264 preset", in: Rung{Encoder: "nvenc", Preset: "veryfast"}, err: `nvenc preset "veryfast" is not p1 to p7`},
		{name: "nvenc p8", in: Rung{Encoder: "nvenc", Preset: "p8"}, err: `nvenc preset "p8" is not p1 to p7`},
		{name: "nvenc p0", in: Rung{Encoder: "nvenc", Preset: "p0"}, err: `nvenc preset "p0" is not p1 to p7`},
		{name: "nvenc no b-frames", in: Rung{Encoder: "nvenc", BFrames: -1}, enc: EncoderNVENC, preset: "p4", bframes: 0},
		{name: "nvenc b-frames 3", in: Rung{Encoder: "nvenc", BFrames: 3}, enc: EncoderNVENC, preset: "p4", bframes: 3},
		{name: "nvenc b-frames 4", in: Rung{Encoder: "nvenc", BFrames: 4}, err: "b-frames 4 is outside [-1, 3]"},
		{name: "qsv", in: Rung{Encoder: "qsv"}, err: `encoder "qsv" is not one of x264, nvenc for h264`},
		{name: "upper case", in: Rung{Encoder: "NVENC"}, err: `encoder "NVENC" is not one of x264, nvenc for h264`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.in
			in.Height, in.BitrateKbps = 240, 600
			r, err := resolveRung(in)
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, Rung{
				Height: 240, BitrateKbps: 600, MaxBitrateKbps: 600,
				BFrames: tc.bframes, Preset: tc.preset, Encoder: tc.enc, Codec: media.CodecH264,
			}, r)
		})
	}

	// The prefix New puts before the message.
	_, err := New([]Rung{{Height: 240, BitrateKbps: 600}, {Height: 240, BitrateKbps: 600, Encoder: "qsv"}}, nil)
	require.EqualError(t, err, `transcode: new pipeline: rung 1: encoder "qsv" is not one of x264, nvenc for h264`)
	_, err = NewWith(Config{Rungs: []Rung{{Height: 240, BitrateKbps: 600, Encoder: "nvenc", Preset: "slow"}}})
	require.EqualError(t, err, `transcode: new pipeline: rung 0: nvenc preset "slow" is not p1 to p7`)
}

func TestNVENCOptions(t *testing.T) {
	want := [][2]string{
		{"preset", "p4"},
		{"tune", "hq"},
		{"rc", "vbr"},
		{"profile", "high"},
		{"forced-idr", "1"},
		{"no-scenecut", "1"},
		{"rc-lookahead", "0"},
		{"strict_gop", "1"},
		{"delay", "0"},
		{"aud", "0"},
		{"b_ref_mode", "disabled"},
	}
	assert.Equal(t, want, nvencOptions(Rung{Preset: "p4"}))
	got := nvencOptions(Rung{Preset: "p7", BFrames: 3})
	assert.Equal(t, [2]string{"preset", "p7"}, got[0])
	assert.Equal(t, want[1:], got[1:])

	// A profile replaces high; a level follows the options of before.
	got = nvencOptions(Rung{Preset: "p4", Profile: "baseline", Level: "3.1"})
	assert.Equal(t, [2]string{"profile", "baseline"}, got[3])
	assert.Equal(t, append(slices.Clone(want[4:]), [2]string{"level", "3.1"}), got[4:])
	assert.Equal(t, want[:3], got[:3])
}

// TestNVENCFallback: an NVENC rung that cannot open (GPU 63 does not exist)
// is encoded by libx264, counted once per rung, with one warning per
// build. Runs with and without a device.
func TestNVENCFallback(t *testing.T) {
	setGPU(t, 63)
	src := source(t, "h264_aac.ts")
	srcKeys := keys(ofKind(src, media.KindVideo))

	t.Run("one rung", func(t *testing.T) {
		w := recordWarnings(t)
		p := newPipeline(t, []Rung{{Height: 240, BitrateKbps: 600, Encoder: EncoderNVENC}, {Height: 180, BitrateKbps: 300}}, nil)
		outs := run(t, p, src)
		assert.Equal(t, uint64(1), p.Stats().EncoderFallbacks)
		assert.Len(t, w.matching("nvenc open failed, using libx264"), 1)
		for i := range 2 {
			v := rungFrames(outs, i)
			require.NotEmpty(t, v, "rung %d", i)
			assert.Equal(t, srcKeys, keys(v), "rung %d keys", i)
			requireConforms(t, v)
		}
		v := rungFrames(outs, 0)
		k := slices.IndexFunc(v, func(f media.Frame) bool { return f.Key })
		require.GreaterOrEqual(t, k, 0)
		assert.True(t, hasX264SEI(v[k]), "rung 0's first keyframe has no x264 SEI")
		assert.Equal(t, [2]int{320, 240}, [2]int{v[0].Config.Width, v[0].Config.Height})
	})

	t.Run("two rungs", func(t *testing.T) {
		w := recordWarnings(t)
		p := newPipeline(t, []Rung{
			{Height: 240, BitrateKbps: 600, Encoder: EncoderNVENC},
			{Height: 180, BitrateKbps: 300, Encoder: EncoderNVENC, BFrames: -1},
		}, nil)
		outs := run(t, p, src)
		assert.Equal(t, uint64(2), p.Stats().EncoderFallbacks)
		assert.Len(t, w.matching("nvenc open failed, using libx264"), 1)
		for i := range 2 {
			v := rungFrames(outs, i)
			require.NotEmpty(t, v, "rung %d", i)
			assert.Equal(t, srcKeys, keys(v), "rung %d keys", i)
			assert.True(t, hasX264SEI(v[slices.IndexFunc(v, func(f media.Frame) bool { return f.Key })]), "rung %d", i)
		}
		// The fallback keeps the rung's B-frames: none on rung 1.
		for _, f := range rungFrames(outs, 1) {
			require.Equal(t, f.PTS, f.DTS)
		}
	})
}

// TestNVENCMissingEncoder: a libavcodec without h264_nvenc takes the same
// fallback, and the probe says so.
func TestNVENCMissingEncoder(t *testing.T) {
	old := nvencCodec
	nvencCodec = "no_such_nvenc"
	t.Cleanup(func() { nvencCodec = old })

	err := ProbeNVENC()
	require.ErrorContains(t, err, "no_such_nvenc not in libavcodec")
	p := newPipeline(t, []Rung{{Height: 120, BitrateKbps: 150, Encoder: EncoderNVENC}}, nil)
	v := rungFrames(run(t, p, source(t, "h264_aac.ts")), 0)
	require.NotEmpty(t, v)
	assert.Equal(t, uint64(1), p.Stats().EncoderFallbacks)
	assert.True(t, hasX264SEI(v[0]))
}

// TestNVENCFallbackFails: when the libx264 fallback of an NVENC rung cannot
// open either (both encoders missing from libavcodec), the build fails with
// libx264's error, nothing counts in EncoderFallbacks and the "using
// libx264" warning is not logged, for one rung and for two.
func TestNVENCFallbackFails(t *testing.T) {
	oldNV, oldX := nvencCodec, x264Codec
	t.Cleanup(func() { nvencCodec, x264Codec = oldNV, oldX })
	nvencCodec = "no_such_nvenc"
	src := source(t, "h264_aac.ts")
	for _, rungs := range [][]Rung{
		{{Height: 120, BitrateKbps: 150, Encoder: EncoderNVENC}},
		{{Height: 240, BitrateKbps: 600, Encoder: EncoderNVENC}, {Height: 120, BitrateKbps: 150, Encoder: EncoderNVENC}},
	} {
		t.Run(fmt.Sprintf("%d rungs", len(rungs)), func(t *testing.T) {
			w := recordWarnings(t)
			x264Codec = "no_such_x264"
			t.Cleanup(func() { x264Codec = oldX })
			p := newPipeline(t, rungs, nil)
			var err error
			for _, f := range src {
				if _, err = p.Push(f); err != nil {
					break
				}
			}
			require.ErrorContains(t, err, "no_such_x264 not in libavcodec")
			assert.Zero(t, p.Stats().EncoderFallbacks)
			assert.Empty(t, w.matching("nvenc open failed, using libx264"))
		})
	}
}

func TestNVENCRung(t *testing.T) {
	nvencOrSkip(t)
	src := source(t, "h264_aac.ts")
	srcVideo := ofKind(src, media.KindVideo)
	w := recordWarnings(t)
	p := newPipeline(t, []Rung{
		{Height: 240, BitrateKbps: 600, BFrames: -1, Encoder: EncoderNVENC},
		{Height: 120, BitrateKbps: 150, BFrames: -1, Encoder: EncoderNVENC},
	}, nil)
	outs := run(t, p, src)
	assert.Equal(t, uint64(0), p.Stats().EncoderFallbacks)
	assert.Empty(t, w.matching("nvenc open failed"))
	for i, dims := range [][2]int{{320, 240}, {160, 120}} {
		v := rungFrames(outs, i)
		require.NotEmpty(t, v, "rung %d", i)
		assert.Equal(t, dims, [2]int{v[0].Config.Width, v[0].Config.Height}, "rung %d", i)
		assert.Equal(t, keys(srcVideo), keys(v), "rung %d keys", i)
		assert.Equal(t, ptsSet(srcVideo), ptsSet(v), "rung %d PTS", i)
		for j, f := range v {
			require.False(t, hasX264SEI(f), "rung %d frame %d", i, j)
			require.Equal(t, f.PTS, f.DTS, "rung %d frame %d", i, j)
			require.Same(t, v[0].Config, f.Config, "rung %d frame %d", i, j)
		}
		requireConforms(t, v)
		sps := spsOf(t, v[0])
		assert.Equal(t, uint8(100), sps.ProfileIDC, "rung %d: High profile", i)
		r, assumed := h26x.ReorderOf(h26x.H264, sps)
		assert.Equal(t, 0, r, "rung %d reorder", i)
		assert.False(t, assumed, "rung %d reorder assumed", i)
		t.Logf("rung %d: %dx%d, %d frames, keys %v, reorder %d", i, dims[0], dims[1], len(v), keys(v), r)
	}
}

func TestNVENCBFrames(t *testing.T) {
	nvencOrSkip(t)
	src := source(t, "h264_aac.ts")
	srcVideo := ofKind(src, media.KindVideo)
	for _, bf := range []int{0, 3} {
		t.Run(map[int]string{0: "default 2", 3: "3"}[bf], func(t *testing.T) {
			p := newPipeline(t, []Rung{{Height: 240, BitrateKbps: 600, BFrames: bf, Encoder: EncoderNVENC}}, nil)
			v := rungFrames(run(t, p, src), 0)
			assert.Equal(t, uint64(0), p.Stats().EncoderFallbacks)
			require.NotEmpty(t, v)
			reordered := 0
			for j, f := range v {
				require.LessOrEqual(t, f.DTS, f.PTS, "frame %d", j)
				if j > 0 {
					require.Greater(t, f.DTS, v[j-1].DTS, "frame %d", j)
				}
				if f.PTS > f.DTS {
					reordered++
				}
			}
			assert.Positive(t, reordered, "no frame has PTS > DTS")
			assert.Equal(t, ptsSet(srcVideo), ptsSet(v))
			assert.Equal(t, keys(srcVideo), keys(v))
			requireConforms(t, v)
			sps := spsOf(t, v[0])
			r, assumed := h26x.ReorderOf(h26x.H264, sps)
			assert.Equal(t, 1, r, "reorder")
			assert.False(t, assumed, "reorder assumed")
			t.Logf("b-frames %d: %d frames, %d with PTS > DTS, SPS reorder %d", bf, len(v), reordered, r)
		})
	}
}

// TestNVENCProfileLevel: an NVENC rung's profile and level reach its SPS:
// main at 4.0 and baseline at 3.1, which has no B-frames.
func TestNVENCProfileLevel(t *testing.T) {
	nvencOrSkip(t)
	src := firstSeconds(source(t, "h264_aac.ts"), 2)
	p := newPipeline(t, []Rung{
		{Height: 240, BitrateKbps: 600, Encoder: EncoderNVENC, Profile: "main", Level: "4.0"},
		{Height: 120, BitrateKbps: 150, Encoder: EncoderNVENC, Profile: "baseline", Level: "3.1"},
	}, nil)
	outs := run(t, p, src)
	assert.Equal(t, uint64(0), p.Stats().EncoderFallbacks)
	for i, want := range [][2]uint8{{77, 40}, {66, 31}} {
		v := rungFrames(outs, i)
		require.NotEmpty(t, v, "rung %d", i)
		require.False(t, hasX264SEI(v[0]), "rung %d fell back", i)
		sps := spsOf(t, v[0])
		assert.Equal(t, want, [2]uint8{sps.ProfileIDC, sps.LevelIDC}, "rung %d profile and level", i)
	}
	for j, f := range rungFrames(outs, 1) {
		require.Equal(t, f.PTS, f.DTS, "baseline frame %d", j)
	}
}

// TestNVENCLevelRaised: h264_nvenc refuses a level too low for the
// picture ("Invalid Level"), so the child raises it: a 1080p50 NVENC rung
// at level 3.0 opens on NVENC, without a fallback, at level 4.2.
func TestNVENCLevelRaised(t *testing.T) {
	nvencOrSkip(t)
	r, err := resolveRung(Rung{Height: 1080, BitrateKbps: 4000, Encoder: EncoderNVENC, Level: "3.0"})
	require.NoError(t, err)
	v := encodeFew(t, r, pictureOf(t, 1920, 1080), astiav.NewRational(50, 1), 3)
	require.False(t, hasX264SEI(v[0]), "fell back")
	assert.Equal(t, uint8(42), spsOf(t, v[0]).LevelIDC)
}

func TestNVENCMixedLadder(t *testing.T) {
	nvencOrSkip(t)
	src := source(t, "h264_pyramid.ts")
	p := newPipeline(t, []Rung{
		{Height: 240, BitrateKbps: 600, Encoder: EncoderNVENC},
		{Height: 180, BitrateKbps: 300, BFrames: 2},
		{Height: 120, BitrateKbps: 150, Encoder: EncoderNVENC},
	}, &Audio{})
	outs := run(t, p, src)
	assert.Equal(t, uint64(0), p.Stats().EncoderFallbacks)
	srcKeys := keys(ofKind(src, media.KindVideo))
	for i := range 3 {
		v := rungFrames(outs, i)
		require.NotEmpty(t, v, "rung %d", i)
		assert.Equal(t, srcKeys, keys(v), "rung %d keys", i)
		assert.Equal(t, i == 1, hasX264SEI(v[0]), "rung %d x264 SEI", i)
		requireConforms(t, rendition(outs, i))
	}
}

func TestNVENCAcrossConfigChange(t *testing.T) {
	nvencOrSkip(t)
	src := source(t, "h264_aac_then_640.ts")
	p := newPipeline(t, []Rung{{Height: 180, BitrateKbps: 300, Encoder: EncoderNVENC}}, &Audio{})
	outs := run(t, p, src)
	assert.Equal(t, uint64(0), p.Stats().EncoderFallbacks)

	requireConforms(t, rendition(outs, 0))
	v := rungFrames(outs, 0)
	require.NotEmpty(t, v)
	changes := []int{}
	for i := 1; i < len(v); i++ {
		if v[i].Config != v[i-1].Config {
			changes = append(changes, i)
		}
	}
	require.Len(t, changes, 1, "config pointer changes")
	second := changes[0]
	assert.NotEqual(t, v[0].Epoch, v[second].Epoch, "the change is at the second build")
	assert.Equal(t, v[second-1].Epoch, v[0].Epoch)
	assert.True(t, v[second].Key)
	assert.Equal(t, [2]int{240, 180}, [2]int{v[0].Config.Width, v[0].Config.Height})
	assert.Equal(t, [2]int{320, 180}, [2]int{v[second].Config.Width, v[second].Config.Height})
	assert.Equal(t, keys(ofKind(src, media.KindVideo)), keys(v))
}

func TestProbeNVENC(t *testing.T) {
	err := ProbeNVENC()
	t.Logf("probe: %v", err)
	setGPU(t, 63)
	require.Error(t, ProbeNVENC())
}

// deviceOptInOrSkip skips a test where an NVENC device exists
// (/dev/nvidiactl) unless OS_NVENC or OS_REQUIRE_NVENC is "1"; without a
// device it runs. The same gate as cmd/ostranscoder's nvencProbeOrSkip and
// the NVENCOptedIn of the peer helpers: carry a change to one to all of
// them. (That package is not named in this file: scripts/test-ci-peers.sh
// picks the packages whose test files name it, and this one does not build
// in its untagged run.)
func deviceOptInOrSkip(t *testing.T) {
	t.Helper()
	_, err := os.Stat("/dev/nvidiactl")
	optedIn := os.Getenv("OS_NVENC") == "1" || os.Getenv("OS_REQUIRE_NVENC") == "1"
	if err == nil && !optedIn {
		t.Skip(nvencOptIn)
	}
}

// pushUntilError feeds frames until Push fails, and returns the outputs and
// that error.
func pushUntilError(p *Pipeline, frames []media.Frame) ([]Output, error) {
	var outs []Output
	for _, f := range frames {
		o, err := p.Push(f)
		outs = append(outs, o...)
		if err != nil {
			return outs, err
		}
	}
	return outs, nil
}

// TestNoFallbackRefuses: an NVENC rung with NoFallback whose encoder cannot
// open (GPU 99 does not exist) fails the build with a *RefusedError naming
// it; the rungs opened before it are released, nothing falls back and
// nothing is counted. On a GPU host this is the proof of the refusal
// (opt-in, as make test-nvenc runs it); GPU 99 never opens a session.
func TestNoFallbackRefuses(t *testing.T) {
	deviceOptInOrSkip(t)
	setGPU(t, 99)
	src := source(t, "h264_aac.ts")
	for _, tc := range []struct {
		name  string
		rungs []Rung
		rung  int
	}{
		{"first", []Rung{{Height: 240, BitrateKbps: 600, Encoder: EncoderNVENC, NoFallback: true}, {Height: 120, BitrateKbps: 150}}, 0},
		{"second", []Rung{{Height: 240, BitrateKbps: 600}, {Height: 120, BitrateKbps: 150, Encoder: EncoderNVENC, NoFallback: true}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := recordWarnings(t)
			before := openRungs.Load()
			p := newPipeline(t, tc.rungs, nil)
			outs, err := pushUntilError(p, src)
			var refused *RefusedError
			require.ErrorAs(t, err, &refused)
			assert.Equal(t, tc.rung, refused.Rung)
			require.Error(t, refused.Err)
			assert.ErrorContains(t, err, fmt.Sprintf("rung %d: nvenc could not be opened and no_fallback is set: ", tc.rung))
			assert.Empty(t, p.video.encs, "no rung is left open")
			assert.Equal(t, before, openRungs.Load(), "every rung opened for the build is released")
			assert.Zero(t, p.Stats().EncoderFallbacks)
			assert.Empty(t, w.matching("nvenc open failed, using libx264"))
			for _, o := range outs {
				assert.Negative(t, o.Rung, "a video frame came out of a refused build")
			}
		})
	}
}

// TestFallbackUnchanged: the same ladders without NoFallback build on
// libx264, and the fallback is counted as before.
func TestFallbackUnchanged(t *testing.T) {
	setGPU(t, 99)
	src := source(t, "h264_aac.ts")
	for _, rungs := range [][]Rung{
		{{Height: 240, BitrateKbps: 600, Encoder: EncoderNVENC}, {Height: 120, BitrateKbps: 150}},
		{{Height: 240, BitrateKbps: 600}, {Height: 120, BitrateKbps: 150, Encoder: EncoderNVENC}},
	} {
		before := openRungs.Load()
		p := newPipeline(t, rungs, nil)
		outs := push(t, p, src)
		assert.Equal(t, before+2, openRungs.Load())
		o, err := p.Flush()
		require.NoError(t, err)
		outs = append(outs, o...)
		assert.Equal(t, uint64(1), p.Stats().EncoderFallbacks)
		for i := range rungs {
			assert.NotEmpty(t, rungFrames(outs, i), "rung %d", i)
		}
		assert.Equal(t, before, openRungs.Load(), "the flush releases the build")
	}
}

func TestRefusedError(t *testing.T) {
	inner := errors.New("no device")
	e := &RefusedError{Rung: 2, Err: inner}
	assert.Equal(t, "rung 2: nvenc could not be opened and no_fallback is set: no device", e.Error())
	assert.ErrorIs(t, fmt.Errorf("wrapped: %w", e), inner)
}

// withOptions makes every encoder open in the test take edit's options
// instead of the ones built for it. The test must not be parallel.
func withOptions(t *testing.T, edit func(name string, opts [][2]string) [][2]string) {
	t.Helper()
	old := editOptions
	editOptions = edit
	t.Cleanup(func() { editOptions = old })
}

// appendParam returns opts with entry appended to the value of key.
func appendParam(opts [][2]string, key, entry string) [][2]string {
	out := slices.Clone(opts)
	for i, kv := range out {
		if kv[0] == key {
			out[i][1] = kv[1] + ":" + entry
		}
	}
	return out
}

// TestBadEncoderParamsFailOpen: an option an encoder would ignore fails
// the open, whichever way the encoder reports it: libx265 only warns about
// an x265-params entry (the log check), libsvtav1 fails on one with
// err_detect explode, libx265 refuses a level that does not exist
// (level-idc 9.9) itself, libx264 only warns about an x264-params entry
// (the log check) and leaves an unknown key in the dictionary (the
// leftover check). Each error names the rung and the encoder, holds
// no path, and leaves no encoder open.
func TestBadEncoderParamsFailOpen(t *testing.T) {
	logTo(t, astiav.LogLevelWarning)
	fr := pictureOf(t, 320, 240)
	fps := astiav.NewRational(25, 1)
	before := openRungs.Load()
	for _, tc := range []struct {
		name  string
		codec media.Codec
		edit  func(opts [][2]string) [][2]string
		want  string
	}{
		{
			"x265 unknown", media.CodecH265, func(o [][2]string) [][2]string { return appendParam(o, "x265-params", "bogus=1") },
			"video encoder: rung 3: libx265: option refused: Unknown option: bogus.",
		},
		{
			"x265 level", media.CodecH265, func(o [][2]string) [][2]string { return appendParam(o, "x265-params", "level-idc=9.9") },
			"video encoder: rung 3: open libx265 320x240: ",
		},
		{
			"svtav1 unknown", media.CodecAV1, func(o [][2]string) [][2]string { return appendParam(o, "svtav1-params", "bogus=1") },
			"video encoder: rung 3: libsvtav1: option refused: Error parsing option bogus: 1.",
		},
		{
			"x264 params", media.CodecH264, func(o [][2]string) [][2]string { return appendParam(o, "x264-params", "bogus=1") },
			"video encoder: rung 3: libx264: option refused: Error parsing option 'bogus = 1'.",
		},
		{
			"x264 key", media.CodecH264, func(o [][2]string) [][2]string { return append(slices.Clone(o), [2]string{"bogus", "1"}) },
			"video encoder: rung 3: libx264: option bogus not used",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withOptions(t, func(_ string, opts [][2]string) [][2]string { return tc.edit(opts) })
			r, err := resolveRung(Rung{Codec: tc.codec, Height: 240, BitrateKbps: 600})
			require.NoError(t, err)
			var cache media.ConfigCache
			_, _, err = openRung(3, r, fr, fps, &cache)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.NotContains(t, err.Error(), "/")
		})
	}
	assert.Equal(t, before, openRungs.Load(), "no encoder is left open")
}
