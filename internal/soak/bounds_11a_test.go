package soak_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// boundCases11a are the cases of the bounds that Task 11a files. Each is
// the smallest scene that reaches its bound, or one step less.
func boundCases11a() []boundCase {
	// less is n, or one step under it.
	less := func(under bool, n, step time.Duration) time.Duration {
		if under {
			return n - step
		}
		return n
	}
	one := func(under bool) float64 {
		if under {
			return 0
		}
		return 1
	}
	scene := func(run func(t *testing.T, s *jaScene, under bool)) func(t *testing.T, under bool) []soak.Finding {
		return func(t *testing.T, under bool) []soak.Finding {
			t.Helper()
			s := newJaScene(t)
			s.run(time.Minute)
			run(t, s, under)
			return s.j.Findings()
		}
	}
	return []boundCase{
		{Bound: "server-restart", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			if !under {
				s.start = 9000
			}
			s.run(time.Minute)
		})},
		{Bound: "api-down", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			s.sample = func(b *soak.Sample) { b.Healthz, b.APIErr = false, "timeout" }
			s.run(less(under, 20*time.Second, soak.SampleEvery))
			s.sample = nil
			s.run(time.Minute)
		})},
		{Bound: "metrics-parse", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			s.sample = func(b *soak.Sample) {
				b.MetricsErr, b.Metrics = "parse", nil
				if under { // another failure of the same reading
					b.MetricsErr = "timeout"
				}
			}
			s.run(soak.SampleEvery)
		})},
		{Bound: "stream-down", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			s.sample = func(b *soak.Sample) { jaStates(b, "no_input", "s-hls") }
			s.run(less(under, 30*time.Second, soak.SampleEvery))
			s.sample = nil
			s.run(time.Minute)
		})},
		{Bound: "stall", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			// A report that stands still is seen at the heartbeat after it.
			s.frozen = func(row string) bool { return row == "out-dash" }
			s.run(less(under, 20*time.Second, soak.SampleEvery))
			s.frozen = nil
			s.run(time.Minute)
		})},
		{Bound: "recovery", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			s.feed(rec(soak.Event{At: s.at, Row: "edit-live", Kind: "planned", Streams: []string{"s-rtmp"}, Window: 30 * time.Second}))
			s.frozen = func(row string) bool { return row == "out-dash" }
			s.run(30*time.Second + less(under, 30*time.Second, soak.SampleEvery))
			s.frozen = nil
			s.run(time.Minute)
		})},
		{Bound: "switch", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			begin := s.failover("failover")
			s.run(20 * time.Second)
			s.active("failover", begin.Add(less(under, 20*time.Second, time.Second)), true)
			s.run(170 * time.Second)
			s.active("failover", s.at, false)
		})},
		{Bound: "failback", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			begin := s.failover("failover")
			s.active("failover", begin.Add(5*time.Second), true)
			s.run(3*time.Minute + 45*time.Second)
			s.active("failover", begin.Add(3*time.Minute+less(under, 45*time.Second, time.Second)), false)
			s.run(time.Minute)
		})},
		{Bound: "transcoder-exit", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			n := one(under)
			s.sample = jaCounters(new(float64), &n)
			s.run(time.Minute)
		})},
		{Bound: "stream-restart", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			n := one(under)
			s.sample = jaCounters(&n, new(float64))
			s.run(time.Minute)
		})},
		{Bound: "restart-recovery", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			s.feed(mark("planned-restart", s.at))
			s.start = 9000
			s.frozen = s.all
			s.run(less(under, 120*time.Second, soak.SampleEvery))
			s.frozen = nil
			s.run(time.Minute)
		})},
		{Bound: "reboot-recovery", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			s.pause("reboot", 5*time.Minute)
			s.frozen = s.all
			s.run(less(under, 300*time.Second, soak.SampleEvery))
			s.frozen = nil
			s.run(time.Minute)
		})},
		{Bound: "tool-restarts", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			for range int(3 - one(!under)) {
				s.pause("resume", 30*time.Second)
				s.run(time.Minute)
			}
		})},
		{Bound: "paused-hours", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			// The pause is from the last heartbeat, 10 s before the gap.
			s.pause("gap", less(under, 24*time.Hour, 20*time.Second))
			s.run(time.Minute)
		})},
		{Bound: "pauses", Run: scene(func(_ *testing.T, s *jaScene, under bool) {
			for range int(10 - one(!under)) {
				s.pause("gap", 2*time.Minute)
				s.run(time.Minute)
			}
		})},
		{Bound: "starved-hours", Run: scene(func(t *testing.T, s *jaScene, under bool) {
			s.players = nil
			s.at = s.at.Add(time.Minute - soak.SampleEvery)
			s.sample = func(b *soak.Sample) { b.Host.CPUBusy = 0.97 }
			want := less(under, 12*time.Hour, time.Minute)
			s.minutes(int(want / time.Minute))
			require.Equal(t, want, s.j.Clock().Starved)
		})},
	}
}

// TestJaBounds: what the tests of the core call its own bounds are those
// that it has cases of.
func TestJaBounds(t *testing.T) {
	cases := boundCases11a()
	bounds := make([]string, 0, len(cases))
	for _, c := range cases {
		bounds = append(bounds, c.Bound)
	}
	slices.Sort(bounds)
	require.Equal(t, slices.Compact(bounds), soak.JaBounds)
}
