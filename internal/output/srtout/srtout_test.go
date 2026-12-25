package srtout

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/datarhei/gosrt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/clock"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

const waitFor = 10 * time.Second

// source returns a fixture's demuxed frames, in source time, and its track
// kinds.
func source(t *testing.T, name string) ([]media.Frame, []media.Kind) {
	t.Helper()
	data, err := os.ReadFile("../../../testdata/fixtures/" + name)
	require.NoError(t, err)
	d, err := ts.NewDemuxer(bytes.NewReader(data))
	require.NoError(t, err)
	var out []media.Frame
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			return out, d.TrackKinds()
		}
		require.NoError(t, err)
		out = append(out, f)
	}
}

// looped returns n back-to-back copies of a fixture in stream time, through
// one Clock.
func looped(t *testing.T, name string, n int) []media.Frame {
	t.Helper()
	src, kinds := source(t, name)
	lo, hi := src[0].DTS, src[0].DTS
	for _, f := range src {
		lo, hi = min(lo, f.DTS), max(hi, f.DTS)
	}
	span := hi - lo + 3600
	c := clock.New(clock.Options{Kinds: kinds})
	var out []media.Frame
	for i := range n {
		for _, f := range src {
			f.PTS += int64(i) * span
			f.DTS += int64(i) * span
			out = append(out, c.Push(f)...)
		}
	}
	return append(out, c.Flush()...)
}

// configOf returns the first config of the given codec in a fixture.
func configOf(t *testing.T, name string, codec media.Codec) *media.TrackConfig {
	t.Helper()
	src, _ := source(t, name)
	for _, f := range src {
		if f.Config != nil && f.Config.Codec == codec {
			return f.Config
		}
	}
	t.Fatalf("%s has no %s track", name, codec)
	return nil
}

// splitAtKey returns the frames before the n-th video keyframe (1-based)
// and the rest.
func splitAtKey(frames []media.Frame, n int) (head, rest []media.Frame) {
	keys := 0
	for i, f := range frames {
		if f.Kind() == media.KindVideo && f.Key {
			if keys++; keys == n {
				return frames[:i], frames[i:]
			}
		}
	}
	return frames, nil
}

// feed writes frames to h in a goroutine, paced at speed times real time
// by DTS, until they run out or ctx ends. The channel yields the longest
// Write, then closes.
func feed(ctx context.Context, h *hub.Hub, frames []media.Frame, speed float64) <-chan time.Duration {
	out := make(chan time.Duration, 1)
	go func() {
		defer close(out)
		var longest time.Duration
		defer func() { out <- longest }()
		if len(frames) == 0 {
			return
		}
		start, base := time.Now(), frames[0].DTS
		for _, f := range frames {
			due := start.Add(time.Duration(float64(f.DTS-base) / media.ClockRate / speed * float64(time.Second)))
			if d := time.Until(due); d > 0 {
				tm := time.NewTimer(d)
				select {
				case <-ctx.Done():
					tm.Stop()
					return
				case <-tm.C:
				}
			}
			if ctx.Err() != nil {
				return
			}
			t0 := time.Now()
			h.Write(f)
			longest = max(longest, time.Since(t0))
		}
	}()
	return out
}

func countKind(frames []media.Frame, k media.Kind) int {
	n := 0
	for _, f := range frames {
		if f.Kind() == k {
			n++
		}
	}
	return n
}

// env is a Server on 127.0.0.1 for stream "s" (h) and stream "q", whose hub
// never goes live.
type env struct {
	h    *hub.Hub
	srv  *Server
	addr string
}

func start(t *testing.T, opt Options) *env {
	t.Helper()
	return startWrapped(t, opt, nil)
}

// startWrapped is start with the Server's wrap hook set, before it serves.
func startWrapped(t *testing.T, opt Options, wrap func(io.Writer) io.Writer) *env {
	t.Helper()
	return startWith(t, opt, func(s *Server) { s.wrap = wrap })
}

// startWith is start with the Server's seams set by setup, before it
// serves.
func startWith(t *testing.T, opt Options, setup func(*Server)) *env {
	t.Helper()
	h, q := hub.New(hub.Options{}), hub.New(hub.Options{})
	srv := New(func(name string) (*hub.Hub, bool) {
		switch name {
		case "s":
			return h, true
		case "q":
			return q, true
		case "nil":
			return nil, true
		}
		return nil, false
	}, opt)
	setup(srv)
	require.NoError(t, srv.Listen("127.0.0.1:0"))
	served := make(chan error, 1)
	go func() { served <- srv.Serve() }()
	t.Cleanup(func() {
		require.NoError(t, srv.Close())
		select {
		case err := <-served:
			assert.ErrorIs(t, err, ErrServerClosed)
		case <-time.After(waitFor):
			t.Error("Serve did not return after Close")
		}
		h.Close()
		q.Close()
	})
	return &env{h: h, srv: srv, addr: srv.Addr().String()}
}

// dial connects a gosrt caller with stream ID id; mod, when set, edits the
// config.
func dial(addr, id string, mod func(*srt.Config)) (srt.Conn, error) {
	cfg := srt.DefaultConfig()
	cfg.StreamId = id
	if mod != nil {
		mod(&cfg)
	}
	return srt.Dial("srt", addr, cfg)
}

// mustDial connects a receiver of live/s that closes with the test.
func mustDial(t *testing.T, addr string) srt.Conn {
	t.Helper()
	c, err := dial(addr, "live/s", nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// capture is what a receiver read before its Read failed or it stopped,
// and the largest single Read: gosrt returns one SRT packet per Read.
type capture struct {
	data []byte
	most int
	err  error
}

// receive reads c in a goroutine until Read fails or stop (when set)
// returns true for the bytes so far; n, when set, tracks the byte count.
func receive(c srt.Conn, n *atomic.Int64, stop func([]byte) bool) <-chan capture {
	out := make(chan capture, 1)
	go func() {
		// Room for the largest test stream up front: a receiver that
		// reallocates while a burst arrives (slowed by the race detector)
		// would overflow its own gosrt read queue.
		data := make([]byte, 0, 8<<20)
		buf := make([]byte, 2048)
		most := 0
		for {
			k, err := c.Read(buf)
			data = append(data, buf[:k]...)
			most = max(most, k)
			if n != nil {
				n.Store(int64(len(data)))
			}
			if err != nil {
				out <- capture{data: data, most: most, err: err}
				return
			}
			if stop != nil && stop(data) {
				out <- capture{data: data, most: most}
				return
			}
		}
	}()
	return out
}

func waitCapture(t *testing.T, ch <-chan capture) capture {
	t.Helper()
	select {
	case c := <-ch:
		return c
	case <-time.After(waitFor):
		t.Fatal("receiver did not finish")
		return capture{}
	}
}

// atLeast stops a receiver at n bytes.
func atLeast(n int) func([]byte) bool { return func(b []byte) bool { return len(b) >= n } }

// ccErrors counts continuity-counter breaks in a TS byte stream: a packet
// with payload whose counter is not its PID's previous one plus one, unless
// it carries the discontinuity indicator. The stream must be whole packets.
func ccErrors(t *testing.T, data []byte) int {
	t.Helper()
	require.Zero(t, len(data)%mpegts.PacketSize, "whole TS packets")
	r := mpegts.NewReader(bytes.NewReader(data))
	last := map[uint16]uint8{}
	errs := 0
	for {
		p, err := r.Next()
		if errors.Is(err, io.EOF) {
			return errs
		}
		require.NoError(t, err)
		if !p.HasPayload {
			continue
		}
		if prev, ok := last[p.PID]; ok && !p.Discontinuity && p.CC != (prev+1)&0x0F {
			errs++
		}
		last[p.PID] = p.CC
	}
}

// withoutNull returns a TS byte stream of whole packets without its null
// packets (PID 0x1FFF): the probes a draining connection is sent, which are
// not the stream's and need not all be delivered before the shutdown.
func withoutNull(t *testing.T, data []byte) []byte {
	t.Helper()
	require.Zero(t, len(data)%mpegts.PacketSize, "whole TS packets")
	out := make([]byte, 0, len(data))
	for p := range slices.Chunk(data, mpegts.PacketSize) {
		if p[1]&0x1F != 0x1F || p[2] != 0xFF {
			out = append(out, p...)
		}
	}
	return out
}

// readBack demuxes a TS byte stream, following PMT changes.
func readBack(t *testing.T, data []byte) []media.Frame {
	t.Helper()
	d, err := ts.NewDemuxerWithOptions(bytes.NewReader(data), ts.DemuxOptions{FollowPMT: true})
	require.NoError(t, err)
	var out []media.Frame
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			return out
		}
		require.NoError(t, err)
		out = append(out, f)
	}
}

func waitStats(t *testing.T, srv *Server, cond func(Stats) bool, msg string) {
	t.Helper()
	require.Eventually(t, func() bool { return cond(srv.Stats()) }, waitFor, 5*time.Millisecond, msg)
}

// play writes pre to the hub, connects a receiver through addr (the
// server's or a proxy's), feeds rest at speed, closes the hub and returns
// everything the receiver read.
func play(t *testing.T, e *env, addr, id string, pre, rest []media.Frame, speed float64, connected func(srt.Conn)) []byte {
	t.Helper()
	return playWith(t, e, addr, id, nil, pre, rest, speed, connected)
}

// playWith is play with the receiver's config edited by mod.
func playWith(t *testing.T, e *env, addr, id string, mod func(*srt.Config), pre, rest []media.Frame, speed float64, connected func(srt.Conn)) []byte {
	t.Helper()
	return playCapture(t, e, addr, id, mod, pre, rest, speed, connected).data
}

// playCapture is playWith returning the receiver's whole capture. It
// returns once the receiver's Read failed, which the server's shutdown
// causes before the server counts the connection's end: a test of Stats'
// Ended counters waits for Conns to reach 0 first.
func playCapture(t *testing.T, e *env, addr, id string, mod func(*srt.Config), pre, rest []media.Frame, speed float64, connected func(srt.Conn)) capture {
	t.Helper()
	for _, f := range pre {
		e.h.Write(f)
	}
	subs := len(e.h.Stats())
	c, err := dial(addr, id, mod)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	// The connection subscribes in its own goroutine, after the handshake:
	// feeding before would lose the cached GOP to the next keyframe.
	require.Eventually(t, func() bool { return len(e.h.Stats()) > subs }, waitFor, time.Millisecond, "subscribed")
	if connected != nil {
		connected(c)
	}
	ch := receive(c, nil, nil)
	<-feed(context.Background(), e.h, rest, speed)
	e.h.Close()
	got := waitCapture(t, ch)
	require.Error(t, got.err, "the server closed the connection")
	return got
}

// raceLatency gives the receiver latency d under the race detector, and
// leaves gosrt's 120 ms otherwise. gosrt's sender tick sends what is due
// every 10 ms, so even a paced burst can overflow a receiver's UDP buffer
// on loopback; the losses are retransmitted, but a receiver slowed by the
// race detector needs more than 120 ms for those repairs.
func raceLatency(d time.Duration) func(*srt.Config) {
	if !raceEnabled {
		return nil
	}
	return func(c *srt.Config) { c.Latency = d }
}

