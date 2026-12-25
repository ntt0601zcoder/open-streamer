package httpts

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

// testSecret is the token secret of the gated tests.
var testSecret = []byte("0123456789abcdef0123456789abcdef")

// gate is a sessions.Service over stream "s", with play_auth when auth is
// set, and how often its lookup was asked.
type gate struct {
	svc   *sessions.Service
	asked atomic.Int64
}

func newGate(t *testing.T, bus *events.Bus, auth bool) *gate {
	t.Helper()
	g := &gate{}
	g.svc = sessions.New(sessions.Options{
		Lookup: func(served string) (sessions.Info, bool) {
			g.asked.Add(1)
			return sessions.Info{Stream: served, PlayAuth: auth}, served == "s"
		},
		Events: bus,
	})
	g.svc.Configure(sessions.Settings{Secret: testSecret})
	return g
}

// records returns the live httpts records.
func (g *gate) records() []sessions.Record {
	recs, _ := g.svc.List(sessions.Filter{Output: sessions.HTTPTS})
	return recs
}

// endings keeps every session.ended event of a bus.
type endings struct {
	mu  sync.Mutex
	got []events.SessionEnd
}

func (e *endings) handle(ev events.Event, _ []byte) {
	if ev.Type != events.SessionEnded.Type() {
		return
	}
	end, ok := ev.Data.(events.SessionEnd)
	if !ok {
		return
	}
	e.mu.Lock()
	e.got = append(e.got, end)
	e.mu.Unlock()
}

func (e *endings) all() []events.SessionEnd {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]events.SessionEnd(nil), e.got...)
}

// runBus returns a running bus that hands session.ended to e.
func runBus(t *testing.T, e *endings) *events.Bus {
	t.Helper()
	b := events.New(events.Options{Handler: e.handle})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return b
}

// gatedServer serves h as stream "s" through svc.
func gatedServer(t *testing.T, h *hub.Hub, svc *sessions.Service) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(HandlerWith(lookupOne(h), 0, svc, nil))
	t.Cleanup(srv.Close)
	return srv
}

// dialer is a client whose last connection's local address is kept.
type dialer struct {
	mu    sync.Mutex
	local string
}

func (d *dialer) client() *http.Client {
	return &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err == nil {
				d.mu.Lock()
				d.local = c.LocalAddr().String()
				d.mu.Unlock()
			}
			return c, err
		},
	}}
}

func (d *dialer) addr() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.local
}

// open is a started GET whose response has arrived.
type open struct {
	resp   *http.Response
	cancel context.CancelFunc
	read   atomic.Int64
	done   chan struct{} // closed when the body ended
}

// get issues a GET of url with hdr, writes frames to h once subscribed, and
// waits for the response. The test ends with the request cancelled.
func get(t *testing.T, client *http.Client, h *hub.Hub, url string, hdr http.Header, frames []media.Frame) *open {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	require.NoError(t, err)
	for k, v := range hdr {
		req.Header[k] = v
	}
	type got struct {
		resp *http.Response
		err  error
	}
	ch := make(chan got, 1)
	go func() {
		resp, err := client.Do(req) //nolint:bodyclose // closed by the test's cleanup
		ch <- got{resp, err}
	}()
	waitSubscribed(t, h)
	for _, f := range frames {
		h.Write(f)
	}
	var g got
	select {
	case g = <-ch:
	case <-time.After(waitFor):
		t.Fatal("no response")
	}
	require.NoError(t, g.err)
	t.Cleanup(func() { _ = g.resp.Body.Close() })
	return &open{resp: g.resp, cancel: cancel, done: make(chan struct{})}
}

// drain reads the rest of the body in a goroutine, counting it.
func (o *open) drain() {
	go func() {
		defer close(o.done)
		buf := make([]byte, 32<<10)
		for {
			n, err := o.resp.Body.Read(buf)
			o.read.Add(int64(n))
			if err != nil {
				return
			}
		}
	}()
}

// ended waits for the body to end.
func (o *open) ended(t *testing.T) {
	t.Helper()
	select {
	case <-o.done:
	case <-time.After(waitFor):
		t.Fatal("the body did not end")
	}
}

// frames returns n keyframes of payload bytes from start on track 0.
func frames(t *testing.T, start int64, n, payload int) []media.Frame {
	t.Helper()
	return synth(configOf(t, "h264_aac.ts", media.CodecH264), start, n, payload)
}

// one waits for exactly one live httpts record and returns it.
func one(t *testing.T, g *gate) sessions.Record {
	t.Helper()
	require.Eventually(t, func() bool { return len(g.records()) == 1 }, waitFor, time.Millisecond)
	return g.records()[0]
}

