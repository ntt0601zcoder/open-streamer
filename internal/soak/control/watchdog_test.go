package control

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// csWatch runs a watchdog of a 10 s heartbeat until it returns, and says
// after how long and with what. beat is called with it in a goroutine.
func csWatch(ctx context.Context, beat func(*Watchdog)) (time.Duration, error) {
	begin := time.Now()
	w := NewWatchdog(RealClock(), 10*time.Second)
	go beat(w)
	err := w.Run(ctx)
	return time.Since(begin), err
}

func TestWatchdogTiming(t *testing.T) {
	// No heartbeat at all.
	synctest.Test(t, func(t *testing.T) {
		took, err := csWatch(context.Background(), func(*Watchdog) {})
		require.ErrorIs(t, err, ErrWatchdog)
		require.Equal(t, time.Minute, took)
	})

	// Heartbeats 3 s after each look, five of them missing now and then: only
	// the end of them ends the run, 60 to 70 s after the last.
	synctest.Test(t, func(t *testing.T) {
		var last time.Time
		took, err := csWatch(context.Background(), func(w *Watchdog) {
			time.Sleep(3 * time.Second)
			for i := range 100 {
				w.Beat()
				last = time.Now()
				if i%10 == 9 {
					time.Sleep(50 * time.Second)
				}
				time.Sleep(10 * time.Second)
			}
		})
		require.ErrorIs(t, err, ErrWatchdog)
		require.Greater(t, took, 20*time.Minute)
		synctest.Wait() // the heartbeats have ended
		require.Equal(t, 67*time.Second, time.Since(last))
	})

	// The end of the run is no fault.
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		took, err := csWatch(ctx, func(*Watchdog) {})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 45*time.Second, took)
	})
}

// TestWatchdogStoppedProcess: a clock that jumps, as after a SIGSTOP or a
// sleep of the host, is one look, not six.
func TestWatchdogStoppedProcess(t *testing.T) {
	clock := newFakeClock(caT0)
	w := NewWatchdog(clock, 10*time.Second)
	done := make(chan error, 1)
	go func() { done <- w.Run(context.Background()) }()
	clock.BlockUntil(t, 1)
	clock.Advance(2 * time.Hour)
	clock.BlockUntil(t, 1)
	require.Empty(t, done)
	for range 5 {
		clock.BlockUntil(t, 1)
		clock.Advance(10 * time.Second)
	}
	require.ErrorIs(t, <-done, ErrWatchdog)
}
