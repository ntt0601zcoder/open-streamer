package spec

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
)

// laddered is a stream with the ladder r, served over HLS only.
func laddered(r ...Rendition) Stream {
	return Stream{
		Name: "cam", Inputs: []Input{{URL: "udp://:5000"}},
		Transcode: &Transcode{Renditions: r}, Outputs: &Outputs{HLS: true},
	}
}

// rungWith is a valid 720p rendition, edited.
func rungWith(edit func(*Rendition)) Rendition {
	r := Rendition{Label: "a", Height: 720, BitrateKbps: 2000}
	if edit != nil {
		edit(&r)
	}
	return r
}

// TestValidateRenditionV4: every rule of a rendition's codec, size, rate,
// profile and level, with its exact text; "" is a valid rendition.
func TestValidateRenditionV4(t *testing.T) {
	const x264Presets = "ultrafast, superfast, veryfast, faster, fast, medium, slow, slower, veryslow, placebo"
	for _, c := range []struct {
		name string
		edit func(*Rendition)
		want string // after "transcode.renditions[0]"
	}{
		{"no new field", nil, ""},
		{"codec h264", func(r *Rendition) { r.Codec = "h264" }, ""},
		{"codec h265", func(r *Rendition) { r.Codec = "h265" }, ""},
		{"codec av1", func(r *Rendition) { r.Codec = "av1" }, ""},
		{"codec hevc", func(r *Rendition) { r.Codec = "hevc" }, `.codec: "hevc", want h264, h265 or av1`},

		{"h265 x265", func(r *Rendition) { r.Codec, r.Encoder = "h265", "x265" }, ""},
		{"h265 nvenc", func(r *Rendition) { r.Codec, r.Encoder, r.NoFallback = "h265", "nvenc", true }, ""},
		{"av1 svtav1", func(r *Rendition) { r.Codec, r.Encoder = "av1", "svtav1" }, ""},
		{"av1 nvenc", func(r *Rendition) { r.Codec, r.Encoder = "av1", "nvenc" }, ""},
		{"h265 x264", func(r *Rendition) { r.Codec, r.Encoder = "h265", "x264" }, `.encoder: "x264", want x265 or nvenc for h265`},
		{"h264 x265", func(r *Rendition) { r.Encoder = "x265" }, `.encoder: "x265", want x264 or nvenc for h264`},
		{"av1 x264", func(r *Rendition) { r.Codec, r.Encoder = "av1", "x264" }, `.encoder: "x264", want svtav1 or nvenc for av1`},
		{"no_fallback of x265", func(r *Rendition) { r.Codec, r.Encoder, r.NoFallback = "h265", "x265", true }, ".no_fallback: needs encoder nvenc"},

		{"preset x264", func(r *Rendition) { r.Preset = "ultrafast" }, ""},
		{"preset x265", func(r *Rendition) { r.Codec, r.Preset = "h265", "veryslow" }, ""},
		// v2.0.0 passed any preset on, and libx264 and libx265 run this one.
		{"preset placebo x264", func(r *Rendition) { r.Preset = "placebo" }, ""},
		{"preset placebo x265", func(r *Rendition) { r.Codec, r.Preset = "h265", "placebo" }, ""},
		{"preset svtav1", func(r *Rendition) { r.Codec, r.Preset = "av1", "0" }, ""},
		{"preset nvenc", func(r *Rendition) { r.Encoder, r.Preset = "nvenc", "p7" }, ""},
		{"preset turbo", func(r *Rendition) { r.Preset = "turbo" }, `.preset: "turbo", want one of ` + x264Presets + " for x264"},
		{"preset p4 of x265", func(r *Rendition) { r.Codec, r.Preset = "h265", "p4" }, `.preset: "p4", want one of ` + x264Presets + " for x265"},
		{"preset 14 of svtav1", func(r *Rendition) { r.Codec, r.Preset = "av1", "14" }, `.preset: "14", want 0 to 13 for svtav1`},
		{"preset fast of svtav1", func(r *Rendition) { r.Codec, r.Encoder, r.Preset = "av1", "svtav1", "fast" }, `.preset: "fast", want 0 to 13 for svtav1`},
		{"preset p8 of nvenc", func(r *Rendition) { r.Encoder, r.Preset = "nvenc", "p8" }, `.preset: "p8", want p1 to p7 for nvenc`},
		{"preset 10 of av1 nvenc", func(r *Rendition) { r.Codec, r.Encoder, r.Preset = "av1", "nvenc", "10" }, `.preset: "10", want p1 to p7 for nvenc`},

		{"profile baseline", func(r *Rendition) { r.Profile = "baseline" }, ""},
		{"profile main10", func(r *Rendition) { r.Codec, r.Profile = "h265", "main10" }, ""},
		{"profile main of av1", func(r *Rendition) { r.Codec, r.Profile = "av1", "main" }, ""},
		{"profile high of h265", func(r *Rendition) { r.Codec, r.Profile = "h265", "high" }, `.profile: "high", want main or main10 for h265`},
		{"profile main10 of h264", func(r *Rendition) { r.Profile = "main10" }, `.profile: "main10", want high, main or baseline for h264`},
		{"profile high of av1", func(r *Rendition) { r.Codec, r.Profile = "av1", "high" }, `.profile: "high", want main for av1`},

		{"level 5.2", func(r *Rendition) { r.Level = "5.2" }, ""},
		{"level 6.2 of h265", func(r *Rendition) { r.Codec, r.Level = "h265", "6.2" }, ""},
		{"level 4.3", func(r *Rendition) { r.Level = "4.3" }, `.level: "4.3", want one of 3.0, 3.1, 3.2, 4.0, 4.1, 4.2, 5.0, 5.1, 5.2 for h264`},
		{"level 4.2 of h265", func(r *Rendition) { r.Codec, r.Level = "h265", "4.2" }, `.level: "4.2", want one of 3.0, 3.1, 4.0, 4.1, 5.0, 5.1, 5.2, 6.0, 6.1, 6.2 for h265`},
		{"level of av1", func(r *Rendition) { r.Codec, r.Level = "av1", "4.0" }, ".level: av1 takes no level"},

		{"b_frames of h265", func(r *Rendition) { r.Codec, r.BFrames = "h265", new(3) }, ""},
		{"b_frames -1 of baseline", func(r *Rendition) { r.Profile, r.BFrames = "baseline", new(-1) }, ""},
		{"b_frames of baseline", func(r *Rendition) { r.Profile, r.BFrames = "baseline", new(1) }, ".b_frames: baseline has no B-frames; leave b_frames out or write 0"},
		{"b_frames 0 of baseline", func(r *Rendition) { r.Profile, r.BFrames = "baseline", new(0) }, ""},
		{"b_frames of av1", func(r *Rendition) { r.Codec, r.BFrames = "av1", new(2) }, ".b_frames: av1 has no B-frames; leave b_frames out or write 0"},
		{"b_frames -1 of av1", func(r *Rendition) { r.Codec, r.BFrames = "av1", new(-1) }, ""},
		{"b_frames 0 of av1", func(r *Rendition) { r.Codec, r.BFrames = "av1", new(0) }, ""},
		{"b_frames -1", func(r *Rendition) { r.BFrames = new(-1) }, ""},
		{"b_frames 0", func(r *Rendition) { r.BFrames = new(0) }, ""},
		{"b_frames 4", func(r *Rendition) { r.BFrames = new(4) }, ".b_frames: 4, want -1 to 3"},
		{"b_frames -2", func(r *Rendition) { r.BFrames = new(-2) }, ".b_frames: -2, want -1 to 3"},
		{"b_frames -2 of baseline", func(r *Rendition) { r.Profile, r.BFrames = "baseline", new(-2) }, ".b_frames: -2, want -1 to 3"},
		{"b_frames 99 of nvenc", func(r *Rendition) { r.Encoder, r.BFrames = "nvenc", new(99) }, ".b_frames: 99, want -1 to 3"},

		{"max_bitrate_kbps", func(r *Rendition) { r.MaxBitrateKbps = 3000 }, ""},
		{"max_bitrate_kbps -1", func(r *Rendition) { r.MaxBitrateKbps = -1 }, ".max_bitrate_kbps: -1, want 0 or more"},
		{"bitrate at av1's maximum", func(r *Rendition) { r.Codec, r.BitrateKbps = "av1", 100000 }, ""},
		{"bitrate above av1's maximum", func(r *Rendition) { r.Codec, r.BitrateKbps = "av1", 100001 }, ".bitrate_kbps: 100001, want at most 100000 for av1"},
		{"the same bitrate of h265", func(r *Rendition) { r.Codec, r.BitrateKbps = "h265", 100001 }, ""},

		{"width only", func(r *Rendition) { r.Width, r.Height = 1280, 0 }, ""},
		{"both sides", func(r *Rendition) { r.Width = 1280 }, ""},
		{"no side", func(r *Rendition) { r.Height = 0 }, ": set height, width or both"},
		{"the smallest h264", func(r *Rendition) { r.Width, r.Height = 2, 2 }, ""},
		{"the smallest h265", func(r *Rendition) { r.Codec, r.Width, r.Height = "h265", 64, 64 }, ""},
		{"the largest", func(r *Rendition) { r.Width, r.Height = 7680, 4320 }, ""},
		{"width 63 of h265", func(r *Rendition) { r.Codec, r.Width = "h265", 63 }, ".width: 63, want 0 or an even width from 64 to 7680"},
		{"width 62 of av1", func(r *Rendition) { r.Codec, r.Width = "av1", 62 }, ".width: 62, want 0 or an even width from 64 to 7680"},
		{"width 1 of h264", func(r *Rendition) { r.Width = 1 }, ".width: 1, want 0 or an even width from 2 to 7680"},
		{"width 7682", func(r *Rendition) { r.Width = 7682 }, ".width: 7682, want 0 or an even width from 2 to 7680"},
		{"width -2 alone", func(r *Rendition) { r.Width, r.Height = -2, 0 }, ".width: -2, want 0 or an even width from 2 to 7680"},
		{"height 62 of h265", func(r *Rendition) { r.Codec, r.Height = "h265", 62 }, ".height: 62, want 0 or an even height from 64 to 4320"},
		{"height 719", func(r *Rendition) { r.Height = 719 }, ".height: 719, want 0 or an even height from 2 to 4320"},
		{"height 4322", func(r *Rendition) { r.Height = 4322 }, ".height: 4322, want 0 or an even height from 2 to 4320"},

		{"resize pad", func(r *Rendition) { r.Width, r.ResizeMode = 1280, "pad" }, ""},
		{"resize crop", func(r *Rendition) { r.Width, r.ResizeMode = 1280, "crop" }, ""},
		{"resize stretch", func(r *Rendition) { r.Width, r.ResizeMode = 1280, "stretch" }, ""},
		{"resize fit", func(r *Rendition) { r.Width, r.ResizeMode = 1280, "fit" }, ""},
		{"resize without a width", func(r *Rendition) { r.ResizeMode = "crop" }, ".resize_mode: needs width and height"},
		{"resize without a height", func(r *Rendition) { r.Width, r.Height, r.ResizeMode = 1280, 0, "pad" }, ".resize_mode: needs width and height"},
		{"resize zoom", func(r *Rendition) { r.Width, r.ResizeMode = 1280, "zoom" }, `.resize_mode: "zoom", want pad, crop, stretch or fit`},

		{"framerate 25", func(r *Rendition) { r.Framerate = "25" }, ""},
		{"framerate 30000/1001", func(r *Rendition) { r.Framerate = "30000/1001" }, ""},
		{"framerate 0", func(r *Rendition) { r.Framerate = "0" }, `.framerate: "0", want a rate such as 25, 30000/1001 or 29.97, from 1 to 120`},
		{"framerate 25.5", func(r *Rendition) { r.Framerate = "25.5" }, `.framerate: "25.5", want a rate such as 25, 30000/1001 or 29.97, from 1 to 120`},
	} {
		err := laddered(rungWith(c.edit)).Validate()
		if c.want == "" {
			assert.NoError(t, err, c.name)
			continue
		}
		assert.EqualError(t, err, "spec: validate: transcode.renditions[0]"+c.want, c.name)
	}

	// A copy rendition takes none of the new fields.
	for name, edit := range map[string]func(*Rendition){
		"codec":       func(r *Rendition) { r.Codec = "h264" },
		"width":       func(r *Rendition) { r.Width = 1280 },
		"resize_mode": func(r *Rendition) { r.ResizeMode = "pad" },
		"framerate":   func(r *Rendition) { r.Framerate = "25" },
		"profile":     func(r *Rendition) { r.Profile = "high" },
		"level":       func(r *Rendition) { r.Level = "4.0" },
	} {
		r := Rendition{Label: "src", Copy: true}
		edit(&r)
		assert.EqualError(t, laddered(r).Validate(),
			"spec: validate: transcode.renditions[0]: a copy rendition sets nothing but its label", name)
	}

	// A long value is cut in the message.
	long := strings.Repeat("a", 300)
	for name, edit := range map[string]func(*Rendition){
		"codec":       func(r *Rendition) { r.Codec = long },
		"resize_mode": func(r *Rendition) { r.Width, r.ResizeMode = 1280, long },
		"framerate":   func(r *Rendition) { r.Framerate = long },
		"preset":      func(r *Rendition) { r.Preset = long },
		"profile":     func(r *Rendition) { r.Profile = long },
		"level":       func(r *Rendition) { r.Level = long },
	} {
		err := laddered(rungWith(edit)).Validate()
		if assert.Error(t, err, name) {
			assert.NotContains(t, err.Error(), long[:maxQuoted+1], name)
		}
	}
}

