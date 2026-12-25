package server

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// The token secrets of these tests.
const (
	secretOne   = "sessions-secret-one-0123"
	secretTwo   = "sessions-secret-two-4567"
	secretThree = "sessions-secret-three-89"
)

// sessionsYAML is a sessions section with the secret and extra lines (each
// a "key: value" of the section).
func sessionsYAML(secret string, extra ...string) string {
	s := "sessions:\n  token_secret: \"" + secret + "\"\n"
	for _, e := range extra {
		s += "  " + e + "\n"
	}
	return s
}

// playToken signs a play token of stream under secret, valid for an hour.
func playToken(t *testing.T, secret, stream string) string {
	t.Helper()
	tok, err := token.Sign([]byte(secret), token.Claims{Action: token.Play, Stream: stream, Expires: time.Now().Add(time.Hour)})
	require.NoError(t, err)
	return tok
}

// withToken returns path with tok as its token query.
func withToken(path, tok string) string { return path + "?token=" + url.QueryEscape(tok) }

// longClient has no timeout: an HTTP-TS response lasts until its context
// ends.
var longClient = &http.Client{}

// tsPlayer is an HTTP-TS response being read.
type tsPlayer struct {
	code   int
	cancel context.CancelFunc
	done   chan struct{}
	n      atomic.Int64
}

// close ends the response and waits for its reader.
func (p *tsPlayer) close() {
	p.cancel()
	<-p.done
}

// playTS GETs path of the media listener with the header pairs hdr. A 200
// is read on in a goroutine until close or the server ends it; any other
// answer is closed at once.
func (s *testServer) playTS(path string, hdr ...string) *tsPlayer {
	s.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.Addrs().HTTP+path, nil)
	require.NoError(s.t, err)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	p := &tsPlayer{cancel: cancel, done: make(chan struct{})}
	res, err := longClient.Do(req) //nolint:bodyclose // closed below, or by the reader's goroutine
	if err != nil {
		cancel()
		close(p.done)
		require.NoError(s.t, err)
	}
	p.code = res.StatusCode
	if p.code != http.StatusOK {
		_ = res.Body.Close()
		cancel()
		close(p.done)
		return p
	}
	go func() {
		defer close(p.done)
		defer res.Body.Close()
		buf := make([]byte, 32<<10)
		for {
			n, err := res.Body.Read(buf)
			p.n.Add(int64(n))
			if err != nil {
				return
			}
		}
	}()
	s.t.Cleanup(p.close)
	return p
}

// playsTS waits until a GET of path is answered 200, and returns that
// player.
func (s *testServer) playsTS(path string, hdr ...string) *tsPlayer {
	s.t.Helper()
	var p *tsPlayer
	require.Eventually(s.t, func() bool {
		p = s.playTS(path, hdr...)
		return p.code == http.StatusOK
	}, waitFor, 50*time.Millisecond, "%s is not played", strings.SplitN(path, "?", 2)[0])
	return p
}

// sessionList is GET /api/v1/sessions as a viewer, with query q.
func (s *testServer) sessionList(q string) []sessions.Record {
	s.t.Helper()
	res := s.do(http.MethodGet, "/api/v1/sessions"+q, "eye", "")
	require.Equal(s.t, http.StatusOK, res.code, res.body)
	var out struct {
		Sessions []sessions.Record `json:"sessions"`
		Total    int               `json:"total"`
	}
	require.NoError(s.t, json.Unmarshal([]byte(res.body), &out))
	return out.Sessions
}

// waitSessions waits until the sessions of q number n, and returns them.
func (s *testServer) waitSessions(q string, n int) []sessions.Record {
	s.t.Helper()
	var recs []sessions.Record
	require.Eventually(s.t, func() bool {
		recs = s.sessionList(q)
		return len(recs) == n
	}, waitFor, 10*time.Millisecond, "not %d sessions of %q", n, q)
	return recs
}

// apiStatus is a stream's status as the API gives it.
func (s *testServer) apiStatus(name string) stream.Status {
	s.t.Helper()
	res := s.do(http.MethodGet, "/api/v1/streams/"+name+"/status", "eye", "")
	require.Equal(s.t, http.StatusOK, res.code, res.body)
	var st stream.Status
	require.NoError(s.t, json.Unmarshal([]byte(res.body), &st))
	return st
}

