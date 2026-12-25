package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// The two challenges of the API's 401.
const (
	basicChallenge  = `Basic realm="openstreamer"`
	bearerChallenge = `Bearer realm="openstreamer", error="invalid_token"`
)

// The routes that open and end a sign-in.
const (
	pathLogin  = "/api/v1/login"
	pathLogout = "/api/v1/logout"
)

// signIn opens a sign-in of user over the API listener and returns its
// token.
func (s *testServer) signIn(user string) string {
	s.t.Helper()
	res := s.do(http.MethodPost, pathLogin, user, "")
	require.Equal(s.t, http.StatusOK, res.code, res.body)
	var doc api.SignedIn
	require.NoError(s.t, json.Unmarshal([]byte(res.body), &doc))
	require.True(s.t, auth.SignInToken(doc.Token))
	return doc.Token
}

// bearer sends one API request with text as its Bearer credential, a body
// (JSON unless hdr names another type) and the header pairs hdr.
func (s *testServer) bearer(method, path, text, body string, hdr ...string) response {
	s.t.Helper()
	return s.do(method, path, "", body, append([]string{"Authorization", "Bearer " + text}, hdr...)...)
}

// signInTokenRE finds a sign-in token, whole or cut, in a text. (The
// OpenAPI document holds the prefix, in the pattern of the token's form.)
var signInTokenRE = regexp.MustCompile(redact.SignInPrefix + `[A-Za-z0-9_-]{20,}`)

// bodyOf is a token without its prefix: the part that is the secret.
func bodyOf(tok string) string { return strings.TrimPrefix(tok, redact.SignInPrefix) }

// usersText is a users section of ops, with the given password, and eye,
// and more entries.
func usersText(opsPW string, more ...string) string {
	return "users:\n" +
		"  - name: ops\n    role: editor\n    password: \"" + hashOf(opsPW) + "\"\n" +
		"  - name: eye\n    role: viewer\n    password: \"" + hashOf(viewerPW) + "\"\n" + strings.Join(more, "")
}

