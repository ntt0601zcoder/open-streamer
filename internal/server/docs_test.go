package server

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/docs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/docsite"
)

// docsCSP is R-DC8's Content-Security-Policy, as /docs sends it.
const docsCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; " +
	"connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// The pages of docsFixture.
const (
	docsHome     = "<!doctype html><title>docs home</title>"
	docsPageX    = "<!doctype html><title>docs: do x</title>"
	docsNotFound = "<!doctype html><title>docs: not found</title>"
)

// docsFixture is a small site laid out as docsite.Build lays one out.
func docsFixture() fstest.MapFS {
	return fstest.MapFS{
		"index.html":               {Data: []byte(docsHome)},
		"404.html":                 {Data: []byte(docsNotFound)},
		"how-to/x/index.html":      {Data: []byte(docsPageX)},
		"assets/site.0a1b2c3d.css": {Data: []byte("body{margin:0}")},
		"reference/openapi.json":   {Data: []byte(`{"openapi":"3.1.0"}`)},
	}
}

// docsBuilder is an Options.DocsSite that builds docsFixture and counts its
// calls.
type docsBuilder struct{ calls atomic.Int32 }

func (b *docsBuilder) site() (fs.FS, error) {
	b.calls.Add(1)
	return docsFixture(), nil
}

// withDocsFixture is a setup change that serves docsFixture under /docs.
func withDocsFixture(su *setup) { su.Opt.DocsSite = (&docsBuilder{}).site }

// docsOffPaths are paths of the documentation, each of which answers as an
// unknown path does when server.api.docs is false.
var docsOffPaths = []string{
	"/docs", "/docs/", "/docs/how-to/x/", "/docs/how-to/x", "/docs/index.html", "/docs/assets/x",
	"/docs/assets/site.0a1b2c3d.css", "/docs/reference/openapi.json", "/docs/nope",
}

// docsSwitch is server.api.docs.
var docsSwitch = apiSwitch{key: "docs", paths: docsOffPaths, served: "/docs/", dots: "/docs/../api/v1/config"}

// TestServerDocsServed: the API listener serves the site under /docs/ by
// R-DC8's routes, and the API beside it is as it was.
func TestServerDocsServed(t *testing.T) {
	b := &docsBuilder{}
	s := testConfig(t, func(su *setup) { su.Opt.DocsSite = b.site })
	version := s.do(http.MethodGet, "/api/v1/version", "eye", "")
	require.Equal(t, http.StatusOK, version.code, version.body)
	assert.Zero(t, b.calls.Load(), "the site is built by the first request that needs it")

	for _, c := range []struct{ path, location string }{
		{"/docs", "/docs/"}, {"/docs?q=x", "/docs/?q=x"}, {"/docs/how-to/x", "/docs/how-to/x/"},
	} {
		res := s.raw(http.MethodGet, c.path, "")
		assert.Equal(t, http.StatusMovedPermanently, res.code, c.path)
		assert.Equal(t, c.location, res.header.Get("Location"), c.path)
	}
	for path, body := range map[string]string{"/docs/": docsHome, "/docs/index.html": docsHome, "/docs/how-to/x/": docsPageX} {
		res := s.raw(http.MethodGet, path, "")
		require.Equal(t, http.StatusOK, res.code, path)
		assert.Equal(t, body, res.body, path)
		assert.Equal(t, "text/html; charset=utf-8", res.header.Get("Content-Type"), path)
		assert.Equal(t, "no-cache", res.header.Get("Cache-Control"), path)
		assert.Equal(t, docsCSP, res.header.Get("Content-Security-Policy"), path)
	}
	res := s.raw(http.MethodGet, "/docs/assets/site.0a1b2c3d.css", "")
	require.Equal(t, http.StatusOK, res.code)
	assert.Equal(t, "public, max-age=31536000, immutable", res.header.Get("Cache-Control"))

	// A missing page, a directory and a ".." are the site's 404 page, with
	// or without credentials: nothing under /docs reaches the API.
	for _, p := range []string{
		"/docs/nope", "/docs/nope/", "/docs/assets/", "/docs/how-to", "/docs/.hidden", "/docs//x",
		"/docs/../api/v1/config", "/docs/%2e%2e/api/v1/config", "/docs/..%2fapi/v1/config", "/docs//example.net/", "/docs/%2F%2Fexample.net",
	} {
		for _, user := range []string{"", "ops"} {
			res := s.raw(http.MethodGet, p, user)
			assert.Equal(t, http.StatusNotFound, res.code, "%s as %q", p, user)
			assert.Equal(t, docsNotFound, res.body, "%s as %q", p, user)
			assert.Empty(t, res.header.Get("Location"), "%s as %q", p, user)
		}
	}
	res = s.raw(http.MethodPost, "/docs/", "ops")
	assert.Equal(t, http.StatusMethodNotAllowed, res.code)
	assert.Equal(t, "GET, HEAD", res.header.Get("Allow"))
	res = s.raw(http.MethodHead, "/docs/", "")
	assert.Equal(t, http.StatusOK, res.code)
	assert.Empty(t, res.body)
	assert.EqualValues(t, 1, b.calls.Load(), "the site is built once")

	// The paths beside /docs are not the docs': the API answers them.
	for _, p := range []string{"/docsx", "/docs.json", "/Docs/"} {
		assert.Equal(t, unknownAnswer(s.raw(http.MethodGet, "/nope", "")), unknownAnswer(s.raw(http.MethodGet, p, "")), p)
	}
	// The API and the console are as they were.
	again := s.do(http.MethodGet, "/api/v1/version", "eye", "")
	assert.Equal(t, version.body, again.body)
	assert.Empty(t, again.header.Get("Content-Security-Policy"))
	res = s.raw(http.MethodGet, "/console/", "")
	assert.Equal(t, http.StatusOK, res.code)
	assert.Equal(t, consoleCSP, res.header.Get("Content-Security-Policy"))
	assert.Equal(t, http.StatusFound, s.raw(http.MethodGet, "/", "").code)
}

