package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/geoip/geoiptest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// The playback policy scenarios run against the whole server, over the API
// and the media ports: the policy routes, the rules on every output, the
// policies' tokens beside the server's, the country rules, a live edit, and
// a template's policy on a runtime stream. Every client is on 127.0.0.1.

// TestPlaybackPolicyCRUD: a PUT creates a policy and shows its secret
// masked; a PUT of the mask keeps the secret, since a token signed with it
// still plays; a policy that a stream names cannot be deleted, and one that
// nothing names can. A country rule without sessions.geoip_db, and a
// geoip_db that names no file, are 422, and the second never quotes the
// path.
func TestPlaybackPolicyCRUD(t *testing.T) {
	t.Parallel()
	m := sessServer(t, sessOpt{sessions: sessSecrets()})
	pol := spec.Policy{Code: polCode, Name: "Members", RequireToken: true, TokenSecret: polSecret}
	assert.Equal(t, redact.Mask, putPolicy(t, m, pol, "created").TokenSecret, "the PUT's answer")
	sessReady(t, m, policed(sessCam(t, "cam", false)))

	r := m.as(viewerUser, viewerPW).do(t, http.MethodGet, "/api/v1/policies/"+polCode, nil)
	require.Equal(t, http.StatusOK, r.code, "%s", e2eShow(r.body))
	assert.NotContains(t, string(r.body), polSecret)
	var got spec.Policy
	require.NoError(t, json.Unmarshal(r.body, &got), "%s", e2eShow(r.body))
	assert.Equal(t, redact.Mask, got.TokenSecret, "the GET")
	got.Description = "Edited with the mask."
	putPolicy(t, m, got, "updated")
	assert.Contains(t, m.fileText(t), polSecret, "the config file keeps the secret")
	assert.Equal(t, http.StatusOK, playlistCode(t, m, polToken("cam")), "a token of the kept secret plays")
	refusedWith(t, m, "", "missing")
	putPolicy(t, m, got, "unchanged")

	del := func() apiResp { return m.do(t, http.MethodDelete, "/api/v1/policies/"+polCode, nil) }
	r = del()
	require.Equal(t, http.StatusConflict, r.code, "%s", e2eShow(r.body))
	code, errs := srvError(t, r)
	assert.Equal(t, "policy_in_use", code)
	assert.Equal(t, []string{"stream cam"}, errs)
	putApplied(t, m, sessCam(t, "cam", false), "outputs")
	r = del()
	require.Equal(t, http.StatusNoContent, r.code, "%s", e2eShow(r.body))
	status, _ := m.get(t, "/api/v1/policies/"+polCode)
	assert.Equal(t, http.StatusNotFound, status, "the deleted policy")

	r = putPolicyRaw(t, m, spec.Policy{Code: "geo", AllowCountries: []string{"VN"}})
	require.Equal(t, http.StatusUnprocessableEntity, r.code, "%s", e2eShow(r.body))
	code, errs = srvError(t, r)
	assert.Equal(t, "invalid_config", code)
	assert.Equal(t, []string{"policies[0] (geo).allow_countries: needs sessions.geoip_db"}, errs)

	missing := filepath.Join(t.TempDir(), "none-such.mmdb")
	text, etag := m.configText(t)
	r = m.putConfigRaw(t, replaceOnce(t, text, "\nsessions:\n", "\nsessions:\n  geoip_db: "+strconv.Quote(missing)+"\n"), etag)
	require.Equal(t, http.StatusUnprocessableEntity, r.code, "%s", e2eShow(r.body))
	assert.Contains(t, string(r.body), "sessions.geoip_db: the file cannot be read")
	assert.NotContains(t, string(r.body), filepath.Dir(missing), "no host path in the answer")
	assert.NotContains(t, string(r.body), filepath.Base(missing), "no file name in the answer")
}

