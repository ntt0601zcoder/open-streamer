package server

import (
	"net/http"
	"slices"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/httpts"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// LiveOutputs returns the outputs a /live/<name>/<dir>/<file> path is part
// of: hls/* and cmaf/*.m3u8 are HLS; cmaf/*.mpd is DASH; any other cmaf
// file (an init or a media segment) is shared by both; anything else is
// nil.
func LiveOutputs(dir, file string) []stream.Output {
	switch dir {
	case "hls":
		return []stream.Output{stream.OutHLS}
	case "cmaf":
		switch {
		case strings.HasSuffix(file, ".m3u8"):
			return []stream.Output{stream.OutHLS}
		case strings.HasSuffix(file, ".mpd"):
			return []stream.Output{stream.OutDASH}
		default:
			return []stream.Output{stream.OutHLS, stream.OutDASH}
		}
	}
	return nil
}

// mediaRoute is one route of the media mux.
type mediaRoute struct {
	pattern string
	h       http.Handler
}

// The routes of the media mux, as indexes of mediaPatterns.
const (
	routeHTTPTS = iota // one endless MPEG-TS response
	routeLive          // the HLS and DASH files
	routeDVR           // the recordings' files
	routeCount
)

// mediaPatterns are the patterns of the media mux's routes, in the order
// of mediaRoutes, which takes each of its patterns from here.
var mediaPatterns = [routeCount]string{
	routeHTTPTS: "GET /live/{stream}/stream.ts",
	routeLive:   "/live/{stream}/{dir}/{file}",
	routeDVR:    "/dvr/{stream}/{file}",
}

// MediaPatterns returns the patterns of the media listener's routes, as
// net/http's ServeMux takes them, in the order of the routes: a copy. The
// outputs reference of the documentation is checked against it
// (TestOutputsDocumented in docs), and TestMediaPatternsMatchRoutes keeps
// it equal to the routes.
func MediaPatterns() []string {
	return slices.Clone(mediaPatterns[:])
}

// mediaHandler is the handler of the media listener: the mux of
// mediaRoutes.
//
// Never register a route on this mux directly (mux.Handle, mux.HandleFunc):
// TestServerEveryMediaRouteGated reads mediaRoutes(), not the mux, so such a
// route would escape both the play gate and the test. Add it to
// mediaRoutes.
func (s *Server) mediaHandler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.mediaRoutes() {
		mux.Handle(rt.pattern, rt.h)
	}
	return mux
}

// mediaRoutes returns every route of the media listener, the one list its
// mux is built from: HTTP-TS, which gates itself (httpts.HandlerWith), the
// HLS and DASH files behind the output check and the play gate (gated),
// and the recordings' files (/dvr/, M6.2's R-DV11) behind the play gate. A
// route added here goes through gated, or gates itself (R-SE20):
// TestServerEveryMediaRouteGated asks every pattern of this list.
func (s *Server) mediaRoutes() []mediaRoute {
	// One packager serves both outputs of a stream; liveTarget decided
	// that the file is of an output that is on.
	either := func(name string) (*live.Packager, bool) {
		m := s.Manager()
		if m == nil {
			return nil, false
		}
		if p, ok := m.Packager(stream.OutHLS, name); ok {
			return p, true
		}
		return m.Packager(stream.OutDASH, name)
	}
	return []mediaRoute{
		{mediaPatterns[routeHTTPTS], httpts.HandlerWith(func(n string) (*hub.Hub, bool) {
			return s.lookup(stream.OutHTTPTS)(n)
		}, 0, s.sessions, s.log)},
		{mediaPatterns[routeLive], s.gated(s.liveTarget, live.Handler(either))},
		// One method-less pattern, as live's: the handler answers GET, HEAD
		// and OPTIONS, and the mux 405s no other method before the gate.
		// Without dvr.dir it is there all the same, answering 404.
		{mediaPatterns[routeDVR], s.gated(dvrTarget, s.dvrHandler())},
	}
}
