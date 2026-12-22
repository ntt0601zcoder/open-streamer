package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/internal/ts"
)

// The peer programs: ffmpeg runs and their arguments, MediaMTX, VLC and
// GStreamer players and their pass rules, free ports and process groups.

var (
	portsMu sync.Mutex
	ports   = map[int]bool{}
)

// freeUDPPort returns a UDP port that was free a moment ago and that no
// other test of this package was given. Another process can still bind it
// between its release here and the bind by its user; that rare flake is
// accepted.
func freeUDPPort(t *testing.T) int {
	t.Helper()
	portsMu.Lock()
	defer portsMu.Unlock()
	for {
		pc, err := new(net.ListenConfig).ListenPacket(context.Background(), "udp", "127.0.0.1:0")
		require.NoError(t, err)
		port := pc.LocalAddr().(*net.UDPAddr).Port
		require.NoError(t, pc.Close())
		if !ports[port] {
			ports[port] = true
			return port
		}
	}
}

// ffmpegProc is a running ffmpeg. done is closed when it has exited; err
// and stderr are set by then.
type ffmpegProc struct {
	cmd    *exec.Cmd
	done   chan struct{}
	err    error
	stderr bytes.Buffer
}

// startFFmpeg runs ffmpeg with args until it exits or the test ends.
func startFFmpeg(t *testing.T, ffmpeg string, args ...string) *ffmpegProc {
	t.Helper()
	p := &ffmpegProc{done: make(chan struct{})}
	p.cmd = exec.CommandContext(t.Context(), ffmpeg, append([]string{"-hide_banner", "-loglevel", "error", "-nostdin"}, args...)...)
	p.cmd.Stderr = &p.stderr
	require.NoError(t, p.cmd.Start())
	go func() {
		p.err = p.cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		_ = p.cmd.Process.Kill()
		<-p.done
	})
	return p
}

// requireExited checks that ffmpeg exits, within 10 s, without error.
func (p *ffmpegProc) requireExited(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Fatal("ffmpeg still running")
	}
	require.NoError(t, p.err, e2eShow(p.stderr.String()))
}

// readerLog records the readers a pipeline opens, so that their counters
// can be read once the run has ended.
type readerLog struct {
	mu      sync.Mutex
	readers []ingest.Reader
}

// wrap returns open, ingest.OpenDev when nil, recording every reader it opens.
func (l *readerLog) wrap(open func(ctx context.Context, u string) (ingest.Reader, error)) func(ctx context.Context, u string) (ingest.Reader, error) {
	if open == nil {
		open = func(ctx context.Context, u string) (ingest.Reader, error) {
			return ingest.OpenDev(ctx, ingest.Input{URL: u}, ingest.Env{})
		}
	}
	return func(ctx context.Context, u string) (ingest.Reader, error) {
		r, err := open(ctx, u)
		if err == nil {
			l.mu.Lock()
			l.readers = append(l.readers, r)
			l.mu.Unlock()
		}
		return r, err
	}
}

// stats sums the counters of every reader opened.
func (l *readerLog) stats() map[string]uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]uint64{}
	for _, r := range l.readers {
		for k, v := range r.Stats() {
			out[k] += v
		}
	}
	return out
}

// freeTCPPort returns a TCP port that was free a moment ago and that no
// other test of this package was given (see freeUDPPort).
func freeTCPPort(t *testing.T) int {
	t.Helper()
	portsMu.Lock()
	defer portsMu.Unlock()
	for {
		l, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		port := l.Addr().(*net.TCPAddr).Port
		require.NoError(t, l.Close())
		if !ports[port] {
			ports[port] = true
			return port
		}
	}
}

// tcpListening reports whether a TCP socket listens on port, from procfs;
// known is false where there is no procfs.
func tcpListening(port int) (listening, known bool) {
	suffix := fmt.Sprintf(":%04X", port)
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		known = true
		for line := range strings.SplitSeq(string(b), "\n") {
			// sl local_address rem_address st …; st 0A is LISTEN.
			if f := strings.Fields(line); len(f) > 3 && strings.HasSuffix(f[1], suffix) && f[3] == "0A" {
				return true, true
			}
		}
	}
	return false, known
}

