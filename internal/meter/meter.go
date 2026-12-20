// Package meter counts what flows on the media path and turns the counts
// into rates.
//
// A Counter is a pair of lock-free totals (bytes and units), cheap enough
// for a writer that must never block. An EWMA is the smoothed rate of a
// monotonic total, fed by one sampler (about once a second) and read by
// anyone: each sample's instant rate, (total − last total) / (now − last
// time), moves the estimate by 1 − exp(−dt/Tau) of the way towards it. The
// second sample seeds the estimate with its instant rate; before it there is
// none. A total below the last one is a new counter (a reader reopened, a
// generation rebuilt): the estimate restarts from that sample.
//
// The package starts no goroutines and logs nothing.
package meter

import (
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// Tau is the time constant of every EWMA: a step change of the rate is
// 63 % reflected after Tau.
const Tau = 5 * time.Second

// Counter is a pair of totals: bytes and units (frames). The zero value is
// ready; it is safe from any goroutine.
type Counter struct {
	bytes, units atomic.Uint64
}

// Add counts one unit of bytes bytes; a negative size counts the unit
// alone.
func (c *Counter) Add(bytes int) {
	if bytes > 0 {
		c.bytes.Add(uint64(bytes))
	}
	c.units.Add(1)
}

// Totals returns the bytes and units counted so far. The two are read one
// after the other, not as one snapshot.
func (c *Counter) Totals() (bytes, units uint64) {
	return c.bytes.Load(), c.units.Load()
}

// EWMA is the exponentially weighted moving average of the rate of a
// monotonic total. The zero value is ready; it is safe from any goroutine.
type EWMA struct {
	mu    sync.Mutex
	have  bool      // a sample was taken
	last  time.Time // the last sample's time
	total float64   // the last sample's total
	rate  float64
	ok    bool // rate is set: two samples since the last restart
}

// Sample feeds the total at now. A now not after the last sample's is
// ignored. A total below the last one restarts the estimate: this sample is
// the first of a new counter.
func (e *EWMA) Sample(now time.Time, total float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.have || total < e.total {
		e.have, e.ok = true, false
		e.last, e.total, e.rate = now, total, 0
		return
	}
	dt := now.Sub(e.last)
	if dt <= 0 {
		return
	}
	inst := (total - e.total) / dt.Seconds()
	if e.ok {
		e.rate += (1 - math.Exp(-float64(dt)/float64(Tau))) * (inst - e.rate)
	} else {
		e.rate, e.ok = inst, true
	}
	e.last, e.total = now, total
}

// Rate returns the estimate in units of the total per second; ok is false
// before the second sample of the current counter.
func (e *EWMA) Rate() (perSec float64, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.rate, e.ok
}