// An address another SRT listener holds is refused, by its own host and by a
// wildcard one, as every other listener of the server refuses it. gosrt
// v0.13.0 bound with SO_REUSEADDR, which for UDP lets both bind: the kernel
// then gave the callers to one of them, and even handed a port in use to a
// listener that asked for any free one (127.0.0.1:0).
func TestListenAddressInUse(t *testing.T) {
	e := start(t, Options{})
	_, port, err := net.SplitHostPort(e.addr)
	require.NoError(t, err)
	for _, addr := range []string{e.addr, "0.0.0.0:" + port, ":" + port} {
		srv := New(nil, Options{})
		err := srv.Listen(addr)
		assert.ErrorIs(t, err, syscall.EADDRINUSE, addr)
		assert.NoError(t, srv.Close())
	}
	// Once the holder is gone, the address is free at once.
	require.NoError(t, e.srv.Close())
	srv := New(nil, Options{})
	require.NoError(t, srv.Listen(e.addr))
	require.NoError(t, srv.Close())
}

// The stream reads back clean: every frame from the cached keyframe on,
// conformant, with unbroken continuity counters; the hub closing ends the
// connection.
func TestSRTPlay(t *testing.T) {
	e := start(t, Options{})
	frames := looped(t, "h264_aac.ts", 2)
	gop, rest := splitAtKey(frames, 2)
	data := play(t, e, e.addr, "live/s", gop, rest, 4, func(srt.Conn) {
		waitStats(t, e.srv, func(s Stats) bool { return s.Conns == 1 }, "connection counted")
	})
	got := readBack(t, data)
	require.NotEmpty(t, got)
	assert.Nil(t, conform.CheckFrames(got, conform.FrameOptions{}))
	assert.Zero(t, ccErrors(t, data))
	assert.Equal(t, countKind(frames, media.KindVideo), countKind(got, media.KindVideo))
	assert.Equal(t, countKind(frames, media.KindAudio), countKind(got, media.KindAudio))
	waitStats(t, e.srv, func(s Stats) bool { return s.EndedHubClosed == 1 }, "ended by the hub")
	st := e.srv.Stats()
	assert.Zero(t, st.Conns)
	assert.Equal(t, uint64(len(frames)), st.Frames)
	assert.Zero(t, st.Rejected)
}

// Both stream ID forms play, with or without the optional keys; unknown keys
// are ignored and the app follows Options.App.
func TestSRTStreamID(t *testing.T) {
	for _, tc := range []struct {
		app string
		ids []string
	}{
		{"", []string{
			"live/s", "#!::r=live/s", "#!::r=live/s,m=request", "#!::m=request,t=stream,r=live/s",
			"#!::u=bob,r=live/s,h=example.com,s=abc",
		}},
		{"/tv/", []string{"tv/s", "#!::r=tv/s,m=request"}},
	} {
		t.Run("app "+tc.app, func(t *testing.T) {
			e := start(t, Options{App: tc.app})
			frames := looped(t, "h264_aac.ts", 8)
			gop, rest := splitAtKey(frames, 2)
			for _, f := range gop {
				e.h.Write(f)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := feed(ctx, e.h, rest, 4)
			for _, id := range tc.ids {
				c, err := dial(e.addr, id, nil)
				require.NoError(t, err, id)
				got := waitCapture(t, receive(c, nil, atLeast(20*mpegts.PacketSize)))
				require.NoError(t, got.err, id)
				assert.Equal(t, byte(0x47), got.data[0], id)
				_ = c.Close()
			}
			cancel()
			<-done
		})
	}
}

func TestParseStreamID(t *testing.T) {
	for id, want := range map[string]struct {
		res string
		ok  bool
	}{
		"live/s":                     {"live/s", true},
		"#!::r=live/s":               {"live/s", true},
		"#!::r=live/s,m=request":     {"live/s", true},
		"#!::t=stream,r=a/b,x=y":     {"a/b", true},
		"#!::r=live/s,m=publish":     {"", false},
		"#!::m=bidirectional,r=a/b":  {"", false},
		"#!::r=live/s,t=file":        {"", false},
		"#!::r=live/s,t=auth":        {"", false},
		"":                           {"", false},
		"#!::m=request":              {"", true},
		"#!::":                       {"", true},
		"#!::r=live/s,junk,u=a=b":    {"live/s", true},
		"#!::r=live/s,M=publish":     {"live/s", true}, // keys are case-sensitive: M is unknown
		"#!:r=live/s":                {"#!:r=live/s", true},
		"#!::r=live/s,m=request,m=x": {"", false},
	} {
		res, _, ok := parseStreamID(id)
		assert.Equal(t, want.ok, ok, "%q", id)
		if want.ok {
			assert.Equal(t, want.res, res, "%q", id)
		}
	}
}

// refusalCases are requests that an env refuses, whatever its Options.
var refusalCases = []struct {
	name, id string
	mod      func(*srt.Config)
	mode     bool // counted as a mode refusal, else an unknown stream
}{
	{"publish", "#!::r=live/s,m=publish", nil, true},
	{"file", "#!::r=live/s,t=file", nil, true},
	{"empty", "", nil, true},
	{"encrypted", "live/s", func(c *srt.Config) { c.Passphrase = "0123456789abcdef" }, true},
	{"unknown", "live/nope", nil, false},
	{"unknown access control", "#!::r=live/nope,m=request", nil, false},
	{"not live", "live/q", nil, false},
	{"nil hub", "live/nil", nil, false},
	{"other app", "tv/s", nil, false},
	{"no resource", "#!::m=request", nil, false},
	{"nested name", "live/s/x", nil, false},
	{"no name", "live/", nil, false},
}

// Every refusal looks the same to the caller: "connection rejected" with
// one reason, whatever the cause.
func TestSRTRejects(t *testing.T) {
	e := start(t, Options{})
	gop, _ := splitAtKey(looped(t, "h264_aac.ts", 1), 2)
	for _, f := range gop {
		e.h.Write(f)
	}
	require.True(t, e.h.Live())
	cases := refusalCases
	var first string
	for _, tc := range cases {
		_, err := dial(e.addr, tc.id, tc.mod)
		require.Error(t, err, tc.name)
		assert.Contains(t, err.Error(), "connection rejected", tc.name)
		if first == "" {
			first = err.Error()
		}
		assert.Equal(t, first, err.Error(), "%s: the same reason for every refusal", tc.name)
	}
	st := e.srv.Stats()
	// A caller that retransmits its request after a refusal may be counted
	// twice.
	assert.GreaterOrEqual(t, st.RejectedMode, uint64(4))
	assert.GreaterOrEqual(t, st.RejectedUnknown, uint64(len(cases)-4))
	assert.Equal(t, st.Rejected, st.RejectedMode+st.RejectedUnknown+st.RejectedCaps+st.RejectedMSS)
	assert.Zero(t, st.RejectedCaps)
	assert.Zero(t, st.RejectedMSS)
	assert.Zero(t, st.Conns)
}

func TestSRTCaps(t *testing.T) {
	for _, tc := range []struct {
		name string
		opt  Options
		n    int
	}{
		{"per stream", Options{MaxPerStream: 2}, 2},
		{"per listener", Options{MaxPerListener: 1}, 1},
		{"per IP", Options{MaxPerIP: 3}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := start(t, tc.opt)
			gop, _ := splitAtKey(looped(t, "h264_aac.ts", 1), 2)
			for _, f := range gop {
				e.h.Write(f)
			}
			conns := make([]srt.Conn, tc.n)
			for i := range conns {
				conns[i] = mustDial(t, e.addr)
			}
			_, err := dial(e.addr, "live/s", nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "connection rejected")
			st := e.srv.Stats()
			assert.Positive(t, st.RejectedCaps)
			assert.Equal(t, st.Rejected, st.RejectedCaps)
			assert.Equal(t, uint64(tc.n), st.Conns)

			// A receiver that leaves frees its slot.
			_ = conns[0].Close()
			waitStats(t, e.srv, func(s Stats) bool { return s.EndedGone == 1 && s.Conns == uint64(tc.n-1) }, "slot freed")
			mustDial(t, e.addr)
		})
	}
}

func TestPeerKey(t *testing.T) {
	udp := func(s string) net.Addr { return net.UDPAddrFromAddrPort(netip.MustParseAddrPort(s)) }
	assert.Equal(t, "192.0.2.1", peerKey(udp("192.0.2.1:9000")))
	assert.Equal(t, "192.0.2.1", peerKey(udp("[::ffff:192.0.2.1]:9000")))
	assert.Equal(t, peerKey(udp("[2001:db8:1:2::1]:1")), peerKey(udp("[2001:db8:1:2:ffff::9]:2")), "one /64")
	assert.NotEqual(t, peerKey(udp("[2001:db8:1:2::1]:1")), peerKey(udp("[2001:db8:1:3::1]:1")))
	assert.Equal(t, "2001:db8:1:2::/64", peerKey(udp("[2001:db8:1:2::1]:1")))
	assert.Equal(t, "host", peerKey(fakeAddr("host:1")))
	assert.Equal(t, "nonsense", peerKey(fakeAddr("nonsense")))
}

type fakeAddr string

func (a fakeAddr) Network() string { return "udp" }
func (a fakeAddr) String() string  { return string(a) }

// A receiver that joins mid-GOP starts at the cached keyframe, after the
// tables.
func TestSRTJoinsAtKeyframe(t *testing.T) {
	e := start(t, Options{})
	frames := looped(t, "h264_aac.ts", 2)
	head, rest := splitAtKey(frames, 3)
	_, second := splitAtKey(head, 2) // the second GOP, cached when we join
	half := len(second) / 2
	pre := head[:len(head)-len(second)+half]
	data := play(t, e, e.addr, "live/s", pre, append(head[len(pre):len(head):len(head)], rest...), 4, nil)
	pkts := mpegts.NewReader(bytes.NewReader(data))
	p, err := pkts.Next()
	require.NoError(t, err)
	assert.Equal(t, uint16(0), p.PID, "PAT first")
	got := readBack(t, data)
	var video []media.Frame
	for _, f := range got {
		if f.Kind() == media.KindVideo {
			video = append(video, f)
		}
	}
	require.NotEmpty(t, video)
	assert.True(t, video[0].Key)
	assert.Equal(t, countKind(second, media.KindVideo)+countKind(rest, media.KindVideo), len(video),
		"every video frame from the cached keyframe on")
	assert.Zero(t, ccErrors(t, data))
}

