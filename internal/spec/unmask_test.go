package spec

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// Two push URLs whose keys start alike, and the one form both redact to.
const (
	keyOne  = "rtmp://h/live/secretkey"
	keyTwo  = "rtmp://h/live/sesame"
	keyMask = "rtmp://h/live/sexxxxx"
)

func TestKeepSecrets(t *testing.T) {
	const (
		cam     = "rtsp://u:pw@cam/s"
		camMask = "rtsp://u:xxxxx@cam/s"
		fresh   = "rtmp://new/live/realkey"
		third   = "rtmp://h/live/sextant"
		fourth  = "rtmp://h/live/setting"
	)
	require.Equal(t, keyMask, redact.URL(keyOne))
	require.Equal(t, keyMask, redact.URL(keyTwo))
	require.Equal(t, keyMask, redact.URL(third))
	require.Equal(t, keyMask, redact.URL(fourth))
	require.Equal(t, camMask, redact.URL(cam))

	for _, c := range []struct {
		name   string
		stored []string
		sent   []string
		want   []string
		bad    []int
	}{
		{"the stored list masked", []string{cam, keyOne}, []string{camMask, keyMask}, []string{cam, keyOne}, nil},
		{"reversed: by value", []string{cam, keyOne}, []string{keyMask, camMask}, []string{keyOne, cam}, nil},
		{"one value stored twice, one mask", []string{keyOne, keyOne}, []string{keyMask}, []string{keyOne}, nil},
		{"one value stored twice, two masks", []string{keyOne, keyOne}, []string{keyMask, keyMask}, []string{keyOne, keyOne}, nil},
		{"one value, three masks", []string{keyOne}, []string{keyMask, keyMask, keyMask}, []string{keyOne, keyOne, keyOne}, nil},

		{"in order", []string{keyOne, keyTwo}, []string{keyMask, keyMask}, []string{keyOne, keyTwo}, nil},
		{"in the stored order", []string{keyTwo, keyOne}, []string{keyMask, keyMask}, []string{keyTwo, keyOne}, nil},
		{
			"in order around others",
			[]string{keyOne, "udp://x:1", keyTwo},
			[]string{keyMask, fresh, keyMask},
			[]string{keyOne, fresh, keyTwo},
			nil,
		},
		{
			"in order, a value stored twice counted once",
			[]string{keyOne, keyTwo, keyOne},
			[]string{keyMask, keyMask},
			[]string{keyOne, keyTwo},
			nil,
		},

		{"fewer masks than values", []string{keyOne, keyTwo}, []string{keyMask}, []string{keyMask}, []int{0}},
		{
			"more masks than values",
			[]string{keyOne, keyTwo},
			[]string{keyMask, keyMask, keyMask},
			[]string{keyMask, keyMask, keyMask},
			[]int{0, 1, 2},
		},
		{
			"only the form whose counts differ",
			[]string{keyOne, keyTwo, cam},
			[]string{camMask, keyMask, "udp://x:1"},
			[]string{cam, keyMask, "udp://x:1"},
			[]int{1},
		},

		{"another host", []string{cam}, []string{"rtsp://u:xxxxx@other/s"}, []string{"rtsp://u:xxxxx@other/s"}, []int{0}},
		{"another user", []string{cam}, []string{"rtsp://v:xxxxx@cam/s"}, []string{"rtsp://v:xxxxx@cam/s"}, []int{0}},
		{"another port", []string{cam}, []string{"rtsp://u:xxxxx@cam:8554/s"}, []string{"rtsp://u:xxxxx@cam:8554/s"}, []int{0}},
		{"nothing stored", nil, []string{camMask, "udp://x:1", keyMask}, []string{camMask, "udp://x:1", keyMask}, []int{0, 2}},

		// A real URL beside a mask of its form (controller ruling).
		{
			"a new key beside the mask",
			[]string{keyOne},
			[]string{keyMask, "rtmp://h/live/senew-key"},
			[]string{keyOne, "rtmp://h/live/senew-key"},
			nil,
		},
		{"the stored key beside its mask", []string{keyOne}, []string{keyMask, keyOne}, []string{keyOne, keyOne}, nil},
		{
			"a third key beside two masks",
			[]string{keyOne, keyTwo},
			[]string{keyMask, keyMask, third},
			[]string{keyOne, keyTwo, third},
			nil,
		},
		{"no mask", []string{keyOne}, []string{keyOne}, []string{keyOne}, nil},
		{"no mask and nothing stored", nil, []string{keyOne, "udp://x:1"}, []string{keyOne, "udp://x:1"}, nil},

		{"the bare mask", []string{cam, keyOne}, []string{"xxxxx"}, []string{"xxxxx"}, []int{0}},
		{"the bare mask, nothing stored", nil, []string{"xxxxx"}, []string{"xxxxx"}, []int{0}},
		{"the bare mask, an unparseable URL stored", []string{"rtsp://u:pw@h:port/s"}, []string{"xxxxx"}, []string{"xxxxx"}, []int{0}},
		{"the bare mask, the bare mask stored", []string{"xxxxx"}, []string{"xxxxx"}, []string{"xxxxx"}, []int{0}},
		{"nothing sent", []string{cam}, nil, nil, nil},
	} {
		sent := append([]string(nil), c.sent...)
		stored := append([]string(nil), c.stored...)
		out, bad := KeepSecrets(c.sent, c.stored)
		assert.Equal(t, c.want, out, c.name)
		assert.Equal(t, c.bad, bad, c.name)
		assert.Equal(t, sent, c.sent, "%s: sent is not written to", c.name)
		assert.Equal(t, stored, c.stored, "%s: stored is not written to", c.name)
	}

	// bad is ascending whatever the forms are: eight forms, none stored.
	many := make([]string, 8)
	for i := range many {
		many[i] = "rtsp://u:xxxxx@" + string(rune('a'+i)) + "/s"
	}
	for range 20 {
		_, bad := KeepSecrets(many, []string{cam})
		assert.Equal(t, []int{0, 1, 2, 3, 4, 5, 6, 7}, bad)
	}

	// The result is a list of its own.
	sent := []string{"udp://x:1"}
	out, _ := KeepSecrets(sent, nil)
	out[0] = "udp://x:2"
	assert.Equal(t, "udp://x:1", sent[0])
}