// TestPlaybackPolicyEveryOutput: a policy that denies 127.0.0.0/8 refuses
// the stream on HLS, DASH, HTTP-TS, RTMP, RTSP, SRT and its recording, each
// counted under the reason policy. Once the rule is gone each of them plays,
// and the stream was never rebuilt.
func TestPlaybackPolicyEveryOutput(t *testing.T) {
	t.Parallel()
	m := dvrStart(t, dvrOpt{sessions: sessSecrets()})
	putPolicy(t, m.harness, spec.Policy{Code: polCode, DenyIPs: loopback}, "created")
	cam := policed(sessCam(t, "cam", false))
	cam.DVR = &spec.DVR{RetentionHours: 1}
	sessReady(t, m.harness, cam)
	m.recorded(t, "cam", 4*time.Second)
	before := m.status(t, "cam")

	for _, r := range sessEvery {
		n := polRefusals(t, m.harness, r.out)
		refuseOnce(t, m.harness, r, "cam", "", "")
		assert.InDelta(t, n+1, polRefusals(t, m.harness, r.out), 0, "%s: a refusal counted", r.name)
	}
	n := polRefusals(t, m.harness, sessions.HLS)
	forbiddenHTTP(t, m.raw(t, m.dvrURL("cam", "index.m3u8", "")), "the recording")
	assert.InDelta(t, n+1, polRefusals(t, m.harness, sessions.HLS), 0, "the recording: a refusal counted")
	st := policyStatus(t, m.harness)
	assert.Equal(t, []string{"cam"}, st.Streams)
	assert.EqualValues(t, len(sessEvery)+1, st.Refused["ip_denied"], "the policy's count")

	putPolicy(t, m.harness, spec.Policy{Code: polCode}, "updated")
	for _, r := range sessEvery {
		m.fresh(t, sessOutput(r.out), "cam")
	}
	dvrConform(t, m.dvrURL("cam", "index.m3u8", ""), true, false, false)
	sameGeneration(t, before, m.status(t, "cam"))
}

// TestPlaybackPolicyTokens: under require_token HLS is refused without a
// token, and plays through several segments with a token of the policy and
// with one that the server minted; an RTMP viewer with the policy's token is
// listed with token_kind policy. With play_auth on too, the policy's token
// alone is refused, and the server's token still plays.
func TestPlaybackPolicyTokens(t *testing.T) {
	t.Parallel()
	m := sessServer(t, sessOpt{sessions: sessSecrets()})
	putPolicy(t, m, spec.Policy{Code: polCode, RequireToken: true, TokenSecret: polSecret}, "created")
	sessReady(t, m, policed(sessCam(t, "cam", false)))
	tok := polToken("cam")
	minted, _ := sessMinted(t, m, `{"ttl_sec":600}`)

	refusedWith(t, m, "", "missing")
	refusedWith(t, m, polToken("other"), "invalid")
	playsHLS(t, m, tok)
	playsHLS(t, m, minted)

	viewer := sessOpen(t, m, sessRTMP, tok, "")
	viewer.started(t)
	rec := sessWait(t, m, "?stream=cam&output=rtmp", 1, serverWait)[0]
	assert.Equal(t, "policy", rec.TokenKind)
	assert.True(t, rec.Authorized)
	assert.Empty(t, rec.TokenID, "a policy token has no ID")
	assert.NotNil(t, rec.TokenExpiresAt)
	viewer.end()

	putApplied(t, m, policed(sessCam(t, "cam", true)), "outputs")
	assert.Equal(t, http.StatusForbidden, playlistCode(t, m, tok), "the policy's token under play_auth")
	assert.Equal(t, http.StatusOK, playlistCode(t, m, minted), "the server's token under play_auth")
}

