package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/internal/soak/soaktest"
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

func TestEvents(t *testing.T) {
	x := caNewFeed(t, soak.NewGuard(nil), func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) })
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, Events(ctx, x.c, soak.NewGuard(nil), x.m, x.recs.Record), context.DeadlineExceeded)
	require.Len(t, x.api.Requests(), 1, "it waits a second before the next try")
	require.Equal(t, time.Minute, feedNew(x.c, nil, x.m, nil).every)
	require.Greater(t, feedNew(x.c, nil, x.m, nil).idle, 15*time.Second, "the server's keep-alive")
}
