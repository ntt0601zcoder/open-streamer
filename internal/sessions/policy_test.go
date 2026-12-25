package sessions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

// The policy secrets of the tests: 16 bytes or more, unlike secretA.
const (
	polSecretA = "policy-secret-AAAAAAAAAA"
	polSecretB = "policy-secret-BBBBBBBBBB"
)

// The addresses of the fake GeoIP DB.
var (
	addrVN = netip.MustParseAddr("203.0.113.10")
	addrUS = netip.MustParseAddr("198.51.100.20")
)

// fakeGeo is a geoip.Lookup over a map.
type fakeGeo map[netip.Addr]string

func (f fakeGeo) Country(addr netip.Addr) (string, bool) {
	c, ok := f[addr]
	return c, ok
}

var testGeo = fakeGeo{addrVN: "VN", addrUS: "US"}

// polTable is Options.Lookup for the policy tests: cam and cam_720p (of
// cam) with the Info set for cam; a name not in it is not served.
type polTable struct {
	mu   sync.Mutex
	info Info
	fail bool
}

func (p *polTable) lookup(served string) (Info, bool) {
	if served != "cam" && served != "cam_720p" {
		return Info{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail {
		return Info{}, false
	}
	i := p.info
	i.Stream = "cam"
	return i, true
}

func (p *polTable) setFail(fail bool) {
	p.mu.Lock()
	p.fail = fail
	p.mu.Unlock()
}

func (p *polTable) set(i Info) {
	p.mu.Lock()
	p.info = i
	p.mu.Unlock()
}

// newPolicyGate returns a service on a fake clock at t0 with secretA in
// force, serving cam with info, and pols compiled as generation 1 over
// testGeo.
func newPolicyGate(t *testing.T, bus *events.Bus, info Info, pols ...spec.Policy) (*Service, *fakeClock, *polTable) {
	t.Helper()
	clk := &fakeClock{t: t0}
	tbl := &polTable{info: info}
	s := New(Options{Lookup: tbl.lookup, Now: clk.Now, Events: bus})
	s.Configure(Settings{Secret: secretA})
	s.SetPolicies(policy.Compile(pols, testGeo, 1))
	return s, clk, tbl
}

// polToken is a policy token of stream under secret, valid until exp.
func polToken(secret, stream string, exp time.Time) string {
	return policy.Sign([]byte(secret), stream, exp)
}

// preq is a play request of cam on out from remote, with a UA and a
// Referer.
func preq(out Output, query, remote, ua, ref string) Request {
	r := request(out, "cam", query, remote)
	r.UserAgent, r.Referer = ua, ref
	return r
}

// openRecord admits r, opens its session and returns its record.
func openRecord(t *testing.T, s *Service, r Request) (Grant, *Session, Record) {
	t.Helper()
	g, err := s.Authorize(r)
	require.NoError(t, err)
	x := s.Open(g, Detail{}, nil)
	require.NotNil(t, x)
	rec, ok := s.Get(x.ID())
	require.True(t, ok)
	return g, x, rec
}

// policySum is the sum of every policy's refusals.
func policySum(s *Service, codes ...string) uint64 {
	var n uint64
	for _, c := range codes {
		for _, v := range s.PolicyRefused(c) {
			n += v
		}
	}
	return n
}

func TestNoPolicyUnchanged(t *testing.T) {
	exp := t0.Add(time.Hour)
	tokens := map[string]string{
		"none":    "",
		"valid":   "token=" + sign(t, secretA, token.Play, "cam", "v1", exp),
		"invalid": "token=" + sign(t, secretB, token.Play, "cam", "v1", exp),
		"expired": "token=" + sign(t, secretA, token.Play, "cam", "v1", t0),
	}
	// v2.0.0's answers (TestAuthorizeOpenStream, TestAuthorizeProtected):
	// the refusal's reason, "" when admitted.
	want := map[bool]map[string]string{
		false: {"none": "", "valid": "", "invalid": "", "expired": ""},
		true:  {"none": refuseMissing, "valid": "", "invalid": refuseInvalid, "expired": refuseExpired},
	}
	other := spec.Policy{Code: "other", RequireToken: true, TokenSecret: polSecretA, DenyIPs: []string{"192.0.2.0/24"}}
	for _, withSet := range []bool{false, true} {
		for _, playAuth := range []bool{false, true} {
			var pols []spec.Policy
			if withSet {
				pols = []spec.Policy{other}
			}
			s, _, _ := newPolicyGate(t, nil, Info{PlayAuth: playAuth}, pols...)
			for _, out := range Outputs {
				for name, q := range tokens {
					label := fmt.Sprintf("set %v, play_auth %v, %s, %s", withSet, playAuth, out, name)
					reason := want[playAuth][name]
					before := refusedCount(s, out, reason)
					total := refusedTotal(s)
					g, err := s.Authorize(request(out, "cam", q, "192.0.2.1:5"))
					if reason != "" {
						require.ErrorIs(t, err, ErrForbidden, label)
						assert.Equal(t, before+1, refusedCount(s, out, reason), label)
						assert.Equal(t, total+1, refusedTotal(s), label)
						continue
					}
					require.NoError(t, err, label)
					assert.Equal(t, total, refusedTotal(s), label)
					assert.Equal(t, name == "valid", g.Authorized, label)
					x := s.Open(g, Detail{}, nil)
					rec, ok := s.Get(x.ID())
					require.True(t, ok, label)
					assert.Equal(t, name == "valid", rec.Authorized, label)
					if name == "valid" {
						assert.Equal(t, "server", rec.TokenKind, label)
						assert.Equal(t, "v1", rec.TokenID, label)
					} else {
						assert.Empty(t, rec.TokenKind, label)
					}
					x.Close()
				}
			}
			assert.Zero(t, policySum(s, "other"), "a policy no stream names counts nothing")
			assert.Zero(t, refusedCount(s, HLS, refusePolicy))
		}
	}
}

func TestPolicyStaticRefusals(t *testing.T) {
	for _, c := range []struct {
		name   string
		p      spec.Policy
		remote string
		ua     string
		ref    string
		want   policy.Reason
		noGeo  bool
	}{
		{"deny ip", spec.Policy{DenyIPs: []string{"192.0.2.1"}}, "192.0.2.1:5", "", "", policy.IPDenied, false},
		{"allow ip", spec.Policy{AllowIPs: []string{"198.51.100.0/24"}}, "192.0.2.1:5", "", "", policy.IPNotAllowed, false},
		{"deny country", spec.Policy{DenyCountries: []string{"VN"}}, "203.0.113.10:5", "", "", policy.CountryDenied, false},
		{"allow country", spec.Policy{AllowCountries: []string{"US"}}, "203.0.113.10:5", "", "", policy.CountryNotAllowed, false},
		{"mapped v4", spec.Policy{DenyCountries: []string{"vn"}}, "[::ffff:203.0.113.10]:5", "", "", policy.CountryDenied, false},
		{"deny ua", spec.Policy{DenyUserAgents: []string{"curl"}}, "192.0.2.1:5", "curl/8.1", "", policy.UADenied, false},
		{"allow ua", spec.Policy{AllowUserAgents: []string{"vlc"}}, "192.0.2.1:5", "curl/8.1", "", policy.UANotAllowed, false},
		{"domain", spec.Policy{AllowedDomains: []string{"example.com"}}, "192.0.2.1:5", "", "https://evil.test/x", policy.DomainNotAllowed, false},
		{"no geoip", spec.Policy{DenyCountries: []string{"ZZ"}}, "192.0.2.1:5", "", "", policy.GeoIPUnavailable, true},
	} {
		c.p.Code = "geo"
		s, _, _ := newPolicyGate(t, nil, Info{Policy: "geo"}, c.p)
		if c.noGeo {
			s.SetPolicies(policy.Compile([]spec.Policy{c.p}, nil, 2))
		}
		for i, out := range Outputs {
			_, err := s.Authorize(preq(out, "", c.remote, c.ua, c.ref))
			require.ErrorIs(t, err, ErrForbidden, c.name)
			assert.Equal(t, "sessions: forbidden", err.Error())
			assert.Equal(t, uint64(1), refusedCount(s, out, refusePolicy), c.name)
			assert.Equal(t, uint64(i+1), s.PolicyRefused("geo")[string(c.want)], c.name)
		}
		assert.Equal(t, uint64(len(Outputs)), refusedTotal(s), c.name)
		assert.Equal(t, uint64(len(Outputs)), policySum(s, "geo"), c.name)

		// A request that the rules admit passes.
		_, err := s.Authorize(preq(RTMP, "", "198.51.100.20:5", "VLC/3", "https://play.example.com/"))
		if c.noGeo {
			require.ErrorIs(t, err, ErrForbidden, c.name)
		} else {
			require.NoError(t, err, c.name)
		}
	}

	// An unknown policy fails closed: counted under policy, in no policy's
	// series.
	s, _, _ := newPolicyGate(t, nil, Info{Policy: "nope"}, spec.Policy{Code: "geo"})
	_, err := s.Authorize(preq(SRT, "", "192.0.2.1:5", "", ""))
	require.ErrorIs(t, err, ErrForbidden)
	assert.Equal(t, uint64(1), refusedCount(s, SRT, refusePolicy))
	assert.Zero(t, policySum(s, "geo"))
	assert.Nil(t, s.PolicyRefused("nope"))

	// No set at all is the same.
	s.SetPolicies(nil)
	_, err = s.Authorize(preq(SRT, "", "192.0.2.1:5", "", ""))
	require.ErrorIs(t, err, ErrForbidden)
	assert.Equal(t, uint64(2), refusedCount(s, SRT, refusePolicy))
	assert.Nil(t, s.PolicyRefused("geo"))
}

func TestPolicyTokenGate(t *testing.T) {
	exp := t0.Add(time.Hour)
	server := "token=" + sign(t, secretA, token.Play, "cam", "v1", exp)
	ptok := "token=" + polToken(polSecretA, "cam", exp)
	required := spec.Policy{Code: "p", RequireToken: true, TokenSecret: polSecretA}
	open := spec.Policy{Code: "p", TokenSecret: polSecretA}

	t.Run("require_token, no token", func(t *testing.T) {
		s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, required)
		_, err := s.Authorize(preq(RTSP, "x=1", "192.0.2.1:5", "", ""))
		require.ErrorIs(t, err, ErrForbidden)
		assert.Equal(t, uint64(1), refusedCount(s, RTSP, refuseMissing))
		assert.Equal(t, uint64(1), s.PolicyRefused("p")["missing"])
		assert.Equal(t, uint64(1), policySum(s, "p"))
	})
	t.Run("require_token, policy token", func(t *testing.T) {
		s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, required)
		g, _, rec := openRecord(t, s, preq(RTMP, ptok, "192.0.2.1:5", "", ""))
		assert.False(t, g.Authorized, "Grant.Authorized means a server token")
		assert.Equal(t, "policy", rec.TokenKind)
		assert.True(t, rec.Authorized)
		assert.Empty(t, rec.TokenID)
		require.NotNil(t, rec.TokenExpiresAt)
		assert.True(t, rec.TokenExpiresAt.Equal(exp), "the token's own exp")
		assert.Zero(t, refusedTotal(s))
	})
	t.Run("require_token, policy token, event", func(t *testing.T) {
		r := &recorder{}
		s, _, _ := newPolicyGate(t, runBus(t, r), Info{Policy: "p"}, required)
		openRecord(t, s, preq(RTMP, ptok, "192.0.2.1:5", "", ""))
		r.wait(t, 1)
		evs := r.of(events.SessionStarted.Type())
		require.Len(t, evs, 1)
		data, ok := evs[0].Data.(events.Session)
		require.True(t, ok, "%T", evs[0].Data)
		assert.True(t, data.Authorized, "as the record's")
		assert.Empty(t, data.TokenID)
	})
	t.Run("require_token, server token", func(t *testing.T) {
		s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, required)
		g, _, rec := openRecord(t, s, preq(RTMP, server, "192.0.2.1:5", "", ""))
		assert.True(t, g.Authorized)
		assert.Equal(t, "server", rec.TokenKind)
		assert.True(t, rec.Authorized)
		assert.Equal(t, "v1", rec.TokenID)
	})
	t.Run("require_token, bad and expired policy tokens", func(t *testing.T) {
		s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, required)
		for _, c := range []struct{ q, reason string }{
			{"token=" + polToken(polSecretB, "cam", exp), refuseInvalid},
			{"token=" + polToken(polSecretA, "other", exp), refuseInvalid},
			{"token=garbage", refuseInvalid},
			{"token=%zz", refuseInvalid},
			{"token=" + polToken(polSecretA, "cam", t0.Add(-2*policy.Skew)), refuseExpired},
			{"token=" + sign(t, secretA, token.Play, "cam", "", t0), refuseExpired},
		} {
			before := s.PolicyRefused("p")[c.reason]
			_, err := s.Authorize(preq(SRT, c.q, "192.0.2.1:5", "", ""))
			require.ErrorIs(t, err, ErrForbidden, c.q)
			assert.Equal(t, before+1, s.PolicyRefused("p")[c.reason], c.q)
		}
		assert.Equal(t, uint64(4), refusedCount(s, SRT, refuseInvalid))
		assert.Equal(t, uint64(2), refusedCount(s, SRT, refuseExpired))
	})
	t.Run("play_auth, policy without require_token", func(t *testing.T) {
		s, _, _ := newPolicyGate(t, nil, Info{Policy: "p", PlayAuth: true}, open)
		_, err := s.Authorize(preq(RTMP, ptok, "192.0.2.1:5", "", ""))
		require.ErrorIs(t, err, ErrForbidden, "play_auth looks only at the server token")
		assert.Equal(t, uint64(1), refusedCount(s, RTMP, refuseInvalid))
		assert.Zero(t, policySum(s, "p"), "the policy does not require a token")
		g, err := s.Authorize(preq(RTMP, server, "192.0.2.1:5", "", ""))
		require.NoError(t, err)
		assert.True(t, g.Authorized)
	})
	t.Run("no play_auth, policy without require_token", func(t *testing.T) {
		s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, open)
		_, _, rec := openRecord(t, s, preq(RTMP, "", "192.0.2.1:5", "", ""))
		assert.False(t, rec.Authorized)
		assert.Empty(t, rec.TokenKind)
		_, _, rec = openRecord(t, s, preq(RTMP, ptok, "192.0.2.1:5", "", ""))
		assert.True(t, rec.Authorized, "a verifying policy token is kept")
		assert.Equal(t, "policy", rec.TokenKind)
		_, _, rec = openRecord(t, s, preq(RTMP, "token=garbage", "192.0.2.1:5", "", ""))
		assert.False(t, rec.Authorized)
		assert.Zero(t, refusedTotal(s))
	})
	t.Run("play_auth and require_token", func(t *testing.T) {
		s, _, _ := newPolicyGate(t, nil, Info{Policy: "p", PlayAuth: true}, required)
		_, err := s.Authorize(preq(HTTPTS, ptok, "192.0.2.1:5", "", ""))
		require.ErrorIs(t, err, ErrForbidden)
		assert.Equal(t, uint64(1), refusedCount(s, HTTPTS, refuseInvalid))
		assert.Zero(t, policySum(s, "p"), "the policy's own gate passed")
		_, err = s.Authorize(preq(HTTPTS, "", "192.0.2.1:5", "", ""))
		require.ErrorIs(t, err, ErrForbidden)
		assert.Equal(t, uint64(1), refusedCount(s, HTTPTS, refuseMissing))
		assert.Equal(t, uint64(1), s.PolicyRefused("p")["missing"], "both gates refused")
		g, err := s.Authorize(preq(HTTPTS, server, "192.0.2.1:5", "", ""))
		require.NoError(t, err)
		assert.True(t, g.Authorized)
	})
	t.Run("a policy without a secret", func(t *testing.T) {
		s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, spec.Policy{Code: "p", RequireToken: true})
		_, err := s.Authorize(preq(RTMP, ptok, "192.0.2.1:5", "", ""))
		require.ErrorIs(t, err, ErrForbidden)
		assert.Equal(t, uint64(1), s.PolicyRefused("p")["invalid"])
		_, err = s.Authorize(preq(RTMP, server, "192.0.2.1:5", "", ""))
		require.NoError(t, err, "a server token passes require_token")
	})
	t.Run("rules come before the token", func(t *testing.T) {
		p := required
		p.DenyIPs = []string{"192.0.2.1"}
		s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, p)
		_, err := s.Authorize(preq(RTMP, server, "192.0.2.1:5", "", ""))
		require.ErrorIs(t, err, ErrForbidden)
		assert.Equal(t, uint64(1), s.PolicyRefused("p")["ip_denied"])
		assert.Equal(t, uint64(1), refusedCount(s, RTMP, refusePolicy))
	})
}

