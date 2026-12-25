package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/dvr"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// dvrSection is a dvr section of dir.
func dvrSection(dir string) string { return "dvr:\n  dir: \"" + dir + "\"\n" }

// dvrEntry is a stream entry named name with the outputs outs, recording
// for hours, and extra lines (each a "key: value" of the entry).
func dvrEntry(name, outs string, hours int, extra ...string) string {
	s := streamYAML(name, outs) + "    dvr: {retention_hours: " + strconv.Itoa(hours) + "}\n"
	for _, e := range extra {
		s += "    " + e + "\n"
	}
	return s
}

// dvrText is a whole config with the dvr section of dir and the stream
// entries.
func dvrText(dir string, streams ...string) string { return baseText(streams...) + dvrSection(dir) }

// dvrDoc is GET /api/v1/streams/{name}/dvr as a viewer, with the query q
// ("" or "?...").
func (s *testServer) dvrDoc(name, q string) api.DVRInfo {
	s.t.Helper()
	res := s.do(http.MethodGet, "/api/v1/streams/"+name+"/dvr"+q, "eye", "")
	require.Equal(s.t, http.StatusOK, res.code, res.body)
	var in api.DVRInfo
	require.NoError(s.t, json.Unmarshal([]byte(res.body), &in), res.body)
	return in
}

// waitDVR waits until the route's document of name satisfies ok, and
// returns it.
func (s *testServer) waitDVR(name string, ok func(api.DVRInfo) bool, msg string) api.DVRInfo {
	s.t.Helper()
	var in api.DVRInfo
	require.Eventually(s.t, func() bool {
		in = s.dvrDoc(name, "")
		return ok(in)
	}, waitFor, 10*time.Millisecond, "%s: %+v", msg, &in)
	return in
}

// recorded waits until name records and lists n segments.
func (s *testServer) recorded(name string, n uint64) api.DVRInfo {
	s.t.Helper()
	return s.waitDVR(name, func(in api.DVRInfo) bool { return in.Recording && in.Segments >= n }, name+" does not record")
}

// fetch GETs a path of the media listener and returns its status, body and
// header.
func (s *testServer) fetch(path string) (int, []byte, http.Header) {
	s.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+s.Addrs().HTTP+path, nil)
	require.NoError(s.t, err)
	res, err := noRedirect.Do(req)
	require.NoError(s.t, err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	require.NoError(s.t, err)
	return res.StatusCode, b, res.Header
}

// noRedirect is a client that hands a redirect back.
var noRedirect = &http.Client{
	Timeout:       waitFor,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// edit replaces old with new in the config file's text and PUTs it; the
// PUT must succeed.
func (s *testServer) edit(old, new string) api.ApplyResult {
	s.t.Helper()
	cur := s.fileText()
	require.Contains(s.t, cur, old)
	res := s.putConfig(strings.Replace(cur, old, new, 1))
	require.Equal(s.t, http.StatusOK, res.code, res.body)
	return decodeApply(s.t, res)
}

// setDisabled disables or enables the stream entry of name.
func (s *testServer) setDisabled(name string, off bool) {
	s.t.Helper()
	entry := "  - name: " + name + "\n"
	if off {
		s.edit(entry, entry+"    disabled: true\n")
		return
	}
	s.edit(entry+"    disabled: true\n", entry)
}

// ended waits until name, just disabled, has no feed and its recording's
// writer has written everything the feed queued, and returns the document
// then: its newest is final. Attached alone does not say so: a feed's last
// segments may still be queued when it is closed. The writer seals the open
// chunk of a recording without a feed only after it has written its queue,
// so every chunk of rec, the recording's directory, has a summary then.
func (s *testServer) ended(name, rec string) api.DVRInfo {
	s.t.Helper()
	s.waitDVR(name, func(in api.DVRInfo) bool { return !in.Attached }, "the feed is still attached")
	require.Eventually(s.t, func() bool {
		dats := files(s.t, rec, ".dat")
		return len(dats) > 0 && len(files(s.t, rec, ".sum")) == len(dats)
	}, waitFor, 10*time.Millisecond, "the recording is not sealed")
	in := s.dvrDoc(name, "")
	require.NotNil(s.t, in.Newest)
	return in
}

// pastNewest waits until the wall clock is past in's newest recorded time
// by more than the 1 s rule that merges ranges: the scripted input runs
// faster than the clock.
func (s *testServer) pastNewest(in api.DVRInfo) {
	s.t.Helper()
	newest := in.Newest.Time()
	require.Eventually(s.t, func() bool { return time.Since(newest) > 1500*time.Millisecond }, waitFor+time.Minute, 20*time.Millisecond)
}

// gap disables name once it records into dir, waits until the wall clock is
// past its newest recorded time (pastNewest), and enables it again; it
// returns once name records a second range.
func (s *testServer) gap(name, dir string) {
	s.t.Helper()
	s.recorded(name, 1)
	s.setDisabled(name, true)
	s.pastNewest(s.ended(name, filepath.Join(dir, name)))
	s.setDisabled(name, false)
	s.waitDVR(name, func(in api.DVRInfo) bool { return in.Recording && len(in.Ranges) == 2 }, "no second range")
}

// files returns the names of the files of a recording's directory with the
// extension ext.
func files(t *testing.T, dir, ext string) []string {
	t.Helper()
	des, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	var out []string
	for _, de := range des {
		if strings.HasSuffix(de.Name(), ext) {
			out = append(out, de.Name())
		}
	}
	return out
}

// rangeQuery is the query of a resolved range of 2 s from the start of a
// recording's oldest range.
func rangeQuery(in api.DVRInfo) string {
	return fmt.Sprintf("from=%d&dur=2", in.Oldest.Time().Unix())
}

// uriRE is a URI attribute of an M3U8 tag.
var uriRE = regexp.MustCompile(`URI="([^"]+)"`)

// mpdRE is an initialization or media attribute of an MPD, and its
// SegmentTemplate's startNumber.
var (
	mpdInitRE  = regexp.MustCompile(`initialization="([^"]+)"`)
	mpdMediaRE = regexp.MustCompile(`media="([^"]+)" startNumber="(\d+)"`)
)

// uris returns the URIs of an M3U8, in order: its URI lines and its URI
// attributes.
func uris(body []byte) []string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(string(body)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "":
		case strings.HasPrefix(line, "#"):
			for _, m := range uriRE.FindAllStringSubmatch(line, -1) {
				out = append(out, m[1])
			}
		default:
			out = append(out, line)
		}
	}
	return out
}

