package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

var _ Sessions = (*sessions.Service)(nil)

// sessID is the session the fake holds by default.
const sessID = "0123456789abcdef0123456789abcdef"

// mintSig is the signature part of the fake's tokens.
const mintSig = "Zm9vYmFyYmF6cXV4cXV1eGNvcmdlZ3JhdWx0Z2FycGx5"

type mintCall struct {
	stream string
	ttl    time.Duration
	id     string
}

// fakeSessions is the sessions service behind the routes. Its calls are
// recorded in the backend's list too, so a test that finds that list empty
// knows neither was asked.
type fakeSessions struct {
	mu      sync.Mutex
	be      *fakeBackend
	recs    map[string]sessions.Record
	filters []sessions.Filter
	kicks   []string
	mints   []mintCall
	mintErr error
}

func fullRecord(id string, started time.Time) sessions.Record {
	exp := started.Add(time.Hour)
	return sessions.Record{
		ID: id, Direction: sessions.DirPlay, Stream: "cam", Served: "cam", Output: sessions.RTSP, Remote: "10.0.0.7:5004", Country: "VN",
		Secure: true, Transport: "udp", SRTP: true, Inferred: true, Timeshift: true, Authorized: true,
		TokenID: "viewer-7", TokenExpiresAt: &exp, StartedAt: started, LastSeenAt: started.Add(time.Minute), Bytes: 12345,
	}
}

func newFakeSessions(be *fakeBackend) *fakeSessions {
	at := time.Date(2026, 11, 26, 11, 0, 0, 0, time.UTC)
	return &fakeSessions{be: be, recs: map[string]sessions.Record{sessID: fullRecord(sessID, at)}}
}

func (f *fakeSessions) record(s string) {
	f.be.mu.Lock()
	defer f.be.mu.Unlock()
	f.be.call(s)
}

func (f *fakeSessions) List(flt sessions.Filter) ([]sessions.Record, int) {
	f.record("Sessions.List")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.filters = append(f.filters, flt)
	var out []sessions.Record
	for _, r := range f.recs {
		out = append(out, r)
	}
	slices.SortFunc(out, func(x, y sessions.Record) int { return strings.Compare(x.ID, y.ID) })
	total := len(out)
	if flt.Limit > 0 && len(out) > flt.Limit {
		out = out[:flt.Limit]
	}
	return out, total
}

func (f *fakeSessions) Get(id string) (sessions.Record, bool) {
	f.record("Sessions.Get " + id)
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.recs[id]
	return r, ok
}

// Kick reports whether the ID is held; it removes nothing, so a walk of
// the routes finds the session again.
func (f *fakeSessions) Kick(id string) bool {
	f.record("Sessions.Kick " + id)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kicks = append(f.kicks, id)
	_, ok := f.recs[id]
	return ok
}

func (f *fakeSessions) Mint(action token.Action, stream string, ttl time.Duration, id string) (string, time.Time, error) {
	f.record("Sessions.Mint " + string(action) + " " + stream)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mints = append(f.mints, mintCall{stream, ttl, id})
	if f.mintErr != nil {
		return "", time.Time{}, f.mintErr
	}
	exp := time.Date(2026, 11, 26, 13, 0, 0, 0, time.UTC)
	text := fmt.Sprintf("%d.", exp.Unix())
	if id != "" {
		text += id + "."
	}
	return text + mintSig, exp, nil
}

func (f *fakeSessions) mintList() []mintCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.mints)
}

func (f *fakeSessions) filterList() []sessions.Filter {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.filters)
}

const tokPass = "token password 1"

// setUsers makes the users ops (editor), eye (viewer) and more.
func (e *env) setUsers(more ...auth.User) {
	e.t.Helper()
	list := []auth.User{
		{Name: "ops", Role: auth.Editor, Hash: testHash(edPass)},
		{Name: "eye", Role: auth.Viewer, Hash: testHash(viPass)},
	}
	for _, u := range more {
		if u.Name == "ops" {
			list[0] = u
			continue
		}
		list = append(list, u)
	}
	u, err := auth.NewUsers(list)
	require.NoError(e.t, err)
	e.users.Store(u)
}