func TestPolicyTokenRewritesPlaylist(t *testing.T) {
	s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, spec.Policy{Code: "p", RequireToken: true, TokenSecret: polSecretA})
	f := newFiles()
	tok := polToken(polSecretA, "cam", t0.Add(time.Hour))
	for _, p := range []string{"/live/cam/hls/index.m3u8", "/live/cam/cmaf/master.m3u8", "/live/cam/cmaf/v0.m3u8"} {
		rec := get(t, s, f, p+"?token="+tok, "ua", viewerIP)
		require.Equal(t, http.StatusOK, rec.Code, p)
		got := uris(t, rec.Body.String())
		require.NotEmpty(t, got, p)
		for _, u := range got {
			assert.True(t, strings.HasSuffix(u, "?token="+tok), "%s: %s", p, u)
		}
	}
	rec := get(t, s, f, "/live/cam/cmaf/index.mpd?token="+tok, "ua", viewerIP)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"init-0-1.mp4?token=" + tok, "0-$Number$.m4s?token=" + tok}, mpdURIs(t, rec.Body.String()))

	// What the playlist names passes with the token, and not without it.
	for _, p := range []string{"/live/cam/hls/5.ts", "/live/cam/cmaf/0-5.m4s", "/live/cam/cmaf/init-0-1.mp4"} {
		assert.Equal(t, http.StatusOK, get(t, s, f, p+"?token="+tok, "ua", viewerIP).Code, p)
		assertForbidden(t, get(t, s, f, p, "ua", viewerIP), p)
	}
	recs, _ := s.List(Filter{Output: HLS})
	require.Len(t, recs, 1)
	assert.Equal(t, "policy", recs[0].TokenKind)
	assert.True(t, recs[0].Authorized)
}

