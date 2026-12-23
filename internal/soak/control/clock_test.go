package control

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRealClock(t *testing.T) {
	c := RealClock()
	require.WithinDuration(t, time.Now(), c.Now(), time.Minute)
	begin := time.Now()
	require.NoError(t, c.Sleep(context.Background(), 20*time.Millisecond))
	require.GreaterOrEqual(t, time.Since(begin), 20*time.Millisecond)

	timer := c.NewTimer(time.Millisecond)
	<-timer.C()
	timer = c.NewTimer(time.Hour)
	require.True(t, timer.Stop())
	require.False(t, timer.Stop())

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, c.Sleep(ctx, time.Hour), context.DeadlineExceeded)
	require.ErrorIs(t, c.Sleep(ctx, 0), context.DeadlineExceeded, "a context that has ended comes first")
}