func TestServerSessionsConfigure(t *testing.T) {
	streams := baseText(streamYAML("cam", "{httpts: true, play_auth: true}"))
	s := testConfig(t, func(su *setup) {
		su.Text = streams + sessionsYAML(secretOne, "idle_timeout_sec: 10")
	})
	s.generation("cam")
	path := "/live/cam/stream.ts"
	s.playsTS(withToken(path, playToken(t, secretOne, "cam"))).close()

	// Another secret over the API: applied live, no restart.
	res := s.putConfig(streams + sessionsYAML(secretTwo, "idle_timeout_sec: 10"))
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.Equal(t, []string{}, decodeApply(t, res).RestartRequired)
	assert.Equal(t, []string{}, s.status().RestartRequired)
	assert.Equal(t, http.StatusForbidden, s.playTS(withToken(path, playToken(t, secretOne, "cam"))).code)
	s.playsTS(withToken(path, playToken(t, secretTwo, "cam"))).close()

	// The same from the file.
	s.handEdit(streams + sessionsYAML(secretThree, "idle_timeout_sec: 10"))
	out, err := s.Reload(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{}, out.RestartRequired)
	assert.Equal(t, http.StatusForbidden, s.playTS(withToken(path, playToken(t, secretTwo, "cam"))).code)
	s.playsTS(withToken(path, playToken(t, secretThree, "cam"))).close()
	assert.Equal(t, []string{}, s.status().RestartRequired)

	// trusted_proxies: the next record's remote is X-Forwarded-For's.
	tok := playToken(t, secretThree, "cam")
	p := s.playsTS(withToken(path, tok), "X-Forwarded-For", "203.0.113.9")
	recs := s.waitSessions("?output=httpts", 1)
	assert.NotEqual(t, "203.0.113.9", recs[0].Remote, "no proxy is trusted yet")
	p.close()
	s.waitSessions("?output=httpts", 0)
	res = s.putConfig(streams + sessionsYAML(secretThree, "idle_timeout_sec: 10", `trusted_proxies: ["127.0.0.0/8"]`))
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.Equal(t, []string{}, decodeApply(t, res).RestartRequired)
	s.playsTS(withToken(path, tok), "X-Forwarded-For", "203.0.113.9")
	recs = s.waitSessions("?output=httpts", 1)
	assert.Equal(t, "203.0.113.9", recs[0].Remote)
	assert.True(t, recs[0].Authorized)
}

func TestServerStatusSessions(t *testing.T) {
	s := testConfig(t, func(su *setup) {
		su.Text = baseText(streamYAML("cam", "{hls: true, httpts: true, rtmp: true}"),
			"  - name: off\n    disabled: true\n    inputs:\n      - url: rtmp://src.example/live/off\n    outputs: {hls: true, httpts: true}\n")
	})
	s.generation("cam")
	assert.Equal(t, map[string]int{"hls": 0, "httpts": 0, "rtmp": 0}, s.apiStatus("cam").Sessions)
	s.playsTS("/live/cam/stream.ts")
	require.Eventually(t, func() bool {
		return assert.ObjectsAreEqual(map[string]int{"hls": 0, "httpts": 1, "rtmp": 0}, s.apiStatus("cam").Sessions)
	}, waitFor, 10*time.Millisecond)
	st := s.apiStatus("off")
	assert.Equal(t, "stopped", st.State)
	assert.Equal(t, map[string]int{}, st.Sessions)
	res := s.do(http.MethodGet, "/api/v1/streams/off/status", "eye", "")
	assert.Contains(t, res.body, `"sessions":{}`)
}

// The status's sessions is an object in every branch: a stopped stream, a
// stream with no output on, and a server without a sessions service.
func TestStatusSessionsNeverNil(t *testing.T) {
	s := &Server{}
	assert.Equal(t, map[string]int{}, s.statusSessions(stream.Status{Name: "x", State: "stopped"}))
	assert.Equal(t, map[string]int{}, s.statusSessions(stream.Status{Name: "x", State: "running"}))
	all := spec.Outputs{HLS: true, DASH: true, HTTPTS: true, RTMP: true, RTSP: true, SRT: true}
	got := s.statusSessions(stream.Status{Name: "x", State: "running", Outputs: all})
	assert.Equal(t, map[string]int{"hls": 0, "dash": 0, "httpts": 0, "rtmp": 0, "rtsp": 0, "srt": 0}, got)
}

