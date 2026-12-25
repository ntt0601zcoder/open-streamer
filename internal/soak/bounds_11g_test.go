package soak_test

import (
	"testing"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// boundCases11g are the cases of the bounds that Task 11g files.
func boundCases11g() []boundCase {
	const mib = 1 << 20
	server := func(add func(s *soak.Sample, n float64)) func(*soak.Sample, float64, float64) {
		return func(s *soak.Sample, n, _ float64) { add(s, n) }
	}
	return []boundCase{
		{Bound: "rss-growth", Run: jgStepCase(128, 127, server(func(s *soak.Sample, n float64) { s.Server.RSS += uint64(n * mib) }))},
		{Bound: "rss-growth", Case: "swap", Run: jgStepCase(128, 127, server(func(s *soak.Sample, n float64) { s.Server.Swap += uint64(n * mib) }))},
		{Bound: "heap-growth", Run: jgStepCase(64, 63, server(func(s *soak.Sample, n float64) { s.Metrics["go_memstats_heap_inuse_bytes"] += n * mib }))},
		{Bound: "goroutine-growth", Run: jgStepCase(200, 199, server(func(s *soak.Sample, n float64) { s.Metrics["go_goroutines"] += n }))},
		{Bound: "fd-growth", Run: jgStepCase(50, 49, server(func(s *soak.Sample, n float64) { s.Metrics["process_open_fds"] += n }))},
		{Bound: "thread-growth", Run: jgStepCase(20, 19, server(func(s *soak.Sample, n float64) { s.Server.Threads += int(n) }))},
		{Bound: "cpu-growth", Run: jgStepCase(25.1, 24.9, func(s *soak.Sample, n, since float64) { s.Server.CPU += n / 100 * since })},
		{Bound: "child-rss-growth", Run: jgStepCase(64, 63, server(func(s *soak.Sample, n float64) { s.Children[0].RSS += uint64(n * mib) }))},
		{Bound: "child-cpu-growth", Run: jgStepCase(25.1, 24.9, func(s *soak.Sample, n, since float64) { s.Children[0].CPU += n / 100 * since })},
		{Bound: "child-thread-growth", Run: jgStepCase(20, 19, server(func(s *soak.Sample, n float64) { s.Children[0].Threads += int(n) }))},
		{Bound: "hub-subscriber-growth", Run: jgStepCase(20, 19, server(func(s *soak.Sample, n float64) {
			for _, stream := range []string{"s-vod", "s-fo"} { // half on each: the bound is on the sum
				s.Metrics[soak.SeriesKey("openstreamer_hub_subscribers", map[string]string{"stream": stream, "name": stream})] += n / 2
			}
		}))},
		{Bound: "series-growth", Run: jgStepCase(90, 89, server(func(s *soak.Sample, n float64) { s.Series += int(n) }))}, // of 900
		{Bound: "cpu", Run: func(t *testing.T, under bool) []soak.Finding {
			cores := 3.01
			if under {
				cores = 2.99
			}
			return jgRun(t, 62*time.Minute, func(_ time.Duration, s *soak.Sample) {
				s.Server.CPU = cores * s.At.Sub(start).Seconds()
				s.Children = nil
			})
		}},
		{Bound: "trend-days", Run: func(t *testing.T, under bool) []soak.Finding {
			days := 4
			if under {
				days = 3
			}
			// A quarter of rss-growth's S2 for each day after the first, whose
			// whole hours begin 19 min after t0. The fifth has 12 of them.
			return jgRun(t, 109*time.Hour, func(up time.Duration, s *soak.Sample) {
				s.Server.RSS += uint64(min(int((up-19*time.Minute)/(24*time.Hour)), days)) * 32 * mib
			})
		}},
	}
}

// jgStepCase is the case of a growth bound: add makes a series n larger from
// the second day of a life on, since being the seconds of that, and the life
// ends when it is long enough to be judged.
func jgStepCase(reach, under float64, add func(s *soak.Sample, n, since float64)) func(*testing.T, bool) []soak.Finding {
	return func(t *testing.T, isUnder bool) []soak.Finding {
		n := reach
		if isUnder {
			n = under
		}
		return jgRun(t, 38*time.Hour, func(up time.Duration, s *soak.Sample) {
			if since := up - 24*time.Hour; since > 0 {
				add(s, n, since.Seconds())
			}
		})
	}
}

// jgRun are the findings of a judge that read the heartbeats of a time d.
func jgRun(t *testing.T, d time.Duration, edit func(up time.Duration, s *soak.Sample)) []soak.Finding {
	t.Helper()
	j := soak.NewJudge(plan)
	feedStart(j, t0)
	soak.ForTestJgBeats(t0, d, edit, func(r soak.Record) { feedRecords(j, r) })
	return j.Findings()
}
