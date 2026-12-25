package spec

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// prefixTemplate is a valid open prefix template.
func prefixTemplate() Template {
	return Template{
		Name:       "cams",
		Prefixes:   []string{"cams", "x/hd"},
		MaxStreams: 50,
		Inputs:     []Input{{URL: PublishURL}},
		Outputs:    &Outputs{HLS: true},
	}
}

func TestTemplateValidate(t *testing.T) {
	require.NoError(t, Template{Name: "t"}.Validate(), "no inputs: shape only")
	require.NoError(t, tmplFull().Validate())
	require.NoError(t, prefixTemplate().Validate())
	require.NoError(t, Template{Name: "t", Transcode: &Transcode{Audio: &Audio{BitrateKbps: 96}}}.Validate(),
		"an encoded audio without renditions: a stream may write them")
	require.NoError(t, Template{Name: "t", Transcode: &Transcode{Watermark: &Watermark{Text: "x"}}}.Validate())
	require.NoError(t, Template{Name: "t", AudioLanguage: Lang("vi"), Layout: []string{"video"}}.Validate(),
		"the language against the layout is a resolved stream's rule")
	require.NoError(t, Template{Name: "t", Inputs: []Input{{URL: PublishURL}}, PublishAuth: true}.Validate(),
		"publish_auth without prefixes is config's check")
	require.NoError(t, Template{Name: "t", Thumbnail: &Thumbnail{}}.Validate(), "thumbnail {}: off, and valid")

	// A stream's thumbnail is still judged when it runs, not by Validate
	// (frozen behaviour).
	s := full()
	s.Thumbnail = &Thumbnail{Quality: 1000}
	require.NoError(t, s.Validate())

	nine := make([]string, 9)
	for i := range nine {
		nine[i] = strings.Repeat("a", i+1)
	}
	listen := func(u string) bool { return strings.Contains(u, "mode=listen") }
	for _, c := range []struct {
		name, want string
		edit       func(*Template)
		listen     func(string) bool
	}{
		{"name", `name: "Bad" is not a valid name`, func(tm *Template) { tm.Name = "Bad" }, nil},
		{"push repeated", "outputs.push[1].url: repeated", func(tm *Template) {
			tm.Prefixes, tm.Outputs = nil, &Outputs{Push: []Push{{URL: "rtmp://a/b"}, {URL: "rtmp://a/b"}}}
		}, nil},
		{"input url", "inputs[1].url: empty", func(tm *Template) { tm.Inputs = append(tm.Inputs, Input{}) }, nil},
		{"nine inputs", "inputs: 9 inputs, want at most 8", func(tm *Template) {
			tm.Prefixes = nil
			tm.Inputs = make([]Input, 9)
		}, nil},
		{"layout", `layout[0]: "data" is neither video nor audio`, func(tm *Template) { tm.Layout = []string{"data"} }, nil},
		{"language", `audio_language: "!" is not a language tag (BCP 47), such as vi or en-US`, func(tm *Template) { tm.AudioLanguage = Lang("!") }, nil},
		{"rendition", `transcode.renditions[0].label: "A" is not a valid label`, func(tm *Template) {
			tm.Transcode = &Transcode{Renditions: []Rendition{{Label: "A", Copy: true}}}
		}, nil},
		{"watermark", "transcode.watermark: set exactly one of text and image, or nothing", func(tm *Template) {
			tm.Transcode = &Transcode{Watermark: &Watermark{Position: "c"}}
		}, nil},
		{"dvr", "dvr.max_size_mb: needs dvr.retention_hours", func(tm *Template) { tm.DVR = &DVR{MaxSizeMB: 200} }, nil},
		{"passphrase", "outputs.srt_passphrase: needs outputs.srt", func(tm *Template) {
			tm.Outputs = &Outputs{SRTPassphrase: "0123456789"}
		}, nil},
		{"no publish", "inputs: a template with prefixes needs one publish:// input", func(tm *Template) {
			tm.Inputs = []Input{{URL: "udp://:5000"}}
		}, nil},
		{"no inputs", "inputs: a template with prefixes needs one publish:// input", func(tm *Template) { tm.Inputs = nil }, nil},
		{"two publish", "inputs[1].url: publish:// is repeated", func(tm *Template) {
			tm.Inputs = []Input{{URL: PublishURL}, {URL: PublishURL}}
		}, nil},
		{"two publish, no prefixes", "inputs[1].url: publish:// is repeated", func(tm *Template) {
			tm.Prefixes = nil
			tm.Inputs = []Input{{URL: PublishURL}, {URL: PublishURL}}
		}, nil},
		{
			"listen", "inputs[1]: a template with prefixes cannot hold a listen input: every runtime stream would claim it",
			func(tm *Template) { tm.Inputs = append(tm.Inputs, Input{URL: "rtmp://:1936/live/x?mode=listen"}) }, listen,
		},
		{"push", "outputs.push: a template with prefixes cannot push: every runtime stream would push to the same target", func(tm *Template) {
			tm.Outputs = &Outputs{Push: []Push{{URL: "rtmp://a/b"}}}
		}, nil},
		{"nine prefixes", "prefixes: 9 prefixes, want at most 8", func(tm *Template) { tm.Prefixes = nine }, nil},
		{"bad prefix", `prefixes[1]: "a-b" is not segments of a-z and 0-9 joined by /`, func(tm *Template) { tm.Prefixes[1] = "a-b" }, nil},
		{"overlapping prefixes", "prefixes[1]: overlaps prefixes[0]", func(tm *Template) { tm.Prefixes[1] = "cams/hd" }, nil},
		{"max_streams -1", "max_streams: -1, want 0 to 1000", func(tm *Template) { tm.MaxStreams = -1 }, nil},
		{"max_streams 1001", "max_streams: 1001, want 0 to 1000", func(tm *Template) { tm.MaxStreams = 1001 }, nil},
		{"thumbnail quality", "thumbnail: quality 1000 out of range 0..100", func(tm *Template) {
			tm.Thumbnail = &Thumbnail{Quality: 1000}
		}, nil},
		{"thumbnail height", "thumbnail: height 1 must be even, 2..720", func(tm *Template) {
			tm.Thumbnail = &Thumbnail{IntervalSec: 5, Height: 1}
		}, nil},
		{"thumbnail interval", "thumbnail: interval -1 out of range 0..3600", func(tm *Template) {
			tm.Thumbnail = &Thumbnail{IntervalSec: -1}
		}, nil},
	} {
		tm := prefixTemplate()
		c.edit(&tm)
		err := tm.ValidateWith(c.listen)
		if assert.Error(t, err, c.name) {
			assert.Equal(t, "spec: validate: "+c.want, err.Error(), c.name)
		}
	}

	tm := prefixTemplate()
	tm.Inputs = append(tm.Inputs, Input{URL: "rtmp://:1936/live/x?mode=listen"})
	require.NoError(t, tm.Validate(), "nil knows no listen input")
	tm.Prefixes = nil
	require.NoError(t, tm.ValidateWith(listen), "a listen input without prefixes")
	tm = prefixTemplate()
	tm.Prefixes = nil
	tm.Outputs = &Outputs{Push: []Push{{URL: "rtmp://a/b"}}}
	require.NoError(t, tm.Validate(), "a push without prefixes")
}

