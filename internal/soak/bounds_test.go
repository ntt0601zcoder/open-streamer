package soak_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func mustBound(id string) soak.Bound {
	b, ok := soak.BoundByID(id)
	if !ok {
		panic("no bound " + id)
	}
	return b
}

func TestBoundsGrade(t *testing.T) {
	for _, tc := range []struct {
		id   string
		v    float64
		want soak.Severity
	}{
		{"stall", 19.9, soak.SeverityNone},
		{"stall", 20, soak.S2},
		{"stall", 120, soak.S1},
		{"conform", 5, soak.S2},
		{"conform-persist", 2, soak.SeverityNone},
		{"conform-persist", 3, soak.S1},
		{"disk-free", 41, soak.SeverityNone},
		{"disk-free", 40, soak.S2},
		{"disk-free", 20, soak.S1},
		{"secret", 1, soak.S1},
		{"tool-rss", 600, soak.S2},
		{"heartbeat-sparse", 324, soak.SeverityNone},
		{"heartbeat-sparse", 323, soak.S2},
		{"heartbeat-sparse", 0, soak.S2}, // it has no S1
		{"children-extra", 1, soak.S2},
		{"children-extra", 3, soak.S1},
		{"stream-restart", 1, soak.S2},
		{"stream-restart", 3, soak.S1},
		{"state-other", 15.9, soak.SeverityNone},
		{"state-other", 16, soak.S2},
		{"player-reconnects", 1, soak.S2},
		{"player-lost", 1, soak.S2},
		{"output-resyncs", 1, soak.S2},
		{"rung-gaps", 1, soak.S2},
		{"av-offset", 44.9, soak.SeverityNone},
		{"av-offset", 45, soak.S2},
		{"av-offset", 125, soak.S1},
		{"av-offset-relay", 439.9, soak.SeverityNone},
		{"av-offset-relay", 440, soak.S2},
		{"av-offset-relay", 4000, soak.S2}, // it has no S1
		{"av-offset-push", 799, soak.SeverityNone},
		{"av-offset-push", 800, soak.S2},
	} {
		require.Equal(t, tc.want, mustBound(tc.id).Grade(tc.v), "%s at %v", tc.id, tc.v)
	}
	require.Equal(t, 4.0, mustBound("trend-days").S1)
	require.True(t, mustBound("heartbeat-sparse").Below)
	for id, s2 := range map[string]float64{"av-creep": 20, "av-marks": 1, "av-silent": 24} {
		b := mustBound(id)
		require.Equal(t, s2, b.S2, id)
		require.Zero(t, b.S1, id)
		require.False(t, b.Review, id)
	}
	_, ok := soak.BoundByID("no-such-bound")
	require.False(t, ok)
}

// TestRunConstants writes out the constants of a run, which BoundsHash does
// not cover: a change of one is a change of this test too.
func TestRunConstants(t *testing.T) {
	for name, c := range map[string][2]time.Duration{
		"ClockLength": {soak.ClockLength, 168 * time.Hour},
		"MinUptime":   {soak.MinUptime, 96 * time.Hour},
		"WarmUp":      {soak.WarmUp, 6 * time.Hour},
		"Baseline":    {soak.Baseline, 6 * time.Hour},
		"SampleEvery": {soak.SampleEvery, 10 * time.Second},
		"GapPause":    {soak.GapPause, time.Minute},
		"SuspendSkew": {soak.SuspendSkew, 30 * time.Second},
		"WrapRun":     {soak.WrapRun, 27 * time.Hour},
		"ChildRun":    {soak.ChildRun, 96 * time.Hour},
		"GapEdge":     {soak.GapEdge, 30 * time.Second},
	} {
		require.Equal(t, c[1], c[0], name)
	}
	require.Equal(t, 900_000, soak.JumpTicks)
	require.Equal(t, 6, soak.ShortVODSeconds)
	require.Equal(t, 5_368_709_120, soak.MemBudget)
	require.Equal(t, 324, soak.SparseBeats)
}

func TestBoundsTable(t *testing.T) {
	bounds := soak.Bounds()
	require.Len(t, bounds, 81)
	var review, below []string
	for i, b := range bounds {
		require.Regexp(t, `^[a-z0-9]+(-[a-z0-9]+)*$`, b.ID)
		require.NotEmpty(t, b.Unit, b.ID)
		require.True(t, b.S2 > 0 || b.S1 > 0, b.ID)
		if i > 0 {
			require.Less(t, bounds[i-1].ID, b.ID)
		}
		if b.S2 > 0 && b.S1 > 0 {
			require.Equal(t, b.Below, b.S1 < b.S2, b.ID)
		}
		if b.Review {
			review = append(review, b.ID)
		}
		if b.Below {
			below = append(below, b.ID)
		}
	}
	require.Equal(t, []string{
		"heartbeat-sparse", "output-resyncs", "paused-hours", "pauses", "player-lost", "player-reconnects",
		"rung-gaps", "starved-hours", "tool-restarts", "tool-rss",
	}, review)
	require.Equal(t, []string{"disk-free", "heartbeat-sparse"}, below)
}

func TestPlannedExcused(t *testing.T) {
	require.Equal(t, []string{
		"children-extra", "console-down", "drift-breaks", "metric-mismatch", "output-resyncs", "packager-errors",
		"player-lost", "player-reconnects", "rung-gaps", "sample-blind", "session-mismatch", "stall", "stream-down",
		"stream-restart", "thumbnail-age", "transcoder-exit",
	}, soak.PlannedExcused())
	for _, id := range soak.PlannedExcused() {
		mustBound(id)
	}
}

func TestRecoveryExcused(t *testing.T) {
	want := []string{
		"api-down", "server-restart", "stall", "stream-down", "recovery", "switch", "failback", "transcoder-exit",
		"session-mismatch", "metric-mismatch", "webhook-missing", "webhook-dropped", "packager-errors", "row-silent",
		"window-error", "console-down", "edit-outcome", "scan-blind", "sample-blind", "children-extra",
		"stream-restart", "player-reconnects", "player-lost", "output-resyncs", "rung-gaps",
	}
	slices.Sort(want)
	require.Len(t, want, 25)
	require.Equal(t, want, soak.RecoveryExcused())
	for _, id := range want {
		mustBound(id)
	}
	less := func(ids ...string) []string {
		return slices.DeleteFunc(slices.Clone(want), func(id string) bool { return slices.Contains(ids, id) })
	}
	require.Len(t, soak.PauseExcused(false), 24)
	require.Equal(t, less("server-restart"), soak.PauseExcused(false))
	require.Len(t, soak.PauseExcused(true), 22)
	require.Equal(t, less("server-restart", "transcoder-exit", "stream-restart"), soak.PauseExcused(true))
}

func TestBoundsHashChanges(t *testing.T) {
	require.Regexp(t, `^[0-9a-f]{64}$`, soak.BoundsHash())
	require.Equal(t, soak.BoundsHash(), soak.BoundsHash())
	lists := func() [][]string {
		return [][]string{soak.PlannedExcused(), soak.RecoveryExcused(), soak.PauseExcused(false), soak.PauseExcused(true)}
	}
	require.Equal(t, soak.BoundsHash(), soak.ForTestBoundsHash(soak.Bounds(), lists()...))
	changed := soak.Bounds()
	changed[3].S2++
	require.NotEqual(t, soak.BoundsHash(), soak.ForTestBoundsHash(changed, lists()...))
	for i := range lists() {
		less := lists()
		less[i] = less[i][1:]
		require.NotEqual(t, soak.BoundsHash(), soak.ForTestBoundsHash(soak.Bounds(), less...))
	}
}
