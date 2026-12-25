package soak_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestTouched(t *testing.T) {
	day := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	at := func(h, m, s int) time.Time {
		return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(s)*time.Second)
	}
	withoutLadder := plan
	withoutLadder.Streams = slices.DeleteFunc(slices.Clone(plan.Streams), func(s string) bool { return s == "abr-sw" })

	for _, c := range []struct {
		name     string
		plan     soak.Plan
		from, to time.Time
		speed    float64
		streams  []string
		every    bool
	}{
		{"edit-live", plan, at(12, 27, 25), at(12, 27, 40), 1, []string{"abr-sw", "s-vod"}, false},
		{"storm", plan, at(3, 46, 25), at(3, 46, 40), 1, nil, true},
		{"flap, where no storm is", plan, at(4, 46, 25), at(4, 46, 40), 1, []string{"s-fo", "s-vod"}, false},
		{"runtime-churn", plan, at(12, 0, 25), at(12, 0, 40), 1, nil, false},
		{"config-put", plan, at(12, 1, 25), at(12, 1, 40), 1, nil, false},
		{"failover, of an even hour", plan, at(12, 15, 25), at(12, 17, 25), 1, []string{"s-fo", "s-vod"}, false},
		{"no failover in an odd hour", plan, at(13, 15, 25), at(13, 17, 25), 1, nil, false},
		{"asset-refresh, of an odd hour", plan, at(13, 7, 25), at(13, 7, 40), 1, []string{"abr-nv"}, false},
		{"the start is in the span", plan, at(12, 27, 30), at(12, 27, 31), 1, []string{"abr-sw", "s-vod"}, false},
		{"the end is not", plan, at(12, 27, 25), at(12, 27, 30), 1, nil, false},
		{"two operations, each stream once", plan, at(12, 13, 0), at(12, 28, 0), 1, []string{"abr-sw", "s-fo", "s-srtl", "s-vod"}, false},
		{"edit-outputs at speed 60, 13.5 s in", plan, at(0, 0, 13), at(0, 0, 14), 60, []string{"s-srtl"}, false},
		{"a speed of 0 is 1", plan, at(12, 27, 25), at(12, 27, 40), 0, []string{"abr-sw", "s-vod"}, false},
		{"edit-live is not active without abr-sw", withoutLadder, at(12, 27, 25), at(12, 27, 40), 1, nil, false},
		{"storm is always active", withoutLadder, at(3, 46, 25), at(3, 46, 40), 1, nil, true},
		{"before 1970", plan, time.Date(1969, 12, 31, 12, 27, 25, 0, time.UTC), time.Date(1969, 12, 31, 12, 27, 40, 0, time.UTC), 1, []string{"abr-sw", "s-vod"}, false},
	} {
		streams, every := soak.Touched(c.plan, c.from, c.to, c.speed)
		require.ElementsMatch(t, c.streams, streams, c.name)
		require.True(t, slices.IsSorted(streams), c.name)
		require.Equal(t, c.every, every, c.name)
	}
}
