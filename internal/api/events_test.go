package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

// subCall is one call of scriptFeed.Subscribe.
type subCall struct {
	user, lastID string
	match        func(events.Type) bool
}

// scriptFeed is a Feed whose subscriptions start with frames, then end
// when end is set, else wait for what the test sends on their channel.
type scriptFeed struct {
	mu     sync.Mutex
	frames []FeedFrame
	end    bool
	err    error
	calls  []subCall
	subs   []*scriptSub
}

func (f *scriptFeed) Subscribe(user string, match func(events.Type) bool, lastID string) (FeedSub, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, subCall{user, lastID, match})
	if f.err != nil {
		return nil, f.err
	}
	s := &scriptSub{ch: make(chan FeedFrame, 64), end: f.end, ended: make(chan struct{}), closed: make(chan struct{})}
	for _, fr := range f.frames {
		s.ch <- fr
	}
	f.subs = append(f.subs, s)
	return s, nil
}

func (f *scriptFeed) callList() []subCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]subCall(nil), f.calls...)
}

// sub waits for the first subscription.
func (f *scriptFeed) sub(t *testing.T) *scriptSub {
	t.Helper()
	var s *scriptSub
	require.Eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.subs) > 0 {
			s = f.subs[0]
		}
		return s != nil
	}, 5*time.Second, 5*time.Millisecond, "no subscription")
	return s
}

type scriptSub struct {
	ch        chan FeedFrame
	end       bool
	ended     chan struct{} // closed by the test: the subscription ends
	closes    atomic.Int32
	closed    chan struct{} // closed at the first Close
	closeOnce sync.Once
}

func (s *scriptSub) Next(ctx context.Context) (FeedFrame, bool) {
	select {
	case f := <-s.ch:
		return f, true
	default:
	}
	if s.end {
		return FeedFrame{}, false
	}
	select {
	case f := <-s.ch:
		return f, true
	case <-ctx.Done():
		return FeedFrame{}, false
	case <-s.ended:
		return FeedFrame{}, false
	}
}

func (s *scriptSub) Close() {
	s.closes.Add(1)
	s.closeOnce.Do(func() { close(s.closed) })
}

// waitClosed waits until the handler closed the subscription, and checks
// it did so once.
func (s *scriptSub) waitClosed(t *testing.T) {
	t.Helper()
	select {
	case <-s.closed:
	case <-time.After(5 * time.Second):
		require.Fail(t, "the subscription was not closed")
	}
	assert.Equal(t, int32(1), s.closes.Load(), "closed once")
}

// feedEnv is an env with feed as its event feed.
func feedEnv(t *testing.T, feed *scriptFeed) *env {
	t.Helper()
	e := newEnv(t)
	e.api.opt.Feed = feed
	return e
}

const (
	createdData = `{"version":1,"id":"b-1","seq":1,"type":"stream.created","time":"2026-12-07T09:00:00Z","stream":"cam","data":{}}`
	deletedData = `{"version":1,"id":"b-2","seq":2,"type":"stream.deleted","time":"2026-12-07T09:00:01Z","stream":"cam","data":{}}`
)

var (
	createdFrame = FeedFrame{ID: "b-1", Type: "stream.created", Data: []byte(createdData)}
	deletedFrame = FeedFrame{ID: "b-2", Type: "stream.deleted", Data: []byte(deletedData)}
)

// sseClient reads a feed over a real connection.
type sseClient struct {
	t      *testing.T
	cancel context.CancelFunc
	res    *http.Response
	chunks chan string // closed when the body ends
	got    strings.Builder
}

// serve starts a real server for the env's API; tune may set its
// timeouts.
func (e *env) serve(tune func(*http.Server)) *httptest.Server {
	e.t.Helper()
	srv := httptest.NewUnstartedServer(e.api)
	if tune != nil {
		tune(srv.Config)
	}
	srv.Start()
	e.t.Cleanup(srv.Close)
	return srv
}

// openFeed opens the feed on srv as the viewer and starts reading it.
func openFeed(t *testing.T, srv *httptest.Server) *sseClient {
	t.Helper()
	return openFeedAs(t, srv, basic("eye", viPass))
}

