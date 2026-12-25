package sessions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

var (
	secretA = []byte("0123456789abcdef-secret-A")
	secretB = []byte("0123456789abcdef-secret-B")
)

// streamTable is Options.Lookup for the gate's tests: a served name to its
// stream and play_auth; a name not in it is not served.
type streamTable map[string]Info

func (m streamTable) lookup(served string) (Info, bool) {
	i, ok := m[served]
	return i, ok
}

// newGate returns a service on a fake clock at t0 with secretA in force,
// serving cam and cam_720p (of cam) with play_auth as given.
func newGate(t *testing.T, playAuth bool) *Service {
	t.Helper()
	clk := &fakeClock{t: t0}
	m := streamTable{"cam": {Stream: "cam", PlayAuth: playAuth}, "cam_720p": {Stream: "cam", PlayAuth: playAuth}}
	s := New(Options{Lookup: m.lookup, Now: clk.Now})
	s.Configure(Settings{Secret: secretA})
	return s
}

// sign returns a play token of stream under secret, expiring at exp.
func sign(t *testing.T, secret []byte, action token.Action, stream, id string, exp time.Time) string {
	t.Helper()
	text, err := token.Sign(secret, token.Claims{Action: action, Stream: stream, Expires: exp, ID: id})
	require.NoError(t, err)
	return text
}

// refusedCount is openstreamer_play_refused_total{output,reason}.
func refusedCount(s *Service, out Output, reason string) uint64 {
	for i, r := range refuseReasons {
		if r == reason {
			return s.refusedN[out.index()][i].Load()
		}
	}
	return 0
}

// refusedTotal is the sum of every refusal series.
func refusedTotal(s *Service) uint64 {
	var n uint64
	for o := range s.refusedN {
		for i := range s.refusedN[o] {
			n += s.refusedN[o][i].Load()
		}
	}
	return n
}

func request(out Output, served, query, remote string) Request {
	return Request{Output: out, Served: served, Query: QueryOf(query), Remote: netip.MustParseAddrPort(remote)}
}

func TestTokenOf(t *testing.T) {
	long := strings.Repeat("a", 122)
	for _, c := range []struct{ in, want string }{
		{"token=a.b", "a.b"},
		{"x=1&token=a.b", "a.b"},
		{"token=a.b&token=c.d", "a.b"},
		{"token=a%2Eb", "a.b"},
		{"Token=a.b", ""},
		{"token=%zz", ""},
		{"token=" + long, ""},
		{"token=" + strings.Repeat("a", 121), strings.Repeat("a", 121)},
		{"token=" + strings.Repeat("%61", 122), ""},
		{"", ""},
		{"x=1&y", ""},
		{"tokenx=a&token", ""},
		{strings.Repeat("token=&", 10_000), ""},
		{strings.Repeat("x=1&", 10_000) + "token=a.b", "a.b"},
	} {
		name := c.in
		if len(name) > 40 {
			name = name[:40]
		}
		assert.Equal(t, c.want, TokenOf(c.in), name)
	}
	_, present := tokenOf("token=%zz")
	assert.True(t, present, "a key whose value is unusable is present")
	_, present = tokenOf("x=token")
	assert.False(t, present)
}

func TestAuthorizeOpenStream(t *testing.T) {
	s := newGate(t, false)
	exp := t0.Add(time.Hour)
	good := sign(t, secretA, token.Play, "cam", "viewer-1", exp)

	g, err := s.Authorize(request(HLS, "cam", "", "192.0.2.1:5"))
	require.NoError(t, err)
	assert.False(t, g.Authorized)
	assert.Equal(t, "cam", g.Stream)
	assert.Equal(t, netip.MustParseAddrPort("192.0.2.1:5"), g.Remote)

	g, err = s.Authorize(request(RTMP, "cam", "x=1&token="+good, "192.0.2.1:5"))
	require.NoError(t, err)
	assert.True(t, g.Authorized)
	assert.Equal(t, "viewer-1", g.TokenID)
	assert.True(t, g.Expires.Equal(exp))
	assert.Equal(t, s.tagOf(exp, "viewer-1"), g.tag)

	g, err = s.Authorize(request(RTMP, "cam", "token="+good+"x", "192.0.2.1:5"))
	require.NoError(t, err)
	assert.False(t, g.Authorized)
	assert.Empty(t, g.TokenID)
	assert.True(t, g.Expires.IsZero())
	assert.Equal(t, tag{}, g.tag)
	assert.Zero(t, refusedTotal(s))
}

