package spec

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// A stream's DVR: the retention is 0 to 8760 hours, the size cap 0 or 100
// MB to 100 TiB, and a cap needs a retention.
func TestDVRValidate(t *testing.T) {
	for _, d := range []*DVR{
		nil,
		{},
		{RetentionHours: 1},
		{RetentionHours: 24, MaxSizeMB: 100},
		{RetentionHours: MaxRetentionHours, MaxSizeMB: MaxDVRSizeMB},
	} {
		s := full()
		s.DVR = d
		require.NoError(t, s.Validate(), "%+v", d)
	}
	for _, c := range []struct {
		dvr  DVR
		want string
	}{
		{DVR{RetentionHours: -1}, "dvr.retention_hours: -1, want 0 to 8760"},
		{DVR{RetentionHours: 8761}, "dvr.retention_hours: 8761, want 0 to 8760"},
		{DVR{RetentionHours: 24, MaxSizeMB: 99}, "dvr.max_size_mb: 99, want 0 or 100 to 104857600"},
		{DVR{RetentionHours: 24, MaxSizeMB: -1}, "dvr.max_size_mb: -1, want 0 or 100 to 104857600"},
		{DVR{RetentionHours: 24, MaxSizeMB: 104857601}, "dvr.max_size_mb: 104857601, want 0 or 100 to 104857600"},
		{DVR{MaxSizeMB: 2048}, "dvr.max_size_mb: needs dvr.retention_hours"},
	} {
		s := full()
		d := c.dvr
		s.DVR = &d
		err := s.Validate()
		if assert.Error(t, err, "%+v", c.dvr) {
			assert.Equal(t, "spec: validate: "+c.want, err.Error())
		}
	}
}

func TestDVRRecorded(t *testing.T) {
	s := full()
	s.DVR = nil
	assert.False(t, s.Recorded(), "nil")
	s.DVR = &DVR{}
	assert.False(t, s.Recorded(), "empty")
	s.DVR = &DVR{RetentionHours: 1}
	assert.True(t, s.Recorded())
}

func TestDVRDiff(t *testing.T) {
	with := func(d *DVR) Stream {
		s := full()
		s.DVR = d
		return s
	}
	for _, c := range []struct {
		name     string
		old, new Stream
		want     Change
	}{
		{"turned on", with(nil), with(&DVR{RetentionHours: 24}), ChangeLive},
		{"turned off", with(&DVR{RetentionHours: 24}), with(nil), ChangeLive},
		{"retention", with(&DVR{RetentionHours: 24}), with(&DVR{RetentionHours: 48}), ChangeLive},
		{"cap", with(&DVR{RetentionHours: 24}), with(&DVR{RetentionHours: 24, MaxSizeMB: 2048}), ChangeLive},
		{"nil and empty", with(nil), with(&DVR{}), ChangeNone},
		{"empty and nil", with(&DVR{}), with(nil), ChangeNone},
	} {
		assert.Equal(t, c.want, Diff(c.old, c.new), c.name)
	}

	old := with(&DVR{RetentionHours: 24})
	outputs := with(&DVR{RetentionHours: 48})
	outputs.Outputs.HLS = false
	assert.Equal(t, ChangeLive, Diff(old, outputs), "dvr and outputs")
	thumb := with(&DVR{RetentionHours: 48})
	thumb.Thumbnail.Quality = 70
	assert.Equal(t, ChangeRebuild, Diff(old, thumb), "dvr and thumbnail")
	assert.Equal(t, &DVR{RetentionHours: 24}, old.DVR, "Diff leaves its arguments as they were")

	assert.Equal(t, with(&DVR{RetentionHours: 24}).ETag(), with(&DVR{RetentionHours: 24}).ETag(), "equal documents")
	// Frozen exception 2 (R-TP4): dvr {} is a written off value, which
	// turns a template's DVR off, so its ETag differs from no dvr; Diff
	// still finds the two equal (above).
	assert.NotEqual(t, with(nil).ETag(), with(&DVR{}).ETag(), "nil and empty")
	assert.NotEqual(t, with(nil).ETag(), with(&DVR{RetentionHours: 24}).ETag(), "on and off")
	assert.NotEqual(t, old.ETag(), with(&DVR{RetentionHours: 24, MaxSizeMB: 2048}).ETag(), "the cap")
}

