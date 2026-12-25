package soaktest_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

const (
	etag      = `"config-1"`
	putConfig = "PUT /api/v1/config"
)

// logins is the fake API's user of each role.
var logins = map[auth.Role]soaktest.Login{
	auth.Viewer: soaktest.Viewer,
	auth.Editor: soaktest.Editor,
	auth.Token:  soaktest.Minter,
}

// media is the media type of each route that refuses any other, written out
// here so that the fake's own table is checked against something else.
var media = map[string]string{
	"PUT /api/v1/streams/{name}":              "application/json",
	"PUT /api/v1/policies/{code}":             "application/json",
	putConfig:                                 "application/yaml",
	"PUT /api/v1/assets/{name}":               "application/octet-stream",
	"PUT /api/v1/vod/{mount}/files/{path...}": "application/octet-stream",
}

var wildcardRE = regexp.MustCompile(`\{([a-z]+)(\.\.\.)?\}`)

// pathOf is a path that the pattern matches and that the server's own
// handlers take.
func pathOf(pattern string) string {
	return wildcardRE.ReplaceAllStringFunc(pattern, func(w string) string {
		switch wildcardRE.FindStringSubmatch(w)[1] {
		case "id":
			return strings.Repeat("0a", 16)
		case "index":
			return "0"
		case "path":
			return "dir/loop.mp4"
		case "mount":
			return "soak"
		case "code":
			return "soak-rules"
		default: // name
			if strings.Contains(pattern, "/assets/") {
				return "mark.png"
			}
			return "s-vod"
		}
	})
}

// request is one request in terms of the rules.
type request struct {
	method, path string
	user         soaktest.Login // zero: no credentials
	header       map[string]string
	body         string
}

func (r request) build(ctx context.Context, t *testing.T, base string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, r.method, base+r.path, strings.NewReader(r.body))
	require.NoError(t, err)
	if r.user != (soaktest.Login{}) {
		req.SetBasicAuth(r.user.Name, r.user.Password)
	}
	for k, v := range r.header {
		req.Header.Set(k, v)
	}
	return req
}

// answer is what a refusal is compared by.
type answer struct {
	status                       int
	code, contentType, challenge string // the error document's code, Content-Type and WWW-Authenticate
}

func answerOf(status int, h http.Header, body []byte) answer {
	return answer{status, codeOf(body), h.Get("Content-Type"), h.Get("WWW-Authenticate")}
}

// send sends r to a.
func send(t *testing.T, a *soaktest.API, r request) answer {
	t.Helper()
	res, err := a.Client().Do(r.build(t.Context(), t, a.URL))
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return answerOf(res.StatusCode, res.Header, body)
}

// ask sends r to a and returns the status and the error document's code.
func ask(t *testing.T, a *soaktest.API, r request) (status int, code string) {
	t.Helper()
	got := send(t, a, r)
	return got.status, got.code
}

func codeOf(body []byte) string {
	var doc struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &doc)
	return doc.Error.Code
}

func ok(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }

// everyRoute answers every route of the API with ok.
func everyRoute() map[string]http.HandlerFunc {
	out := map[string]http.HandlerFunc{}
	for _, rt := range api.Routes() {
		out[rt.Method+" "+rt.Path] = ok
	}
	return out
}

// good is a request that the route takes from its lowest role's user.
func good(rt api.Route) request {
	r := request{method: rt.Method, path: pathOf(rt.Path), header: map[string]string{}}
	if rt.Role != "" {
		r.user = logins[rt.Role]
	}
	if rt.Method != http.MethodGet {
		r.header["X-Requested-By"] = "test"
	}
	key := rt.Method + " " + rt.Path
	if m := media[key]; m != "" {
		r.header["Content-Type"] = m
	}
	switch key {
	case putConfig:
		r.header["If-Match"] = etag
	case "PUT /api/v1/streams/{name}":
		r.body = `{"name":"s-vod"}`
	case "PUT /api/v1/policies/{code}":
		r.body = `{"code":"soak-rules"}`
	}
	return r
}

func (r request) without(key string) request { return r.with(key, "") }

func (r request) with(key, value string) request {
	h := map[string]string{}
	for k, v := range r.header {
		h[k] = v
	}
	delete(h, key)
	if value != "" {
		h[key] = value
	}
	r.header = h
	return r
}

func (r request) as(u soaktest.Login) request { r.user = u; return r }

func (r request) query(q string) request { r.path += "?" + q; return r }

func newAPI(t *testing.T) *soaktest.API {
	t.Helper()
	a := soaktest.NewAPI(t, everyRoute())
	a.SetETag(etag)
	return a
}

