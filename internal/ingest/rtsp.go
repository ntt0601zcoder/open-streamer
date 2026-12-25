package ingest

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

const (
	schemeRTSP  = "rtsp"
	schemeRTSPS = "rtsps"

	// rtspMaxOpenPackets bounds the RTP packets queued while Open waits for
	// sender reports.
	rtspMaxOpenPackets = 2048
	// rtspMaxOpenBytes bounds the RTP payload bytes queued meanwhile.
	rtspMaxOpenBytes = 16 << 20
)

// rtspSyncWait is how long Open waits for a sender report on every track
// before it lets frames out (the tests change it).
var rtspSyncWait = time.Second

// rtspIdleTimeout is the client's idle timeout; zero is the client's default
// (only the tests change it).
var rtspIdleTimeout time.Duration

// errRTSPClosed is returned by Read after Close.
var errRTSPClosed = errors.New("ingest: rtsp: closed")

// parseRTSP checks an rtsp:// or rtsps:// URL: a host, an optional port and
// an optional transport parameter. What auto and udp mean for rtsps is
// pkg/rtsp's to decide: udp plays only when the SDP carries SRTP.
func parseRTSP(u *url.URL, q url.Values) (Spec, error) {
	if u.Hostname() == "" {
		return Spec{}, errors.New("no host")
	}
	if u.Port() != "" {
		if err := checkPort(u.Port()); err != nil {
			return Spec{}, err
		}
	}
	if v, ok := q["transport"]; ok {
		if len(v) > 1 {
			return Spec{}, errors.New("transport given more than once")
		}
		if _, err := rtspTransport(v[0]); err != nil {
			return Spec{}, err
		}
	}
	return Spec{Live: true}, nil
}

// rtspTransport normalises a transport parameter value.
func rtspTransport(v string) (string, error) {
	switch s := strings.ToLower(v); s {
	case "tcp", "udp", "auto":
		return s, nil
	}
	return "", fmt.Errorf("unsupported transport %q", v)
}

// rtspDialURL returns rawURL without our transport parameter, and the
// transport it named (tcp by default). The rest of the URL is untouched.
func rtspDialURL(rawURL string) (dial, transport string) {
	transport = "tcp"
	base, frag, hasFrag := strings.Cut(rawURL, "#")
	head, query, hasQuery := strings.Cut(base, "?")
	if hasQuery {
		var keep []string
		for _, pair := range strings.Split(query, "&") {
			k, v, _ := strings.Cut(pair, "=")
			if name, err := url.QueryUnescape(k); err == nil {
				k = name
			}
			if k == "transport" {
				// The same decoded value parse checked.
				if dv, err := url.QueryUnescape(v); err == nil {
					if tr, err := rtspTransport(dv); err == nil {
						transport = tr
					}
				}
				continue
			}
			keep = append(keep, pair)
		}
		base = head
		if len(keep) > 0 {
			base += "?" + strings.Join(keep, "&")
		}
	}
	if hasFrag {
		base += "#" + frag
	}
	return base, transport
}

// rtspTrack is the reading state of one converted track.
type rtspTrack struct {
	dep rtsp.Depacketizer
	seq rtsp.SeqTracker

	// ssrc is the SSRC of the latest RTP packet read, for mapping sender
	// reports to the track; handled is the one of the latest packet
	// processed, which differs from it while packets sit in the open queue.
	ssrc, handled       uint32
	hasSSRC, hasHandled bool
	sr                  bool // a sender report arrived (Open's wait)
}

// rtspEvent is a frame or a discontinuity, in the order Read returns them.
type rtspEvent struct {
	frame Frame
	disc  bool
}

type rtspCounters struct {
	lost, dups, resets, skippedPackets, foreignSR, restartDropped atomic.Uint64
	packets                                                       atomic.Uint64 // RTP packets of converted tracks, duplicates left out
}

// rtspPull is an RTSP or RTSPS pull input: one session for the reader's life. It
// ends as the other pull inputs do: when the server ends the session or
// stops sending (the client's idle timeout), Read returns what the
// depacketizers hold, then io.ErrUnexpectedEOF, and the pipeline retries or
// fails over.
//
// Only the goroutine calling Read (Open's before it returns) reads the
// client and drives the rtpSource; Kinds, Stats and Close are safe
// concurrently with it.
type rtspPull struct {
	rawURL string
	spec   Spec
	now    func() time.Time // the Env clock
	cl     *rtsp.Client
	src    *rtpSource

	closed atomic.Bool
}

