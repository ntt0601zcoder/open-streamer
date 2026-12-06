package spec

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tmplFull is a template that writes every unit, each unlike full()'s.
func tmplFull() Template {
	return Template{
		Name:          "t",
		Inputs:        []Input{{URL: "srt://h:9000", TimeoutSec: 7, PIDs: []int{300}, Headers: map[string]string{"X-A": "b"}}},
		Layout:        []string{"video"},
		AudioLanguage: Lang("vi"),
		Transcode: &Transcode{
			Renditions: []Rendition{
				{Label: "1080", Height: 1080, BitrateKbps: 6000},
				{Label: "480", Height: 480, BitrateKbps: 1200},
				{Label: "240", Height: 240, BitrateKbps: 400},
			},
			Audio:     &Audio{BitrateKbps: 96},
			Watermark: &Watermark{Image: "logo.png", Position: "tr"},
		},
		Thumbnail: &Thumbnail{IntervalSec: 5},
		DVR:       &DVR{RetentionHours: 48},
		Outputs: &Outputs{
			HLS: true, DASH: true, SRT: true, PlayAuth: true, SRTPassphrase: "template-secret",
			Push: []Push{{URL: "rtmp://t/live/k"}},
		},
	}
}

// transcodeField returns field f of s's transcode; nil without one.
func transcodeField(s Stream, f func(*Transcode) any) any {
	if s.Transcode == nil {
		return nil
	}
	return f(s.Transcode)
}

// unitRow is one unit of X13: own writes it on a stream, get reads it.
type unitRow struct {
	path string // the JSON field path
	own  func(*Stream)
	get  func(Stream) any
}

// resolveUnits are the units of X13, one row each (TestResolveCoversEveryField).
var resolveUnits = []unitRow{
	{"inputs", func(s *Stream) { s.Inputs = []Input{{URL: "udp://:5000"}} }, func(s Stream) any { return s.Inputs }},
	{"layout", func(s *Stream) { s.Layout = []string{"audio"} }, func(s Stream) any { return s.Layout }},
	{"audio_language", func(s *Stream) { s.AudioLanguage = Lang("en") }, func(s Stream) any { return s.AudioLanguage }},
	{
		"transcode.renditions",
		func(s *Stream) { s.Transcode = &Transcode{Renditions: []Rendition{{Label: "src", Copy: true}}} },
		func(s Stream) any { return transcodeField(s, func(t *Transcode) any { return t.Renditions }) },
	},
	{
		"transcode.audio",
		func(s *Stream) { s.Transcode = &Transcode{Audio: &Audio{Copy: true}} },
		func(s Stream) any { return transcodeField(s, func(t *Transcode) any { return t.Audio }) },
	},
	{
		"transcode.watermark",
		func(s *Stream) { s.Transcode = &Transcode{Watermark: &Watermark{Text: "x"}} },
		func(s Stream) any { return transcodeField(s, func(t *Transcode) any { return t.Watermark }) },
	},
	{"thumbnail", func(s *Stream) { s.Thumbnail = &Thumbnail{IntervalSec: 30} }, func(s Stream) any { return s.Thumbnail }},
	{"dvr", func(s *Stream) { s.DVR = &DVR{RetentionHours: 2} }, func(s Stream) any { return s.DVR }},
	{"outputs", func(s *Stream) { s.Outputs = &Outputs{HLS: true} }, func(s Stream) any { return s.Outputs }},
}

func TestResolveUnits(t *testing.T) {
	tm := tmplFull()
	for _, u := range resolveUnits {
		t.Run(u.path, func(t *testing.T) {
			own := Stream{Name: "cam", Template: "t"}
			u.own(&own)
			r := Resolve(own, &tm)
			assert.Equal(t, u.get(own), u.get(r), "a unit the stream writes is its own, whole")
			for _, o := range resolveUnits {
				if o.path != u.path {
					assert.Equal(t, o.get(tm.units()), o.get(r), "%s: a unit it omits is the template's", o.path)
				}
			}
			r = Resolve(Stream{Name: "cam", Template: "t"}, &tm)
			assert.Equal(t, u.get(tm.units()), u.get(r), "the stream omits it")
		})
	}

	own := Stream{Name: "cam"}
	resolveUnits[3].own(&own)
	r := Resolve(own, &tm)
	assert.Len(t, r.Ladder(), 1, "a list of 3 in the template, of 1 in the stream: 1")

	own = Stream{Name: "cam", Transcode: &Transcode{Audio: &Audio{Copy: true}}}
	r = Resolve(own, &tm)
	assert.Equal(t, tm.Transcode.Renditions, r.Transcode.Renditions, "transcode {audio} keeps the template's renditions")
	assert.Equal(t, tm.Transcode.Watermark, r.Transcode.Watermark, "and its watermark")
	assert.Equal(t, &Audio{Copy: true}, r.Transcode.Audio)
	assert.NotSame(t, own.Transcode, r.Transcode, "a fresh transcode")
	assert.NotSame(t, tm.Transcode, r.Transcode, "a fresh transcode")
	assert.Nil(t, own.Transcode.Renditions, "the stream is unchanged")

	r = Resolve(Stream{Name: "cam", Transcode: &Transcode{}}, &Template{Name: "t"})
	assert.Equal(t, &Transcode{}, r.Transcode, "a transcode only the stream has")
	r = Resolve(Stream{Name: "cam"}, &Template{Name: "t"})
	assert.Nil(t, r.Transcode, "neither has one")
}