// TestEveryRoute reads api.Routes(), so a new route is served, and a new
// role that no user of the fake has fails here.
func TestEveryRoute(t *testing.T) {
	a := newAPI(t)
	for _, rt := range api.Routes() {
		if rt.Role != "" {
			require.Contains(t, logins, rt.Role, "%s %s needs a role that no user of the fake has", rt.Method, rt.Path)
		}
		status, _ := ask(t, a, good(rt))
		assert.Equal(t, http.StatusOK, status, "%s %s", rt.Method, rt.Path)
	}
}

func TestWriteNeedsRequestedBy(t *testing.T) {
	a := newAPI(t)
	for _, rt := range api.Routes() {
		// Without credentials too: the header comes first.
		status, code := ask(t, a, good(rt).without("X-Requested-By").as(soaktest.Login{}))
		switch {
		case rt.Method != http.MethodGet:
			assert.Equal(t, http.StatusBadRequest, status, "%s %s", rt.Method, rt.Path)
			assert.Equal(t, "bad_request", code)
		case rt.Role != "":
			assert.Equal(t, http.StatusUnauthorized, status, "%s %s", rt.Method, rt.Path)
		default:
			assert.Equal(t, http.StatusOK, status, "%s %s", rt.Method, rt.Path)
		}
	}
}

func TestCredentials(t *testing.T) {
	a := newAPI(t)
	for _, rt := range api.Routes() {
		if rt.Role == "" {
			continue
		}
		for _, u := range []soaktest.Login{
			{},
			{Name: soaktest.Editor.Name, Password: "wrong"},
			{Name: soaktest.Editor.Name, Password: soaktest.Viewer.Password},
			{Name: "nobody", Password: soaktest.Editor.Password},
			{Name: "nobody"},
		} {
			status, code := ask(t, a, good(rt).as(u))
			assert.Equal(t, http.StatusUnauthorized, status, "%s %s as %q", rt.Method, rt.Path, u.Name)
			assert.Equal(t, "unauthorized", code)
		}
	}
}

// TestSecretsQuery: a query with the key secrets is refused for every role,
// whatever its value.
func TestSecretsQuery(t *testing.T) {
	a := newAPI(t)
	config := request{method: http.MethodGet, path: "/api/v1/config", user: soaktest.Editor}
	for _, q := range []string{"secrets=1", "secrets", "secrets=0", "x=1&secrets=1", "x=1;secrets=1", "%73ecrets=1"} {
		for _, u := range logins {
			status, code := ask(t, a, config.as(u).query(q))
			assert.Equal(t, http.StatusBadRequest, status, "?%s as %q", q, u.Name)
			assert.Equal(t, "bad_request", code)
		}
		status, _ := ask(t, a, config.as(soaktest.Login{}).query(q))
		assert.Equal(t, http.StatusUnauthorized, status, "?%s without credentials", q)
	}
	for _, q := range []string{"secret=1", "x=secrets", "Secrets=1", "%zz=1"} {
		status, _ := ask(t, a, config.query(q))
		assert.Equal(t, http.StatusOK, status, "?%s", q)
	}
}

func TestRoles(t *testing.T) {
	a := newAPI(t)
	refused := 0
	for _, rt := range api.Routes() {
		if rt.Role == "" {
			continue
		}
		for role, u := range logins {
			status, code := ask(t, a, good(rt).as(u))
			if role.Allows(rt.Role) || rt.Token && role == auth.Token {
				assert.Equal(t, http.StatusOK, status, "%s %s as %s", rt.Method, rt.Path, role)
				continue
			}
			refused++
			assert.Equal(t, http.StatusForbidden, status, "%s %s as %s", rt.Method, rt.Path, role)
			assert.Equal(t, "forbidden", code)
		}
	}
	assert.Positive(t, refused)
}

func TestMediaType(t *testing.T) {
	a := newAPI(t)
	for _, rt := range api.Routes() {
		key := rt.Method + " " + rt.Path
		want := media[key]
		for _, got := range []string{"", "text/plain", "application/json", "application/yaml", "application/octet-stream", ";"} {
			status, code := ask(t, a, good(rt).with("Content-Type", got))
			if want == "" || got == want {
				assert.Equal(t, http.StatusOK, status, "%s with %q", key, got)
				continue
			}
			assert.Equal(t, http.StatusUnsupportedMediaType, status, "%s with %q", key, got)
			assert.Equal(t, "unsupported_media_type", code)
		}
		if want != "" {
			status, _ := ask(t, a, good(rt).with("Content-Type", want+"; charset=utf-8"))
			assert.Equal(t, http.StatusOK, status, "%s with a parameter", key)
		}
	}
}

