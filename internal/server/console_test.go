package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/console"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/eventfeed"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
)

// consoleCSP is R-CN19's Content-Security-Policy, as the console sends it.
const consoleCSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' blob: data:; media-src 'self' blob: http: https:; connect-src 'self' http: https:; " +
	"worker-src 'self' blob:; font-src 'self'; manifest-src 'self'; base-uri 'none'; " +
	"form-action 'none'; frame-ancestors 'none'"

// raw sends one request to the API listener with noRedirect, as user ("ops",
// "eye" or ""), with the header pairs hdr.
func (s *testServer) raw(method, path, user string, hdr ...string) response {
	s.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, "http://"+s.Addrs().API+path, nil)
	require.NoError(s.t, err)
	switch user {
	case "ops":
		req.SetBasicAuth("ops", editorPW)
	case "eye":
		req.SetBasicAuth("eye", viewerPW)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := noRedirect.Do(req)
	require.NoError(s.t, err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	require.NoError(s.t, err)
	return response{code: res.StatusCode, body: string(b), header: res.Header}
}

// requestSeries is the sum of openstreamer_api_requests_total, and whether
// any of its series has a route label naming the console.
func (s *testServer) requestSeries() (float64, bool) {
	s.t.Helper()
	res := s.do(http.MethodGet, "/metrics", "ops", "")
	require.Equal(s.t, http.StatusOK, res.code)
	samples, err := metricstest.Parse(strings.NewReader(res.body))
	require.NoError(s.t, err)
	var sum float64
	console := false
	for _, sm := range samples {
		if sm.Name != "openstreamer_api_requests_total" {
			continue
		}
		sum += sm.Value
		if r := sm.Labels["route"]; strings.Contains(r, "console") || r == "/" {
			console = true
		}
	}
	return sum, console
}

func TestServerConsoleServed(t *testing.T) {
	s := testConfig(t, nil)
	lock, err := console.ReadLock()
	require.NoError(t, err)

	version := s.do(http.MethodGet, "/api/v1/version", "eye", "")
	require.Equal(t, http.StatusOK, version.code, version.body)
	before, _ := s.requestSeries()

	res := s.raw(http.MethodGet, "/", "")
	assert.Equal(t, http.StatusFound, res.code)
	assert.Equal(t, "/console/", res.header.Get("Location"))
	res = s.raw(http.MethodGet, "/console", "")
	assert.Equal(t, http.StatusMovedPermanently, res.code)
	assert.Equal(t, "/console/", res.header.Get("Location"))

	res = s.raw(http.MethodGet, "/console/", "")
	require.Equal(t, http.StatusOK, res.code)
	assert.Equal(t, consoleCSP, res.header.Get("Content-Security-Policy"))
	assert.Equal(t, "DENY", res.header.Get("X-Frame-Options"))
	assert.Equal(t, "text/html; charset=utf-8", res.header.Get("Content-Type"))
	site, err := console.Site().Open("index.html")
	require.NoError(t, err)
	index, err := io.ReadAll(site)
	require.NoError(t, err)
	require.NoError(t, site.Close())
	assert.Equal(t, string(index), res.body)

	res = s.raw(http.MethodGet, "/console/config.json", "")
	require.Equal(t, http.StatusOK, res.code)
	assert.JSONEq(t, `{"mode":"embedded","version":"`+lock.Version+`"}`, res.body)
	assert.Equal(t, "no-cache", res.header.Get("Cache-Control"))

	// Same origin, no credentials needed; a dot path and a missing file
	// are 404s, a write is a 405, and a ".." never reaches the API.
	for _, p := range []string{"/console/.gitkeep", "/console/.vite/manifest.json", "/console/nope.js", "/console/../api/v1/config"} {
		assert.Equal(t, http.StatusNotFound, s.raw(http.MethodGet, p, "ops").code, p)
	}
	res = s.raw(http.MethodPost, "/console/", "ops")
	assert.Equal(t, http.StatusMethodNotAllowed, res.code)
	assert.Equal(t, "GET, HEAD", res.header.Get("Allow"))

	// The API is as it was: no console header, the same version document.
	again := s.do(http.MethodGet, "/api/v1/version", "eye", "")
	assert.Equal(t, version.body, again.body)
	assert.Empty(t, again.header.Get("Content-Security-Policy"))
	// The console is not counted by the API, not even as unmatched: the
	// sum moved only by the scrape before it and the version read.
	after, named := s.requestSeries()
	assert.False(t, named, "a request series names the console")
	assert.InDelta(t, before+2, after, 0, "the console's requests are not the API's")

	// The console is never on the media listener.
	for _, p := range []string{"/", "/console", "/console/", "/console/config.json", "/console/index.html"} {
		assert.Equal(t, http.StatusNotFound, s.mediaGet(p), "the media listener: %s", p)
	}
	assert.NotContains(t, s.logs.String(), "/console", "the console logs nothing")
}

func TestServerConsoleSite(t *testing.T) {
	site := fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><title>test</title>")},
		"assets/app.js": {Data: []byte("export {}")},
	}
	s := testConfig(t, func(su *setup) { su.Opt.ConsoleSite = site })
	res := s.raw(http.MethodGet, "/console/", "")
	require.Equal(t, http.StatusOK, res.code)
	assert.Equal(t, "<!doctype html><title>test</title>", res.body)
	res = s.raw(http.MethodGet, "/console/assets/app.js", "")
	require.Equal(t, http.StatusOK, res.code)
	assert.Equal(t, "public, max-age=31536000, immutable", res.header.Get("Cache-Control"))
}