// TestPlaybackPolicyServerSecretReplaced: a stream whose policy has
// require_token, without play_auth, plays on every connection output with a
// server token. A new sessions.token_secret ends each of those viewers with
// the reason auth and refuses the token on HLS; the viewer on a token of
// the policy plays on.
func TestPlaybackPolicyServerSecretReplaced(t *testing.T) {
	t.Parallel()
	m := sessServer(t, sessOpt{sessions: sessSecrets()})
	putPolicy(t, m, spec.Policy{Code: polCode, RequireToken: true, TokenSecret: polSecret}, "created")
	sessReady(t, m, policed(sessCam(t, "cam", false)))
	minted, _ := sessMinted(t, m, `{"ttl_sec":600}`)
	leaked := map[string]*sessClient{}
	for _, r := range sessConns {
		leaked[r.name] = sessOpen(t, m, r, minted, "")
		leaked[r.name].started(t)
	}
	member := sessOpen(t, m, sessRTMP, polToken("cam"), "")
	member.started(t)
	sessWait(t, m, "?stream=cam", len(sessConns)+1, serverWait)
	require.Equal(t, http.StatusOK, playlistCode(t, m, minted))

	text, etag := m.configText(t)
	code, _ := m.putConfig(t, hookOnce(t, text, sessionsSecretLine, `  token_secret: "`+sessSecret2+`"`), etag)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, http.StatusForbidden, playlistCode(t, m, minted), "the old token on HLS")
	for name, c := range leaked {
		assert.True(t, c.endedBy(sessExit), "%s: the viewer on the old token ends", name)
	}
	for _, r := range sessConns {
		assert.InDelta(t, 1, sessRevoked(t, m, r.out, sessions.Auth), 0, "%s: revoked with auth", r.name)
	}
	n := member.n.Load()
	pollUntil(t, 5*time.Second, func() bool { return member.n.Load() > n }, "the viewer on the policy's token plays on")
	require.Nil(t, member.result(), "the viewer on the policy's token plays on")
	assert.Equal(t, "policy", sessWait(t, m, "?stream=cam&output=rtmp", 1, serverWait)[0].TokenKind)
}

// TestPlaybackPolicyDVRRedirect: under a policy with allowed_domains and
// require_token, a page of the domain opens a recording from a time on. The
// server answers 302 to the closed range, with no Referrer-Policy, which a
// browser would apply to the request that follows; that request, with the
// page's Referer still, gets the playlist, its URIs tokened. Without the
// Referer it is refused.
func TestPlaybackPolicyDVRRedirect(t *testing.T) {
	t.Parallel()
	const page = "https://play.example.com/"
	m := dvrStart(t, dvrOpt{sessions: sessSecrets()})
	putPolicy(t, m.harness, spec.Policy{
		Code: polCode, RequireToken: true, TokenSecret: polSecret, AllowedDomains: []string{"example.com"},
	}, "created")
	cam := policed(sessCam(t, "cam", false))
	cam.DVR = &spec.DVR{RetentionHours: 1}
	sessReady(t, m.harness, cam)
	m.recorded(t, "cam", 4*time.Second)
	from := m.doc(t, "cam").Oldest.Time().Unix()
	ask := func(u string, hdr ...string) apiResp {
		return doRequestWith(t, noRedirect, http.MethodGet, u, "", "", nil, hdr...)
	}

	r := ask(m.dvrURL("cam", "v0.m3u8", "from="+strconv.FormatInt(from, 10)+"&token="+polToken("cam")), "Referer", page)
	require.Equal(t, http.StatusFound, r.code, "%s", e2eShow(r.body))
	assert.Empty(t, r.header.Values("Referrer-Policy"))
	assert.Equal(t, "no-store", r.header.Get("Cache-Control"))
	loc := r.header.Get("Location")
	require.True(t, strings.HasPrefix(loc, "/dvr/cam/v0.m3u8?"), "%s", e2eScrub(loc))
	next := "http://" + m.addrs.HTTP + loc
	r = ask(next, "Referer", page)
	require.Equal(t, http.StatusOK, r.code, "%s", e2eShow(r.body))
	assert.Equal(t, "no-referrer", r.header.Get("Referrer-Policy"), "the playlist")
	sessTokened(t, r.body, false)
	assert.Zero(t, policyStatus(t, m.harness).Refused["domain_not_allowed"])

	forbiddenHTTP(t, ask(next), "without the page's Referer")
	assert.EqualValues(t, 1, policyStatus(t, m.harness).Refused["domain_not_allowed"])
}