func TestHTTPPassesUAAndReferer(t *testing.T) {
	f := newFiles()
	s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, spec.Policy{Code: "p", AllowUserAgents: []string{"vlc"}})
	assert.Equal(t, http.StatusOK, get(t, s, f, "/live/cam/hls/index.m3u8", "VLC/3", viewerIP).Code)
	assertForbidden(t, get(t, s, f, "/live/cam/hls/index.m3u8", "curl/8", viewerIP), "curl")
	assertForbidden(t, get(t, s, f, "/live/cam/hls/index.m3u8", "", viewerIP), "no UA")
	assert.Equal(t, uint64(2), s.PolicyRefused("p")["user_agent_not_allowed"])

	s, _, _ = newPolicyGate(t, nil, Info{Policy: "p"}, spec.Policy{Code: "p", AllowedDomains: []string{"example.com"}})
	assert.Equal(t, http.StatusOK,
		get(t, s, f, "/live/cam/hls/index.m3u8", "ua", viewerIP, "Referer", "https://play.example.com/x").Code)
	assertForbidden(t, get(t, s, f, "/live/cam/hls/index.m3u8", "ua", viewerIP), "no Referer")
	assertForbidden(t, get(t, s, f, "/live/cam/cmaf/0-5.m4s", "ua", viewerIP), "a shared file without a Referer")
	assert.Equal(t, uint64(2), s.PolicyRefused("p")["domain_not_allowed"])
	assert.Equal(t, uint64(2), refusedCount(s, HLS, refusePolicy))
}