// scribble changes every element, value and pointee of s's units in place,
// through whatever s shares.
func scribble(s Stream) {
	for i := range s.Inputs {
		s.Inputs[i].URL += "x"
		for j := range s.Inputs[i].PIDs {
			s.Inputs[i].PIDs[j]++
		}
		for k := range s.Inputs[i].Headers {
			s.Inputs[i].Headers[k] += "x"
		}
	}
	for i := range s.Layout {
		s.Layout[i] += "x"
	}
	if s.AudioLanguage != nil {
		*s.AudioLanguage += "x"
	}
	if s.Transcode != nil {
		for i := range s.Transcode.Renditions {
			s.Transcode.Renditions[i].Label += "x"
		}
		if s.Transcode.Audio != nil {
			s.Transcode.Audio.BitrateKbps++
		}
		if s.Transcode.Watermark != nil {
			s.Transcode.Watermark.Position += "x"
		}
	}
	if s.Thumbnail != nil {
		s.Thumbnail.Height++
	}
	if s.DVR != nil {
		s.DVR.MaxSizeMB++
	}
	if s.Outputs != nil {
		s.Outputs.RTMP = !s.Outputs.RTMP
		for i := range s.Outputs.Push {
			s.Outputs.Push[i].URL += "x"
		}
	}
}

func TestResolveSharesNothing(t *testing.T) {
	audioOnly := Stream{Name: "cam", Transcode: &Transcode{Audio: &Audio{Copy: true}}}
	for name, s := range map[string]Stream{
		"the stream writes every unit": full(),
		"it writes none":               {Name: "cam", Template: "t"},
		"it writes transcode {audio}":  audioOnly,
	} {
		tm := tmplFull()
		r := Resolve(s, &tm)
		ownBefore := s.clone()
		scribble(r)
		assert.Equal(t, ownBefore, s, "%s: changing the result leaves the stream", name)
		assert.Equal(t, tmplFull(), tm, "%s: and the template", name)
		want := r.clone()
		scribble(s)
		scribble(tm.units())
		assert.Equal(t, want, r, "%s: changing the stream and the template after leaves the result", name)
	}

	s, tm := full(), tmplFull()
	_ = Resolve(s, &tm)
	assert.Equal(t, full(), s, "Resolve changes neither argument")
	assert.Equal(t, tmplFull(), tm)
}

// TestResolveCoversEveryField: every unit of Stream, and every unit of its
// Transcode, has a row in resolveUnits. A new field fails here until it is
// made a unit in Resolve and X13 (or added to the stream's own fields with
// a reason).
func TestResolveCoversEveryField(t *testing.T) {
	own := []string{"name", "disabled", "template"}
	var paths []string
	jsonName := func(f reflect.StructField) string {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		return name
	}
	typ := reflect.TypeFor[Stream]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		name := jsonName(f)
		switch {
		case slices.Contains(own, name):
		case f.Type == reflect.TypeFor[*Transcode]():
			tt := reflect.TypeFor[Transcode]()
			for j := range tt.NumField() {
				paths = append(paths, name+"."+jsonName(tt.Field(j)))
			}
		default:
			paths = append(paths, name)
		}
	}
	rows := make([]string, 0, len(resolveUnits))
	for _, u := range resolveUnits {
		rows = append(rows, u.path)
	}
	for _, p := range paths {
		assert.Contains(t, rows, p, "the field %s has no Resolve row: make it a unit in Resolve, X13 and resolveUnits", p)
	}
	for _, r := range rows {
		assert.Contains(t, paths, r, "the row %s names no field", r)
	}
}