// TestServerDocsHeadersMatchConsole: /docs sends the headers /console/
// sends, but for its own, stricter Content-Security-Policy.
func TestServerDocsHeadersMatchConsole(t *testing.T) {
	s := testConfig(t, withDocsFixture)
	shared := []string{"X-Frame-Options", "Referrer-Policy", "X-Content-Type-Options", "Cross-Origin-Opener-Policy"}
	for _, c := range []struct {
		method, console, docs string
		code                  int
	}{
		{http.MethodGet, "/console/", "/docs/", http.StatusOK},
		{http.MethodHead, "/console/", "/docs/how-to/x/", http.StatusOK},
		{http.MethodGet, "/console", "/docs", http.StatusMovedPermanently},
		{http.MethodGet, "/console/nope.js", "/docs/nope", http.StatusNotFound},
		{http.MethodGet, "/console/../api/v1/config", "/docs/../api/v1/config", http.StatusNotFound},
		{http.MethodPost, "/console/", "/docs/", http.StatusMethodNotAllowed},
	} {
		con, doc := s.raw(c.method, c.console, ""), s.raw(c.method, c.docs, "")
		require.Equal(t, c.code, con.code, "%s %s", c.method, c.console)
		require.Equal(t, c.code, doc.code, "%s %s", c.method, c.docs)
		for _, name := range shared {
			require.Len(t, con.header.Values(name), 1, "%s %s: %s", c.method, c.console, name)
			assert.Equal(t, con.header.Values(name), doc.header.Values(name), "%s %s: %s", c.method, c.docs, name)
		}
		assert.Equal(t, []string{consoleCSP}, con.header.Values("Content-Security-Policy"), "%s %s", c.method, c.console)
		assert.Equal(t, []string{docsCSP}, doc.header.Values("Content-Security-Policy"), "%s %s", c.method, c.docs)
	}
	assert.Equal(t, docsCSP, docsite.CSP)
}