func TestKeepPassphrase(t *testing.T) {
	for _, c := range []struct {
		sent, stored, want string
		ok                 bool
	}{
		{"xxxxx", "srtpass-0123", "srtpass-0123", true},
		{"xxxxx", "", "xxxxx", false},
		{"srtpass-4567", "srtpass-0123", "srtpass-4567", true},
		{"srtpass-4567", "", "srtpass-4567", true},
		{"", "srtpass-0123", "", true},
		{"", "", "", true},
	} {
		out, ok := KeepPassphrase(c.sent, c.stored)
		assert.Equal(t, c.want, out, "%q over %q", c.sent, c.stored)
		assert.Equal(t, c.ok, ok, "%q over %q", c.sent, c.stored)
	}
}

func TestMaskRefusal(t *testing.T) {
	assert.Equal(t,
		"inputs[0].url: holds the redaction mask and the stored stream has no one secret it stands for; send the real value",
		MaskRefusal("inputs[0].url"))
	e := UnmaskError{MaskRefusal("inputs[0].url"), MaskRefusal("outputs.srt_passphrase")}
	assert.Equal(t, MaskRefusal("inputs[0].url")+"; "+MaskRefusal("outputs.srt_passphrase"), e.Error())
}

// unmaskStored is the stored stream of TestUnmask and TestUnmaskRefuses: a
// password and a passphrase in its inputs, a key in its push, and an SRT
// passphrase.
func unmaskStored() Stream {
	return Stream{
		Name:   "cam",
		Inputs: []Input{{URL: "rtsp://u:pw@cam/s"}, {URL: "srt://h:9000?passphrase=0123456789"}},
		Outputs: &Outputs{
			HLS: true, SRT: true, SRTPassphrase: "srtpass-0123",
			Push: []Push{{URL: keyOne}},
		},
	}
}