// openFeedAs opens the feed on srv with the credentials cred sets and
// starts reading it.
func openFeedAs(t *testing.T, srv *httptest.Server, cred reqOpt) *sseClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+pathEvents, nil)
	require.NoError(t, err)
	cred(req)
	res, err := srv.Client().Do(req) //nolint:bodyclose // closed by c.close, at the latest in the test's cleanup
	require.NoError(t, err)
	c := &sseClient{t: t, cancel: cancel, res: res, chunks: make(chan string, 64)}
	t.Cleanup(c.close)
	go func() {
		defer close(c.chunks)
		buf := make([]byte, 4096)
		for {
			n, err := res.Body.Read(buf)
			if n > 0 {
				c.chunks <- string(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	return c
}

func (c *sseClient) close() {
	c.cancel()
	_ = c.res.Body.Close()
}

// waitFor reads until what was read holds s n times, within 5 s.
func (c *sseClient) waitFor(s string, n int) {
	c.t.Helper()
	deadline := time.After(5 * time.Second)
	for strings.Count(c.got.String(), s) < n {
		select {
		case chunk, ok := <-c.chunks:
			require.True(c.t, ok, "the feed ended; read %q", c.got.String())
			c.got.WriteString(chunk)
		case <-deadline:
			require.Failf(c.t, "timeout", "%q not read %d times; read %q", s, n, c.got.String())
		}
	}
}

// waitEnd reads until the body ends, within d.
func (c *sseClient) waitEnd(d time.Duration) {
	c.t.Helper()
	deadline := time.After(d)
	for {
		select {
		case chunk, ok := <-c.chunks:
			if !ok {
				return
			}
			c.got.WriteString(chunk)
		case <-deadline:
			require.Failf(c.t, "timeout", "the feed did not end; read %q", c.got.String())
		}
	}
}

// returned waits until the handler returned: the wrapper counted the
// request.
func (e *env) returned(n float64) {
	e.t.Helper()
	require.Eventually(e.t, func() bool {
		return e.counter(requestsTotal, "method", "GET", "route", pathEvents, "code", "200") == n
	}, 5*time.Second, 5*time.Millisecond, "the handler did not return")
}

func TestEventsStream(t *testing.T) {
	feed := &scriptFeed{frames: []FeedFrame{createdFrame, deletedFrame}, end: true}
	e := feedEnv(t, feed)
	rec := e.do(http.MethodGet, pathEvents, viewer...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "no", rec.Header().Get("X-Accel-Buffering"))
	assert.Equal(t, "id: b-1\nevent: stream.created\ndata: "+createdData+"\n\n"+
		"id: b-2\nevent: stream.deleted\ndata: "+deletedData+"\n\n", rec.Body.String())
	calls := feed.callList()
	require.Len(t, calls, 1)
	assert.Equal(t, "eye", calls[0].user)
	assert.Empty(t, calls[0].lastID)
	feed.sub(t).waitClosed(t)

	// Live, over a real connection: each frame is flushed as it comes.
	feed = &scriptFeed{}
	e = feedEnv(t, feed)
	c := openFeed(t, e.serve(nil))
	require.Equal(t, http.StatusOK, c.res.StatusCode)
	assert.Equal(t, "text/event-stream", c.res.Header.Get("Content-Type"))
	sub := feed.sub(t)
	sub.ch <- createdFrame
	c.waitFor("id: b-1\nevent: stream.created\ndata: "+createdData+"\n\n", 1)
	sub.ch <- deletedFrame
	c.waitFor("id: b-2\nevent: stream.deleted\ndata: "+deletedData+"\n\n", 1)
	assert.Equal(t, "id: b-1\nevent: stream.created\ndata: "+createdData+"\n\n"+
		"id: b-2\nevent: stream.deleted\ndata: "+deletedData+"\n\n", c.got.String(), "in order")

	// A subscription that ends ends the stream.
	close(sub.ended)
	c.waitEnd(5 * time.Second)
	sub.waitClosed(t)
}

// A data of several lines is several data lines.
func TestEventsFrameLines(t *testing.T) {
	assert.Equal(t, "id: x-1\nevent: a.b\ndata: {\ndata: }\n\n", string(frameBytes(FeedFrame{ID: "x-1", Type: "a.b", Data: []byte("{\n}")})))
	assert.Equal(t, "event: reset\ndata: {}\n\n", string(frameBytes(FeedFrame{Type: "reset", Data: []byte("{}")})))
}

func TestEventsTypes(t *testing.T) {
	feed := &scriptFeed{end: true}
	e := feedEnv(t, feed)
	rec := e.do(http.MethodGet, pathEvents+"?types=stream.*,session.started", viewer...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	calls := feed.callList()
	require.Len(t, calls, 1)
	match := calls[0].match
	assert.True(t, match(events.StreamCreated.Type()))
	assert.True(t, match(events.SessionStarted.Type()))
	assert.False(t, match(events.SessionEnded.Type()))
	assert.False(t, match(events.ServerStarted.Type()))

	// The default is "*", which leaves out the opt-in session.*; an empty
	// types is the default.
	for _, target := range []string{pathEvents, pathEvents + "?types="} {
		rec = e.do(http.MethodGet, target, viewer...)
		require.Equal(t, http.StatusOK, rec.Code, target)
		calls = feed.callList()
		match = calls[len(calls)-1].match
		assert.True(t, match(events.StreamCreated.Type()), target)
		assert.True(t, match(events.ServerStarted.Type()), target)
		assert.False(t, match(events.SessionStarted.Type()), target)
	}
	rec = e.do(http.MethodGet, pathEvents+"?types=*,session.*", viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	calls = feed.callList()
	assert.True(t, calls[len(calls)-1].match(events.SessionEnded.Type()))

	// A bad query is a 400 that quotes nothing, and nothing subscribes.
	before := len(feed.callList())
	for target, msg := range map[string]string{
		pathEvents + "?types=stream.*,nope.*":              "types: entry 2 is not an event type or family",
		pathEvents + "?types=nope":                         "types: entry 1 is not an event type or family",
		pathEvents + "?types=stream.*,":                    "types: entry 2 is not an event type or family",
		pathEvents + "?types=stream.*&types=session.*":     "each query key may appear once",
		pathEvents + "?nope=1&types=bad,worse":             "the query takes only types and last_id", // unknown keys first
		pathEvents + "?types=bad&types=x&zz=1":             "the query takes only types and last_id",
		pathEvents + "?nope=1":                             "the query takes only types and last_id",
		pathEvents + "?types=%zz":                          "the query cannot be parsed",
		pathEvents + "?last_id=" + strings.Repeat("a", 65): "last_id is not an event ID",
	} {
		rec = e.do(http.MethodGet, target, viewer...)
		require.Equal(t, http.StatusBadRequest, rec.Code, target)
		doc := errOf(t, rec)
		assert.Equal(t, codeBadRequest, doc.Code, target)
		assert.Equal(t, msg, doc.Message, target)
		assert.NotContains(t, rec.Body.String(), "nope", target)
	}
	assert.Len(t, feed.callList(), before)
}

func TestEventsTypesCap(t *testing.T) {
	feed := &scriptFeed{end: true}
	e := feedEnv(t, feed)
	list := func(n int) string {
		return strings.TrimSuffix(strings.Repeat("stream.*,", n), ",")
	}

	// The cap exactly is accepted, and a repeat matches as one copy.
	rec := e.do(http.MethodGet, pathEvents+"?types="+list(maxTypes), viewer...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rec = e.do(http.MethodGet, pathEvents+"?types=session.started,stream.*,session.started,stream.*", viewer...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	calls := feed.callList()
	require.Len(t, calls, 2)
	match := calls[1].match
	assert.True(t, match(events.StreamCreated.Type()))
	assert.True(t, match(events.SessionStarted.Type()))
	assert.False(t, match(events.SessionEnded.Type()))
	assert.False(t, match(events.ServerStarted.Type()))

	// One over the cap is a 400 that quotes nothing, and nothing subscribes.
	rec = e.do(http.MethodGet, pathEvents+"?types="+list(maxTypes+1), viewer...)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	doc := errOf(t, rec)
	assert.Equal(t, codeBadRequest, doc.Code)
	assert.Equal(t, "types: at most "+strconv.Itoa(maxTypes)+" entries", doc.Message)
	assert.NotContains(t, rec.Body.String(), "stream")
	assert.Len(t, feed.callList(), 2)
}

func TestEventsResume(t *testing.T) {
	feed := &scriptFeed{end: true}
	e := feedEnv(t, feed)
	for _, c := range []struct {
		target string
		opts   []reqOpt
		want   string
	}{
		{pathEvents + "?last_id=b-7", viewer, "b-7"},
		{pathEvents, with(viewer, hdr("Last-Event-ID", "b-7")), "b-7"},
		{pathEvents + "?last_id=b-7", with(viewer, hdr("Last-Event-ID", "b-9")), "b-7"},
		{pathEvents + "?last_id=", with(viewer, hdr("Last-Event-ID", "b-9")), ""},
	} {
		rec := e.do(http.MethodGet, c.target, c.opts...)
		require.Equal(t, http.StatusOK, rec.Code, c.target)
		calls := feed.callList()
		assert.Equal(t, c.want, calls[len(calls)-1].lastID, c.target)
	}
	// A header too long for an event ID is refused like the query.
	rec := e.do(http.MethodGet, pathEvents, with(viewer, hdr("Last-Event-ID", strings.Repeat("a", 65)))...)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// A reset frame has no id.
	feed = &scriptFeed{frames: []FeedFrame{{Type: "reset", Data: []byte("{}")}, deletedFrame}, end: true}
	e = feedEnv(t, feed)
	rec = e.do(http.MethodGet, pathEvents+"?last_id=a-3", viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "event: reset\ndata: {}\n\nid: b-2\nevent: stream.deleted\ndata: "+deletedData+"\n\n", rec.Body.String())
}

func TestEventsHeartbeat(t *testing.T) {
	feed := &scriptFeed{}
	e := feedEnv(t, feed)
	e.api.timing.heartbeat = 50 * time.Millisecond
	c := openFeed(t, e.serve(nil))
	require.Equal(t, http.StatusOK, c.res.StatusCode)
	c.waitFor(": keep-alive\n\n", 3)
	// A frame between heartbeats is written whole.
	sub := feed.sub(t)
	sub.ch <- createdFrame
	c.waitFor("id: b-1\nevent: stream.created\ndata: "+createdData+"\n\n", 1)
	c.waitFor(": keep-alive\n\n", 5)
	rest := strings.NewReplacer(": keep-alive\n\n", "", "id: b-1\nevent: stream.created\ndata: "+createdData+"\n\n", "").Replace(c.got.String())
	assert.True(t, strings.HasPrefix(": keep-alive\n\n", rest), "nothing else: %q", rest)
	c.close()
	sub.waitClosed(t)
}

func TestEventsFull(t *testing.T) {
	feed := &scriptFeed{err: ErrFeedFull}
	e := feedEnv(t, feed)
	rec := e.do(http.MethodGet, pathEvents, viewer...)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "5", rec.Header().Get("Retry-After"))
	doc := errOf(t, rec)
	assert.Equal(t, codeUnavailable, doc.Code)
	assert.Equal(t, "too many event feeds are open", doc.Message)

	// Wrapped, it is the same answer.
	feed.err = errors.Join(errors.New("eventfeed: subscribe"), ErrFeedFull)
	rec = e.do(http.MethodGet, pathEvents, viewer...)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "5", rec.Header().Get("Retry-After"))

	// Any other error: unavailable, with no Retry-After and no text of it.
	feed.err = errors.New("eventfeed: closed /secret/path")
	rec = e.do(http.MethodGet, pathEvents, viewer...)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Empty(t, rec.Header().Get("Retry-After"))
	assert.Equal(t, "the event feed is unavailable", errOf(t, rec).Message)
	assert.NotContains(t, rec.Body.String(), "secret")

	// No feed: 404.
	e.api.opt.Feed = nil
	rec = e.do(http.MethodGet, pathEvents, viewer...)
	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "no event feed", errOf(t, rec).Message)
}

func TestEventsUsersChanged(t *testing.T) {
	feed := &scriptFeed{}
	e := feedEnv(t, feed)
	e.api.timing.heartbeat = 50 * time.Millisecond
	c := openFeed(t, e.serve(nil))
	require.Equal(t, http.StatusOK, c.res.StatusCode)
	c.waitFor(": keep-alive\n\n", 2) // the same set: it lives on
	e.users.Store(usersWith(t, edPass, viPass))
	c.waitEnd(5 * time.Second)
	feed.sub(t).waitClosed(t)
	e.returned(1)
}

// The listener's ReadTimeout and WriteTimeout do not end a feed: its read
// deadline is cleared and each write sets its own.
func TestEventsOutlivesServerTimeouts(t *testing.T) {
	feed := &scriptFeed{}
	e := feedEnv(t, feed)
	e.api.timing.heartbeat = 100 * time.Millisecond
	srv := e.serve(func(s *http.Server) {
		s.ReadTimeout = 200 * time.Millisecond
		s.WriteTimeout = 300 * time.Millisecond
	})
	start := time.Now()
	c := openFeed(t, srv)
	require.Equal(t, http.StatusOK, c.res.StatusCode)
	c.waitFor(": keep-alive\n\n", 15)
	assert.GreaterOrEqual(t, time.Since(start), 1500*time.Millisecond)
	sub := feed.sub(t)
	select {
	case <-sub.closed:
		require.Fail(t, "the feed ended")
	default:
	}
	sub.ch <- createdFrame
	c.waitFor("id: b-1\n", 1)
	c.close()
	sub.waitClosed(t)
}

func TestEventsEndsWithClient(t *testing.T) {
	feed := &scriptFeed{}
	e := feedEnv(t, feed) // the default heartbeat, 15 s: only the client ends it
	c := openFeed(t, e.serve(nil))
	require.Equal(t, http.StatusOK, c.res.StatusCode)
	sub := feed.sub(t)
	c.close()
	sub.waitClosed(t)
	e.returned(1)
}

// busySub always has a frame ready, as a buffer that is never empty
// would: nothing but the handler's own check makes room for the
// heartbeat.
type busySub struct {
	closes atomic.Int32
	closed chan struct{}
	once   sync.Once
}

func (s *busySub) Next(context.Context) (FeedFrame, bool) {
	time.Sleep(time.Millisecond)
	return createdFrame, true
}

func (s *busySub) Close() {
	s.closes.Add(1)
	s.once.Do(func() { close(s.closed) })
}

type busyFeed struct{ sub *busySub }

func (f busyFeed) Subscribe(string, func(events.Type) bool, string) (FeedSub, error) {
	return f.sub, nil
}

// Steady traffic does not put off the users check: once the set is
// replaced, a feed whose frames are always ready ends within about two
// heartbeats.
func TestEventsUsersChangedWhileBusy(t *testing.T) {
	sub := &busySub{closed: make(chan struct{})}
	e := newEnv(t)
	e.api.opt.Feed = busyFeed{sub}
	e.api.timing.heartbeat = 50 * time.Millisecond
	c := openFeed(t, e.serve(nil))
	require.Equal(t, http.StatusOK, c.res.StatusCode)
	c.waitFor("event: stream.created", 5)
	c.waitFor(": keep-alive\n\n", 2) // the heartbeat runs between frames
	e.users.Store(usersWith(t, edPass, viPass))
	changed := time.Now()
	select {
	case <-sub.closed:
	case <-time.After(5 * time.Second):
		require.Fail(t, "the feed did not end after the users set was replaced")
	}
	assert.Less(t, time.Since(changed), 500*time.Millisecond, "within about two heartbeats")
	c.waitEnd(5 * time.Second)
	assert.Equal(t, int32(1), sub.closes.Load(), "closed once")
	e.returned(1)
}
