package rtsp_test

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// authHook is a ServerConfig.Authorize that records every request and
// grants "grant-<method>-<n>", n counting the requests from 1. decide, when
// set, admits or refuses; deny refuses everything while it is set.
type authHook struct {
	mu     sync.Mutex
	reqs   []rtsp.AuthRequest
	decide func(rtsp.AuthRequest) bool
	deny   atomic.Bool
}

func (a *authHook) authorize(r rtsp.AuthRequest) (any, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reqs = append(a.reqs, r)
	ok := !a.deny.Load() && (a.decide == nil || a.decide(r))
	return fmt.Sprintf("grant-%s-%d", r.Method, len(a.reqs)), ok
}

func (a *authHook) requests() []rtsp.AuthRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]rtsp.AuthRequest(nil), a.reqs...)
}

// last returns the last request the hook was asked about.
func (a *authHook) last(t *testing.T) rtsp.AuthRequest {
	t.Helper()
	reqs := a.requests()
	require.NotEmpty(t, reqs, "the hook was asked nothing")
	return reqs[len(reqs)-1]
}

// startAuthServer serves h with hook as its Authorize.
func startAuthServer(t *testing.T, h rtsp.Handler, hook *authHook) (*rtsp.Server, string) {
	t.Helper()
	return startServer(t, h, rtsp.ServerConfig{Authorize: hook.authorize})
}

func describe(r *raw, url string) *rtsp.Response {
	r.t.Helper()
	return r.do("DESCRIBE", url, "Accept", "application/sdp")
}

// setupURL sends SETUP for url over TCP and adopts the session on success.
func setupURL(r *raw, url string, ch int) *rtsp.Response {
	r.t.Helper()
	resp := r.do("SETUP", url, "Transport", tcpOffer(ch, ch+1))
	if resp.StatusCode == 200 && r.session == "" {
		s, err := rtsp.ParseSession(resp.Header.Get("Session"))
		require.NoError(r.t, err)
		r.session = s.ID
	}
	return resp
}

// assertRefused checks a 403 that carries nothing of the stream.
func assertRefused(t *testing.T, resp *rtsp.Response, what string) {
	t.Helper()
	assert.Equal(t, 403, resp.StatusCode, what)
	assert.Equal(t, "Forbidden", resp.Reason, what)
	assert.Empty(t, resp.Body, what)
	for _, k := range []string{"Content-Base", "Content-Type", "Session", "Transport", "RTP-Info"} {
		assert.Empty(t, resp.Header.Get(k), "%s: %s", what, k)
	}
}

func TestServerAuthorizeDescribe(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		h := newHandler()
		hook := &authHook{}
		hook.deny.Store(true)
		srv, addr := startAuthServer(t, h, hook)
		r := dialRaw(t, addr)
		assertRefused(t, describe(r, r.base+"?token=abc&x=1"), "DESCRIBE")
		assert.Empty(t, h.describePaths(), "Describe is not called")
		st := srv.Stats()
		assert.Zero(t, st.Rejected, "a refusal is not a rejection")
		assert.Zero(t, st.ProtocolErrors)
	})
	t.Run("admitted", func(t *testing.T) {
		h := newHandler()
		hook := &authHook{}
		srv, addr := startAuthServer(t, h, hook)
		r := dialRaw(t, addr)
		resp := describe(r, r.base+"?token=abc&x=1")
		require.Equal(t, 200, resp.StatusCode)
		assert.Contains(t, string(resp.Body), "a=control:trackID=0")
		assert.Equal(t, r.base+"/", resp.Header.Get("Content-Base"))
		reqs := hook.requests()
		require.Len(t, reqs, 1)
		assert.Equal(t, "DESCRIBE", reqs[0].Method)
		assert.Equal(t, "live/cam", reqs[0].Path)
		assert.Equal(t, "token=abc&x=1", reqs[0].Query)
		require.NotNil(t, reqs[0].Remote)
		assert.Equal(t, r.c.LocalAddr().String(), reqs[0].Remote.String())
		assert.False(t, reqs[0].TLS)
		assert.Equal(t, []string{"live/cam"}, h.describePaths())

		// An unknown path the hook admits is 404, as at HEAD.
		resp = describe(r, "rtsp://"+addr+"/live/nosuch?token=abc")
		assert.Equal(t, 404, resp.StatusCode)
		assert.Equal(t, uint64(1), srv.Stats().Rejected)
		assert.Equal(t, "live/nosuch", hook.last(t).Path)
	})
}

