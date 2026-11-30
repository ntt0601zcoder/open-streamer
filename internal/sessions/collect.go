package sessions

import "github.com/ntt0601zcoder/open-streamer/internal/metrics"

// The reasons a play request is refused (R-SE9), in the order of
// openstreamer_play_refused_total's series.
const (
	refuseMissing = "missing"
	refuseInvalid = "invalid"
	refuseExpired = "expired"
	refuseHeld    = "held"
)

var refuseReasons = [...]string{refuseMissing, refuseInvalid, refuseExpired, refuseHeld}

// refused counts a refused play request of out for reason, one of
// refuseReasons; any other is not counted.
func (s *Service) refused(out Output, reason string) {
	o := out.index()
	if o < 0 {
		return
	}
	for i, r := range refuseReasons {
		if r == reason {
			s.refusedN[o][i].Add(1)
			return
		}
	}
}

// unattributedRequest counts a segment request no session took.
func (s *Service) unattributedRequest() { s.unattributed.Add(1) }

// Collect writes the service's own series (R-SE14): the refusals, the
// revokes, the unattributed requests, the untracked sessions and the
// suppressed events. The per-stream and per-output session counts are
// the server's, from Counts and Totals.
func (s *Service) Collect(w *metrics.Writer) {
	if s == nil {
		return
	}
	const refused = "openstreamer_play_refused_total"
	const refusedHelp = "Play requests refused by the token gate, by output and reason."
	for o, out := range Outputs {
		for i, r := range refuseReasons {
			w.Counter(refused, refusedHelp, float64(s.refusedN[o][i].Load()),
				metrics.L("output", string(out)), metrics.L("reason", r))
		}
	}
	const revoked = "openstreamer_sessions_revoked_total"
	const revokedHelp = "Play sessions the service ended, by output and reason."
	for o, out := range Outputs {
		for i, r := range revokeReasons {
			w.Counter(revoked, revokedHelp, float64(s.revokedN[o][i].Load()),
				metrics.L("output", string(out)), metrics.L("reason", r))
		}
	}
	w.Counter("openstreamer_sessions_unattributed_requests_total",
		"HLS and DASH segment requests served without a session of their viewer.", float64(s.unattributed.Load()))
	w.Counter("openstreamer_sessions_untracked_total",
		"HLS and DASH sessions served without a record, past the most records.", float64(s.untracked.Load()))
	w.Counter("openstreamer_sessions_events_suppressed_total",
		"HLS, DASH and HTTP-TS sessions whose events the rate limit left out.", float64(s.suppressed.Load()))
}
