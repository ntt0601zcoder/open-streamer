package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// vodWarn is the log line of a mount whose directory cannot be opened.
const vodWarn = "server: vod: the directory of a mount cannot be opened"

// vodSection is a vod section of the mounts given as name, path pairs.
func vodSection(pairs ...string) string {
	out := "vod:\n"
	for i := 0; i+1 < len(pairs); i += 2 {
		out += "  - name: " + pairs[i] + "\n    path: " + strconv.Quote(pairs[i+1]) + "\n"
	}
	return out
}

// vodText is a whole config with the vod section sec ("" for none) and the
// given stream entries.
func vodText(sec string, streams ...string) string {
	return strings.Replace(baseText(streams...), "users:\n", sec+"users:\n", 1)
}

// vodStream is a stream entry named name reading the input in.
func vodStream(name, in string) string {
	return "  - name: " + name + "\n    inputs:\n      - url: " + strconv.Quote(in) + "\n    outputs: {hls: true}\n"
}

// apiError decodes an API error body.
func apiError(t *testing.T, res response) (code string, errs []string) {
	t.Helper()
	var body struct {
		Error struct {
			Code   string   `json:"code"`
			Errors []string `json:"errors"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(res.body), &body), res.body)
	return body.Error.Code, body.Error.Errors
}

// vodMounts is GET /api/v1/vod as the viewer.
func (s *testServer) vodMounts() []api.VODMount {
	s.t.Helper()
	res := s.do(http.MethodGet, "/api/v1/vod", "eye", "")
	require.Equal(s.t, http.StatusOK, res.code, res.body)
	var body struct {
		Mounts []api.VODMount `json:"mounts"`
	}
	require.NoError(s.t, json.Unmarshal([]byte(res.body), &body))
	return body.Mounts
}

// vodListing is GET /api/v1/vod/<mount>/files?dir=<dir> as the viewer.
func (s *testServer) vodListing(mount, dir string) api.VODListing {
	s.t.Helper()
	res := s.do(http.MethodGet, "/api/v1/vod/"+mount+"/files?dir="+dir, "eye", "")
	require.Equal(s.t, http.StatusOK, res.code, res.body)
	var ls api.VODListing
	require.NoError(s.t, json.Unmarshal([]byte(res.body), &ls))
	return ls
}

// usedBy returns the used_by of the listed file name.
func usedBy(t *testing.T, ls api.VODListing, name string) []string {
	t.Helper()
	for _, e := range ls.Entries {
		if e.Name == name {
			require.NotNil(t, e.UsedBy)
			return e.UsedBy
		}
	}
	require.Fail(t, "no entry "+name)
	return nil
}

// deleteVOD is DELETE /api/v1/vod/<mount>/files/<rel> as the editor.
func (s *testServer) deleteVOD(mount, rel string) response {
	s.t.Helper()
	return s.do(http.MethodDelete, "/api/v1/vod/"+mount+"/files/"+rel, "ops", "")
}

// inUse asserts a 409 vod_file_in_use naming streams.
func inUse(t *testing.T, res response, streams ...string) {
	t.Helper()
	require.Equal(t, http.StatusConflict, res.code, res.body)
	code, errs := apiError(t, res)
	assert.Equal(t, "vod_file_in_use", code)
	assert.Equal(t, streams, errs)
}

// writeFile writes b as dir/rel, its directories made.
func writeFile(t *testing.T, dir, rel string, b []byte) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, b, 0o644))
}

// running waits until the stream runs.
func (s *testServer) running(name string) {
	s.t.Helper()
	_ = s.generation(name)
}

func TestServerVODApply(t *testing.T) {
	movies, other := t.TempDir(), t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = vodText(vodSection("movies", movies), vodStream("cam", "movies://a.mp4"))
	})
	s.running("cam")
	assert.Equal(t, 0, strings.Count(s.logs.String(), vodWarn))

	// Removing the mount a running stream names is refused, naming the
	// stream and the mounts, and nothing is written.
	before := s.fileText()
	res := s.putConfig(vodText(vodSection("clips", other), vodStream("cam", "movies://a.mp4")))
	require.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
	code, errs := apiError(t, res)
	assert.Equal(t, "invalid_spec", code)
	assert.Equal(t, []string{`stream "cam": check: inputs[0]: ingest: vod: movies://a.mp4: no VOD mount is named "movies"; the VOD mounts are: clips`}, errs)
	assert.Equal(t, before, s.fileText())
	assert.Equal(t, []string{"movies"}, s.Manager().VOD().Names())

	// Renamed together with the stream's input: the input changes live.
	res = s.putConfig(vodText(vodSection("films", movies), vodStream("cam", "films://a.mp4")))
	require.Equal(t, http.StatusOK, res.code, res.body)
	out := decodeApply(t, res)
	assert.Equal(t, "live", applied(t, out, "cam"))
	assert.Equal(t, []string{}, out.RestartRequired)

	// Its path changed: accepted, the stream unchanged.
	gen := s.generation("cam")
	res = s.putConfig(vodText(vodSection("films", other), vodStream("cam", "films://a.mp4")))
	require.Equal(t, http.StatusOK, res.code, res.body)
	out = decodeApply(t, res)
	assert.Equal(t, "unchanged", applied(t, out, "cam"))
	assert.Equal(t, []string{}, out.RestartRequired)
	assert.Equal(t, gen, s.generation("cam"))
	root, _ := s.Manager().VOD().Root("films")
	assert.Equal(t, other, root)
	assert.Empty(t, s.status().RestartRequired)
	assert.Equal(t, 0, strings.Count(s.logs.String(), vodWarn))

	// Changed to a directory that is not there: one warn line, naming the
	// mount and not its path; the same text again logs nothing more.
	gone := filepath.Join(other, "gone")
	text := vodText(vodSection("films", gone), vodStream("cam", "films://a.mp4"))
	res = s.putConfig(text)
	require.Equal(t, http.StatusOK, res.code, res.body)
	logs := s.logs.String()
	require.Equal(t, 1, strings.Count(logs, vodWarn), logs)
	assert.Contains(t, logs, `"mount":"films"`)
	assert.NotContains(t, logs, gone, "no host path in the log")
	res = s.putConfig(text)
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.Equal(t, 1, strings.Count(s.logs.String(), vodWarn))

	t.Run("assets_dir", func(t *testing.T) {
		before := s.fileText()
		res := s.putConfig(strings.Replace(text, "server:\n", "server:\n  assets_dir: "+strconv.Quote(gone)+"\n", 1))
		require.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
		code, errs := apiError(t, res)
		assert.Equal(t, "invalid_config", code)
		require.Len(t, errs, 1)
		assert.True(t, strings.HasPrefix(errs[0], "vod[0].path and server.assets_dir: one contains the other"), errs[0])
		assert.Equal(t, "vod[0].path and server.assets_dir: one contains the other (move one of them)", errs[0], "the two are one path")
		assert.NotContains(t, res.body, other)
		assert.Equal(t, before, s.fileText())
	})

	t.Run("config file", func(t *testing.T) {
		// The server's own config file, by the path New was given.
		dir := filepath.Dir(s.path)
		res := s.putConfig(vodText(vodSection("films", dir), vodStream("cam", "films://a.mp4")))
		require.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
		code, errs := apiError(t, res)
		assert.Equal(t, "invalid_config", code)
		assert.Equal(t, []string{"vod[0].path and the config file: one contains the other (move the file out of the directory)"}, errs)
		assert.NotContains(t, res.body, dir)
		root, _ := s.Manager().VOD().Root("films")
		assert.Equal(t, gone, root)
	})

	t.Run("reload", func(t *testing.T) {
		// A hand edit is judged the same way.
		s.handEdit(vodText(vodSection("films", filepath.Dir(s.path)), vodStream("cam", "films://a.mp4")))
		res := s.do(http.MethodPost, "/api/v1/reload", "ops", "")
		require.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
		assert.Equal(t, "vod[0].path and the config file: one contains the other (move the file out of the directory)", s.status().LastReloadError)
	})
}

func TestServerVODLoad(t *testing.T) {
	clips := t.TempDir()
	gone := filepath.Join(t.TempDir(), "gone")
	s := testConfig(t, func(su *setup) {
		su.Text = vodText(vodSection("movies", gone, "clips", clips),
			vodStream("cam", "alias://a.mp4"), vodStream("ok", "clips://a.mp4"))
	})
	s.running("ok")
	st, ok := s.Manager().Status("cam")
	require.True(t, ok)
	assert.Equal(t, "stopped", st.State)
	want := `stream "cam": check: inputs[0]: ingest: vod: alias://a.mp4: no VOD mount is named "alias"; the VOD mounts are: clips, movies`
	assert.Equal(t, []string{want}, s.status().LoadErrors)

	logs := s.logs.String()
	require.Equal(t, 1, strings.Count(logs, vodWarn), logs)
	assert.Contains(t, logs, `"mount":"movies"`)
	assert.NotContains(t, logs, gone, "no host path in the log")
	assert.NotContains(t, logs, `"mount":"clips"`)

	assert.Equal(t, []api.VODMount{
		{Name: "clips", Available: true, UsedBy: []string{"ok"}},
		{Name: "movies", Available: false, UsedBy: []string{}},
	}, s.vodMounts())

	t.Run("mount holds the config file", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "openstreamer.yaml")
		require.NoError(t, os.WriteFile(path, []byte(vodText(vodSection("movies", dir))), 0o600))
		want := "vod[0].path and the config file: one contains the other (move the file out of the directory)"
		_, err := New(path, Options{LogOut: &lockedBuffer{}, RequiredIterations: testIter})
		var errs config.Errors
		require.ErrorAs(t, err, &errs)
		assert.EqualError(t, err, want)

		// A relative path is made absolute first.
		t.Chdir(dir)
		_, err = New("openstreamer.yaml", Options{LogOut: &lockedBuffer{}, RequiredIterations: testIter})
		assert.EqualError(t, err, want)
		_, err = New("./openstreamer.yaml", Options{LogOut: &lockedBuffer{}, RequiredIterations: testIter})
		assert.EqualError(t, err, want)
	})
}

