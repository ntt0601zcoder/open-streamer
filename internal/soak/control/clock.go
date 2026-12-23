package control

import (
	"context"
	"time"
)

// Clock is the time that the scheduler, the matcher and the gate live by:
// RealClock, or a fake one in tests.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
	// Sleep returns nil after d, or ctx's error when ctx ends first.
	Sleep(ctx context.Context, d time.Duration) error
}

// Timer fires once, on C. Stop reports whether it came before that.
type Timer interface {
	C() <-chan time.Time
	Stop() bool
}

// RealClock is the clock of the host.
func RealClock() Clock { return realClock{} }

type realClock struct{}

// Now is time.Now.
func (realClock) Now() time.Time { return time.Now() }

// NewTimer is time.NewTimer.
func (realClock) NewTimer(d time.Duration) Timer { return realTimer{time.NewTimer(d)} }

// Sleep waits on a timer.
func (c realClock) Sleep(ctx context.Context, d time.Duration) error {
	return sleepOn(ctx, c.NewTimer(d))
}

// sleepOn waits for t, or for the end of ctx.
func sleepOn(ctx context.Context, t Timer) error {
	defer t.Stop()
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C():
		return nil
	}
}

type realTimer struct{ t *time.Timer }

// C is the channel of the timer.
func (t realTimer) C() <-chan time.Time { return t.t.C }

// Stop stops the timer.
func (t realTimer) Stop() bool { return t.t.Stop() }
