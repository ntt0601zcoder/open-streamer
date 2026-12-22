package spec

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// bframes is a stream with one rendition of codec whose b_frames are n, nil
// for a rendition that leaves them out.
func bframes(codec string, n *int) Stream {
	return laddered(Rendition{Label: "a", Codec: codec, Height: 720, BitrateKbps: 2000, BFrames: n})
}

// TestBFramesPresence: b_frames 0 is not b_frames left out, in both
// encodings, the ETag, Same, the copies, the masked view and a template.
func TestBFramesPresence(t *testing.T) {
	absent, none := bframes("", nil), bframes("", new(0))
	assert.NotContains(t, string(mustJSON(t, absent)), "b_frames")
	assert.Contains(t, string(mustJSON(t, none)), `"b_frames":0`)

	for name, s := range map[string]Stream{"absent": absent, "0": none, "-1": bframes("", new(-1))} {
		var back Stream
		require.NoError(t, json.Unmarshal(mustJSON(t, s), &back), name)
		assert.Equal(t, s, back, "%s: JSON", name)
		text, err := yaml.Marshal(s)
		require.NoError(t, err)
		back = Stream{}
		require.NoError(t, strictYAML(string(text), &back), name)
		assert.Equal(t, s, back, "%s: YAML", name)

		back, err = s.Redacted().Unmask(&s)
		require.NoError(t, err)
		assert.Equal(t, s, back, "%s: masked and written back", name)
		assert.Equal(t, s, s.Clone(), name)
		tm := Template{Name: "t", Transcode: s.Transcode}
		assert.Equal(t, s.Ladder(), Resolve(Stream{Name: "cam"}, &tm).Ladder(), "%s: through a template", name)
	}

	assert.False(t, absent.Same(none))
	assert.NotEqual(t, absent.ETag(), none.ETag())
	assert.Equal(t, none.ETag(), bframes("", new(0)).ETag(), "the tag is of the value, not of the pointer")
}

// TestDiffBFrames: 0 and -1 are both none, and the default written is the
// default left out.
func TestDiffBFrames(t *testing.T) {
	for _, c := range []struct {
		name, codec string
		a, b        *int
		want        Change
	}{
		{"0 and -1", "", new(0), new(-1), ChangeNone},
		{"absent and 2", "", nil, new(2), ChangeNone},
		{"absent and 0", "", nil, new(0), ChangeRebuild},
		{"absent and -1", "h265", nil, new(-1), ChangeRebuild},
		{"0 and 1", "", new(0), new(1), ChangeRebuild},
		{"av1: absent and 0", "av1", nil, new(0), ChangeNone},
		{"av1: absent and -1", "av1", nil, new(-1), ChangeNone},
	} {
		a, b := bframes(c.codec, c.a), bframes(c.codec, c.b)
		assert.Equal(t, c.want, Diff(a, b), c.name)
		assert.Equal(t, c.want, Diff(b, a), c.name+", reversed")
		assert.Equal(t, bframes(c.codec, c.a), a, "%s: the argument is unchanged", c.name)
	}
}

// TestValidateGain: a gain is -30 to 30 dB in tenths, beside copy too.
func TestValidateGain(t *testing.T) {
	check := func(a Audio) error {
		s := bframes("", nil)
		s.Transcode.Audio = &a
		return s.Validate()
	}
	for g, tenths := range map[float64]int{0: 0, 0.1: 1, -0.3: -3, 2.3: 23, 6: 60, -29.9: -299, 30: 300, -30: -300} {
		require.NoError(t, check(Audio{GainDB: g}), "%v", g)
		assert.Equal(t, tenths, Audio{GainDB: g}.GainTenths(), "%v", g)
	}
	require.NoError(t, check(Audio{Copy: true, GainDB: 6}), "beside copy it is taken, as bitrate_kbps is")
	for g, shown := range map[float64]string{30.1: "30.1", -31: "-31", 0.05: "0.05", 1e300: "1e+300", math.NaN(): "NaN", math.Inf(1): "+Inf"} {
		want := "spec: validate: transcode.audio.gain_db: " + shown + ", want -30 to 30 in steps of 0.1"
		require.EqualError(t, check(Audio{GainDB: g}), want)
		require.EqualError(t, check(Audio{Copy: true, GainDB: g}), want, "copy")
	}
	require.EqualError(t, Template{Name: "t", Transcode: &Transcode{Audio: &Audio{GainDB: 40}}}.Validate(),
		"spec: validate: transcode.audio.gain_db: 40, want -30 to 30 in steps of 0.1")
}