func TestTemplateMethods(t *testing.T) {
	assert.True(t, prefixTemplate().AcceptsPublish())
	assert.False(t, tmplFull().AcceptsPublish())

	tm := tmplFull()
	tm.Prefixes = []string{"cams"}
	tm.Inputs[0].URL = "rtsp://u:pw@h/a"
	tm.Outputs.Push[0].URL = "rtmp://h/live/key?token=abc"
	r := tm.Redacted()
	assert.NotContains(t, r.Inputs[0].URL, "pw")
	assert.Equal(t, redact.Mask, r.Inputs[0].Headers["X-A"])
	assert.Equal(t, redact.Mask, r.Outputs.SRTPassphrase)
	assert.NotContains(t, r.Outputs.Push[0].URL, "abc")
	assert.Equal(t, "rtsp://u:pw@h/a", tm.Inputs[0].URL, "the receiver is unchanged")
	assert.Equal(t, "b", tm.Inputs[0].Headers["X-A"])
	assert.Equal(t, "template-secret", tm.Outputs.SRTPassphrase)
	r.Prefixes[0] = "x"
	assert.Equal(t, "cams", tm.Prefixes[0], "a deep copy")
	assert.Equal(t, tm.Name, r.Name)
	assert.Equal(t, tm.Transcode, r.Transcode)
	assert.NotSame(t, tm.Transcode, r.Transcode)

	assert.Equal(t, []string{"logo.png"}, tmplFull().Assets())
	tm.Transcode.Watermark = &Watermark{Text: "x", Font: "a.ttf"}
	assert.Equal(t, []string{"a.ttf"}, tm.Assets())
	assert.Nil(t, Template{Name: "t"}.Assets())
}

// TestTemplateUnitsCarried: units and withUnits carry every unit field of
// Template, read by reflection, and Redacted, built on them, shares
// nothing with its receiver: a unit they forgot would come back unmasked
// and shared.
func TestTemplateUnitsCarried(t *testing.T) {
	own := map[string]bool{"Name": true, "Prefixes": true, "PublishAuth": true, "MaxStreams": true}
	tm := tmplFull()
	tv := reflect.ValueOf(tm)
	sv := reflect.ValueOf(tm.units())
	back := reflect.ValueOf(Template{}.withUnits(tm.units()))
	for i := range tv.NumField() {
		name := tv.Type().Field(i).Name
		if own[name] {
			continue
		}
		require.False(t, tv.Field(i).IsZero(), "tmplFull writes %s", name)
		assert.Equal(t, tv.Field(i).Interface(), sv.FieldByName(name).Interface(), "units carries %s", name)
		assert.Equal(t, tv.Field(i).Interface(), back.Field(i).Interface(), "withUnits carries %s", name)
	}

	tm.Prefixes = []string{"cams"}
	before := mustJSON(t, tm)
	r := tm.Redacted()
	scribble(t, &r)
	assert.JSONEq(t, string(before), string(mustJSON(t, tm)), "Redacted shares nothing with its receiver")
}

