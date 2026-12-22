package stream

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/dvr"
	"github.com/ntt0601zcoder/open-streamer/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/transcode"
	"github.com/ntt0601zcoder/open-streamer/internal/transcode/picture"
)

// copyRung is a rendition that copies.
func copyRung(label string) spec.Rendition { return spec.Rendition{Label: label, Copy: true} }

// codecRung is an encoded rendition of codec.
func codecRung(label, codec string) spec.Rendition {
	return spec.Rendition{Label: label, Codec: codec, Height: 360, BitrateKbps: 800}
}

// rungSpec is camSpec with the given ladder and every output on that
// carries every codec.
func rungSpec(rs ...spec.Rendition) spec.Stream {
	sp := camSpec()
	sp.Transcode = &spec.Transcode{Renditions: rs}
	sp.Outputs = &spec.Outputs{HLS: true, DASH: true}
	return sp
}

// TestLadderOfV4: every key of a rendition and of transcode.video reaches
// the transcoder's options.
func TestLadderOfV4(t *testing.T) {
	sp := rungSpec(
		spec.Rendition{
			Label: "hevc", Codec: "h265", Width: 1280, Height: 720, ResizeMode: "crop", Framerate: "30000/1001",
			BitrateKbps: 2500, MaxBitrateKbps: 3000, BFrames: new(1), Preset: "fast", Encoder: "x265",
			Profile: "main10", Level: "4.1",
		},
		spec.Rendition{Label: "sd", Height: 360, BitrateKbps: 800},
		spec.Rendition{Label: "wide", Codec: "av1", Width: 640, Framerate: "25", BitrateKbps: 600, Encoder: "nvenc", NoFallback: true},
	)
	sp.Transcode.Video = &spec.VideoOptions{Deinterlace: "tff", KeyframeIntervalSec: 2}
	require.NoError(t, sp.Validate())
	env := served(Env{Transcoder: "/opt/ostranscoder"})
	require.NoError(t, Check(sp, env))
	opt, err := ladderOf(sp, env)
	require.NoError(t, err)
	assert.Equal(t, []transcode.Rendition{
		{Name: "cam_hevc", Video: transcode.Video{
			Codec: media.CodecH265, Width: 1280, Height: 720, Resize: "crop", FPSNum: 30000, FPSDen: 1001,
			BitrateKbps: 2500, MaxBitrateKbps: 3000, BFrames: 1, Preset: "fast", Encoder: transcode.EncoderX265,
			Profile: "main10", Level: "4.1",
		}},
		{Name: "cam_sd", Video: transcode.Video{Codec: media.CodecH264, Height: 360, BitrateKbps: 800}},
		{Name: "cam_wide", Video: transcode.Video{
			Codec: media.CodecAV1, Width: 640, FPSNum: 25, FPSDen: 1, BitrateKbps: 600,
			Encoder: transcode.EncoderNVENC, NoFallback: true,
		}},
	}, opt.Renditions)
	assert.Equal(t, "tff", opt.Deinterlace)
	assert.Equal(t, int64(180000), opt.KeyframeInterval)

	// b_frames: left out is the default, and 0 is none, as -1 is.
	for want, n := range map[int]*int{0: nil, 3: new(3)} {
		assert.Equal(t, want, bframesOf(spec.Rendition{BFrames: n}))
	}
	for _, n := range []int{0, -1} {
		assert.Equal(t, -1, bframesOf(spec.Rendition{BFrames: &n}))
	}

	// The audio with its gain, and a watermark with its margins.
	sp.Transcode.Audio = &spec.Audio{BitrateKbps: 96, GainDB: -2.3}
	sp.Transcode.Watermark = &spec.Watermark{Text: "x", MarginXPct: new(0.0), MarginYPct: new(7.5)}
	opt, err = ladderOf(sp, env)
	require.NoError(t, err)
	assert.Equal(t, transcode.Audio{BitrateKbps: 96, GainTenths: -23}, opt.Audio)
	assert.Equal(t, &picture.Watermark{Text: "x", MarginXPct: new(0.0), MarginYPct: new(7.5)}, opt.Watermark)

	// Without transcode.video, neither is set.
	sp.Transcode.Video = nil
	opt, err = ladderOf(sp, env)
	require.NoError(t, err)
	assert.Empty(t, opt.Deinterlace)
	assert.Zero(t, opt.KeyframeInterval)

	// What Validate refuses is refused here too, never taken as a default.
	sp.Transcode.Renditions[1].Codec = "vp9"
	_, err = ladderOf(sp, env)
	require.EqualError(t, err, `renditions[1]: unknown codec "vp9"`)
	sp.Transcode.Renditions[1].Codec = ""
	sp.Transcode.Renditions[1].Framerate = "0"
	_, err = ladderOf(sp, env)
	require.EqualError(t, err, `renditions[1]: unknown framerate "0"`)
}