// apiSwitch is one of the API listener's two switches, server.api.console
// and server.api.docs (R-DC12), as the bodies both keys' tests share take
// it: switchOff, switchOn, switchOffTLS and switchReload.
type apiSwitch struct {
	key    string   // the key's name under server.api
	paths  []string // the switch's paths: each answers as an unknown path when the key is false
	served string   // the one of paths that is a 200 when the key is on
	dots   string   // a ".." path under the switch's prefix that names an API route
}

// consoleOffPaths are the console's paths, each of which answers as an
// unknown path does when server.api.console is false.
var consoleOffPaths = []string{"/", "/console", "/console/", "/console/assets/x", "/console/config.json", "/console/index.html", "/console/nope.js"}

// consoleSwitch is server.api.console.
var consoleSwitch = apiSwitch{key: "console", paths: consoleOffPaths, served: "/console/", dots: "/console/../api/v1/config"}

// switchYAML is the server section of the tests with the key of server.api
// written as v.
func switchYAML(key, v string) string {
	return strings.Replace(baseText(), `api: {listen: "127.0.0.1:0"}`, `api: {listen: "127.0.0.1:0", `+key+`: `+v+`}`, 1)
}

// unknownAnswer is res as an unknown path's answer is compared: without
// Date.
func unknownAnswer(res response) response {
	res.header = res.header.Clone()
	res.header.Del("Date")
	return res
}

// switchOff: with the key false, every path of the switch answers on the
// API listener as a path no route has, byte for byte, for every method and
// with or without credentials; none redirects, none of the handler's
// headers is sent, a ".." path under the prefix is the API's, and the API
// is as it was. mutate changes both servers' setups, before the key is
// written. It returns the server with the key false and one with the key
// absent, for what only one of the switches asserts.
func switchOff(t *testing.T, sw apiSwitch, mutate func(*setup)) (off, on *testServer) {
	t.Helper()
	change := func(su *setup) {
		if mutate != nil {
			mutate(su)
		}
	}
	s := testConfig(t, func(su *setup) {
		change(su)
		su.Text = switchYAML(sw.key, "false")
	})
	on = testConfig(t, change)
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodOptions} {
		for _, user := range []string{"", "ops"} {
			want := unknownAnswer(s.raw(method, "/nope", user))
			// The unknown path's answer is the one a server with the
			// switch on has.
			require.Equal(t, want, unknownAnswer(on.raw(method, "/nope", user)), "%s as %q", method, user)
			for _, p := range sw.paths {
				got := unknownAnswer(s.raw(method, p, user))
				assert.Equal(t, want, got, "%s %s as %q", method, p, user)
				assert.Empty(t, got.header.Get("Location"), "%s %s", method, p)
				assert.Empty(t, got.header.Get("Content-Security-Policy"), "%s %s", method, p)
				assert.Empty(t, got.header.Get("X-Frame-Options"), "%s %s", method, p)
			}
		}
	}
	assert.Equal(t, http.StatusNotFound, s.raw(http.MethodGet, sw.served, "").code)
	assert.Equal(t, http.StatusOK, on.raw(http.MethodGet, sw.served, "").code, "the default is on")
	// A ".." under the prefix is no longer the handler's to refuse: it is
	// the API's, which answers it as any other dot path, through its
	// wrapper (a 401 without credentials, its cleaning redirect with).
	for _, user := range []string{"", "ops"} {
		want := unknownAnswer(s.raw(http.MethodGet, "/x/../api/v1/config", user))
		assert.Equal(t, want, unknownAnswer(s.raw(http.MethodGet, sw.dots, user)), user)
	}
	assert.Equal(t, http.StatusUnauthorized, s.raw(http.MethodGet, sw.dots, "").code)

	// The API is as it was.
	me := s.do(http.MethodGet, "/api/v1/me", "ops", "")
	require.Equal(t, http.StatusOK, me.code, me.body)
	assert.Contains(t, me.body, `"name":"ops"`)
	for _, p := range []string{"/healthz", "/api/v1/version", "/api/v1/status", "/metrics"} {
		assert.Equal(t, http.StatusOK, s.do(http.MethodGet, p, "ops", "").code, p)
	}
	s.openFeed("eye", "").close()
	return s, on
}