func TestServerCollectSessions(t *testing.T) {
	s := testConfig(t, func(su *setup) {
		su.Text = baseText(streamYAML("cam", "{hls: true, httpts: true, rtmp: true, rtsp: true, srt: true, play_auth: true}"),
			"  - name: off\n    disabled: true\n    inputs:\n      - url: rtmp://src.example/live/off\n    outputs: {hls: true}\n") +
			sessionsYAML(secretOne)
	})
	s.generation("cam")
	s.playsTS(withToken("/live/cam/stream.ts", playToken(t, secretOne, "cam")))
	assert.Equal(t, http.StatusForbidden, s.mediaGet("/live/cam/hls/index.m3u8"))
	require.Eventually(t, func() bool {
		return s.metric("openstreamer_stream_sessions", "stream", "cam", "output", "httpts") == 1
	}, waitFor, 10*time.Millisecond)

	// One scrape with every family of the sessions on: it is a 200 (a
	// family with two help texts fails the whole scrape) and it parses.
	res := s.do(http.MethodGet, "/metrics", "eye", "")
	require.Equal(t, http.StatusOK, res.code, res.body)
	samples, err := metricstest.Parse(strings.NewReader(res.body))
	require.NoError(t, err)
	find := func(name string, labels ...string) float64 {
		t.Helper()
		v, ok := metricstest.Find(samples, name, labels...)
		require.True(t, ok, "%s %v", name, labels)
		return v
	}
	assert.InDelta(t, 1, find("openstreamer_stream_sessions", "stream", "cam", "output", "httpts"), 0)
	for _, o := range []string{"hls", "rtmp", "rtsp", "srt"} {
		assert.InDelta(t, 0, find("openstreamer_stream_sessions", "stream", "cam", "output", o), 0, o)
	}
	_, ok := metricstest.Find(samples, "openstreamer_stream_sessions", "stream", "cam", "output", "dash")
	assert.False(t, ok, "an output that is off")
	_, ok = metricstest.Find(samples, "openstreamer_stream_sessions", "stream", "off", "output", "hls")
	assert.False(t, ok, "a disabled stream")
	assert.InDelta(t, 1, find("openstreamer_output_sessions", "output", "httpts"), 0)
	assert.InDelta(t, 1, find("openstreamer_output_sessions_started_total", "output", "httpts"), 0)
	for _, o := range []string{"hls", "dash"} {
		assert.InDelta(t, 0, find("openstreamer_output_sessions", "output", o), 0, o)
		assert.InDelta(t, 0, find("openstreamer_output_sessions_started_total", "output", o), 0, o)
	}
	assert.InDelta(t, 1, find("openstreamer_play_refused_total", "output", "hls", "reason", "missing"), 0)
	assert.InDelta(t, 0, find("openstreamer_sessions_revoked_total", "output", "rtmp", "reason", "kicked"), 0)
	assert.InDelta(t, 0, find("openstreamer_sessions_untracked_total"), 0)
	for _, o := range []string{"rtmp", "rtsp", "srt"} {
		assert.InDelta(t, 0, find("openstreamer_output_sessions_ended_total", "output", o, "reason", "revoked"), 0, o)
		assert.InDelta(t, 0, find("openstreamer_output_resyncs_total", "output", o), 0, o)
	}
	_, ok = metricstest.Find(samples, "openstreamer_output_resyncs_total", "output", "httpts")
	assert.False(t, ok, "HTTP-TS has no resyncs series")
	for _, line := range strings.Split(res.body, "\n") {
		if strings.HasPrefix(line, "openstreamer_") {
			assert.NotContains(t, line, "127.0.0.1", "no address in a label")
		}
	}
}

// fakeRequest is a request of path with the route's path values set, as
// the media mux sets them.
func fakeRequest(path string) *http.Request {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	r.SetPathValue("stream", parts[1])
	if len(parts) == 4 {
		r.SetPathValue("dir", parts[2])
		r.SetPathValue("file", parts[3])
	}
	return r
}