// plays fetches path, a /dvr/ playlist or MPD, and every URI it lists, down
// to the media (at most the first three of each media playlist), each of
// which must answer 200. check, when set, is given every URI found. It
// returns how many URLs answered.
func (s *testServer) plays(path string, check func(uri string)) int {
	s.t.Helper()
	code, body, _ := s.fetch(path)
	require.Equal(s.t, http.StatusOK, code, "%s: %s", path, body)
	base := path[:strings.LastIndexByte(path[:strings.IndexByte(path+"?", '?')], '/')+1]
	n := 1
	get := func(uri string) []byte {
		if check != nil {
			check(uri)
		}
		code, b, _ := s.fetch(base + uri)
		assert.Equal(s.t, http.StatusOK, code, "%s%s", base, uri)
		n++
		return b
	}
	if strings.Contains(path, ".mpd") {
		for _, m := range mpdInitRE.FindAllStringSubmatch(string(body), -1) {
			get(m[1])
		}
		for _, m := range mpdMediaRE.FindAllStringSubmatch(string(body), -1) {
			get(strings.Replace(m[1], "$Number$", m[2], 1))
		}
		return n
	}
	segs := 0
	for _, u := range uris(body) {
		if strings.Contains(u, ".m3u8") {
			n += s.plays(base+u, check)
			continue
		}
		if strings.Contains(u, ".m4s") {
			if segs >= 3 {
				continue
			}
			segs++
		}
		get(u)
	}
	return n
}

func TestServerDVRPlays(t *testing.T) {
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, dvrEntry("cam", "{hls: true, dash: true}", 24))
	})
	s.generation("cam")
	in := s.recorded("cam", 2)
	assert.True(t, in.Enabled)
	assert.True(t, in.Attached)
	assert.Positive(t, in.SizeBytes)
	assert.Len(t, in.Ranges, 1)
	assert.Empty(t, in.Gaps)
	assert.NotNil(t, in.Gaps, "gaps is [] when none")
	assert.False(t, in.Truncated)
	assert.Equal(t, 24, in.RetentionHours)
	assert.Zero(t, in.MaxSizeMB)
	assert.Equal(t, in.Ranges[0].From, *in.Oldest)
	assert.Equal(t, in.Ranges[0].To, *in.Newest)
	assert.Empty(t, in.LastError)

	require.Eventually(t, func() bool { code, _, _ := s.fetch("/dvr/cam/index.m3u8"); return code == http.StatusOK },
		waitFor, 20*time.Millisecond, "the master is not served")
	code, body, hdr := s.fetch("/dvr/cam/index.m3u8")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "application/vnd.apple.mpegurl", hdr.Get("Content-Type"))
	assert.Contains(t, string(body), "v0.m3u8")
	assert.Contains(t, string(body), "a0.m3u8")
	assert.Greater(t, s.plays("/dvr/cam/index.m3u8", nil), 4)
	code, body, hdr = s.fetch("/dvr/cam/index.mpd")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "application/dash+xml", hdr.Get("Content-Type"))
	assert.Contains(t, string(body), `type="dynamic"`)
	// A range of each mode plays too.
	q := rangeQuery(in)
	assert.Greater(t, s.plays("/dvr/cam/index.m3u8?"+q, nil), 4)
	assert.Greater(t, s.plays("/dvr/cam/index.mpd?"+q, nil), 2)
	_, body, _ = s.fetch("/dvr/cam/index.mpd?" + q)
	assert.Contains(t, string(body), `type="static"`)
	// The media listener's /dvr/ answers no path of the host.
	assert.NotContains(t, string(body), dir)
	assert.NotContains(t, s.logs.String(), dir)
}

func TestServerDVRGate(t *testing.T) {
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, dvrEntry("cam", "{dash: true}", 24))
	})
	s.generation("cam")
	in := s.recorded("cam", 2)
	q := rangeQuery(in)
	files := []string{"/dvr/cam/index.m3u8", "/dvr/cam/v0.m3u8", "/dvr/cam/index.mpd", "/dvr/cam/init-0-0.mp4", "/dvr/cam/0-0.m4s"}
	statuses := func(query string) []int {
		out := make([]int, len(files))
		for i, f := range files {
			if strings.HasSuffix(f, ".m3u8") || strings.HasSuffix(f, ".mpd") {
				f += "?" + query
			}
			out[i], _, _ = s.fetch(f)
		}
		return out
	}
	// HLS off, DASH on: no playlist; the MPD and the segments.
	assert.Equal(t, []int{404, 404, 200, 200, 200}, statuses(q))

	// DVR turned off, media on disk: nothing is served; the archive keeps
	// its own limits and says so.
	s.edit("    dvr: {retention_hours: 24}\n", "")
	assert.Equal(t, []int{404, 404, 404, 404, 404}, statuses(q))
	off := s.dvrDoc("cam", "")
	assert.False(t, off.Enabled)
	assert.Positive(t, off.SizeBytes)
	assert.Equal(t, 24, off.RetentionHours)
	assert.NotEmpty(t, off.Ranges)

	// On again, and disabled: the stream does not run, and a range of its
	// archive still plays.
	s.edit("    outputs: {dash: true}\n", "    outputs: {dash: true}\n    dvr: {retention_hours: 24}\n")
	s.setDisabled("cam", true)
	s.waitDVR("cam", func(in api.DVRInfo) bool { return !in.Attached }, "the disabled stream is still attached")
	st, ok := s.Manager().Status("cam")
	require.True(t, ok)
	assert.Equal(t, "stopped", st.State)
	assert.Equal(t, []int{404, 404, 200, 200, 200}, statuses(q))
	assert.Greater(t, s.plays("/dvr/cam/index.mpd?"+q, nil), 2)

	// A stream not in the config: 404, its archive or not.
	res := s.do(http.MethodDelete, "/api/v1/streams/cam", "ops", "")
	require.Equal(t, http.StatusNoContent, res.code, res.body)
	for _, f := range files {
		code, _, _ := s.fetch(f)
		assert.Equal(t, http.StatusNotFound, code, f)
	}
	code, _, _ := s.fetch("/dvr/nope/index.mpd")
	assert.Equal(t, http.StatusNotFound, code)
	// And the API's route: 404 for a stream not in the config.
	assert.Equal(t, http.StatusNotFound, s.do(http.MethodGet, "/api/v1/streams/cam/dvr", "eye", "").code)
	// No file of the route: 404 before the gate.
	for _, p := range []string{"/dvr/cam/notes.txt", "/dvr/cam/", "/dvr/cam/a/b.m4s"} {
		code, _, _ := s.fetch(p)
		assert.Equal(t, http.StatusNotFound, code, p)
	}
}

