package e2e

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/api"
	"github.com/ntt0601zcoder/open-streamer/internal/autopublish"
	"github.com/ntt0601zcoder/open-streamer/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/internal/events"
	"github.com/ntt0601zcoder/open-streamer/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/internal/server"
	"github.com/ntt0601zcoder/open-streamer/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/internal/token"
	"github.com/ntt0601zcoder/open-streamer/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/pkg/tlstest"
)

// The auto-publish scenarios prove M6.5's exit criterion (R-TP1) against the
// whole server (the server harness): a stream that names a template runs the
// template's modules except those it writes (X13); a publisher that pushes to
// <prefix>/<name> over RTMP, RTMPS, SRT, RTSP or RTSPS gets a runtime stream
// <prefix>-<name> that plays on its template's outputs, lives in memory only
// and ends 30 s after its publisher went; a rebuild keeps its publishers;
// publish tokens, kicks and expiry end publishers as play tokens end players;
// and nothing a publisher sent as a path or a token appears in what the server
// logs, counts or answers.
//
// Each test starts its own server (apStart) and its own publishers: ffmpeg
// (the host's, or 6.1.1 in make test-ci-peers) publishing the looped
// fixture, h264_aac.ts over RTMP and SRT and h264_aac.mp4 over RTSP
// (ffmpeg cannot copy the TS's ADTS audio into RTSP: Task 0, P1). Every
// ffmpeg run has a deadline of apPeer and is killed with its process group
// (internal/testpeer). The waits poll with a deadline. Four rules run on
// clocks no e2e test can reach (sessions.KickHold is a constant, and the
// publish slots read their own clock), so they are waited for in real
// time: the 30 s idle end (Lifecycle, and Churn before its reaper pass), a
// token's 5 s expiry (Expiry), and the kick's 60 s hold (Kick).

const (
	// apSecret is the token secret of the scenarios' servers, and
	// apForeign one no server has.
	apSecret  = "ap-token-secret-0123456789"
	apForeign = "ap-foreign-secret-0123456789"
	// apPeer is the deadline of every publisher and probe run.
	apPeer = 30 * time.Second
	// apUp bounds a runtime stream's start, from its publisher's start to
	// the stream running with both tracks (R-TP1.3: 10 s).
	apUp = 10 * time.Second
	// apEnd bounds the end of a publish session after a kick, a revoke or
	// an expiry (R-TP1.6: 2 s), from the cause to its session.ended. The
	// waits for ffmpeg's own exit give it 3 s more, to see the closed
	// connection and exit.
	apEnd = 2 * time.Second
	// apRTSPPlayers is how many RTSP players a scenario runs at once: the
	// server lets one address hold 4 connections that are not yet playing
	// (pkg/rtsp's MaxPendingPerIP), and every player is on 127.0.0.1. One
	// is spare.
	apRTSPPlayers = 3
)

// apOpt is what a scenario's server has beside serverConfig's.
type apOpt struct {
	templates  string // the templates section's entries ("" leaves it out)
	streams    string // the streams section ("" for an empty list)
	transcoder string // the transcoder binary; "" for none
	tokens     bool   // a sessions section with apSecret and idle_timeout_sec 5
	tls        bool   // a tls_listen beside the HTTP, API, RTMP and RTSP listeners
	udp        bool   // RTSP over UDP on the plain listener
	debug      bool   // log at the debug level
	dvr        bool   // a dvr section
	hooks      string // a webhooks section (hookHooks)
	policies   string // the policies section's entries ("" leaves it out)
}

// ap is a running server of a scenario.
type ap struct {
	*harness
	caFile string // the CA of the TLS listeners, with tls
	dvrDir string // dvr.dir, with dvr

	mu   sync.Mutex
	reap func(time.Time) // the reaper's pass (Options.ReapHook)
}

// apStart writes the scenario's config into a new directory and starts a
// server from it, stopped when the test ends.
func apStart(t *testing.T, o apOpt) *ap {
	t.Helper()
	dir := t.TempDir()
	a := &ap{}
	text := serverConfig(o.streams, o.transcoder)
	rtspLine := `  rtsp: {listen: "127.0.0.1:0"`
	opt := server.Options{}
	if o.tls {
		ca := tlstest.NewCA(t)
		caDir := filepath.Join(dir, "ca")
		require.NoError(t, os.Mkdir(caDir, 0o700))
		a.caFile = ca.PEMFile(t, caDir)
		tlsDir := filepath.Join(dir, "tls")
		require.NoError(t, os.Mkdir(tlsDir, 0o700))
		cert, key := ca.Files(t, tlsDir, "127.0.0.1", "localhost")
		for _, l := range []string{"http", "api", "rtmp"} {
			text = replaceOnce(t, text, "  "+l+": {listen: \"127.0.0.1:0\"}\n",
				"  "+l+": {listen: \"127.0.0.1:0\", tls_listen: \"127.0.0.1:0\"}\n")
		}
		rtspLine += `, tls_listen: "127.0.0.1:0"`
		text = replaceOnce(t, text, "  log: {level: info, format: json}\n",
			"  tls: {cert_file: "+strconv.Quote(cert)+", key_file: "+strconv.Quote(key)+"}\n  log: {level: info, format: json}\n")
		opt.RootCAs = ca.Pool()
	}
	if o.udp {
		rtspLine += ", udp: true"
	}
	text = replaceOnce(t, text, "  rtsp: {listen: \"127.0.0.1:0\"}\n", rtspLine+"}\n")
	if o.debug {
		text = replaceOnce(t, text, "log: {level: info,", "log: {level: debug,")
	}
	if o.tokens {
		text += sessSection([]string{`token_secret: "` + apSecret + `"`, "idle_timeout_sec: 5"})
	}
	text += o.hooks
	if o.dvr {
		a.dvrDir = filepath.Join(dir, "dvr")
		text += "\n# The recordings.\ndvr:\n  dir: " + strconv.Quote(a.dvrDir) + "\n"
	}
	if o.policies != "" {
		text += "\n# The playback policies.\npolicies:\n" + o.policies
	}
	if o.templates != "" {
		text += "\n# The templates.\ntemplates:\n" + o.templates
	}
	path := filepath.Join(dir, "openstreamer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	opt.ReapHook = func(reap func(time.Time)) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.reap = reap
	}
	a.harness = startServerWith(t, path, opt)
	return a
}

// reapNow runs one pass of the server's reaper at now.
func (a *ap) reapNow(now time.Time) {
	a.mu.Lock()
	reap := a.reap
	a.mu.Unlock()
	reap(now)
}

// apOpen is the open template cams on the prefix cams, with the outputs
// given (a flow map's inside: "hls: true, rtsp: true") and max_streams n.
func apOpen(outputs string, n int) string {
	return "  - name: cams\n    prefixes: [cams]\n    max_streams: " + strconv.Itoa(n) + "\n" +
		"    inputs:\n      - url: \"publish://\"\n    outputs: {" + outputs + "}\n"
}

// apAuthed is the template name on the prefix name, with publish_auth,
// serving HLS.
func apAuthed(name string) string {
	return "  - name: " + name + "\n    prefixes: [" + name + "]\n    publish_auth: true\n" +
		"    inputs:\n      - url: \"publish://\"\n    outputs: {hls: true}\n"
}

// apToken is a publish token of name under apSecret, valid until exp, with
// the token ID id.
func apToken(t *testing.T, name string, exp time.Time, id string) string {
	t.Helper()
	return sessSign(t, apSecret, token.Publish, name, exp, id)
}

// apHour is a publish token of name valid for an hour.
func apHour(t *testing.T, name string) string {
	t.Helper()
	return apToken(t, name, time.Now().Add(time.Hour), "")
}

// The publish protocols, as the rows name them.
const (
	apRTMP     = "rtmp"
	apRTMPS    = "rtmps"
	apSRT      = "srt"         // the access-control form, #!::r=<path>,m=publish
	apSRTPub   = "srt-publish" // the plain form, publish:<path>
	apRTSPTCP  = "rtsp-tcp"
	apRTSPUDP  = "rtsp-udp"
	apRTSPSTCP = "rtsps-tcp"
)

// apOutput is the session output a protocol's publisher is recorded as.
func apOutput(proto string) sessions.Output {
	switch proto {
	case apRTMP, apRTMPS:
		return sessions.RTMP
	case apSRT, apSRTPub:
		return sessions.SRT
	}
	return sessions.RTSP
}

// pubArgs are ffmpeg's arguments that publish the looped fixture to path
// over proto, with the token tok ("" for none) in the path's query.
func (a *ap) pubArgs(proto, path, tok string) []string {
	q := ""
	if tok != "" {
		q = "?token=" + tok
	}
	ts := []string{"-re", "-stream_loop", "-1", "-i", fxFixture("h264_aac.ts"), "-c", "copy"}
	mp4 := []string{"-re", "-stream_loop", "-1", "-i", fxFixture("h264_aac.mp4"), "-c", "copy", "-f", "rtsp"}
	switch proto {
	case apRTMP:
		return append(ts, "-f", "flv", "rtmp://"+a.addrs.RTMP+"/"+path+q)
	case apRTMPS:
		return append(ts, "-f", "flv", "rtmps://"+a.addrs.RTMPS+"/"+path+q)
	case apSRT:
		return append(ts, "-f", "mpegts", "srt://"+a.addrs.SRT+"?streamid=#!::r="+path+q+",m=publish")
	case apSRTPub:
		return append(ts, "-f", "mpegts", "srt://"+a.addrs.SRT+"?streamid=publish:"+path+q)
	case apRTSPTCP:
		return append(mp4, "-rtsp_transport", "tcp", "rtsp://"+a.addrs.RTSP+"/"+path+q)
	case apRTSPUDP:
		return append(mp4, "-rtsp_transport", "udp", "rtsp://"+a.addrs.RTSP+"/"+path+q)
	case apRTSPSTCP:
		return append(mp4, "-rtsp_transport", "tcp", "rtsps://"+a.addrs.RTSPS+"/"+path+q)
	}
	panic("ap: unknown protocol " + proto)
}