// TestThumbnailerOfCopyLadder: the thumbnails of a ladder that encodes
// nothing come from a Thumbnailer, which gets the ladder's deinterlacer.
func TestThumbnailerOfCopyLadder(t *testing.T) {
	sp := rungSpec(spec.Rendition{Label: "src", Copy: true})
	sp.Transcode.Audio = &spec.Audio{Copy: true}
	sp.Transcode.Video = &spec.VideoOptions{Deinterlace: "auto"}
	sp.Thumbnail = &spec.Thumbnail{IntervalSec: 10, Height: 180}
	require.NoError(t, sp.Validate())
	env := served(Env{Transcoder: "/opt/ostranscoder"})
	require.NoError(t, Check(sp, env))
	require.False(t, encodes(sp))
	opt := thumbnailerOf(sp, env)
	assert.Equal(t, "auto", opt.Deinterlace)
	assert.Equal(t, picture.Thumbnail{IntervalSec: 10, Height: 180}, opt.Thumbnail)
	sp.Transcode.Video = nil
	assert.Empty(t, thumbnailerOf(sp, env).Deinterlace)
}

// ladderPacksOf returns the pack specs of sp's ladder, on hubs of their
// own.
func ladderPacksOf(t testing.TB, sp spec.Stream) []packSpec {
	t.Helper()
	require.NoError(t, sp.Validate())
	newHub := func() *hub.Hub {
		h := hub.New(hub.Options{})
		t.Cleanup(h.Close)
		return h
	}
	hubs := make([]*hub.Hub, len(sp.Ladder()))
	for i := range hubs {
		hubs[i] = newHub()
	}
	pres := newHub()
	packs := ladderPacks(sp, pres, hubs)
	require.Len(t, packs, len(hubs)+1)
	assert.Same(t, pres, packs[0].hub)
	assert.Equal(t, sp.Name, packs[0].name)
	assert.True(t, packs[0].abr)
	for i, r := range sp.Ladder() {
		assert.Same(t, hubs[i], packs[i+1].hub)
		assert.Equal(t, sp.Name+"_"+r.Label, packs[i+1].name)
		assert.False(t, packs[i+1].abr)
	}
	return packs
}

// packFlags returns one flag of every pack spec: the presentation's, then
// each rendition's.
func packFlags(packs []packSpec, flag func(packSpec) bool) []bool {
	out := make([]bool, len(packs))
	for i, ps := range packs {
		out[i] = flag(ps)
	}
	return out
}

// TestPackSpecsNoTS (D7): the packager of an AV1 rendition has no TS form,
// one of any other codec has, and the presentation has none only when every
// rung is AV1. A copy rung counts as carried.
func TestPackSpecsNoTS(t *testing.T) {
	for name, row := range map[string]struct {
		ladder []spec.Rendition
		want   []bool // the presentation, then each rendition
	}{
		"h264":         {[]spec.Rendition{codecRung("a", ""), codecRung("b", "h264")}, []bool{false, false, false}},
		"h265":         {[]spec.Rendition{codecRung("a", "h265")}, []bool{false, false}},
		"av1":          {[]spec.Rendition{codecRung("a", "av1"), codecRung("b", "av1")}, []bool{true, true, true}},
		"h264 and av1": {[]spec.Rendition{codecRung("a", ""), codecRung("b", "av1")}, []bool{false, false, true}},
		"copy and av1": {[]spec.Rendition{copyRung("src"), codecRung("b", "av1")}, []bool{false, false, true}},
	} {
		packs := ladderPacksOf(t, rungSpec(row.ladder...))
		assert.Equal(t, row.want, packFlags(packs, func(ps packSpec) bool { return ps.noTS }), name)
	}
}