func TestDVRTarget(t *testing.T) {
	target := func(path string) (sessionsTarget string, ok bool) {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		mux := http.NewServeMux()
		var got string
		mux.HandleFunc("/dvr/{stream}/{file}", func(_ http.ResponseWriter, r *http.Request) {
			tg, k := dvrTarget(r)
			ok = k
			got = fmt.Sprintf("%s %s shared=%v playlist=%v timeshift=%v", tg.Served, tg.Output, tg.Shared, tg.Playlist, tg.Timeshift)
		})
		mux.ServeHTTP(httptest.NewRecorder(), r)
		return got, ok
	}
	for path, want := range map[string]string{
		"/dvr/cam/index.m3u8":   "cam hls shared=false playlist=true timeshift=true",
		"/dvr/cam/v1.m3u8":      "cam hls shared=false playlist=true timeshift=true",
		"/dvr/cam/index.mpd":    "cam dash shared=false playlist=true timeshift=true",
		"/dvr/cam/init-0-3.mp4": "cam  shared=true playlist=false timeshift=true",
		"/dvr/cam/1-77.m4s":     "cam  shared=true playlist=false timeshift=true",
	} {
		got, ok := target(path)
		assert.True(t, ok, path)
		assert.Equal(t, want, got, path)
	}
	for _, path := range []string{"/dvr/cam/notes.txt", "/dvr/cam/index"} {
		_, ok := target(path)
		assert.False(t, ok, path)
	}
}

func TestServerDVRKeepsArchive(t *testing.T) {
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, dvrEntry("cam", "{hls: true}", 24))
	})
	s.generation("cam")
	s.recorded("cam", 2)
	rec := filepath.Join(dir, "cam")

	// Turned off: the archive keeps its own 24 h, and a sweep 2 h later
	// deletes nothing.
	s.edit("    dvr: {retention_hours: 24}\n", "")
	s.waitDVR("cam", func(in api.DVRInfo) bool { return !in.Attached }, "still attached")
	before := files(t, rec, ".dat")
	require.NotEmpty(t, before)
	s.dvr.Sweep(time.Now().Add(2 * time.Hour))
	s.dvr.Sweep(time.Now().Add(2 * time.Hour))
	assert.Equal(t, before, files(t, rec, ".dat"))
	assert.Equal(t, 24, s.dvrDoc("cam", "").RetentionHours)

	// The stream deleted: the same.
	res := s.do(http.MethodDelete, "/api/v1/streams/cam", "ops", "")
	require.Equal(t, http.StatusNoContent, res.code, res.body)
	s.dvr.Sweep(time.Now().Add(2 * time.Hour))
	s.dvr.Sweep(time.Now().Add(2 * time.Hour))
	assert.Equal(t, before, files(t, rec, ".dat"))
	assert.NotEmpty(t, files(t, rec, ".idx"))
}

func TestServerDVRSkippedStream(t *testing.T) {
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, dvrEntry("cam", "{hls: true}", 72))
	})
	s.generation("cam")
	s.recorded("cam", 2)
	s.stop()
	rec := filepath.Join(dir, "cam")
	before := files(t, rec, ".dat")
	require.NotEmpty(t, before)
	limits, err := os.ReadFile(filepath.Join(rec, "limits.json"))
	require.NoError(t, err)
	assert.Contains(t, string(limits), "72")

	// The entry has a bad key: the lenient start skips it, and the archive
	// keeps its own 72 h.
	s = testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, dvrEntry("cam", "{hls: true}", 1, "bogus_key: 1"))
	})
	require.NotEmpty(t, s.status().LoadErrors)
	_, ok := s.Manager().Get("cam")
	require.False(t, ok, "the entry was not skipped")
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	info, ok := s.dvr.Info(ctx, "cam") // waits for the open
	require.True(t, ok)
	require.Empty(t, info.LastError)
	assert.Equal(t, 72, info.Limits.RetentionHours)
	for range 2 {
		s.dvr.Sweep(time.Now().Add(25 * time.Hour))
	}
	assert.Equal(t, before, files(t, rec, ".dat"), "the archive of a skipped stream lost chunks")
	// Past its own 72 h, it does age out.
	require.Eventually(t, func() bool {
		s.dvr.Sweep(time.Now().Add(73 * time.Hour))
		return len(files(t, rec, ".dat")) == 0
	}, waitFor, 50*time.Millisecond, "a sweep past 72 h deleted nothing")
}

