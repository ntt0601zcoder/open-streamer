package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// dvrYAML is a dvr section of the given lines, each a key and its value,
// indented under the section.
func dvrYAML(lines ...string) string {
	s := "dvr:\n"
	for _, l := range lines {
		s += "  " + l + "\n"
	}
	return s
}

func TestDVRSection(t *testing.T) {
	// Absent: the zero section, DVR off, and a document written without it.
	p := parseOK(t, head())
	assert.Zero(t, p.Doc.DVR)
	b, err := yaml.Marshal(p.Doc)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "dvr")

	// Given, the directory is kept as written, and written back.
	p = parseOK(t, head()+dvrYAML("dir: /var/lib/x"))
	assert.Equal(t, DVR{Dir: "/var/lib/x"}, p.Doc.DVR)
	b, err = yaml.Marshal(p.Doc)
	require.NoError(t, err)
	assert.Contains(t, string(b), "dvr:\n    dir: /var/lib/x\n")
	assert.Equal(t, DVR{Dir: "/srv/dvr"}, parseOK(t, head()+"dvr: {dir: /srv/dvr}\n").Doc.DVR)

	// An empty dir, an empty section and a null one are DVR off.
	for _, text := range []string{dvrYAML(`dir: ""`), "dvr: {}\n", "dvr:\n"} {
		assert.Zero(t, parseOK(t, head()+text).Doc.DVR, text)
	}

	// Refused, each naming its key and never the path.
	for _, c := range []struct{ dir, want string }{
		{"rel/path", "must be an absolute path"},
		{"./dvr", "must be an absolute path"},
		{"/", "must not be /"},
		{"/a/../b", "must be clean"},
		{"/a//b", "must be clean"},
		{"/a/./b", "must be clean"},
		{"/var/lib/dvr/", "must be clean"},
		{"//", "must be clean"},
		// Control bytes come first, also in a path that is otherwise
		// fine; the YAML is double-quoted so that the escapes are read.
		{`"/srv/a\nb"`, "holds a control byte"},
		{`"/srv/a\x00b"`, "holds a control byte"},
		{`"/srv/a\tb"`, "holds a control byte"},
		{`"/srv/a\x01b"`, "holds a control byte"},
		{`"/srv/a\x7fb"`, "holds a control byte"},
		{`"/srv/a\u0085b"`, "holds a control byte"},
		{`"/srv/a\u2028b"`, "holds a control byte"},
		{`"/srv/a\u202Eb"`, "holds a control byte"},
		{`"/srv/\u2066dvr"`, "holds a control byte"},
		{`"/srv/\u061Cdvr"`, "holds a control byte"},
		{`"/srv/dvr\u200F"`, "holds a control byte"},
		{`"rel\npath/"`, "holds a control byte"},
	} {
		got := oneErr(t, head()+dvrYAML("dir: "+c.dir))
		assert.True(t, strings.HasPrefix(got, "dvr.dir: "), "%s: %q", c.dir, got)
		assert.Contains(t, got, c.want, c.dir)
		if c.dir != "/" {
			assert.NotContains(t, got, c.dir, "%s: the error quotes the path", c.dir)
		}
		assert.NotContains(t, got, "srv", "%s: the error quotes the path", c.dir)
		if c.want == "holds a control byte" {
			assert.Equal(t, "dvr.dir: the directory holds a control byte", got, c.dir)
		}

		// At start the error stops the start, as every other section's.
		lp, skipped, err := ParseLenient([]byte(head()+dvrYAML("dir: "+c.dir)), testOpt)
		var es Errors
		require.ErrorAs(t, err, &es, c.dir)
		assert.Equal(t, []string{got}, strings.Split(err.Error(), "; "), c.dir)
		assert.Nil(t, skipped)
		assert.Zero(t, lp)
	}

	// The error joins the other top-level errors, after the sessions'.
	_, err = Parse([]byte(head()+sessionsYAML("idle_timeout_sec: 4")+dvrYAML("dir: rel")), testOpt)
	assert.Equal(t, "sessions.idle_timeout_sec: 4, want 5 to 3600; dvr.dir: the directory must be an absolute path", errText(t, err))

	// An unknown key under the section is a syntax error: retention is a
	// stream's, never the server's.
	for _, key := range []string{"retention_sec: 3600", "retention_hours: 1", "max_size_mb: 100"} {
		_, err := Parse([]byte(head()+dvrYAML("dir: /var/lib/x", key)), testOpt)
		var se *SyntaxError
		require.ErrorAs(t, err, &se, key)
		assert.Contains(t, err.Error(), "field "+key[:strings.IndexByte(key, ':')]+" not found", key)
	}

	// The node-tree rules hold in the section.
	_, err = Parse([]byte(head()+dvrYAML("dir: 0x10")), testOpt)
	assert.Contains(t, errText(t, err), msgNumber)
	_, err = Parse([]byte(head()+dvrYAML("dir: !!binary L3Nydi9h")), testOpt)
	assert.Contains(t, errText(t, err), msgBinary)
}

