//go:build libav

package native

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/asticode/go-astiav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/av1"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/h26x"
)

// mergerHold is the ABR presentation merger's hold (2 s): a rung that
// trails the source by more makes the presentation wait at every barrier.
const mergerHold = 2 * media.ClockRate

// h265SPS parses the first SPS of an H.265 frame's Config.
func h265SPS(t *testing.T, f media.Frame) *h26x.SPS {
	t.Helper()
	require.NotNil(t, f.Config)
	require.Equal(t, media.CodecH265, f.Config.Codec)
	require.NotEmpty(t, f.Config.SPS)
	sps, err := h26x.ParseSPS(h26x.H265, f.Config.SPS[0])
	require.NoError(t, err)
	return sps
}

// seqHeader parses the sequence header of an AV1 frame's Config.
func seqHeader(t *testing.T, f media.Frame) av1.SequenceHeader {
	t.Helper()
	require.NotNil(t, f.Config)
	require.Equal(t, media.CodecAV1, f.Config.Codec)
	h, err := av1.ParseSequenceHeader(f.Config.SeqHeader)
	require.NoError(t, err)
	return h
}

// requireNoParamSets fails when a frame's Data holds what lives only in its
// Config: an H.264 SPS, PPS or AUD, an H.265 VPS, SPS, PPS or AUD, or an
// AV1 temporal delimiter or sequence header.
func requireNoParamSets(t *testing.T, frames []media.Frame) {
	t.Helper()
	for i, f := range frames {
		for _, n := range f.Data {
			require.NotEmpty(t, n, "frame %d", i)
			switch f.Config.Codec {
			case media.CodecH264:
				typ := n[0] & 0x1f
				require.NotContains(t, []byte{7, 8, 9}, typ, "frame %d: h264 nal %d", i, typ)
			case media.CodecH265:
				typ := (n[0] >> 1) & 0x3f
				require.NotContains(t, []byte{32, 33, 34, 35}, typ, "frame %d: h265 nal %d", i, typ)
			case media.CodecAV1:
				obus, err := av1.Split(n)
				require.NoError(t, err, "frame %d", i)
				require.Len(t, obus, 1, "frame %d: one OBU per element", i)
				typ := obus[0].Type
				require.NotContains(t, []uint8{av1.OBUTemporalDelimiter, av1.OBUSequenceHeader}, typ, "frame %d: av1 obu %d", i, typ)
			case media.CodecAAC:
				t.Fatalf("frame %d: audio", i)
			default:
				t.Fatalf("frame %d: codec %s", i, f.Config.Codec)
			}
		}
	}
}

// TestEncodersPerCodec: each software encoder encodes its codec at the
// rung's size: libx264, libx265 in Main and Main 10 (10-bit pictures), and
// libsvtav1. Every key is at a source key PTS, no output holds a parameter
// set, an AUD, a temporal delimiter or a sequence header, and the frames
// conform. A placebo rung encodes the source's first second alone: libx265
// takes over a minute for the whole of it under -race.
func TestEncodersPerCodec(t *testing.T) {
	whole := source(t, "h264_aac.ts")
	for _, tc := range []struct {
		name     string
		rung     Rung
		codec    media.Codec
		bitDepth uint8
	}{
		{"h264 x264", Rung{}, media.CodecH264, 8},
		{"h264 x264 placebo", Rung{Preset: "placebo"}, media.CodecH264, 8},
		{"h265 x265 main", Rung{Codec: media.CodecH265}, media.CodecH265, 8},
		{"h265 x265 placebo", Rung{Codec: media.CodecH265, Preset: "placebo"}, media.CodecH265, 8},
		{"h265 x265 main10", Rung{Codec: media.CodecH265, Profile: "main10"}, media.CodecH265, 10},
		{"av1 svtav1", Rung{Codec: media.CodecAV1}, media.CodecAV1, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := whole
			if tc.rung.Preset == "placebo" {
				src = firstSeconds(whole, 1)
			}
			srcVideo := ofKind(src, media.KindVideo)
			srcKeys := keys(srcVideo)
			require.NotEmpty(t, srcKeys)
			r := tc.rung
			r.Height, r.BitrateKbps = 240, 600
			p := newPipeline(t, []Rung{r}, nil)
			v := rungFrames(run(t, p, src), 0)
			require.NotEmpty(t, v)
			cfg := v[0].Config
			require.Equal(t, tc.codec, cfg.Codec)
			assert.Equal(t, [2]int{320, 240}, [2]int{cfg.Width, cfg.Height})
			for j, f := range v {
				require.Same(t, cfg, f.Config, "frame %d", j)
			}
			assert.Equal(t, ptsSet(srcVideo), ptsSet(v), "every picture is encoded once")
			for _, k := range keys(v) {
				assert.Contains(t, srcKeys, k, "key %d is not at a source key", k)
			}
			assert.Equal(t, srcKeys, keys(v), "every source key is a key")
			requireNoParamSets(t, v)
			requireConforms(t, v)
			switch tc.codec {
			case media.CodecH264:
				assert.Equal(t, uint8(8), spsOf(t, v[0]).BitDepthLuma)
			case media.CodecH265:
				sps := h265SPS(t, v[0])
				assert.Equal(t, tc.bitDepth, sps.BitDepthLuma)
				assert.Equal(t, map[uint8]uint8{8: 1, 10: 2}[tc.bitDepth], sps.ProfileIDC, "Main or Main 10")
			case media.CodecAV1:
				h := seqHeader(t, v[0])
				assert.Equal(t, uint8(8), h.BitDepth)
				assert.Equal(t, uint8(0), h.Profile, "Main")
			case media.CodecAAC:
				t.Fatal("audio")
			}
		})
	}
}