func TestServerDVRConfigure(t *testing.T) {
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, dvrEntry("cam", "{hls: true}", 24))
	})
	gen := s.generation("cam")
	s.recorded("cam", 1)
	doc := `{"name":"cam","inputs":[{"url":"rtmp://src.example/live/cam"}],"outputs":{"hls":true},"dvr":{"retention_hours":48,"max_size_mb":300}}`
	res := s.do(http.MethodPut, "/api/v1/streams/cam", "ops", doc)
	require.Equal(t, http.StatusOK, res.code, res.body)
	applied, _ := putAnswer(t, res)
	assert.Equal(t, "live", applied)
	assert.Equal(t, []string{}, s.status().RestartRequired)
	in := s.dvrDoc("cam", "")
	assert.Equal(t, 48, in.RetentionHours, "the new limits are not shown at once")
	assert.Equal(t, 300, in.MaxSizeMB)
	assert.True(t, in.Attached)
	assert.Equal(t, gen, s.generation("cam"), "the stream was rebuilt")
}

func TestServerDVRDirNeedsRestart(t *testing.T) {
	dir, other := t.TempDir(), filepath.Join(t.TempDir(), "next")
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, dvrEntry("cam", "{hls: true}", 24))
	})
	s.generation("cam")
	n := s.recorded("cam", 1).Segments
	ar := s.edit(dvrSection(dir), dvrSection(other))
	assert.Equal(t, []string{"dvr.dir"}, ar.RestartRequired)
	assert.Equal(t, []string{"dvr.dir"}, s.status().RestartRequired)
	assert.Contains(t, s.logs.String(), "restart required: dvr.dir")
	s.recorded("cam", n+2)
	assert.NotEmpty(t, files(t, filepath.Join(dir, "cam"), ".dat"))
	_, err := os.Stat(other)
	assert.ErrorIs(t, err, os.ErrNotExist, "the new directory was used before a restart")
	// Back to the started one: nothing to restart.
	ar = s.edit(dvrSection(other), dvrSection(dir))
	assert.Equal(t, []string{}, ar.RestartRequired)
}

func TestServerWithoutDVR(t *testing.T) {
	s := testConfig(t, func(su *setup) {
		su.Text = baseText(streamYAML("cam", "{hls: true, dash: true}"))
	})
	s.generation("cam")
	for _, p := range []string{"/dvr/x/index.m3u8", "/dvr/cam/index.m3u8", "/dvr/cam/index.mpd", "/dvr/cam/0-0.m4s"} {
		code, _, _ := s.fetch(p)
		assert.Equal(t, http.StatusNotFound, code, p)
	}

	// A stream with retention is applied, and says why it does not record.
	ar := s.edit("    outputs: {hls: true, dash: true}\n", "    outputs: {hls: true, dash: true}\n    dvr: {retention_hours: 24}\n")
	assert.Equal(t, []string{}, ar.RestartRequired)
	require.Eventually(t, func() bool {
		return s.apiStatus("cam").LastError == "dvr: the server runs without dvr.dir"
	}, waitFor, 10*time.Millisecond)
	in := s.dvrDoc("cam", "")
	assert.True(t, in.Enabled)
	assert.Zero(t, in.SizeBytes)
	assert.Equal(t, []api.DVRRange{}, in.Ranges)
	code, _, _ := s.fetch("/dvr/cam/index.m3u8")
	assert.Equal(t, http.StatusNotFound, code)

	// Adding dvr.dir is accepted, for the next start.
	dir := t.TempDir()
	cur := s.fileText()
	res := s.putConfig(cur + dvrSection(dir))
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.Equal(t, []string{"dvr.dir"}, decodeApply(t, res).RestartRequired)
	assert.Empty(t, files(t, filepath.Join(dir, "cam"), ".dat"))
}

func TestServerDVRStartFails(t *testing.T) {
	// A file where the directory should be.
	root := t.TempDir()
	file := filepath.Join(root, "recordings")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	path := writeConfig(t, dvrText(file))
	_, err := New(path, Options{Version: "test", LogOut: io.Discard, RequiredIterations: testIter})
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), "server: dvr: "), err.Error())
	assert.NotContains(t, err.Error(), root)

	// The config file's directory, and a VOD mount's path: CheckPaths
	// refuses each, naming keys only.
	cfgDir := t.TempDir()
	cfg := filepath.Join(cfgDir, "openstreamer.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte(dvrText(cfgDir)), 0o600))
	_, err = New(cfg, Options{Version: "test", LogOut: io.Discard, RequiredIterations: testIter})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "dvr.dir")
	assert.Contains(t, err.Error(), "the config file")
	assert.NotContains(t, err.Error(), cfgDir)

	mount := t.TempDir()
	path = writeConfig(t, strings.Replace(dvrText(mount), "users:\n", vodSection("m", mount)+"users:\n", 1))
	_, err = New(path, Options{Version: "test", LogOut: io.Discard, RequiredIterations: testIter})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "dvr.dir")
	assert.Contains(t, err.Error(), "vod[0].path")
	assert.NotContains(t, err.Error(), mount)

	// The same by PUT: 422 invalid_config, and nothing is applied.
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) { su.Text = dvrText(dir) })
	before := s.fileText()
	for _, text := range []string{
		strings.Replace(before, dvrSection(dir), dvrSection(filepath.Dir(s.path)), 1),
		strings.Replace(before, "users:\n", vodSection("m", dir)+"users:\n", 1),
	} {
		res := s.putConfig(text)
		require.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
		code, errs := apiError(t, res)
		assert.Equal(t, "invalid_config", code)
		assert.NotContains(t, strings.Join(errs, "\n"), dir)
		assert.NotContains(t, res.body, filepath.Dir(s.path))
		assert.Equal(t, before, s.fileText())
		assert.Equal(t, []string{}, s.status().RestartRequired)
	}
}