func TestDVRDiffKeys(t *testing.T) {
	a := DVR{Dir: "/var/lib/dvr"}
	assert.Equal(t, []string{"dvr.dir"}, a.Diff(DVR{Dir: "/srv/dvr"}))
	assert.Equal(t, []string{"dvr.dir"}, a.Diff(DVR{}), "turned off")
	assert.Equal(t, []string{"dvr.dir"}, DVR{}.Diff(a), "turned on")
	assert.Nil(t, a.Diff(a))
	assert.Nil(t, DVR{}.Diff(DVR{}))
}

func TestDVRMaskShowsDir(t *testing.T) {
	for _, section := range []string{
		dvrYAML("dir: /var/lib/openstreamer/dvr"),
		dvrYAML("dir: /var/lib/openstreamer/dvr # where the recordings go"),
		"# dvr.dir: /var/lib/old\ndvr: {dir: '/srv/my dvr'}\n",
		dvrYAML(`dir: "/srv/token_secret/dvr"`),
	} {
		text := head() + section
		assert.Equal(t, shownUsers(text), string(checkMask(t, text)), section)
	}
}

// A stream's dvr.renditions: a word or a list of labels, checked against
// the ladder the stream runs, which may be its template's. An error names
// the entry, the line, the key and the label.
func TestStreamDVRRenditions(t *testing.T) {
	const ladder = "    transcode: {renditions: [{label: 720, height: 720, bitrate_kbps: 2500}, {label: sd, height: 480, bitrate_kbps: 1200}]}"
	dvr := func(v string) string { return "    dvr:\n      retention_hours: 1\n      renditions: " + v }
	for v, want := range map[string]spec.DVRRenditions{
		"all":       {Mode: "all"},
		"first":     {Mode: "first"},
		"[720]":     {Labels: []string{"720"}},
		"[sd, 720]": {Labels: []string{"sd", "720"}},
	} {
		p := parseOK(t, head()+"streams:\n"+streamYAML("cam", ladder, dvr(v)))
		assert.Equal(t, &want, p.Doc.Streams[0].DVR.Renditions, v)
	}

	tmpl := "templates:\n" + tmplYAML("t", ladder)
	p := parseOK(t, head()+tmpl+"streams:\n"+streamYAML("cam", "    template: t", dvr("[sd]")))
	assert.Equal(t, []string{"sd"}, p.Resolved(p.Doc.Streams[0]).RecordedRenditions())

	for v, want := range map[string]string{
		"[720, 1080]":  `streams[0] (cam): line 7: dvr.renditions[1]: "1080" is not a label of transcode.renditions`,
		"last":         `streams[0] (cam): line 7: dvr.renditions: "last", want all, first or a list of labels`,
		"[]":           "streams[0] (cam): line 7: dvr.renditions: 0 labels, want 1 to 8",
		"{first: yes}": "streams[0] (cam): line 13: dvr.renditions: want all, first or a list of labels",
	} {
		_, err := Parse([]byte(head()+"streams:\n"+streamYAML("cam", ladder, dvr(v))), testOpt)
		assert.Equal(t, want, errText(t, err), v)
	}
	_, err := Parse([]byte(head()+tmpl+"streams:\n"+streamYAML("cam", "    template: t", dvr("[hd]"))), testOpt)
	assert.Contains(t, errText(t, err), `dvr.renditions[0]: "hd" is not a label of transcode.renditions`)
}
