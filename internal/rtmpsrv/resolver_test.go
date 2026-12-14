package rtmpsrv

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/pkg/tlstest"
)

// resolveCall is one call of fakeResolver.Resolve.
type resolveCall struct {
	path, query string
	remote      net.Addr
	secure      bool
}

// fakeResolver is a PublishResolver that returns sink, or refuses when sink
// is nil. When entered is set, each call sends on it first; when block is
// set, each call then waits until it is closed.
type fakeResolver struct {
	sink    PublishSink
	entered chan struct{}
	block   chan struct{}

	mu       sync.Mutex
	calls    []resolveCall
	returned atomic.Int32
}

func (f *fakeResolver) Resolve(path, query string, remote net.Addr, secure bool) (PublishSink, bool) {
	defer f.returned.Add(1)
	f.mu.Lock()
	f.calls = append(f.calls, resolveCall{path: path, query: query, remote: remote, secure: secure})
	f.mu.Unlock()
	if f.entered != nil {
		f.entered <- struct{}{}
	}
	if f.block != nil {
		<-f.block
	}
	return f.sink, f.sink != nil
}

func (f *fakeResolver) asked() []resolveCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]resolveCall(nil), f.calls...)
}

// blockSink is a PublishSink whose Offer waits until release is closed,
// then takes the conn.
type blockSink struct {
	entered chan struct{}
	release chan struct{}

	offers, returned, busy atomic.Int32
	mu                     sync.Mutex
	conns                  []*rtmp.ServerConn
}

func (s *blockSink) Offer(conn *rtmp.ServerConn) bool {
	defer s.returned.Add(1)
	s.offers.Add(1)
	s.entered <- struct{}{}
	<-s.release
	s.mu.Lock()
	s.conns = append(s.conns, conn)
	s.mu.Unlock()
	return true
}

func (s *blockSink) Busy(time.Time) bool {
	s.busy.Add(1)
	return false
}

func (s *blockSink) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		_ = c.Close()
	}
}

// mustRegisterResolver sets res on the listener of addr and unregisters it
// when the test ends.
func mustRegisterResolver(t *testing.T, r *Registry, addr string, res PublishResolver) func() {
	t.Helper()
	unregister, err := r.RegisterResolver(addr, res)
	require.NoError(t, err)
	t.Cleanup(unregister)
	return unregister
}

// publish publishes to url with cfg within 5 s; an accepted publisher is
// closed when the test ends.
func publish(t *testing.T, url string, cfg rtmp.Config) (*rtmp.PublishConn, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p, err := rtmp.Publish(ctx, url, cfg)
	if p != nil {
		t.Cleanup(func() { _ = p.Close() })
	}
	return p, err
}

// rejected publishes to url and returns the server's refusal.
func rejected(t *testing.T, url string) rtmp.StatusError {
	t.Helper()
	p, err := publish(t, url, rtmp.Config{})
	require.Nil(t, p)
	var st *rtmp.StatusError
	require.ErrorAs(t, err, &st)
	assert.Equal(t, "NetStream.Publish.BadName", st.Code)
	assert.Equal(t, "stream not available", st.Description)
	return *st
}

// assertCounters checks every rejection counter of the listener on addr
// against want, by its stats name; a missing name means zero.
func assertCounters(t *testing.T, r *Registry, addr string, want map[string]uint64) {
	t.Helper()
	for k, v := range r.Stats(addr).Counters() {
		assert.Equal(t, want[k], v, k)
	}
}

// publishEnds publishes to rtmp://addr/cams/cam1 in a goroutine and sends
// whether the server ended it within 5 s: rejected it, or closed it once
// accepted.
func publishEnds(addr string) <-chan bool {
	ended := make(chan bool, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		p, err := rtmp.Publish(ctx, "rtmp://"+addr+"/cams/cam1", rtmp.Config{})
		if err != nil {
			ended <- true
			return
		}
		defer p.Close()
		select {
		case <-p.Done():
			ended <- true
		case <-ctx.Done():
			ended <- false
		}
	}()
	return ended
}

