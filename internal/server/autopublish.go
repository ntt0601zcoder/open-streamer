package server

import (
	"github.com/ntt0601zcoder/open-streamer/internal/autopublish"
	"github.com/ntt0601zcoder/open-streamer/internal/config"
	"github.com/ntt0601zcoder/open-streamer/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
)

// managerStreams is the auto-publish service's view of the manager in
// force (autopublish.Streams). The service is made before the listeners,
// and the manager after them, so every call reads s.Manager() anew; while
// there is none, every stream is unknown and nothing starts.
type managerStreams struct{ s *Server }

var _ autopublish.Streams = managerStreams{}

// Resolved is Manager.Resolved.
func (a managerStreams) Resolved(name string) (spec.Stream, bool) {
	if m := a.s.Manager(); m != nil {
		return m.Resolved(name)
	}
	return spec.Stream{}, false
}

// Get is Manager.Get.
func (a managerStreams) Get(name string) (spec.Stream, bool) {
	if m := a.s.Manager(); m != nil {
		return m.Get(name)
	}
	return spec.Stream{}, false
}

// IsRuntime is Manager.IsRuntime.
func (a managerStreams) IsRuntime(name string) bool {
	m := a.s.Manager()
	return m != nil && m.IsRuntime(name)
}

// Runtime is Manager.Runtime.
func (a managerStreams) Runtime() []stream.RuntimeInfo {
	if m := a.s.Manager(); m != nil {
		return m.Runtime()
	}
	return nil
}

// Templates is Manager.Templates.
func (a managerStreams) Templates() map[string]spec.Template {
	if m := a.s.Manager(); m != nil {
		return m.Templates()
	}
	return nil
}

// StartRuntime is Manager.StartRuntime; stream.ErrClosed while there is no manager.
func (a managerStreams) StartRuntime(name, template string) error {
	if m := a.s.Manager(); m != nil {
		return m.StartRuntime(name, template)
	}
	return stream.ErrClosed
}

// StopRuntime is Manager.StopRuntime.
func (a managerStreams) StopRuntime(name, reason string) bool {
	m := a.s.Manager()
	return m != nil && m.StopRuntime(name, reason)
}

// appsOf returns each publish protocol's app, from the resolved server
// section the process started with: the app routes of R-TP8.
func appsOf(sec config.Server) func(sessions.Output) string {
	return func(protocol sessions.Output) string {
		switch protocol {
		case sessions.RTMP:
			return sec.RTMP.App
		case sessions.SRT:
			return sec.SRT.App
		case sessions.RTSP:
			return sec.RTSP.App
		case sessions.HLS, sessions.DASH, sessions.HTTPTS:
		}
		return ""
	}
}

// runtimeEnded is the manager's Env.OnRuntimeEnd: a runtime stream left
// the set. The auto-publish service counts it and drops its reaper state
// (by seq); the sessions service forgets the name (R-TP15) and the
// recordings drop its limits from their configuration (R-TP17), unless a
// newer stream of the same name already runs: this call comes after the
// manager's edit lock, so a stale end must leave the newer stream's state
// alone. The recordings are configured from the streams in force, so that
// call never tears down a newer stream's configuration whenever it runs.
func (s *Server) runtimeEnded(name, template, reason string, seq uint64) {
	s.auto.RuntimeEnded(name, template, reason, seq)
	if m := s.Manager(); m != nil {
		if _, ok := m.Resolved(name); !ok {
			s.sessions.Forget(name)
		}
	}
	s.configureDVR()
}

// configureDVR hands the recordings' library the limits and the audio
// language of every resolved stream in force, configured and runtime,
// inheriting ones included (R-TP17). It runs under dvrMu, the streams read
// under it too, so the last call sees the last state. A recording no
// stream names any more keeps its own limits (R-DV6). No I/O.
func (s *Server) configureDVR() {
	m := s.Manager()
	if s.dvr == nil || m == nil {
		return
	}
	s.dvrMu.Lock()
	defer s.dvrMu.Unlock()
	s.dvr.Configure(dvrStreams(m.Effective()))
}