func TestDVRCloneIsDeep(t *testing.T) {
	s := full()
	r := s.Redacted()
	require.NotNil(t, r.DVR)
	assert.Equal(t, *s.DVR, *r.DVR)
	assert.NotSame(t, s.DVR, r.DVR, "Redacted")
	c := s.clone()
	assert.NotSame(t, s.DVR, c.DVR, "clone")
	c.DVR.RetentionHours++
	assert.Equal(t, full().DVR, s.DVR, "the receiver is unchanged")
	assert.Nil(t, Stream{}.clone().DVR, "nil stays nil")
	// Frozen exception 2 (R-TP4): normal keeps dvr {}, a written off
	// value; Diff's effective form drops it.
	assert.Equal(t, &DVR{}, Stream{DVR: &DVR{}}.normal().DVR, "normal keeps an empty DVR")
	assert.Nil(t, Stream{DVR: &DVR{}}.normal().effective().DVR, "effective drops an empty DVR")
	assert.Equal(t, &DVR{RetentionHours: 1}, Stream{DVR: &DVR{RetentionHours: 1}}.normal().DVR)
}

func TestDVRJSONAndYAML(t *testing.T) {
	s, err := Decode(strings.NewReader(`{"name":"cam","inputs":[{"url":"udp://:5000"}],"dvr":{"retention_hours":24},"outputs":{"hls":true}}`))
	require.NoError(t, err)
	assert.Equal(t, &DVR{RetentionHours: 24}, s.DVR)
	require.NoError(t, s.Validate())
	assert.True(t, s.Recorded())

	for _, key := range []string{"enabled", "retention_sec"} {
		_, err := Decode(strings.NewReader(`{"name":"cam","inputs":[{"url":"udp://:5000"}],"dvr":{"retention_hours":24,"` + key + `":1},"outputs":{}}`))
		assert.Error(t, err, key)
	}

	y, err := yaml.Marshal(full())
	require.NoError(t, err)
	assert.Contains(t, string(y), "dvr:\n    retention_hours: 24\n    max_size_mb: 2048\n")
	var back Stream
	require.NoError(t, yaml.Unmarshal(y, &back))
	assert.Equal(t, full(), back)

	y, err = yaml.Marshal(Stream{Name: "cam"})
	require.NoError(t, err)
	assert.NotContains(t, string(y), "dvr")
}

// labels is a dvr.renditions that is a list.
func labels(l ...string) *DVRRenditions { return &DVRRenditions{Labels: append([]string{}, l...)} }

// word is a dvr.renditions that is a word.
func word(w string) *DVRRenditions { return &DVRRenditions{Mode: w} }

