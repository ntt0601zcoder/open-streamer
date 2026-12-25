package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/tlstest"
)

// The whole server from one config file, driven over its API: the harness,
// its config and users, requests, polling bounds and the output rows.

const (
	// hashIter is the iteration count of the scenarios' password hashes; the
	// servers are started with Options.RequiredIterations set to it.
	hashIter = 1000
	// The API users of every scenario's config.
	editorUser = "ops"
	editorPW   = "ops-password-for-e2e"
	viewerUser = "eye"
	viewerPW   = "eye-password-for-e2e"
	// sinkKey is the stream key of the push from cam to sink.
	sinkKey = "k0123456789"
	// serverWait bounds every wait for the server to reach a state.
	serverWait = 20 * time.Second
	// readLimit bounds every set-up and every stall of a reader.
	readLimit = 15 * time.Second
	// srvSegmented is the media a segmented reader of a row captures. The
	// edits come 5 s and 10 s after the readers start and the window may
	// already list 12 s, so a reader returns 14 s to 26 s after its start:
	// always after the second edit. The rows do not rely on that: they
	// record when each reader returned.
	srvSegmented = 26 * time.Second
	// srvOwnEnds is how long a session reader of an output has to end
	// after the edit that turned the output off.
	srvOwnEnds = 2 * time.Second
)

// The three segmented formats, by the name the rows give them.
const (
	pathHLSTS   = "hls-ts"
	pathHLSFMP4 = "hls-fmp4"
	pathDASH    = "dash"
)

// srvFormats are the segmented formats in the order they are checked, with
// the output each belongs to and its file under /live/<name>/.
var srvFormats = []struct {
	name string
	out  stream.Output
	file string
}{
	{pathHLSTS, stream.OutHLS, "hls/index.m3u8"},
	{pathHLSFMP4, stream.OutHLS, "cmaf/master.m3u8"},
	{pathDASH, stream.OutDASH, "cmaf/index.mpd"},
}

// srvLog is a server's captured log.
type srvLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *srvLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *srvLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// harness is a running server and the credentials its helpers use.
type harness struct {
	srv            *server.Server
	addrs          server.Addrs
	path           string // the config file
	logs           *srvLog
	user, password string
	stop           func() // cancels Run and waits for it; idempotent
	// base is the API's origin and hc the client of the API requests; "" and
	// nil mean the plain listener and apiClient (the TLS scenarios set them to
	// the TLS listener and a client that trusts its CA).
	base string
	hc   *http.Client
}

// passwordHash is the hash of password at the scenarios' iteration count.
func passwordHash(password string) string {
	return auth.NewHash(password, []byte("0123456789abcdef"), hashIter).String()
}

// serverConfig is the scenarios' config: a commented template with every
// listener on 127.0.0.1:0, the users ops (editor) and eye (viewer), the
// harness's VOD mounts (srvVOD), the transcoder when one is given, and the
// streams section as given ("" means an empty list).
func serverConfig(streams, transcoder string) string {
	if streams == "" {
		streams = "streams: []\n"
	}
	tr := ""
	if transcoder != "" {
		tr = "  # The transcoder of the streams with a ladder.\n  transcoder: {binary: \"" + transcoder + "\"}\n"
	}
	return "# The config of a server scenario. Every listener is on an ephemeral\n" +
		"# loopback port; the server rewrites this file when the API edits it.\n" +
		"version: 1\n\n" +
		"# The listeners.\n" +
		"server:\n" +
		"  # HLS, DASH and HTTP-TS.\n" +
		"  http: {listen: \"127.0.0.1:0\"}\n" +
		"  # The API, the metrics and pprof.\n" +
		"  api: {listen: \"127.0.0.1:0\"}\n" +
		"  rtmp: {listen: \"127.0.0.1:0\"}\n" +
		"  rtsp: {listen: \"127.0.0.1:0\"}\n" +
		"  srt: {listen: \"127.0.0.1:0\"}\n" +
		tr +
		"  log: {level: info, format: json}\n\n" +
		"# The API's users.\n" +
		"users:\n" +
		"  - name: " + editorUser + "\n    role: editor\n    password: \"" + passwordHash(editorPW) + "\"\n" +
		"  - name: " + viewerUser + "\n    role: viewer\n    password: \"" + passwordHash(viewerPW) + "\"\n\n" +
		srvVOD() +
		"# The streams.\n" +
		streams
}

// srvMounts are the harness's VOD mounts, in the order srvVOD lists them.
func srvMounts() []vod.Mount {
	return []vod.Mount{{Name: "fixtures", Path: e2eFixtures()}, {Name: "scratch", Path: e2eScratch()}}
}

// srvVOD is the vod section of serverConfig, one block that ends with a blank
// line: a scenario that needs a config without one strips it with replaceOnce.
func srvVOD() string {
	out := "# The VOD mounts: the fixtures, and a scratch directory of the test process.\nvod:\n"
	for _, m := range srvMounts() {
		out += "  - name: " + m.Name + "\n    path: " + strconv.Quote(m.Path) + "\n"
	}
	return out + "\n"
}

// guardMounts fails the test at once when the VOD guard refuses one of
// the harness's mounts, with how to fix it, rather than with a config error
// per scenario.
func guardMounts(t *testing.T) {
	t.Helper()
	for _, m := range srvMounts() {
		if err := e2eGuard(m.Path); err != nil {
			t.Fatalf("e2e: the harness mounts %s under a directory the VOD system-directory guard refuses (%v): "+
				"set TMPDIR outside /etc, /sys, /proc, /boot, /root, /dev and /run, and keep the checkout outside them", m.Name, err)
		}
	}
}

// mount sets the VOD mount name to the directory dir (its symlinks
// resolved) with a whole-config edit, which must be applied, and returns
// the edit's result: an entry of that name has its path replaced, otherwise
// one is added. It is for TestVODLiveEdits only; a scenario's own files go
// in the scratch mount (scratchURL).
func (m *harness) mount(t *testing.T, name, dir string) api.ApplyResult {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	entry := "  - name: " + name + "\n    path: " + strconv.Quote(resolved) + "\n"
	// A vod entry of the harness's form, its name captured.
	mountEntry := regexp.MustCompile(`(?m)^  - name: ([a-z0-9-]+)\n    path: .*\n`)
	text, etag := m.configText(t)
	replaced := false
	text = mountEntry.ReplaceAllStringFunc(text, func(e string) string {
		if mountEntry.FindStringSubmatch(e)[1] != name {
			return e
		}
		replaced = true
		return entry
	})
	switch {
	case replaced:
	case strings.Contains(text, "\nvod:\n"):
		text = replaceOnce(t, text, "\nvod:\n", "\nvod:\n"+entry)
	default:
		text = replaceOnce(t, text, "# The streams.\n", "vod:\n"+entry+"\n# The streams.\n")
	}
	code, res := m.putConfig(t, text, etag)
	require.Equal(t, http.StatusOK, code, "the mount %s", name)
	return res
}

// serverWithStreams writes the scenarios' config with the given streams section
// into a new directory, mode 0600, starts a server from it and stops it
// when the test ends. The helpers of the result act as the editor.
func serverWithStreams(t *testing.T, streams string) *harness {
	t.Helper()
	path := filepath.Join(t.TempDir(), "openstreamer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(serverConfig(streams, "")), 0o600))
	return startServer(t, path)
}

// startServer starts a server from the config file path and stops it when the
// test ends, or earlier through its stop.
func startServer(t *testing.T, path string) *harness {
	t.Helper()
	return startServerWith(t, path, server.Options{})
}

// startServerWith is startServer with the options a scenario adds (the
// transcoder's environment, say): Version and LogOut are the scenarios' own
// whatever opt holds, and RequiredIterations is hashIter unless opt sets it.
func startServerWith(t *testing.T, path string, opt server.Options) *harness {
	t.Helper()
	guardMounts(t)
	logs := &srvLog{}
	opt.Version, opt.LogOut = "e2e", logs
	if opt.RequiredIterations == 0 {
		opt.RequiredIterations = hashIter
	}
	srv, err := server.New(path, opt)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				assert.NoError(t, err, "Run")
			case <-time.After(serverWait):
				assert.Fail(t, "Run did not return")
			}
		})
	}
	t.Cleanup(stop)
	return &harness{srv: srv, addrs: srv.Addrs(), path: path, logs: logs, user: editorUser, password: editorPW, stop: stop}
}

// as returns the same server with other credentials; an empty user sends
// none.
func (m *harness) as(user, password string) *harness {
	c := *m
	c.user, c.password = user, password
	return &c
}

// apiResp is one HTTP answer.
type apiResp struct {
	code   int
	body   []byte
	header http.Header
}

// apiClient makes the API and the media requests. A request that waits for
// a rebuild, a pprof profile of 1 s and a segment all fit in its timeout.
var apiClient = &http.Client{Timeout: time.Minute}

// doRequest sends one request. hdr are header pairs; user "" sends no
// credentials.
func doRequest(t *testing.T, method, u, user, password string, body []byte, hdr ...string) apiResp {
	t.Helper()
	return doRequestWith(t, apiClient, method, u, user, password, body, hdr...)
}

// doRequestWith is doRequest through the client c.
func doRequestWith(t *testing.T, c *http.Client, method, u, user, password string, body []byte, hdr ...string) apiResp {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, u, bytes.NewReader(body))
	require.NoError(t, err)
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := c.Do(req)
	require.NoError(t, e2eScrubErr(err))
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return apiResp{code: res.StatusCode, body: b, header: res.Header}
}

