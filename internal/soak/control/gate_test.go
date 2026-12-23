package control

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGateAlone(t *testing.T) {
	const m = int64(100 * time.Second)
	g := NewGate()
	require.False(t, g.Closed(), "a new run starts with an open gate")

	// Closed from the pause on, until a heartbeat at or after it is judged.
	g.Pause(m)
	require.True(t, g.Closed())
	g.Judged(true, m-1, false)
	require.True(t, g.Closed(), "the judge is behind the pause")
	g.Judged(true, m, false)
	require.False(t, g.Closed())
	g.Judged(true, m-1, false)
	require.False(t, g.Closed(), "nothing paused since")

	// The recovery window that the pause opens keeps it closed.
	g.Pause(2 * m)
	g.Judged(true, 3*m, true)
	require.True(t, g.Closed())
	g.Judged(true, 3*m, false)
	require.False(t, g.Closed())

	// So does one that no pause opened: a planned restart's.
	g.Judged(true, 4*m, true)
	require.True(t, g.Closed())
	g.Judged(true, 4*m, false)
	require.False(t, g.Closed())

	// A start that wrote resume: the heartbeats of the process before it,
	// whose Mono is far above, open nothing, nor does the mark alone.
	g = NewGate()
	g.Pause(0)
	for _, mono := range []int64{-1, 0, 24 * m, 1 << 62} {
		g.Judged(false, mono, false)
		require.True(t, g.Closed(), mono)
	}
	g.Judged(true, -1, false)
	require.True(t, g.Closed(), "the start mark and no heartbeat yet")
	g.Judged(true, 0, false)
	require.False(t, g.Closed())

	// A second pause before the first was judged asks for the later heartbeat.
	g.Pause(m)
	g.Pause(2 * m)
	g.Pause(0)
	g.Judged(true, m, false)
	require.True(t, g.Closed())
	g.Judged(true, 2*m, false)
	require.False(t, g.Closed())

	require.False(t, (*Gate)(nil).Closed(), "no gate holds nothing")
}