// TestAV1InBandHeaderMatchesConfig: the Config of an AV1 rung is the
// sequence header of its first key, and every key repeats it in band, where
// the pipeline strips it. libsvtav1's extradata holds another header (its
// sequence feature flags differ), so the Config cannot come from there.
func TestAV1InBandHeaderMatchesConfig(t *testing.T) {
	fr := pictureOf(t, 320, 240)
	r, err := resolveRung(Rung{Codec: media.CodecAV1, Height: 240, BitrateKbps: 600})
	require.NoError(t, err)
	var cache media.ConfigCache
	e, _, err := openRung(0, r, fr, astiav.NewRational(25, 1), &cache)
	require.NoError(t, err)
	defer e.release()
	var headers, frames [][]byte
	var cfgs []*media.TrackConfig
	read := func() {
		for e.cc.ReceivePacket(e.pkt) == nil {
			obus, err := av1.Split(e.pkt.Data())
			require.NoError(t, err)
			for _, o := range obus {
				if o.Type == av1.OBUSequenceHeader {
					headers = append(headers, o.Data)
				}
			}
			f, err := e.frame(0, 0)
			require.NoError(t, err)
			cfgs = append(cfgs, f.Config)
			frames = append(frames, f.Data...)
			e.pkt.Unref()
		}
	}
	for i := range 60 {
		pic := fillFrame(t, fr, int64(i)*3600)
		if i%25 == 0 {
			pic.SetPictureType(astiav.PictureTypeI)
		}
		require.NoError(t, e.cc.SendFrame(pic))
		read()
	}
	require.NoError(t, e.cc.SendFrame(nil))
	read()
	require.NotEmpty(t, cfgs)
	assert.Len(t, headers, 3, "one header per key: pictures 0, 25 and 50")
	for i, h := range headers {
		assert.True(t, bytes.Equal(cfgs[0].SeqHeader, h), "header %d differs from the Config's", i)
	}
	for i, c := range cfgs {
		require.Same(t, cfgs[0], c, "frame %d", i)
	}
	if extra := e.cc.ExtraData(); len(extra) > 0 {
		t.Logf("extradata % x (not used)", extra)
	}
	for i, d := range frames {
		obus, err := av1.Split(d)
		require.NoError(t, err)
		require.NotEqual(t, av1.OBUSequenceHeader, obus[0].Type, "element %d", i)
	}
}

// TestAV1ConfigNeedsHeader: a first AV1 packet without a sequence header
// gives no Config.
func TestAV1ConfigNeedsHeader(t *testing.T) {
	_, err := av1Config([]av1.OBU{{Type: av1.OBUTemporalDelimiter, Data: []byte{0x12, 0x00}}})
	require.EqualError(t, err, "av1 key has no sequence header")
}