// TestServerSignIn: over the real listener a sign-in token is every
// route's credential, with the role of its user, and Basic credentials
// work as before.
func TestServerSignIn(t *testing.T) {
	s := testConfig(t, func(su *setup) { su.Text = baseText(streamYAML("cam", "{httpts: true}")) })
	s.generation("cam")

	res := s.do(http.MethodPost, pathLogin, "ops", "")
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.Equal(t, "no-store", res.header.Get("Cache-Control"))
	assert.Empty(t, res.header.Values("Set-Cookie"))
	var doc api.SignedIn
	require.NoError(t, json.Unmarshal([]byte(res.body), &doc))
	ops := doc.Token
	assert.Equal(t, "ops", doc.Me.Name)
	assert.Equal(t, auth.Editor, doc.Me.Role)
	assert.Equal(t, int(auth.SignInIdle/time.Second), doc.IdleSec)
	assert.WithinDuration(t, time.Now().Add(auth.SignInLife), doc.ExpiresAt, time.Minute)
	me := s.do(http.MethodGet, "/api/v1/me", "ops", "")
	meDoc, err := json.Marshal(doc.Me)
	require.NoError(t, err)
	assert.JSONEq(t, me.body, string(meDoc), "the sign-in answers what /api/v1/me answers")
	assert.NotEqual(t, ops, s.signIn("ops"), "every sign-in makes a new value")

	// Every route answers a viewer's token what it answers the viewer's
	// password, but the sign-in, which only the password opens.
	eye := s.signIn("eye")
	for _, rt := range api.Routes() {
		if rt.Role == "" || strings.HasPrefix(rt.Path, "/debug/pprof") || rt.Path == "/api/v1/events" {
			continue
		}
		p := strings.ReplaceAll(rt.Path, "{name}", "cam")
		p = strings.NewReplacer("{id}", strings.Repeat("0", 32), "{file...}", "x.ts", "{path...}", "x.mp4", "{index}", "0").Replace(p)
		byPassword := s.do(rt.Method, p, "eye", "")
		byToken := s.bearer(rt.Method, p, eye, "")
		assert.NotEqual(t, http.StatusUnauthorized, byToken.code, "%s %s", rt.Method, p)
		assert.Empty(t, byToken.header.Values("WWW-Authenticate"), "%s %s", rt.Method, p)
		assert.Empty(t, byToken.header.Values("Set-Cookie"), "%s %s", rt.Method, p)
		assert.NotRegexp(t, signInTokenRE, byToken.body, "%s %s", rt.Method, p)
		switch rt.Path {
		case pathLogin:
			assert.Equal(t, http.StatusOK, byPassword.code)
			assert.Equal(t, http.StatusForbidden, byToken.code, "a token opens no sign-in")
		case pathLogout:
			assert.Equal(t, byPassword.code, byToken.code)
			eye = s.signIn("eye") // the walk just signed it out
		default:
			assert.Equal(t, byPassword.code, byToken.code, "%s %s", rt.Method, p)
			assert.NotRegexp(t, signInTokenRE, byPassword.body, "%s %s", rt.Method, p)
		}
	}

	// The role is the user's: an editor's token writes, a viewer's does not.
	body := streamJSON("two", "rtmp://src.example/live/two", `{"httpts":true}`)
	assert.Equal(t, http.StatusForbidden, s.bearer(http.MethodPut, "/api/v1/streams/two", eye, body).code)
	res = s.bearer(http.MethodPut, "/api/v1/streams/two", ops, body)
	require.Equal(t, http.StatusCreated, res.code, res.body)
	assert.Equal(t, http.StatusNoContent, s.bearer(http.MethodDelete, "/api/v1/streams/two", ops, "").code)
	// A write by token needs X-Requested-By as any write.
	res = s.raw(http.MethodDelete, "/api/v1/streams/cam", "", "Authorization", "Bearer "+ops)
	assert.Equal(t, http.StatusBadRequest, res.code)

	// The access log names the user of a token as it names a password's.
	found := false
	for line := range strings.SplitSeq(s.logs.String(), "\n") {
		if strings.Contains(line, `"route":"/api/v1/streams/{name}","status":201`) {
			found = true
			assert.Contains(t, line, `"user":"ops"`)
		}
	}
	assert.True(t, found, "no access log line of the write")

	// A sign-out ends that sign-in, and is safe to repeat.
	require.Equal(t, http.StatusNoContent, s.bearer(http.MethodPost, pathLogout, ops, "").code)
	res = s.bearer(http.MethodGet, "/api/v1/me", ops, "")
	require.Equal(t, http.StatusUnauthorized, res.code)
	assert.Equal(t, []string{bearerChallenge}, res.header.Values("WWW-Authenticate"), "never the Basic challenge: no browser dialog")
	assert.Equal(t, http.StatusNoContent, s.bearer(http.MethodPost, pathLogout, ops, "").code)
	assert.Equal(t, http.StatusOK, s.bearer(http.MethodGet, "/api/v1/me", eye, "").code)

	// A request without a Bearer credential gets the Basic challenge, as
	// before: the embedded console of v2.0.1 and every script go on.
	res = s.raw(http.MethodGet, "/api/v1/me", "")
	require.Equal(t, http.StatusUnauthorized, res.code)
	assert.Equal(t, []string{basicChallenge}, res.header.Values("WWW-Authenticate"))
	assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/api/v1/me", "ops", "").code)

	// The token is read from the header only: never from a query, a
	// cookie or the body.
	for name, send := range map[string]func() response{
		"query": func() response { return s.raw(http.MethodGet, "/api/v1/me?token="+eye+"&access_token="+eye, "") },
		"cookie": func() response {
			return s.raw(http.MethodGet, "/api/v1/me", "", "Cookie", "token="+eye+"; session="+eye)
		},
		"header": func() response { return s.raw(http.MethodGet, "/api/v1/me", "", "X-Auth-Token", eye, "X-Api-Key", eye) },
		"basic":  func() response { return s.raw(http.MethodGet, "/api/v1/me", "", "Authorization", "Basic "+eye) },
	} {
		res := send()
		assert.Equal(t, http.StatusUnauthorized, res.code, name)
		assert.Equal(t, []string{basicChallenge}, res.header.Values("WWW-Authenticate"), name)
	}

	// Many forged tokens from one address lock nobody out: a refused token
	// is no failed login, and the user's password still works at once.
	for range 40 {
		res := s.bearer(http.MethodGet, "/api/v1/me", redact.SignInPrefix+strings.Repeat("A", 43), "")
		require.Equal(t, http.StatusUnauthorized, res.code, "never a 429")
	}
	assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/api/v1/me", "ops", "").code)
	assert.Equal(t, http.StatusOK, s.bearer(http.MethodGet, "/api/v1/me", eye, "").code)
	assert.Zero(t, s.metric("openstreamer_api_auth_failures_total"))
	assert.Zero(t, s.metric("openstreamer_api_auth_blocked_total"))
	assert.GreaterOrEqual(t, s.metric("openstreamer_api_sign_in_refused_total"), 41.0)
	assert.Positive(t, s.metric("openstreamer_api_sign_ins"))

	// Nothing of a token is in the log, the metrics, the status or the
	// config, whoever asks.
	for _, tok := range []string{ops, eye} {
		assert.NotContains(t, s.logs.String(), bodyOf(tok))
	}
	assert.NotContains(t, s.logs.String(), redact.SignInPrefix)
	for _, p := range []string{"/metrics", "/api/v1/config", "/api/v1/config/status", "/api/v1/streams", "/api/v1/sessions", "/api/v1/webhooks", "/api/v1/version"} {
		res := s.do(http.MethodGet, p, "ops", "")
		require.Equal(t, http.StatusOK, res.code, p)
		assert.NotContains(t, res.body, redact.SignInPrefix, p)
	}
	assert.NotContains(t, s.fileText(), redact.SignInPrefix)
}