func tokenUser(name string, streams ...string) auth.User {
	return auth.User{Name: name, Role: auth.Token, Hash: testHash(tokPass), Streams: streams}
}

func jsonOf(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m), string(b))
	return m
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestListSessions(t *testing.T) {
	e := newEnv(t)
	at := time.Date(2026, 11, 26, 11, 30, 0, 0, time.UTC)
	for _, id := range []string{"11111111111111111111111111111111", "22222222222222222222222222222222"} {
		e.sess.recs[id] = fullRecord(id, at)
	}
	rec := e.do(http.MethodGet, pathSessions, viewer...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var doc sessionList
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
	assert.Equal(t, 3, doc.Total)
	require.Len(t, doc.Sessions, 3)
	assert.Equal(t, e.sess.recs[sessID].Bytes, doc.Sessions[0].Bytes)
	assert.Equal(t, []string{"sessions", "total"}, keysOf(jsonOf(t, rec.Body.Bytes())))
	assert.Equal(t, sessions.Filter{Limit: 1000}, e.sess.filterList()[0], "no limit is 1000")

	rec = e.do(http.MethodGet, pathSessions+"?stream=cam&output=hls&limit=2", viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
	assert.Len(t, doc.Sessions, 2)
	assert.Equal(t, 3, doc.Total)
	assert.Equal(t, sessions.Filter{Stream: "cam", Output: sessions.HLS, Limit: 2}, e.sess.filterList()[1])

	// An empty tracker: [] and 0.
	clear(e.sess.recs)
	rec = e.do(http.MethodGet, pathSessions, viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"sessions":[],"total":0}`, rec.Body.String())
}

func TestListSessionsBadQuery(t *testing.T) {
	e := newEnv(t)
	for _, q := range []string{
		"output=x", "limit=0", "limit=10001", "limit=a", "stream=Not_A_Name", "foo=1",
		"stream=", "stream=cam&stream=door", "limit=1%", "output=HLS",
	} {
		rec := e.do(http.MethodGet, pathSessions+"?"+q, viewer...)
		require.Equal(t, http.StatusBadRequest, rec.Code, q)
		assert.Equal(t, codeBadRequest, errOf(t, rec).Code, q)
	}
	rec := e.do(http.MethodGet, pathSessions+"?secrets=1", viewer...)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, msgSecretsGone, errOf(t, rec).Message)
	assert.Empty(t, e.be.callList(), "the service is not asked")
	// The bounds themselves are taken.
	for _, q := range []string{"limit=1", "limit=10000", "output=srt", "stream=cam"} {
		assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathSessions+"?"+q, viewer...).Code, q)
	}
}

func TestGetSession(t *testing.T) {
	e := newEnv(t)
	rec := e.do(http.MethodGet, pathSessions+"/"+sessID, viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	var got sessions.Record
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, e.sess.recs[sessID].ID, got.ID)
	assert.True(t, e.sess.recs[sessID].StartedAt.Equal(got.StartedAt))

	e.be.reset()
	rec = e.do(http.MethodGet, pathSessions+"/ffffffffffffffffffffffffffffffff", viewer...)
	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, codeNotFound, errOf(t, rec).Code)
	assert.Equal(t, []string{"Sessions.Get ffffffffffffffffffffffffffffffff"}, e.be.callList())

	e.be.reset()
	for _, id := range []string{"x", strings.ToUpper(sessID), sessID + "0", sessID[:31], strings.Repeat("g", 32)} {
		for _, method := range []string{http.MethodGet, http.MethodDelete} {
			rec = e.do(method, pathSessions+"/"+id, editor...)
			require.Equal(t, http.StatusNotFound, rec.Code, id)
			assert.Equal(t, codeNotFound, errOf(t, rec).Code)
		}
	}
	assert.Empty(t, e.be.callList(), "an ID no session can have is not asked for")
}

func TestKickSession(t *testing.T) {
	e := newEnv(t)
	assert.Equal(t, http.StatusNoContent, e.do(http.MethodDelete, pathSessions+"/"+sessID, editor...).Code)
	assert.Equal(t, []string{sessID}, e.sess.kicks)

	rec := e.do(http.MethodDelete, pathSessions+"/ffffffffffffffffffffffffffffffff", editor...)
	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, codeNotFound, errOf(t, rec).Code)

	e.be.reset()
	rec = e.do(http.MethodDelete, pathSessions+"/"+sessID, viewer...)
	require.Equal(t, http.StatusForbidden, rec.Code)
	doc := errOf(t, rec)
	assert.Equal(t, codeForbidden, doc.Code)
	assert.Equal(t, "the editor role is required", doc.Message)
	rec = e.do(http.MethodDelete, pathSessions+"/"+sessID, basic("ops", edPass))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "the X-Requested-By header is required", errOf(t, rec).Message)
	assert.Empty(t, e.be.callList())
}

func TestSessionsRoles(t *testing.T) {
	e := newEnv(t)
	for _, target := range []string{pathSessions, pathSessions + "/" + sessID} {
		assert.Equal(t, http.StatusOK, e.do(http.MethodGet, target, viewer...).Code, target)
		assert.Equal(t, http.StatusOK, e.do(http.MethodGet, target, editor...).Code, target)
		rec := e.do(http.MethodGet, target)
		assert.Equal(t, http.StatusUnauthorized, rec.Code, target)
	}
	assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodDelete, pathSessions+"/"+sessID, xrb).Code)
}

func TestSessionsNilOption(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	e.api.opt.Sessions = nil
	rec := e.do(http.MethodGet, pathSessions, viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"sessions":[],"total":0}`, rec.Body.String())
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		rec = e.do(method, pathSessions+"/"+sessID, editor...)
		require.Equal(t, http.StatusNotFound, rec.Code, method)
		assert.Equal(t, codeNotFound, errOf(t, rec).Code)
	}
	rec = e.do(http.MethodPost, "/api/v1/streams/cam/token", editor...)
	require.Equal(t, http.StatusConflict, rec.Code)
	assert.Equal(t, codeNoSecret, errOf(t, rec).Code)
	assert.Empty(t, e.sess.mintList())
}