// pictureOf returns a decoded-picture stand-in of w × h, yuv420p, square
// pixels, as openRung reads it.
func pictureOf(t *testing.T, w, h int) *astiav.Frame {
	t.Helper()
	fr := astiav.AllocFrame()
	t.Cleanup(fr.Free)
	fr.SetWidth(w)
	fr.SetHeight(h)
	fr.SetPixelFormat(astiav.PixelFormatYuv420P)
	fr.SetSampleAspectRatio(astiav.NewRational(1, 1))
	require.NoError(t, fr.AllocBuffer(0))
	require.NoError(t, fr.ImageFillBlack())
	return fr
}

// fillFrame returns a copy of fr at pts, in the encoder's format.
func fillFrame(t *testing.T, fr *astiav.Frame, pts int64) *astiav.Frame {
	t.Helper()
	c := astiav.AllocFrame()
	t.Cleanup(c.Free)
	require.NoError(t, c.Ref(fr))
	c.SetPts(pts)
	return c
}

// TestEveryProfileLevelPresetOpens: every software encoder opens with every
// profile, level and preset of internal/codecs, one axis at a time from its
// defaults, at 640×360 and 25 fps, and uses every option it is given.
func TestEveryProfileLevelPresetOpens(t *testing.T) {
	fr := pictureOf(t, 640, 360)
	fps := astiav.NewRational(25, 1)
	before := openRungs.Load()
	for _, c := range []media.Codec{media.CodecH264, media.CodecH265, media.CodecAV1} {
		enc := codecs.Software(c)
		var rows []Rung
		for _, p := range codecs.Profiles(c) {
			rows = append(rows, Rung{Profile: p})
		}
		for _, l := range codecs.Levels(c) {
			rows = append(rows, Rung{Level: l})
		}
		for _, p := range codecs.Presets(c, enc) {
			rows = append(rows, Rung{Preset: p})
		}
		want := len(codecs.Profiles(c)) + len(codecs.Levels(c)) + len(codecs.Presets(c, enc))
		require.Len(t, rows, want)
		for _, row := range rows {
			name := fmt.Sprintf("%s/profile=%s/level=%s/preset=%s", enc, row.Profile, row.Level, row.Preset)
			t.Run(name, func(t *testing.T) {
				row.Codec, row.Height, row.BitrateKbps = c, 360, 1000
				r, err := resolveRung(row)
				require.NoError(t, err)
				var cache media.ConfigCache
				e, nvErr, err := openRung(0, r, fr, fps, &cache)
				require.NoError(t, err)
				require.NoError(t, nvErr)
				assert.Equal(t, [2]int{640, 360}, [2]int{e.shape.geo.OutW, e.shape.geo.OutH})
				assert.Equal(t, pixelFormat(r.Codec, r.Encoder, r.Profile), e.shape.pix)
				e.release()
			})
		}
	}
	assert.Equal(t, before, openRungs.Load(), "every encoder is released")
}

// TestUnusedOptionFailsOpen: an option the encoder does not take fails its
// open, naming the rung, the encoder and the option. (openCodec frees the
// context on that path; nothing here can observe it.)
func TestUnusedOptionFailsOpen(t *testing.T) {
	codec := astiav.FindEncoderByName("libx264")
	require.NotNil(t, codec)
	cc := astiav.AllocCodecContext(codec)
	require.NotNil(t, cc)
	cc.SetWidth(320)
	cc.SetHeight(240)
	cc.SetPixelFormat(astiav.PixelFormatYuv420P)
	cc.SetTimeBase(timeBase)
	_, err := openCodec(cc, codec, [][2]string{{"preset", "veryfast"}, {"no-such-option", "1"}}, 2, "libx264", 320, 240)
	require.EqualError(t, err, "video encoder: rung 2: libx264: option no-such-option not used")
}

// TestLevelInBitstream: the level a rung asks for is the level its SPS
// carries: H.264 level_idc 31 for 3.1, H.265 general_level_idc 123 for 4.1.
func TestLevelInBitstream(t *testing.T) {
	src := firstSeconds(source(t, "h264_aac.ts"), 2)
	p := newPipeline(t, []Rung{
		{Height: 240, BitrateKbps: 600, Level: "3.1"},
		{Height: 240, BitrateKbps: 600, Codec: media.CodecH265, Level: "4.1"},
	}, nil)
	outs := run(t, p, src)
	h264 := rungFrames(outs, 0)
	require.NotEmpty(t, h264)
	assert.Equal(t, uint8(31), spsOf(t, h264[0]).LevelIDC)
	h265 := rungFrames(outs, 1)
	require.NotEmpty(t, h265)
	assert.Equal(t, uint8(123), h265SPS(t, h265[0]).LevelIDC)
}

