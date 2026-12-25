package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/httpts"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtmpplay"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtmppush"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtspplay"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/srtout"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/rtmpsrv"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// The RTMP, RTSP, HTTP-TS and SRT outputs served from hubs, their readers
// and their comparison with the hub, the pusher and the slow proxy, and the
// output cells that several features run: the HTTP-TS slow consumer, the
// SRT steady state, and the failover source.

const (
	// rtmpOutApp is the play app of every scenario: players read live/<name>.
	rtmpOutApp = "live"
	// rtmpOutRead bounds the RTMP set-up and every wait for the next message:
	// it covers the muxer's start hold (at most 1 s), a failover's gap and a
	// throttled player's pause.
	rtmpOutRead = 15 * time.Second
	// outMTXReady bounds the wait for a read-back of MediaMTX to deliver:
	// MediaMTX makes a path ready 2 to 2.5 s after its publisher connects
	// (mtxReady), more when the whole suite loads the machine.
	outMTXReady = 10 * time.Second
)

// playOut is an RTMP play output on its own registry and listener.
type playOut struct {
	srv  *rtmpplay.Server
	reg  *rtmpsrv.Registry
	addr string
}

// servePlay serves hubs by stream name on addr (a free port when empty).
// hook, when set, sees every accepted connection.
func servePlay(t *testing.T, addr string, opt rtmpplay.Options, hook func(net.Conn), hubs map[string]*hub.Hub) *playOut {
	t.Helper()
	if addr == "" {
		addr = fmt.Sprintf("127.0.0.1:%d", freeTCPPort(t))
	}
	srv := rtmpplay.New(func(name string) (*hub.Hub, bool) {
		h, ok := hubs[name]
		return h, ok
	}, opt)
	reg := &rtmpsrv.Registry{ConnHook: hook}
	unregister, err := reg.RegisterPlay(addr, rtmpOutApp, srv, rtmp.Config{}, rtmpsrv.Policy{})
	require.NoError(t, err)
	t.Cleanup(unregister)
	return &playOut{srv: srv, reg: reg, addr: addr}
}

// url is the play URL of the stream s.
func (p *playOut) url() string { return "rtmp://" + p.addr + "/" + rtmpOutApp + "/s" }

// waitLive waits until the stream can be played.
func waitLive(t *testing.T, srv *rtmpplay.Server, name string) {
	t.Helper()
	require.Eventually(t, func() bool { return srv.Live(name) }, 15*time.Second, 5*time.Millisecond,
		"stream %s live", name)
}

// capResult is what one conform.ReadRTMP returned.
type capResult struct {
	c   conform.Capture
	err error
}

// readPlay reads u with conform.ReadRTMP until the end of the stream, in the
// background.
func readPlay(u string) <-chan capResult {
	ch := make(chan capResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), runLimit)
		defer cancel()
		c, err := conform.ReadRTMP(ctx, u, conform.ReadOptions{Timeout: rtmpOutRead})
		ch <- capResult{c, err}
	}()
	return ch
}

func waitCapture(t *testing.T, ch <-chan capResult) conform.Capture {
	t.Helper()
	select {
	case r := <-ch:
		require.NoError(t, r.err)
		return r.c
	case <-time.After(runLimit + rtmpOutRead):
		t.Fatal("the RTMP read did not end")
		return conform.Capture{}
	}
}

// floorMS is a span of 90 kHz ticks in ms, rounded down.
func floorMS(ticks int64) int64 {
	q := ticks / 90
	if ticks%90 != 0 && ticks < 0 {
		q--
	}
	return q
}

// byKind returns the frames of kind k with their indexes in frames.
func byKind(frames []media.Frame, k media.Kind) (out []media.Frame, at []int) {
	for i, f := range frames {
		if f.Kind() == k {
			out = append(out, f)
			at = append(at, i)
		}
	}
	return out, at
}

// joinKey returns the index, among the hub's video frames hv, of the
// keyframe a connection that received n video frames up to the hub's end
// started at.
func joinKey(t *testing.T, hv []media.Frame, n int) int {
	t.Helper()
	k := len(hv) - n
	require.GreaterOrEqual(t, k, 0, "%d video frames received, the hub has %d", n, len(hv))
	require.True(t, hv[k].Key, "the connection starts at hub video frame %d, a keyframe", k)
	return k
}

// assertMatchesHub checks that a player that never lost a frame received
// exactly the hub's frames from its start keyframe on: every video frame,
// and every audio frame written after that keyframe and presented at or
// after it, each with DTS floor((DTS−b)/90) ms and PTS floor((PTS−b)/90)
// ms, b the keyframe's DTS, its key flag, and its capture epoch numbered
// from the keyframe's hub epoch (one onMetaData per hub epoch).
func assertMatchesHub(t *testing.T, hubFrames, got []media.Frame) {
	t.Helper()
	hv, hvAt := byKind(hubFrames, media.KindVideo)
	gv, _ := byKind(got, media.KindVideo)
	require.NotEmpty(t, gv, "video received")
	k := joinKey(t, hv, len(gv))
	base, keyPTS, epoch0 := hv[k].DTS, hv[k].PTS, hv[k].Epoch
	match := func(kind string, i int, want, f media.Frame) {
		t.Helper()
		require.Equal(t, floorMS(want.DTS-base)*90, f.DTS, "%s %d DTS", kind, i)
		require.Equal(t, floorMS(want.PTS-base)*90, f.PTS, "%s %d PTS", kind, i)
		require.Equal(t, want.Epoch-epoch0+1, f.Epoch, "%s %d epoch", kind, i)
	}
	for i, f := range gv {
		match("video", i, hv[k+i], f)
		require.Equal(t, hv[k+i].Key, f.Key, "video %d key", i)
	}
	var want []media.Frame
	for _, f := range hubFrames[hvAt[k]:] {
		if f.Kind() == media.KindAudio && f.PTS >= keyPTS {
			want = append(want, f)
		}
	}
	ga, _ := byKind(got, media.KindAudio)
	require.Len(t, ga, len(want), "audio frames from the start keyframe on")
	for i, f := range ga {
		match("audio", i, want[i], f)
	}
}

