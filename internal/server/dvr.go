package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/dvr"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// dvrStreams returns what Library.Configure takes: the streams that ask for a recording, with their limits and their
// audio language. The streams are the resolved ones in force (Manager.Effective), configured and runtime, so an
// inherited dvr or audio_language counts (R-TP17).
func dvrStreams(streams []spec.Stream) map[string]dvr.Stream {
	out := make(map[string]dvr.Stream)
	for _, sp := range streams {
		if !sp.Recorded() {
			continue
		}
		out[sp.Name] = dvr.Stream{
			Limits:        dvr.Limits{RetentionHours: sp.DVR.RetentionHours, MaxBytes: int64(sp.DVR.MaxSizeMB) << 20},
			AudioLanguage: sp.Language(),
		}
	}
	return out
}

// openDVR opens the library of the dvr section's directory, or returns nil without one. Its drops are published as
// recording.dropped on the server's bus. It starts no goroutine: Run runs it.
func (s *Server) openDVR(dir string, opt Options) (*dvr.Library, error) {
	if dir == "" {
		return nil, nil
	}
	lib, err := dvr.Open(dvr.Options{
		Dir:    dir,
		Now:    opt.DVRNow,
		Logger: s.log,
		Tuning: opt.DVRTuning,
		OnDrop: func(stream, reason string) {
			events.RecordingDropped.Publish(s.bus, stream, events.RecordingDrop{Reason: reason})
		},
	})
	if err != nil {
		return nil, fmt.Errorf("server: dvr: %w", err) // dvr.Open's errors name no path
	}
	return lib, nil
}

// dvrHandler is what the media mux serves /dvr/{stream}/{file} with, behind the gate: the library's handler, or,
// without dvr.dir, a 404 for every file.
func (s *Server) dvrHandler() http.Handler {
	if s.dvr == nil {
		return http.NotFoundHandler()
	}
	return s.dvr.Handler(s.dvrAllowed)
}

// dvrTarget is the gate's target of a /dvr/ request (R-DV15): Timeshift, the served name, Playlist and the output by
// the file's suffix as liveTarget does, Shared for a segment both outputs read; ok false for no file of the route. It
// does not look at the stream: the gate answers a protected stream 403 before the handler says whether the stream
// records.
func dvrTarget(r *http.Request) (sessions.Target, bool) {
	name, file := r.PathValue("stream"), r.PathValue("file")
	t := sessions.Target{Served: name, Timeshift: true}
	switch {
	case name == "" || file == "":
		return sessions.Target{}, false
	case strings.HasSuffix(file, ".m3u8"):
		t.Output, t.Playlist = sessions.HLS, true
	case strings.HasSuffix(file, ".mpd"):
		t.Output, t.Playlist = sessions.DASH, true
	case strings.HasSuffix(file, ".mp4"), strings.HasSuffix(file, ".m4s"):
		t.Shared = true // an init or a segment: both outputs read it
	default:
		return sessions.Target{}, false
	}
	return t, true
}

// dvrAllowed is R-DV15's gate: the stream is in force, configured (running or not) or runtime, its resolved
// dvr.retention_hours is above 0, and the file's resolved output is on (a playlist needs hls, the MPD dash, an init or
// a segment either). Every value is the resolved stream's, its template's units included (R-TP17).
func (s *Server) dvrAllowed(stream, file string) bool {
	m := s.Manager()
	if m == nil {
		return false
	}
	sp, ok := m.Resolved(stream)
	if !ok || !sp.Recorded() {
		return false
	}
	out := sp.Out()
	switch {
	case strings.HasSuffix(file, ".m3u8"):
		return out.HLS
	case strings.HasSuffix(file, ".mpd"):
		return out.DASH
	}
	return out.HLS || out.DASH
}

// timeshiftInfo is the sessions service's lookup of a /dvr/ request and session (I-1): the stream in force that bears
// the name, configured or runtime, and its resolved play_auth, whether the stream runs or not, so the archive of a
// stopped, disabled or backing-off stream plays under its own play_auth, and a template's play_auth protects the
// archives of the streams that inherit it. The archive follows the stream in force: its whole archive, old
// recordings included, is served under the play_auth it has now (R-TP17).
func (s *Server) timeshiftInfo(served string) (sessions.Info, bool) {
	m := s.manager.Load()
	if m == nil {
		return sessions.Info{}, false
	}
	sp, ok := m.Resolved(served)
	if !ok {
		return sessions.Info{}, false
	}
	in := sessions.Info{Stream: sp.Name, PlayAuth: sp.Out().PlayAuth, Policy: sp.Policy()}
	if s.dvr != nil {
		in.Segment = s.dvr.LongestSegment(sp.Name)
	}
	return in, true
}

// DVR returns a stream's recording and its timeline within [from, to] (zero: unbounded), at most limit ranges
// (api.DVR). A stream not in force, configured or runtime, is api.ErrNotFound: a runtime stream's archive is listed
// while the stream lives (R-TP17). One without an archive, or a server without dvr.dir, has Enabled from its resolved
// spec and nothing else. A recording whose open has not ended when ctx does is an error that
// wraps ctx's.
func (s *Server) DVR(ctx context.Context, name string, from, to time.Time, limit int) (api.DVRInfo, error) {
	sp, ok := s.Manager().Resolved(name)
	if !ok {
		return api.DVRInfo{}, api.ErrNotFound
	}
	out := api.DVRInfo{Enabled: sp.Recorded(), Ranges: []api.DVRRange{}, Gaps: []api.DVRGap{}}
	if s.dvr == nil {
		return out, nil
	}
	in, tl, ok := s.dvr.Snapshot(ctx, name, from, to, limit) // one read: segments and newest agree with the ranges
	if !ok {
		if err := ctx.Err(); err != nil {
			return api.DVRInfo{}, fmt.Errorf("server: dvr: %w", err)
		}
		return out, nil // no archive
	}
	out.Attached, out.Recording = in.Attached, in.Recording
	out.SizeBytes, out.Segments = in.Bytes, in.Segments
	out.RetentionHours, out.MaxSizeMB = in.Limits.RetentionHours, int(in.Limits.MaxBytes>>20)
	out.Dropped = api.DVRDropped{Queue: in.Dropped.Queue, Write: in.Dropped.Write, Empty: in.Dropped.Empty}
	out.LastError = in.LastError
	if !in.LastErrorAt.IsZero() {
		at := api.MillisOf(in.LastErrorAt)
		out.LastErrorAt = &at
	}
	out.Truncated = tl.Truncated
	if !tl.Oldest.IsZero() {
		o, n := api.MillisOf(tl.Oldest), api.MillisOf(tl.Newest)
		out.Oldest, out.Newest = &o, &n
	}
	for _, r := range tl.Ranges {
		out.Ranges = append(out.Ranges, api.DVRRange{From: api.MillisOf(r.From), To: api.MillisOf(r.To)})
	}
	for _, g := range tl.Gaps {
		out.Gaps = append(out.Gaps, api.DVRGap{Start: api.MillisOf(g.Start), End: api.MillisOf(g.End)})
	}
	return out, nil
}
