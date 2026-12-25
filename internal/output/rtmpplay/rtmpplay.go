// Package rtmpplay serves streams to RTMP players.
//
// A Server is the rtmpsrv.PlayHandler of one app: a player of
// rtmp://host/<app>/<name> gets the hub that lookup finds for <name>. A
// stream can be played once its hub is live (hub.Live: a video keyframe, or
// audio on a hub without video); before that the registry answers
// NetStream.Play.StreamNotFound.
//
// Each player subscribes with a queue that holds the whole GOP cache
// (hub.SubscribeCached), so it starts at once on the cached keyframe, and
// keeps one flv.Muxer for its connection. A delivery that reports lost
// frames resyncs the muxer, which resumes at the next keyframe with
// onMetaData and headers. A codec change and the hub closing end the player
// with end of stream; a write that misses the write timeout, or fails, ends
// it at once, so a stalled player never holds up the hub or other players.
//
// With Options.Sessions the Server is also the app's rtmpsrv.PlayGate: a
// play is admitted by the service's token gate (Authorize), and each player
// keeps a session record that counts the bytes written; the service's player
// limits (Take) hold in place of the listener's caps. A kick only cancels
// the player's context (R-SE11): its loop ends and the registry closes the
// conn; a player stalled in a write ends by the write timeout at the latest.
package rtmpplay