// encodeFew opens r for pictures of fr at fps, encodes n of them, flushes
// and returns the rung's frames.
func encodeFew(t *testing.T, r Rung, fr *astiav.Frame, fps astiav.Rational, n int) []media.Frame {
	t.Helper()
	var cache media.ConfigCache
	e, nvErr, err := openRung(0, r, fr, fps, &cache)
	require.NoError(t, err)
	require.NoError(t, nvErr)
	defer e.release()
	var out []media.Frame
	step := int64(media.ClockRate) * int64(fps.Den()) / int64(fps.Num())
	for i := range n {
		pic := fillFrame(t, fr, int64(i)*step)
		if i == 0 {
			pic.SetPictureType(astiav.PictureTypeI)
		}
		o, err := e.encode(pic, int64(i)*step, i == 0, 0, 0)
		require.NoError(t, err)
		for _, x := range o {
			out = append(out, x.F)
		}
	}
	o, err := e.flush(0, 0)
	require.NoError(t, err)
	for _, x := range o {
		out = append(out, x.F)
	}
	require.NotEmpty(t, out)
	return out
}

// TestLevelRaisedToFit: a level too low for the rung's picture size, rate,
// peak or buffer is raised to the lowest level that holds them, so libx265
// opens (it refuses a picture too large or too fast for its level) and
// keeps the rung's bitrate (it lowers one above its level's), and the
// stream signals the level it meets. With no level that holds them the
// encoder picks it. Each change is logged.
func TestLevelRaisedToFit(t *testing.T) {
	for _, tc := range []struct {
		name      string
		r         Rung
		w, h, fps int
		want      uint8 // level_idc, 0 for the encoder's choice
		log       string
	}{
		{
			"x265 720p at 3.0",
			Rung{Codec: media.CodecH265, Level: "3.0", BitrateKbps: 600},
			1280, 720, 25, 93,
			"transcode: rung 0: h265 level 3.0 raised to 3.1 for 1280x720 at 25/1 fps, a 600 kbps peak and a 1200 kbit buffer",
		},
		{
			"x265 1080p60 at 4.0",
			Rung{Codec: media.CodecH265, Level: "4.0", BitrateKbps: 4000},
			1920, 1080, 60, 123,
			"transcode: rung 0: h265 level 4.0 raised to 4.1 for 1920x1080 at 60/1 fps, a 4000 kbps peak and a 8000 kbit buffer",
		},
		{
			"x265 9000 kbps at 3.0",
			Rung{Codec: media.CodecH265, Profile: "main10", Level: "3.0", BitrateKbps: 9000},
			640, 360, 25, 123,
			"transcode: rung 0: h265 level 3.0 raised to 4.1 for 640x360 at 25/1 fps, a 9000 kbps peak and a 18000 kbit buffer",
		},
		{
			"x265 above 6.2",
			Rung{Codec: media.CodecH265, Level: "3.0", BitrateKbps: 300000},
			320, 240, 25, 0,
			"transcode: rung 0: h265 level 3.0 dropped, the encoder picks it: no level holds 320x240 at 25/1 fps, a 300000 kbps peak and a 600000 kbit buffer",
		},
		{
			"x265 1024x540 at 3.0, padded to 544",
			Rung{Codec: media.CodecH265, Level: "3.0", BitrateKbps: 600},
			1024, 540, 25, 93,
			"transcode: rung 0: h265 level 3.0 raised to 3.1 for 1024x540 at 25/1 fps, a 600 kbps peak and a 1200 kbit buffer",
		},
		{
			"x265 960x540 at 32 fps at 3.0, padded to 544",
			Rung{Codec: media.CodecH265, Level: "3.0", BitrateKbps: 600},
			960, 540, 32, 93,
			"transcode: rung 0: h265 level 3.0 raised to 3.1 for 960x540 at 32/1 fps, a 600 kbps peak and a 1200 kbit buffer",
		},
		{
			"x264 1080p50 at 3.0",
			Rung{Level: "3.0", BitrateKbps: 4000},
			1920, 1080, 50, 42,
			"transcode: rung 0: h264 level 3.0 raised to 4.2 for 1920x1080 at 50/1 fps, a 4000 kbps peak and a 8000 kbit buffer",
		},
		{"x264 fits", Rung{Level: "3.0", BitrateKbps: 600}, 640, 360, 25, 30, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			warns := recordWarnings(t)
			in := tc.r
			in.Height = tc.h
			r, err := resolveRung(in)
			require.NoError(t, err)
			v := encodeFew(t, r, pictureOf(t, tc.w, tc.h), astiav.NewRational(tc.fps, 1), 3)
			var level uint8
			if r.Codec == media.CodecH265 {
				level = h265SPS(t, v[0]).LevelIDC
			} else {
				level = spsOf(t, v[0]).LevelIDC
			}
			if tc.want != 0 {
				assert.Equal(t, tc.want, level)
			}
			t.Logf("level_idc %d", level)
			got := warns.matching("level")
			if tc.log == "" {
				assert.Empty(t, got)
			} else {
				assert.Equal(t, []string{tc.log}, got)
			}
		})
	}
}

