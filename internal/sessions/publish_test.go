package sessions

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/events"
	"github.com/ntt0601zcoder/open-streamer/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/internal/token"
)

const pubStream = "cams-cam1"

// newPublish returns a service on a fake clock at t0 with secretA in
// force; every name is served, without play_auth.
func newPublish(t *testing.T, bus *events.Bus) (*Service, *fakeClock) {
	t.Helper()
	s, clk, _ := newTest(t, bus)
	s.Configure(Settings{Secret: secretA})
	return s, clk
}

// pubToken is a publish token of pubStream under secretA.
func pubToken(t *testing.T, id string, exp time.Time) string {
	t.Helper()
	return sign(t, secretA, token.Publish, pubStream, id, exp)
}

func pubReq(proto Output, stream, tok, remote string, required bool) PublishRequest {
	q := ""
	if tok != "" {
		q = "x=1&token=" + tok
	}
	return PublishRequest{
		Protocol: proto, Stream: stream, Query: QueryOf(q), Remote: netip.MustParseAddrPort(remote), Required: required,
	}
}

// pubRefused is openstreamer_publish_refused_total{protocol,reason}.
func pubRefused(s *Service, proto Output, reason string) uint64 {
	for i, r := range publishRefuseReasons {
		if r == reason {
			return s.pubRefusedN[publishIndex(proto)][i].Load()
		}
	}
	return 0
}

// pubRefusedTotal is the sum of every publish refusal series.
func pubRefusedTotal(s *Service) uint64 {
	var n uint64
	for p := range s.pubRefusedN {
		for i := range s.pubRefusedN[p] {
			n += s.pubRefusedN[p][i].Load()
		}
	}
	return n
}

// revokedTotal is the sum of openstreamer_sessions_revoked_total.
func revokedTotal(s *Service) uint64 {
	var n uint64
	for o := range s.revokedN {
		for i := range s.revokedN[o] {
			n += s.revokedN[o][i].Load()
		}
	}
	return n
}

// stateSize is the internal size probe: the per-name entries (stream
// states, served states) and the forgotten marks.
func stateSize(s *Service) int {
	s.streamsMu.Lock()
	defer s.streamsMu.Unlock()
	n := len(*s.streams.Load()) + len(s.forgotten)
	s.servedMu.Lock()
	n += len(*s.served.Load())
	s.servedMu.Unlock()
	return n
}

// collect renders s's series.
func collect(t *testing.T, s *Service) []metricstest.Sample {
	t.Helper()
	var reg metrics.Registry
	reg.Register(s.Collect)
	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	samples, err := metricstest.Parse(strings.NewReader(rec.Body.String()))
	require.NoError(t, err, rec.Body.String())
	return samples
}

// kickCounter is a kick func and how many times it ran.
type kickCounter struct{ n atomic.Int32 }

func (k *kickCounter) kick() { k.n.Add(1) }

func (k *kickCounter) waitOnce(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool { return k.n.Load() >= 1 }, waitFor, time.Millisecond)
	assert.Equal(t, int32(1), k.n.Load())
}