func TestBadTokenOpensNoNewSession(t *testing.T) {
	s := newGate(t, false)
	f := newFiles()
	for i := range 1000 {
		rec := get(t, s, f, "/live/cam/hls/index.m3u8?token="+randomText(i), "ua", "192.0.2.1:5")
		require.Equal(t, 200, rec.Code)
	}
	good := sign(t, secretA, token.Play, "cam", "", t0.Add(time.Hour))
	varied := 0
	for _, c := range "ABCDEFGH" {
		if varied == 3 || byte(c) == good[len(good)-1] {
			continue
		}
		bad := good[:len(good)-1] + string(c)
		_, err := token.Verify(secretA, token.Play, "cam", bad, t0)
		require.Error(t, err)
		rec := get(t, s, f, "/live/cam/hls/index.m3u8?token="+bad, "ua", "192.0.2.1:5")
		require.Equal(t, 200, rec.Code)
		varied++
	}
	recs, total := s.List(Filter{})
	require.Equal(t, 1, total)
	assert.False(t, recs[0].Authorized)
	assert.Empty(t, recs[0].TokenID)
	assert.Equal(t, "#EXTM3U", strings.SplitN(get(t, s, f, "/live/cam/hls/index.m3u8?token=zz", "ua", "192.0.2.1:5").Body.String(), "\n", 2)[0])
}

func randomText(i int) string { return fmt.Sprintf("%d.%x", 1_000_000+i, i*7919) }

func TestAuthorizeProtected(t *testing.T) {
	s := newGate(t, true)
	exp := t0.Add(time.Hour)
	noSecret := New(Options{Lookup: streamTable{"cam": {Stream: "cam", PlayAuth: true}}.lookup, Now: (&fakeClock{t: t0}).Now})
	for _, c := range []struct {
		name, query, reason string
		svc                 *Service
	}{
		{"no token", "x=1", refuseMissing, s},
		{"empty query", "", refuseMissing, s},
		{"garbage", "token=garbage", refuseInvalid, s},
		{"unescapable", "token=%zz", refuseInvalid, s},
		{"another stream's", "token=" + sign(t, secretA, token.Play, "other", "", exp), refuseInvalid, s},
		{"a publish token", "token=" + sign(t, secretA, token.Publish, "cam", "", exp), refuseInvalid, s},
		{"another secret's", "token=" + sign(t, secretB, token.Play, "cam", "", exp), refuseInvalid, s},
		{"no secret configured", "token=" + sign(t, secretA, token.Play, "cam", "", exp), refuseInvalid, noSecret},
		{"expired", "token=" + sign(t, secretA, token.Play, "cam", "", t0), refuseExpired, s},
	} {
		before := refusedCount(c.svc, RTSP, c.reason)
		total := refusedTotal(c.svc)
		_, err := c.svc.Authorize(request(RTSP, "cam", c.query, "192.0.2.1:5"))
		require.ErrorIs(t, err, ErrForbidden, c.name)
		assert.Equal(t, "sessions: forbidden", err.Error(), c.name)
		assert.Equal(t, before+1, refusedCount(c.svc, RTSP, c.reason), c.name)
		assert.Equal(t, total+1, refusedTotal(c.svc), c.name)
	}

	good := sign(t, secretA, token.Play, "cam", "v1", exp)
	g, err := s.Authorize(request(RTSP, "cam", "token="+good, "192.0.2.1:5"))
	require.NoError(t, err)
	assert.True(t, g.Authorized)
	assert.Equal(t, "v1", g.TokenID)
	assert.True(t, g.Expires.Equal(exp))
	_, gen := s.settings()
	assert.Equal(t, gen, g.gen)

	g, err = s.Authorize(request(HLS, "cam_720p", "token="+good, "192.0.2.1:5"))
	require.NoError(t, err)
	assert.Equal(t, "cam", g.Stream)
	assert.Equal(t, "cam_720p", g.Served)
	assert.True(t, g.Authorized)
}

func TestAuthorizeUnknownStream(t *testing.T) {
	for _, playAuth := range []bool{false, true} {
		s := newGate(t, playAuth)
		for _, q := range []string{"", "token=garbage", "token=" + sign(t, secretA, token.Play, "nope", "", t0.Add(time.Hour))} {
			_, err := s.Authorize(request(SRT, "nope", q, "192.0.2.1:5"))
			require.ErrorIs(t, err, ErrForbidden)
		}
		assert.Zero(t, refusedTotal(s))
	}
}

