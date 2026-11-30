package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/vod"
)

// vodYAML is a vod section holding the mounts, each a name and a path, as
// pairs.
func vodYAML(pairs ...string) string {
	s := "vod:\n"
	for i := 0; i+1 < len(pairs); i += 2 {
		s += "  - name: " + pairs[i] + "\n    path: " + pairs[i+1] + "\n"
	}
	return s
}

func TestParseVOD(t *testing.T) {
	streams := "streams:\n" + streamYAML("cam")

	p := parseOK(t, head()+streams)
	assert.Empty(t, p.Mounts.Names())
	assert.Nil(t, p.Doc.VOD)
	assert.True(t, p.Mounts.Equal(vod.Mounts{}))

	p = parseOK(t, head()+"vod: []\n"+streams)
	assert.Empty(t, p.Mounts.Names())
	assert.Empty(t, p.Doc.VOD)
	assert.True(t, p.Mounts.Equal(vod.Mounts{}))

	p = parseOK(t, head()+vodYAML("movies", "/srv/media/movies", "clips", "/srv/media/clips")+streams)
	assert.Equal(t, []string{"clips", "movies"}, p.Mounts.Names())
	assert.Equal(t, []vod.Mount{{Name: "movies", Path: "/srv/media/movies"}, {Name: "clips", Path: "/srv/media/clips"}}, p.Doc.VOD)
	root, ok := p.Mounts.Root("movies")
	assert.True(t, ok)
	assert.Equal(t, "/srv/media/movies", root)
	assert.Equal(t, []string{"cam"}, streamNamesOf(p))

	// The lenient parse keeps the mounts too.
	p, skipped, err := ParseLenient([]byte(head()+vodYAML("movies", "/srv/media/movies")+streams), testOpt)
	require.NoError(t, err)
	assert.Empty(t, skipped)
	assert.Equal(t, []string{"movies"}, p.Mounts.Names())
}

func streamNamesOf(p Parsed) []string {
	names := make([]string, 0, len(p.Doc.Streams))
	for _, s := range p.Doc.Streams {
		names = append(names, s.Name)
	}
	return names
}

func TestParseVODErrors(t *testing.T) {
	many := make([]string, 0, 2*(vod.MaxMounts+1))
	for i := range vod.MaxMounts + 1 {
		many = append(many, fmt.Sprintf("m%d", i), fmt.Sprintf("/srv/m%d", i))
	}
	cases := []struct {
		section string
		want    []string
	}{
		{vodYAML("Movies", "/srv/a"), []string{"vod[0].name: a VOD name must match ^[a-z][a-z0-9-]{0,31}$"}},
		{vodYAML("rtmp", "/srv/a"), []string{`vod[0].name: "rtmp" is an input scheme or reserved for one: a VOD name may not be one`}},
		{vodYAML("movies", "/srv/a", "clips", "/srv/b", "movies", "/srv/c"), []string{`vod[2].name: "movies" is repeated (vod[0])`}},
		{vodYAML("a", "relative/x"), []string{"vod[0].path: is not absolute"}},
		{vodYAML("a", `""`), []string{"vod[0].path: is not absolute"}},
		{vodYAML("a", "/srv/../x"), []string{`vod[0].path: is not clean (no ".", "..", empty segment or trailing separator)`}},
		{vodYAML("a", "/srv/x/"), []string{`vod[0].path: is not clean (no ".", "..", empty segment or trailing separator)`}},
		{vodYAML("a", "/"+strings.Repeat("x", vod.MaxRootBytes)), []string{"vod[0].path: is longer than 4096 bytes"}},
		{vodYAML("a", "relative", "B", "/srv/b"), []string{"vod[0].path: is not absolute", "vod[1].name: a VOD name must match ^[a-z][a-z0-9-]{0,31}$"}},
		{vodYAML("a", "/"), []string{"vod[0].path: overlaps the system directory /etc"}},
		{vodYAML("a", "/etc/videos"), []string{"vod[0].path: overlaps the system directory /etc"}},
		{vodYAML("a", "/run/media/u/disk"), []string{"vod[0].path: overlaps the system directory /run"}},
		{vodYAML("a", "/srv/x", "b", "/proc/1"), []string{"vod[1].path: overlaps the system directory /proc"}},
		{vodYAML(many...), []string{"vod: 65 mounts, want at most 64"}},
	}
	streams := "streams:\n" + streamYAML("cam")
	for _, c := range cases {
		text := []byte(head() + c.section + streams)
		_, err := Parse(text, testOpt)
		var es Errors
		require.ErrorAs(t, err, &es, c.section)
		got := make([]string, len(es))
		for i, e := range es {
			got[i] = e.Error()
		}
		assert.Equal(t, c.want, got, c.section)

		// At start a bad entry is an error too, never a skipped entry.
		p, skipped, err := ParseLenient(text, testOpt)
		require.ErrorAs(t, err, &es, c.section)
		assert.Equal(t, c.want, strings.Split(err.Error(), "; "), c.section)
		assert.Nil(t, skipped)
		assert.Empty(t, p.Mounts.Names())
	}

	// The errors join the other top-level errors.
	_, err := Parse([]byte("version: 2\n"+head()[len("version: 1\n"):]+vodYAML("Movies", "/srv/a")), testOpt)
	assert.Equal(t, "version: 2, want 1; vod[0].name: a VOD name must match ^[a-z][a-z0-9-]{0,31}$", errText(t, err))

	// An unknown key of an entry is the strict decoder's error.
	_, err = Parse([]byte(head()+"vod:\n  - name: a\n    path: /srv/a\n    readonly: true\n"), testOpt)
	var se *SyntaxError
	require.ErrorAs(t, err, &se)
	assert.Contains(t, err.Error(), "field readonly not found")
}