// A receiver that vanishes (its socket gone, no SRT shutdown) while the hub
// is quiet is ended within the peer idle timeout, and its cap slot freed.
func TestSRTViewerGoneDuringOutage(t *testing.T) {
	// Above the 1 s at which an idle gosrt receiver repeats its ACK, its
	// only traffic until data comes.
	const idle = 2 * time.Second
	e := start(t, Options{PeerIdleTimeout: idle, MaxPerIP: 1})
	frames := looped(t, "h264_aac.ts", 2)
	gop, rest := splitAtKey(frames, 2)
	for _, f := range gop {
		e.h.Write(f)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := feed(ctx, e.h, rest, 1)
	p := newProxy(t, e.addr)
	c := mustDial(t, p.Addr())
	got := waitCapture(t, receive(c, nil, atLeast(50*mpegts.PacketSize)))
	require.NoError(t, got.err)
	cancel() // the outage: the hub goes quiet
	<-done
	p.Close() // the receiver's socket is gone: its shutdown reaches no one
	_ = c.Close()
	t0 := time.Now()
	waitStats(t, e.srv, func(s Stats) bool { return s.EndedGone == 1 }, "ended as gone")
	assert.Less(t, time.Since(t0), idle+time.Second, "within the idle timeout")
	st := e.srv.Stats()
	assert.Zero(t, st.Conns)
	assert.Zero(t, st.EndedStalled)
	mustDial(t, e.addr) // the per-IP slot is free again
}

// A receiver behind a link slower than the stream is ended as stalled after
// StallTimeout; another receiver goes on untouched and the hub never waits.
func TestSRTStalledReceiverEnded(t *testing.T) {
	e := start(t, Options{StallTimeout: time.Second})
	frames := looped(t, "h264_aac.ts", 4)
	gop, rest := splitAtKey(frames, 2)
	for _, f := range gop {
		e.h.Write(f)
	}
	good := mustDial(t, e.addr)
	var goodN atomic.Int64
	goodCh := receive(good, &goodN, nil)
	p := newProxy(t, e.addr)
	p.Throttle(15_000, 4*time.Second) // about a seventh of the stream at speed 2
	bad := mustDial(t, p.Addr())
	receive(bad, nil, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := feed(ctx, e.h, rest, 2)
	waitStats(t, e.srv, func(s Stats) bool { return s.EndedStalled == 1 }, "the slow receiver ended as stalled")
	st := e.srv.Stats()
	assert.Equal(t, uint64(1), st.Conns, "the other receiver remains")
	n0 := goodN.Load()
	require.Eventually(t, func() bool { return goodN.Load() > n0+100*mpegts.PacketSize }, waitFor, 10*time.Millisecond,
		"the other receiver goes on")
	cancel()
	assert.Less(t, <-done, 100*time.Millisecond, "hub writes never block")
	e.h.Close()
	g := waitCapture(t, goodCh)
	assert.Zero(t, ccErrors(t, g.data), "the other receiver lost nothing")
	assert.Nil(t, conform.CheckFrames(readBack(t, g.data), conform.FrameOptions{}))
	assert.Zero(t, e.srv.Stats().EndedGone)
}

// fakeConn copies gosrt's Write: bytes are appended to a buffer that is cut
// into payload-sized chunks (payload bytes, 0 meaning payloadSize), and a
// chunk that finds the send queue full is consumed and discarded (0,
// io.EOF), leaving any rest of the call's bytes in the buffer. Every
// every-th chunk finds the queue full.
type fakeConn struct {
	every, payload     int
	buf, got           bytes.Buffer
	chunks, fails      int
	calls, empty, most int
}

func (f *fakeConn) Write(b []byte) (int, error) {
	f.calls++
	if len(b) == 0 {
		f.empty++
	}
	f.most = max(f.most, len(b))
	f.buf.Write(b)
	for {
		size := f.payload
		if size == 0 {
			size = payloadSize
		}
		chunk := f.buf.Next(size)
		if len(chunk) == 0 {
			return 0, io.EOF // gosrt: reading an empty buffer
		}
		f.chunks++
		if f.every > 0 && f.chunks%f.every == 0 {
			f.fails++
			return 0, io.EOF
		}
		f.got.Write(chunk)
		if f.buf.Len() == 0 {
			return len(b), nil
		}
	}
}

// tsBytes returns n TS packets, each one distinct.
func tsBytes(n int) []byte {
	out := make([]byte, 0, n*mpegts.PacketSize)
	for i := range n {
		p := make([]byte, mpegts.PacketSize)
		p[0] = 0x47
		p[1], p[2] = 0x01, 0x00
		p[3] = 0x10 | byte(i&0x0F)
		p[4], p[5], p[6] = byte(i>>16), byte(i>>8), byte(i)
		out = append(out, p...)
	}
	return out
}

// The write wrapper retries the very chunk gosrt discarded, so the bytes
// that reach the queue are exactly the bytes written; it never hands gosrt
// more than one payload or an empty slice.
func TestSRTWriterRetryExact(t *testing.T) {
	t.Run("retry", func(t *testing.T) {
		for _, every := range []int{2, 3, 7} {
			ctx, cancel := context.WithCancelCause(context.Background())
			f := &fakeConn{every: every}
			var full atomic.Uint64
			w := newWriter(ctx, cancel, f, payloadSize, time.Second, &full)
			data := tsBytes(1500)
			sizes := []int{1, 7, 8, 13, 40, 2, 100, 3}
			for off, i := 0, 0; off < len(data); i++ {
				n := min(sizes[i%len(sizes)]*mpegts.PacketSize, len(data)-off)
				k, err := w.Write(data[off : off+n])
				require.NoError(t, err)
				require.Equal(t, n, k)
				off += n
			}
			require.True(t, bytes.Equal(data, f.got.Bytes()), "every %d: no duplicate or missing packet", every)
			assert.LessOrEqual(t, f.most, payloadSize)
			assert.Zero(t, f.empty)
			assert.Positive(t, f.fails)
			assert.Equal(t, uint64(f.fails), full.Load(), "every full queue counted")
			require.NoError(t, w.SetWriteDeadline(time.Now()))
			require.NoError(t, w.Flush())
			k, err := w.Write(nil)
			require.NoError(t, err)
			assert.Zero(t, k)
			assert.Zero(t, f.empty, "an empty write never reaches gosrt")
			cancel(nil)
		}
	})
	t.Run("stalled", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		f := &fakeConn{every: 1}
		var full atomic.Uint64
		w := newWriter(ctx, cancel, f, payloadSize, 50*time.Millisecond, &full)
		t0 := time.Now()
		_, err := w.Write(tsBytes(7))
		require.ErrorIs(t, err, errStalled)
		assert.GreaterOrEqual(t, time.Since(t0), 50*time.Millisecond)
		require.ErrorIs(t, context.Cause(ctx), errStalled)
		assert.Equal(t, uint64(1), full.Load(), "one full queue, retried")
		assert.Greater(t, f.calls, 2)
	})
	t.Run("connection done", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		f := &fakeConn{every: 1}
		var full atomic.Uint64
		w := newWriter(ctx, cancel, f, payloadSize, time.Minute, &full)
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel(errGone)
		}()
		_, err := w.Write(tsBytes(7))
		require.ErrorIs(t, err, errGone)
		_, err = w.Write(tsBytes(7))
		require.ErrorIs(t, err, errGone, "io.EOF once the connection is done is its end")
	})
	t.Run("other error", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		boom := errors.New("boom")
		var full atomic.Uint64
		w := newWriter(ctx, cancel, writerFunc(func([]byte) (int, error) { return 0, boom }), payloadSize, time.Minute, &full)
		_, err := w.Write(tsBytes(1))
		require.ErrorIs(t, err, boom)
	})
	t.Run("paced", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		f := &fakeConn{}
		var full atomic.Uint64
		w := newWriter(ctx, cancel, f, payloadSize, time.Minute, &full)
		data := bytes.Repeat(tsBytes(7), 4*pacePackets+1) // 4 windows full, one more packet
		t0 := time.Now()
		_, err := w.Write(data)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, time.Since(t0), 4*paceWindow-time.Millisecond, "at most 256 packets per 5 ms")
		assert.True(t, bytes.Equal(data, f.got.Bytes()))
	})
	t.Run("no write after the connection ended", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		f := &fakeConn{}
		var full atomic.Uint64
		w := newWriter(ctx, cancel, f, payloadSize, time.Minute, &full)
		cancel(errShutdown)
		_, err := w.Write(tsBytes(7))
		require.ErrorIs(t, err, errShutdown)
		assert.Zero(t, f.calls)
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func TestStallMonitor(t *testing.T) {
	t0 := time.Unix(0, 0)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	t.Run("drops above 5 percent", func(t *testing.T) {
		m := stallMonitor{window: time.Second}
		assert.False(t, m.add(at(0), sample{}))
		assert.False(t, m.add(at(500), sample{sent: 500, drop: 50, acks: 10}), "the window is not covered yet")
		assert.True(t, m.add(at(1000), sample{sent: 1000, drop: 51, acks: 20}))
	})
	t.Run("drops at 5 percent", func(t *testing.T) {
		m := stallMonitor{window: time.Second}
		m.add(at(0), sample{})
		assert.False(t, m.add(at(1000), sample{sent: 1000, drop: 50, acks: 20}))
	})
	t.Run("no ack while sending", func(t *testing.T) {
		m := stallMonitor{window: time.Second}
		m.add(at(0), sample{sent: 10, acks: 5})
		m.add(at(500), sample{sent: 20, acks: 5})
		assert.True(t, m.add(at(1000), sample{sent: 30, acks: 5}))
	})
	t.Run("nothing sent", func(t *testing.T) {
		m := stallMonitor{window: time.Second}
		m.add(at(0), sample{sent: 10, drop: 0, acks: 5})
		assert.False(t, m.add(at(1000), sample{sent: 10, drop: 9, acks: 5}), "an outage is not a stall")
	})
	t.Run("sliding window", func(t *testing.T) {
		m := stallMonitor{window: time.Second}
		m.add(at(0), sample{})
		m.add(at(500), sample{sent: 100, drop: 100, acks: 1})
		m.add(at(1000), sample{sent: 200, drop: 100, acks: 2}) // 50 % over the window: stalled
		m = stallMonitor{window: time.Second}
		m.add(at(0), sample{sent: 0, drop: 0, acks: 0})
		m.add(at(500), sample{sent: 100, drop: 100, acks: 1})
		assert.False(t, m.add(at(1000), sample{sent: 2100, drop: 100, acks: 2}), "5 % or less")
		assert.False(t, m.add(at(1500), sample{sent: 4100, drop: 100, acks: 3}), "the old drops left the window")
		assert.Len(t, m.samples, 3, "older samples are forgotten")
	})
}

// SRT repairs a lossy link: through 2 % loss each way the TS reads back
// clean, and the receiver saw retransmissions.
func TestSRTLossyLink(t *testing.T) {
	e := start(t, Options{})
	frames := looped(t, "h264_aac.ts", 2)
	gop, rest := splitAtKey(frames, 2)
	p := newProxy(t, e.addr)
	var rc srt.Conn
	data := playWith(t, e, p.Addr(), "#!::r=live/s", raceLatency(500*time.Millisecond), gop, rest, 3, func(c srt.Conn) {
		rc = c
		p.SetLoss(0.02)
		time.AfterFunc(5*time.Second, func() { p.SetLoss(0) }) // the shutdown gets through
	})
	assert.Zero(t, ccErrors(t, data))
	got := readBack(t, data)
	assert.Nil(t, conform.CheckFrames(got, conform.FrameOptions{}))
	assert.Equal(t, countKind(frames, media.KindVideo), countKind(got, media.KindVideo))
	var st srt.Statistics
	rc.Stats(&st)
	assert.Positive(t, st.Accumulated.PktRecvRetrans, "losses repaired by retransmission")
}

// The last packets of a stream that ends are repaired when lost: a receiver
// learns of a loss only from a later packet, and after the last frame the
// drain's probes are those packets. Every data packet of the stream's tail,
// from its last video frame on, is dropped once; the receiver still reads
// the stream byte-exact, by retransmission.
func TestSRTTailLossRepaired(t *testing.T) {
	var mu sync.Mutex
	var sent bytes.Buffer
	writes := 0
	e := startWrapped(t, Options{}, func(w io.Writer) io.Writer {
		return writerFunc(func(b []byte) (int, error) {
			n, err := w.Write(b)
			if err == nil {
				mu.Lock()
				sent.Write(b[:n])
				writes++
				mu.Unlock()
			}
			return n, err
		})
	})
	written := func() (int, int) {
		mu.Lock()
		defer mu.Unlock()
		return sent.Len(), writes
	}
	frames := looped(t, "h264_aac.ts", 1)
	gop, rest := splitAtKey(frames, 2)
	i := len(rest) - 1
	for rest[i].Kind() != media.KindVideo {
		i--
	}
	body, tail := rest[:i], rest[i:]
	for _, f := range gop {
		e.h.Write(f)
	}
	p := newProxy(t, e.addr)
	// A second of latency leaves the repair time under the race detector
	// and load: the subject is that it happens, not how fast.
	c, err := dial(p.Addr(), "live/s", func(c *srt.Config) { c.Latency = time.Second })
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	require.Eventually(t, func() bool { return len(e.h.Stats()) == 1 }, waitFor, time.Millisecond, "subscribed")
	var n atomic.Int64
	ch := receive(c, &n, nil)
	<-feed(context.Background(), e.h, body, 2)
	require.Eventually(t, func() bool { b, _ := written(); return n.Load() == int64(b) }, waitFor, time.Millisecond,
		"the stream before its tail delivered")
	b0, w0 := written()
	p.SetDropData(true)
	for _, f := range tail {
		e.h.Write(f)
	}
	require.Eventually(t, func() bool {
		b, w := written()
		return b > b0 && p.DataDrops() >= int64(w-w0)
	}, waitFor, time.Millisecond, "the tail's packets dropped")
	p.SetDropData(false)
	e.h.Close()
	got := waitCapture(t, ch)
	require.Error(t, got.err, "the server closed the connection")
	mu.Lock()
	want := slices.Clone(sent.Bytes())
	mu.Unlock()
	read := withoutNull(t, got.data)
	require.True(t, bytes.Equal(want, read), "byte-exact: sent %d B, read %d B", len(want), len(read))
	assert.Equal(t, countKind(frames, media.KindVideo), countKind(readBack(t, got.data), media.KindVideo))
	var st srt.Statistics
	c.Stats(&st)
	assert.GreaterOrEqual(t, st.Accumulated.PktRecvRetrans, uint64(p.DataDrops()), "the tail repaired by retransmission")
}

// A join on a GOP whose keyframe is over 2 MB arrives whole: the replay is
// paced, so the receiver's queue never overflows, and the viewer is not
// ended.
func TestSRTBurstJoin(t *testing.T) {
	e := start(t, Options{})
	pre, rest := burstFrames(t)
	data := playWith(t, e, e.addr, "live/s", raceLatency(time.Second), pre, rest, 2, nil)
	assert.Zero(t, ccErrors(t, data), "no continuity break at the receiver")
	got := readBack(t, data)
	require.Len(t, got, 100)
	size := 0
	for _, d := range got[0].Data {
		size += len(d)
	}
	assert.GreaterOrEqual(t, size, burstKeyframe)
	waitStats(t, e.srv, func(s Stats) bool { return s.Conns == 0 }, "connection ended")
	st := e.srv.Stats()
	assert.Zero(t, st.EndedStalled)
	assert.Equal(t, uint64(1), st.EndedHubClosed)
}

// chunkSize keeps an SRT packet's 7 TS packets while the connection's
// payload (gosrt's MSS less 44) holds them, else the whole TS packets that
// fit; fewer than 4 refuse the connection (0).
func TestChunkSize(t *testing.T) {
	for _, tc := range []struct {
		mss  uint64
		want int
	}{
		{1500, payloadSize},
		{1360, payloadSize},
		{1359, 6 * mpegts.PacketSize},
		{1200, 6 * mpegts.PacketSize},
		{796, 4 * mpegts.PacketSize},
		{795, 0},
		{76, 0},
		{0, 0},
	} {
		assert.Equal(t, tc.want, chunkSize(tc.mss), "MSS %d", tc.mss)
	}
}

// With a payload of 1156 bytes (a caller's MSS of 1200), gosrt splits a
// 1316-byte Write over two packets, and a full queue on the second makes
// the retry repeat the first; chunks of the whole TS packets that fit one
// payload keep every Write one packet, queued whole or not at all.
func TestSRTWriterLowMSS(t *testing.T) {
	size := chunkSize(1200)
	for _, every := range []int{2, 3, 7} {
		ctx, cancel := context.WithCancelCause(context.Background())
		f := &fakeConn{every: every, payload: 1200 - 44}
		var full atomic.Uint64
		w := newWriter(ctx, cancel, f, size, time.Second, &full)
		data := tsBytes(1500)
		sizes := []int{1, 7, 8, 13, 40, 2, 100, 3}
		for off, i := 0, 0; off < len(data); i++ {
			n := min(sizes[i%len(sizes)]*mpegts.PacketSize, len(data)-off)
			k, err := w.Write(data[off : off+n])
			require.NoError(t, err)
			require.Equal(t, n, k)
			off += n
		}
		require.True(t, bytes.Equal(data, f.got.Bytes()), "every %d: no duplicate or missing packet", every)
		assert.Equal(t, size, f.most)
		assert.Equal(t, f.calls, f.chunks, "every %d: one gosrt packet per Write", every)
		assert.Positive(t, f.fails)
		cancel(nil)
	}
}

// recorder stands between a connection's writer and gosrt: it records the
// bytes gosrt took and the largest Write, and answers every every-th Write
// as gosrt answers a full send queue (0, io.EOF, the bytes dropped) without
// passing it on, so that retries happen on demand.
type recorder struct {
	w     io.Writer
	every int

	mu                 sync.Mutex
	calls, most, fails int
	got                bytes.Buffer
}

func (r *recorder) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.most = max(r.most, len(b))
	if r.calls%r.every == 0 {
		r.fails++
		return 0, io.EOF
	}
	n, err := r.w.Write(b)
	if err == nil {
		r.got.Write(b[:n])
	}
	return n, err
}