// probeStreams runs ffprobe on u and returns its streams as type:codec.
func probeStreams(ctx context.Context, ffprobe, u string) ([]string, error) {
	out, err := exec.CommandContext(ctx, ffprobe, "-v", "error", "-show_entries", "stream=codec_type,codec_name",
		"-of", "json", u).Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe: %w", err)
	}
	var v struct {
		Streams []struct {
			Type  string `json:"codec_type"`
			Codec string `json:"codec_name"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, fmt.Errorf("ffprobe: %w", err)
	}
	var s []string
	for _, st := range v.Streams {
		s = append(s, st.Type+":"+st.Codec)
	}
	return s, nil
}

// errPrimaryEnded reports the end of failAtEOF's first input as a failure.
var errPrimaryEnded = errors.New("e2e: primary ended")

// eofFails turns a reader's end into a failure, calling ended first.
type eofFails struct {
	ingest.Reader
	ended func()
}

func (r eofFails) Read() (ingest.Frame, error) {
	f, err := r.Reader.Read()
	if errors.Is(err, io.EOF) {
		r.ended()
		return f, errPrimaryEnded
	}
	return f, err //nolint:wrapcheck // the reader's errors pass through
}

// failAtEOF is ingest.OpenDev, except that first opens only once and its end is
// a failure, and that the other inputs open only once first has ended: the
// pipeline, which opens every input at once at start-up, starts on first
// however loaded the machine, fails over to the next input at first's end
// and stays there.
func failAtEOF(first string) func(ctx context.Context, u string) (ingest.Reader, error) {
	var (
		opened   atomic.Bool
		once     sync.Once
		firstEnd = make(chan struct{})
	)
	ended := func() { once.Do(func() { close(firstEnd) }) }
	return func(ctx context.Context, u string) (ingest.Reader, error) {
		if u != first {
			select {
			case <-firstEnd:
			case <-ctx.Done():
				return nil, ctx.Err() //nolint:wrapcheck // the pipeline wraps it
			}
			return ingest.OpenDev(ctx, ingest.Input{URL: u}, ingest.Env{}) //nolint:wrapcheck // the pipeline wraps it
		}
		if opened.Swap(true) {
			return nil, errPrimaryEnded
		}
		r, err := ingest.OpenDev(ctx, ingest.Input{URL: u}, ingest.Env{})
		if err != nil {
			return nil, err //nolint:wrapcheck // the pipeline wraps it
		}
		return eofFails{Reader: r, ended: ended}, nil
	}
}

// runPusher runs p until the hub closes; done is closed once Run has
// returned, and err holds its result by then.
func runPusher(t *testing.T, p *rtmppush.Pusher) (done <-chan struct{}, err *error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan struct{})
	var perr error
	go func() {
		defer close(ch)
		perr = p.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-ch
	})
	return ch, &perr
}

// shrinkSend shrinks the send buffer of an accepted connection, so that a
// player that reads slowly blocks the server's writes early.
func shrinkSend(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetWriteBuffer(4096)
	}
}

// slowProxyBuffer is the receive buffer of slowProxy's upstream sockets. It
// holds well under a second of a clip, so that the server's writes block
// early in the pause, and it is large enough that they resume as soon as
// the pause ends. A few KiB are not: the kernel then announces no window
// when the proxy reads again, so the server's socket sends only at its next
// zero-window probe, whose interval doubles with every one. With 4 KiB a
// pause of 4 s blocked one write for 7 s, and on a starved CPU for over
// 10 s, the outputs' write timeout: the server rightly ended a player that
// the test meant to be slow for 4 s.
const slowProxyBuffer = 32 << 10

// slowProxy relays TCP connections to upstream. On each it stops reading
// from upstream for pause once it has relayed after bytes downstream; its
// upstream socket has a small receive buffer (slowProxyBuffer), so the
// server's writes block soon after, until the pause ends. It returns the
// proxy's address.
func slowProxy(t *testing.T, upstream string, after int, pause time.Duration) string {
	t.Helper()
	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	stop := make(chan struct{})
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		conns []net.Conn
	)
	track := func(c net.Conn) {
		mu.Lock()
		conns = append(conns, c)
		mu.Unlock()
	}
	relay := func(client net.Conn) {
		defer wg.Done()
		defer client.Close()
		up, err := new(net.Dialer).DialContext(context.Background(), "tcp", upstream)
		if err != nil {
			return
		}
		defer up.Close()
		track(up)
		if tc, ok := up.(*net.TCPConn); ok {
			_ = tc.SetReadBuffer(slowProxyBuffer)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = io.Copy(up, client)
			_ = up.Close()
		}()
		buf := make([]byte, 4096)
		total, paused := 0, false
		for {
			n, err := up.Read(buf)
			if n > 0 {
				if _, werr := client.Write(buf[:n]); werr != nil {
					return
				}
				total += n
				if total >= after && !paused {
					paused = true
					select {
					case <-time.After(pause):
					case <-stop:
						return
					}
				}
			}
			if err != nil {
				return
			}
		}
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			track(c)
			wg.Add(1)
			go relay(c)
		}
	}()
	t.Cleanup(func() {
		close(stop)
		_ = ln.Close()
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	return ln.Addr().String()
}

const (
	// rtspOutApp is the play app of every scenario: players read live/<name>.
	rtspOutApp = "live"
	// rtspOutRead bounds the RTSP set-up and every wait for the next packet: it
	// covers a failover's gap and a throttled player's pause.
	rtspOutRead = 15 * time.Second
)

// rtspOut is an RTSP play output on its own listener, with UDP on
// 127.0.0.1.
type rtspOut struct {
	srv  *rtspplay.Server
	addr string
}

// serveRTSP serves hubs by stream name on addr (a free port when empty)
// until the test ends.
func serveRTSP(t *testing.T, addr string, opt rtspplay.Options, hubs map[string]*hub.Hub) *rtspOut {
	t.Helper()
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	opt.App = rtspOutApp
	opt.Server.UDPHost = "127.0.0.1"
	srv := rtspplay.New(func(name string) (*hub.Hub, bool) {
		h, ok := hubs[name]
		return h, ok
	}, opt)
	l, err := new(net.ListenConfig).Listen(context.Background(), "tcp", addr)
	require.NoError(t, err)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(l) }()
	t.Cleanup(func() {
		assert.NoError(t, srv.Close())
		select {
		case err := <-served:
			assert.ErrorIs(t, err, rtsp.ErrServerClosed)
		case <-time.After(rtspOutRead):
			t.Error("Serve did not return after Close")
		}
	})
	require.Eventually(t, func() bool { return srv.UDPPorts()[0] != 0 }, rtspOutRead, time.Millisecond, "UDP pair bound")
	return &rtspOut{srv: srv, addr: l.Addr().String()}
}

// url is the play URL of the stream s.
func (o *rtspOut) url() string { return "rtsp://" + o.addr + "/" + rtspOutApp + "/s" }

// waitAV waits until the hub is live with a video and an audio track, so
// that DESCRIBE lists both at once.
func waitAV(t *testing.T, h *hub.Hub) {
	t.Helper()
	require.Eventually(t, func() bool { return h.Live() && len(h.TrackConfigs()) >= 2 }, 15*time.Second,
		5*time.Millisecond, "hub live with video and audio")
}

// readRTSP reads u with conform.ReadRTSP until the end of the stream, in
// the background.
func readRTSP(u string) <-chan capResult {
	ch := make(chan capResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), runLimit)
		defer cancel()
		c, err := conform.ReadRTSP(ctx, u, conform.ReadOptions{Timeout: rtspOutRead})
		ch <- capResult{c, err}
	}()
	return ch
}

// epochStarts returns the PTS of the first video frame of each hub epoch
// after the first in hv.
func epochStarts(hv []media.Frame) []int64 {
	var out []int64
	for i := 1; i < len(hv); i++ {
		if hv[i].Epoch != hv[i-1].Epoch {
			out = append(out, hv[i].PTS)
		}
	}
	return out
}

// joinedVideo returns the hub video frames a subscriber that joined at the
// keyframe hv[k] receives: from it on, but for the RASL frames the hub's
// join gate drops after it (those up to the first trailing picture, a
// non-RASL frame presented after the keyframe), whose references precede
// the join.
func joinedVideo(hv []media.Frame, k int) []media.Frame {
	out := []media.Frame{hv[k]}
	gated := true
	for _, f := range hv[k+1:] {
		if gated && !f.RASL && f.PTS > hv[k].PTS {
			gated = false
		}
		if gated && f.RASL {
			continue
		}
		out = append(out, f)
	}
	return out
}

// rtspJoin returns the hub keyframe a player that received n video frames
// up to the end of hv joined at, and the video frames it was sent.
func rtspJoin(t *testing.T, hv []media.Frame, n int) (int, []media.Frame) {
	t.Helper()
	for k := len(hv) - 1; k >= 0; k-- {
		if !hv[k].Key {
			continue
		}
		if w := joinedVideo(hv, k); len(w) == n {
			return k, w
		} else if len(w) > n {
			break
		}
	}
	require.Failf(t, "no join keyframe", "%d video frames received, the hub has %d", n, len(hv))
	return 0, nil
}

// assertRTSPMatchesHub checks that a player that never lost a frame
// received exactly the hub's frames from its join keyframe on, up to the
// end of hubFrames: every video frame (but the RASL frames the hub's join
// gate drops), with PTS PTS−b in 90 kHz ticks (b the keyframe's DTS, the
// RTP-Info origin), its key flag, the parameter sets of its hub config (in
// band, as ReadRTSP rebuilds the config from them) and its capture epoch
// numbered from the keyframe's hub epoch; and every audio frame written
// after that keyframe and presented at or after it, with PTS PTS−b within
// one tick (the audio clock's rounding) and the capture epoch its PTS falls
// in.
func assertRTSPMatchesHub(t *testing.T, hubFrames, got []media.Frame) {
	t.Helper()
	hv, hvAt := byKind(hubFrames, media.KindVideo)
	gv, _ := byKind(got, media.KindVideo)
	require.NotEmpty(t, gv, "video received")
	k, wv := rtspJoin(t, hv, len(gv))
	base, keyPTS, epoch0 := hv[k].DTS, hv[k].PTS, hv[k].Epoch
	for i, f := range gv {
		w := wv[i]
		require.Equal(t, w.PTS-base, f.PTS, "video %d PTS", i)
		require.Equal(t, w.Key, f.Key, "video %d key", i)
		require.Equal(t, w.Epoch-epoch0+1, f.Epoch, "video %d epoch", i)
		require.Equal(t, w.Config.SPS, f.Config.SPS, "video %d SPS", i)
		require.Equal(t, w.Config.PPS, f.Config.PPS, "video %d PPS", i)
		require.Equal(t, w.Config.VPS, f.Config.VPS, "video %d VPS", i)
	}
	starts := epochStarts(hv[k:])
	var want []media.Frame
	for _, f := range hubFrames[hvAt[k]:] {
		if f.Kind() == media.KindAudio && f.PTS >= keyPTS {
			want = append(want, f)
		}
	}
	ga, _ := byKind(got, media.KindAudio)
	require.Len(t, ga, len(want), "audio frames from the join keyframe on")
	for i, f := range ga {
		d := f.PTS - (want[i].PTS - base)
		require.LessOrEqual(t, max(d, -d), int64(1), "audio %d PTS: got %d, hub %d", i, f.PTS, want[i].PTS-base)
		ep := uint32(1)
		for _, s := range starts {
			if f.PTS >= s-base {
				ep++
			}
		}
		require.Equal(t, ep, f.Epoch, "audio %d epoch", i)
	}
}

// probeRTSPStreams runs ffprobe on u over transport and returns its
// streams as type:codec.
func probeRTSPStreams(ctx context.Context, ffprobe, u, transport string) ([]string, error) {
	out, err := exec.CommandContext(ctx, ffprobe, "-v", "error", "-rtsp_transport", transport,
		"-show_entries", "stream=codec_type,codec_name", "-of", "json", u).Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe: %w", err)
	}
	var v struct {
		Streams []struct {
			Type  string `json:"codec_type"`
			Codec string `json:"codec_name"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, fmt.Errorf("ffprobe: %w", err)
	}
	s := make([]string, 0, len(v.Streams))
	for _, st := range v.Streams {
		s = append(s, st.Type+":"+st.Codec)
	}
	return s, nil
}