func TestSessionJSONShape(t *testing.T) {
	b, err := json.Marshal(fullRecord(sessID, time.Date(2026, 11, 26, 11, 0, 0, 0, time.UTC)))
	require.NoError(t, err)
	m := jsonOf(t, b)
	want := []string{
		"id", "direction", "stream", "served", "output", "remote", "country", "secure", "transport", "srtp", "inferred", "timeshift",
		"authorized", "token_id", "token_expires_at", "started_at", "last_seen_at", "bytes",
	}
	slices.Sort(want)
	assert.Equal(t, want, keysOf(m))
	for _, k := range []string{"token", "query", "url", "user_agent", "sdp", "key"} {
		assert.NotContains(t, m, k)
	}
	// The same through the route.
	e := newEnv(t)
	rec := e.do(http.MethodGet, pathSessions+"/"+sessID, viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, want, keysOf(jsonOf(t, rec.Body.Bytes())))
}

func TestMintToken(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	rec := e.do(http.MethodPost, "/api/v1/streams/cam/token", editor...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	m := jsonOf(t, rec.Body.Bytes())
	assert.Equal(t, []string{"expires_at", "token"}, keysOf(m))
	assert.Equal(t, fmt.Sprintf("%d.%s", time.Date(2026, 11, 26, 13, 0, 0, 0, time.UTC).Unix(), mintSig), m["token"])
	assert.Equal(t, "2026-11-26T13:00:00Z", m["expires_at"])
	assert.Equal(t, []mintCall{{"cam", 0, ""}}, e.sess.mintList(), "no body: the service's default")
	assert.Contains(t, e.be.callList(), "Sessions.Mint play cam", "the route mints play tokens")

	for _, b := range []string{`{"ttl_sec":60,"id":"viewer-7"}`, `{"ttl_sec":86400}`, `{"ttl_sec":0}`, `{}`, "  \n"} {
		rec = e.do(http.MethodPost, "/api/v1/streams/cam/token", with(editor, body("application/json", []byte(b)))...)
		require.Equal(t, http.StatusOK, rec.Code, b)
	}
	assert.Equal(t, []mintCall{
		{"cam", 0, ""},
		{"cam", time.Minute, "viewer-7"},
		{"cam", 86400 * time.Second, ""},
		{"cam", 0, ""},
		{"cam", 0, ""},
		{"cam", 0, ""},
	}, e.sess.mintList())
}

func TestMintTokenRefuses(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	e.setUsers(tokenUser("backend", "cam"))
	const target = "/api/v1/streams/cam/token"

	// The role, and the header before anything.
	rec := e.do(http.MethodPost, target, viewer...)
	require.Equal(t, http.StatusForbidden, rec.Code)
	assert.Equal(t, "the editor or token role is required", errOf(t, rec).Message)
	rec = e.do(http.MethodPost, target, basic("ops", edPass))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "the X-Requested-By header is required", errOf(t, rec).Message)
	assert.Empty(t, e.be.callList())

	// A stream the backend does not have: 404, and the service is not asked.
	rec = e.do(http.MethodPost, "/api/v1/streams/nosuch/token", editor...)
	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, codeNotFound, errOf(t, rec).Code)
	// A name that is no stream name: 404 before the allowlist, which would
	// refuse it to backend.
	for _, who := range [][]reqOpt{editor, {basic("backend", tokPass), xrb}} {
		rec = e.do(http.MethodPost, "/api/v1/streams/Not_A_Name/token", who...)
		require.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, "no such stream", errOf(t, rec).Message)
	}
	assert.Empty(t, e.sess.mintList())

	// The service's refusals.
	e.sess.mintErr = fmt.Errorf("sessions: mint: %w", sessions.ErrNoSecret)
	rec = e.do(http.MethodPost, target, editor...)
	require.Equal(t, http.StatusConflict, rec.Code)
	assert.Equal(t, codeNoSecret, errOf(t, rec).Code)
	e.sess.mintErr = sessions.ErrTTL
	rec = e.do(http.MethodPost, target, with(editor, jsonBody(`{"ttl_sec":7200}`))...)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, codeBadRequest, errOf(t, rec).Code)
	const badID = "not an id: secret-ish ~~~"
	e.sess.mintErr = errors.New("token: sign: refused " + badID)
	rec = e.do(http.MethodPost, target, with(editor, jsonBody(`{"id":"`+badID+`"}`))...)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, codeBadRequest, errOf(t, rec).Code)
	assert.NotContains(t, rec.Body.String(), badID)
	assert.NotContains(t, rec.Body.String(), "secret-ish")
	e.sess.mintErr = nil
	asked := len(e.sess.mintList())

	// The bodies refused before the service.
	for _, b := range []string{
		`{"ttl_sec":-1}`, `{"ttl_sec":86401}`, `{"ttl_sec":9223372036854775807}`, `{"ttl_sec":9223372036854775808}`,
		`{"ttl_sec":"60"}`, `{"ttl_sec":1.5}`, `{"foo":1}`, `{"id":"a"}{}`, `[]`, `{`, `"x"`,
		`{"id":"` + strings.Repeat("a", 5000) + `"}`,
	} {
		rec = e.do(http.MethodPost, target, with(editor, jsonBody(b))...)
		require.Equal(t, http.StatusBadRequest, rec.Code, b)
		doc := errOf(t, rec)
		assert.Equal(t, codeBadRequest, doc.Code, b)
		assert.NotContains(t, rec.Body.String(), "aaaa", b)
	}
	// An ID is written in clear in the token and in the session's
	// document, so one that holds a sign-in token is refused too.
	for _, id := range []string{forgedToken, "v-" + forgedToken, forgedToken + "_v", forgedToken[:30]} {
		rec = e.do(http.MethodPost, target, with(editor, jsonBody(`{"id":"`+id+`"}`))...)
		require.Equal(t, http.StatusBadRequest, rec.Code, "an ID that holds a sign-in token")
		doc := errOf(t, rec)
		assert.Equal(t, codeBadRequest, doc.Code)
		assert.Equal(t, "id holds a sign-in token, which is a credential: send another", doc.Message)
	}
	assert.Len(t, e.sess.mintList(), asked, "the service was not asked")
	rec = e.do(http.MethodPost, target, with(editor, jsonBody(`{"id":"ossi_viewer-7"}`))...)
	assert.Equal(t, http.StatusOK, rec.Code, "an ID that only starts like one")
}