func TestServerAuthorizeSetupInherits(t *testing.T) {
	h := newHandler()
	hook := &authHook{}
	_, addr := startAuthServer(t, h, hook)
	r := dialRaw(t, addr)
	require.Equal(t, 200, describe(r, r.base+"?token=abc").StatusCode)
	require.Equal(t, 200, r.setup(0, tcpOffer(0, 1)).StatusCode)
	reqs := hook.requests()
	require.Len(t, reqs, 2)
	assert.Equal(t, rtsp.AuthRequest{Method: "SETUP", Path: "live/cam", Query: "token=abc", Remote: reqs[1].Remote}, reqs[1])
	assert.Equal(t, r.c.LocalAddr().String(), reqs[1].Remote.String())
	assert.Equal(t, []string{"live/cam"}, h.describePaths(), "the DESCRIBE answer is frozen, no Describe at SETUP")
	require.Equal(t, 200, r.play().StatusCode)
	s := h.session(t)
	assert.Equal(t, "grant-SETUP-2", s.Grant(), "the session keeps the SETUP's grant, not the DESCRIBE's")
}

func TestServerAuthorizeSetupOwnQuery(t *testing.T) {
	h := newHandler()
	hook := &authHook{}
	_, addr := startAuthServer(t, h, hook)
	r := dialRaw(t, addr)
	require.Equal(t, 200, describe(r, r.base+"?token=abc").StatusCode)
	require.Equal(t, 200, setupURL(r, r.base+"/trackID=0?token=def", 0).StatusCode)
	got := hook.last(t)
	assert.Equal(t, "SETUP", got.Method)
	assert.Equal(t, "live/cam", got.Path)
	assert.Equal(t, "token=def", got.Query)
}

func TestServerAuthorizeSetupWithoutDescribe(t *testing.T) {
	t.Run("admitted", func(t *testing.T) {
		h := newHandler()
		hook := &authHook{}
		_, addr := startAuthServer(t, h, hook)
		r := dialRaw(t, addr)
		require.Equal(t, 200, r.setup(0, tcpOffer(0, 1)).StatusCode)
		got := hook.last(t)
		assert.Equal(t, "SETUP", got.Method)
		assert.Empty(t, got.Query)
		assert.Equal(t, []string{"live/cam"}, h.describePaths(), "Describe at the SETUP")
	})
	t.Run("refused", func(t *testing.T) {
		h := newHandler()
		hook := &authHook{}
		hook.deny.Store(true)
		srv, addr := startAuthServer(t, h, hook)
		r := dialRaw(t, addr)
		assertRefused(t, r.setup(0, tcpOffer(0, 1)), "SETUP")
		assert.Empty(t, h.describePaths(), "no Describe call")
		assert.Equal(t, 455, r.play().StatusCode, "no session")
		st := srv.Stats()
		assert.Zero(t, st.Sessions)
		assert.Zero(t, st.Rejected)
		assert.Zero(t, st.ProtocolErrors)
	})
}

func TestServerAuthorizeOtherPath(t *testing.T) {
	h := newHandler()
	hook := &authHook{}
	_, addr := startAuthServer(t, h, hook)
	r := dialRaw(t, addr)
	require.Equal(t, 200, describe(r, r.base+"?token=abc").StatusCode)
	require.Equal(t, 200, setupURL(r, "rtsp://"+addr+"/live/other/trackID=0", 0).StatusCode)
	got := hook.last(t)
	assert.Equal(t, "SETUP", got.Method)
	assert.Equal(t, "live/other", got.Path)
	assert.Empty(t, got.Query, "the DESCRIBE's query is for another path")
}