// rtpSource turns the packets of one RTSP session, pull or record, into
// frames: it tracks each converted track's sequence numbers and SSRC, runs
// its depacketizer, applies the sender reports and feeds rtpFrames, queuing
// frames and discontinuities in the order Read returns them. next yields the
// session's packets; its end error ends the source.
//
// Only one goroutine drives it (step, awaitSync, pop); stats is safe
// concurrently with it.
type rtpSource struct {
	desc   rtsp.Description
	next   func(ctx context.Context) (rtsp.Packet, error)
	now    func() time.Time
	frames *rtpFrames
	tracks []*rtspTrack // by media index; nil when not converted
	kinds  []media.Kind

	// skipped maps a stats key to 1 for each media that is not converted.
	skipped map[string]uint64
	// srtp is set when a media of the session is SRTP.
	srtp bool
	// restarted holds the tracks that restarted in the current camera
	// restart.
	restarted map[int]bool
	episode   time.Time // the arrival of the first restart in it

	// The driving goroutine's own state.
	pending      []rtsp.Packet // RTP read while Open waited, in order
	pendingBytes int
	events       []rtspEvent
	err          error // the end of the session, returned once the events are out

	n rtspCounters
}

// newRTPSource returns the source of a session described by desc, whose
// packets next yields; now times awaitSync (nil means time.Now). setup
// builds its converter before any packet is read.
func newRTPSource(desc rtsp.Description, next func(ctx context.Context) (rtsp.Packet, error),
	now func() time.Time,
) *rtpSource {
	if now == nil {
		now = time.Now
	}
	return &rtpSource{desc: desc, next: next, now: now, restarted: map[int]bool{}}
}

// rtspConfig is the client config of an RTSP pull. Its Timeout is the
// library's default unless the input's timeout is longer (R-D12): it is also
// the session's keep-alive and write deadline, so it is never shortened.
func rtspConfig(p parsed, transport string, tlsConfig *tls.Config, env Env) rtsp.Config {
	cfg := rtsp.Config{Transport: transport, IdleTimeout: rtspIdleTimeout, Now: env.now(), TLS: tlsConfig}
	if p.in.Timeout > rtspOpenTimeout {
		cfg.Timeout = p.in.Timeout
	}
	return cfg
}

func openRTSP(ctx context.Context, rawURL string, p parsed, env Env) (Reader, error) {
	// An rtsps:// server is verified with env.TLS, unless the URL says
	// +insecure.
	dialURL, transport := rtspDialURL(rawURL)
	dialURL, tlsConfig := p.tlsDial(dialURL, env.TLS)
	cl, err := rtsp.Dial(ctx, dialURL, rtspConfig(p, transport, tlsConfig, env))
	if err != nil {
		return nil, fmt.Errorf("ingest: rtsp: open %s: %w", Redact(rawURL), err)
	}
	r := &rtspPull{rawURL: rawURL, spec: p.spec, now: env.now(), cl: cl}
	r.src = newRTPSource(cl.Description(), func(context.Context) (rtsp.Packet, error) { return cl.ReadPacket() }, r.now)
	if err := r.src.setup(cl.RTPInfo(), &media.ConfigCache{}); err != nil {
		_ = cl.Close() //nolint:contextcheck // Close bounds its own TEARDOWN wait; the open ctx does not apply to it.
		return nil, fmt.Errorf("ingest: rtsp: open %s: %w", Redact(rawURL), err)
	}

	// The sender reports, bounded by ctx and the wait; the RTP read meanwhile
	// stays queued.
	stop := context.AfterFunc(ctx, func() { _ = cl.Close() }) //nolint:contextcheck // Close bounds its own TEARDOWN wait; the open ctx does not apply to it.
	// The pull's packet func reads the client, which ignores ctx: the
	// AfterFunc's Close is what ends the wait.
	err = r.src.awaitSync(ctx, r.now().Add(rtspSyncWait))
	if err != nil {
		err = fmt.Errorf("the session ended before it was in sync: %w", err)
	}
	if !stop() {
		err = ctx.Err()
	}
	if err != nil {
		_ = cl.Close() //nolint:contextcheck // Close bounds its own TEARDOWN wait; the open ctx does not apply to it.
		return nil, fmt.Errorf("ingest: rtsp: open %s: %w", Redact(rawURL), err)
	}
	return r, nil
}

