package spec

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

func TestValidate(t *testing.T) {
	require.NoError(t, full().Validate(), "the full document")
	minimal := Stream{Name: "cam", Inputs: []Input{{URL: "udp://:5000"}}, Outputs: &Outputs{HLS: true}}
	require.NoError(t, minimal.Validate(), "the minimal document")

	long := "udp://h/" + strings.Repeat("a", MaxURLBytes-len("udp://h/"))
	rung := func(label string) Rendition {
		return Rendition{Label: label, Height: 360, BitrateKbps: 800}
	}
	nRungs := func(n int) []Rendition {
		r := make([]Rendition, n)
		for i := range r {
			r[i] = rung("r" + string(rune('a'+i)))
		}
		return r
	}
	nInputs := func(n int) []Input {
		in := make([]Input, n)
		for i := range in {
			in[i] = Input{URL: "udp://:" + string(rune('0'+i))}
		}
		return in
	}
	nPushes := func(n int) []Push {
		p := make([]Push, n)
		for i := range p {
			p[i] = Push{URL: "rtmp://h/live/k" + string(rune('a'+i))}
		}
		return p
	}

	ok := map[string]func(*Stream){
		"8 inputs":          func(s *Stream) { s.Inputs = nInputs(MaxInputs) },
		"input of 2048":     func(s *Stream) { s.Inputs[0].URL = long },
		"no layout":         func(s *Stream) { s.Layout = nil },
		"layout audio":      func(s *Stream) { s.Layout = []string{"audio"} },
		"8 renditions":      func(s *Stream) { s.Transcode.Renditions = nRungs(MaxRenditions) },
		"height 2":          func(s *Stream) { s.Transcode.Renditions[1].Height = 2 },
		"height 4320":       func(s *Stream) { s.Transcode.Renditions[1].Height = 4320 },
		"default encoder":   func(s *Stream) { s.Transcode.Renditions[1].Encoder = "" },
		"no watermark":      func(s *Stream) { s.Transcode.Watermark = nil },
		"image watermark":   func(s *Stream) { s.Transcode.Watermark = &Watermark{Image: "logo_v-2.png"} },
		"jpeg watermark":    func(s *Stream) { s.Transcode.Watermark = &Watermark{Image: "a.jpeg", Position: "c"} },
		"default position":  func(s *Stream) { s.Transcode.Watermark.Position = "" },
		"no transcode":      func(s *Stream) { s.Transcode = nil },
		"8 pushes":          func(s *Stream) { s.Outputs.Push = nPushes(MaxPushes) },
		"a push off, named": func(s *Stream) { s.Outputs.Push[0].Disabled, s.Outputs.Push[0].Name = true, "YouTube #1: backup" },
		"two of one name":   func(s *Stream) { s.Outputs.Push[0].Name, s.Outputs.Push[1].Name = "a", "a" },
		"a name of 64":      func(s *Stream) { s.Outputs.Push[0].Name = strings.Repeat("ộ", MaxPushName) },
		"push of 2048":      func(s *Stream) { s.Outputs.Push[0].URL = long },
		"duplicate inputs":  func(s *Stream) { s.Inputs[1] = s.Inputs[0] },
		"unmasked password": func(s *Stream) { s.Inputs[0].URL = "rtsp://user:pw@host/a" },
	}
	for name, edit := range ok {
		s := full()
		edit(&s)
		assert.NoError(t, s.Validate(), name)
	}

	for _, c := range []struct {
		name, field string
		edit        func(*Stream)
	}{
		{"bad name", "name", func(s *Stream) { s.Name = "Cam" }},
		{"device name", "name", func(s *Stream) { s.Name = "con" }},
		{"no inputs", "inputs", func(s *Stream) { s.Inputs = nil }},
		{"9 inputs", "inputs", func(s *Stream) { s.Inputs = nInputs(MaxInputs + 1) }},
		{"empty input", "inputs[1].url", func(s *Stream) { s.Inputs[1].URL = "" }},
		{"long input", "inputs[0].url", func(s *Stream) { s.Inputs[0].URL = long + "a" }},
		{"masked input", "inputs[1].url", func(s *Stream) { s.Inputs[1].URL = "rtsp://user:xxxxx@host/a" }},
		{"bad layout", "layout[1]", func(s *Stream) { s.Layout = []string{"video", "data"} }},
		{"repeated layout", "layout[1]", func(s *Stream) { s.Layout = []string{"audio", "audio"} }},
		{"no renditions, the audio encoded", "transcode.audio", func(s *Stream) { s.Transcode.Renditions = nil }},
		{"9 renditions", "transcode.renditions", func(s *Stream) { s.Transcode.Renditions = nRungs(MaxRenditions + 1) }},
		{"bad label", "transcode.renditions[2].label", func(s *Stream) { s.Transcode.Renditions[2].Label = "a_b" }},
		{"empty label", "transcode.renditions[0].label", func(s *Stream) { s.Transcode.Renditions[0].Label = "" }},
		{"device label", "transcode.renditions[0].label", func(s *Stream) { s.Transcode.Renditions[0].Label = "nul" }},
		{"repeated label", "transcode.renditions[2].label", func(s *Stream) { s.Transcode.Renditions[2].Label = "720" }},
		{"copy with height", "transcode.renditions[0]", func(s *Stream) { s.Transcode.Renditions[0].Height = 720 }},
		{"copy with bitrate", "transcode.renditions[0]", func(s *Stream) { s.Transcode.Renditions[0].BitrateKbps = 1 }},
		{"copy with max bitrate", "transcode.renditions[0]", func(s *Stream) { s.Transcode.Renditions[0].MaxBitrateKbps = 1 }},
		{"copy with b-frames", "transcode.renditions[0]", func(s *Stream) { s.Transcode.Renditions[0].BFrames = new(0) }},
		{"copy with preset", "transcode.renditions[0]", func(s *Stream) { s.Transcode.Renditions[0].Preset = "fast" }},
		{"copy with encoder", "transcode.renditions[0]", func(s *Stream) { s.Transcode.Renditions[0].Encoder = "x264" }},
		{"odd height", "transcode.renditions[1].height", func(s *Stream) { s.Transcode.Renditions[1].Height = 719 }},
		{"no height", "transcode.renditions[1]", func(s *Stream) { s.Transcode.Renditions[1].Height = 0 }},
		{"negative height", "transcode.renditions[1].height", func(s *Stream) { s.Transcode.Renditions[1].Height = -2 }},
		{"height 4322", "transcode.renditions[1].height", func(s *Stream) { s.Transcode.Renditions[1].Height = 4322 }},
		{"no bitrate", "transcode.renditions[2].bitrate_kbps", func(s *Stream) { s.Transcode.Renditions[2].BitrateKbps = 0 }},
		{"bad encoder", "transcode.renditions[2].encoder", func(s *Stream) { s.Transcode.Renditions[2].Encoder = "qsv" }},
		{"watermark both", "transcode.watermark", func(s *Stream) { s.Transcode.Watermark.Image = "logo.png" }},
		{"watermark neither", "transcode.watermark", func(s *Stream) { s.Transcode.Watermark = &Watermark{Position: "tl"} }},
		{"image path", "transcode.watermark.image", func(s *Stream) { s.Transcode.Watermark = &Watermark{Image: "../logo.png"} }},
		{"image type", "transcode.watermark.image", func(s *Stream) { s.Transcode.Watermark = &Watermark{Image: "logo.gif"} }},
		{"image case", "transcode.watermark.image", func(s *Stream) { s.Transcode.Watermark = &Watermark{Image: "Logo.png"} }},
		{"bad position", "transcode.watermark.position", func(s *Stream) { s.Transcode.Watermark.Position = "center" }},
		{"9 pushes", "outputs.push", func(s *Stream) { s.Outputs.Push = nPushes(MaxPushes + 1) }},
		{"empty push", "outputs.push[1].url", func(s *Stream) { s.Outputs.Push[1].URL = "" }},
		{"long push", "outputs.push[0].url", func(s *Stream) { s.Outputs.Push[0].URL = long + "a" }},
		{"repeated push", "outputs.push[1].url", func(s *Stream) { s.Outputs.Push[1] = s.Outputs.Push[0] }},
		{"empty push, off", "outputs.push[1].url", func(s *Stream) { s.Outputs.Push[1] = Push{Disabled: true, Name: "b"} }},
		{"masked push", "outputs.push[0].url", func(s *Stream) { s.Outputs.Push[0].URL = "rtmp://h/app/abxxxxx" }},
	} {
		s := full()
		c.edit(&s)
		err := s.Validate()
		if assert.Error(t, err, c.name) {
			assert.Contains(t, err.Error(), c.field+": ", c.name)
		}
	}
}

