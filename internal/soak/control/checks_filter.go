package control

import (
	"bytes"
	"context"
	"net/http"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// The series of /metrics that the checks read, by soak.SeriesKey. The last is
// what the server delivered to the file target.
var (
	checkSeriesStart   = soak.SeriesKey("process_start_time_seconds", nil)
	checkSeriesSignIns = soak.SeriesKey("openstreamer_api_sign_ins", nil)
	checkSeriesFiled   = soak.SeriesKey("openstreamer_webhook_delivered_total", map[string]string{"target": "hookfile"})
)

const (
	checkFilterRow  = "webhook-file"
	checkFilterPass = 10 * time.Second // the two readings of a pass are this far apart at least
)

// metrics reads /metrics as the viewer: its series by soak.SeriesKey. got is
// the status, or the category of what failed, with no series.
func (c *Checks) metrics(ctx context.Context) (series map[string]float64, got string) {
	a, got := c.ask(ctx, "/metrics")
	if a.status != http.StatusOK || got != "200" {
		return nil, got
	}
	list, err := metricstest.Parse(bytes.NewReader(a.body))
	if err != nil {
		return nil, "parse"
	}
	series = make(map[string]float64, len(list))
	for _, s := range list {
		series[soak.SeriesKey(s.Name, s.Labels)] = s.Value
	}
	return series, got
}

// checkFiled is one reading of the file target's filter: what the server
// delivered, and then what the feed told of that the target must take.
type checkFiled struct {
	ok        bool
	server    float64 // the start of the server's process
	delivered float64
	fed       uint64
	resets    uint64 // of the feed: it may have missed events at one
}

// checkFilter holds the deliveries of the file webhook target to its filter
// of streams. The tool cannot read the target's lines, so it compares counts,
// an hour of the one with the same hour of the other: what was delivered
// from the end of one pass to the start of the next must lie within what the
// feed told of from the start of the first to the end of the second.
type checkFilter struct {
	c    *Checks
	last *[2]checkFiled // the readings at the two ends of the pass before
}

// read takes a reading.
func (f *checkFilter) read(ctx context.Context) checkFiled {
	series, _ := f.c.metrics(ctx)
	server, ok := series[checkSeriesStart]
	delivered, filed := series[checkSeriesFiled]
	r := checkFiled{ok: ok && filed, server: server, delivered: delivered, fed: f.c.o.FileFed()}
	if f.c.o.FeedResets != nil {
		r.resets = f.c.o.FeedResets()
	}
	return r
}

// around runs a pass between two readings, and judges the hour before it.
func (f *checkFilter) around(ctx context.Context, pass func()) {
	at, began := f.read(ctx), f.c.clock.Now()
	pass()
	// What is on its way at the start must have come by the end.
	if f.c.clock.Sleep(ctx, checkFilterPass-f.c.clock.Now().Sub(began)) != nil {
		return
	}
	now := [2]checkFiled{at, f.read(ctx)}
	if f.last != nil {
		if got, rise := checkFiltered(*f.last, now, f.c.speed); got != "" {
			f.c.check(ctx, f.c.clock.Now(), checkFilterRow, "filtered", got, rise)
		}
	}
	f.last = &now
}

// checkFiltered judges the deliveries between two passes. got is "" when
// nobody knows: a reading failed, or the server started again or the feed
// was reset in between. Above speed 1 the time between two passes is too
// short for an event of its own.
func checkFiltered(before, now [2]checkFiled, speed float64) (got string, rise float64) {
	first := before[0]
	for _, r := range []checkFiled{before[0], before[1], now[0], now[1]} {
		if !r.ok || r.server != first.server || r.resets != first.resets {
			return "", 0
		}
	}
	rise = now[0].delivered - before[1].delivered
	if rise > float64(now[1].fed-first.fed) || rise < 1 && speed <= 1 {
		return "unfiltered", rise
	}
	return "filtered", rise
}
