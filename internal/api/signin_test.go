package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

// bearerRealm is the challenge of every 401 that answers a Bearer
// credential.
const bearerRealm = `Bearer realm="openstreamer", error="invalid_token"`

// pathVersion is a route that asks the backend nothing.
const pathVersion = "/api/v1/version"

// signInTokenRE finds a sign-in token, whole or cut, in a text.
var signInTokenRE = regexp.MustCompile(redact.SignInPrefix + `[A-Za-z0-9_-]{20,}`)

// forgedToken has the form of a sign-in token and was never issued.
var forgedToken = redact.SignInPrefix + strings.Repeat("A", 43)

func bearerOf(tok string) reqOpt { return hdr("Authorization", "Bearer "+tok) }

// signIn signs user in with its password and returns the answer's token.
func (e *env) signIn(user, pass string, more ...reqOpt) string {
	e.t.Helper()
	rec := e.do(http.MethodPost, pathLogin, with(more, basic(user, pass), xrb)...)
	require.Equal(e.t, http.StatusOK, rec.Code, rec.Body.String())
	var doc SignedIn
	require.NoError(e.t, json.Unmarshal(rec.Body.Bytes(), &doc))
	require.True(e.t, auth.SignInToken(doc.Token), "the answer holds a sign-in token")
	return doc.Token
}

func TestSignIn(t *testing.T) {
	e := newEnv(t)
	e.api.opt.Version = "v-test"
	// A clock with a fraction of a second: the answer's expiry has none.
	e.clock.Advance(250 * time.Millisecond)
	rec := e.do(http.MethodPost, pathLogin, editor...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"), "the answer that holds the token")
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	assert.Empty(t, rec.Header().Values("Set-Cookie"), "no cookie anywhere")
	assert.Empty(t, rec.Header().Values("WWW-Authenticate"))
	assert.Empty(t, rec.Header().Values("Location"))

	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
	assert.Len(t, raw, 4, "token, expires_at, idle_sec and me: %s", rec.Body.String())
	var doc SignedIn
	dec := json.NewDecoder(strings.NewReader(rec.Body.String()))
	dec.DisallowUnknownFields()
	require.NoError(t, dec.Decode(&doc))
	require.True(t, auth.SignInToken(doc.Token))
	want := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC).Add(auth.SignInLife)
	assert.JSONEq(t, `"`+want.Format(time.RFC3339)+`"`, string(raw["expires_at"]), "7 days from now, to the second, in UTC")
	assert.Equal(t, 12*60*60, doc.IdleSec)

	// me is what GET /api/v1/me answers, to the same credentials and to
	// the token.
	me := e.do(http.MethodGet, pathMe, editor...)
	require.Equal(t, http.StatusOK, me.Code)
	assert.JSONEq(t, me.Body.String(), string(raw["me"]))
	byToken := e.do(http.MethodGet, pathMe, bearerOf(doc.Token))
	require.Equal(t, http.StatusOK, byToken.Code, byToken.Body.String())
	assert.JSONEq(t, me.Body.String(), byToken.Body.String())

	// Every sign-in makes a new value, and the earlier one stays good.
	second := e.signIn("ops", edPass)
	assert.NotEqual(t, doc.Token, second)
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathMe, bearerOf(doc.Token)).Code)
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathMe, bearerOf(second)).Code)

	// Wrong or no credentials sign nobody in, and are a failed login as
	// on any route.
	auth.WarmDummy()
	t.Cleanup(auth.SetHashHook(func(func() []byte) []byte { return nil }))
	for name, cred := range map[string]reqOpt{
		"none":           func(*http.Request) {},
		"wrong password": basic("eye", "wrong password 1"),
		"unknown user":   basic("nobody", edPass),
	} {
		rec := e.do(http.MethodPost, pathLogin, cred, xrb, from("10.9.0.1:1"))
		require.Equal(t, http.StatusUnauthorized, rec.Code, name)
		assert.Equal(t, []string{realm}, rec.Header().Values("WWW-Authenticate"), name)
		assert.NotContains(t, rec.Body.String(), redact.SignInPrefix, name)
	}
	assert.Equal(t, 2, e.api.signIns.Len())
}

