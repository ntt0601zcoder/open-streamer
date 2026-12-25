package player

import (
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/unwrap"
)

// eventSpan is the wall time within which the tracks of one output report the
// same step: a jump moves the PCR, the pictures and the sound of every
// variant, one after another, and is one jump.
const eventSpan = 10 * time.Second

// TimeCheck follows the output time of one player: it unwraps each track's
// raw time, counts the wraps, and counts the steps that are none, the jumps.
//
// A step of one track above soak.JumpTicks either way is a jump, except at a
// session start (Start) or a signalled discontinuity, which begin a new
// origin. A signalled discontinuity within soak.JumpTicks of a wrap is a jump
// all the same: a server that breaks its output there cannot carry it over
// the wrap. What several tracks see of one wrap or one jump counts once.
//
// It is not safe for concurrent use.
type TimeCheck struct {
	bits         uint
	tracks       map[int]*timeTrack
	wraps, jumps eventCount
	now          func() time.Time
}

// timeTrack is the state of one track since its last origin.
type timeTrack struct {
	hz     int64 // ticks a second
	seen   bool
	unw    *unwrap.Unwrapper
	last   int64 // the latest time, unwrapped
	lap    int64 // the highest multiple of 2^bits that last passed
	wrapAt int64 // where the latest wrap was; -1: none since the origin

	segmented bool   // it takes segments, whose time does not wrap
	next      uint64 // where the next segment should start
}

// eventCount counts events that several tracks report: a track joins the
// latest event unless it is in it already, or that is older than eventSpan.
type eventCount struct {
	n  uint64
	at time.Time
	in map[int]bool
}

// add files what track saw at now. once files nothing when an event is open,
// whoever is in it.
func (e *eventCount) add(track int, now time.Time, once bool) {
	if e.n > 0 && len(e.in) > 0 && now.Sub(e.at) < eventSpan && (once || !e.in[track]) {
		e.in[track] = true
		return
	}
	clear(e.in)
	if e.in == nil {
		e.in = map[int]bool{}
	}
	e.n++
	e.at, e.in[track] = now, true
}

// NewTimeCheck returns a check of raw times that are bits wide and wrap: 33
// for the PTS and the PCR of MPEG-TS, 32 for RTP and RTMP.
func NewTimeCheck(bits uint) *TimeCheck {
	return &TimeCheck{bits: bits, tracks: map[int]*timeTrack{}, now: time.Now}
}

// track returns the state of a track, at 90 kHz until rate says otherwise.
func (c *TimeCheck) track(n int) *timeTrack {
	t := c.tracks[n]
	if t == nil {
		t = &timeTrack{hz: media.ClockRate, unw: unwrap.New(c.bits), wrapAt: -1}
		c.tracks[n] = t
	}
	return t
}

// rate sets a track's clock, for one that does not run at 90 kHz.
func (c *TimeCheck) rate(track int, hz uint32) {
	if hz > 0 {
		c.track(track).hz = int64(hz)
	}
}

// limit is soak.JumpTicks in ticks of hz.
func limit(hz int64) int64 { return soak.JumpTicks * hz / media.ClockRate }

// Observe takes the next raw time of a track. discontinuity says that the
// output signalled a break before it.
func (c *TimeCheck) Observe(track int, raw int64, discontinuity bool) {
	t := c.track(track)
	if discontinuity || !t.seen {
		if t.seen && c.nearWrap(t) {
			c.jumps.add(track, c.now(), true)
		}
		t.unw.Reset()
		t.seen, t.last, t.wrapAt = true, t.unw.Unwrap(uint64(raw)), -1
		t.lap = t.last >> c.bits
		return
	}
	u := t.unw.Unwrap(uint64(raw))
	step, lap := u-t.last, u>>c.bits
	t.last = u
	switch {
	case step > limit(t.hz) || -step > limit(t.hz):
		c.jumps.add(track, c.now(), false)
		t.lap, t.wrapAt = lap, -1
	case lap > t.lap:
		c.wraps.add(track, c.now(), false)
		t.lap, t.wrapAt = lap, lap<<c.bits
	}
}

// nearWrap reports whether a track's latest time is within the jump limit of
// a wrap: the one it passed, or the one it would come to.
func (c *TimeCheck) nearWrap(t *timeTrack) bool {
	if t.wrapAt >= 0 && t.last-t.wrapAt <= limit(t.hz) {
		return true
	}
	return c.toWrap(t) <= limit(t.hz)
}

// toWrap is the ticks until a track's raw time reaches 2^bits.
func (c *TimeCheck) toWrap(t *timeTrack) int64 {
	period := int64(1) << c.bits
	return period - t.last&(period-1)
}

// segment takes the next segment of a segmented track, by its start and its
// length in ticks of scale: each should start where the one before ended.
// Such times (a tfdt, an S@t) are 64 bits wide and never wrap.
func (c *TimeCheck) segment(track int, start, length uint64, scale uint32, discontinuity bool) {
	t := c.track(track)
	off := int64(start - t.next)
	if l := limit(int64(scale)); t.seen && !discontinuity && (off > l || -off > l) {
		c.jumps.add(track, c.now(), false)
	}
	t.seen, t.segmented, t.next = true, true, start+length
}

// forget makes the next value of a track a new origin that says nothing: the
// output declared that what lies between is missing.
func (c *TimeCheck) forget(track int) { c.track(track).seen = false }

// Start begins a session: the next value of each track is a new origin. The
// counts stay.
func (c *TimeCheck) Start() {
	clear(c.tracks)
	clear(c.wraps.in)
	clear(c.jumps.in)
}

// Wraps counts the wraps since the check was made.
func (c *TimeCheck) Wraps() uint64 { return c.wraps.n }

// Jumps counts the jumps since the check was made.
func (c *TimeCheck) Jumps() uint64 { return c.jumps.n }

// WrapIn returns the seconds until the raw time of track 0 reaches 2^bits,
// and -1 while the session has no value of it, or when it does not wrap.
func (c *TimeCheck) WrapIn() float64 {
	t := c.tracks[0]
	if t == nil || !t.seen || t.segmented {
		return -1
	}
	return float64(c.toWrap(t)) / float64(t.hz)
}