// describe returns the SDP the play output answers for u, opening a
// session and closing it at once.
func describe(t *testing.T, u string) (rtsp.Description, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), rtspOutRead)
	defer cancel()
	c, err := rtsp.Dial(ctx, u, rtsp.Config{})
	if err != nil {
		return rtsp.Description{}, fmt.Errorf("e2e: describe: %w", err)
	}
	d := c.Description()
	_ = c.Close()
	return d, nil
}

const (
	// tsOutApp is the app of every SRT stream ID: live/<name>.
	tsOutApp = "live"
	// tsOutRead bounds every read's set-up and every wait for the next data.
	tsOutRead = 15 * time.Second
	// The TS PIDs of tsstream's tracks 0 (video) and 1 (audio).
	videoPID = 256
	audioPID = 257
)

// chainAtEOF is ingest.OpenDev for inputs that play one after the other, by
// URL: each input but the last opens once, only after the one before it
// has ended, and its end is a failure, so that the pipeline fails over to
// the next one; the last opens once the one before it has ended and ends
// the run at its end.
func chainAtEOF(urls ...string) func(ctx context.Context, u string) (ingest.Reader, error) {
	ended := make([]chan struct{}, len(urls))
	once := make([]sync.Once, len(urls))
	opened := make([]atomic.Bool, len(urls))
	for i := range ended {
		ended[i] = make(chan struct{})
	}
	return func(ctx context.Context, u string) (ingest.Reader, error) {
		i := slices.Index(urls, u)
		if i < 0 {
			return nil, fmt.Errorf("e2e: unknown input %s", u)
		}
		if i > 0 {
			select {
			case <-ended[i-1]:
			case <-ctx.Done():
				return nil, ctx.Err() //nolint:wrapcheck // the pipeline wraps it
			}
		}
		if opened[i].Swap(true) {
			return nil, errPrimaryEnded
		}
		r, err := ingest.OpenDev(ctx, ingest.Input{URL: u}, ingest.Env{})
		if err != nil || i == len(urls)-1 {
			return r, err //nolint:wrapcheck // the pipeline wraps it
		}
		return eofFails{Reader: r, ended: func() { once[i].Do(func() { close(ended[i]) }) }}, nil
	}
}

