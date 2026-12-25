package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// tmplYAML is a template entry named name with extra lines (already
// indented by 4), indented for the templates sequence.
func tmplYAML(name string, extra ...string) string {
	s := "  - name: " + name + "\n"
	for _, e := range extra {
		s += e + "\n"
	}
	return s
}

// bareStream is a stream entry named name with only the extra lines.
func bareStream(name string, extra ...string) string { return tmplYAML(name, extra...) }

// lineOf is the 1-based line of text on which sub first starts.
func lineOf(t *testing.T, text, sub string) int {
	t.Helper()
	i := strings.Index(text, sub)
	require.GreaterOrEqual(t, i, 0, "%q is not in the text", sub)
	return strings.Count(text[:i], "\n") + 1
}

// errTexts parses text strictly, which must fail with Errors, and returns
// their texts.
func errTexts(t *testing.T, text string, opt Options) []string {
	t.Helper()
	_, err := Parse([]byte(text), opt)
	var es Errors
	require.ErrorAs(t, err, &es, "%v", err)
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Error()
	}
	return out
}

// An open template with prefixes: the shape every prefix row starts from.
const (
	udpInput     = "    inputs:\n      - url: udp://239.0.0.1:1234"
	publishInput = "    inputs:\n      - url: publish://"
	capped5      = "    max_streams: 5"
)

func TestTemplatesParse(t *testing.T) {
	text := head() + "templates:\n" +
		tmplYAML("t1", udpInput, "    outputs: {hls: true}", "    dvr: {retention_hours: 2}") +
		tmplYAML("t2", "    prefixes: [cams]", capped5, publishInput, "    outputs: {hls: true}") +
		"streams:\n" +
		bareStream("a", "    template: t1") +
		streamYAML("b", "    template: t1", "    dvr: {}") +
		streamYAML("c")
	p := parseOK(t, text)

	require.Len(t, p.Templates, 2)
	assert.Equal(t, []string{"cams"}, p.Templates["t2"].Prefixes)
	assert.Equal(t, 5, p.Templates["t2"].MaxStreams)
	require.Len(t, p.Doc.Templates, 2)
	assert.Equal(t, "t1", p.Doc.Templates[0].Name)
	assert.Equal(t, "t2", p.Doc.Templates[1].Name)

	// The streams are kept raw: nothing of t1 is filled in.
	require.Len(t, p.Doc.Streams, 3)
	a, b, c := p.Doc.Streams[0], p.Doc.Streams[1], p.Doc.Streams[2]
	assert.Equal(t, "t1", a.Template)
	assert.Empty(t, a.Inputs)
	assert.Nil(t, a.Outputs)
	assert.Nil(t, a.DVR)
	assert.Equal(t, &spec.DVR{}, b.DVR)
	assert.Nil(t, b.Outputs)

	// Resolved fills them from the template, and keeps what a stream wrote.
	ra := p.Resolved(a)
	assert.Equal(t, "udp://239.0.0.1:1234", ra.Inputs[0].URL)
	assert.True(t, ra.Out().HLS)
	assert.Equal(t, 2, ra.DVR.RetentionHours)
	assert.Equal(t, "t1", ra.Template)
	rb := p.Resolved(b)
	assert.Equal(t, "rtmp://src.example/live/b", rb.Inputs[0].URL)
	assert.Equal(t, &spec.DVR{}, rb.DVR)
	rc := p.Resolved(c)
	assert.NotNil(t, rc.Outputs, "Resolve fills Outputs")
	assert.False(t, rc.Out().HLS)
	// A template the document does not keep: the stream as it is.
	assert.Empty(t, p.Resolved(spec.Stream{Name: "x", Template: "nope"}).Inputs)

	// A document without templates has none, and its Templates is empty.
	p = parseOK(t, head()+"streams:\n"+streamYAML("c"))
	assert.Empty(t, p.Templates)
	assert.Nil(t, p.Doc.Templates)
}