// A publish whose path no route has goes to the resolver, with the full
// path, the query wherever the client put it (the app's first), the client's
// address and whether the listener is RTMPS; the sink it returns is asked
// Busy and offered the conn.
func TestResolverAsked(t *testing.T) {
	t.Run("plain", func(t *testing.T) {
		r := &Registry{}
		addr := "127.0.0.1:" + freeTCPPort(t)
		mustRegisterPlay(t, r, addr, "live", newFakePlayer(), Policy{})
		sink := newFakeSink()
		t.Cleanup(sink.close)
		res := &fakeResolver{sink: sink}
		mustRegisterResolver(t, r, addr, res)

		for i, tc := range []struct{ url, query string }{
			{"/cams/cam1?token=abc", "token=abc"},   // on the stream name (ffmpeg, GStreamer)
			{"/cams%3Ftoken=abc/cam1", "token=abc"}, // on the app (ffmpeg's -rtmp_app)
			{"/cams%3Fa=1/cam1?b=2", "a=1&b=2"},     // both: the app's first
		} {
			locals := make(chan net.Addr, 1)
			_, err := publish(t, "rtmp://"+addr+tc.url, recordDial(locals))
			require.NoError(t, err, tc.url)
			sc := sink.next(t)
			assert.Equal(t, "cams/cam1", sc.Request().Path(), tc.url)
			calls := res.asked()
			require.Len(t, calls, i+1, tc.url)
			c := calls[i]
			assert.Equal(t, "cams/cam1", c.path, tc.url)
			assert.Equal(t, tc.query, c.query, tc.url)
			assert.False(t, c.secure, tc.url)
			require.NotNil(t, c.remote, tc.url)
			assert.Equal(t, (<-locals).String(), c.remote.String(), "the remote is the client's: %s", tc.url)
		}
		assert.EqualValues(t, 3, sink.busyCalls.Load())
		assertCounters(t, r, addr, nil)
		st := r.Stats(addr)
		assert.Equal(t, 0, st.Routes, "a resolved path is no route")
		waitPrePublish(t, r, addr, 0)
	})
	t.Run("tls", func(t *testing.T) {
		ca := tlstest.NewCA(t)
		r := &Registry{}
		addr := "127.0.0.1:" + freeTCPPort(t)
		mustRegisterPlayTLS(t, r, addr, "live", newFakePlayer(), rtmp.Config{}, Policy{}, TLSOptions{Config: ca.Server(t)})
		sink := newFakeSink()
		t.Cleanup(sink.close)
		res := &fakeResolver{sink: sink}
		mustRegisterResolver(t, r, addr, res)

		locals := make(chan net.Addr, 1)
		cfg := recordDial(locals)
		cfg.TLS = ca.Client()
		_, err := publish(t, "rtmps://"+addr+"/cams/cam1?token=abc", cfg)
		require.NoError(t, err)
		assert.Equal(t, "cams/cam1", sink.next(t).Request().Path())
		calls := res.asked()
		require.Len(t, calls, 1)
		assert.Equal(t, "cams/cam1", calls[0].path)
		assert.Equal(t, "token=abc", calls[0].query)
		assert.True(t, calls[0].secure)
		assert.Equal(t, (<-locals).String(), calls[0].remote.String(), "the remote is the client's TCP address")
	})
	t.Run("forms", func(t *testing.T) {
		// As a decide that splits nothing would see them, and as rtmp.Accept
		// hands them over; a multi-segment app is passed whole.
		r := &Registry{}
		addr := "127.0.0.1:" + freeTCPPort(t)
		mustRegisterPlay(t, r, addr, "live", newFakePlayer(), Policy{})
		sink := newFakeSink()
		res := &fakeResolver{sink: sink}
		mustRegisterResolver(t, r, addr, res)
		l := r.lookup(addr)
		require.NotNil(t, l)
		c1, c2 := net.Pipe()
		t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
		for _, tc := range []struct {
			req         rtmp.Request
			path, query string
		}{
			{rtmp.Request{App: "cams", Stream: "cam1?token=abc"}, "cams/cam1", "token=abc"},
			{rtmp.Request{App: "cams?token=abc", Stream: "cam1"}, "cams/cam1", "token=abc"},
			{rtmp.Request{App: "cams?a=1", Stream: "cam1?b=2"}, "cams/cam1", "a=1&b=2"},
			{rtmp.Request{App: "cams", Stream: "cam1", Query: "token=abc"}, "cams/cam1", "token=abc"},
			{rtmp.Request{App: "/cams/", Stream: "/cam1"}, "cams/cam1", ""},
			{rtmp.Request{App: "media/live", Stream: "cam1", Query: "t=1"}, "media/live/cam1", "t=1"},
			{rtmp.Request{App: "media/live/cam1?t=1", Stream: "x"}, "media/live/cam1/x", "t=1"},
		} {
			before := len(res.asked())
			rt, err := l.reserve(c1, tc.req)
			require.NoError(t, err, "%+v", tc.req)
			assert.Same(t, sink, rt.sink)
			calls := res.asked()
			require.Len(t, calls, before+1)
			assert.Equal(t, tc.path, calls[before].path, "%+v", tc.req)
			assert.Equal(t, tc.query, calls[before].query, "%+v", tc.req)
			l.release(rt)
		}
		// An empty app or stream is rejected before the resolver.
		before := len(res.asked())
		for _, req := range []rtmp.Request{{App: "cams/cam1"}, {Stream: "cams/cam1"}, {App: "/", Stream: "cam1"}} {
			rt, err := l.reserve(c1, req)
			assert.Nil(t, rt)
			assert.Equal(t, errStreamNotAvailable, err)
		}
		assert.Len(t, res.asked(), before)
		assert.EqualValues(t, 3, l.rejectedUnknown.Load())
	})
}