// waitListening waits until a TCP socket listens on port: procfs where
// there is one, else a connection that our RTMP listener drops at once.
func waitListening(t *testing.T, port int) {
	t.Helper()
	require.Eventually(t, func() bool {
		if up, known := tcpListening(port); known {
			return up
		}
		c, err := new(net.Dialer).DialContext(t.Context(), "tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	}, 10*time.Second, 20*time.Millisecond, "tcp port %d listening", port)
}

// mtxPath is a MediaMTX path unique to this test run, so that tests sharing
// one MediaMTX never meet.
func mtxPath(name string) string {
	return "osv2/" + name + "-" + rand.Text()[:10]
}

// mtxEnd closes ended and marks the run's source ended once done is closed,
// unless the run ends first.
func mtxEnd(r *pipelineRun, done <-chan struct{}, ended chan<- struct{}) {
	go func() {
		select {
		case <-done:
			close(ended)
			r.end()
		case <-r.stop:
		}
	}()
}

// mtxOpen opens the pull input, retrying until MediaMTX has the path ready:
// a path exists only once its publisher's tracks are known. Once ended is
// closed it stops retrying, so that the run's end is not delayed.
func mtxOpen(ended <-chan struct{}) func(ctx context.Context, u string) (ingest.Reader, error) {
	return func(ctx context.Context, u string) (ingest.Reader, error) {
		for {
			r, err := ingest.OpenDev(ctx, ingest.Input{URL: u}, ingest.Env{})
			if err == nil {
				return r, nil
			}
			select {
			case <-ended:
				return nil, err //nolint:wrapcheck // the pipeline wraps it
			case <-ctx.Done():
				return nil, err //nolint:wrapcheck // the pipeline wraps it
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
}

// rtspReady bounds the wait for a MediaMTX pull to deliver: a path is ready
// once its publisher's tracks are known, 2 to 2.5 s after it connects.
const rtspReady = 8 * time.Second

// ffmpegRTSP returns ffmpeg once it is known to publish RTSP over TCP.
func ffmpegRTSP(t *testing.T) string {
	t.Helper()
	ffmpeg := testpeer.Require(t, "ffmpeg", "tcp")
	testpeer.RequireMuxer(t, ffmpeg, "rtsp")
	return ffmpeg
}

var (
	helpOnce sync.Once
	helpText []byte
)

// ffmpegHelp returns ffmpeg's full help, read once (the tests use one
// ffmpeg); nil when it cannot be read.
func ffmpegHelp(ffmpeg string) []byte {
	helpOnce.Do(func() {
		out, err := exec.CommandContext(context.Background(), ffmpeg, "-hide_banner", "-h", "full").CombinedOutput()
		if err == nil {
			helpText = out
		}
	})
	return helpText
}

// rateArgs paces ffmpeg at real time with no initial burst, and, where ffmpeg
// has the option (7.1 and later), no catch-up: the default catch-up of 1.05
// would send the first seconds 5 % fast, which skews a relay's sender
// reports.
func rateArgs(t *testing.T, ffmpeg string) []string {
	t.Helper()
	args := []string{"-readrate", "1", "-readrate_initial_burst", "0"}
	if bytes.Contains(ffmpegHelp(ffmpeg), []byte("readrate_catchup")) {
		args = append(args, "-readrate_catchup", "1")
	}
	return args
}

// delayArgs returns the option that sets the muxer's maximum delay to 0
// (see rtspPublish).
func delayArgs(ffmpeg string) []string { return delayArgsFrom(ffmpegHelp(ffmpeg)) }

// delayArgsFrom picks "-max_delay 0" when ffmpeg's help lists it, else the
// older "-muxdelay 0", which sets the same field.
func delayArgsFrom(help []byte) []string {
	if bytes.Contains(help, []byte("-max_delay")) {
		return []string{"-max_delay", "0"}
	}
	return []string{"-muxdelay", "0"}
}

// rtspPublish starts ffmpeg publishing the TS clip, in real time, to
// MediaMTX at url. "-max_delay 0" (or "-muxdelay 0" on an ffmpeg without
// it, delayArgs) matters: ffmpeg's RTP muxer holds AAC
// frames back, aggregating them into one packet for up to the muxer's
// max_delay (0.7 s for RTSP), which makes the audio arrive 120 to 200 ms
// behind its video; a pull of the relay cannot know that, since MediaMTX
// builds its sender reports from arrival, and the tracks would start that
// far apart. ffmpeg's RTSP muxer refuses AAC without global headers,
// which a TS carries only as ADTS, so the clip is remuxed to MP4 first (a
// copy of every packet).
func rtspPublish(t *testing.T, ffmpeg, clip, url string) *ffmpegProc {
	t.Helper()
	mp4 := strings.TrimSuffix(clip, ".ts") + ".mp4"
	b, err := exec.CommandContext(t.Context(), ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin",
		"-i", clip, "-c", "copy", "-f", "mp4", mp4).CombinedOutput()
	require.NoError(t, err, e2eShow(string(b)))
	args := append(rateArgs(t, ffmpeg), "-i", mp4, "-c", "copy")
	args = append(args, delayArgs(ffmpeg)...)
	return startFFmpeg(t, ffmpeg, append(args, "-f", "rtsp", "-rtsp_transport", "tcp", url)...)
}

// mtxRules are the frame rules of a stream made from the fixture name and
// read from MediaMTX over RTSP: the default ones, but for the start offset
// of the tracks, which may be larger by the fixture's largest video
// PTS − DTS.
//
// MediaMTX times video by its decode time while its RTP timestamps carry
// the PTS, so it places audio about that much late against video, whatever
// fed it (our RTSP and RTMP play, HLS and SRT outputs, or an ffmpeg
// publisher). The PLAY response's RTP-Info and the sender reports both
// carry it, so a receiver that follows them, as RFC 3550 asks, keeps it.
// With the source's frames matched by payload to what our reader got,
// audio reads later relative to video than in the source by 145 to 160 ms
// for h264_aac.ts and h265_aac51.ts (whose largest PTS − DTS is 160 ms)
// relayed from our outputs, by 168 to 184 ms when ffmpeg publishes them,
// and by 208 to 224 ms for a published h264_pyramid.ts (200 ms). Most joins
// do not show it: the Clock drops the audio presented before the first
// keyframe, which leaves audio from just after it. A reader that joins
// less than that before a keyframe has got no such audio, and its audio
// starts up to the shift, plus the source's own 40 ms, after the
// keyframe's DTS, which its PTS leads by 80 ms in these clips. In 280 joins
// timed to land 5 to 77 ms before a keyframe, 73 started more than 40 ms
// apart and none more than 131 ms. The bound leaves room for the excess of
// ffmpeg's publishes over the largest PTS − DTS (up to 24 ms) only because
// the keyframe's PTS leads its DTS by more than that: a fixture whose
// keyframes lead by less needs a larger one. Our outputs' A/V alignment is
// not judged through the relay: the scenarios that read them directly
// compare every timestamp with the hub's.
func mtxRules(t *testing.T, name string) conform.FrameOptions {
	t.Helper()
	d, err := ts.NewDemuxerWithOptions(bytes.NewReader(fixtureBytes(t, name)), ts.DemuxOptions{Remap: true})
	require.NoError(t, err)
	var reorder int64
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if f.Kind() == media.KindVideo {
			reorder = max(reorder, f.PTS-f.DTS)
		}
	}
	require.Positive(t, reorder, "%s has reordered video", name)
	return conform.FrameOptions{MaxStartOffset: 3600 + reorder}
}

// startOffsets returns the frames' violations of the start-offset rule,
// each epoch judged by its own bound: maxOffset's, or the rule's default
// (40 ms) for an epoch it does not hold. It is for a run whose epochs come
// from different sources, one of them MediaMTX (mtxRules).
func startOffsets(frames []media.Frame, maxOffset map[uint32]int64) []conform.Violation {
	es := epochs(frames)
	out := make([]conform.Violation, 0, len(es))
	for _, e := range es {
		in := slices.DeleteFunc(slices.Clone(frames), func(f media.Frame) bool { return f.Epoch != e })
		out = append(out, onlyRule(conform.CheckFrames(in, conform.FrameOptions{MaxStartOffset: maxOffset[e]}), conform.RuleStartOffset)...)
	}
	return out
}

// onlyRule returns the violations of rule, and withoutRule the others.
func onlyRule(vs []conform.Violation, rule string) []conform.Violation {
	return slices.DeleteFunc(slices.Clone(vs), func(v conform.Violation) bool { return v.Rule != rule })
}

func withoutRule(vs []conform.Violation, rule string) []conform.Violation {
	return slices.DeleteFunc(slices.Clone(vs), func(v conform.Violation) bool { return v.Rule == rule })
}

// Each epoch is held to its own bound: the larger one of an epoch read from
// MediaMTX does not loosen the next epoch's.
func TestStartOffsets(t *testing.T) {
	const late = 4244 // ticks; what a join of TestFailoverRTSPtoRTMP got
	video := &media.TrackConfig{Codec: media.CodecH264}
	audio := &media.TrackConfig{Codec: media.CodecAAC}
	epoch := func(e uint32, dts int64) []media.Frame {
		return []media.Frame{
			{Track: 0, Config: video, Epoch: e, DTS: dts, PTS: dts, Key: true},
			{Track: 1, Config: audio, Epoch: e, DTS: dts + late, PTS: dts + late, Key: true},
		}
	}
	frames := append(epoch(1, 0), epoch(2, 90000)...)
	bound := mtxRules(t, "h264_aac.ts").MaxStartOffset
	assert.Len(t, startOffsets(frames, nil), 2, "both epochs by the default bound")
	got := startOffsets(frames, map[uint32]int64{1: bound})
	require.Len(t, got, 1, "epoch 2 by the default bound")
	assert.Contains(t, got[0].Detail, "in epoch 2 (max 3600)")
	assert.Empty(t, startOffsets(frames, map[uint32]int64{1: bound, 2: bound}))
	assert.Len(t, startOffsets(epoch(1, 0), map[uint32]int64{1: late - 1}), 1)
}

// settleRTSP waits until the path at u answers DESCRIBE (a probe session that
// is closed at once), then one second more.
func settleRTSP(t *testing.T, u string) {
	t.Helper()
	require.Eventually(t, func() bool {
		r, err := ingest.OpenDev(t.Context(), ingest.Input{URL: u}, ingest.Env{})
		if err != nil {
			return false
		}
		_ = r.Close()
		return true
	}, rtspReady, 50*time.Millisecond, "path answers DESCRIBE")
	time.Sleep(time.Second)
}

func TestDelayArgs(t *testing.T) {
	assert.Equal(t, []string{"-max_delay", "0"},
		delayArgsFrom([]byte("  -max_delay         <int>        ED......... maximum muxing or demuxing delay")))
	assert.Equal(t, []string{"-muxdelay", "0"},
		delayArgsFrom([]byte("-muxdelay <seconds>  set the maximum demux-decode delay")))
	assert.Equal(t, []string{"-muxdelay", "0"}, delayArgsFrom(nil))
}

// peerProc is one ffmpeg run in the background, killed with its process
// group at sessPeer or the test's end.
type peerProc struct {
	what   string
	cmd    *exec.Cmd
	cancel context.CancelFunc
	done   chan struct{}
	log    *peerLog
	err    error     // set before done is closed
	at     time.Time // when it exited; set before done is closed
}

// peerLog is a peer's output, with the time its first line holding mark
// was written.
type peerLog struct {
	mu   sync.Mutex
	b    bytes.Buffer
	mark string
	at   time.Time
}

func (l *peerLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Write(p)
	if l.at.IsZero() && l.mark != "" && bytes.Contains(l.b.Bytes(), []byte(l.mark)) {
		l.at = time.Now()
	}
	return len(p), nil
}

func (l *peerLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// marked is when the mark was written, zero before.
func (l *peerLog) marked() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at
}

// stop interrupts ffmpeg, which closes its input as a player leaving
// does, and kills it if it has not exited 5 s later.
func (p *peerProc) stop() {
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		p.kill()
	}
}

// kill kills ffmpeg's process group and waits for it; it is idempotent.
func (p *peerProc) kill() {
	p.cancel()
	<-p.done
}

// exited waits at most d for ffmpeg to exit, and reports whether it did.
func (p *peerProc) exited(d time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(d):
		return false
	}
}

// tail is the last lines of ffmpeg's log.
func (p *peerProc) tail() string { return srvLast(p.log.String(), 6) }

// envPeerLimits, set to "1", turns the skips of the VLC-class clients'
// known limitations into probes that fail once a client no longer has
// the limitation.
const envPeerLimits = "OS_PEER_LIMITS"

// peerLimit skips the test, naming the limitation, unless OS_PEER_LIMITS=1.
func peerLimit(t *testing.T, limit string) {
	t.Helper()
	if os.Getenv(envPeerLimits) != "1" {
		t.Skipf("%s; %s=1 probes it", limit, envPeerLimits)
	}
}

// hlsElements are the GStreamer elements of hlsPipeline.
var hlsElements = []string{"uridecodebin3", "hlsdemux2", "qtdemux", "avdec_h264", "avdec_aac", "queue", "fakesink"}

// hlsPipeline plays an HLS (or any) URL with uridecodebin3 into the sinks
// v and a.
// Its two caps-filtered delayed links may share rtspPipeline's race: check a
// "no buffers, killed" failure for "Delayed linking failed" first.
func hlsPipeline(u string) []string {
	return []string{
		"uridecodebin3", "uri=" + u, "name=d",
		"d.", "!", "video/x-raw", "!", "queue", "!", "fakesink", "name=v", "silent=false",
		"d.", "!", "audio/x-raw", "!", "queue", "!", "fakesink", "name=a", "silent=false",
	}
}

// gstResult is what one gst-launch-1.0 run logged.
type gstResult struct {
	start    time.Time
	times    map[string][]time.Time // when each sink logged a buffer
	errLines []string
	// linkLines are its lines that match gstLinkMarks: logged, never
	// judged.
	linkLines []string
	exit      error
}

// add keeps line, scrubbed (e2eScrub), when it is an ERROR line or a
// gstLinkLine: both are printed, and the pipeline's own lines quote its
// location, a play URL with its token.
func (r *gstResult) add(line string) {
	if strings.Contains(line, "ERROR") {
		r.errLines = append(r.errLines, e2eScrub(line))
	}
	if gstLinkLine(line) {
		r.linkLines = append(r.linkLines, e2eScrub(line))
	}
}

func (r gstResult) counts() map[string]int {
	n := map[string]int{}
	for sink, ts := range r.times {
		n[sink] = len(ts)
	}
	return n
}

// check applies the GStreamer pass rule.
func (r gstResult) check() error {
	var errs []error
	for _, sink := range []string{"v", "a"} {
		ts := r.times[sink]
		switch {
		case len(ts) == 0:
			errs = append(errs, fmt.Errorf("sink %s got no buffer", sink))
		case ts[0].Sub(r.start) > gstWithin:
			errs = append(errs, fmt.Errorf("sink %s: first buffer after %v, over %v", sink, ts[0].Sub(r.start), gstWithin))
		}
	}
	if len(r.errLines) > 0 {
		errs = append(errs, fmt.Errorf("ERROR messages: %q", r.errLines))
	}
	return errors.Join(errs...)
}

// gstLinkMarks are the lines of gst-launch-1.0 worth logging with a
// failure, as diagnostics only: the pass rule does not look at them, since
// an SDP that lacks a track or names a wrong encoding, and a track whose
// RTP never comes, print them too.
//
// gst-launch's delayed links (the "s. ! ..." of a pipeline) are not safe
// against pads added from two threads at once, which rtspsrc does when both
// tracks' first packets come together, as in a TCP session's GOP replay:
// each pad-added runs every pending delayed link on its own thread. A
// delayed link with a caps filter is two links through a capsfilter of its
// own, the second made even when the first failed. The thread of the video
// pad tries the audio link before the audio pad is there: no pad for its
// filter, but its filter takes the depayloader's sink. The thread of the
// audio pad links that pad to its own filter, finds the depayloader's sink
// taken, and undoes; the first undoes too. No pad-added follows and the pad
// stays unlinked ("Delayed linking failed"): its sink never prerolls, which
// holds the other sink in preroll, so neither gets a buffer and gst-launch
// -e waits for an EOS that cannot come until it is killed. With GStreamer
// 1.24.2 that was 4 of 1440 runs of rtspPipeline when it had caps filters
// and none of 3360 without them, one of which crashed gst-launch instead
// ("Caught SIGSEGV").
var gstLinkMarks = []string{"Delayed linking failed", "Caught SIGSEGV"}

// gstLinkLine reports whether a line of gst-launch-1.0 matches gstLinkMarks.
func gstLinkLine(line string) bool {
	for _, m := range gstLinkMarks {
		if strings.Contains(line, m) {
			return true
		}
	}
	return false
}

// runGst runs gst-launch-1.0 -v -e with pipeline, stopped by SIGINT after
// run, in the background.
func runGst(t *testing.T, gst testpeer.Peer, pipeline []string, run time.Duration) <-chan gstResult {
	t.Helper()
	return runGstDirs(t, gst, nil, pipeline, run)
}

// runGstDirs is runGst with the directories the pipeline reads, which are
// mounted for the image.
func runGstDirs(t *testing.T, gst testpeer.Peer, dirs, pipeline []string, run time.Duration) <-chan gstResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runLimit)
	cmd := gst.Command(ctx, t, testpeer.Run{Dirs: dirs, Interrupt: run}, append([]string{"-v", "-e"}, pipeline...)...)
	pr, pw, err := os.Pipe()
	require.NoError(t, err)
	cmd.Stdout, cmd.Stderr = pw, pw
	res := gstResult{start: time.Now(), times: map[string][]time.Time{}}
	require.NoError(t, cmd.Start())
	_ = pw.Close()
	ch := make(chan gstResult, 1)
	go func() {
		defer cancel()
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), 4<<20)
		for sc.Scan() {
			line := sc.Text()
			for _, sink := range []string{"v", "a"} {
				if strings.Contains(line, "GstFakeSink:"+sink+": last-message = chain") {
					res.times[sink] = append(res.times[sink], time.Now())
				}
			}
			res.add(line)
		}
		_ = pr.Close()
		res.exit = cmd.Wait()
		ch <- res
	}()
	return ch
}