// setup builds the converter, given the PLAY response's RTP-Info (nil for
// a record session) and the input's config cache, and one depacketizer per
// converted track.
func (r *rtpSource) setup(info []rtsp.RTPInfo, cache *media.ConfigCache) error {
	desc := r.desc
	r.frames = newRTPFrames(desc, info, cache)
	r.kinds = r.frames.kinds()
	r.tracks = make([]*rtspTrack, len(r.kinds))
	r.skipped = map[string]uint64{}
	converted := 0
	for _, m := range desc.Media {
		r.srtp = r.srtp || m.SRTP
		if m.Index < 0 || m.Index >= len(r.kinds) {
			continue
		}
		if r.kinds[m.Index] == 0 {
			reason := r.frames.skipReason[m.Index]
			r.skipped[fmt.Sprintf("skipped_track_%d_%s", m.Index, snake(reason))] = 1
			continue
		}
		dep, err := rtsp.NewDepacketizer(m, 0)
		if err != nil {
			return err
		}
		r.tracks[m.Index] = &rtspTrack{dep: dep}
		converted++
	}
	if converted == 0 {
		return errors.New("no supported track")
	}
	return nil
}

// snake lowercases s and joins its words with underscores.
func snake(s string) string {
	var b strings.Builder
	sep := false
	for _, c := range strings.ToLower(s) {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			if sep && b.Len() > 0 {
				b.WriteByte('_')
			}
			sep = false
			b.WriteRune(c)
		} else {
			sep = true
		}
	}
	return b.String()
}

// awaitSync reads packets until every converted track has had a sender
// report, deadline has passed, or the open queue is full. RTP packets are
// queued; sender reports are applied at once. With fewer than two converted
// tracks there is nothing to align and it returns at once. The wait ends
// between packets: a silent source holds it until the client's idle timeout
// or the open ctx.
func (r *rtpSource) awaitSync(ctx context.Context, deadline time.Time) error {
	for !r.synced() && len(r.pending) < rtspMaxOpenPackets &&
		r.pendingBytes < rtspMaxOpenBytes && r.now().Before(deadline) {
		p, err := r.next(ctx)
		if err != nil {
			return err
		}
		r.observe(p)
		if p.RTCP != nil {
			r.handleRTCP(p)
			continue
		}
		r.pending = append(r.pending, p)
		r.pendingBytes += len(p.RTP.Payload)
	}
	return nil
}

// synced reports whether Open need not wait any longer: every converted
// track has had a sender report, or there is nothing to align.
func (r *rtpSource) synced() bool {
	conv, waiting := 0, 0
	for _, t := range r.tracks {
		if t == nil {
			continue
		}
		conv++
		if !t.sr {
			waiting++
		}
	}
	return conv < 2 || waiting == 0
}

// observe records the SSRC of an RTP packet's track.
func (r *rtpSource) observe(p rtsp.Packet) {
	if p.RTP == nil || p.Track < 0 || p.Track >= len(r.tracks) || r.tracks[p.Track] == nil {
		return
	}
	t := r.tracks[p.Track]
	t.ssrc, t.hasSSRC = p.RTP.SSRC, true
}

// srTrack maps a sender report to its track: the track whose RTP carries the
// SR's SSRC; failing that, the track the report came on, but only until
// that track has shown an RTP SSRC (after which a report with another SSRC
// is a stale or foreign one and is not applied).
func (r *rtpSource) srTrack(p rtsp.Packet, sr rtsp.SenderReport) (int, bool) {
	for i, t := range r.tracks {
		if t != nil && t.hasSSRC && t.ssrc == sr.SSRC {
			return i, true
		}
	}
	if p.Track < 0 || p.Track >= len(r.tracks) || r.tracks[p.Track] == nil || r.tracks[p.Track].hasSSRC {
		return 0, false
	}
	return p.Track, true
}