// TestServerDocsOutsideTheWrapper: /docs is routed before the API's
// wrapper, so its requests are not counted, not logged, and get no CORS
// header even with CORS on.
func TestServerDocsOutsideTheWrapper(t *testing.T) {
	const origin = "http://127.0.0.1:1"
	s := testConfig(t, func(su *setup) {
		withDocsFixture(su)
		su.Text = corsYAML(`{origins: ["` + origin + `"]}`)
	})
	// requests is the sum of openstreamer_api_requests_total and its
	// route labels.
	requests := func() (sum float64, routes []string) {
		for _, sm := range s.scrape() {
			if sm.Name == "openstreamer_api_requests_total" {
				sum += sm.Value
				routes = append(routes, sm.Labels["route"])
			}
		}
		return sum, routes
	}
	// CORS is on: an API answer carries it. The request goes over the
	// scrapes' connection, so it is counted before the scrape below reads.
	version := s.do(http.MethodGet, "/api/v1/version", "eye", "", "Origin", origin)
	require.Equal(t, http.StatusOK, version.code)
	require.Equal(t, origin, version.header.Get("Access-Control-Allow-Origin"))
	before, _ := requests()

	for _, c := range []struct {
		method, path string
		code         int
		hdr          []string
	}{
		{http.MethodGet, "/docs", http.StatusMovedPermanently, nil},
		{http.MethodGet, "/docs/", http.StatusOK, nil},
		{http.MethodHead, "/docs/how-to/x/", http.StatusOK, nil},
		{http.MethodGet, "/docs/assets/site.0a1b2c3d.css", http.StatusOK, nil},
		{http.MethodGet, "/docs/nope", http.StatusNotFound, nil},
		{http.MethodGet, "/docs/../api/v1/config", http.StatusNotFound, nil},
		{http.MethodPost, "/docs/", http.StatusMethodNotAllowed, nil},
		// A preflight is the docs' to refuse: CORS is the API's.
		{http.MethodOptions, "/docs/", http.StatusMethodNotAllowed, []string{"Access-Control-Request-Method", "GET"}},
	} {
		for _, user := range []string{"", "ops"} {
			res := s.raw(c.method, c.path, user, append([]string{"Origin", origin}, c.hdr...)...)
			assert.Equal(t, c.code, res.code, "%s %s as %q", c.method, c.path, user)
			for name := range res.header {
				assert.False(t, strings.HasPrefix(name, "Access-Control-"), "%s %s sends %s", c.method, c.path, name)
			}
			assert.NotContains(t, res.header.Values("Vary"), "Origin", "%s %s", c.method, c.path)
			assert.Empty(t, res.header.Get("Www-Authenticate"), "%s %s", c.method, c.path)
		}
	}

	// The sum moved only by the scrape before it, and no series names the
	// docs, not even as an unmatched path.
	after, routes := requests()
	assert.InDelta(t, before+1, after, 0, "the docs' requests are not the API's")
	for _, route := range routes {
		assert.NotContains(t, strings.ToLower(route), "docs")
	}
	// The API logs each of its requests; none of the docs' is in the log.
	// The last scrape's line is written before the same connection's next
	// answer, the health check's.
	require.Equal(t, http.StatusOK, s.do(http.MethodGet, "/healthz", "", "").code)
	logs := s.logs.String()
	assert.Contains(t, logs, "api: request")
	assert.Contains(t, logs, "/metrics")
	assert.NotContains(t, logs, "docs", "the docs log nothing")
}

// TestServerDocsNoAuth: /docs asks for no login, takes none, and counts
// none, while every API route but the health check is a 401 without one.
func TestServerDocsNoAuth(t *testing.T) {
	s := testConfig(t, withDocsFixture)
	failures := func() float64 { return s.metric("openstreamer_api_auth_failures_total") }
	before := failures()
	// A login that is no user of the config.
	wrong := "Basic " + base64.StdEncoding.EncodeToString([]byte("nobody:wrong"))
	for _, p := range []string{"/docs", "/docs/", "/docs/how-to/x/", "/docs/assets/site.0a1b2c3d.css", "/docs/reference/openapi.json", "/docs/nope"} {
		want := s.raw(http.MethodGet, p, "")
		assert.Contains(t, []int{http.StatusOK, http.StatusMovedPermanently, http.StatusNotFound}, want.code, p)
		assert.Empty(t, want.header.Get("Www-Authenticate"), p)
		for _, hdr := range [][]string{{"Authorization", wrong}, {"Authorization", "Bearer x"}} {
			got := s.raw(http.MethodGet, p, "", hdr...)
			assert.Equal(t, unknownAnswer(want), unknownAnswer(got), "%s with %s", p, hdr[1])
		}
		assert.Equal(t, unknownAnswer(want), unknownAnswer(s.raw(http.MethodGet, p, "ops")), "%s as ops", p)
	}
	assert.Equal(t, http.StatusOK, s.raw(http.MethodGet, "/docs/", "").code)
	assert.InDelta(t, before, failures(), 0, "a wrong login on /docs is no failed login of the API")

	open := 0
	for _, rt := range api.Routes() {
		p := strings.ReplaceAll(rt.Path, "{name}", "cam")
		res := s.raw(rt.Method, p, "", "X-Requested-By", "test")
		if rt.Path == "/healthz" {
			assert.Equal(t, http.StatusOK, res.code, "%s %s", rt.Method, p)
			open++
			continue
		}
		assert.Equal(t, http.StatusUnauthorized, res.code, "%s %s", rt.Method, p)
		assert.NotEmpty(t, res.header.Get("Www-Authenticate"), "%s %s", rt.Method, p)
	}
	assert.Equal(t, 1, open, "the health check is the one open route")
	// A wrong login on the API is counted: the counter above could move.
	assert.Equal(t, http.StatusUnauthorized, s.raw(http.MethodGet, "/api/v1/version", "", "Authorization", wrong).code)
	assert.InDelta(t, before+1, failures(), 0)
}