// TestSignInTokenIsEveryRoutesCredential: each route answers a sign-in
// token as it answers the name and password of the same user, for each of
// the three roles.
func TestSignInTokenIsEveryRoutesCredential(t *testing.T) {
	e := newEnv(t)
	e.setUsers(tokenUser("backend", "cam"))
	for _, who := range []struct{ user, pass string }{{"ops", edPass}, {"eye", viPass}, {"backend", tokPass}} {
		tok := e.signIn(who.user, who.pass)
		for _, rt := range Routes() {
			if strings.HasPrefix(rt.Path, pathPprof) && rt.Path != pathPprof {
				continue // the profiles take a second each
			}
			if rt.Path == pathLogin || rt.Path == pathLogout {
				continue // TestSignInNeedsThePassword, TestSignOut
			}
			target, opts := routeRequest(rt)
			e.seedCam()
			e.be.reset()
			byPassword := e.do(rt.Method, target, with(opts, basic(who.user, who.pass), xrb)...)
			viaPassword := e.be.callList()
			e.seedCam()
			e.be.reset()
			byToken := e.do(rt.Method, target, with(opts, bearerOf(tok), xrb)...)
			what := fmt.Sprintf("%s %s as %s", rt.Method, target, who.user)
			assert.Equal(t, byPassword.Code, byToken.Code, what)
			assert.Equal(t, viaPassword, e.be.callList(), what)
			if byPassword.Code >= 400 {
				assert.JSONEq(t, byPassword.Body.String(), byToken.Body.String(), what)
			}
			// A write needs the header with a token too.
			if rt.Method != http.MethodGet {
				rec := e.do(rt.Method, target, with(opts, bearerOf(tok))...)
				assert.Equal(t, http.StatusBadRequest, rec.Code, what)
			}
		}
		// The mint list limits a token as it limits the password.
		if who.user == "backend" {
			e.seedCam()
			other := strings.ReplaceAll(pathToken, "{name}", "other")
			assert.Equal(t, http.StatusForbidden, e.do(http.MethodPost, other, bearerOf(tok), xrb).Code)
			assert.Equal(t, http.StatusForbidden, e.do(http.MethodPost, other, basic(who.user, who.pass), xrb).Code)
			cam := strings.ReplaceAll(pathToken, "{name}", "cam")
			assert.Equal(t, http.StatusOK, e.do(http.MethodPost, cam, bearerOf(tok), xrb).Code)
		}
		// ?secrets=1 is a 400 with a token too.
		if who.user != "backend" {
			assert.Equal(t, http.StatusBadRequest, e.do(http.MethodGet, "/api/v1/streams?secrets=1", bearerOf(tok)).Code)
		}
	}
}

// TestSignInNeedsThePassword: a sign-in token cannot open another sign-in.
func TestSignInNeedsThePassword(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn("ops", edPass)
	e.be.reset()
	rec := e.do(http.MethodPost, pathLogin, bearerOf(tok), xrb)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	doc := errOf(t, rec)
	assert.Equal(t, codeForbidden, doc.Code)
	assert.Equal(t, "a sign-in token opens no sign-in: send the name and the password", doc.Message)
	assert.NotContains(t, rec.Body.String(), redact.SignInPrefix)
	assert.Equal(t, 1, e.api.signIns.Len())
	assert.Empty(t, e.be.callList(), "nothing was read for it")
	// The token is still good, and a forged one is a 401 here as anywhere.
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathVersion, bearerOf(tok)).Code)
	rec = e.do(http.MethodPost, pathLogin, bearerOf(forgedToken), xrb)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, []string{bearerRealm}, rec.Header().Values("WWW-Authenticate"))
}

func TestSignOut(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn("ops", edPass)
	other := e.signIn("ops", edPass)
	eye := e.signIn("eye", viPass)
	e.be.reset()

	// The header a write needs comes first, and nothing ends without it.
	rec := e.do(http.MethodPost, pathLogout, bearerOf(tok))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, http.StatusOK, e.do(http.MethodGet, pathVersion, bearerOf(tok)).Code)

	for i := range 3 {
		rec = e.do(http.MethodPost, pathLogout, bearerOf(tok), xrb)
		require.Equal(t, http.StatusNoContent, rec.Code, "sign-out %d: %s", i+1, rec.Body.String())
		assert.Empty(t, rec.Body.String())
		assert.Empty(t, rec.Header().Values("WWW-Authenticate"))
		assert.Empty(t, rec.Header().Values("Set-Cookie"))
	}
	rec = e.do(http.MethodGet, pathVersion, bearerOf(tok))
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "the token is dead at once")
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathVersion, bearerOf(other)).Code, "only the sign-in of the token that called")
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathVersion, bearerOf(eye)).Code)
	assert.Equal(t, 2, e.api.signIns.Len())

	// A token that was never issued is answered as one that ended: the
	// answer tells nothing. A text that is no token is a 401.
	assert.Equal(t, http.StatusNoContent, e.do(http.MethodPost, pathLogout, bearerOf(forgedToken), xrb).Code)
	for _, text := range []string{"", "x", forgedToken[1:], forgedToken + "A", "1767225600." + strings.Repeat("s", 43)} {
		rec = e.do(http.MethodPost, pathLogout, bearerOf(text), xrb)
		assert.Equal(t, http.StatusUnauthorized, rec.Code, text)
		assert.Equal(t, []string{bearerRealm}, rec.Header().Values("WWW-Authenticate"), text)
	}
	// A dead token signs out of nothing else: only this route answers it.
	assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodPost, "/api/v1/reload", bearerOf(tok), xrb).Code)

	// The name and password have no sign-in to end: nothing ends.
	rec = e.do(http.MethodPost, pathLogout, editor...)
	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathVersion, bearerOf(other)).Code)
	assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodPost, pathLogout, xrb).Code)
	assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodPost, pathLogout, basic("ops", "wrong password 1"), xrb).Code)
	assert.Equal(t, 2, e.api.signIns.Len())
	assert.Empty(t, e.be.callList(), "a sign-out reads nothing")
}