// apFFmpegPeer is the ffmpeg of the publishers: it writes RTMP, RTMPS, SRT
// and RTSP.
func apFFmpegPeer(t *testing.T) string {
	t.Helper()
	ffmpeg := testpeer.Require(t, "ffmpeg", "rtmp", "rtmps", "srt", "tls")
	testpeer.RequireMuxer(t, ffmpeg, "rtsp")
	return ffmpeg
}

// apFFmpeg starts ffmpeg with args in the background, killed with its
// process group at apPeer or the test's end.
func apFFmpeg(t *testing.T, ffmpeg, what string, args ...string) *peerProc {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), apPeer)
	argv := slices.Concat([]string{"-hide_banner", "-nostdin", "-loglevel", "error"}, args)
	p := &peerProc{what: what, cancel: cancel, done: make(chan struct{}), log: &peerLog{}}
	p.cmd = testpeer.Host(ffmpeg).Command(ctx, t, testpeer.Run{}, argv...)
	p.cmd.Stdout, p.cmd.Stderr = p.log, p.log
	if err := p.cmd.Start(); err != nil {
		cancel()
		require.NoError(t, err, what)
	}
	go func() {
		err := p.cmd.Wait()
		p.err, p.at = err, time.Now()
		cancel()
		close(p.done)
	}()
	t.Cleanup(p.kill)
	return p
}

// publish starts ffmpeg publishing to path over proto with tok.
func (a *ap) publish(t *testing.T, ffmpeg, proto, path, tok string) *peerProc {
	t.Helper()
	return apFFmpeg(t, ffmpeg, proto+" "+path, a.pubArgs(proto, path, tok)...)
}

// alive reports whether ffmpeg is still running.
func apAlive(p *peerProc) bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// up waits until name runs with a video and an audio track, failing early
// when the publisher p exits, and returns how long it took from since.
func (a *ap) up(t *testing.T, name string, p *peerProc, since time.Time, d time.Duration) time.Duration {
	t.Helper()
	pollUntil(t, d, func() bool {
		if p != nil && !apAlive(p) {
			require.Failf(t, "the publisher exited", "%s: %v: %s", p.what, p.err, p.tail())
		}
		st, ok := a.statusOf(t, name)
		return ok && st.State == "running" && len(st.Tracks) == 2
	}, "%s runs with two tracks", name)
	return time.Since(since)
}

// statusOf is the stream's status, false when the server has no such
// stream (404).
func (a *ap) statusOf(t *testing.T, name string) (stream.Status, bool) {
	t.Helper()
	code, body := a.get(t, "/api/v1/streams/"+name+"/status")
	if code == http.StatusNotFound {
		return stream.Status{}, false
	}
	require.Equal(t, http.StatusOK, code, "status of %s: %s", name, e2eShow(body))
	var st stream.Status
	require.NoError(t, json.Unmarshal(body, &st), "%s", e2eShow(body))
	return st, true
}

// list is GET /api/v1/streams as the viewer.
func (a *ap) list(t *testing.T) apList {
	t.Helper()
	code, body := a.as(viewerUser, viewerPW).get(t, "/api/v1/streams")
	require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
	var l apList
	require.NoError(t, json.Unmarshal(body, &l), "%s", e2eShow(body))
	return l
}