// liveRun starts a run over inputs (open as in runOptions) with a live
// packager on the real clock, subscribed before the first write.
func liveRun(t *testing.T, inputs []string, open func(ctx context.Context, u string) (ingest.Reader, error)) (*pipelineRun, *live.Packager) {
	t.Helper()
	var p *live.Packager
	done := make(chan struct{})
	r := startRun(t, runOptions{inputs: inputs, open: open, prepare: func(h *hub.Hub) {
		p = live.NewPackager(h, live.Options{})
		sub := h.Subscribe("packager", bigQueue)
		go func() {
			defer close(done)
			p.Run(context.Background(), sub)
		}()
	}})
	t.Cleanup(func() {
		r.cancel()
		r.wait()
		<-done
	})
	return r, p
}

// waitListed waits until the packager lists n segments.
func waitListed(t *testing.T, p *live.Packager, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return p.Snapshot().Listed >= n }, 30*time.Second, 20*time.Millisecond,
		"%d segments listed", n)
}

// acceptHookListener passes every accepted connection to hook.
type acceptHookListener struct {
	net.Listener
	hook func(net.Conn)
}

func (l acceptHookListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.hook(c)
	}
	return c, err //nolint:wrapcheck // net.Listener contract
}

// serveHTTP serves the live packagers and HTTP-TS of the named streams on
// addr (a free port when empty) until the test ends, and returns the
// origin, http://host:port. queue is HTTP-TS's subscription queue (0 for
// the default); hook, when set, sees every accepted connection.
func serveHTTP(t *testing.T, addr string, hubs map[string]*hub.Hub, packs map[string]*live.Packager, queue int, hook func(net.Conn)) string {
	t.Helper()
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	l, err := new(net.ListenConfig).Listen(context.Background(), "tcp", addr)
	require.NoError(t, err)
	if hook != nil {
		l = acceptHookListener{Listener: l, hook: hook}
	}
	mux := http.NewServeMux()
	mux.Handle("GET /live/{stream}/stream.ts", httpts.Handler(func(name string) (*hub.Hub, bool) {
		h, ok := hubs[name]
		return h, ok
	}, queue))
	mux.Handle("/live/", live.Handler(func(name string) (*live.Packager, bool) {
		p, ok := packs[name]
		return p, ok
	}))
	srv := &httptest.Server{Listener: l, Config: &http.Server{Handler: mux, ReadHeaderTimeout: tsOutRead}}
	srv.Start()
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	return srv.URL
}

// srtOut is an SRT output on its own listener.
type srtOut struct {
	srv  *srtout.Server
	addr string
}

// serveSRT serves hubs by stream name on addr (a free port when empty)
// until the test ends.
func serveSRT(t *testing.T, addr string, opt srtout.Options, hubs map[string]*hub.Hub) *srtOut {
	t.Helper()
	if addr == "" {
		addr = fmt.Sprintf("127.0.0.1:%d", freeUDPPort(t))
	}
	srv := srtout.New(func(name string) (*hub.Hub, bool) {
		h, ok := hubs[name]
		return h, ok
	}, opt)
	require.NoError(t, srv.Listen(addr))
	served := make(chan error, 1)
	go func() { served <- srv.Serve() }()
	t.Cleanup(func() {
		assert.NoError(t, srv.Close())
		select {
		case err := <-served:
			assert.ErrorIs(t, err, srtout.ErrServerClosed)
		case <-time.After(tsOutRead):
			t.Error("Serve did not return after Close")
		}
	})
	return &srtOut{srv: srv, addr: srv.Addr().String()}
}