func TestTokenRoleOnlyMints(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	e.setUsers(tokenUser("backend"))
	tok := []reqOpt{basic("backend", tokPass), xrb}
	var tokens []string
	for _, rt := range Routes() {
		if rt.Token {
			tokens = append(tokens, rt.Method+" "+rt.Path)
			continue
		}
		target, opts := routeRequest(rt)
		e.seedCam()
		e.be.reset()
		rec := e.do(rt.Method, target, with(tok, opts...)...)
		if rt.Role == "" {
			assert.Equal(t, http.StatusOK, rec.Code, target)
			continue
		}
		require.Equal(t, http.StatusForbidden, rec.Code, "%s %s", rt.Method, target)
		doc := errOf(t, rec)
		assert.Equal(t, codeForbidden, doc.Code)
		assert.Equal(t, "a user of the token role may only mint play tokens", doc.Message)
		assert.Empty(t, e.be.callList(), "%s %s", rt.Method, target)
	}
	assert.Equal(t, []string{"POST " + pathLogin, "POST " + pathLogout, "GET " + pathMe, "POST " + pathToken}, tokens,
		"exactly the mint route, /api/v1/me (R-CN10) and the sign-in and sign-out take the token role")
	assert.Zero(t, e.metricsHit.Load())
	assert.Empty(t, e.sess.mintList())
	assert.Empty(t, e.sess.filterList())

	// The routes named, for the record.
	for _, target := range []string{
		pathStreams, "/api/v1/streams/cam", "/api/v1/streams/cam/status", "/api/v1/streams/cam/thumbnail.jpg",
		pathSessions, pathSessions + "/" + sessID, pathConfig, pathConfig + "/status", pathAssets,
		"/api/v1/version", "/api/v1/openapi.json", "/metrics", pathPprof, pathStatus, pathEvents,
	} {
		assert.Equal(t, http.StatusForbidden, e.do(http.MethodGet, target, tok...).Code, target)
	}
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, "/healthz", tok...).Code)

	rec := e.do(http.MethodPost, "/api/v1/streams/cam/token", tok...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []mintCall{{"cam", 0, ""}}, e.sess.mintList())

	// And its own document.
	rec = e.do(http.MethodGet, pathMe, tok...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "token", jsonOf(t, rec.Body.Bytes())["role"])
}