func TestServerAuthorizeFailedDescribeLeavesNothing(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		h := newHandler()
		hook := &authHook{decide: func(r rtsp.AuthRequest) bool { return r.Method == "SETUP" }}
		_, addr := startAuthServer(t, h, hook)
		r := dialRaw(t, addr)
		assertRefused(t, describe(r, r.base+"?token=abc"), "DESCRIBE")
		require.Equal(t, 200, r.setup(0, tcpOffer(0, 1)).StatusCode)
		assert.Empty(t, hook.last(t).Query)
	})
	t.Run("not found", func(t *testing.T) {
		h := newHandler()
		hook := &authHook{}
		_, addr := startAuthServer(t, h, hook)
		r := dialRaw(t, addr)
		require.Equal(t, 200, describe(r, r.base+"?token=abc").StatusCode)
		require.Equal(t, 404, describe(r, r.base+"x?token=abc").StatusCode)
		resp := setupURL(r, r.base+"/trackID=0", 0)
		require.Equal(t, 200, resp.StatusCode)
		assert.Empty(t, hook.last(t).Query, "a failed DESCRIBE forgets the one before")
	})
}

func TestServerAuthorizeSecondSetup(t *testing.T) {
	h := newHandler()
	hook := &authHook{}
	_, addr := startAuthServer(t, h, hook)
	r := dialRaw(t, addr)
	require.Equal(t, 200, describe(r, r.base+"?token=abc").StatusCode)
	require.Equal(t, 200, r.setup(0, tcpOffer(0, 1)).StatusCode)
	require.Len(t, hook.requests(), 2)
	hook.deny.Store(true)
	require.Equal(t, 200, r.setup(1, tcpOffer(2, 3)).StatusCode, "the second SETUP is not asked")
	require.Equal(t, 200, r.play().StatusCode, "PLAY is not asked")
	assert.Len(t, hook.requests(), 2)
	assert.Equal(t, []int{0, 1}, h.session(t).Tracks())
}

func TestServerAuthorizeExpiresBetween(t *testing.T) {
	h := newHandler()
	hook := &authHook{decide: func(r rtsp.AuthRequest) bool { return r.Method == "DESCRIBE" }}
	srv, addr := startAuthServer(t, h, hook)
	r := dialRaw(t, addr)
	require.Equal(t, 200, describe(r, r.base+"?token=abc").StatusCode)
	assertRefused(t, r.setup(0, tcpOffer(0, 1)), "SETUP")
	got := hook.last(t)
	assert.Equal(t, "SETUP", got.Method)
	assert.Equal(t, "token=abc", got.Query, "the token is checked again at SETUP")
	assert.Empty(t, srv.AuthMemory(), "a refused SETUP forgets the DESCRIBE's query")
	assertRefused(t, r.setup(0, tcpOffer(0, 1)), "SETUP again")
	assert.Empty(t, hook.last(t).Query, "the refused query is not offered again")
	assert.Equal(t, 455, r.play().StatusCode)
	assert.Zero(t, srv.Stats().Sessions)
}

// A refused UDP SETUP claims no client port: another connection may set up
// with the very same ports.
func TestServerAuthorizeUDPRefusedClaimsNothing(t *testing.T) {
	h := newHandler()
	hook := &authHook{decide: func(r rtsp.AuthRequest) bool { return r.Query == "token=good" }}
	srv, addr := startUDPServer(t, h, rtsp.ServerConfig{Authorize: hook.authorize})
	p := newUDPPeer(t)

	a := dialRaw(t, addr)
	assertRefused(t, a.do("SETUP", a.base+"/trackID=0?token=bad", "Transport", p.offer()), "UDP SETUP")
	assert.Zero(t, srv.UDPClaims(), "a refused SETUP claims no port")

	b := dialRaw(t, addr)
	resp := b.do("SETUP", b.base+"/trackID=0?token=good", "Transport", p.offer())
	require.Equal(t, 200, resp.StatusCode, "the ports are free")
	assert.Equal(t, 1, srv.UDPClaims())
}

// The query of one connection's DESCRIBE is never inherited by another's
// SETUP.
func TestServerAuthorizeNoCrossConnection(t *testing.T) {
	h := newHandler()
	hook := &authHook{}
	_, addr := startAuthServer(t, h, hook)
	a := dialRaw(t, addr)
	require.Equal(t, 200, describe(a, a.base+"?token=abc").StatusCode)
	b := dialRaw(t, addr)
	require.Equal(t, 200, b.setup(0, tcpOffer(0, 1)).StatusCode)
	got := hook.last(t)
	assert.Equal(t, "SETUP", got.Method)
	assert.Equal(t, "live/cam", got.Path)
	assert.Empty(t, got.Query, "connection B inherits nothing of connection A")
	assert.Equal(t, b.c.LocalAddr().String(), got.Remote.String())
}