const (
	// vlcStatsAfter is when VLC's stats are read after it started, and
	// vlcQuitAfter when it is told to quit: VLC's DASH client starts about
	// 4 s in, and its dump of a 6 s run held 1.3 to 1.6 s of media.
	vlcStatsAfter = 6 * time.Second
	vlcQuitAfter  = 10 * time.Second
	// vlcMinDump is the least media of each kind a dump must hold, and
	// vlcDumpCap bounds how long after the start the pair may run while
	// its dump catches up (vlcPair.dumpHeld).
	vlcMinDump = 4 * time.Second
	vlcDumpCap = 30 * time.Second
	// gstRun is when gst-launch-1.0 gets SIGINT; gstWithin bounds the wait
	// for each sink's first buffer.
	gstRun    = 12 * time.Second
	gstWithin = 10 * time.Second
)

// rtspElements are the GStreamer elements of rtspPipeline.
var rtspElements = []string{"rtspsrc", "rtph264depay", "rtpmp4gdepay", "avdec_h264", "avdec_aac", "fakesink"}

// rtspPipeline plays an H.264+AAC RTSP URL over TCP into the sinks v and a.
// It links rtspsrc straight to the depayloaders, whose sink templates pick
// the pads (encoding-name H264 for v, MPEG4-GENERIC for a), without caps
// filters: gst-launch's caps-filtered delayed links race when rtspsrc adds
// its pads from two threads (gstLinkMarks).
func rtspPipeline(u string) []string {
	return []string{
		"rtspsrc", "location=" + u, "protocols=tcp", "name=s",
		"s.", "!", "rtph264depay", "!", "avdec_h264", "!", "fakesink", "name=v", "silent=false",
		"s.", "!", "rtpmp4gdepay", "!", "avdec_aac", "!", "fakesink", "name=a", "silent=false",
	}
}

