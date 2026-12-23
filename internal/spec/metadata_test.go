package spec

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// labelled is full with a title, a description and tags.
func labelled() Stream {
	s := full()
	s.Title = "Kênh Thể thao 1"
	s.Description = "Nguồn: đài phát.\nLiên hệ: phòng kỹ thuật."
	s.Tags = []string{"thể thao", "HD"}
	return s
}

func manyTags(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "t" + strings.Repeat("x", i)
	}
	return out
}

func TestValidateMetadata(t *testing.T) {
	const (
		viet   = "ế"                        // one character, three bytes
		nfd    = "e\u0302\u0301"            // the same letter in three characters
		emoji  = "\U0001F4FA"               // one character, four bytes
		joined = "\u0645\u06CC\u200C\u062E" // Persian, with a zero-width non-joiner
	)
	for name, edit := range map[string]func(*Stream){
		"none":                          func(s *Stream) { s.Title, s.Description, s.Tags = "", "", nil },
		"a title of 128 letters":        func(s *Stream) { s.Title = strings.Repeat(viet, 128) },
		"a title of 128 emoji":          func(s *Stream) { s.Title = strings.Repeat(emoji, 128) },
		"a decomposed title":            func(s *Stream) { s.Title = nfd },
		"any script":                    func(s *Stream) { s.Title = "ข่าว " + joined + " 新闻 Новости" },
		"markup is text":                func(s *Stream) { s.Title = `<b>"News" & 'more'</b>` },
		"a description of 1024":         func(s *Stream) { s.Description = strings.Repeat(viet, 1024) },
		"line breaks":                   func(s *Stream) { s.Description = "a\nb\r\nc\n\n" },
		"empty tags":                    func(s *Stream) { s.Tags = []string{} },
		"16 tags":                       func(s *Stream) { s.Tags = manyTags(16) },
		"a tag of 32 letters":           func(s *Stream) { s.Tags = []string{strings.Repeat(viet, 32)} },
		"tags that differ only by case": func(s *Stream) { s.Tags = []string{"HD", "hd"} },
		"one tag in two forms":          func(s *Stream) { s.Tags = []string{viet, nfd} },
	} {
		s := labelled()
		edit(&s)
		assert.NoError(t, s.Validate(), name)
	}

	for _, c := range []struct {
		name string
		edit func(*Stream)
		want string
	}{
		{"a long title", func(s *Stream) { s.Title = strings.Repeat(viet, 129) }, "title: 129 characters, want at most 128"},
		{"a line break in a title", func(s *Stream) { s.Title = "a\nb" }, "title: holds a control character"},
		{"a tab in a title", func(s *Stream) { s.Title = "a\tb" }, "title: holds a control character"},
		{"DEL in a title", func(s *Stream) { s.Title = "a\x7f" }, "title: holds a control character"},
		{"a C1 control in a title", func(s *Stream) { s.Title = "a\u0085" }, "title: holds a control character"},
		{"a title that is not UTF-8", func(s *Stream) { s.Title = "a\xff" }, "title: is not UTF-8"},
		{"a long description", func(s *Stream) { s.Description = strings.Repeat("a", 1025) }, "description: 1025 characters, want at most 1024"},
		{"NUL in a description", func(s *Stream) { s.Description = "a\x00" }, "description: holds a control character that is no line break"},
		{"ESC in a description", func(s *Stream) { s.Description = "a\x1b[31m" }, "description: holds a control character that is no line break"},
		{"a tab in a description", func(s *Stream) { s.Description = "a\tb" }, "description: holds a control character that is no line break"},
		{"a description that is not UTF-8", func(s *Stream) { s.Description = "\xc3" }, "description: is not UTF-8"},
		{"17 tags", func(s *Stream) { s.Tags = manyTags(17) }, "tags: 17 tags, want at most 16"},
		{"an empty tag", func(s *Stream) { s.Tags = []string{"a", ""} }, "tags[1]: 0 characters, want 1 to 32"},
		{"a long tag", func(s *Stream) { s.Tags = []string{strings.Repeat(viet, 33)} }, "tags[0]: 33 characters, want 1 to 32"},
		{"a comma", func(s *Stream) { s.Tags = []string{"a", "b,c"} }, "tags[1]: holds a comma"},
		{"a line break in a tag", func(s *Stream) { s.Tags = []string{"a\nb"} }, "tags[0]: holds a control character"},
		{"a tag that is not UTF-8", func(s *Stream) { s.Tags = []string{"\xff"} }, "tags[0]: is not UTF-8"},
		{"a repeated tag", func(s *Stream) { s.Tags = []string{"a", "b", "a"} }, "tags[2]: repeats tags[0]"},
	} {
		s := labelled()
		c.edit(&s)
		assert.EqualError(t, s.Validate(), "spec: validate: "+c.want, c.name)
	}
}