// dvr.renditions is all, first or a list of labels, each a rendition of the
// resolved ladder. Without a ladder it does nothing, and its labels are not
// looked up.
func TestDVRRenditionsValidate(t *testing.T) {
	with := func(r *DVRRenditions) Stream {
		s := full()
		s.DVR.Renditions = r
		return s
	}
	for _, r := range []*DVRRenditions{nil, word("all"), word("first"), labels("360"), labels("360", "src", "720")} {
		require.NoError(t, with(r).Validate(), "%+v", r)
	}
	bare := with(labels("1080"))
	bare.Transcode = nil
	require.NoError(t, bare.Validate(), "no ladder")
	bare.Transcode = &Transcode{Renditions: []Rendition{}}
	require.NoError(t, bare.Validate(), "renditions []")

	for _, c := range []struct {
		r    *DVRRenditions
		want string
	}{
		{word(""), `renditions: "", want all, first or a list of labels`},
		{word("720"), `renditions: "720", want all, first or a list of labels`},
		{word("First"), `renditions: "First", want all, first or a list of labels`},
		{labels(), "renditions: 0 labels, want 1 to 8"},
		{labels("a", "b", "c", "d", "e", "f", "g", "h", "i"), "renditions: 9 labels, want 1 to 8"},
		{labels("720", "7 20"), `renditions[1]: "7 20" is not a valid label`},
		{labels("720", "src", "720"), `renditions[2]: "720" is repeated`},
		{labels("720", "1080"), `renditions[1]: "1080" is not a label of transcode.renditions`},
		{labels("first"), `renditions[0]: "first" is not a label of transcode.renditions`},
	} {
		err := with(c.r).Validate()
		if assert.Error(t, err, c.want) {
			assert.Equal(t, "spec: validate: dvr."+c.want, err.Error())
		}
	}

	off := with(word("first"))
	off.DVR = &DVR{Renditions: word("first")}
	assert.EqualError(t, off.Validate(), "spec: validate: dvr.renditions: needs dvr.retention_hours")

	// A rendition may be labelled as a word: the list names it.
	s := with(labels("first"))
	s.Transcode.Renditions[1].Label = "first"
	require.NoError(t, s.Validate())
	assert.Equal(t, []string{"first"}, s.RecordedRenditions())
}

// A template's dvr.renditions is checked alone; its labels are looked up in
// the ladder of each stream that takes it, whichever of the two is the
// stream's own. The dvr block is one unit: a stream's own has nothing of
// the template's.
func TestDVRRenditionsInherited(t *testing.T) {
	tm := Template{Name: "t", DVR: &DVR{RetentionHours: 24, Renditions: labels("720")}}
	require.NoError(t, tm.Validate(), "no ladder of its own")
	bad := tm
	bad.DVR = &DVR{RetentionHours: 24, Renditions: labels("72 0")}
	assert.EqualError(t, bad.Validate(), `spec: validate: dvr.renditions[0]: "72 0" is not a valid label`)

	s := full()
	s.DVR = nil
	r := Resolve(s, &tm)
	require.NoError(t, r.Validate())
	assert.Equal(t, []string{"720"}, r.RecordedRenditions())
	r.DVR.Renditions.Labels[0] = "x"
	assert.Equal(t, labels("720"), tm.DVR.Renditions, "the result shares nothing with the template")

	s.Transcode.Renditions = s.Transcode.Renditions[:1]
	assert.EqualError(t, Resolve(s, &tm).Validate(),
		`spec: validate: dvr.renditions[0]: "720" is not a label of transcode.renditions`)

	s = full()
	assert.Nil(t, Resolve(s, &tm).DVR.Renditions, "a stream's own dvr is kept whole")
}

func TestRecordedRenditions(t *testing.T) {
	for _, c := range []struct {
		r    *DVRRenditions
		want []string
	}{
		{nil, nil},
		{word("all"), nil},
		{word("first"), []string{"src"}},
		{labels("360"), []string{"360"}},
		{labels("360", "src"), []string{"src", "360"}}, // in the ladder's order
		{labels("360", "720", "src"), nil},             // every one
	} {
		s := full()
		s.DVR.Renditions = c.r
		assert.Equal(t, c.want, s.RecordedRenditions(), "%+v", c.r)
		s.Transcode = nil
		assert.Nil(t, s.RecordedRenditions(), "no ladder")
	}
	s := full()
	s.DVR = nil
	assert.Nil(t, s.RecordedRenditions(), "no dvr")
	s = full()
	s.DVR.Renditions = word("first")
	s.Transcode.Renditions = s.Transcode.Renditions[:1]
	assert.Nil(t, s.RecordedRenditions(), "the first of one is every one")
}