// followReferer is the Referer that a browser sends when it follows an
// answer to a request with the Referer ref: a redirect's Referrer-Policy
// governs the request that follows it, and without one the page's goes on.
func followReferer(t *testing.T, answer http.Header, ref string) string {
	t.Helper()
	switch p := answer.Get("Referrer-Policy"); p {
	case "":
		return ref
	case "no-referrer":
		return ""
	default:
		t.Fatalf("the test does not know the Referrer-Policy %q", p)
		return ""
	}
}

// TestRedirectKeepsReferer: a DVR range's 302 under a policy with
// allowed_domains and a token leads a browser's player to the playlist: the
// request it follows the redirect with is judged as the first one was. The
// token stays out of caches, on the same server, and out of every Referer
// that the playlist itself could give.
func TestRedirectKeepsReferer(t *testing.T) {
	const page = "https://play.example.com/"
	exp := t0.Add(time.Hour)
	for kind, tok := range map[string]string{
		"policy": polToken(polSecretA, "cam", exp),
		"server": sign(t, secretA, token.Play, "cam", "v", exp),
	} {
		s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"},
			spec.Policy{Code: "p", RequireToken: true, TokenSecret: polSecretA, AllowedDomains: []string{"example.com"}})
		f := newFiles()
		first := get(t, s, f, "/dvr/cam/cmaf/v0.m3u8?from=1764400000&token="+tok, "ua", viewerIP, "Referer", page)
		require.Equal(t, http.StatusFound, first.Code, kind)
		assert.Equal(t, "no-store", first.Header().Get("Cache-Control"), kind)
		loc := first.Header().Get("Location")
		require.True(t, strings.HasPrefix(loc, "/dvr/cam/cmaf/v0.m3u8?"), "%s: %s", kind, loc)

		var hdr []string
		if ref := followReferer(t, first.Header(), page); ref != "" {
			hdr = []string{"Referer", ref}
		}
		second := get(t, s, f, loc, "ua", viewerIP, hdr...)
		require.Equal(t, http.StatusOK, second.Code, kind)
		assert.Equal(t, "no-referrer", second.Header().Get("Referrer-Policy"), "%s: the playlist", kind)
		for _, u := range uris(t, second.Body.String()) {
			assert.True(t, strings.HasSuffix(u, "token="+tok), "%s: %s", kind, u)
		}
		assert.Zero(t, policySum(s, "p"), kind)

		assertForbidden(t, get(t, s, f, loc, "ua", viewerIP), "without a Referer")
		assertForbidden(t, get(t, s, f, loc, "ua", viewerIP, "Referer", "https://evil.test/"), "another site")
		assert.Equal(t, uint64(2), s.PolicyRefused("p")["domain_not_allowed"], kind)
	}
}

func TestSweepRejudgesConnectionSessions(t *testing.T) {
	s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, spec.Policy{Code: "p"})
	f := newFiles()
	var k kickCounter
	g, err := s.Authorize(preq(HTTPTS, "", "192.0.2.1:5000", "", ""))
	require.NoError(t, err)
	x := s.Open(g, Detail{}, k.kick)
	other, err := s.Authorize(preq(HTTPTS, "", "192.0.2.2:5000", "", ""))
	require.NoError(t, err)
	y := s.Open(other, Detail{}, nil)
	require.Equal(t, http.StatusOK, get(t, s, f, "/live/cam/hls/index.m3u8", "ua", "192.0.2.1:5000").Code)
	s.Sweep(t0.Add(time.Second))
	_, total := s.List(Filter{})
	require.Equal(t, 3, total, "nothing changed: nothing re-judged")

	s.SetPolicies(policy.Compile([]spec.Policy{{Code: "p", DenyIPs: []string{"192.0.2.1"}}}, testGeo, 2))
	s.Sweep(t0.Add(2 * time.Second))
	assert.Equal(t, RevokePolicy, x.Revoked())
	k.waitOnce(t)
	assert.Empty(t, y.Revoked(), "another IP")
	assert.Equal(t, uint64(1), s.revokedN[HTTPTS.index()][revokeIndex(RevokePolicy)].Load())
	assert.Zero(t, policySum(s, "p"), "an ended session is no refused play request")

	recs, _ := s.List(Filter{Output: HLS})
	require.Len(t, recs, 1, "an inferred session is not ended by the sweep")
	assertForbidden(t, get(t, s, f, "/live/cam/hls/5.ts", "ua", "192.0.2.1:5000"), "its next request")

	// The same set again: the sweep does not re-judge (or count) anything.
	s.Sweep(t0.Add(3 * time.Second))
	assert.Equal(t, uint64(1), s.revokedN[HTTPTS.index()][revokeIndex(RevokePolicy)].Load())
}

func TestSweepPolicyCodeChange(t *testing.T) {
	s, _, tbl := newPolicyGate(t, nil, Info{Policy: "a"},
		spec.Policy{Code: "a"}, spec.Policy{Code: "b", DenyIPs: []string{"192.0.2.1"}})
	_, x, _ := openRecord(t, s, preq(RTMP, "", "192.0.2.1:5", "", ""))
	tbl.set(Info{})
	s.Sweep(t0.Add(time.Second))
	assert.Empty(t, x.Revoked(), "the policy turned off: kept")
	tbl.set(Info{Policy: "b"})
	s.Sweep(t0.Add(2 * time.Second))
	assert.Equal(t, RevokePolicy, x.Revoked(), "another policy that denies it")

	// While the lookup fails (a rebuild) nothing is re-judged.
	_, y, _ := openRecord(t, s, preq(RTMP, "", "192.0.2.2:5", "", ""))
	s.SetPolicies(policy.Compile([]spec.Policy{{Code: "b", DenyIPs: []string{"192.0.2.0/24"}}}, testGeo, 2))
	tbl.setFail(true)
	s.Sweep(t0.Add(3 * time.Second))
	assert.Empty(t, y.Revoked())
	tbl.setFail(false)
	s.Sweep(t0.Add(4 * time.Second))
	assert.Equal(t, RevokePolicy, y.Revoked())
}