// gone waits until no httpts record is left.
func gone(t *testing.T, g *gate) {
	t.Helper()
	require.Eventually(t, func() bool { return len(g.records()) == 0 }, waitFor, time.Millisecond)
}

// do issues a request and returns its status, header and body; the whole
// exchange must finish within waitFor.
func do(t *testing.T, client *http.Client, method, url string) (int, http.Header, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, string(body)
}

func TestHTTPTSSessionLifecycle(t *testing.T) {
	h := hub.New(hub.Options{})
	defer h.Close()
	g := newGate(t, nil, false)
	srv := gatedServer(t, h, g.svc)
	var d dialer
	o := get(t, d.client(), h, srv.URL+"/live/s/stream.ts", nil, frames(t, 0, 100, 2000))
	require.Equal(t, http.StatusOK, o.resp.StatusCode)

	_, err := io.ReadFull(o.resp.Body, make([]byte, 64<<10))
	require.NoError(t, err)
	rec := one(t, g)
	assert.Equal(t, sessions.HTTPTS, rec.Output)
	assert.Equal(t, "s", rec.Stream)
	assert.Equal(t, d.addr(), rec.Remote, "the client's ip:port")
	assert.False(t, rec.Secure)
	assert.False(t, rec.Inferred)
	assert.GreaterOrEqual(t, rec.Bytes, uint64(64<<10))

	o.drain()
	first := rec.Bytes
	for _, f := range frames(t, 100*3600, 50, 2000) {
		h.Write(f)
	}
	require.Eventually(t, func() bool {
		r, ok := g.svc.Get(rec.ID)
		return ok && r.Bytes > first
	}, waitFor, time.Millisecond, "the bytes grow")

	o.cancel()
	gone(t, g)
}

func TestHTTPTSGate(t *testing.T) {
	h := hub.New(hub.Options{})
	defer h.Close()
	g := newGate(t, nil, true)
	srv := gatedServer(t, h, g.svc)
	base := srv.URL + "/live/s/stream.ts"

	code, _, body := do(t, srv.Client(), http.MethodGet, base)
	assert.Equal(t, http.StatusForbidden, code)
	assert.Equal(t, "forbidden\n", body)
	assert.Empty(t, h.Stats(), "a refusal subscribes to nothing")

	code, _, body = do(t, srv.Client(), http.MethodGet, base+"?token=nope")
	assert.Equal(t, http.StatusForbidden, code)
	assert.Equal(t, "forbidden\n", body)
	assert.Empty(t, h.Stats())

	tok, _, err := g.svc.Mint(token.Play, "s", time.Minute, "t1")
	require.NoError(t, err)
	good := base + "?token=" + url.QueryEscape(tok)

	code, _, _ = do(t, srv.Client(), http.MethodHead, base)
	assert.Equal(t, http.StatusForbidden, code, "HEAD is gated")
	code, hdr, _ := do(t, srv.Client(), http.MethodHead, good)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "video/mp2t", hdr.Get("Content-Type"))
	assert.Empty(t, g.records(), "HEAD opens no session")
	assert.Empty(t, h.Stats())

	o := get(t, srv.Client(), h, good, nil, frames(t, 0, 50, 100))
	assert.Equal(t, http.StatusOK, o.resp.StatusCode)
	rec := one(t, g)
	assert.True(t, rec.Authorized)
	assert.Equal(t, "t1", rec.TokenID)
	o.drain()
	o.cancel()
	gone(t, g)
}

func TestHTTPTSKick(t *testing.T) {
	h := hub.New(hub.Options{})
	defer h.Close()
	g := newGate(t, nil, false)
	srv := gatedServer(t, h, g.svc)
	o := get(t, srv.Client(), h, srv.URL+"/live/s/stream.ts", nil, frames(t, 0, 50, 100))
	require.Equal(t, http.StatusOK, o.resp.StatusCode)
	rec := one(t, g)
	o.drain()

	require.True(t, g.svc.Kick(rec.ID))
	select {
	case <-o.done:
	case <-time.After(time.Second):
		t.Fatal("the body did not end within 1 s of the kick")
	}
	gone(t, g)
	waitUnsubscribed(t, h)
}

func TestHTTPTSNoHub(t *testing.T) {
	g := newGate(t, nil, true)
	srv := httptest.NewServer(HandlerWith(func(string) (*hub.Hub, bool) { return nil, false }, 0, g.svc, nil))
	defer srv.Close()
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		code, _, _ := do(t, srv.Client(), method, srv.URL+"/live/s/stream.ts")
		assert.Equal(t, http.StatusNotFound, code, method)
	}
	assert.Zero(t, g.asked.Load(), "the gate is not asked")
}