func TestServerAuthorizeSRTP(t *testing.T) {
	h := newHandler()
	hook := &authHook{}
	ts := startTLSServer(t, h, rtsp.ServerConfig{SRTP: true, MaxPendingPerIP: 64, Authorize: hook.authorize})

	t.Run("refused DESCRIBE", func(t *testing.T) {
		hook.deny.Store(true)
		defer hook.deny.Store(false)
		r, _ := dialRawTLS(t, ts.addr, ts.ca.Client())
		resp := describe(r, r.base+"?token=abc")
		assertRefused(t, resp, "DESCRIBE")
		assert.NotContains(t, string(resp.Body), "crypto")
		assert.NotContains(t, string(resp.Body), "inline:")
		assert.True(t, hook.last(t).TLS)
		// With no DESCRIBE answer the SETUP is refused by the hook first.
		assertRefused(t, r.setup(0, tcpOffer(0, 1)), "SETUP")
	})
	t.Run("the session's own path", func(t *testing.T) {
		r, _ := dialRawTLS(t, ts.addr, ts.ca.Client())
		resp := describe(r, r.base+"?token=abc")
		require.Equal(t, 200, resp.StatusCode)
		keys := srvSDPKeys(t, resp.Body)
		require.Equal(t, 200, r.setup(0, tcpOffer(0, 1)).StatusCode)
		asked := len(hook.requests())

		resp = describe(r, r.base+"?token=abc")
		require.Equal(t, 200, resp.StatusCode)
		assert.True(t, srvSameKeys(keys, srvSDPKeys(t, resp.Body)))
		assert.Len(t, hook.requests(), asked+1, "a DESCRIBE of the session's path is asked again")
		assert.Equal(t, "DESCRIBE", hook.last(t).Method)

		hook.deny.Store(true)
		defer hook.deny.Store(false)
		resp = describe(r, r.base+"?token=abc")
		assertRefused(t, resp, "DESCRIBE of the session's path")
		assert.NotContains(t, string(resp.Body), "inline:")
		require.Equal(t, 200, r.play().StatusCode, "the session goes on")
		s := h.session(t)
		assert.True(t, s.SRTP())
		assert.False(t, ended(s, 0))
	})
}

func TestServerAuthorizeErrorsHideQuery(t *testing.T) {
	h := newHandler()
	hook := &authHook{}
	srv, addr := startAuthServer(t, h, hook)
	r := dialRaw(t, addr)
	resp := describe(r, "rtsp://[::1/live/cam?token=SECRET")
	assert.Equal(t, 400, resp.StatusCode)
	assert.NotContains(t, fmt.Sprintf("%+v", resp), "SECRET")
	assert.NotContains(t, fmt.Sprintf("%+v", srv.Stats()), "SECRET")
	assert.Empty(t, hook.requests(), "a URL that does not parse is not asked about")
	assert.Empty(t, srv.AuthMemory())
}

func TestServerRTPInfoHasNoQuery(t *testing.T) {
	for _, hooked := range []bool{true, false} {
		t.Run(fmt.Sprintf("hook=%v", hooked), func(t *testing.T) {
			h := newHandler()
			hook := &authHook{}
			cfg := rtsp.ServerConfig{}
			if hooked {
				cfg.Authorize = hook.authorize
			}
			srv, addr := startServer(t, h, cfg)
			r := dialRaw(t, addr)
			require.Equal(t, 200, describe(r, r.base+"?token=SECRET").StatusCode)
			// GStreamer's form: the query behind the track suffix.
			require.Equal(t, 200, setupURL(r, r.base+"/trackID=0?token=SECRET", 0).StatusCode)
			require.Equal(t, 200, setupURL(r, r.base+"/trackID=1/?token=SECRET&x=1", 2).StatusCode)
			resp := r.play()
			require.Equal(t, 200, resp.StatusCode)
			s := h.session(t)
			_, seq0, ts0 := s.Origin(0)
			_, seq1, ts1 := s.Origin(1)
			assert.Equal(t, fmt.Sprintf("url=%s/trackID=0;seq=%d;rtptime=%d,url=%s/trackID=1/;seq=%d;rtptime=%d",
				r.base, seq0, ts0, r.base, seq1, ts1), resp.Header.Get("RTP-Info"))
			dump := s.TracksDump()
			assert.Contains(t, dump, "trackID=0")
			assert.NotContains(t, dump, "SECRET")
			assert.NotContains(t, fmt.Sprintf("%+v", s.TrackDescs()), "SECRET")
			assert.NotContains(t, fmt.Sprintf("%v", s.Grant()), "SECRET")
			assert.Empty(t, srv.AuthMemory())
			if hooked {
				assert.Equal(t, "token=SECRET", hook.last(t).Query)
			} else {
				assert.Empty(t, hook.requests())
			}
		})
	}
}