// url is the SRT URL of the stream s, with the plain stream ID.
func (o *srtOut) url() string {
	return "srt://" + o.addr + "?streamid=" + tsOutApp + "/s"
}

// srtReadLatency is the SRT latency of the receivers whose frames are
// compared with the hub's one by one: SRT drops what is later than its
// latency, and a loaded host stalls a receiver, or the server, for longer
// than the default 120 ms. What such a scenario judges is what the server
// sends, not how fast the host repairs it.
const srtReadLatency = time.Second

// readURL is url with srtReadLatency, for conform.ReadTS.
func (o *srtOut) readURL() string {
	return o.url() + "&latency=" + strconv.FormatInt(srtReadLatency.Milliseconds(), 10)
}

// readTS reads u with conform.ReadTS until the end of the stream, in the
// background.
func readTS(u string) <-chan capResult {
	ch := make(chan capResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), runLimit)
		defer cancel()
		c, err := conform.ReadTS(ctx, u, conform.ReadOptions{Timeout: tsOutRead})
		ch <- capResult{c, err}
	}()
	return ch
}

// rawResult is the bytes one raw read received, and how it ended.
type rawResult struct {
	b   []byte
	err error
}

// rawSRT reads the bytes an SRT receiver of streamID at addr gets until the
// stream ends, in the background, with srtReadLatency.
func rawSRT(addr, streamID string) <-chan rawResult {
	ch := make(chan rawResult, 1)
	go func() {
		cfg := srt.DefaultConfig()
		cfg.StreamId = streamID
		cfg.Latency = srtReadLatency
		cfg.ConnectionTimeout = tsOutRead
		c, err := srt.Dial("srt", addr, cfg)
		if err != nil {
			ch <- rawResult{err: err}
			return
		}
		stop := time.AfterFunc(runLimit, func() { _ = c.Close() })
		defer stop.Stop()
		defer func() { _ = c.Close() }()
		var out []byte
		buf := make([]byte, 1500)
		for {
			n, err := c.Read(buf)
			out = append(out, buf[:n]...)
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = nil
				}
				ch <- rawResult{b: out, err: err}
				return
			}
		}
	}()
	return ch
}

// rawHTTP reads the body of u until it ends, in the background.
func rawHTTP(u string) <-chan rawResult { return rawHTTPWith(http.DefaultClient, u) }

// rawHTTPWith is rawHTTP through the client c, which must have no Timeout.
func rawHTTPWith(c *http.Client, u string) <-chan rawResult {
	ch := make(chan rawResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), runLimit)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			ch <- rawResult{err: err}
			return
		}
		resp, err := c.Do(req)
		if err != nil {
			ch <- rawResult{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		ch <- rawResult{b: b, err: err}
	}()
	return ch
}

func waitRawResult(t *testing.T, ch <-chan rawResult) []byte {
	t.Helper()
	select {
	case r := <-ch:
		require.NoError(t, r.err)
		require.NotEmpty(t, r.b)
		return r.b
	case <-time.After(runLimit + tsOutRead):
		t.Fatal("the raw read did not end")
		return nil
	}
}

// conformBytes has conform.ReadTS read b, served over HTTP.
func conformBytes(t *testing.T, b []byte) conform.Capture {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(b)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), tsOutRead)
	defer cancel()
	c, err := conform.ReadTS(ctx, srv.URL+"/s.ts", conform.ReadOptions{Timeout: tsOutRead})
	require.NoError(t, err)
	return c
}

// decodeBytes has ffmpeg decode b with -xerror and returns its stderr.
func decodeBytes(t *testing.T, ffmpeg string, b []byte) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "capture.ts")
	require.NoError(t, os.WriteFile(f, b, 0o600))
	cmd := exec.CommandContext(t.Context(), ffmpeg, "-hide_banner", "-nostdin", "-v", "error", "-xerror",
		"-i", f, "-f", "null", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Run(), e2eShow(stderr.String()))
	return stderr.String()
}

