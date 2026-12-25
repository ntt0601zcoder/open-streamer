package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// sessionsStopWait is how long the stop waits for the sessions service's
// Run, whose last pass publishes the session.ended of every session still
// open, before it goes on without it (R-SE18, the stop's step 2a).
const sessionsStopWait = 2 * time.Second

// rewriteLogEvery is the shortest time between two logs of a protected
// playlist answered 500.
const rewriteLogEvery = 10 * time.Second

// sessionSettings maps the sessions section, its defaults filled in, to the
// service's settings. The section is applied live (R-SE3): it never enters
// restart_required.
func sessionSettings(c config.Sessions) sessions.Settings {
	c = c.Resolved()
	set := sessions.Settings{
		IdleTimeout:    time.Duration(c.IdleTimeoutSec) * time.Second,
		TrustedProxies: c.Proxies(),
		MaxTokenTTL:    time.Duration(c.MaxTokenTTLSec) * time.Second,
		Limits: sessions.Limits{
			PerStream:  playerLimit(c.MaxPlayersPerStream),
			PerAddress: playerLimit(c.MaxPlayersPerAddress),
			Players:    playerLimit(c.MaxPlayers),
		},
	}
	if c.TokenSecret != "" {
		set.Secret = []byte(c.TokenSecret)
	}
	return set
}

// playerLimit is a player limit of the config as sessions.Limits has it: 0
// for an absent key, and sessions.NoLimit for -1.
func playerLimit(v *int) int {
	switch {
	case v == nil:
		return 0
	case *v < 0:
		return sessions.NoLimit
	}
	return *v
}

// playInfo is the sessions service's stream lookup: the stream that serves
// a name, whether it requires a play token, its playback policy and its
// segments' length, from the manager in force. It answers ok == false while there is no manager.
func (s *Server) playInfo(served string) (sessions.Info, bool) {
	m := s.manager.Load()
	if m == nil {
		return sessions.Info{}, false
	}
	pi, ok := m.PlayInfo(served)
	return sessions.Info{Stream: pi.Stream, PlayAuth: pi.PlayAuth, Policy: pi.Policy, Segment: pi.Segment}, ok
}

// gated returns next behind the play gate and the session tracker: target maps a request of the route
// to its sessions.Target, ok false meaning "not a file of this route" (404 without the gate). Every
// route of the media mux but HTTP-TS's, which gates itself, is registered through it (R-SE20).
func (s *Server) gated(target func(r *http.Request) (sessions.Target, bool), next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t, ok := target(r)
		if !ok {
			http.NotFound(w, r)
			return
		}
		s.sessions.HTTPWith(w, r, t, next, s.rewriteFailedFn)
	})
}

// packager returns the packager of a served name for out, hls or dash,
// from the manager in force.
func (s *Server) packager(out stream.Output, name string) bool {
	m := s.Manager()
	if m == nil {
		return false
	}
	_, ok := m.Packager(out, name)
	return ok
}

// liveTarget is the Target of a /live/{stream}/{dir}/{file} request: the
// served name, and the output by the file's place and suffix (LiveOutputs).
// ok is false for a file of no output that is on.
func (s *Server) liveTarget(r *http.Request) (sessions.Target, bool) {
	name, dir, file := r.PathValue("stream"), r.PathValue("dir"), r.PathValue("file")
	outs := LiveOutputs(dir, file)
	on := false
	for _, out := range outs {
		if s.packager(out, name) {
			on = true
			break
		}
	}
	if !on {
		return sessions.Target{}, false
	}
	t := sessions.Target{
		Served:   name,
		Playlist: strings.HasSuffix(file, ".m3u8") || strings.HasSuffix(file, ".mpd"),
	}
	switch {
	case len(outs) > 1:
		t.Shared = true // a cmaf init or segment: both outputs read it
	case outs[0] == stream.OutDASH:
		t.Output = sessions.DASH
	default:
		t.Output = sessions.HLS
	}
	return t, true
}

// rewriteFailed logs, at most once every rewriteLogEvery, a protected
// playlist that the gate answered 500 because it could not be served with
// its token safely. The line says why and nothing of the request.
func (s *Server) rewriteFailed(why string) {
	now := time.Now().UnixNano()
	last := s.rewriteLogged.Load()
	if (last != 0 && now-last < int64(rewriteLogEvery)) || !s.rewriteLogged.CompareAndSwap(last, now) {
		return
	}
	s.log.Error("server: sessions: a protected playlist could not be served with its token and was answered 500", "reason", why)
}

// onOutputs returns the session outputs of o that are on, in the order of
// sessions.Outputs.
func onOutputs(o spec.Outputs) []sessions.Output {
	var out []sessions.Output
	for _, x := range sessions.Outputs {
		on := false
		switch x {
		case sessions.HLS:
			on = o.HLS
		case sessions.DASH:
			on = o.DASH
		case sessions.HTTPTS:
			on = o.HTTPTS
		case sessions.RTMP:
			on = o.RTMP
		case sessions.RTSP:
			on = o.RTSP
		case sessions.SRT:
			on = o.SRT
		}
		if on {
			out = append(out, x)
		}
	}
	return out
}

// statusSessions returns a stream's live sessions for its status (R-SE14):
// each output that is on, zero included; {} for a stopped stream.
func (s *Server) statusSessions(st stream.Status) map[string]int {
	out := map[string]int{}
	if st.Stopped() {
		return out
	}
	counts := s.sessions.Counts(st.Name)
	for _, o := range onOutputs(st.Outputs) {
		out[string(o)] = counts[o]
	}
	return out
}

// collectSessions writes openstreamer_stream_sessions: every enabled stream
// in force, runtime streams included, and each of its resolved outputs that
// is on, zero included (R-SE14, R-TP18).
func (s *Server) collectSessions(w *metrics.Writer) {
	m := s.Manager()
	if m == nil {
		return
	}
	for _, sp := range m.Effective() {
		if sp.Disabled {
			continue
		}
		counts := s.sessions.Counts(sp.Name)
		for _, o := range onOutputs(sp.Out()) {
			w.Gauge("openstreamer_stream_sessions", "Live play sessions of a stream, by output.", float64(counts[o]),
				metrics.L("stream", sp.Name), metrics.L("output", string(o)))
		}
	}
}