func TestStreamValidatedResolved(t *testing.T) {
	// The template's inputs make the stream whole.
	text := head() + "templates:\n" + tmplYAML("t", udpInput) + "streams:\n" + bareStream("a", "    template: t")
	parseOK(t, text)

	// Without the template, the stream has no input.
	text = head() + "streams:\n" + bareStream("a", "    outputs: {hls: true}")
	assert.Equal(t, []string{fmt.Sprintf("streams[0] (a): line %d: inputs: 0 inputs, want 1 to 8", lineOf(t, text, "  - name: a"))},
		errTexts(t, text, testOpt))

	// A drawing watermark from the template, and the stream's own "no
	// ladder": the resolved stream is refused, though each is valid alone.
	text = head() + "templates:\n" +
		tmplYAML("t", udpInput, "    transcode:", "      watermark: {text: hello}") +
		"streams:\n" + bareStream("a", "    template: t", "    transcode: {renditions: []}")
	assert.Equal(t, []string{fmt.Sprintf("streams[0] (a): line %d: transcode.watermark: needs transcode.renditions", lineOf(t, text, "  - name: a"))},
		errTexts(t, text, testOpt))

	// play_auth from the template needs the secret, as a stream's own.
	text = head() + "templates:\n" + tmplYAML("t", udpInput, "    outputs: {hls: true, play_auth: true}") +
		"streams:\n" + bareStream("a", "    template: t")
	assert.Equal(t, []string{fmt.Sprintf("streams[0] (a): line %d: outputs.play_auth: needs sessions.token_secret", lineOf(t, text, "  - name: a"))},
		errTexts(t, text, testOpt))
	parseOK(t, text+sessionsYAML("token_secret: "+testSecret))
	// The stream that writes its own outputs is not protected (no sticky
	// field).
	parseOK(t, head()+"templates:\n"+tmplYAML("t", udpInput, "    outputs: {hls: true, play_auth: true}")+
		"streams:\n"+bareStream("a", "    template: t", "    outputs: {hls: true}"))
}

func TestTemplateRefs(t *testing.T) {
	text := head() + "templates:\n" + tmplYAML("t", udpInput) + "streams:\n" +
		bareStream("a", "    template: t") + streamYAML("b", "    template: x")
	assert.Equal(t, []string{fmt.Sprintf(`streams[1] (b): line %d: template: no template named "x"`, lineOf(t, text, "  - name: b"))},
		errTexts(t, text, testOpt))

	// A write that removes a template the streams name: one error per
	// stream.
	text = head() + "templates:\n" + tmplYAML("t", udpInput) + "streams:\n" +
		streamYAML("a", "    template: t") + streamYAML("b") + streamYAML("c", "    template: t")
	parseOK(t, text)
	removed := strings.Replace(text, "templates:\n"+tmplYAML("t", udpInput), "", 1)
	assert.Equal(t, []string{
		fmt.Sprintf(`streams[0] (a): line %d: template: no template named "t"`, lineOf(t, removed, "  - name: a")),
		fmt.Sprintf(`streams[2] (c): line %d: template: no template named "t"`, lineOf(t, removed, "  - name: c")),
	}, errTexts(t, removed, testOpt))

	// A template left out under a name that is no name: quoted.
	text = head() + "templates:\n" + tmplYAML("Bad X", udpInput) + "streams:\n" + streamYAML("a", `    template: "Bad X"`)
	assert.Equal(t, []string{
		`templates[0] ("Bad X").name: "Bad X" is not a valid name`,
		fmt.Sprintf(`streams[0] (a): line %d: template: "Bad X" was left out`, lineOf(t, text, "  - name: a")),
	}, errTexts(t, text, testOpt))

	// A template name is not a stream name: a stream may share it.
	parseOK(t, head()+"templates:\n"+tmplYAML("t", udpInput)+"streams:\n"+bareStream("t", "    template: t"))
}