// switchOn: the key true is the default, written out: the answers of the
// switch's paths are the same bytes as with the key absent.
func switchOn(t *testing.T, sw apiSwitch, mutate func(*setup)) {
	t.Helper()
	change := func(su *setup) {
		if mutate != nil {
			mutate(su)
		}
	}
	read := func(s *testServer) []response {
		out := make([]response, 0, len(sw.paths)+1)
		for _, p := range append(slices.Clone(sw.paths), "/nope") {
			out = append(out, unknownAnswer(s.raw(http.MethodGet, p, "")))
		}
		return out
	}
	absent := testConfig(t, change)
	want := read(absent)
	assert.Equal(t, http.StatusOK, want[slices.Index(sw.paths, sw.served)].code, "%s is served", sw.served)
	assert.Equal(t, want, read(testConfig(t, func(su *setup) {
		change(su)
		su.Text = switchYAML(sw.key, "true")
	})))
}

// switchOffTLS: the key false turns the switch's paths off on the API's
// TLS listener too. mutate changes the server's options.
func switchOffTLS(t *testing.T, sw apiSwitch, mutate func(*Options)) {
	t.Helper()
	ca, cert, key := tlsPair(t)
	sec := strings.Replace(tlsServerYAML(cert, key), `tls_listen: "127.0.0.1:0"}`+"\n  rtmp", `tls_listen: "127.0.0.1:0", `+sw.key+`: false}`+"\n  rtmp", 1)
	require.Contains(t, sec, sw.key+": false")
	s := tlsStartPath(t, writeConfig(t, tlsText(sec)), ca, mutate)
	c := httpsClient(t, ca)
	get := func(path string) response {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://"+s.Addrs().APITLS+path, nil)
		require.NoError(t, err)
		c := *c
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		res, err := c.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		return unknownAnswer(response{code: res.StatusCode, body: string(b), header: res.Header})
	}
	want := get("/nope")
	require.Equal(t, http.StatusNotFound, want.code)
	for _, p := range sw.paths {
		assert.Equal(t, want, get(p), p)
	}
	assert.Equal(t, http.StatusOK, getStatus(t, c, "https://"+s.Addrs().APITLS+"/api/v1/me", true).StatusCode)
}

// switchReload: the key is a server key, as server.api.cors is: a change
// is restart_required, and the running listener keeps what the process
// started with. true written out where it was absent is no change; a value
// that is no bool is a 400, as any bool key's. mutate changes both
// servers' setups, before the key is written.
func switchReload(t *testing.T, sw apiSwitch, mutate func(*setup)) {
	t.Helper()
	change := func(su *setup) {
		if mutate != nil {
			mutate(su)
		}
	}
	name := "server.api." + sw.key
	s := testConfig(t, change)
	same := strings.Replace(s.fileText(), `api: {listen: "127.0.0.1:0"}`, `api: {listen: "127.0.0.1:0", `+sw.key+`: true}`, 1)
	put := s.putConfig(same)
	require.Equal(t, http.StatusOK, put.code, put.body)
	assert.NotContains(t, decodeApply(t, put).RestartRequired, name)

	put = s.putConfig(strings.Replace(s.fileText(), sw.key+": true", sw.key+": false", 1))
	require.Equal(t, http.StatusOK, put.code, put.body)
	assert.Contains(t, decodeApply(t, put).RestartRequired, name)
	assert.Contains(t, s.status().RestartRequired, name)
	assert.Equal(t, http.StatusOK, s.raw(http.MethodGet, sw.served, "").code, "still on until the restart")

	bad := s.putConfig(strings.Replace(s.fileText(), sw.key+": false", sw.key+": maybe", 1))
	assert.Equal(t, http.StatusBadRequest, bad.code, bad.body)
	assert.Contains(t, bad.body, `"code":"bad_request"`)
	assert.Contains(t, bad.body, "cannot unmarshal !!str `…` into bool")
	assert.NotContains(t, bad.body, "maybe")

	off := testConfig(t, func(su *setup) {
		change(su)
		su.Text = switchYAML(sw.key, "false")
	})
	put = off.putConfig(strings.Replace(off.fileText(), ", "+sw.key+": false", "", 1))
	require.Equal(t, http.StatusOK, put.code, put.body)
	assert.Contains(t, decodeApply(t, put).RestartRequired, name)
	assert.Equal(t, http.StatusNotFound, off.raw(http.MethodGet, sw.served, "").code, "still off until the restart")
}

// TestServerConsoleOff: with server.api.console false, every console path
// answers on the API listener as a path no route has, byte for byte, for
// every method and with or without credentials; "/" does not redirect, no
// console header is sent, and the API is as it was.
func TestServerConsoleOff(t *testing.T) {
	s, on := switchOff(t, consoleSwitch, nil)
	res := s.raw(http.MethodGet, "/", "")
	assert.Equal(t, http.StatusNotFound, res.code)
	assert.Equal(t, http.StatusFound, on.raw(http.MethodGet, "/", "").code, "the default is on")
}

// TestServerConsoleOn: server.api.console true is the default, written
// out: the console's answers are the same bytes as with the key absent.
func TestServerConsoleOn(t *testing.T) { switchOn(t, consoleSwitch, nil) }