// TestBearerChallenge: a 401 that answers a Bearer credential carries the
// Bearer challenge and never the Basic one, which is what makes a browser
// open its own login dialog over a page.
func TestBearerChallenge(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	hashes := countHashes(t)
	expired := e.signIn("ops", edPass)
	ended := e.signIn("ops", edPass)
	require.Equal(t, http.StatusNoContent, e.do(http.MethodPost, pathLogout, bearerOf(ended), xrb).Code)
	e.clock.Advance(auth.SignInIdle)
	play, err := token.Sign([]byte(strings.Repeat("k", 32)), token.Claims{
		Action: token.Play, Stream: "cam", Expires: e.clock.Now().Add(time.Hour),
	})
	require.NoError(t, err)
	before := hashes.Load()
	e.be.reset()
	for name, value := range map[string]string{
		"forged":            "Bearer " + forgedToken,
		"expired":           "Bearer " + expired,
		"signed out":        "Bearer " + ended,
		"no token":          "Bearer ",
		"the scheme alone":  "Bearer",
		"not a token":       "Bearer x",
		"two spaces":        "Bearer  " + forgedToken,
		"a trailing space":  "Bearer " + forgedToken + " ",
		"lower case":        "bearer " + forgedToken,
		"upper case":        "BEARER " + forgedToken,
		"a play token":      "Bearer " + play,
		"a password":        "Bearer " + edPass,
		"Basic's base64":    "Bearer b3BzOmVkaXRvciBwYXNzd29yZCAx",
		"a token and more":  "Bearer " + forgedToken + ", Basic b3BzOng=",
		"a very long token": "Bearer " + redact.SignInPrefix + strings.Repeat("A", 1<<16),
	} {
		for _, rt := range []Route{
			{http.MethodGet, pathMe, auth.Viewer, true},
			{http.MethodGet, "/api/v1/streams", auth.Viewer, false},
			{http.MethodPost, "/api/v1/reload", auth.Editor, false},
			{http.MethodPost, pathLogin, auth.Viewer, true},
			{http.MethodGet, pathEvents, auth.Viewer, false},
			{http.MethodGet, "/metrics", auth.Viewer, false},
		} {
			rec := e.do(rt.Method, rt.Path, hdr("Authorization", value), xrb, from("10.8.0.1:1"))
			what := name + ": " + rt.Method + " " + rt.Path
			require.Equal(t, http.StatusUnauthorized, rec.Code, what)
			assert.Equal(t, []string{bearerRealm}, rec.Header().Values("WWW-Authenticate"), what)
			doc := errOf(t, rec)
			assert.Equal(t, codeUnauthorized, doc.Code, what)
			assert.Equal(t, "the sign-in token is not valid: sign in again", doc.Message, "one text, whatever is wrong: "+what)
			assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"), what)
		}
	}
	assert.Equal(t, before, hashes.Load(), "no password was verified for a token")
	assert.Empty(t, e.be.callList())

	// What is no Bearer credential keeps the Basic challenge, as before.
	for name, cred := range map[string]reqOpt{
		"none":        func(*http.Request) {},
		"Basic":       hdr("Authorization", "Basic !!!"),
		"Negotiate":   hdr("Authorization", "Negotiate "+forgedToken),
		"the token":   hdr("Authorization", forgedToken),
		"BearerToken": hdr("Authorization", "Bearer"+forgedToken),
	} {
		rec := e.do(http.MethodGet, pathMe, cred)
		require.Equal(t, http.StatusUnauthorized, rec.Code, name)
		assert.Equal(t, []string{realm}, rec.Header().Values("WWW-Authenticate"), name)
		assert.Equal(t, "credentials are required", errOf(t, rec).Message, name)
	}
	// A second Authorization header is not read: the first decides.
	live := e.signIn("ops", edPass)
	rec := e.do(http.MethodGet, pathMe, func(r *http.Request) {
		r.Header.Add("Authorization", "Bearer "+forgedToken)
		r.Header.Add("Authorization", "Bearer "+live)
	})
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

// TestSignInTokenOnlyInTheHeader: the token is taken from the
// Authorization header and from nowhere else: not from a query, a cookie,
// another header, a body or the Basic credentials.
func TestSignInTokenOnlyInTheHeader(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	tok := e.signIn("ops", edPass)
	require.Equal(t, http.StatusOK, e.do(http.MethodGet, pathMe, bearerOf(tok)).Code)
	e.be.reset()
	// From here on no password verifies: the login of ops is remembered.
	auth.WarmDummy()
	t.Cleanup(auth.SetHashHook(func(func() []byte) []byte { return nil }))
	n := 0
	addr := func() reqOpt { n++; return from(fmt.Sprintf("10.7.%d.%d:1", n/250, n%250+1)) }
	for _, key := range []string{"token", "access_token", "bearer", "authorization", "Authorization", "session", "signin", "key"} {
		rec := e.do(http.MethodGet, pathMe+"?"+key+"="+url.QueryEscape(tok), addr())
		assert.Equal(t, http.StatusUnauthorized, rec.Code, "the query key %s", key)
		assert.Equal(t, []string{realm}, rec.Header().Values("WWW-Authenticate"))
		rec = e.do(http.MethodGet, pathMe+"?"+key+"="+url.QueryEscape("Bearer "+tok), addr())
		assert.Equal(t, http.StatusUnauthorized, rec.Code, "the query key %s with the scheme", key)
		for _, cookie := range []string{key + "=" + tok, key + "=Bearer " + tok, key + `="` + tok + `"`} {
			rec = e.do(http.MethodGet, pathMe, hdr("Cookie", cookie), addr())
			assert.Equal(t, http.StatusUnauthorized, rec.Code, "the cookie %s", key)
		}
	}
	for _, h := range []string{"X-Auth-Token", "X-Api-Key", "Proxy-Authorization", "X-Authorization", "Token", "X-Requested-By"} {
		for _, v := range []string{tok, "Bearer " + tok} {
			assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodGet, pathMe, hdr(h, v), addr()).Code, h)
		}
	}
	// As a form or a JSON body of a write.
	for _, b := range []reqOpt{
		body("application/x-www-form-urlencoded", []byte("access_token="+tok)),
		body("application/json", []byte(`{"token":"`+tok+`"}`)),
	} {
		assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodPost, "/api/v1/reload", b, xrb, addr()).Code)
	}
	// As the name or the password of Basic credentials: a failed login.
	assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodGet, pathMe, basic("ops", tok), addr()).Code)
	assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodGet, pathMe, basic(tok, edPass), addr()).Code)
	assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodGet, pathMe, basic(tok, ""), addr()).Code)
	assert.Empty(t, e.be.callList(), "none of them reached a handler")

	// No answer of the API sets a cookie or sends the token back: not the
	// routes' own, not a refusal.
	for _, rt := range Routes() {
		if strings.HasPrefix(rt.Path, pathPprof) && rt.Path != pathPprof {
			continue
		}
		if rt.Path == pathLogin {
			continue
		}
		target, opts := routeRequest(rt)
		tok := e.signIn("ops", edPass) // one for each route: the walk signs out too
		for _, cred := range []reqOpt{bearerOf(tok), bearerOf(forgedToken), basic("ops", edPass), func(*http.Request) {}} {
			e.seedCam()
			rec := e.do(rt.Method, target, with(opts, cred, xrb, addr())...)
			what := rt.Method + " " + target
			assert.Empty(t, rec.Header().Values("Set-Cookie"), what)
			// (The OpenAPI document holds the prefix, in the pattern of
			// the token's form; no token matches that text.)
			assert.NotRegexp(t, signInTokenRE, rec.Body.String(), what)
			for k, vs := range rec.Header() {
				assert.NotContains(t, strings.Join(vs, "\n"), redact.SignInPrefix, "%s: the header %s", what, k)
			}
		}
	}
}