// A refusal reads to the client exactly as an unknown path on a listener
// with no resolver, and counts as one; nothing is offered.
func TestResolverRefuses(t *testing.T) {
	r := &Registry{}
	addr := "127.0.0.1:" + freeTCPPort(t)
	mustRegisterPlay(t, r, addr, "live", newFakePlayer(), Policy{})
	res := &fakeResolver{} // no sink: refuses
	unres := mustRegisterResolver(t, r, addr, res)

	refused := rejected(t, "rtmp://"+addr+"/cams/cam1?token=bad")
	require.Len(t, res.asked(), 1, "the resolver was asked")
	assertCounters(t, r, addr, map[string]uint64{"rejected_unknown": 1})
	waitPrePublish(t, r, addr, 0)

	mustUnregister(t, unres)
	unknown := rejected(t, "rtmp://"+addr+"/cams/cam1?token=bad")
	assert.Equal(t, unknown, refused)
	assert.Len(t, res.asked(), 1, "asked after its unregister")
	assertCounters(t, r, addr, map[string]uint64{"rejected_unknown": 2})

	// A resolver that says ok with no sink refuses too.
	l := r.lookup(addr)
	require.NotNil(t, l)
	mustRegisterResolver(t, r, addr, resolverFunc(func(string, string, net.Addr, bool) (PublishSink, bool) { return nil, true }))
	c1, c2 := net.Pipe()
	t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
	rt, err := l.reserve(c1, rtmp.Request{App: "cams", Stream: "cam1"})
	assert.Nil(t, rt)
	assert.Equal(t, errStreamNotAvailable, err)
	assert.EqualValues(t, 3, l.rejectedUnknown.Load())
}

// resolverFunc is a PublishResolver from a function.
type resolverFunc func(path, query string, remote net.Addr, secure bool) (PublishSink, bool)

func (f resolverFunc) Resolve(path, query string, remote net.Addr, secure bool) (PublishSink, bool) {
	return f(path, query, remote, secure)
}

// A resolved sink that is busy rejects the publisher as a busy path,
// without an offer.
func TestResolverBusy(t *testing.T) {
	r := &Registry{}
	addr := "127.0.0.1:" + freeTCPPort(t)
	mustRegisterPlay(t, r, addr, "live", newFakePlayer(), Policy{})
	sink := newFakeSink()
	t.Cleanup(sink.close)
	sink.isBusy.Store(true)
	res := &fakeResolver{sink: sink}
	unres := mustRegisterResolver(t, r, addr, res)

	rejected(t, "rtmp://"+addr+"/cams/cam1")
	assert.Len(t, res.asked(), 1)
	assert.EqualValues(t, 1, sink.busyCalls.Load())
	assertCounters(t, r, addr, map[string]uint64{"rejected_busy": 1})
	sink.mu.Lock()
	assert.Empty(t, sink.conns, "Offer was called")
	assert.Empty(t, sink.refused, "Offer was called")
	sink.mu.Unlock()

	// The rejection released the resolver.
	mustUnregister(t, unres)
}

