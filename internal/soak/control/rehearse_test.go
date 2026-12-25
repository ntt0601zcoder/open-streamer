package control

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestRehearseRunsEveryRowOnce(t *testing.T) {
	// Written out, not computed: the rows of a rehearsal with every stream.
	want := []string{
		"failover", "flap", "storm",
		"edit-outputs", "edit-live", "edit-timeout", "edit-meta", "edit-rebuild", "template-rebuild",
		"config-put", "reload", "asset-refresh", "stream-churn", "runtime-churn", "session-kick",
		"restart-stream", "sign-in", "sign-in-revoke", "player-limit", "listener-move", "log-level", "cli-token",
		"churn-players", "conform-long", "decode-probe", "docs", "console-read",
		"snapshot", "secret-scan",
	}
	slots := RehearseTimeline(cbPlan(), 240, nil)
	require.Len(t, slots, len(want))
	for i, slot := range slots {
		require.Equal(t, want[i], slot.Row)
		require.Equal(t, time.Duration(i)*125*time.Millisecond, slot.At, slot.Row)
		row, ok := soak.RowByID(slot.Row)
		require.True(t, ok, slot.Row)
		require.Contains(t, []soak.RowKind{soak.RowSchedule, soak.RowMeasure}, row.Kind)
	}
	// Every schedule row with a cadence is rehearsed, but the browser's tab.
	for _, row := range soak.Rows() {
		if row.Kind == soak.RowSchedule && row.Every > 0 && row.ID != "console-tab" {
			require.Contains(t, want, row.ID)
		}
	}

	// A skipped row and one whose stream the plan lacks leave no hole.
	plan := cbPlan()
	plan.Streams = slices.DeleteFunc(plan.Streams, func(name string) bool { return name == "s-fo" })
	slots = RehearseTimeline(plan, 0, []string{"storm", "docs"})
	rows := make([]string, len(slots))
	for i, slot := range slots {
		rows[i] = slot.Row
		require.Equal(t, time.Duration(i)*30*time.Second, slot.At)
	}
	require.Equal(t, slices.DeleteFunc(slices.Clone(want), func(id string) bool {
		return slices.Contains([]string{"failover", "flap", "storm", "docs"}, id)
	}), rows)

	// With Rehearse, each row of the scheduler runs once at its slot, before
	// its cadence.
	w := cbNewWorld(t)
	o := w.options(240)
	o.Rehearse = true
	s := w.start(o)
	w.advance(s, 10*time.Minute, nil) // the rows of one stream take their windows in turn
	slots = RehearseTimeline(cbPlan(), 240, nil)
	seen := 0
	for _, slot := range slots {
		if _, mine := schedRuns[slot.Row]; !mine {
			continue
		}
		seen++
		ops := w.events("op", slot.Row)
		require.GreaterOrEqual(t, len(ops), 2, slot.Row)
		require.Equal(t, cbT0.Add(slot.At), ops[0].At, "%s starts at its slot", slot.Row)
		if len(ops) > 2 {
			require.False(t, ops[2].At.Before(ops[1].At), "%s: one operation, then the next", slot.Row)
			require.True(t, ops[2].At.After(ops[0].At), slot.Row)
		}
	}
	require.Equal(t, 22, seen)
	require.Zero(t, w.overlaps())
	for _, e := range w.events("edit", "") {
		require.Equal(t, e.Expect, e.Got, e.Row)
	}
	require.Len(t, w.called("burst"), len(w.events("planned", "storm")))
}