// TestServerDocsDefault: with no Options.DocsSite the server builds the
// embedded sources: /docs/ is the built home page, every file of the site
// is served as built, none says the server's version (R-DC8), and the
// OpenAPI document is the API's.
func TestServerDocsDefault(t *testing.T) {
	const version = "v9.8.7-test"
	s := testConfig(t, func(su *setup) { su.Opt.Version = version })
	// The server knows its version, and tells a viewer.
	res := s.do(http.MethodGet, "/api/v1/version", "eye", "")
	require.Equal(t, http.StatusOK, res.code, res.body)
	require.Contains(t, res.body, version)

	site, err := docsite.Build(docs.Source(), docsite.Options{
		Mode:  docsite.ModeEmbedded,
		Extra: map[string][]byte{"reference/openapi.json": api.OpenAPIDocument()},
	})
	require.NoError(t, err)
	file := func(name string) string {
		b, err := fs.ReadFile(site, name)
		require.NoError(t, err, name)
		return string(b)
	}
	// silent requires that nothing of an answer says the version.
	silent := func(res response, what string) {
		t.Helper()
		assert.NotContains(t, res.body, version, what)
		assert.NotContains(t, res.body, strings.TrimPrefix(version, "v"), what)
		for name, values := range res.header {
			assert.NotContains(t, strings.Join(values, "\n"), strings.TrimPrefix(version, "v"), "%s: %s", what, name)
		}
	}

	home := s.raw(http.MethodGet, "/docs/", "")
	require.Equal(t, http.StatusOK, home.code)
	assert.Equal(t, file("index.html"), home.body)
	assert.Contains(t, home.body, "This server")
	assert.Equal(t, docsCSP, home.header.Get("Content-Security-Policy"))

	// A crawl of every file of the site, a page by its directory URL too.
	var names []string
	require.NoError(t, fs.WalkDir(site, ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			names = append(names, name)
		}
		return err
	}))
	pages := 0
	for _, name := range names {
		urls := []string{"/docs/" + name}
		if dir, ok := strings.CutSuffix(name, "index.html"); ok {
			urls = append(urls, "/docs/"+dir)
			pages++
		}
		for _, u := range urls {
			res := s.raw(http.MethodGet, u, "")
			require.Equal(t, http.StatusOK, res.code, u)
			require.Equal(t, file(name), res.body, u)
			silent(res, u)
		}
	}
	assert.Greater(t, pages, 60, "every page of the sources")
	for _, name := range []string{"index.html", "404.html", "search/index.html", "sitemap/index.html", "search-index.json", "reference/api/index.html", "reference/config/index.html"} {
		assert.Contains(t, names, name)
	}
	// The other answers say no version either.
	for u, code := range map[string]int{
		"/docs": http.StatusMovedPermanently, "/docs/reference/config": http.StatusMovedPermanently,
		"/docs/nope/": http.StatusNotFound, "/docs/../api/v1/version": http.StatusNotFound,
	} {
		res := s.raw(http.MethodGet, u, "")
		assert.Equal(t, code, res.code, u)
		silent(res, u)
	}
	silent(s.raw(http.MethodPost, "/docs/", ""), "POST /docs/")
	missing := s.raw(http.MethodGet, "/docs/nope/", "")
	assert.Equal(t, file("404.html"), missing.body)

	doc := s.raw(http.MethodGet, "/docs/reference/openapi.json", "")
	require.Equal(t, http.StatusOK, doc.code)
	assert.Equal(t, string(api.OpenAPIDocument()), doc.body)
	assert.Equal(t, "application/json", doc.header.Get("Content-Type"))
	// It is the document the API serves to a viewer.
	served := s.do(http.MethodGet, "/api/v1/openapi.json", "eye", "")
	require.Equal(t, http.StatusOK, served.code)
	assert.Equal(t, served.body, doc.body)
}