func TestConfigIfMatch(t *testing.T) {
	a := soaktest.NewAPI(t, everyRoute())
	put := request{method: http.MethodPut, path: "/api/v1/config", user: soaktest.Editor, header: map[string]string{
		"X-Requested-By": "test", "Content-Type": "application/yaml", "If-Match": etag,
	}}
	status, code := ask(t, a, put)
	assert.Equal(t, http.StatusPreconditionFailed, status, "no ETag is set yet")
	assert.Equal(t, "precondition_failed", code)

	a.SetETag(etag)
	status, _ = ask(t, a, put)
	assert.Equal(t, http.StatusOK, status)
	status, code = ask(t, a, put.without("If-Match"))
	assert.Equal(t, http.StatusPreconditionRequired, status)
	assert.Equal(t, "precondition_required", code)

	a.SetETag(`"config-2"`)
	status, _ = ask(t, a, put)
	assert.Equal(t, http.StatusPreconditionFailed, status, "a stale ETag")
	status, _ = ask(t, a, put.with("If-Match", "*"))
	assert.Equal(t, http.StatusPreconditionFailed, status, "the config takes no *")
	status, _ = ask(t, a, put.with("If-Match", `"config-2"`))
	assert.Equal(t, http.StatusOK, status)
}

// realBackend is as much of the server as the refusals reach: any other
// call is a nil method, which the API answers 500.
type realBackend struct{ api.Backend }

func (realBackend) PutConfig(_ context.Context, _ []byte, ifMatch string) (api.ApplyResult, error) {
	if ifMatch != etag {
		return api.ApplyResult{}, api.ErrPrecondition
	}
	return api.ApplyResult{}, nil
}

// TestRefusalsEqualTheServers sends the same requests to the fake and to
// internal/api itself: each refuses exactly what the other does, with the
// same status, error code and headers. An unknown name is left to
// TestCredentials: the server hashes for it as for a real one, which takes
// seconds under the race detector.
func TestRefusalsEqualTheServers(t *testing.T) {
	list := make([]auth.User, 0, len(logins))
	for role, l := range logins {
		list = append(list, auth.User{Name: l.Name, Role: role, Hash: auth.NewHash(l.Password, []byte("0123456789abcdef"), 1)})
	}
	users, err := auth.NewUsers(list)
	require.NoError(t, err)
	server := func(r request) answer {
		t.Helper()
		// A new API for each request, so that no wrong password blocks the
		// next one.
		h, err := api.New(api.Options{
			Backend: realBackend{}, Users: func() *auth.Users { return users }, Limiter: auth.NewLimiter(time.Now),
			VOD: struct{ api.VODBackend }{},
		})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.build(t.Context(), t, ""))
		return answerOf(w.Code, w.Header(), w.Body.Bytes())
	}
	refusal := func(status int) bool {
		switch status {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusUnsupportedMediaType,
			http.StatusPreconditionRequired, http.StatusPreconditionFailed, http.StatusMethodNotAllowed:
			return true
		default:
			return false
		}
	}

	a := newAPI(t)
	seen := map[int]int{}
	check := func(r request, wantRefusal bool) {
		t.Helper()
		fake := send(t, a, r)
		what := fmt.Sprintf("%s %s as %q with %v", r.method, r.path, r.user.Name, r.header)
		assert.Equal(t, wantRefusal, refusal(fake.status), "the fake: %s: %d", what, fake.status)
		if !refusal(fake.status) && (strings.HasSuffix(r.path, "/profile") || strings.HasSuffix(r.path, "/trace")) {
			return // the real one would now profile for seconds
		}
		real := server(r)
		if refusal(fake.status) || refusal(real.status) {
			assert.Equal(t, real, fake, what)
		}
		seen[real.status]++
	}
	for _, rt := range api.Routes() {
		if rt.Role == "" {
			check(good(rt), false)
			check(good(rt).query("secrets=1"), false)
			continue
		}
		g, key := good(rt), rt.Method+" "+rt.Path
		write := rt.Method != http.MethodGet
		for _, u := range []soaktest.Login{{}, {Name: soaktest.Editor.Name, Password: "x"}} {
			check(g.as(u), true)
			check(g.as(u).without("X-Requested-By"), true)
			check(g.as(u).query("secrets=1"), true)
		}
		for role, u := range logins {
			allowed := role.Allows(rt.Role) || rt.Token && role == auth.Token
			check(g.as(u), !allowed)
			check(g.as(u).without("X-Requested-By"), !allowed || write)
			// Two faults at once: the order of the rules.
			check(g.as(u).with("Content-Type", "text/plain").without("If-Match"), !allowed || media[key] != "")
			check(g.as(u).without("If-Match"), !allowed || key == putConfig)
			check(g.as(u).query("x=1;secrets=0").with("Content-Type", "text/plain"), true)
			check(g.as(u).with("If-Match", `"stale"`).with("Content-Type", "text/plain"), !allowed || media[key] != "")
		}
	}
	editor := request{method: http.MethodPut, path: "/api/v1/config", user: soaktest.Editor, header: map[string]string{
		"X-Requested-By": "test", "Content-Type": "application/yaml", "If-Match": `"stale"`,
	}}
	check(editor, true)
	check(request{method: http.MethodPost, path: "/api/v1/status"}, true) // the mux's 405, before any credential
	for _, want := range []int{400, 401, 403, 405, 412, 415, 428} {
		assert.Positive(t, seen[want], "no request was refused with %d", want)
	}
}