// An editor reads a stream, changes it and writes back what he read
// (Review Focus 1).
func TestUnmask(t *testing.T) {
	stored := unmaskStored()
	require.NoError(t, stored.Validate())
	kept := unmaskStored()

	red := stored.Redacted()
	require.Equal(t, "rtsp://u:xxxxx@cam/s", red.Inputs[0].URL)
	require.Equal(t, "srt://h:9000?passphrase=xxxxx", red.Inputs[1].URL)
	require.Equal(t, keyMask, red.Outputs.Push[0].URL)
	require.Equal(t, "xxxxx", red.Outputs.SRTPassphrase)
	require.Error(t, red.Validate(), "the redacted document is never valid")

	// A change beside the secrets.
	sent := stored.Redacted()
	sent.AudioLanguage = Lang("vi")
	sentBefore := sent.clone()
	got, err := sent.Unmask(&stored)
	require.NoError(t, err)
	want := unmaskStored()
	want.AudioLanguage = Lang("vi")
	assert.Equal(t, want, got)
	assert.Equal(t, ChangeLive, Diff(stored, got))
	require.NoError(t, got.Validate())
	assert.Equal(t, sentBefore, sent, "the receiver is unchanged")
	assert.Equal(t, kept, stored, "the stored stream is unchanged")
	// A deep copy: writing through the result reaches neither.
	got.Inputs[0].URL, got.Outputs.Push[0].URL = "udp://:1", "udp://:2"
	assert.Equal(t, sentBefore, sent)
	assert.Equal(t, kept, stored)

	// No change at all.
	got, err = stored.Redacted().Unmask(&stored)
	require.NoError(t, err)
	assert.Equal(t, stored, got)
	assert.Equal(t, ChangeNone, Diff(stored, got))
	assert.Equal(t, stored.ETag(), got.ETag())

	// The inputs swapped: by value.
	sent = stored.Redacted()
	sent.Inputs[0], sent.Inputs[1] = sent.Inputs[1], sent.Inputs[0]
	got, err = sent.Unmask(&stored)
	require.NoError(t, err)
	assert.Equal(t, []Input{stored.Inputs[1], stored.Inputs[0]}, got.Inputs)
	assert.Equal(t, ChangeLive, Diff(stored, got))

	// A real URL beside a masked one, of another form and of the same.
	sent = stored.Redacted()
	sent.Inputs[1].URL = "udp://:5000"
	got, err = sent.Unmask(&stored)
	require.NoError(t, err)
	assert.Equal(t, []Input{{URL: "rtsp://u:pw@cam/s"}, {URL: "udp://:5000"}}, got.Inputs)
	sent = stored.Redacted()
	sent.Inputs[1].URL = "rtsp://u:other-pw@cam/s"
	got, err = sent.Unmask(&stored)
	require.NoError(t, err)
	assert.Equal(t, []Input{{URL: "rtsp://u:pw@cam/s"}, {URL: "rtsp://u:other-pw@cam/s"}}, got.Inputs)
	require.NoError(t, got.Validate())

	// A push sent as its mask and again as a real URL of the same form:
	// both are taken, and Validate says "repeated" when the real one is
	// the stored one (the conceded oracle of R-T3).
	sent = stored.Redacted()
	sent.Outputs.Push = append(sent.Outputs.Push, Push{URL: keyTwo})
	got, err = sent.Unmask(&stored)
	require.NoError(t, err)
	assert.Equal(t, []Push{{URL: keyOne}, {URL: keyTwo}}, got.Outputs.Push)
	require.NoError(t, got.Validate())
	sent = stored.Redacted()
	sent.Outputs.Push = append(sent.Outputs.Push, Push{URL: keyOne})
	got, err = sent.Unmask(&stored)
	require.NoError(t, err)
	assert.Equal(t, []Push{{URL: keyOne}, {URL: keyOne}}, got.Outputs.Push)
	require.EqualError(t, got.Validate(), "spec: validate: outputs.push[1].url: repeated")

	// An input no URL parser reads is shown as the bare mask, and that
	// sent back is refused.
	odd := unmaskStored()
	odd.Inputs[0].URL = "rtsp://admin:p%ss@cam/s"
	sent = odd.Redacted()
	require.Equal(t, "xxxxx", sent.Inputs[0].URL)
	got, err = sent.Unmask(&odd)
	assert.Equal(t, UnmaskError{MaskRefusal("inputs[0].url")}, err)
	assert.Equal(t, sent, got)

	// Two pushes that redact alike, sent as two masks with a third push.
	two := unmaskStored()
	two.Outputs.Push = []Push{{URL: keyOne}, {URL: keyTwo}}
	sent = two.Redacted()
	require.Equal(t, []Push{{URL: keyMask}, {URL: keyMask}}, sent.Outputs.Push)
	sent.Outputs.Push = append(sent.Outputs.Push, Push{URL: "rtmp://other/live/thirdkey"})
	got, err = sent.Unmask(&two)
	require.NoError(t, err)
	assert.Equal(t, []Push{{URL: keyOne}, {URL: keyTwo}, {URL: "rtmp://other/live/thirdkey"}}, got.Outputs.Push)
	assert.Equal(t, ChangeOutputs, Diff(two, got))
	require.NoError(t, got.Validate())

	// The passphrase left out is removed (R-T3); a real one is taken.
	sent = stored.Redacted()
	sent.Outputs.SRTPassphrase = ""
	got, err = sent.Unmask(&stored)
	require.NoError(t, err)
	assert.Empty(t, got.Outputs.SRTPassphrase)
	assert.Equal(t, ChangeOutputs, Diff(stored, got))
	sent = stored.Redacted()
	sent.Outputs.SRTPassphrase = "srtpass-4567"
	got, err = sent.Unmask(&stored)
	require.NoError(t, err)
	assert.Equal(t, "srtpass-4567", got.Outputs.SRTPassphrase)
	assert.Equal(t, ChangeOutputs, Diff(stored, got))

	// A document without a mask is taken as sent, with or without a
	// stored stream.
	plain := unmaskStored()
	got, err = plain.Unmask(nil)
	require.NoError(t, err)
	assert.Equal(t, plain, got)
	got, err = plain.Unmask(&stored)
	require.NoError(t, err)
	assert.Equal(t, plain, got)
	var zero Stream
	got, err = zero.Unmask(nil)
	require.NoError(t, err)
	assert.Equal(t, zero, got)
}