// A burst join with full-queue retries reaches a receiver byte-exact, at the
// default MSS and at an MSS of 1200, where the connection's chunks shrink
// to 6 TS packets so that each Write stays one SRT packet.
func TestSRTLowMSS(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mss   uint32
		chunk int
	}{
		{"default MSS", 0, payloadSize},
		{"MSS 1200", 1200, 6 * mpegts.PacketSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recs := make(chan *recorder, 1)
			e := startWrapped(t, Options{}, func(w io.Writer) io.Writer {
				r := &recorder{w: w, every: 5}
				recs <- r
				return r
			})
			mod := func(c *srt.Config) {
				if tc.mss > 0 {
					c.MSS, c.PayloadSize = tc.mss, tc.mss-44
				}
				if raceEnabled {
					c.Latency = time.Second
				}
			}
			pre, rest := burstFrames(t)
			got := playCapture(t, e, e.addr, "live/s", mod, pre, rest, 2, nil)
			waitStats(t, e.srv, func(s Stats) bool { return s.Conns == 0 }, "connection ended")
			r := <-recs
			r.mu.Lock()
			defer r.mu.Unlock()
			assert.Positive(t, r.fails)
			st := e.srv.Stats()
			assert.GreaterOrEqual(t, st.SendQueueFull, uint64(r.fails), "every full queue retried")
			assert.Equal(t, tc.chunk, r.most, "the connection's chunk size")
			assert.Equal(t, tc.chunk, got.most, "one chunk per SRT packet")
			require.True(t, bytes.Equal(r.got.Bytes(), withoutNull(t, got.data)), "byte-exact: no duplicated or missing bytes")
			assert.Zero(t, ccErrors(t, got.data), "no continuity break at the receiver")
			require.Len(t, readBack(t, got.data), 100)
			assert.Zero(t, st.EndedStalled)
			assert.Equal(t, uint64(1), st.EndedHubClosed)
		})
	}
}

// A caller whose MSS leaves room for fewer than 4 TS packets per SRT packet
// completes gosrt's handshake, which decides the MSS, and is then closed at
// once and counted as refused; a caller at 4 packets is served.
func TestSRTRefusesSmallMSS(t *testing.T) {
	e := start(t, Options{})
	gop, rest := splitAtKey(looped(t, "h264_aac.ts", 1), 2)
	for _, f := range gop {
		e.h.Write(f)
	}
	mss := func(n uint32) func(*srt.Config) {
		return func(c *srt.Config) { c.MSS, c.PayloadSize = n, n-44 }
	}
	c, err := dial(e.addr, "live/s", mss(795))
	require.NoError(t, err, "gosrt completes the handshake")
	t.Cleanup(func() { _ = c.Close() })
	got := waitCapture(t, receive(c, nil, nil))
	require.Error(t, got.err, "closed by the server")
	assert.Empty(t, got.data)
	waitStats(t, e.srv, func(s Stats) bool { return s.RejectedMSS == 1 && s.Conns == 0 }, "refused")
	st := e.srv.Stats()
	assert.Equal(t, uint64(1), st.Rejected)
	assert.Zero(t, st.EndedGone+st.EndedShutdown+st.EndedStalled+st.EndedError, "never served")

	more := playCapture(t, e, e.addr, "live/s", mss(796), nil, rest, 4, nil)
	assert.Equal(t, 4*mpegts.PacketSize, more.most, "4 TS packets per SRT packet")
	assert.Zero(t, ccErrors(t, more.data))
	assert.Equal(t, uint64(1), e.srv.Stats().RejectedMSS)
}

// burstKeyframe is the size of the keyframe burstFrames starts with.
const burstKeyframe = 2_300_000

// burstFrames returns a synthetic H.264 GOP whose keyframe is over 2 MB, to
// be cached before a join (pre), and 75 small frames after it (rest).
func burstFrames(t *testing.T) (pre, rest []media.Frame) {
	t.Helper()
	h264 := configOf(t, "h264_aac.ts", media.CodecH264)
	frame := func(i, size int, key bool) media.Frame {
		data := make([]byte, size)
		data[0] = 0x41
		if key {
			data[0] = 0x65
		}
		for j := 1; j < size; j++ {
			data[j] = byte(j*7 + i)
		}
		dts := int64(i) * 3600
		return media.Frame{Track: 0, Config: h264, PTS: dts, DTS: dts, Key: key, Data: [][]byte{data}, Epoch: 1}
	}
	pre = make([]media.Frame, 0, 25)
	rest = make([]media.Frame, 0, 75)
	for i := range 25 {
		size := 2000
		if i == 0 {
			size = burstKeyframe
		}
		pre = append(pre, frame(i, size, i == 0))
	}
	for i := 25; i < 100; i++ {
		rest = append(rest, frame(i, 2000, i%25 == 0))
	}
	return pre, rest
}