func TestParseVODNodeRules(t *testing.T) {
	cases := map[string]string{
		"anchor":   "vod:\n  - &m\n    name: a\n    path: /srv/a\n  - *m\n",
		"merge":    "vod:\n  - name: a\n    path: /srv/a\n  - <<: {path: /srv/b}\n    name: b\n",
		"number":   "vod:\n  - name: a\n    path: 0x10\n",
		"float":    "vod:\n  - name: a\n    path: 1.5\n",
		"binary":   "vod:\n  - name: a\n    path: !!binary L3Nydi9h\n",
		"underbar": "vod:\n  - name: a\n    path: 1_000\n",
	}
	want := map[string]string{
		"anchor":   msgAnchor,
		"merge":    msgAnchor,
		"number":   msgNumber,
		"float":    msgNumber,
		"binary":   msgBinary,
		"underbar": msgNumber,
	}
	for name, section := range cases {
		_, err := Parse([]byte(head()+section), testOpt)
		var es Errors
		require.ErrorAs(t, err, &es, name)
		assert.Contains(t, err.Error(), want[name], name)
		assert.Regexp(t, `^line [0-9]+: `, es[0].Error(), name)
		_, _, err = ParseLenient([]byte(head()+section), testOpt)
		assert.Contains(t, err.Error(), want[name], name)
	}
}

func TestMaskVOD(t *testing.T) {
	section := `# The VOD library.
vod:
  # films, read-only by hand
  - name: movies # the main library
    path: /srv/media/movies
  -   name:   clips
      path: "/srv/media/clips"   # quoted
  - {name: shorts, path: '/srv/media/short films'}
`
	plain := head() + section + "streams:\n  - name: cam\n    inputs:\n      - url: udp://239.0.0.1:1234\n"
	parseOK(t, plain)
	out, err := Mask([]byte(plain))
	require.NoError(t, err)
	assert.Equal(t, plain, string(out), "a text with nothing to hide comes back as it is")

	// Beside a secret, the section is still copied byte for byte.
	text := secretText() + section
	parseOK(t, text)
	out = checkMask(t, text, camPassword, camPushKey, camSRTPass, dvrPassword)
	assert.True(t, strings.HasSuffix(string(out), section), "the vod section changed:\n%s", out)
}