func TestServerDVRPlayAuthGate(t *testing.T) {
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir,
			dvrEntry("cam", "{hls: true, dash: true, httpts: true, play_auth: true}", 24),
			dvrEntry("open", "{hls: true, dash: true}", 24),
		) + sessionsYAML(secretOne)
	})
	s.generation("cam")
	s.generation("open")
	in := s.recorded("cam", 2)
	s.recorded("open", 2)
	tok := playToken(t, secretOne, "cam")
	enc := url.QueryEscape(tok)
	q := rangeQuery(in)

	manifests := []string{
		"/dvr/cam/index.m3u8", "/dvr/cam/v0.m3u8", "/dvr/cam/a0.m3u8", "/dvr/cam/index.mpd",
		"/dvr/cam/index.m3u8?" + q, "/dvr/cam/v0.m3u8?" + q, "/dvr/cam/index.mpd?" + q,
		"/dvr/cam/index.m3u8?window=60", "/dvr/cam/index.mpd?window=60",
	}
	// A rolling window lists the segments that have ended by now: wait for
	// one.
	require.Eventually(t, func() bool {
		code, _, _ := s.fetch("/dvr/cam/index.m3u8?window=60&token=" + url.QueryEscape(playToken(t, secretOne, "cam")))
		return code == http.StatusOK
	}, waitFor, 20*time.Millisecond, "the rolling master is not served")
	media := []string{"/dvr/cam/init-0-0.mp4", "/dvr/cam/0-0.m4s", "/dvr/cam/1-0.m4s"}
	join := func(p, kv string) string {
		if strings.Contains(p, "?") {
			return p + "&" + kv
		}
		return p + "?" + kv
	}

	// Without a token, and with another stream's: 403 for every file.
	other := url.QueryEscape(playToken(t, secretOne, "open"))
	for _, p := range append(append([]string{}, manifests...), media...) {
		code, _, _ := s.fetch(p)
		assert.Equal(t, http.StatusForbidden, code, "%s without a token", p)
		code, _, _ = s.fetch(join(p, "token="+other))
		assert.Equal(t, http.StatusForbidden, code, "%s with another stream's token", p)
	}

	// With the token: every manifest of both modes is served whole (the
	// rewriter refuses none), every URI in it carries the token, last, and
	// plays.
	for _, p := range manifests {
		n := s.plays(join(p, "token="+enc), func(uri string) {
			assert.True(t, strings.HasSuffix(uri, "token="+enc), "%s lists %s", p, uri)
		})
		assert.Positive(t, n, p)
	}
	for _, p := range media {
		code, _, _ := s.fetch(join(p, "token="+enc))
		assert.Equal(t, http.StatusOK, code, p)
	}
	// The master's media playlists carry DVR's own query, then the token.
	_, body, _ := s.fetch("/dvr/cam/index.m3u8?" + q + "&token=" + enc)
	assert.Contains(t, string(body), "v0.m3u8?"+q+"&token="+enc)
	assert.Contains(t, string(body), "a0.m3u8?"+q+"&token="+enc)

	// A range without dur is a 302 that keeps the token; following it
	// plays (N2).
	from := in.Oldest.Time().Unix()
	code, _, hdr := s.fetch(fmt.Sprintf("/dvr/cam/index.m3u8?from=%d&token=%s", from, enc))
	require.Equal(t, http.StatusFound, code)
	loc := hdr.Get("Location")
	assert.Contains(t, loc, "token="+enc)
	assert.Contains(t, loc, "dur=")
	s.plays(loc, nil)

	// The viewer's session is timeshift, and not the live session of the
	// same client.
	code, _, _ = s.fetch(withToken("/live/cam/hls/index.m3u8", tok))
	require.Equal(t, http.StatusOK, code)
	recs := s.sessionList("?stream=cam&output=hls")
	var live, ts []string
	for _, r := range recs {
		if r.Timeshift {
			ts = append(ts, r.ID)
		} else {
			live = append(live, r.ID)
		}
	}
	require.Len(t, live, 1, "%+v", recs)
	require.NotEmpty(t, ts, "%+v", recs)
	assert.NotContains(t, ts, live[0])

	// A stream without play_auth is served byte for byte as the library's
	// handler alone serves it.
	alone := s.dvr.Handler(s.dvrAllowed)
	in2 := s.dvrDoc("open", "")
	q2 := rangeQuery(in2)
	for _, p := range []string{
		"/dvr/open/index.m3u8?" + q2, "/dvr/open/v0.m3u8?" + q2, "/dvr/open/a0.m3u8?" + q2,
		"/dvr/open/init-0-0.mp4", "/dvr/open/0-0.m4s", "/dvr/open/1-0.m4s",
	} {
		code, body, hdr := s.fetch(p)
		rec := httptest.NewRecorder()
		alone.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, p, nil))
		require.Equal(t, rec.Code, code, p)
		assert.Equal(t, rec.Body.Bytes(), body, p)
		assert.Equal(t, rec.Header().Get("Content-Type"), hdr.Get("Content-Type"), p)
	}

	// M6.4's gate coverage, with dvr.dir: every pattern of the mux.
	for _, rt := range s.mediaRoutes() {
		paths, ok := mediaSamples[rt.pattern]
		require.True(t, ok, rt.pattern)
		for _, p := range paths {
			code, _, _ := s.fetch(p)
			assert.Equal(t, http.StatusForbidden, code, "GET %s without a token", p)
		}
	}

	// I-1: the archive plays whether the stream runs or not, behind its
	// play_auth: disabled, then left stopped by a start that cannot run it.
	notRunning := func(s *testServer, state string) {
		t.Helper()
		code, _, _ := s.fetch(withToken("/live/cam/hls/index.m3u8", tok))
		assert.Equal(t, http.StatusNotFound, code, "%s: live is served", state)
		code, _, _ = s.fetch("/dvr/cam/index.mpd?" + q)
		assert.Equal(t, http.StatusForbidden, code, "%s: without a token", state)
		code, _, _ = s.fetch("/dvr/cam/index.mpd?" + q + "&token=" + other)
		assert.Equal(t, http.StatusForbidden, code, "%s: another stream's token", state)
		s.plays("/dvr/cam/index.m3u8?"+q+"&token="+enc, nil)
		s.plays("/dvr/cam/index.mpd?"+q+"&token="+enc, nil)
	}
	s.setDisabled("cam", true)
	s.waitDVR("cam", func(in api.DVRInfo) bool { return !in.Attached }, "the disabled stream is still attached")
	notRunning(s, "disabled")
	s.stop()

	// Two streams on one UDP port: the second by name is left stopped.
	udp := freeUDP(t)
	onUDP := func(entry string) string {
		i := strings.Index(entry, "rtmp://")
		j := i + strings.IndexByte(entry[i:], '\n')
		return entry[:i] + "udp://127.0.0.1:" + udp + entry[j:]
	}
	s = testConfig(t, func(su *setup) {
		su.Text = dvrText(dir,
			onUDP(streamYAML("a-block", "{hls: true}")),
			onUDP(dvrEntry("cam", "{hls: true, dash: true, play_auth: true}", 24)),
		) + sessionsYAML(secretOne)
	})
	s.generation("a-block")
	st, ok := s.Status("cam")
	require.True(t, ok)
	require.Equal(t, "stopped", st.State)
	require.NotEmpty(t, st.LastError)
	notRunning(s, "stopped")
}