// TestValidateTableAccepted: every value of the codec table is valid, one
// axis at a time.
func TestValidateTableAccepted(t *testing.T) {
	for _, name := range []string{"", codecs.H264, codecs.H265, codecs.AV1} {
		c, ok := codecs.Of(name)
		require.True(t, ok)
		with := func(edit func(*Rendition)) error {
			return laddered(rungWith(func(r *Rendition) { r.Codec = name; edit(r) })).Validate()
		}
		for _, enc := range codecs.Encoders(c) {
			for _, p := range codecs.Presets(c, enc) {
				assert.NoError(t, with(func(r *Rendition) { r.Encoder, r.Preset = enc, p }), "%s %s %s", name, enc, p)
			}
		}
		for _, p := range codecs.Profiles(c) {
			assert.NoError(t, with(func(r *Rendition) { r.Profile = p }), "%s %s", name, p)
		}
		for _, l := range codecs.Levels(c) {
			assert.NoError(t, with(func(r *Rendition) { r.Level = l }), "%s %s", name, l)
		}
	}
}

// TestValidateVideoOptions: the transcode's fourth unit. What spans units,
// a copy rendition with an interval and options without a ladder, is a
// stream's rule, not a template's.
func TestValidateVideoOptions(t *testing.T) {
	src := Rendition{Label: "src", Copy: true}
	with := func(v VideoOptions, r ...Rendition) Stream {
		s := laddered(r...)
		s.Transcode.Video = &v
		return s
	}
	for _, d := range []string{"", "auto", "tff", "bff", "progressive"} {
		assert.NoError(t, with(VideoOptions{Deinterlace: d}, rungWith(nil)).Validate(), d)
		assert.NoError(t, with(VideoOptions{Deinterlace: d}, src, rungWith(nil)).Validate(), "%s with a copy rendition", d)
	}
	for _, sec := range []int{0, 1, 10} {
		assert.NoError(t, with(VideoOptions{KeyframeIntervalSec: sec}, rungWith(nil)).Validate(), "%d", sec)
	}
	for _, c := range []struct {
		name, want string
		s          Stream
	}{
		{"deinterlace yes", `transcode.video.deinterlace: "yes", want auto, tff, bff or progressive`, with(VideoOptions{Deinterlace: "yes"}, rungWith(nil))},
		{"interval 11", "transcode.video.keyframe_interval_sec: 11, want 0 to 10", with(VideoOptions{KeyframeIntervalSec: 11}, rungWith(nil))},
		{"interval -1", "transcode.video.keyframe_interval_sec: -1, want 0 to 10", with(VideoOptions{KeyframeIntervalSec: -1}, rungWith(nil))},
		{
			"interval and a copy", "transcode.video.keyframe_interval_sec: a copy rendition keeps the source's keyframes; remove the copy rendition or the interval",
			with(VideoOptions{KeyframeIntervalSec: 2}, rungWith(nil), src),
		},
		{"an interval, no ladder", "transcode.video: needs transcode.renditions", with(VideoOptions{KeyframeIntervalSec: 2})},
		{"deinterlace, no ladder", "transcode.video: needs transcode.renditions", with(VideoOptions{Deinterlace: "auto"})},
	} {
		if len(c.s.Transcode.Renditions) == 0 {
			c.s.Transcode.Audio = &Audio{Copy: true}
		}
		assert.EqualError(t, c.s.Validate(), "spec: validate: "+c.want, c.name)
	}

	// Off without a ladder is valid: nothing written, or progressive.
	assert.NoError(t, with(VideoOptions{}).Validate())
	assert.NoError(t, with(VideoOptions{Deinterlace: "progressive"}).Validate())

	// A template's video is judged alone: a stream may write the ladder, or
	// replace the one that holds the copy.
	tm := Template{Name: "t", Transcode: &Transcode{Video: &VideoOptions{Deinterlace: "auto", KeyframeIntervalSec: 2}}}
	require.NoError(t, tm.Validate())
	tm.Transcode.Renditions = []Rendition{src}
	require.NoError(t, tm.Validate())
	tm.Transcode.Video.Deinterlace = "yes"
	assert.EqualError(t, tm.Validate(), `spec: validate: transcode.video.deinterlace: "yes", want auto, tff, bff or progressive`)
}

