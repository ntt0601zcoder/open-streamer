package hub

import (
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/internal/meter"
)

// trackCount is what one track carried since the hub opened: its bytes and
// frames, plain fields under h.mu, and their rates, fed by Sample.
type trackCount struct {
	bytes, frames uint64
	bits, fps     meter.EWMA
	seeded        bool // Sample has seen it: a newer track is seeded at the previous sample
}

// frameBytes is the payload size of f.
func frameBytes(f media.Frame) int {
	n := 0
	for _, b := range f.Data {
		n += len(b)
	}
	return n
}

// count adds f to its track's totals. Called with h.mu held, from write.
func (h *Hub) count(f media.Frame) {
	c := h.counts[f.Track]
	if c == nil {
		c = &trackCount{}
		h.counts[f.Track] = c
	}
	c.bytes += uint64(frameBytes(f))
	c.frames++
}

// Sample feeds the rates of every track (bits and frames per second) and the
// speed with the totals at now. A track first written since the previous
// Sample is measured from that sample, with totals of zero then. It does
// nothing once the hub is closed. One sampler calls it, about once a second.
func (h *Hub) Sample(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	for _, c := range h.counts {
		if !c.seeded {
			c.seeded = true
			if h.sampled {
				c.bits.Sample(h.sampledAt, 0)
				c.fps.Sample(h.sampledAt, 0)
			}
		}
		c.bits.Sample(now, float64(c.bytes)*8)
		c.fps.Sample(now, float64(c.frames))
	}
	span := 0.0
	if h.started {
		span = float64(h.latest-h.first) / media.ClockRate
	}
	h.speed.Sample(now, span)
	h.sampled, h.sampledAt = true, now
}

// Speed returns the media seconds written per wall second, smoothed: the
// rate of the span from the first DTS written to stream time. ok is false
// before two samples.
func (h *Hub) Speed() (float64, bool) {
	return h.speed.Rate()
}
