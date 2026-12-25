package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// TestStreamTexts: a title, a description and tags set through the API are
// stored in the file as written, touch nothing that runs, and are in the
// list, the document, the resolved one and the status. The secret of a URL
// in one is shown to nobody, and kept through a stream PUT and a config PUT
// of what was shown. A text that is refused is a 422 that names the key and
// quotes nothing, and none of it reaches the log.
func TestStreamTexts(t *testing.T) {
	s := testConfig(t, func(su *setup) { su.Text = baseText(streamYAML("cam", "{hls: true}")) })
	gen := s.generation("cam")
	put := func(sp spec.Stream) response {
		t.Helper()
		return s.do(http.MethodPut, "/api/v1/streams/cam", "ops", jsonOf(t, sp))
	}
	stored := func() spec.Stream {
		t.Helper()
		sp, ok := s.Get("cam")
		require.True(t, ok)
		return sp
	}

	sp := stored()
	sp.Title = `Tin <script>"tức"</script>`
	sp.Description = "zq-desc: ế\r\nrtsp://ops:zq-secret@cam.example/1\n# hết\n"
	sp.Tags = []string{"zq-tag", "007", "HD"}
	etag := s.etagOf("cam")
	res := put(sp)
	require.Equal(t, http.StatusOK, res.code, res.body)
	applied, shown := putAnswer(t, res)
	assert.Equal(t, "metadata", applied)
	assert.True(t, shown.SameMetadata(sp.Redacted()))
	assert.NotEqual(t, etag, res.header.Get("ETag"))
	assert.Equal(t, sp, stored())
	assert.True(t, testParse(t, s.fileText()).Doc.Streams[0].SameMetadata(sp), s.fileText())

	for _, path := range []string{"/api/v1/streams", "/api/v1/streams/cam", "/api/v1/streams/cam/resolved", "/api/v1/streams/cam/status", "/api/v1/status"} {
		res := s.do(http.MethodGet, path, "eye", "")
		require.Equal(t, http.StatusOK, res.code, path)
		assert.Equal(t, "application/json", res.header.Get("Content-Type"), path)
		assert.Contains(t, res.body, `"tags":["zq-tag","007","HD"]`, path)
		assert.Contains(t, res.body, `"title":"Tin `, path)
		assert.NotContains(t, res.body, "zq-secret", path)
		assert.Equal(t, !strings.Contains(path, "status"), strings.Contains(res.body, "zq-desc"), "%s: the description", path)
	}

	// What was shown, sent back with another edit: the secret stays.
	shown.Tags = append(shown.Tags, "new")
	res = put(shown)
	require.Equal(t, http.StatusOK, res.code, res.body)
	sp.Tags = append(sp.Tags, "new")
	assert.Equal(t, sp, stored())
	text, tag := s.ConfigText()
	assert.NotContains(t, string(text), "zq-secret")
	edited := strings.Replace(string(text), "zq-tag", "zq-tag2", 1)
	_, err := s.PutConfig(bg, []byte(edited), tag)
	require.NoError(t, err)
	sp.Tags[0] = "zq-tag2"
	assert.Equal(t, sp, stored())

	for want, edit := range map[string]func(*spec.Stream){
		"title: 129 characters, want at most 128":       func(b *spec.Stream) { b.Title = strings.Repeat("ế", 129) },
		"description: holds a control character":        func(b *spec.Stream) { b.Description = "zq-desc\x00" },
		"tags[1]: repeats tags[0]":                      func(b *spec.Stream) { b.Tags = []string{"zq-tag", "zq-tag"} },
		"description: holds the redaction mask and the": func(b *spec.Stream) { b.Description = "zq-desc rtsp://ops:xxxxx@cam.example/1" },
	} {
		bad := stored()
		edit(&bad)
		res := put(bad)
		assert.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
		assert.Contains(t, res.body, want)
		assert.NotContains(t, res.body, "zq-", want)
	}
	assert.Equal(t, sp, stored())
	assert.Equal(t, gen, s.generation("cam"), "nothing was rebuilt")
	assert.NotContains(t, s.logs.String(), "zq-")
}