// TestMetadataKeptAsWritten: the title, the description and the tags come
// back from JSON and YAML byte for byte, not normalized, whatever they look
// like to YAML, and their order is kept.
func TestMetadataKeptAsWritten(t *testing.T) {
	texts := []string{
		"ế", "e\u0302\u0301", "<script>alert(1)</script>", `a "b" 'c' \d`, "007", "1.5", "true", "null", "~", "2026-12-22",
		" lead", "trail ", "- item", "key: value", "# note", "a #b", "*a", "&a", "!!int 3", "%YAML", "{a", "@x", "`x", "|", ">",
		"\u2028", "a\u2029b", "\uFEFFx", "a\uFEFFb", "\U0001F4FA", "\u202Ea", "\uE000", "\uFFFF", "\u00A0",
	}
	descriptions := append([]string{
		"a\nb", "a\n", "a\n\n", "\na", "\n\n", "a\r\nb", "a\rb", " a\nb", "a \n b", "a\n # b\n", "a\n\u2028b", "a\n---\nb", "a\n...\n",
		"x\n" + strings.Repeat("word ", 200),
	}, texts...)
	for _, d := range descriptions {
		s := Stream{Name: "cam", Description: d, Tags: []string{"z", "a", "m"}}
		if slices.Contains(texts, d) {
			s.Title, s.Tags = d, []string{d, "z", "a"}
		}
		s.Inputs = []Input{{URL: "udp://:5000"}}
		require.NoError(t, s.Validate(), "%q", d)

		back, err := Decode(strings.NewReader(string(mustJSON(t, s))))
		require.NoError(t, err, "%q", d)
		assert.Equal(t, s, back, "%q through JSON", d)
		var y Stream
		require.NoError(t, strictYAML(yamlText(t, s), &y), "%q", d)
		assert.Equal(t, s, y, "%q through YAML:\n%s", d, yamlText(t, s))
	}
}

// FuzzMetadataYAML: a description that Validate accepts comes back from the
// config's YAML as it was written.
func FuzzMetadataYAML(f *testing.F) {
	for _, d := range []string{"", "a\nb", "a\r\n b", "- a: b # c", "\u2028\n", "\uFEFF", "\n x\n"} {
		f.Add(d)
	}
	f.Fuzz(func(t *testing.T, d string) {
		if !utf8.ValidString(d) {
			return
		}
		s := Stream{Name: "cam", Inputs: []Input{{URL: "udp://:5000"}}, Description: d}
		if s.Validate() != nil {
			return
		}
		var y Stream
		require.NoError(t, strictYAML(yamlText(t, s), &y))
		assert.Equal(t, s, y)
	})
}