func TestMintAllowlist(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	cam2 := e.be.streams["cam"]
	cam2.Name = "cam2"
	e.be.streams["cam2"] = cam2
	e.setUsers(
		tokenUser("backend", "cam"),
		tokenUser("free"),
		auth.User{Name: "ops", Role: auth.Editor, Hash: testHash(edPass), Streams: []string{"cam"}},
	)
	mint := func(user, pass, name string) *httptest.ResponseRecorder {
		return e.do(http.MethodPost, "/api/v1/streams/"+name+"/token", basic(user, pass), xrb)
	}

	assert.Equal(t, http.StatusOK, mint("backend", tokPass, "cam").Code)
	e.be.reset()
	other, missing := mint("backend", tokPass, "cam2"), mint("backend", tokPass, "nosuch")
	require.Equal(t, http.StatusForbidden, other.Code)
	assert.Equal(t, codeForbidden, errOf(t, other).Code)
	assert.Equal(t, other.Code, missing.Code)
	assert.Equal(t, other.Body.String(), missing.Body.String(), "the list is checked before the stream is looked up")
	assert.Empty(t, e.be.callList(), "neither the backend nor the service was asked")

	assert.Equal(t, http.StatusOK, mint("free", tokPass, "cam2").Code)
	assert.Equal(t, http.StatusNotFound, mint("free", tokPass, "nosuch").Code)

	// An editor's list limits its minting only.
	assert.Equal(t, http.StatusForbidden, mint("ops", edPass, "cam2").Code)
	rec := e.do(http.MethodPut, "/api/v1/streams/cam2", with(editor, jsonBody(camSpec))...)
	assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	// A reload takes effect on the next request.
	e.setUsers(tokenUser("backend", "cam2"))
	assert.Equal(t, http.StatusForbidden, mint("backend", tokPass, "cam").Code)
	assert.Equal(t, http.StatusOK, mint("backend", tokPass, "cam2").Code)
	assert.Equal(t, []mintCall{{"cam", 0, ""}, {"cam2", 0, ""}, {"cam2", 0, ""}}, e.sess.mintList())
}