// tsFrames demuxes b with the ingest TS demuxer.
func tsFrames(t *testing.T, b []byte) []media.Frame {
	t.Helper()
	d, err := ts.NewDemuxer(bytes.NewReader(b))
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

// patPMT returns the PMT PID of the first program a PAT payload lists, or
// -1.
func patPMT(payload []byte) int {
	if len(payload) < 1 {
		return -1
	}
	p := int(payload[0])
	if len(payload) < 1+p+12 {
		return -1
	}
	sec := payload[1+p:]
	end := min(3+(int(sec[1]&0x0F)<<8|int(sec[2]))-4, len(sec))
	for j := 8; j+4 <= end; j += 4 {
		if prog := int(sec[j])<<8 | int(sec[j+1]); prog != 0 {
			return int(sec[j+2]&0x1F)<<8 | int(sec[j+3])
		}
	}
	return -1
}

// pesHead returns the PTS of the PES that a payload starts (-1 when it has
// none) and the H.264 NAL unit types that start in the payload's data.
func pesHead(b []byte) (pts int64, nals []int) {
	if len(b) < 9 || b[0] != 0 || b[1] != 0 || b[2] != 1 {
		return -1, nil
	}
	pts = -1
	if b[7]&0x80 != 0 && len(b) >= 14 {
		pts = int64(b[9]>>1&7)<<30 | int64(b[10])<<22 | int64(b[11]>>1)<<15 | int64(b[12])<<7 | int64(b[13]>>1)
	}
	es := b[min(9+int(b[8]), len(b)):]
	for i := 0; i+3 < len(es); i++ {
		if es[i] == 0 && es[i+1] == 0 && es[i+2] == 1 {
			nals = append(nals, int(es[i+3]&0x1F))
		}
	}
	return pts, nals
}

// tsGaps checks, packet by packet, every resume of a TS stream after hub
// loss (a video packet with the discontinuity_indicator): a PAT and a PMT
// since the previous video packet, the indicator on a packet that starts a
// PES of an H.264 keyframe (SPS or IDR slice in its first packet), and the
// first audio packet after it carrying the indicator and starting a PES
// presented at or after the keyframe. It returns the number of resumes.
func tsGaps(t *testing.T, b []byte) (gaps int) {
	t.Helper()
	r := mpegts.NewReader(bytes.NewReader(b))
	pmtPID := -1
	var pat, pmt, awaitAudio bool
	var resume int64
	for {
		p, err := r.Next()
		if errors.Is(err, io.EOF) {
			return gaps
		}
		require.NoError(t, err)
		switch {
		case p.PID == 0:
			pat = true
			if pmtPID < 0 {
				pmtPID = patPMT(p.Payload)
			}
		case int(p.PID) == pmtPID:
			pmt = pat
		case p.PID == videoPID:
			if p.Discontinuity {
				gaps++
				require.True(t, pat && pmt, "resume %d: a PAT and a PMT before the keyframe", gaps)
				require.True(t, p.PUSI, "resume %d: the indicator on a PES start", gaps)
				pts, nals := pesHead(p.Payload)
				require.True(t, slices.Contains(nals, 5) || slices.Contains(nals, 7),
					"resume %d: a keyframe first (NAL types %v)", gaps, nals)
				resume, awaitAudio = pts, true
			}
			pat, pmt = false, false
		case p.PID == audioPID:
			if awaitAudio {
				require.True(t, p.Discontinuity, "resume %d: the indicator on the first audio packet", gaps)
				require.True(t, p.PUSI, "resume %d: audio resumes on a PES start", gaps)
				pts, _ := pesHead(p.Payload)
				require.GreaterOrEqual(t, pts, resume, "resume %d: audio presented before the keyframe is dropped", gaps)
				awaitAudio = false
			} else {
				require.False(t, p.Discontinuity, "an audio discontinuity only after a video resume")
			}
		}
	}
}

// assertTSMatchesHub checks that a TS reader that lost nothing read the
// hub's frames from a video keyframe to the end of the stream: per kind, the
// last frames received are the hub's last, with one timestamp offset over
// every frame (TS carries the hub's timestamps; a demuxer may rebase them),
// and the key flags.
func assertTSMatchesHub(t *testing.T, hubFrames, got []media.Frame) {
	t.Helper()
	hv, _ := byKind(hubFrames, media.KindVideo)
	gv, _ := byKind(got, media.KindVideo)
	require.NotEmpty(t, gv, "video received")
	require.LessOrEqual(t, len(gv), len(hv))
	k := len(hv) - len(gv)
	require.True(t, hv[k].Key, "the reader starts at hub video frame %d, a keyframe", k)
	off := hv[len(hv)-1].DTS - gv[len(gv)-1].DTS
	for i, f := range gv {
		w := hv[k+i]
		require.Equal(t, w.DTS-off, f.DTS, "video %d DTS", i)
		require.Equal(t, w.PTS-off, f.PTS, "video %d PTS", i)
		require.Equal(t, w.Key, f.Key, "video %d key", i)
	}
	ha, _ := byKind(hubFrames, media.KindAudio)
	ga, _ := byKind(got, media.KindAudio)
	require.LessOrEqual(t, len(ga), len(ha))
	ka := len(ha) - len(ga)
	for i, f := range ga {
		require.Equal(t, ha[ka+i].PTS-off, f.PTS, "audio %d PTS", i)
	}
	if len(ga) > 0 {
		t.Logf("joined at hub video %d (PTS %d), first audio at PTS %d", k, hv[k].PTS, ha[ka].PTS)
	}
}

// tsResumes checks the frames of a TS reader that read to the hub's end but
// lost frames on the way: every frame is a hub frame (by PTS, one offset
// over the stream, tsOffset), with the hub frame's DTS and key flag; the
// first video frame and the first after every gap are keyframes. The
// reader's last video frame lies in the hub's last GOP or the one before
// it: a loss there leaves no keyframe to resume at, so the tail can be
// missing, but a reader cut off earlier fails. It returns the number of
// gaps.
func tsResumes(t *testing.T, hubFrames, got []media.Frame) (gaps int) {
	t.Helper()
	hv, _ := byKind(hubFrames, media.KindVideo)
	gv, _ := byKind(got, media.KindVideo)
	require.NotEmpty(t, gv, "video received")
	at := map[int64]int{}
	for i, f := range hv {
		at[f.PTS] = i
	}
	off := tsOffset(t, hv, gv, at, true)
	prev := -1
	for i, f := range gv {
		j, ok := at[f.PTS+off]
		require.True(t, ok, "video %d (PTS %d) is a hub frame", i, f.PTS+off)
		require.Equal(t, hv[j].DTS-off, f.DTS, "video %d DTS", i)
		require.Equal(t, hv[j].Key, f.Key, "video %d key", i)
		switch {
		case i == 0:
			require.True(t, hv[j].Key, "the first frame is a keyframe")
		case j != prev+1:
			require.Greater(t, j, prev, "video %d in decode order", i)
			require.True(t, hv[j].Key, "the first frame after a gap is a keyframe (hub video %d after %d)", j, prev)
			gaps++
		}
		prev = j
	}
	requireNearEnd(t, hv, prev, "reader")
	ha, _ := byKind(hubFrames, media.KindAudio)
	pts := map[int64]bool{}
	for _, f := range ha {
		pts[f.PTS] = true
	}
	ga, _ := byKind(got, media.KindAudio)
	for i, f := range ga {
		require.True(t, pts[f.PTS+off], "audio %d (PTS %d) is a hub frame", i, f.PTS+off)
	}
	return gaps
}

// requireNearEnd requires a lossy reader's last video frame, hub video
// last of hv, to lie in the hub's last GOP or the one before it: a reader
// still skipping at the hub's last keyframe (the subscriber's send of it
// failed, or its skip began after it) gets no keyframe to resume at, so its
// tail can be missing, but a reader cut off earlier fails. who names the
// reader in the message.
func requireNearEnd(t *testing.T, hv []media.Frame, last int, who string) {
	t.Helper()
	var keys []int
	for i, f := range hv {
		if f.Key {
			keys = append(keys, i)
		}
	}
	require.NotEmpty(t, keys, "hub keyframes")
	tail := keys[max(0, len(keys)-2)]
	require.GreaterOrEqual(t, last, tail,
		"the %s's last video frame (hub video %d of %d) is in the hub's last two GOPs (from hub video %d)",
		who, last, len(hv), tail)
}

// tsOffset returns the offset from a lossy reader's video timestamps to the
// hub's: the one under which every video frame the reader got, from its
// first (a keyframe), is a hub frame (by PTS) with the same key flag and
// payload and, with dts, the same DTS (RTSP carries no DTS: ReadRTSP derives it from the
// PTS). The reader's last frame is not aligned with the hub's, because a
// loss in the hub's last GOP leaves no keyframe to resume at and the
// reader's tail is missing; requireNearEnd bounds it. at maps each hub
// video PTS to its index in hv.
//
// It assumes that no run of the hub's GOPs repeats the reader's frames
// under another offset. Timestamps and key flags alone do repeat, one GOP
// on, for a reader whose tail misses the last GOP: the payloads tell those
// apart. A stream that loops a clip repeats the payloads too: two offsets
// fit only when the reader got nothing from the last loop's span, and then
// the test fails. The assumption can cause a false failure, never a false
// pass.
func tsOffset(t *testing.T, hv, gv []media.Frame, at map[int64]int, dts bool) int64 {
	t.Helper()
	var offs []int64
	for _, k := range hv {
		if !k.Key {
			continue
		}
		off := k.PTS - gv[0].PTS
		ok := true
		for _, f := range gv {
			j, found := at[f.PTS+off]
			if !found || hv[j].Key != f.Key || dts && hv[j].DTS-off != f.DTS ||
				!slices.EqualFunc(hv[j].Data, f.Data, bytes.Equal) {
				ok = false
				break
			}
		}
		if ok {
			offs = append(offs, off)
		}
	}
	require.Len(t, offs, 1, "one hub keyframe aligns every video frame the reader got; offsets %v", offs)
	return offs[0]
}

// TestTSOffsetTailLost aligns a reader whose tail misses the hub's last GOP:
// its timestamps and key flags also fit one GOP on, its payloads do not.
func TestTSOffsetTailLost(t *testing.T) {
	const gop, gops, step = 5, 4, 3600
	hv := make([]media.Frame, gop*gops)
	at := map[int64]int{}
	for i := range hv {
		ts := int64(i) * step
		hv[i] = media.Frame{PTS: ts, DTS: ts, Key: i%gop == 0, Data: [][]byte{{byte(i)}}}
		at[ts] = i
	}
	const base = gop * step
	gv := make([]media.Frame, 0, gop*(gops-2))
	for _, f := range hv[gop : gop*(gops-1)] {
		f.PTS -= base
		f.DTS -= base
		gv = append(gv, f)
	}
	assert.Equal(t, int64(base), tsOffset(t, hv, gv, at, true))
}

// bgResult is what a function run by inBackground returned.
type bgResult[T any] struct {
	v   T
	err error
}

// inBackground runs f with a context bounded by runLimit in a goroutine and
// delivers its result on the channel it returns.
func inBackground[T any](f func(ctx context.Context) (T, error)) <-chan bgResult[T] {
	ch := make(chan bgResult[T], 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), runLimit)
		defer cancel()
		v, err := f(ctx)
		ch <- bgResult[T]{v, err}
	}()
	return ch
}

