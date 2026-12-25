package control

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

// TestFileFilter: over the passes of the hourly checks, what was delivered
// to the file target against what the feed told of.
func TestFileFilter(t *testing.T) {
	// The events come as the feed tells of them; a delivery may come later.
	type event struct {
		at       time.Duration // since the start of the run
		delivers time.Duration // after it; -1: never
		foreign  bool          // of another stream: the feed's count passes it over
	}
	const h, m, s = time.Hour, time.Minute, time.Second
	pass := func(n int) time.Duration { return time.Duration(n)*h + 54*m + 40*s } // passes start here, and last 10 s
	usual := []event{{at: 10 * m, delivers: 0}, {at: h + 10*m, delivers: s}, {at: 2*h + 10*m, delivers: 0}, {at: 3*h + 10*m, delivers: 0}}
	for _, c := range []struct {
		name   string
		events []event
		start  time.Duration // of another server process; 0: none
		reset  time.Duration // of the feed
		blind  time.Duration // /metrics fails from here for a minute
		want   []string      // of the passes 1 to 3
	}{
		{"as it must be", usual, 0, 0, 0, []string{"1h54m50s filtered 1", "2h54m50s filtered 1", "3h54m50s filtered 1"}},
		{"one of another stream", append([]event{{at: 2*h + 20*m, foreign: true}}, usual...), 0, 0, 0, []string{"1h54m50s filtered 1", "2h54m50s unfiltered 2", "3h54m50s filtered 1"}},
		{"on its way at the start of a pass", append([]event{{at: pass(1) - s, delivers: 5 * s}}, usual...), 0, 0, 0, []string{"1h54m50s filtered 1", "2h54m50s filtered 1", "3h54m50s filtered 1"}},
		{"delivered after the pass", append([]event{{at: pass(1) + 5*s, delivers: 20 * s}}, usual...), 0, 0, 0, []string{"1h54m50s filtered 1", "2h54m50s filtered 2", "3h54m50s filtered 1"}},
		{"delivered before the feed tells", append([]event{{at: pass(2) + 5*s, delivers: -10 * s}}, usual...), 0, 0, 0, []string{"1h54m50s filtered 1", "2h54m50s filtered 2", "3h54m50s filtered 1"}},
		{"nothing delivered", []event{{at: 10 * m}, {at: h + 10*m}, {at: 2*h + 10*m, delivers: -1}, {at: 3*h + 10*m}}, 0, 0, 0, []string{"1h54m50s filtered 1", "2h54m50s unfiltered 0", "3h54m50s filtered 1"}},
		{"another server process", usual, 2*h + 30*m, 0, 0, []string{"1h54m50s filtered 1", "3h54m50s filtered 1"}},
		{"a reset of the feed", usual, 0, 2*h + 30*m, 0, []string{"1h54m50s filtered 1", "3h54m50s filtered 1"}},
		{"a reset during a pass", usual, 0, pass(2) + 5*s, 0, []string{"1h54m50s filtered 1"}},
		{"no reading", usual, 0, 0, pass(1) - 5*s, []string{"3h54m50s filtered 1"}},
	} {
		synctest.Test(t, func(t *testing.T) {
			var recs soaktest.Recorder[soak.Record]
			begin := time.Now()
			var mu sync.Mutex
			count := func(at func(event) (time.Duration, bool)) (n int) {
				mu.Lock()
				defer mu.Unlock()
				for _, e := range c.events {
					if d, ok := at(e); ok && time.Since(begin) >= d {
						n++
					}
				}
				return n
			}
			past := func(d time.Duration) bool { return d != 0 && time.Since(begin) >= d }
			o := CheckOptions{
				Record: recs.Record, Skip: []string{"auth", "sign-ins", "docs", "console-read", "secret-scan"},
				Viewer: &Client{Base: "http://x", HTTP: &http.Client{Transport: csTrip(func(*http.Request) (int, string) {
					start, delivered := 1.5, count(func(e event) (time.Duration, bool) { return e.at + e.delivers, e.delivers != -1 })
					if past(c.start) {
						start, delivered = 2.5, delivered-2
					}
					if past(c.blind) && !past(c.blind+m) {
						return 503, ""
					}
					return 200, csSeries(start, 0, float64(delivered))
				})}},
				FileFed: func() uint64 {
					return uint64(count(func(e event) (time.Duration, bool) { return e.at, !e.foreign }))
				},
				FeedResets: func() uint64 {
					if past(c.reset) {
						return 1
					}
					return 0
				},
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*h+50*m)
			defer cancel()
			require.ErrorIs(t, NewChecks(o).Run(ctx), context.DeadlineExceeded)
			list := recs.All()
			got := make([]string, 0, len(list))
			for _, r := range list {
				e := r.Event
				require.Equal(t, []any{"webhook-file", soak.EventKind("check"), "filtered"}, []any{e.Row, e.Kind, e.Expect})
				got = append(got, e.At.Sub(begin).String()+" "+e.Got+" "+strconv.Itoa(int(e.Value)))
			}
			require.Equal(t, c.want, got, c.name)
		})
	}

	// Above speed 1 the time between two passes has no event of its own.
	a := checkFiled{ok: true, delivered: 5, fed: 5}
	got, _ := checkFiltered([2]checkFiled{a, a}, [2]checkFiled{a, a}, 1)
	require.Equal(t, "unfiltered", got)
	got, _ = checkFiltered([2]checkFiled{a, a}, [2]checkFiled{a, a}, 240)
	require.Equal(t, "filtered", got)
}

// TestFileTarget: the series that the filter's check reads is that of the
// target with the filter.
func TestFileTarget(t *testing.T) {
	list := (&Checks{o: CheckOptions{Viewer: &Client{Base: "http://x", HTTP: &http.Client{Transport: csTrip(func(*http.Request) (int, string) { return 200, csSeries(1, 2, 3) })}}}})
	series, got := list.metrics(context.Background())
	require.Equal(t, "200", got)
	require.Equal(t, []float64{1, 2, 3}, []float64{series[checkSeriesStart], series[checkSeriesSignIns], series[checkSeriesFiled]})
	list.o.Viewer.HTTP.Transport = csTrip(func(*http.Request) (int, string) { return 200, "nothing" })
	series, got = list.metrics(context.Background())
	require.Equal(t, "parse", got)
	require.Empty(t, series)
}