func TestAuthorizeHeld(t *testing.T) {
	s := newGate(t, false)
	exp := t0.Add(time.Hour)
	tok := sign(t, secretA, token.Play, "cam", "v1", exp)
	g, err := s.Authorize(request(RTMP, "cam", "token="+tok, "192.0.2.1:5"))
	require.NoError(t, err)
	x := s.Open(g, Detail{}, nil)
	require.True(t, s.Kick(x.ID()))

	admitted := func(r Request) bool {
		_, err := s.Authorize(r)
		return err == nil
	}
	before := refusedCount(s, RTMP, refuseHeld)
	assert.False(t, admitted(request(RTMP, "cam", "token="+tok, "192.0.2.1:5")))
	assert.False(t, admitted(request(RTMP, "cam", "token="+tok, "192.0.2.1:6")), "another port")
	assert.False(t, admitted(request(RTMP, "cam_720p", "token="+tok, "192.0.2.1:6")), "another served name of the stream")
	assert.Equal(t, before+3, refusedCount(s, RTMP, refuseHeld))

	assert.True(t, admitted(request(RTMP, "cam", "token="+tok, "192.0.2.2:5")), "another IP")
	assert.True(t, admitted(request(RTSP, "cam", "token="+tok, "192.0.2.1:5")), "another output")
	assert.True(t, admitted(request(RTMP, "cam", "token="+sign(t, secretA, token.Play, "cam", "v2", exp), "192.0.2.1:5")), "another token")
	assert.True(t, admitted(request(RTMP, "cam", "", "192.0.2.1:5")), "no token")

	// The tag is of the claims: the same exp and id under another text
	// (re-signed under a new secret) is the same viewer.
	s.Configure(Settings{Secret: secretB})
	resigned := sign(t, secretB, token.Play, "cam", "v1", exp)
	require.NotEqual(t, tok, resigned)
	assert.False(t, admitted(request(RTMP, "cam", "token="+resigned, "192.0.2.1:5")))

	s.Sweep(t0.Add(KickHold - time.Second))
	assert.False(t, admitted(request(RTMP, "cam", "token="+resigned, "192.0.2.1:5")))
	s.Sweep(t0.Add(KickHold))
	assert.True(t, admitted(request(RTMP, "cam", "token="+resigned, "192.0.2.1:5")), "60 s later")
}

// holder holds a Request where fmt cannot call its methods.
type holder struct {
	r Request
	n int
}

func TestRequestHidden(t *testing.T) {
	tok := sign(t, secretA, token.Play, "cam", "v1", t0.Add(time.Hour))
	r := request(HLS, "cam", "x=1&token="+tok, "192.0.2.1:5")
	values := map[string]any{
		"Request":    r,
		"*Request":   &r,
		"[]Request":  []Request{r, r},
		"holder":     holder{r: r, n: 1},
		"*holder":    &holder{r: r},
		"[]holder":   []holder{{r: r}},
		"Query":      r.Query,
		"map":        map[string]Request{"a": r},
		"struct any": struct{ V any }{V: r},
	}
	for name, v := range values {
		var outs []string
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			outs = append(outs, fmt.Sprintf(verb, v))
		}
		if b, err := json.Marshal(v); err == nil {
			outs = append(outs, string(b))
		}
		var text, js bytes.Buffer
		slog.New(slog.NewTextHandler(&text, nil)).Info("m", "v", v)
		slog.New(slog.NewJSONHandler(&js, nil)).Info("m", "v", v)
		outs = append(outs, text.String(), js.String())
		for _, o := range outs {
			assert.NotContains(t, o, tok, name)
			assert.NotContains(t, o, "token=", name)
			assert.NotContains(t, o, "x=1", name)
		}
	}
	assert.Equal(t, "sessions.Request(cam, hls)", fmt.Sprintf("%v", r))
	assert.Equal(t, "sessions.Request(cam, hls)", fmt.Sprintf("%#v", &r))
	assert.Equal(t, tok, TokenOf(r.Query.text()))
	assert.Empty(t, QueryOf("").text())
}

func TestVerifyTokenUsesSecretInForce(t *testing.T) {
	s := New(Options{Now: (&fakeClock{t: t0}).Now})
	tok := sign(t, secretA, token.Play, "cam", "v1", t0.Add(time.Hour))
	_, err := s.VerifyToken(token.Play, "cam", tok)
	require.ErrorIs(t, err, token.ErrSignature)
	s.Configure(Settings{Secret: secretA})
	c, err := s.VerifyToken(token.Play, "cam", tok)
	require.NoError(t, err)
	assert.Equal(t, "v1", c.ID)
	_, err = s.VerifyToken(token.Publish, "cam", tok)
	require.ErrorIs(t, err, token.ErrSignature)
	s.Configure(Settings{Secret: secretB})
	_, err = s.VerifyToken(token.Play, "cam", tok)
	require.ErrorIs(t, err, token.ErrSignature)
	assert.NotContains(t, err.Error(), tok)

	var nilSvc *Service
	_, err = nilSvc.VerifyToken(token.Play, "cam", tok)
	require.ErrorIs(t, err, token.ErrSignature)
	assert.Zero(t, refusedTotal(s))
}