// TestValidateCodecCarriage (Review Focus 10): a ladder that would send AV1
// to an output that cannot carry it is refused, naming the output and the
// codec; the HLS output, which carries it in its CMAF form, is not.
func TestValidateCodecCarriage(t *testing.T) {
	av1 := Rendition{Label: "av", Codec: "av1", Height: 720, BitrateKbps: 2000}
	h265 := Rendition{Label: "hevc", Codec: "h265", Height: 720, BitrateKbps: 2000}
	h264 := Rendition{Label: "avc", Height: 360, BitrateKbps: 800}
	with := func(o Outputs, r ...Rendition) Stream {
		s := laddered(r...)
		s.Outputs = &o
		return s
	}
	const ts = "spec: validate: transcode.renditions[1].codec: av1 cannot go out on outputs.%s, which is MPEG-TS; turn outputs.%s off, or encode h264 or h265"
	const rtsp = "spec: validate: transcode.renditions[1].codec: av1 cannot go out on outputs.rtsp, which has no AV1 payload here; turn outputs.rtsp off, or encode h264 or h265"
	for _, c := range []struct {
		name string
		out  Outputs
		want string
	}{
		{"httpts", Outputs{HLS: true, HTTPTS: true}, strings.ReplaceAll(ts, "%s", "httpts")},
		{"srt", Outputs{SRT: true}, strings.ReplaceAll(ts, "%s", "srt")},
		{"rtsp", Outputs{RTSP: true}, rtsp},
		{"rtsp and srt", Outputs{RTSP: true, SRT: true}, strings.ReplaceAll(ts, "%s", "srt")},
		{"all", Outputs{HLS: true, DASH: true, HTTPTS: true, RTMP: true, RTSP: true, SRT: true}, strings.ReplaceAll(ts, "%s", "httpts")},
	} {
		assert.EqualError(t, with(c.out, h264, av1).Validate(), c.want, c.name)
		assert.NoError(t, with(c.out, h264, h265).Validate(), "h265 and %s", c.name)
	}
	ok := with(Outputs{HLS: true, DASH: true, RTMP: true, Push: []Push{{URL: "rtmp://a/live/k"}}}, h264, av1)
	ok.DVR = &DVR{RetentionHours: 1}
	assert.NoError(t, ok.Validate(), "av1 with every output that carries it")

	// The rule spans two units: a template is not judged by it, the stream
	// that resolves to both is.
	tm := Template{Name: "t", Inputs: []Input{{URL: "udp://:5000"}}, Transcode: &Transcode{Renditions: []Rendition{h264, av1}}, Outputs: &Outputs{SRT: true}}
	require.NoError(t, tm.Validate())
	assert.EqualError(t, Resolve(Stream{Name: "cam"}, &tm).Validate(), strings.ReplaceAll(ts, "%s", "srt"))
	assert.NoError(t, Resolve(Stream{Name: "cam", Outputs: &Outputs{HLS: true}}, &tm).Validate())
}