func TestServerVODAPI(t *testing.T) {
	data, err := os.ReadFile("../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	movies := t.TempDir()
	s := testConfig(t, func(su *setup) { su.Text = vodText(vodSection("movies", movies)) })

	put := func() response {
		return s.do(http.MethodPut, "/api/v1/vod/movies/files/clips/a.ts", "ops", string(data),
			"Content-Type", "application/octet-stream")
	}
	res := put()
	require.Equal(t, http.StatusCreated, res.code, res.body)
	var ent api.VODEntry
	require.NoError(t, json.Unmarshal([]byte(res.body), &ent))
	assert.Equal(t, "movies://clips/a.ts", ent.Input)
	assert.Equal(t, []string{}, ent.UsedBy)
	assert.Equal(t, int64(len(data)), ent.Size)

	ls := s.vodListing("movies", "clips")
	assert.Equal(t, "movies", ls.Mount)
	assert.Equal(t, "clips", ls.Dir)
	require.Len(t, ls.Entries, 1)
	assert.Equal(t, "movies://clips/a.ts", ls.Entries[0].Input)
	assert.Equal(t, ent.ETag, ls.Entries[0].ETag)
	assert.Equal(t, []string{}, ls.Entries[0].UsedBy)
	root := s.vodListing("movies", "")
	require.Len(t, root.Entries, 1)
	assert.True(t, root.Entries[0].Dir)
	assert.Empty(t, root.Entries[0].Input)
	assert.Equal(t, []string{}, root.Entries[0].UsedBy)

	res = s.do(http.MethodGet, "/api/v1/vod/movies/files/clips/a.ts", "eye", "")
	require.Equal(t, http.StatusOK, res.code)
	assert.Equal(t, string(data), res.body)
	assert.Equal(t, ent.ETag, res.header.Get("ETag"))

	res = s.do(http.MethodPut, "/api/v1/streams/cam", "ops", streamJSON("cam", "movies://clips/a.ts", `{"hls":true}`))
	require.Equal(t, http.StatusCreated, res.code, res.body)
	s.running("cam")
	assert.Equal(t, []string{"cam"}, usedBy(t, s.vodListing("movies", "clips"), "a.ts"))
	assert.Equal(t, []api.VODMount{{Name: "movies", Available: true, UsedBy: []string{"cam"}}}, s.vodMounts())

	// A replacement answers with the stream that names the file.
	res = put()
	require.Equal(t, http.StatusOK, res.code, res.body)
	require.NoError(t, json.Unmarshal([]byte(res.body), &ent))
	assert.Equal(t, []string{"cam"}, ent.UsedBy)

	inUse(t, s.deleteVOD("movies", "clips/a.ts"), "cam")
	assert.FileExists(t, filepath.Join(movies, "clips", "a.ts"))

	res = s.do(http.MethodDelete, "/api/v1/streams/cam", "ops", "")
	require.Equal(t, http.StatusNoContent, res.code, res.body)
	res = s.deleteVOD("movies", "clips/a.ts")
	require.Equal(t, http.StatusNoContent, res.code, res.body)
	assert.NoFileExists(t, filepath.Join(movies, "clips", "a.ts"))

	t.Run("skipped entries", func(t *testing.T) {
		writeFile(t, movies, "b.ts", data)
		bad := "  - name: bad\n    inputs:\n      - url: rtmp://src.example/live/bad\n    colour: blue\n    outputs: {hls: true}\n"
		s := testConfig(t, func(su *setup) { su.Text = vodText(vodSection("movies", movies), bad) })
		res := s.deleteVOD("movies", "b.ts")
		require.Equal(t, http.StatusConflict, res.code, res.body)
		code, _ := apiError(t, res)
		assert.Equal(t, "config_invalid_entries", code)
		assert.FileExists(t, filepath.Join(movies, "b.ts"))
	})
}

func TestServerVODDeleteAlias(t *testing.T) {
	movies := t.TempDir()
	a := filepath.Join(movies, "a.mp4")
	link := filepath.Join(movies, "link.mp4")
	writeFile(t, movies, "a.mp4", []byte("a"))
	writeFile(t, movies, "b.mp4", []byte("b"))
	require.NoError(t, os.Symlink("a.mp4", link))
	s := testConfig(t, func(su *setup) {
		su.Text = vodText(vodSection("movies", movies, "alias", movies), vodStream("cam", "movies://a.mp4"))
	})
	s.running("cam")

	// A link no stream names goes, and only the link.
	res := s.deleteVOD("movies", "link.mp4")
	require.Equal(t, http.StatusNoContent, res.code, res.body)
	_, err := os.Lstat(link)
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.FileExists(t, a)
	st, _ := s.Manager().Status("cam")
	assert.Equal(t, "running", st.State)

	// The file cam reads, through a second mount of its directory: refused
	// by identity, while the listing matches by name.
	inUse(t, s.deleteVOD("alias", "a.mp4"), "cam")
	assert.Equal(t, []string{}, usedBy(t, s.vodListing("alias", ""), "a.mp4"))
	assert.Equal(t, []string{"cam"}, usedBy(t, s.vodListing("movies", ""), "a.mp4"))
	assert.Equal(t, []api.VODMount{
		{Name: "alias", Available: true, UsedBy: []string{}},
		{Name: "movies", Available: true, UsedBy: []string{"cam"}},
	}, s.vodMounts())

	// A link a stream names: refused by name; the file behind it: refused
	// by identity, for cam2 too.
	require.NoError(t, os.Symlink("a.mp4", link))
	res = s.do(http.MethodPut, "/api/v1/streams/cam2", "ops", streamJSON("cam2", "movies://link.mp4", `{"hls":true}`))
	require.Equal(t, http.StatusCreated, res.code, res.body)
	inUse(t, s.deleteVOD("movies", "link.mp4"), "cam2")
	inUse(t, s.deleteVOD("movies", "a.mp4"), "cam", "cam2")
	inUse(t, s.deleteVOD("alias", "link.mp4"), "cam2")
	_, err = os.Lstat(link)
	require.NoError(t, err)
	assert.FileExists(t, a)

	// An input whose file is missing matches by name only.
	res = s.do(http.MethodPut, "/api/v1/streams/cam3", "ops", streamJSON("cam3", "movies://gone.mp4", `{"hls":true}`))
	require.Equal(t, http.StatusCreated, res.code, res.body)
	res = s.deleteVOD("movies", "b.mp4")
	require.Equal(t, http.StatusNoContent, res.code, res.body)
	assert.NoFileExists(t, filepath.Join(movies, "b.mp4"))
	inUse(t, s.deleteVOD("movies", "gone.mp4"), "cam3")

	// A stream that reaches the target through a symlinked directory holds
	// it by identity; and the target reached that way is held by name.
	writeFile(t, movies, "dir/d.mp4", []byte("d"))
	require.NoError(t, os.Symlink("dir", filepath.Join(movies, "ldir")))
	res = s.do(http.MethodPut, "/api/v1/streams/cam4", "ops", streamJSON("cam4", "movies://ldir/d.mp4", `{"hls":true}`))
	require.Equal(t, http.StatusCreated, res.code, res.body)
	inUse(t, s.deleteVOD("movies", "dir/d.mp4"), "cam4")
	inUse(t, s.deleteVOD("alias", "dir/d.mp4"), "cam4")
	inUse(t, s.deleteVOD("movies", "ldir/d.mp4"), "cam4")
	assert.FileExists(t, filepath.Join(movies, "dir", "d.mp4"))

	// A disabled stream holds its file too.
	res = s.do(http.MethodPut, "/api/v1/streams/cam", "ops",
		`{"name":"cam","disabled":true,"inputs":[{"url":"movies://a.mp4"}],"outputs":{"hls":true}}`)
	require.Equal(t, http.StatusOK, res.code, res.body)
	inUse(t, s.deleteVOD("alias", "a.mp4"), "cam", "cam2")

	t.Run("file system fails", func(t *testing.T) {
		writeFile(t, movies, "c.mp4", []byte("c"))
		// failOn fails the stats of the paths rels, and runs the others.
		failOn := func(real func(vod.Mounts, string, string) (os.FileInfo, error), rels ...string) func(vod.Mounts, string, string) (os.FileInfo, error) {
			return func(m vod.Mounts, mount, rel string) (os.FileInfo, error) {
				if slices.Contains(rels, rel) {
					return nil, fmt.Errorf("vod: stat: %w", vod.ErrIO)
				}
				return real(m, mount, rel)
			}
		}
		realLstat, realStat := vodLstat, vodStat
		for _, tc := range []struct {
			name        string
			lstat, stat []string
			target      string
		}{
			{name: "target", lstat: []string{"c.mp4"}, target: "c.mp4"},
			// The name rule would match, and the answer is still 503.
			{name: "named target", lstat: []string{"a.mp4"}, target: "a.mp4"},
			{name: "input entry", lstat: []string{"gone.mp4"}, target: "c.mp4"},
			{name: "input file", stat: []string{"link.mp4"}, target: "c.mp4"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				vodLstat, vodStat = failOn(realLstat, tc.lstat...), failOn(realStat, tc.stat...)
				t.Cleanup(func() { vodLstat, vodStat = realLstat, realStat })
				require.ErrorIs(t, s.DeleteVODFile(bg, "movies", tc.target, ""), vod.ErrIO)
				res := s.deleteVOD("movies", tc.target)
				require.Equal(t, http.StatusServiceUnavailable, res.code, res.body)
				code, _ := apiError(t, res)
				assert.Equal(t, "unavailable", code)
				assert.FileExists(t, filepath.Join(movies, tc.target))
			})
		}
		res := s.deleteVOD("movies", "c.mp4")
		require.Equal(t, http.StatusNoContent, res.code, res.body)
	})

	t.Run("directory not synced", func(t *testing.T) {
		// The file removed, the directory's fsync failed: done, so 204, and
		// a warn line that names the mount and no path.
		writeFile(t, movies, "e.mp4", []byte("e"))
		was := vodDelete
		vodDelete = func(l *vod.Library, mount, rel, match string) error {
			if err := was(l, mount, rel, match); err != nil {
				return err
			}
			return fmt.Errorf("%w: %w", vod.ErrUnsynced, syscall.EIO)
		}
		t.Cleanup(func() { vodDelete = was })
		res := s.deleteVOD("movies", "e.mp4")
		require.Equal(t, http.StatusNoContent, res.code, res.body)
		assert.NoFileExists(t, filepath.Join(movies, "e.mp4"))
		var line string
		for l := range strings.SplitSeq(s.logs.String(), "\n") {
			if strings.Contains(l, "its directory could not be synced") {
				line = l
			}
		}
		require.NotEmpty(t, line, "the warn line")
		assert.Contains(t, line, `"mount":"movies"`)
		assert.NotContains(t, line, movies)
	})

	t.Run("refused path", func(t *testing.T) {
		res := s.deleteVOD("nope", "a.mp4")
		require.Equal(t, http.StatusNotFound, res.code, res.body)
		assert.Contains(t, res.body, "no such VOD mount")
		res = s.deleteVOD("movies", "a.txt")
		require.Equal(t, http.StatusNotFound, res.code, res.body)
		assert.Contains(t, res.body, "no VOD file can have this path")
	})
}