// The audio language is a BCP 47 tag by R-L2's syntax, kept as given, and
// needs a layout with audio.
func TestValidateAudioLanguage(t *testing.T) {
	long := "en-abcdefgh-abcdefgh-abcdefgh-abcde" // 35 bytes
	require.Len(t, long, 35)
	for _, v := range []string{"", "vi", "EN-us", "zh-Hant-TW", long} {
		s := full()
		s.AudioLanguage = Lang(v)
		require.NoError(t, s.Validate(), v)
		assert.Equal(t, v, *s.AudioLanguage, "kept as given")
	}
	for _, v := range []string{`vi",URI="x`, "vi\n", "english", "x-klingon", long + "f", "e"} {
		s := full()
		s.AudioLanguage = Lang(v)
		err := s.Validate()
		if assert.Error(t, err, v) {
			assert.Equal(t, "spec: validate: audio_language: "+Quote(v)+" is not a language tag (BCP 47), such as vi or en-US", err.Error(), v)
		}
	}

	s := full()
	s.Layout = []string{"video"}
	require.NoError(t, s.Validate(), "no audio, no language")
	s.AudioLanguage = Lang("vi")
	err := s.Validate()
	if assert.Error(t, err) {
		assert.Equal(t, "spec: validate: audio_language: the layout has no audio", err.Error())
	}
	s.Layout = []string{"audio"}
	require.NoError(t, s.Validate(), "audio only")
}