// TestSignInTokenNeverWritten: the token is in the one answer that issued
// it and in no log line, metric or error, whatever a client does with it.
func TestSignInTokenNeverWritten(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	tok := e.signIn("ops", edPass, from("203.0.113.9:4000"))
	secret := strings.TrimPrefix(tok, redact.SignInPrefix)
	// From here on no password verifies: the login of ops is remembered.
	auth.WarmDummy()
	t.Cleanup(auth.SetHashHook(func(func() []byte) []byte { return nil }))

	require.Equal(t, http.StatusOK, e.do(http.MethodGet, "/api/v1/streams/cam", bearerOf(tok), from("203.0.113.9:4001")).Code)
	// The token where a client should never put it: each place the server
	// may quote.
	e.do(http.MethodGet, "/api/v1/streams/"+tok, bearerOf(tok))
	e.do(http.MethodGet, "/api/v1/assets/"+tok, bearerOf(tok))
	e.do(http.MethodGet, "/api/v1/sessions/"+tok, bearerOf(tok))
	e.do(http.MethodGet, "/api/v1/nothing/"+tok, bearerOf(tok))
	e.do(http.MethodGet, "/api/v1/streams?secrets="+tok, bearerOf(tok))
	e.do(http.MethodGet, "/api/v1/events?types="+tok+"&last_id="+tok, bearerOf(tok))
	e.do(http.MethodGet, "/api/v1/sessions?stream="+tok+"&"+tok+"=1", bearerOf(tok))
	e.do(http.MethodPut, "/api/v1/streams/cam", bearerOf(tok), xrb, body("application/json", []byte(`{"`+tok+`":1}`)))
	e.do(http.MethodPut, "/api/v1/streams/cam", bearerOf(tok), xrb, body("application/json", []byte(`{"name":"`+tok+`"}`)))
	rec := e.do(http.MethodPost, strings.ReplaceAll(pathToken, "{name}", "cam"), bearerOf(tok), xrb, body("application/json", []byte(`{"id":"`+tok+`"}`)))
	assert.Equal(t, http.StatusBadRequest, rec.Code, "no play token holds a sign-in token as its ID")
	assert.NotContains(t, rec.Body.String(), redact.SignInPrefix)
	e.do(http.MethodGet, pathMe, basic(tok, "some password 1"), from("203.0.113.9:4002")) // a failed login is logged with its name
	e.do(http.MethodGet, pathMe, basic("ops", tok), from("203.0.113.9:4003"))
	e.do(http.MethodGet, pathMe, bearerOf(forgedToken))
	e.do(http.MethodGet, pathMe, hdr("Authorization", "Bearer "+tok+"x"))
	e.do(http.MethodPost, pathLogin, bearerOf(tok), xrb)
	e.do(http.MethodPost, pathLogout, bearerOf(tok), xrb)
	e.do(http.MethodGet, pathMe, bearerOf(tok))

	logs := e.logs.String()
	require.Contains(t, logs, "api: failed login", "the failed login was logged")
	var metricsText strings.Builder
	for _, s := range e.samples() {
		fmt.Fprintln(&metricsText, s.Name, s.Labels, s.Value)
	}
	for what, text := range map[string]string{"the log": logs, "the metrics": metricsText.String()} {
		assert.NotContains(t, text, tok, what)
		assert.NotContains(t, text, secret, what)
		assert.NotContains(t, text, secret[:12], what)
		assert.NotContains(t, text, redact.SignInPrefix+secret[:4], what)
		assert.NotContains(t, text, "Bearer", what)
		assert.NotContains(t, text, forgedToken, what)
	}
	// The access log names the user of a token as it names a password's.
	lines := e.logs.lines(t, "api: request")
	require.GreaterOrEqual(t, len(lines), 3)
	assert.Equal(t, "ops", lines[0]["user"], "the sign-in")
	assert.Equal(t, "ops", lines[1]["user"], "the request by token")
	assert.Equal(t, "203.0.113.9:4001", lines[1]["remote"])
	assert.InDelta(t, 200, lines[1]["status"], 0)
	last := lines[len(lines)-1]
	assert.InDelta(t, 401, last["status"], 0)
	assert.NotContains(t, last, "user", "a refused token names nobody")
	// A line has the fields it had before there were tokens, and no other.
	for _, l := range lines {
		for k := range l {
			assert.Contains(t, []string{"time", "level", "msg", "method", "route", "status", "duration", "remote", "user"}, k)
		}
	}
}