func TestTemplateErrors(t *testing.T) {
	secret := sessionsYAML("token_secret: " + testSecret)
	many := "templates:\n"
	for i := range spec.MaxTemplates + 1 {
		many += tmplYAML(fmt.Sprintf("t%d", i), udpInput)
	}
	for _, tc := range []struct {
		name string
		text string // after head()
		want []string
	}{
		{
			name: "a key no template has",
			text: "templates:\n" + tmplYAML("t", udpInput, "    colour: red"),
			want: []string{"templates[0] (t): line 10: field colour not found in type spec.Template"},
		},
		{
			name: "a node-tree rule",
			text: "templates:\n" + tmplYAML("t", udpInput, "    max_streams: 0x10"),
			want: []string{"templates[0] (t): line 10: " + msgNumber},
		},
		{
			name: "a name that is no name",
			text: "templates:\n" + tmplYAML("Bad", udpInput),
			want: []string{`templates[0] ("Bad").name: "Bad" is not a valid name`},
		},
		{
			name: "a prefix overlapping one of its own",
			text: "templates:\n" + tmplYAML("t", "    prefixes: [cams, cams/hd]", capped5, publishInput),
			want: []string{"templates[0] (t).prefixes[1]: overlaps prefixes[0]"},
		},
		{
			name: "a prefix with a dash",
			text: "templates:\n" + tmplYAML("t", "    prefixes: [my-cams]", capped5, publishInput),
			want: []string{`templates[0] (t).prefixes[0]: "my-cams" is not segments of a-z and 0-9 joined by /`},
		},
		{
			name: "prefixes without publish://",
			text: "templates:\n" + tmplYAML("t", "    prefixes: [cams]", capped5, udpInput),
			want: []string{"templates[0] (t).inputs: a template with prefixes needs one publish:// input"},
		},
		{
			name: "prefixes and a push",
			text: "templates:\n" + tmplYAML("t", "    prefixes: [cams]", capped5, publishInput, "    outputs: {push: [{url: rtmp://h/live/k}]}"),
			want: []string{"templates[0] (t).outputs.push: a template with prefixes cannot push: every runtime stream would push to the same target"},
		},
		{
			name: "publish_auth and max_streams without prefixes",
			text: "templates:\n" + tmplYAML("t", "    publish_auth: true", capped5, udpInput),
			want: []string{"templates[0] (t).publish_auth: needs prefixes", "templates[0] (t).max_streams: needs prefixes"},
		},
		{
			name: "an open template without a cap",
			text: "templates:\n" + tmplYAML("cams", "    prefixes: [cams]", publishInput),
			want: []string{"templates[0] (cams).max_streams: an open template needs a cap (1 to 1000)"},
		},
		{
			name: "an open template over the cap",
			text: "templates:\n" + tmplYAML("cams", "    prefixes: [cams]", "    max_streams: 1001", publishInput),
			want: []string{"templates[0] (cams).max_streams: an open template needs a cap (1 to 1000)"},
		},
		{
			name: "a closed template over the cap",
			text: secret + "templates:\n" + tmplYAML("cams", "    prefixes: [cams]", "    publish_auth: true", "    max_streams: 1001", publishInput),
			want: []string{"templates[0] (cams).max_streams: 1001, want 0 to 1000"},
		},
		{
			name: "a repeated name",
			text: "templates:\n" + tmplYAML("t", udpInput) + tmplYAML("u", udpInput) + tmplYAML("t", udpInput),
			want: []string{`templates[2] (t).name: "t" is repeated (templates[0])`},
		},
		{
			name: "a prefix overlapping another template's",
			text: "templates:\n" +
				tmplYAML("a", "    prefixes: [x, cams]", capped5, publishInput) +
				tmplYAML("c", "    prefixes: [other]", capped5, publishInput) +
				tmplYAML("b", "    prefixes: [cams/hd, y]", capped5, publishInput),
			want: []string{"templates[2] (b).prefixes[0]: overlaps templates[0] (a).prefixes[1]"},
		},
		{
			name: "a prefix that is the default apps",
			text: "templates:\n" + tmplYAML("t", "    prefixes: [live/cams]", capped5, publishInput),
			want: []string{
				"templates[0] (t).prefixes[0]: overlaps server.rtmp.app",
				"templates[0] (t).prefixes[0]: overlaps server.rtsp.app",
				"templates[0] (t).prefixes[0]: overlaps server.srt.app",
			},
		},
		{
			name: "a prefix holding an app of two segments",
			text: "server:\n  rtmp:\n    app: media/live\ntemplates:\n" + tmplYAML("t", "    prefixes: [cams, media]", capped5, publishInput),
			want: []string{"templates[0] (t).prefixes[1]: overlaps server.rtmp.app"},
		},
		{
			name: "more than MaxTemplates",
			text: many,
			want: []string{"templates: 101 templates, want at most 100"},
		},
		{
			name: "publish_auth without a secret",
			text: "templates:\n" + tmplYAML("t", "    prefixes: [cams]", "    publish_auth: true", publishInput),
			want: []string{"templates[0] (t).publish_auth: needs sessions.token_secret"},
		},
		{
			name: "play_auth on a prefix template without a secret",
			text: "templates:\n" + tmplYAML("t", "    prefixes: [cams]", capped5, publishInput, "    outputs: {hls: true, play_auth: true}"),
			want: []string{"templates[0] (t).outputs.play_auth: needs sessions.token_secret"},
		},
		{
			name: "publish_auth and play_auth without a secret",
			text: "templates:\n" + tmplYAML("t", "    prefixes: [cams]", "    publish_auth: true", publishInput, "    outputs: {hls: true, play_auth: true}"),
			want: []string{
				"templates[0] (t).publish_auth: needs sessions.token_secret",
				"templates[0] (t).outputs.play_auth: needs sessions.token_secret",
			},
		},
		{
			name: "a probe that is invalid",
			text: "templates:\n" + tmplYAML("t", "    prefixes: [cams]", capped5, publishInput, "    transcode:", "      watermark: {text: hi}"),
			want: []string{"templates[0] (t): a runtime stream of it would be invalid: transcode.watermark: needs transcode.renditions"},
		},
		{
			name: "a probe with a language and no audio",
			text: "templates:\n" + tmplYAML("t", "    prefixes: [cams]", capped5, publishInput, "    layout: [video]", "    audio_language: vi"),
			want: []string{"templates[0] (t): a runtime stream of it would be invalid: audio_language: "},
		},
		{
			name: "every failure of one template",
			text: "templates:\n" + tmplYAML("a", "    prefixes: [cams]", capped5, publishInput) +
				tmplYAML("a", "    prefixes: [cams/x, live]", "    publish_auth: true", publishInput, "    transcode:", "      watermark: {text: hi}"),
			want: []string{
				`templates[1] (a).name: "a" is repeated (templates[0])`,
				"templates[1] (a).prefixes[0]: overlaps templates[0] (a).prefixes[0]",
				"templates[1] (a).prefixes[1]: overlaps server.rtmp.app",
				"templates[1] (a).prefixes[1]: overlaps server.rtsp.app",
				"templates[1] (a).prefixes[1]: overlaps server.srt.app",
				"templates[1] (a).publish_auth: needs sessions.token_secret",
				"templates[1] (a): a runtime stream of it would be invalid: transcode.watermark: needs transcode.renditions",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := errTexts(t, head()+tc.text, testOpt)
			require.Len(t, got, len(tc.want), "%q", got)
			for i, w := range tc.want {
				if strings.HasSuffix(w, ": ") {
					assert.True(t, strings.HasPrefix(got[i], w), "%q, want a prefix %q", got[i], w)
				} else {
					assert.Equal(t, w, got[i])
				}
				assert.Contains(t, got[i], "templates")
			}
		})
	}

	// What passes: prefixes clear of the apps, a cap, and a closed
	// template with the secret and no cap.
	parseOK(t, head()+"templates:\n"+tmplYAML("t", "    prefixes: [cams, livex, a/b/c/d]", capped5, publishInput))
	parseOK(t, head()+secret+"templates:\n"+tmplYAML("t", "    prefixes: [cams]", "    publish_auth: true", publishInput))
	parseOK(t, head()+"server:\n  rtmp:\n    app: media/live\n  rtsp:\n    app: rtsp\n  srt:\n    app: srt\ntemplates:\n"+
		tmplYAML("t", "    prefixes: [live, media/x]", capped5, publishInput))
	parseOK(t, head()+secret+"templates:\n"+tmplYAML("t", "    prefixes: [cams]", capped5, publishInput, "    outputs: {hls: true, play_auth: true}"))
	parseOK(t, head()+"templates:\n"+tmplYAML("t", "    prefixes: [cams]", "    max_streams: 1000", publishInput))
	parseOK(t, head()+"templates:\n"+tmplYAML("t", "    prefixes: [cams]", "    max_streams: 1", publishInput))
	parseOK(t, head()+"templates: []\n")
}

