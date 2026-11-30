package dvr

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/output/live"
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
		vs, ok := q[key]
		if !ok {
			return 0, false, nil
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
// for a rolling request, From for a range (seek). The run goes on while each next segment has ended at the edge,
// now − Delay (rolling), or starts before From + Dur (range); the first segment must pass the same test. It is a run
// of seq, never a filter: walls need not rise with seq (the epochs of an unpaced source may overlap), and the
// playlist's EXT-X-MEDIA-SEQUENCE stays true.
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
	first, ok = rec.seek(lo)
	if !ok {
		return 0, 0, false
	}
	_, next, _ := rec.bounds()
	found := false
	for seq := first; seq < next; seq++ {
		from, to, ok := rec.walls(seq)
		if !ok || (r.Rolling && to.After(hi)) || (!r.Rolling && !from.Before(hi)) {
			break
		}
		last, found = seq, true
	}
	return first, last, found
}
