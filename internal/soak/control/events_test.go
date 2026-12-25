package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

// caFeed is a reader of a fake feed, whose n-th connection the n-th of
// conns serves; one with none waits until its client goes.
type caFeed struct {
	t    *testing.T
	api  *soaktest.API
	m    *Matcher
	recs soaktest.Recorder[soak.Record]
	*feedReader
}

func caNewFeed(t *testing.T, g *soak.Guard, conns ...func(w http.ResponseWriter)) *caFeed {
	t.Helper()
	x := &caFeed{t: t}
	var n atomic.Int64
	x.api = soaktest.NewAPI(t, map[string]http.HandlerFunc{"GET /api/v1/events": func(w http.ResponseWriter, r *http.Request) {
		i := int(n.Add(1)) - 1
		if i < len(conns) {
			conns[i](w)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}})
	x.m = NewMatcher(newFakeClock(caT0), x.recs.Record)
	x.feedReader = feedNew(NewClient(x.api.URL, soak.User(soaktest.Viewer)), g, x.m, x.recs.Record)
	x.wait, x.waitMax = time.Millisecond, 4*time.Millisecond
	return x
}

// run reads until the feed was asked for n times and ok holds.
func (x *caFeed) run(n int, ok func() bool) {
	x.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- x.feedReader.run(ctx) }()
	require.Eventually(x.t, func() bool { return len(x.api.Requests()) >= n && ok() }, 10*time.Second, time.Millisecond)
	cancel()
	require.ErrorIs(x.t, <-done, context.Canceled)
}

func (x *caFeed) got(got string) []soak.Event {
	var out []soak.Event
	for _, r := range x.recs.All() {
		if r.Event != nil && r.Event.Got == got {
			out = append(out, *r.Event)
		}
	}
	return out
}

// caFrame is one frame as internal/api writes it.
func caFrame(id string, at time.Time, data string) string {
	return fmt.Sprintf("id: %s\nevent: stream.started\ndata: {\"id\":%q,\"time\":%q,\"data\":%s}\n\n", id, id, at.Format(time.RFC3339Nano), data)
}

func caWrite(text string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { _, _ = w.Write([]byte(text)) }
}

func TestEventsResume(t *testing.T) {
	at := caT0.Add(1500 * time.Millisecond)
	x := caNewFeed(t, soak.NewGuard(nil),
		caWrite(": keep-alive\n\n"+caFrame("boot-1", at, "{}")+caFrame("boot-2", at, "{}")+"id: boot-3\nevent: stream.started\ndata: {}\n"), // cut in a frame
		func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) },
		caWrite("event: reset\ndata: {}\n\n"+caFrame("next-7", at, "{}")),
	)
	x.every = 20 * time.Millisecond
	counted := func() float64 {
		sum := 0.0
		for _, e := range x.got("") {
			sum += e.Value
		}
		return sum
	}
	x.run(4, func() bool { return counted() == 3 })

	reqs := x.api.Requests()
	for i, want := range []string{"", "boot-2", "boot-2", "next-7"} {
		require.Equal(t, want, reqs[i].Header.Get("Last-Event-ID"), i)
		require.Equal(t, "*,session.*", reqs[i].Query.Get("types"))
	}
	resets := x.got("reset")
	require.Len(t, resets, 1)
	for _, e := range append(resets, x.got("")...) {
		require.EqualValues(t, "feed", e.Kind)
		require.Equal(t, "event-feed", e.Row)
		require.WithinDuration(t, time.Now(), e.At, time.Minute)
	}
	require.Len(t, x.m.fed, 3)
	require.Equal(t, at, x.m.fed["boot-1"].own)
	require.Equal(t, caT0, x.m.fed["boot-1"].at)
	line, err := json.Marshal(x.recs.All())
	require.NoError(t, err)
	require.NotContains(t, string(line), "boot-")
}

func TestFeedRoutesByStream(t *testing.T) {
	frame := func(id, stream string) string {
		return fmt.Sprintf("id: %s\nevent: stream.started\ndata: {\"id\":%q,\"time\":%q,\"stream\":%q,\"data\":{}}\n\n",
			id, id, caT0.Format(time.RFC3339Nano), stream)
	}
	var text string
	for _, name := range append(soak.HookExceptStreams(), soak.HookFileStreams()...) {
		text += frame("boot-"+name, name)
	}
	text += frame("boot-other", "s-udp") + caFrame("boot-server", caT0, `{"stream":"s-tpl"}`) // the last is of no stream
	x := caNewFeed(t, soak.NewGuard(nil), caWrite(text), caWrite(text+frame("boot-more", "s-rtmp")))
	x.m.Delivered("boot-s-rtmp")
	x.run(3, func() bool { return true })

	require.EqualValues(t, 11, x.read.Load())
	require.Len(t, x.m.left, 2)
	require.Contains(t, x.m.left, "boot-s-tpl")
	require.Contains(t, x.m.left, "boot-s-srtl")
	require.Equal(t, caT0, x.m.left["boot-s-tpl"].own)
	require.Len(t, x.m.fed, 3)
	for _, id := range []string{"boot-other", "boot-server", "boot-more"} {
		require.Contains(t, x.m.fed, id)
	}
	// Two of s-rtmp and the one of no stream, which passes every filter.
	require.EqualValues(t, 3, x.m.FileFed(), "a replay is the same event")
	require.EqualValues(t, 3, x.m.FileFed(), "a running total")
	require.EqualValues(t, 1, x.m.matched)
}