func TestValidateRejectsMaskedURL(t *testing.T) {
	s := full()
	s.Inputs[0].URL = "rtsp://user:xxxxx@host/a"
	err := s.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "inputs[0].url: ")

	s = full()
	s.Outputs.Push = []Push{{URL: "rtmp://h/app/abxxxxx"}}
	err = s.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "outputs.push[0].url: ")

	s = full()
	s.Inputs[0].URL = "rtsp://user:pw@host/a"
	require.NoError(t, s.Validate())
}

// The SRT passphrase is 10 to 79 bytes of the characters a URL carries
// unescaped, and needs the SRT output (R-T5). No error holds the value.
func TestSRTPassphraseValidate(t *testing.T) {
	const allowed = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._~-"
	cycle := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = allowed[i%len(allowed)]
		}
		return string(b)
	}
	doc := func(srt bool, passphrase string) Stream {
		s := full()
		s.Outputs.SRT, s.Outputs.SRTPassphrase = srt, passphrase
		return s
	}

	for _, p := range []string{"0123456789", "1234567890", "Aa0._~-Aa0._~-", cycle(79), cycle(66) + cycle(13), ""} {
		assert.NoError(t, doc(true, p).Validate(), "%d bytes", len(p))
	}
	require.NoError(t, doc(false, "").Validate())

	refuses := func(name string, srt bool, passphrase, want string) {
		err := doc(srt, passphrase).Validate()
		require.Error(t, err, name)
		assert.Equal(t, "spec: validate: outputs.srt_passphrase: "+want, err.Error(), name)
		if passphrase != "xxxxx" {
			assert.NotContains(t, err.Error(), passphrase, name)
		}
	}
	refuses("srt off", false, "Aa0._~-Aa0._~-", "needs outputs.srt")
	refuses("srt off and too short", false, "short", "needs outputs.srt")
	refuses("9 bytes", true, "Aa0._~-Aa", "9 bytes, want 10 to 79")
	refuses("1 byte", true, "A", "1 bytes, want 10 to 79")
	refuses("80 bytes", true, cycle(80), "80 bytes, want 10 to 79")
	refuses("the mask", true, "xxxxx", "holds the redaction mask, not the secret; send the real value")
	for _, c := range []string{" ", "\t", "+", "&", "#", "=", "%", "/", "?", ":", "@", "!", "é", "\x00", "\n", "\x7f", "\xff"} {
		p := "Qw3rtyUiopA"[:12-len(c)] + c
		require.Len(t, p, 12)
		refuses("a passphrase holding "+strconv.Quote(c), true, p,
			"holds a character outside A-Z, a-z, 0-9, '.', '_', '~' and '-'")
	}
	// Every byte of the allowed set is accepted, and no other byte is.
	for b := range 256 {
		err := doc(true, "Qw3rtyUiopA"+string([]byte{byte(b)})).Validate()
		assert.Equal(t, strings.IndexByte(allowed, byte(b)) >= 0, err == nil, "byte %#x", b)
	}

	// The bare mask is no URL: redact.Masked does not report a string
	// without "://", and checkURL refuses it all the same.
	s := full()
	s.Inputs[0].URL = "xxxxx"
	require.EqualError(t, s.Validate(),
		"spec: validate: inputs[0].url: holds the redaction mask, not the secret; send the real value")
	s = full()
	s.Outputs.Push[0].URL = "xxxxx"
	require.EqualError(t, s.Validate(),
		"spec: validate: outputs.push[0].url: holds the redaction mask, not the secret; send the real value")
}