// TestTemplateUnitsMatchStream: a template's units are Stream's fields of
// the same names, types and tags, and every unit of Stream is one.
func TestTemplateUnitsMatchStream(t *testing.T) {
	own := map[string]bool{"Name": true, "Prefixes": true, "PublishAuth": true, "MaxStreams": true}
	tt, st := reflect.TypeFor[Template](), reflect.TypeFor[Stream]()
	units := 0
	for i := range tt.NumField() {
		f := tt.Field(i)
		assert.Equal(t, f.Tag.Get("json"), f.Tag.Get("yaml"), "%s", f.Name)
		if own[f.Name] {
			continue
		}
		units++
		sf, ok := st.FieldByName(f.Name)
		if assert.True(t, ok, "Stream has no %s", f.Name) {
			assert.Equal(t, sf.Type, f.Type, "%s", f.Name)
			assert.Equal(t, sf.Tag, f.Tag, "%s", f.Name)
		}
	}
	assert.Equal(t, st.NumField()-6, units, "every unit of Stream (all but name, title, description, tags, disabled and template)")
	for _, name := range []string{"Title", "Description", "Tags"} {
		_, ok := tt.FieldByName(name)
		assert.False(t, ok, "%s is a stream's own", name)
	}
	_, ok := tt.FieldByName("Template")
	assert.False(t, ok, "templates do not chain")
}

func TestValidPrefix(t *testing.T) {
	for _, p := range []string{"cams", "a/b/c/d", "a1", strings.Repeat("a", 61), "abc/" + strings.Repeat("d", 57)} {
		assert.NoError(t, ValidPrefix(p), p)
	}
	for _, p := range []string{
		"", "/cams", "cams/", "a//b", "Cams", "a-b", "a/b/c/d/e", "a_b", "a b", "cams/x.y",
		strings.Repeat("a", 62),
		"abc/" + strings.Repeat("d", 58),
		strings.Repeat("a", 20) + "/" + strings.Repeat("b", 20) + "/" + strings.Repeat("c", 20), // 62 joined
	} {
		assert.Error(t, ValidPrefix(p), p)
	}
	err := ValidPrefix("abc/" + strings.Repeat("d", 58))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "62 bytes, want at most 61")
	assert.EqualError(t, ValidPrefix("a/b/c/d/e"), `"a/b/c/d/e" has 5 segments, want 1 to 4`)
	assert.EqualError(t, ValidPrefix(""), "empty")
}

func TestPrefixesOverlap(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"cams", "cams", true},
		{"cams", "cams/hd", true},
		{"cams/hd", "cams", true},
		{"media", "media/live", true},
		{"cams", "camsx", false},
		{"cams/hd", "cams/sd", false},
		{"cams/h", "cams/hd", false},
		{"live", "media/live", false},
	} {
		assert.Equal(t, c.want, PrefixesOverlap(c.a, c.b), "%s %s", c.a, c.b)
	}
}

// TestJoinNameUnique: for every two publishes, to <P>/<s1> and <Q>/<s2>,
// whose prefixes are one prefix or do not overlap, the names differ unless
// the publishes are the same (R-TP8).
func TestJoinNameUnique(t *testing.T) {
	segs := []string{"a", "b", "ab", "a0", "0"}
	var prefixes []string
	var grow func(p string, depth int)
	grow = func(p string, depth int) {
		if depth == 3 {
			return
		}
		for _, s := range segs {
			q := s
			if p != "" {
				q = p + "/" + s
			}
			require.NoError(t, ValidPrefix(q))
			prefixes = append(prefixes, q)
			grow(q, depth+1)
		}
	}
	grow("", 0)
	names := []string{"a", "b", "a-b", "b-a", "ab", "0", "a-0-b", "cam1"}
	checked := 0
	for _, p := range prefixes {
		for _, q := range prefixes {
			if p != q && PrefixesOverlap(p, q) {
				continue
			}
			for _, s1 := range names {
				for _, s2 := range names {
					if JoinName(p, s1) == JoinName(q, s2) {
						assert.True(t, p == q && s1 == s2, "%s/%s and %s/%s are both %s", p, s1, q, s2, JoinName(p, s1))
					}
					checked++
				}
			}
		}
	}
	assert.Greater(t, checked, 100000)
	assert.Equal(t, "cams-cam1", JoinName("cams", "cam1"))
	assert.Equal(t, "x-hd-cam9", JoinName("x/hd", "cam9"))
}