func TestResolveOffValues(t *testing.T) {
	base := Stream{Name: "cam", Template: "t"}
	with := func(f func(*Stream)) Stream {
		s := base.clone()
		f(&s)
		return s
	}
	tm := Template{Name: "t", Inputs: []Input{{URL: "udp://:5000"}}, DVR: &DVR{RetentionHours: 24}}
	assert.False(t, Resolve(with(func(s *Stream) { s.DVR = &DVR{} }), &tm).Recorded(), "dvr {}")
	assert.True(t, Resolve(base, &tm).Recorded(), "no dvr")

	tm = Template{Name: "t", Thumbnail: &Thumbnail{IntervalSec: 5}}
	assert.False(t, Resolve(with(func(s *Stream) { s.Thumbnail = &Thumbnail{} }), &tm).Thumbnails(), "thumbnail {}")
	assert.True(t, Resolve(base, &tm).Thumbnails())

	tm = Template{Name: "t", AudioLanguage: Lang("vi")}
	assert.Empty(t, Resolve(with(func(s *Stream) { s.AudioLanguage = Lang("") }), &tm).Language(), `audio_language ""`)
	assert.Equal(t, "vi", Resolve(base, &tm).Language())

	tm = Template{Name: "t", Outputs: &Outputs{HLS: true, DASH: true}}
	assert.Equal(t, Outputs{}, Resolve(with(func(s *Stream) { s.Outputs = &Outputs{} }), &tm).Out(), "outputs {}")
	assert.Equal(t, Outputs{HLS: true, DASH: true}, Resolve(base, &tm).Out())

	ladder := []Rendition{{Label: "720", Height: 720, BitrateKbps: 3000}}
	tm = Template{
		Name: "t", Inputs: []Input{{URL: "udp://:5000"}},
		Transcode: &Transcode{Renditions: ladder, Audio: &Audio{BitrateKbps: 128}},
	}
	noLadder := with(func(s *Stream) { s.Transcode = &Transcode{Renditions: []Rendition{}} })
	r := Resolve(noLadder, &tm)
	assert.Nil(t, r.Ladder(), "renditions []")
	assert.Equal(t, Audio{BitrateKbps: 128}, r.AudioOf(), "the template's audio resolves")
	require.Error(t, r.Validate())
	assert.Contains(t, r.Validate().Error(), "transcode.audio: encoding audio needs transcode.renditions")
	tm.Transcode.Audio = &Audio{Copy: true}
	r = Resolve(noLadder, &tm)
	assert.Nil(t, r.Ladder())
	require.NoError(t, r.Validate(), "a copy audio without a ladder")
	assert.NoError(t, Resolve(base, &tm).Validate())

	tm = Template{
		Name: "t", Inputs: []Input{{URL: "udp://:5000"}},
		Transcode: &Transcode{Renditions: ladder, Watermark: &Watermark{Text: "x"}},
	}
	r = Resolve(with(func(s *Stream) { s.Transcode = &Transcode{Watermark: &Watermark{}} }), &tm)
	assert.False(t, r.Watermarked(), "watermark {}")
	assert.Equal(t, ladder, r.Ladder(), "the ladder stays the template's")
	assert.True(t, Resolve(base, &tm).Watermarked())

	tm = Template{Name: "t", Layout: []string{"video"}}
	assert.Equal(t, []string{"video", "audio"},
		Resolve(with(func(s *Stream) { s.Layout = []string{"video", "audio"} }), &tm).Layout, "layout [video, audio]")
}

func TestResolveLists(t *testing.T) {
	tm := Template{Name: "t", Inputs: []Input{{URL: "udp://:5000"}}, Layout: []string{"audio"}}
	for _, in := range [][]Input{nil, {}} {
		r := Resolve(Stream{Name: "cam", Inputs: in}, &tm)
		assert.Equal(t, tm.Inputs, r.Inputs, "inputs %#v", in)
	}
	for _, l := range [][]string{nil, {}} {
		r := Resolve(Stream{Name: "cam", Layout: l}, &tm)
		assert.Equal(t, []string{"audio"}, r.Layout, "layout %#v", l)
	}
	r := Resolve(Stream{Name: "cam", Layout: []string{"video", "audio"}}, &tm)
	assert.Equal(t, []string{"video", "audio"}, r.Layout)
	own := []Input{{URL: "rtsp://a/b"}, {URL: "rtsp://c/d"}}
	r = Resolve(Stream{Name: "cam", Inputs: own}, &tm)
	assert.Equal(t, own, r.Inputs, "the stream's inputs, whole")

	r = Resolve(Stream{Name: "cam", Inputs: []Input{}}, &Template{Name: "t"})
	assert.Empty(t, r.Inputs, "neither has inputs")
}

