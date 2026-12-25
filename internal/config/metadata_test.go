package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// described is a valid stream b with the description d.
func described(d string) spec.Stream {
	return spec.Stream{
		Name: "b", Title: "Kênh \"B\": <1>", Description: d, Tags: []string{"007", "thể thao", "a"},
		Inputs: []spec.Input{{URL: "udp://127.0.0.1:5002"}}, Outputs: &spec.Outputs{},
	}
}

// parsedB is the stream b of text, which is only decoded: a text as Mask
// shows it does not pass Parse.
func parsedB(t *testing.T, text []byte) spec.Stream {
	t.Helper()
	var doc Document
	require.NoError(t, yaml.Unmarshal(text, &doc), string(text))
	for _, s := range doc.Streams {
		if s.Name == "b" {
			return s
		}
	}
	t.Fatal("no stream b")
	return spec.Stream{}
}

// TestStreamTextsRoundTrip: a title, a description and tags written by
// SetStream are read back as they were, after another edit of the file
// too, whatever they look like to YAML; the text can be shown (Mask), and
// what is shown can be sent back with another edit (Unmask), also when a
// URL in the description had its secret hidden.
func TestStreamTextsRoundTrip(t *testing.T) {
	const secret = "zq-hunter2"
	for _, d := range []string{
		"one line", "a\nb", "a\n", "\n\na\n\n", " a\n  b\n c", "a\r\nb\rc", "a\n# b: c\n- d", "# a", "a #b\n#c",
		"a\n---\nb\n...\n", "\u2028a\n\u0065\u0302\u0301", "\uFEFFa\nb", strings.Repeat("dài ", 200) + "\nx",
		"password: x\n# password: y\n  token_secret = z", "headers: {Authorization: b}\nX-Key: 1",
		"Nguồn: https://wiki.example/kenh?id=5#x\n(hỏi A)",
		"rtsp://ops:" + secret + "@cam.example/1", "Nguồn:\n  rtsp://ops:" + secret + "@cam.example/1\n# hết\n",
		"'rtsp://ops:" + secret + "@cam.example/1' \"x\"\\ \nrtsp://ops:xxxxx@cam.example/2",
		// A URL that cannot be read hides itself, not the text.
		"Nguồn: phòng 1\nPromo page: https://shop.example/sale-50%off\nGọi sales@shop.example\n",
		"dài # https://shop.example/sale-50%off\n  http://10.0.0.5:80:80/?token=" + secret + " " + secret + "\n",
		"rtmp://[fe80::1%eth0]/live\nrtsp://ops:" + secret + "@cam.example/1",
	} {
		want := described(d)
		text, err := SetStream([]byte(fixtureHand()), want)
		require.NoError(t, err, "%q", d)
		parseOK(t, string(text))
		assert.Equal(t, want, parsedB(t, text), "%q in\n%s", d, text)

		text, err = SetStream(text, spec.Stream{Name: "c", Inputs: []spec.Input{{URL: "udp://127.0.0.1:5003"}}})
		require.NoError(t, err, "%q", d)
		require.Equal(t, want, parsedB(t, text), "%q after another edit, in\n%s", d, text)

		shown, err := Mask(text)
		require.NoError(t, err, "%q", d)
		assert.NotContains(t, string(shown), secret)
		assert.Equal(t, want.Redacted(), parsedB(t, shown), "%q: the config text shows what the API shows", d)

		sent := strings.Replace(string(shown), ":5003", ":5004", 1)
		back, err := Unmask([]byte(sent), text)
		require.NoError(t, err, "%q", d)
		assert.Equal(t, want, parsedB(t, back), "%q sent back", d)
		assert.Contains(t, string(back), ":5004")
	}
}