// TestServerSignInCrossOrigin: a console on another, listed origin signs
// in and uses its token with the cors block it needs today and no other
// setting, and an origin that is not listed gets no further than today.
func TestServerSignInCrossOrigin(t *testing.T) {
	const origin, other = "http://127.0.0.1:1", "http://127.0.0.1:2"
	s := testConfig(t, func(su *setup) {
		su.Text = corsYAML(`{origins: ["` + origin + `"]}`)
	})
	preflight := func(from, method, path string) response {
		return s.raw(http.MethodOptions, path, "", "Origin", from,
			"Access-Control-Request-Method", method, "Access-Control-Request-Headers", "authorization, x-requested-by")
	}
	for _, c := range [][2]string{{http.MethodPost, pathLogin}, {http.MethodPost, pathLogout}, {http.MethodGet, "/api/v1/me"}} {
		res := preflight(origin, c[0], c[1])
		require.Equal(t, http.StatusNoContent, res.code, c)
		assert.Equal(t, origin, res.header.Get("Access-Control-Allow-Origin"))
		allowed := strings.ToLower(res.header.Get("Access-Control-Allow-Headers"))
		assert.Contains(t, allowed, "authorization")
		assert.Contains(t, allowed, "x-requested-by")
		assert.Contains(t, res.header.Get("Access-Control-Allow-Methods"), c[0])
		assert.NotEqual(t, "true", res.header.Get("Access-Control-Allow-Credentials"), "no cookie, so no credentials mode")
		res = preflight(other, c[0], c[1])
		assert.Equal(t, http.StatusForbidden, res.code, c)
		assert.Empty(t, res.header.Get("Access-Control-Allow-Origin"))
	}

	res := s.do(http.MethodPost, pathLogin, "ops", "", "Origin", origin)
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.Equal(t, origin, res.header.Get("Access-Control-Allow-Origin"))
	assert.Contains(t, res.header.Values("Vary"), "Origin")
	var doc api.SignedIn
	require.NoError(t, json.Unmarshal([]byte(res.body), &doc))

	res = s.bearer(http.MethodGet, "/api/v1/me", doc.Token, "", "Origin", origin)
	require.Equal(t, http.StatusOK, res.code)
	assert.Equal(t, origin, res.header.Get("Access-Control-Allow-Origin"))

	// From an origin that is not listed the answers carry no
	// Access-Control-Allow-Origin, so a browser hands the page nothing of
	// them: not the token of a sign-in, not a document.
	res = s.do(http.MethodPost, pathLogin, "ops", "", "Origin", other)
	assert.Empty(t, res.header.Get("Access-Control-Allow-Origin"))
	assert.Empty(t, res.header.Get("Access-Control-Allow-Credentials"))
	res = s.bearer(http.MethodGet, "/api/v1/me", doc.Token, "", "Origin", other)
	assert.Empty(t, res.header.Get("Access-Control-Allow-Origin"))

	// A token that ended is a 401 the page can read (the status and the
	// error, with the origin allowed), and no dialog: the Bearer challenge.
	require.Equal(t, http.StatusNoContent, s.bearer(http.MethodPost, pathLogout, doc.Token, "", "Origin", origin).code)
	res = s.bearer(http.MethodGet, "/api/v1/me", doc.Token, "", "Origin", origin)
	require.Equal(t, http.StatusUnauthorized, res.code)
	assert.Equal(t, origin, res.header.Get("Access-Control-Allow-Origin"))
	assert.Equal(t, []string{bearerChallenge}, res.header.Values("WWW-Authenticate"))
	assert.Contains(t, res.body, `"code":"unauthorized"`)
}