// probe runs ffprobe with args on u, bounded by apPeer and killed with its
// process group, and returns its streams as type:codec.
func apProbe(t *testing.T, ffprobe string, u string, args ...string) ([]string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), apPeer)
	defer cancel()
	argv := slices.Concat([]string{"-v", "error"}, args, []string{"-show_entries", "stream=codec_type,codec_name", "-of", "json", u})
	cmd := testpeer.Host(ffprobe).Command(ctx, t, testpeer.Run{}, argv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, &apProbeError{err: err, out: strings.TrimSpace(stderr.String())}
	}
	var v struct {
		Streams []struct {
			Type  string `json:"codec_type"`
			Codec string `json:"codec_name"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &v); err != nil {
		return nil, err
	}
	s := make([]string, 0, len(v.Streams))
	for _, st := range v.Streams {
		s = append(s, st.Type+":"+st.Codec)
	}
	return s, nil
}

// apProbeError is a failed probe, with what ffprobe printed.
type apProbeError struct {
	err error
	out string
}

func (e *apProbeError) Error() string { return "ffprobe: " + e.err.Error() + ": " + e.out }

// plays requires that ffprobe reads one H.264 and one AAC stream from u.
func apPlays(t *testing.T, ffprobe, what, u string, args ...string) {
	t.Helper()
	streams, err := apProbe(t, ffprobe, u, args...)
	probeAV(t, what, u, streams, err)
}

// TestAutopublishProtocols is R-TP1.3 on every publish protocol: ffmpeg
// publishes cams/<row> over RTMP, RTMPS, SRT (both stream-ID forms), RTSP
// over TCP and UDP, and RTSPS over TCP, all at once, to an open template
// that serves HLS and RTSP; each makes the runtime stream cams-<row>
// within apUp of its start, listed in GET /api/v1/streams' runtime list
// (and not in its streams), and ffprobe plays it over HLS and over RTSP.
// The publish sessions are listed with direction publish and the protocol
// each came on.
func TestAutopublishProtocols(t *testing.T) {
	t.Parallel()
	ffmpeg := apFFmpegPeer(t)
	ffprobe := testpeer.Require(t, "ffprobe")
	a := apStart(t, apOpt{tls: true, udp: true, templates: apOpen("hls: true, rtsp: true", 10)})
	rows := []string{apRTMP, apRTMPS, apSRT, apSRTPub, apRTSPTCP, apRTSPUDP, apRTSPSTCP}
	pubs := map[string]*peerProc{}
	start := time.Now()
	for _, r := range rows {
		pubs[r] = a.publish(t, ffmpeg, r, "cams/"+r, "")
	}
	for _, r := range rows {
		took := a.up(t, "cams-"+r, pubs[r], start, serverWait)
		t.Logf("%s: cams-%s runs %v after its publisher started", r, r, took.Round(time.Millisecond))
		assert.LessOrEqual(t, took, apUp, "%s: the runtime stream runs within %v", r, apUp)
	}
	l := a.list(t)
	want := make([]string, 0, len(rows))
	for _, r := range rows {
		want = append(want, "cams-"+r)
	}
	assert.ElementsMatch(t, want, l.runtimeNames(), "the runtime list")
	assert.Empty(t, l.Streams, "no runtime stream is a config stream")
	recs := sessWait(t, a.harness, "?direction=publish", len(rows), serverWait)
	for _, rec := range recs {
		r := strings.TrimPrefix(rec.Stream, "cams-")
		assert.Equal(t, sessions.DirPublish, rec.Direction, "%s's record", r)
		assert.Equal(t, apOutput(r), rec.Output, "%s's record", r)
		assert.Equal(t, r == apRTMPS || r == apRTSPSTCP, rec.Secure, "%s's record", r)
		assert.False(t, rec.Authorized, "%s: an open template's publisher has no token", r)
	}
	var wg sync.WaitGroup
	// Seven RTSP players at once could meet the server's cap of pending
	// connections per address on a slow machine: the fifth would be
	// closed, and ffprobe would read a reset (apRTSPPlayers).
	rtspSlots := make(chan struct{}, apRTSPPlayers)
	for _, r := range rows {
		name := "cams-" + r
		sessListed(t, a.harness, name)
		wg.Go(func() { apPlays(t, ffprobe, name+" over HLS", a.url(stream.OutHLS, name)) })
		wg.Go(func() {
			rtspSlots <- struct{}{}
			defer func() { <-rtspSlots }()
			apPlays(t, ffprobe, name+" over RTSP", a.url(stream.OutRTSP, name), "-rtsp_transport", "tcp")
		})
	}
	wg.Wait()
	for _, r := range rows {
		assert.True(t, apAlive(pubs[r]), "%s: the publisher is still connected: %s", r, pubs[r].tail())
	}
}

// apLadder is the transcode block of a template: two x264 rungs and AAC
// audio, the 180 rung at kbps.
func apLadder(kbps int) string {
	return "    transcode:\n      renditions:\n" +
		"        - {label: \"360\", height: 360, bitrate_kbps: 800, encoder: x264}\n" +
		"        - {label: \"180\", height: 180, bitrate_kbps: " + strconv.Itoa(kbps) + "}\n" +
		"      audio: {bitrate_kbps: 128}\n"
}

// apFrame is one delivery of a source hub, with when it was taken.
type apFrame struct {
	at time.Time
	f  media.Frame
}

// apTap records every frame of a hub, with the time each was delivered
// (the subscription's time for a frame of the replayed cache), until the
// hub closes.
type apTap struct {
	h    *hub.Hub
	done chan struct{}
	mu   sync.Mutex
	got  []apFrame
	lost uint64
}

// apTapOf subscribes to h with its whole cache.
func apTapOf(h *hub.Hub) *apTap {
	r := &apTap{h: h, done: make(chan struct{})}
	sub := h.SubscribeCached("ap-tap", bigQueue)
	go func() {
		defer close(r.done)
		for dl := range sub.C() {
			r.mu.Lock()
			r.got = append(r.got, apFrame{at: time.Now(), f: dl.Frame})
			r.lost += dl.Lost
			r.mu.Unlock()
		}
	}()
	return r
}

// frames is what the tap got so far.
func (r *apTap) frames() ([]apFrame, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got), r.lost
}

// apVideoID is a video frame's identity: its largest NAL unit, the slice,
// which repeats at every pass of the looped fixture.
func apVideoID(f media.Frame) string {
	var big []byte
	for _, d := range f.Data {
		if len(d) > len(big) {
			big = d
		}
	}
	sum := sha256.Sum256(big)
	return string(sum[:8])
}

// apVideo is the video frames of fs.
func apVideo(fs []apFrame) []apFrame {
	var out []apFrame
	for _, x := range fs {
		if x.f.Kind() == media.KindVideo {
			out = append(out, x)
		}
	}
	return out
}

// apCycle is the order of the fixture's video frames, learned from a
// recording that holds at least two passes: the index of each frame's
// identity in one pass.
func apCycle(t *testing.T, video []apFrame) map[string]int {
	t.Helper()
	first := map[string]int{}
	for i, x := range video {
		id := apVideoID(x.f)
		if j, ok := first[id]; ok {
			// The pass is video[j:i].
			cyc := map[string]int{}
			for k := j; k < i; k++ {
				cyc[apVideoID(video[k].f)] = k - j
			}
			return cyc
		}
		first[id] = i
	}
	require.Fail(t, "the recording holds no whole pass", "%d video frames", len(video))
	return nil
}

// apSkipped is how many frames of the pass lie between the frame a and the
// frame b that follows it (0: b is a's successor).
func apSkipped(t *testing.T, cyc map[string]int, a, b media.Frame) int {
	t.Helper()
	i, ok := cyc[apVideoID(a)]
	require.True(t, ok, "the last frame is one of the pass")
	j, ok := cyc[apVideoID(b)]
	require.True(t, ok, "the first frame is one of the pass")
	return ((j-i-1)%len(cyc) + len(cyc)) % len(cyc)
}

// apUnseen is how many video frames the hub h was written before the
// tap's first video frame (video[0]), from the stream time between the
// epoch's anchor and that frame in frame durations, and that stream time.
func apUnseen(t *testing.T, h *hub.Hub, video []apFrame) (int, time.Duration) {
	t.Helper()
	require.GreaterOrEqual(t, len(video), 2)
	a, ok := h.Anchor(video[0].f.Epoch)
	require.True(t, ok, "the new epoch's anchor")
	dur := video[1].f.DTS - video[0].f.DTS
	require.Positive(t, dur)
	lead := max(video[0].f.DTS-a.Start, 0)
	return int((lead + dur/2) / dur), time.Duration(lead) * time.Second / media.ClockRate
}

// apEpochs counts the epochs of fs.
func apEpochs(fs []apFrame) int {
	seen := map[uint32]bool{}
	for _, x := range fs {
		seen[x.f.Epoch] = true
	}
	return len(seen)
}

// apKeys is the pass indexes of the key frames of video.
func apKeys(cyc map[string]int, video []apFrame) map[int]bool {
	out := map[int]bool{}
	for _, x := range video {
		if x.f.Key {
			out[cyc[apVideoID(x.f)]] = true
		}
	}
	return out
}

// apContinuous requires that every video frame of fs is the successor of
// the one before it in the pass.
func apContinuous(t *testing.T, what string, cyc map[string]int, video []apFrame) {
	t.Helper()
	for i := 1; i < len(video); i++ {
		if n := apSkipped(t, cyc, video[i-1].f, video[i].f); n != 0 {
			assert.Failf(t, "a frame is missing", "%s: %d frames missing before video frame %d", what, n, i)
			return
		}
	}
}

// apUpdated is the applied value of a stream.updated event.
func apUpdated(t *testing.T, ev events.Event) string {
	t.Helper()
	return hookOf(t, ev).Applied
}

// apPassFrames is more video frames than one pass of the looped fixture
// holds (150: 6.02 s at 25 fps, a key frame every second): a tap with
// more holds a whole pass, from which apCycle learns the frames' order.
const apPassFrames = 151

// apRebuildRow is one publisher of TestAutopublishSurvivesRebuild.
type apRebuildRow struct {
	proto, path, name string
	// whole: the protocol loses nothing (RTMP), so the new generation
	// starts at the first key frame after the old one's last frame; the
	// others resume after one discontinuity.
	whole bool
}

// TestAutopublishSurvivesRebuild is R-TP1.7 and R-TP14 on a transcoding
// template: ffmpeg publishes cams/cam1 over RTMP, cams/cam2 over SRT
// (publish: form) and cams/cam3 over RTSP (-rtsp_transport tcp); a
// template edit of one rendition's bitrate rebuilds the three runtime
// streams (one stream.updated{rebuild} each, and the apply's outcome says
// so). Every ffmpeg stays connected, no session.started follows and the
// publish sessions are the same records. Per row, the new generation's
// source media flows within 5 s of its start (status since), and its own
// HLS packager (not the old generation's) lists a segment within the
// bound apHLSBound names, from that first frame. The source hubs of both
// generations are tapped: the RTMP stream's new hub serves from the first
// key frame after the old hub's last frame (no key frame, so no GOP, is
// missing: a new generation's clock gates at a key frame), continuously
// from there; the SRT and RTSP ones resume at a key frame after one
// discontinuity. The gap from the old generation's last source frame to
// the new one's first, which bounds the time from the old reader's close
// to the new reader's attach, is logged and stays under
// publish.ReparkTimeout (open question 13).
func TestAutopublishSurvivesRebuild(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffmpeg := apFFmpegPeer(t)
	recv := hookReceiver(t)
	tpl := func(kbps int) string {
		return "  - name: cams\n    prefixes: [cams]\n    max_streams: 5\n" +
			"    inputs:\n      - url: \"publish://\"\n" + apLadder(kbps) + "    outputs: {hls: true}\n"
	}
	a := apStart(t, apOpt{
		transcoder: bin, templates: tpl(300),
		hooks: hookHooks("", hookTarget("ops", recv.url, `events: ["stream.*", "session.*"]`)),
	})
	rows := []apRebuildRow{
		{apRTMP, "cams/cam1", "cams-cam1", true},
		{apSRTPub, "cams/cam2", "cams-cam2", false},
		{apRTSPTCP, "cams/cam3", "cams-cam3", false},
	}
	protocols := []string{"rtmp", "srt", "rtsp"}
	started := func() float64 {
		n := 0.0
		for _, p := range protocols {
			n += a.metric(t, "openstreamer_publish_sessions_started_total", "protocol", p)
		}
		return n
	}
	pubs := map[string]*peerProc{}
	start := time.Now()
	for _, r := range rows {
		pubs[r.name] = a.publish(t, ffmpeg, r.proto, r.path, "")
	}
	old := map[string]*apTap{}
	oldPack := map[string]*live.Packager{}
	gen := map[string]uint64{}
	for _, r := range rows {
		a.up(t, r.name, pubs[r.name], start, serverWait)
		h, ok := a.srv.Manager().CopyHub(r.name)
		require.True(t, ok)
		old[r.name] = apTapOf(h)
		gen[r.name] = a.status(t, r.name).Generation
	}
	for _, r := range rows {
		sessListed(t, a.harness, r.name)
		p, ok := a.srv.Manager().Packager(stream.OutHLS, r.name)
		require.True(t, ok)
		oldPack[r.name] = p
	}
	recs := sessWait(t, a.harness, "?direction=publish", len(rows), serverWait)
	startedBefore := started()
	recv.wait(t, events.SessionStarted.Type(), len(rows))
	// More than one pass of the fixture in each old hub: the tap learns
	// the order of its frames from it.
	pollUntil(t, serverWait, func() bool {
		for _, r := range rows {
			if fs, _ := old[r.name].frames(); len(apVideo(fs)) <= apPassFrames {
				return false
			}
		}
		return true
	}, "each old tap holds a whole pass of the fixture")

	text, etag := a.configText(t)
	code, res := a.putConfig(t, replaceOnce(t, text, "bitrate_kbps: 300}", "bitrate_kbps: 400}"), etag)
	require.Equal(t, http.StatusOK, code)
	for _, r := range rows {
		i := slices.IndexFunc(res.Streams, func(o stream.Outcome) bool { return o.Name == r.name })
		require.GreaterOrEqual(t, i, 0, "%s in the outcome: %+v", r.name, res.Streams)
		assert.Equal(t, "rebuild", res.Streams[i].Applied, r.name)
	}
	// Every row at once, so that no row's times wait on another's: the
	// tap of each new source hub as soon as it is visible, and when the
	// new generation's own HLS packager first lists a segment.
	fresh := map[string]*apTap{}
	listedAt := map[string]time.Time{}
	pollUntil(t, serverWait, func() bool {
		done := true
		for _, r := range rows {
			if fresh[r.name] == nil {
				if h, ok := a.srv.Manager().CopyHub(r.name); ok && h != old[r.name].h {
					fresh[r.name] = apTapOf(h)
				}
			}
			if listedAt[r.name].IsZero() {
				if p, ok := a.srv.Manager().Packager(stream.OutHLS, r.name); ok && p != oldPack[r.name] && p.Snapshot().Listed >= 1 {
					listedAt[r.name] = time.Now()
				}
			}
			done = done && fresh[r.name] != nil && !listedAt[r.name].IsZero()
		}
		return done
	}, "every new generation's source hub and HLS segment")
	for _, r := range rows {
		t.Run(r.proto, func(t *testing.T) { apRebuilt(t, a, r, old[r.name], fresh[r.name], gen[r.name], listedAt[r.name]) })
	}
	for _, r := range rows {
		assert.True(t, apAlive(pubs[r.name]), "%s: ffmpeg is still connected: %s", r.name, pubs[r.name].tail())
		upd := recv.of(events.StreamUpdated.Type(), r.name)
		if assert.Len(t, upd, 1, "%s: one stream.updated", r.name) {
			assert.Equal(t, "rebuild", apUpdated(t, upd[0]), r.name)
		}
	}
	assert.Len(t, recv.events(events.SessionStarted.Type()), len(rows), "no new session.started")
	assert.Empty(t, recv.events(events.SessionEnded.Type()), "no publish session ended")
	assert.InDelta(t, startedBefore, started(), 0, "no new publish session")
	assert.Equal(t, sessIDs(recs), sessIDs(sessList(t, a.harness, "?direction=publish")), "the same publish sessions")
}

// apHLSBound bounds the time from a new generation's first source frame
// to its HLS packager's first listed segment, from its parts:
//   - the segment target (live's default, 2 s): the first segment holds at
//     least that much media, and media arrives in real time;
//   - one GOP of the source (1 s): the segment closes at the first key
//     frame past the target, and the ladder's encoders put their key
//     frames where the source has them;
//   - media.MaxAnchorLead (1 s): the new epoch's wall may be pushed that
//     far past the source's timing, so as not to overlap the old epoch,
//     and the packager releases media by that wall;
//   - 1 s for the transcoder child (its decode and encode of the first
//     frames, and the ABR merge's wait for every rung) and the test's own
//     20 ms poll.
const apHLSBound = 2*time.Second + time.Second + media.MaxAnchorLead + time.Second

// apRebuilt checks one row of TestAutopublishSurvivesRebuild once every
// new generation is visible: the old tap ended with the old hub, the new
// generation's media flowed within 5 s of its start and its HLS within
// apHLSBound of that, the re-attach gap, and what the frames between the
// generations say.
func apRebuilt(t *testing.T, a *ap, r apRebuildRow, old, fresh *apTap, gen uint64, listedAt time.Time) {
	t.Helper()
	select {
	case <-old.done:
	case <-time.After(serverWait):
		require.Fail(t, "the old source hub did not close", "%s, within %v of the new one's start", r.name, serverWait)
	}
	oldFs, oldLost := old.frames()
	require.Zero(t, oldLost, "%s: the old tap lost frames", r.name)
	oldV := apVideo(oldFs)
	var newV []apFrame
	pollUntil(t, serverWait, func() bool {
		fs, _ := fresh.frames()
		newV = apVideo(fs)
		return len(newV) >= 2
	}, "%s's new source hub has video", r.name)
	// The tap subscribes once the new generation's hub is visible, which
	// can be after its first frames were written: a hub caches from its
	// last key frame only, so a late tap misses the frames before it.
	// Those are not lost (the packagers and the transcoder subscribed
	// before the first write): the epoch's anchor tells how much stream
	// time came before the tap's first video frame (lead), which the
	// publisher sent in real time, so the new generation's first frame was
	// written that much before the tap got its first, and that many frames
	// are left out of the count of frames between the generations.
	unseen, lead := apUnseen(t, fresh.h, newV)
	firstNew := newV[0].at.Add(-lead)
	gap := firstNew.Sub(oldV[len(oldV)-1].at)
	st := a.status(t, r.name)
	assert.Equal(t, gen+1, st.Generation, "%s: one rebuild", r.name)
	flows, hls := firstNew.Sub(st.Since), listedAt.Sub(firstNew)
	t.Logf("%s: generation %d since %s; the old generation's last source frame %s, the new one's first %s: gap %v; "+
		"media %v after the new generation's start, its HLS listed a segment %v after that (%v after the start)",
		r.name, st.Generation, srvStamp(st.Since), srvStamp(oldV[len(oldV)-1].at), srvStamp(firstNew),
		gap.Round(time.Millisecond), flows.Round(time.Millisecond), hls.Round(time.Millisecond),
		listedAt.Sub(st.Since).Round(time.Millisecond))
	assert.Less(t, gap, publish.ReparkTimeout, "%s: the publisher was re-attached before its park ended", r.name)
	assert.LessOrEqual(t, flows, 5*time.Second, "%s: media flows within 5 s of the new generation's start", r.name)
	assert.LessOrEqual(t, hls, apHLSBound, "%s: the new generation's HLS lists a segment within %v of its first frame", r.name, apHLSBound)

	fs, lost := fresh.frames()
	require.Zero(t, lost, "%s: the new tap lost frames", r.name)
	assert.Equal(t, 1, apEpochs(fs), "%s: the new generation is one session", r.name)
	if unseen == 0 {
		assert.True(t, newV[0].f.Key, "%s: the new generation starts at a key frame", r.name)
	}
	if !r.whole {
		// SRT and RTSP resume after one discontinuity: the hand-over
		// drops what was queued and the new generation resyncs at a key
		// frame. No frame rule applies.
		t.Logf("%s: the new generation's first frame is a key frame: %v (%d frames before the tap)", r.name, newV[0].f.Key, unseen)
		return
	}
	cyc := apCycle(t, oldV)
	skipped := apSkipped(t, cyc, oldV[len(oldV)-1].f, newV[0].f)
	last := cyc[apVideoID(oldV[len(oldV)-1].f)]
	t.Logf("%s: %d video frames between the generations, %d of them written before the tap; the old last is pass frame %d",
		r.name, skipped, unseen, last)
	keys := apKeys(cyc, oldV)
	between := skipped - unseen
	require.GreaterOrEqual(t, between, 0, "%s: the count of frames before the tap", r.name)
	lostKeys := 0
	for i := 1; i <= between; i++ {
		if keys[(last+i)%len(cyc)] {
			lostKeys++
		}
	}
	// R-TP1.7: an RTMP publisher loses nothing. A new generation starts
	// at a key frame, so the frames between the old generation's last
	// and it are the tail of a GOP nothing downstream can start with.
	// Nothing is lost when no key frame is among them: the new generation
	// starts at the first key frame after the old one's last frame.
	assert.Zero(t, lostKeys, "%s: no key frame (no whole GOP) is missing across the rebuild", r.name)
	apContinuous(t, r.name+"'s new generation", cyc, apVideo(fs))
}

// apData decodes an event's data as a T.
func apData[T any](t *testing.T, ev events.Event) T {
	t.Helper()
	b, err := json.Marshal(ev.Data)
	require.NoError(t, err)
	var v T
	require.NoError(t, json.Unmarshal(b, &v), "%s", b)
	return v
}

// refused is openstreamer_publish_refused_total of a protocol and reason.
func (a *ap) refused(t *testing.T, proto sessions.Output, reason string) float64 {
	t.Helper()
	return a.metric(t, "openstreamer_publish_refused_total", "protocol", string(proto), "reason", reason)
}

// refusedAll is every reason's openstreamer_publish_refused_total of a
// protocol, by reason.
func (a *ap) refusedAll(t *testing.T, proto sessions.Output) map[string]float64 {
	t.Helper()
	out := map[string]float64{}
	for _, x := range a.scrape(t) {
		if x.Name == "openstreamer_publish_refused_total" && x.Labels["protocol"] == string(proto) && x.Value > 0 {
			out[x.Labels["reason"]] = x.Value
		}
	}
	return out
}

// refusedOnce has ffmpeg publish to path over proto with tok, which the
// server must refuse with reason: ffmpeg exits non-zero (one attempt,
// Task 0's P4), the refusal is counted, and no stream of name exists.
func (a *ap) refusedOnce(t *testing.T, ffmpeg, proto, path, tok, name, reason string) {
	t.Helper()
	out := apOutput(proto)
	before := a.refused(t, out, reason)
	p := a.publish(t, ffmpeg, proto, path, tok)
	require.True(t, p.exited(sessRefusal), "%s: ffmpeg was refused and exited", p.what)
	assert.Error(t, p.err, "%s: a refused ffmpeg exits non-zero: %s", p.what, p.tail())
	var all map[string]float64
	pollUntil(t, serverWait, func() bool {
		all = a.refusedAll(t, out)
		return all[reason] > before
	}, "%s: refused %q is counted (%v)", p.what, reason, &all)
	if name != "" {
		_, ok := a.statusOf(t, name)
		assert.False(t, ok, "%s: no stream %s", p.what, name)
	}
}

// ended waits until the receiver has a session.ended of a publish session
// of name, and returns its data and when the event was published.
func apEnded(t *testing.T, recv *hookRecv, name string, d time.Duration) (events.SessionEnd, time.Time) { //nolint:unparam // a helper of any runtime stream
	t.Helper()
	var ev events.Event
	pollUntil(t, d, func() bool {
		for _, e := range recv.of(events.SessionEnded.Type(), name) {
			if apData[events.SessionEnd](t, e).Direction == sessions.DirPublish {
				ev = e
				return true
			}
		}
		return false
	}, "a publish session of %s ends", name)
	return apData[events.SessionEnd](t, ev), ev.Time
}

// apWatch is an HTTP webhook target of every stream and session event.
func apWatch(recv *hookRecv) string {
	return hookHooks("", hookTarget("ops", recv.url, `events: ["stream.*", "session.*"]`))
}

// TestAutopublishLifecycle is R-TP1.5 and R-TP10 on the wall clock: ffmpeg
// publishes cams/cam1 over RTMP to an open template with max_streams 1;
// the runtime stream cams-cam1 runs and ffprobe plays its HLS; a second
// name, cams/cam2, is refused "limit" while it lives. ffmpeg is killed;
// 2 s later (within 10 s of the end) ffmpeg publishes cams/cam1 again,
// and the same stream continues: one stream.created and one creation
// counted in all, the runtime list's since unchanged. That ffmpeg is
// killed too, and the stream ends 30 ± 5 s later (IdleTimeout, reaped
// every 5 s), with stream.deleted {runtime: true, reason: idle}; the
// runtime list is empty and the config file never named it.
func TestAutopublishLifecycle(t *testing.T) {
	t.Parallel()
	ffmpeg := apFFmpegPeer(t)
	ffprobe := testpeer.Require(t, "ffprobe")
	recv := hookReceiver(t)
	a := apStart(t, apOpt{templates: apOpen("hls: true", 1), hooks: apWatch(recv)})
	start := time.Now()
	p1 := a.publish(t, ffmpeg, apRTMP, "cams/cam1", "")
	a.up(t, "cams-cam1", p1, start, serverWait)
	sessListed(t, a.harness, "cams-cam1")
	apPlays(t, ffprobe, "cams-cam1 over HLS", a.url(stream.OutHLS, "cams-cam1"))
	l := a.list(t)
	require.Len(t, l.Runtime, 1)
	since := l.Runtime[0].Since
	assert.Equal(t, "cams", l.Runtime[0].Template)
	first := sessWait(t, a.harness, "?direction=publish", 1, serverWait)

	a.refusedOnce(t, ffmpeg, apRTMP, "cams/cam2", "", "cams-cam2", "limit")

	p1.kill()
	killed := time.Now()
	sleepUntil(killed.Add(2 * time.Second))
	p2 := a.publish(t, ffmpeg, apRTMP, "cams/cam1", "")
	var recs []sessions.Record
	pollUntil(t, serverWait, func() bool {
		require.True(t, apAlive(p2), "the second ffmpeg runs: %s", p2.tail())
		recs = sessList(t, a.harness, "?direction=publish")
		return len(recs) == 1 && recs[0].ID != first[0].ID
	}, "the second publisher's session")
	a.running(t, "cams-cam1")
	l = a.list(t)
	require.Len(t, l.Runtime, 1, "the same runtime stream")
	assert.True(t, since.Equal(l.Runtime[0].Since), "the runtime stream was not made again: since %s, now %s", since, l.Runtime[0].Since)
	assert.Len(t, recv.of(events.StreamCreated.Type(), "cams-cam1"), 1, "one stream.created in all")
	assert.InDelta(t, 1, a.metric(t, "openstreamer_runtime_streams_created_total", "template", "cams"), 0)

	p2.kill()
	killed = time.Now()
	var del []events.Event
	pollUntil(t, autopublishIdleWait, func() bool {
		del = recv.of(events.StreamDeleted.Type(), "cams-cam1")
		return len(del) > 0
	}, "cams-cam1 ends")
	after := del[0].Time.Sub(killed)
	t.Logf("cams-cam1 ended %v after its publisher was killed", after.Round(time.Millisecond))
	assert.InDelta(t, 30*time.Second, after, float64(5*time.Second), "the idle end: 30 ± 5 s")
	d := apData[events.Deleted](t, del[0])
	assert.Equal(t, events.Deleted{Runtime: true, Reason: stream.EndIdle}, d)
	assert.Empty(t, a.list(t).Runtime)
	_, ok := a.statusOf(t, "cams-cam1")
	assert.False(t, ok, "the stream is gone")
	assert.InDelta(t, 1, a.metric(t, "openstreamer_runtime_streams_ended_total", "template", "cams", "reason", stream.EndIdle), 0)
	assert.Zero(t, a.metric(t, "openstreamer_runtime_streams", "template", "cams"))
	assert.NotContains(t, a.fileText(t), "cams-cam1", "a runtime stream is never written")
}

// autopublishIdleWait bounds the wait for an idle end: the idle timeout,
// one reaper period and a margin.
const autopublishIdleWait = 45 * time.Second

// TestAutopublishPublishAuth is R-TP1.4 and R-TP9 on two publish_auth
// templates, cams and other: a push to cams/cam1 with no token (SRT) is
// refused "missing"; with a token of other-cam1, another template's name
// (RTSP), "invalid"; with a play token of cams-cam1 (RTMP), "invalid"; none
// makes a stream. With a publish token of cams-cam1 (RTMP) it runs, and
// its publish session is authorized and holds the token's ID.
func TestAutopublishPublishAuth(t *testing.T) {
	t.Parallel()
	ffmpeg := apFFmpegPeer(t)
	a := apStart(t, apOpt{tokens: true, templates: apAuthed("cams") + apAuthed("other")})
	a.refusedOnce(t, ffmpeg, apSRTPub, "cams/cam1", "", "cams-cam1", "missing")
	a.refusedOnce(t, ffmpeg, apRTSPTCP, "cams/cam1", apHour(t, "other-cam1"), "cams-cam1", "invalid")
	play := sessSign(t, apSecret, token.Play, "cams-cam1", time.Now().Add(time.Hour), "")
	a.refusedOnce(t, ffmpeg, apRTMP, "cams/cam1", play, "cams-cam1", "invalid")
	assert.Empty(t, a.list(t).Runtime, "no refused push made a stream")

	start := time.Now()
	p := a.publish(t, ffmpeg, apRTMP, "cams/cam1", apToken(t, "cams-cam1", time.Now().Add(time.Hour), "CAM1"))
	a.up(t, "cams-cam1", p, start, serverWait)
	recs := sessWait(t, a.harness, "?direction=publish", 1, serverWait)
	assert.True(t, recs[0].Authorized)
	assert.Equal(t, "CAM1", recs[0].TokenID)
	assert.Equal(t, []string{"cams-cam1"}, a.list(t).runtimeNames())
}

// TestAutopublishPublishAuthOn is R-TP9's live edit: ffmpeg publishes
// tokenless to an open template; a PUT /api/v1/config that turns
// publish_auth on (no stream unit changes, so nothing is rebuilt) ends its
// publish session within 2 s with session.ended reason auth, and ffmpeg's
// connection with it; a tokenless push is refused from then on.
func TestAutopublishPublishAuthOn(t *testing.T) {
	t.Parallel()
	ffmpeg := apFFmpegPeer(t)
	recv := hookReceiver(t)
	a := apStart(t, apOpt{tokens: true, templates: apOpen("hls: true", 5), hooks: apWatch(recv)})
	start := time.Now()
	p := a.publish(t, ffmpeg, apRTMP, "cams/cam1", "")
	a.up(t, "cams-cam1", p, start, serverWait)
	sessWait(t, a.harness, "?direction=publish", 1, serverWait)

	text, etag := a.configText(t)
	sent := time.Now()
	code, res := a.putConfig(t, replaceOnce(t, text, "    max_streams: 5\n", "    max_streams: 5\n    publish_auth: true\n"), etag)
	require.Equal(t, http.StatusOK, code)
	for _, o := range res.Streams {
		assert.NotEqual(t, "rebuild", o.Applied, "%s: publish_auth is no stream unit", o.Name)
	}
	end, at := apEnded(t, recv, "cams-cam1", serverWait)
	t.Logf("the publish session ended %v after the edit was sent", at.Sub(sent).Round(time.Millisecond))
	assert.Equal(t, sessions.Auth, end.Reason)
	assert.LessOrEqual(t, at.Sub(sent), apEnd, "the session ends within 2 s")
	assert.True(t, p.exited(apEnd+3*time.Second), "ffmpeg's connection ended: %s", p.tail())
	a.refusedOnce(t, ffmpeg, apRTMP, "cams/cam2", "", "cams-cam2", "missing")
}

// TestAutopublishKick is R-TP1.6's kick: the publish session of cams-cam1
// (RTMP) is listed with direction publish; DELETE /api/v1/sessions/{id}
// ends ffmpeg's connection within 2 s, session.ended reason kicked; a
// reconnect from the same address over another protocol is refused
// "held" at once (SRT) and 50 s on (RTSP), and admitted once the 60 s
// hold is over (RTSP).
func TestAutopublishKick(t *testing.T) {
	t.Parallel()
	ffmpeg := apFFmpegPeer(t)
	recv := hookReceiver(t)
	a := apStart(t, apOpt{templates: apOpen("hls: true", 5), hooks: apWatch(recv)})
	start := time.Now()
	p := a.publish(t, ffmpeg, apRTMP, "cams/cam1", "")
	a.up(t, "cams-cam1", p, start, serverWait)
	recs := sessWait(t, a.harness, "?direction=publish&stream=cams-cam1", 1, serverWait)
	assert.Equal(t, sessions.DirPublish, recs[0].Direction)
	assert.Equal(t, sessions.RTMP, recs[0].Output)
	assert.Empty(t, sessList(t, a.harness, "?direction=play"), "a publisher is no player")

	sessKick(t, a.harness, recs[0].ID)
	kicked := time.Now()
	require.True(t, p.exited(apEnd+3*time.Second), "ffmpeg's connection ended: %s", p.tail())
	t.Logf("ffmpeg exited %v after the kick", p.at.Sub(kicked).Round(time.Millisecond))
	end, at := apEnded(t, recv, "cams-cam1", serverWait)
	assert.Equal(t, sessions.Kicked, end.Reason)
	assert.LessOrEqual(t, at.Sub(kicked), apEnd, "the session ends within 2 s")

	a.refusedOnce(t, ffmpeg, apSRTPub, "cams/cam1", "", "", "held")
	sleepUntil(kicked.Add(50 * time.Second))
	a.refusedOnce(t, ffmpeg, apRTSPTCP, "cams/cam1", "", "", "held")
	sleepUntil(kicked.Add(61 * time.Second))
	start = time.Now()
	q := a.publish(t, ffmpeg, apRTSPTCP, "cams/cam1", "")
	a.up(t, "cams-cam1", q, start, serverWait)
	sessWait(t, a.harness, "?direction=publish&output=rtsp", 1, serverWait)
}

// TestAutopublishExpiry is R-TP1.6's expiry: a publish token of cams-cam1
// that expires 5 to 6 s after it is signed; the publisher runs, and its
// session ends within 2 s of the expiry with reason token_expired, and
// ffmpeg's connection with it.
func TestAutopublishExpiry(t *testing.T) {
	t.Parallel()
	ffmpeg := apFFmpegPeer(t)
	recv := hookReceiver(t)
	a := apStart(t, apOpt{tokens: true, templates: apAuthed("cams"), hooks: apWatch(recv)})
	exp := time.Unix(time.Now().Add(6*time.Second).Unix(), 0)
	start := time.Now()
	p := a.publish(t, ffmpeg, apRTMP, "cams/cam1", apToken(t, "cams-cam1", exp, ""))
	a.up(t, "cams-cam1", p, start, serverWait)
	require.True(t, time.Now().Before(exp), "the publisher ran before its token expired")
	end, at := apEnded(t, recv, "cams-cam1", serverWait)
	t.Logf("the publish session ended %v after the token's expiry", at.Sub(exp).Round(time.Millisecond))
	assert.Equal(t, sessions.TokenExpired, end.Reason)
	assert.False(t, at.Before(exp), "not before the expiry")
	assert.LessOrEqual(t, at.Sub(exp), apEnd, "within 2 s of the expiry")
	assert.True(t, p.exited(apEnd+3*time.Second), "ffmpeg's connection ended: %s", p.tail())
}

// TestAutopublishReplacedDropsTokenless is R-TP9's rule following the
// publisher into the slot: a tokenless publisher of the runtime stream
// cams-cam1 (an open template); PUT /api/v1/streams/cams-cam1 with a
// publish:// input creates the configured stream, which always needs a
// token: the runtime stream ends "replaced", and the parked tokenless
// publisher is closed when the configured stream's reader attaches, well
// before its park would end (ReparkTimeout).
func TestAutopublishReplacedDropsTokenless(t *testing.T) {
	t.Parallel()
	ffmpeg := apFFmpegPeer(t)
	recv := hookReceiver(t)
	a := apStart(t, apOpt{tokens: true, templates: apOpen("hls: true", 5), hooks: apWatch(recv)})
	start := time.Now()
	p := a.publish(t, ffmpeg, apRTMP, "cams/cam1", "")
	a.up(t, "cams-cam1", p, start, serverWait)
	sessWait(t, a.harness, "?direction=publish", 1, serverWait)

	sp := spec.Stream{Name: "cams-cam1", Inputs: []spec.Input{{URL: "publish://"}}, Outputs: &spec.Outputs{HLS: true}}
	put := time.Now()
	code, applied := a.put(t, sp)
	require.Equal(t, http.StatusCreated, code)
	require.Equal(t, "created", applied)
	del := recv.waitFor(t, events.StreamDeleted.Type(), "cams-cam1", 1)
	assert.Equal(t, events.Deleted{Runtime: true, Reason: stream.EndReplaced}, apData[events.Deleted](t, del[0]))
	require.True(t, p.exited(publish.ReparkTimeout/2), "the tokenless publisher was closed: %s", p.tail())
	t.Logf("ffmpeg exited %v after the PUT", p.at.Sub(put).Round(time.Millisecond))
	end, _ := apEnded(t, recv, "cams-cam1", serverWait)
	t.Logf("the publish session ended with reason %s", end.Reason)
	l := a.list(t)
	assert.Empty(t, l.Runtime)
	assert.Len(t, l.Streams, 1, "the configured stream")
	st := a.status(t, "cams-cam1")
	assert.False(t, st.Runtime)
	assert.Empty(t, sessList(t, a.harness, "?direction=publish"), "no publisher took the configured stream without a token")
}

// TestAutopublishConfiguredPublish is R-TP1.8 and R-TP20: cam5 is a
// configured stream whose inputs are publish:// and, as a backup, an
// HTTP-TS pull of src (the looped fixture on the same server). With no
// publisher the backup is active; ffmpeg publishes live/cam5?token=T over
// RTMP, SRT (access-control form) and RTSP over TCP in turn: each one
// makes publish:// active (the fail-back) with an authorized publish
// session, and when it is killed the backup is active again.
func TestAutopublishConfiguredPublish(t *testing.T) {
	t.Parallel()
	ffmpeg := apFFmpegPeer(t)
	a := apStart(t, apOpt{tokens: true})
	src := allOutputsSpec("src", fixtureSource(t))
	src.Outputs = &spec.Outputs{HTTPTS: true}
	hookCreate(t, a.harness, src)
	a.running(t, "src")
	cam := spec.Stream{
		Name:    "cam5",
		Inputs:  []spec.Input{{URL: "publish://"}, {URL: a.live("src") + "stream.ts"}},
		Outputs: &spec.Outputs{HLS: true},
	}
	hookCreate(t, a.harness, cam)
	active := func(in int, what string) {
		t.Helper()
		pollUntil(t, serverWait, func() bool {
			st := a.status(t, "cam5")
			return st.State == "running" && st.ActiveInput == in && len(st.Tracks) == 2
		}, "cam5 runs on input %d: %s", in, what)
	}
	active(1, "the backup, with no publisher")
	tok := apHour(t, "cam5")
	for _, proto := range []string{apRTMP, apSRT, apRTSPTCP} {
		p := a.publish(t, ffmpeg, proto, "live/cam5", tok)
		active(0, proto+" publishes")
		require.True(t, apAlive(p), "%s: %s", proto, p.tail())
		recs := sessWait(t, a.harness, "?direction=publish&stream=cam5", 1, serverWait)
		assert.Equal(t, apOutput(proto), recs[0].Output, proto)
		assert.True(t, recs[0].Authorized, proto)
		p.kill()
		active(1, "the backup, once the "+proto+" publisher is gone")
	}
}

// TestAutopublishEvents is R-TP10's and R-TP15's events at an HTTP target
// (TestWebhooks/EveryKindPublished proves the kinds; this proves the new
// fields): an RTMP publisher of cams/cam1 gives stream.created {runtime:
// true, template: cams} and session.started {direction: publish, output:
// rtmp}; a configured stream of the same name replaces it: stream.deleted
// {runtime: true, reason: replaced} comes before the configured stream's
// stream.created {} (no runtime, no template), and the publish session's
// session.ended follows.
func TestAutopublishEvents(t *testing.T) {
	t.Parallel()
	ffmpeg := apFFmpegPeer(t)
	recv := hookReceiver(t)
	a := apStart(t, apOpt{tokens: true, templates: apOpen("hls: true", 5), hooks: apWatch(recv)})
	start := time.Now()
	p := a.publish(t, ffmpeg, apRTMP, "cams/cam1", "")
	a.up(t, "cams-cam1", p, start, serverWait)
	created := recv.waitFor(t, events.StreamCreated.Type(), "cams-cam1", 1)
	assert.Equal(t, events.Created{Runtime: true, Template: "cams"}, apData[events.Created](t, created[0]))
	st := recv.waitFor(t, events.SessionStarted.Type(), "cams-cam1", 1)
	ss := apData[events.Session](t, st[0])
	assert.Equal(t, sessions.DirPublish, ss.Direction)
	assert.Equal(t, "rtmp", ss.Output)
	assert.False(t, ss.Authorized)

	sp := spec.Stream{Name: "cams-cam1", Inputs: []spec.Input{{URL: "publish://"}}, Outputs: &spec.Outputs{HLS: true}}
	code, _ := a.put(t, sp)
	require.Equal(t, http.StatusCreated, code)
	recv.waitFor(t, events.StreamCreated.Type(), "cams-cam1", 2)
	end, _ := apEnded(t, recv, "cams-cam1", serverWait)
	assert.Equal(t, ss.ID, end.ID, "the publish session's end")
	// In the bus's order (seq), whatever order the batches arrived in.
	evs := slices.SortedFunc(slices.Values(recv.all()), func(x, y events.Event) int { return cmp.Compare(x.Seq, y.Seq) })
	var order []string
	for _, ev := range evs {
		if ev.Stream != "cams-cam1" {
			continue
		}
		switch ev.Type {
		case events.StreamCreated.Type():
			c := apData[events.Created](t, ev)
			order = append(order, "created runtime="+strconv.FormatBool(c.Runtime)+" template="+c.Template)
		case events.StreamDeleted.Type():
			d := apData[events.Deleted](t, ev)
			order = append(order, "deleted runtime="+strconv.FormatBool(d.Runtime)+" reason="+d.Reason)
		case events.SessionStarted.Type(), events.SessionEnded.Type():
			if d := apData[events.Session](t, ev); d.ID == ss.ID {
				order = append(order, string(ev.Type)+" "+d.Direction)
			}
		}
	}
	assert.Equal(t, []string{
		"created runtime=true template=cams",
		"session.started publish",
		"deleted runtime=true reason=replaced",
		"created runtime=false template=",
		"session.ended publish",
	}, order, "the events of cams-cam1, in the bus's order")
}

// The streams of TestAutopublishInheritance, raw as the config file holds
// them: each names tpl and writes at most one unit (X13).
const apInheriting = "streams:\n" +
	"  - name: s-all\n    template: tpl\n" +
	"  - name: s-nodvr\n    template: tpl\n    dvr: {}\n" +
	"  - name: s-out\n    template: tpl\n    outputs: {httpts: true}\n" +
	"  - name: s-noladder\n    template: tpl\n    transcode: {renditions: [], watermark: {}}\n" +
	"  - name: s-copy\n    template: tpl\n    transcode: {audio: {copy: true}}\n"

// apTpl is TestAutopublishInheritance's template: the looped fixture, a
// two-rung ladder with a watermark and no audio unit (the ladder encodes
// the default audio: an encoded audio unit would make s-noladder's
// renditions: [] invalid, R-TP3), DVR for an hour, HLS and DASH behind
// play_auth (and HTTP-TS too with httpts).
func apTpl(httpts bool) string {
	out := "hls: true, dash: true, play_auth: true"
	if httpts {
		out = "hls: true, dash: true, httpts: true, play_auth: true"
	}
	ladder := strings.Replace(apLadder(300), "      audio: {bitrate_kbps: 128}\n", "", 1)
	return "  - name: tpl\n    inputs:\n      - url: \"fixtures://h264_aac.ts\"\n" + ladder +
		"      watermark: {text: \"AP\"}\n    dvr: {retention_hours: 1}\n    outputs: {" + out + "}\n"
}

// resolved is GET /api/v1/streams/{name}/resolved as the viewer.
func (a *ap) resolved(t *testing.T, name string) spec.Stream {
	t.Helper()
	code, body := a.as(viewerUser, viewerPW).get(t, "/api/v1/streams/"+name+"/resolved")
	require.Equal(t, http.StatusOK, code, "%s/resolved: %s", name, e2eShow(body))
	var sp spec.Stream
	require.NoError(t, json.Unmarshal(body, &sp), "%s", e2eShow(body))
	return sp
}

// dvrOn is the DVR route's enabled of name.
func (a *ap) dvrOn(t *testing.T, name string) bool {
	t.Helper()
	code, body := a.as(viewerUser, viewerPW).get(t, "/api/v1/streams/"+name+"/dvr")
	require.Equal(t, http.StatusOK, code, "%s/dvr: %s", name, e2eShow(body))
	var in api.DVRInfo
	require.NoError(t, json.Unmarshal(body, &in), "%s", e2eShow(body))
	return in.Enabled
}

// variants is the number of variants of name's HLS-TS playlist read with
// the play token tok: 0 when it is a media playlist.
func (a *ap) variants(t *testing.T, name, tok string) int {
	t.Helper()
	r := a.mediaGet(t, sessWith(a.url(stream.OutHLS, name), tok))
	require.Equal(t, http.StatusOK, r.code, "%s's HLS with a token: %s", name, e2eShow(r.body))
	return bytes.Count(r.body, []byte("#EXT-X-STREAM-INF"))
}

// TestAutopublishInheritance is R-TP1.1 and X13 on the whole server: tpl
// has the looped fixture, a two-rung ladder with a watermark, DVR for an
// hour, and HLS and DASH behind play_auth. s-all names it and writes
// nothing; s-nodvr writes dvr: {}; s-out writes outputs: {httpts: true};
// s-noladder writes transcode: {renditions: [], watermark: {}}; s-copy
// writes transcode: {audio: {copy: true}}. Each serves what X13 says: the
// ladder (two variants, a transcoder) everywhere but s-noladder (a media
// playlist, no transcoder); a recording everywhere but s-nodvr; HLS and
// DASH behind play_auth everywhere but s-out, which serves HTTP-TS alone
// and open (writing outputs replaces the protection); s-copy keeps the
// ladder and the watermark with a copy audio; /resolved shows each. Then a
// template edit that adds HTTP-TS to its outputs reaches the four that
// inherit outputs as "outputs" (s-out is unchanged), and s-all's HLS
// viewer (a token holder polling its playlist) keeps its session. The
// config file holds the raw entries before and after; GET /streams/{name}
// is raw too.
func TestAutopublishInheritance(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	a := apStart(t, apOpt{transcoder: bin, tokens: true, dvr: true, streams: apInheriting, templates: apTpl(false)})
	names := []string{"s-all", "s-nodvr", "s-out", "s-noladder", "s-copy"}
	require.Empty(t, a.configStatus(t).LoadErrors, "every stream is valid")
	for _, n := range names {
		a.running(t, n)
	}
	tok := func(name string) string {
		return sessSign(t, apSecret, token.Play, name, time.Now().Add(time.Hour), "")
	}
	for _, n := range names {
		st := a.status(t, n)
		assert.Equal(t, "tpl", st.Template, n)
		assert.False(t, st.Runtime, n)
		r := a.resolved(t, n)
		ladder := n != "s-noladder"
		assert.Equal(t, ladder, len(r.Ladder()) == 2, "%s: the ladder", n)
		assert.Equal(t, ladder, st.Transcoder != nil, "%s: a transcoder", n)
		assert.Equal(t, ladder, r.Watermarked(), "%s: the watermark", n)
		assert.Equal(t, n == "s-copy", r.AudioOf().Copy, "%s: the copy audio", n)
		assert.Equal(t, n != "s-nodvr", a.dvrOn(t, n), "%s: the recording", n)
		out := r.Out()
		assert.Equal(t, n != "s-out", out.PlayAuth && out.HLS && out.DASH, "%s: HLS and DASH behind play_auth", n)
		assert.Equal(t, n == "s-out", out.HTTPTS && !out.HLS && !out.DASH && !out.PlayAuth, "%s: HTTP-TS alone, open", n)

		// The raw record.
		code, body := a.get(t, "/api/v1/streams/"+n)
		require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
		var raw spec.Stream
		require.NoError(t, json.Unmarshal(body, &raw), "%s", e2eShow(body))
		assert.Equal(t, "tpl", raw.Template, n)
		assert.Empty(t, raw.Inputs, "%s: GET /streams/{name} is raw", n)
	}
	for _, n := range names {
		if n == "s-out" {
			continue
		}
		sessListed(t, a.harness, n)
		assert.Equal(t, http.StatusForbidden, a.mediaGet(t, a.url(stream.OutHLS, n)).code, "%s: HLS without a token", n)
		assert.Equal(t, http.StatusForbidden, a.mediaGet(t, a.url(stream.OutDASH, n)).code, "%s: DASH without a token", n)
		assert.Equal(t, http.StatusNotFound, a.mediaGet(t, a.url(stream.OutHTTPTS, n)).code, "%s: no HTTP-TS", n)
		want := 2
		if n == "s-noladder" {
			want = 0
		}
		assert.Equal(t, want, a.variants(t, n, tok(n)), "%s: the HLS variants", n)
		assert.Equal(t, http.StatusOK, a.mediaGet(t, sessWith(a.url(stream.OutDASH, n), tok(n))).code, "%s: DASH with a token", n)
	}
	assert.Equal(t, http.StatusNotFound, a.mediaGet(t, a.url(stream.OutHLS, "s-out")).code, "s-out: no HLS")
	cr := waitCap(t, "s-out's HTTP-TS", a.readSession(stream.OutHTTPTS, "s-out", 3*time.Second))
	avEpochs(t, "s-out's HTTP-TS, without a token", cr.c, cr.err)
	pollUntil(t, serverWait, func() bool {
		return a.mediaGet(t, sessWith(a.dvrURL("s-all"), tok("s-all"))).code == http.StatusOK
	}, "s-all's archive plays with a token")
	assert.Equal(t, http.StatusForbidden, a.mediaGet(t, a.dvrURL("s-all")).code, "s-all's archive without a token")
	raw := a.fileText(t)
	require.Contains(t, raw, apInheriting, "the config file holds the raw entries")

	// The template edit: HTTP-TS on. s-all's HLS viewer stays.
	viewer := openURL(t, a.harness, sessHLS, sessWith(a.url(stream.OutHLS, "s-all"), tok("s-all")), "ap-viewer")
	viewer.started(t)
	before := sessWait(t, a.harness, "?stream=s-all&output=hls", 1, serverWait)
	text, etag := a.configText(t)
	code, res := a.putConfig(t, replaceOnce(t, text, apTpl(false), apTpl(true)), etag)
	require.Equal(t, http.StatusOK, code)
	applied := map[string]string{}
	for _, o := range res.Streams {
		applied[o.Name] = o.Applied
	}
	assert.Equal(t, map[string]string{
		"s-all": "outputs", "s-nodvr": "outputs", "s-out": "unchanged", "s-noladder": "outputs", "s-copy": "outputs",
	}, applied, "the outcome of the template edit")
	pollUntil(t, serverWait, func() bool {
		return a.mediaGet(t, sessWith(a.url(stream.OutHTTPTS, "s-all"), "")).code == http.StatusForbidden
	}, "s-all's HTTP-TS is on, behind play_auth")
	cr = waitCap(t, "s-all's HTTP-TS", apReadTS(sessWith(a.url(stream.OutHTTPTS, "s-all"), tok("s-all")), 3*time.Second))
	avEpochs(t, "s-all's HTTP-TS with a token", cr.c, cr.err)
	// The viewer goes on: three more rounds of its playlist, variant and
	// newest segment are answered after the edit, with media, and none
	// is refused.
	answered := func() (ok, refused int, n int64) {
		viewer.mu.Lock()
		defer viewer.mu.Unlock()
		return viewer.codes[http.StatusOK], viewer.codes[http.StatusForbidden], viewer.n.Load()
	}
	ok0, _, n0 := answered()
	pollUntil(t, serverWait, func() bool {
		select {
		case <-viewer.done:
			require.Fail(t, "s-all's HLS viewer ended", "%v", viewer.result())
		default:
		}
		ok, _, n := answered()
		return ok >= ok0+9 && n > n0
	}, "s-all's HLS viewer fetches on after the edit")
	_, refused, _ := answered()
	assert.Zero(t, refused, "s-all's HLS viewer was never refused")
	after := sessList(t, a.harness, "?stream=s-all&output=hls")
	assert.Equal(t, sessIDs(before), sessIDs(after), "s-all's HLS viewer kept its session")
	viewer.end()
	assert.Contains(t, a.fileText(t), apInheriting, "the config file still holds the raw entries")
}

// apReadTS reads d of an HTTP-TS URL with conform.
func apReadTS(u string, d time.Duration) <-chan capResult {
	ch := make(chan capResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), runLimit)
		defer cancel()
		c, err := conform.ReadTS(ctx, u, conform.ReadOptions{Duration: d, Timeout: readLimit})
		ch <- capResult{c, err}
	}()
	return ch
}

// dvrURL is the archive's HLS playlist of name.
func (a *ap) dvrURL(name string) string {
	return "http://" + a.addrs.HTTP + "/dvr/" + name + "/index.m3u8"
}

// TestAutopublishNoLeak is R-TP19 on a server logging at the debug level,
// with an event file target of every kind: ffmpeg publishes cams/cam1 with
// a token whose ID is APLEAKID; pushes are refused with a token signed by
// another secret (RTMP, SRT, RTSP), an expired token (RTMP), and to paths
// that are an RTMP key under the prefix (RTMP), under no prefix (SRT) and
// under the app (RTSP). No token's text or signature, no refused path, no
// "?token=" and no host path (the config's directory, the fixtures', the
// event target's) appears in the log, /metrics, the event file, the
// session list, the stream list, the status or /resolved, as the editor
// or the viewer.
func TestAutopublishNoLeak(t *testing.T) {
	t.Parallel()
	ffmpeg := apFFmpegPeer(t)
	root := t.TempDir()
	file := filepath.Join(root, "audit.jsonl")
	a := apStart(t, apOpt{
		debug: true, tokens: true, templates: apAuthed("cams"),
		hooks: hookHooks(root, sessFileTarget("audit", file, `["*", "session.*"]`)),
	})
	hour := time.Now().Add(time.Hour)
	good := apToken(t, "cams-cam1", hour, "APLEAKID")
	bad := sessSign(t, apForeign, token.Publish, "cams-cam1", hour, "")
	expired := apToken(t, "cams-cam3", time.Now().Add(-time.Minute), "")
	const key = "APLEAKKEY0123456789"
	start := time.Now()
	p := a.publish(t, ffmpeg, apRTMP, "cams/cam1", good)
	a.up(t, "cams-cam1", p, start, serverWait)
	sessWait(t, a.harness, "?direction=publish", 1, serverWait)
	for _, proto := range []string{apRTMP, apSRTPub, apRTSPTCP} {
		a.refusedOnce(t, ffmpeg, proto, "cams/cam2", bad, "cams-cam2", "invalid")
	}
	a.refusedOnce(t, ffmpeg, apRTMP, "cams/cam3", expired, "cams-cam3", "expired")
	a.refusedOnce(t, ffmpeg, apRTMP, "cams/"+key, "", "", "unknown")
	a.refusedOnce(t, ffmpeg, apSRTPub, "keys/"+key, "", "", "unknown")
	a.refusedOnce(t, ffmpeg, apRTSPTCP, "live/"+key, "", "", "unknown")
	pollUntil(t, serverWait, func() bool {
		evs, _ := fileEvents(file)
		return slices.ContainsFunc(evs, func(ev events.Event) bool { return ev.Type == events.SessionStarted.Type() })
	}, "the file target holds the publish session.started")

	secrets := []string{
		good, sessSig(good), bad, sessSig(bad), expired, sessSig(expired), key, "?token=",
		filepath.Dir(a.path), e2eFixtures(), root,
	}
	leak := func(what, text string) {
		t.Helper()
		for _, s := range secrets {
			assert.NotContains(t, text, s, "%s", what)
		}
	}
	eye := a.as(viewerUser, viewerPW)
	for _, who := range []*harness{a.harness, eye} {
		for _, path := range []string{
			"/api/v1/streams", "/api/v1/streams/cams-cam1/status", "/api/v1/streams/cams-cam1/resolved",
			"/api/v1/sessions", "/api/v1/sessions?direction=publish", "/api/v1/config/status", "/metrics",
		} {
			code, body := who.get(t, path)
			require.Equal(t, http.StatusOK, code, "%s as %s: %s", path, who.user, e2eShow(body))
			leak(path+" as "+who.user, string(body))
		}
	}
	recs := sessList(t, a.harness, "?direction=publish")
	require.Len(t, recs, 1)
	assert.Equal(t, "APLEAKID", recs[0].TokenID, "the token's ID is shown, not the token")
	p.kill()
	a.stop()
	logs := a.logs.String()
	require.NotEmpty(t, logs)
	require.Contains(t, a.fileText(t), "log: {level: debug,", "the scan read the debug level's lines")
	leak("the log", logs)
	b, err := os.ReadFile(file)
	require.NoError(t, err)
	leak("the event file", string(b))
}

// apChurnNames is how many runtime streams TestAutopublishChurn makes, and
// apChurnAtOnce how many publish at a time.
const (
	apChurnNames  = 200
	apChurnAtOnce = 20
)

// apHandshakes bounds apPush's handshakes in flight.
var apHandshakes = make(chan struct{}, 3)

// apPush publishes the FLV fixture to u with pkg/rtmp, looped and about
// eight times faster than real time, until ctx ends; it returns once the
// publish is accepted, with a func that ends it and waits, or nil after
// an assertion failed. It runs on any goroutine: it never calls FailNow.
func apPush(t *testing.T, u string) func() {
	t.Helper()
	tags, err := apFLV()
	if !assert.NoError(t, err) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), apPeer)
	// The listener lets one address hold 4 sessions that have not
	// published yet (rtmpsrv's MaxPrePublishPerIP): 3 handshake at once.
	// The server frees a slot only after its accept returned, which may be
	// after our Publish did, so a burst can still meet the cap: the
	// listener then closes or resets the handshake, and the publish is
	// tried again, 50 ms later, as an encoder would, until serverWait.
	var pc *rtmp.PublishConn
	retryUntil := time.Now().Add(serverWait)
	for {
		apHandshakes <- struct{}{}
		pc, err = rtmp.Publish(ctx, u, rtmp.Config{WriteTimeout: 10 * time.Second})
		<-apHandshakes
		if err == nil || !apHandshakeRefused(err) || !time.Now().Add(50*time.Millisecond).Before(retryUntil) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
		if ctx.Err() != nil {
			break
		}
	}
	if err != nil {
		cancel()
		assert.NoError(t, err, "the publish of %s", e2eScrub(u))
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var span uint32
		for _, tg := range tags {
			span = max(span, tg.Timestamp)
		}
		span += 40
		tk := time.NewTicker(5 * time.Millisecond)
		defer tk.Stop()
		for loop := uint32(0); ; loop++ {
			for _, tg := range tags {
				config := tg.Type == rtmp.MsgDataAMF0 || (len(tg.Data) > 1 && tg.Data[1] == 0)
				if loop > 0 && config {
					continue
				}
				select {
				case <-ctx.Done():
					return
				case <-tk.C:
				}
				if pc.WriteMedia(rtmp.Media{Type: tg.Type, Timestamp: tg.Timestamp + loop*span, Payload: tg.Data}) != nil {
					return
				}
			}
		}
	}()
	return func() {
		cancel()
		_ = pc.Close()
		<-done
	}
}

// apHandshakeRefused reports whether err is the listener's refusal of a
// handshake over its cap (rtmpsrv's MaxPrePublishPerIP): pkg/rtmp's
// handshake stage ended by io.EOF or ECONNRESET. No other error is
// retried.
func apHandshakeRefused(err error) bool {
	return strings.HasPrefix(err.Error(), "rtmp: client: handshake: ") &&
		(errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET))
}

// TestAPHandshakeRefused: apPush retries a handshake-stage EOF or reset
// only.
func TestAPHandshakeRefused(t *testing.T) {
	t.Parallel()
	hs := func(err error) error {
		return fmt.Errorf("rtmp: client: handshake: %w", fmt.Errorf("rtmp: handshake: read S0+S1+S2: %w", err))
	}
	assert.True(t, apHandshakeRefused(hs(io.EOF)))
	assert.True(t, apHandshakeRefused(hs(&net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)})))
	assert.False(t, apHandshakeRefused(hs(io.ErrUnexpectedEOF)))
	assert.False(t, apHandshakeRefused(fmt.Errorf("rtmp: client: dial: %w", syscall.ECONNRESET)))
	assert.False(t, apHandshakeRefused(fmt.Errorf("rtmp: client: %w", io.EOF)))
	assert.False(t, apHandshakeRefused(errors.New("rtmp: client: handshake: unsupported version 4")))
}

// apListsSegment reports whether the HLS playlist u, fetched with the
// User-Agent ua, is answered 200 and lists a segment. It runs on any
// goroutine: a failed request is a false.
func apListsSegment(hc *http.Client, u, ua string) bool {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, u, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", ua)
	res, err := hc.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	return err == nil && res.StatusCode == http.StatusOK && bytes.Contains(b, []byte("#EXTINF"))
}

// TestAutopublishChurn is R-TP15's pruning and R-TP14's cancel paths under
// churn: 200 runtime names of an open template (cams/c0 to cams/c199,
// twenty publishing at a time with pkg/rtmp, the FLV fixture, rather than
// 200 ffmpeg runs), each played once over HLS (its playlist read until it
// lists a segment, with a User-Agent of its own: an inferred session),
// then left. Once the last publisher left 31 s ago a reaper pass
// (Options.ReapHook) ends what the server's own reaper has not: every
// name ends "idle"; the runtime list, the session list (play and publish)
// and openstreamer_stream_sessions hold none of them, the runtime gauge
// and the publish sessions are 0, 200 were created and 200 ended idle,
// and the goroutine count returns to its baseline (at most 5 above it).
// The sessions service's per-name state (R-TP15's Forget) has no public
// signal of its own: the session list and openstreamer_stream_sessions
// are what the API shows of it.
//
// Not parallel: the goroutine count is the process's.
func TestAutopublishChurn(t *testing.T) {
	a := apStart(t, apOpt{tokens: true, templates: apOpen("hls: true", apChurnNames)})
	tr := &http.Transport{}
	hc := &http.Client{Transport: tr, Timeout: serverWait}
	defer tr.CloseIdleConnections()
	// The baseline, once the server's own goroutines (and an idle API
	// client) have settled.
	sleepUntil(time.Now().Add(time.Second))
	base := runtime.NumGoroutine()

	sem := make(chan struct{}, apChurnAtOnce)
	var wg sync.WaitGroup
	var lastMu sync.Mutex
	var last time.Time
	for i := range apChurnNames {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			name := "cams-c" + strconv.Itoa(i)
			stop := apPush(t, "rtmp://"+a.addrs.RTMP+"/cams/c"+strconv.Itoa(i))
			if stop == nil {
				return
			}
			deadline := time.Now().Add(serverWait)
			for !apListsSegment(hc, a.url(stream.OutHLS, name), "ap-churn-"+name) {
				if !assert.True(t, time.Now().Before(deadline), "%s's HLS lists a segment", name) {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			stop()
			lastMu.Lock()
			last = time.Now()
			lastMu.Unlock()
		})
	}
	wg.Wait()
	require.False(t, t.Failed())
	tr.CloseIdleConnections()
	assert.InDelta(t, apChurnNames, a.metric(t, "openstreamer_runtime_streams_created_total", "template", "cams"), 0)

	sleepUntil(last.Add(autopublish.IdleTimeout + time.Second))
	a.reapNow(time.Now())
	pollUntil(t, serverWait, func() bool { return len(a.list(t).Runtime) == 0 }, "every runtime stream ended")
	assert.InDelta(t, apChurnNames, a.metric(t, "openstreamer_runtime_streams_ended_total", "template", "cams", "reason", stream.EndIdle), 0)
	assert.Zero(t, a.metric(t, "openstreamer_runtime_streams", "template", "cams"))
	assert.Zero(t, a.metric(t, "openstreamer_publish_sessions", "protocol", "rtmp"))
	pollUntil(t, serverWait, func() bool { return len(sessList(t, a.harness, "")) == 0 }, "every session ended")
	for _, x := range a.scrape(t) {
		if x.Name == "openstreamer_stream_sessions" {
			assert.NotContains(t, x.Labels["stream"], "cams-", "a series of an ended runtime stream")
		}
	}
	var n int
	pollUntil(t, serverWait, func() bool {
		n = runtime.NumGoroutine()
		return n <= base+5
	}, "the goroutines return to the baseline %d (%d now)", base, &n)
	t.Logf("goroutines: %d at the baseline, %d at the end", base, n)
}