const mintedTotal = "openstreamer_tokens_minted_total"

func TestMintCounted(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	e.setUsers(tokenUser("backend"), auth.User{Name: "admin", Role: auth.Editor, Hash: testHash(edPass)})
	for range 2 {
		require.Equal(t, http.StatusOK, e.do(http.MethodPost, "/api/v1/streams/cam/token", basic("backend", tokPass), xrb).Code)
	}
	require.Equal(t, http.StatusOK, e.do(http.MethodPost, "/api/v1/streams/cam/token", basic("admin", edPass), xrb).Code)
	// Refused mints count nothing.
	require.Equal(t, http.StatusNotFound, e.do(http.MethodPost, "/api/v1/streams/nosuch/token", basic("backend", tokPass), xrb).Code)
	require.Equal(t, http.StatusForbidden, e.do(http.MethodPost, "/api/v1/streams/cam/token", viewer...).Code)
	e.sess.mintErr = sessions.ErrNoSecret
	require.Equal(t, http.StatusConflict, e.do(http.MethodPost, "/api/v1/streams/cam/token", basic("admin", edPass), xrb).Code)
	e.sess.mintErr = nil

	var series []string
	for _, s := range e.samples() {
		if s.Name == mintedTotal {
			series = append(series, fmt.Sprintf("%s=%v", s.Labels["user"], s.Value))
			assert.Equal(t, "counter", s.Type)
		}
	}
	assert.Equal(t, []string{"admin=1", "backend=2"}, series)

	// Past 256 names, the rest count under user="other".
	e = newEnv(t)
	e.seedCam()
	const names = 257
	for start := 0; start < names; start += 60 {
		var batch []auth.User
		for i := start; i < min(start+60, names); i++ {
			batch = append(batch, tokenUser(fmt.Sprintf("u%03d", i)))
		}
		e.setUsers(batch...)
		for _, u := range batch {
			require.Equal(t, http.StatusOK, e.do(http.MethodPost, "/api/v1/streams/cam/token", basic(u.Name, tokPass), xrb).Code, u.Name)
		}
	}
	got := map[string]float64{}
	for _, s := range e.samples() {
		if s.Name == mintedTotal {
			got[s.Labels["user"]] = s.Value
		}
	}
	assert.Len(t, got, 257)
	assert.InDelta(t, 1, got["u000"], 0)
	assert.InDelta(t, 1, got["u255"], 0)
	assert.NotContains(t, got, "u256")
	assert.InDelta(t, 1, got["other"], 0)
}

func TestMintTokenNotLogged(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	e.api.log = slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rec := e.do(http.MethodPost, "/api/v1/streams/cam/token", with(editor, jsonBody(`{"id":"viewer-7"}`))...)
	require.Equal(t, http.StatusOK, rec.Code)
	text, _ := jsonOf(t, rec.Body.Bytes())["token"].(string)
	require.NotEmpty(t, text)
	require.Contains(t, text, mintSig)

	logs := e.logs.String()
	require.NotEmpty(t, e.logs.lines(t, "api: request"))
	assert.NotContains(t, logs, text)
	assert.NotContains(t, logs, mintSig)
	for _, s := range e.samples() {
		assert.NotContains(t, s.Name, mintSig)
		for k, v := range s.Labels {
			assert.NotContains(t, v, mintSig, k)
			assert.NotContains(t, v, "viewer-7", k)
		}
	}
	assert.InDelta(t, 1, e.counter(requestsTotal, "method", "POST", "route", "/api/v1/streams/{name}/token", "code", "200"), 0)
}