func TestEventsGuarded(t *testing.T) {
	const secret = "fixture-secret-0123456789"
	x := caNewFeed(t, soak.NewGuard(nil, secret), caWrite(caFrame("boot-1", caT0, `{"error":"`+secret+`"}`)+caFrame("boot-2", caT0, "{}")))
	x.run(2, func() bool { return true })
	recs := x.recs.All()
	scans := make([]soak.Scan, 0, len(recs))
	for _, r := range recs {
		require.Equal(t, "scan", r.Kind)
		scans = append(scans, *r.Scan)
	}
	require.Len(t, scans, 1)
	require.Equal(t, "events", scans[0].Where)
	require.Equal(t, map[string]int{"secret": 1}, scans[0].Kinds)
	require.Positive(t, scans[0].Bytes)
	line, err := json.Marshal(scans)
	require.NoError(t, err)
	require.NotContains(t, string(line), secret)
	require.NotContains(t, string(line), "boot-")
}

func TestEventsOddFrames(t *testing.T) {
	x := caNewFeed(t, soak.NewGuard(nil), caWrite(
		"\n\nevent: stream.started\n\n"+ // no data: nothing
			"retry: 5\nid:boot-1\r\ndata:{\r\ndata:}\r\n\r\n"+ // no space, two lines, CRLF; it tells no time
			"data: no json\n\n")) // and one with no ID
	x.run(2, func() bool { return true })
	require.EqualValues(t, 2, x.read.Load())
	require.Len(t, x.m.fed, 1)
	require.WithinDuration(t, time.Now(), x.m.fed["boot-1"].own, time.Minute)
	require.Equal(t, "boot-1", x.api.Requests()[1].Header.Get("Last-Event-ID"))
}

// A server that hangs, or a host that slept, sends nothing and closes
// nothing.
func TestEventsLeavesASilentFeed(t *testing.T) {
	x := caNewFeed(t, soak.NewGuard(nil))
	x.idle = 30 * time.Millisecond
	x.run(3, func() bool { return true })
	require.Eventually(t, func() bool { return x.api.OpenConns() == 0 }, 5*time.Second, time.Millisecond)
}

// caWire answers the n-th request of a feed's client, with no network, so
// that a test can run on synctest's time.
type caWire struct {
	answer func(n int) (*http.Response, error)
	start  time.Time
	at     []time.Duration // of each request, since start
}

// RoundTrip notes the time. As of a real connection, the read of a body ends
// with the request's context.
func (w *caWire) RoundTrip(r *http.Request) (*http.Response, error) {
	w.at = append(w.at, time.Since(w.start))
	resp, err := w.answer(len(w.at) - 1)
	if err != nil {
		return nil, err
	}
	if pipe, ok := resp.Body.(*io.PipeReader); ok {
		context.AfterFunc(r.Context(), func() { _ = pipe.CloseWithError(r.Context().Err()) })
	}
	return resp, nil
}

// caAnswer is an answer whose body ends at once.
func caAnswer(status int, retryAfter string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": {retryAfter}}, Body: http.NoBody}
}

// caRunWire runs Events for d on synctest's time, and returns its client and
// when each request came.
func caRunWire(t *testing.T, d time.Duration, answer func(n int) (*http.Response, error)) (*Client, []time.Duration) {
	t.Helper()
	wire := &caWire{answer: answer, start: time.Now()}
	c := NewClient("http://127.0.0.1:0", soak.User(soaktest.Viewer))
	c.HTTP = &http.Client{Transport: wire}
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	rec := func(soak.Record) {}
	require.ErrorIs(t, Events(ctx, c, soak.NewGuard(nil), NewMatcher(newFakeClock(caT0), rec), rec), context.DeadlineExceeded)
	return c, wire.at
}

// The server's keep-alives hold a feed without events open. 45 s after the
// last one it is left, and so is one that never sent a line.
func TestEventsKeepAlives(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, at := caRunWire(t, 160*time.Second, func(n int) (*http.Response, error) {
			body, w := io.Pipe()
			if n == 0 {
				go func() {
					for range 4 {
						time.Sleep(15 * time.Second)
						_, _ = w.Write([]byte(": keep-alive\n\n"))
					}
				}()
			}
			return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
		})
		require.Equal(t, []time.Duration{0, (60 + 45 + 1) * time.Second, (106 + 45 + 1) * time.Second}, at)
	})
}

// The wait doubles to 10 s while the feed does not open, is as long as a 429
// asks for when that is longer, and starts again once the feed has opened.
func TestEventsBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, at := caRunWire(t, 80*time.Second, func(n int) (*http.Response, error) {
			switch {
			case n == 6:
				return caAnswer(http.StatusTooManyRequests, "25"), nil
			case n == 7:
				return caAnswer(http.StatusTooManyRequests, "3"), nil
			case n == 8:
				return caAnswer(http.StatusOK, ""), nil
			case n%2 == 0:
				return nil, errors.New("no server")
			default:
				return caAnswer(http.StatusServiceUnavailable, ""), nil
			}
		})
		gaps := make([]int, 0, len(at))
		for i := range at[1:] {
			gaps = append(gaps, int((at[i+1]-at[i])/time.Second))
		}
		require.Equal(t, []int{1, 2, 4, 8, 10, 10, 25, 10, 1, 1, 2, 4}, gaps)
		require.EqualValues(t, 2, c.RateLimited())
	})
}

func TestEvents(t *testing.T) {
	x := caNewFeed(t, soak.NewGuard(nil), func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) })
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, Events(ctx, x.c, soak.NewGuard(nil), x.m, x.recs.Record), context.DeadlineExceeded)
	require.Len(t, x.api.Requests(), 1, "it waits a second before the next try")
	require.Equal(t, time.Minute, feedNew(x.c, nil, x.m, nil).every)
	require.Greater(t, feedNew(x.c, nil, x.m, nil).idle, 15*time.Second, "the server's keep-alive")
}