// A codec change on a configured track ends the connection.
func TestSRTCodecChangeEnds(t *testing.T) {
	e := start(t, Options{})
	frames := looped(t, "h264_aac.ts", 1)
	gop, rest := splitAtKey(frames, 2)
	for _, f := range gop {
		e.h.Write(f)
	}
	c := mustDial(t, e.addr)
	ch := receive(c, nil, nil)
	<-feed(context.Background(), e.h, rest[:len(rest)/2], 4)
	last := rest[len(rest)/2-1].DTS + 3600
	h265 := configOf(t, "h265_aac51.ts", media.CodecH265)
	e.h.Write(media.Frame{Track: 0, Config: h265, PTS: last, DTS: last, Key: true, Data: [][]byte{{0x26, 1}}, Epoch: 1})
	waitStats(t, e.srv, func(s Stats) bool { return s.EndedCodecChange == 1 }, "ended by the codec change")
	got := waitCapture(t, ch)
	require.Error(t, got.err, "the server closed the connection")
	assert.NotEmpty(t, readBack(t, got.data))
}

// A connection to a stream whose video MPEG-TS cannot carry gets the audio,
// and says so once in the log.
func TestSRTWarnsOfLeftOutTrack(t *testing.T) {
	var logs bytes.Buffer // read once the server has closed
	e := start(t, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	frames := looped(t, "h264_aac.ts", 1)
	for i := range frames {
		if frames[i].Kind() == media.KindVideo {
			frames[i].Config = &media.TrackConfig{Codec: media.CodecAV1}
		}
	}
	gop, rest := splitAtKey(frames, 2)
	for _, f := range gop {
		e.h.Write(f)
	}
	c := mustDial(t, e.addr)
	ch := receive(c, nil, nil)
	<-feed(context.Background(), e.h, rest, 4)
	e.h.Close()
	got := readBack(t, waitCapture(t, ch).data)
	assert.Zero(t, countKind(got, media.KindVideo))
	assert.Positive(t, countKind(got, media.KindAudio))
	require.NoError(t, e.srv.Close())
	assert.Equal(t, 1, strings.Count(logs.String(), "level=WARN"), logs.String())
	assert.Contains(t, logs.String(), "output=srt stream=s codec=av1")
}

// ffprobe reads both codec pairs over SRT, with the access-control stream
// ID. The ID goes in libsrt's streamid option rather than the URL: ffmpeg
// 6.1 passes a URL's streamid query value on undecoded (a percent-encoded
// #!::r=live/s,m=request arrives as %23%21%3A%3A...), where ffmpeg 8
// decodes it, and the option is passed on verbatim by both.
func TestSRTFFprobe(t *testing.T) {
	ffprobe := testpeer.Require(t, "ffprobe", "srt")
	for _, tc := range []struct {
		fixture string
		want    map[string]string
	}{
		{"h264_aac.ts", map[string]string{"video": "h264 320x240", "audio": "aac 48000"}},
		{"h265_aac51.ts", map[string]string{"video": "hevc 320x240", "audio": "aac 44100"}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			e := start(t, Options{})
			frames := looped(t, tc.fixture, 4)
			gop, rest := splitAtKey(frames, 2)
			for _, f := range gop {
				e.h.Write(f)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := feed(ctx, e.h, rest, 2)
			u := fmt.Sprintf("srt://%s", e.addr)
			pctx, pcancel := context.WithTimeout(ctx, 20*time.Second)
			defer pcancel()
			cmd := exec.CommandContext(pctx, ffprobe, "-v", "error", "-streamid", "#!::r=live/s,m=request", "-show_entries",
				"stream=codec_name,codec_type,width,height,sample_rate", "-of", "json", u)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			require.NoError(t, err, "ffprobe stdout %q stderr %q; server %+v", out, stderr.String(), e.srv.Stats())
			var probe struct {
				Streams []struct {
					CodecName  string `json:"codec_name"`
					CodecType  string `json:"codec_type"`
					Width      int    `json:"width"`
					Height     int    `json:"height"`
					SampleRate string `json:"sample_rate"`
				} `json:"streams"`
			}
			require.NoError(t, json.Unmarshal(out, &probe))
			got := map[string]string{}
			for _, s := range probe.Streams {
				switch s.CodecType {
				case "video":
					got["video"] = fmt.Sprintf("%s %dx%d", s.CodecName, s.Width, s.Height)
				case "audio":
					got["audio"] = s.CodecName + " " + s.SampleRate
				}
			}
			assert.Equal(t, tc.want, got)
			cancel()
			<-done
		})
	}
}

// The server's own errors and lifecycle.
func TestSRTServerLifecycle(t *testing.T) {
	srv := New(func(string) (*hub.Hub, bool) { return nil, false }, Options{})
	assert.Nil(t, srv.Addr())
	require.Error(t, srv.Serve(), "Serve before Listen")
	require.Error(t, srv.Listen("127.0.0.1:99999"))
	require.NoError(t, srv.Listen("127.0.0.1:0"))
	require.Error(t, srv.Listen("127.0.0.1:0"), "one listener per server")
	served := make(chan error, 1)
	go func() { served <- srv.Serve() }()
	require.NoError(t, srv.Close())
	require.ErrorIs(t, <-served, ErrServerClosed)
	require.NoError(t, srv.Close(), "idempotent")
	require.ErrorIs(t, srv.Serve(), ErrServerClosed)
	require.ErrorIs(t, srv.Listen("127.0.0.1:0"), ErrServerClosed)

	// Close ends the connections being served, as shutdown.
	e := start(t, Options{})
	gop, _ := splitAtKey(looped(t, "h264_aac.ts", 1), 2)
	for _, f := range gop {
		e.h.Write(f)
	}
	var wg sync.WaitGroup
	for range 3 {
		c := mustDial(t, e.addr)
		ch := receive(c, nil, nil)
		wg.Go(func() { <-ch })
	}
	waitStats(t, e.srv, func(s Stats) bool { return s.Conns == 3 }, "three connections")
	require.NoError(t, e.srv.Close())
	st := e.srv.Stats()
	assert.Equal(t, uint64(3), st.EndedShutdown)
	assert.Zero(t, st.Conns)
	wg.Wait()
	_, err := dial(e.addr, "live/s", func(c *srt.Config) { c.ConnectionTimeout = 300 * time.Millisecond })
	require.Error(t, err)
}

func TestBucketRate(t *testing.T) {
	const ceiling = float64(pacePackets*payloadSize) / 0.005 // bytes per second
	assert.InDelta(t, 2e6/8, bucketRate(0), 1e-6, "2 Mbit/s floor")
	assert.InDelta(t, 2e6/8, bucketRate(500e3), 1e-6, "2.5 x 0.5 Mbit/s is below the floor")
	assert.InDelta(t, 2.5*6e6/8, bucketRate(6e6), 1e-6)
	assert.InDelta(t, ceiling, bucketRate(1e9), 1e-6, "256 packets per 5 ms ceiling")
	assert.InDelta(t, 0.05*2.5*6e6/8, bucketDepth(bucketRate(6e6)), 1e-6, "50 ms at the rate")
	assert.InDelta(t, float64(32*payloadSize), bucketDepth(bucketRate(0)), 1e-6, "at least 32 packets")
}

// A 1.5 MB GOP replay on a 6 Mbit/s stream leaves at 15 Mbit/s: the bucket
// lets its depth go at once and the rest at the rate.
func TestBucketCatchUp(t *testing.T) {
	t0 := time.Unix(0, 0)
	b := newBucket(6e6, t0)
	now := t0
	for sent := 0; sent < 1_500_000; sent += payloadSize {
		now = now.Add(b.take(now, payloadSize))
	}
	rate := 2.5 * 6e6 / 8
	want := time.Duration((1_500_000 - 0.05*rate) / rate * float64(time.Second))
	assert.InDelta(t, want.Seconds(), now.Sub(t0).Seconds(), 0.01, "about 0.75 s")

	// Idle refills the bucket to its depth, no more.
	now = now.Add(time.Hour)
	assert.Zero(t, b.take(now, int(0.05*rate)))
	assert.Positive(t, b.take(now, 2*minSleepBytes(rate)))

	// A lower rate shrinks the depth.
	b.setRate(0, now.Add(time.Hour))
	assert.InDelta(t, float64(32*payloadSize), b.tokens, 1e-6)
}

// minSleepBytes is the debt the bucket allows before it asks for a sleep.
func minSleepBytes(rate float64) int { return int(rate*minSleep.Seconds()) + 1 }

func TestRateMeter(t *testing.T) {
	var m rateMeter
	assert.InDelta(t, 125000*8*188/184.0, m.prebuffered(125000, media.ClockRate), 1e-6, "TS overhead on the payload")
	assert.Zero(t, m.prebuffered(1000, 0), "no span: unknown")

	// 5000 TS bytes every 40 ms: 1 Mbit/s once 2 s of stream time are seen.
	for i := range 50 {
		_, ok := m.frame(int64(i)*3600, 5000)
		require.False(t, ok, "frame %d: less than 2 s", i)
	}
	r, ok := m.frame(50*3600, 5000)
	require.True(t, ok)
	assert.InDelta(t, 1e6, r, 1)
	for i := 51; i < 200; i++ {
		r, ok = m.frame(int64(i)*3600, 10000)
	}
	require.True(t, ok)
	assert.InDelta(t, 2e6, r, 1, "the window moves")
	assert.LessOrEqual(t, len(m.samples), 52)

	// An interleaved frame slightly behind does not move the clock back.
	_, ok = m.frame(198*3600, 100)
	assert.True(t, ok)
	// A new timeline starts a new window.
	_, ok = m.frame(0, 5000)
	assert.False(t, ok)
	_, ok = m.frame(200*3600+20*media.ClockRate, 5000)
	assert.False(t, ok, "a jump forward is a new timeline too")

	// 6 Mbit/s, then a 3 s gap: the window starts over.
	m = rateMeter{}
	for i := range 76 {
		r, ok = m.frame(int64(i)*3600, 30_000)
	}
	require.True(t, ok)
	assert.InDelta(t, 6e6, r, 1)
	_, ok = m.frame(75*3600+3*media.ClockRate, 30_000)
	assert.False(t, ok, "a gap over 1 s starts a new window")
	_, ok = m.frame(75*3600+4*media.ClockRate, 30_000)
	assert.False(t, ok, "not covered yet")
	m.reset()
	assert.Empty(t, m.samples)
}

// The writer paces by the bitrate it is told: before it knows one, only
// the ceiling applies.
func TestWriterMeter(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	f := &fakeConn{}
	var full atomic.Uint64
	w := newWriter(ctx, cancel, f, payloadSize, time.Minute, &full)
	assert.Nil(t, w.bucket)
	w.Prebuffered(10_000, 0)
	assert.NotNil(t, w.bucket, "an unknown bitrate paces at the floor")
	w.Prebuffered(250_000, media.ClockRate) // about 2 Mbit/s: 5 Mbit/s pacing
	assert.InDelta(t, bucketRate(250_000*8*188/184.0), w.bucket.rate, 1e-6)
	for i := range 60 {
		w.Frame(int64(i)*3600, 25_000) // 5 Mbit/s: 12.5 Mbit/s pacing
	}
	assert.InDelta(t, bucketRate(5e6), w.bucket.rate, 1)
	data := bytes.Repeat(tsBytes(7), 300) // 395 kB: about 0.25 s at 12.5 Mbit/s less the depth
	t0 := time.Now()
	_, err := w.Write(data)
	require.NoError(t, err)
	assert.Greater(t, time.Since(t0), 150*time.Millisecond)
	assert.True(t, bytes.Equal(data, f.got.Bytes()))
}

// A receiver behind a link of about three times the stream's bitrate, at
// gosrt's default 120 ms latency, gets the GOP replay it joins on without a
// continuity break: the replay leaves at 2.5 times the bitrate, not at
// line rate into the link's queue.
func TestSRTThrottledJoin(t *testing.T) {
	e := start(t, Options{})
	h264 := configOf(t, "h264_aac.ts", media.CodecH264)
	frame := func(i, size int, key bool) media.Frame {
		data := make([]byte, size)
		data[0] = 0x41
		if key {
			data[0] = 0x65
		}
		for j := 1; j < size; j++ {
			data[j] = byte(j*3 + i)
		}
		dts := int64(i) * 3600
		return media.Frame{Track: 0, Config: h264, PTS: dts, DTS: dts, Key: key, Data: [][]byte{data}, Epoch: 1}
	}
	// 100 kB keyframes and 15 kB frames at 25 fps: about 3.7 Mbit/s.
	frames := make([]media.Frame, 0, 150)
	for i := range 150 {
		size := 15_000
		if i%25 == 0 {
			size = 100_000
		}
		frames = append(frames, frame(i, size, i%25 == 0))
	}
	pre, rest := frames[:25], frames[25:]
	p := newProxy(t, e.addr)
	p.Throttle(1_400_000, 100*time.Millisecond) // about 3 x; a 100 ms router queue
	data := play(t, e, p.Addr(), "live/s", pre, rest, 1, nil)
	assert.Zero(t, ccErrors(t, data), "no continuity break at the receiver")
	got := readBack(t, data)
	assert.Len(t, got, len(frames), "the replay and every frame after it")
	assert.Zero(t, e.srv.Stats().EndedStalled)
}

// feedMeter tells w about frames of size bytes every 40 ms over [from, to)
// seconds of stream time.
func feedMeter(w *writer, from, to float64, size int) {
	for t := from; t < to; t += 0.04 {
		w.Frame(int64(t*media.ClockRate), size)
	}
}

// A gap in the stream (an outage, a failover) does not drag the pacing
// rate below the stream's: the window starts over and the previous rate
// holds until it is covered again.
func TestWriterRateAfterGap(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	w := newWriter(ctx, cancel, &fakeConn{}, payloadSize, time.Minute, new(atomic.Uint64))
	w.Prebuffered(750_000, media.ClockRate)
	feedMeter(w, 0, 3, 30_000) // 30 kB every 40 ms: 6 Mbit/s
	want := bucketRate(6e6)
	require.InDelta(t, want, w.bucket.rate, want*0.01)
	for i, t0 := 0, 6.0; t0 < 10; i, t0 = i+1, t0+0.04 { // after a 3 s gap
		w.Frame(int64(t0*media.ClockRate), 30_000)
		require.InDelta(t, want, w.bucket.rate, want*0.01, "frame %d after the gap", i)
	}
}

// Frames the hub skipped for a slow connection (a resync) do not drag the
// pacing rate down either.
func TestWriterRateAfterResync(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	w := newWriter(ctx, cancel, &fakeConn{}, payloadSize, time.Minute, new(atomic.Uint64))
	w.Prebuffered(750_000, media.ClockRate)
	feedMeter(w, 0, 3, 30_000)
	want := bucketRate(6e6)
	require.InDelta(t, want, w.bucket.rate, want*0.01)
	w.Resync()
	// 0.8 s skipped, under the 1 s that counts as a gap on its own.
	for i, t0 := 0, 3.8; t0 < 8; i, t0 = i+1, t0+0.04 {
		w.Frame(int64(t0*media.ClockRate), 30_000)
		require.InDelta(t, want, w.bucket.rate, want*0.01, "frame %d after the resync", i)
	}
}

// Passphrases of the tests: literals that appear nowhere else.
const (
	lockedPass = "srtpass-0123456789"
	otherPass  = "srtpass-9876543210"
	wrongPass  = "wrongwrong-0123"
)

// view is one stream's state as a test's Secure reads it: one value, as a
// stream's View is.
type view struct {
	h    *hub.Hub
	pass string
}

// views is the state behind a test's Secure; calls counts Secure's calls.
// When watch is set (before the Server serves), each call first records
// the number of watch's subscribers.
type views struct {
	mu    sync.Mutex
	m     map[string]view
	calls atomic.Int64
	watch *hub.Hub
	subs  []int
}

func newViews() *views { return &views{m: map[string]view{}} }

func (v *views) set(name string, h *hub.Hub, pass string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.m[name] = view{h: h, pass: pass}
}

func (v *views) remove(name string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.m, name)
}