// do sends one API request with the helper's credentials, and
// X-Requested-By on a write.
func (m *harness) do(t *testing.T, method, path string, body []byte, hdr ...string) apiResp {
	t.Helper()
	if method != http.MethodGet {
		hdr = append([]string{"X-Requested-By", "e2e"}, hdr...)
	}
	base, c := m.base, m.hc
	if base == "" {
		base = "http://" + m.addrs.API
	}
	if c == nil {
		c = apiClient
	}
	return doRequestWith(t, c, method, base+path, m.user, m.password, body, hdr...)
}

// get reads an API path.
func (m *harness) get(t *testing.T, path string) (int, []byte) {
	t.Helper()
	r := m.do(t, http.MethodGet, path, nil)
	return r.code, r.body
}

// put is the per-stream PUT; applied is "" unless the answer is 200 or 201.
func (m *harness) put(t *testing.T, sp spec.Stream) (code int, applied string) {
	t.Helper()
	body, err := json.Marshal(sp)
	require.NoError(t, err)
	r := m.do(t, http.MethodPut, "/api/v1/streams/"+sp.Name, body, "Content-Type", "application/json")
	if r.code != http.StatusOK && r.code != http.StatusCreated {
		t.Logf("PUT %s: %d %s", sp.Name, r.code, e2eShow(r.body))
		return r.code, ""
	}
	var res struct {
		Applied string `json:"applied"`
	}
	require.NoError(t, json.Unmarshal(r.body, &res), "%s", e2eShow(r.body))
	return r.code, res.Applied
}

// del deletes a stream, which must succeed.
func (m *harness) del(t *testing.T, name string) {
	t.Helper()
	r := m.do(t, http.MethodDelete, "/api/v1/streams/"+name, nil)
	require.Equal(t, http.StatusNoContent, r.code, "DELETE %s: %s", name, e2eShow(r.body))
}

// configText is the config in force as the editor's GET returns it, and its
// ETag.
func (m *harness) configText(t *testing.T) (text, etag string) {
	t.Helper()
	r := m.do(t, http.MethodGet, "/api/v1/config", nil)
	require.Equal(t, http.StatusOK, r.code, "%s", e2eShow(r.body))
	return string(r.body), r.header.Get("ETag")
}

// putConfig is the whole-config PUT; etag "" sends no If-Match. res is
// decoded from a 200 only.
func (m *harness) putConfig(t *testing.T, text, etag string) (code int, res api.ApplyResult) {
	t.Helper()
	r := m.putConfigRaw(t, text, etag)
	if r.code == http.StatusOK {
		require.NoError(t, json.Unmarshal(r.body, &res), "%s", e2eShow(r.body))
	} else {
		t.Logf("PUT config: %d %s", r.code, e2eShow(r.body))
	}
	return r.code, res
}

func (m *harness) putConfigRaw(t *testing.T, text, etag string) apiResp {
	t.Helper()
	hdr := []string{"Content-Type", "application/yaml"}
	if etag != "" {
		hdr = append(hdr, "If-Match", etag)
	}
	return m.do(t, http.MethodPut, "/api/v1/config", []byte(text), hdr...)
}

// fileText is the config file as it is on disk.
func (m *harness) fileText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(m.path)
	require.NoError(t, err)
	return string(b)
}

// handEdit rewrites the config file on disk, as an operator's editor would.
func (m *harness) handEdit(t *testing.T, edit func(string) string) {
	t.Helper()
	require.NoError(t, os.WriteFile(m.path, []byte(edit(m.fileText(t))), 0o600))
}

// reload is POST /api/v1/reload, which must succeed.
func (m *harness) reload(t *testing.T) api.ApplyResult {
	t.Helper()
	r := m.do(t, http.MethodPost, "/api/v1/reload", nil)
	require.Equal(t, http.StatusOK, r.code, "reload: %s", e2eShow(r.body))
	var res api.ApplyResult
	require.NoError(t, json.Unmarshal(r.body, &res), "%s", e2eShow(r.body))
	return res
}

// configStatus is GET /api/v1/config/status.
func (m *harness) configStatus(t *testing.T) api.ConfigStatus {
	t.Helper()
	code, body := m.get(t, "/api/v1/config/status")
	require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
	var st api.ConfigStatus
	require.NoError(t, json.Unmarshal(body, &st), "%s", e2eShow(body))
	return st
}

// status is GET /api/v1/streams/<name>/status.
func (m *harness) status(t *testing.T, name string) stream.Status {
	t.Helper()
	code, body := m.get(t, "/api/v1/streams/"+name+"/status")
	require.Equal(t, http.StatusOK, code, "status of %s: %s", name, e2eShow(body))
	var st stream.Status
	require.NoError(t, json.Unmarshal(body, &st), "%s", e2eShow(body))
	return st
}

// scrape is one parsed scrape of /metrics.
func (m *harness) scrape(t *testing.T) []metricstest.Sample {
	t.Helper()
	code, body := m.get(t, "/metrics")
	require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
	samples, err := metricstest.Parse(bytes.NewReader(body))
	require.NoError(t, err)
	return samples
}

// metric is the one series of name whose labels include the given pairs,
// in a new scrape.
func (m *harness) metric(t *testing.T, name string, labels ...string) float64 {
	t.Helper()
	return srvFind(t, m.scrape(t), name, labels...)
}

// srvFind is metricstest.Find, which must find exactly one series.
func srvFind(t *testing.T, samples []metricstest.Sample, name string, labels ...string) float64 {
	t.Helper()
	v, ok := metricstest.Find(samples, name, labels...)
	require.True(t, ok, "one series %s %v", name, labels)
	return v
}

// live is the base of a served name's files on the media listener.
func (m *harness) live(served string) string {
	return "http://" + m.addrs.HTTP + "/live/" + served + "/"
}

// url is the play URL of an output of a served name; HLS is the HLS-TS
// playlist (the fMP4 master is live(served) + "cmaf/master.m3u8").
func (m *harness) url(out stream.Output, served string) string {
	switch out {
	case stream.OutHLS:
		return m.live(served) + "hls/index.m3u8"
	case stream.OutDASH:
		return m.live(served) + "cmaf/index.mpd"
	case stream.OutHTTPTS:
		return m.live(served) + "stream.ts"
	case stream.OutRTMP:
		return "rtmp://" + m.addrs.RTMP + "/live/" + served
	case stream.OutRTSP:
		return "rtsp://" + m.addrs.RTSP + "/live/" + served
	case stream.OutSRT:
		return "srt://" + m.addrs.SRT + "?streamid=live/" + served
	default:
		return ""
	}
}

// mediaGet fetches a URL of the media listener, without credentials.
func (m *harness) mediaGet(t *testing.T, u string) apiResp {
	t.Helper()
	return doRequest(t, http.MethodGet, u, "", "", nil)
}

// pollUntil polls ok every 20 ms until it holds, for at most d.
func pollUntil(t *testing.T, d time.Duration, ok func() bool, format string, args ...any) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			require.Failf(t, "not reached in "+d.String(), format, args...)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// sleepUntil sleeps until at.
func sleepUntil(at time.Time) {
	if d := time.Until(at); d > 0 {
		time.Sleep(d)
	}
}

// tap records the hub that copy://served reads (the source hub of a stream,
// or a rendition's hub) without loss, from now to its end. The hub is
// polled for: a "created" answer comes back before the supervisor has
// published its first View.
func (m *harness) tap(t *testing.T, served string) *hubRecorder {
	t.Helper()
	var h *hub.Hub
	deadline := time.Now().Add(5 * time.Second)
	for {
		var ok bool
		if h, ok = m.srv.Manager().CopyHub(served); ok {
			break
		}
		require.True(t, time.Now().Before(deadline), "no hub for %s within 5 s", served)
		time.Sleep(5 * time.Millisecond)
	}
	return recordHub(h)
}

// running waits until the stream is running with a video and an audio
// track, and returns its status.
func (m *harness) running(t *testing.T, name string) stream.Status {
	t.Helper()
	var st stream.Status
	pollUntil(t, serverWait, func() bool {
		st = m.status(t, name)
		return st.State == "running" && len(st.Tracks) == 2
	}, "%s running with two tracks", name)
	return st
}

// listed waits until the segmented files of the served name's outputs
// answer and its HLS-TS playlist lists n segments (the playlist of its
// first variant, for a ladder); for a stream without HLS, until its MPD
// answers.
func (m *harness) listed(t *testing.T, served string, n int) {
	t.Helper()
	// A served name is a stream's, or <stream>_<label>. A stream of the
	// whole name comes first, so a name that holds a "_" is not cut.
	name := served
	if _, ok := m.srv.Manager().Get(served); !ok {
		if i := strings.LastIndexByte(served, '_'); i >= 0 {
			name = served[:i]
		}
	}
	pollUntil(t, serverWait, func() bool {
		outs := m.status(t, name).Outputs
		for _, f := range srvFormats {
			on := outs.HLS
			if f.out == stream.OutDASH {
				on = outs.DASH
			}
			if on && m.mediaGet(t, m.live(served)+f.file).code != http.StatusOK {
				return false
			}
		}
		if !outs.HLS {
			return true
		}
		body := m.mediaGet(t, m.url(stream.OutHLS, served)).body
		if bytes.Contains(body, []byte("#EXT-X-STREAM-INF")) {
			body = m.mediaGet(t, m.live(served)+"hls/"+firstURI(body)).body
		}
		return bytes.Count(body, []byte("#EXTINF")) >= n
	}, "%s lists %d segments", served, n)
}

// firstURI is the first URI line of a playlist.
func firstURI(body []byte) string {
	for line := range strings.SplitSeq(string(body), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			return line
		}
	}
	return ""
}

// fixtureSource is the fixture as a VOD input, which always loops.
func fixtureSource(t *testing.T) string {
	t.Helper()
	return "fixtures://h264_aac.ts"
}