// handleRTCP applies the sender reports of an RTCP packet.
func (r *rtpSource) handleRTCP(p rtsp.Packet) {
	for _, sr := range rtsp.ParseSenderReports(p.RTCP) {
		i, ok := r.srTrack(p, sr)
		if !ok {
			r.n.foreignSR.Add(1)
			continue
		}
		if sr.NTP.After(ntpEpoch) {
			r.tracks[i].sr = true
		}
		if r.frames.senderReport(i, sr) {
			r.disc()
		}
	}
}

// disc queues a discontinuity, once for a run of them.
func (r *rtpSource) disc() {
	if n := len(r.events); n > 0 && r.events[n-1].disc {
		return
	}
	r.events = append(r.events, rtspEvent{disc: true})
}

// handleRTP runs an RTP packet through the sequence tracker and the
// depacketizer of its track.
func (r *rtpSource) handleRTP(p rtsp.Packet) {
	if p.Track < 0 || p.Track >= len(r.tracks) || r.tracks[p.Track] == nil {
		r.n.skippedPackets.Add(1)
		return
	}
	t := r.tracks[p.Track]
	gap, reset, dup := t.seq.Next(p.RTP.SequenceNumber, p.RTP.SSRC)
	if dup {
		r.n.dups.Add(1)
		return
	}
	r.n.packets.Add(1)
	if gap > 0 {
		r.n.lost.Add(uint64(gap))
	}
	restarted := reset && t.hasHandled && t.handled != p.RTP.SSRC
	if reset {
		r.n.resets.Add(1)
	}
	switch {
	case restarted:
		// A new SSRC is a restart, not a loss: the pending AU belongs to the
		// old timeline and goes out (an unfinished fragment is lost by
		// Flush itself), and the new stream's first AU is not marked.
		old := t.dep.Flush()
		if r.joinsRestart(p.Track, p.Arrival) {
			// Another track restarted just before, and its discontinuity
			// is out: this track's old AU would land after it.
			r.n.restartDropped.Add(uint64(len(old)))
		} else {
			r.pushAUs(old)
		}
		if r.frames.restart(p.Track) {
			r.disc()
		}
		if len(r.restarted) == 0 {
			r.episode = p.Arrival
		}
		r.restarted[p.Track] = true
	case gap > 0 || reset:
		t.dep.Gap()
	}
	t.handled, t.hasHandled = p.RTP.SSRC, true
	r.pushAUs(t.dep.Push(p.RTP, p.Arrival))
}

// rtspRestartEpisode is how long after the first track restarted another
// track's restart still counts as the same camera restart. The tracks of a
// camera restart together, within the delivery skew of a few packets. Frames
// cannot end an episode: the restarted track's first new AU is emitted at
// once, and the old frames of the track still to restart are what it is
// there to drop.
const rtspRestartEpisode = 500 * time.Millisecond

// joinsRestart reports whether another track restarted before track in the
// same restart episode, by packet arrival time. A track restarting again
// starts a new episode.
func (r *rtpSource) joinsRestart(track int, at time.Time) bool {
	if r.restarted[track] || at.Sub(r.episode) > rtspRestartEpisode {
		clear(r.restarted)
	}
	return len(r.restarted) > 0
}

// pushAUs converts access units and queues their frames. A bad AU is
// counted by rtpFrames and skipped; the session goes on.
func (r *rtpSource) pushAUs(aus []rtsp.AU) {
	for _, au := range aus {
		frames, disc, _ := r.frames.push(au)
		if disc {
			r.disc()
		}
		for _, f := range frames {
			r.events = append(r.events, rtspEvent{frame: f})
		}
	}
}

// step takes the next packet, from the open queue or next, and queues
// what it completes. At the end of the session it flushes the
// depacketizers and records the end: a clean end becomes
// io.ErrUnexpectedEOF.
func (r *rtpSource) step(ctx context.Context) {
	var p rtsp.Packet
	if len(r.pending) > 0 {
		p = r.pending[0]
		r.pending[0] = rtsp.Packet{}
		r.pending = r.pending[1:]
		if p.RTP != nil {
			r.pendingBytes -= len(p.RTP.Payload)
		}
	} else {
		var err error
		if p, err = r.next(ctx); err != nil {
			for _, t := range r.tracks {
				if t != nil {
					r.pushAUs(t.dep.Flush())
				}
			}
			if errors.Is(err, io.EOF) || errors.Is(err, rtsp.ErrIdle) {
				err = io.ErrUnexpectedEOF
			}
			r.err = err
			return
		}
		r.observe(p)
	}
	if p.RTCP != nil {
		r.handleRTCP(p)
		return
	}
	if p.RTP != nil {
		r.handleRTP(p)
	}
}