func TestServerVODNoHostPath(t *testing.T) {
	base := t.TempDir()
	movies := filepath.Join(base, "secret-mount-dir")
	require.NoError(t, os.Mkdir(movies, 0o755))
	writeFile(t, movies, "other.ts", []byte{0x47})
	s := testConfig(t, func(su *setup) {
		su.Opt.Open = nil // the real reader, which opens through the mount
		su.Text = vodText(vodSection("movies", movies), vodStream("cam", "movies://a.mp4"))
	})
	const want = "input 0: pipeline: open: ingest: vod: movies://a.mp4: no such file"
	var last string
	require.Eventually(t, func() bool {
		st, ok := s.Manager().Status("cam")
		last = st.LastError
		return ok && last == want
	}, waitFor, 5*time.Millisecond, "last_error %q", last)

	bodies := map[string]string{}
	for _, p := range []string{
		"/api/v1/streams/cam", "/api/v1/streams/cam/status", "/api/v1/streams",
		"/api/v1/config/status", "/api/v1/vod", "/api/v1/vod/movies/files",
		"/api/v1/vod/movies/files/a.mp4", "/api/v1/vod/movies/files/other.ts",
	} {
		res := s.do(http.MethodGet, p, "eye", "")
		bodies[p] = fmt.Sprintf("%d %s %v", res.code, res.body, res.header)
	}
	assert.Contains(t, bodies["/api/v1/streams/cam/status"], want)
	assert.Contains(t, bodies["/api/v1/vod/movies/files/a.mp4"], "no such VOD file")
	bodies["status"] = fmt.Sprintf("%+v", s.status())
	bodies["logs"] = s.logs.String()
	assert.Contains(t, bodies["logs"], "ingest: vod: movies://a.mp4: no such file")
	for k, b := range bodies {
		assert.NotContains(t, b, movies, k)
		assert.NotContains(t, b, "secret-mount-dir", k)
	}
}