func TestServerAuthQueryCleared(t *testing.T) {
	h := newHandler()
	hook := &authHook{}
	srv, addr := startAuthServer(t, h, hook)
	r := dialRaw(t, addr)
	require.Equal(t, 200, describe(r, r.base+"?token=abc").StatusCode)
	assert.Equal(t, []string{"live/cam?token=abc"}, srv.AuthMemory(), "kept for the first SETUP")

	// A refused DESCRIBE forgets it.
	hook.deny.Store(true)
	assertRefused(t, describe(r, r.base+"?token=abc"), "DESCRIBE")
	assert.Empty(t, srv.AuthMemory())
	hook.deny.Store(false)

	require.Equal(t, 200, describe(r, r.base+"?token=abc").StatusCode)
	require.Len(t, srv.AuthMemory(), 1)
	require.Equal(t, 200, r.setup(0, tcpOffer(0, 1)).StatusCode)
	assert.Empty(t, srv.AuthMemory(), "the session exists: no query is kept")

	// A DESCRIBE after the session exists keeps nothing either.
	require.Equal(t, 200, describe(r, r.base+"?token=abc").StatusCode)
	assert.Empty(t, srv.AuthMemory())

	// Without a hook nothing is ever kept.
	ps, plain := startServer(t, newHandler(), rtsp.ServerConfig{})
	p := dialRaw(t, plain)
	require.Equal(t, 200, describe(p, p.base+"?token=abc").StatusCode)
	assert.Empty(t, ps.AuthMemory())
}

func TestServerAuthorizeTLS(t *testing.T) {
	h := newHandler()
	hook := &authHook{}
	ts := startTLSServer(t, h, rtsp.ServerConfig{Authorize: hook.authorize})

	p := dialRaw(t, ts.plain)
	require.Equal(t, 200, describe(p, p.base).StatusCode)
	got := hook.last(t)
	assert.False(t, got.TLS, "Serve")
	assert.Equal(t, p.c.LocalAddr().String(), got.Remote.String())

	s, tcp := dialRawTLS(t, ts.addr, ts.ca.Client())
	require.Equal(t, 200, describe(s, s.base).StatusCode)
	got = hook.last(t)
	assert.True(t, got.TLS, "ServeTLS")
	assert.Equal(t, tcp.LocalAddr().String(), got.Remote.String())
	require.Equal(t, 200, s.setup(0, tcpOffer(0, 1)).StatusCode)
	got = hook.last(t)
	assert.Equal(t, "SETUP", got.Method)
	assert.True(t, got.TLS)
}

// grantedHandler is a testHandler that also describes from a grant.
type grantedHandler struct {
	*testHandler
	gmu     sync.Mutex
	granted []string // path|grant of each DescribeGranted call
}

func (g *grantedHandler) DescribeGranted(path string, grant any) ([]rtsp.TrackDesc, bool) {
	g.gmu.Lock()
	g.granted = append(g.granted, fmt.Sprintf("%s|%v", path, grant))
	g.gmu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	tr, ok := g.tracks[path]
	return tr, ok
}

func (g *grantedHandler) grantedCalls() []string {
	g.gmu.Lock()
	defer g.gmu.Unlock()
	return append([]string(nil), g.granted...)
}

