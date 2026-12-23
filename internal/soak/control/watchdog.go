package control

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

// ErrWatchdog ends a run that wrote no heartbeat for six sample periods: the
// tool itself hangs, since a heartbeat is written whatever the server does.
var ErrWatchdog = errors.New("soak: no heartbeat for 6 sample periods")

// watchdogMisses is how many heartbeats in a row are missing when the run
// ends.
const watchdogMisses = 6

// Watchdog ends a run whose heartbeat has stopped. It takes no lock, so
// nothing that hangs can hold it up.
type Watchdog struct {
	clock Clock
	every time.Duration
	beats atomic.Uint64
}

// NewWatchdog returns a watchdog of a heartbeat that comes every `every`.
func NewWatchdog(clock Clock, every time.Duration) *Watchdog {
	return &Watchdog{clock: clock, every: every}
}

// Beat says that a heartbeat was written.
func (w *Watchdog) Beat() { w.beats.Add(1) }

// Run looks once a sample period whether a heartbeat came since it looked
// last, and returns ErrWatchdog when six looks in a row found none. It
// returns ctx's error when ctx ends first.
//
// It counts its looks and not the time, so a process that was stopped, or a
// host that slept, for longer than six periods is not taken for a hang.
func (w *Watchdog) Run(ctx context.Context) error {
	seen, missed := w.beats.Load(), 0
	for {
		if err := w.clock.Sleep(ctx, w.every); err != nil {
			return err
		}
		if n := w.beats.Load(); n != seen {
			seen, missed = n, 0
			continue
		}
		if missed++; missed == watchdogMisses {
			return ErrWatchdog
		}
	}
}
