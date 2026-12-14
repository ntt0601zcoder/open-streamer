package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	consoleOrigin = "http://127.0.0.1:8090"
	otherOrigin   = "http://127.0.0.1:8091"
)

// defaultCORS is the resolved block of R-CN5's defaults with origins.
func defaultCORS(origins ...string) CORS {
	return CORS{
		Origins:   origins,
		Methods:   []string{"GET", "HEAD", "PUT", "DELETE", "POST"},
		Headers:   []string{"Authorization", "If-Match", "If-None-Match", "Content-Type"},
		Expose:    []string{"ETag"},
		MaxAgeSec: 600,
	}
}

// newCORSEnv is newEnv with the API rebuilt on c.
func newCORSEnv(t *testing.T, c CORS) *env {
	t.Helper()
	e := newEnv(t)
	opt := e.api.opt
	opt.CORS = c
	a, err := New(opt)
	require.NoError(t, err)
	e.api = a
	return e
}

func origin(o string) reqOpt { return hdr("Origin", o) }

// preflightOf is a browser's preflight of a PUT from o.
func preflightOf(o string) []reqOpt {
	opts := []reqOpt{
		hdr("Access-Control-Request-Method", http.MethodPut),
		hdr("Access-Control-Request-Headers", "authorization, content-type, x-requested-by"),
	}
	if o != "" {
		opts = append(opts, origin(o))
	}
	return opts
}

// corsKeys returns the response's Vary and Access-Control-* header names.
func corsKeys(rec *httptest.ResponseRecorder) []string {
	var out []string
	for k := range rec.Header() {
		if k == "Vary" || strings.HasPrefix(k, "Access-Control-") {
			out = append(out, k)
		}
	}
	return out
}

// sample is one request of the status mix: a 200, a 401 and a 404.
type sample struct {
	name, method, target string
	opts                 []reqOpt
	code                 int
}

func statusMix() []sample {
	return []sample{
		{"200", http.MethodGet, "/api/v1/version", viewer, http.StatusOK},
		{"401", http.MethodGet, "/api/v1/version", nil, http.StatusUnauthorized},
		{"404", http.MethodGet, "/api/v1/nope", viewer, http.StatusNotFound},
	}
}

func TestVaryWithCORS(t *testing.T) {
	e := newCORSEnv(t, defaultCORS(consoleOrigin))
	for _, s := range statusMix() {
		for _, o := range []string{"", consoleOrigin, otherOrigin} {
			opts := s.opts
			if o != "" {
				opts = with(opts, origin(o))
			}
			rec := e.do(s.method, s.target, opts...)
			require.Equal(t, s.code, rec.Code, "%s from %q", s.name, o)
			assert.Equal(t, []string{"Origin"}, rec.Header().Values("Vary"), "%s from %q", s.name, o)
		}
	}
	// The preflights too, answered or refused.
	for o, code := range map[string]int{consoleOrigin: http.StatusNoContent, otherOrigin: http.StatusForbidden, "": http.StatusForbidden} {
		rec := e.do(http.MethodOptions, "/api/v1/streams/cam", preflightOf(o)...)
		require.Equal(t, code, rec.Code, "preflight from %q", o)
		assert.Equal(t, []string{"Origin"}, rec.Header().Values("Vary"), "preflight from %q", o)
	}
}

func TestCORSOffNoHeaders(t *testing.T) {
	base := newEnv(t)
	mix := append(statusMix(), sample{
		"OPTIONS", http.MethodOptions, "/api/v1/streams/cam", preflightOf(""), http.StatusMethodNotAllowed,
	})
	// Origins absent, and [] with every other field set: only origins
	// turns CORS on.
	off := defaultCORS()
	off.Origins = []string{}
	off.Credentials = true
	for name, c := range map[string]CORS{"absent": {}, "empty": off} {
		e := newCORSEnv(t, c)
		for _, s := range mix {
			want := base.do(s.method, s.target, s.opts...)
			require.Equal(t, s.code, want.Code, s.name)
			for _, o := range []string{"", consoleOrigin, "null"} {
				opts := s.opts
				if o != "" {
					opts = with(opts, origin(o))
				}
				rec := e.do(s.method, s.target, opts...)
				what := name + " " + s.name + " from " + o
				assert.Empty(t, corsKeys(rec), what)
				assert.Equal(t, want.Code, rec.Code, what)
				assert.Equal(t, want.Header(), rec.Header(), what)
				assert.Equal(t, want.Body.String(), rec.Body.String(), what)
			}
		}
	}
}

