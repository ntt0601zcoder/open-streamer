package soak_test

import (
	"slices"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// allStreamsPlan is a plan with every stream that ossoak init writes, in which
// every row is active. The test owns its slices.
func allStreamsPlan() soak.Plan {
	p := soak.ForTestPlan
	p.Streams = slices.Clone(p.Streams)
	return p
}

// laddersPlan and protocolsPlan are the plans of the two runs of D26.
func laddersPlan() soak.Plan { return without(allStreamsPlan(), laddersWithout()...) }

func protocolsPlan() soak.Plan {
	p := without(allStreamsPlan(), append(protocolsWithout(), "abr-nv")...)
	p.NVENC = false
	return p
}

// laddersWithout and protocolsWithout are the streams that ossoak init is
// told to leave out of each run. The second runs without NVENC, and so
// without abr-nv.
func laddersWithout() []string {
	return []string{"s-rtmps", "s-rtsp", "s-hls", "s-srtc", "s-udp", "s-rtp", "s-httpts", "s-fo", "abr-churn", "abr-loop", "s-tpl", "s-churn"}
}

func protocolsWithout() []string { return []string{"s-srtl", "abr-sw", "s-av1"} }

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