// A mask pointed somewhere else (Review Focus 2): each is an UnmaskError
// naming exactly the listed fields, and the document comes back as sent.
func TestUnmaskRefuses(t *testing.T) {
	stored := unmaskStored()
	both := unmaskStored() // a password and a token in one URL
	both.Inputs[0].URL = "rtsp://u:pw@cam/s?token=tok-abc"
	two := unmaskStored() // two pushes that redact alike
	two.Outputs.Push = []Push{{URL: keyOne}, {URL: keyTwo}}
	plain := unmaskStored() // no passphrase stored
	plain.Outputs.SRTPassphrase = ""

	input := func(u string) func(*Stream) {
		return func(s *Stream) { s.Inputs[0].URL = u }
	}
	for _, c := range []struct {
		name   string
		stored *Stream
		edit   func(*Stream) // applied to the stored stream, redacted
		fields []string
	}{
		{"nothing stored", nil, func(s *Stream) {
			s.Inputs[1].URL, s.Outputs.Push, s.Outputs.SRTPassphrase = "udp://:5000", nil, ""
		}, []string{"inputs[0].url"}},
		{"the host", &stored, input("rtsp://u:xxxxx@evil.example/s"), []string{"inputs[0].url"}},
		{"the port", &stored, input("rtsp://u:xxxxx@cam:8554/s"), []string{"inputs[0].url"}},
		{"the user", &stored, input("rtsp://v:xxxxx@cam/s"), []string{"inputs[0].url"}},
		{"the path", &stored, input("rtsp://u:xxxxx@cam/t"), []string{"inputs[0].url"}},
		{"a query value", &stored, func(s *Stream) {
			s.Inputs[1].URL = "srt://h:9000?passphrase=xxxxx&mode=caller"
		}, []string{"inputs[1].url"}},
		{"the scheme", &stored, input("rtsps://u:xxxxx@cam/s"), []string{"inputs[0].url"}},
		{"one secret of two retyped", &both, input("rtsp://u:xxxxx@cam/s?token=tok-abc"), []string{"inputs[0].url"}},
		{"an input's mask among the pushes", &stored, func(s *Stream) {
			s.Outputs.Push[0].URL = "rtsp://u:xxxxx@cam/s"
		}, []string{"outputs.push[0].url"}},
		{"a push's mask among the inputs", &stored, input(keyMask), []string{"inputs[0].url"}},
		{"one mask for two keys", &two, func(s *Stream) {
			s.Outputs.Push = s.Outputs.Push[:1]
		}, []string{"outputs.push[0].url"}},
		{"the bare mask", &stored, input("xxxxx"), []string{"inputs[0].url"}},
		{"no stored passphrase", &plain, func(s *Stream) {
			s.Outputs.SRTPassphrase = "xxxxx"
		}, []string{"outputs.srt_passphrase"}},
		{"an input and a push", &stored, func(s *Stream) {
			s.Inputs[1].URL = "srt://other:9000?passphrase=xxxxx"
			s.Outputs.Push[0].URL = "rtmp://other/live/sexxxxx"
		}, []string{"inputs[1].url", "outputs.push[0].url"}},
		{
			"everything, nothing stored", nil, func(*Stream) {},
			[]string{"inputs[0].url", "inputs[1].url", "outputs.push[0].url", "outputs.srt_passphrase"},
		},
	} {
		sent := unmaskStored().Redacted()
		if c.stored != nil {
			sent = c.stored.Redacted()
		}
		c.edit(&sent)
		before := sent.clone()

		got, err := sent.Unmask(c.stored)
		var want UnmaskError
		for _, f := range c.fields {
			want = append(want, f+": holds the redaction mask and the stored stream has no one secret it stands for; send the real value")
		}
		var refused UnmaskError
		if assert.ErrorAs(t, err, &refused, c.name) {
			assert.Equal(t, want, refused, c.name)
		}
		assert.Equal(t, before, got, "%s: the document comes back as sent", c.name)
		assert.Equal(t, before, sent, "%s: the receiver is unchanged", c.name)

		// No text holds a secret of the stored stream, or a sent value.
		if err != nil {
			for _, secret := range []string{"pw", "0123456789", "secretkey", "sesame", "srtpass", "tok-abc", "evil", "xxxxx"} {
				assert.NotContains(t, err.Error(), secret, c.name)
			}
		}
		// Nothing of the stored stream reaches a refused document.
		b, jerr := json.Marshal(got)
		require.NoError(t, jerr)
		for _, secret := range []string{":pw@", "0123456789", "secretkey", "sesame", "srtpass-0123"} {
			assert.NotContains(t, string(b), secret, c.name)
		}
	}
}

// A URL in which nothing is hidden is shown as it is stored, whatever
// redact.URL would rewrite in it, so writing back what was read changes
// nothing (controller ruling).
func TestRedactedKeepsUnmaskedText(t *testing.T) {
	for _, u := range []string{"RTSP://cam/s", "rtsp://cam/a b", "rtsp://cam/s#"} {
		require.NotEqual(t, u, redact.URL(u), "redact.URL rewrites %s", u)
		stored := unmaskStored()
		stored.Inputs = append(stored.Inputs, Input{URL: u})
		stored.Outputs.Push = append(stored.Outputs.Push, Push{URL: u})

		red := stored.Redacted()
		assert.Equal(t, u, red.Inputs[2].URL)
		assert.Equal(t, u, red.Outputs.Push[1].URL)
		got, err := red.Unmask(&stored)
		require.NoError(t, err, u)
		assert.Equal(t, stored, got, u)
		assert.Equal(t, ChangeNone, Diff(stored, got), u)
		assert.Equal(t, stored.ETag(), got.ETag(), u)
	}

	// A rewritten URL that hides a secret is still shown redacted, and
	// still resolves.
	for u, want := range map[string]string{
		"RTSP://u:Pw-9q@cam/s":     "rtsp://u:xxxxx@cam/s",
		"rtsp://u:Pw-9q@cam/a b":   "rtsp://u:xxxxx@cam/a%20b",
		"RTMP://h/live/Key-7zq#":   "rtmp://h/live/Kexxxxx",
		"rtsp://Tok-4w@cam/s":      "rtsp://xxxxx@cam/s",
		"SRT://h:1?passphrase=A b": "srt://h:1?passphrase=xxxxx",
	} {
		stored := unmaskStored()
		stored.Inputs = []Input{{URL: u}}
		red := stored.Redacted()
		assert.Equal(t, want, red.Inputs[0].URL)
		got, err := red.Unmask(&stored)
		require.NoError(t, err, want)
		assert.Equal(t, ChangeNone, Diff(stored, got), want)
	}

	// A URL that holds the mask's text of its own, where it hides
	// nothing, is shown as redact.URL writes it: never less redacted.
	s := Stream{Inputs: []Input{{URL: "UDP://xxxxx:5000"}}}
	assert.Equal(t, "udp://xxxxx:5000", s.Redacted().Inputs[0].URL)
}