// TestPackSpecsEncodedKeys (D7): the packager of an encoded rung is told
// that its keys start closed GOPs, a copy rung's is not, and the
// presentation's only when no rung copies. A stream without a ladder plays
// its source, so its packager never is.
func TestPackSpecsEncodedKeys(t *testing.T) {
	for name, row := range map[string]struct {
		ladder []spec.Rendition
		want   []bool
	}{
		"encoded":          {[]spec.Rendition{codecRung("a", "h265"), codecRung("b", "")}, []bool{true, true, true}},
		"copy and encoded": {[]spec.Rendition{copyRung("src"), codecRung("b", "h265")}, []bool{false, false, true}},
		"copy":             {[]spec.Rendition{copyRung("src")}, []bool{false, false}},
	} {
		packs := ladderPacksOf(t, rungSpec(row.ladder...))
		assert.Equal(t, row.want, packFlags(packs, func(ps packSpec) bool { return ps.encodedKeys }), name)
	}

	r := newRig(t)
	s := r.start(camSpec())
	waitRunning(t, s)
	require.Len(t, currentGen(s).packSpecs, 1)
	source := currentGen(s).packSpecs[0]
	assert.False(t, source.encodedKeys)
	assert.False(t, source.noTS)
	assert.Zero(t, source.maxDur)
}

// TestPackSpecsMaxDuration (D3): with a keyframe interval every packager
// waits for a key for the longer of 5 targets and the interval and 1 s;
// without one it keeps the packager's default.
func TestPackSpecsMaxDuration(t *testing.T) {
	for sec, want := range map[int]int64{0: 0, 1: 900000, 2: 900000, 9: 900000, 10: 990000} {
		sp := rungSpec(codecRung("a", ""), codecRung("b", "h265"))
		if sec > 0 {
			sp.Transcode.Video = &spec.VideoOptions{KeyframeIntervalSec: sec}
		}
		for _, ps := range ladderPacksOf(t, sp) {
			assert.Equal(t, want, ps.maxDur, "%d s, %s", sec, ps.name)
		}
	}
}

// TestPackOptions: what a pack spec says is what its packager is given.
func TestPackOptions(t *testing.T) {
	r := newRig(t)
	sp := camSpec()
	sp.AudioLanguage = spec.Lang("vi")
	s := r.start(sp)
	waitRunning(t, s)
	h := hub.New(hub.Options{})
	defer h.Close()
	sink := &dvr.Feed{}
	g := &generation{sink: sink}

	assert.Equal(t, live.Options{
		Target: packTarget, AudioLanguage: "vi", NoTS: true, EncodedKeys: true, MaxDuration: 990000,
	}, s.packOptions(g, packSpec{name: "cam_a", hub: h, noTS: true, encodedKeys: true, maxDur: 990000}))
	assert.Equal(t, live.Options{
		Target: packTarget, AudioLanguage: "vi", ABR: true, Logger: s.log, Sink: sink,
	}, s.packOptions(g, packSpec{name: "cam", hub: h, abr: true}))
}

// TestRecordingEncodedKeys: a recording that begins with its generation, so
// before the packager it is fed by runs, has that packager's EncodedKeys.
func TestRecordingEncodedKeys(t *testing.T) {
	for name, row := range map[string]struct {
		ladder []spec.Rendition
		want   bool
	}{
		"encoded": {[]spec.Rendition{codecRung("a", "h265")}, true},
		"copy":    {[]spec.Rendition{copyRung("src"), codecRung("a", "h265")}, false},
	} {
		t.Run(name, func(t *testing.T) {
			d := newTap(t)
			r := newRig(t)
			r.env.DVR = openLib(t, t.TempDir())
			r.tune = d.tune
			fakeChild(t, &r.env)
			sp := rungSpec(row.ladder...)
			sp.DVR = &spec.DVR{RetentionHours: 24}
			s := r.start(sp)
			waitRunning(t, s)
			require.Equal(t, 1, d.nSessions())
			sess, _ := d.session(0)
			labels := make([]string, 0, len(row.ladder))
			for _, rung := range row.ladder {
				labels = append(labels, rung.Label)
			}
			assert.Equal(t, dvr.Session{Target: packTarget, ABR: true, EncodedKeys: row.want, Labels: labels}, sess)
			assert.Equal(t, row.want, s.View().Packs["cam"].EncodedKeys())
		})
	}
}