// lockedBuffer is a bytes.Buffer safe for concurrent use.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p) //nolint:wrapcheck // bytes.Buffer never fails
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// vlcStats is one answer to rc's stats command: decoded video and audio
// blocks, and audio buffers played and lost.
type vlcStats struct{ video, audio, played, lost int }

// vlcProc is a running cvlc with the rc interface on its stdin and stdout.
type vlcProc struct {
	stdin  io.WriteCloser
	blocks chan vlcStats
	log    lockedBuffer // stderr
	out    lockedBuffer // stdout
	done   chan struct{}
	err    error
}

// startVLC runs cvlc -vv -I rc --rc-fake-tty --stats --vout dummy --aout
// dummy with args until quit or the test's end; dirs are mounted for the
// image.
func startVLC(t *testing.T, vlc testpeer.Peer, dirs []string, args ...string) *vlcProc {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runLimit)
	argv := make([]string, 0, 9+len(args))
	argv = append(argv, "-vv", "-I", "rc", "--rc-fake-tty", "--stats", "--vout", "dummy", "--aout", "dummy")
	cmd := vlc.Command(ctx, t, testpeer.Run{Dirs: dirs}, append(argv, args...)...)
	v := &vlcProc{blocks: make(chan vlcStats, 16), done: make(chan struct{})}
	var err error
	v.stdin, err = cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	cmd.Stderr = &v.log
	require.NoError(t, cmd.Start())
	parsed := make(chan struct{})
	go func() {
		defer close(parsed)
		v.parse(stdout)
	}()
	go func() {
		<-parsed
		v.err = cmd.Wait()
		close(v.done)
	}()
	t.Cleanup(func() {
		cancel()
		<-v.done
	})
	return v
}

