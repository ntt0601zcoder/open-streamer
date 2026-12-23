package soak

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDayCount(t *testing.T) {
	var d dayCount
	require.Equal(t, 1.0, d.add(time.Hour, 1, false))
	require.Equal(t, 2.0, d.add(10*time.Hour, 1, false))
	require.Equal(t, 2.0, d.add(11*time.Hour, 5, true), "an excused rise is kept apart")
	require.Equal(t, 3.0, d.add(24*time.Hour, 1, false))
	require.Equal(t, 5.0, d.Excused)
	require.Equal(t, 3.0, d.Total)
	require.Equal(t, 2.0, d.sum(25*time.Hour), "24 h later the first is out")

	b, err := json.Marshal(&d)
	require.NoError(t, err)
	var back dayCount
	require.NoError(t, json.Unmarshal(b, &back))
	require.Equal(t, d, back)

	d.clockStart()
	require.Zero(t, d)
	require.Equal(t, 1.0, d.add(26*time.Hour, 1, false))
	require.Equal(t, 1.0, d.add(51*time.Hour, 1, false), "two rises 25 h apart never sum to 2")
	require.Equal(t, 2.0, d.Total)
}

func TestCountedBlock(t *testing.T) {
	block := func(counted time.Duration, started bool) [4]int {
		c := Clock{Counted: counted}
		if started {
			c.Start = t0
		}
		hour, day := countedBlock(c)
		hours, last := countedBlocks(c)
		return [4]int{hour, day, hours, last}
	}
	const h, m = time.Hour, time.Minute
	for _, tc := range []struct {
		counted time.Duration
		want    [4]int // hour and day of a record; hours and last day of a report
	}{
		{0, [4]int{0, 1, 1, 1}},
		{4 * m, [4]int{0, 1, 1, 1}},
		{59 * m, [4]int{0, 1, 1, 1}},
		{60 * m, [4]int{1, 1, 1, 1}},
		{5*h + 9*m, [4]int{5, 1, 5, 1}},
		{5*h + 10*m, [4]int{5, 1, 6, 1}},
		{24 * h, [4]int{24, 2, 24, 1}},
		{49 * h, [4]int{49, 3, 49, 2}},
		{50 * h, [4]int{50, 3, 50, 3}},
	} {
		require.Equal(t, tc.want, block(tc.counted, true), "%s", tc.counted)
		before := tc.want
		before[1], before[3] = 0, 0
		require.Equal(t, before, block(tc.counted, false), "%s before the clock-start", tc.counted)
	}
}

func TestHeartbeatTime(t *testing.T) {
	require.Equal(t, 3*time.Hour, heartbeatTime(Clock{Counted: 2 * time.Hour, Starved: time.Hour, Paused: 9 * time.Hour}))
}

func TestNewMachines(t *testing.T) {
	names := map[string]bool{}
	for _, m := range newMachines(plan) {
		require.NotEmpty(t, m.name())
		require.False(t, names[m.name()], "two machines are named %s", m.name())
		names[m.name()] = true
	}
}