func TestUnknownPath(t *testing.T) {
	a := newAPI(t)
	status, _ := ask(t, a, request{method: http.MethodGet, path: "/api/v1/nothing"})
	assert.Equal(t, http.StatusNotFound, status)
}

// TestHandlers: the handler of a route gets the request with its path
// values, a pattern that ends in / serves its subtree, and a route with no
// handler, or a nil one, is 501, after the rules.
func TestHandlers(t *testing.T) {
	a := soaktest.NewAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/streams/{name}": func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.PathValue("name")) },
		"GET /debug/pprof/":          func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.URL.Path) },
		"GET /api/v1/version":        nil,
	})
	get := func(path string, u soaktest.Login) (int, string) {
		t.Helper()
		res, err := a.Client().Do(request{method: http.MethodGet, path: path, user: u}.build(t.Context(), t, a.URL))
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		b, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		return res.StatusCode, string(b)
	}
	status, body := get("/api/v1/streams/s-vod", soaktest.Viewer)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "s-vod", body)
	status, body = get("/debug/pprof/heap", soaktest.Editor)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "/debug/pprof/heap", body)
	status, _ = get("/debug/pprof/heap", soaktest.Viewer)
	assert.Equal(t, http.StatusForbidden, status)
	for path, want := range map[string]int{
		"/healthz": http.StatusNotImplemented, "/api/v1/version": http.StatusNotImplemented, "/api/v1/status": http.StatusNotImplemented,
		"/api/v1/config": http.StatusForbidden, "/debug/pprof/cmdline": http.StatusForbidden,
	} {
		status, body = get(path, soaktest.Viewer)
		assert.Equal(t, want, status, path)
		assert.NotEmpty(t, codeOf([]byte(body)), path)
	}
}

// failingTB is a test that is failed on purpose.
type failingTB struct {
	testing.TB
	failure string
}

func (*failingTB) Helper() {}

func (f *failingTB) Fatalf(format string, args ...any) {
	f.failure = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func TestUnknownRouteFails(t *testing.T) {
	for _, key := range []string{
		"GET /api/v1/stream", "POST /api/v1/config", "/healthz", "GET /debug/pprof/heap", "GET /api/v1/streams/s-vod",
	} {
		f := &failingTB{TB: t}
		done := make(chan struct{})
		go func() {
			defer close(done)
			soaktest.NewAPI(f, map[string]http.HandlerFunc{"GET /healthz": ok, key: ok})
		}()
		<-done
		assert.Contains(t, f.failure, strconv.Quote(key))
		assert.NotContains(t, f.failure, `"GET /healthz"`)
	}
}

func TestRequests(t *testing.T) {
	a := soaktest.NewAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/sessions": func(http.ResponseWriter, *http.Request) { time.Sleep(20 * time.Millisecond) },
	})
	before := time.Now()
	ask(t, a, request{method: http.MethodGet, path: "/api/v1/sessions?direction=play&limit=5", user: soaktest.Viewer, header: map[string]string{"X-Test": "1"}})
	ask(t, a, request{method: http.MethodPut, path: "/api/v1/streams/s-vod", user: soaktest.Viewer})
	ask(t, a, request{method: http.MethodGet, path: "/nothing"})
	after := time.Now()

	got := a.Requests()
	require.Len(t, got, 3)
	assert.Equal(t, "GET", got[0].Method)
	assert.Equal(t, "/api/v1/sessions", got[0].Path)
	assert.Equal(t, map[string][]string{"direction": {"play"}, "limit": {"5"}}, map[string][]string(got[0].Query))
	assert.Equal(t, "1", got[0].Header.Get("X-Test"))
	assert.Equal(t, soaktest.Viewer.Name, got[0].User)
	assert.Equal(t, http.StatusOK, got[0].Status)
	assert.GreaterOrEqual(t, got[0].End.Sub(got[0].Start), 20*time.Millisecond)
	assert.Equal(t, http.StatusBadRequest, got[1].Status, "a refused request is recorded too")
	assert.Equal(t, soaktest.Viewer.Name, got[1].User)
	assert.Equal(t, http.StatusNotFound, got[2].Status)
	assert.Empty(t, got[2].User)
	last := before
	for _, r := range got {
		assert.False(t, r.Start.Before(last), "one after another")
		assert.False(t, r.End.Before(r.Start))
		last = r.End
	}
	assert.False(t, after.Before(last))

	got[0].Path = "changed"
	assert.Equal(t, "/api/v1/sessions", a.Requests()[0].Path, "a copy")
}