// parse reads rc's output and sends each stats block to blocks.
func (v *vlcProc) parse(r io.Reader) {
	sc := bufio.NewScanner(r)
	var cur *vlcStats
	for sc.Scan() {
		line := sc.Text()
		_, _ = v.out.Write([]byte(line + "\n"))
		switch {
		case strings.Contains(line, "begin of statistical info"):
			cur = &vlcStats{}
		case cur != nil && strings.Contains(line, "end of statistical info"):
			select {
			case v.blocks <- *cur:
			default:
			}
			cur = nil
		case cur != nil && strings.Contains(line, "video decoded"):
			cur.video = statValue(line)
		case cur != nil && strings.Contains(line, "audio decoded"):
			cur.audio = statValue(line)
		case cur != nil && strings.Contains(line, "buffers played"):
			cur.played = statValue(line)
		case cur != nil && strings.Contains(line, "buffers lost"):
			cur.lost = statValue(line)
		}
	}
}

// statValue returns the number after the colon of a stats line, or -1.
func statValue(line string) int {
	_, v, ok := strings.Cut(line, ":")
	if !ok {
		return -1
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return -1
	}
	return n
}

// stats sends rc's stats command and returns the answer; ok is false when
// none comes within 5 s (VLC answers nothing once its input has ended). An
// answer that came after an earlier call gave up is dropped first, so that
// it is not taken for this one.
func (v *vlcProc) stats(t *testing.T) (vlcStats, bool) {
	t.Helper()
	for drained := false; !drained; {
		select {
		case <-v.blocks:
		default:
			drained = true
		}
	}
	if _, err := io.WriteString(v.stdin, "stats\n"); err != nil {
		return vlcStats{}, false
	}
	select {
	case s := <-v.blocks:
		return s, true
	case <-time.After(5 * time.Second):
		return vlcStats{}, false
	case <-v.done:
		return vlcStats{}, false
	}
}