// TestAV1DTSIsPTS: an AV1 rung's frames have DTS equal to PTS whatever DTS
// the encoder's packet carries: every temporal unit shows one frame, in
// order.
func TestAV1DTSIsPTS(t *testing.T) {
	fr := pictureOf(t, 320, 240)
	r, err := resolveRung(Rung{Codec: media.CodecAV1, Height: 240, BitrateKbps: 600})
	require.NoError(t, err)
	var cache media.ConfigCache
	e, _, err := openRung(0, r, fr, astiav.NewRational(25, 1), &cache)
	require.NoError(t, err)
	defer e.release()
	var n int
	read := func() {
		for e.cc.ReceivePacket(e.pkt) == nil {
			e.pkt.SetDts(e.pkt.Pts() - 7200)
			f, err := e.frame(0, 0)
			require.NoError(t, err)
			require.Equal(t, f.PTS, f.DTS, "frame %d", n)
			n++
			e.pkt.Unref()
		}
	}
	for i := range 30 {
		pic := fillFrame(t, fr, int64(i)*3600)
		if i == 0 {
			pic.SetPictureType(astiav.PictureTypeI)
		}
		require.NoError(t, e.cc.SendFrame(pic))
		read()
	}
	require.NoError(t, e.cc.SendFrame(nil))
	read()
	assert.Equal(t, 30, n)
}

// firstSeconds returns the frames of the source's first n seconds of PTS.
func firstSeconds(frames []media.Frame, n int64) []media.Frame {
	if len(frames) == 0 {
		return nil
	}
	end := frames[0].PTS + n*media.ClockRate
	var out []media.Frame
	for _, f := range frames {
		if f.PTS < end {
			out = append(out, f)
		}
	}
	return out
}

// TestEncoderTimestampsPerCodec: libx265 with 3 B-frames and libsvtav1 keep
// their output DTS rising, at most the PTS and within the rendition delay D
// of it; AV1 has DTS equal to PTS, and its PTS rise in output order.
func TestEncoderTimestampsPerCodec(t *testing.T) {
	src := source(t, "h264_aac.ts")
	for _, tc := range []struct {
		name string
		rung Rung
	}{
		{"h265 b-frames 3", Rung{Codec: media.CodecH265, BFrames: 3}},
		{"av1", Rung{Codec: media.CodecAV1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.rung
			r.Height, r.BitrateKbps = 240, 600
			p := newPipeline(t, []Rung{r}, nil)
			v := rungFrames(run(t, p, src), 0)
			require.NotEmpty(t, v)
			reordered := 0
			for j, f := range v {
				require.LessOrEqual(t, f.DTS, f.PTS, "frame %d", j)
				require.LessOrEqual(t, f.PTS-f.DTS, int64(renditionDelay), "frame %d", j)
				if j > 0 {
					require.Greater(t, f.DTS, v[j-1].DTS, "frame %d", j)
				}
				if f.PTS > f.DTS {
					reordered++
				}
				if r.Codec == media.CodecAV1 {
					require.Equal(t, f.PTS, f.DTS, "frame %d", j)
					if j > 0 {
						require.Greater(t, f.PTS, v[j-1].PTS, "frame %d", j)
					}
				}
			}
			if r.Codec == media.CodecH265 {
				assert.Positive(t, reordered, "no frame has PTS > DTS")
			}
		})
	}
}