// A message quotes at most 64 bytes of a value, on a rune boundary.
func TestQuote(t *testing.T) {
	assert.Equal(t, `"cam"`, Quote("cam"))
	assert.Equal(t, `"a\nb"`, Quote("a\nb"))
	exact := strings.Repeat("x", 64)
	assert.Equal(t, `"`+exact+`"`, Quote(exact))
	assert.Equal(t, `"`+exact+`"…`, Quote(exact+"y"))
	assert.Equal(t, `"`+strings.Repeat("x", 63)+`"…`, Quote(strings.Repeat("x", 63)+"é!"), "no half rune")

	named := func(name string) Stream {
		return Stream{Name: name, Inputs: []Input{{URL: "udp://:5000"}}, Outputs: &Outputs{HLS: true}}
	}
	long := named("cam")
	long.Name = strings.Repeat("x", 100_000)
	err := long.Validate()
	require.Error(t, err)
	assert.Less(t, len(err.Error()), 200)
	for _, edit := range []func(*Stream){
		func(s *Stream) { s.Layout = []string{long.Name} },
		func(s *Stream) { s.Transcode = &Transcode{Renditions: []Rendition{{Label: long.Name}}} },
		func(s *Stream) {
			s.Transcode = &Transcode{Renditions: []Rendition{{Label: "a", Height: 720, BitrateKbps: 800, Encoder: long.Name}}}
		},
		func(s *Stream) {
			s.Transcode = &Transcode{
				Renditions: []Rendition{{Label: "a", Height: 720, BitrateKbps: 800}},
				Watermark:  &Watermark{Image: long.Name},
			}
		},
		func(s *Stream) {
			s.Transcode = &Transcode{
				Renditions: []Rendition{{Label: "a", Height: 720, BitrateKbps: 800}},
				Watermark:  &Watermark{Text: "t", Position: long.Name},
			}
		},
	} {
		sp := named("cam")
		edit(&sp)
		err := sp.Validate()
		require.Error(t, err)
		assert.Less(t, len(err.Error()), 250, err.Error()[:100])
	}
}

func TestValidateNoFallback(t *testing.T) {
	encoded := func(encoder string) Stream {
		s := full()
		s.Transcode.Renditions = []Rendition{
			{Label: "720", Height: 720, BitrateKbps: 3000, Encoder: encoder, NoFallback: true},
		}
		return s
	}
	require.NoError(t, encoded("nvenc").Validate())
	for _, enc := range []string{"", "x264"} {
		err := encoded(enc).Validate()
		if assert.Error(t, err, enc) {
			assert.Contains(t, err.Error(), "transcode.renditions[0].no_fallback: needs encoder nvenc", enc)
		}
	}

	s := full()
	s.Transcode.Renditions[0].NoFallback = true
	err := s.Validate()
	if assert.Error(t, err) {
		assert.Contains(t, err.Error(), "transcode.renditions[0]: a copy rendition sets nothing but its label")
	}
}