// quit sends rc's quit command and waits for VLC to exit.
func (v *vlcProc) quit(t *testing.T) {
	t.Helper()
	_, _ = io.WriteString(v.stdin, "quit\n")
	_ = v.stdin.Close()
	select {
	case <-v.done:
	case <-time.After(20 * time.Second):
		t.Error("VLC did not quit")
	}
}

// vlcLogLines returns the lines of a VLC log that contain any of words,
// case-insensitively.
func vlcLogLines(log string, words ...string) []string {
	var out []string
	for line := range strings.SplitSeq(log, "\n") {
		l := strings.ToLower(line)
		for _, w := range words {
			if strings.Contains(l, w) {
				out = append(out, line)
				break
			}
		}
	}
	return out
}

// VLC's live-start clock reset and the decoder error pair that may follow it on
// an adaptive output, HLS or DASH (ruling R-T1c), as VLC 3.0.20 logs them after
// the "[<object>] " prefix. The reset is the PCR line, then the reset line; the
// decoder may log its first picture before the pair.
const (
	vlcPCRLate      = "main input error: ES_OUT_SET_(GROUP_)PCR  is called too late (pts_delay increased to "
	vlcPCRReset     = "main input debug: ES_OUT_RESET_PCR called"
	vlcFirstPicture = "main decoder debug: Received first picture"
	vlcNoClock      = "main decoder error: Timestamp conversion failed for "
	vlcNoClockEnd   = ": no reference clock"
	vlcNoConvert    = "main decoder error: Could not convert timestamp 0 for FFmpeg"
)

// vlcEntry is one line of a VLC log: msg is the line after its "[<object>] "
// prefix; a line without one (a continuation, such as an HTTP header) is
// not a message.
type vlcEntry struct {
	raw, msg string
	message  bool
}

func vlcEntries(log string) []vlcEntry {
	var out []vlcEntry
	for line := range strings.SplitSeq(log, "\n") {
		e := vlcEntry{raw: line, msg: line}
		if strings.HasPrefix(line, "[") {
			if _, msg, ok := strings.Cut(line, "] "); ok {
				e.msg, e.message = msg, true
			}
		}
		out = append(out, e)
	}
	return out
}

// isNoClock reports whether msg is the first line of the tolerated pair.
func isNoClock(msg string) bool {
	if !strings.HasPrefix(msg, vlcNoClock) || !strings.HasSuffix(msg, vlcNoClockEnd) {
		return false
	}
	_, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(msg, vlcNoClock), vlcNoClockEnd), 10, 64)
	return err == nil
}

// isPCRLate reports whether msg is VLC's PCR-late line, with any delay.
func isPCRLate(msg string) bool {
	if !strings.HasPrefix(msg, vlcPCRLate) || !strings.HasSuffix(msg, " ms)") {
		return false
	}
	_, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(msg, vlcPCRLate), " ms)"), 10, 64)
	return err == nil
}

// vlcMaxTolerated bounds the start-up pairs tolerated per VLC process: VLC
// 3.0.20 was seen to reset its clock up to 4 times in its first seconds.
const vlcMaxTolerated = 4