import (
	"context"
	"errors"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/flv"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

const (
	defaultQueue        = 256
	defaultWriteTimeout = 10 * time.Second
)

// Options tunes a Server. Zero values select the defaults.
type Options struct {
	// Queue is the smallest subscription queue of a player; it grows to the
	// cached frames plus 64 (hub.SubscribeCached). 0 means 256.
	Queue int
	// WriteTimeout bounds each write to a player; a write that misses it
	// ends the player. 0 means 10 s.
	WriteTimeout time.Duration
	// Sessions gates every play and records a session per player; nil
	// admits every play and records nothing.
	Sessions *sessions.Service
}

// Stats counts a Server's players.
type Stats struct {
	// Players is the number of players being served; PlayersStarted counts
	// every player served.
	Players        int
	PlayersStarted uint64
	// Frames counts the hub frames handed to the players' muxers, Messages
	// the RTMP messages written.
	Frames, Messages uint64
	// FrameErrors counts frames the muxer could not send (no track config,
	// a kind RTMP does not carry); they are skipped.
	FrameErrors uint64
	// Resyncs counts deliveries that reported lost frames.
	Resyncs uint64
	// Why players ended: a write that missed the write timeout, another
	// failed write, a codec change, the hub closing, the player leaving (or
	// its connection failing outside a write), the handler being
	// unregistered, and the sessions service revoking the player's session
	// (a kick, an expired token, a lost play_auth).
	EndedDeadline, EndedWriteError, EndedCodecChange, EndedHubClosed uint64
	EndedLeft, EndedShutdown, EndedRevoked                           uint64
	// Mux sums the muxer counters of every ended player.
	Mux flv.MuxStats
}

// counters are the Stats a player updates as it goes.
type counters struct {
	players                                  atomic.Int64
	started, frames, messages, errs, resyncs atomic.Uint64
}

// Server plays hub streams to RTMP players. It is safe for concurrent use.
type Server struct {
	lookup func(name string) (*hub.Hub, bool)
	opt    Options

	live counters

	mu    sync.Mutex
	ended Stats // the Ended fields and Mux
}

// New returns a Server for the hubs that lookup finds by stream name.
func New(lookup func(name string) (*hub.Hub, bool), opt Options) *Server {
	if opt.Queue <= 0 {
		opt.Queue = defaultQueue
	}
	if opt.WriteTimeout <= 0 {
		opt.WriteTimeout = defaultWriteTimeout
	}
	return &Server{lookup: lookup, opt: opt}
}

// Live reports whether name can be played now: lookup finds its hub and the
// hub is live.
func (s *Server) Live(name string) bool {
	h, ok := s.lookup(name)
	return ok && h != nil && h.Live()
}

// Stats returns the counters.
func (s *Server) Stats() Stats {
	s.mu.Lock()
	st := s.ended
	s.mu.Unlock()
	st.Players = int(s.live.players.Load())
	st.PlayersStarted = s.live.started.Load()
	st.Frames = s.live.frames.Load()
	st.Messages = s.live.messages.Load()
	st.FrameErrors = s.live.errs.Load()
	st.Resyncs = s.live.resyncs.Load()
	return st
}

// end is why a player ended.
type end uint8

const (
	endShutdown end = iota
	endLeft
	endDeadline
	endWriteError
	endCodecChange
	endHubClosed
	endRevoked
)

// String is the end's reason in openstreamer_output_sessions_ended_total,
// which a session's CloseWith carries too.
func (e end) String() string {
	switch e {
	case endShutdown:
		return "shutdown"
	case endLeft:
		return "left"
	case endDeadline:
		return "deadline"
	case endWriteError:
		return "write_error"
	case endCodecChange:
		return "codec_change"
	case endHubClosed:
		return "hub_closed"
	case endRevoked:
		return "revoked"
	}
	return "unknown"
}

// Serve plays the stream name, which the registry resolved from the play
// path, until ctx ends, the player leaves, a write fails or misses its
// deadline, the codec changes or the hub closes. The last two send end of
// stream first. The caller closes conn. It records no session.
func (s *Server) Serve(ctx context.Context, conn *rtmp.ServerConn, name string) {
	s.serve(ctx, conn, name, sessions.Grant{}, false)
}

// Admit decides a play of name (rtmpsrv.PlayGate): with Options.Sessions,
// by its Authorize, which counts a refusal; the grant is the
// sessions.Grant, a plain value. Without Sessions every play is admitted
// with a nil grant. query may hold a token and is never logged; ua is the
// connect's flashVer, which a playback policy judges as the user agent, and
// is never logged or kept either.
func (s *Server) Admit(name, query, ua string, remote net.Addr, secure bool) (grant any, ok bool) {
	if s.opt.Sessions == nil {
		return nil, true
	}
	g, err := s.opt.Sessions.Authorize(sessions.Request{
		Output:    sessions.RTMP,
		Served:    name,
		Query:     sessions.QueryOf(query),
		Remote:    sessions.RemoteOf(remote),
		Secure:    secure,
		UserAgent: ua,
	})
	if err != nil {
		return nil, false
	}
	return g, true
}

// TakeSeat takes a player's seat under the player limits of
// Options.Sessions (rtmpsrv.PlayLimiter), whose Take counts a refusal.
// Without Sessions, or for a grant Admit never returns, it takes none, and
// the listener's own caps apply.
func (s *Server) TakeSeat(grant any) (free func(), ok bool) {
	g, ok := grant.(sessions.Grant)
	if s.opt.Sessions == nil || !ok {
		return nil, true
	}
	seat, err := s.opt.Sessions.Take(g)
	if err != nil {
		return nil, false
	}
	return seat.Free, true
}

// ServeGranted is Serve with the grant Admit returned (rtmpsrv.PlayGate):
// with Options.Sessions it records the player's session, whose kick ends
// the player; a grant that is not a sessions.Grant, which Admit never
// returns, ends the player with end of stream before it plays. Without
// Sessions it is Serve.
func (s *Server) ServeGranted(ctx context.Context, conn *rtmp.ServerConn, name string, grant any) {
	if s.opt.Sessions == nil {
		s.serve(ctx, conn, name, sessions.Grant{}, false)
		return
	}
	g, ok := grant.(sessions.Grant)
	if !ok {
		_ = conn.EndOfStream() // a player the gate did not admit never plays
		return
	}
	s.serve(ctx, conn, name, g, true)
}

// serve is Serve and ServeGranted: with record, it opens a session of g
// once subscribed, which a revoke ends through the player's context.
func (s *Server) serve(ctx context.Context, conn *rtmp.ServerConn, name string, g sessions.Grant, record bool) {
	h, ok := s.lookup(name)
	if !ok || h == nil {
		_ = conn.EndOfStream() // the stream went away after the play decision
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	conn.SetWriteTimeout(s.opt.WriteTimeout)
	sub := h.SubscribeCached("rtmp "+name, s.opt.Queue)
	defer sub.Close()
	var sess *sessions.Session
	if record {
		// The kick only signals (R-SE11): run ends on ctx.Done() and the
		// registry closes conn once this returns.
		sess = s.opt.Sessions.Open(g, sessions.Detail{}, cancel)
	}
	s.live.started.Add(1)
	s.live.players.Add(1)

	p := &player{c: &s.live, conn: conn, mux: flv.NewMuxer(), sess: sess}
	// The hub's tracks, so that a player whose first second from the hub is
	// video alone is not ended when the stream's audio follows.
	p.mux.Expect(h.TrackConfigs())
	why := p.run(ctx, sub)
	// A revoke the service made counts as this end. One that comes after
	// this check (after the player's own end) is counted by the service's
	// revoke counter only, and CloseWith below is then a no-op.
	if sess.Revoked() != "" {
		why = endRevoked
	}
	if why == endCodecChange || why == endHubClosed {
		_ = conn.EndOfStream() // best effort: the conn is closed next anyway
	}
	// Unsubscribed, uncounted and the record closed before the end is
	// counted, so a reader of Stats that sees the end sees the player and
	// its record gone.
	sub.Close()
	s.live.players.Add(-1)
	sess.CloseWith(why.String()) // a no-op after a revoke
	s.finish(why, p.mux.Stats())
}

// finish counts an ended player.
func (s *Server) finish(why end, ms flv.MuxStats) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := &s.ended
	st.Mux.SkippedTracks += ms.SkippedTracks
	st.Mux.DroppedBeforeKey += ms.DroppedBeforeKey
	st.Mux.DroppedBeforeBase += ms.DroppedBeforeBase
	st.Mux.DroppedEarlyAudio += ms.DroppedEarlyAudio
	st.Mux.Resyncs += ms.Resyncs
	st.Mux.Epochs += ms.Epochs
	switch why {
	case endShutdown:
		st.EndedShutdown++
	case endLeft:
		st.EndedLeft++
	case endDeadline:
		st.EndedDeadline++
	case endWriteError:
		st.EndedWriteError++
	case endCodecChange:
		st.EndedCodecChange++
	case endHubClosed:
		st.EndedHubClosed++
	case endRevoked:
		st.EndedRevoked++
	}
}

// player is one connection being served.
type player struct {
	c    *counters
	conn *rtmp.ServerConn
	mux  *flv.Muxer
	sess *sessions.Session // nil without a record
}

// run moves deliveries from sub to the player until it must end, and
// reports why. A conn that ends or a write that fails once ctx has ended is
// the shutdown closing the conn, not the player leaving.
func (p *player) run(ctx context.Context, sub *hub.Sub) end {
	for {
		select {
		case <-ctx.Done():
			return endShutdown
		case <-p.conn.Done():
			if ctx.Err() != nil {
				return endShutdown
			}
			return connEnd(p.conn.Err())
		case d, ok := <-sub.C():
			if !ok {
				return endHubClosed
			}
			if why, done := p.deliver(d); done {
				if why != endCodecChange && ctx.Err() != nil {
					return endShutdown
				}
				return why
			}
		}
	}
}

// deliver muxes and writes one delivery; done reports that the player must
// end, and why.
func (p *player) deliver(d hub.Delivery) (why end, done bool) {
	if d.Lost > 0 {
		p.mux.Resync()
		p.c.resyncs.Add(1)
	}
	p.c.frames.Add(1)
	msgs, err := p.mux.Frame(d.Frame)
	switch {
	case errors.Is(err, flv.ErrCodecChanged):
		return endCodecChange, true
	case err != nil:
		p.c.errs.Add(1)
		return 0, false
	}
	for _, m := range msgs {
		if err := p.conn.WriteMedia(m); err != nil {
			return writeEnd(err), true
		}
		p.c.messages.Add(1)
		p.sess.Add(len(m.Payload))
	}
	return 0, false
}

// writeEnd classifies a failed write.
func writeEnd(err error) end {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return endDeadline
	}
	return endWriteError
}

// connEnd classifies a conn that ended outside the player's writes: a write
// timeout (of a control message) or the player leaving.
func connEnd(err error) end {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return endDeadline
	}
	return endLeft
}