// TestPlaybackPolicyCountry: with a GeoIP database that places 127.0.0.0/8
// in ZZ, denying ZZ and allowing only VN refuse the viewer, and allowing ZZ
// plays.
func TestPlaybackPolicyCountry(t *testing.T) {
	t.Parallel()
	db := geoiptest.Write(t, t.TempDir(), map[string]string{loopback[0]: "ZZ"})
	m := sessServer(t, sessOpt{sessions: sessSecrets("geoip_db: " + strconv.Quote(db))})
	require.Empty(t, m.configStatus(t).LoadErrors)
	putPolicy(t, m, spec.Policy{Code: polCode, DenyCountries: []string{"ZZ"}}, "created")
	sessReady(t, m, policed(sessCam(t, "cam", false)))
	refusedWith(t, m, "", "country_denied")
	putPolicy(t, m, spec.Policy{Code: polCode, AllowCountries: []string{"VN"}}, "updated")
	refusedWith(t, m, "", "country_not_allowed")
	putPolicy(t, m, spec.Policy{Code: polCode, AllowCountries: []string{"ZZ"}}, "updated")
	assert.Equal(t, http.StatusOK, playlistCode(t, m, ""), "a viewer in an allowed country")
}

// TestPlaybackPolicyGeoIPUnreadableAtStart: a server started without the
// file that sessions.geoip_db names runs, lists the error without the path,
// and refuses every viewer of a policy with a country rule, a deny list
// alone included, as geoip_unavailable. Once the file is there, a reload
// reads it and the stream plays.
func TestPlaybackPolicyGeoIPUnreadableAtStart(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// The name geoiptest.Write gives the file it writes below.
	db := filepath.Join(root, "test.mmdb")
	streams := "streams:\n  - name: cam\n    inputs: [{url: \"" + fixtureSource(t) + "\"}]\n" +
		"    outputs: {hls: true}\n    playback_policy: " + polCode + "\n"
	path := filepath.Join(root, "openstreamer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(serverConfig(streams, "")+
		sessSection([]string{"geoip_db: " + strconv.Quote(db)})+
		"policies:\n  - code: "+polCode+"\n    deny_countries: [VN]\n"), 0o600))
	m := startServer(t, path)

	errs := m.configStatus(t).LoadErrors
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], "sessions.geoip_db: the file cannot be read")
	assert.NotContains(t, errs[0], root, "no host path in load_errors")
	m.running(t, "cam")
	sessListed(t, m, "cam")
	refusedWith(t, m, "", "geoip_unavailable")

	require.Equal(t, db, geoiptest.Write(t, root, map[string]string{loopback[0]: "ZZ"}))
	m.reload(t)
	assert.Empty(t, m.configStatus(t).LoadErrors)
	assert.Equal(t, http.StatusOK, playlistCode(t, m, ""), "once the database is read")
	assert.NotContains(t, m.logs.String(), root, "no host path in the log")
}