// An exact publish route wins over the resolver, busy or not; another path
// on the same app still goes to the resolver.
func TestExactRouteWins(t *testing.T) {
	r := &Registry{}
	addr := "127.0.0.1:" + freeTCPPort(t)
	exact := newFakeSink()
	t.Cleanup(exact.close)
	mustRegister(t, r, addr, "cams/"+vKey, exact, Policy{})
	resolved := newFakeSink()
	t.Cleanup(resolved.close)
	res := &fakeResolver{sink: resolved}
	mustRegisterResolver(t, r, addr, res)

	_, err := publish(t, "rtmp://"+addr+"/cams/"+vKey+"?token=abc", rtmp.Config{})
	require.NoError(t, err)
	assert.Equal(t, "cams/"+vKey, exact.next(t).Request().Path())
	assert.Empty(t, res.asked(), "the resolver was asked for a routed path")

	exact.isBusy.Store(true)
	rejected(t, "rtmp://"+addr+"/cams/"+vKey)
	assert.Empty(t, res.asked(), "the resolver was asked for a busy routed path")
	assertCounters(t, r, addr, map[string]uint64{"rejected_busy": 1})

	_, err = publish(t, "rtmp://"+addr+"/cams/other", rtmp.Config{})
	require.NoError(t, err)
	assert.Equal(t, "cams/other", resolved.next(t).Request().Path())
	require.Len(t, res.asked(), 1)
	assert.Equal(t, "cams/other", res.asked()[0].path)
	assert.Equal(t, 1, r.Stats(addr).Routes)
}

// A resolver needs an open listener and is its only one; once unregistered,
// another can take its place. The unregister is idempotent.
func TestResolverNoListener(t *testing.T) {
	r := &Registry{}
	addr := "127.0.0.1:" + freeTCPPort(t)
	unregister, err := r.RegisterResolver(addr, &fakeResolver{})
	require.ErrorIs(t, err, ErrNoListener)
	assert.Nil(t, unregister)
	assert.Zero(t, r.Stats(addr).ID, "a resolver opened a listener")
	_, err = r.RegisterResolver("127.0.0.1", &fakeResolver{})
	require.Error(t, err)

	mustRegisterPlay(t, r, addr, "live", newFakePlayer(), Policy{})
	first := &fakeResolver{}
	unfirst := mustRegisterResolver(t, r, addr, first)
	unregister, err = r.RegisterResolver(addr, &fakeResolver{})
	require.ErrorIs(t, err, ErrResolverSet)
	assert.Nil(t, unregister)
	// The same address, spelled otherwise, is the same listener.
	_, err = r.RegisterResolver("[::ffff:127.0.0.1]:"+addr[len("127.0.0.1:"):], &fakeResolver{})
	require.ErrorIs(t, err, ErrResolverSet)

	mustUnregister(t, unfirst)
	mustUnregister(t, unfirst)
	sink := newFakeSink()
	t.Cleanup(sink.close)
	second := &fakeResolver{sink: sink}
	mustRegisterResolver(t, r, addr, second)
	_, err = publish(t, "rtmp://"+addr+"/cams/cam1", rtmp.Config{})
	require.NoError(t, err)
	sink.next(t)
	assert.Empty(t, first.asked())
	assert.Len(t, second.asked(), 1)
}

// The resolver keeps its listener open as a route does: with the play
// handler gone it still resolves, and its own unregister then closes the
// listener.
func TestResolverKeepsListener(t *testing.T) {
	r := &Registry{}
	addr := "127.0.0.1:" + freeTCPPort(t)
	unplay := mustRegisterPlay(t, r, addr, "live", newFakePlayer(), Policy{})
	id := r.Stats(addr).ID
	sink := newFakeSink()
	t.Cleanup(sink.close)
	res := &fakeResolver{sink: sink}
	unres := mustRegisterResolver(t, r, addr, res)

	mustUnregister(t, unplay)
	st := r.Stats(addr)
	assert.Equal(t, id, st.ID, "the listener closed under its resolver")
	assert.Zero(t, st.Apps)
	_, err := publish(t, "rtmp://"+addr+"/cams/cam1", rtmp.Config{})
	require.NoError(t, err)
	sink.next(t)
	assert.Len(t, res.asked(), 1)

	mustUnregister(t, unres)
	assert.Zero(t, r.Stats(addr).ID, "the listener stayed open")
	var d net.Dialer
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if c, err := d.DialContext(ctx, "tcp", addr); err == nil {
		_ = c.Close()
		t.Fatal("the TCP listener is still open")
	}
}