func TestResolveNotSticky(t *testing.T) {
	tm := Template{Name: "t", Outputs: &Outputs{HLS: true, PlayAuth: true, SRT: true, SRTPassphrase: "P-secret-123"}}
	r := Resolve(Stream{Name: "cam", Outputs: &Outputs{HLS: true}}, &tm)
	assert.False(t, r.Out().PlayAuth, "play_auth is inside outputs")
	assert.Empty(t, r.Out().SRTPassphrase, "srt_passphrase too")
	assert.False(t, r.Out().SRT)
	assert.True(t, r.Out().HLS)

	r = Resolve(Stream{Name: "cam"}, &tm)
	assert.Equal(t, *tm.Outputs, r.Out(), "no outputs: the template's whole")
	assert.True(t, r.Out().PlayAuth)
	assert.Equal(t, "P-secret-123", r.Out().SRTPassphrase)
}

func TestResolveNil(t *testing.T) {
	s := full()
	s.Template = "t"
	assert.Equal(t, s, Resolve(s, nil))

	s.Outputs = nil
	r := Resolve(s, nil)
	require.NotNil(t, r.Outputs, "Outputs filled")
	assert.Equal(t, Outputs{}, *r.Outputs)
	assert.Equal(t, "t", r.Template, "Template kept")
	r.Outputs = nil
	assert.Equal(t, s, r)

	r = Resolve(s, &Template{Name: "t"})
	assert.Equal(t, Outputs{}, *r.Outputs, "a template without outputs")
}

func TestSameKeepsPresence(t *testing.T) {
	a, b := full(), full()
	a.DVR, b.DVR = nil, &DVR{}
	assert.False(t, a.Same(b), "dvr nil vs {}")
	assert.NotEqual(t, a.ETag(), b.ETag())
	assert.Equal(t, ChangeNone, Diff(a, b))

	a, b = full(), full()
	a.Layout, b.Layout = nil, []string{"video", "audio"}
	assert.False(t, a.Same(b), "layout nil vs [video, audio]")
	assert.NotEqual(t, a.ETag(), b.ETag())
	assert.Equal(t, ChangeNone, Diff(a, b))

	a, b = full(), full()
	a.Inputs, b.Inputs = nil, []Input{}
	assert.True(t, a.Same(b), "nil vs empty inputs")
	assert.Equal(t, a.ETag(), b.ETag())

	a, b = full(), full()
	b.Template = "t"
	assert.False(t, a.Same(b), "template")
	assert.True(t, full().Same(full()))
	b = full()
	b.Outputs.HLS = false
	assert.False(t, full().Same(b))
}

func TestDiffIgnoresTemplate(t *testing.T) {
	a, b := full(), full()
	a.Template, b.Template = "t", "u"
	assert.Equal(t, ChangeNone, Diff(a, b))
	b.Template = ""
	assert.Equal(t, ChangeNone, Diff(a, b))
	assert.Equal(t, "t", a.Template, "Diff leaves its arguments as they were")
}

func TestValidatePublishOnce(t *testing.T) {
	s := Stream{Name: "cam", Inputs: []Input{{URL: PublishURL}, {URL: PublishURL}}}
	err := s.Validate()
	require.Error(t, err)
	assert.Equal(t, "spec: validate: inputs[1].url: publish:// is repeated", err.Error())

	s.Inputs = []Input{{URL: "udp://:5000"}, {URL: PublishURL}}
	require.NoError(t, s.Validate())
	assert.True(t, s.Publishes())
	s.Inputs = []Input{{URL: "udp://:5000"}}
	assert.False(t, s.Publishes())

	assert.True(t, IsPublishURL("publish://"))
	for _, u := range []string{"PUBLISH://", "publish://x", "publish:", " publish://", ""} {
		assert.False(t, IsPublishURL(u), u)
	}
}

func TestValidateTemplateKey(t *testing.T) {
	s := full()
	s.Template = "cams"
	require.NoError(t, s.Validate())
	s.Template = "Cams"
	err := s.Validate()
	require.Error(t, err)
	assert.Equal(t, `spec: validate: template: "Cams" is not a valid name`, err.Error())
}
