package spec

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestDiff edits one base document (a ladder, a text watermark, 2 inputs,
// 2 pushes) and checks the class of the edit both ways.
func TestDiff(t *testing.T) {
	assert.Equal(t, ChangeNone, Diff(full(), full()), "equal")
	assert.Equal(t, ChangeNone, Diff(Stream{}, Stream{}), "zero")

	empty := full()
	empty.Inputs, empty.Layout, empty.Outputs.Push = []Input{}, []string{}, []Push{}
	empty.Transcode.Renditions = []Rendition{}
	none := full()
	none.Inputs, none.Layout, none.Outputs.Push = nil, nil, nil
	none.Transcode.Renditions = nil
	assert.Equal(t, ChangeNone, Diff(empty, none), "nil and empty slices are equal")
	assert.Equal(t, ChangeNone, Diff(none, empty))

	ladder := func() *Transcode {
		return &Transcode{
			Renditions: []Rendition{{Label: "480", Height: 480, BitrateKbps: 1200}},
			Watermark:  &Watermark{Text: "on air"},
		}
	}

	for _, c := range []struct {
		name string
		want Change
		from func(*Stream) // the base's own edit, if any
		edit func(*Stream)
	}{
		{"layout nil vs video, audio", ChangeNone, nil, func(s *Stream) { s.Layout = nil }},
		{"layout audio, video", ChangeRebuild, nil, func(s *Stream) { s.Layout = []string{"audio", "video"} }},

		{"outputs.hls", ChangeOutputs, nil, func(s *Stream) { s.Outputs.HLS = false }},
		{"one push added", ChangeOutputs, nil, func(s *Stream) { s.Outputs.Push = append(s.Outputs.Push, Push{URL: "rtmp://c/live/k"}) }},
		{"a push switched off", ChangeOutputs, nil, func(s *Stream) { s.Outputs.Push[0].Disabled = true }},
		{"a push named", ChangeOutputs, nil, func(s *Stream) { s.Outputs.Push[0].Name = "relay" }},
		{"a push reordered", ChangeOutputs, nil, func(s *Stream) {
			p := s.Outputs.Push
			p[0], p[1] = p[1], p[0]
		}},

		{"an input URL", ChangeLive, nil, func(s *Stream) { s.Inputs[1].URL = "udp://:5001" }},
		{"inputs reordered", ChangeLive, nil, func(s *Stream) {
			in := s.Inputs
			in[0], in[1] = in[1], in[0]
		}},
		{"an input added", ChangeLive, nil, func(s *Stream) { s.Inputs = append(s.Inputs, Input{URL: "udp://:6000"}) }},
		{"an input removed", ChangeLive, nil, func(s *Stream) { s.Inputs = s.Inputs[:1] }},
		{"watermark text", ChangeLive, nil, func(s *Stream) { s.Transcode.Watermark.Text = "live" }},
		{"watermark font", ChangeLive, nil, func(s *Stream) { s.Transcode.Watermark.Font = "noto-sans.ttf" }},
		{"watermark removed", ChangeLive, nil, func(s *Stream) { s.Transcode.Watermark = nil }},
		{"watermark added", ChangeLive, func(s *Stream) { s.Transcode.Watermark = nil }, func(s *Stream) {
			s.Transcode.Watermark = &Watermark{Image: "logo.png", Position: "tr"}
		}},
		{"inputs, watermark and outputs", ChangeLive, nil, func(s *Stream) {
			s.Inputs[0].URL = "udp://:7000"
			s.Transcode.Watermark.Position = "c"
			s.Outputs.RTSP = false
		}},

		{"inputs and layout", ChangeRebuild, nil, func(s *Stream) {
			s.Inputs[0].URL = "udp://:7000"
			s.Layout = []string{"video"}
		}},
		{"watermark and a rendition's bitrate", ChangeRebuild, nil, func(s *Stream) {
			s.Transcode.Watermark.Text = "live"
			s.Transcode.Renditions[1].BitrateKbps = 2500
		}},
		{"no_fallback", ChangeRebuild, nil, func(s *Stream) { s.Transcode.Renditions[2].NoFallback = true }},
		{"transcode removed", ChangeRebuild, nil, func(s *Stream) { s.Transcode = nil }},
		{"transcode added, with a watermark", ChangeRebuild, func(s *Stream) { s.Transcode = nil }, func(s *Stream) { s.Transcode = ladder() }},
		{"thumbnail", ChangeRebuild, nil, func(s *Stream) { s.Thumbnail.IntervalSec = 5 }},
		{"thumbnail removed", ChangeRebuild, nil, func(s *Stream) { s.Thumbnail = nil }},
		{"disabled", ChangeRebuild, nil, func(s *Stream) { s.Disabled = true }},
		{"name", ChangeRebuild, nil, func(s *Stream) { s.Name = "cam2" }},
		{"audio", ChangeRebuild, nil, func(s *Stream) { s.Transcode.Audio.Channels = 1 }},
	} {
		old := full()
		if c.from != nil {
			c.from(&old)
		}
		edited := old.clone()
		c.edit(&edited)
		assert.Equal(t, c.want, Diff(old, edited), c.name)
		assert.Equal(t, c.want, Diff(edited, old), c.name+", reversed")
	}

	// Diff does not change its arguments.
	a, b := full(), full()
	a.Layout = []string{}
	b.Inputs[0].URL = "udp://:7000"
	Diff(a, b)
	assert.NotNil(t, a.Layout)
	assert.NotNil(t, a.Transcode.Watermark)
	assert.NotNil(t, b.Transcode.Watermark)
	assert.Equal(t, "udp://:7000", b.Inputs[0].URL)
	assert.Equal(t, full().Inputs, a.Inputs)
}

// The classes are ordered by how much of the stream an edit touches.
func TestDiffOrder(t *testing.T) {
	assert.Less(t, ChangeNone, ChangeOutputs)
	assert.Less(t, ChangeOutputs, ChangeLive)
	assert.Less(t, ChangeLive, ChangeRebuild)
}

// A change to the audio language is live, alone or with the inputs or the
// outputs (R-L5); with a layout change the stream is rebuilt.
func TestDiffAudioLanguage(t *testing.T) {
	lang := func(v string) func(*Stream) {
		return func(s *Stream) { s.AudioLanguage = Lang(v) }
	}
	for _, c := range []struct {
		name string
		want Change
		from func(*Stream)
		edit func(*Stream)
	}{
		{"set", ChangeLive, nil, lang("vi")},
		{"changed", ChangeLive, lang("vi"), lang("en")},
		{"and an input", ChangeLive, nil, func(s *Stream) {
			s.AudioLanguage = Lang("vi")
			s.Inputs[0].URL = "udp://:7000"
		}},
		{"and the watermark", ChangeLive, nil, func(s *Stream) {
			s.AudioLanguage = Lang("vi")
			s.Transcode.Watermark.Text = "live"
		}},
		{"and outputs", ChangeLive, nil, func(s *Stream) {
			s.AudioLanguage = Lang("vi")
			s.Outputs.DASH = false
		}},
		{"and the layout", ChangeRebuild, nil, func(s *Stream) {
			s.AudioLanguage = Lang("vi")
			s.Layout = []string{"audio"}
		}},
		{"equal", ChangeNone, lang("vi"), lang("vi")},
	} {
		old := full()
		if c.from != nil {
			c.from(&old)
		}
		edited := old.clone()
		c.edit(&edited)
		assert.Equal(t, c.want, Diff(old, edited), c.name)
		assert.Equal(t, c.want, Diff(edited, old), c.name+", reversed")
	}

	// Diff does not change its arguments.
	a, b := full(), full()
	a.AudioLanguage, b.AudioLanguage = Lang("vi"), Lang("en")
	Diff(a, b)
	assert.Equal(t, "vi", a.Language())
	assert.Equal(t, "en", b.Language())
}

// A change to the SRT passphrase is an outputs edit (R-T5), and the ETag
// follows it.
func TestDiffPassphrase(t *testing.T) {
	with := func(p string) Stream {
		s := full()
		s.Outputs.SRTPassphrase = p
		return s
	}
	assert.Equal(t, ChangeOutputs, Diff(with(""), with("Hk4-passphrase.1")), "set")
	assert.Equal(t, ChangeOutputs, Diff(with("Hk4-passphrase.1"), with("Hk4-passphrase.2")), "changed")
	assert.Equal(t, ChangeOutputs, Diff(with("Hk4-passphrase.1"), with("")), "removed")
	assert.Equal(t, ChangeNone, Diff(with("Hk4-passphrase.1"), with("Hk4-passphrase.1")), "equal")
	assert.Equal(t, ChangeNone, Diff(with(""), with("")), "equal, none")

	assert.Equal(t, with("Hk4-passphrase.1").ETag(), with("Hk4-passphrase.1").ETag())
	assert.NotEqual(t, with("Hk4-passphrase.1").ETag(), with("Hk4-passphrase.2").ETag())
	assert.NotEqual(t, with("Hk4-passphrase.1").ETag(), with("").ETag())

	// With an input changed too, the edit is live, as for any output.
	s := with("Hk4-passphrase.1")
	s.Inputs[0].URL = "udp://:7000"
	assert.Equal(t, ChangeLive, Diff(with(""), s))
}

// play_auth is an outputs edit (R-SE4): applied in place, no rebuild; with
// an input changed too the edit is live, as for any output. A response
// shows it as it is: it is no secret.
func TestDiffPlayAuth(t *testing.T) {
	with := func(on bool) Stream {
		s := full()
		s.Outputs.PlayAuth = on
		return s
	}
	assert.Equal(t, ChangeOutputs, Diff(with(false), with(true)), "set")
	assert.Equal(t, ChangeOutputs, Diff(with(true), with(false)), "cleared")
	assert.Equal(t, ChangeNone, Diff(with(true), with(true)), "equal")

	s := with(true)
	s.Inputs[0].URL = "udp://:7000"
	assert.Equal(t, ChangeLive, Diff(with(false), s))

	assert.True(t, with(true).Redacted().Outputs.PlayAuth)
	assert.False(t, with(false).Redacted().Outputs.PlayAuth)
	assert.NotEqual(t, with(true).ETag(), with(false).ETag())
}

// A unit written off and the unit left out are the same edit: nothing that
// runs changes.
func TestDiffFoldsOff(t *testing.T) {
	base := func() Stream {
		return Stream{Name: "cam", Inputs: []Input{{URL: "udp://:5000"}}}
	}
	with := func(edit func(*Stream)) Stream {
		s := base()
		edit(&s)
		return s
	}
	sets := map[string][]Stream{
		"outputs": {
			base(),
			with(func(s *Stream) { s.Outputs = &Outputs{} }),
			with(func(s *Stream) { s.Outputs = &Outputs{Push: []Push{}} }),
		},
		"thumbnail": {
			base(),
			with(func(s *Stream) { s.Thumbnail = &Thumbnail{} }),
			with(func(s *Stream) { s.Thumbnail = &Thumbnail{Height: 360} }),
		},
		"transcode": {
			base(),
			with(func(s *Stream) { s.Transcode = &Transcode{Renditions: []Rendition{}} }),
			with(func(s *Stream) { s.Transcode = &Transcode{Renditions: []Rendition{}, Audio: &Audio{Copy: true}} }),
			with(func(s *Stream) { s.Transcode = &Transcode{Watermark: &Watermark{}} }),
			with(func(s *Stream) { s.Transcode = &Transcode{} }),
		},
		"language": {
			base(),
			with(func(s *Stream) { s.AudioLanguage = Lang("") }),
		},
		"watermark, with a ladder": {
			with(func(s *Stream) { s.Transcode = ladderOn() }),
			with(func(s *Stream) { s.Transcode = ladderOn(); s.Transcode.Watermark = nil }),
		},
		"audio, with a ladder": {
			with(func(s *Stream) { s.Transcode = ladderOn(); s.Transcode.Watermark = nil; s.Transcode.Audio = &Audio{} }),
			with(func(s *Stream) {
				s.Transcode = ladderOn()
				s.Transcode.Watermark = &Watermark{}
				s.Transcode.Audio = nil
			}),
		},
	}
	sets["watermark, with a ladder"][0].Transcode.Watermark = &Watermark{}
	for name, set := range sets {
		for i, a := range set {
			for j, b := range set {
				assert.Equal(t, ChangeNone, Diff(a, b), "%s: %d to %d", name, i, j)
			}
		}
	}

	// An off value against a unit that is on is still an edit.
	on := with(func(s *Stream) { s.Thumbnail = &Thumbnail{IntervalSec: 10} })
	assert.Equal(t, ChangeRebuild, Diff(sets["thumbnail"][1], on), "thumbnail {} to on")
	assert.Equal(t, ChangeRebuild, Diff(sets["transcode"][1], with(func(s *Stream) { s.Transcode = ladderOn() })), "renditions [] to a ladder")
	assert.Equal(t, ChangeOutputs, Diff(sets["outputs"][1], with(func(s *Stream) { s.Outputs = &Outputs{HLS: true} })), "outputs {} to hls")
	assert.Equal(t, ChangeLive, Diff(sets["language"][1], with(func(s *Stream) { s.AudioLanguage = Lang("vi") })), `"" to vi`)
	wm := with(func(s *Stream) { s.Transcode = ladderOn() })
	off := wm.clone()
	off.Transcode.Watermark = &Watermark{}
	assert.Equal(t, ChangeLive, Diff(wm, off), "a watermark turned off")

	// Diff does not change its arguments.
	a := with(func(s *Stream) {
		s.Outputs, s.Thumbnail, s.AudioLanguage = &Outputs{}, &Thumbnail{}, Lang("")
		s.Transcode = &Transcode{Renditions: []Rendition{}, Watermark: &Watermark{}}
	})
	Diff(a, base())
	assert.NotNil(t, a.Outputs)
	assert.NotNil(t, a.Thumbnail)
	assert.NotNil(t, a.AudioLanguage)
	assert.NotNil(t, a.Transcode.Renditions)
	assert.NotNil(t, a.Transcode.Watermark)
}

// HEAD's live set stands: inputs, audio_language, dvr and, when both have a
// ladder, transcode.watermark are live; outputs alone are outputs; the
// rest rebuilds.
func TestDiffLiveSet(t *testing.T) {
	for _, c := range []struct {
		name string
		want Change
		edit func(*Stream)
	}{
		{"an input", ChangeLive, func(s *Stream) { s.Inputs[0].URL = "udp://:7000" }},
		{"the audio language", ChangeLive, func(s *Stream) { s.AudioLanguage = Lang("en") }},
		{"the audio language cleared", ChangeLive, func(s *Stream) { s.AudioLanguage = nil }},
		{"the dvr", ChangeLive, func(s *Stream) { s.DVR.RetentionHours = 48 }},
		{"the dvr off", ChangeLive, func(s *Stream) { s.DVR = nil }},
		{"the live segments", ChangeLive, func(s *Stream) { s.Live = &Live{SegmentSec: 1} }},
		{"the watermark", ChangeLive, func(s *Stream) { s.Transcode.Watermark.Text = "live" }},
		{"the watermark removed", ChangeLive, func(s *Stream) { s.Transcode.Watermark = nil }},
		{"an output", ChangeOutputs, func(s *Stream) { s.Outputs.HLS = false }},
		{"every output", ChangeOutputs, func(s *Stream) { s.Outputs = nil }},
		{"the ladder off", ChangeRebuild, func(s *Stream) { s.Transcode.Renditions = []Rendition{} }},
		{"the audio", ChangeRebuild, func(s *Stream) { s.Transcode.Audio = &Audio{Copy: true} }},
		{"the audio removed", ChangeRebuild, func(s *Stream) { s.Transcode.Audio = nil }},
		{"the thumbnail off", ChangeRebuild, func(s *Stream) { s.Thumbnail.IntervalSec = 0 }},
		{"the layout", ChangeRebuild, func(s *Stream) { s.Layout = []string{"video"} }},
	} {
		old := full()
		old.AudioLanguage = Lang("vi")
		edited := old.clone()
		c.edit(&edited)
		assert.Equal(t, c.want, Diff(old, edited), c.name)
		assert.Equal(t, c.want, Diff(edited, old), c.name+", reversed")
	}

	// A watermark is rebuilt in, not applied live, when the other side has
	// no ladder.
	old := full()
	old.Transcode.Renditions = []Rendition{}
	old.Transcode.Watermark = &Watermark{}
	old.Transcode.Audio = &Audio{Copy: true}
	assert.Equal(t, ChangeRebuild, Diff(old, full()))
}

// ladderOn is a one-rung ladder with a text watermark.
func ladderOn() *Transcode {
	return &Transcode{
		Renditions: []Rendition{{Label: "480", Height: 480, BitrateKbps: 1200}},
		Watermark:  &Watermark{Text: "on air"},
	}
}

// TestDiffPolicyIsOutputs: a playback_policy edit is applied as outputs
// are, in place; nil and "" are the same policy, none.
func TestDiffPolicyIsOutputs(t *testing.T) {
	with := func(p *string) Stream {
		s := full()
		s.PlaybackPolicy = p
		return s
	}
	assert.Equal(t, ChangeOutputs, Diff(with(nil), with(Lang("geo"))), "set")
	assert.Equal(t, ChangeOutputs, Diff(with(Lang("geo")), with(Lang(""))), "turned off")
	assert.Equal(t, ChangeOutputs, Diff(with(Lang("a")), with(Lang("b"))), "changed")
	assert.Equal(t, ChangeNone, Diff(with(nil), with(Lang(""))), `nil vs ""`)
	assert.Equal(t, ChangeNone, Diff(with(Lang("geo")), with(Lang("geo"))))

	s := with(Lang("geo"))
	s.Inputs[0].URL = "udp://:7000"
	assert.Equal(t, ChangeLive, Diff(with(nil), s), "the policy and the inputs")
	s = with(Lang("geo"))
	s.Transcode.Renditions = s.Transcode.Renditions[:1]
	assert.Equal(t, ChangeRebuild, Diff(with(nil), s), "the policy and the ladder")

	a, b := with(nil), with(Lang(""))
	assert.False(t, a.Same(b), "the off value is kept apart from the unit left out")
	assert.NotEqual(t, a.ETag(), b.ETag())
}