// TestSignInTokenScrubbedFromErrors: an error text that quotes a token is
// written masked, as a log line is.
func TestSignInTokenScrubbedFromErrors(t *testing.T) {
	rec := httptest.NewRecorder()
	writeError(rec, http.StatusBadRequest, codeBadRequest, "no stream named "+forgedToken, []string{"entry " + forgedToken + " is refused"})
	assert.NotContains(t, rec.Body.String(), redact.SignInPrefix)
	assert.Contains(t, rec.Body.String(), "no stream named xxxxx")
	assert.Equal(t, "panic: xxxxx", logging.Scrub("panic: "+forgedToken))
}

// TestForgedTokenIsNotThrottled: a token that is not valid is refused and
// charged to nobody. A guess of 256 bits needs no limit, and a limit by
// address would lock out the browser whose sign-in expired, and everyone
// behind its address, at its next few polls.
func TestForgedTokenIsNotThrottled(t *testing.T) {
	e := newEnv(t)
	hashes := countHashes(t)
	const addr = "198.51.100.7:5000"
	expired := e.signIn("ops", edPass, from(addr))
	before := hashes.Load()
	e.clock.Advance(auth.SignInIdle)
	for i := range 300 {
		tok := expired
		if i%2 == 1 {
			tok = redact.SignInPrefix + fmt.Sprintf("%043d", i)
		}
		rec := e.do(http.MethodGet, "/api/v1/status", bearerOf(tok), from(addr))
		require.Equal(t, http.StatusUnauthorized, rec.Code, "request %d", i+1)
		require.Empty(t, rec.Header().Get("Retry-After"))
		e.clock.Advance(100 * time.Millisecond)
	}
	assert.Equal(t, before, hashes.Load(), "a refused token costs no PBKDF2")
	assert.Equal(t, 5, e.free(addr, "ops"), "nothing was counted against the address and the name")
	assert.Equal(t, 5, e.free(addr, ""), "nor against the address alone")
	assert.Zero(t, e.counter("openstreamer_api_auth_failures_total"))
	assert.Zero(t, e.counter("openstreamer_api_auth_blocked_total"))
	assert.InDelta(t, 300, e.counter("openstreamer_api_sign_in_refused_total"), 0)
	assert.Empty(t, e.logs.lines(t, "api: failed login"), "an expired sign-in is no failed login")

	// The browser signs in again from that address at once, and others
	// behind it were never held back.
	tok := e.signIn("ops", edPass, from(addr))
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathMe, bearerOf(tok), from(addr)).Code)
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathMe, basic("eye", viPass), from(addr)).Code)

	// A blocked name and address does not block the sign-in it holds: the
	// token is no login attempt.
	auth.WarmDummy()
	t.Cleanup(auth.SetHashHook(func(func() []byte) []byte { return nil }))
	for range 6 {
		e.do(http.MethodGet, pathMe, basic("eye", "wrong password 1"), from(addr))
	}
	require.Equal(t, http.StatusTooManyRequests, e.do(http.MethodGet, pathMe, basic("eye", "wrong password 1"), from(addr)).Code)
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathMe, bearerOf(tok), from(addr)).Code)
}