func TestMint(t *testing.T) {
	clk := &fakeClock{t: t0.Add(400 * time.Millisecond)}
	s := New(Options{Now: clk.Now})
	_, _, err := s.Mint(token.Play, "cam", time.Hour, "")
	require.ErrorIs(t, err, ErrNoSecret)
	var nilSvc *Service
	_, _, err = nilSvc.Mint(token.Play, "cam", time.Hour, "")
	require.ErrorIs(t, err, ErrNoSecret)

	s.Configure(Settings{Secret: secretA})
	text, exp, err := s.Mint(token.Play, "cam", 10*time.Minute, "viewer-7")
	require.NoError(t, err)
	assert.True(t, exp.Equal(t0.Add(10*time.Minute+time.Second)), "rounded up: %v", exp)
	c, err := token.Verify(secretA, token.Play, "cam", text, t0.Add(10*time.Minute+400*time.Millisecond))
	require.NoError(t, err)
	assert.Equal(t, "viewer-7", c.ID)
	assert.True(t, c.Expires.Equal(exp))

	_, _, err = s.Mint(token.Play, "cam", time.Minute, "bad id!")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "bad id!")
	assert.NotContains(t, err.Error(), string(secretA))
	assert.True(t, strings.HasPrefix(err.Error(), "sessions: mint: token: sign:"), err.Error())

	_, exp, err = s.Mint(token.Play, "cam", 0, "")
	require.NoError(t, err)
	assert.True(t, exp.Equal(t0.Add(time.Hour+time.Second)), "ttl 0 is 1 h")

	_, exp, err = s.Mint(token.Play, "cam", 24*time.Hour, "")
	require.NoError(t, err, "the default maximum is 24 h")
	assert.True(t, exp.Equal(t0.Add(24*time.Hour+time.Second)))
	_, _, err = s.Mint(token.Play, "cam", 24*time.Hour+time.Second, "")
	require.ErrorIs(t, err, ErrTTL)

	s.Configure(Settings{Secret: secretA, MaxTokenTTL: 10 * time.Minute})
	_, exp, err = s.Mint(token.Play, "cam", 0, "")
	require.NoError(t, err)
	assert.True(t, exp.Equal(t0.Add(10*time.Minute+time.Second)), "ttl 0 is the lower maximum")
	_, _, err = s.Mint(token.Play, "cam", 10*time.Minute, "")
	require.NoError(t, err)
	for _, ttl := range []time.Duration{10*time.Minute + time.Second, -time.Second} {
		_, _, err = s.Mint(token.Play, "cam", ttl, "")
		require.ErrorIs(t, err, ErrTTL, ttl)
	}
	assert.False(t, errors.Is(ErrTTL, ErrNoSecret))

	// On a whole second the expiry is exact; never less than ttl.
	clk.Set(t0)
	_, exp, err = s.Mint(token.Play, "cam", time.Minute, "")
	require.NoError(t, err)
	assert.True(t, exp.Equal(t0.Add(time.Minute)), exp)
	for _, off := range []time.Duration{time.Nanosecond, 999 * time.Millisecond} {
		clk.Set(t0.Add(off))
		_, exp, err = s.Mint(token.Play, "cam", time.Minute, "")
		require.NoError(t, err)
		assert.False(t, exp.Before(t0.Add(off+time.Minute)), off)
		assert.True(t, exp.Equal(t0.Add(time.Minute+time.Second)), off)
	}
}

// Mint fails for a bad id only: for any name spec.ValidName accepts and any
// secret the config accepts (16 to 256 bytes of 0x21 to 0x7E, the bounds
// config's TestTokenSecretBoundsMatchToken holds equal to token's), Sign
// succeeds. The API's mint answers every other error as a bad id.
func TestMintSignFailsOnlyForID(t *testing.T) {
	names := []string{"a", "0", "cam-1", strings.Repeat("z", 63), "a" + strings.Repeat("-", 62)}
	secrets := [][]byte{bytes.Repeat([]byte("!"), token.MinSecretBytes), bytes.Repeat([]byte("~"), token.MaxSecretBytes)}
	for _, secret := range secrets {
		s := New(Options{Now: (&fakeClock{t: t0}).Now})
		s.Configure(Settings{Secret: secret})
		for _, name := range names {
			require.True(t, spec.ValidName(name), name)
			_, _, err := s.Mint(token.Play, name, time.Hour, "")
			require.NoError(t, err, "%q with a %d-byte secret", name, len(secret))
			_, _, err = s.Mint(token.Play, name, time.Hour, strings.Repeat("i", token.MaxIDBytes))
			require.NoError(t, err)
			_, _, err = s.Mint(token.Play, name, time.Hour, "bad id!")
			require.Error(t, err)
		}
	}
}