// TestUnmaskStreamTexts: a masked title, description or tag takes the
// stored text of the stream's name; one edited around its mask is refused,
// by its place alone; and a mask is text where nothing is stored for it.
func TestUnmaskStreamTexts(t *testing.T) {
	entry := func(name, title, desc, tags string) string {
		return "  - name: " + name + "\n    title: " + title + "\n    description: |-\n      " + desc +
			"\n    tags: [" + tags + "]\n    inputs:\n      - url: rtmp://src.example/live/" + name + "\n"
	}
	const pw, mask = "http://u:pw@h/", "http://u:xxxxx@h/"
	stored := head() + "streams:\n" + entry("a", `"Cam `+pw+`"`, "x "+pw, `t, "`+pw+`"`)
	sent := head() + "streams:\n" + entry("a", `"Cam `+mask+`"`, "x "+mask, `"`+mask+`", new`)
	back, err := Unmask([]byte(sent), []byte(stored))
	require.NoError(t, err)
	got := parseOK(t, string(back)).Doc.Streams[0]
	assert.Equal(t, "Cam "+pw, got.Title)
	assert.Equal(t, "x "+pw, got.Description)
	assert.Equal(t, []string{pw, "new"}, got.Tags)

	sent = head() + "streams:\n" + entry("a", `"Camera `+mask+`"`, "y "+mask, `t, "`+mask+`", "z `+mask+`"`)
	_, err = Unmask([]byte(sent), []byte(stored))
	var errs Errors
	require.ErrorAs(t, err, &errs)
	texts := make([]string, len(errs))
	for i, e := range errs {
		texts[i] = e.Error()
	}
	assert.Equal(t, []string{
		"streams[0] (a): " + spec.MaskRefusal("title"),
		"streams[0] (a): " + spec.MaskRefusal("description"),
		"streams[0] (a): " + spec.MaskRefusal("tags[2]"),
	}, texts)

	// A URL that cannot be read is shown as the bare mask in its text: sent
	// back it keeps the stored one, and edited it is refused.
	stored = head() + "streams:\n" + entry("a", `"50%: http://h/%off"`, "x http://h/%off y", `t, "http://h/%"`)
	shown, err := Mask([]byte(stored))
	require.NoError(t, err)
	assert.Contains(t, strings.Replace(string(shown), "/live/xxxxx", "/live/a", 1),
		"streams:\n"+entry("a", `"50%: xxxxx"`, "x xxxxx y", `t, "xxxxx"`))
	back, err = Unmask([]byte(strings.Replace(string(shown), "tags: [t,", "tags: [u,", 1)), []byte(stored))
	require.NoError(t, err)
	assert.Equal(t, strings.Replace(stored, "tags: [t,", "tags: [u,", 1), string(back))
	_, err = Unmask([]byte(strings.Replace(string(shown), "x xxxxx y", "z xxxxx y", 1)), []byte(stored))
	assert.EqualError(t, err, "streams[0] (a): "+spec.MaskRefusal("description"))

	stored = head() + "streams:\n" + entry("a", `"Cam `+pw+`"`, "x "+pw, `t, "`+pw+`"`)
	sent = head() + "streams:\n" + entry("new", `"Cam `+mask+`"`, "y", "t")
	back, err = Unmask([]byte(sent), []byte(stored))
	require.NoError(t, err)
	assert.Equal(t, sent, string(back))
}

// TestStreamTextErrors: the config names the entry and the key of a text
// it refuses, quotes nothing of it, and knows none of the three on a
// template.
func TestStreamTextErrors(t *testing.T) {
	const in = "    inputs:\n      - url: rtmp://src.example/live/a\n"
	for line, want := range map[string]string{
		`title: "zq\tb"`:      "streams[0] (a): line 7: title: holds a control character",
		`description: "zq\0"`: "streams[0] (a): line 7: description: holds a control character that is no line break",
		`tags: [zq, b, zq]`:   "streams[0] (a): line 7: tags[2]: repeats tags[0]",
		`tags: ["zq,b"]`:      "streams[0] (a): line 7: tags[0]: holds a comma",
		`title: 1.5`:          "write the number as a plain decimal integer, or quote it if it is text",
		`tags: [` + strings.Repeat("a", 33) + `]`: "streams[0] (a): line 7: tags[0]: 33 characters, want 1 to 32",
	} {
		_, err := Parse([]byte(head()+"streams:\n  - name: a\n"+in+"    "+line+"\n"), testOpt)
		require.Error(t, err, line)
		assert.Contains(t, err.Error(), want, line)
		assert.NotContains(t, err.Error(), "zq", line)
	}
	for _, line := range []string{"title: zq", "description: zq", "tags: [zq]"} {
		_, err := Parse([]byte(head()+"templates:\n"+tmplYAML("t", "    "+line)), testOpt)
		require.Error(t, err, line)
		key, _, _ := strings.Cut(line, ":")
		assert.Contains(t, err.Error(), key, line)
		assert.NotContains(t, err.Error(), "zq", line)
	}
}

// TestUnmaskManyEntriesOfOneName: the texts of one name's stored entries
// are kept up to a bound, past which a mask is left as it was sent.
func TestUnmaskManyEntriesOfOneName(t *testing.T) {
	var kept secrets
	for range 100 {
		root := tree([]byte("name: a\ntitle: x\ndescription: y\ntags: [t, u]\n"))
		require.NotNil(t, root)
		kept.add(root.Content[0])
	}
	assert.Len(t, kept.title, spec.MaxTags+1)
	assert.Len(t, kept.description, spec.MaxTags+1)
	assert.Len(t, kept.tags, spec.MaxTags+1)
}