// TestServerConsoleOffTLS: server.api.console false turns the console off
// on the API's TLS listener too.
func TestServerConsoleOffTLS(t *testing.T) { switchOffTLS(t, consoleSwitch, nil) }

// TestServerConsoleReload: server.api.console is a server key, as
// server.api.cors is: a change is restart_required, and the running
// listener keeps what the process started with. true written out where
// it was absent is no change; a value that is no bool is a 400, as any
// bool key's.
func TestServerConsoleReload(t *testing.T) { switchReload(t, consoleSwitch, nil) }

// spyAPI records whether a request reached it.
type spyAPI struct {
	mu   sync.Mutex
	seen []string
}

func (a *spyAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.seen = append(a.seen, r.URL.Path)
	a.mu.Unlock()
	w.WriteHeader(http.StatusTeapot)
}

func (a *spyAPI) reset() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.seen
	a.seen = nil
	return out
}

// TestAPIHandlerNoBypass proves that the console's routing never takes an
// API path: every route of the table, and every path that is not the
// console's, goes to the API's handler, whose wrapper runs CORS and auth.
func TestAPIHandlerNoBypass(t *testing.T) {
	spy := &spyAPI{}
	docs := &docsBuilder{}
	h := (&Server{docsSite: docs.site}).apiHandler(spy)
	serve := func(method, target string) int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), method, target, nil))
		return w.Code
	}
	routes := api.Routes()
	apiPaths := make([]string, 0, len(routes))
	for _, rt := range routes {
		p := strings.ReplaceAll(rt.Path, "{name}", "x")
		apiPaths = append(apiPaths, p)
		require.False(t, isConsolePath(p), "the API route %s %s is a console path", rt.Method, rt.Path)
		require.False(t, isDocsPath(p), "the API route %s %s is a docs path", rt.Method, rt.Path)
		require.Equal(t, http.StatusTeapot, serve(rt.Method, p), "%s %s", rt.Method, p)
		require.Equal(t, []string{p}, spy.reset(), "%s %s", rt.Method, p)
	}
	require.Contains(t, apiPaths, "/api/v1/events")
	// Paths that are not the console's or the docs', odd ones included, are
	// the API's: its mux answers them (a 404, or a redirect to the cleaned
	// path).
	for _, p := range []string{
		"/consolex", "/console.json", "/Console/", "//console/", "/api/v1/../console/", "/x/console/",
		"/favicon.ico", "/index.html", "/api/v1/nope", "/api/v1/streams/x/../../config",
		"/docsx", "/docs.json", "/Docs", "/Docs/", "/DOCS/", "//docs/", "/api/v1/../docs/", "/x/docs/", "/doc/", "/console.docs/",
	} {
		assert.Equal(t, http.StatusTeapot, serve(http.MethodGet, p), p)
		assert.Equal(t, []string{p}, spy.reset(), p)
	}
	// The console's paths never reach the API, a ".." under /console/
	// included: the console refuses it.
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/", http.StatusFound},
		{http.MethodHead, "/", http.StatusFound},
		{http.MethodGet, "/console", http.StatusMovedPermanently},
		{http.MethodGet, "/console/", http.StatusOK},
		{http.MethodGet, "/console/../api/v1/config", http.StatusNotFound},
		{http.MethodGet, "/console/x/../../api/v1/config", http.StatusNotFound},
		{http.MethodGet, "/console/%2e%2e/api/v1/config", http.StatusNotFound},
		{http.MethodOptions, "/console/", http.StatusMethodNotAllowed},
		{http.MethodPut, "/", http.StatusMethodNotAllowed},
		// The docs' paths never reach the API either (R-DC8), a ".." under
		// /docs/ and a path with a query included: the docs refuse them.
		{http.MethodGet, "/docs", http.StatusMovedPermanently},
		{http.MethodHead, "/docs", http.StatusMovedPermanently},
		{http.MethodGet, "/docs?x", http.StatusMovedPermanently},
		{http.MethodGet, "/docs/", http.StatusOK},
		{http.MethodGet, "/docs/?x", http.StatusOK},
		{http.MethodGet, "/docs/how-to/x", http.StatusMovedPermanently},
		{http.MethodGet, "/docs/nope", http.StatusNotFound},
		{http.MethodGet, "/docs/../api/v1/streams", http.StatusNotFound},
		{http.MethodGet, "/docs/../api/v1/config", http.StatusNotFound},
		{http.MethodGet, "/docs/x/../../api/v1/config", http.StatusNotFound},
		{http.MethodGet, "/docs/%2e%2e/api/v1/config", http.StatusNotFound},
		{http.MethodGet, "/docs/..%2fapi/v1/config", http.StatusNotFound},
		{http.MethodGet, "/docs//x", http.StatusNotFound},
		{http.MethodGet, "/docs/.hidden", http.StatusNotFound},
		{http.MethodGet, "/docs/assets/", http.StatusNotFound},
		{http.MethodPost, "/docs/", http.StatusMethodNotAllowed},
		{http.MethodPut, "/docs/../api/v1/config", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/docs/../api/v1/streams/x", http.StatusMethodNotAllowed},
		{http.MethodOptions, "/docs/", http.StatusMethodNotAllowed},
	} {
		assert.Equal(t, c.want, serve(c.method, c.path), "%s %s", c.method, c.path)
		assert.Empty(t, spy.reset(), "%s %s reached the API", c.method, c.path)
	}
	assert.EqualValues(t, 1, docs.calls.Load(), "the site is built once")
}

