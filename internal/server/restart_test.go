package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// An operator's restart over the API: a configured stream and a runtime one
// are built again without a write to the file, and the publisher of the
// runtime stream stays connected.
func TestServerRestartStream(t *testing.T) {
	s, _ := apServer(t, baseText("  - name: studio\n    inputs:\n      - url: \"publish://\"\n    outputs: {hls: true}\n"+
		"  - name: dark\n    disabled: true\n    inputs:\n      - url: \"publish://\"\n    outputs: {hls: true}\n")+
		sessionsYAML(secretOne)+templatesYAML(camsTemplate()))
	pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/cams/cam1", rtmp.Config{})
	s.playsHLS("cams-cam1")
	// studio has no publisher, so it never runs: its generation is enough.
	later := func(name string, than uint64) uint64 {
		t.Helper()
		var gen uint64
		require.Eventually(t, func() bool {
			st, _ := s.Status(name)
			gen = st.Generation
			return gen > than
		}, waitFor, 10*time.Millisecond, "%s has a generation after %d", name, than)
		return gen
	}
	file := s.fileText()
	since := s.Manager().Runtime()[0].Since

	for _, name := range []string{"studio", "cams-cam1"} {
		before := later(name, 0)
		res := s.do(http.MethodPost, "/api/v1/streams/"+name+"/restart", "ops", "")
		require.Equal(t, http.StatusAccepted, res.code, res.body)
		var st stream.Status
		require.NoError(t, json.Unmarshal([]byte(res.body), &st))
		assert.Equal(t, name, st.Name)
		later(name, before)
		assert.InDelta(t, 1, s.metric("openstreamer_stream_restarts_total", "stream", name, "reason", "operator"), 0)
	}
	s.playsHLS("cams-cam1")
	require.Len(t, s.Manager().Runtime(), 1)
	assert.Equal(t, since, s.Manager().Runtime()[0].Since, "the same runtime stream, with its publisher")
	assert.Equal(t, file, s.fileText())
	assert.Contains(t, s.logs.String(), `"route":"/api/v1/streams/{name}/restart","status":202`)

	for _, c := range []struct {
		name, user string
		code       int
		want       string
	}{
		{"nope", "ops", http.StatusNotFound, "no such stream"},
		{"dark", "ops", http.StatusConflict, "the stream is disabled"},
		{"studio", "eye", http.StatusForbidden, "forbidden"},
	} {
		res := s.do(http.MethodPost, "/api/v1/streams/"+c.name+"/restart", c.user, "")
		assert.Equal(t, c.code, res.code, res.body)
		assert.Contains(t, res.body, c.want)
	}
}

// A restart tries a stream left stopped again: it is 409 while the stream
// still cannot run, and starts it once what blocked it is gone.
func TestServerRestartStopped(t *testing.T) {
	const target = "/api/v1/streams/cam/restart"
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = withAssets(testExe(t), dir, ladderYAML("cam", camInput))
		su.Opt.TranscoderEnv = fakeEnv("ok")
	})
	require.Len(t, s.status().LoadErrors, 1, "the asset is missing")
	res := s.do(http.MethodPost, target, "ops", "")
	require.Equal(t, http.StatusConflict, res.code, res.body)
	assert.Contains(t, res.body, `"not_running"`)
	assert.Contains(t, res.body, "cannot run")

	file := s.fileText()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "logo.png"), pngOf(t, 4), 0o600))
	res = s.do(http.MethodPost, target, "ops", "")
	require.Equal(t, http.StatusAccepted, res.code, res.body)
	s.generation("cam")
	assert.Empty(t, s.status().LoadErrors)
	assert.Equal(t, file, s.fileText())

	t.Run("not while the config holds skipped entries", func(t *testing.T) {
		dir := t.TempDir()
		bad := "  - name: bad\n    inputs:\n      - url: rtmp://src.example/live/bad\n    colour: blue\n    outputs: {hls: true}\n"
		s := testConfig(t, func(su *setup) {
			su.Text = withAssets(testExe(t), dir, ladderYAML("cam", camInput), bad)
			su.Opt.TranscoderEnv = fakeEnv("ok")
		})
		require.NoError(t, os.WriteFile(filepath.Join(dir, "logo.png"), pngOf(t, 4), 0o600))
		res := s.do(http.MethodPost, target, "ops", "")
		assert.Equal(t, http.StatusConflict, res.code, res.body)
		assert.Contains(t, res.body, `"config_invalid_entries"`, "the asset is there: last_error is not the reason")
	})
	t.Run("not while the config in force is refused", func(t *testing.T) {
		dir := t.TempDir()
		db := filepath.Join(geoDir(t), "missing.mmdb")
		s := testConfig(t, func(su *setup) {
			su.Text = strings.Replace(withAssets(testExe(t), dir, ladderYAML("cam", camInput)),
				"users:\n", "sessions:\n  geoip_db: "+db+"\nusers:\n", 1)
			su.Opt.TranscoderEnv = fakeEnv("ok")
		})
		require.NoError(t, os.WriteFile(filepath.Join(dir, "logo.png"), pngOf(t, 4), 0o600))
		res := s.do(http.MethodPost, target, "ops", "")
		assert.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
		assert.Contains(t, res.body, `"invalid_config"`)
		assert.Contains(t, res.body, "sessions.geoip_db: the file cannot be read")
		assert.NotContains(t, res.body, db)
	})
	t.Run("disabled or deleted before the retry", func(t *testing.T) {
		s := testConfig(t, func(su *setup) {
			su.Text = baseText("  - name: dark\n    disabled: true\n    inputs:\n      - url: rtmp://src.example/live/dark\n    outputs: {hls: true}\n")
		})
		require.Empty(t, s.status().LoadErrors)
		require.ErrorIs(t, s.startStopped(bg, "dark"), stream.ErrDisabled)
		require.ErrorIs(t, s.startStopped(bg, "gone"), stream.ErrNoStream)
	})
}
