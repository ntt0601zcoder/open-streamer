package player

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

const second = 90000

// check33 returns a check of 33-bit times on a clock that a test moves.
func check33() (*TimeCheck, *time.Time) {
	c, now := NewTimeCheck(33), time.Unix(0, 0)
	c.now = func() time.Time { return now }
	return c, &now
}

// Pictures out of order around the wrap are one wrap: the PTS goes back over
// it and forward again.
func TestTimeCheckWrapReordered(t *testing.T) {
	c, _ := check33()
	for _, raw := range []int64{1<<33 - 3*frame, 1<<33 - 1, 2 * frame, 1<<33 - frame, frame, 5 * frame} {
		c.Observe(0, raw, false)
	}
	assert.EqualValues(t, 1, c.Wraps())
	assert.Zero(t, c.Jumps())
	assert.InDelta(t, float64(1<<33-5*frame)/second, c.WrapIn(), 0.001, "a whole period less what passed")
}

// A step of exactly soak.JumpTicks is none; one tick more is one, either way.
func TestTimeCheckJumpLimit(t *testing.T) {
	for step, want := range map[int64]uint64{
		soak.JumpTicks: 0, soak.JumpTicks + 1: 1, -soak.JumpTicks: 0, -soak.JumpTicks - 1: 1,
	} {
		c, _ := check33()
		c.Observe(0, 100*second, false)
		c.Observe(0, 100*second+step, false)
		assert.Equal(t, want, c.Jumps(), "step %d", step)
		c.Observe(0, 101*second+step, false)
		assert.Equal(t, want, c.Jumps(), "time goes on from where it jumped to")
	}
}

// A counter that starts again at 0 far from 2^33 is a jump, though its raw
// value fell by more than half the range.
func TestTimeCheckResetIsNoWrap(t *testing.T) {
	c, _ := check33()
	c.Observe(0, 1<<33-3600*second, false)
	c.Observe(0, 0, false)
	assert.EqualValues(t, 1, c.Jumps())
	assert.Zero(t, c.Wraps())
}

// The tracks of one output report one event; a track that reports a second
// one, or reports late, reports another.
func TestTimeCheckEventsOfTracks(t *testing.T) {
	c, now := check33()
	at := int64(100 * second)
	all := func(raw int64) {
		for track := range 3 {
			c.Observe(track, raw, false)
		}
	}
	all(at)
	all(at + 20*second)
	assert.EqualValues(t, 1, c.Jumps())
	all(at + 40*second)
	assert.EqualValues(t, 2, c.Jumps(), "each track again")
	*now = now.Add(eventSpan)
	c.Observe(1, at+60*second, false)
	assert.EqualValues(t, 3, c.Jumps())
	*now = now.Add(eventSpan)
	c.Observe(2, at+60*second, false)
	assert.EqualValues(t, 4, c.Jumps(), "alone, and later")
}

func TestTimeCheckStart(t *testing.T) {
	c, _ := check33()
	assert.InDelta(t, -1, c.WrapIn(), 0)
	c.Observe(0, 1<<33-5*second, false)
	assert.InDelta(t, 5, c.WrapIn(), 0.001)
	c.Start()
	assert.InDelta(t, -1, c.WrapIn(), 0, "a new session knows nothing yet")
	c.Observe(0, 500*second, false)
	assert.Zero(t, c.Jumps())
	assert.Zero(t, c.Wraps())
}

// A signalled break is no jump, unless it is within 10 s of a wrap: before
// it, on it, or after it. Every track of the output signals it, once each.
func TestTimeCheckBreakNearWrap(t *testing.T) {
	const top = int64(1) << 33
	for name, tc := range map[string]struct {
		before []int64
		want   uint64
	}{
		"far":         {[]int64{100 * second}, 0},
		"near zero":   {[]int64{3 * second}, 0}, // no wrap was seen
		"9 s before":  {[]int64{top - 9*second}, 1},
		"11 s before": {[]int64{top - 11*second}, 0},
		"3 s after":   {[]int64{top - second, 3 * second}, 1},
		"11 s after":  {[]int64{top - second, 5 * second, 11 * second}, 0},
	} {
		c, _ := check33()
		for _, raw := range tc.before {
			c.Observe(0, raw, false)
			c.Observe(1, raw, false)
		}
		c.Observe(0, 1000*second, true)
		c.Observe(1, 1000*second, true)
		c.Observe(1, 1001*second, true) // the sound's own flag, after the PCR's
		assert.Equal(t, tc.want, c.Jumps(), name)
	}
}

// The limit is 10 s of each track's own clock.
func TestTimeCheckRate(t *testing.T) {
	c := NewTimeCheck(32)
	c.rate(0, 48000)
	c.rate(1, 0) // an SDP without a clock keeps 90 kHz
	c.Observe(0, 0, false)
	c.Observe(1, 0, false)
	c.Observe(0, 480000, false)
	assert.Zero(t, c.Jumps())
	c.Observe(1, 480001, false)
	assert.Zero(t, c.Jumps())
	c.Observe(0, 960001, false)
	assert.EqualValues(t, 1, c.Jumps())
	assert.InDelta(t, float64(1<<32-960001)/48000, c.WrapIn(), 0.001)
}

func TestTimeCheckSegments(t *testing.T) {
	c, _ := check33()
	c.segment(0, 1<<40, 48000, 48000, false)
	c.segment(0, 1<<40+48000, 48000, 48000, false)
	c.segment(0, 1<<40+96000+480000, 48000, 48000, false)
	assert.Zero(t, c.Jumps(), "10 s is none")
	c.segment(0, 0, 48000, 48000, false)
	require.EqualValues(t, 1, c.Jumps(), "back")
	c.segment(0, 1<<40, 48000, 48000, true)
	c.forget(0)
	c.segment(0, 5, 48000, 48000, false)
	assert.EqualValues(t, 1, c.Jumps(), "signalled, and forgotten")
}