// TestRequestEndsBeforeItsReader: once a client has read the whole answer,
// the request has its end, so the client's next request starts after it.
// With a declared length the client has it all before the handler returns.
func TestRequestEndsBeforeItsReader(t *testing.T) {
	body := strings.Repeat("x", 1<<20)
	release := make(chan struct{})
	a := soaktest.NewAPI(t, map[string]http.HandlerFunc{
		"GET /metrics": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = io.WriteString(w, body)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		},
	})
	res, err := a.Client().Do(request{method: http.MethodGet, path: "/metrics", user: soaktest.Viewer}.build(t.Context(), t, a.URL))
	require.NoError(t, err)
	n, err := io.CopyN(io.Discard, res.Body, int64(len(body)))
	read := time.Now()
	require.NoError(t, err)
	assert.EqualValues(t, len(body), n)
	first := a.Requests()[0]
	require.False(t, first.End.IsZero())
	assert.False(t, read.Before(first.End))
	close(release)
	require.NoError(t, res.Body.Close())
	ask(t, a, request{method: http.MethodGet, path: "/healthz"})
	assert.Equal(t, first.End, a.Requests()[0].End, "the end does not move")
}

// TestInFlight: a request that hangs has no end, and its handler can flush
// what it has. A handler that aborts leaves status 0.
func TestInFlight(t *testing.T) {
	a := soaktest.NewAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/status": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"GET /api/v1/events": func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "data: 1\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		},
	})
	_, err := a.Client().Do(request{method: http.MethodGet, path: "/api/v1/status", user: soaktest.Viewer}.build(t.Context(), t, a.URL)) //nolint:bodyclose // there is no answer
	require.Error(t, err)
	// The transport may send a GET again on a kept connection that broke.
	aborted := a.Requests()
	assert.Zero(t, aborted[0].Status)

	res, err := a.Client().Do(request{method: http.MethodGet, path: "/api/v1/events", user: soaktest.Viewer}.build(t.Context(), t, a.URL))
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	_, err = io.ReadFull(res.Body, make([]byte, 9))
	require.NoError(t, err)
	got := a.Requests()
	require.Greater(t, len(got), len(aborted))
	assert.True(t, got[len(got)-1].End.IsZero())
	assert.Equal(t, http.StatusOK, got[len(got)-1].Status)
}