func TestServerMediaTargets(t *testing.T) {
	s := testConfig(t, func(su *setup) {
		su.Text = baseText(streamYAML("cam", "{hls: true, dash: true}"), streamYAML("h", "{hls: true}"), streamYAML("d", "{dash: true}"))
	})
	for _, n := range []string{"cam", "h", "d"} {
		s.generation(n)
	}
	hls := func(playlist bool) sessions.Target {
		return sessions.Target{Served: "cam", Output: sessions.HLS, Playlist: playlist}
	}
	for _, c := range []struct {
		path string
		want sessions.Target
	}{
		{"/live/cam/hls/index.m3u8", hls(true)},
		{"/live/cam/hls/v0.m3u8", hls(true)},
		{"/live/cam/hls/12.ts", hls(false)},
		{"/live/cam/cmaf/master.m3u8", hls(true)},
		{"/live/cam/cmaf/manifest.mpd", sessions.Target{Served: "cam", Output: sessions.DASH, Playlist: true}},
		{"/live/cam/cmaf/init-0-1.mp4", sessions.Target{Served: "cam", Shared: true}},
		{"/live/cam/cmaf/0-7.m4s", sessions.Target{Served: "cam", Shared: true}},
		{"/live/d/cmaf/0-7.m4s", sessions.Target{Served: "d", Shared: true}},
		{"/live/h/cmaf/init-0-1.mp4", sessions.Target{Served: "h", Shared: true}},
	} {
		got, ok := s.liveTarget(fakeRequest(c.path))
		require.True(t, ok, c.path)
		assert.Equal(t, c.want, got, c.path)
	}
	// A file of an output that is off is 404 before the gate.
	for _, p := range []string{"/live/h/cmaf/manifest.mpd", "/live/d/hls/index.m3u8", "/live/d/cmaf/master.m3u8", "/live/cam/x/y", "/live/none/hls/index.m3u8"} {
		_, ok := s.liveTarget(fakeRequest(p))
		assert.False(t, ok, p)
		assert.Equal(t, http.StatusNotFound, s.mediaGet(p), p)
	}
	assert.Equal(t, uint64(0), s.metricOr("openstreamer_play_refused_total", "output", "hls", "reason", "missing"), "no gate asked")
}

// metricOr returns one series of /metrics as a whole number, 0 when absent.
func (s *testServer) metricOr(name string, labels ...string) uint64 {
	s.t.Helper()
	res := s.do(http.MethodGet, "/metrics", "ops", "")
	require.Equal(s.t, http.StatusOK, res.code, res.body)
	samples, err := metricstest.Parse(strings.NewReader(res.body))
	require.NoError(s.t, err)
	v, _ := metricstest.Find(samples, name, labels...)
	return uint64(v)
}

// mediaSamples are request paths of a stream "cam" for every pattern of
// the media mux. A pattern added to mediaRoutes without a row here fails
// TestServerEveryMediaRouteGated until it gets one.
var mediaSamples = map[string][]string{
	"GET /live/{stream}/stream.ts": {"/live/cam/stream.ts"},
	"/live/{stream}/{dir}/{file}": {
		"/live/cam/hls/index.m3u8", "/live/cam/hls/1.ts",
		"/live/cam/cmaf/master.m3u8", "/live/cam/cmaf/v0.m3u8", "/live/cam/cmaf/index.mpd",
		"/live/cam/cmaf/init-0-1.mp4", "/live/cam/cmaf/0-1.m4s",
	},
	"/dvr/{stream}/{file}": {"/dvr/cam/index.m3u8", "/dvr/cam/v0.m3u8", "/dvr/cam/index.mpd", "/dvr/cam/init-0-0.mp4", "/dvr/cam/0-0.m4s"},
}

func TestServerEveryMediaRouteGated(t *testing.T) {
	s := testConfig(t, func(su *setup) {
		su.Text = baseText(streamYAML("cam", "{hls: true, dash: true, httpts: true, play_auth: true}")) + sessionsYAML(secretOne)
	})
	s.generation("cam")
	tok := playToken(t, secretOne, "cam")
	require.Eventually(t, func() bool {
		return s.mediaGet(withToken("/live/cam/hls/index.m3u8", tok)) == http.StatusOK
	}, waitFor, 50*time.Millisecond, "the protected stream is not served with a token")

	routes := s.mediaRoutes()
	require.NotEmpty(t, routes)
	for _, rt := range routes {
		paths, ok := mediaSamples[rt.pattern]
		require.True(t, ok, "the media route %q has no sample: give it one, and register it through gated", rt.pattern)
		for _, p := range paths {
			assert.Equal(t, http.StatusForbidden, s.mediaGet(p), "GET %s without a token", p)
			assert.NotEqual(t, http.StatusForbidden, s.mediaDo(http.MethodOptions, p), "OPTIONS %s", p)
		}
	}
	// A token of another stream plays nothing.
	other := playToken(t, secretOne, "two")
	assert.Equal(t, http.StatusForbidden, s.mediaGet(withToken("/live/cam/hls/index.m3u8", other)))
	assert.Equal(t, http.StatusForbidden, s.playTS(withToken("/live/cam/stream.ts", other)).code)
	s.playsTS(withToken("/live/cam/stream.ts", tok)).close()
}