func TestSweepPolicySecretChange(t *testing.T) {
	exp := t0.Add(time.Hour)
	p := spec.Policy{Code: "p", DenyIPs: []string{"10.0.0.0/8"}, TokenSecret: polSecretA}
	s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, p)
	_, polX, _ := openRecord(t, s, preq(RTMP, "token="+polToken(polSecretA, "cam", exp), "192.0.2.1:5", "", ""))
	_, srvX, _ := openRecord(t, s, preq(RTMP, "token="+sign(t, secretA, token.Play, "cam", "v", exp), "192.0.2.2:5", "", ""))
	_, noneX, _ := openRecord(t, s, preq(RTMP, "", "192.0.2.3:5", "", ""))

	// The same secret under a new generation: kept.
	s.SetPolicies(policy.Compile([]spec.Policy{p}, testGeo, 2))
	s.Sweep(t0.Add(time.Second))
	assert.Empty(t, polX.Revoked())

	p.TokenSecret = polSecretB
	s.SetPolicies(policy.Compile([]spec.Policy{p}, testGeo, 3))
	s.Sweep(t0.Add(2 * time.Second))
	assert.Equal(t, Auth, polX.Revoked())
	assert.Empty(t, srvX.Revoked())
	assert.Empty(t, noneX.Revoked())
	_, total := s.List(Filter{})
	assert.Equal(t, 2, total)
}

// connOutputs are the outputs that open one session per connection.
var connOutputs = []Output{HTTPTS, RTMP, RTSP, SRT}

// TestSweepServerSecretRotatedUnderPolicy: under a policy's require_token
// alone, without play_auth, a new sessions.token_secret ends the connection
// sessions on a server token at the next sweep, though neither the policies
// nor the stream's policy changed; the sessions on a token of the policy
// stay, and so do the server tokens' while the policy requires none.
func TestSweepServerSecretRotatedUnderPolicy(t *testing.T) {
	exp := t0.Add(30 * 24 * time.Hour)
	server := "token=" + sign(t, secretA, token.Play, "cam", "v", exp)
	for _, own := range []string{"", polSecretA} {
		p := spec.Policy{Code: "p", RequireToken: true, TokenSecret: own}
		s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, p)
		srv, pol := make([]*Session, 0, len(connOutputs)), make([]*Session, 0, len(connOutputs))
		for _, out := range connOutputs {
			_, x, _ := openRecord(t, s, preq(out, server, "192.0.2.1:5", "", ""))
			srv = append(srv, x)
			if own != "" {
				_, x, _ = openRecord(t, s, preq(out, "token="+polToken(own, "cam", exp), "192.0.2.2:5", "", ""))
				pol = append(pol, x)
			}
		}
		// Settings with the same secret start no new generation.
		s.Configure(Settings{Secret: secretA, IdleTimeout: time.Minute})
		s.Sweep(t0.Add(time.Second))
		for _, x := range srv {
			require.Empty(t, x.Revoked(), "%s: the same secret", x.g.Output)
		}

		s.Configure(Settings{Secret: secretB})
		_, err := s.Authorize(preq(RTMP, server, "192.0.2.3:5", "", ""))
		require.ErrorIs(t, err, ErrForbidden, "the gate refuses the old token")
		s.Sweep(t0.Add(2 * time.Second))
		for i, x := range srv {
			assert.Equal(t, Auth, x.Revoked(), "%s: the old secret's token", connOutputs[i])
			assert.Equal(t, uint64(1), s.revokedN[connOutputs[i].index()][revokeIndex(Auth)].Load(), connOutputs[i])
		}
		for i, x := range pol {
			assert.Empty(t, x.Revoked(), "%s: the policy's token", connOutputs[i])
		}
	}

	// No rule of the stream asks for a token: kept, as the gate admits the
	// viewer; once require_token is on, the stale token does not pass it.
	open := spec.Policy{Code: "p"}
	s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, open)
	_, x, _ := openRecord(t, s, preq(RTMP, server, "192.0.2.1:5", "", ""))
	s.Configure(Settings{Secret: secretB})
	s.Sweep(t0.Add(time.Second))
	assert.Empty(t, x.Revoked(), "a policy without require_token")
	open.RequireToken = true
	s.SetPolicies(policy.Compile([]spec.Policy{open}, testGeo, 2))
	s.Sweep(t0.Add(2 * time.Second))
	assert.Equal(t, Auth, x.Revoked(), "require_token turned on over a stale token")
}