// TestEndCutsRequests: the end of a test ends the requests in flight, and
// not their client, which still waits here and gets no whole answer. The
// server notices a cut connection only once the request's body is read, so
// a handler that has not read it is ended by its context alone, and one
// that reads a body that never comes is ended by the cut alone.
func TestEndCutsRequests(t *testing.T) {
	const (
		patience = 10 * time.Second // of the handler and the client, so that a failure ends too
		stream   = "/api/v1/streams/s-vod"
		body     = `{"name":"s-vod"}`
	)
	wait := func(_ http.ResponseWriter, r *http.Request) error {
		select {
		case <-r.Context().Done():
			return nil
		case <-time.After(patience):
			return errors.New("the request's context outlived the test")
		}
	}
	for name, tc := range map[string]struct {
		method, path string
		length       int
		sent         string // of the body
		handler      func(http.ResponseWriter, *http.Request) error
	}{
		"no body":       {http.MethodGet, stream, 0, "", wait},
		"an unread PUT": {http.MethodPut, stream, len(body), body, wait},
		"half a PUT": {http.MethodPut, stream, len(body), body[:8], func(_ http.ResponseWriter, r *http.Request) error {
			if _, err := io.Copy(io.Discard, r.Body); err == nil {
				return errors.New("the whole body came")
			}
			return nil
		}},
		"a stream": {http.MethodGet, "/api/v1/events", 0, "", func(w http.ResponseWriter, r *http.Request) error {
			_, _ = io.WriteString(w, "data: 1\n\n")
			w.(http.Flusher).Flush()
			return wait(w, r)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			handled := make(chan error, 1)
			var (
				conn   net.Conn
				hangUp *time.Timer
			)
			t.Run("in flight", func(t *testing.T) {
				entered := make(chan struct{})
				h := func(w http.ResponseWriter, r *http.Request) {
					close(entered)
					handled <- tc.handler(w, r)
				}
				a := soaktest.NewAPI(t, map[string]http.HandlerFunc{
					"GET /api/v1/streams/{name}": h, "PUT /api/v1/streams/{name}": h, "GET /api/v1/events": h,
				})
				// A bare connection: http.Client would wait for the rest of
				// its own half body.
				var err error
				conn, err = (&net.Dialer{}).DialContext(t.Context(), "tcp", a.Listener.Addr().String())
				require.NoError(t, err)
				hangUp = time.AfterFunc(patience, func() { _ = conn.Close() })
				login := base64.StdEncoding.EncodeToString([]byte(soaktest.Editor.Name + ":" + soaktest.Editor.Password))
				_, err = fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: fake\r\nAuthorization: Basic %s\r\nX-Requested-By: test\r\n"+
					"Content-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", tc.method, tc.path, login, tc.length, tc.sent)
				require.NoError(t, err)
				select {
				case <-entered:
				case <-time.After(patience):
					t.Fatal("the request did not come")
				}
			})
			require.False(t, t.Failed())
			defer func() { _ = conn.Close() }()
			// The cleanup is over, and it waited for the handler.
			select {
			case err := <-handled:
				require.NoError(t, err)
			default:
				t.Fatal("the handler outlived its test")
			}
			require.True(t, hangUp.Stop(), "the client hung up first")
			require.NoError(t, conn.SetReadDeadline(time.Now().Add(patience)))
			res, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err == nil {
				_, err = io.Copy(io.Discard, res.Body)
				_ = res.Body.Close()
			}
			require.Error(t, err, "the client got a whole answer")
			require.NotErrorIs(t, err, os.ErrDeadlineExceeded, "the connection is still open")
		})
	}
}

// closingListener calls closing before each close.
type closingListener struct {
	net.Listener
	closing func()
}

func (l closingListener) Close() error {
	l.closing()
	return l.Listener.Close()
}

// TestEndRefusesRetries: http.Client sends a GET again on a new connection
// when the kept one that carried it breaks. So the end of a test closes the
// listener while the requests in flight still run: a retry would get the
// empty whole answer of a handler whose context is cancelled. Whether one
// comes in time is chance, so the order is checked too.
func TestEndRefusesRetries(t *testing.T) {
	const patience = 10 * time.Second
	var (
		a       *soaktest.API
		atClose []error // of the request's context, at each close of the listener
	)
	got := make(chan error, 1)
	t.Run("in flight", func(inner *testing.T) {
		entered := make(chan context.Context, 2) // a retry never waits here
		a = soaktest.NewAPI(inner, map[string]http.HandlerFunc{
			// An answer without a body: its connection is kept before the
			// client has it, so the next request takes it.
			"GET /healthz": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
			"GET /api/v1/events": func(_ http.ResponseWriter, r *http.Request) {
				entered <- r.Context()
				<-r.Context().Done()
			},
		})
		// The client and its requests outlive the inner test.
		c := &http.Client{Transport: &http.Transport{}, Timeout: patience}
		t.Cleanup(c.CloseIdleConnections)
		res, err := c.Do(request{method: http.MethodGet, path: "/healthz"}.build(t.Context(), inner, a.URL))
		require.NoError(inner, err)
		require.NoError(inner, res.Body.Close())
		hang := request{method: http.MethodGet, path: "/api/v1/events", user: soaktest.Viewer}.build(t.Context(), inner, a.URL)
		go func() {
			res, err := c.Do(hang)
			if err == nil {
				_, err = io.Copy(io.Discard, res.Body)
				_ = res.Body.Close()
			}
			got <- err
		}()
		select {
		case ctx := <-entered:
			a.Listener = closingListener{a.Listener, func() { atClose = append(atClose, ctx.Err()) }}
		case <-time.After(patience):
			inner.Fatal("the request did not come")
		}
		require.Equal(inner, 1, a.Opened(), "the connection is kept")
	})
	require.False(t, t.Failed())
	require.NotEmpty(t, atClose)
	require.NoError(t, atClose[0], "the listener outlived the request in flight")
	require.Error(t, <-got, "the client got a whole answer")
	assert.Len(t, a.Requests(), 2, "a retry reached the fake")
}