func TestServerDVRTimeline(t *testing.T) {
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, dvrEntry("cam", "{hls: true}", 24))
	})
	s.generation("cam")
	s.gap("cam", dir)
	all := s.dvrDoc("cam", "")
	require.Len(t, all.Ranges, 2)
	require.Len(t, all.Gaps, 1)
	assert.Equal(t, api.DVRGap{Start: all.Ranges[0].To, End: all.Ranges[1].From}, all.Gaps[0])
	assert.True(t, all.Ranges[1].From.Time().Sub(all.Ranges[0].To.Time()) > time.Second)

	// limit=1: the newest, truncated; oldest is the oldest returned.
	one := s.dvrDoc("cam", "?limit=1")
	require.Len(t, one.Ranges, 1)
	assert.True(t, one.Truncated)
	assert.Empty(t, one.Gaps)
	assert.Equal(t, all.Ranges[1].From, one.Ranges[0].From)
	assert.Equal(t, one.Ranges[0].From, *one.Oldest)

	// A window: the ranges clipped to it.
	first := all.Ranges[0]
	from, to := first.From.Time().Unix()+1, first.To.Time().Unix()
	if to <= from {
		to = from + 1
	}
	w := s.dvrDoc("cam", fmt.Sprintf("?from=%d&to=%d", from, to))
	require.Len(t, w.Ranges, 1, "%+v", w)
	assert.Equal(t, time.Unix(from, 0).UTC(), w.Ranges[0].From.Time().UTC())
	assert.False(t, w.Ranges[0].To.Time().After(time.Unix(to, 0)))
	assert.Empty(t, w.Gaps)
	// A window from inside the first range to past the newest: both
	// ranges, the first clipped, and the gap.
	w = s.dvrDoc("cam", fmt.Sprintf("?from=%d&to=%d", from, all.Newest.Time().Unix()+60))
	require.Len(t, w.Ranges, 2)
	assert.Equal(t, time.Unix(from, 0).UTC(), w.Ranges[0].From.Time().UTC())
	assert.Equal(t, all.Gaps, w.Gaps)

	for _, q := range []string{"limit=0", "limit=5001", "from=abc", fmt.Sprintf("from=%d&to=%d", from+5, from)} {
		res := s.do(http.MethodGet, "/api/v1/streams/cam/dvr?"+q, "eye", "")
		assert.Equal(t, http.StatusBadRequest, res.code, q)
		code, _ := apiError(t, res)
		assert.Equal(t, "bad_request", code, q)
	}
}

// dvrHooks starts a server recording cam with an HTTP webhook target and a
// switch that fails the recording's writes.
func dvrHooks(t *testing.T, dir string, fail *atomic.Bool) (*testServer, *receiver) {
	t.Helper()
	r := newReceiver(t, false)
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, dvrEntry("cam", "{hls: true}", 24)) + hooksYAML("", httpTarget(r.url))
		su.Opt.DVRTuning.FailWrites = func() error {
			if fail != nil && fail.Load() {
				return errors.New("the disk is full")
			}
			return nil
		}
	})
	return s, r
}

// reasonData is recording.stopped's and recording.dropped's data.
type reasonData struct {
	Reason string `json:"reason"`
}

func TestServerDVREvents(t *testing.T) {
	var fail atomic.Bool
	s, r := dvrHooks(t, t.TempDir(), &fail)
	s.generation("cam")
	ev, startedAt := r.wait(t, 0, "recording.started", "cam")
	assert.JSONEq(t, `{}`, string(ev.Data))
	s.recorded("cam", 1)

	// A run of failed writes: one recording.dropped, for its first.
	fail.Store(true)
	before := s.dvrDoc("cam", "").Dropped.Write
	in := s.waitDVR("cam", func(in api.DVRInfo) bool { return in.Dropped.Write >= before+3 }, "no write drops")
	assert.True(t, strings.HasPrefix(in.LastError, "dvr: "), in.LastError)
	ev, droppedAt := r.wait(t, startedAt, "recording.dropped", "cam")
	assert.Equal(t, reasonData{Reason: "write"}, data[reasonData](t, ev))
	fail.Store(false)
	s.waitDVR("cam", func(in api.DVRInfo) bool { return in.Recording }, "the recording did not resume")

	// DVR cleared: recording.stopped with dvr_off.
	s.edit("    dvr: {retention_hours: 24}\n", "")
	ev, stoppedAt := r.wait(t, droppedAt, "recording.stopped", "cam")
	assert.Equal(t, reasonData{Reason: "dvr_off"}, data[reasonData](t, ev))
	assert.Equal(t, 1, count(r.events()[:stoppedAt], "recording.dropped"), "a run of drops said more than once")
	assert.Less(t, startedAt, droppedAt)
}