// TestSweepKeepsSessionsNewerThanItself: a sweep reads the secret in force
// once, at its start, and the policies in force after each lookup of a served
// name. A session admitted after that, by a secret or policies put in force
// while the sweep runs, is not ended for being newer than what the sweep
// read, whichever rule asks for its token. The next sweep judges it, and
// still ends the sessions on an old token. Nor is a session ended by a policy
// that its stream got while the sweep ran and that admits it.
func TestSweepKeepsSessionsNewerThanItself(t *testing.T) {
	exp := t0.Add(time.Hour)
	server := func(secret []byte) string { return "token=" + sign(t, secret, token.Play, "cam", "v", exp) }
	secretSwap := func(s *Service) { s.Configure(Settings{Secret: secretB}) }
	publisher := func(secret []byte) func(*Service) (Grant, error) {
		tok := sign(t, secret, token.Publish, pubStream, "cam-1", exp)
		return func(s *Service) (Grant, error) {
			return s.AuthorizePublish(pubReq(RTMP, pubStream, tok, "192.0.2.9:4000", true))
		}
	}
	player := func(query string) func(*Service) (Grant, error) {
		return func(s *Service) (Grant, error) { return s.Authorize(preq(RTMP, query, "192.0.2.1:5", "", "")) }
	}
	for _, tc := range []struct {
		name     string
		info     Info
		pol      spec.Policy
		old, new func(*Service) (Grant, error) // admitted before the sweep and in the middle of it
		swap     func(*Service)                // what the middle of the sweep puts in force
		moved    *Info                         // the stream after the swap; nil: as it was
		want     string                        // why old ends
	}{
		{"play_auth", Info{PlayAuth: true}, spec.Policy{Code: "p"}, player(server(secretA)), player(server(secretB)), secretSwap, nil, Auth},
		{"require_token", Info{Policy: "p"}, spec.Policy{Code: "p", RequireToken: true}, player(server(secretA)), player(server(secretB)), secretSwap, nil, Auth},
		{"publisher", Info{}, spec.Policy{Code: "p"}, publisher(secretA), publisher(secretB), secretSwap, nil, Auth},
		{
			"policy secret",
			Info{Policy: "p"},
			spec.Policy{Code: "p", RequireToken: true, TokenSecret: polSecretA},
			player("token=" + polToken(polSecretA, "cam", exp)), player("token=" + polToken(polSecretB, "cam", exp)),
			func(s *Service) {
				s.SetPolicies(policy.Compile([]spec.Policy{{Code: "p", RequireToken: true, TokenSecret: polSecretB}}, testGeo, 2))
			},
			nil, Auth,
		},
		{
			// An apply adds a policy that admits the viewers, and gives it to
			// their stream: the old sessions stay too.
			"a policy added and attached",
			Info{},
			spec.Policy{Code: "p"},
			player(""), player(""),
			func(s *Service) {
				s.SetPolicies(policy.Compile([]spec.Policy{{Code: "p"}, {Code: "new", AllowIPs: []string{"192.0.2.0/24"}}}, testGeo, 2))
			},
			&Info{Policy: "new"}, "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tbl := &polTable{info: tc.info}
			// The sweep looks the served name up with no lock held, after it
			// read what is in force: mid runs there, once.
			var mid func()
			s := New(Options{Now: (&fakeClock{t: t0}).Now, Lookup: func(served string) (Info, bool) {
				if f := mid; f != nil {
					mid = nil
					f()
				}
				return tbl.lookup(served)
			}})
			s.Configure(Settings{Secret: secretA})
			s.SetPolicies(policy.Compile([]spec.Policy{tc.pol}, testGeo, 1))
			open := func(admit func(*Service) (Grant, error)) *Session {
				g, err := admit(s)
				require.NoError(t, err)
				if g.Publish {
					return s.OpenPublish(g, nil)
				}
				return s.Open(g, Detail{}, nil)
			}
			old := open(tc.old)
			// Viewers make the sweep look the name up, in the publishers' case
			// too, and early: one of so many is in one of the first shards.
			for range numShards {
				s.Open(grant(HTTPTS), Detail{}, nil)
			}

			// Enough new sessions that some land in the shards that the sweep
			// has not reached yet.
			var fresh []*Session
			mid = func() {
				tc.swap(s)
				if tc.moved != nil {
					tbl.set(*tc.moved)
				}
				for range 20 * numShards {
					fresh = append(fresh, open(tc.new))
				}
			}
			s.Sweep(t0.Add(time.Second))
			require.NotEmpty(t, fresh, "the sweep looked the name up")
			s.Sweep(t0.Add(2 * time.Second))
			n := 0
			for _, x := range fresh {
				if x.Revoked() != "" {
					n++
				}
			}
			assert.Zero(t, n, "sessions admitted during the sweep and ended")
			assert.Equal(t, tc.want, old.Revoked(), "the session from before the sweep")
		})
	}
}

// TestSweepLoosenedPolicyKeepsTokenHolder: a session on a policy token is
// ended only when its stream still asks for a token that it no longer
// holds, or when the policy that verified it got a new secret. A policy
// that asks for no token keeps it, as the gate would admit the viewer.
func TestSweepLoosenedPolicyKeepsTokenHolder(t *testing.T) {
	exp := t0.Add(time.Hour)
	a := spec.Policy{Code: "a", RequireToken: true, TokenSecret: polSecretA}
	server := "token=" + sign(t, secretA, token.Play, "cam", "v", exp)
	member := "token=" + polToken(polSecretA, "cam", exp)
	for _, c := range []struct {
		name   string
		code   string      // the stream's policy after the edit
		edited spec.Policy // replaces a, or stands beside it
		want   string
	}{
		{"moved to a policy without token rules", "b", spec.Policy{Code: "b"}, ""},
		{"moved to an open policy with its own secret", "b", spec.Policy{Code: "b", TokenSecret: polSecretB}, ""},
		{"the secret removed with require_token off", "a", spec.Policy{Code: "a"}, ""},
		{"require_token off, the same secret", "a", spec.Policy{Code: "a", TokenSecret: polSecretA}, ""},
		{"moved to a policy that shares the secret", "b", spec.Policy{Code: "b", RequireToken: true, TokenSecret: polSecretA}, ""},
		{"a new secret, require_token on", "a", spec.Policy{Code: "a", RequireToken: true, TokenSecret: polSecretB}, Auth},
		{"a new secret, require_token off", "a", spec.Policy{Code: "a", TokenSecret: polSecretB}, Auth},
		{"the secret removed with require_token on", "a", spec.Policy{Code: "a", RequireToken: true}, Auth},
		{"moved to a policy with another secret", "b", spec.Policy{Code: "b", RequireToken: true, TokenSecret: polSecretB}, Auth},
		{"moved to a policy for server tokens", "b", spec.Policy{Code: "b", RequireToken: true}, Auth},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, tbl := newPolicyGate(t, nil, Info{Policy: "a"}, a)
			_, polX, _ := openRecord(t, s, preq(RTMP, member, "192.0.2.1:5", "", ""))
			_, srvX, _ := openRecord(t, s, preq(RTMP, server, "192.0.2.2:5", "", ""))
			set := []spec.Policy{c.edited}
			if c.code != "a" {
				set = append(set, a)
			}
			s.SetPolicies(policy.Compile(set, testGeo, 2))
			tbl.set(Info{Policy: c.code})
			s.Sweep(t0.Add(time.Second))
			assert.Equal(t, c.want, polX.Revoked())
			assert.Empty(t, srvX.Revoked(), "the server token still verifies")
			if c.want == "" {
				_, err := s.Authorize(preq(RTMP, member, "192.0.2.1:6", "", ""))
				require.NoError(t, err, "the gate admits what the sweep keeps")
			}
		})
	}

	// Kept under an open policy, the session is judged again when the
	// policy asks for a token.
	s, _, tbl := newPolicyGate(t, nil, Info{Policy: "a"}, a, spec.Policy{Code: "b"})
	_, x, _ := openRecord(t, s, preq(RTMP, member, "192.0.2.1:5", "", ""))
	tbl.set(Info{Policy: "b"})
	s.Sweep(t0.Add(time.Second))
	require.Empty(t, x.Revoked())
	s.SetPolicies(policy.Compile([]spec.Policy{a, {Code: "b", RequireToken: true, TokenSecret: polSecretB}}, testGeo, 2))
	s.Sweep(t0.Add(2 * time.Second))
	assert.Equal(t, Auth, x.Revoked(), "require_token turned on over another secret")

	// A secret replaced while the stream was elsewhere still revokes, once
	// the stream is back under that policy.
	s, _, tbl = newPolicyGate(t, nil, Info{Policy: "a"}, a, spec.Policy{Code: "b"})
	_, x, _ = openRecord(t, s, preq(RTMP, member, "192.0.2.1:5", "", ""))
	tbl.set(Info{Policy: "b"})
	s.SetPolicies(policy.Compile([]spec.Policy{{Code: "a", TokenSecret: polSecretB}, {Code: "b"}}, testGeo, 2))
	s.Sweep(t0.Add(time.Second))
	require.Empty(t, x.Revoked())
	tbl.set(Info{Policy: "a"})
	s.Sweep(t0.Add(2 * time.Second))
	assert.Equal(t, Auth, x.Revoked(), "back under the policy whose secret was replaced")
}