func TestValidateFont(t *testing.T) {
	text := func(font string) Stream {
		s := full()
		s.Transcode.Watermark = &Watermark{Text: "on air", Font: font}
		return s
	}
	for _, font := range []string{"noto-sans.ttf", "a_b-c.otf", strings.Repeat("a", 64) + ".ttf"} {
		assert.NoError(t, text(font).Validate(), font)
	}
	for _, font := range []string{
		"Noto.ttf", "x.ttc", "x.woff", "../x.ttf", "x.png", "_x.ttf", ".ttf", "x.TTF",
		strings.Repeat("a", 65) + ".ttf",
	} {
		err := text(font).Validate()
		if assert.Error(t, err, font) {
			assert.Contains(t, err.Error(), "transcode.watermark.font: "+Quote(font)+" is not a ttf or otf asset name", font)
		}
	}

	s := full()
	s.Transcode.Watermark = &Watermark{Image: "logo.png", Font: "noto-sans.ttf"}
	err := s.Validate()
	if assert.Error(t, err) {
		assert.Contains(t, err.Error(), "transcode.watermark.font: needs text")
	}
}

func TestCheckHeaderMap(t *testing.T) {
	// For inputs, checkHeaders is the map check under "inputs[i].headers"
	// with nothing reserved: each kind of row of TestValidateInputOptions
	// gives the same text both ways, the field after the prefix.
	many := make(map[string]string, MaxHeaders+1)
	for i := range MaxHeaders + 1 {
		many["X-H"+strconv.Itoa(i)] = "v"
	}
	rows := []struct {
		h    map[string]string
		want string // after "inputs[i].headers"; "" passes
	}{
		{nil, ""},
		{map[string]string{"Authorization": "Bearer x"}, ""},
		{many, ": 17 headers, want at most 16"},
		{map[string]string{"": "v"}, ": a header name is not a token"},
		{map[string]string{"a b": "v"}, ": a header name is not a token"},
		{map[string]string{"Bearer SECRETVALUE": "v"}, ": a header name is not a token"},
		{map[string]string{strings.Repeat("n", MaxHeaderNameBytes+1): "v"}, ": a header name is 65 bytes, want at most 64"},
		{map[string]string{"X-A": "v", "x-a": "w"}, `["x-a"]: is repeated (names are compared without case)`},
		{map[string]string{"A": ""}, `["A"]: the value is empty`},
		{map[string]string{"A": " x"}, `["A"]: the value starts or ends with a space or a tab`},
		{map[string]string{"A": "a\r\nb"}, `["A"]: the value holds a byte other than visible ASCII, a space or a tab`},
		{map[string]string{"A": strings.Repeat("v", MaxHeaderValueBytes+1)}, `["A"]: the value is 2049 bytes, want at most 2048`},
		{map[string]string{"A": redact.Mask}, `["A"]: ` + maskNotSecret},
		{map[string]string{"A": "Bearer " + redact.Mask}, `["A"]: ` + maskWordNotSecret},
		{map[string]string{"Host": "v"}, `["Host"]: ` + forbiddenText},
		{map[string]string{"if-range": "v"}, `["if-range"]: ` + forbiddenText},
	}
	for _, r := range rows {
		for _, i := range []int{0, 3} {
			prefix := fmt.Sprintf("inputs[%d].headers", i)
			for _, err := range []error{checkHeaders(i, r.h), CheckHeaderMap(prefix, r.h, nil)} {
				if r.want == "" {
					assert.NoError(t, err, "%v", r.h)
				} else if assert.Error(t, err, "%v", r.h) {
					assert.Equal(t, prefix+r.want, err.Error())
				}
			}
		}
	}

	const field = "webhooks.targets[1] (ops).headers"
	reserved := []string{"content-type", "x-openstreamer-"}
	for _, name := range []string{"X-OpenStreamer-Timestamp", "Content-Type", "content-type", "x-openstreamer-", "Host", "If-Match"} {
		err := CheckHeaderMap(field, map[string]string{name: "SECRETVALUE"}, reserved)
		if assert.Error(t, err, name) {
			assert.Equal(t, field+`["`+name+`"]: `+forbiddenText, err.Error())
		}
	}
	for _, name := range []string{"X-Api-Key", "X-OpenStreamer", "Content-Types", "X-Content-Type"} {
		assert.NoError(t, CheckHeaderMap(field, map[string]string{name: "v"}, reserved), name)
	}
	err := CheckHeaderMap(field, map[string]string{"X-Api-Key": "SECRETVALUE "}, reserved)
	require.Error(t, err)
	assert.Equal(t, field+`["X-Api-Key"]: the value starts or ends with a space or a tab`, err.Error())
	err = CheckHeaderMap(field, many, reserved)
	require.Error(t, err)
	assert.Equal(t, field+": 17 headers, want at most 16", err.Error())

	assert.Equal(t, `p["X-A"]`, HeaderFieldIn("p", "X-A"))
	assert.Equal(t, "p", HeaderFieldIn("p", "a b"))
	assert.Equal(t, "p", HeaderFieldIn("p", strings.Repeat("n", MaxHeaderNameBytes+1)))
	assert.Equal(t, HeaderField(4, "X-A"), HeaderFieldIn("inputs[4].headers", "X-A"))
}