func (v *views) Secure(name string) (*hub.Hub, string, bool) {
	v.calls.Add(1)
	subs := -1
	if v.watch != nil {
		subs = len(v.watch.Stats())
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.watch != nil {
		v.subs = append(v.subs, subs)
	}
	w, ok := v.m[name]
	return w.h, w.pass, ok
}

// subscribers returns what each call recorded of watch's subscribers.
func (v *views) subscribers() []int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.subs)
}

// rejections records the reason given to each refused request, by stream
// ID: a caller's error need not carry it.
type rejections struct {
	mu sync.Mutex
	by map[string][]srt.RejectionReason
}

func newRejections() *rejections { return &rejections{by: map[string][]srt.RejectionReason{}} }

// wrap is a Server's request seam.
func (r *rejections) wrap(req srt.ConnRequest) srt.ConnRequest { return recordingReq{req, r} }

func (r *rejections) add(id string, reason srt.RejectionReason) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.by[id] = append(r.by[id], reason)
}

// of returns the reasons the requests with stream ID id were given.
func (r *rejections) of(id string) []srt.RejectionReason {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.by[id])
}

// all returns every reason given.
func (r *rejections) all() []srt.RejectionReason {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []srt.RejectionReason
	for _, v := range r.by {
		out = append(out, v...)
	}
	return out
}

// recordingReq records the reason a request is rejected with.
type recordingReq struct {
	srt.ConnRequest
	rec *rejections
}

func (q recordingReq) Reject(reason srt.RejectionReason) {
	q.rec.add(q.StreamId(), reason)
	q.ConnRequest.Reject(reason)
}

// serveSecure starts a Server without New's lookup on 127.0.0.1, after
// setup (when set) set its seams; it closes with the test.
func serveSecure(t *testing.T, opt Options, setup func(*Server)) (*Server, string) {
	t.Helper()
	srv := New(nil, opt)
	if setup != nil {
		setup(srv)
	}
	require.NoError(t, srv.Listen("127.0.0.1:0"))
	served := make(chan error, 1)
	go func() { served <- srv.Serve() }()
	t.Cleanup(func() {
		require.NoError(t, srv.Close())
		select {
		case err := <-served:
			assert.ErrorIs(t, err, ErrServerClosed)
		case <-time.After(waitFor):
			t.Error("Serve did not return after Close")
		}
	})
	return srv, srv.Addr().String()
}

// liveHub returns a hub that closes with the test, holding the first GOP of
// h264_aac.ts, and the frames after it.
func liveHub(t *testing.T, loops int) (*hub.Hub, []media.Frame) {
	t.Helper()
	h := hub.New(hub.Options{})
	t.Cleanup(h.Close)
	gop, rest := splitAtKey(looped(t, "h264_aac.ts", loops), 2)
	for _, f := range gop {
		h.Write(f)
	}
	require.True(t, h.Live())
	return h, rest
}

// audioHub returns a live audio-only hub that closes with the test, whose
// cache holds 3 s of audio: a subscriber's prebuffer is filled from the
// cache at once, so its first write follows its subscription without
// waiting for the feed.
func audioHub(t *testing.T) *hub.Hub {
	t.Helper()
	h := hub.New(hub.Options{AudioCacheTicks: 3 * media.ClockRate})
	t.Cleanup(h.Close)
	for _, f := range looped(t, "h264_aac.ts", 1) {
		if f.Kind() == media.KindAudio {
			h.Write(f)
		}
	}
	require.True(t, h.Live())
	return h
}

// withPass sets a caller's passphrase, then applies more.
func withPass(pass string, more ...func(*srt.Config)) func(*srt.Config) {
	return func(c *srt.Config) {
		c.Passphrase = pass
		for _, m := range more {
			if m != nil {
				m(c)
			}
		}
	}
}

// rejectedSum is the sum of the six Rejected counters, which Rejected must
// equal.
func rejectedSum(st Stats) uint64 {
	return st.RejectedUnknown + st.RejectedMode + st.RejectedCaps + st.RejectedMSS + st.RejectedSecret + st.RejectedLimited
}

// readSome dials id with mod and reads at least 20 TS packets.
func readSome(t *testing.T, addr, id string, mod func(*srt.Config)) {
	t.Helper()
	c, err := dial(addr, id, mod)
	require.NoError(t, err, id)
	defer c.Close()
	got := waitCapture(t, receive(c, nil, atLeast(20*mpegts.PacketSize)))
	require.NoError(t, got.err, id)
	assert.Equal(t, byte(0x47), got.data[0], id)
}

// A caller with the passphrase reads what a plain caller reads from a
// stream without one, with every key length; a rung's served name takes the
// passphrase Secure gives it.
func TestPassphraseAccepted(t *testing.T) {
	t.Run("same frames", func(t *testing.T) {
		open, rest := liveHub(t, 2)
		locked, _ := liveHub(t, 2)
		v := newViews()
		v.set("open", open, "")
		v.set("locked", locked, lockedPass)
		srv, addr := serveSecure(t, Options{Secure: v.Secure}, nil)
		lat := raceLatency(time.Second)
		plain, err := dial(addr, "live/open", lat)
		require.NoError(t, err)
		defer plain.Close()
		secret, err := dial(addr, "live/locked", withPass(lockedPass, lat))
		require.NoError(t, err)
		defer secret.Close()
		require.Eventually(t, func() bool { return len(open.Stats()) == 1 && len(locked.Stats()) == 1 }, waitFor, time.Millisecond, "subscribed")
		chPlain, chSecret := receive(plain, nil, nil), receive(secret, nil, nil)
		donePlain, doneSecret := feed(context.Background(), open, rest, 4), feed(context.Background(), locked, rest, 4)
		<-donePlain
		<-doneSecret
		open.Close()
		locked.Close()
		gotPlain, gotSecret := waitCapture(t, chPlain), waitCapture(t, chSecret)
		framesPlain, framesSecret := readBack(t, gotPlain.data), readBack(t, gotSecret.data)
		require.NotEmpty(t, framesSecret)
		assert.Equal(t, framesPlain, framesSecret)
		assert.Nil(t, conform.CheckFrames(framesSecret, conform.FrameOptions{}))
		waitStats(t, srv, func(s Stats) bool { return s.EndedHubClosed == 2 }, "both ended by their hubs")
		assert.Zero(t, srv.Stats().Rejected)
	})
	t.Run("key lengths and rungs", func(t *testing.T) {
		locked, rest := liveHub(t, 8)
		v := newViews()
		v.set("locked", locked, lockedPass)
		v.set("locked_720", locked, lockedPass)
		rej := newRejections()
		srv, addr := serveSecure(t, Options{Secure: v.Secure}, func(s *Server) { s.request = rej.wrap })
		ctx, cancel := context.WithCancel(context.Background())
		done := feed(ctx, locked, rest, 4)
		defer func() { cancel(); <-done }()
		for _, n := range []int{16, 24, 32} {
			readSome(t, addr, "live/locked", withPass(lockedPass, func(c *srt.Config) { c.PBKeylen = n }))
		}
		readSome(t, addr, "live/locked_720", withPass(lockedPass))
		_, err := dial(addr, "live/locked_720", nil)
		require.Error(t, err)
		assert.Equal(t, []srt.RejectionReason{srt.REJ_UNSECURE}, slices.Compact(rej.of("live/locked_720")))
		st := srv.Stats()
		assert.Positive(t, st.RejectedSecret)
		assert.Equal(t, st.Rejected, rejectedSum(st))
	})
}