// TestAPIHandlerConsoleOff: with server.api.console false, every path,
// the console's included, goes to the API's handler.
func TestAPIHandlerConsoleOff(t *testing.T) {
	spy := &spyAPI{}
	off := false
	srv := &Server{}
	srv.started.API.Console = &off
	h := srv.apiHandler(spy)
	for _, p := range append(slices.Clone(consoleOffPaths), "/console/../api/v1/config", "/api/v1/me") {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, p, nil))
		assert.Equal(t, http.StatusTeapot, w.Code, p)
		assert.Equal(t, []string{p}, spy.reset(), p)
	}
}

func TestCORSOptions(t *testing.T) {
	sec := config.Server{}.Resolved()
	assert.Equal(t, api.CORS{
		Methods:   []string{"GET", "HEAD", "PUT", "DELETE", "POST"},
		Headers:   []string{"Authorization", "If-Match", "If-None-Match", "Content-Type"},
		Expose:    []string{"ETag"},
		MaxAgeSec: 600,
	}, corsOptions(sec.API.CORS))
	zero := 0
	assert.Equal(t, api.CORS{
		Origins: []string{"http://127.0.0.1:1"}, Methods: []string{"GET"}, Headers: []string{"X-A"},
		Expose: []string{"ETag", "Retry-After"}, Credentials: true, MaxAgeSec: 0,
	}, corsOptions(config.CORS{
		Origins: []string{"http://127.0.0.1:1"}, Methods: []string{"GET"}, Headers: []string{"X-A"},
		ExposeHeaders: []string{"ETag", "Retry-After"}, Credentials: true, MaxAgeSec: &zero,
	}))
}

// sseFrame is one frame of the event feed as a client reads it.
type sseFrame struct{ id, typ, data string }

// sseFeed is an open GET /api/v1/events. A goroutine reads it until the
// response ends or the test cancels it.
type sseFeed struct {
	res    *http.Response
	tr     *http.Transport
	cancel context.CancelFunc
	done   chan struct{} // closed when the read ends
	err    error         // the read's error, nil at a clean end; set before done closes

	mu     sync.Mutex
	frames []sseFrame
}

// openFeed opens GET /api/v1/events?query as user with the header pairs
// hdr, and returns once the response's header is in, which the handler
// writes and flushes once it has subscribed. It requires a 200.
func (s *testServer) openFeed(user, query string, hdr ...string) *sseFeed {
	s.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	path := "/api/v1/events"
	if query != "" {
		path += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.Addrs().API+path, nil)
	require.NoError(s.t, err)
	switch user {
	case "ops":
		req.SetBasicAuth("ops", editorPW)
	case "eye":
		req.SetBasicAuth("eye", viewerPW)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	tr := &http.Transport{}
	res, err := (&http.Client{Transport: tr}).Do(req) //nolint:bodyclose // closed by f.close, at the latest in the test's cleanup
	if err != nil {
		cancel()
		require.NoError(s.t, err)
	}
	f := &sseFeed{res: res, tr: tr, cancel: cancel, done: make(chan struct{})}
	s.t.Cleanup(f.close)
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		f.close()
		require.Equal(s.t, http.StatusOK, res.StatusCode, string(b))
	}
	go f.read()
	return f
}

// read parses the stream into frames until it ends.
func (f *sseFeed) read() {
	defer close(f.done)
	sc := bufio.NewScanner(f.res.Body)
	var cur sseFrame
	var data []string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if cur.typ != "" {
				cur.data = strings.Join(data, "\n")
				f.mu.Lock()
				f.frames = append(f.frames, cur)
				f.mu.Unlock()
			}
			cur, data = sseFrame{}, data[:0]
		case strings.HasPrefix(line, ":"):
			// A heartbeat.
		case strings.HasPrefix(line, "id: "):
			cur.id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			cur.typ = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = append(data, strings.TrimPrefix(line, "data: "))
		}
	}
	f.err = sc.Err()
}

// close ends the read and frees the connection; it is idempotent.
func (f *sseFeed) close() {
	f.cancel()
	_ = f.res.Body.Close()
	<-f.done
	f.tr.CloseIdleConnections()
}

// all returns the frames read so far.
func (f *sseFeed) all() []sseFrame {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.frames)
}