// mediaDo sends one request of method to path of the media listener and
// returns its status.
func (s *testServer) mediaDo(method, path string) int {
	s.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, "http://"+s.Addrs().HTTP+path, nil)
	require.NoError(s.t, err)
	res, err := client.Do(req)
	require.NoError(s.t, err)
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	return res.StatusCode
}

func TestServerAPISessions(t *testing.T) {
	s := testConfig(t, func(su *setup) {
		su.Text = baseText(streamYAML("cam", "{httpts: true}"), streamYAML("sec", "{httpts: true, play_auth: true}")) + sessionsYAML(secretOne)
	})
	s.generation("cam")
	s.generation("sec")
	p := s.playsTS("/live/cam/stream.ts")
	recs := s.waitSessions("?stream=cam", 1)
	r := recs[0]
	assert.Equal(t, sessions.HTTPTS, r.Output)
	assert.Equal(t, "cam", r.Stream)
	assert.False(t, r.Authorized)
	assert.Contains(t, r.Remote, "127.0.0.1:")
	res := s.do(http.MethodGet, "/api/v1/sessions/"+r.ID, "eye", "")
	require.Equal(t, http.StatusOK, res.code, res.body)

	// A viewer cannot kick; an editor can, which ends the response.
	assert.Equal(t, http.StatusForbidden, s.do(http.MethodDelete, "/api/v1/sessions/"+r.ID, "eye", "").code)
	res = s.do(http.MethodDelete, "/api/v1/sessions/"+r.ID, "ops", "")
	require.Equal(t, http.StatusNoContent, res.code, res.body)
	select {
	case <-p.done:
	case <-time.After(waitFor):
		require.Fail(t, "the kicked response did not end")
	}
	s.waitSessions("?stream=cam", 0)
	assert.Equal(t, http.StatusNotFound, s.do(http.MethodDelete, "/api/v1/sessions/"+r.ID, "ops", "").code)
	require.Eventually(t, func() bool {
		return s.metricOr("openstreamer_sessions_revoked_total", "output", "httpts", "reason", "kicked") == 1
	}, waitFor, 10*time.Millisecond)

	// The mint's token plays the protected stream.
	assert.Equal(t, http.StatusForbidden, s.playTS("/live/sec/stream.ts").code)
	res = s.do(http.MethodPost, "/api/v1/streams/sec/token", "ops", `{"ttl_sec": 600}`)
	require.Equal(t, http.StatusOK, res.code, res.body)
	var minted struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	require.NoError(t, json.Unmarshal([]byte(res.body), &minted))
	require.NotEmpty(t, minted.Token)
	s.playsTS(withToken("/live/sec/stream.ts", minted.Token))
	recs = s.waitSessions("?stream=sec", 1)
	assert.True(t, recs[0].Authorized)
	assert.NotContains(t, s.do(http.MethodGet, "/api/v1/sessions", "eye", "").body, minted.Token)
	assert.NotContains(t, s.logs.String(), minted.Token)
}

// sessionEvent is a session event as a file target writes it.
type sessionEvent struct {
	Type   string `json:"type"`
	Stream string `json:"stream"`
	Data   struct {
		ID       string `json:"id"`
		Output   string `json:"output"`
		Inferred bool   `json:"inferred"`
		Reason   string `json:"reason"`
		Bytes    uint64 `json:"bytes"`
	} `json:"data"`
}

// fileEvents returns the events of a file target's file.
func fileEvents(t *testing.T, path string) []sessionEvent {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	var out []sessionEvent
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var ev sessionEvent
		require.NoError(t, json.Unmarshal(sc.Bytes(), &ev), sc.Text())
		out = append(out, ev)
	}
	require.NoError(t, sc.Err())
	return out
}

// newStopped makes a server of text with opt changed by mutate, and lets
// the test change it before it starts.
func newStopped(t *testing.T, text string, mutate func(*Options)) (*Server, string, *lockedBuffer) {
	t.Helper()
	logs := &lockedBuffer{}
	opt := Options{Version: "test", LogOut: logs, RequiredIterations: testIter, Open: newScript(t).Open}
	if mutate != nil {
		mutate(&opt)
	}
	path := writeConfig(t, text)
	srv, err := New(path, opt)
	require.NoError(t, err)
	return srv, path, logs
}