// TestPlaybackPolicyLiveEditEndsSessions: an HTTP-TS viewer that the policy
// admitted ends within 3 s of the edit that denies its address, with the
// reason policy; its next request is refused, and session.refused, which the
// feed asked for by its type, says why. Neither the log nor an event holds
// the policy's secret, the viewer's token or its User-Agent.
func TestPlaybackPolicyLiveEditEndsSessions(t *testing.T) {
	t.Parallel()
	const ua = "policy-e2e-agent/1.0"
	m := sessServer(t, sessOpt{sessions: sessSecrets(), debug: true})
	pol := spec.Policy{Code: polCode, RequireToken: true, TokenSecret: polSecret, AllowUserAgents: []string{"policy-e2e"}}
	putPolicy(t, m, pol, "created")
	sessReady(t, m, policed(sessCam(t, "cam", false)))
	feed := openFeed(t, m, "session.ended,session.refused")
	tok := polToken("cam")
	viewer := sessOpen(t, m, sessHTTPTS, tok, ua)
	viewer.started(t)
	sessWait(t, m, "?stream=cam&output=httpts", 1, serverWait)

	pol.DenyIPs = loopback
	putPolicy(t, m, pol, "updated")
	require.True(t, viewer.endedBy(3*time.Second), "the viewer ends within 3 s of the edit")
	ended := feed.wait(t, 1)[0]
	require.Equal(t, events.SessionEnded.Type(), ended.Type)
	assert.Equal(t, "policy", hookOf(t, ended).Reason)
	assert.InDelta(t, 1, sessRevoked(t, m, sessions.HTTPTS, sessions.RevokePolicy), 0)
	assert.Empty(t, sessList(t, m, "?stream=cam&output=httpts"))

	refuseOnce(t, m, sessHTTPTS, "cam", tok, ua)
	refused := feed.wait(t, 2)[1]
	require.Equal(t, events.SessionRefused.Type(), refused.Type)
	assert.Equal(t, "cam", refused.Stream)
	assert.Equal(t, events.Refusal{Served: "cam", Output: "httpts", Remote: "127.0.0.1", Reason: "ip_denied", Policy: polCode},
		apData[events.Refusal](t, refused))

	for what, text := range map[string]string{"the log": m.logs.String(), "the feed": feed.text()} {
		for name, hidden := range map[string]string{"the secret": polSecret, "the token": sessSig(tok), "the User-Agent": ua} {
			assert.False(t, strings.Contains(text, hidden), "%s holds %s", what, name)
		}
	}
}

// TestPlaybackPolicyTemplateInherits: a runtime stream that an RTMP
// publisher makes, and a configured stream of the template, are refused by
// the template's policy; a stream that writes playback_policy: "" is open.
func TestPlaybackPolicyTemplateInherits(t *testing.T) {
	t.Parallel()
	ffmpeg := apFFmpegPeer(t)
	src := "    inputs: [{url: \"" + fixtureSource(t) + "\"}]\n"
	a := apStart(t, apOpt{
		policies:  "  - code: " + polCode + "\n    deny_ips: [\"" + loopback[0] + "\"]\n",
		templates: apOpen("hls: true", 2) + "    playback_policy: " + polCode + "\n",
		streams: "streams:\n  - name: kept\n    template: cams\n" + src +
			"  - name: open\n    template: cams\n" + src + "    playback_policy: \"\"\n",
	})
	m := a.harness
	require.Empty(t, m.configStatus(t).LoadErrors)
	start := time.Now()
	p := a.publish(t, ffmpeg, apRTMP, "cams/cam1", "")
	a.up(t, "cams-cam1", p, start, apUp)
	for _, name := range []string{"cams-cam1", "kept", "open"} {
		m.running(t, name)
		sessListed(t, m, name)
	}
	require.True(t, a.status(t, "cams-cam1").Runtime)

	for i, name := range []string{"cams-cam1", "kept"} {
		refuseOnce(t, m, sessHLS, name, "", "")
		assert.EqualValues(t, i+1, policyStatus(t, m).Refused["ip_denied"], name)
	}
	assert.Equal(t, http.StatusOK, m.mediaGet(t, m.url(stream.OutHLS, "open")).code, "playback_policy: \"\" is no policy")
	st := policyStatus(t, m)
	assert.Equal(t, []string{"cams-cam1", "kept"}, st.Streams)
	assert.Equal(t, []string{"cams"}, st.Templates)
}