func TestCORSAllowed(t *testing.T) {
	e := newCORSEnv(t, defaultCORS(otherOrigin, consoleOrigin))
	rec := e.do(http.MethodGet, "/api/v1/version", with(viewer, origin(consoleOrigin))...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"version":"v2.0.0-test"}`, rec.Body.String())
	h := rec.Header()
	assert.Equal(t, consoleOrigin, h.Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "ETag", h.Get("Access-Control-Expose-Headers"))
	assert.Empty(t, h.Values("Access-Control-Allow-Credentials"))
	// A preflight's headers are a preflight's only.
	for _, k := range []string{"Access-Control-Allow-Methods", "Access-Control-Allow-Headers", "Access-Control-Max-Age"} {
		assert.Empty(t, h.Values(k), k)
	}
	assert.Equal(t, "no-store", h.Get("Cache-Control"))
	assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"))
}

func TestCORSNotAllowed(t *testing.T) {
	base := newEnv(t)
	e := newCORSEnv(t, defaultCORS(consoleOrigin))
	// An exact compare: case, a trailing slash or a default port is
	// another origin, and so is a second Origin header.
	twice := func(r *http.Request) {
		r.Header.Add("Origin", consoleOrigin)
		r.Header.Add("Origin", consoleOrigin)
	}
	for name, o := range map[string]reqOpt{
		"other":   origin(otherOrigin),
		"null":    origin("null"),
		"none":    func(*http.Request) {},
		"empty":   origin(""),
		"case":    origin("HTTP://127.0.0.1:8090"),
		"slash":   origin(consoleOrigin + "/"),
		"twice":   twice,
		"default": origin("http://127.0.0.1:80"),
	} {
		for _, s := range statusMix() {
			want := base.do(s.method, s.target, s.opts...)
			rec := e.do(s.method, s.target, with(s.opts, o)...)
			what := name + " " + s.name
			assert.Equal(t, []string{"Vary"}, corsKeys(rec), what)
			assert.Equal(t, want.Code, rec.Code, what)
			assert.Equal(t, want.Body.String(), rec.Body.String(), what)
			got := rec.Header().Clone()
			got.Del("Vary")
			assert.Equal(t, want.Header(), got, what)
		}
	}
}

func TestCORSStar(t *testing.T) {
	e := newCORSEnv(t, defaultCORS("*"))
	for _, o := range []string{consoleOrigin, "https://console.example", "null"} {
		rec := e.do(http.MethodGet, "/api/v1/version", with(viewer, origin(o))...)
		require.Equal(t, http.StatusOK, rec.Code, o)
		assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"), o)
		assert.Equal(t, "ETag", rec.Header().Get("Access-Control-Expose-Headers"), o)

		rec = e.do(http.MethodOptions, "/api/v1/streams/cam", preflightOf(o)...)
		require.Equal(t, http.StatusNoContent, rec.Code, o)
		assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"), o)
		assert.NotEmpty(t, rec.Header().Get("Access-Control-Allow-Methods"), o)
	}
	// A request with no Origin is no cross-origin request.
	rec := e.do(http.MethodGet, "/api/v1/version", viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"Vary"}, corsKeys(rec))
	rec = e.do(http.MethodOptions, "/api/v1/streams/cam", preflightOf("")...)
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

func TestCORSCredentials(t *testing.T) {
	c := defaultCORS(consoleOrigin)
	c.Credentials = true
	e := newCORSEnv(t, c)
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"200":       e.do(http.MethodGet, "/api/v1/version", with(viewer, origin(consoleOrigin))...),
		"401":       e.do(http.MethodGet, "/api/v1/version", origin(consoleOrigin)),
		"preflight": e.do(http.MethodOptions, "/api/v1/streams/cam", preflightOf(consoleOrigin)...),
	} {
		assert.Equal(t, []string{"true"}, rec.Header().Values("Access-Control-Allow-Credentials"), name)
		assert.Equal(t, consoleOrigin, rec.Header().Get("Access-Control-Allow-Origin"), name, "the origin, never *")
	}
	// Not to an origin that is not listed.
	rec := e.do(http.MethodGet, "/api/v1/version", with(viewer, origin(otherOrigin))...)
	assert.Equal(t, []string{"Vary"}, corsKeys(rec))

	// "*" with credentials would let every site read with the browser's
	// login: New refuses it, as the config does.
	star := defaultCORS("*")
	star.Credentials = true
	opt := e.api.opt
	opt.CORS = star
	_, err := New(opt)
	require.EqualError(t, err, `api: new: cors: credentials cannot be true while origins holds "*"`)
}

func TestCORSPreflight(t *testing.T) {
	e := newCORSEnv(t, defaultCORS(consoleOrigin))
	const addr = "10.0.0.7:5000"
	users := e.usersCalls.Load()
	// No credentials, wrong ones, and a path no route has: each is
	// answered before the route and the credentials are looked at.
	for _, tc := range []struct {
		target string
		opts   []reqOpt
	}{
		{"/api/v1/streams/cam", preflightOf(consoleOrigin)},
		{"/api/v1/streams/cam", with(preflightOf(consoleOrigin), basic("ops", "wrong password 1"))},
		{"/api/v1/config", with(preflightOf(consoleOrigin), basic("ops", "wrong password 1"))},
		{"/api/v1/nope", preflightOf(consoleOrigin)},
	} {
		for range 3 {
			rec := e.do(http.MethodOptions, tc.target, with(tc.opts, from(addr))...)
			require.Equal(t, http.StatusNoContent, rec.Code, tc.target)
			assert.Empty(t, rec.Body.String(), tc.target)
			h := rec.Header()
			assert.Equal(t, consoleOrigin, h.Get("Access-Control-Allow-Origin"))
			assert.Equal(t, "GET, HEAD, PUT, DELETE, POST", h.Get("Access-Control-Allow-Methods"))
			assert.Equal(t, "Authorization, If-Match, If-None-Match, Content-Type, X-Requested-By",
				h.Get("Access-Control-Allow-Headers"))
			assert.Equal(t, "600", h.Get("Access-Control-Max-Age"))
			assert.Equal(t, "ETag", h.Get("Access-Control-Expose-Headers"))
			assert.Empty(t, h.Values("Access-Control-Allow-Private-Network"))
			assert.Empty(t, h.Values("Access-Control-Allow-Credentials"))
			assert.Empty(t, h.Values("WWW-Authenticate"))
			assert.Empty(t, h.Values("Content-Type"))
		}
	}
	// Nothing was charged, compared or counted.
	assert.Equal(t, 5, e.free(addr, "ops"))
	_, blocked := e.lim.Blocked(e.lim.Key(addr, "ops"))
	assert.False(t, blocked)
	assert.Equal(t, users, e.usersCalls.Load(), "the users were never asked")
	assert.InDelta(t, 0, e.counter("openstreamer_api_auth_failures_total"), 0)
	assert.Empty(t, e.be.callList(), "the backend was never asked")
	// Counted under the route label preflight.
	assert.InDelta(t, 12, e.counter(requestsTotal, "method", "OPTIONS", "route", "preflight", "code", "204"), 0)
	for _, l := range e.logs.lines(t, "api: request") {
		assert.Equal(t, "preflight", l["route"])
		assert.NotContains(t, l, "user")
	}
	// An OPTIONS that is no preflight (no Access-Control-Request-Method)
	// is a request as any other: the mux's 405, with the origin headers.
	rec := e.do(http.MethodOptions, "/api/v1/streams/cam", origin(consoleOrigin))
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	assert.Equal(t, consoleOrigin, rec.Header().Get("Access-Control-Allow-Origin"))
	assert.Empty(t, rec.Header().Values("Access-Control-Allow-Methods"))
}

func TestCORSConfiguredLists(t *testing.T) {
	e := newCORSEnv(t, CORS{
		Origins:   []string{consoleOrigin},
		Methods:   []string{"GET"},
		Headers:   []string{"X-Custom"},
		Expose:    []string{"ETag", "Retry-After"},
		MaxAgeSec: 0,
	})
	rec := e.do(http.MethodOptions, "/api/v1/streams/cam", preflightOf(consoleOrigin)...)
	require.Equal(t, http.StatusNoContent, rec.Code)
	h := rec.Header()
	assert.Equal(t, []string{"GET"}, h.Values("Access-Control-Allow-Methods"))
	assert.Equal(t, []string{"X-Custom, Authorization, X-Requested-By"}, h.Values("Access-Control-Allow-Headers"))
	assert.Equal(t, []string{"ETag, Retry-After"}, h.Values("Access-Control-Expose-Headers"))
	assert.Equal(t, []string{"0"}, h.Values("Access-Control-Max-Age"))

	rec = e.do(http.MethodGet, "/api/v1/version", with(viewer, origin(consoleOrigin))...)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"ETag, Retry-After"}, rec.Header().Values("Access-Control-Expose-Headers"))
}

func TestCORSAlwaysAllowsAuthorizationAndRequestedBy(t *testing.T) {
	for _, tc := range []struct {
		headers []string
		want    string
	}{
		{[]string{"X-Custom"}, "X-Custom, Authorization, X-Requested-By"},
		{[]string{"authorization", "x-requested-by"}, "authorization, x-requested-by"},
		{[]string{"X-Requested-By", "If-Match"}, "X-Requested-By, If-Match, Authorization"},
		{nil, "Authorization, X-Requested-By"},
	} {
		c := defaultCORS(consoleOrigin)
		c.Headers = tc.headers
		e := newCORSEnv(t, c)
		rec := e.do(http.MethodOptions, "/api/v1/streams/cam", preflightOf(consoleOrigin)...)
		require.Equal(t, http.StatusNoContent, rec.Code)
		assert.Equal(t, []string{tc.want}, rec.Header().Values("Access-Control-Allow-Headers"), "%q", tc.headers)
	}
}

func TestCORSPreflightPrivateNetwork(t *testing.T) {
	e := newCORSEnv(t, defaultCORS(consoleOrigin))
	asked := hdr("Access-Control-Request-Private-Network", "true")

	rec := e.do(http.MethodOptions, "/api/v1/streams/cam", with(preflightOf(consoleOrigin), asked)...)
	require.Equal(t, http.StatusNoContent, rec.Code)
	assert.Equal(t, []string{"true"}, rec.Header().Values("Access-Control-Allow-Private-Network"))

	for name, opts := range map[string][]reqOpt{
		"not asked": preflightOf(consoleOrigin),
		"false":     with(preflightOf(consoleOrigin), hdr("Access-Control-Request-Private-Network", "false")),
	} {
		rec := e.do(http.MethodOptions, "/api/v1/streams/cam", opts...)
		require.Equal(t, http.StatusNoContent, rec.Code, name)
		assert.Empty(t, rec.Header().Values("Access-Control-Allow-Private-Network"), name)
	}
	// Never to a refused preflight, nor to a request that is none.
	rec = e.do(http.MethodOptions, "/api/v1/streams/cam", with(preflightOf(otherOrigin), asked)...)
	require.Equal(t, http.StatusForbidden, rec.Code)
	assert.Empty(t, rec.Header().Values("Access-Control-Allow-Private-Network"))
	rec = e.do(http.MethodGet, "/api/v1/version", with(viewer, origin(consoleOrigin), asked)...)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Header().Values("Access-Control-Allow-Private-Network"))
}

func TestCORSPreflightRefused(t *testing.T) {
	e := newCORSEnv(t, defaultCORS(consoleOrigin))
	const addr = "10.0.0.8:5000"
	const evil = "http://evil.example:9"
	for _, o := range []string{evil, "null", ""} {
		rec := e.do(http.MethodOptions, "/api/v1/streams/cam",
			with(preflightOf(o), basic("ops", "wrong password 1"), from(addr))...)
		require.Equal(t, http.StatusForbidden, rec.Code, o)
		d := errOf(t, rec)
		assert.Equal(t, codeForbidden, d.Code)
		assert.Equal(t, "this origin is not in server.api.cors.origins", d.Message)
		assert.NotContains(t, rec.Body.String(), "evil")
		assert.Equal(t, []string{"Vary"}, corsKeys(rec), o)
		assert.Empty(t, rec.Header().Values("WWW-Authenticate"))
	}
	assert.Equal(t, 5, e.free(addr, "ops"))
	assert.InDelta(t, 3, e.counter(requestsTotal, "method", "OPTIONS", "route", "preflight", "code", "403"), 0)
	assert.NotContains(t, e.logs.String(), "evil")
}

func TestCORSOn401And429(t *testing.T) {
	c := defaultCORS(consoleOrigin)
	c.Expose = []string{"ETag", "Retry-After"}
	e := newCORSEnv(t, c)
	e.seedCam()
	const addr = "10.0.0.9:5000"
	at := with([]reqOpt{origin(consoleOrigin)}, from(addr))
	check := func(rec *httptest.ResponseRecorder, code int, what string) {
		t.Helper()
		require.Equal(t, code, rec.Code, what)
		assert.Equal(t, consoleOrigin, rec.Header().Get("Access-Control-Allow-Origin"), what)
		assert.Equal(t, "ETag, Retry-After", rec.Header().Get("Access-Control-Expose-Headers"), what)
	}

	rec := e.do(http.MethodGet, "/api/v1/version", at...)
	check(rec, http.StatusUnauthorized, "no credentials")
	assert.Equal(t, `Basic realm="openstreamer"`, rec.Header().Get("WWW-Authenticate"))
	for range 5 {
		check(e.do(http.MethodGet, "/api/v1/version", with(at, basic("ops", "wrong password 1"))...),
			http.StatusUnauthorized, "a wrong password")
	}
	rec = e.do(http.MethodGet, "/api/v1/version", with(at, basic("ops", edPass))...)
	check(rec, http.StatusTooManyRequests, "blocked")
	assert.Equal(t, "1", rec.Header().Get("Retry-After"))

	// The other refusals and errors carry them too.
	check(e.do(http.MethodPut, "/api/v1/streams/cam", origin(consoleOrigin)), http.StatusBadRequest, "no X-Requested-By")
	check(e.do(http.MethodGet, "/api/v1/config", with(viewer, origin(consoleOrigin))...), http.StatusForbidden, "a viewer")
	check(e.do(http.MethodGet, "/api/v1/nope", origin(consoleOrigin)), http.StatusNotFound, "the mux's 404")
	rec = e.do(http.MethodGet, "/api/v1/streams/cam", with(viewer, origin(consoleOrigin))...)
	check(rec, http.StatusOK, "a stream")
	assert.NotEmpty(t, rec.Header().Get("ETag"))
	e.be.panics = true
	check(e.do(http.MethodGet, "/api/v1/streams", with(viewer, origin(consoleOrigin))...),
		http.StatusInternalServerError, "a panic")
}

func TestUnauthorizedUnchanged(t *testing.T) {
	for name, c := range map[string]CORS{"off": {}, "on": defaultCORS(consoleOrigin)} {
		e := newCORSEnv(t, c)
		for _, xrb := range []string{"", "XMLHttpRequest", "console", "fetch"} {
			opts := []reqOpt{origin(consoleOrigin)}
			if xrb != "" {
				opts = append(opts, hdr("X-Requested-By", xrb))
			}
			for _, m := range []string{http.MethodGet, http.MethodDelete} {
				if m == http.MethodDelete && xrb == "" {
					continue // the 400 of a write without X-Requested-By
				}
				rec := e.do(m, "/api/v1/streams/cam", opts...)
				require.Equal(t, http.StatusUnauthorized, rec.Code, "%s %s %q", name, m, xrb)
				assert.Equal(t, []string{`Basic realm="openstreamer"`}, rec.Header().Values("WWW-Authenticate"),
					"%s %s %q", name, m, xrb)
			}
		}
	}
}

func TestCORSNewChecks(t *testing.T) {
	e := newEnv(t)
	for _, n := range []int{-1, 86401} {
		c := defaultCORS(consoleOrigin)
		c.MaxAgeSec = n
		opt := e.api.opt
		opt.CORS = c
		_, err := New(opt)
		require.EqualError(t, err, "api: new: cors: max_age_sec: 0 to 86400", "%d", n)
	}
	// An empty methods or expose list leaves its header out.
	e = newCORSEnv(t, CORS{Origins: []string{consoleOrigin}, MaxAgeSec: 86400})
	rec := e.do(http.MethodOptions, "/api/v1/streams/cam", preflightOf(consoleOrigin)...)
	require.Equal(t, http.StatusNoContent, rec.Code)
	assert.ElementsMatch(t, []string{
		"Vary", "Access-Control-Allow-Origin", "Access-Control-Allow-Headers", "Access-Control-Max-Age",
	}, corsKeys(rec))
	assert.Equal(t, "86400", rec.Header().Get("Access-Control-Max-Age"))
}