// testClock is a clock the test moves.
type testClock struct{ at atomic.Int64 }

func newTestClock() *testClock {
	c := &testClock{}
	c.at.Store(time.Now().UnixNano())
	return c
}

func (c *testClock) now() time.Time      { return time.Unix(0, c.at.Load()) }
func (c *testClock) add(d time.Duration) { c.at.Add(int64(d)) }

func TestServerShutdownClosesSessions(t *testing.T) {
	// The whole stop: the API's and the media server's shutdownWait, the
	// sessions service's wait, the webhook service's ShutdownWait (2 s),
	// and a margin.
	budget := 2*shutdownWait + sessionsStopWait + 2*time.Second + 3*time.Second

	t.Run("sessions open and kicks racing the stop", func(t *testing.T) {
		root := t.TempDir()
		file := filepath.Join(root, "all.jsonl")
		target := "    - name: all\n      file: \"" + file + "\"\n      events: [\"*\", \"session.*\"]\n"
		srv, path, logs := newStopped(t, baseText(streamYAML("cam", "{hls: true, httpts: true, rtmp: true}"))+hooksYAML(root, target), nil)
		s := start(t, srv, path, logs)
		s.generation("cam")
		s.playsTS("/live/cam/stream.ts")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var c *rtmp.ClientConn
		require.Eventually(t, func() bool {
			var err error
			c, err = rtmp.Play(ctx, "rtmp://"+s.Addrs().RTMP+"/live/cam")
			return err == nil
		}, waitFor, 50*time.Millisecond)
		rtmpDone := make(chan struct{})
		go func() {
			defer close(rtmpDone)
			for {
				if _, err := c.ReadMedia(); err != nil {
					return
				}
			}
		}()
		defer func() { _ = c.Close(); <-rtmpDone }()
		require.Eventually(t, func() bool { return s.mediaGet("/live/cam/hls/index.m3u8") == http.StatusOK }, waitFor, 50*time.Millisecond)
		recs := s.waitSessions("", 3)
		byOutput := map[sessions.Output]string{}
		for _, r := range recs {
			byOutput[r.Output] = r.ID
		}
		require.Len(t, byOutput, 3, "%+v", recs)

		// Eight goroutines DELETE the sessions while the stop runs.
		kickClient := &http.Client{Timeout: 2 * time.Second}
		var (
			wg      sync.WaitGroup
			kmu     sync.Mutex
			kicked  = map[string]bool{}
			halt    = make(chan struct{})
			started = make(chan struct{}, 8)
		)
		for i := range 8 {
			wg.Go(func() {
				started <- struct{}{}
				for n := 0; ; n++ {
					select {
					case <-halt:
						return
					default:
					}
					id := recs[(i+n)%len(recs)].ID
					req, err := http.NewRequestWithContext(context.Background(), http.MethodDelete, "http://"+s.Addrs().API+"/api/v1/sessions/"+id, nil)
					if err != nil {
						return
					}
					req.SetBasicAuth("ops", editorPW)
					req.Header.Set("X-Requested-By", "test")
					res, err := kickClient.Do(req)
					if err != nil {
						continue // the API has stopped
					}
					_ = res.Body.Close()
					if res.StatusCode == http.StatusNoContent {
						kmu.Lock()
						kicked[id] = true
						kmu.Unlock()
					}
				}
			})
		}
		for range 8 {
			<-started
		}
		began := time.Now()
		s.stop()
		took := time.Since(began)
		close(halt)
		waited := make(chan struct{})
		go func() { wg.Wait(); close(waited) }()
		select {
		case <-waited:
		case <-time.After(waitFor):
			require.Fail(t, "a DELETE hangs")
		}
		assert.Less(t, took, budget, "the stop's budget")

		assert.Empty(t, s.sessionsLeft(), "every record is closed")
		ended := map[string][]string{}
		for _, ev := range fileEvents(t, file) {
			if ev.Type == "session.ended" {
				ended[ev.Data.ID] = append(ended[ev.Data.ID], ev.Data.Reason)
			}
		}
		for out, id := range byOutput {
			reasons := ended[id]
			require.Len(t, reasons, 1, "%s: exactly one session.ended, before the bus stopped", out)
			r := reasons[0]
			switch {
			case kicked[id]:
				assert.Equal(t, sessions.Kicked, r, out)
			case out == sessions.HLS:
				assert.Equal(t, "shutdown", r, "no output closes an HLS session")
			default:
				assert.Contains(t, []string{"shutdown", "hub_closed", "closed", "left"}, r, out) // rtmpplay says hub_closed, tsstream closed
			}
		}
	})

	t.Run("more ends than the bus holds", func(t *testing.T) {
		const n = 6000
		root := t.TempDir()
		all, sess := filepath.Join(root, "all.jsonl"), filepath.Join(root, "sess.jsonl")
		targets := "    - name: all\n      file: \"" + all + "\"\n" +
			"    - name: sess\n      file: \"" + sess + "\"\n      events: [\"session.*\"]\n      queue: 100000\n"
		clk := newTestClock()
		text := baseText(streamYAML("cam", "{hls: true}"), streamYAML("two", "{hls: true}")) +
			sessionsYAML(secretOne, "idle_timeout_sec: 3600") + hooksYAML(root, targets)
		srv, path, logs := newStopped(t, text, func(o *Options) { o.sessionsNow = clk.now })
		s := start(t, srv, path, logs)
		s.generation("cam")
		s.generation("two")
		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "#EXTM3U\n") })
		delivered := func() uint64 {
			for _, st := range s.Server.hooks.Status() {
				if st.Name == "sess" {
					return st.Delivered
				}
			}
			return 0
		}
		// Batches of the bucket's burst, the clock moved to refill it, and
		// each batch's starts delivered before the next: all are announced.
		for i := 0; i < n; i += sessions.EventBurst {
			for j := i; j < i+sessions.EventBurst; j++ {
				served := []string{"cam", "two"}[j%2]
				r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live/"+served+"/hls/index.m3u8", nil)
				r.RemoteAddr = "10.1." + strconv.Itoa(j/250) + "." + strconv.Itoa(j%250) + ":4000"
				w := httptest.NewRecorder()
				s.sessions.HTTP(w, r, sessions.Target{Served: served, Output: sessions.HLS, Playlist: true}, next)
				require.Equal(t, http.StatusOK, w.Code)
			}
			clk.add(time.Duration(sessions.EventBurst/sessions.EventRate) * time.Second)
			want := uint64(i + sessions.EventBurst)
			require.Eventually(t, func() bool { return delivered() >= want }, waitFor, 5*time.Millisecond, "the starts of batch %d", i)
		}
		require.Zero(t, s.metricOr("openstreamer_sessions_events_suppressed_total"), "every session announced")
		before := s.bus.Stats().Dropped
		s.stop()

		var shut int
		for _, ev := range fileEvents(t, sess) {
			if ev.Type == "session.ended" {
				assert.Equal(t, "shutdown", ev.Data.Reason)
				assert.True(t, ev.Data.Inferred)
				shut++
			}
		}
		var sessDropped uint64
		for _, st := range s.Server.hooks.Status() {
			if st.Name == "sess" {
				sessDropped = st.Dropped
			}
		}
		dropped := s.bus.Stats().Dropped - before
		t.Logf("session.ended delivered %d, dropped by the bus %d, by the target %d", shut, dropped, sessDropped)
		assert.Positive(t, shut, "some session.ended reached the target")
		assert.Equal(t, uint64(n), uint64(shut)+dropped+sessDropped, "each end delivered or counted dropped")
		evs := fileEvents(t, all)
		types := make([]string, 0, len(evs))
		for _, ev := range evs {
			types = append(types, ev.Type+" "+ev.Stream)
			assert.NotEqual(t, "session.ended", ev.Type, "the family is opt-in")
		}
		assert.Contains(t, types, "server.stopping ")
		assert.Contains(t, types, "stream.stopped cam")
		assert.Contains(t, types, "stream.stopped two")
	})

	t.Run("a sessions service that does not stop", func(t *testing.T) {
		srv, path, logs := newStopped(t, baseText(), nil)
		release := make(chan struct{})
		ran := make(chan struct{})
		srv.runSessions = func(context.Context) {
			close(ran)
			<-release
		}
		t.Cleanup(func() { close(release) })
		s := start(t, srv, path, logs)
		<-ran
		began := time.Now()
		s.stop()
		took := time.Since(began)
		assert.GreaterOrEqual(t, took, sessionsStopWait, "the stop waited for the service")
		assert.Less(t, took, sessionsStopWait+2*shutdownWait, "and no longer")
		assert.Contains(t, logs.String(), "server: sessions: the service did not stop in time")
	})
}