func TestHTTPTSStoppedBeforeGate(t *testing.T) {
	h := hub.New(hub.Options{})
	defer h.Close()
	g := newGate(t, nil, true)
	var looked atomic.Int64
	lookup := func(name string) (*hub.Hub, bool) {
		// The stream stops right after the first lookup.
		return h, name == "s" && looked.Add(1) == 1
	}
	srv := httptest.NewServer(HandlerWith(lookup, 0, g.svc, nil))
	defer srv.Close()
	code, _, _ := do(t, srv.Client(), http.MethodGet, srv.URL+"/live/s/stream.ts")
	assert.Equal(t, http.StatusNotFound, code)
	assert.Equal(t, int64(2), looked.Load(), "looked up again after the refusal")
	assert.Empty(t, h.Stats())
}

func TestHTTPTSForwarded(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted string
		want    func(local string) string
	}{
		{"trusted", "127.0.0.0/8", func(string) string { return "203.0.113.7" }},
		{"untrusted", "10.0.0.0/8", func(local string) string { return local }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := hub.New(hub.Options{})
			defer h.Close()
			g := newGate(t, nil, false)
			g.svc.Configure(sessions.Settings{
				Secret:         testSecret,
				TrustedProxies: []netip.Prefix{netip.MustParsePrefix(tc.trusted)},
			})
			srv := gatedServer(t, h, g.svc)
			var d dialer
			o := get(t, d.client(), h, srv.URL+"/live/s/stream.ts",
				http.Header{"X-Forwarded-For": {"203.0.113.7"}}, frames(t, 0, 50, 100))
			require.Equal(t, http.StatusOK, o.resp.StatusCode)
			rec := one(t, g)
			assert.Equal(t, tc.want(d.addr()), rec.Remote)
			o.drain()
			o.cancel()
			gone(t, g)
		})
	}
}

func TestHTTPTSRefusalHeaders(t *testing.T) {
	h := hub.New(hub.Options{})
	defer h.Close()
	g := newGate(t, nil, true)
	srv := gatedServer(t, h, g.svc)
	base := srv.URL + "/live/s/stream.ts"

	code, hdr, _ := do(t, srv.Client(), http.MethodGet, base)
	require.Equal(t, http.StatusForbidden, code)
	assert.Equal(t, "*", hdr.Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "Content-Length, Content-Range", hdr.Get("Access-Control-Expose-Headers"))
	assert.Equal(t, "no-store", hdr.Get("Cache-Control"))
	assert.Equal(t, "text/plain; charset=utf-8", hdr.Get("Content-Type"))
	assert.Equal(t, "nosniff", hdr.Get("X-Content-Type-Options"))

	tok, _, err := g.svc.Mint(token.Play, "s", time.Minute, "")
	require.NoError(t, err)
	code, hdr, _ = do(t, srv.Client(), http.MethodHead, base+"?token="+url.QueryEscape(tok))
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "*", hdr.Get("Access-Control-Allow-Origin"), "as the 200 has")
}

func TestHTTPTSEndReason(t *testing.T) {
	start := func(t *testing.T) (*hub.Hub, *gate, *endings, *open) {
		t.Helper()
		e := &endings{}
		bus := runBus(t, e)
		h := hub.New(hub.Options{})
		t.Cleanup(h.Close)
		g := newGate(t, bus, false)
		srv := gatedServer(t, h, g.svc)
		o := get(t, srv.Client(), h, srv.URL+"/live/s/stream.ts", nil, frames(t, 0, 50, 100))
		require.Equal(t, http.StatusOK, o.resp.StatusCode)
		one(t, g)
		o.drain()
		return h, g, e, o
	}
	reason := func(t *testing.T, e *endings) string {
		t.Helper()
		require.Eventually(t, func() bool { return len(e.all()) == 1 }, waitFor, time.Millisecond)
		return e.all()[0].Reason
	}

	t.Run("client hangs up", func(t *testing.T) {
		_, g, e, o := start(t)
		// Hang up once the handler is idle: everything it wrote was read.
		require.Eventually(t, func() bool {
			recs := g.records()
			return len(recs) == 1 && recs[0].Bytes > 0 && int64(recs[0].Bytes) == o.read.Load()
		}, waitFor, time.Millisecond)
		o.cancel()
		assert.Equal(t, "left", reason(t, e))
	})
	t.Run("hub closes", func(t *testing.T) {
		h, _, e, o := start(t)
		h.Close()
		o.ended(t)
		assert.Equal(t, "closed", reason(t, e))
	})
	t.Run("kick", func(t *testing.T) {
		_, g, e, o := start(t)
		require.True(t, g.svc.Kick(g.records()[0].ID))
		o.ended(t)
		assert.Equal(t, sessions.Kicked, reason(t, e))
	})
}