// The transcode block is four units: renditions, audio, watermark and
// video (TestValidateVideoOptions). A transcode without renditions (absent
// or []) is no ladder: it takes a copy audio or none, and a watermark that
// is off or none.
func TestValidateTranscodeUnits(t *testing.T) {
	passthrough := func(tr *Transcode) Stream {
		s := full()
		s.Transcode = tr
		return s
	}
	ok := map[string]*Transcode{
		"renditions [] alone":            {Renditions: []Rendition{}},
		"renditions [] and a copy audio": {Renditions: []Rendition{}, Audio: &Audio{Copy: true}},
		"no renditions and a copy audio": {Audio: &Audio{Copy: true}},
		"nothing":                        {},
	}
	for name, tr := range ok {
		s := passthrough(tr)
		require.NoError(t, s.Validate(), name)
		assert.Nil(t, s.Ladder(), name)
		assert.Equal(t, []string{"cam"}, s.Served(), name)
	}

	s := passthrough(&Transcode{Renditions: []Rendition{}, Audio: &Audio{BitrateKbps: 128}})
	require.EqualError(t, s.Validate(),
		"spec: validate: transcode.audio: encoding audio needs transcode.renditions; add a copy rendition to keep the source video")
	s = passthrough(&Transcode{Audio: &Audio{}})
	require.EqualError(t, s.Validate(),
		"spec: validate: transcode.audio: encoding audio needs transcode.renditions; add a copy rendition to keep the source video",
		"audio {} encodes with the defaults")
	s = passthrough(&Transcode{Renditions: []Rendition{}, Watermark: &Watermark{Text: "x"}})
	require.EqualError(t, s.Validate(), "spec: validate: transcode.watermark: needs transcode.renditions")
	s = passthrough(&Transcode{Watermark: &Watermark{Image: "logo.png"}})
	require.EqualError(t, s.Validate(), "spec: validate: transcode.watermark: needs transcode.renditions")

	// A copy audio that sets other fields is accepted, as at HEAD (D4).
	s = full()
	s.Transcode.Audio = &Audio{Copy: true, BitrateKbps: 128}
	require.NoError(t, s.Validate())

	// A ladder without an audio key encodes with the defaults.
	s = full()
	s.Transcode.Audio = nil
	require.NoError(t, s.Validate())
	assert.Equal(t, Audio{}, s.AudioOf())

	// Without a video block, or without a transcode, its settings are off.
	assert.Equal(t, VideoOptions{}, s.VideoOf())
	assert.Equal(t, VideoOptions{}, Stream{}.VideoOf())
	s.Transcode.Video = &VideoOptions{Deinterlace: "tff", KeyframeIntervalSec: 2}
	assert.Equal(t, VideoOptions{Deinterlace: "tff", KeyframeIntervalSec: 2}, s.VideoOf())

	s = full()
	for i := range MaxRenditions + 1 - len(s.Transcode.Renditions) {
		s.Transcode.Renditions = append(s.Transcode.Renditions, Rendition{Label: "c" + strconv.Itoa(i), Copy: true})
	}
	require.EqualError(t, s.Validate(), "spec: validate: transcode.renditions: 9 renditions, want 1 to 8")
}