// TestCheckMissingEncoder: once the transcoder has said which encoders it
// has, a rendition whose software encoder it lacks is refused, an nvenc
// one's fallback included; one that never falls back needs none. While that
// is unknown nothing is refused.
func TestCheckMissingEncoder(t *testing.T) {
	encoder := func(enc string, noFallback bool) spec.Rendition {
		r := codecRung("b", "h265")
		r.Encoder, r.NoFallback = enc, noFallback
		return r
	}
	old := []string{"libx264", "h264_nvenc"}
	for name, row := range map[string]struct {
		have []string
		r    spec.Rendition
		want string // the encoder named; "" passes
	}{
		"x265":                 {old, encoder("x265", false), "libx265"},
		"the default":          {old, encoder("", false), "libx265"},
		"nvenc":                {old, encoder("nvenc", false), "libx265"},
		"nvenc, no fallback":   {old, encoder("nvenc", true), ""},
		"av1":                  {old, codecRung("b", "av1"), "libsvtav1"},
		"h264":                 {old, codecRung("b", ""), ""},
		"copy":                 {old, copyRung("b"), ""},
		"it has it":            {[]string{"libx264", "libx265"}, encoder("", false), ""},
		"it has none":          {[]string{}, copyRung("b"), "libx264"},
		"unknown":              {nil, encoder("x265", false), ""},
		"unknown, an av1 rung": {nil, codecRung("b", "av1"), ""},
	} {
		sp := rungSpec(codecRung("a", ""), row.r)
		require.NoError(t, sp.Validate(), name)
		err := Check(sp, served(Env{Transcoder: "/opt/ostranscoder", Encoders: row.have}))
		if row.want == "" {
			require.NoError(t, err, name)
			continue
		}
		i := "1"
		if row.want == "libx264" {
			i = "0"
		}
		require.EqualError(t, err, "stream: check: transcode.renditions["+i+"].encoder: the transcoder has no "+row.want, name)
		assert.Error(t, errors.Unwrap(err), name)
	}
}

// TestRebuildOnRenditionChange (D9): an edit of any of the new keys tears
// the generation down and starts another, with a new transcoder; writing a
// default touches nothing.
func TestRebuildOnRenditionChange(t *testing.T) {
	r := newRig(t)
	fakeChild(t, &r.env)
	sp := rungSpec(codecRung("a", ""), codecRung("b", ""))
	s := r.start(sp)
	waitRunning(t, s)
	pid := func() int {
		t.Helper()
		var n int
		require.Eventually(t, func() bool {
			if st := s.Status().Transcoder; st != nil {
				n = st.PID
			}
			return n != 0
		}, waitFor, time.Millisecond, "no transcoder runs")
		return n
	}

	written := sp.Clone()
	written.Transcode.Renditions[1].Codec = "h264"
	before := pid()
	require.Equal(t, spec.ChangeNone, answer(t, s.Submit(written)))
	assert.Equal(t, uint64(1), s.View().Gen)
	assert.Equal(t, before, pid())

	gen := uint64(1)
	next := written
	for _, row := range []struct {
		name string
		edit func(*spec.Transcode)
	}{
		{"framerate", func(tr *spec.Transcode) { tr.Renditions[1].Framerate = "15" }},
		{"codec", func(tr *spec.Transcode) { tr.Renditions[1].Codec = "av1" }},
		{"width", func(tr *spec.Transcode) { tr.Renditions[1].Width = 640 }},
		{"video", func(tr *spec.Transcode) { tr.Video = &spec.VideoOptions{KeyframeIntervalSec: 2} }},
	} {
		before := pid()
		next = next.Clone()
		row.edit(next.Transcode)
		require.NoError(t, next.Validate(), row.name)
		require.NoError(t, Check(next, r.env), row.name)
		require.Equal(t, spec.ChangeRebuild, answer(t, s.Submit(next)), row.name)
		gen++
		assert.Equal(t, gen, s.View().Gen, row.name)
		waitRunning(t, s)
		assert.NotEqual(t, before, pid(), "%s: the transcoder was not replaced", row.name)
	}
	// The last edit's View: the AV1 rung has no TS form, the presentation
	// has the H.264 rung's.
	flags := packFlags(currentGen(s).packSpecs, func(ps packSpec) bool { return ps.noTS })
	assert.Equal(t, []bool{false, false, true}, flags)
}