// TestRefusingOutputs: which outputs refuse which codec, in Validate's
// order, and by the muxer's own rule for the two that are MPEG-TS.
func TestRefusingOutputs(t *testing.T) {
	all := Outputs{HLS: true, DASH: true, HTTPTS: true, RTMP: true, RTSP: true, SRT: true}
	assert.Equal(t, []string{"httpts", "srt", "rtsp"}, RefusingOutputs("av1", all))
	assert.Equal(t, []string{"rtsp"}, RefusingOutputs("av1", Outputs{RTSP: true, HLS: true}))
	assert.Empty(t, RefusingOutputs("av1", Outputs{HLS: true, DASH: true, RTMP: true}))
	for _, name := range []string{"", "h264", "h265", "vp9"} {
		assert.Empty(t, RefusingOutputs(name, all), name)
	}
	for _, c := range []media.Codec{media.CodecH264, media.CodecH265, media.CodecAV1} {
		refused := RefusingOutputs(codecs.Name(c), Outputs{HTTPTS: true, SRT: true})
		assert.Equal(t, !ts.Carries(c), len(refused) == 2, "%s", c)
	}
}

func TestParseFramerate(t *testing.T) {
	for _, c := range []struct {
		in       string
		num, den int
	}{
		{"", 0, 0},
		{"1", 1, 1},
		{"25", 25, 1},
		{"120", 120, 1},
		{"50/2", 50, 2},
		{"30000/1001", 30000, 1001},
		{"120000/1001", 120000, 1001},
		{"23.976", 24000, 1001},
		{"29.97", 30000, 1001},
		{"59.94", 60000, 1001},
	} {
		num, den, ok := ParseFramerate(c.in)
		assert.True(t, ok, "%q", c.in)
		assert.Equal(t, [2]int{c.num, c.den}, [2]int{num, den}, "%q", c.in)
	}
	for _, in := range []string{
		"0", "121", "1/0", "0/1", "1/2", "121/1", "240000/1001", "25.5", "25.0", "+25", "-25", "025", "25/01", " 25", "25 ", "25/",
		"/25", "25/1/1", "1e2", "0x19", "30000 / 1001", "1000000/10000", "99999999999999999999", "fps", "٢٥",
	} {
		num, den, ok := ParseFramerate(in)
		assert.False(t, ok, "%q", in)
		assert.Zero(t, num, "%q", in)
		assert.Zero(t, den, "%q", in)
	}
}