// An edit of what is recorded is live; all is the default. The written word
// stays apart from the key left out, in the ETag as in the document.
func TestDVRRenditionsDiff(t *testing.T) {
	with := func(r *DVRRenditions) Stream {
		s := full()
		s.DVR.Renditions = r
		return s
	}
	for _, c := range []struct {
		name     string
		old, new *DVRRenditions
		want     Change
	}{
		{"none and all", nil, word("all"), ChangeNone},
		{"all and none", word("all"), nil, ChangeNone},
		{"all to first", nil, word("first"), ChangeLive},
		{"first to a list", word("first"), labels("360"), ChangeLive},
		{"another list", labels("360"), labels("720"), ChangeLive},
		{"the same list", labels("360"), labels("360"), ChangeNone},
	} {
		assert.Equal(t, c.want, Diff(with(c.old), with(c.new)), c.name)
	}
	assert.NotEqual(t, with(nil).ETag(), with(word("all")).ETag())
	assert.False(t, with(nil).Same(with(word("all"))))
	assert.NotEqual(t, with(word("first")).ETag(), with(labels("first")).ETag())
	assert.True(t, with(labels("360")).Same(with(labels("360"))))

	old := with(word("all"))
	Diff(old, with(nil))
	assert.Equal(t, word("all"), old.DVR.Renditions, "Diff leaves its arguments as they were")
	r := with(labels("360"))
	c := r.Clone()
	c.DVR.Renditions.Labels[0] = "x"
	assert.Equal(t, labels("360"), r.DVR.Renditions, "Clone is deep")
}

func TestDVRRenditionsJSONAndYAML(t *testing.T) {
	const head = `{"name":"cam","inputs":[{"url":"udp://:5000"}],"dvr":{"retention_hours":24,"renditions":`
	for text, want := range map[string]*DVRRenditions{
		`null`:          nil,
		`"all"`:         word("all"),
		`"first"`:       word("first"),
		`["720","360"]`: labels("720", "360"),
		`[]`:            labels(),
	} {
		s, err := Decode(strings.NewReader(head + text + `}}`))
		require.NoError(t, err, text)
		assert.Equal(t, want, s.DVR.Renditions, text)
		b, err := json.Marshal(s.DVR)
		require.NoError(t, err)
		if want == nil {
			assert.JSONEq(t, `{"retention_hours":24}`, string(b))
		} else {
			assert.JSONEq(t, `{"retention_hours":24,"renditions":`+text+`}`, string(b))
		}

		// JSON is YAML, and what is written back reads the same.
		var d DVR
		require.NoError(t, strictYAML(string(b), &d), text)
		assert.Equal(t, *s.DVR, d, text)
		y, err := yaml.Marshal(d)
		require.NoError(t, err)
		d = DVR{}
		require.NoError(t, strictYAML(string(y), &d), string(y))
		assert.Equal(t, *s.DVR, d, string(y))
	}

	// A label that is a number needs no quotes, as in transcode.renditions.
	var d DVR
	require.NoError(t, strictYAML("retention_hours: 1\nrenditions: [720, 1080p]\n", &d))
	assert.Equal(t, labels("720", "1080p"), d.Renditions)

	for _, text := range []string{`5`, `true`, `{"first":true}`, `[["720"]]`, `[720]`, `[{"label":"720"}]`} {
		_, err := Decode(strings.NewReader(head + text + `}}`))
		assert.EqualError(t, err, "spec: decode: dvr.renditions: want all, first or a list of labels", text)
	}
	for _, text := range []string{"{first: true}", "[[720]]", "[{label: secret}]"} {
		err := strictYAML("retention_hours: 1\nrenditions: "+text+"\n", &d)
		if assert.Error(t, err, text) {
			assert.Contains(t, err.Error(), "line 2: dvr.renditions: want all, first or a list of labels", text)
			assert.NotContains(t, err.Error(), "secret")
		}
	}
}
