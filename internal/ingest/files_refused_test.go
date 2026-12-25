package ingest

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// fileRefusal is R-V6's refusal of the local file form u, which it shows redacted.
func fileRefusal(u string) string {
	return "ingest: parse " + Redact(u) + ": a file is read through a VOD mount: write <vod_name>://<path in the VOD>"
}

// A bare path and a file:// URL, in any case, with any host and any query, are refused by Parse, ParseInput and
// OpenInput with ErrFileInput and R-V6's text; ParseDev and OpenDev read them as HEAD's Parse and Open did (R-V7).
func TestParseRefusesFiles(t *testing.T) {
	written := []string{ // shown as written
		"/srv/a.ts", "a.ts", "file:///srv/a.ts", "file://localhost/a.ts", "file:///a.ts?loop=1&pace=0",
		"file:///a.ts?loop=maybe",
	}
	for _, u := range written {
		_, err := Parse(u)
		assert.EqualError(t, err, "ingest: parse "+u+": a file is read through a VOD mount: "+
			"write <vod_name>://<path in the VOD>", u)
	}
	_, err := Parse("file:///a?" + kPass + "=" + vSecret)
	require.ErrorIs(t, err, ErrFileInput)
	assert.NotContains(t, err.Error(), vSecret, "the URL is redacted")

	// The other forms are shown as Redact shows them: the scheme in lower case, an unparsable URL as <invalid url>.
	// A "://" in the query or the fragment does not hide the file scheme url.Parse finds.
	hidden := []string{"file:/srv/a.ts?x=://", "file:/srv/a.ts#://", "FILE:/srv/a.ts?a=://b", "file:/a://b"}
	for _, u := range append(append(written, hidden...), "FILE:///a.ts", "File://evil/a.ts", "file://", "file:///a b%zz") {
		_, err := Parse(u)
		require.ErrorIs(t, err, ErrFileInput, u)
		assert.EqualError(t, err, fileRefusal(u), u)

		_, err = ParseInput(Input{URL: u, Program: 2, Headers: NewHeaders(map[string]string{"A": "x"})})
		require.ErrorIs(t, err, ErrFileInput, u)
		assert.EqualError(t, err, fileRefusal(u), u)

		r, err := OpenInput(context.Background(), Input{URL: u}, Env{VOD: fixtureMounts(t)})
		require.ErrorIs(t, err, ErrFileInput, u)
		assert.EqualError(t, err, fileRefusal(u), u)
		assert.Nil(t, r)
		_, err = Open(context.Background(), u, Env{})
		require.ErrorIs(t, err, ErrFileInput, u)
	}

	// The forms that name a real file are refused too, before any I/O; ParseDev and OpenDev read each.
	abs, rel := fixtureAbs(t, "h264_aac_640.ts"), fixturePath("h264_aac_640.ts")
	slash := filepath.ToSlash(abs)
	for _, tt := range []struct {
		url  string
		spec Spec
	}{
		{abs, Spec{Pace: true}},
		{rel, Spec{Pace: true}},
		{"file://" + slash, Spec{Pace: true}},
		{"FILE://" + slash, Spec{Pace: true}},
		{"file://localhost" + slash, Spec{Pace: true}},
		{"file://" + slash + "?loop=1&pace=0", Spec{}},
		{"file:" + slash + "?x=://", Spec{Pace: true}},
		{"file:" + slash + "#://", Spec{Pace: true}},
		{"FILE:" + slash + "?a=://b", Spec{Pace: true}},
	} {
		_, err := Parse(tt.url)
		require.ErrorIs(t, err, ErrFileInput, tt.url)
		_, err = OpenInput(context.Background(), Input{URL: tt.url}, Env{})
		require.ErrorIs(t, err, ErrFileInput, tt.url)

		spec, err := ParseDev(tt.url)
		require.NoError(t, err, tt.url)
		assert.Equal(t, tt.spec, spec, tt.url)
		r, err := OpenDev(context.Background(), Input{URL: tt.url}, Env{})
		require.NoError(t, err, tt.url)
		assert.Equal(t, tt.spec, r.Spec(), tt.url)
		f, err := r.Read()
		require.NoError(t, err, tt.url)
		assert.NotEmpty(t, f.Data, tt.url)
		require.NoError(t, r.Close())
	}

	// A file:// URL with another host is HEAD's refusal through ParseDev, and no ErrFileInput.
	_, err = ParseDev("file://evil/a.ts")
	require.EqualError(t, err, `ingest: parse file://evil/a.ts: file url has host "evil"`)
	assert.NotErrorIs(t, err, ErrFileInput)
}

// CheckMounts adds the mounts there are to R-V6's refusal of a local file form.
func TestCheckMountsFiles(t *testing.T) {
	dir := t.TempDir()
	m, errs := vod.New([]vod.Mount{{Name: "movies", Path: dir}, {Name: "clips", Path: dir}})
	require.Empty(t, errs)
	for _, u := range []string{"/srv/a.ts", "file:///srv/a.ts"} {
		err := CheckMounts(Input{URL: u}, m)
		require.ErrorIs(t, err, ErrFileInput, u)
		assert.EqualError(t, err, fileRefusal(u)+"; the VOD mounts are: clips, movies", u)
		assert.True(t, strings.HasSuffix(err.Error(), "; the VOD mounts are: clips, movies"), u)

		err = CheckMounts(Input{URL: u}, vod.Mounts{})
		require.ErrorIs(t, err, ErrFileInput, u)
		assert.EqualError(t, err, fileRefusal(u)+"; no VOD mount is configured (add one under vod: in the config)", u)
	}
}