func TestListensUsed(t *testing.T) {
	text := head() + "templates:\n" + tmplYAML("t", "    prefixes: [cams]", capped5,
		"    inputs:", "      - url: publish://", "      - url: rtmp://0.0.0.0:1936/app/k?mode=listen")
	opt := testOpt
	var asked []string
	opt.Listens = func(url string) bool {
		asked = append(asked, url)
		return strings.HasSuffix(url, "?mode=listen")
	}
	assert.Equal(t, []string{"templates[0] (t).inputs[1]: a template with prefixes cannot hold a listen input: every runtime stream would claim it"},
		errTexts(t, text, opt))
	assert.Contains(t, asked, "rtmp://0.0.0.0:1936/app/k?mode=listen")

	// nil knows no listen input.
	parseOK(t, text)
	// A template without prefixes may hold one.
	_, err := Parse([]byte(head()+"templates:\n"+tmplYAML("t", "    inputs:", "      - url: rtmp://0.0.0.0:1936/app/k?mode=listen")), opt)
	require.NoError(t, err)
}

func TestTemplatesLenient(t *testing.T) {
	text := head() + "templates:\n" +
		tmplYAML("good", udpInput) +
		tmplYAML("bad", "    publish_auth: true", udpInput) +
		tmplYAML("worse", udpInput, "    colour: red") +
		"streams:\n" +
		bareStream("a", "    template: bad") +
		bareStream("b", "    template: good") +
		streamYAML("c", "    template: bad") +
		streamYAML("d") +
		streamYAML("e", "    template: worse")
	p, skipped, err := ParseLenient([]byte(text), testOpt)
	require.NoError(t, err)
	require.Len(t, p.Doc.Templates, 1)
	assert.Equal(t, "good", p.Doc.Templates[0].Name)
	assert.Equal(t, []string{"good"}, keys(p.Templates))
	require.Len(t, p.Doc.Streams, 2)
	assert.Equal(t, "b", p.Doc.Streams[0].Name)
	assert.Equal(t, "d", p.Doc.Streams[1].Name)
	want := []string{
		"templates[1] (bad).publish_auth: needs prefixes",
		fmt.Sprintf("templates[2] (worse): line %d: field colour not found in type spec.Template", lineOf(t, text, "    colour")),
		fmt.Sprintf("streams[0] (a): line %d: template: bad was left out", lineOf(t, text, "  - name: a")),
		fmt.Sprintf("streams[2] (c): line %d: template: bad was left out", lineOf(t, text, "  - name: c")),
		fmt.Sprintf("streams[4] (e): line %d: template: worse was left out", lineOf(t, text, "  - name: e")),
	}
	got := make([]string, len(skipped))
	for i, e := range skipped {
		got[i] = e.Error()
	}
	assert.Equal(t, want, got)
	// Parse reports the same, in the same order.
	assert.Equal(t, want, errTexts(t, text, testOpt))

	// A template's node-tree violation skips it alone, and is reported
	// before every stream's.
	text = head() + "templates:\n" + tmplYAML("t", udpInput, "    max_streams: 0x1") + tmplYAML("u", udpInput) +
		"streams:\n" + streamYAML("a", "    colour: &x red") + bareStream("b", "    template: t") + bareStream("c", "    template: u")
	p, skipped, err = ParseLenient([]byte(text), testOpt)
	require.NoError(t, err)
	assert.Equal(t, []string{"u"}, keys(p.Templates))
	require.Len(t, p.Doc.Streams, 1)
	assert.Equal(t, "c", p.Doc.Streams[0].Name)
	require.Len(t, skipped, 3)
	assert.Equal(t, fmt.Sprintf("templates[0] (t): line %d: %s", lineOf(t, text, "0x1"), msgNumber), skipped[0].Error())
	assert.Equal(t, fmt.Sprintf("streams[0] (a): line %d: %s", lineOf(t, text, "&x"), msgAnchor), skipped[1].Error())
	assert.Equal(t, fmt.Sprintf("streams[1] (b): line %d: template: t was left out", lineOf(t, text, "  - name: b")), skipped[2].Error())

	// Too many templates is no entry's error: the start fails.
	many := head() + "templates:\n"
	for i := range spec.MaxTemplates + 1 {
		many += tmplYAML(fmt.Sprintf("t%d", i), udpInput)
	}
	_, _, err = ParseLenient([]byte(many), testOpt)
	require.EqualError(t, err, "templates: 101 templates, want at most 100")

	// A templates section that is no list is the YAML library's error.
	_, _, err = ParseLenient([]byte(head()+"templates: {a: 1}\n"), testOpt)
	var se *SyntaxError
	require.ErrorAs(t, err, &se)
}