// allOutputsSpec is a stream with every output on and no push.
func allOutputsSpec(name, input string) spec.Stream {
	return spec.Stream{
		Name:    name,
		Inputs:  []spec.Input{{URL: input}},
		Outputs: &spec.Outputs{HLS: true, DASH: true, HTTPTS: true, RTMP: true, RTSP: true, SRT: true},
	}
}

// sinkPush is the URL cam pushes to, and sinkInput the listen input of
// sink that takes it, on the server's shared RTMP listener.
func (m *harness) sinkPush() string { return "rtmp://" + m.addrs.RTMP + "/in/" + sinkKey }

func (m *harness) sinkInput() string { return m.sinkPush() + "?mode=listen" }

// camAndSink creates sink (an RTMP listen input, served over HLS) and cam
// (every output, pushed to sink) with per-stream PUTs, and returns cam's
// spec.
func (m *harness) camAndSink(t *testing.T) spec.Stream {
	t.Helper()
	sink := spec.Stream{Name: "sink", Inputs: []spec.Input{{URL: m.sinkInput()}}, Outputs: &spec.Outputs{HLS: true}}
	code, applied := m.put(t, sink)
	require.Equal(t, http.StatusCreated, code)
	require.Equal(t, "created", applied)
	cam := allOutputsSpec("cam", fixtureSource(t))
	cam.Outputs.Push = []spec.Push{{URL: m.sinkPush()}}
	code, applied = m.put(t, cam)
	require.Equal(t, http.StatusCreated, code)
	require.Equal(t, "created", applied)
	return cam
}

// editorStreams is the streams section the config-editor scenarios start
// from, with its comments: cam (every output, pushed to sink), sink, and
// other, which no edit of the scenario touches. Only cam writes its
// outputs one per line, so "      rtsp: true\n" and "      srt: true\n" are
// cam's.
func (m *harness) editorStreams(t *testing.T) string {
	t.Helper()
	src := fixtureSource(t)
	return "streams:\n" +
		"  # cam: every output, and a push to sink.\n" +
		"  - name: cam\n" +
		"    inputs:\n" +
		"      - url: \"" + src + "\"\n" +
		"    outputs:\n" +
		"      hls: true\n" +
		"      dash: true\n" +
		"      httpts: true\n" +
		"      rtmp: true\n" +
		"      # The players of rtsp://host/live/cam.\n" +
		"      rtsp: true\n" +
		"      srt: true\n" +
		"      push:\n" +
		"        - url: \"" + m.sinkPush() + "\"\n" +
		"  # sink: takes cam's push.\n" +
		"  - name: sink\n" +
		"    inputs:\n" +
		"      - url: \"" + m.sinkInput() + "\"\n" +
		"    outputs: {hls: true}\n" +
		"  # other: no edit touches it.\n" +
		"  - name: other\n" +
		"    inputs:\n" +
		"      - url: \"" + src + "\"\n" +
		"    outputs: {hls: true, rtmp: true, rtsp: true}\n"
}

// srvSeg is what one segmented reader returned, and when.
type srvSeg struct {
	c   conform.Capture
	err error
	at  time.Time
}

// readSegmented reads one segmented format of a served name for d of
// media (0 reads the window once), in the background.
func (m *harness) readSegmented(format, served string, d time.Duration) <-chan srvSeg {
	ch := make(chan srvSeg, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), runLimit)
		defer cancel()
		opt := conform.ReadOptions{Duration: d, Once: d == 0, Timeout: readLimit, AlignedSequences: true}
		var (
			c   conform.Capture
			err error
		)
		switch format {
		case pathHLSTS:
			c, err = conform.ReadHLS(ctx, m.live(served)+"hls/index.m3u8", opt)
		case pathHLSFMP4:
			c, err = conform.ReadHLS(ctx, m.live(served)+"cmaf/master.m3u8", opt)
		case pathDASH:
			c, err = conform.ReadDASH(ctx, m.live(served)+"cmaf/index.mpd", opt)
		default:
			err = fmt.Errorf("e2e: no segmented format %q", format)
		}
		ch <- srvSeg{c, err, time.Now()}
	}()
	return ch
}

// readSession reads a session output of a served name for d of media
// with conform, in the background.
func (m *harness) readSession(out stream.Output, served string, d time.Duration) <-chan capResult {
	ch := make(chan capResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), runLimit)
		defer cancel()
		opt := conform.ReadOptions{Duration: d, Timeout: readLimit}
		var (
			c   conform.Capture
			err error
		)
		switch out {
		case stream.OutRTMP:
			c, err = conform.ReadRTMP(ctx, m.url(out, served), opt)
		case stream.OutRTSP:
			c, err = conform.ReadRTSP(ctx, m.url(out, served), opt)
		case stream.OutHTTPTS, stream.OutSRT:
			c, err = conform.ReadTS(ctx, m.url(out, served), opt)
		case stream.OutHLS, stream.OutDASH:
			err = fmt.Errorf("e2e: %s is not a session output", out)
		}
		ch <- capResult{c, err}
	}()
	return ch
}

// avEpochs requires a capture without an error and without a violation that
// holds video and audio frames, and returns the number of capture epochs it
// holds. (A segmented read ends when one playlist has its span, and the audio
// playlist of an fMP4 master can be a segment ahead of the video's, so the
// count is over every track.)
func avEpochs(t *testing.T, what string, c conform.Capture, err error) int {
	t.Helper()
	require.NoError(t, err, what)
	for _, v := range c.Violations {
		assert.Fail(t, "a conform violation", "%s: %s", what, v)
	}
	v, _ := byKind(c.Frames, media.KindVideo)
	a, _ := byKind(c.Frames, media.KindAudio)
	require.NotEmpty(t, v, "%s: video frames", what)
	require.NotEmpty(t, a, "%s: audio frames", what)
	seen := map[uint32]bool{}
	for _, f := range c.Frames {
		seen[f.Epoch] = true
	}
	return len(seen)
}

// fresh reads 2 s of an output of a served name with a new reader, which
// must get video and audio without a violation. For HLS it reads both the
// HLS-TS playlist and the fMP4 master.
func (m *harness) fresh(t *testing.T, out stream.Output, served string) {
	t.Helper()
	const span = 2 * time.Second
	session := func() {
		t.Helper()
		select {
		case r := <-m.readSession(out, served, span):
			avEpochs(t, "a new reader of "+string(out), r.c, r.err)
		case <-time.After(span + 2*readLimit):
			require.Fail(t, "a new reader of "+string(out)+" did not return")
		}
	}
	segmented := func(format string) {
		t.Helper()
		select {
		case r := <-m.readSegmented(format, served, span):
			avEpochs(t, "a new reader of "+format, r.c, r.err)
		case <-time.After(span + 2*readLimit):
			require.Fail(t, "a new reader of "+format+" did not return")
		}
	}
	switch out {
	case stream.OutHLS:
		segmented(pathHLSTS)
		segmented(pathHLSFMP4)
	case stream.OutDASH:
		segmented(pathDASH)
	case stream.OutHTTPTS, stream.OutRTMP, stream.OutRTSP, stream.OutSRT:
		session()
	}
}

// refused requires that a new session of a session output of a served name
// is refused: RTSP DESCRIBE 404, RTMP play refused, SRT rejected, GET
// stream.ts 404.
func (m *harness) refused(t *testing.T, out stream.Output, served string) { //nolint:unparam // a helper for later milestones too, whose streams have other names
	t.Helper()
	switch out {
	case stream.OutRTSP:
		_, err := describe(t, m.url(out, served))
		var se *rtsp.StatusError
		require.ErrorAs(t, err, &se, "a new RTSP session is refused")
		assert.Equal(t, "DESCRIBE", se.Method)
		assert.Equal(t, 404, se.Code)
	case stream.OutRTMP:
		ctx, cancel := context.WithTimeout(context.Background(), readLimit)
		defer cancel()
		_, err := conform.ReadRTMP(ctx, m.url(out, served), conform.ReadOptions{Duration: time.Second, Timeout: readLimit})
		require.Error(t, err, "a new RTMP play is refused")
		assert.Contains(t, err.Error(), "NetStream.Play.StreamNotFound")
	case stream.OutSRT:
		select {
		case r := <-rawSRT(m.addrs.SRT, "live/"+served):
			require.Error(t, r.err, "a new SRT receiver is rejected (it got %d bytes)", len(r.b))
		case <-time.After(2 * readLimit):
			require.Fail(t, "the SRT receiver was neither accepted nor rejected")
		}
	case stream.OutHTTPTS:
		require.Equal(t, http.StatusNotFound, m.mediaGet(t, m.url(out, served)).code, "GET stream.ts")
	case stream.OutHLS, stream.OutDASH:
		require.Fail(t, "not a session output: "+string(out))
	}
}

// packagerWatch samples a stream's packager every 200 ms: the pointer the
// manager answers for one output, and the Seq of every segment in its
// window.
type packagerWatch struct {
	cancel context.CancelFunc
	done   chan struct{}
	what   string

	packs   []*live.Packager // the distinct pointers, in the order seen
	seqs    map[uint64]bool  // every Seq seen in a snapshot's window
	missing int              // samples at which the manager had no packager
	samples int
}