func TestServerDescribeGranted(t *testing.T) {
	t.Run("hook and DescribeGranted", func(t *testing.T) {
		g := &grantedHandler{testHandler: newHandler()}
		hook := &authHook{}
		srv, addr := startAuthServer(t, g, hook)
		r := dialRaw(t, addr)
		require.Equal(t, 200, describe(r, r.base+"?token=abc").StatusCode)
		assert.Equal(t, []string{"live/cam|grant-DESCRIBE-1"}, g.grantedCalls())

		// A SETUP without DESCRIBE describes with its own grant.
		s := dialRaw(t, addr)
		require.Equal(t, 200, s.setup(0, tcpOffer(0, 1)).StatusCode)
		assert.Equal(t, []string{"live/cam|grant-DESCRIBE-1", "live/cam|grant-SETUP-2"}, g.grantedCalls())

		// Not found from DescribeGranted is 404, counted as at HEAD.
		require.Equal(t, 404, describe(r, "rtsp://"+addr+"/live/nosuch").StatusCode)
		assert.Equal(t, uint64(1), srv.Stats().Rejected)
		assert.Empty(t, g.describePaths(), "Describe is never called")
	})
	t.Run("hook without DescribeGranted", func(t *testing.T) {
		h := newHandler()
		_, addr := startAuthServer(t, h, &authHook{})
		r := dialRaw(t, addr)
		require.Equal(t, 200, describe(r, r.base).StatusCode)
		assert.Equal(t, []string{"live/cam"}, h.describePaths())
	})
	t.Run("DescribeGranted without hook", func(t *testing.T) {
		g := &grantedHandler{testHandler: newHandler()}
		_, addr := startServer(t, g, rtsp.ServerConfig{})
		r := dialRaw(t, addr)
		require.Equal(t, 200, describe(r, r.base).StatusCode)
		s := dialRaw(t, addr)
		require.Equal(t, 200, s.setup(0, tcpOffer(0, 1)).StatusCode)
		assert.Equal(t, []string{"live/cam", "live/cam"}, g.describePaths())
		assert.Empty(t, g.grantedCalls())
	})
}

func TestServerNoHook(t *testing.T) {
	h := newHandler()
	srv, addr := startServer(t, h, rtsp.ServerConfig{})
	r := dialRaw(t, addr)
	require.Equal(t, 200, describe(r, r.base+"?token=abc").StatusCode)
	require.Equal(t, 200, setupURL(r, r.base+"/trackID=0?token=abc", 0).StatusCode)
	require.Equal(t, 200, r.setup(1, tcpOffer(2, 3)).StatusCode)
	resp := r.play()
	require.Equal(t, 200, resp.StatusCode)
	info := resp.Header.Get("RTP-Info")
	assert.Contains(t, info, "url="+r.base+"/trackID=0;")
	assert.False(t, strings.Contains(info, "?"), "RTP-Info has no query: %s", info)
	s := h.session(t)
	assert.Nil(t, s.Grant())
	assert.Equal(t, []int{0, 1}, s.Tracks())
	assert.Empty(t, srv.AuthMemory())
	st := srv.Stats()
	assert.Zero(t, st.Rejected)
	assert.Zero(t, st.ProtocolErrors)
	assert.Equal(t, 1, st.Sessions)
}

// The request's User-Agent is AuthRequest.UserAgent, at DESCRIBE and at a
// SETUP that is asked on its own; none is "".
func TestAuthRequestUserAgent(t *testing.T) {
	h := newHandler()
	hook := &authHook{}
	_, addr := startAuthServer(t, h, hook)
	r := dialRaw(t, addr)
	resp := r.do("DESCRIBE", r.base+"?token=abc", "Accept", "application/sdp", "User-Agent", "VLC/3.0")
	require.Equal(t, 200, resp.StatusCode)
	assert.Equal(t, "VLC/3.0", hook.last(t).UserAgent)
	require.Equal(t, 200, r.do("SETUP", r.base+"/trackID=0", "Transport", tcpOffer(0, 1), "User-Agent", "VLC/3.0 (setup)").StatusCode)
	assert.Equal(t, "VLC/3.0 (setup)", hook.last(t).UserAgent)

	r = dialRaw(t, addr)
	require.Equal(t, 200, describe(r, r.base).StatusCode)
	assert.Empty(t, hook.last(t).UserAgent)
}