// gluedRows are URL values that hold a second URL after white space
// (final review, finding 9), a URL inside another (finding 1), and what a
// response shows of each: the stream API and the config view by one rule
// (redact.Value).
var gluedRows = []struct{ stored, shown string }{
	{"rtsp://a/b rtsp://u:S3CR3Tzz@h/s", "rtsp://a/b rtsp://u:xxxxx@h/s"},
	{"rtsp://a/b?x=1 rtsp://u:S3CR3Tzz@h/s", "rtsp://a/b?x=1 rtsp://u:xxxxx@h/s"},
	{"a://b/\u00a0rtsp://u:S3CR3Tzz@h/s", "a://b/%C2%A0rtsp://u:xxxxx@h/s"},
	{"rtsp://a/b rtmp://h/live/S3CR3Tzz", "rtsp://a/b rtmp://h/live/S3xxxxx"},
	{"rtsp://h/password=AA S3CR3Tzz/x rtsp://u:S3CR3Tzz@h/b", "rtsp://h/password=xxxxx/x%20rtsp://u:xxxxx@h/b"},
	{"http://gw/fetch?url=rtsp://admin:S3CR3Tzz@cam/s", "http://gw/fetch?url=rtsp://admin:xxxxx@cam/s"},
	{"http://gw/fetch?url=rtsp%3A%2F%2Fadmin%3AS3CR3Tzz%40cam%2Fs", "http://gw/fetch?url=xxxxx"},
	{"http://gw/proxy/rtsp%3A%2F%2Fadmin%3AS3CR3Tzz%40cam%2Fs", "http://gw/proxy/xxxxx"},
}

func TestRedactedGluedURLs(t *testing.T) {
	for _, c := range gluedRows {
		stored := unmaskStored()
		stored.Inputs = []Input{{URL: c.stored}}
		stored.Outputs.Push = []Push{{URL: c.stored}}
		stored.Outputs.SRTPassphrase = ""
		require.NoError(t, stored.Validate(), c.stored)

		red := stored.Redacted()
		assert.Equal(t, c.shown, red.Inputs[0].URL)
		assert.Equal(t, c.shown, red.Outputs.Push[0].URL)
		assert.Equal(t, c.shown, redact.Value(c.stored, true), "the config view")
		assert.NotContains(t, red.Inputs[0].URL, "S3CR3Tzz")
		assert.NotContains(t, red.Inputs[0].URL, "AA ")
		assert.Equal(t, red, red.Redacted(), "shown again")

		// The shown form is a mask: it cannot be stored.
		assert.True(t, isMask(c.shown), c.shown)
		err := red.Validate()
		require.Error(t, err, c.shown)
		assert.Contains(t, err.Error(), "inputs[0].url: "+maskNotSecret)
		red.Inputs[0].URL = "udp://239.0.0.1:1234"
		err = red.Validate()
		require.Error(t, err, c.shown)
		assert.Contains(t, err.Error(), "outputs.push[0].url: "+maskNotSecret)
		red.Inputs[0].URL = c.shown

		// Written back, it keeps the stored value.
		got, err := red.Unmask(&stored)
		require.NoError(t, err, c.shown)
		assert.Equal(t, stored, got, c.shown)

		// Moved to a stream that does not hold it, it is refused.
		_, err = red.Unmask(nil)
		var refused UnmaskError
		require.ErrorAs(t, err, &refused, c.shown)
		assert.Equal(t, UnmaskError{MaskRefusal("inputs[0].url"), MaskRefusal("outputs.push[0].url")}, refused)
		other := unmaskStored()
		_, err = red.Unmask(&other)
		require.ErrorAs(t, err, &refused, c.shown)
		assert.NotContains(t, err.Error(), "S3CR3Tzz")
	}

	// A masked token beside other text is a mask wherever it stands, also
	// where the whole is no URL redact.Masked reads.
	for _, u := range []string{
		"see rtsp://u:xxxxx@h/s now",
		" rtsp://u:xxxxx@h/s",
		"rtsp://a/b rtsp://u:xxxxx@h/s",
		"a://b/\u00a0rtsp://u:xxxxx@h/s",
		"udp://h:1 rtmp://h/live/abxxxxx",
	} {
		assert.True(t, isMask(u), u)
		out, bad := KeepSecrets([]string{u}, []string{"rtsp://u:pw@h/s"})
		assert.Equal(t, []string{u}, out)
		assert.Equal(t, []int{0}, bad, u)
	}
	for _, u := range []string{"see rtsp://h/s now", "udp://h:1 udp://h:2", "rtsp://a/b rtsp://u:pw@h/s", "xxxxx rtsp://h/s"} {
		assert.False(t, isMask(u), u)
	}
}