func TestAuthorizePublish(t *testing.T) {
	s, _ := newPublish(t, nil)
	exp := t0.Add(time.Hour)
	good := pubToken(t, "pub-1", exp)

	g, err := s.AuthorizePublish(pubReq(RTMP, pubStream, good, "192.0.2.9:4000", true))
	require.NoError(t, err)
	assert.True(t, g.Publish)
	assert.True(t, g.Authorized)
	assert.Equal(t, "pub-1", g.TokenID)
	assert.True(t, exp.Equal(g.Expires))
	assert.Equal(t, pubStream, g.Stream)
	assert.Equal(t, pubStream, g.Served)
	assert.Equal(t, RTMP, g.Output)

	cases := []struct {
		name   string
		r      PublishRequest
		err    error
		proto  Output
		reason string
	}{
		{"another stream's", pubReq(RTMP, "public-cam1", good, "192.0.2.9:4000", true), ErrInvalid, RTMP, refuseInvalid},
		{"a play token", pubReq(RTMP, pubStream, sign(t, secretA, token.Play, pubStream, "", exp), "192.0.2.9:4000", true), ErrInvalid, RTMP, refuseInvalid},
		{"another secret's", pubReq(RTMP, pubStream, sign(t, secretB, token.Publish, pubStream, "", exp), "192.0.2.9:4000", true), ErrInvalid, RTMP, refuseInvalid},
		{"an empty value", pubReq(RTMP, pubStream, "%zz", "192.0.2.9:4000", true), ErrInvalid, RTMP, refuseInvalid},
		{"expired", pubReq(SRT, pubStream, pubToken(t, "", t0), "192.0.2.9:4000", true), ErrExpired, SRT, refuseExpired},
		{"none", pubReq(RTSP, pubStream, "", "192.0.2.9:4000", true), ErrMissing, RTSP, refuseMissing},
	}
	for _, c := range cases {
		before := pubRefused(s, c.proto, c.reason)
		_, err := s.AuthorizePublish(c.r)
		require.ErrorIs(t, err, c.err, c.name)
		require.ErrorIs(t, err, ErrForbidden, c.name)
		assert.Equal(t, before+1, pubRefused(s, c.proto, c.reason), c.name)
	}
	assert.Equal(t, uint64(4), pubRefused(s, RTMP, refuseInvalid))
	assert.Equal(t, uint64(len(cases)), pubRefusedTotal(s), "nothing else counted")
	assert.Zero(t, refusedTotal(s), "no play refusal")

	// No secret configured: a token verifies nothing.
	bare, _, _ := newTest(t, nil)
	_, err = bare.AuthorizePublish(pubReq(SRT, pubStream, good, "192.0.2.9:4000", true))
	require.ErrorIs(t, err, ErrInvalid)
	assert.Equal(t, uint64(1), pubRefused(bare, SRT, refuseInvalid))
	assert.Equal(t, uint64(1), pubRefusedTotal(bare))

	// A protocol no publisher arrives on is refused and counts nothing.
	_, err = s.AuthorizePublish(pubReq(HLS, pubStream, good, "192.0.2.9:4000", true))
	require.ErrorIs(t, err, ErrInvalid)
	assert.Equal(t, uint64(len(cases)), pubRefusedTotal(s))

	// The errors say why, and nothing of the token.
	for _, e := range []error{ErrMissing, ErrInvalid, ErrExpired, ErrHeld} {
		assert.True(t, errors.Is(e, ErrForbidden), e)
		assert.True(t, strings.HasPrefix(e.Error(), "sessions: "), e)
	}

	// A nil service: an open route is admitted, a token route is not.
	var nilSvc *Service
	g, err = nilSvc.AuthorizePublish(pubReq(RTMP, pubStream, "", "192.0.2.9:4000", false))
	require.NoError(t, err)
	assert.True(t, g.Publish)
	assert.False(t, g.Authorized)
	_, err = nilSvc.AuthorizePublish(pubReq(RTMP, pubStream, good, "192.0.2.9:4000", true))
	require.ErrorIs(t, err, ErrInvalid)
}

func TestAuthorizePublishOpen(t *testing.T) {
	s, _ := newPublish(t, nil)
	exp := t0.Add(time.Hour)

	g, err := s.AuthorizePublish(pubReq(RTMP, pubStream, "", "192.0.2.9:4000", false))
	require.NoError(t, err)
	assert.True(t, g.Publish)
	assert.False(t, g.Authorized)
	assert.True(t, g.Expires.IsZero())

	g, err = s.AuthorizePublish(pubReq(SRT, pubStream, pubToken(t, "pub-2", exp), "192.0.2.9:4000", false))
	require.NoError(t, err)
	assert.True(t, g.Authorized)
	assert.Equal(t, "pub-2", g.TokenID)
	assert.True(t, exp.Equal(g.Expires), "its expiry kept")

	for _, bad := range []string{
		sign(t, secretA, token.Play, pubStream, "", exp), // a play token
		pubToken(t, "", t0), // expired
		"garbage",
	} {
		g, err = s.AuthorizePublish(pubReq(RTSP, pubStream, bad, "192.0.2.9:4000", false))
		require.NoError(t, err)
		assert.False(t, g.Authorized)
		assert.Empty(t, g.TokenID)
		assert.True(t, g.Expires.IsZero())
	}
	assert.Zero(t, pubRefusedTotal(s))
}