// Each refusal of a stream with a passphrase has its own reason and counter;
// a stream without one, and an unknown name, are refused as at HEAD.
func TestPassphraseRefusals(t *testing.T) {
	t.Run("secure", func(t *testing.T) {
		open, _ := liveHub(t, 1)
		locked, _ := liveHub(t, 1)
		v := newViews()
		v.set("open", open, "")
		v.set("locked", locked, lockedPass)
		rej := newRejections()
		var written atomic.Int64
		srv, addr := serveSecure(t, Options{Secure: v.Secure}, func(s *Server) {
			s.request = rej.wrap
			s.wrap = func(w io.Writer) io.Writer {
				return writerFunc(func(b []byte) (int, error) { written.Add(int64(len(b))); return w.Write(b) })
			}
		})
		// Each row's stream ID is its own (an unknown key is ignored), so
		// that a retransmitted request is recorded under its row.
		for _, row := range []struct {
			name, id string
			mod      func(*srt.Config)
			reason   srt.RejectionReason
			moved    func(before, after Stats) bool
		}{
			{"no passphrase", "#!::r=live/locked,x=1", nil, srt.REJ_UNSECURE, func(b, a Stats) bool {
				return a.RejectedSecret >= 1 && a.RejectedMode == b.RejectedMode
			}},
			{"wrong passphrase", "#!::r=live/locked,x=2", withPass(wrongPass), srt.REJ_BADSECRET, func(b, a Stats) bool {
				return a.RejectedSecret >= 2 && a.RejectedMode == b.RejectedMode
			}},
			{"passphrase to open", "#!::r=live/open,x=3", withPass(lockedPass), srt.REJ_RESOURCE, func(b, a Stats) bool {
				return a.RejectedMode > b.RejectedMode && a.RejectedSecret == b.RejectedSecret
			}},
			{"passphrase to unknown", "#!::r=live/nope,x=4", withPass(lockedPass), srt.REJ_RESOURCE, func(b, a Stats) bool {
				return a.RejectedMode > b.RejectedMode && a.RejectedSecret == b.RejectedSecret
			}},
			{"unknown", "#!::r=live/nope,x=5", nil, srt.REJ_RESOURCE, func(b, a Stats) bool {
				return a.RejectedUnknown > b.RejectedUnknown && a.RejectedSecret == b.RejectedSecret
			}},
		} {
			before := srv.Stats()
			_, err := dial(addr, row.id, row.mod)
			require.Error(t, err, row.name)
			assert.Contains(t, err.Error(), "connection rejected", row.name)
			got := rej.of(row.id)
			require.NotEmpty(t, got, row.name)
			assert.Equal(t, []srt.RejectionReason{row.reason}, slices.Compact(got), row.name)
			after := srv.Stats()
			assert.True(t, row.moved(before, after), "%s: %+v then %+v", row.name, before, after)
			assert.Equal(t, after.Rejected, rejectedSum(after), row.name)
			assert.Zero(t, after.RejectedLimited, row.name)
			assert.Zero(t, after.Conns, row.name)
		}
		assert.Zero(t, written.Load(), "no byte was served")
		assert.Empty(t, open.Stats())
		assert.Empty(t, locked.Stats())
	})
	t.Run("secure nil", func(t *testing.T) {
		rej := newRejections()
		e := startWith(t, Options{}, func(s *Server) { s.request = rej.wrap })
		gop, _ := splitAtKey(looped(t, "h264_aac.ts", 1), 2)
		for _, f := range gop {
			e.h.Write(f)
		}
		for _, tc := range refusalCases {
			_, err := dial(e.addr, tc.id, tc.mod)
			require.Error(t, err, tc.name)
			assert.Contains(t, err.Error(), "connection rejected", tc.name)
			st := e.srv.Stats()
			assert.Equal(t, st.Rejected, rejectedSum(st), tc.name)
		}
		for _, r := range rej.all() {
			assert.Equal(t, srt.REJ_RESOURCE, r)
		}
		st := e.srv.Stats()
		assert.GreaterOrEqual(t, st.RejectedMode, uint64(4))
		assert.GreaterOrEqual(t, st.RejectedUnknown, uint64(len(refusalCases)-4))
		assert.Zero(t, st.RejectedSecret)
		assert.Zero(t, st.RejectedLimited)
		assert.Zero(t, st.RejectedCaps)
		assert.Zero(t, st.Conns)
	})
}

// No connection admitted under a passphrase outlives a change of it,
// however the request and the change interleave.
func TestPassphraseChangedMidLookup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before string // the stream's passphrase when the caller is admitted, and the caller's
		after  func(v *views, h, other *hub.Hub)
	}{
		{"changed", lockedPass, func(v *views, h, _ *hub.Hub) { v.set("s", h, otherPass) }},
		{"removed", lockedPass, func(v *views, h, _ *hub.Hub) { v.set("s", h, "") }},
		{"set", "", func(v *views, h, _ *hub.Hub) { v.set("s", h, otherPass) }},
		{"not served", lockedPass, func(v *views, _, _ *hub.Hub) { v.remove("s") }},
		{"other hub", lockedPass, func(v *views, _, other *hub.Hub) { v.set("s", other, lockedPass) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, other := audioHub(t), audioHub(t)
			v := newViews()
			v.set("s", h, tc.before)
			v.watch = h // the admitted hub
			paused, release := make(chan struct{}, 1), make(chan struct{})
			var written atomic.Int64
			srv, addr := serveSecure(t, Options{Secure: v.Secure}, func(s *Server) {
				s.serving = func(bool) func() {
					paused <- struct{}{}
					<-release
					return nil
				}
				s.wrap = func(w io.Writer) io.Writer {
					return writerFunc(func(b []byte) (int, error) { written.Add(int64(len(b))); return w.Write(b) })
				}
			})
			var mod func(*srt.Config)
			if tc.before != "" {
				mod = withPass(tc.before)
			}
			c, err := dial(addr, "live/s", mod)
			require.NoError(t, err)
			defer c.Close()
			select {
			case <-paused:
			case <-time.After(waitFor):
				t.Fatal("the connection did not reach its subscription")
			}
			// What reattach does: the View, then the hub's "srt "
			// subscribers ended once, and relaxed.
			tc.after(v, h, other)
			h.Refuse("srt ")
			h.Refuse()
			calls := v.calls.Load()
			close(release)
			got := waitCapture(t, receive(c, nil, nil))
			require.Error(t, got.err, "the server ended the connection")
			assert.Empty(t, got.data, "nothing but the shutdown")
			waitStats(t, srv, func(s Stats) bool { return s.EndedHubClosed == 1 && s.Conns == 0 }, "ended as hub_closed")
			assert.Zero(t, written.Load())
			assert.Equal(t, calls+1, v.calls.Load(), "asked once more")
			assert.Equal(t, []int{0, 1}, v.subscribers(), "asked again once subscribed to the admitted hub")
		})
	}

	t.Run("flips", func(t *testing.T) {
		h := audioHub(t)
		v := newViews()
		v.set("s", h, lockedPass)
		rej := newRejections()
		// Connections admitted under a passphrase, which can only be
		// lockedPass (the callers hold no other): being served, and in all.
		var open, admitted atomic.Int64
		srv, addr := serveSecure(t, Options{Secure: v.Secure}, func(s *Server) {
			s.request = rej.wrap
			// A key per caller address, so that the limiter leaves the
			// callers' wrong passphrases to the check.
			s.fails.key = func(a net.Addr) string { return a.String() }
			s.serving = func(secret bool) func() {
				if !secret {
					return nil
				}
				open.Add(1)
				admitted.Add(1)
				return func() { open.Add(-1) }
			}
		})
		ctx, cancel := context.WithCancel(context.Background())
		var callers sync.WaitGroup
		defer func() {
			cancel()
			callers.Wait()
		}()
		for i := range 50 {
			callers.Go(func() {
				// A check costs about 8 ms under the race detector: the
				// callers back off so that the accept loop keeps up.
				backoff := time.Duration(200+10*i) * time.Millisecond
				for ctx.Err() == nil {
					c, err := dial(addr, "live/s", withPass(lockedPass, func(c *srt.Config) { c.ConnectionTimeout = time.Second }))
					if err != nil {
						select {
						case <-ctx.Done():
						case <-time.After(backoff):
						}
						continue
					}
					stop := context.AfterFunc(ctx, func() { _ = c.Close() })
					<-receive(c, nil, nil)
					stop()
					_ = c.Close()
				}
			})
		}
		var secondAdmitted int64
		for i := range 20 {
			pass := otherPass
			if i%2 == 1 {
				pass = lockedPass
			}
			v.set("s", h, pass)
			h.Refuse("srt ")
			h.Refuse()
			flipped := time.Now()
			if i == 1 {
				secondAdmitted = admitted.Load()
			}
			if pass == otherPass {
				time.Sleep(time.Until(flipped.Add(200 * time.Millisecond)))
				for time.Since(flipped) < 300*time.Millisecond {
					require.Zero(t, open.Load(), "flip %d: a connection admitted under the old passphrase is served", i)
					time.Sleep(5 * time.Millisecond)
				}
				continue
			}
			time.Sleep(time.Until(flipped.Add(300 * time.Millisecond)))
		}
		cancel()
		callers.Wait()
		waitStats(t, srv, func(s Stats) bool { return s.Conns == 0 }, "every connection ended")
		assert.Greater(t, admitted.Load(), secondAdmitted, "callers were admitted again after a flip back")
		for _, r := range rej.all() {
			assert.Contains(t, []srt.RejectionReason{srt.REJ_UNSECURE, srt.REJ_BADSECRET, srt.REJ_RESOURCE}, r)
		}
		st := srv.Stats()
		assert.Positive(t, st.RejectedSecret)
		assert.Equal(t, st.Rejected, rejectedSum(st))
	})
}

// fillerFrames returns 12 s of h264_aac.ts in stream time whose video
// frames carry a filler NAL unit of 5 kB, which decoders skip: at 25 fps
// that is more than 1536 SRT packets.
func fillerFrames(t *testing.T) []media.Frame {
	t.Helper()
	filler := make([]byte, 5_000)
	filler[0] = 0x0C // nal_unit_type 12, filler data
	for i := 1; i < len(filler)-1; i++ {
		filler[i] = 0xFF
	}
	filler[len(filler)-1] = 0x80 // rbsp_trailing_bits
	frames := looped(t, "h264_aac.ts", 2)
	for i, f := range frames {
		if f.Kind() == media.KindVideo {
			frames[i].Data = append(slices.Clone(f.Data), filler)
		}
	}
	return frames
}