// The unregister waits for a Resolve and for an Offer in flight; a resolved
// publisher not offered yet is closed and never offered; and nothing of the
// resolver or its sinks is called once the unregister has returned.
func TestResolverUnregisterWaits(t *testing.T) {
	notDone := func(t *testing.T, done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
			t.Fatal("unregister returned while a call was in flight")
		case <-time.After(100 * time.Millisecond):
		}
	}
	unregisterAsync := func(unregister func()) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			unregister()
		}()
		return done
	}
	// closer closes ch once, from the test or from its cleanup, which runs
	// before the registry's: a failed test must not leave a session blocked
	// in a fake that the cleanup's unregister would wait for.
	closer := func(t *testing.T, ch chan struct{}) func() {
		var once sync.Once
		f := func() { once.Do(func() { close(ch) }) }
		t.Cleanup(f)
		return f
	}
	// resolverOf returns the resolver registration of the listener on addr.
	resolverOf := func(t *testing.T, r *Registry, addr string) *resolverRoute {
		t.Helper()
		l := r.lookup(addr)
		require.NotNil(t, l)
		r.mu.Lock()
		defer r.mu.Unlock()
		require.NotNil(t, l.resolver)
		return l.resolver
	}
	// ending waits until the unregister of rr has begun to end it, so a
	// session it waits for can be released with no race against it.
	ending := func(t *testing.T, rr *resolverRoute) {
		t.Helper()
		require.Eventually(t, func() bool { return rr.ctx.Err() != nil }, 5*time.Second, time.Millisecond)
	}
	awaitDone := func(t *testing.T, done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("unregister did not return")
		}
	}

	t.Run("resolve", func(t *testing.T) {
		r := &Registry{}
		addr := "127.0.0.1:" + freeTCPPort(t)
		mustRegisterPlay(t, r, addr, "live", newFakePlayer(), Policy{})
		sink := newFakeSink()
		t.Cleanup(sink.close)
		res := &fakeResolver{sink: sink, entered: make(chan struct{}, 1), block: make(chan struct{})}
		unres := mustRegisterResolver(t, r, addr, res)
		unblock := closer(t, res.block)

		ended := publishEnds(addr)
		<-res.entered
		rr := resolverOf(t, r, addr)
		done := unregisterAsync(unres)
		notDone(t, done)
		ending(t, rr)
		unblock()
		awaitDone(t, done)
		assert.EqualValues(t, 1, res.returned.Load())
		// The publisher was resolved after the unregister began: it is
		// rejected as an unknown path, its sink neither asked nor offered.
		require.True(t, <-ended, "the publisher was not ended")
		sink.mu.Lock()
		assert.Empty(t, sink.conns, "offered after the unregister began")
		assert.Empty(t, sink.refused, "offered after the unregister began")
		sink.mu.Unlock()
		assert.Zero(t, sink.busyCalls.Load(), "Busy asked after the unregister began")
		assertCounters(t, r, addr, map[string]uint64{"rejected_unknown": 1})

		rejected(t, "rtmp://"+addr+"/cams/cam1")
		assert.Len(t, res.asked(), 1, "Resolve called after the unregister")
		assert.Zero(t, sink.busyCalls.Load(), "Busy called after the unregister")
		assertCounters(t, r, addr, map[string]uint64{"rejected_unknown": 2})
	})
	t.Run("offer", func(t *testing.T) {
		r := &Registry{}
		addr := "127.0.0.1:" + freeTCPPort(t)
		mustRegisterPlay(t, r, addr, "live", newFakePlayer(), Policy{})
		sink := &blockSink{entered: make(chan struct{}, 1), release: make(chan struct{})}
		t.Cleanup(sink.close)
		res := &fakeResolver{sink: sink}
		unres := mustRegisterResolver(t, r, addr, res)
		unblock := closer(t, sink.release)

		p, err := publish(t, "rtmp://"+addr+"/cams/cam1", rtmp.Config{})
		require.NoError(t, err)
		<-sink.entered
		done := unregisterAsync(unres)
		notDone(t, done)
		unblock()
		awaitDone(t, done)
		assert.EqualValues(t, 1, sink.returned.Load())
		// An offered publisher is the sink's: the unregister does not end
		// it.
		select {
		case <-p.Done():
			t.Fatal("the offered publisher was closed by the unregister")
		default:
		}

		rejected(t, "rtmp://"+addr+"/cams/cam1")
		assert.Len(t, res.asked(), 1, "Resolve called after the unregister")
		assert.EqualValues(t, 1, sink.offers.Load(), "Offer called after the unregister")
		assert.EqualValues(t, 1, sink.busy.Load(), "Busy called after the unregister")
	})
	t.Run("replies", func(t *testing.T) {
		// Between the decision and the offer (the publish replies), the
		// unregister closes the raw conn and waits for the session.
		decided, hold := make(chan struct{}, 1), make(chan struct{})
		r := &Registry{accept: func(ctx context.Context, c net.Conn, cfg rtmp.Config, decide func(rtmp.Request) error) (*rtmp.ServerConn, error) {
			return rtmp.Accept(ctx, c, cfg, func(req rtmp.Request) error {
				err := decide(req)
				if err == nil && !req.Play {
					decided <- struct{}{}
					<-hold
				}
				return err
			})
		}}
		addr := "127.0.0.1:" + freeTCPPort(t)
		mustRegisterPlay(t, r, addr, "live", newFakePlayer(), Policy{})
		sink := newFakeSink()
		t.Cleanup(sink.close)
		res := &fakeResolver{sink: sink}
		unres := mustRegisterResolver(t, r, addr, res)
		unblock := closer(t, hold)

		ended := publishEnds(addr)
		<-decided
		rr := resolverOf(t, r, addr)
		done := unregisterAsync(unres)
		notDone(t, done)
		ending(t, rr)
		unblock()
		awaitDone(t, done)
		require.True(t, <-ended, "the publisher was not ended")
		sink.mu.Lock()
		assert.Empty(t, sink.conns, "offered after the unregister began")
		assert.Empty(t, sink.refused, "offered after the unregister began")
		sink.mu.Unlock()
		waitPrePublish(t, r, addr, 0)
	})
	t.Run("listener", func(t *testing.T) {
		// The last unregister closes the listener and ends a resolved
		// publisher still in its replies with it.
		decided, hold := make(chan struct{}, 1), make(chan struct{})
		r := &Registry{accept: func(ctx context.Context, c net.Conn, cfg rtmp.Config, decide func(rtmp.Request) error) (*rtmp.ServerConn, error) {
			return rtmp.Accept(ctx, c, cfg, func(req rtmp.Request) error {
				err := decide(req)
				if err == nil {
					decided <- struct{}{}
					<-hold
				}
				return err
			})
		}}
		addr := "127.0.0.1:" + freeTCPPort(t)
		unplay := mustRegisterPlay(t, r, addr, "live", newFakePlayer(), Policy{})
		sink := newFakeSink()
		t.Cleanup(sink.close)
		unres := mustRegisterResolver(t, r, addr, &fakeResolver{sink: sink})
		unblock := closer(t, hold)
		mustUnregister(t, unplay)

		ended := publishEnds(addr)
		<-decided
		rr := resolverOf(t, r, addr)
		done := unregisterAsync(unres)
		notDone(t, done)
		ending(t, rr)
		unblock()
		awaitDone(t, done)
		require.True(t, <-ended, "the publisher was not ended")
		assert.Zero(t, r.Stats(addr).ID)
		sink.mu.Lock()
		assert.Empty(t, sink.conns)
		sink.mu.Unlock()
	})
}