// TestDiffIgnoresMetadata: a title, a description and tags change nothing
// that runs, alone or beside another edit; they are part of the document
// and of its ETag, and SameMetadata tells them apart.
func TestDiffIgnoresMetadata(t *testing.T) {
	a := labelled()
	for name, edit := range map[string]func(*Stream){
		"title":       func(s *Stream) { s.Title = "x" },
		"no title":    func(s *Stream) { s.Title = "" },
		"description": func(s *Stream) { s.Description = "" },
		"tags":        func(s *Stream) { s.Tags = nil },
		"tag order":   func(s *Stream) { slices.Reverse(s.Tags) },
	} {
		b := labelled()
		edit(&b)
		assert.Equal(t, ChangeNone, Diff(a, b), name)
		assert.False(t, a.SameMetadata(b), name)
		assert.False(t, a.Same(b), name)
		assert.NotEqual(t, a.ETag(), b.ETag(), name)

		b.Outputs.HLS = false
		assert.Equal(t, ChangeOutputs, Diff(a, b), "%s and an output", name)
		b.Layout = []string{"video"}
		assert.Equal(t, ChangeRebuild, Diff(a, b), "%s and the layout", name)
	}
	assert.Equal(t, labelled(), a, "Diff leaves its arguments as they were")

	b := labelled()
	b.Outputs.HLS = false
	assert.True(t, a.SameMetadata(b), "only what runs differs")

	a.Tags, b = nil, a
	b.Tags = []string{}
	assert.True(t, a.SameMetadata(b), "nil and empty tags")
	assert.True(t, a.Same(b))
	assert.Equal(t, a.ETag(), b.ETag())
}

// TestResolveMetadataIsOwn: a stream's title, description and tags are its
// own, with or without a template, and Resolve copies them.
func TestResolveMetadataIsOwn(t *testing.T) {
	s, tm := labelled(), tmplFull()
	s.Template = "t"
	r := Resolve(s, &tm)
	assert.True(t, r.SameMetadata(s))
	r.Tags[0] = "changed"
	assert.Equal(t, labelled().Tags, s.Tags, "the result's tags are a copy")
	r = Resolve(Stream{Name: "cam", Template: "t"}, &tm)
	assert.True(t, r.SameMetadata(Stream{}), "a template gives none")
}