// sessionsLeft is every record the service still holds.
func (s *testServer) sessionsLeft() []sessions.Record {
	recs, _ := s.sessions.List(sessions.Filter{})
	return recs
}

// A client that opens HTTP-TS sessions in a GET loop on an open stream,
// with a session.* target listening, puts at most EventBurst + EventRate ×
// span session.started on the bus (the clock stands still here: span 0),
// a session.ended for each, and the rest are counted suppressed (R-SE18):
// HTTP-TS has no listener cap to bound them.
func TestServerHTTPTSEventsLimited(t *testing.T) {
	const loops = sessions.EventBurst + 100
	root := t.TempDir()
	file := filepath.Join(root, "sess.jsonl")
	target := "    - name: sess\n      file: \"" + file + "\"\n      events: [\"session.*\"]\n      queue: 100000\n"
	clk := newTestClock()
	text := baseText(streamYAML("cam", "{httpts: true}")) + sessionsYAML(secretOne) + hooksYAML(root, target)
	srv, path, logs := newStopped(t, text, func(o *Options) { o.sessionsNow = clk.now })
	s := start(t, srv, path, logs)
	s.generation("cam")
	s.playsTS("/live/cam/stream.ts").close()
	// Sixteen clients at a time: a response's first bytes wait for the
	// stream's next packet.
	var (
		opened atomic.Int64
		wg     sync.WaitGroup
		next   atomic.Int64
	)
	opened.Store(1)
	for range 16 {
		wg.Go(func() {
			for next.Add(1) <= loops {
				p := s.playTS("/live/cam/stream.ts")
				if assert.Equal(t, http.StatusOK, p.code) {
					opened.Add(1)
				}
				p.close()
			}
		})
	}
	wg.Wait()
	require.Eventually(t, func() bool { return len(s.sessionsLeft()) == 0 }, waitFor, 10*time.Millisecond, "every session ended")
	var started, ended int
	require.Eventually(t, func() bool {
		started, ended = 0, 0
		for _, ev := range fileEvents(t, file) {
			switch ev.Type {
			case "session.started":
				started++
			case "session.ended":
				ended++
			}
		}
		return started == sessions.EventBurst && ended == sessions.EventBurst
	}, waitFor, 10*time.Millisecond, "the burst's pairs delivered")
	n := opened.Load()
	assert.Equal(t, uint64(n-sessions.EventBurst), s.metricOr("openstreamer_sessions_events_suppressed_total"), //nolint:gosec // n > EventBurst
		"the rest of the %d sessions are counted suppressed", n)
	time.Sleep(100 * time.Millisecond) // nothing more comes
	assert.Len(t, fileEvents(t, file), 2*sessions.EventBurst)
}

