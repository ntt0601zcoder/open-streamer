package soak_test

import (
	"slices"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
)

// allStreamsPlan is a plan with every stream that ossoak init writes, whose
// slices the test owns.
func allStreamsPlan() soak.Plan {
	p := soak.ForTestPlan
	p.Streams = slices.Clone(p.Streams)
	return p
}

// casesPlan is allStreamsPlan and the two streams of the cases added on
// 2026-12-23 (D27), which ossoak init writes from the follow-up of lane 6
// on: the plan in which every row is active.
func casesPlan() soak.Plan {
	p := allStreamsPlan()
	p.Streams = append(p.Streams, "abr-loop", "s-av1")
	return p
}

// without is p less some streams.
func without(p soak.Plan, streams ...string) soak.Plan {
	p.Streams = slices.DeleteFunc(slices.Clone(p.Streams), func(s string) bool { return slices.Contains(streams, s) })
	return p
}

// mustRow is the row with an ID, which must exist.
func mustRow(id string) soak.Row {
	r, ok := soak.RowByID(id)
	if !ok {
		panic("no row " + id)
	}
	return r
}

// idsOf are the rows of players, in their order.
func idsOf(players []soak.PlayerSpec) []string {
	out := make([]string, 0, len(players))
	for _, p := range players {
		out = append(out, p.Row)
	}
	return out
}

// starts are the times in [from, to) at which a line of the timetable
// starts.
func starts(c soak.Cadence, from, to time.Time) []time.Time {
	var out []time.Time
	at := from.Add(-c.Offset).Truncate(c.Every).Add(c.Offset)
	for ; at.Before(to); at = at.Add(c.Every) {
		if !at.Before(from) {
			out = append(out, at)
		}
	}
	return out
}