// TestDiffGain: a change of the gain alone, or with the other live parts,
// is live; with another audio key it is a rebuild.
func TestDiffGain(t *testing.T) {
	with := func(a *Audio) Stream {
		s := full()
		s.Transcode.Audio = a
		return s
	}
	for _, c := range []struct {
		name string
		a, b *Audio
		want Change
	}{
		{"changed", &Audio{BitrateKbps: 96, GainDB: 3}, &Audio{BitrateKbps: 96, GainDB: -3}, ChangeLive},
		{"set", &Audio{BitrateKbps: 96}, &Audio{BitrateKbps: 96, GainDB: 3}, ChangeLive},
		{"the only audio key, added", nil, &Audio{GainDB: 3}, ChangeLive},
		{"beside copy", &Audio{Copy: true}, &Audio{Copy: true, GainDB: 3}, ChangeLive},
		{"equal", &Audio{GainDB: 3}, &Audio{GainDB: 3}, ChangeNone},
		{"and the bitrate", &Audio{BitrateKbps: 96}, &Audio{BitrateKbps: 128, GainDB: 3}, ChangeRebuild},
		{"and copy", &Audio{Copy: true}, &Audio{GainDB: 3}, ChangeRebuild},
	} {
		assert.Equal(t, c.want, Diff(with(c.a), with(c.b)), c.name)
		assert.Equal(t, c.want, Diff(with(c.b), with(c.a)), c.name+", reversed")
	}
	a, b := with(&Audio{GainDB: 3}), with(&Audio{GainDB: 4})
	b.Transcode.Watermark.Text, b.Inputs[0].URL, b.Outputs.RTSP = "live", "udp://:7000", false
	assert.Equal(t, ChangeLive, Diff(a, b), "with the watermark, an input and an output")
	assert.InDelta(t, 3.0, a.AudioOf().GainDB, 0, "the argument is unchanged")
}

// TestValidateMargins: a margin is 0 to 100 percent of a side, 0 kept apart
// from none, and the centre takes none.
func TestValidateMargins(t *testing.T) {
	check := func(w Watermark) error {
		s := bframes("", nil)
		s.Transcode.Watermark = &w
		return s.Validate()
	}
	for _, pos := range []string{"", "tl", "tr", "bl", "br"} {
		require.NoError(t, check(Watermark{Text: "x", Position: pos, MarginXPct: new(0.0), MarginYPct: new(100.0)}), pos)
		require.NoError(t, check(Watermark{Image: "logo.png", Position: pos, MarginYPct: new(3.75)}), pos)
	}
	for _, c := range []struct {
		w    Watermark
		want string
	}{
		{Watermark{Text: "x", MarginXPct: new(-0.5)}, ".margin_x_pct: -0.5, want 0 to 100"},
		{Watermark{Text: "x", MarginYPct: new(100.1)}, ".margin_y_pct: 100.1, want 0 to 100"},
		{Watermark{Text: "x", MarginYPct: new(math.NaN())}, ".margin_y_pct: NaN, want 0 to 100"},
		{Watermark{Text: "x", Position: "c", MarginXPct: new(1.0)}, ".margin_x_pct: the centre takes no margin"},
		{Watermark{Image: "logo.png", Position: "c", MarginYPct: new(0.0)}, ".margin_y_pct: the centre takes no margin"},
		{Watermark{MarginXPct: new(1.0)}, ": set exactly one of text and image, or nothing"},
	} {
		require.EqualError(t, check(c.w), "spec: validate: transcode.watermark"+c.want)
	}

	absent, zero := bframes("", nil), bframes("", nil)
	absent.Transcode.Watermark = &Watermark{Text: "x"}
	zero.Transcode.Watermark = &Watermark{Text: "x", MarginXPct: new(0.0)}
	assert.Equal(t, ChangeLive, Diff(absent, zero))
	assert.NotEqual(t, absent.ETag(), zero.ETag())
	assert.Equal(t, 1, strings.Count(string(mustJSON(t, zero)), `"margin_x_pct":0`))
}