// TestServerTokenKinds: a sign-in token plays and publishes nothing, and a
// play or a publish token is no credential of the API.
func TestServerTokenKinds(t *testing.T) {
	s, _ := apServer(t, baseText(
		"  - name: sec\n    inputs:\n      - url: \"publish://\"\n    outputs: {httpts: true, hls: true, play_auth: true}\n")+
		sessionsYAML(secretOne))
	signIn := s.signIn("ops")
	play, publish := playToken(t, secretOne, "sec"), publishToken(t, "sec")
	res := s.do(http.MethodPost, "/api/v1/streams/sec/token", "ops", `{"ttl_sec": 600}`)
	require.Equal(t, http.StatusOK, res.code, res.body)
	var minted struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal([]byte(res.body), &minted))

	// A play, a publish and a minted token as the API's Bearer credential:
	// each is a 401, on a read, on a write and on the two sign-in routes.
	for name, tok := range map[string]string{"play": play, "publish": publish, "minted": minted.Token} {
		assert.False(t, auth.SignInToken(tok), name)
		for _, c := range [][2]string{
			{http.MethodGet, "/api/v1/me"},
			{http.MethodGet, "/api/v1/streams"},
			{http.MethodDelete, "/api/v1/streams/sec"},
			{http.MethodPost, "/api/v1/streams/sec/token"},
			{http.MethodPost, pathLogin},
			{http.MethodPost, pathLogout},
		} {
			res := s.bearer(c[0], c[1], tok, "")
			require.Equal(t, http.StatusUnauthorized, res.code, "%s as the credential of %v", name, c)
			assert.Equal(t, []string{bearerChallenge}, res.header.Values("WWW-Authenticate"))
		}
		// Nor as a password, nor in the query the media listener reads it from.
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+s.Addrs().API+"/api/v1/me?token="+url.QueryEscape(tok), nil)
		require.NoError(t, err)
		req.SetBasicAuth("ops", tok)
		r, err := client.Do(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, r.StatusCode, name)
	}
	assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/api/v1/streams/sec", "ops", "").code, "nothing was deleted")

	// The sign-in token in a play token's place: the form itself is
	// refused, under any secret, for any action.
	for _, action := range []token.Action{token.Play, token.Publish} {
		_, err := token.Verify([]byte(secretOne), action, "sec", signIn, time.Now())
		require.ErrorIs(t, err, token.ErrMalformed)
	}
	// A publisher with the sign-in token is refused; one with a publish
	// token is taken.
	base := "rtmp://" + s.Addrs().RTMP + "/live/sec"
	_, err := tryRTMP(t, base+"?token="+signIn, rtmp.Config{})
	require.Error(t, err, "a sign-in token publishes nothing")
	pushRTMP(t, base+"?token="+publish, rtmp.Config{})
	require.Eventually(t, func() bool {
		return s.mediaGet(withToken("/live/sec/hls/index.m3u8", play)) == http.StatusOK
	}, waitFor, 50*time.Millisecond, "the protected stream is not served with a play token")

	// A viewer with the sign-in token is refused on the media listener,
	// wherever it puts it; the media listener reads no Authorization header.
	const ts, hls = "/live/sec/stream.ts", "/live/sec/hls/index.m3u8"
	none := s.mediaGet(hls)
	assert.Equal(t, http.StatusForbidden, none)
	assert.Equal(t, none, s.mediaGet(withToken(hls, signIn)))
	assert.Equal(t, http.StatusForbidden, s.playTS(withToken(ts, signIn)).code)
	assert.Equal(t, http.StatusForbidden, s.playTS(ts, "Authorization", "Bearer "+signIn).code)
	assert.Equal(t, http.StatusForbidden, s.playTS(ts, "Authorization", "Bearer "+play).code, "nor a play token from that header")
	s.playsTS(withToken(ts, play))
	// The API is not on the media listener at all.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+s.Addrs().HTTP+"/api/v1/me", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+signIn)
	r, err := client.Do(req)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, r.Body)
	_ = r.Body.Close()
	assert.Equal(t, http.StatusNotFound, r.StatusCode)

	// After all of it the sign-in is still good, and nothing of it was
	// written: not in the log, the sessions, the metrics.
	assert.Equal(t, http.StatusOK, s.bearer(http.MethodGet, "/api/v1/me", signIn, "").code)
	assert.NotContains(t, s.logs.String(), bodyOf(signIn))
	assert.NotContains(t, s.logs.String(), redact.SignInPrefix)
	for _, p := range []string{"/api/v1/sessions", "/metrics", "/api/v1/streams/sec/status"} {
		res := s.do(http.MethodGet, p, "ops", "")
		require.Equal(t, http.StatusOK, res.code, p)
		assert.NotContains(t, res.body, redact.SignInPrefix, p)
	}
}