// wait waits up to within for a frame of typ, and returns it.
func (f *sseFeed) wait(t *testing.T, typ string, within time.Duration) sseFrame {
	t.Helper()
	var fr sseFrame
	require.Eventually(t, func() bool {
		i := slices.IndexFunc(f.all(), func(x sseFrame) bool { return x.typ == typ })
		if i < 0 {
			return false
		}
		fr = f.all()[i]
		return true
	}, within, 5*time.Millisecond, "no %s frame", typ)
	return fr
}

// ended waits up to within for the stream to end, and returns the read's
// error: nil when the server ended the response cleanly.
func (f *sseFeed) ended(t *testing.T, within time.Duration) error {
	t.Helper()
	select {
	case <-f.done:
		return f.err
	case <-time.After(within):
		require.Fail(t, "the feed did not end")
		return nil
	}
}

// The sentinels of TestServerEventsFeed's stream: none may be in a frame.
const (
	feedHeaderSecret = "feed-header-secret-0123"
	feedPassphrase   = "feed-srt-pass-0123"
	feedUserinfo     = "feed-userinfo-pw-0123"
)

func TestServerEventsFeed(t *testing.T) {
	r := newReceiver(t, false)
	s := testConfig(t, func(su *setup) { su.Text = baseText() + hooksYAML("", httpTarget(r.url)) })
	f := s.openFeed("eye", "")
	assert.Equal(t, "text/event-stream", f.res.Header.Get("Content-Type"))
	assert.Equal(t, "no-store", f.res.Header.Get("Cache-Control"))
	assert.InDelta(t, 1, s.metric("openstreamer_event_feed_subscribers"), 0)

	doc := `{"name":"cam","inputs":[{"url":"http://user:` + feedUserinfo + `@src.example/live/cam.ts",` +
		`"headers":{"Authorization":"Bearer ` + feedHeaderSecret + `"}}],` +
		`"outputs":{"httpts":true,"srt":true,"srt_passphrase":"` + feedPassphrase + `"}}`
	res := s.do(http.MethodPut, "/api/v1/streams/cam", "ops", doc)
	require.Equal(t, http.StatusCreated, res.code, res.body)
	created := f.wait(t, "stream.created", 2*time.Second)
	assert.NotEmpty(t, created.id)
	var body struct {
		ID     string `json:"id"`
		Type   string `json:"type"`
		Stream string `json:"stream"`
	}
	require.NoError(t, json.Unmarshal([]byte(created.data), &body), created.data)
	assert.Equal(t, created.id, body.ID)
	assert.Equal(t, "stream.created", body.Type)
	assert.Equal(t, "cam", body.Stream)
	// The webhooks still receive it, the very event the feed sent.
	hook, _ := r.wait(t, 0, "stream.created", "cam")
	assert.Equal(t, created.id, hook.ID)
	s.generation("cam")
	f.wait(t, "stream.started", waitFor)
	// input.active quotes the input's URL, redacted: without it the
	// userinfo check below would hold vacuously.
	active := f.wait(t, "input.active", waitFor)
	assert.Contains(t, active.data, "src.example", "input.active quotes the input's URL")

	// An update with new secrets, then a delete: their frames come too.
	doc = strings.ReplaceAll(doc, "0123", "4567")
	res = s.do(http.MethodPut, "/api/v1/streams/cam", "ops", doc)
	require.Equal(t, http.StatusOK, res.code, res.body)
	f.wait(t, "stream.updated", waitFor)
	res = s.do(http.MethodDelete, "/api/v1/streams/cam", "ops", "")
	require.Equal(t, http.StatusNoContent, res.code, res.body)
	f.wait(t, "stream.deleted", waitFor)

	// No frame holds a secret (P-2: the e2e route walkers skip the feed).
	frames := f.all()
	require.NotEmpty(t, frames)
	for _, fr := range frames {
		text := fr.id + "\n" + fr.typ + "\n" + fr.data
		for _, secret := range []string{
			feedHeaderSecret, feedPassphrase, feedUserinfo,
			strings.ReplaceAll(feedHeaderSecret, "0123", "4567"),
			strings.ReplaceAll(feedPassphrase, "0123", "4567"),
			strings.ReplaceAll(feedUserinfo, "0123", "4567"),
			"Bearer", editorPW, viewerPW,
		} {
			assert.NotContains(t, text, secret, "the %s frame", fr.typ)
		}
	}
	logs := s.logs.String()
	for _, secret := range []string{feedHeaderSecret, feedPassphrase, feedUserinfo} {
		assert.NotContains(t, logs, secret)
	}
	f.close()
	require.Eventually(t, func() bool {
		return s.metric("openstreamer_event_feed_subscribers") == 0
	}, waitFor, 10*time.Millisecond, "the closed feed is still subscribed")
}