func TestServerDVRStopping(t *testing.T) {
	dir := t.TempDir()
	s, r := dvrHooks(t, dir, nil)
	s.generation("cam")
	first := s.recorded("cam", 1)
	s.stop()
	ev, _ := r.wait(t, 0, "recording.stopped", "cam")
	assert.Equal(t, reasonData{Reason: "server_stopped"}, data[reasonData](t, ev))
	evs := r.events()
	assert.Less(t, index(evs, "server.stopping", ""), index(evs, "recording.stopped", "cam"))

	// Started again on the same files once the clock is past the newest
	// recorded time: the archive holds two ranges and the gap between.
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	lib, err := dvr.Open(dvr.Options{Dir: dir})
	require.NoError(t, err)
	tl, ok := lib.Timeline(ctx, "cam", time.Time{}, time.Time{}, 0)
	require.True(t, ok)
	require.NoError(t, lib.Close())
	require.NotEmpty(t, tl.Ranges)
	newest := tl.Newest
	assert.False(t, newest.Before(first.Newest.Time()))
	require.Eventually(t, func() bool { return time.Since(newest) > 1500*time.Millisecond }, waitFor+time.Minute, 20*time.Millisecond)
	s2, _ := dvrHooks(t, dir, nil)
	s2.generation("cam")
	in := s2.waitDVR("cam", func(in api.DVRInfo) bool { return in.Recording && len(in.Ranges) == 2 }, "no second range")
	require.Len(t, in.Gaps, 1)
	assert.Equal(t, in.Ranges[0].To, in.Gaps[0].Start)
	assert.Equal(t, in.Ranges[1].From, in.Gaps[0].End)
}

func TestServerDVROpenGap(t *testing.T) {
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, dvrEntry("cam", "{hls: true}", 24))
	})
	s.generation("cam")
	s.recorded("cam", 1)
	s.setDisabled("cam", true)
	in := s.ended("cam", filepath.Join(dir, "cam"))
	assert.False(t, in.Attached)
	assert.False(t, in.Recording)
	assert.Len(t, in.Ranges, 1)
	assert.Equal(t, []api.DVRGap{}, in.Gaps, "an outage is no gap until a range follows it")
	// A window after the newest: no range, no gap.
	after := in.Newest.Time().Unix() + 2
	w := s.dvrDoc("cam", fmt.Sprintf("?from=%d", after))
	assert.Empty(t, w.Ranges)
	assert.Empty(t, w.Gaps)
	assert.Nil(t, w.Oldest)
	assert.Nil(t, w.Newest)

	// Enabled again once the clock is past the newest: a second range, and
	// the gap between them.
	s.pastNewest(in)
	s.setDisabled("cam", false)
	in = s.waitDVR("cam", func(in api.DVRInfo) bool { return in.Recording && len(in.Ranges) == 2 }, "no second range")
	require.Len(t, in.Gaps, 1)
	assert.True(t, in.Attached)
	assert.Equal(t, in.Ranges[0].To, in.Gaps[0].Start)
}

func TestServerDVRMetrics(t *testing.T) {
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, dvrEntry("cam", "{hls: true}", 24))
	})
	s.generation("cam")
	s.recorded("cam", 2)
	assert.Equal(t, 1.0, s.metric("openstreamer_dvr_recording", "stream", "cam"))
	assert.Positive(t, s.metric("openstreamer_dvr_bytes", "stream", "cam"))
	assert.Positive(t, s.metric("openstreamer_dvr_segments_total", "stream", "cam"))
	s.metric("openstreamer_dvr_span_seconds", "stream", "cam")
	for _, reason := range []string{"queue", "write", "empty"} {
		s.metric("openstreamer_dvr_dropped_segments_total", "stream", "cam", "reason", reason)
	}
	for _, reason := range []string{"age", "size"} {
		s.metric("openstreamer_dvr_retired_segments_total", "stream", "cam", "reason", reason)
	}
	s.metric("openstreamer_dvr_deleted_bytes_total", "stream", "cam")
	s.metric("openstreamer_dvr_recoveries_total", "stream", "cam")
	res := s.do(http.MethodGet, "/metrics", "ops", "")
	assert.NotContains(t, res.body, dir)

	// Without dvr.dir: no family.
	s2 := testConfig(t, func(su *setup) { su.Text = baseText(streamYAML("cam", "{hls: true}")) })
	res = s2.do(http.MethodGet, "/metrics", "ops", "")
	samples, err := metricstest.Parse(strings.NewReader(res.body))
	require.NoError(t, err)
	for _, x := range samples {
		assert.False(t, strings.HasPrefix(x.Name, "openstreamer_dvr_"), x.Name)
	}
}

func TestServerDVRShutdown(t *testing.T) {
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, dvrEntry("cam", "{hls: true}", 24))
	})
	s.generation("cam")
	in := s.recorded("cam", 3)
	s.stop()
	rec := filepath.Join(dir, "cam")
	dats := files(t, rec, ".dat")
	require.NotEmpty(t, dats)
	for _, d := range dats {
		_, err := os.Stat(filepath.Join(rec, strings.TrimSuffix(d, ".dat")+".sum"))
		assert.NoError(t, err, "%s has no summary after the stop", d)
	}

	// The closed library still answers, from what it knew: the route, the
	// handler and the API's method.
	h := s.dvrHandler()
	for _, p := range []string{"/dvr/cam/index.m3u8", "/dvr/cam/index.m3u8?" + rangeQuery(in), "/dvr/cam/0-0.m4s"} {
		rec := httptest.NewRecorder()
		assert.NotPanics(t, func() { h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, p, nil)) }, p)
		assert.Contains(t, []int{http.StatusOK, http.StatusNotFound, http.StatusServiceUnavailable}, rec.Code, p)
	}
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	doc, err := s.DVR(ctx, "cam", time.Time{}, time.Time{}, api.DefaultDVRRanges)
	require.NoError(t, err)
	assert.NotEmpty(t, doc.Ranges)
	assert.False(t, doc.Attached)
}