// TestAV1LagWithinHold: an svtav1 rung at 25 fps gives each picture back
// less than the merger's 2 s hold after the picture went in, so the
// presentation does not wait at every barrier. Measured on the pinned
// build (SVT-AV1 4.2): 0.48 s with the low-delay structure, fed at once or
// at 25 fps alike; the random-access structure (hierarchical-levels 3, its
// lookahead raised to 17) trailed by 1.9 s fed at once and 1.2 s at
// 25 fps, so svtav1Params takes low delay.
func TestAV1LagWithinHold(t *testing.T) {
	src := ofKind(source(t, "h264_aac.ts"), media.KindVideo)
	p := newPipeline(t, []Rung{{Height: 240, BitrateKbps: 600, Codec: media.CodecAV1}}, nil)
	var (
		maxIn int64
		lag   int64
		outs  int
	)
	for _, f := range src {
		o, err := p.Push(f)
		require.NoError(t, err)
		maxIn = max(maxIn, f.PTS)
		for _, out := range o {
			if out.Rung == 0 {
				lag = max(lag, maxIn-out.F.PTS)
				outs++
			}
		}
	}
	require.Positive(t, outs, "no picture came out before the flush")
	t.Logf("av1 lag: %d ticks (%.2f s), %d of %d pictures out before the flush", lag, float64(lag)/media.ClockRate, outs, len(src))
	assert.Less(t, lag, int64(mergerHold))
	assert.Less(t, lag, int64(media.ClockRate), "low delay trails by about 12 pictures")
}

// TestAV1LevelNot31: a 1280×720 svtav1 rung's sequence header names a
// level, not 31 (unconstrained), which browsers' isTypeSupported refuses.
func TestAV1LevelNot31(t *testing.T) {
	src := firstSeconds(source(t, "h264_aac_640.ts"), 1)
	p := newPipeline(t, []Rung{{Height: 720, BitrateKbps: 2000, Codec: media.CodecAV1}}, nil)
	v := rungFrames(run(t, p, src), 0)
	require.NotEmpty(t, v)
	h := seqHeader(t, v[0])
	assert.Equal(t, [2]int{1280, 720}, [2]int{h.Width, h.Height})
	assert.Less(t, h.Level, uint8(31))
	t.Logf("av1 1280x720 at 25 fps: seq_level_idx %d", h.Level)
}

// TestBaselineHasNoBFrames: an H.264 baseline rung with BFrames 0 encodes
// in profile 66 with no reordering, and an AV1 rung with BFrames 0 opens
// with no B-frames.
func TestBaselineHasNoBFrames(t *testing.T) {
	src := firstSeconds(source(t, "h264_aac.ts"), 2)
	p := newPipeline(t, []Rung{{Height: 240, BitrateKbps: 600, Profile: "baseline"}}, nil)
	v := rungFrames(run(t, p, src), 0)
	require.NotEmpty(t, v)
	assert.Equal(t, uint8(66), spsOf(t, v[0]).ProfileIDC)
	for j, f := range v {
		require.Equal(t, f.PTS, f.DTS, "frame %d", j)
	}

	r, err := resolveRung(Rung{Codec: media.CodecAV1, Height: 240, BitrateKbps: 600})
	require.NoError(t, err)
	var cache media.ConfigCache
	e, _, err := openRung(0, r, pictureOf(t, 320, 240), astiav.NewRational(25, 1), &cache)
	require.NoError(t, err)
	defer e.release()
	assert.Zero(t, e.cc.MaxBFrames())
}

// TestAV1BufferFromTarget: an AV1 rung's VBV buffer is twice its target,
// whatever its peak: libsvtav1 turns the buffer into a duration at the
// target, which SVT-AV1 refuses outside [20, 10000] ms, and SVT-AV1 takes
// no peak in CBR mode.
func TestAV1BufferFromTarget(t *testing.T) {
	for _, peak := range []int{0, 9, 1000, 5000, 6000, 100000} {
		r, err := resolveRung(Rung{Codec: media.CodecAV1, Height: 240, BitrateKbps: 1000, MaxBitrateKbps: peak})
		require.NoError(t, err)
		var cache media.ConfigCache
		e, _, err := openRung(0, r, pictureOf(t, 320, 240), astiav.NewRational(25, 1), &cache)
		require.NoError(t, err, "peak %d", peak)
		assert.Equal(t, 2*1000*1000, e.cc.RateControlBufferSize(), "peak %d", peak)
		assert.Zero(t, e.cc.RateControlMaxRate(), "peak %d", peak)
		e.release()
	}
}