// FuzzRedactedURL checks what a response shows of a URL field. Hiding
// always writes the mask: a shown text that holds it more often than the
// stored one has something hidden, and then it is a mask (Validate refuses
// it, so it is never stored in the secret's place) and it resolves back to
// the stored text. And it is shown the same again.
func FuzzRedactedURL(f *testing.F) {
	for _, c := range gluedRows {
		f.Add(c.stored)
	}
	for _, u := range []string{
		"rtsp://u:pw@h/s", "rtsp://u:pw@h/s ", " rtsp://u:pw@h/s", "see rtsp://u:pw@h/s now", "udp://h:1 udp://h:2",
		"rtmp://h/live/key", "RTSP://cam/s", "http://[::1", "https://c/x?token=AA BB", "a://b#rtsp://u:pw@h/s",
		"rtsp://a/b\u2028rtsp://u:pw@h/s", "rtsp://a/b \"rtsp://u:pw@h/s\"",
		"rtsp:/u:pw@h/s?y=://", "srt:h?passphrase=pw", // no authority (final wave I3)
		"rtsp:///u:pw@h/s", "srt:?mode=caller&passphrase=pw", " rtsp:/u:pw@h/s", // residual round N1
		"http://h/x.m3u8?u=rtsp:/u:pw@h/s", "rtsp://a/b rtsp:/u:pw@h", // residual round N2
	} {
		f.Add(u)
	}
	f.Fuzz(func(t *testing.T, u string) {
		shown := redactedURL(u)
		// A value of several URLs is shown token by token, one URL as
		// redact.URL reads it; where escaping the white space made one
		// URL of several, the form is not shown the same again. It is
		// still a mask.
		if again := redactedURL(shown); again != shown && glued(u) == glued(shown) {
			t.Errorf("redactedURL(%q) = %q, of that = %q", u, shown, again)
		}
		masks := func(v string) int { return strings.Count(strings.ToLower(v), redact.Mask) }
		if isMask(u) || masks(shown) <= masks(u) {
			return
		}
		if !isMask(shown) {
			t.Fatalf("redactedURL(%q) = %q is no mask", u, shown)
		}
		out, bad := KeepSecrets([]string{shown}, []string{u})
		if shown == redact.Mask {
			if len(bad) != 1 {
				t.Errorf("the bare mask resolved: %q", out)
			}
			return
		}
		if len(bad) != 0 || out[0] != u {
			t.Errorf("KeepSecrets(%q, %q) = %q, %v", shown, u, out, bad)
		}
	})
}

// A template's refusal names the stored template (final wave W4).
func TestMaskRefusalOf(t *testing.T) {
	assert.Equal(t,
		"outputs.srt_passphrase: holds the redaction mask and the stored template has no one secret it stands for; send the real value",
		MaskRefusalOf("template", "outputs.srt_passphrase"))
	assert.Equal(t, MaskRefusal("inputs[0].url"), MaskRefusalOf("stream", "inputs[0].url"))
}