// TestDiffV4 (D9): a change of a rendition's new field, or of the video
// options, rebuilds the stream; writing a default of the codec table
// equals leaving it out.
func TestDiffV4(t *testing.T) {
	base := func(edit func(*Rendition)) Stream {
		return laddered(rungWith(edit), Rendition{Label: "b", Height: 360, BitrateKbps: 800})
	}
	video := func(v *VideoOptions) Stream {
		s := base(nil)
		s.Transcode.Video = v
		return s
	}
	check := func(name string, want Change, a, b Stream) {
		t.Helper()
		assert.Equal(t, want, Diff(a, b), name)
		assert.Equal(t, want, Diff(b, a), name+", reversed")
	}
	h265 := func(edit func(*Rendition)) func(*Rendition) {
		return func(r *Rendition) { r.Codec = "h265"; edit(r) }
	}
	av1 := func(edit func(*Rendition)) func(*Rendition) {
		return func(r *Rendition) { r.Codec = "av1"; edit(r) }
	}
	nvenc := func(edit func(*Rendition)) func(*Rendition) {
		return func(r *Rendition) { r.Encoder = "nvenc"; edit(r) }
	}
	none := func(*Rendition) {}
	for _, c := range []struct {
		name     string
		from, to func(*Rendition)
		want     Change
	}{
		{"codec h264", none, func(r *Rendition) { r.Codec = "h264" }, ChangeNone},
		{"encoder x264", none, func(r *Rendition) { r.Encoder = "x264" }, ChangeNone},
		{"encoder x265 of h265", h265(none), h265(func(r *Rendition) { r.Encoder = "x265" }), ChangeNone},
		{"encoder svtav1 of av1", av1(none), av1(func(r *Rendition) { r.Encoder = "svtav1" }), ChangeNone},
		{"profile high of h264", none, func(r *Rendition) { r.Profile = "high" }, ChangeNone},
		{"profile main of h265", h265(none), h265(func(r *Rendition) { r.Profile = "main" }), ChangeNone},
		{"profile main of av1", av1(none), av1(func(r *Rendition) { r.Profile = "main" }), ChangeNone},
		{"preset veryfast of x264", none, func(r *Rendition) { r.Preset = "veryfast" }, ChangeNone},
		{"preset veryfast of x265", h265(none), h265(func(r *Rendition) { r.Preset = "veryfast" }), ChangeNone},
		{"preset 10 of svtav1", av1(none), av1(func(r *Rendition) { r.Preset = "10" }), ChangeNone},
		{"preset p4 of nvenc", nvenc(none), nvenc(func(r *Rendition) { r.Preset = "p4" }), ChangeNone},
		{"preset p4 of h265 nvenc", h265(nvenc(none)), h265(nvenc(func(r *Rendition) { r.Preset = "p4" })), ChangeNone},
		{"resize pad", func(r *Rendition) { r.Width = 1280 }, func(r *Rendition) { r.Width, r.ResizeMode = 1280, "pad" }, ChangeNone},
		{"every default at once", none, func(r *Rendition) { r.Codec, r.Encoder, r.Profile, r.Preset = "h264", "x264", "high", "veryfast" }, ChangeNone},

		{"codec h265", none, func(r *Rendition) { r.Codec = "h265" }, ChangeRebuild},
		{"codec av1", none, func(r *Rendition) { r.Codec = "av1" }, ChangeRebuild},
		{"width", none, func(r *Rendition) { r.Width = 1280 }, ChangeRebuild},
		{"width for height", none, func(r *Rendition) { r.Width, r.Height = 1280, 0 }, ChangeRebuild},
		{"resize crop", func(r *Rendition) { r.Width = 1280 }, func(r *Rendition) { r.Width, r.ResizeMode = 1280, "crop" }, ChangeRebuild},
		{"framerate", none, func(r *Rendition) { r.Framerate = "25" }, ChangeRebuild},
		{"profile main of h264", none, func(r *Rendition) { r.Profile = "main" }, ChangeRebuild},
		{"profile main10", h265(none), h265(func(r *Rendition) { r.Profile = "main10" }), ChangeRebuild},
		{"level", none, func(r *Rendition) { r.Level = "4.0" }, ChangeRebuild},
		{"encoder nvenc", none, nvenc(none), ChangeRebuild},
		{"preset fast", none, func(r *Rendition) { r.Preset = "fast" }, ChangeRebuild},
		{"preset p5", nvenc(none), nvenc(func(r *Rendition) { r.Preset = "p5" }), ChangeRebuild},
		{"preset 8 of svtav1", av1(none), av1(func(r *Rendition) { r.Preset = "8" }), ChangeRebuild},
	} {
		a, b := base(c.from), base(c.to)
		require.NoError(t, a.Validate(), c.name)
		require.NoError(t, b.Validate(), c.name)
		check(c.name, c.want, a, b)
	}

	for name, v := range map[string]*VideoOptions{
		"video {}":                            {},
		"deinterlace progressive":             {Deinterlace: "progressive"},
		"keyframe_interval_sec 0":             {KeyframeIntervalSec: 0},
		"progressive and no interval written": {Deinterlace: "progressive", KeyframeIntervalSec: 0},
	} {
		check(name, ChangeNone, base(nil), video(v))
	}
	check("progressive beside an interval", ChangeNone,
		video(&VideoOptions{KeyframeIntervalSec: 2}), video(&VideoOptions{Deinterlace: "progressive", KeyframeIntervalSec: 2}))
	check("deinterlace auto", ChangeRebuild, base(nil), video(&VideoOptions{Deinterlace: "auto"}))
	check("auto to tff", ChangeRebuild, video(&VideoOptions{Deinterlace: "auto"}), video(&VideoOptions{Deinterlace: "tff"}))
	check("an interval", ChangeRebuild, base(nil), video(&VideoOptions{KeyframeIntervalSec: 2}))
	check("another interval", ChangeRebuild, video(&VideoOptions{KeyframeIntervalSec: 4}), video(&VideoOptions{KeyframeIntervalSec: 2}))

	both := video(&VideoOptions{Deinterlace: "auto"})
	both.Transcode.Watermark = &Watermark{Text: "x"}
	check("a watermark and the video options", ChangeRebuild, base(nil), both)
	mark := base(nil)
	mark.Transcode.Watermark = &Watermark{Text: "x"}
	check("a watermark alone", ChangeLive, base(nil), mark)

	// The ETag is of the document written, video included: a write that
	// changes only video is seen by every client that holds the old one.
	assert.NotEqual(t, video(&VideoOptions{Deinterlace: "auto"}).ETag(), video(&VideoOptions{Deinterlace: "tff"}).ETag())
	assert.NotEqual(t, base(nil).ETag(), video(&VideoOptions{KeyframeIntervalSec: 2}).ETag())

	// Diff changes neither argument.
	written := base(func(r *Rendition) { r.Codec, r.Encoder, r.Profile, r.Preset = "h264", "x264", "high", "veryfast" })
	written.Transcode.Video = &VideoOptions{Deinterlace: "progressive"}
	before := mustJSON(t, written)
	Diff(written, base(nil))
	assert.JSONEq(t, string(before), string(mustJSON(t, written)))
	// The document written is another document, whose ETag differs.
	assert.False(t, written.Same(base(nil)))
	assert.NotEqual(t, written.ETag(), base(nil).ETag())
}