// TestSignInLimits: 12 hours without a request, 7 days in all. A request
// of any kind counts, a page's own poll included.
func TestSignInLimits(t *testing.T) {
	e := newEnv(t)
	idle := e.signIn("ops", edPass)
	polled := e.signIn("eye", viPass)
	start := e.clock.Now()
	e.clock.Advance(auth.SignInIdle - time.Second)
	require.Equal(t, http.StatusOK, e.do(http.MethodGet, "/api/v1/status", bearerOf(polled)).Code)
	e.clock.Advance(time.Second)
	assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodGet, pathMe, bearerOf(idle)).Code, "12 hours without a request")
	// A refused request is no use of a sign-in: it does not come back.
	e.clock.Advance(time.Second)
	assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodGet, pathMe, bearerOf(idle)).Code)

	for e.clock.Now().Sub(start) < auth.SignInLife-time.Hour {
		e.clock.Advance(time.Hour)
		// A 403 and a 404 are uses too: the token was presented and good.
		rec := e.do(http.MethodGet, pathConfig, bearerOf(polled))
		require.Equal(t, http.StatusForbidden, rec.Code, "after %v", e.clock.Now().Sub(start))
	}
	e.clock.Advance(auth.SignInLife - e.clock.Now().Sub(start) - time.Second)
	require.Equal(t, http.StatusOK, e.do(http.MethodGet, pathMe, bearerOf(polled)).Code, "a second short of 7 days")
	e.clock.Advance(time.Second)
	rec := e.do(http.MethodGet, pathMe, bearerOf(polled))
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "7 days in all")
	assert.Equal(t, []string{bearerRealm}, rec.Header().Values("WWW-Authenticate"))
	assert.Zero(t, e.api.signIns.Len())
}

// TestSignInEndsWithItsUser: a sign-in dies at once when its user's
// password, role or streams list changes or the user is removed, however
// the users were replaced; the others live on.
func TestSignInEndsWithItsUser(t *testing.T) {
	for name, change := range map[string]auth.User{
		"a new password": {Name: "bot", Role: auth.Token, Hash: testHash("another password 2"), Streams: []string{"cam"}},
		"a new role":     {Name: "bot", Role: auth.Viewer, Hash: testHash(tokPass), Streams: []string{"cam"}},
		"other streams":  {Name: "bot", Role: auth.Token, Hash: testHash(tokPass), Streams: []string{"cam", "b"}},
		"no streams":     {Name: "bot", Role: auth.Token, Hash: testHash(tokPass)},
		"removed":        {},
	} {
		e := newEnv(t)
		e.setUsers(tokenUser("bot", "cam"))
		bot := e.signIn("bot", tokPass)
		ops := e.signIn("ops", edPass)
		require.Equal(t, http.StatusOK, e.do(http.MethodGet, pathMe, bearerOf(bot)).Code, name)
		if change.Name == "" {
			e.setUsers()
		} else {
			e.setUsers(change)
		}
		rec := e.do(http.MethodGet, pathMe, bearerOf(bot))
		require.Equal(t, http.StatusUnauthorized, rec.Code, name)
		assert.Equal(t, []string{bearerRealm}, rec.Header().Values("WWW-Authenticate"), name)
		assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathMe, bearerOf(ops)).Code, "%s: another user's sign-in", name)
		// Back to the first users: the sign-in does not come back.
		e.setUsers(tokenUser("bot", "cam"))
		assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodGet, pathMe, bearerOf(bot)).Code, name)
		assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathMe, bearerOf(ops)).Code, name)
		assert.Equal(t, 1, e.api.signIns.Len(), name)
	}
}

// TestSignInByStaleUsers: a login verified by a set that was replaced
// meanwhile opens no sign-in.
func TestSignInByStaleUsers(t *testing.T) {
	e := newEnv(t)
	old := e.users.Load()
	e.setUsers()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, pathLogin, nil)
	info := &session{pattern: "POST " + pathLogin, user: "ops", role: auth.Editor, users: old}
	rec := httptest.NewRecorder()
	e.api.signIn(rec, req.WithContext(context.WithValue(req.Context(), sessionKey{}, info)))
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	assert.Equal(t, "1", rec.Header().Get("Retry-After"))
	assert.Equal(t, codeUnavailable, errOf(t, rec).Code)
	assert.NotContains(t, rec.Body.String(), redact.SignInPrefix)
	assert.Zero(t, e.api.signIns.Len())

	// A user its own set does not hold: a plain 500, as /me answers.
	info = &session{pattern: "POST " + pathLogin, user: "nobody", role: auth.Viewer, users: e.users.Load()}
	rec = httptest.NewRecorder()
	e.api.signIn(rec, req.WithContext(context.WithValue(req.Context(), sessionKey{}, info)))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.NotContains(t, rec.Body.String(), "nobody")
	assert.Zero(t, e.api.signIns.Len())
}