func TestServerEventsResume(t *testing.T) {
	s := testConfig(t, nil)
	f := s.openFeed("eye", "")
	res := s.do(http.MethodPut, "/api/v1/streams/cam", "ops", streamJSON("cam", "rtmp://src.example/live/cam", `{"httpts":true}`))
	require.Equal(t, http.StatusCreated, res.code, res.body)
	created := f.wait(t, "stream.created", waitFor)
	f.wait(t, "stream.started", waitFor)
	f.close()

	// A resume after stream.created replays what came after it; one from
	// another boot opens with the reset frame, which has no id.
	g := s.openFeed("eye", "last_id="+created.id)
	g.wait(t, "stream.started", waitFor)
	for _, fr := range g.all() {
		assert.NotEqual(t, "stream.created", fr.typ, "the resume point itself is not replayed")
		assert.NotEmpty(t, fr.id)
	}
	h := s.openFeed("eye", "last_id=otherboot-1")
	reset := h.wait(t, "reset", waitFor)
	assert.Equal(t, sseFrame{id: "", typ: "reset", data: "{}"}, reset)
	assert.Equal(t, "reset", h.all()[0].typ)
}

func TestServerEventsFull(t *testing.T) {
	s := testConfig(t, nil)
	for range eventfeed.MaxPerUser {
		s.openFeed("eye", "")
	}
	res := s.do(http.MethodGet, "/api/v1/events", "eye", "")
	assert.Equal(t, http.StatusServiceUnavailable, res.code)
	assert.Equal(t, "5", res.header.Get("Retry-After"))
	assert.Contains(t, res.body, "too many event feeds are open")
}

// TestServerStopWithOpenFeed: the stop closes the feed before the API's
// shutdown, so two open feeds end at once and cleanly, the stop does not
// wait out shutdownWait, and no goroutine is left.
func TestServerStopWithOpenFeed(t *testing.T) {
	client.CloseIdleConnections()
	noRedirect.CloseIdleConnections()
	before := runtime.NumGoroutine()
	s := testConfig(t, nil)
	f1 := s.openFeed("eye", "")
	f2 := s.openFeed("ops", "types=stream.*")
	assert.InDelta(t, 2, s.metric("openstreamer_event_feed_subscribers"), 0)

	stopped := make(chan struct{})
	began := time.Now()
	go func() { s.stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(shutdownWait):
		require.Fail(t, "the stop did not return within shutdownWait")
	}
	t.Logf("the stop took %v", time.Since(began))
	// Both responses ended cleanly: the handler returned, rather than the
	// server cutting the connection at shutdownWait.
	require.NoError(t, f1.ended(t, time.Second))
	require.NoError(t, f2.ended(t, time.Second))
	f1.close()
	f2.close()

	client.CloseIdleConnections()
	// Not require.Eventually: it polls from goroutines of its own.
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	require.LessOrEqual(t, runtime.NumGoroutine(), before)
}

// corsYAML is the server section of the tests with a cors block.
func corsYAML(block string) string {
	return strings.Replace(baseText(), `api: {listen: "127.0.0.1:0"}`, `api: {listen: "127.0.0.1:0", cors: `+block+`}`, 1)
}

func TestServerCORS(t *testing.T) {
	const origin, other = "http://127.0.0.1:1", "http://127.0.0.1:2"
	s := testConfig(t, func(su *setup) {
		su.Text = corsYAML(`{origins: ["` + origin + `"], expose_headers: [ETag, Retry-After], max_age_sec: 0}`)
	})
	preflight := func(from string) response {
		return s.raw(http.MethodOptions, "/api/v1/streams/cam", "", "Origin", from, "Access-Control-Request-Method", "PUT")
	}
	res := preflight(origin)
	require.Equal(t, http.StatusNoContent, res.code, res.body)
	assert.Equal(t, origin, res.header.Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "0", res.header.Get("Access-Control-Max-Age"), "the pointer's 0, not the default")
	assert.Equal(t, "ETag, Retry-After", res.header.Get("Access-Control-Expose-Headers"))
	assert.Equal(t, http.StatusForbidden, preflight(other).code)

	// Every API route goes through the wrapper's step 0 and its auth: each
	// answer has Vary: Origin and the allowed origin, and is a 401 without
	// credentials unless the route is open.
	for _, rt := range api.Routes() {
		p := strings.ReplaceAll(rt.Path, "{name}", "cam")
		res := s.raw(rt.Method, p, "", "Origin", origin, "X-Requested-By", "test")
		assert.Contains(t, res.header.Values("Vary"), "Origin", "%s %s", rt.Method, p)
		assert.Equal(t, origin, res.header.Get("Access-Control-Allow-Origin"), "%s %s", rt.Method, p)
		if rt.Role != "" {
			assert.Equal(t, http.StatusUnauthorized, res.code, "%s %s", rt.Method, p)
		}
	}
	// The console is not the API's: no CORS header on it.
	res = s.raw(http.MethodGet, "/console/", "", "Origin", origin)
	assert.Empty(t, res.header.Get("Access-Control-Allow-Origin"))
	assert.NotContains(t, res.header.Values("Vary"), "Origin")

	// A changed block is restart_required, and the running answer keeps
	// the list the process started with.
	text := strings.Replace(s.fileText(), origin, other, 1)
	put := s.putConfig(text)
	require.Equal(t, http.StatusOK, put.code, put.body)
	assert.Contains(t, decodeApply(t, put).RestartRequired, "server.api.cors.origins")
	assert.Contains(t, s.status().RestartRequired, "server.api.cors.origins")
	assert.Equal(t, http.StatusNoContent, preflight(origin).code)
	assert.Equal(t, http.StatusForbidden, preflight(other).code)
}

