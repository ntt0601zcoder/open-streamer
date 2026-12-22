package server

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"

	"github.com/ntt0601zcoder/open-streamer/internal/api"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
)

// Endpoints returns the bound ports of the media listeners that are on,
// from Addrs, and the apps of the server section in force, which is the
// one the process started with: a server key never applies live (R-CN10).
// An app is left out when none of its listeners is on. No address and no
// path is in it.
func (s *Server) Endpoints() api.Endpoints {
	a := s.Addrs()
	e := api.Endpoints{
		HTTP:  portOf(a.HTTP),
		HTTPS: portOf(a.HTTPS),
		RTMP:  portOf(a.RTMP),
		RTMPS: portOf(a.RTMPS),
		RTSP:  portOf(a.RTSP),
		RTSPS: portOf(a.RTSPS),
		SRT:   portOf(a.SRT),
	}
	if e.RTMP != 0 || e.RTMPS != 0 {
		e.RTMPApp = s.started.RTMP.App
	}
	if e.RTSP != 0 || e.RTSPS != 0 {
		e.RTSPApp = s.started.RTSP.App
	}
	if e.SRT != 0 {
		e.SRTApp = s.started.SRT.App
	}
	return e
}

// portOf is the port of a bound host:port; 0 for "" (off) or anything
// that has no port.
func portOf(addr string) int {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 {
		return 0
	}
	return n
}

// Statuses returns Status of every configured and runtime stream, sorted by
// name (R-CN11). A stream that is gone between the listing and its status
// is left out.
func (s *Server) Statuses() []stream.Status {
	m := s.Manager()
	list := m.List()
	rts := m.Runtime()
	names := make([]string, 0, len(list)+len(rts))
	for _, sp := range list {
		names = append(names, sp.Name)
	}
	for _, ri := range rts {
		names = append(names, ri.Name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	out := make([]stream.Status, 0, len(names))
	for _, name := range names {
		if st, ok := s.Status(name); ok {
			out = append(out, st)
		}
	}
	return out
}

// ActivateInput switches the running stream name, configured or runtime,
// to its input index and pins it (stream.Manager.ActivateInput).
func (s *Server) ActivateInput(ctx context.Context, name string, index int) (stream.Activation, error) {
	return s.Manager().ActivateInput(ctx, name, index) //nolint:wrapcheck // the API maps the manager's sentinels
}

// RestartStream ends the running generation of the stream name, configured
// or runtime, and has it built again from the same config
// (stream.Manager.Restart); it returns the stream's status as it is then,
// without waiting for the new generation.
//
// A stream left stopped because it cannot run is tried again, as every
// apply does: the text in force is applied once more, which writes nothing
// and also tries the other streams left stopped. It is stream.ErrNotRunning
// when the stream still cannot run, api.ErrSkippedEntries while the text in
// force holds entries that the start skipped, whose strict parse would fail,
// and the apply's error when the text is refused as a whole (config.Errors:
// a GeoIP DB that cannot be read).
func (s *Server) RestartStream(ctx context.Context, name string) (stream.Status, error) {
	err := s.Manager().Restart(name)
	if errors.Is(err, stream.ErrNotRunning) {
		err = s.startStopped(ctx, name)
	}
	if err != nil {
		return stream.Status{}, err
	}
	st, ok := s.Status(name)
	if !ok {
		return stream.Status{}, stream.ErrNoStream // deleted since
	}
	return st, nil
}

// startStopped applies the text in force again for the stream name, left
// stopped. When nothing runs the stream after it, the error is the
// manager's: ErrNotRunning, or ErrDisabled or ErrNoStream after an edit that
// came between RestartStream's two steps.
func (s *Server) startStopped(ctx context.Context, name string) error {
	s.cfg.Lock()
	defer s.cfg.Unlock()
	if s.skipped {
		return api.ErrSkippedEntries
	}
	if _, err := s.apply(ctx, s.applied, true); err != nil {
		return err
	}
	// Only then: a stream that this apply started needs no second restart.
	if st, ok := s.Manager().Status(name); !ok || st.Stopped() {
		return s.Manager().Restart(name) //nolint:wrapcheck // the API maps the manager's sentinels
	}
	return nil
}