func keys(m map[string]spec.Template) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestPublishNeedsSecret(t *testing.T) {
	secret := sessionsYAML("token_secret: " + testSecret)

	// A configured stream with publish://, its own or its template's.
	text := head() + "streams:\n" + bareStream("a", publishInput)
	assert.Equal(t, []string{fmt.Sprintf("streams[0] (a): line %d: inputs[0].url: publish:// needs sessions.token_secret", lineOf(t, text, "  - name: a"))},
		errTexts(t, text, testOpt))
	parseOK(t, text+secret)

	text = head() + "templates:\n" + tmplYAML("t", "    inputs:", "      - url: udp://239.0.0.1:1234", "      - url: publish://") +
		"streams:\n" + bareStream("a", "    template: t")
	assert.Equal(t, []string{fmt.Sprintf("streams[0] (a): line %d: inputs[1].url: publish:// needs sessions.token_secret", lineOf(t, text, "  - name: a"))},
		errTexts(t, text, testOpt))
	parseOK(t, text+secret)
	// The stream's own inputs replace the template's.
	parseOK(t, head()+"templates:\n"+tmplYAML("t", publishInput)+"streams:\n"+streamYAML("a", "    template: t"))

	// A publish_auth template needs it too.
	text = head() + "templates:\n" + tmplYAML("t", "    prefixes: [cams]", "    publish_auth: true", publishInput)
	assert.Equal(t, []string{"templates[0] (t).publish_auth: needs sessions.token_secret"}, errTexts(t, text, testOpt))
	parseOK(t, text+secret)

	// An open template does not: its probe is not a configured stream.
	parseOK(t, head()+"templates:\n"+tmplYAML("t", "    prefixes: [cams]", capped5, publishInput))
}