// TestOpenRungPixelFormats: the encoder's pixel format is yuv420p, or for
// H.265 main10 yuv420p10le with libx265 and p010le with NVENC, and the
// scaler converts to it.
func TestOpenRungPixelFormats(t *testing.T) {
	for _, tc := range []struct {
		codec   media.Codec
		enc     string
		profile string
		want    astiav.PixelFormat
	}{
		{media.CodecH264, EncoderX264, "", astiav.PixelFormatYuv420P},
		{media.CodecH264, EncoderNVENC, "main", astiav.PixelFormatYuv420P},
		{media.CodecH265, EncoderX265, "", astiav.PixelFormatYuv420P},
		{media.CodecH265, EncoderX265, "main", astiav.PixelFormatYuv420P},
		{media.CodecH265, EncoderX265, "main10", astiav.PixelFormatYuv420P10Le},
		{media.CodecH265, EncoderNVENC, "", astiav.PixelFormatYuv420P},
		{media.CodecH265, EncoderNVENC, "main10", astiav.PixelFormatP010Le},
		{media.CodecAV1, EncoderSVTAV1, "", astiav.PixelFormatYuv420P},
		{media.CodecAV1, EncoderNVENC, "", astiav.PixelFormatYuv420P},
	} {
		assert.Equal(t, tc.want, pixelFormat(tc.codec, tc.enc, tc.profile), "%s %s %s", tc.codec, tc.enc, tc.profile)
	}
}

// TestSoftwareOptions: each software encoder's options, in order.
func TestSoftwareOptions(t *testing.T) {
	const x265Base = "scenecut=0:keyint=600:min-keyint=1:open-gop=0:rc-lookahead=10:b-pyramid=0:" +
		"repeat-headers=1:aud=0:info=0:log-level=error"
	const x264Base = "scenecut=0:keyint=600:min-keyint=1:rc-lookahead=10:b-pyramid=none"
	for _, tc := range []struct {
		name string
		r    Rung
		want [][2]string
	}{
		{
			"x264 as before",
			Rung{Codec: media.CodecH264, Encoder: EncoderX264, Preset: "veryfast"},
			[][2]string{{"preset", "veryfast"}, {"x264-params", x264Base}, {"forced-idr", "1"}},
		},
		{
			"x264 profile and level",
			Rung{Codec: media.CodecH264, Encoder: EncoderX264, Preset: "fast", Profile: "main", Level: "3.1"},
			[][2]string{{"preset", "fast"}, {"x264-params", x264Base}, {"forced-idr", "1"}, {"profile", "main"}, {"level", "3.1"}},
		},
		{
			"x264 keyframe interval",
			Rung{Codec: media.CodecH264, Encoder: EncoderX264, Preset: "veryfast", gop: 100},
			[][2]string{{"preset", "veryfast"}, {"x264-params", strings.Replace(x264Base, "600", "100", 1)}, {"forced-idr", "1"}},
		},
		{
			"x265 defaults",
			Rung{Codec: media.CodecH265, Encoder: EncoderX265, Preset: "veryfast"},
			[][2]string{{"preset", "veryfast"}, {"forced-idr", "1"}, {"profile", "main"}, {"x265-params", x265Base}},
		},
		{
			"x265 main10 level",
			Rung{Codec: media.CodecH265, Encoder: EncoderX265, Preset: "slow", Profile: "main10", Level: "5.1"},
			[][2]string{{"preset", "slow"}, {"forced-idr", "1"}, {"profile", "main10"}, {"x265-params", x265Base + ":level-idc=5.1"}},
		},
		{
			"svtav1",
			Rung{Codec: media.CodecAV1, Encoder: EncoderSVTAV1, Preset: "10"},
			[][2]string{{"preset", "10"}, {"svtav1-params", "scd=0:irefresh-type=2:pred-struct=1:hierarchical-levels=2:rc=2"}, {"err_detect", "explode"}},
		},
	} {
		assert.Equal(t, tc.want, softwareOptions(tc.r), tc.name)
	}
}

// TestEncoders lists the libav encoders the build has among the six, in
// the codecs table's order: the pinned build has them all.
func TestEncoders(t *testing.T) {
	assert.Equal(t, []string{"libx264", "libx265", "libsvtav1", "h264_nvenc", "hevc_nvenc", "av1_nvenc"}, Encoders())
}