// TestEncodeV4: every field of a rendition and of transcode.video survives
// both encodings, which write the shape a Transcode is copied into.
func TestEncodeV4(t *testing.T) {
	s := laddered(Rendition{
		Label: "a", Codec: "h265", Width: 1280, Height: 720, ResizeMode: "crop", Framerate: "30000/1001",
		BitrateKbps: 2000, MaxBitrateKbps: 2500, BFrames: new(1), Preset: "p5", Encoder: "nvenc", Profile: "main10", Level: "4.0",
		NoFallback: true,
	})
	s.Transcode.Audio = &Audio{BitrateKbps: 96, GainDB: -2.5}
	s.Transcode.Watermark = &Watermark{Text: "x", MarginXPct: new(0.0), MarginYPct: new(12.5)}
	s.Transcode.Video = &VideoOptions{Deinterlace: "auto", KeyframeIntervalSec: 2}
	// A field added later must be set here too.
	for _, v := range []any{s.Transcode.Renditions[0], *s.Transcode.Video, *s.Transcode} {
		for i, val := 0, reflect.ValueOf(v); i < val.NumField(); i++ {
			if name := val.Type().Field(i).Name; name != "Copy" {
				assert.False(t, val.Field(i).IsZero(), "%T.%s", v, name)
			}
		}
	}
	require.NoError(t, s.Validate())

	var back Stream
	require.NoError(t, json.Unmarshal(mustJSON(t, s), &back))
	assert.Equal(t, s, back, "JSON")
	text, err := yaml.Marshal(s)
	require.NoError(t, err)
	back = Stream{}
	require.NoError(t, yaml.Unmarshal(text, &back))
	assert.Equal(t, s, back, "YAML")
}