// probeTime is one packet as ffprobe reports it, in seconds.
type probeTime struct {
	pts, dts float64
	hasDTS   bool
	key      bool
}

// probeVideoTimes runs ffprobe on u, with extra options before it, until
// the stream ends and returns its video packets.
func probeVideoTimes(ctx context.Context, ffprobe, u string, extra ...string) ([]probeTime, error) {
	args := append([]string{
		"-v", "error", "-select_streams", "v",
		"-show_entries", "packet=pts_time,dts_time,flags", "-of", "json",
	}, extra...)
	out, err := exec.CommandContext(ctx, ffprobe, append(args, u)...).Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe: %w", err)
	}
	var v struct {
		Packets []struct {
			PTS   string `json:"pts_time"`
			DTS   string `json:"dts_time"`
			Flags string `json:"flags"`
		} `json:"packets"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, fmt.Errorf("ffprobe: %w", err)
	}
	pkts := make([]probeTime, 0, len(v.Packets))
	for _, p := range v.Packets {
		pts, err := strconv.ParseFloat(p.PTS, 64)
		if err != nil {
			return nil, fmt.Errorf("ffprobe: pts_time %q: %w", p.PTS, err)
		}
		dts, derr := strconv.ParseFloat(p.DTS, 64)
		pkts = append(pkts, probeTime{pts: pts, dts: dts, hasDTS: derr == nil, key: strings.HasPrefix(p.Flags, "K")})
	}
	return pkts, nil
}

// pyramidRef returns the video packets of h264_pyramid.ts from its
// reference file, in seconds.
func pyramidRef(t *testing.T) []probeTime {
	t.Helper()
	var out []probeTime
	sc := bufio.NewScanner(bytes.NewReader(fixtureBytes(t, "h264_pyramid_dts.txt")))
	for sc.Scan() {
		f := strings.Split(strings.TrimSpace(sc.Text()), ",")
		if len(f) < 3 {
			continue
		}
		pts, err := strconv.ParseInt(f[0], 10, 64)
		require.NoError(t, err)
		dts, err := strconv.ParseInt(f[1], 10, 64)
		require.NoError(t, err)
		out = append(out, probeTime{pts: float64(pts) / 90000, dts: float64(dts) / 90000, hasDTS: true, key: strings.HasPrefix(f[2], "K")})
	}
	require.NoError(t, sc.Err())
	require.NotEmpty(t, out)
	return out
}

// assertReorder checks ffprobe's video packets against want, aligned at
// their first packets when prefix is set, else at their last: per packet
// the key flag and the composition offset pts−dts within 1.5 ms, and the
// dts increasing. It returns how many packets have a composition offset.
func assertReorder(t *testing.T, want, got []probeTime, prefix bool) (reordered int) {
	t.Helper()
	require.LessOrEqual(t, len(got), len(want))
	w := want[len(want)-len(got):]
	if prefix {
		w = want[:len(got)]
	}
	prev := math.Inf(-1)
	for i, p := range got {
		require.True(t, p.hasDTS, "packet %d has a dts", i)
		require.Equal(t, w[i].key, p.key, "packet %d key", i)
		require.InDelta(t, w[i].pts-w[i].dts, p.pts-p.dts, 0.0015, "packet %d pts−dts", i)
		require.Greater(t, p.dts, prev, "packet %d dts increasing", i)
		prev = p.dts
		if p.pts-p.dts > 0.0005 {
			reordered++
		}
	}
	return reordered
}

// hubTimes returns the hub's video frames as ffprobe would report them, in
// seconds.
func hubTimes(frames []media.Frame) []probeTime {
	hv, _ := byKind(frames, media.KindVideo)
	out := make([]probeTime, 0, len(hv))
	for _, f := range hv {
		out = append(out, probeTime{pts: float64(f.PTS) / 90000, dts: float64(f.DTS) / 90000, hasDTS: true, key: f.Key})
	}
	return out
}

// probeBase packages and serves the fixture name as TestPackagerFFprobe does,
// for ffprobe, until the test ends, and returns the stream's base URL.
func probeBase(t *testing.T, name string) string {
	t.Helper()
	data := fixtureBytes(t, name)
	var last int64
	for _, s := range clockSteps(t, name, time.Now) {
		last = max(last, s.f.PTS)
	}
	t0 := time.Now().Add(-media.ToDuration(last) - 5*time.Second)
	fd := pipelineFeed(data, func() time.Time { return t0 })
	p, _ := packFeed(t, fd, time.Now)
	return serve(t, p, fd)
}

// testHTTPTSSlowConsumer runs the http-ts/slow-consumer cell on the run
// that start starts: a single-epoch stream of about 18 s.
func testHTTPTSSlowConsumer(t *testing.T, start func(t *testing.T) *pipelineRun) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	r := start(t)
	origin := serveHTTP(t, "", map[string]*hub.Hub{"s": r.h}, nil, 32, shrinkSend)
	waitAV(t, r.h)
	normalCh := rawHTTP(origin + "/live/s/stream.ts")
	proxy := slowProxy(t, strings.TrimPrefix(origin, "http://"), 100<<10, 4*time.Second)
	slowCh := rawHTTP("http://" + proxy + "/live/s/stream.ts")

	r.check(t, []uint32{1})
	normal := waitRawResult(t, normalCh)
	slow := waitRawResult(t, slowCh)
	assert.Zero(t, tsGaps(t, normal))
	assertTSMatchesHub(t, r.col.frames, tsFrames(t, normal))
	resumes := tsGaps(t, slow)
	require.Positive(t, resumes, "the throttled client lost frames and resumed")
	sf := tsFrames(t, slow)
	gaps := tsResumes(t, r.col.frames, sf)
	assert.Equal(t, resumes, gaps, "a gap in the frames at every resume")
	for name, b := range map[string][]byte{"normal": normal, "throttled": slow} {
		c := conformBytes(t, b)
		assert.Empty(t, c.Violations, name)
		assert.Empty(t, decodeBytes(t, ffmpeg, b), name)
	}
	t.Logf("hub %s; normal %d bytes; throttled %d bytes, %s, %d resumes", kindCounts(r.col.frames),
		len(normal), len(slow), kindCounts(sf), resumes)
}

// testSRTSteady runs the srt/steady-state cell on the run that start
// starts, a single-epoch stream with AAC audio and video in codec video,
// which ffprobe lists as probe.
func testSRTSteady(t *testing.T, start func(t *testing.T) *pipelineRun, video media.Codec, probe []string) {
	t.Parallel()
	ffprobe := testpeer.Require(t, "ffprobe", "srt")
	r := start(t)
	o := serveSRT(t, "", srtout.Options{}, map[string]*hub.Hub{"s": r.h})
	waitAV(t, r.h)
	capCh := readTS(o.readURL())
	probeCh := inBackground(func(ctx context.Context) ([]string, error) {
		return probeStreams(ctx, ffprobe, o.url())
	})

	r.check(t, []uint32{1})
	c := waitCapture(t, capCh)
	assert.Empty(t, c.Violations)
	assertCodecs(t, c.Frames, video, media.CodecAAC)
	assertTSMatchesHub(t, r.col.frames, c.Frames)
	pr := <-probeCh
	require.NoError(t, pr.err)
	assert.ElementsMatch(t, probe, pr.v)
	require.Eventually(t, func() bool { return o.srv.Stats().Conns == 0 }, tsOutRead, 10*time.Millisecond)
	st := o.srv.Stats()
	assert.Zero(t, st.Resyncs)
	assert.Zero(t, st.EndedStalled)
	assert.Zero(t, st.EndedError)
	t.Logf("hub %s; read %s; ffprobe %v; srt %+v", kindCounts(r.col.frames), kindCounts(c.Frames), pr.v, st)
}

// failoverSource is gapSource with mid, looped midPasses times, between
// the two runs of h264_aac.ts.
func failoverSource(t *testing.T, ffmpeg, mid string, midPasses, av int) (*pipelineRun, *live.Packager, string) {
	t.Helper()
	inputs := []string{
		fileURL(loopClip(t, ffmpeg, "h264_aac.ts", 2, 0), ""),
		fileURL(loopClip(t, ffmpeg, mid, midPasses, 0), ""),
		fileURL(loopClip(t, ffmpeg, "h264_aac.ts", av, 0), ""),
	}
	r, p := liveRun(t, inputs, chainAtEOF(inputs...))
	origin := serveHTTP(t, "", map[string]*hub.Hub{"s": r.h}, map[string]*live.Packager{"s": p}, 0, nil)
	return r, p, origin
}
