package soak

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRollupHourly(t *testing.T) {
	const key = "server/1a2b3c4d/120/rss"
	hour := t0.Truncate(time.Hour)
	at := func(i int) time.Time { return hour.Add(time.Duration(i) * SampleEvery) }
	value := func(i int) float64 { return float64((i*7)%360 + 1) } // 1 to 360, in no order

	r := NewRoller()
	for i := range 360 {
		require.Empty(t, r.Add(key, at(i), value(i)))
		if i == 180 { // in the middle of the hour
			b, err := json.Marshal(r)
			require.NoError(t, err)
			r = NewRoller()
			require.NoError(t, json.Unmarshal(b, r))
		}
	}
	require.Equal(t, []Rollup{{Hour: hour, Key: key, Min: 1, Median: 180.5, Max: 360, N: 360}}, r.Add(key, at(360), 5))

	// An odd number of values, and hours with none between.
	require.Empty(t, r.Add(key, at(361), 9))
	require.Empty(t, r.Add(key, at(362), 7))
	require.Equal(t, []Rollup{{Hour: hour.Add(time.Hour), Key: key, Min: 5, Median: 7, Max: 9, N: 3}}, r.Add(key, at(5*360), 1))
	// The clock was set back: the value belongs to the open hour.
	require.Empty(t, r.Add(key, at(0), 3))
	require.Equal(t, []Rollup{{Hour: hour.Add(5 * time.Hour), Key: key, Min: 1, Median: 2, Max: 3, N: 2}}, r.Add(key, at(6*360), 1))
}

// TestRollupClosesEveryKey: the first value of an hour closes the hour before
// for every key, so that of a process that has ended is neither lost nor
// kept.
func TestRollupClosesEveryKey(t *testing.T) {
	r := NewRoller()
	r.Add("tool/rss", t0, 1)
	r.Add("child/1002/rss", t0, 2)
	r.Add("child/1001/rss", t0, 3)
	closed := r.Add("tool/rss", t0.Add(time.Hour), 4)
	keys := make([]string, 0, len(closed))
	for _, u := range closed {
		keys = append(keys, u.Key)
	}
	require.Equal(t, []string{"child/1001/rss", "child/1002/rss", "tool/rss"}, keys)
	require.Empty(t, r.Add("child/1003/rss", t0.Add(time.Hour), 5))
	require.Len(t, r.Open, 2, "one open hour for each key that has a value in it")

	r = NewRoller()
	require.Empty(t, r.Add("tool/rss", time.Time{}, 1), "a record with no time")
	require.Len(t, r.Add("tool/rss", t0, 1), 1)
}