// TestServerSignInEndsWithItsUser: a sign-in dies with the request that
// changes its user's password, role or streams list or removes the user,
// through the API's edit and through a reload of a hand-edited file, and
// the sign-ins of the users that did not change live on.
func TestServerSignInEndsWithItsUser(t *testing.T) {
	s := testConfig(t, nil)
	rest := strings.SplitN(baseText(), "users:\n", 2)
	head, tail := rest[0], "streams: []\n"
	text := func(users string) string { return head + users + tail }
	require.Equal(t, baseText(), text(usersYAML()))
	const newPW = "another-password-2"
	good := func(tok string) bool {
		s.t.Helper()
		res := s.bearer(http.MethodGet, "/api/v1/me", tok, "")
		if res.code == http.StatusUnauthorized {
			assert.Equal(t, []string{bearerChallenge}, res.header.Values("WWW-Authenticate"))
			return false
		}
		require.Equal(t, http.StatusOK, res.code, res.body)
		return true
	}
	bot := "  - name: bot\n    role: token\n    password: \"" + hashOf(newPW) + "\"\n"

	// By the API's edit, sent with the editor's own token: the answer of
	// the edit is the last one that token gets.
	ops, ops2, eye := s.signIn("ops"), s.signIn("ops"), s.signIn("eye")
	feed := s.openFeed("", "", "Authorization", "Bearer "+eye)
	_, etag := s.ConfigText()
	res := s.bearer(http.MethodPut, "/api/v1/config", ops, text(usersText(newPW)), "Content-Type", "application/yaml", "If-Match", etag)
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.False(t, good(ops), "dead with the edit that changed the password")
	assert.False(t, good(ops2), "every sign-in of that user")
	assert.True(t, good(eye), "the user that did not change stays signed in")
	// The event feed follows the rule of a changed password: it ends at
	// its next keep-alive after the users were replaced, whoever opened it.
	select {
	case <-feed.done:
	case <-time.After(20 * time.Second):
		require.Fail(t, "the feed outlived the replaced users")
	}
	// The old password opens nothing, the new one does.
	assert.Equal(t, http.StatusUnauthorized, s.do(http.MethodPost, pathLogin, "ops", "").code)
	req := func(method, path, pw, body string, hdr ...string) response {
		s.t.Helper()
		r, err := http.NewRequestWithContext(context.Background(), method, "http://"+s.Addrs().API+path, strings.NewReader(body))
		require.NoError(t, err)
		r.SetBasicAuth("ops", pw)
		r.Header.Set("X-Requested-By", "test")
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		out, err := client.Do(r)
		require.NoError(t, err)
		defer out.Body.Close()
		b, err := io.ReadAll(out.Body)
		require.NoError(t, err)
		return response{code: out.StatusCode, body: string(b), header: out.Header}
	}
	res = req(http.MethodPost, pathLogin, newPW, "")
	require.Equal(t, http.StatusOK, res.code, res.body)
	var doc api.SignedIn
	require.NoError(t, json.Unmarshal([]byte(res.body), &doc))
	ops = doc.Token
	require.True(t, good(ops))

	// The password changed back, by a hand edit and a reload: the sign-in
	// of the password in between is dead, and the one from before the
	// first change does not come back.
	s.handEdit(text(usersYAML()))
	require.True(t, good(ops), "an edit of the file is nothing until the reload")
	res = s.bearer(http.MethodPost, "/api/v1/reload", ops, "")
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.False(t, good(ops), "dead with the reload")
	assert.False(t, good(ops2), "a password changed back revives nothing")
	assert.True(t, good(eye))

	// A user added, and nothing else: nobody is signed out.
	ops = s.signIn("ops")
	require.Equal(t, http.StatusOK, s.putConfig(text(usersText(editorPW, bot))).code)
	assert.True(t, good(ops))
	assert.True(t, good(eye))

	// The role: eye becomes an editor, and its viewer's sign-in is dead.
	promoted := strings.Replace(usersText(editorPW, bot), "role: viewer", "role: editor", 1)
	require.Equal(t, http.StatusOK, s.putConfig(text(promoted)).code)
	assert.False(t, good(eye), "a changed role")
	assert.True(t, good(ops))
	eye = s.signIn("eye")
	require.Equal(t, http.StatusOK, s.bearer(http.MethodGet, "/api/v1/config", eye, "").code, "the new sign-in has the new role")

	// The streams list: by a reload.
	limited := strings.Replace(promoted, "role: editor\n    password: \""+hashOf(viewerPW)+"\"\n",
		"role: editor\n    streams: [cam]\n    password: \""+hashOf(viewerPW)+"\"\n", 1)
	require.NotEqual(t, promoted, limited)
	s.handEdit(text(limited))
	require.Equal(t, http.StatusOK, s.do(http.MethodPost, "/api/v1/reload", "ops", "").code)
	assert.False(t, good(eye), "a changed streams list")
	assert.True(t, good(ops))
	eye = s.signIn("eye")

	// The user removed.
	require.Equal(t, http.StatusOK, s.putConfig(text(usersText(editorPW))).code)
	assert.True(t, good(ops))
	assert.False(t, good(eye), "eye is a viewer again: a changed role and list")
	removed := "users:\n  - name: ops\n    role: editor\n    password: \"" + hashOf(editorPW) + "\"\n"
	eye = s.signIn("eye")
	require.Equal(t, http.StatusOK, s.putConfig(text(removed)).code)
	assert.False(t, good(eye), "a removed user")
	assert.True(t, good(ops))
	assert.InDelta(t, 1, s.metric("openstreamer_api_sign_ins"), 0, "only the one of ops is left")

	// A reload that the server refuses changes nothing: nobody signed out.
	s.handEdit("version: 1\nnot yaml: [")
	assert.NotEqual(t, http.StatusOK, s.do(http.MethodPost, "/api/v1/reload", "ops", "").code)
	assert.True(t, good(ops))
	assert.NotContains(t, s.logs.String(), redact.SignInPrefix)
}