// The masks of pushes that redact alike: the name an entry keeps says which
// key it holds, then the order does, unless the switches moved so that the
// order proves nothing.
func TestKeepPushes(t *testing.T) {
	const (
		third   = "rtmp://h/live/sextant"
		fourth  = "rtmp://h/live/setting"
		other   = "rtmp://other/live/thirdkey"
		on, off = false, true
	)
	require.Equal(t, keyMask, redact.URL(third))
	p := func(name string, disabled bool, url string) Push {
		return Push{URL: url, Name: name, Disabled: disabled}
	}
	a, b := p("a", on, keyOne), p("b", on, keyTwo)
	bare := []Push{{URL: keyOne}, {URL: keyTwo}}
	oneOff := []Push{{URL: keyOne}, {URL: keyTwo, Disabled: true}}

	for _, c := range []struct {
		name         string
		stored, sent []Push
		want         []string
		bad          []int
	}{
		{"one, switched off", []Push{{URL: keyOne}}, []Push{p("", off, keyMask)}, []string{keyOne}, nil},
		{"one, switched off and named", []Push{{URL: keyOne}}, []Push{p("a", off, keyMask)}, []string{keyOne}, nil},
		{"one, off, unchanged", []Push{p("a", off, keyOne)}, []Push{p("a", off, keyMask)}, []string{keyOne}, nil},

		{"alike, one switched off", bare, []Push{p("", on, keyMask), p("", off, keyMask)}, []string{keyOne, keyTwo}, nil},
		{"alike, one switched on", oneOff, []Push{p("", on, keyMask), p("", on, keyMask)}, []string{keyOne, keyTwo}, nil},
		{"alike, both switched off", bare, []Push{p("", off, keyMask), p("", off, keyMask)}, []string{keyOne, keyTwo}, nil},
		{"alike, both named", bare, []Push{p("a", on, keyMask), p("b", on, keyMask)}, []string{keyOne, keyTwo}, nil},
		{"alike, one off, unchanged", oneOff, []Push{p("", on, keyMask), p("", off, keyMask)}, []string{keyOne, keyTwo}, nil},
		{"alike, the switches crossed", oneOff, []Push{p("", off, keyMask), p("", on, keyMask)}, []string{keyMask, keyMask}, []int{0, 1}},

		{"named, reordered", []Push{a, b}, []Push{p("b", on, keyMask), p("a", on, keyMask)}, []string{keyTwo, keyOne}, nil},
		{
			"named, one off, reordered around another",
			[]Push{a, p("b", off, keyTwo), p("", on, other)},
			[]Push{p("b", off, keyMask), p("", on, "rtmp://other/live/thxxxxx"), p("a", on, keyMask)},
			[]string{keyTwo, other, keyOne},
			nil,
		},
		{"named, the switches crossed", []Push{a, p("b", off, keyTwo)}, []Push{p("a", off, keyMask), p("b", on, keyMask)}, []string{keyOne, keyTwo}, nil},
		{"named, one renamed", []Push{a, b}, []Push{p("a", on, keyMask), p("c", on, keyMask)}, []string{keyOne, keyTwo}, nil},
		{"named, one renamed and reordered", []Push{a, b}, []Push{p("c", on, keyMask), p("a", on, keyMask)}, []string{keyTwo, keyOne}, nil},
		{"named, both renamed", []Push{a, b}, []Push{p("c", on, keyMask), p("d", on, keyMask)}, []string{keyOne, keyTwo}, nil},
		{"named, the first removed", []Push{a, b}, []Push{p("b", on, keyMask)}, []string{keyTwo}, nil},
		{"named, one's key replaced", []Push{a, b}, []Push{p("a", on, third), p("b", on, keyMask)}, []string{third, keyTwo}, nil},
		{"named, one removed and one renamed", []Push{a, b}, []Push{p("c", on, keyMask)}, []string{keyMask}, []int{0}},
		{"named, a third mask", []Push{a, b}, []Push{p("a", on, keyMask), p("b", on, keyMask), p("c", on, keyMask)}, []string{keyOne, keyTwo, keyMask}, []int{2}},
		{"one name twice: by order", []Push{a, p("a", on, keyTwo)}, []Push{p("a", on, keyMask), p("a", off, keyMask)}, []string{keyOne, keyTwo}, nil},
		{
			"the named ones first, then the order",
			[]Push{{URL: keyOne}, {URL: keyTwo}, p("c", on, third)},
			[]Push{p("c", on, keyMask), p("", on, keyMask), p("", on, keyMask)},
			[]string{third, keyOne, keyTwo},
			nil,
		},
		{"alike, one moved to the front and another switched off", []Push{{URL: keyOne}, {URL: keyTwo}, p("", off, third)}, []Push{p("", off, keyMask), p("", off, keyMask), p("", on, keyMask)}, []string{keyMask, keyMask, keyMask}, []int{0, 1, 2}},

		// The names moved, or the entries did and were switched: one
		// reading ends the live push, the other does not.
		{"the names swapped, one off", []Push{a, p("b", off, keyTwo)}, []Push{p("b", on, keyMask), p("a", off, keyMask)}, []string{keyMask, keyMask}, []int{0, 1}},
		{"a name given on, one off", []Push{a, p("b", off, keyTwo)}, []Push{p("c", on, keyMask), p("a", off, keyMask)}, []string{keyMask, keyMask}, []int{0, 1}},
		{"the only name moved, one off", []Push{a, {URL: keyTwo, Disabled: true}}, []Push{p("", on, keyMask), p("a", off, keyMask)}, []string{keyMask, keyMask}, []int{0, 1}},
		{
			"the names swapped and a third switched off",
			[]Push{a, p("b", off, keyTwo), p("c", on, third)},
			[]Push{p("b", on, keyMask), p("a", off, keyMask), p("c", off, keyMask)},
			[]string{keyMask, keyMask, keyMask},
			[]int{0, 1, 2},
		},
		{
			"the names swapped and a third removed",
			[]Push{a, p("b", off, keyTwo), p("c", on, third)},
			[]Push{p("b", on, keyMask), p("a", off, keyMask)},
			[]string{keyMask, keyMask},
			[]int{0, 1},
		},
		{
			"named, one removed and the switches crossed",
			[]Push{a, p("b", off, keyTwo), p("c", on, third)},
			[]Push{p("b", on, keyMask), p("c", off, keyMask)},
			[]string{keyTwo, third},
			nil,
		},
		{
			"named, the switches crossed in place and two others moved",
			[]Push{a, p("b", off, keyTwo), p("c", on, third), p("d", off, fourth)},
			[]Push{p("a", off, keyMask), p("b", on, keyMask), p("d", off, keyMask), p("c", on, keyMask)},
			[]string{keyOne, keyTwo, fourth, third},
			nil,
		},
		{
			"two moved, only the one switched on out of its place",
			[]Push{a, p("b", off, keyTwo), p("c", off, third)},
			[]Push{p("a", off, keyMask), p("c", on, keyMask), p("b", off, keyMask)},
			[]string{keyMask, keyMask, keyMask},
			[]int{0, 1, 2},
		},
		{
			"two moved, only the one switched off out of its place",
			[]Push{p("a", off, keyOne), p("b", on, keyTwo), p("c", on, third)},
			[]Push{p("a", on, keyMask), p("c", off, keyMask), p("b", on, keyMask)},
			[]string{keyMask, keyMask, keyMask},
			[]int{0, 1, 2},
		},
		{"the names swapped, the switches equal", []Push{a, b}, []Push{p("b", on, keyMask), p("a", on, keyMask)}, []string{keyTwo, keyOne}, nil},
		{"named, reordered and one switched", []Push{a, p("b", off, keyTwo)}, []Push{p("b", on, keyMask), p("a", on, keyMask)}, []string{keyTwo, keyOne}, nil},
		{"a name of another form", []Push{p("a", on, other), {URL: keyOne}}, []Push{p("a", on, keyMask)}, []string{keyOne}, nil},
		{"the bare mask under a stored name", []Push{a}, []Push{p("a", on, "xxxxx")}, []string{"xxxxx"}, []int{0}},
	} {
		before := slices.Clone(c.sent)
		out, bad := KeepPushes(c.sent, c.stored)
		assert.Equal(t, c.want, out, c.name)
		assert.Equal(t, c.bad, bad, c.name)
		assert.Equal(t, before, c.sent, c.name)
	}
}