// lastProgress returns the last frame= value of ffmpeg's -progress output.
func lastProgress(out string) (int, bool) {
	n, ok := 0, false
	for line := range strings.Lines(out) {
		if v, found := strings.CutPrefix(strings.TrimSpace(line), "frame="); found {
			if k, err := strconv.Atoi(v); err == nil {
				n, ok = k, true
			}
		}
	}
	return n, ok
}

// A session that crosses key refreshes loses no frame: ffmpeg decodes
// every video frame through four refreshes of a 256-packet key, and a
// gosrt caller, which logs each key announcement it receives, reads a
// conformant stream with unbroken continuity counters. The subject is what
// is decrypted, not how fast: two seconds of latency leave the repair time
// on a loaded host, as in the scenarios below, and the stream is slow enough,
// about 300 packets a second, that a stall of that long does not overflow
// gosrt's queues of 1024 packets.
func TestKeyRefreshFFmpeg(t *testing.T) {
	ffmpeg := testpeer.Require(t, "ffmpeg", "srt")
	frames := fillerFrames(t)
	gop, rest := splitAtKey(frames, 2)
	h := hub.New(hub.Options{})
	t.Cleanup(h.Close)
	for _, f := range gop {
		h.Write(f)
	}
	v := newViews()
	v.set("locked", h, lockedPass)
	var written atomic.Int64
	srv, addr := serveSecure(t, Options{Secure: v.Secure, KMRefresh: 256}, func(s *Server) {
		s.wrap = func(w io.Writer) io.Writer {
			return writerFunc(func(b []byte) (int, error) { written.Add(int64(len(b))); return w.Write(b) })
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	u := fmt.Sprintf("srt://%s?streamid=live/locked&passphrase=%s&latency=2000000", addr, lockedPass)
	cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-nostdin", "-v", "warning", "-progress", "pipe:1",
		"-i", u, "-map", "0:v", "-f", "null", "-")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	require.NoError(t, cmd.Start())
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	require.Eventually(t, func() bool { return len(h.Stats()) == 1 }, waitFor, 5*time.Millisecond, "ffmpeg subscribed")
	logger := srt.NewLogger([]string{"control:recv:KMReq"})
	defer logger.Close()
	c, err := dial(addr, "live/locked", withPass(lockedPass, func(c *srt.Config) { c.Logger = logger }, raceLatency(2*time.Second)))
	require.NoError(t, err)
	defer c.Close()
	require.Eventually(t, func() bool { return len(h.Stats()) == 2 }, waitFor, 5*time.Millisecond, "gosrt subscribed")
	ch := receive(c, nil, nil)
	<-feed(ctx, h, rest, 2)
	h.Close()
	select {
	case <-exited:
	case <-ctx.Done():
		t.Fatalf("ffmpeg did not end; stderr %q", stderr.String())
	}
	capt := waitCapture(t, ch)
	read := readBack(t, capt.data)
	assert.Nil(t, conform.CheckFrames(read, conform.FrameOptions{}))
	assert.Zero(t, ccErrors(t, capt.data))
	assert.Equal(t, countKind(frames, media.KindVideo), countKind(read, media.KindVideo))
	announced, failed := 0, 0
	for len(logger.Listen()) > 0 {
		m := <-logger.Listen()
		switch {
		case strings.HasSuffix(m.Topic, ":error") && strings.Contains(m.Message, "already in use"):
			// A resent announcement of a key already installed: the
			// sender resends until the response arrives (slow under the
			// race detector), and gosrt's receiver refuses the copy.
		case strings.HasSuffix(m.Topic, ":error"):
			failed++
		case strings.HasSuffix(m.Topic, ":cif"):
			announced++
		}
	}
	assert.GreaterOrEqual(t, announced, 4, "a key announced for each refresh")
	assert.Zero(t, failed, "no key failed to install")
	got, ok := lastProgress(stdout.String())
	require.True(t, ok, "ffmpeg progress %q stderr %q", stdout.String(), stderr.String())
	want := countKind(frames, media.KindVideo)
	assert.InDelta(t, want, got, 25, "video frames decoded; stderr %q", stderr.String())
	log := strings.ToLower(stderr.String())
	assert.NotContains(t, log, "corrupt")
	assert.NotContains(t, log, "decrypt")
	assert.Greater(t, written.Load(), int64(2*4*256*payloadSize), "more than 1024 packets sent to each")
	waitStats(t, srv, func(s Stats) bool { return s.Conns == 0 }, "both connections ended")
	st := srv.Stats()
	assert.Equal(t, uint64(2), st.EndedHubClosed, "both ended by the hub: %+v", st)
}

// A packet lost before a key refresh and retransmitted after it reads back
// as sent: a retransmission is encrypted again, under the key its header
// names, not resent as the ciphertext of a key the receiver has since
// replaced. The proxy drops the last data packets before a refresh, so the
// receiver asks for them, and gets them, only under the next key; it still
// reads the stream byte-exact.
func TestSRTRetransmitAcrossKeyRefresh(t *testing.T) {
	t.Parallel()
	const refresh = 256
	p, st := refreshThroughProxy(t, refresh, func(p *proxy) { p.DropToKeySwitch(refresh - 24) })
	drops, switched := p.KeySwitchDrops()
	require.True(t, switched, "the dropped run reached a key refresh")
	require.Positive(t, drops)
	assert.GreaterOrEqual(t, st.Accumulated.PktRecvRetrans, uint64(drops), "the run repaired by retransmission")
	assert.Zero(t, st.Accumulated.PktRecvUndecrypt)
}

// refreshThroughProxy runs one key refresh scenario: a locked stream of more
// than twice refresh packets, the packets of a key, crosses a proxy that
// setup arms, and the receiver reads it byte-exact. It returns the proxy and
// the receiver's statistics. Two seconds of latency leave the repair time
// under the race detector and load: the subject is what is decrypted, not
// how fast. A scenario takes about ten seconds, nearly all of them waiting,
// so its tests run in parallel.
func refreshThroughProxy(t *testing.T, refresh int, setup func(*proxy)) (*proxy, srt.Statistics) {
	t.Helper()
	frames := looped(t, "h264_aac.ts", 2)
	gop, rest := splitAtKey(frames, 2)
	h := hub.New(hub.Options{})
	t.Cleanup(h.Close)
	for _, f := range gop {
		h.Write(f)
	}
	v := newViews()
	v.set("locked", h, lockedPass)
	var mu sync.Mutex
	var sent []byte
	_, addr := serveSecure(t, Options{Secure: v.Secure, KMRefresh: uint64(refresh)}, func(s *Server) {
		s.wrap = func(w io.Writer) io.Writer {
			return writerFunc(func(b []byte) (int, error) {
				n, err := w.Write(b)
				if err == nil {
					mu.Lock()
					sent = append(sent, b[:n]...)
					mu.Unlock()
				}
				return n, err
			})
		}
	})
	p := newProxy(t, addr)
	setup(p)
	c, err := dial(p.Addr(), "live/locked", withPass(lockedPass, func(c *srt.Config) { c.Latency = 2 * time.Second }))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	require.Eventually(t, func() bool { return len(h.Stats()) == 1 }, waitFor, time.Millisecond, "subscribed")
	ch := receive(c, nil, nil)
	<-feed(context.Background(), h, rest, 2)
	h.Close()
	got := waitCapture(t, ch)
	require.Error(t, got.err, "the server closed the connection")
	mu.Lock()
	want := slices.Clone(sent)
	mu.Unlock()
	require.Greater(t, len(want), 2*refresh*payloadSize, "the stream lasts two keys")
	read := withoutNull(t, got.data)
	require.True(t, bytes.Equal(want, read), "byte-exact: sent %d B, read %d B", len(want), len(read))
	assert.Equal(t, countKind(frames, media.KindVideo), countKind(readBack(t, read), media.KindVideo))
	var st srt.Statistics
	c.Stats(&st)
	return p, st
}

// A key response is taken as the confirmation of the key it names only.
// libsrt answers every copy of an announcement, so a copy of the answer
// that comes half a key period late, when the next key is about to be
// announced, still names the key in use: taken for the next key's
// confirmation, it stops that key from being announced at all, and from the
// refresh on the receiver decrypts every packet with the wrong key. The
// proxy sends such copies in every key period, over the middle of the
// quarter before the one that announces the next key.
//
// An answer older by one key more names the slot of the next key, even or
// odd, but not that key: a key used without an answer (TestSRTLostKeyResponses)
// can leave such answers on the way. In the quarter of the announcement, whose
// first copies are lost, only its wrapped key tells it from the confirmation
// of a key that the receiver does not have.
func TestSRTStaleKeyResponse(t *testing.T) {
	t.Parallel()
	const refresh = 128
	const q = refresh / 4 // a key is announced over the last quarter of the one before
	for name, set := range map[string]func(p *proxy){
		"key in use":    func(p *proxy) { p.ReplayKeyResponse(2*q+q/8, 3*q-q/8, false) },
		"key before it": func(p *proxy) { p.ReplayKeyResponse(2*q+q/8, 3*q-q/8, true) },
		"key before it, while the next is announced": func(p *proxy) {
			p.DropKeyRequests(12)
			p.ReplayKeyResponse(3*q+q/4, 4*q-q/8, true)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, _ := refreshThroughProxy(t, refresh, set)
			assert.Positive(t, p.KeyResponseReplays(), "late key responses reached the server")
		})
	}
}

// A key is not used before the receiver has it. The proxy loses the first 12
// copies of every announcement, more than are due before the refresh (one
// every 4 packets over the last 32): the old key stays in use, and the new
// one is announced, until an answer comes.
func TestSRTLostKeyRequests(t *testing.T) {
	t.Parallel()
	p, _ := refreshThroughProxy(t, 128, func(p *proxy) { p.DropKeyRequests(12) })
	assert.GreaterOrEqual(t, p.KeyRequestsPassed(), int64(2), "keys announced after the loss")
}

// A key whose confirmation never comes is used after one more refresh
// period: gosrt, as a receiver, answers only the first copy of an
// announcement, so when that answer is lost it has the key all the same.
func TestSRTLostKeyResponses(t *testing.T) {
	t.Parallel()
	p, _ := refreshThroughProxy(t, 64, func(p *proxy) { p.DropKeyResponses() })
	assert.GreaterOrEqual(t, p.KeySwitches(), int64(2), "the key changes without an answer")
}

// KMRefresh is 0 or at least 8: gosrt would accept no answer to an
// announcement that comes 1 packet before the refresh, and refuses 0.
func TestKMRefreshMinimum(t *testing.T) {
	for _, n := range []uint64{1, 3, 4, 7} {
		srv := New(nil, Options{KMRefresh: n})
		require.Error(t, srv.Listen("127.0.0.1:0"), n)
		require.NoError(t, srv.Close())
	}
	srv := New(nil, Options{KMRefresh: 8})
	require.NoError(t, srv.Listen("127.0.0.1:0"))
	require.NoError(t, srv.Close())
}