func TestConns(t *testing.T) {
	a := soaktest.NewAPI(t, everyRoute())
	assert.Zero(t, a.Opened())
	health := request{method: http.MethodGet, path: "/healthz"}
	ask(t, a, health)
	ask(t, a, health)
	assert.Equal(t, 1, a.Opened(), "the connection is kept")
	assert.Equal(t, 1, a.OpenConns())

	once := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := once.Do(health.build(t.Context(), t, a.URL))
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, res.Body)
	require.NoError(t, res.Body.Close())
	assert.Equal(t, 2, a.Opened())
	assert.Eventually(t, func() bool { return a.OpenConns() == 1 }, 10*time.Second, time.Millisecond)

	a.Client().CloseIdleConnections()
	assert.Eventually(t, func() bool { return a.OpenConns() == 0 }, 10*time.Second, time.Millisecond)
	assert.Equal(t, 2, a.Opened())
}

// TestImportsNoSoakPackage: the tests of internal/soak and of the packages
// below it import this one, so it imports none of them.
func TestImportsNoSoakPackage(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		require.NoError(t, err)
		for _, im := range f.Imports {
			assert.NotContains(t, im.Path.Value, "/internal/soak", name)
		}
	}
}

// signInBackend is realBackend with what the answer to a sign-in reads.
type signInBackend struct{ realBackend }

func (signInBackend) Endpoints() api.Endpoints { return api.Endpoints{} }

