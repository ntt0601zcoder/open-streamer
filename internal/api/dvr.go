package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// DVR is the recordings behind the API (M6.2's R-DV16); the server is one.
type DVR interface {
	// DVR returns the recording state of a stream in force, configured or runtime, and its timeline within
	// [from, to] (zero: unbounded), at most limit ranges. The error is ErrNotFound for no configured or runtime
	// stream of that name (a runtime stream's archive is served only while the stream exists, R-TP17), and one
	// that wraps ctx's error when ctx ended before the recording was open.
	DVR(ctx context.Context, name string, from, to time.Time, limit int) (DVRInfo, error)
}

// DVRInfo is the document of GET /api/v1/streams/{name}/dvr: a stream's recording and its timeline.
type DVRInfo struct {
	Enabled        bool       `json:"enabled"`         // the stream's dvr.retention_hours is above 0
	Attached       bool       `json:"attached"`        // a feed is attached
	Recording      bool       `json:"recording"`       // media is arriving
	SizeBytes      int64      `json:"size_bytes"`      // on disk
	RetentionHours int        `json:"retention_hours"` // the archive's own; 0 when there is no archive
	MaxSizeMB      int        `json:"max_size_mb"`     // the archive's own; 0: no cap
	Oldest         *Millis    `json:"oldest,omitempty"`
	Newest         *Millis    `json:"newest,omitempty"`
	Ranges         []DVRRange `json:"ranges"`    // ascending, merged, clipped to the floor and the window; [] when none
	Gaps           []DVRGap   `json:"gaps"`      // between consecutive ranges; [] when none
	Truncated      bool       `json:"truncated"` // more ranges matched than limit: the newest are returned
	Segments       uint64     `json:"segments"`
	Dropped        DVRDropped `json:"dropped"`
	LastError      string     `json:"last_error,omitempty"`
	LastErrorAt    *Millis    `json:"last_error_at,omitempty"`
}

// DVRRange is a recorded range: media is recorded from From to To.
type DVRRange struct {
	From Millis `json:"from"`
	To   Millis `json:"to"`
}

// DVRGap is a hole between two consecutive recorded ranges: nothing is recorded from Start to End. It says
// nothing of why.
type DVRGap struct {
	Start Millis `json:"start"`
	End   Millis `json:"end"`
}

// DVRDropped counts the segments a recording dropped, by reason.
type DVRDropped struct {
	Queue uint64 `json:"queue"`
	Write uint64 `json:"write"`
	Empty uint64 `json:"empty"`
}

// The limits of the route's limit parameter.
const (
	DefaultDVRRanges = 1000
	MaxDVRRanges     = 5000
)

// The bounds of the route's other parameters and of its wait.
const (
	// maxUnixSec is the largest from or to: 9999-12-31T23:59:59Z.
	maxUnixSec = 253402300799
	// dvrWait is how long the route waits for a recording that is still opening before it answers 503.
	dvrWait = 5 * time.Second
)

// pathDVR is the route's path.
const pathDVR = pathStream + "/dvr"

// millisLayout is RFC 3339 in UTC with milliseconds.
const millisLayout = "2006-01-02T15:04:05.000Z07:00"

// Millis is a time the DVR document writes as RFC 3339 in UTC with milliseconds, as 2026-12-01T10:00:00.250Z.
type Millis time.Time

// MillisOf returns t as a Millis.
func MillisOf(t time.Time) Millis { return Millis(t) }

// Time returns m as a time.Time.
func (m Millis) Time() time.Time { return time.Time(m) }

// MarshalJSON writes m in UTC with milliseconds.
func (m Millis) MarshalJSON() ([]byte, error) {
	b := make([]byte, 0, len(millisLayout)+2)
	b = append(b, '"')
	b = time.Time(m).UTC().AppendFormat(b, millisLayout)
	return append(b, '"'), nil
}

// UnmarshalJSON reads an RFC 3339 time.
func (m *Millis) UnmarshalJSON(b []byte) error {
	var t time.Time
	if err := t.UnmarshalJSON(b); err != nil {
		return err //nolint:wrapcheck // the time's own error, for a client of the document
	}
	*m = Millis(t)
	return nil
}

// dvrQuery reads the route's query: from and to (Unix seconds, to after from) and limit (1 to 5000, 1000 by
// default), each at most once; any other key is an error. On false it has answered.
func dvrQuery(w http.ResponseWriter, r *http.Request) (from, to time.Time, limit int, ok bool) {
	bad := func(msg string) (time.Time, time.Time, int, bool) {
		writeError(w, http.StatusBadRequest, codeBadRequest, msg, nil)
		return time.Time{}, time.Time{}, 0, false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return bad("the query cannot be parsed")
	}
	limit = DefaultDVRRanges
	for key, vals := range q {
		if len(vals) != 1 {
			return bad("each query key may appear once")
		}
		v := vals[0]
		switch key {
		case "from", "to":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 || n > maxUnixSec {
				return bad(key + " is a time in Unix seconds, 0 to 253402300799")
			}
			if key == "from" {
				from = time.Unix(n, 0)
			} else {
				to = time.Unix(n, 0)
			}
		case "limit":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > MaxDVRRanges {
				return bad("limit is 1 to 5000")
			}
			limit = n
		default:
			return bad("the query takes only from, to and limit")
		}
	}
	if !from.IsZero() && !to.IsZero() && !to.After(from) {
		return bad("to must be after from")
	}
	return from, to, limit, true
}

func (a *API) getDVR(w http.ResponseWriter, r *http.Request) {
	name, ok := streamName(w, r)
	if !ok {
		return
	}
	if a.opt.DVR == nil {
		writeError(w, http.StatusNotFound, codeNotFound, "no such stream", nil)
		return
	}
	from, to, limit, ok := dvrQuery(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dvrWait)
	defer cancel()
	info, err := a.opt.DVR.DVR(ctx, name, from, to, limit)
	switch {
	case err == nil:
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, codeNotFound, "no such stream", nil)
		return
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "the recording is still opening; try again", nil)
		return
	default:
		a.fail(w, r, err)
		return
	}
	if info.Ranges == nil {
		info.Ranges = []DVRRange{}
	}
	if info.Gaps == nil {
		info.Gaps = []DVRGap{}
	}
	writeJSON(w, http.StatusOK, info)
}
