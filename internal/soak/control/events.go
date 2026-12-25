package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

const (
	// feedPath asks for every event, as both webhook targets do: "*" alone
	// leaves the session events out.
	feedPath     = "/api/v1/events?types=*,session.*"
	feedEvery    = time.Minute      // a count of the events read is recorded this often
	feedIdle     = 45 * time.Second // silence that ends a connection: three of the server's keep-alives
	feedWait     = time.Second      // before the next connection; it doubles while none opens
	feedWaitMax  = 10 * time.Second
	feedMaxFrame = 4 << 20
	feedReset    = "reset" // the frame of a feed that cannot go on from the last event
)

// Events reads the server's event feed as c until ctx ends, and returns
// ctx's error. A feed that ends, or falls silent, is opened again from the
// last event read. Each event goes to m, by its stream: to LeftOut when the
// HTTP target must not deliver it, else to Fed; what g finds in its data is a
// Scan of counts. Once a minute the number of events read is recorded, 0
// included, and each reset frame at once. rec is called from two goroutines.
func Events(ctx context.Context, c *Client, g *soak.Guard, m *Matcher, rec func(soak.Record)) error {
	return feedNew(c, g, m, rec).run(ctx)
}

type feedReader struct {
	c                          *Client
	guard                      *soak.Guard
	matcher                    *Matcher
	rec                        func(soak.Record)
	every, idle, wait, waitMax time.Duration

	last string        // the ID of the last event read
	read atomic.Uint64 // the events read since the last count
}

// feedFrame is one frame of the feed.
type feedFrame struct {
	id, typ string
	data    []byte
}

func feedNew(c *Client, g *soak.Guard, m *Matcher, rec func(soak.Record)) *feedReader {
	return &feedReader{c: c, guard: g, matcher: m, rec: rec, every: feedEvery, idle: feedIdle, wait: feedWait, waitMax: feedWaitMax}
}

func (f *feedReader) run(ctx context.Context) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { f.count(ctx) })
	wait := f.wait
	for {
		opened, after := f.connect(ctx)
		if opened {
			wait = f.wait
		}
		if err := f.c.sleep(ctx, max(wait, after)); err != nil {
			return err
		}
		if !opened {
			wait = min(2*wait, f.waitMax)
		}
	}
}

// count records the events read, until ctx ends.
func (f *feedReader) count(ctx context.Context) {
	t := time.NewTicker(f.every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case at := <-t.C:
			f.record(at, "", float64(f.read.Swap(0)))
		}
	}
}

func (f *feedReader) record(at time.Time, got string, value float64) {
	f.rec(soak.Record{Kind: "event", Event: &soak.Event{At: at, Row: "event-feed", Kind: "feed", Got: got, Value: value}})
}

// connect opens the feed and reads it to its end. It reports whether the
// feed opened, and how long a 429 asks to wait.
func (f *feedReader) connect(ctx context.Context) (opened bool, after time.Duration) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A server that hangs, or a host that slept, closes nothing.
	silent := time.AfterFunc(f.idle, cancel)
	defer silent.Stop()

	req, err := f.c.request(ctx, clientRequest{op: "read the event feed", method: http.MethodGet, path: feedPath})
	if err != nil {
		return false, 0
	}
	req.Header.Set("Accept", "text/event-stream")
	if f.last != "" {
		req.Header.Set("Last-Event-ID", f.last)
	}
	resp, err := f.c.HTTP.Do(req)
	if err != nil {
		return false, 0
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusTooManyRequests:
		f.c.limited.Add(1)
		return false, clientRetryAfter(resp.Header.Get("Retry-After"))
	default:
		return false, 0
	}

	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(nil, feedMaxFrame)
	var fr feedFrame
	for lines.Scan() {
		silent.Reset(f.idle)
		line := lines.Bytes()
		if len(line) == 0 { // a frame that is cut never gets here
			f.take(fr)
			fr = feedFrame{}
			continue
		}
		name, value, _ := bytes.Cut(line, []byte(":")) // a comment has no name
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(name) {
		case "id":
			fr.id = string(value)
		case "event":
			fr.typ = string(value)
		case "data":
			fr.data = append(append(fr.data, value...), '\n')
		}
	}
	return true, 0
}

// take hears one whole frame.
func (f *feedReader) take(fr feedFrame) {
	now := time.Now()
	switch {
	case fr.typ == feedReset:
		f.record(now, feedReset, 0)
		return
	case len(fr.data) == 0:
		return
	}
	var event struct {
		Time   time.Time `json:"time"`
		Stream string    `json:"stream"`
	}
	if json.Unmarshal(fr.data, &event) != nil || event.Time.IsZero() {
		event.Time = now
	}
	f.read.Add(1)
	if slices.Contains(soak.HookExceptStreams(), event.Stream) {
		f.matcher.LeftOut(fr.id, event.Time)
	} else {
		// An event of the server as a whole has no stream, and passes the
		// streams of every target.
		file := event.Stream == "" || slices.Contains(soak.HookFileStreams(), event.Stream)
		f.matcher.feed(fr.id, event.Time, file)
	}
	if fr.id != "" {
		f.last = fr.id
	}
	guardScan(f.guard, "events", fr.data, now, f.rec)
}
