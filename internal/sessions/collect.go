package sessions

import "github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"

// The reasons a play request is refused (R-SE9), in the order of
// openstreamer_play_refused_total's series.
const (
	refuseMissing = "missing"
	refuseInvalid = "invalid"
	refuseExpired = "expired"
	refuseHeld    = "held"
	refusePolicy  = "policy" // the stream's playback policy's rules, or an unknown policy
	refuseLimit   = "limit"  // a player limit (Take)
)

var refuseReasons = [...]string{refuseMissing, refuseInvalid, refuseExpired, refuseHeld, refusePolicy, refuseLimit}

// The reasons a publish is refused (R-TP9, R-TP18), in the order of
// openstreamer_publish_refused_total's series: autopublish's, then the
// gate's.
var publishRefuseReasons = [...]string{
	"unknown", "taken", "busy", "limit", "failed",
	refuseMissing, refuseInvalid, refuseExpired, refuseHeld,
	"encrypted", "no_reader",
}

// CountRefusedPublish counts a refused publish of proto (RTMP, SRT or
// RTSP) for reason, one of openstreamer_publish_refused_total's: autopublish
// counts its own (unknown, taken, busy, limit, failed, encrypted,
// no_reader), AuthorizePublish the token's. Any other proto or reason is
// not counted.
func (s *Service) CountRefusedPublish(proto Output, reason string) {
	p := publishIndex(proto)
	if s == nil || p < 0 {
		return
	}
	for i, r := range publishRefuseReasons {
		if r == reason {
			s.pubRefusedN[p][i].Add(1)
			return
		}
	}
}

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

// Collect writes the service's own series (R-SE14, R-TP18): the
// refusals, the revokes, the unattributed requests, the untracked
// sessions, the suppressed events, the policies' refusals, the publish
// refusals and the publish sessions. The per-stream and per-output play session counts are the
// server's, from Counts and Totals.
func (s *Service) Collect(w *metrics.Writer) {
	if s == nil {
		return
	}
	const refused = "openstreamer_play_refused_total"
	const refusedHelp = "Play requests refused by the play gate or a player limit, by output and reason."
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
	w.Counter("openstreamer_sessions_refused_events_suppressed_total",
		"session.refused events that their rate limit left out.", float64(s.refusalSuppressed.Load()))
	s.collectPolicies(w)
	const pubRefused = "openstreamer_publish_refused_total"
	const pubRefusedHelp = "Publishes refused, by protocol and reason."
	for p, proto := range publishOutputs {
		for i, r := range publishRefuseReasons {
			w.Counter(pubRefused, pubRefusedHelp, float64(s.pubRefusedN[p][i].Load()),
				metrics.L("protocol", string(proto)), metrics.L("reason", r))
		}
	}
	for p, proto := range publishOutputs {
		w.Gauge("openstreamer_publish_sessions", "Live publish sessions, by protocol.",
			float64(s.pubLive[p].Load()), metrics.L("protocol", string(proto)))
	}
	for p, proto := range publishOutputs {
		w.Counter("openstreamer_publish_sessions_started_total", "Publish sessions started, by protocol.",
			float64(s.pubStarted[p].Load()), metrics.L("protocol", string(proto)))
	}
}