// vlcBadLines returns the lines of one VLC process's log that fail the
// log rule (that contain "decoder error" or "cannot", case-insensitively),
// and how many start-up pairs it tolerated. When tolerate is set, ruling
// R-T1c tolerates the pair vlcNoClock…vlcNoClockEnd, vlcNoConvert, as
// consecutive messages, right after each of the process's live-start clock
// resets: the messages before the pair are vlcPCRLate, vlcPCRReset and at
// most one vlcFirstPicture, so one pair per reset, and at most
// vlcMaxTolerated pairs. VLC logs nothing when it answers rc's stats, and
// its log and the rc output are separate streams, so no start-up window
// bounds the pairs beyond that count. A pair without its own reset, a
// second pair after one reset, a fifth pair, or any other error is bad.
func vlcBadLines(log string, tolerate bool) (bad []string, tolerated int) {
	es := vlcEntries(log)
	var msgs []int // indexes of the messages in es
	for i, e := range es {
		if e.message {
			msgs = append(msgs, i)
		}
	}
	at := func(k int) string {
		if k < 0 || k >= len(msgs) {
			return ""
		}
		return es[msgs[k]].msg
	}
	skip := map[int]bool{}
	for k := range msgs {
		if !tolerate || tolerated >= vlcMaxTolerated || !isNoClock(at(k)) || at(k+1) != vlcNoConvert {
			continue
		}
		j := k - 1
		if at(j) == vlcFirstPicture {
			j--
		}
		if at(j) == vlcPCRReset && isPCRLate(at(j-1)) {
			tolerated++
			skip[msgs[k]], skip[msgs[k+1]] = true, true
		}
	}
	for i, e := range es {
		l := strings.ToLower(e.raw)
		if !skip[i] && (strings.Contains(l, "decoder error") || strings.Contains(l, "cannot")) {
			bad = append(bad, e.raw)
		}
	}
	return bad, tolerated
}

// vlcT is what checkVLCLog reports to: a *testing.T, or a recorder in
// TestE2ELogScrub.
type vlcT interface {
	Helper()
	Logf(format string, args ...any)
	Errorf(format string, args ...any)
}

// checkVLCLog checks the log part of the VLC pass rule on one process's
// log, tolerating its start-up pair when tolerate is set (vlcBadLines); a
// failure shows the 8 messages before the first offending line. All it
// prints of the log is scrubbed (e2eScrub): VLC logs the play URL.
func checkVLCLog(t vlcT, name, log string, tolerate bool) {
	t.Helper()
	assert.True(t, strings.Contains(log, "successfully opened"), "%s: the input opened; log:\n%s", name, vlcErrors(log))
	bad, tolerated := vlcBadLines(log, tolerate)
	if tolerated > 0 {
		t.Logf("R-T1c: %s: tolerated %d of VLC's start-up pairs, each after its own clock reset", name, tolerated)
	}
	shown := make([]string, len(bad))
	for i, l := range bad {
		shown[i] = e2eScrub(l)
	}
	if !assert.Empty(t, shown, "%s: decoder errors", name) {
		t.Logf("%s: clock lines of the log:\n%s", name, e2eScrub(strings.Join(vlcLogLines(log, "es_out_reset_pcr", "called too late"), "\n")))
		var lines []string
		for line := range strings.SplitSeq(log, "\n") {
			if strings.HasPrefix(line, "[") {
				lines = append(lines, line)
			}
		}
		for i, line := range lines {
			if slices.Contains(bad, line) {
				t.Logf("%s: context of %q:\n%s", name, e2eScrub(line), e2eScrub(strings.Join(lines[max(0, i-8):i], "\n")))
				break
			}
		}
	}
}

// vlcErrors returns at most 20 error lines of a VLC log, scrubbed
// (e2eScrub), for failure messages.
func vlcErrors(log string) string {
	lines := vlcLogLines(log, " error", "warning")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	return e2eScrub(strings.Join(lines, "\n"))
}

// dumpSpans returns the media each kind of a TS dump covers: the sum of the
// steps between consecutive timestamps of a stream up to 1 s (a jump, such
// as VLC's own timestamps on the first packets of an RTMP dump, adds
// nothing).
func dumpSpans(t *testing.T, ffprobe, file string) map[string]time.Duration {
	t.Helper()
	out, err := execOutput(t, ffprobe, "-v", "error", "-show_entries",
		"stream=index,codec_type:packet=stream_index,pts_time,dts_time", "-of", "json", file)
	require.NoError(t, err)
	var v struct {
		Streams []struct {
			Index int    `json:"index"`
			Type  string `json:"codec_type"`
		} `json:"streams"`
		Packets []struct {
			Stream int    `json:"stream_index"`
			PTS    string `json:"pts_time"`
			DTS    string `json:"dts_time"`
		} `json:"packets"`
	}
	require.NoError(t, json.Unmarshal(out, &v))
	kind := map[int]string{}
	for _, s := range v.Streams {
		kind[s.Index] = s.Type
	}
	times := map[string][]float64{}
	for _, p := range v.Packets {
		ts := p.DTS
		if ts == "" {
			ts = p.PTS
		}
		f, err := strconv.ParseFloat(ts, 64)
		if err != nil {
			continue
		}
		times[kind[p.Stream]] = append(times[kind[p.Stream]], f)
	}
	spans := map[string]time.Duration{}
	for k, ts := range times {
		var sum float64
		for i := 1; i < len(ts); i++ {
			if d := ts[i] - ts[i-1]; d > 0 && d <= 1 {
				sum += d
			}
		}
		spans[k] = time.Duration(sum * float64(time.Second))
	}
	return spans
}

