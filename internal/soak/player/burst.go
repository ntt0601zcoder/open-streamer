package player

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// burstSpread is the time over which a burst starts its sessions: with a hold
// of some seconds, and the read timeout, it stays within a minute. Tests
// lower it.
var burstSpread = 15 * time.Second

// Burst plays n short sessions of an output, started evenly over 15 s, and
// returns when the last is over: each connects, plays for hold and leaves.
// Each has a ChurnAgent of its own, whatever t.UserAgent holds, and so, over
// HLS and DASH, a session of its own on the server. A session is ok when it
// played for its hold and got media; one that ctx cut short counts as
// failed.
func Burst(ctx context.Context, t Target, n int, hold time.Duration) (ok, failed int) {
	var wg sync.WaitGroup
	var played atomic.Int64
	for i := range n {
		wg.Go(func() {
			sleep(ctx, burstSpread*time.Duration(i)/time.Duration(n))
			if burstOne(ctx, t, hold) {
				played.Add(1)
			}
		})
	}
	wg.Wait()
	return int(played.Load()), n - int(played.Load())
}

// burstOne plays one session of a burst.
func burstOne(ctx context.Context, t Target, hold time.Duration) bool {
	t.UserAgent = ChurnAgent()
	p, err := newPlayer(t)
	if err != nil || ctx.Err() != nil {
		return false
	}
	// The hold runs from the connection on, and a session that finds none
	// ends with its read timeout.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	limit := time.AfterFunc(p.t.ReadTimeout, func() { cancel(errStalled) })
	defer func() { limit.Stop() }()
	p.onConnected = func() {
		limit.Stop()
		limit = time.AfterFunc(hold, func() { cancel(errHeld) })
	}
	err = p.session(ctx, func() {})
	return errors.Is(err, errHeld) && p.c.units.Load() > 0
}
