package dvr

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
)

// Request is a parsed playlist or MPD query (R-DV11).
type Request struct {
	Rolling bool
	Delay   time.Duration // rolling
	Window  time.Duration // rolling
	From    time.Time     // range
	Dur     time.Duration // range; 0: not given
}

// Limits of a request.
const (
	DefaultWindow = 30 * time.Minute
	MaxWindow     = 2 * time.Hour
	MaxRange      = 6 * time.Hour
)

// The other bounds of a request's values (R-DV11), in seconds.
const (
	maxDelay = 31536000
	// maxFrom is 9999-12-31T23:59:59Z: a later from would overflow the microseconds every wall is compared in.
	maxFrom = 253402300799
)

// The query keys a request reads, in the order they are checked.
var requestKeys = []string{"delay", "window", "from", "dur"}

// ParseRequest reads delay, window, from and dur; an unknown key is ignored. Its errors are one line, fit for a 400:
// they name the key and never quote its value.
//
// A value is a canonical decimal number of seconds (live.ParseUint: digits only, no sign, no leading zero). Without
// from the request is rolling: delay 0 to 31536000 (default 0) and window 1 to 7200 (default 1800). With from (Unix
// seconds) it is a range: dur 1 to 21600, or none. from with delay or window, dur without from, a key given twice and
// a value out of range are errors.
func ParseRequest(q url.Values) (Request, error) {
	for _, k := range requestKeys {
		if len(q[k]) > 1 {
			return Request{}, fmt.Errorf("dvr: query: %s is given twice", k)
		}
	}
	num := func(key string, lo, hi uint64, what string) (uint64, bool, error) {
		vs := q[key]
		if len(vs) == 0 {
			return 0, false, nil // absent, or a key with no value list (url.Values built by hand)
		}
		v, ok := live.ParseUint(vs[0], 63)
		if !ok || v < lo || v > hi {
			return 0, false, fmt.Errorf("dvr: query: %s must be %s from %d to %d", key, what, lo, hi)
		}
		return v, true, nil
	}
	const secs = "a whole number of seconds"
	delay, hasDelay, err := num("delay", 0, maxDelay, secs)
	if err != nil {
		return Request{}, err
	}
	window, hasWindow, err := num("window", 1, uint64(MaxWindow/time.Second), secs)
	if err != nil {
		return Request{}, err
	}
	from, hasFrom, err := num("from", 0, maxFrom, "a Unix time in whole seconds")
	if err != nil {
		return Request{}, err
	}
	dur, hasDur, err := num("dur", 1, uint64(MaxRange/time.Second), secs)
	if err != nil {
		return Request{}, err
	}
	switch {
	case hasFrom && hasDelay:
		return Request{}, errors.New("dvr: query: from cannot be given with delay")
	case hasFrom && hasWindow:
		return Request{}, errors.New("dvr: query: from cannot be given with window")
	case hasDur && !hasFrom:
		return Request{}, errors.New("dvr: query: dur needs from")
	case hasFrom:
		return Request{From: time.Unix(int64(from), 0), Dur: time.Duration(dur) * time.Second}, nil
	}
	r := Request{Rolling: true, Delay: time.Duration(delay) * time.Second, Window: DefaultWindow}
	if hasWindow {
		r.Window = time.Duration(window) * time.Second
	}
	return r, nil
}

// Query returns the request's canonical query, without "?": "" for the default rolling request,
// "delay=30&window=600", or "from=1764400000&dur=600". A rolling request writes only what differs from the defaults;
// a range without dur writes from alone.
func (r Request) Query() string {
	secs := func(d time.Duration) string { return strconv.FormatInt(int64(d/time.Second), 10) }
	if !r.Rolling {
		q := "from=" + strconv.FormatInt(r.From.Unix(), 10)
		if r.Dur > 0 {
			q += "&dur=" + secs(r.Dur)
		}
		return q
	}
	var kv []string
	if r.Delay != 0 {
		kv = append(kv, "delay="+secs(r.Delay))
	}
	if r.Window != DefaultWindow {
		kv = append(kv, "window="+secs(r.Window))
	}
	return strings.Join(kv, "&")
}

