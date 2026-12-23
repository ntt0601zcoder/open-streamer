package meter

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var t0 = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func TestEWMAFirstSampleNoRate(t *testing.T) {
	var e EWMA
	_, ok := e.Rate()
	assert.False(t, ok, "no sample")
	e.Sample(t0, 500)
	_, ok = e.Rate()
	assert.False(t, ok, "one sample")
}

func TestEWMASecondSampleIsInstant(t *testing.T) {
	var e EWMA
	e.Sample(t0, 0)
	e.Sample(t0.Add(time.Second), 1000)
	r, ok := e.Rate()
	require.True(t, ok)
	assert.InDelta(t, 1000, r, 1e-9)
}

func TestEWMASmooths(t *testing.T) {
	var e EWMA
	e.Sample(t0, 0)
	e.Sample(t0.Add(time.Second), 1000)
	e.Sample(t0.Add(2*time.Second), 1000)
	r, ok := e.Rate()
	require.True(t, ok)
	assert.InDelta(t, 1000*math.Exp(-1.0/5), r, 1e-9)

	// A gap of half a second weighs less than a whole one.
	e.Sample(t0.Add(2500*time.Millisecond), 1500)
	r2, ok := e.Rate()
	require.True(t, ok)
	inst := 1000.0
	assert.InDelta(t, r+(1-math.Exp(-0.5/5))*(inst-r), r2, 1e-9)
}

func TestEWMARestartsOnDrop(t *testing.T) {
	var e EWMA
	e.Sample(t0, 100)
	e.Sample(t0.Add(time.Second), 600)
	_, ok := e.Rate()
	require.True(t, ok)

	e.Sample(t0.Add(2*time.Second), 50) // a new counter: the estimate restarts
	_, ok = e.Rate()
	assert.False(t, ok, "a drop restarts the estimate")

	e.Sample(t0.Add(3*time.Second), 250)
	r, ok := e.Rate()
	require.True(t, ok)
	assert.InDelta(t, 200, r, 1e-9, "seeded again from the new counter")
}

func TestEWMAIgnoresNonIncreasingTime(t *testing.T) {
	var e EWMA
	e.Sample(t0, 0)
	e.Sample(t0.Add(time.Second), 1000)
	e.Sample(t0.Add(time.Second), 5000) // the same time: ignored
	r, ok := e.Rate()
	require.True(t, ok)
	assert.InDelta(t, 1000, r, 1e-9)

	e.Sample(t0, 9000) // an earlier time: ignored too
	r, ok = e.Rate()
	require.True(t, ok)
	assert.InDelta(t, 1000, r, 1e-9)

	// The next sample measures from the last accepted one.
	e.Sample(t0.Add(2*time.Second), 2000)
	r, ok = e.Rate()
	require.True(t, ok)
	assert.InDelta(t, 1000, r, 1e-9)
}

func TestEWMAZeroValueOnce(t *testing.T) {
	var e EWMA
	e.Sample(time.Time{}, 0) // a zero time is a time like any other
	e.Sample(time.Time{}.Add(2*time.Second), 10)
	r, ok := e.Rate()
	require.True(t, ok)
	assert.InDelta(t, 5, r, 1e-9)
}

func TestCounterConcurrent(t *testing.T) {
	var c Counter
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 1000 {
				c.Add(10)
			}
		}()
	}
	wg.Wait()
	b, u := c.Totals()
	assert.Equal(t, uint64(80000), b)
	assert.Equal(t, uint64(8000), u)
}

func TestCounterNegativeIgnored(t *testing.T) {
	var c Counter
	c.Add(-5)
	b, u := c.Totals()
	assert.Zero(t, b, "a negative size adds no bytes")
	assert.Equal(t, uint64(1), u, "it is still one unit")
}