func TestTemplatesRoundTrip(t *testing.T) {
	text := []byte(head() + "templates:\n" + tmplYAML("t", udpInput, "    dvr: {retention_hours: 2}", "    layout: [video]") + "streams:\n" + streamYAML("x"))
	sp := spec.Stream{Name: "a", Template: "t", DVR: &spec.DVR{}, Layout: []string{"video", "audio"}}
	out, err := SetStream(text, sp)
	require.NoError(t, err)
	s := string(out)
	assert.Contains(t, s, "    template: t\n")
	assert.Contains(t, s, "    dvr: {}\n")
	assert.Contains(t, s, "    layout:\n      - video\n      - audio\n")
	assert.NotContains(t, s, "inputs: []", "a raw stream without inputs writes none")

	p := parseOK(t, s)
	require.Len(t, p.Doc.Streams, 2)
	got := p.Doc.Streams[1]
	assert.True(t, got.Same(sp), "%+v", got)
	assert.Equal(t, sp.ETag(), got.ETag())
	// The off values are kept against the template's.
	r := p.Resolved(got)
	assert.Equal(t, &spec.DVR{}, r.DVR)
	assert.Equal(t, []string{"video", "audio"}, r.Layout)

	// Written again, the text does not change.
	again, err := SetStream(out, got)
	require.NoError(t, err)
	assert.Equal(t, s, string(again))

	// The template section is kept as written by a stream edit.
	assert.Contains(t, s, "templates:\n  - name: t\n")
}