// resolve returns r as a final request (R-DV11): a rolling request is returned as it is; a range whose end is at or
// before the newest recorded wall end too; any other range is returned with Dur cut to the whole seconds up to
// that wall end (at most MaxRange) and redirect true. ok is false when under 1 s is left.
func resolve(rec *recording, r Request) (final Request, redirect, ok bool) {
	if r.Rolling {
		return r, false, true
	}
	_, _, newest := rec.bounds()
	if newest.IsZero() {
		return Request{}, false, false
	}
	if r.Dur > 0 && !r.From.Add(r.Dur).After(newest) {
		return r, false, true
	}
	d := min(newest.Sub(r.From).Truncate(time.Second), MaxRange)
	if d < time.Second {
		return Request{}, false, false
	}
	r.Dur = d
	return r, true, true
}

// selectRun returns the one run of seq a final request lists (R-DV11); ok false when it lists nothing.
//
// The first segment is the first at or above the floor whose wall end is after the lower bound: now − Delay − Window
// for a rolling request, From for a range (seek). A rolling run goes on while each next segment has ended at the edge,
// now − Delay, and the first must have too. A range's first segment must start before From + Dur, and its run ends
// with the first segment whose wall end is at or after From + Dur, included: that segment was recorded when the range
// was resolved, so a final range never gains a segment later, not even one of a period whose walls overlap the last
// (R-DV11 as amended by Task 9's review). The stopping segment is in the run only when it starts before From + Dur,
// so a range that ends in a hole does not list the first segment after it. It is a run of seq, never a filter:
// walls need not rise with seq (the epochs of an unpaced source may overlap), and the playlist's
// EXT-X-MEDIA-SEQUENCE stays true.
//
// It walks by chunk: a chunk whose largest wall end cannot stop the run is taken whole from its summary, so only the
// first segment's chunk and the chunk where the run ends are read (a run over more chunks than the index cache holds
// would otherwise load each one twice, once here and once in run).
func selectRun(rec *recording, r Request, now time.Time) (first, last uint64, ok bool) {
	var lo, hi time.Time
	if r.Rolling {
		hi = now.Add(-r.Delay)
		lo = hi.Add(-r.Window)
	} else {
		if r.Dur <= 0 {
			return 0, 0, false // not final
		}
		lo, hi = r.From, r.From.Add(r.Dur)
	}
	// stops reports whether a segment from from to to ends the run, and whether it is in it. A range's stopping
	// segment is in it only when it starts before the range ends: one past a hole the range ends in is not.
	stops := func(from, to time.Time) (stop, in bool) {
		if r.Rolling {
			return to.After(hi), !to.After(hi)
		}
		return !to.Before(hi), from.Before(hi)
	}
	first, ok = rec.seek(lo)
	if !ok {
		return 0, 0, false
	}
	from, to, ok := rec.walls(first)
	if !ok || (r.Rolling && to.After(hi)) || (!r.Rolling && !from.Before(hi)) {
		return 0, 0, false
	}
	last = first
	for _, c := range rec.spansFrom(first) {
		if stop, _ := stops(time.Time{}, time.UnixMicro(c.toUS)); !stop {
			last = c.last // no segment of the chunk ends the run
			continue
		}
		for seq := max(first, c.id); seq <= c.last; seq++ {
			from, to, ok := rec.walls(seq)
			if !ok {
				return first, last, true // retention reached it meanwhile: run refuses what is gone
			}
			stop, in := stops(from, to)
			if in {
				last = seq
			}
			if stop {
				return first, last, true
			}
		}
	}
	return first, last, true
}

// listedSpan is what selectRun needs of a listed chunk: its seq range and its largest wall end.
type listedSpan struct {
	id, last uint64
	toUS     int64
}

// spansFrom returns the listed chunks that hold seq first or a later one, ascending.
func (rec *recording) spansFrom(first uint64) []listedSpan {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var out []listedSpan
	for i := range rec.chunks {
		e := &rec.chunks[i]
		if e.last() >= first {
			out = append(out, listedSpan{id: e.id, last: e.last(), toUS: e.toUS()})
		}
	}
	return out
}