// execOutput runs a host program and returns its stdout.
func execOutput(t *testing.T, name string, args ...string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Output() //nolint:wrapcheck // the caller reports it
}

// vlcPair is the two VLC instances of the pass rule, from one URL: one
// displays (its stats count decoded blocks), one also dumps.
type vlcPair struct {
	disp, dump *vlcProc
	file       string
	started    time.Time
	// tolerate allows each instance a start-up pair after each of its
	// clock resets, at most vlcMaxTolerated (ruling R-T1c): set on the
	// HLS TS, HLS fMP4 and DASH rows only.
	tolerate bool
}

// startVLCPairWith is startVLCPair with options both instances get before
// the URL, and the directories those options name, which are mounted for
// the image.
func startVLCPairWith(t *testing.T, vlc testpeer.Peer, dirs, opts []string, u string) *vlcPair {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "dump.ts")
	sout := []string{"--sout", "#duplicate{dst=display,dst=std{access=file,mux=ts,dst=" + file + "}}"}
	return &vlcPair{
		disp:    startVLC(t, vlc, dirs, slices.Concat(opts, []string{u})...),
		dump:    startVLC(t, vlc, slices.Concat([]string{dir}, dirs), slices.Concat(opts, sout, []string{u})...),
		file:    file,
		started: time.Now(),
	}
}

// dumpHeld waits, at most until vlcDumpCap after the start, for the dump
// file to hold a byte, and returns when to quit: vlcMinDump plus 2 s after
// that, no earlier than vlcQuitAfter and no later than vlcDumpCap after
// the start. Under load the dump instance may start seconds after the
// display one, so a fixed quit time cut its dump short.
func (p *vlcPair) dumpHeld() time.Time {
	limit := p.started.Add(vlcDumpCap)
	for time.Now().Before(limit) {
		if fi, err := os.Stat(p.file); err == nil && fi.Size() > 0 {
			quit := time.Now().Add(vlcMinDump + 2*time.Second)
			if at := p.started.Add(vlcQuitAfter); quit.Before(at) {
				quit = at
			}
			if quit.After(limit) {
				quit = limit
			}
			return quit
		}
		time.Sleep(100 * time.Millisecond)
	}
	return limit
}

// finish quits both instances and checks the log and dump parts of the
// pass rule.
func (p *vlcPair) finish(t *testing.T, ffprobe string) {
	t.Helper()
	p.disp.quit(t)
	p.dump.quit(t)
	checkVLCLog(t, "display", p.disp.log.String(), p.tolerate)
	checkVLCLog(t, "dump", p.dump.log.String(), p.tolerate)
	_, err := os.Stat(p.file)
	require.NoError(t, e2ePathless(err), "the dump exists; dump log:\n%s", vlcErrors(p.dump.log.String()))
	spans := dumpSpans(t, ffprobe, p.file)
	assert.GreaterOrEqual(t, spans["video"], vlcMinDump, "video in the dump")
	assert.GreaterOrEqual(t, spans["audio"], vlcMinDump, "audio in the dump")
	t.Logf("dump: video %v, audio %v", spans["video"].Round(time.Millisecond), spans["audio"].Round(time.Millisecond))
}

// vlcPlays applies the VLC pass rule to u; tolerate is set on the HLS TS,
// HLS fMP4 and DASH rows (ruling R-T1c).
func vlcPlays(t *testing.T, vlc testpeer.Peer, ffprobe, u string, tolerate bool) {
	t.Helper()
	vlcPlaysWith(t, vlc, ffprobe, nil, nil, u, tolerate)
}

// vlcPlaysWith is vlcPlays with startVLCPairWith's directories and options.
func vlcPlaysWith(t *testing.T, vlc testpeer.Peer, ffprobe string, dirs, opts []string, u string, tolerate bool) {
	t.Helper()
	p := startVLCPairWith(t, vlc, dirs, opts, u)
	p.tolerate = tolerate
	time.Sleep(time.Until(p.started.Add(vlcStatsAfter)))
	st, ok := p.disp.stats(t)
	time.Sleep(time.Until(p.dumpHeld()))
	p.finish(t, ffprobe)
	require.True(t, ok, "VLC answered stats; log:\n%s", vlcErrors(p.disp.log.String()))
	assert.Positive(t, st.video, "video decoded")
	assert.Positive(t, st.audio, "audio decoded")
	t.Logf("%s (%s): stats %+v", e2eScrub(u), vlc, st)
}

// gstPlays applies the GStreamer pass rule to a pipeline.
func gstPlays(t *testing.T, gst testpeer.Peer, pipeline []string) {
	t.Helper()
	res := <-runGst(t, gst, pipeline, gstRun)
	first := map[string]time.Duration{}
	for sink, ts := range res.times {
		first[sink] = ts[0].Sub(res.start)
	}
	t.Logf("%s: buffers %v, first after %v, exit %v, link lines %q", gst, res.counts(), first, res.exit, res.linkLines)
	require.NoError(t, res.check())
}