// pop returns the next queued frame or discontinuity; ok is false when none
// is queued.
func (r *rtpSource) pop() (e rtspEvent, ok bool) {
	if len(r.events) == 0 {
		return rtspEvent{}, false
	}
	e = r.events[0]
	r.events[0] = rtspEvent{}
	r.events = r.events[1:]
	return e, true
}

// Read implements Reader.
func (r *rtspPull) Read() (Frame, error) {
	for {
		if r.closed.Load() {
			return Frame{}, errRTSPClosed
		}
		if e, ok := r.src.pop(); ok {
			if e.disc {
				return Frame{}, ErrDiscontinuity
			}
			return e.frame, nil
		}
		if r.src.err != nil {
			return Frame{}, fmt.Errorf("ingest: rtsp: read %s: %w", Redact(r.rawURL), r.src.err)
		}
		r.src.step(context.Background())
	}
}

// Kinds implements Reader: one entry per media of the session, 0 for the
// media that are not converted.
func (r *rtspPull) Kinds() []media.Kind { return append([]media.Kind(nil), r.src.kinds...) }

// Spec implements Reader.
func (r *rtspPull) Spec() Spec { return r.spec }

// Stats implements Reader: the rtpFrames counters, the packet counters
// (loss is counted here, from the sequence numbers, and nowhere else), the
// client's, the AUs the depacketizers dropped for size (oversize_aus), and
// one skipped_track_<index>_<reason> per media that is not converted. When a
// media of the session is SRTP it adds srtp_auth_failures and srtp_replays:
// the RTP and RTCP packets the client dropped because they failed
// authentication or were replays.
func (r *rtspPull) Stats() map[string]uint64 {
	out := r.src.stats()
	cs := r.cl.Stats()
	out["duplicate_packets"] += cs.DupPackets
	out["reordered_packets"] = cs.Reordered
	out["dropped_packets"] = cs.Dropped
	out["fallback_tcp"] = cs.FallbackTCP
	out["reauth"] = cs.Reauth
	out["resyncs"] = cs.Resyncs
	out["unknown_channels"] = cs.UnknownChannels
	out["server_requests"] = cs.ServerRequests
	if r.src.srtp {
		out["srtp_auth_failures"] = cs.SRTPAuthFailures
		out["srtp_replays"] = cs.SRTPReplays
	}
	return out
}

// stats returns the source's counters: the rtpFrames counters, the packet
// counters (loss is counted here, from the sequence numbers, and nowhere
// else), the AUs the depacketizers dropped for size (oversize_aus), and one
// skipped_track_<index>_<reason> per media that is not converted.
func (r *rtpSource) stats() map[string]uint64 {
	out := r.frames.stats()
	out["lost_packets"] = r.n.lost.Load()
	out["duplicate_packets"] = r.n.dups.Load()
	out["resets"] = r.n.resets.Load()
	out["skipped_packets"] = r.n.skippedPackets.Load()
	out["restart_dropped_aus"] = r.n.restartDropped.Load()
	out["foreign_sr"] = r.n.foreignSR.Load()
	var oversize uint64
	for _, t := range r.tracks {
		if t == nil {
			continue
		}
		if oc, ok := t.dep.(rtsp.OversizeCounter); ok {
			oversize += oc.Oversize()
		}
	}
	out["oversize_aus"] = oversize
	out["skipped_tracks"] = uint64(len(r.skipped))
	for k, v := range r.skipped {
		out[k] = v
	}
	return out
}

// Loss implements LossCounter: the RTP sequence-number gaps (lost) and the
// RTP packets received (received) of the converted tracks, duplicates left
// out, since the session opened; ok is always true.
func (r *rtspPull) Loss() (lost, received uint64, ok bool) {
	return r.src.n.lost.Load(), r.src.n.packets.Load(), true
}

// Close implements Reader. It closes the session, unblocking a pending
// Read.
func (r *rtspPull) Close() error {
	if r.closed.Swap(true) {
		return nil
	}
	_ = r.cl.Close()
	return nil
}