// TestResolveVideoUnit: transcode.video is a unit of its own beside the
// other three.
func TestResolveVideoUnit(t *testing.T) {
	tm := tmplFull()
	r := Resolve(Stream{Name: "cam"}, &tm)
	assert.Equal(t, tm.Transcode.Video, r.Transcode.Video, "a stream without video takes the template's")
	assert.NotSame(t, tm.Transcode.Video, r.Transcode.Video)

	for name, tr := range map[string]*Transcode{
		"video {}": {Video: &VideoOptions{}},
		"its own":  {Video: &VideoOptions{KeyframeIntervalSec: 4}},
	} {
		r = Resolve(Stream{Name: "cam", Transcode: tr}, &tm)
		assert.Equal(t, tr.Video, r.Transcode.Video, "%s: whole, nothing of the template's", name)
		assert.Equal(t, tm.Transcode.Renditions, r.Transcode.Renditions, name)
		assert.Equal(t, tm.Transcode.Audio, r.Transcode.Audio, name)
		assert.Equal(t, tm.Transcode.Watermark, r.Transcode.Watermark, name)
	}

	// The off value runs as no video options do.
	off, bare := Resolve(Stream{Name: "cam", Transcode: &Transcode{Video: &VideoOptions{}}}, &tm), tm
	bare.Transcode = clonePtr(tm.Transcode)
	bare.Transcode.Video = nil
	assert.Equal(t, ChangeNone, Diff(off, Resolve(Stream{Name: "cam"}, &bare)))
	assert.Equal(t, ChangeRebuild, Diff(off, Resolve(Stream{Name: "cam"}, &tm)))
}