// With a resolver set, players are routed as before: a play of a served app
// reaches its handler and never the resolver, and a play no app serves is
// rejected as before.
func TestPlayUnchanged(t *testing.T) {
	r := &Registry{}
	addr := "127.0.0.1:" + freeTCPPort(t)
	h := newFakePlayer()
	mustRegisterPlay(t, r, addr, "live", h, Policy{})
	sink := newFakeSink()
	t.Cleanup(sink.close)
	res := &fakeResolver{sink: sink}
	mustRegisterResolver(t, r, addr, res)

	mustPlay(t, "rtmp://"+addr+"/live/cam1?token=abc", rtmp.Config{})
	h.next(t)
	assert.Equal(t, []string{"cam1"}, h.askedFor())
	assert.Equal(t, []string{"cam1"}, h.servedNames())
	assert.Equal(t, 1, r.Stats(addr).Players)

	mustNotPlay(t, "rtmp://"+addr+"/cams/cam1")
	assert.Empty(t, res.asked(), "the resolver was asked for a play")
	assertCounters(t, r, addr, map[string]uint64{"rejected_play_unknown": 1})

	// A resolved path is no publish route: its play goes to the app.
	_, err := publish(t, "rtmp://"+addr+"/live/cam1", rtmp.Config{})
	require.NoError(t, err)
	sink.next(t)
	mustPlay(t, "rtmp://"+addr+"/live/cam1", rtmp.Config{})
	h.next(t)
	assert.Equal(t, 2, r.Stats(addr).Players)
	assert.Zero(t, r.Stats(addr).RejectedPlayPublishPath)
}