// TestServerSignInEndsWithTheApply: the apply itself ends a sign-in, not
// the next request that sends its token: a password changed by one reload
// and changed back by the next, with no request in between, revives
// nothing.
func TestServerSignInEndsWithTheApply(t *testing.T) {
	s := testConfig(t, nil)
	ops, eye := s.signIn("ops"), s.signIn("eye")
	before := s.fileText()
	changed := strings.Replace(before, usersYAML(), usersText("another-password-2"), 1)
	require.NotEqual(t, before, changed)
	for _, text := range []string{changed, before} {
		s.handEdit(text)
		_, err := s.Reload(context.Background())
		require.NoError(t, err)
	}
	res := s.bearer(http.MethodGet, "/api/v1/me", ops, "")
	assert.Equal(t, http.StatusUnauthorized, res.code, "a password changed back revives nothing")
	assert.Equal(t, []string{bearerChallenge}, res.header.Values("WWW-Authenticate"))
	assert.Equal(t, http.StatusOK, s.bearer(http.MethodGet, "/api/v1/me", eye, "").code, "the user that did not change")
	assert.Equal(t, http.StatusOK, s.do(http.MethodPost, pathLogin, "ops", "").code, "the password itself works again")
}

// TestServerRestartSignsOut: the sign-ins are in memory only, so a token
// of one run of the server is nothing to the next.
func TestServerRestartSignsOut(t *testing.T) {
	first := testConfig(t, nil)
	tok := first.signIn("ops")
	require.Equal(t, http.StatusOK, first.bearer(http.MethodGet, "/api/v1/me", tok, "").code)
	before := first.fileText()
	first.stop()
	assert.Equal(t, before, first.fileText(), "a sign-in writes nothing to the config file")

	second := testConfig(t, nil)
	res := second.bearer(http.MethodGet, "/api/v1/me", tok, "")
	require.Equal(t, http.StatusUnauthorized, res.code)
	assert.Equal(t, []string{bearerChallenge}, res.header.Values("WWW-Authenticate"))
	assert.Equal(t, http.StatusOK, second.do(http.MethodGet, "/api/v1/me", "ops", "").code)
}
