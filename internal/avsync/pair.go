package avsync

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Pair is one mark as it was decoded.
type Pair struct {
	Flash, Burst time.Duration // when each starts, on the stream's timeline
}

// Offset is how long after its flash the burst starts: positive when the
// sound is late, negative when it is early.
func (p Pair) Offset() time.Duration { return p.Burst - p.Flash }

// kind is one track of a capture, with the levels that tell a mark from its
// guard: at most low is the guard's black or silence, at least high the mark's
// white or tone.
type kind struct {
	name, sample string
	low, high    float64
}

var (
	// A picture whose bars or borders take 40 % of it still flashes above 130.
	flashes = kind{name: "flash", sample: "picture", low: 60, high: 130}
	// The burst is at -9 dB.
	bursts = kind{name: "burst", sample: "block of sound", low: -40, high: -20}
)

// span is a stretch of samples with no hole in it.
type span []Sample

// spans cuts the samples at each hole in their timeline, such as the one that
// a failover leaves.
func (k kind) spans(s []Sample) ([]span, error) {
	if len(s) == 0 {
		return nil, fmt.Errorf("no %s was decoded", k.sample)
	}
	hole := max(4*interval(s), 150*time.Millisecond)
	var out []span
	from := 0
	for i := 1; i < len(s); i++ {
		step := s[i].At - s[i-1].At
		if step <= 0 {
			return nil, fmt.Errorf("the time goes back: a %s at %v after one at %v", k.sample, s[i].At, s[i-1].At)
		}
		if step > hole {
			out = append(out, s[from:i])
			from = i
		}
	}
	return append(out, s[from:]), nil
}

// covers reports whether a whole mark that starts at t would show in one of
// the spans, its guards included.
func covers(sp []span, t time.Duration) bool {
	for _, s := range sp {
		if s[0].At <= t-Guard && s[len(s)-1].At >= t+MarkLength+Guard {
			return true
		}
	}
	return false
}

// marks are the starts of the marks in s: a high stretch about as long as a
// mark, with a low one on each side. What else is high, the programme between
// the marks, has another length or no guard.
func (k kind) marks(s span) []time.Duration {
	var out []time.Duration
	// An encoder smears an edge over a sample or two that are neither.
	smear := max(45*time.Millisecond, 3*interval(s)/2)
	high := func(i int) bool { return s[i].Level >= k.high }
	// low reports whether the samples from i on, in the direction step, are
	// low after the smear, for half a guard.
	low := func(i, step int) bool {
		edge := s[i].At
		since := time.Duration(-1)
		for ; i >= 0 && i < len(s); i += step {
			away := (s[i].At - edge).Abs()
			switch {
			case s[i].Level <= k.low:
				if since < 0 {
					since = away
				}
				if away-since >= Guard/2 {
					return true
				}
			case since >= 0 || away > smear:
				return false
			}
		}
		return false
	}
	for i := 1; i < len(s); i++ {
		if !high(i) || high(i-1) {
			continue
		}
		end := i
		for end < len(s) && high(end) {
			end++
		}
		if end == len(s) {
			break
		}
		if d := s[end].At - s[i].At; d >= MarkLength/2 && d <= 2*MarkLength && low(i-1, -1) && low(end, 1) {
			out = append(out, s[i].At)
		}
		i = end
	}
	return out
}

// find are the marks of every span.
func (k kind) find(sp []span) []time.Duration {
	out := make([]time.Duration, 0, len(sp))
	for _, s := range sp {
		out = append(out, k.marks(s)...)
	}
	return out
}

// nearest is the index of the time in at nearest to t, -1 for none.
func nearest(at []time.Duration, t time.Duration) int {
	best := -1
	for i, a := range at {
		if best < 0 || (a-t).Abs() < (at[best]-t).Abs() {
			best = i
		}
	}
	return best
}

// Pair finds the marks in a capture and pairs each flash with the burst
// nearest to it, less than half a period away. A flash without a burst, or
// the other way round, is an error that names its time, unless the other
// track starts, ends or has a hole there, so that its half could not show
// whole. So is a capture without a whole mark, one without a picture or a
// sound, and one whose time goes back. The pairs that were found come with
// the error. Marks that Check refuses are an error too.
func (m Marks) Pair(c Capture) ([]Pair, error) {
	if err := m.Check(); err != nil {
		return nil, err
	}
	period, _ := m.timing()
	pictures, err := flashes.spans(c.Pictures)
	if err != nil {
		return nil, fmt.Errorf("avsync: pair: %w", err)
	}
	blocks, err := bursts.spans(c.Blocks)
	if err != nil {
		return nil, fmt.Errorf("avsync: pair: %w", err)
	}
	fl, bu := flashes.find(pictures), bursts.find(blocks)
	var pairs []Pair
	paired := make([]bool, len(bu))
	var noBurst, noFlash []time.Duration
	for i, f := range fl {
		b := nearest(bu, f)
		if b >= 0 && (bu[b]-f).Abs() < period/2 && nearest(fl, bu[b]) == i {
			pairs = append(pairs, Pair{Flash: f, Burst: bu[b]})
			paired[b] = true
		} else if covers(blocks, f) {
			noBurst = append(noBurst, f)
		}
	}
	for i, b := range bu {
		if !paired[i] && covers(pictures, b) {
			noFlash = append(noFlash, b)
		}
	}
	var missing []string
	if len(noBurst) > 0 {
		missing = append(missing, "a flash without its burst at "+list(noBurst))
	}
	if len(noFlash) > 0 {
		missing = append(missing, "a burst without its flash at "+list(noFlash))
	}
	if len(missing) > 0 {
		return pairs, errors.New("avsync: pair: " + strings.Join(missing, "; "))
	}
	if len(pairs) == 0 {
		return nil, fmt.Errorf("avsync: pair: no whole mark in %d pictures (%d holes) and %d blocks of sound (%d holes)",
			len(c.Pictures), len(pictures)-1, len(c.Blocks), len(blocks)-1)
	}
	return pairs, nil
}