// watchPackager starts sampling Packager(out, served).
func (m *harness) watchPackager(out stream.Output, served string) *packagerWatch {
	ctx, cancel := context.WithCancel(context.Background())
	w := &packagerWatch{
		cancel: cancel, done: make(chan struct{}), what: fmt.Sprintf("Packager(%s, %s)", out, served),
		seqs: map[uint64]bool{},
	}
	go func() {
		defer close(w.done)
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			w.samples++
			if p, ok := m.srv.Manager().Packager(out, served); !ok {
				w.missing++
			} else {
				if len(w.packs) == 0 || w.packs[len(w.packs)-1] != p {
					w.packs = append(w.packs, p)
				}
				// The whole window, not its newest segment: two segments
				// may close between two samples.
				for _, seg := range p.Snapshot().Segments {
					w.seqs[seg.Seq] = true
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return w
}

// end stops the sampling.
func (w *packagerWatch) end() {
	w.cancel()
	<-w.done
}

// check is rule (d) of the segmented outputs: one packager for the whole
// row, and the Seqs of the segments its windows held, taken together, one
// run without a hole.
func (w *packagerWatch) check(t *testing.T) {
	t.Helper()
	assert.Zero(t, w.missing, "%s: samples without a packager, of %d", w.what, w.samples)
	assert.Len(t, w.packs, 1, "%s: the same packager at every sample", w.what)
	seqs := slices.Sorted(maps.Keys(w.seqs))
	require.GreaterOrEqual(t, len(seqs), 5, "%s: the segments seen: %v", w.what, seqs)
	for i := 1; i < len(seqs); i++ {
		require.Equal(t, seqs[i-1]+1, seqs[i], "%s: the Seqs seen are one run: %v", w.what, seqs)
	}
}

// srvSessions are the session outputs, in the order they are checked.
var srvSessions = []stream.Output{stream.OutRTMP, stream.OutRTSP, stream.OutHTTPTS, stream.OutSRT}

// outputRowOpt is what a row has beside the stream it measures.
type outputRowOpt struct {
	// otherRTMP is how many RTMP players of other streams run for the whole
	// row: openstreamer_output_sessions counts them too.
	otherRTMP int
	// sessions and segmented are the readers the row starts; nil means
	// every session output and every segmented format.
	sessions  []stream.Output
	segmented []string
	// taps are the served names whose hubs the segmented captures are
	// compared with, capture video track i with taps[i]; nil means the
	// stream's own name. The session readers are compared with taps[0].
	taps []string
	// watch is the output whose packager rule (d) samples; "" samples none.
	watch stream.Output
	// tls, when set, has the row's RTMP, RTSP and HTTP-TS readers come
	// through the server's TLS listeners, verifying it against its CA.
	tls *tlsHarness
}

// outputRow measures "not interrupted" for one stream (R-D12): a tap, one
// long-lived reader per output, the counters before and after, and a
// packager sampler.
type outputRow struct {
	m    *harness
	name string
	opt  outputRowOpt

	taps  []*hubRecorder
	start time.Time // when the readers started
	rtmp  <-chan capResult
	rtsp  <-chan capResult
	raw   map[stream.Output]<-chan rawResult // httpts and srt
	seg   map[string]<-chan srvSeg
	watch *packagerWatch

	base, last map[string]float64     // the counters after the readers connected, and just before the DELETE
	edits      []time.Time            // when each edit's answer came
	fresh      map[stream.Output]int  // new sessions the row opened on an output, and closed, after the baseline
	taken      map[stream.Output]bool // session readers the scenario received itself

	// What the readers returned, filled by end.
	hubs   [][]media.Frame
	caps   map[stream.Output]capResult
	bytes  map[stream.Output][]byte
	segs   map[string]srvSeg
	ended  bool
	endErr map[string]error
}

// openRow starts a row on the running stream name: the taps (before any
// reader, so every reader joins at or after a tap's first keyframe), the
// readers, the wait until they are connected, then the baseline.
func openRow(t *testing.T, m *harness, name string, opt outputRowOpt) *outputRow { //nolint:unparam // a helper for later milestones too, whose streams have other names
	t.Helper()
	if opt.sessions == nil {
		opt.sessions = srvSessions
	}
	if opt.segmented == nil {
		opt.segmented = []string{pathHLSTS, pathHLSFMP4, pathDASH}
	}
	if opt.taps == nil {
		opt.taps = []string{name}
	}
	r := &outputRow{
		m: m, name: name, opt: opt,
		raw: map[stream.Output]<-chan rawResult{}, seg: map[string]<-chan srvSeg{},
		fresh: map[stream.Output]int{}, taken: map[stream.Output]bool{},
		caps: map[stream.Output]capResult{}, bytes: map[stream.Output][]byte{}, segs: map[string]srvSeg{},
		endErr: map[string]error{},
	}
	st := m.running(t, name)
	for _, served := range opt.taps {
		r.taps = append(r.taps, m.tap(t, served))
	}
	m.listed(t, name, 1)
	// The hub's subscribers before the readers: the tap, the packagers and
	// the pushers that are there.
	if len(st.Pushes) > 0 {
		pollUntil(t, serverWait, func() bool {
			p := m.status(t, name).Pushes
			return len(p) > 0 && p[0].State == "publishing"
		}, "%s: the push is publishing", name)
	}
	before := m.metric(t, "openstreamer_hub_subscribers", "name", name)

	r.start = time.Now()
	for _, out := range opt.sessions {
		switch out {
		case stream.OutRTMP:
			if opt.tls != nil {
				r.rtmp = readPlayTLS(opt.tls.tlsURL(out, name), opt.tls.ca.Client())
			} else {
				r.rtmp = readPlay(m.url(out, name))
			}
		case stream.OutRTSP:
			if opt.tls != nil {
				r.rtsp = readRTSPTLS(opt.tls.tlsURL(out, name), opt.tls.ca.Client())
			} else {
				r.rtsp = readRTSP(m.url(out, name))
			}
		case stream.OutHTTPTS:
			if opt.tls != nil {
				r.raw[out] = rawHTTPWith(opt.tls.client, opt.tls.tlsURL(out, name))
			} else {
				r.raw[out] = rawHTTP(m.url(out, name))
			}
		case stream.OutSRT:
			r.raw[out] = rawSRT(m.addrs.SRT, "live/"+name)
		case stream.OutHLS, stream.OutDASH:
			require.Fail(t, "not a session output: "+string(out))
		}
	}
	for _, f := range opt.segmented {
		r.seg[f] = m.readSegmented(f, name, srvSegmented)
	}

	// Connected: the session gauges, and the hub's subscribers (the only
	// sign of an HTTP-TS reader).
	want := map[string]float64{"rtmp": float64(opt.otherRTMP), "rtsp": 0, "srt": 0}
	for _, out := range opt.sessions {
		if out != stream.OutHTTPTS {
			want[string(out)]++
		}
	}
	const subscribers = "hub_subscribers"
	want[subscribers] = before + float64(len(opt.sessions))
	got := map[string]float64{} // the last scrape, for the message
	pollUntil(t, serverWait, func() bool {
		s := m.scrape(t)
		for k := range want {
			if k == subscribers {
				got[k] = srvFind(t, s, "openstreamer_hub_subscribers", "name", name)
			} else {
				got[k] = srvFind(t, s, "openstreamer_output_sessions", "output", k)
			}
		}
		return maps.Equal(got, want)
	}, "%s: the readers are connected: want %v, got %v", name, want, got)
	r.base = r.counters(t)
	if opt.watch != "" {
		r.watch = m.watchPackager(opt.watch, name)
		t.Cleanup(r.watch.end)
	}
	t.Logf("%s: connected %v after the readers' start; baseline %v", name, time.Since(r.start).Round(time.Millisecond), r.base)
	return r
}

// counters reads what a row compares: the hub's subscribers, the session
// gauges and counters of every output, and the stream's status.
func (r *outputRow) counters(t *testing.T) map[string]float64 {
	t.Helper()
	s := r.m.scrape(t)
	c := map[string]float64{
		"hub_subscribers": srvFind(t, s, "openstreamer_hub_subscribers", "name", r.name),
	}
	for _, out := range []string{"rtmp", "rtsp", "srt"} {
		c["output_sessions "+out] = srvFind(t, s, "openstreamer_output_sessions", "output", out)
		c["output_resyncs_total "+out] = srvFind(t, s, "openstreamer_output_resyncs_total", "output", out)
	}
	for _, out := range []string{"rtmp", "rtsp"} {
		c["output_sessions_started_total "+out] = srvFind(t, s, "openstreamer_output_sessions_started_total", "output", out)
	}
	st := r.m.status(t, r.name)
	c["generation"] = float64(st.Generation)
	c["input_switches"] = float64(st.Switches)
	c["restarts"] = float64(st.Restarts)
	c["rebuilds"] = float64(st.Rebuilds)
	if len(st.Pushes) > 0 {
		c["pushes[0].connects"] = float64(st.Pushes[0].Connects)
		// A push that was not touched lost no frame.
		c["pushes[0].resyncs"] = srvFind(t, s, "openstreamer_push_resyncs_total", "target", st.Pushes[0].ID)
	}
	if st.Transcoder != nil {
		c["transcoder.pid"] = float64(st.Transcoder.PID)
		c["transcoder.spawns"] = float64(st.Transcoder.Spawns)
	}
	return c
}

// edited records that an edit's answer has just come.
func (r *outputRow) edited() { r.edits = append(r.edits, time.Now()) }

// ownEnds requires that the row's reader of a session output ends within
// srvOwnEnds of the last edit, and takes it. An SRT connection is drained
// first (srtout's package doc): it stays open for twice the receiver's
// latency plus 100 ms, so that its last packets can still be repaired.
func (r *outputRow) ownEnds(t *testing.T, out stream.Output) {
	t.Helper()
	bound := srvOwnEnds
	if out == stream.OutSRT {
		bound += 2*srtReadLatency + 100*time.Millisecond
	}
	left := time.Until(r.edits[len(r.edits)-1].Add(bound))
	timeout := time.After(max(left, 0))
	ended := func() {
		t.Logf("%s: the %s reader ended %v after the edit", r.name, out, time.Since(r.edits[len(r.edits)-1]).Round(time.Millisecond))
	}
	fail := func() {
		require.Failf(t, "the row's own reader did not end", "%s: the %s reader ends within %v of the edit", r.name, out, bound)
	}
	r.taken[out] = true
	switch out {
	case stream.OutRTMP:
		select {
		case <-r.rtmp:
			ended()
		case <-timeout:
			fail()
		}
	case stream.OutRTSP:
		select {
		case <-r.rtsp:
			ended()
		case <-timeout:
			fail()
		}
	case stream.OutHTTPTS, stream.OutSRT:
		select {
		case <-r.raw[out]:
			ended()
		case <-timeout:
			fail()
		}
	case stream.OutHLS, stream.OutDASH:
		require.Fail(t, "not a session output: "+string(out))
	}
}

// ownSegmentedEnd requires that the row's readers of a segmented output
// that an edit turned off return within wait of the last edit, and takes
// them. The time counts from the edit, not from the row's schedule: on a
// loaded host the readers can take longer to connect than the schedule
// allows, and the edit then comes late.
func (r *outputRow) ownSegmentedEnd(t *testing.T, out stream.Output, wait time.Duration) {
	t.Helper()
	at := r.edits[len(r.edits)-1].Add(wait)
	for _, f := range srvFormats {
		ch := r.seg[f.name]
		if f.out != out || ch == nil {
			continue
		}
		select {
		case s := <-ch:
			r.segs[f.name] = s
			t.Logf("%s: the %s reader ended %v after the edit: %v", r.name, f.name,
				s.at.Sub(r.edits[len(r.edits)-1]).Round(time.Millisecond), e2eShow(s.err))
		case <-time.After(max(time.Until(at), 0)):
			require.Failf(t, "the row's own reader did not end", "%s: the %s reader ends within %v of the edit that turned %s off", r.name, f.name, wait, out)
		}
	}
}

// settled waits until the stream's counters are the baseline changed by
// except's rule: the row's own sessions have come and gone on the server's
// side too.
func (r *outputRow) settled(t *testing.T, except ...stream.Output) {
	t.Helper()
	want := r.expected(except)
	var got map[string]float64
	pollUntil(t, serverWait, func() bool {
		got = r.counters(t)
		return maps.Equal(want, got)
	}, "%s: the counters settle at %v; they are %v", r.name, want, &got)
}

// expected is the baseline with what the row's own outputs change: a
// session reader that ended is one session and one hub subscriber less,
// and every new session the row opened afterwards is one more started.
func (r *outputRow) expected(except []stream.Output) map[string]float64 {
	want := maps.Clone(r.base)
	for _, out := range except {
		if !slices.Contains(r.opt.sessions, out) {
			continue
		}
		want["hub_subscribers"]--
		if out != stream.OutHTTPTS {
			want["output_sessions "+string(out)]--
		}
		if out == stream.OutRTMP || out == stream.OutRTSP {
			want["output_sessions_started_total "+string(out)] += float64(r.fresh[out])
		}
	}
	return want
}

// end ends the row. It waits for every segmented reader that is not of an
// output in except, each of which must return later than the last edit's
// answer; requires that every session reader the scenario did not take is
// still running; reads the counters; and only then ends the stream with a
// DELETE, which is what ends the session readers and the taps on the same
// frame. It then collects what they read.
func (r *outputRow) end(t *testing.T, except ...stream.Output) {
	t.Helper()
	require.NotEmpty(t, r.edits, "a row has an edit")
	last := r.edits[len(r.edits)-1]
	for _, f := range srvFormats {
		ch := r.seg[f.name]
		if ch == nil || slices.Contains(except, f.out) {
			continue
		}
		select {
		case s := <-ch:
			r.segs[f.name] = s
			require.True(t, s.at.After(last), "%s: the %s reader returned %v before the last edit's answer",
				r.name, f.name, last.Sub(s.at))
			t.Logf("%s: the %s reader returned %v after its start, %v after the last edit", r.name, f.name,
				s.at.Sub(r.start).Round(time.Millisecond), s.at.Sub(last).Round(time.Millisecond))
		case <-time.After(runLimit):
			require.Failf(t, "a segmented reader did not return", "%s: %s", r.name, f.name)
		}
	}
	if r.watch != nil {
		r.watch.end()
	}
	// Nothing ended by itself: ending the stream would hide a reader that
	// had ended earlier.
	for _, out := range r.opt.sessions {
		if r.taken[out] {
			continue
		}
		running := true
		switch out {
		case stream.OutRTMP:
			select {
			case c := <-r.rtmp:
				running, r.endErr[string(out)] = false, c.err
			default:
			}
		case stream.OutRTSP:
			select {
			case c := <-r.rtsp:
				running, r.endErr[string(out)] = false, c.err
			default:
			}
		case stream.OutHTTPTS, stream.OutSRT:
			select {
			case c := <-r.raw[out]:
				running, r.endErr[string(out)] = false, c.err
			default:
			}
		case stream.OutHLS, stream.OutDASH:
		}
		require.True(t, running, "%s: the %s reader ended by itself before the DELETE (error: %v)", r.name, out, e2eShow(r.endErr[string(out)]))
	}
	r.last = r.counters(t)
	r.m.del(t, r.name)
	r.ended = true

	for _, out := range r.opt.sessions {
		if r.taken[out] {
			continue
		}
		switch out {
		case stream.OutRTMP:
			r.caps[out] = waitCap(t, r.name+": rtmp", r.rtmp)
		case stream.OutRTSP:
			r.caps[out] = waitCap(t, r.name+": rtsp", r.rtsp)
		case stream.OutHTTPTS, stream.OutSRT:
			select {
			case res := <-r.raw[out]:
				require.NoError(t, res.err, "%s: %s", r.name, out)
				r.bytes[out] = res.b
			case <-time.After(serverWait):
				require.Failf(t, "a reader did not end with the stream", "%s: %s", r.name, out)
			}
		case stream.OutHLS, stream.OutDASH:
		}
	}
	for i, tap := range r.taps {
		select {
		case <-tap.done:
		case <-time.After(serverWait):
			require.Failf(t, "a tap did not end with the stream", "%s: %s", r.name, r.opt.taps[i])
		}
		r.hubs = append(r.hubs, stepFrames(tap.wait(t, "the tap of "+r.opt.taps[i])))
	}
}

// waitCap waits for a session reader that the stream's end ends.
func waitCap(t *testing.T, what string, ch <-chan capResult) capResult {
	t.Helper()
	select {
	case c := <-ch:
		return c
	case <-time.After(serverWait):
		require.Failf(t, "a reader did not end with the stream", "%s", what)
		return capResult{}
	}
}

// assertUninterrupted applies the capture-to-tap table to every reader of
// the row that is not of an output in except, then compares the counters
// read just before the DELETE with the baseline: all equal, but for what
// except's own readers changed (see expected). The row has ended.
//
// A session reader's capture and the tap end on the same frame, so they
// are compared frame for frame. A segmented output has no session to end
// with the stream: its capture shares neither a start nor an end with the
// tap, and its timeline is the packager's, so it is held to the weaker
// rule of assertSegmented.
func assertUninterrupted(t *testing.T, r *outputRow, except ...stream.Output) {
	t.Helper()
	require.True(t, r.ended, "the row has ended")
	held := func(out stream.Output) bool { return !slices.Contains(except, out) }
	hub := r.hubs[0]
	for _, out := range r.opt.sessions {
		if !held(out) {
			continue
		}
		t.Run(string(out), func(t *testing.T) {
			switch out {
			case stream.OutRTMP:
				c := r.caps[out]
				require.NoError(t, c.err)
				assert.Empty(t, c.c.Violations)
				assertMatchesHub(t, hub, c.c.Frames)
			case stream.OutRTSP:
				c := r.caps[out]
				require.NoError(t, c.err)
				assert.Empty(t, c.c.Violations)
				assert.Zero(t, c.c.RTPLost, "RTP packets lost")
				assert.Equal(t, 2, c.c.ByeTracks, "a BYE on both tracks")
				assertRTSPMatchesHub(t, rtspEpochs(hub), c.c.Frames)
			case stream.OutHTTPTS, stream.OutSRT:
				b := r.bytes[out]
				require.NotEmpty(t, b)
				assertTSMatchesHub(t, hub, tsFrames(t, b))
				assert.Zero(t, tsGaps(t, b), "resumes after loss")
				assert.Empty(t, conformBytes(t, b).Violations)
			case stream.OutHLS, stream.OutDASH:
			}
		})
	}
	for _, f := range srvFormats {
		if r.seg[f.name] == nil || !held(f.out) {
			continue
		}
		t.Run(f.name, func(t *testing.T) {
			s := r.segs[f.name]
			require.NoError(t, s.err)
			assertSegmented(t, s.c, r.hubs)
		})
	}
	if r.watch != nil {
		t.Run("packager", r.watch.check)
	}
	assert.Equal(t, r.expected(except), r.last, "%s: the counters just before the DELETE, against the baseline", r.name)
	for out := range r.base {
		if strings.HasPrefix(out, "output_resyncs_total ") {
			assert.Equal(t, r.base[out], r.last[out], "%s: %s: no reader of any output lost a frame", r.name, out)
		}
	}
}

// rtspEpochs returns the tap's frames with the epochs an RTSP capture
// has: RTSP has no signal for an epoch change, so conform.ReadRTSP opens a
// capture epoch where the video parameter sets change, and the loops of
// one file, whose parameter sets are the same, are one capture epoch with
// one RTP timeline. assertRTSPMatchesHub numbers the capture's epochs from
// the hub's, which holds as it is only when every hub epoch changes the
// parameter sets; with the epochs counted this way it holds the capture to
// the tap frame for frame across the loops too.
func rtspEpochs(frames []media.Frame) []media.Frame {
	out := slices.Clone(frames)
	last, epoch := "", uint32(1)
	for i := range out {
		f := &out[i]
		if f.Kind() == media.KindVideo && f.Config != nil {
			if sets := parameterSets(f.Config); sets != last {
				if last != "" {
					epoch++
				}
				last = sets
			}
		}
		f.Epoch = epoch
	}
	return out
}

// parameterSets is the identity of a video config's parameter sets.
func parameterSets(c *media.TrackConfig) string {
	var b strings.Builder
	for _, sets := range [][][]byte{c.VPS, c.SPS, c.PPS} {
		for _, s := range sets {
			fmt.Fprintf(&b, "%x.", s)
		}
		b.WriteByte('/')
	}
	return b.String()
}

// srvSteps returns, per capture or hub epoch, the frame count of the
// frames, and the set of DTS steps between neighbours inside an epoch.
func srvSteps(frames []media.Frame) (counts map[uint32]int, steps map[int64]int) {
	byEpoch := map[uint32][]int64{}
	for _, f := range frames {
		byEpoch[f.Epoch] = append(byEpoch[f.Epoch], f.DTS)
	}
	counts, steps = map[uint32]int{}, map[int64]int{}
	for e, dts := range byEpoch {
		slices.Sort(dts)
		counts[e] = len(dts)
		for i := 1; i < len(dts); i++ {
			steps[dts[i]-dts[i-1]]++
		}
	}
	return counts, steps
}

// srvInner returns the counts of the epochs that are neither the first nor
// the last, in epoch order.
func srvInner(counts map[uint32]int) []int {
	epochs := slices.Sorted(maps.Keys(counts))
	var out []int
	for i, e := range epochs {
		if i > 0 && i < len(epochs)-1 {
			out = append(out, counts[e])
		}
	}
	return out
}

// assertSegmented is the rule of a segmented output's capture, which
// shares neither a start nor an end with the tap: (a) no conform violation
// over the poll (segment continuity, durations, a discontinuity at every
// epoch change and nowhere else); (b) inside every capture epoch, every
// DTS step of a track is a step the tap has for that kind, so no frame is
// missing; (c) every capture epoch that is neither its first nor its last
// holds exactly the frames of a whole tap epoch, and there is at least one
// such epoch. A frame lost in the first or the last capture epoch is
// caught as a step, not by a count.
//
// Capture video track i is compared with hubs[i] (a ladder's rendition i),
// every audio track with hubs[0], whose audio every rendition shares.
func assertSegmented(t *testing.T, c conform.Capture, hubs [][]media.Frame) {
	t.Helper()
	assert.Empty(t, c.Violations, "(a) no violation over the poll")
	cv, ca := byTrack(c.Frames)
	require.Len(t, cv, len(hubs), "video tracks in the capture")
	require.NotEmpty(t, ca, "audio tracks in the capture")
	check := func(what string, got, tapped []media.Frame) {
		t.Helper()
		tapCounts, tapSteps := srvSteps(tapped)
		whole := srvInner(tapCounts)
		require.NotEmpty(t, whole, "%s: the tap has a whole epoch", what)
		require.NotEmpty(t, tapSteps, "%s: the tap has DTS steps", what)
		counts, steps := srvSteps(got)
		for step, n := range steps {
			assert.Contains(t, tapSteps, step, "(b) %s: %d DTS steps of %d ticks inside an epoch; the tap's steps are %v",
				what, n, step, tapSteps)
		}
		inner := srvInner(counts)
		require.NotEmpty(t, inner, "(c) %s: the capture holds a whole epoch; per epoch %v", what, counts)
		for _, n := range inner {
			assert.Contains(t, whole, n, "(c) %s: a whole capture epoch holds %d frames; the tap's whole epochs hold %v; per capture epoch %v",
				what, n, whole, counts)
		}
		t.Logf("%s: capture epochs %v, steps %v; the tap's whole epochs %v, steps %v", what, counts, steps, whole, tapSteps)
	}
	for i, tr := range sortedKeys(cv) {
		hv, _ := byKind(hubs[i], media.KindVideo)
		check(fmt.Sprintf("video track %d", tr), cv[tr], hv)
	}
	ha, _ := byKind(hubs[0], media.KindAudio)
	for _, tr := range sortedKeys(ca) {
		check(fmt.Sprintf("audio track %d", tr), ca[tr], ha)
	}
}

// replaceOnce replaces the one occurrence of old in text.
func replaceOnce(t *testing.T, text, old, new string) string {
	t.Helper()
	require.Equal(t, 1, strings.Count(text, old), "%q occurs once", old)
	return strings.Replace(text, old, new, 1)
}

const (
	// srvPasses is how many times an fxClip repeats h264_aac.ts: 120 s,
	// longer than any scenario.
	srvPasses = 20
	// srvHold is how long an epoch count is watched after it was reached,
	// to see that it stays.
	srvHold = 3 * time.Second
)

// serverWithTranscoder starts a server with the transcoder bin, an assets
// directory next to its config file when assets is set, and opt.
func serverWithTranscoder(t *testing.T, bin string, assets bool, opt server.Options) (m *harness, assetsDir string) {
	t.Helper()
	dir := t.TempDir()
	text := serverConfig("", bin)
	if assets {
		assetsDir = filepath.Join(dir, "assets")
		require.NoError(t, os.Mkdir(assetsDir, 0o700))
		const before = "  log: {level: info, format: json}\n"
		require.Contains(t, text, before)
		text = strings.Replace(text, before, "  assets_dir: \""+assetsDir+"\"\n"+before, 1)
	}
	path := filepath.Join(dir, "openstreamer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return startServerWith(t, path, opt), assetsDir
}

// srvFrames are the frames a tap has recorded so far.
func srvFrames(r *hubRecorder) []media.Frame {
	r.mu.Lock()
	defer r.mu.Unlock()
	return stepFrames(r.steps)
}

// srvEpochs are the epochs of the frames a tap has recorded so far, in
// the order they came.
func srvEpochs(r *hubRecorder) []uint32 {
	return epochs(srvFrames(r))
}

// epochsStay requires that the tap holds frames of exactly n epochs
// within d, and still exactly n after srvHold more.
func epochsStay(t *testing.T, r *hubRecorder, n int, d time.Duration, what string) {
	t.Helper()
	var got []uint32
	pollUntil(t, d, func() bool {
		got = srvEpochs(r)
		return len(got) >= n
	}, "%s: frames of %d epochs; the tap has %v", what, n, &got)
	require.Len(t, srvEpochs(r), n, "%s: epochs", what)
	time.Sleep(srvHold)
	require.Len(t, srvEpochs(r), n, "%s: epochs, %v later", what, srvHold)
}

// putApplied is a stream PUT that must answer 200 and the given applied.
// Unlike putStream, it requires that answer: anything else stops the test.
func putApplied(t *testing.T, m *harness, sp spec.Stream, applied string) {
	t.Helper()
	code, got := m.put(t, sp)
	require.Equal(t, http.StatusOK, code, "PUT %s", sp.Name)
	require.Equal(t, applied, got, "PUT %s: applied", sp.Name)
}

// srvEnded are the openstreamer_output_sessions_ended_total series that
// are not zero, by their labels.
func srvEnded(t *testing.T, m *harness) map[string]float64 {
	t.Helper()
	out := map[string]float64{}
	for _, s := range m.scrape(t) {
		if s.Name != "openstreamer_output_sessions_ended_total" || s.Value == 0 {
			continue
		}
		var key []string
		for _, k := range slices.Sorted(maps.Keys(s.Labels)) {
			key = append(key, k+"="+s.Labels[k])
		}
		out[strings.Join(key, ",")] = s.Value
	}
	return out
}

// srvPlaylist polls a media playlist every 200 ms, from its start to end.
type srvPlaylist struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu    sync.Mutex
	polls int
	errs  []string
	msn   []uint64        // the media sequence of every poll
	discs map[uint64]bool // the media sequence numbers of the segments that carry EXT-X-DISCONTINUITY
	gone  uint64          // the last EXT-X-DISCONTINUITY-SEQUENCE: the discontinuities that left the window
}

func watchPlaylist(u string) *srvPlaylist {
	ctx, cancel := context.WithCancel(context.Background())
	w := &srvPlaylist{cancel: cancel, done: make(chan struct{}), discs: map[uint64]bool{}}
	go func() {
		defer close(w.done)
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			w.poll(ctx, u)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return w
}

func (w *srvPlaylist) poll(ctx context.Context, u string) {
	pl, err := readPlaylist(ctx, u)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			w.errs = append(w.errs, err.Error())
		}
		return
	}
	w.polls++
	w.msn = append(w.msn, pl.MediaSequence)
	w.gone = pl.DiscontinuitySequence
	for i, s := range pl.Segments {
		if s.Discontinuity {
			w.discs[pl.MediaSequence+uint64(i)] = true //nolint:gosec // an index
		}
	}
}

// readPlaylist fetches and parses a media playlist.
func readPlaylist(ctx context.Context, u string) (hls.MediaPlaylist, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return hls.MediaPlaylist{}, err
	}
	res, err := apiClient.Do(req)
	if err != nil {
		return hls.MediaPlaylist{}, err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return hls.MediaPlaylist{}, err
	}
	if res.StatusCode != http.StatusOK {
		return hls.MediaPlaylist{}, fmt.Errorf("GET %s: status %d", u, res.StatusCode)
	}
	return hls.ParseMedia(body)
}

// slid reports whether the window has slid since the first poll: the media
// sequence of the last poll is beyond the first one's.
func (w *srvPlaylist) slid() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.msn) > 0 && w.msn[len(w.msn)-1] > w.msn[0]
}