// TestSignInFeed: an event feed opened with a token lives while its
// sign-in does, keeps it alive, and ends at the next keep-alive after a
// sign-out; a changed users set ends it as it ends a password's.
func TestSignInFeed(t *testing.T) {
	feed := &scriptFeed{}
	e := newEnv(t)
	// The store's own clock counts its readings: a keep-alive of the feed
	// reads it once, so the test knows when one came after a change.
	var reads atomic.Int64
	a, err := New(Options{
		Backend: e.be, Users: e.users.Load, Limiter: e.lim, Now: e.clock.Now, Feed: feed,
		SignIns: auth.NewSignIns(e.users.Load, func() time.Time { reads.Add(1); return e.clock.Now() }),
	})
	require.NoError(t, err)
	e.api = a
	e.api.timing.heartbeat = 20 * time.Millisecond
	keptAlive := func() {
		t.Helper()
		n := reads.Load()
		require.Eventually(t, func() bool { return reads.Load() >= n+2 }, 5*time.Second, time.Millisecond, "no keep-alive")
	}
	srv := e.serve(nil)
	tok := e.signIn("eye", viPass)
	c := openFeedAs(t, srv, bearerOf(tok))
	require.Equal(t, http.StatusOK, c.res.StatusCode)
	assert.Equal(t, "eye", feed.callList()[0].user)
	c.waitFor(": keep-alive\n\n", 2)
	// The open feed is a use of the sign-in at each keep-alive: long past
	// the idle limit since its last request, it is still good.
	for range 3 {
		e.clock.Advance(auth.SignInIdle - time.Minute)
		keptAlive()
	}
	require.Equal(t, http.StatusOK, e.do(http.MethodGet, pathMe, bearerOf(tok)).Code)

	require.Equal(t, http.StatusNoContent, e.do(http.MethodPost, pathLogout, bearerOf(tok), xrb).Code)
	c.waitEnd(10 * time.Second)
	feed.sub(t).waitClosed(t)
	e.returned(1)

	// The limit of 7 days ends an open feed too.
	tok = e.signIn("eye", viPass)
	c = openFeedAs(t, srv, bearerOf(tok))
	require.Equal(t, http.StatusOK, c.res.StatusCode)
	c.waitFor(": keep-alive\n\n", 2)
	e.clock.Advance(auth.SignInLife)
	c.waitEnd(10 * time.Second)
	e.returned(2)

	// A changed users set ends the feed of a token as of a password, also
	// when the token's own user did not change.
	tok = e.signIn("eye", viPass)
	c = openFeedAs(t, srv, bearerOf(tok))
	require.Equal(t, http.StatusOK, c.res.StatusCode)
	c.waitFor(": keep-alive\n\n", 2)
	e.setUsers(tokenUser("bot"))
	c.waitEnd(10 * time.Second)
	e.returned(3)
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathMe, bearerOf(tok)).Code, "the sign-in itself lives on")

	// A dead token opens no feed.
	res := e.do(http.MethodGet, pathEvents, bearerOf(forgedToken))
	assert.Equal(t, http.StatusUnauthorized, res.Code)
	assert.Len(t, feed.callList(), 3)
}

func TestSignInMetrics(t *testing.T) {
	e := newEnv(t)
	assert.Zero(t, e.counter("openstreamer_api_sign_ins"))
	assert.Zero(t, e.counter("openstreamer_api_sign_in_refused_total"))
	a := e.signIn("ops", edPass)
	e.signIn("eye", viPass)
	assert.InDelta(t, 2, e.counter("openstreamer_api_sign_ins"), 0)
	e.do(http.MethodGet, pathMe, bearerOf(forgedToken))
	e.do(http.MethodGet, pathMe, bearerOf("x"))
	require.Equal(t, http.StatusNoContent, e.do(http.MethodPost, pathLogout, bearerOf(a), xrb).Code)
	e.do(http.MethodGet, pathMe, bearerOf(a))
	// A repeated sign-out is no refusal.
	require.Equal(t, http.StatusNoContent, e.do(http.MethodPost, pathLogout, bearerOf(a), xrb).Code)
	assert.InDelta(t, 1, e.counter("openstreamer_api_sign_ins"), 0)
	assert.InDelta(t, 3, e.counter("openstreamer_api_sign_in_refused_total"), 0)
	e.clock.Advance(auth.SignInIdle)
	assert.Zero(t, e.counter("openstreamer_api_sign_ins"), "the gauge counts the live ones")
	assert.InDelta(t, 2, e.counter(requestsTotal, "method", "POST", "route", pathLogin, "code", "200"), 0)
	assert.InDelta(t, 2, e.counter(requestsTotal, "method", "POST", "route", pathLogout, "code", "204"), 0)
}