// protTemplate is a template prot whose streams record for an hour and
// serve HLS behind play_auth, reading in.
func protTemplate(in string) string {
	return "  - name: prot\n    inputs:\n      - url: \"" + in + "\"\n    outputs: {hls: true, play_auth: true}\n    dvr: {retention_hours: 1}\n"
}

// recTemplate is an open prefix template rec whose runtime streams record
// for an hour, serve HLS and have the audio language vi.
const recTemplate = "  - name: rec\n    prefixes: [rec]\n    max_streams: 2\n    inputs:\n      - url: \"publish://\"\n" +
	"    outputs: {hls: true}\n    audio_language: vi\n    dvr: {retention_hours: 1}\n"

// dvrCode waits until GET path of the media listener answers want.
func (s *testServer) dvrCode(path string, want int) {
	s.t.Helper()
	var code int
	require.Eventually(s.t, func() bool { code, _, _ = s.fetch(path); return code == want }, waitFor, 20*time.Millisecond,
		"%s answers %d, not %d", strings.SplitN(path, "?", 2)[0], code, want)
}

// Every DVR lookup reads the resolved stream (R-TP17): a template's
// play_auth protects the archive of a stream that inherits it, the DVR
// route shows its inherited dvr, and a runtime stream of a recording
// template has its route and /dvr/ while it lives, and 404 after.
func TestServerDVRTemplateProtected(t *testing.T) {
	dir := t.TempDir()
	text := withFixtures(t, dvrText(dir, "  - name: cam\n    template: prot\n")+sessionsYAML(secretOne)+
		templatesYAML(protTemplate(loopURL(t)), recTemplate))
	s, r := apServer(t, text)
	s.recorded("cam", 1)
	tok := playToken(t, secretOne, "cam")
	s.dvrCode(withToken("/dvr/cam/index.m3u8", tok), http.StatusOK)
	code, _, _ := s.fetch("/dvr/cam/index.m3u8")
	assert.Equal(t, http.StatusForbidden, code)
	in := s.dvrDoc("cam", "")
	assert.True(t, in.Enabled)
	assert.Equal(t, 1, in.RetentionHours)

	p, _ := pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/rec/cam5", rtmp.Config{})
	rt := s.recorded("rec-cam5", 1)
	assert.True(t, rt.Enabled)
	s.dvrCode("/dvr/rec-cam5/index.m3u8", http.StatusOK)
	p.stop()
	s.waitSessions("?direction=publish", 0)
	r.idle()
	s.endsRuntime("rec-cam5")
	assert.Equal(t, http.StatusNotFound, s.do(http.MethodGet, "/api/v1/streams/rec-cam5/dvr", "eye", "").code)
	code, _, _ = s.fetch("/dvr/rec-cam5/index.m3u8")
	assert.Equal(t, http.StatusNotFound, code)
	// The recording stays on disk, aging out by its own limits.
	assert.NotEmpty(t, files(t, filepath.Join(dir, "rec-cam5"), ".dat"))
}

// The archive follows the config in force (the user's answer 11): an
// archive recorded under a protected template plays without a token once
// the stream writes outputs without play_auth, and is protected again once
// it inherits them once more.
func TestServerDVRFollowsConfig(t *testing.T) {
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, "  - name: cam\n    template: prot\n") + sessionsYAML(secretOne) +
			templatesYAML(protTemplate("rtmp://src.example/live/cam"))
	})
	s.recorded("cam", 1)
	s.dvrCode(withToken("/dvr/cam/index.m3u8", playToken(t, secretOne, "cam")), http.StatusOK)
	code, _, _ := s.fetch("/dvr/cam/index.m3u8")
	require.Equal(t, http.StatusForbidden, code)

	res := s.do(http.MethodPut, "/api/v1/streams/cam", "ops", `{"name":"cam","template":"prot","outputs":{"hls":true}}`)
	require.Equal(t, http.StatusOK, res.code, res.body)
	s.dvrCode("/dvr/cam/index.m3u8", http.StatusOK)

	res = s.do(http.MethodPut, "/api/v1/streams/cam", "ops", `{"name":"cam","template":"prot"}`)
	require.Equal(t, http.StatusOK, res.code, res.body)
	s.dvrCode("/dvr/cam/index.m3u8", http.StatusForbidden)
}

// A stream in the file at start that inherits its recording: the library
// is configured from the resolved streams once LoadSet holds them, so its
// archive has the template's limits and its playlists the template's
// audio language, which only Configure hands over.
func TestServerDVRConfiguredAtStart(t *testing.T) {
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, "  - name: cam\n    template: lim\n") + templatesYAML(
			"  - name: lim\n    inputs:\n      - url: rtmp://src.example/live/cam\n    outputs: {hls: true}\n"+
				"    audio_language: vi\n    dvr: {retention_hours: 5, max_size_mb: 200}\n")
	})
	in := s.recorded("cam", 1)
	assert.Equal(t, 5, in.RetentionHours)
	assert.Equal(t, 200, in.MaxSizeMB)
	s.dvrCode("/dvr/cam/index.m3u8", http.StatusOK)
	_, body, _ := s.fetch("/dvr/cam/index.m3u8")
	assert.Contains(t, string(body), `LANGUAGE="vi"`)
}

// A runtime stream of a recording template with audio_language vi: its
// /dvr/ playlists name the language without any apply after its start
// (autopublish's OnStart configures the library).
func TestServerDVRRuntimeLanguage(t *testing.T) {
	dir := t.TempDir()
	s, _ := apServer(t, dvrText(dir)+templatesYAML(recTemplate))
	pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/rec/cam6", rtmp.Config{})
	s.recorded("rec-cam6", 1)
	s.dvrCode("/dvr/rec-cam6/index.m3u8", http.StatusOK)
	_, body, _ := s.fetch("/dvr/rec-cam6/index.m3u8")
	assert.Contains(t, string(body), `LANGUAGE="vi"`)
}