// The player limits of the config as the sessions service has them: an
// absent key is its default, -1 no limit.
func TestSessionSettingsLimits(t *testing.T) {
	n := func(v int) *int { return &v }
	assert.Zero(t, sessionSettings(config.Sessions{}).Limits)
	assert.Equal(t, sessions.Limits{PerStream: 3, PerAddress: sessions.NoLimit, Players: 5},
		sessionSettings(config.Sessions{MaxPlayersPerStream: n(3), MaxPlayersPerAddress: n(-1), MaxPlayers: n(5)}).Limits)
}

// A whole-config PUT applies the player limits to the next player, without
// a restart, and refuses a value that is none.
func TestServerPlayerLimits(t *testing.T) {
	streams := baseText(streamYAML("cam", "{httpts: true}"))
	s := testConfig(t, func(su *setup) { su.Text = streams + sessionsYAML(secretOne) })
	s.generation("cam")
	path := "/live/cam/stream.ts"
	s.playsTS(path)
	s.playsTS(path).close()
	s.waitSessions("?output=httpts", 1)

	res := s.putConfig(streams + sessionsYAML(secretOne, "max_players: 1"))
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.Equal(t, []string{}, decodeApply(t, res).RestartRequired)
	assert.Equal(t, http.StatusServiceUnavailable, s.playTS(path).code, "the player from before the edit counts")
	s.waitSessions("?output=httpts", 1)

	res = s.putConfig(streams + sessionsYAML(secretOne, "max_players: 0"))
	assert.Equal(t, http.StatusUnprocessableEntity, res.code)
	assert.Contains(t, res.body, "sessions.max_players: 0, want at least 1, or -1 for no limit")
}