// TestBuildDocs: the default site builds, and a second build is the same
// bytes, so two servers of one binary serve one site.
func TestBuildDocs(t *testing.T) {
	a, err := buildDocs()
	require.NoError(t, err)
	b, err := buildDocs()
	require.NoError(t, err)
	for _, name := range []string{"index.html", "404.html", docsOpenAPI, "search-index.json"} {
		x, err := fs.ReadFile(a, name)
		require.NoError(t, err, name)
		y, err := fs.ReadFile(b, name)
		require.NoError(t, err, name)
		assert.Equal(t, string(x), string(y), name)
	}
	doc, err := fs.ReadFile(a, docsOpenAPI)
	require.NoError(t, err)
	assert.Equal(t, api.OpenAPIDocument(), doc)
}

// TestBuildDocsFails: sources that do not build are an error of the
// server's, and no site.
func TestBuildDocsFails(t *testing.T) {
	site, err := buildDocsFrom(fstest.MapFS{"index.md": {Data: []byte("no front matter\n")}})
	require.Error(t, err)
	assert.Nil(t, site)
	assert.True(t, strings.HasPrefix(err.Error(), "server: docs: docsite: "), err.Error())
}

// TestServerDocsBuildFailure: a site that does not build is a 503 under
// /docs/ for the rest of the process, built once, with the error neither
// answered nor logged; the API and the console are as they were.
func TestServerDocsBuildFailure(t *testing.T) {
	var calls atomic.Int32
	s := testConfig(t, func(su *setup) {
		su.Opt.DocsSite = func() (fs.FS, error) {
			calls.Add(1)
			return nil, errors.New("open /srv/secret/host/path: input/output error")
		}
	})
	for _, p := range []string{"/docs/", "/docs/how-to/x/", "/docs/nope", "/docs/../api/v1/config"} {
		for _, user := range []string{"", "ops"} {
			res := s.raw(http.MethodGet, p, user)
			assert.Equal(t, http.StatusServiceUnavailable, res.code, p)
			assert.Equal(t, "the documentation could not be built\n", res.body, p)
			assert.Equal(t, docsCSP, res.header.Get("Content-Security-Policy"), p)
		}
	}
	assert.EqualValues(t, 1, calls.Load())
	assert.Equal(t, http.StatusMovedPermanently, s.raw(http.MethodGet, "/docs", "").code)
	assert.Equal(t, http.StatusOK, s.raw(http.MethodGet, "/console/", "").code)
	require.Equal(t, http.StatusOK, s.do(http.MethodGet, "/api/v1/me", "ops", "").code)
	require.Equal(t, http.StatusOK, s.do(http.MethodGet, "/healthz", "", "").code)
	logs := s.logs.String()
	assert.Contains(t, logs, "api: request")
	assert.NotContains(t, logs, "docs")
	assert.NotContains(t, logs, "secret")
	assert.NotContains(t, logs, "input/output")
}

// TestServerDocsNotOnMedia: the documentation is never on the media
// listener, which does not even build it.
func TestServerDocsNotOnMedia(t *testing.T) {
	b := &docsBuilder{}
	s := testConfig(t, func(su *setup) { su.Opt.DocsSite = b.site })
	for _, p := range []string{"/docs", "/docs/", "/docs/index.html", "/docs/how-to/x/", "/docs/reference/openapi.json", "/docs/nope"} {
		assert.Equal(t, http.StatusNotFound, s.mediaGet(p), "the media listener: %s", p)
		assert.Equal(t, s.mediaDo(http.MethodHead, "/nope"), s.mediaDo(http.MethodHead, p), "the media listener: HEAD %s", p)
	}
	assert.Zero(t, b.calls.Load())
	assert.Equal(t, http.StatusOK, s.raw(http.MethodGet, "/docs/", "").code, "the API listener serves it")
}