// mintCalls returns the Sessions.Mint calls in the backend's list, as
// "<action> <stream>".
func (e *env) mintCalls() []string {
	var out []string
	for _, c := range e.be.callList() {
		if rest, ok := strings.CutPrefix(c, "Sessions.Mint "); ok {
			out = append(out, rest)
		}
	}
	return out
}

func TestMintPublish(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	e.be.mintable[token.Publish] = []string{"cam", "cams-door"} // cam has publish://; cams-door a publish_auth prefix route can make
	e.be.mintable[token.Play] = []string{"cams-attic"}          // a prefix route can make it
	mint := func(name, b string) *httptest.ResponseRecorder {
		t.Helper()
		opts := editor
		if b != "" {
			opts = with(editor, jsonBody(b))
		}
		return e.do(http.MethodPost, "/api/v1/streams/"+name+"/token", opts...)
	}

	// publish, where MayMintName takes the name: Mint(token.Publish, …).
	e.be.reset()
	rec := mint("cam", `{"action":"publish","ttl_sec":60,"id":"enc-1"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []string{"expires_at", "token"}, keysOf(jsonOf(t, rec.Body.Bytes())))
	assert.Equal(t, []string{"MayMintName publish cam", "Sessions.Mint publish cam"}, e.be.callList(),
		"the name is judged for the action, and nothing else of the backend is asked")
	e.be.reset()
	require.Equal(t, http.StatusOK, mint("cams-door", `{"action":"publish"}`).Code)
	assert.Equal(t, []string{"publish cams-door"}, e.mintCalls())

	// publish, where it does not: 404, the service not asked. cams-attic
	// takes a play token only; nosuch none.
	for _, name := range []string{"cams-attic", "nosuch"} {
		e.be.reset()
		rec = mint(name, `{"action":"publish"}`)
		require.Equal(t, http.StatusNotFound, rec.Code, name)
		assert.Equal(t, codeNotFound, errOf(t, rec).Code)
		assert.Equal(t, []string{"MayMintName publish " + name}, e.be.callList())
	}

	// Absent, empty or "play": a play token, by the play rules.
	for _, b := range []string{"", `{}`, `{"action":""}`, `{"action":"play"}`, `{"ttl_sec":5,"action":"play"}`} {
		e.be.reset()
		rec = mint("cam", b)
		require.Equal(t, http.StatusOK, rec.Code, b)
		assert.Equal(t, []string{"MayMintName play cam", "Sessions.Mint play cam"}, e.be.callList(), b)
	}
	e.be.reset()
	require.Equal(t, http.StatusOK, mint("cams-attic", "").Code, "a name a prefix route can make")
	assert.Equal(t, []string{"play cams-attic"}, e.mintCalls())
	require.Equal(t, http.StatusNotFound, mint(runtimeCams.Name, `{"action":"play"}`).Code,
		"a name taken for publish only is no play name")
	e.be.runtime = []stream.RuntimeInfo{runtimeCams}
	require.Equal(t, http.StatusOK, mint(runtimeCams.Name, "").Code, "a runtime stream's name")

	// Any other action: 400 before the backend is asked.
	e.be.reset()
	asked := len(e.sess.mintList())
	for _, b := range []string{`{"action":"other"}`, `{"action":"PUBLISH"}`, `{"action":"Play"}`, `{"action":1}`, `{"action":null,"x":1}`} {
		rec = mint("cam", b)
		require.Equal(t, http.StatusBadRequest, rec.Code, b)
		assert.Equal(t, codeBadRequest, errOf(t, rec).Code, b)
		assert.NotContains(t, rec.Body.String(), "PUBLISH", b)
	}
	assert.Equal(t, "action is play or publish", errOf(t, mint("cam", `{"action":"other"}`)).Message)
	assert.Empty(t, e.be.callList(), "neither the backend nor the service was asked")
	assert.Len(t, e.sess.mintList(), asked)

	// The publish mints count like the play mints.
	assert.InDelta(t, 2+5+2, e.counter(mintedTotal, "user", "ops"), 0)
}

func TestMintPublishRole(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	e.be.mintable[token.Publish] = []string{"cam", "cams-door"}
	e.setUsers(tokenUser("backend", "cam"), tokenUser("free"))
	mint := func(user, name, b string) *httptest.ResponseRecorder {
		t.Helper()
		opts := []reqOpt{basic(user, tokPass), xrb}
		if b != "" {
			opts = append(opts, jsonBody(b))
		}
		return e.do(http.MethodPost, "/api/v1/streams/"+name+"/token", opts...)
	}

	// action play: as before.
	for _, b := range []string{"", `{"action":"play"}`} {
		e.be.reset()
		require.Equal(t, http.StatusOK, mint("backend", "cam", b).Code, b)
		assert.Equal(t, []string{"play cam"}, e.mintCalls())
	}

	// action publish: 403, whatever the name and the allowlist, and the
	// backend is not asked.
	for _, c := range []struct{ user, name string }{
		{"backend", "cam"},       // allowed, and publishable
		{"backend", "cams-door"}, // outside its list
		{"backend", "nosuch"},    // outside its list, and no stream
		{"free", "cam"},          // no list
		{"free", "cams-door"},
		{"free", "nosuch"},
	} {
		e.be.reset()
		rec := mint(c.user, c.name, `{"action":"publish"}`)
		require.Equal(t, http.StatusForbidden, rec.Code, "%s %s", c.user, c.name)
		assert.Equal(t, codeForbidden, errOf(t, rec).Code)
		assert.Empty(t, e.be.callList(), "%s %s", c.user, c.name)
	}
	rec := mint("free", "cam", `{"action":"publish"}`)
	assert.Equal(t, "a user of the token role may only mint play tokens", errOf(t, rec).Message)
	assert.Equal(t, []mintCall{{"cam", 0, ""}, {"cam", 0, ""}}, e.sess.mintList(), "no publish token was minted")
	assert.Zero(t, e.counter(mintedTotal, "user", "free"), "a refused mint counts nothing")

	// An editor with the same list mints it.
	e.setUsers(auth.User{Name: "ops", Role: auth.Editor, Hash: testHash(edPass), Streams: []string{"cam"}})
	e.be.reset()
	require.Equal(t, http.StatusOK, e.do(http.MethodPost, "/api/v1/streams/cam/token", with(editor, jsonBody(`{"action":"publish"}`))...).Code)
	assert.Equal(t, []string{"publish cam"}, e.mintCalls())
	require.Equal(t, http.StatusForbidden,
		e.do(http.MethodPost, "/api/v1/streams/cams-door/token", with(editor, jsonBody(`{"action":"publish"}`))...).Code,
		"an editor's list limits its publish mints too")
}

func TestSessionsDirectionFilter(t *testing.T) {
	e := newEnv(t)
	for _, dir := range []string{sessions.DirPublish, sessions.DirPlay} {
		rec := e.do(http.MethodGet, pathSessions+"?direction="+dir+"&stream=cam", viewer...)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}
	assert.Equal(t, []sessions.Filter{
		{Stream: "cam", Direction: sessions.DirPublish, Limit: 1000},
		{Stream: "cam", Direction: sessions.DirPlay, Limit: 1000},
	}, e.sess.filterList())

	e.be.reset()
	for _, q := range []string{"direction=", "direction=both", "direction=PUBLISH", "direction=play&direction=publish"} {
		rec := e.do(http.MethodGet, pathSessions+"?"+q, viewer...)
		require.Equal(t, http.StatusBadRequest, rec.Code, q)
		assert.Equal(t, codeBadRequest, errOf(t, rec).Code, q)
	}
	rec := e.do(http.MethodGet, pathSessions+"?direction=x", viewer...)
	assert.Equal(t, "direction is play or publish", errOf(t, rec).Message)
	rec = e.do(http.MethodGet, pathSessions+"?foo=1", viewer...)
	assert.Equal(t, "the query takes only stream, output, direction and limit", errOf(t, rec).Message)
	assert.Empty(t, e.be.callList(), "the service is not asked")
}
