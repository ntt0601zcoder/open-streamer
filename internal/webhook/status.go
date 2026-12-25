package webhook

import (
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
)

// Reason is why a delivery attempt failed (R-W14's failures reason).
type Reason uint8

// The failure reasons.
const (
	ReasonTimeout     Reason = iota // no answer within the target's timeout
	ReasonTransport                 // the connection or the request failed
	ReasonStatus4xx                 // a 4xx status
	ReasonStatus5xx                 // a 5xx status
	ReasonStatusOther               // any other status that is not 2xx, a redirect included
	ReasonFile                      // a file target's write failed
)

// numReasons is the number of Reason values.
const numReasons = int(ReasonFile) + 1

var reasonNames = [numReasons]string{"timeout", "transport", "status_4xx", "status_5xx", "status_other", "file"}

// String returns the reason's metric label.
func (r Reason) String() string {
	if int(r) < numReasons {
		return reasonNames[r]
	}
	return "unknown"
}

// Drop is why events were given up (R-W14's dropped reason).
type Drop uint8

// The drop reasons.
const (
	DropOverflow Drop = iota // the queue was full
	DropRejected             // the receiver rejected the batch
	DropRemoved              // the target was removed or disabled
	DropShutdown             // the service stopped with the event queued
	DropAttempts             // the batch failed max_attempts attempts
)

// numDrops is the number of Drop values.
const numDrops = int(DropAttempts) + 1

var dropNames = [numDrops]string{"overflow", "rejected", "removed", "shutdown", "attempts"}

// String returns the drop's metric label.
func (d Drop) String() string {
	if int(d) < numDrops {
		return dropNames[d]
	}
	return "unknown"
}

// Status is one target's state (R-W15). Target is the URL's origin
// (R-W18), or the file's path inside the started file_root.
type Status struct {
	Name            string     `json:"name"`
	Kind            string     `json:"kind"`
	Target          string     `json:"target"`
	Disabled        bool       `json:"disabled"`
	Queued          int        `json:"queued"`
	Delivered       uint64     `json:"delivered"`
	Failures        uint64     `json:"failures"`
	Dropped         uint64     `json:"dropped"`
	LastError       string     `json:"last_error,omitempty"`
	LastErrorAt     *time.Time `json:"last_error_at,omitempty"`
	LastDeliveredAt *time.Time `json:"last_delivered_at,omitempty"`
}

// lastError is a failure's text and when it happened.
type lastError struct {
	text string
	at   time.Time
}

// counters belong to a target's name: kept across changes, removed with it.
type counters struct {
	delivered     atomic.Uint64
	failures      [numReasons]atomic.Uint64
	dropped       [numDrops]atomic.Uint64
	lastErr       atomic.Pointer[lastError]
	lastDelivered atomic.Pointer[time.Time]
	failing       atomic.Bool  // the last attempt failed: the next success logs a recovery
	dropLogged    atomic.Int64 // unix nanoseconds of the last drop logged
}

// Status returns every target's status, in config order, disabled ones
// included with zero counts. It takes no Service lock.
func (s *Service) Status() []Status {
	snap := s.snap.Load()
	out := make([]Status, 0, len(snap.targets))
	for _, t := range snap.targets {
		st := Status{Name: t.cfg.Name, Kind: t.kind, Target: t.shown, Disabled: t.e == nil}
		if t.e != nil {
			c := t.e.c
			st.Queued = t.e.q.len()
			st.Delivered = c.delivered.Load()
			for i := range c.failures {
				st.Failures += c.failures[i].Load()
			}
			for i := range c.dropped {
				st.Dropped += c.dropped[i].Load()
			}
			if le := c.lastErr.Load(); le != nil {
				at := le.at
				st.LastError, st.LastErrorAt = le.text, &at
			}
			if ld := c.lastDelivered.Load(); ld != nil {
				at := *ld
				st.LastDeliveredAt = &at
			}
		}
		out = append(out, st)
	}
	return out
}

// Collect writes R-W14's webhook families for every enabled target, every
// reason series included, zero or not. It takes no Service lock.
func (s *Service) Collect(w *metrics.Writer) {
	snap := s.snap.Load()
	for _, t := range snap.targets {
		if t.e == nil {
			continue
		}
		name := metrics.L("target", t.cfg.Name)
		c := t.e.c
		w.Counter("openstreamer_webhook_delivered_total", "Events delivered to the webhook target.",
			float64(c.delivered.Load()), name)
		for i := range numReasons {
			w.Counter("openstreamer_webhook_failures_total", "Delivery attempts to the webhook target that failed, by reason.",
				float64(c.failures[i].Load()), name, metrics.L("reason", Reason(i).String()))
		}
		for i := range numDrops {
			w.Counter("openstreamer_webhook_dropped_total", "Events the webhook target gave up, by reason.",
				float64(c.dropped[i].Load()), name, metrics.L("reason", Drop(i).String()))
		}
		w.Gauge("openstreamer_webhook_queued", "Events queued for the webhook target, the batch in flight included.",
			float64(t.e.q.len()), name)
	}
}