// An RTMP listen input whose app overlaps a template prefix is refused on
// the stream entry, inherited from a template too, disabled or not: while
// its reader is not registered, a publish to its path would make a
// runtime stream named after its key (final wave I1). The error names the
// input and the template, never the path.
func TestListenAppOverlapsPrefix(t *testing.T) {
	const key = "k3yS3cr3t"
	opt := testOpt
	opt.ListenApp = func(url string) (string, bool) {
		u, ok := strings.CutPrefix(url, "rtmp://0.0.0.0:1936/")
		if !ok {
			return "", false
		}
		path, _, _ := strings.Cut(u, "?")
		i := strings.LastIndexByte(path, '/')
		return path[:i], i > 0
	}
	listen := func(app string) string { return "rtmp://0.0.0.0:1936/" + app + "/" + key + "?mode=listen" }
	tmpls := "templates:\n" + tmplYAML("cams", "    prefixes: [other, cams/hd]", capped5, publishInput) +
		tmplYAML("plain", "    inputs:", "      - url: "+listen("cams/hd/x"))
	overlap := func(i int) string {
		return fmt.Sprintf("inputs[%d].url: the listen input's app overlaps templates[0] (cams).prefixes[1]: publish under another app", i)
	}
	for _, row := range []struct{ name, entry, want string }{
		{"the app is the prefix", bareStream("s", "    inputs:", "      - url: udp://239.0.0.1:1", "      - url: "+listen("cams/hd")), overlap(1)},
		{"the app is under the prefix", bareStream("s", "    inputs:", "      - url: "+listen("cams/hd/x")), overlap(0)},
		{"the prefix is under the app", bareStream("s", "    disabled: true", "    inputs:", "      - url: "+listen("cams")), overlap(0)},
		{"inherited", bareStream("s", "    template: plain"), overlap(0)},
	} {
		t.Run(row.name, func(t *testing.T) {
			text := head() + tmpls + "streams:\n" + row.entry
			got := errTexts(t, text, opt)
			require.Equal(t, []string{fmt.Sprintf("streams[0] (s): line %d: %s", lineOf(t, text, "  - name: s"), row.want)}, got)
			assert.NotContains(t, got[0], key)
			// nil knows no listen input.
			parseOK(t, text)
		})
	}
	// Apps clear of every prefix pass.
	for _, app := range []string{"cams/h", "camsx/hd", "live2/cams/hd", "cams/hdx"} {
		text := head() + "templates:\n" + tmplYAML("cams", "    prefixes: [cams/hd]", capped5, publishInput) +
			"streams:\n" + bareStream("s", "    inputs:", "      - url: "+listen(app))
		_, err := Parse([]byte(text), opt)
		require.NoError(t, err, app)
	}
}

// TestTemplateRuntimeAV1Refused (Review Focus 10): a template whose runtime
// streams would send AV1 to an output that cannot carry it is refused; one
// without prefixes is judged on the streams that name it.
func TestTemplateRuntimeAV1Refused(t *testing.T) {
	const (
		ladder  = "    transcode: {renditions: [{label: a, codec: av1, height: 720, bitrate_kbps: 2000}]}"
		refused = "transcode.renditions[0].codec: av1 cannot go out on outputs.srt, which is MPEG-TS; turn outputs.srt off, or encode h264 or h265"
	)
	text := head() + "templates:\n" + tmplYAML("t", "    prefixes: [cams]", capped5, publishInput, ladder, "    outputs: {hls: true, srt: true}")
	assert.Equal(t, []string{"templates[0] (t): a runtime stream of it would be invalid: " + refused}, errTexts(t, text, testOpt))
	parseOK(t, strings.Replace(text, "srt: true", "dash: true", 1))

	text = head() + "templates:\n" + tmplYAML("t", udpInput, ladder, "    outputs: {srt: true}") +
		"streams:\n" + bareStream("a", "    template: t", "    outputs: {hls: true}") + bareStream("b", "    template: t")
	assert.Equal(t, []string{fmt.Sprintf("streams[1] (b): line %d: %s", lineOf(t, text, "  - name: b"), refused)}, errTexts(t, text, testOpt))
}