// TestMetadataShown: the redacted form shows the three as they are, but
// for the secret of a URL written in one, and Unmask takes that form back.
func TestMetadataShown(t *testing.T) {
	s := labelled()
	assert.True(t, s.Redacted().SameMetadata(s))
	title, tags := s.Labels()
	assert.Equal(t, s.Title, title)
	assert.Equal(t, s.Tags, tags)

	s.Title = "Cam rtsp://ops:zq-one@cam.example/1"
	s.Description = "Nguồn:\nrtsp://ops:zq-two@cam.example/1\nhết"
	s.Tags = []string{"a", "http://u:zq-3@h/", "http://u:zq-4@h/"}
	r := s.Redacted()
	assert.Equal(t, "Cam rtsp://ops:xxxxx@cam.example/1", r.Title)
	assert.Equal(t, "Nguồn:\nrtsp://ops:xxxxx@cam.example/1\nhết", r.Description)
	assert.Equal(t, []string{"a", "http://u:xxxxx@h/", "http://u:xxxxx@h/"}, r.Tags)
	title, tags = s.Labels()
	assert.Equal(t, r.Title, title)
	assert.Equal(t, r.Tags, tags)

	back, err := r.Unmask(&s)
	require.NoError(t, err)
	assert.Equal(t, s, back)
	assert.Equal(t, "Cam rtsp://ops:xxxxx@cam.example/1", r.Title, "Unmask leaves the document it resolves as it was")

	// The other fields are free to change beside a mask.
	r.Title, r.Tags = "New", []string{"b", "http://u:xxxxx@h/", "http://u:xxxxx@h/", "c"}
	back, err = r.Unmask(&s)
	require.NoError(t, err)
	assert.Equal(t, "New", back.Title)
	assert.Equal(t, s.Description, back.Description)
	assert.Equal(t, []string{"b", "http://u:zq-3@h/", "http://u:zq-4@h/", "c"}, back.Tags)

	// One of two tags that are shown alike is taken out: nothing tells which.
	r.Tags = []string{"b", "http://u:xxxxx@h/"}
	_, err = r.Unmask(&s)
	assert.Equal(t, UnmaskError{MaskRefusal("tags[1]")}, err)

	// A mask whose secret would be lost is refused, and quotes nothing.
	r = s.Redacted()
	r.Title += "!"
	r.Description = "xxxxx"
	r.Tags = append(r.Tags, "http://v:xxxxx@h/")
	_, err = r.Unmask(&s)
	assert.Equal(t, UnmaskError{MaskRefusal("title"), MaskRefusal("description"), MaskRefusal("tags[3]")}, err)

	// A URL that cannot be read hides itself and leaves the text.
	s.Title = "Giảm 50%: https://shop.example/sale-50%off"
	s.Description = "phòng 1\nPromo page: http://10.0.0.5:80:80/\nhết"
	s.Tags = []string{"http://x/%", "a"}
	r = s.Redacted()
	assert.Equal(t, "Giảm 50%: xxxxx", r.Title)
	assert.Equal(t, "phòng 1\nPromo page: xxxxx\nhết", r.Description)
	assert.Equal(t, []string{"xxxxx", "a"}, r.Tags)
	title, tags = s.Labels()
	assert.Equal(t, r.Title, title)
	assert.Equal(t, r.Tags, tags)
	r.Tags[1] = "b"
	back, err = r.Unmask(&s)
	require.NoError(t, err)
	assert.Equal(t, s.Title, back.Title)
	assert.Equal(t, s.Description, back.Description)
	assert.Equal(t, []string{"http://x/%", "b"}, back.Tags)
	r.Title, r.Description = "Giảm 40%: xxxxx", "hết (xxxxx)"
	_, err = r.Unmask(&s)
	assert.Equal(t, UnmaskError{MaskRefusal("title"), MaskRefusal("description")}, err)

	// Where nothing stored is hidden, a mask is only text.
	r.Name = "other"
	r.Inputs, r.Outputs = nil, nil
	r.Title = "Cam rtsp://ops:xxxxx@cam.example/1"
	for _, stored := range []*Stream{nil, {Name: "other", Title: "x"}} {
		back, err = r.Unmask(stored)
		require.NoError(t, err)
		assert.True(t, back.SameMetadata(r))
	}
}

// TestKeepTexts: masks are counted as KeepSecrets counts them, a mask that
// is stored as such stays, and a list too long to be valid is left alone.
func TestKeepTexts(t *testing.T) {
	const a, b, shown = "http://u:1@h/", "http://u:2@h/", "http://u:xxxxx@h/"
	for _, c := range []struct {
		name               string
		sent, stored, want []string
		bad                []int
	}{
		{"none", nil, nil, nil, nil},
		{"in order", []string{shown, "x", shown}, []string{a, b}, []string{a, "x", b}, nil},
		{"one stored, two masks", []string{shown, shown}, []string{a}, []string{a, a}, nil},
		{"one of two taken out", []string{"x", shown}, []string{a, b}, []string{"x", shown}, []int{1}},
		{"two stored, three masks", []string{shown, shown, shown}, []string{a, b}, []string{shown, shown, shown}, []int{0, 1, 2}},
		{"one of two typed again", []string{b, shown}, []string{a, b}, []string{b, shown}, []int{1}},
		{"two forms", []string{shown, "http://v:xxxxx@h/", "http://w:xxxxx@h/"}, []string{"http://v:3@h/", a}, []string{a, "http://v:3@h/", "http://w:xxxxx@h/"}, []int{2}},
		{"a stored mask", []string{shown, "xxxxx"}, []string{a, "xxxxx"}, []string{a, "xxxxx"}, nil},
		{"a new text", []string{"plain", b}, []string{a}, []string{"plain", b}, nil},
		{"too long", []string{shown}, slices.Repeat([]string{a}, MaxTags+1), []string{shown}, nil},
	} {
		out, bad := KeepTexts(c.sent, c.stored)
		assert.Equal(t, c.want, out, c.name)
		assert.Equal(t, c.bad, bad, c.name)
	}
}