// TestServerDocsTLS: the documentation is on the API's TLS listener too.
func TestServerDocsTLS(t *testing.T) {
	b := &docsBuilder{}
	s, ca := tlsStart(t, "", func(o *Options) { o.DocsSite = b.site })
	c := httpsClient(t, ca)
	get := func(base, path string) response {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, base+path, nil)
		require.NoError(t, err)
		res, err := c.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		return unknownAnswer(response{code: res.StatusCode, body: string(body), header: res.Header})
	}
	for _, p := range []string{"/docs/", "/docs/how-to/x/", "/docs/assets/site.0a1b2c3d.css", "/docs/nope"} {
		plain, secure := s.raw(http.MethodGet, p, ""), get("https://"+s.Addrs().APITLS, p)
		assert.Equal(t, unknownAnswer(plain), secure, p)
		assert.Equal(t, docsCSP, secure.header.Get("Content-Security-Policy"), p)
	}
	assert.Equal(t, docsHome, get("https://"+s.Addrs().APITLS, "/docs/").body)
	assert.EqualValues(t, 1, b.calls.Load(), "both listeners serve one built site")
	// The media listener's TLS sibling does not serve it.
	assert.Equal(t, http.StatusNotFound, get("https://"+s.Addrs().HTTPS, "/docs/").code)
}

// TestServerDocsOff: with server.api.docs false, every path of the
// documentation answers on the API listener as a path no route has, byte
// for byte, for every method and with or without credentials; none of the
// docs' headers is sent, the site is never built, and the console and the
// API are as they were (R-DC12).
func TestServerDocsOff(t *testing.T) {
	var builders []*docsBuilder
	s, on := switchOff(t, docsSwitch, func(su *setup) {
		b := &docsBuilder{}
		builders = append(builders, b)
		su.Opt.DocsSite = b.site
	})
	require.Len(t, builders, 2)
	assert.Zero(t, builders[0].calls.Load(), "the site is never built while server.api.docs is false")
	assert.EqualValues(t, 1, builders[1].calls.Load(), "the server with the docs on built it")
	// With credentials the ".." path is the API's cleaning redirect, to
	// the API route it names: the docs are not there to refuse it.
	res := s.raw(http.MethodGet, "/docs/../api/v1/config", "ops")
	assert.Contains(t, []int{http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusPermanentRedirect}, res.code)
	assert.Equal(t, "/api/v1/config", res.header.Get("Location"))
	assert.Equal(t, http.StatusNotFound, on.raw(http.MethodGet, "/docs/../api/v1/config", "ops").code, "with the docs on it is theirs")
	// None of the docs' other headers on any of their paths either: what
	// is sent is the API's unknown answer, which has a Cache-Control of
	// its own.
	for _, p := range docsOffPaths {
		got := s.raw(http.MethodGet, p, "")
		for _, name := range []string{"Referrer-Policy", "Cross-Origin-Opener-Policy", "Etag", "Allow", "Vary"} {
			assert.Empty(t, got.header.Get(name), "%s: %s", p, name)
		}
		assert.Equal(t, "no-store", got.header.Get("Cache-Control"), p)
	}
	// The console is as it was.
	res = s.raw(http.MethodGet, "/console/", "")
	assert.Equal(t, http.StatusOK, res.code)
	assert.Equal(t, consoleCSP, res.header.Get("Content-Security-Policy"))
	res = s.raw(http.MethodGet, "/", "")
	assert.Equal(t, http.StatusFound, res.code)
	assert.Equal(t, "/console/", res.header.Get("Location"))
	assert.Zero(t, builders[0].calls.Load())
}

// TestServerDocsOn: server.api.docs true is the default, written out: the
// documentation's answers are the same bytes as with the key absent.
func TestServerDocsOn(t *testing.T) { switchOn(t, docsSwitch, withDocsFixture) }

// TestServerDocsOffTLS: server.api.docs false turns the documentation off
// on the API's TLS listener too.
func TestServerDocsOffTLS(t *testing.T) {
	b := &docsBuilder{}
	switchOffTLS(t, docsSwitch, func(o *Options) { o.DocsSite = b.site })
	assert.Zero(t, b.calls.Load())
}

// TestServerDocsReload: server.api.docs is a server key: a change is
// restart_required, and the running listener keeps what the process
// started with. true written out where it was absent is no change; a value
// that is no bool is a 400.
func TestServerDocsReload(t *testing.T) { switchReload(t, docsSwitch, withDocsFixture) }