// transcode.watermark {} is off: valid with or without renditions, and it
// draws nothing. A watermark that sets other fields and neither text nor
// image is refused.
func TestValidateWatermarkOff(t *testing.T) {
	s := full()
	s.Transcode.Watermark = &Watermark{}
	require.NoError(t, s.Validate(), "with renditions")
	assert.False(t, s.Watermarked())
	assert.Nil(t, s.Assets())

	s.Transcode = &Transcode{Renditions: []Rendition{}, Watermark: &Watermark{}}
	require.NoError(t, s.Validate(), "renditions []")
	s.Transcode = &Transcode{Watermark: &Watermark{}}
	require.NoError(t, s.Validate(), "no renditions key")

	s = full()
	assert.True(t, s.Watermarked())
	s.Transcode.Watermark = &Watermark{Image: "logo.png"}
	assert.True(t, s.Watermarked())
	s.Transcode = nil
	assert.False(t, s.Watermarked())

	s = full()
	s.Transcode.Watermark = &Watermark{Position: "tr"}
	require.EqualError(t, s.Validate(), "spec: validate: transcode.watermark: set exactly one of text and image, or nothing")
	s.Transcode = &Transcode{Watermark: &Watermark{Position: "tr"}}
	require.EqualError(t, s.Validate(), "spec: validate: transcode.watermark: set exactly one of text and image, or nothing", "alone")
}

// audio_language is a pointer: nil and "" declare none; a set tag is
// checked as at HEAD.
func TestLanguagePointer(t *testing.T) {
	s := full()
	s.AudioLanguage = nil
	require.NoError(t, s.Validate())
	assert.Empty(t, s.Language())
	s.AudioLanguage = Lang("")
	require.NoError(t, s.Validate())
	assert.Empty(t, s.Language())
	s.Layout = []string{"video"}
	require.NoError(t, s.Validate(), `"" with a layout without audio`)

	s = full()
	s.AudioLanguage = Lang("vi")
	require.NoError(t, s.Validate())
	assert.Equal(t, "vi", s.Language())

	s.AudioLanguage = Lang("xx-!!")
	require.EqualError(t, s.Validate(),
		`spec: validate: audio_language: "xx-!!" is not a language tag (BCP 47), such as vi or en-US`)

	tag := Lang("en")
	*tag = "fr"
	assert.Equal(t, "fr", *tag, "Lang returns a pointer of its own")
}

// The rules of a push's name, and that switching a target off exempts it
// from none: it holds its place in the list, its URL included.
func TestValidatePushNameAndSwitch(t *testing.T) {
	for _, c := range []struct {
		name, want string
		edit       func(p []Push)
	}{
		{"the same URL, one off", "url: repeated", func(p []Push) { p[1] = Push{URL: p[0].URL, Disabled: true, Name: "b"} }},
		{"65 characters", "name: 65 characters, want at most 64", func(p []Push) { p[1].Name = strings.Repeat("ộ", MaxPushName+1) }},
		{"a line break", "name: holds a control character", func(p []Push) { p[1].Name = "a\nb" }},
		{"not UTF-8", "name: is not UTF-8", func(p []Push) { p[1].Name = "a\xff" }},
		{"not UTF-8 and long", "name: 300 bytes, want at most 256", func(p []Push) { p[1].Name = strings.Repeat("\xff", 300) }},
		{"a URL", "name: holds a URL; the target's address goes in url", func(p []Push) { p[1].Name = "to rtmp://h/live/secretkey" }},
		{"only spaces", "name: is blank; leave it out for none", func(p []Push) { p[1].Name = " \u00a0 " }},
		{"the mask", "name: holds the redaction mask, not a name", func(p []Push) { p[1].Name = redact.Mask }},
	} {
		s := full()
		c.edit(s.Outputs.Push)
		assert.EqualError(t, s.Validate(), "spec: validate: outputs.push[1]."+c.want, c.name)
	}
}