// end stops the polling.
func (w *srvPlaylist) end() {
	w.cancel()
	<-w.done
}

// check requires that every poll answered, that the media sequence went on
// and never back, and that the polls saw n discontinuities in all, none of
// which left the window unseen.
func (w *srvPlaylist) check(t *testing.T, n int) {
	t.Helper()
	assert.Empty(t, w.errs, "polls that failed, beside %d that answered", w.polls)
	require.Greater(t, w.polls, 10, "polls")
	for i := 1; i < len(w.msn); i++ {
		require.GreaterOrEqual(t, w.msn[i], w.msn[i-1], "the media sequence at poll %d", i)
	}
	assert.Greater(t, w.msn[len(w.msn)-1], w.msn[0], "the media sequence went on")
	assert.Len(t, w.discs, n, "the segments with EXT-X-DISCONTINUITY that the polls saw: %v", slices.Sorted(maps.Keys(w.discs)))
	assert.LessOrEqual(t, w.gone, uint64(n), "EXT-X-DISCONTINUITY-SEQUENCE at the last poll") //nolint:gosec // a small count
}

// srvLadder is cam reading input through a ladder of x264 rungs of the
// given heights, labelled by them, with the audio copied and HTTP-TS on.
func srvLadder(input string, heights ...int) spec.Stream {
	sp := spec.Stream{
		Name:      "cam",
		Inputs:    []spec.Input{{URL: input}},
		Transcode: &spec.Transcode{Audio: &spec.Audio{Copy: true}},
		Outputs:   &spec.Outputs{HTTPTS: true},
	}
	for _, h := range heights {
		sp.Transcode.Renditions = append(sp.Transcode.Renditions,
			spec.Rendition{Label: fmt.Sprint(h), Height: h, BitrateKbps: 2 * h, Encoder: "x264"})
	}
	return sp
}