// TestSignIns: the fake has the server's sign-ins. Each request below goes
// to the fake and to internal/api itself, each with a token of its own, and
// both give the same status, error code and challenge.
func TestSignIns(t *testing.T) {
	list := make([]auth.User, 0, len(logins))
	for role, l := range logins {
		list = append(list, auth.User{Name: l.Name, Role: role, Hash: auth.NewHash(l.Password, []byte("0123456789abcdef"), 1)})
	}
	users, err := auth.NewUsers(list)
	require.NoError(t, err)
	real, err := api.New(api.Options{
		Backend: signInBackend{}, Users: func() *auth.Users { return users }, Limiter: auth.NewLimiter(time.Now),
		VOD: struct{ api.VODBackend }{},
	})
	require.NoError(t, err)
	server := func(r request) (answer, []byte) {
		t.Helper()
		w := httptest.NewRecorder()
		real.ServeHTTP(w, r.build(t.Context(), t, ""))
		return answerOf(w.Code, w.Header(), w.Body.Bytes()), w.Body.Bytes()
	}
	a := soaktest.NewAPI(t, map[string]http.HandlerFunc{"GET /api/v1/me": ok, "GET /api/v1/config": ok, putConfig: ok})
	a.SetETag(etag)
	fake := func(r request) (answer, []byte) {
		t.Helper()
		res, err := a.Client().Do(r.build(t.Context(), t, a.URL))
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		body, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		return answerOf(res.StatusCode, res.Header, body), body
	}
	post := map[string]string{"X-Requested-By": "test"}
	bearer := func(token string, more map[string]string) map[string]string {
		h := map[string]string{"Authorization": "Bearer " + token}
		maps.Copy(h, more)
		return h
	}

	// A sign-in with the name and the password, on each.
	tokens := map[string]string{} // by "fake" and "real"
	for name, do := range map[string]func(request) (answer, []byte){"fake": fake, "real": server} {
		got, body := do(request{method: http.MethodPost, path: "/api/v1/login", user: soaktest.Viewer, header: post})
		require.Equal(t, http.StatusOK, got.status, name)
		var doc api.SignedIn
		require.NoError(t, json.Unmarshal(body, &doc), name)
		require.True(t, auth.SignInToken(doc.Token), name)
		require.Equal(t, soaktest.SignInIdleSec, doc.IdleSec, name)
		require.Equal(t, soaktest.Viewer.Name, doc.Me.Name, name)
		require.Equal(t, auth.Viewer, doc.Me.Role, name)
		require.WithinDuration(t, time.Now().Add(auth.SignInLife), doc.ExpiresAt, time.Minute, name)
		tokens[name] = doc.Token
	}
	require.Equal(t, 1, a.SignIns())

	unknown := redact.SignInPrefix + strings.Repeat("A", 43)
	require.True(t, auth.SignInToken(unknown))
	both := func(what string, want int, r func(token string) request) {
		t.Helper()
		f, _ := fake(r(tokens["fake"]))
		s, _ := server(r(tokens["real"]))
		require.Equal(t, want, s.status, "the server: %s", what)
		if want < http.StatusBadRequest { // the body is the handler's
			require.Equal(t, s.status, f.status, what)
			return
		}
		require.Equal(t, s, f, what)
	}
	get := func(path string) func(string) request {
		return func(token string) request {
			return request{method: http.MethodGet, path: path, header: bearer(token, nil)}
		}
	}
	both("the token lets its user in", http.StatusOK, get("/api/v1/me"))
	both("with the role of its user", http.StatusForbidden, get("/api/v1/config"))
	both("a query for secrets, before the role", http.StatusBadRequest, get("/api/v1/config?secrets=1"))
	both("a write without X-Requested-By, before the token", http.StatusBadRequest, func(token string) request {
		return request{method: http.MethodPost, path: "/api/v1/logout", header: bearer(token, nil)}
	})
	both("a token opens no sign-in", http.StatusForbidden, func(token string) request {
		return request{method: http.MethodPost, path: "/api/v1/login", header: bearer(token, post)}
	})
	both("a token that is no sign-in", http.StatusUnauthorized, func(string) request {
		return request{method: http.MethodGet, path: "/api/v1/me", header: bearer(unknown, nil)}
	})
	both("a token of no form", http.StatusUnauthorized, func(string) request {
		return request{method: http.MethodPost, path: "/api/v1/logout", header: bearer("x", post)}
	})
	both("the scheme in another case", http.StatusOK, func(token string) request {
		return request{method: http.MethodGet, path: "/api/v1/me", header: map[string]string{"Authorization": "bearer " + token}}
	})
	both("a sign-out of a token that is no sign-in", http.StatusNoContent, func(string) request {
		return request{method: http.MethodPost, path: "/api/v1/logout", header: bearer(unknown, post)}
	})
	both("a sign-out with the name and the password ends nothing", http.StatusNoContent, func(string) request {
		return request{method: http.MethodPost, path: "/api/v1/logout", user: soaktest.Viewer, header: post}
	})
	both("so the token still lets in", http.StatusOK, get("/api/v1/me"))
	both("the sign-out", http.StatusNoContent, func(token string) request {
		return request{method: http.MethodPost, path: "/api/v1/logout", header: bearer(token, post)}
	})
	both("the token after it", http.StatusUnauthorized, get("/api/v1/me"))
	both("the sign-out again", http.StatusNoContent, func(token string) request {
		return request{method: http.MethodPost, path: "/api/v1/logout", header: bearer(token, post)}
	})
	require.Zero(t, a.SignIns())
	f, _ := fake(request{method: http.MethodGet, path: "/api/v1/me", header: bearer(unknown, nil)})
	require.Equal(t, `Bearer realm="openstreamer", error="invalid_token"`, f.challenge)

	// What a test does to the fake's sign-ins, and what the requests record.
	editor, viewer, other := a.SignIn(soaktest.Editor), a.SignIn(soaktest.Viewer), a.SignIn(soaktest.Viewer)
	require.NotEqual(t, viewer, other)
	require.Equal(t, 3, a.SignIns())
	f, _ = fake(request{method: http.MethodPut, path: "/api/v1/config", header: bearer(editor, map[string]string{
		"X-Requested-By": "test", "Content-Type": "application/yaml", "If-Match": etag,
	})})
	require.Equal(t, http.StatusOK, f.status, "an editor's token writes")
	a.EndSignIns(soaktest.Viewer.Name) // a changed password
	require.Equal(t, 1, a.SignIns())
	// In this order: the requests are read back by their place below.
	for _, c := range []struct {
		token string
		want  int
	}{{editor, http.StatusOK}, {viewer, http.StatusUnauthorized}, {other, http.StatusUnauthorized}} {
		f, _ = fake(request{method: http.MethodGet, path: "/api/v1/me", header: bearer(c.token, nil)})
		require.Equal(t, c.want, f.status)
	}
	a.EndSignIns("") // a restart
	require.Zero(t, a.SignIns())
	a.SignOut(editor) // nothing left to end

	reqs := a.Requests()
	first, last := reqs[0], reqs[len(reqs)-4]
	require.Equal(t, soaktest.Viewer.Name, first.User)
	require.False(t, first.Bearer, "the sign-in itself came with a name and a password")
	require.Equal(t, http.MethodPut, last.Method)
	require.True(t, last.Bearer)
	require.Equal(t, soaktest.Editor.Name, last.User)
	refused := reqs[len(reqs)-1]
	require.True(t, refused.Bearer)
	require.Empty(t, refused.User, "a token that is no live sign-in's names no user")
	require.Equal(t, http.StatusUnauthorized, refused.Status)
}