func TestHTTPTSNilService(t *testing.T) {
	h := hub.New(hub.Options{})
	defer h.Close()
	g := newGate(t, nil, false)
	want := http.Header{
		"Content-Type":                {"video/mp2t"},
		"Cache-Control":               {"no-cache"},
		"Access-Control-Allow-Origin": {"*"},
	}
	for name, hd := range map[string]http.Handler{
		"Handler":           Handler(lookupOne(h), 0),
		"HandlerWith nil":   HandlerWith(lookupOne(h), 0, nil, nil),
		"HandlerWith open":  HandlerWith(lookupOne(h), 0, g.svc, nil),
		"HandlerWith token": HandlerWith(lookupOne(h), 0, g.svc, nil),
	} {
		target := "/live/s/stream.ts"
		if strings.HasSuffix(name, "token") {
			tok, _, err := g.svc.Mint(token.Play, "s", time.Minute, "")
			require.NoError(t, err)
			target += "?token=" + url.QueryEscape(tok)
		}
		rec := httptest.NewRecorder()
		ctx, cancel := context.WithTimeout(context.Background(), waitFor)
		hd.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodHead, target, nil))
		cancel()
		assert.Equal(t, http.StatusOK, rec.Code, name)
		assert.Equal(t, want, rec.Header(), name)
		assert.Empty(t, rec.Body.Bytes(), name)
	}
	assert.Empty(t, g.records())
	assert.Empty(t, h.Stats())
}

// A GET over a player limit is 503 with a Retry-After, subscribes to
// nothing and opens no session; a HEAD is not counted. The place of a
// viewer that left is free again.
func TestHTTPTSPlayerLimit(t *testing.T) {
	h := hub.New(hub.Options{})
	defer h.Close()
	g := newGate(t, nil, false)
	g.svc.Configure(sessions.Settings{Limits: sessions.Limits{PerStream: 1}})
	srv := gatedServer(t, h, g.svc)
	base := srv.URL + "/live/s/stream.ts"

	o := get(t, srv.Client(), h, base, nil, frames(t, 0, 50, 100))
	require.Equal(t, http.StatusOK, o.resp.StatusCode)
	one(t, g)
	code, hdr, body := do(t, srv.Client(), http.MethodGet, base)
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.Equal(t, "too many players\n", body)
	assert.Equal(t, "10", hdr.Get("Retry-After"))
	assert.Equal(t, "*", hdr.Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "no-store", hdr.Get("Cache-Control"))
	assert.Equal(t, "text/plain; charset=utf-8", hdr.Get("Content-Type"))
	assert.Len(t, h.Stats(), 1, "a refusal subscribes to nothing")
	assert.Len(t, g.records(), 1)
	code, _, _ = do(t, srv.Client(), http.MethodHead, base)
	assert.Equal(t, http.StatusOK, code)

	o.drain()
	o.cancel()
	gone(t, g)
	require.Eventually(t, func() bool {
		seat, err := g.svc.Take(sessions.Grant{Served: "s", Output: sessions.HTTPTS})
		seat.Free()
		return err == nil
	}, waitFor, time.Millisecond, "the place is free")
}

// Behind a trusted proxy the address of a limit is the viewer's.
func TestHTTPTSPlayerLimitForwarded(t *testing.T) {
	h := hub.New(hub.Options{})
	defer h.Close()
	g := newGate(t, nil, false)
	g.svc.Configure(sessions.Settings{
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		Limits:         sessions.Limits{PerAddress: 1},
	})
	srv := gatedServer(t, h, g.svc)
	stop, fed := make(chan struct{}), make(chan struct{})
	go func() { // whenever a viewer subscribes, a second of stream follows
		defer close(fed)
		for i := int64(0); ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
			for _, f := range frames(t, i*3600, 1, 100) {
				h.Write(f)
			}
		}
	}()
	defer func() { close(stop); <-fed }()
	for i, want := range []struct {
		ip   string
		code int
	}{{"203.0.113.7", http.StatusOK}, {"203.0.113.8", http.StatusOK}, {"203.0.113.7", http.StatusServiceUnavailable}} {
		o := get(t, srv.Client(), h, srv.URL+"/live/s/stream.ts", http.Header{"X-Forwarded-For": {want.ip}}, nil)
		assert.Equal(t, want.code, o.resp.StatusCode, "viewer %d", i)
		o.drain()
	}
}