func TestSweepPolicyTokenExpiry(t *testing.T) {
	exp := t0.Add(10 * time.Second)
	s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, spec.Policy{Code: "p", RequireToken: true, TokenSecret: polSecretA})
	_, x, rec := openRecord(t, s, preq(SRT, "token="+polToken(polSecretA, "cam", exp), "192.0.2.1:5", "", ""))
	require.NotNil(t, rec.TokenExpiresAt)
	assert.True(t, rec.TokenExpiresAt.Equal(exp))
	s.Sweep(exp)
	s.Sweep(exp.Add(policy.Skew - time.Second))
	_, ok := s.Get(x.ID())
	require.True(t, ok, "valid until exp + 60 s")
	rec, _ = s.Get(x.ID())
	assert.True(t, rec.TokenExpiresAt.Equal(exp))
	s.Sweep(exp.Add(policy.Skew))
	assert.Equal(t, TokenExpired, x.Revoked())
}

func TestSweepPlayAuthTurnedOnPolicyToken(t *testing.T) {
	exp := t0.Add(time.Hour)
	s, _, tbl := newPolicyGate(t, nil, Info{Policy: "p"}, spec.Policy{Code: "p", TokenSecret: polSecretA})
	_, polX, rec := openRecord(t, s, preq(RTMP, "token="+polToken(polSecretA, "cam", exp), "192.0.2.1:5", "", ""))
	require.Equal(t, "policy", rec.TokenKind)
	_, srvX, _ := openRecord(t, s, preq(RTMP, "token="+sign(t, secretA, token.Play, "cam", "v", exp), "192.0.2.2:5", "", ""))
	s.Sweep(t0.Add(time.Second))
	require.Empty(t, polX.Revoked())
	tbl.set(Info{Policy: "p", PlayAuth: true})
	s.Sweep(t0.Add(2 * time.Second))
	assert.Equal(t, Auth, polX.Revoked())
	assert.Empty(t, srvX.Revoked())
}

func TestRequireTokenTurnedOn(t *testing.T) {
	exp := t0.Add(time.Hour)
	p := spec.Policy{Code: "p", TokenSecret: polSecretA}
	s, _, _ := newPolicyGate(t, nil, Info{Policy: "p"}, p)
	var k kickCounter
	g, err := s.Authorize(preq(RTSP, "", "192.0.2.1:5", "", ""))
	require.NoError(t, err)
	none := s.Open(g, Detail{}, k.kick)
	_, polX, _ := openRecord(t, s, preq(RTSP, "token="+polToken(polSecretA, "cam", exp), "192.0.2.2:5", "", ""))
	_, srvX, _ := openRecord(t, s, preq(RTSP, "token="+sign(t, secretA, token.Play, "cam", "v", exp), "192.0.2.3:5", "", ""))

	p.RequireToken = true
	s.SetPolicies(policy.Compile([]spec.Policy{p}, testGeo, 2))
	s.Sweep(t0.Add(time.Second))
	assert.Equal(t, RevokePolicy, none.Revoked())
	k.waitOnce(t)
	assert.Empty(t, polX.Revoked())
	assert.Empty(t, srvX.Revoked())
}

func TestSessionRefusedEvent(t *testing.T) {
	r := &recorder{}
	bus := runBus(t, r)
	s, _, _ := newPolicyGate(t, bus, Info{Policy: "p"}, spec.Policy{Code: "p", DenyIPs: []string{"192.0.2.1"}})
	const (
		secretUA  = "UA-SECRET-agent"
		secretRef = "https://ref.example/REF-SECRET"
	)
	tok := sign(t, secretA, token.Play, "cam", "TOKID", t0.Add(time.Hour))
	q := "token=" + tok
	rq := Request{
		Output: HTTPTS, Served: "cam_720p", Query: QueryOf(q), Remote: netip.MustParseAddrPort("[::ffff:192.0.2.1]:5000"),
		UserAgent: secretUA, Referer: secretRef,
	}
	_, err := s.Authorize(rq)
	require.ErrorIs(t, err, ErrForbidden)

	// A refusal of a stream without a policy publishes too, with policy "".
	tbl := &polTable{info: Info{PlayAuth: true}}
	o := New(Options{Lookup: tbl.lookup, Now: (&fakeClock{t: t0}).Now, Events: bus})
	rq.Served, rq.Timeshift, rq.Query = "cam", true, Query{}
	_, err = o.Authorize(rq)
	require.ErrorIs(t, err, ErrForbidden)

	r.wait(t, 2)
	evs := r.of(events.SessionRefused.Type())
	require.Len(t, evs, 2)
	assert.Equal(t, "cam", evs[0].Stream)
	assert.Equal(t, events.Refusal{
		Served: "cam_720p", Output: "httpts", Remote: "192.0.2.1", Reason: "ip_denied", Policy: "p",
	}, evs[0].Data)
	assert.Equal(t, events.Refusal{
		Served: "cam", Output: "httpts", Remote: "192.0.2.1", Timeshift: true, Reason: "missing",
	}, evs[1].Data)
	for _, ev := range evs {
		b, err := json.Marshal(ev)
		require.NoError(t, err)
		for _, bad := range []string{tok, "TOKID", "UA-SECRET", "REF-SECRET", "ref.example"} {
			assert.NotContains(t, string(b), bad)
		}
	}
	assert.True(t, events.OptIn(events.SessionRefused.Type()))
}

