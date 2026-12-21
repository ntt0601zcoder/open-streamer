package server

import (
	"context"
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