// TestServerEventsCORS: the feed's response carries the CORS headers from
// its first flush, with its own Content-Type.
func TestServerEventsCORS(t *testing.T) {
	const origin = "http://127.0.0.1:1"
	s := testConfig(t, func(su *setup) { su.Text = corsYAML(`{origins: ["` + origin + `"]}`) })
	f := s.openFeed("eye", "", "Origin", origin)
	assert.Contains(t, f.res.Header.Values("Vary"), "Origin")
	assert.Equal(t, origin, f.res.Header.Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "ETag", f.res.Header.Get("Access-Control-Expose-Headers"))
	assert.Equal(t, "text/event-stream", f.res.Header.Get("Content-Type"))
	// The stream is live: a frame still comes after the header.
	res := s.do(http.MethodPut, "/api/v1/streams/cam", "ops", streamJSON("cam", "rtmp://src.example/live/cam", `{"httpts":true}`))
	require.Equal(t, http.StatusCreated, res.code, res.body)
	f.wait(t, "stream.created", waitFor)

	// With CORS off, the feed has no CORS header at all.
	off := testConfig(t, nil)
	g := off.openFeed("eye", "", "Origin", origin)
	assert.Empty(t, g.res.Header.Values("Vary"))
	assert.Empty(t, g.res.Header.Get("Access-Control-Allow-Origin"))
}

// TestServerReadsNoConsoleEnv: openstreamer reads no console variable
// (R-CN6): with OPENSTREAMER_CONSOLE_SERVERS set, the console's files and
// config.json are what they are without it, and no answer names a server
// of the list.
func TestServerReadsNoConsoleEnv(t *testing.T) {
	paths := []string{"/console/config.json", "/console/", "/"}
	read := func(s *testServer) []response {
		out := make([]response, len(paths))
		for i, p := range paths {
			out[i] = s.raw(http.MethodGet, p, "")
			out[i].header.Del("Date")
		}
		return out
	}
	plain := testConfig(t, nil)
	want := read(plain)
	plain.stop()

	const sentinel = "envsentinel"
	t.Setenv("OPENSTREAMER_CONSOLE_SERVERS", sentinel+"=127.0.0.1:9,"+sentinel+"two=http://10.9.9.9:8081")
	s := testConfig(t, nil)
	assert.Equal(t, want, read(s))
	for _, p := range []string{"/api/v1/me", "/api/v1/version", "/api/v1/status", "/api/v1/openapi.json"} {
		res := s.do(http.MethodGet, p, "ops", "")
		require.Equal(t, http.StatusOK, res.code, p)
		assert.NotContains(t, res.body, sentinel, p)
		assert.NotContains(t, res.body, "10.9.9.9", p)
	}
	assert.NotContains(t, s.logs.String(), sentinel)
}

// TestFeedAdapter: the adapter passes the feed through, mapping only
// ErrFull and the reset frame.
func TestFeedAdapter(t *testing.T) {
	f := eventfeed.New()
	a := feedAdapter{f}
	ev := events.Event{ID: "b-1", Type: "stream.started"}
	f.Handle(ev, []byte(`{"id":"b-1"}`))

	sub, err := a.Subscribe("ann", nil, "b-1")
	require.NoError(t, err)
	f.Handle(events.Event{ID: "b-2", Type: "stream.stopped"}, []byte(`{"id":"b-2"}`))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	fr, ok := sub.Next(ctx)
	require.True(t, ok)
	assert.Equal(t, api.FeedFrame{ID: "b-2", Type: "stream.stopped", Data: []byte(`{"id":"b-2"}`)}, fr)

	reset, err := a.Subscribe("ann", nil, "c-9")
	require.NoError(t, err)
	fr, ok = reset.Next(ctx)
	require.True(t, ok)
	assert.Equal(t, api.FeedFrame{ID: "", Type: "reset", Data: []byte("{}")}, fr)
	reset.Close()

	for range eventfeed.MaxPerUser - 1 {
		_, err := a.Subscribe("ann", nil, "")
		require.NoError(t, err)
	}
	full, err := a.Subscribe("ann", nil, "")
	assert.Nil(t, full)
	assert.ErrorIs(t, err, api.ErrFeedFull)

	f.Close()
	_, ok = sub.Next(context.Background())
	assert.False(t, ok, "a closed feed ends its subs at once")
	closed, err := a.Subscribe("bob", nil, "")
	assert.Nil(t, closed)
	assert.ErrorIs(t, err, eventfeed.ErrClosed)
	assert.False(t, errors.Is(err, api.ErrFeedFull))
	sub.Close()
}