func TestRefusalBucketSeparate(t *testing.T) {
	r := &recorder{}
	bus := runBus(t, r)
	s, clk, _ := newPolicyGate(t, bus, Info{Policy: "p"}, spec.Policy{Code: "p", DenyIPs: []string{"192.0.2.1"}})
	for range EventBurst + 5 {
		_, err := s.Authorize(preq(HLS, "", "192.0.2.1:5", "", ""))
		require.ErrorIs(t, err, ErrForbidden)
	}
	r.wait(t, EventBurst)
	assert.Equal(t, uint64(5), s.refusalSuppressed.Load())
	assert.Zero(t, s.suppressed.Load())
	assert.Len(t, r.of(events.SessionRefused.Type()), EventBurst)

	f := newFiles()
	require.Equal(t, http.StatusOK, get(t, s, f, "/live/cam/hls/index.m3u8", "ua", "192.0.2.2:5").Code)
	r.wait(t, EventBurst+1)
	assert.Len(t, r.of(events.SessionStarted.Type()), 1, "the refusals did not drain the sessions' bucket")
	assert.Zero(t, s.suppressed.Load())

	clk.Set(t0.Add(time.Second / EventRate))
	_, err := s.Authorize(preq(HLS, "", "192.0.2.1:5", "", ""))
	require.ErrorIs(t, err, ErrForbidden)
	r.wait(t, EventBurst+2)
	assert.Len(t, r.of(events.SessionRefused.Type()), EventBurst+1)
	_, err = s.Authorize(preq(HLS, "", "192.0.2.1:5", "", ""))
	require.ErrorIs(t, err, ErrForbidden)
	assert.Equal(t, uint64(6), s.refusalSuppressed.Load())

	v, ok := metricstest.Find(collect(t, s), "openstreamer_sessions_refused_events_suppressed_total")
	require.True(t, ok)
	assert.InDelta(t, 6.0, v, 0)
}

func TestPolicyRefusedCollect(t *testing.T) {
	s, _, _ := newPolicyGate(t, nil, Info{Policy: "a"},
		spec.Policy{Code: "a", DenyIPs: []string{"192.0.2.1"}}, spec.Policy{Code: "b"})
	_, err := s.Authorize(preq(RTMP, "", "192.0.2.1:5", "", ""))
	require.ErrorIs(t, err, ErrForbidden)
	samples := collect(t, s)
	n := 0
	for _, x := range samples {
		if x.Name == "openstreamer_policy_refused_total" {
			n++
			assert.Equal(t, "counter", x.Type)
		}
	}
	assert.Equal(t, 2*len(policy.Reasons), n)
	for _, code := range []string{"a", "b"} {
		for _, r := range policy.Reasons {
			v, ok := metricstest.Find(samples, "openstreamer_policy_refused_total", "policy", code, "reason", string(r))
			require.True(t, ok, "%s %s", code, r)
			want := 0.0
			if code == "a" && r == policy.IPDenied {
				want = 1
			}
			assert.InDelta(t, want, v, 0, "%s %s", code, r)
		}
	}
	v, ok := metricstest.Find(samples, "openstreamer_play_refused_total", "output", "rtmp", "reason", "policy")
	require.True(t, ok)
	assert.InDelta(t, 1.0, v, 0)

	s.SetPolicies(policy.Compile([]spec.Policy{{Code: "a"}}, testGeo, 2))
	for _, x := range collect(t, s) {
		if x.Name == "openstreamer_policy_refused_total" {
			assert.Equal(t, "a", x.Labels["policy"], "a removed policy has no series")
		}
	}
}

func TestPolicyRefusedSurvivesApply(t *testing.T) {
	a := spec.Policy{Code: "a", DenyIPs: []string{"192.0.2.1"}}
	b := spec.Policy{Code: "b", DenyIPs: []string{"192.0.2.1"}}
	s, _, tbl := newPolicyGate(t, nil, Info{Policy: "a"}, a, b)
	refuse := func() {
		t.Helper()
		_, err := s.Authorize(preq(RTMP, "", "192.0.2.1:5", "", ""))
		require.ErrorIs(t, err, ErrForbidden)
	}
	for range 3 {
		refuse()
	}
	tbl.set(Info{Policy: "b"})
	refuse()
	tbl.set(Info{Policy: "a"})
	require.Equal(t, uint64(3), s.PolicyRefused("a")["ip_denied"])
	require.Equal(t, uint64(1), s.PolicyRefused("b")["ip_denied"])

	a.AllowUserAgents = []string{"vlc"}
	s.SetPolicies(policy.Compile([]spec.Policy{a, {Code: "c"}}, testGeo, 2))
	assert.Equal(t, uint64(3), s.PolicyRefused("a")["ip_denied"], "an edit keeps the counts")
	assert.Nil(t, s.PolicyRefused("b"))
	c := s.PolicyRefused("c")
	require.Len(t, c, len(policy.Reasons))
	for _, r := range policy.Reasons {
		v, ok := c[string(r)]
		assert.True(t, ok, r)
		assert.Zero(t, v, r)
	}

	s.SetPolicies(policy.Compile([]spec.Policy{a, b, {Code: "c"}}, testGeo, 3))
	assert.Len(t, s.PolicyRefused("b"), len(policy.Reasons))
	assert.Zero(t, policySum(s, "b"), "a code created again counts from zero")
	assert.Equal(t, uint64(3), s.PolicyRefused("a")["ip_denied"])

	// A retired policy judges, but counts in no series.
	s.SetPolicies(policy.Compile([]spec.Policy{{Code: "c"}}, testGeo, 4, a))
	refuse()
	assert.Nil(t, s.PolicyRefused("a"))
	assert.Equal(t, uint64(5), refusedCount(s, RTMP, refusePolicy))

	var nilSvc *Service
	nilSvc.SetPolicies(nil)
	assert.Nil(t, nilSvc.PolicyRefused("a"))
}

func TestRequestFormatHidesUA(t *testing.T) {
	const ua, ref = "UA-SECRET/1.0", "https://ref.example/REF-SECRET"
	r := Request{Output: HLS, Served: "cam", UserAgent: ua, Referer: ref}
	outs := make([]string, 0, 5)
	outs = append(outs, fmt.Sprintf("%v %+v %#v %s", r, r, r, &r))
	var text, js bytes.Buffer
	slog.New(slog.NewTextHandler(&text, nil)).Info("m", "r", r)
	slog.New(slog.NewJSONHandler(&js, nil)).Info("m", "r", r)
	b, err := json.Marshal(r)
	require.NoError(t, err)
	outs = append(outs, text.String(), js.String(), string(b))
	b, err = json.Marshal(struct{ R Request }{r})
	require.NoError(t, err)
	outs = append(outs, string(b))
	for _, o := range outs {
		assert.NotContains(t, o, "UA-SECRET")
		assert.NotContains(t, o, "REF-SECRET")
		assert.NotContains(t, o, "ref.example")
	}
}