// TestServerBothOff: with both switches false the API listener is the API
// alone.
func TestServerBothOff(t *testing.T) {
	b := &docsBuilder{}
	s := testConfig(t, func(su *setup) {
		su.Opt.DocsSite = b.site
		su.Text = strings.Replace(baseText(), `api: {listen: "127.0.0.1:0"}`, `api: {listen: "127.0.0.1:0", console: false, docs: false}`, 1)
	})
	for _, user := range []string{"", "ops"} {
		want := unknownAnswer(s.raw(http.MethodGet, "/nope", user))
		for _, p := range append(slices.Clone(consoleOffPaths), docsOffPaths...) {
			assert.Equal(t, want, unknownAnswer(s.raw(http.MethodGet, p, user)), "%s as %q", p, user)
		}
	}
	assert.Zero(t, b.calls.Load())
	assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/api/v1/me", "ops", "").code)
}

// TestAPIHandlerSwitches: the two switches are independent (R-DC12). Each
// routes its own paths when it is on and leaves them to the API when it is
// off, whatever the other holds; with both off the handler is the API's
// itself.
func TestAPIHandlerSwitches(t *testing.T) {
	const teapot = http.StatusTeapot
	consolePaths := map[string]int{
		"/": http.StatusFound, "/console": http.StatusMovedPermanently, "/console/": http.StatusOK,
		"/console/../api/v1/config": http.StatusNotFound,
	}
	docsPaths := map[string]int{
		"/docs": http.StatusMovedPermanently, "/docs/": http.StatusOK, "/docs/how-to/x/": http.StatusOK,
		"/docs/how-to/x": http.StatusMovedPermanently, "/docs/nope": http.StatusNotFound,
		"/docs/../api/v1/config": http.StatusNotFound,
	}
	apiPaths := []string{"/api/v1/me", "/api/v1/config", "/healthz", "/nope", "/docsx", "/consolex"}

	b := func(v bool) *bool { return &v }
	for _, c := range []struct {
		name          string
		console, docs *bool
	}{
		{"both absent", nil, nil},
		{"both on", b(true), b(true)},
		{"console off", b(false), b(true)},
		{"console off, docs absent", b(false), nil},
		{"docs off", b(true), b(false)},
		{"docs off, console absent", nil, b(false)},
		{"both off", b(false), b(false)},
	} {
		spy := &spyAPI{}
		builder := &docsBuilder{}
		srv := &Server{docsSite: builder.site}
		srv.started.API.Console, srv.started.API.Docs = c.console, c.docs
		consoleOn, docsOn := c.console == nil || *c.console, c.docs == nil || *c.docs
		h := srv.apiHandler(spy)
		// check sends a GET for p: handled before the API with the code
		// want when on, the API's otherwise.
		check := func(p string, on bool, want int) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, p, nil))
			if on {
				assert.Equal(t, want, w.Code, "%s: %s", c.name, p)
				assert.Empty(t, spy.reset(), "%s: %s reached the API", c.name, p)
				return
			}
			assert.Equal(t, teapot, w.Code, "%s: %s", c.name, p)
			assert.Equal(t, []string{p}, spy.reset(), "%s: %s", c.name, p)
			assert.Empty(t, w.Header().Get("Content-Security-Policy"), "%s: %s", c.name, p)
		}
		for p, want := range consolePaths {
			check(p, consoleOn, want)
		}
		for p, want := range docsPaths {
			check(p, docsOn, want)
		}
		for _, p := range apiPaths {
			check(p, false, 0)
		}
		if docsOn {
			assert.EqualValues(t, 1, builder.calls.Load(), c.name)
		} else {
			assert.Zero(t, builder.calls.Load(), c.name)
		}
		if !consoleOn && !docsOn {
			assert.Same(t, spy, h, "with both off the handler is the API's own")
		}
	}
}

// TestIsDocsPath: "/docs" and what is under "/docs/", on the path as
// received, and nothing else.
func TestIsDocsPath(t *testing.T) {
	for _, p := range []string{"/docs", "/docs/", "/docs/x", "/docs/how-to/x/", "/docs/../api/v1/config", "/docs//example.net/", "/docs/.hidden"} {
		assert.True(t, isDocsPath(p), p)
		assert.False(t, isConsolePath(p), p)
	}
	for _, p := range []string{
		"", "/", "/docsx", "/docs.json", "/Docs", "/Docs/", "/DOCS/", "//docs/", "/x/docs/", "/api/v1/../docs/", "docs/",
		"/doc", "/doc/", "/console/docs/", "/api/v1/docs",
	} {
		assert.False(t, isDocsPath(p), p)
	}
	for _, rt := range api.Routes() {
		assert.False(t, isDocsPath(rt.Path), "the API route %s %s is a docs path", rt.Method, rt.Path)
	}
}