func TestPublishSessionRecord(t *testing.T) {
	s, _ := newPublish(t, nil)
	exp := t0.Add(time.Hour)
	g, err := s.AuthorizePublish(pubReq(RTMP, pubStream, pubToken(t, "pub-1", exp), "192.0.2.9:4000", true))
	require.NoError(t, err)
	pub := s.OpenPublish(g, nil)
	require.NotNil(t, pub)
	pub.Add(1000)
	pub.Add(24)
	play := s.Open(grant(HLS), Detail{}, nil)
	require.NotNil(t, play)

	recs, total := s.List(Filter{})
	require.Equal(t, 2, total)
	r, ok := s.Get(pub.ID())
	require.True(t, ok)
	assert.Equal(t, DirPublish, r.Direction)
	assert.Equal(t, RTMP, r.Output)
	assert.Equal(t, pubStream, r.Stream)
	assert.Equal(t, pubStream, r.Served)
	assert.Equal(t, "192.0.2.9:4000", r.Remote)
	assert.True(t, r.Authorized)
	assert.Equal(t, "pub-1", r.TokenID)
	require.NotNil(t, r.TokenExpiresAt)
	assert.True(t, exp.Equal(*r.TokenExpiresAt))
	assert.Equal(t, uint64(1024), r.Bytes, "the bytes the publisher sent")
	assert.Contains(t, recs, r)

	pr, ok := s.Get(play.ID())
	require.True(t, ok)
	assert.Equal(t, DirPlay, pr.Direction)

	recs, total = s.List(Filter{Direction: DirPublish})
	require.Equal(t, 1, total)
	assert.Equal(t, pub.ID(), recs[0].ID)
	recs, total = s.List(Filter{Direction: DirPlay})
	require.Equal(t, 1, total)
	assert.Equal(t, play.ID(), recs[0].ID)
	_, total = s.List(Filter{Direction: DirPublish, Output: HLS})
	assert.Zero(t, total)

	b, err := json.Marshal(r)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"direction":"publish"`)

	// Only a publisher's grant opens a publish session, and only it.
	assert.Nil(t, s.OpenPublish(grant(RTMP), nil))
	assert.Nil(t, s.Open(g, Detail{}, nil))
	hls := g
	hls.Output = HLS
	assert.Nil(t, s.OpenPublish(hls, nil))
	var nilSvc *Service
	assert.Nil(t, nilSvc.OpenPublish(g, nil))
	_, total = s.List(Filter{})
	assert.Equal(t, 2, total)
}

func TestPublishNotInPlayCounts(t *testing.T) {
	s, _ := newPublish(t, nil)
	g, err := s.AuthorizePublish(pubReq(RTMP, pubStream, "", "192.0.2.9:4000", false))
	require.NoError(t, err)
	x := s.OpenPublish(g, nil)
	require.NotNil(t, x)

	assert.Empty(t, s.Counts(pubStream))
	for _, o := range Outputs {
		live, started := s.Totals(o)
		assert.Zero(t, live, o)
		assert.Zero(t, started, o)
	}
	samples := collect(t, s)
	find := func(name string, labels ...string) float64 {
		v, ok := metricstest.Find(samples, name, labels...)
		require.True(t, ok, "%s %v", name, labels)
		return v
	}
	assert.InDelta(t, 1.0, find("openstreamer_publish_sessions", "protocol", "rtmp"), 0)
	assert.InDelta(t, 0.0, find("openstreamer_publish_sessions", "protocol", "srt"), 0)
	assert.InDelta(t, 1.0, find("openstreamer_publish_sessions_started_total", "protocol", "rtmp"), 0)
	assert.InDelta(t, 0.0, find("openstreamer_publish_sessions_started_total", "protocol", "rtsp"), 0)
	for _, x := range samples {
		for _, l := range []string{"stream", "path", "token", "remote", "id", "name"} {
			assert.NotContains(t, x.Labels, l, x.Name)
		}
	}

	x.Close()
	samples = collect(t, s)
	assert.InDelta(t, 0.0, find("openstreamer_publish_sessions", "protocol", "rtmp"), 0)
	assert.InDelta(t, 1.0, find("openstreamer_publish_sessions_started_total", "protocol", "rtmp"), 0)
}

func TestCountRefusedPublish(t *testing.T) {
	s, _ := newPublish(t, nil)
	for _, r := range []string{"unknown", "taken", "busy", "limit", "failed", "encrypted", "no_reader"} {
		s.CountRefusedPublish(SRT, r)
	}
	s.CountRefusedPublish(SRT, "nope")
	s.CountRefusedPublish(HLS, "unknown")
	var nilSvc *Service
	nilSvc.CountRefusedPublish(SRT, "unknown")
	assert.Equal(t, uint64(7), pubRefusedTotal(s))

	samples := collect(t, s)
	v, ok := metricstest.Find(samples, "openstreamer_publish_refused_total", "protocol", "srt", "reason", "no_reader")
	require.True(t, ok)
	assert.InDelta(t, 1.0, v, 0)
	v, ok = metricstest.Find(samples, "openstreamer_publish_refused_total", "protocol", "rtmp", "reason", "held")
	require.True(t, ok)
	assert.InDelta(t, 0.0, v, 0)
}

func TestPublishKickHolds(t *testing.T) {
	s, clk := newPublish(t, nil)
	tok := pubToken(t, "pub-1", t0.Add(time.Hour))
	g, err := s.AuthorizePublish(pubReq(RTMP, pubStream, tok, "192.0.2.9:4000", true))
	require.NoError(t, err)
	var k kickCounter
	x := s.OpenPublish(g, k.kick)
	require.True(t, s.Kick(x.ID()))
	k.waitOnce(t)
	assert.Equal(t, Kicked, x.Revoked())
	_, ok := s.Get(x.ID())
	assert.False(t, ok)
	assert.Zero(t, revokedTotal(s), "the play revokes count no publisher")

	for _, at := range []time.Duration{0, 59 * time.Second} {
		clk.Set(t0.Add(at))
		s.Sweep(t0.Add(at))
		for _, proto := range []Output{RTMP, SRT, RTSP} {
			_, err := s.AuthorizePublish(pubReq(proto, pubStream, tok, "192.0.2.9:5555", true))
			require.ErrorIs(t, err, ErrHeld, "%s at %s", proto, at)
			require.ErrorIs(t, err, ErrForbidden)
		}
	}
	for _, proto := range []Output{RTMP, SRT, RTSP} {
		assert.Equal(t, uint64(2), pubRefused(s, proto, refuseHeld), proto)
	}
	// Another stream, another address and another token are not held.
	other := sign(t, secretA, token.Publish, "cams-cam2", "pub-1", t0.Add(time.Hour))
	_, err = s.AuthorizePublish(pubReq(RTMP, "cams-cam2", other, "192.0.2.9:4000", true))
	require.NoError(t, err)
	_, err = s.AuthorizePublish(pubReq(RTMP, pubStream, tok, "192.0.2.10:4000", true))
	require.NoError(t, err)
	_, err = s.AuthorizePublish(pubReq(RTMP, pubStream, pubToken(t, "pub-2", t0.Add(time.Hour)), "192.0.2.9:4000", true))
	require.NoError(t, err)
	// A play of the same viewer is not held.
	_, err = s.Authorize(Request{Output: RTMP, Served: pubStream, Query: QueryOf("token=" + tok), Remote: netip.MustParseAddrPort("192.0.2.9:4000")})
	require.NoError(t, err)
	_, err = s.Authorize(Request{Output: SRT, Served: pubStream, Remote: netip.MustParseAddrPort("192.0.2.9:4000")})
	require.NoError(t, err)
	assert.Zero(t, refusedTotal(s))

	clk.Set(t0.Add(KickHold))
	s.Sweep(t0.Add(KickHold))
	_, err = s.AuthorizePublish(pubReq(SRT, pubStream, tok, "192.0.2.9:4000", true))
	require.NoError(t, err, "the hold lapsed")

	// The hold applies on an open route too: it is per address.
	g, err = s.AuthorizePublish(pubReq(RTMP, pubStream, "", "198.51.100.1:4000", false))
	require.NoError(t, err)
	y := s.OpenPublish(g, nil)
	require.True(t, s.Kick(y.ID()))
	_, err = s.AuthorizePublish(pubReq(RTSP, pubStream, "", "198.51.100.1:4001", false))
	require.ErrorIs(t, err, ErrHeld)
}

// CheckHold asks again of a grant made before a kick: held now, it is
// refused and counted held; a grant of no publisher, a nil service and a
// lapsed hold hold nothing (final wave M4).
func TestCheckHold(t *testing.T) {
	s, clk := newPublish(t, nil)
	tok := pubToken(t, "pub-1", t0.Add(time.Hour))
	first, err := s.AuthorizePublish(pubReq(RTSP, pubStream, tok, "192.0.2.9:4000", true))
	require.NoError(t, err)
	second, err := s.AuthorizePublish(pubReq(RTSP, pubStream, tok, "192.0.2.9:4001", true))
	require.NoError(t, err)
	require.NoError(t, s.CheckHold(second), "nothing is held yet")
	x := s.OpenPublish(first, nil)
	require.True(t, s.Kick(x.ID()))
	err = s.CheckHold(second)
	require.ErrorIs(t, err, ErrHeld)
	require.ErrorIs(t, err, ErrForbidden)
	assert.Equal(t, uint64(1), pubRefused(s, RTSP, refuseHeld))
	require.NoError(t, s.CheckHold(Grant{Stream: pubStream, Output: RTSP}), "a play grant")
	var none *Service
	require.NoError(t, none.CheckHold(second))
	clk.Set(t0.Add(KickHold))
	s.Sweep(t0.Add(KickHold))
	require.NoError(t, s.CheckHold(second), "the hold lapsed")
}

func TestPublishExpiry(t *testing.T) {
	r := &recorder{}
	s, clk := newPublish(t, runBus(t, r))
	g, err := s.AuthorizePublish(pubReq(RTMP, pubStream, pubToken(t, "pub-1", t0.Add(10*time.Second)), "192.0.2.9:4000", true))
	require.NoError(t, err)
	var k kickCounter
	x := s.OpenPublish(g, k.kick)
	s.Sweep(t0.Add(9 * time.Second))
	_, ok := s.Get(x.ID())
	require.True(t, ok)
	s.Sweep(t0.Add(10 * time.Second))
	k.waitOnce(t)
	assert.Equal(t, TokenExpired, x.Revoked())
	_, ok = s.Get(x.ID())
	assert.False(t, ok)
	r.wait(t, 2)
	ends := r.of(events.SessionEnded.Type())
	require.Len(t, ends, 1)
	assert.Equal(t, TokenExpired, ends[0].Data.(events.SessionEnd).Reason)

	// An open route's token expires too.
	clk.Set(t0.Add(20 * time.Second))
	g, err = s.AuthorizePublish(pubReq(SRT, "cams-cam9", sign(t, secretA, token.Publish, "cams-cam9", "", t0.Add(30*time.Second)), "192.0.2.9:4000", false))
	require.NoError(t, err)
	require.True(t, g.Authorized)
	open := s.OpenPublish(g, nil)
	s.Sweep(t0.Add(30 * time.Second))
	assert.Equal(t, TokenExpired, open.Revoked())

	// A new secret ends a token route's publisher, not an open route's.
	clk.Set(t0.Add(time.Minute))
	exp := t0.Add(time.Hour)
	g, err = s.AuthorizePublish(pubReq(RTMP, pubStream, pubToken(t, "pub-3", exp), "192.0.2.9:4000", true))
	require.NoError(t, err)
	var kr kickCounter
	required := s.OpenPublish(g, kr.kick)
	g, err = s.AuthorizePublish(pubReq(RTSP, "cams-cam2", "", "192.0.2.9:4000", false))
	require.NoError(t, err)
	tokenless := s.OpenPublish(g, nil)
	g, err = s.AuthorizePublish(pubReq(SRT, "cams-cam3", sign(t, secretA, token.Publish, "cams-cam3", "", exp), "192.0.2.9:4000", false))
	require.NoError(t, err)
	openTok := s.OpenPublish(g, nil)

	s.Sweep(t0.Add(time.Minute + time.Second))
	_, ok = s.Get(required.ID())
	require.True(t, ok, "the secret in force verifies it")
	s.Configure(Settings{Secret: secretA}) // the same secret: nothing changes
	s.Sweep(t0.Add(time.Minute + 2*time.Second))
	_, ok = s.Get(required.ID())
	require.True(t, ok)

	s.Configure(Settings{Secret: secretB})
	s.Sweep(t0.Add(time.Minute + 3*time.Second))
	kr.waitOnce(t)
	assert.Equal(t, Auth, required.Revoked())
	_, ok = s.Get(tokenless.ID())
	assert.True(t, ok, "an open route's publisher without a token is kept")
	assert.Equal(t, Auth, openTok.Revoked(), "a new secret ends every publisher whose token it no longer verifies")
	_, ok = s.Get(openTok.ID())
	assert.False(t, ok)
	assert.Zero(t, revokedTotal(s))
}

func TestPublishEvents(t *testing.T) {
	r := &recorder{}
	s, _ := newPublish(t, runBus(t, r))
	// The bucket of inferred sessions' events is empty: a publisher's
	// events never take from it.
	s.bucketMu.Lock()
	s.tokens = 0
	s.bucketMu.Unlock()
	g, err := s.AuthorizePublish(pubReq(SRT, pubStream, pubToken(t, "pub-1", t0.Add(time.Hour)), "192.0.2.9:4000", true))
	require.NoError(t, err)
	x := s.OpenPublish(g, nil)
	x.Add(188)
	x.CloseWith("eof")
	r.wait(t, 2)
	evs := r.all()
	require.Len(t, evs, 2)
	assert.Equal(t, events.SessionStarted.Type(), evs[0].Type)
	assert.Equal(t, pubStream, evs[0].Stream)
	d := evs[0].Data.(events.Session)
	assert.Equal(t, DirPublish, d.Direction)
	assert.Equal(t, "srt", d.Output)
	assert.Equal(t, pubStream, d.Served)
	assert.Equal(t, "pub-1", d.TokenID)
	assert.True(t, d.Authorized)
	assert.Equal(t, events.SessionEnded.Type(), evs[1].Type)
	e := evs[1].Data.(events.SessionEnd)
	assert.Equal(t, DirPublish, e.Direction)
	assert.Equal(t, "eof", e.Reason)
	assert.Equal(t, uint64(188), e.Bytes)
	assert.Zero(t, s.suppressed.Load())

	body, err := events.Encode(evs[0])
	require.NoError(t, err)
	assert.Contains(t, string(body), `"direction":"publish"`)
}

func TestRevoke(t *testing.T) {
	r := &recorder{}
	s, _ := newPublish(t, runBus(t, r))
	g, err := s.AuthorizePublish(pubReq(RTMP, pubStream, "", "192.0.2.9:4000", false))
	require.NoError(t, err)
	var k kickCounter
	x := s.OpenPublish(g, k.kick)
	require.True(t, s.Revoke(x.ID(), Auth))
	k.waitOnce(t)
	assert.Equal(t, Auth, x.Revoked())
	x.CloseWith(closed)
	assert.Equal(t, Auth, x.Revoked())
	assert.False(t, s.Revoke(x.ID(), Auth), "no longer live")
	assert.False(t, s.Kick(x.ID()))
	r.wait(t, 2)
	ends := r.of(events.SessionEnded.Type())
	require.Len(t, ends, 1)
	assert.Equal(t, Auth, ends[0].Data.(events.SessionEnd).Reason)
	assert.Equal(t, int32(1), k.n.Load())

	// No hold: the same viewer is admitted at once.
	_, err = s.AuthorizePublish(pubReq(RTMP, pubStream, "", "192.0.2.9:4000", false))
	require.NoError(t, err)
	assert.Nil(t, s.holds.m.Load())

	assert.False(t, s.Revoke("0123456789abcdef0123456789abcdef", Auth))
	// Only a revoke's fixed reasons: another leaves the session live.
	q := s.OpenPublish(g, nil)
	for _, bad := range []string{"", Idle, "closed", "shutdown", "whatever"} {
		assert.False(t, s.Revoke(q.ID(), bad), bad)
	}
	_, ok := s.Get(q.ID())
	assert.True(t, ok)
	assert.True(t, s.Revoke(q.ID(), TokenExpired))
	assert.False(t, s.Revoke("nope", Auth))
	var nilSvc *Service
	assert.False(t, nilSvc.Revoke(x.ID(), Auth))

	// A player's revoke is counted as its kick is.
	p := s.Open(grant(RTSP), Detail{}, nil)
	require.True(t, s.Revoke(p.ID(), Auth))
	assert.Equal(t, uint64(1), s.revokedN[RTSP.index()][revokeIndex(Auth)].Load())
}

func TestForget(t *testing.T) {
	s, _, _ := newTest(t, nil)
	assert.Zero(t, stateSize(s))

	// No session open: the state goes at once.
	s.Open(grant(RTMP), Detail{}, nil).Close()
	ts := grant(HLS)
	ts.Timeshift = true
	s.Open(ts, Detail{}, nil).Close()
	require.Equal(t, 3, stateSize(s), "the stream, its live and its timeshift served names")
	s.Forget("cam")
	assert.Zero(t, stateSize(s))
	assert.Empty(t, s.Counts("cam"))

	// A name never seen leaves no mark.
	s.Forget("never")
	assert.Zero(t, stateSize(s))

	// A session open: kept until it closes.
	x := s.Open(grant(RTMP), Detail{}, nil)
	s.Forget("cam")
	assert.Equal(t, map[Output]int{RTMP: 1}, s.Counts("cam"))
	y := s.Open(grant(SRT), Detail{}, nil)
	x.Close()
	assert.Equal(t, map[Output]int{SRT: 1}, s.Counts("cam"))
	assert.NotZero(t, stateSize(s))
	y.Close()
	assert.Zero(t, stateSize(s))

	// A later session makes the state anew, and no Forget prunes it.
	z := s.Open(grant(RTMP), Detail{}, nil)
	z.Close()
	assert.Equal(t, 2, stateSize(s))
	s.Forget("cam")
	assert.Zero(t, stateSize(s))

	// A publisher holds its name as a player does, and other names stay.
	other := grant(RTMP)
	other.Stream, other.Served = "other", "other"
	s.Open(other, Detail{}, nil)
	g, err := s.AuthorizePublish(PublishRequest{Protocol: RTSP, Stream: "cam", Remote: netip.MustParseAddrPort("192.0.2.9:4000")})
	require.NoError(t, err)
	pub := s.OpenPublish(g, nil)
	s.Forget("cam")
	assert.Equal(t, 4, stateSize(s), "cam's stream and mark, other's stream and served name")
	require.True(t, s.Kick(pub.ID()))
	assert.Equal(t, 2, stateSize(s))
	assert.Equal(t, map[Output]int{RTMP: 1}, s.Counts("other"))

	var nilSvc *Service
	nilSvc.Forget("cam")
}

func TestForgetAfterIdle(t *testing.T) {
	s, _, l := newTest(t, nil)
	x := inferred(t, s, grant(HLS), "player")
	s.Forget("cam")
	l.setFail("cam", true) // the stream is gone
	assert.Equal(t, map[Output]int{HLS: 1}, s.Counts("cam"))
	s.Sweep(t0.Add(defaultIdle - time.Second))
	_, ok := s.Get(x.ID())
	require.True(t, ok, "kept until the idle timeout")
	assert.NotZero(t, stateSize(s))
	s.Sweep(t0.Add(defaultIdle))
	_, ok = s.Get(x.ID())
	assert.False(t, ok)
	assert.Zero(t, stateSize(s))
}

func TestForgetSharedServed(t *testing.T) {
	// A served name cam made, still held by a record of another stream,
	// keeps cam's mark until that record releases it: nothing is left.
	s, _, _ := newTest(t, nil)
	g := grant(RTMP)
	g.Served = "shared"
	s.Open(g, Detail{}, nil).Close()
	o := grant(SRT)
	o.Stream, o.Served = "other", "shared"
	x := s.Open(o, Detail{}, nil)
	s.Forget("cam")
	assert.Equal(t, 3, stateSize(s), "other's stream, the shared served name, cam's mark")
	s.Sweep(t0.Add(time.Second))
	assert.Equal(t, 3, stateSize(s), "still held")
	x.Close()
	assert.Equal(t, 1, stateSize(s), "other's stream only")
	assert.Zero(t, s.nForgotten.Load())

	// The sweep prunes it too, when the release left it.
	y := s.Open(g, Detail{}, nil) // remakes cam and shared
	z := s.Open(o, Detail{}, nil)
	y.Close()
	s.Forget("cam")
	require.Equal(t, 3, stateSize(s))
	s.streamsMu.Lock()
	delete(s.forgotten, "cam") // the release misses the mark (a race)
	s.streamsMu.Unlock()
	z.Close()
	s.streamsMu.Lock()
	s.forgotten["cam"] = struct{}{}
	s.streamsMu.Unlock()
	require.Equal(t, 3, stateSize(s))
	s.Sweep(t0.Add(2 * time.Second))
	assert.Equal(t, 1, stateSize(s))
}

func TestMintPublish(t *testing.T) {
	s := newGate(t, true)
	text, _, err := s.Mint(token.Publish, "cam", time.Hour, "pub-9")
	require.NoError(t, err)
	g, err := s.AuthorizePublish(pubReq(RTMP, "cam", text, "192.0.2.9:4000", true))
	require.NoError(t, err)
	assert.True(t, g.Authorized)
	assert.Equal(t, "pub-9", g.TokenID)
	_, err = s.Authorize(request(RTMP, "cam", "token="+text, "192.0.2.9:4000"))
	require.ErrorIs(t, err, ErrForbidden, "a publish token plays nothing")
	assert.Equal(t, uint64(1), refusedCount(s, RTMP, refuseInvalid))

	play, _, err := s.Mint(token.Play, "cam", time.Hour, "")
	require.NoError(t, err)
	_, err = s.AuthorizePublish(pubReq(RTMP, "cam", play, "192.0.2.9:4000", true))
	require.ErrorIs(t, err, ErrInvalid, "a play token publishes nothing")
	_, _, err = s.Mint("record", "cam", time.Hour, "")
	require.Error(t, err)
}

func TestForgetSweep(t *testing.T) {
	// A mark whose prune a release missed (a race the release and Forget
	// close between them) is the sweep's.
	s, _, _ := newTest(t, nil)
	s.Open(grant(RTMP), Detail{}, nil).Close()
	s.streamsMu.Lock()
	s.forgotten["cam"] = struct{}{}
	s.nForgotten.Add(1)
	s.streamsMu.Unlock()
	require.Equal(t, 3, stateSize(s))
	s.Sweep(t0.Add(time.Second))
	assert.Zero(t, stateSize(s))
	assert.Zero(t, s.nForgotten.Load())
}

func TestForgetRace(t *testing.T) {
	// Opens and closes racing Forget lose no count: the sessions left open
	// are counted, and once they close the forgotten name leaves nothing.
	s, _, _ := newTest(t, nil)
	const workers, rounds, keep = 8, 300, 5
	var wg sync.WaitGroup
	stop := make(chan struct{})
	var forgets sync.WaitGroup
	forgets.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				s.Forget("cam")
			}
		}
	})
	kept := make(chan *Session, workers*keep)
	for w := range workers {
		wg.Go(func() {
			for i := range rounds {
				g := ipGrant(RTMP, w*rounds+i)
				if w%2 == 1 {
					g.Output = HLS
					x := inferred(t, s, g, ua(i))
					if i < keep {
						kept <- x
						continue
					}
					x.Close()
					continue
				}
				x := s.Open(g, Detail{}, nil)
				if i < keep {
					kept <- x
					continue
				}
				x.Close()
			}
		})
	}
	wg.Wait()
	close(stop)
	forgets.Wait()
	close(kept)
	counts := s.Counts("cam")
	assert.Equal(t, workers/2*keep, counts[RTMP])
	assert.Equal(t, workers/2*keep, counts[HLS])
	live, _ := s.Totals(RTMP)
	assert.Equal(t, workers/2*keep, live)
	for x := range kept {
		x.Close()
	}
	assert.Empty(t, s.Counts("cam"))
	s.Forget("cam")
	assert.Zero(t, stateSize(s))
}

func TestPublishRequestHidden(t *testing.T) {
	r := PublishRequest{
		Protocol: RTMP, Stream: pubStream, Query: QueryOf("token=SECRET-TEXT"),
		Remote: netip.MustParseAddrPort("203.0.113.77:4000"), Secure: true, Required: true,
	}
	const want = "sessions.PublishRequest(cams-cam1, rtmp)"
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		assert.Equal(t, want, fmt.Sprintf(verb, r), verb)
	}
	assert.Equal(t, want, r.String())
	assert.Equal(t, want, r.LogValue().String())
	b, err := json.Marshal(struct{ R PublishRequest }{r})
	require.NoError(t, err)
	assert.Equal(t, `{"R":"`+want+`"}`, string(b))
	var buf strings.Builder
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "r", r, "p", &r)
	nested := fmt.Sprintf("%+v %#v", []any{r}, map[string]PublishRequest{"a": r})
	for _, out := range []string{buf.String(), nested, string(b)} {
		assert.NotContains(t, out, "SECRET")
		assert.NotContains(t, out, "203.0.113.77")
	}

	// The publisher's Grant formats as a player's does.
	s, _ := newPublish(t, nil)
	g, err := s.AuthorizePublish(pubReq(RTMP, pubStream, pubToken(t, "LEAKID", t0.Add(time.Hour)), "203.0.113.77:4000", true))
	require.NoError(t, err)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		assert.Equal(t, "sessions.Grant(cams-cam1, rtmp)", fmt.Sprintf(verb, g), verb)
	}
}