// srvAsset is an asset request as the editor, or as who m is.
func srvAsset(t *testing.T, m *harness, method, name string, body []byte) apiResp {
	t.Helper()
	var hdr []string
	if method == http.MethodPut {
		hdr = []string{"Content-Type", "application/octet-stream"}
	}
	return m.do(t, method, "/api/v1/assets/"+name, body, hdr...)
}

// srvError decodes an error document.
func srvError(t *testing.T, r apiResp) (code string, errs []string) {
	t.Helper()
	var doc struct {
		Error struct {
			Code   string   `json:"code"`
			Errors []string `json:"errors"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(r.body, &doc), "%s", e2eShow(r.body))
	return doc.Error.Code, doc.Error.Errors
}

const (
	// srvPoll is how often the scenarios' servers look at the certificate
	// files.
	srvPoll = 100 * time.Millisecond
	// srvHub is how long a stream that pulls or takes a push over TLS has
	// to get video and audio.
	srvHub = 15 * time.Second
)

// tlsHarness is a running server with TLS on, and what a client needs to verify
// it.
type tlsHarness struct {
	*harness
	ca        *tlstest.CA
	caDir     string // holds only caFile: a trust directory
	caFile    string // the CA as PEM, for a peer's -ca_file
	cert, key string // the pair the server serves
	// client trusts only the CA and has no timeout (a session reader's);
	// api is the same with the API requests' timeout.
	client, api *http.Client
}

// startTLSServer is serverWithStreams with server.tls (a tlstest leaf for
// 127.0.0.1 and localhost), a tls_listen beside each of the four listeners that
// can have one, an assets directory, the test CA as the roots of the streams'
// TLS clients, and a certificate poll of srvPoll.
func startTLSServer(t *testing.T, streams string) *tlsHarness {
	t.Helper()
	return tlsServerEdit(t, streams, nil)
}

// tlsServerEdit is startTLSServer with edit applied to the config text before
// it is written, when edit is not nil: a later scenario adds keys to a
// listener's line or changes the log level.
func tlsServerEdit(t *testing.T, streams string, edit func(string) string) *tlsHarness {
	t.Helper()
	dir := t.TempDir()
	sub := func(name string) string {
		d := filepath.Join(dir, name)
		require.NoError(t, os.Mkdir(d, 0o755)) //nolint:gosec // a peer in the image reads the CA's directory as another user
		return d
	}
	ca := tlstest.NewCA(t)
	m := &tlsHarness{ca: ca, caDir: sub("ca")}
	m.caFile = ca.PEMFile(t, m.caDir)
	m.cert, m.key = ca.Files(t, sub("tls"), "127.0.0.1", "localhost")

	text := serverConfig(streams, "")
	for _, l := range []string{"http", "api", "rtmp", "rtsp"} {
		text = replaceOnce(t, text, "  "+l+": {listen: \"127.0.0.1:0\"}\n",
			"  "+l+": {listen: \"127.0.0.1:0\", tls_listen: \"127.0.0.1:0\"}\n")
	}
	const before = "  log: {level: info, format: json}\n"
	text = replaceOnce(t, text, before,
		"  # The pair every TLS listener presents.\n"+
			"  tls: {cert_file: \""+m.cert+"\", key_file: \""+m.key+"\"}\n"+
			"  assets_dir: \""+sub("assets")+"\"\n"+before)
	if edit != nil {
		text = edit(text)
	}
	path := filepath.Join(dir, "openstreamer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	m.harness = startServerWith(t, path, server.Options{RootCAs: ca.Pool(), CertPoll: srvPoll})
	for what, addr := range map[string]string{
		"https": m.addrs.HTTPS, "api": m.addrs.APITLS, "rtmps": m.addrs.RTMPS, "rtsps": m.addrs.RTSPS,
	} {
		require.NotEmpty(t, addr, "the %s listener", what)
	}
	tr := &http.Transport{TLSClientConfig: ca.Client()}
	t.Cleanup(tr.CloseIdleConnections)
	m.client = &http.Client{Transport: tr}
	m.api = &http.Client{Transport: tr, Timeout: time.Minute}
	return m
}

// secure is the server's helpers over the API's TLS listener.
func (m *tlsHarness) secure() *harness {
	c := *m.harness
	c.base, c.hc = "https://"+m.addrs.APITLS, m.api
	return &c
}

// tlsLive is live over the HTTPS listener.
func (m *tlsHarness) tlsLive(served string) string {
	return "https://" + m.addrs.HTTPS + "/live/" + served + "/"
}

// tlsURL is harness.url over the TLS listeners; SRT has none.
func (m *tlsHarness) tlsURL(out stream.Output, served string) string {
	switch out {
	case stream.OutHLS:
		return m.tlsLive(served) + "hls/index.m3u8"
	case stream.OutDASH:
		return m.tlsLive(served) + "cmaf/index.mpd"
	case stream.OutHTTPTS:
		return m.tlsLive(served) + "stream.ts"
	case stream.OutRTMP:
		return "rtmps://" + m.addrs.RTMPS + "/live/" + served
	case stream.OutRTSP:
		return "rtsps://" + m.addrs.RTSPS + "/live/" + served
	case stream.OutSRT:
		return ""
	default:
		return ""
	}
}

// hub waits until a stream that is fed over TLS runs with a video and an
// audio track, within srvHub of since.
func (m *tlsHarness) hub(t *testing.T, name string, since time.Time) {
	t.Helper()
	var st stream.Status
	pollUntil(t, max(time.Until(since.Add(srvHub)), 0), func() bool {
		st = m.status(t, name)
		return st.State == "running" && len(st.Tracks) == 2
	}, "%s gets video and audio within %v: %+v", name, srvHub, &st)
	t.Logf("%s: video and audio %v after its source was there", name, time.Since(since).Round(time.Millisecond))
}

// readPlayTLS is readPlay of an rtmps:// URL with the client config c.
func readPlayTLS(u string, c *tls.Config) <-chan capResult {
	ch := make(chan capResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), runLimit)
		defer cancel()
		got, err := conform.ReadRTMP(ctx, u, conform.ReadOptions{Timeout: rtmpOutRead, TLS: c})
		ch <- capResult{got, err}
	}()
	return ch
}

// readRTSPTLS is readRTSP of an rtsps:// URL with the client config c.
func readRTSPTLS(u string, c *tls.Config) <-chan capResult {
	ch := make(chan capResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), runLimit)
		defer cancel()
		got, err := conform.ReadRTSP(ctx, u, conform.ReadOptions{Timeout: rtspOutRead, TLS: c})
		ch <- capResult{got, err}
	}()
	return ch
}

// probeAV requires that a probe found one H.264 video stream and one AAC
// audio stream. ffmpeg's FLV demuxer shows an onMetaData that is not at
// timestamp 0 as a text stream of its own (see TestAPIPeers): that one
// stream, on an RTMP URL, is left out.
func probeAV(t *testing.T, what, u string, streams []string, err error) {
	t.Helper()
	if !assert.NoError(t, err, "%s: %s", what, u) {
		return
	}
	got := streams
	if strings.HasPrefix(u, "rtmp") {
		got = slices.DeleteFunc(slices.Clone(streams), func(s string) bool { return s == "subtitle:text" })
	}
	assert.ElementsMatch(t, []string{"video:h264", "audio:aac"}, got, "%s: %s: streams %v", what, u, streams)
}

// srvDial is a TLS connection to addr, its handshake done, within readLimit.
func srvDial(t *testing.T, addr string, c *tls.Config) (*tls.Conn, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), readLimit)
	defer cancel()
	conn, err := (&tls.Dialer{Config: c}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller reports it
	}
	return conn.(*tls.Conn), nil
}

// serves reports whether a new handshake with each of the four TLS
// listeners is presented the certificate of serial.
func (m *tlsHarness) serves(t *testing.T, serial *big.Int) bool {
	t.Helper()
	all := true
	for what, addr := range map[string]string{
		"https": m.addrs.HTTPS, "api": m.addrs.APITLS, "rtmps": m.addrs.RTMPS, "rtsps": m.addrs.RTSPS,
	} {
		conn, err := srvDial(t, addr, m.ca.Client())
		require.NoError(t, err, what)
		got := conn.ConnectionState().PeerCertificates[0].SerialNumber
		_ = conn.Close()
		all = all && got.Cmp(serial) == 0
	}
	return all
}

// slowPut uploads an asset over the API's TLS listener as the editor,
// writing the body chunk bytes at a time with a pause after each, on a
// connection of its own.
func (m *tlsHarness) slowPut(t *testing.T, name string, body []byte, chunk int, pause time.Duration) apiResp {
	t.Helper()
	conn, err := srvDial(t, m.addrs.APITLS, m.ca.Client())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.NoError(t, conn.SetDeadline(time.Now().Add(time.Minute)))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "https://"+m.addrs.APITLS+"/api/v1/assets/"+name, nil)
	require.NoError(t, err)
	req.SetBasicAuth(editorUser, editorPW)
	head := "PUT " + req.URL.Path + " HTTP/1.1\r\nHost: " + m.addrs.APITLS + "\r\nAuthorization: " + req.Header.Get("Authorization") +
		"\r\nX-Requested-By: e2e\r\nContent-Type: application/octet-stream\r\nContent-Length: " + strconv.Itoa(len(body)) +
		"\r\nConnection: close\r\n\r\n"
	_, err = conn.Write([]byte(head))
	require.NoError(t, err)
	for i := 0; i < len(body); i += chunk {
		_, err = conn.Write(body[i:min(i+chunk, len(body))])
		require.NoError(t, err)
		time.Sleep(pause)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	var b bytes.Buffer
	_, err = b.ReadFrom(res.Body)
	require.NoError(t, err)
	return apiResp{code: res.StatusCode, body: b.Bytes(), header: res.Header}
}

const (
	// srtPassphrase is the SRT passphrase of the scenarios' locked streams, and
	// newPass the one TestSRTOutputPassphraseFFmpeg changes it to.
	srtPassphrase = "outpass-0123456789"
	// wrongPassphrase is a passphrase no stream has.
	wrongPassphrase = "wrongpass-0123456789"
)

// maskText is what a 422 says of a mask that could not be resolved
// (spec.MaskRefusal).
const maskText = "holds the redaction mask"

// debugServer is serverWithStreams without streams, logging at debug level:
// a leak scan must read every line the server can write.
func debugServer(t *testing.T) *harness {
	t.Helper()
	text := serverConfig("", "")
	require.Contains(t, text, "log: {level: info,")
	path := filepath.Join(t.TempDir(), "openstreamer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(strings.Replace(text, "log: {level: info,", "log: {level: debug,", 1)), 0o600))
	return startServer(t, path)
}

// putStream writes sp over the API and returns the whole answer.
// Unlike putApplied, it asserts nothing: the caller judges the code and body.
func (m *harness) putStream(t *testing.T, sp spec.Stream) apiResp {
	t.Helper()
	body, err := json.Marshal(sp)
	require.NoError(t, err)
	return m.do(t, http.MethodPut, "/api/v1/streams/"+sp.Name, body, "Content-Type", "application/json")
}

// testBudget fails the test when it took longer than d.
func testBudget(t *testing.T, start time.Time, d time.Duration) {
	t.Helper()
	took := time.Since(start)
	t.Logf("wall time %v of a %v budget", took.Round(time.Millisecond), d)
	assert.LessOrEqual(t, took, d, "the scenario's budget")
}

// srvProgress is the last value of key in ffmpeg's -progress output, and
// whether there was one.
func srvProgress(out, key string) (int64, bool) {
	var n int64
	ok := false
	for line := range strings.Lines(out) {
		if v, found := strings.CutPrefix(strings.TrimSpace(line), key+"="); found {
			if k, err := strconv.ParseInt(v, 10, 64); err == nil {
				n, ok = k, true
			}
		}
	}
	return n, ok
}

// srvLine is the first line of a log that holds one of marks, scrubbed
// (e2eScrub).
func srvLine(log string, marks ...string) string {
	for line := range strings.Lines(log) {
		if slices.ContainsFunc(marks, func(m string) bool { return strings.Contains(line, m) }) {
			return e2eScrub(strings.TrimSpace(line))
		}
	}
	return ""
}

// srvLast is the last n lines of a log, scrubbed (e2eScrub): a peer
// logs its URL, with the token or passphrase it holds.
func srvLast(log string, n int) string {
	lines := strings.Split(strings.TrimSpace(log), "\n")
	return e2eScrub(strings.Join(lines[max(0, len(lines)-n):], " | "))
}

// srvRejected is the SRT output's refusals of a reason.
func (m *harness) srvRejected(t *testing.T, reason string) float64 {
	t.Helper()
	return m.metric(t, "openstreamer_output_rejected_total", "output", "srt", "reason", reason)
}

// createStream is a stream PUT that must create the stream.
func (m *harness) createStream(t *testing.T, sp spec.Stream) {
	t.Helper()
	code, applied := m.put(t, sp)
	require.Equal(t, http.StatusCreated, code, "PUT %s", sp.Name)
	require.Equal(t, "created", applied, "PUT %s: applied", sp.Name)
}

// srtpLine is the rtsp line of the scenarios' servers with SRTP on:
// both listeners, SRTP for the TLS one and the one UDP pair (R-P6).
const srtpLine = "  rtsp: {listen: \"127.0.0.1:0\", tls_listen: \"127.0.0.1:0\", srtp: true, udp: true}\n"

// srvRun is one ffmpeg or ffprobe run that has ended.
type srvRun struct {
	stdout, stderr string
	err            error
	killed         bool // the deadline ended it
	took           time.Duration
}

// execFor is srtpExec with the deadline d.
func execFor(t *testing.T, d time.Duration, bin string, args ...string) srvRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	cmd := testpeer.Host(bin).Command(ctx, t, testpeer.Run{}, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	start := time.Now()
	err := cmd.Run()
	return srvRun{out.String(), errb.String(), err, ctx.Err() != nil, time.Since(start)}
}

// srvConform requires that conform reads 4 s of the HLS-TS playlist of
// each named stream without a violation, the reads at the same time.
func srvConform(t *testing.T, m *tlsHarness, names ...string) {
	t.Helper()
	chans := make([]<-chan srvSeg, len(names))
	for i, name := range names {
		m.listed(t, name, 2)
		chans[i] = m.readSegmented(pathHLSTS, name, 4*time.Second)
	}
	for i, name := range names {
		select {
		case s := <-chans[i]:
			avEpochs(t, "conform of "+name+"'s HLS", s.c, s.err)
			t.Logf("conform of %s's HLS: %s", name, kindCounts(s.c.Frames))
		case <-time.After(runLimit):
			require.Fail(t, "conform did not return", name)
		}
	}
}

// sendLoop sends data to a local UDP port again and again, seven TS
// packets per datagram, each pass paced in real time by its PCRs (as sendTS
// paces) and followed by a 50 ms pause, until the returned stop is called or
// the test ends. A refused write is ignored: an input that fails, or one an
// edit reopens, closes its socket, and a write to a closed port is refused
// (sendTS fails the test on one). The input's next socket gets the next
// datagrams.
func sendLoop(t *testing.T, port int, data []byte) (stop func()) {
	t.Helper()
	conn, err := new(net.Dialer).DialContext(t.Context(), "udp", "127.0.0.1:"+strconv.Itoa(port))
	require.NoError(t, err)
	quit, done := make(chan struct{}), make(chan struct{})
	wait := func(d time.Duration) bool {
		if d <= 0 {
			return true
		}
		tm := time.NewTimer(d)
		defer tm.Stop()
		select {
		case <-quit:
			return false
		case <-t.Context().Done():
			return false
		case <-tm.C:
			return true
		}
	}
	go func() {
		defer close(done)
		const datagram = 7 * mpegts.PacketSize
		for {
			start := time.Now()
			first, reached := int64(-1), int64(0)
			for off := 0; off < len(data); off += datagram {
				chunk := data[off:min(off+datagram, len(data))]
				for p := 0; p+mpegts.PacketSize <= len(chunk); p += mpegts.PacketSize {
					if pcr, ok := pcrOf(chunk[p : p+mpegts.PacketSize]); ok {
						if first < 0 {
							first = pcr
						}
						reached = max(reached, pcr-first)
					}
				}
				if !wait(time.Until(start.Add(media.ToDuration(reached)))) {
					return
				}
				_, _ = conn.Write(chunk) // refused while the input's socket is closed
			}
			if !wait(50 * time.Millisecond) {
				return
			}
		}
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			close(quit)
			<-done
			_ = conn.Close()
		})
	}
	t.Cleanup(stop)
	return stop
}

// srvStamp is t in UTC with milliseconds, for a log line.
func srvStamp(t time.Time) string { return t.UTC().Format("15:04:05.000") }

// apList is GET /api/v1/streams.
type apList struct {
	Streams []json.RawMessage    `json:"streams"`
	Runtime []stream.RuntimeInfo `json:"runtime"`
}

// runtimeNames are the names of the runtime list.
func (l apList) runtimeNames() []string {
	out := make([]string, 0, len(l.Runtime))
	for _, r := range l.Runtime {
		out = append(out, r.Name)
	}
	return out
}