// Whatever the names of three targets that redact alike are and become, an
// edit of names alone never switches a target: each key keeps its switch, or
// the write is refused.
func TestKeepPushesNamesOnly(t *testing.T) {
	keys := []string{keyOne, keyTwo, "rtmp://h/live/sextant"}
	names := []string{"", "a", "b", "c"}
	list := func(n, switches int, url func(int) string) []Push {
		out := make([]Push, len(keys))
		for i := range out {
			out[i] = Push{URL: url(i), Name: names[n%len(names)], Disabled: switches>>i&1 == 1}
			n /= len(names)
		}
		return out
	}
	kept := 0
	for switches := range 8 {
		for was := range 64 {
			stored := list(was, switches, func(i int) string { return keys[i] })
			for becomes := range 64 {
				sent := list(becomes, switches, func(int) string { return keyMask })
				out, bad := KeepPushes(sent, stored)
				if len(bad) != 0 {
					require.NotEqual(t, was, becomes, "%v, unchanged", stored)
					continue
				}
				kept++
				for i, u := range out {
					at := slices.Index(keys, u)
					require.GreaterOrEqual(t, at, 0)
					require.Equal(t, stored[at].Disabled, sent[i].Disabled, "%v, sent %v: %v", stored, sent, out)
				}
			}
		}
	}
	assert.Greater(t, kept, 8*64)
}

// Three targets of names of their own keep their keys in any order, whichever
// of them are switched the same way too.
func TestKeepPushesReordered(t *testing.T) {
	keys := []string{keyOne, keyTwo, "rtmp://h/live/sextant"}
	for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		for was := range 8 {
			for becomes := range 8 {
				stored, sent, want := make([]Push, 3), make([]Push, 3), make([]string, 3)
				for i, u := range keys {
					stored[i] = Push{URL: u, Name: string(rune('a' + i)), Disabled: was>>i&1 == 1}
				}
				for i, at := range order {
					sent[i] = Push{URL: keyMask, Name: stored[at].Name, Disabled: becomes>>at&1 == 1}
					want[i] = keys[at]
				}
				out, bad := KeepPushes(sent, stored)
				if len(bad) != 0 {
					require.NotEqual(t, []int{0, 1, 2}, order)
					require.NotZero(t, was&^becomes, "%v, sent %v: none switched on", stored, sent)
					require.NotZero(t, becomes&^was, "%v, sent %v: none switched off", stored, sent)
					continue
				}
				require.Equal(t, want, out, "%v, sent %v", stored, sent)
			}
		}
	}
}

// A push keeps its key through a masked document that switches it, names it
// or moves it, in a stream and in a template.
func TestUnmaskPushSwitch(t *testing.T) {
	stored := unmaskStored()
	stored.Outputs.Push = []Push{{URL: keyOne, Name: "main"}, {URL: keyTwo, Name: "backup", Disabled: true}}
	sent := stored.Redacted()
	require.Equal(t, []Push{{URL: keyMask, Name: "main"}, {URL: keyMask, Name: "backup", Disabled: true}}, sent.Outputs.Push,
		"only the URL is hidden")
	slices.Reverse(sent.Outputs.Push)
	sent.Outputs.Push[0].Disabled = false
	want := []Push{{URL: keyTwo, Name: "backup"}, {URL: keyOne, Name: "main"}}

	got, err := sent.Unmask(&stored)
	require.NoError(t, err)
	assert.Equal(t, want, got.Outputs.Push)
	assert.Equal(t, ChangeOutputs, Diff(stored, got))
	require.NoError(t, got.Validate())

	crossed := stored.Redacted()
	for i := range crossed.Outputs.Push {
		crossed.Outputs.Push[i].Name = ""
		crossed.Outputs.Push[i].Disabled = !crossed.Outputs.Push[i].Disabled
	}
	refused := UnmaskError{MaskRefusal("outputs.push[0].url"), MaskRefusal("outputs.push[1].url")}
	_, err = crossed.Unmask(&stored)
	assert.Equal(t, refused, err)

	// The names swapped at once would switch the targets, and one by one, as
	// the how-to says, move no key.
	rename := func(first, second string) error {
		sent := stored.Redacted()
		sent.Outputs.Push[0].Name, sent.Outputs.Push[1].Name = first, second
		got, err := sent.Unmask(&stored)
		if err == nil {
			assert.Equal(t, []Push{{URL: keyOne, Name: first}, {URL: keyTwo, Name: second, Disabled: true}}, got.Outputs.Push)
			stored = got
		}
		return err
	}
	assert.Equal(t, refused, rename("backup", "main"))
	require.NoError(t, rename("new", "backup"))
	require.NoError(t, rename("new", "main"))
	require.NoError(t, rename("backup", "main"))
}