// TestSignInCORS: a standalone console on a listed origin signs in and
// uses its token with no new setting; an origin that is not listed gets
// no further than before.
func TestSignInCORS(t *testing.T) {
	const listed, other = "https://console.example.net", "https://evil.example.net"
	e := newEnv(t)
	a, err := New(Options{
		Backend: e.be, Users: e.users.Load, Limiter: e.lim, Now: e.clock.Now,
		CORS: CORS{Origins: []string{listed}, Methods: []string{"GET", "PUT", "DELETE", "POST"}, Expose: []string{"ETag"}, MaxAgeSec: 600},
	})
	require.NoError(t, err)
	e.api = a

	// The preflight of the sign-in and of a request with a token: the
	// headers both need are always allowed.
	for path, method := range map[string]string{pathLogin: http.MethodPost, pathLogout: http.MethodPost, pathMe: http.MethodGet} {
		rec := e.do(http.MethodOptions, path, hdr("Origin", listed),
			hdr("Access-Control-Request-Method", method), hdr("Access-Control-Request-Headers", "authorization,x-requested-by"))
		require.Equal(t, http.StatusNoContent, rec.Code, path)
		assert.Equal(t, listed, rec.Header().Get("Access-Control-Allow-Origin"))
		assert.Contains(t, rec.Header().Get("Access-Control-Allow-Headers"), "Authorization")
		assert.Contains(t, rec.Header().Get("Access-Control-Allow-Headers"), "X-Requested-By")
		assert.Contains(t, rec.Header().Get("Access-Control-Allow-Methods"), method)
		rec = e.do(http.MethodOptions, path, hdr("Origin", other),
			hdr("Access-Control-Request-Method", method), hdr("Access-Control-Request-Headers", "authorization,x-requested-by"))
		require.Equal(t, http.StatusForbidden, rec.Code, path)
		assert.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
	}

	tok := e.signIn("ops", edPass, hdr("Origin", listed))
	for name, c := range map[string]struct {
		method, path string
		cred         reqOpt
		want         int
	}{
		"the sign-in":      {http.MethodPost, pathLogin, basic("eye", viPass), http.StatusOK},
		"a read by token":  {http.MethodGet, pathMe, bearerOf(tok), http.StatusOK},
		"a write by token": {http.MethodPost, "/api/v1/reload", bearerOf(tok), http.StatusOK},
		"a dead token":     {http.MethodGet, pathMe, bearerOf(forgedToken), http.StatusUnauthorized},
		"the sign-out":     {http.MethodPost, pathLogout, bearerOf(forgedToken), http.StatusNoContent},
	} {
		rec := e.do(c.method, c.path, c.cred, xrb, hdr("Origin", listed))
		require.Equal(t, c.want, rec.Code, "%s: %s", name, rec.Body.String())
		assert.Equal(t, listed, rec.Header().Get("Access-Control-Allow-Origin"), "%s: the page reads the answer, a 401 too", name)
		assert.Contains(t, rec.Header().Values("Vary"), "Origin", name)
		assert.Empty(t, rec.Header().Get("Access-Control-Allow-Credentials"), "%s: a token in a header is no browser credential", name)
		assert.NotContains(t, rec.Header().Get("Access-Control-Expose-Headers"), "WWW-Authenticate", name)

		// Another origin: the server answers as with CORS off, with no
		// header that lets a page read it. Its browser shows the page
		// nothing: not the token of a sign-in, not an answer to a token.
		rec = e.do(c.method, c.path, c.cred, xrb, hdr("Origin", other))
		assert.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"), "%s from another origin", name)
		assert.Empty(t, rec.Header().Get("Access-Control-Expose-Headers"), name)
		assert.Empty(t, rec.Header().Get("Access-Control-Allow-Credentials"), name)
	}
}

// TestSignInWithoutUsers: with no users loaded nobody is let in, by a
// token either.
func TestSignInWithoutUsers(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn("ops", edPass)
	e.users.Store(nil)
	rec := e.do(http.MethodGet, pathMe, bearerOf(tok))
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, codeUnavailable, errOf(t, rec).Code)
	e.users.Store(usersWith(t, edPass, viPass))
	assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodGet, pathMe, bearerOf(tok)).Code, "the set went away: so did the sign-in")
}

// TestOwnSignIns: an API given no store makes its own, and one given a
// store uses it.
func TestOwnSignIns(t *testing.T) {
	e := newEnv(t)
	store := auth.NewSignIns(e.users.Load, e.clock.Now)
	a, err := New(Options{Backend: e.be, Users: e.users.Load, Limiter: e.lim, Now: e.clock.Now, SignIns: store})
	require.NoError(t, err)
	e.api = a
	tok := e.signIn("ops", edPass)
	assert.Equal(t, 1, store.Len())
	_, ok := store.Lookup(tok)
	assert.True(t, ok)
}
