package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/api"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/pkg/mpegts"
)

// The M5d scenarios prove the milestone's exit criterion (R-D1) over the
// whole server (M5a's harness): a two-program TS over UDP, from the
// committed fixture and from ffmpeg, yields the chosen program only; pids
// keeps only the listed elementary streams; an HLS and an HTTP-TS pull
// whose origin requires an Authorization header play, and the header's
// value is write-only and leaks nowhere; timeout_sec shortens an input's
// start limit; and an input with none of the four options set is the input
// it was before M5d.

const (
	// The Authorization values of the header scenarios: the origin requires
	// optSecret1, then optSecret2; optWrong is a value it never takes, and
	// optCommented sits in a commented-out input of the file. None may be
	// printed by a test either: every message that could hold one goes
	// through optScrub.
	optSecret1   = "Bearer M5D-SECRET-1"
	optSecret2   = "Bearer M5D-SECRET-2"
	optWrong     = "Bearer M5D-WRONG-0"
	optCommented = "Bearer M5D-SECRET-3"
	// The elementary-stream PIDs of mpts_2prog.ts's program 101
	// (testdata/fixtures/README.md).
	optVideo101 = 256
	optAudio101 = 257
	// optFeed is how long ffmpeg sends the two-program feed, and optPeer the
	// deadline of its run, at which its process group is killed.
	optFeed = 12 * time.Second
	optPeer = 30 * time.Second
	// optLead is how many audio frames of a program may precede its first
	// video frame and so never reach the hub, which is written from the
	// first video frame on.
	optLead = 2
)

// optScanned are the literals no response, log line or metric may hold:
// the token of each value, and their common prefix.
var optScanned = []string{"M5D-SECRET-1", "M5D-SECRET-2", "M5D-WRONG-0", "M5D-SECRET-3", "Bearer M5D"}

// optScrub is s with every scanned literal replaced, for a message.
func optScrub(s string) string {
	for _, v := range optScanned {
		s = strings.ReplaceAll(s, v, "<scanned>")
	}
	return s
}

// optClean fails the test when text holds a scanned literal, naming the
// literal by its index only.
func optClean(t *testing.T, what, text string) {
	t.Helper()
	for i, v := range optScanned {
		if strings.Contains(text, v) {
			t.Errorf("%s holds scanned literal %d", what, i)
		}
	}
}

// fileHolds fails the test when the config file's text lacks one of
// values, naming it by its index only.
func fileHolds(t *testing.T, text string, values ...string) {
	t.Helper()
	for i, v := range values {
		if !strings.Contains(text, v) {
			t.Errorf("the file lacks value %d", i)
		}
	}
}

// optPut is the per-stream PUT; applied is "" unless the answer is 200 or
// 201. A refusal is logged scrubbed.
func optPut(t *testing.T, m *harness, sp spec.Stream) (code int, applied string) {
	t.Helper()
	r := m.putStream(t, sp)
	if r.code != http.StatusOK && r.code != http.StatusCreated {
		t.Logf("PUT %s: %d %s", sp.Name, r.code, optScrub(string(r.body)))
		return r.code, ""
	}
	var res struct {
		Applied string `json:"applied"`
	}
	require.NoError(t, json.Unmarshal(r.body, &res), "%s", optScrub(string(r.body)))
	return r.code, res.Applied
}

// putOK is optPut, which must answer want and applied.
func putOK(t *testing.T, m *harness, sp spec.Stream, want int, applied string) {
	t.Helper()
	code, got := optPut(t, m, sp)
	require.Equal(t, want, code, "PUT %s", sp.Name)
	require.Equal(t, applied, got, "PUT %s: applied", sp.Name)
}

// optMedia is the payloads of frames per kind, in the order they came, and
// the first video width and audio channel count.
type optMedia struct {
	video, audio    [][][]byte
	width, channels int
}

func (m *optMedia) add(f media.Frame) {
	switch f.Kind() {
	case media.KindVideo:
		if len(m.video) == 0 {
			m.width = f.Config.Width
		}
		m.video = append(m.video, f.Data)
	case media.KindAudio:
		if len(m.audio) == 0 {
			m.channels = f.Config.Channels
		}
		m.audio = append(m.audio, f.Data)
	default:
	}
}

// optOf is the media of frames.
func optOf(frames []media.Frame) optMedia {
	var m optMedia
	for _, f := range frames {
		m.add(f)
	}
	return m
}

// optProgram is the media of the fixture that made program n of
// mpts_2prog.ts, demuxed alone.
func optProgram(t *testing.T, n int) optMedia {
	t.Helper()
	name := map[int]string{101: "h264_aac.ts", 202: "h264_640_tone.ts"}[n]
	require.NotEmpty(t, name, "program %d", n)
	d, err := ts.NewDemuxerWithOptions(bytes.NewReader(fixtureBytes(t, name)), ts.DemuxOptions{Remap: true})
	require.NoError(t, err)
	var m optMedia
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		m.add(f)
	}
	require.NotEmpty(t, m.video, name)
	require.NotEmpty(t, m.audio, name)
	return m
}

// requireSame requires got to be want, each frame once: the count per
// kind and every payload, in order. Up to optLead of want's first audio
// frames may be missing (they precede the first video frame). Timestamps
// are not compared: the normaliser re-anchors them.
func requireSame(t *testing.T, what string, want, got optMedia) {
	t.Helper()
	lead := len(want.audio) - len(got.audio)
	require.GreaterOrEqual(t, lead, 0, "%s: more audio frames than the program's (%d, %d)", what, len(got.audio), len(want.audio))
	require.LessOrEqual(t, lead, optLead, "%s: audio frames missing before the first video frame", what)
	for _, k := range []struct {
		kind string
		w, g [][][]byte
	}{{"video", want.video, got.video}, {"audio", want.audio[lead:], got.audio}} {
		require.Len(t, k.g, len(k.w), "%s: %s frames", what, k.kind)
		for i := range k.w {
			require.True(t, slices.EqualFunc(k.w[i], k.g[i], bytes.Equal), "%s: %s frame %d's payload", what, k.kind, i)
		}
	}
}

// optTail is what a live sender appends to the fixture so that the reader,
// which never sees the end of a UDP input, returns every frame: a PAT that
// lists only a program 303, and its PMT, three times (one may repeat the
// fixture's last continuity counter). The PAT no longer lists the selected
// program, so the demuxer flushes what it holds and fails the input.
func optTail(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := mpegts.NewWriter(&buf)
	require.NoError(t, w.SetProgram(mpegts.PMT{
		Program: 303, PID: 0x30, PCRPID: 0x200, Streams: []mpegts.Stream{{PID: 0x200, Type: 0x1B}},
	}))
	for range 3 {
		require.NoError(t, w.WriteTables())
	}
	return buf.Bytes()
}

// optMPTS is mpts_2prog.ts followed by optTail.
func optMPTS(t *testing.T) []byte {
	t.Helper()
	return append(fixtureBytes(t, "mpts_2prog.ts"), optTail(t)...)
}

// optUDP is a UDP input on port with options.
func optUDP(port int, in spec.Input) spec.Input {
	in.URL = "udp://127.0.0.1:" + strconv.Itoa(port)
	return in
}

// sendLoop sends data to a local UDP port again and again, seven TS
// packets per datagram, each pass paced in real time by its PCRs (as sendTS
// paces) and followed by a 50 ms pause, until the returned stop is called or
// the test ends. A refused write is ignored: an input that fails, or one an
// edit reopens, closes its socket, and a write to a closed port is refused
// (sendTS fails the test on one). The input's next socket gets the next
// datagrams.
func sendLoop(t *testing.T, port int, data []byte) (stop func()) {
	t.Helper()
	conn, err := new(net.Dialer).DialContext(t.Context(), "udp", "127.0.0.1:"+strconv.Itoa(port))
	require.NoError(t, err)
	quit, done := make(chan struct{}), make(chan struct{})
	wait := func(d time.Duration) bool {
		if d <= 0 {
			return true
		}
		tm := time.NewTimer(d)
		defer tm.Stop()
		select {
		case <-quit:
			return false
		case <-t.Context().Done():
			return false
		case <-tm.C:
			return true
		}
	}
	go func() {
		defer close(done)
		const datagram = 7 * mpegts.PacketSize
		for {
			start := time.Now()
			first, reached := int64(-1), int64(0)
			for off := 0; off < len(data); off += datagram {
				chunk := data[off:min(off+datagram, len(data))]
				for p := 0; p+mpegts.PacketSize <= len(chunk); p += mpegts.PacketSize {
					if pcr, ok := pcrOf(chunk[p : p+mpegts.PacketSize]); ok {
						if first < 0 {
							first = pcr
						}
						reached = max(reached, pcr-first)
					}
				}
				if !wait(time.Until(start.Add(media.ToDuration(reached)))) {
					return
				}
				_, _ = conn.Write(chunk) // refused while the input's socket is closed
			}
			if !wait(50 * time.Millisecond) {
				return
			}
		}
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			close(quit)
			<-done
			_ = conn.Close()
		})
	}
	t.Cleanup(stop)
	return stop
}

// optHold is how long optSettled watches a tap's counts stay put.
const optHold = 2 * time.Second

// optSettled waits until the tap holds at least video video frames and
// audio audio frames, then requires that, optHold later, the video count
// has stayed put and the audio count has grown to at most maxAudio (a
// duplicate, or a frame that should not be there, arriving late), and
// returns the media. The audio may still grow during the hold: the first
// sample can fall between the last video frame and the last audio frames,
// and audio is the minimum allowing optLead.
func optSettled(t *testing.T, what string, r *hubRecorder, video, audio, maxAudio int) optMedia {
	t.Helper()
	pollUntil(t, serverWait, func() bool {
		got := optOf(srvFrames(r))
		return len(got.video) >= video && len(got.audio) >= audio
	}, "%s: %d video and %d audio frames in the hub", what, video, audio)
	got := optOf(srvFrames(r))
	time.Sleep(optHold)
	again := optOf(srvFrames(r))
	require.Len(t, again.video, len(got.video), "%s: video frames, %v later", what, optHold)
	require.GreaterOrEqual(t, len(again.audio), len(got.audio), "%s: audio frames, %v later", what, optHold)
	require.LessOrEqual(t, len(again.audio), maxAudio, "%s: audio frames, %v later", what, optHold)
	return again
}

// TestInputOptionsProgram: a server; stream "p202" reads udp://127.0.0.1:<port> with
// program 202 and "p101" another port with 101. mpts_2prog.ts is sent to
// both ports once (sendTS, which paces by the largest PCR step of either
// program: the two programs' clocks start together), followed by optTail.
// Each stream's hub recorder holds exactly the frames of that program
// (count per kind and payload, video and audio, against the source fixture
// demuxed alone), each once. A third stream has two inputs: the fixture's
// port with program 7, and a file. Its input 0 never becomes active and
// last_error holds "input 0: " and "program 7 is not in the PAT (it lists
// 101, 202)"; the stream itself is live on input 1, the file.
func TestInputOptionsProgram(t *testing.T) {
	t.Parallel()
	start := time.Now()
	defer testBudget(t, start, 60*time.Second)
	m := serverWithStreams(t, "")
	data := optMPTS(t)
	ports := map[int]int{202: freeUDPPort(t), 101: freeUDPPort(t), 7: freeUDPPort(t)}
	taps := map[int]*hubRecorder{}
	for _, n := range []int{202, 101} {
		name := fmt.Sprintf("p%d", n)
		putCreated(t, m, spec.Stream{
			Name: name, Inputs: []spec.Input{optUDP(ports[n], spec.Input{Program: n})}, Outputs: &spec.Outputs{HTTPTS: true},
		})
		taps[n] = m.tap(t, name)
	}
	putCreated(t, m, spec.Stream{
		Name:    "p7",
		Inputs:  []spec.Input{optUDP(ports[7], spec.Input{Program: 7}), {URL: fixtureSource(t)}},
		Outputs: &spec.Outputs{HTTPTS: true},
	})
	for _, p := range ports {
		waitBound(t, p)
	}
	sent := make([]<-chan struct{}, 0, 2)
	for _, n := range []int{202, 101} {
		sent = append(sent, sendTS(t, ports[n], data))
	}
	stopTables := sendLoop(t, ports[7], data[:7*mpegts.PacketSize])

	// p7, while its port is sent the fixture's tables: its first input fails
	// at the PAT, and the file is active.
	const absent = "program 7 is not in the PAT (it lists 101, 202)"
	var st stream.Status
	pollUntil(t, serverWait, func() bool {
		st = m.status(t, "p7")
		require.NotEqual(t, 0, st.ActiveInput, "p7's input 0 became active")
		return st.State == "running" && st.ActiveInput == 1 &&
			strings.Contains(st.LastError, "input 0: ") && strings.Contains(st.LastError, absent)
	}, "p7 live on its file, input 0 failed with %q: %+v", absent, &st)
	t.Logf("p7: %s", st.LastError)
	stopTables()
	for _, ch := range sent {
		<-ch
	}
	st = m.status(t, "p7")
	assert.Equal(t, 1, st.ActiveInput, "p7's active input once the fixture has been sent")
	assert.Zero(t, st.Switches, "p7's input switches")

	for _, n := range []int{202, 101} {
		want := optProgram(t, n)
		what := fmt.Sprintf("p%d", n)
		got := optSettled(t, what, taps[n], len(want.video), len(want.audio)-optLead, len(want.audio))
		requireSame(t, what, want, got)
		assert.Equal(t, want.width, got.width, "%s: the video's width", what)
		assert.Equal(t, want.channels, got.channels, "%s: the audio's channels", what)
		t.Logf("%s: %d video and %d audio frames, %d wide, %d channels", what, len(got.video), len(got.audio), got.width, got.channels)
	}
	w202, w101 := optProgram(t, 202), optProgram(t, 101)
	require.NotEqual(t, w202.width, w101.width, "the programs' widths differ")
	require.NotEqual(t, w202.channels, w101.channels, "the programs' channels differ")
}

// optVideoOnly requires that conform reads the window of the stream's
// HLS-TS playlist once without a violation, and that it holds video and no
// audio.
func optVideoOnly(t *testing.T, m *harness, name string) {
	t.Helper()
	m.listed(t, name, 2)
	select {
	case s := <-m.readSegmented(pathHLSTS, name, 0):
		require.NoError(t, s.err, "conform of %s's HLS", name)
		for _, v := range s.c.Violations {
			assert.Fail(t, "a conform violation", "%s: %s", name, v)
		}
		v, _ := byKind(s.c.Frames, media.KindVideo)
		a, _ := byKind(s.c.Frames, media.KindAudio)
		assert.NotEmpty(t, v, "%s's HLS: video frames", name)
		assert.Empty(t, a, "%s's HLS: audio frames", name)
		t.Logf("conform of %s's HLS: %s", name, kindCounts(s.c.Frames))
	case <-time.After(runLimit):
		require.Fail(t, "conform did not return", name)
	}
}

// TestInputOptionsPIDs: the fixture over UDP with program 101 and pids [its video
// PID]: the status lists one video track and no audio, the hub holds no
// audio frame, and the stream's HLS passes conform. A live edit to pids
// [video, audio] is applied "live" and audio frames arrive after the
// fixture is sent again.
func TestInputOptionsPIDs(t *testing.T) {
	t.Parallel()
	start := time.Now()
	defer testBudget(t, start, 60*time.Second)
	m := serverWithStreams(t, "")
	port := freeUDPPort(t)
	sp := spec.Stream{
		Name:    "pids",
		Inputs:  []spec.Input{optUDP(port, spec.Input{Program: 101, PIDs: []int{optVideo101}})},
		Outputs: &spec.Outputs{HLS: true},
	}
	putCreated(t, m, sp)
	tap := m.tap(t, "pids")
	waitBound(t, port)
	data := optMPTS(t)
	sent := sendTS(t, port, data)
	var st stream.Status
	pollUntil(t, serverWait, func() bool {
		st = m.status(t, "pids")
		return st.State == "running" && len(st.Tracks) > 0
	}, "pids running: %+v", &st)
	require.Len(t, st.Tracks, 1, "pids' tracks: %+v", st.Tracks)
	assert.Equal(t, "video", st.Tracks[0].Kind, "pids' track")
	optVideoOnly(t, m, "pids")
	<-sent
	got := optSettled(t, "pids", tap, len(optProgram(t, 101).video), 0, 0)
	assert.NotEmpty(t, got.video, "video frames in the hub")
	assert.Empty(t, got.audio, "audio frames in the hub")
	t.Logf("pids [video]: %d video and %d audio frames in the hub", len(got.video), len(got.audio))

	sp.Inputs = []spec.Input{optUDP(port, spec.Input{Program: 101, PIDs: []int{optVideo101, optAudio101}})}
	putApplied(t, m, sp, "live")
	// The edit reopens the input. The fixture is sent in a loop, ignoring
	// refusals, until audio arrives: what reaches the old socket, or none,
	// is lost, and the new socket gets the next pass.
	video := len(got.video)
	stop := sendLoop(t, port, fixtureBytes(t, "mpts_2prog.ts"))
	pollUntil(t, serverWait, func() bool {
		a := optOf(srvFrames(tap))
		return len(a.audio) > 0 && len(a.video) > video
	}, "audio frames in the hub after the edit")
	stop()
	got = optOf(srvFrames(tap))
	t.Logf("pids [video, audio]: %d video and %d audio frames in the hub in all", len(got.video), len(got.audio))
}

// feedTo starts ffmpeg sending the Peers section's two-program feed to a
// local UDP port for optFeed, under the optPeer deadline, in a process
// group of its own that is killed whole at the deadline.
func feedTo(t *testing.T, ffmpeg string, port int) <-chan srvRun {
	t.Helper()
	fix := func(name string) string {
		p, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fixtures", name))
		require.NoError(t, err)
		return p
	}
	args := []string{
		"-hide_banner", "-nostdin", "-loglevel", "error",
		"-re", "-stream_loop", "-1", "-i", fix("h264_aac.ts"),
		"-re", "-stream_loop", "-1", "-i", fix("h264_640_tone.ts"),
		"-map", "0:v", "-map", "0:a", "-map", "1:v", "-map", "1:a", "-c", "copy",
		"-program", "program_num=101:title=one:st=0:st=1",
		"-program", "program_num=202:title=two:st=2:st=3",
		"-t", strconv.Itoa(int(optFeed.Seconds())),
		"-f", "mpegts", "udp://127.0.0.1:" + strconv.Itoa(port) + "?pkt_size=1316",
	}
	ch := make(chan srvRun, 1)
	go func() { ch <- execFor(t, optPeer, ffmpeg, args...) }()
	return ch
}

// TestInputOptionsFFmpeg (a peer row; the host's ffmpeg 8, ffmpeg 6.1 in make
// test-ci-peers, apt's on arm64): ffmpeg sends the Peers section's
// two-program feed over UDP for 12 s. With program 202 the stream goes
// live with a 640-wide video track and mono audio; with program 101, with
// the other clip's width and channels; conform reads each stream's HLS
// without a violation. The ffmpeg run has a 30 s deadline and is killed by
// group.
func TestInputOptionsFFmpeg(t *testing.T) {
	t.Parallel()
	start := time.Now()
	defer testBudget(t, start, 60*time.Second)
	ffmpeg := testpeer.Require(t, "ffmpeg", "udp")
	m := serverWithStreams(t, "")
	ports := map[int]int{202: freeUDPPort(t), 101: freeUDPPort(t)}
	taps := map[int]*hubRecorder{}
	for _, n := range []int{202, 101} {
		name := fmt.Sprintf("p%d", n)
		putCreated(t, m, spec.Stream{
			Name: name, Inputs: []spec.Input{optUDP(ports[n], spec.Input{Program: n})}, Outputs: &spec.Outputs{HLS: true},
		})
		taps[n] = m.tap(t, name)
	}
	feeds := make([]<-chan srvRun, 0, len(ports))
	for _, n := range []int{202, 101} {
		waitBound(t, ports[n])
		feeds = append(feeds, feedTo(t, ffmpeg, ports[n]))
	}
	for _, n := range []int{202, 101} {
		m.running(t, fmt.Sprintf("p%d", n))
	}
	srvConform(t, &tlsHarness{harness: m}, "p202", "p101")
	want := map[int]optMedia{202: optProgram(t, 202), 101: optProgram(t, 101)}
	require.Equal(t, 640, want[202].width, "h264_640_tone.ts's width")
	require.Equal(t, 1, want[202].channels, "h264_640_tone.ts's channels")
	for _, n := range []int{202, 101} {
		got := optOf(srvFrames(taps[n]))
		assert.Equal(t, want[n].width, got.width, "p%d: the video's width", n)
		assert.Equal(t, want[n].channels, got.channels, "p%d: the audio's channels", n)
		t.Logf("p%d: %d wide, %d channels; %d video and %d audio frames so far", n, got.width, got.channels, len(got.video), len(got.audio))
	}
	for i, ch := range feeds {
		select {
		case r := <-ch:
			assert.False(t, r.killed, "ffmpeg %d ran into its deadline", i)
			assert.NoError(t, r.err, "ffmpeg %d: %s", i, e2eShow(r.stderr))
			t.Logf("ffmpeg %d ran %v", i, r.took.Round(time.Millisecond))
		case <-time.After(optPeer + 15*time.Second):
			require.Fail(t, "ffmpeg did not exit", "feed %d", i)
		}
	}
}

// optReq is one request the header origin answered.
type optReq struct {
	path string
	anon bool // the query marks the stream that sends no header
	sent int  // which value came: 0 none, 1 optSecret1, 2 optSecret2, -1 another
	ok   bool // forwarded; refused with 401 otherwise
	at   time.Time
}

// optOrigin is the Peers section's header origin: a reverse proxy in front
// of the server's media listener that answers 401 unless the request
// carries the Authorization value it requires, removes the header before it
// forwards, and records every request.
type optOrigin struct {
	srv  *httptest.Server
	want atomic.Int32 // the value it requires: 1 or 2
	mu   sync.Mutex
	reqs []optReq
}

// optSent says which value an Authorization header holds.
func optSent(v string) int {
	switch v {
	case "":
		return 0
	case optSecret1:
		return 1
	case optSecret2:
		return 2
	default:
		return -1
	}
}

// newOrigin starts an origin in front of backend (host:port), on
// 127.0.0.1:0, closed at the end of the test.
func newOrigin(t *testing.T, backend string) *optOrigin {
	t.Helper()
	target := &url.URL{Scheme: "http", Host: backend}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Header.Del("Authorization")
		},
		FlushInterval: -1, // HTTP-TS is one endless body
		ErrorLog:      log.New(io.Discard, "", 0),
	}
	o := &optOrigin{}
	o.want.Store(1)
	o.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent := optSent(r.Header.Get("Authorization"))
		ok := sent == int(o.want.Load())
		o.mu.Lock()
		o.reqs = append(o.reqs, optReq{path: r.URL.Path, anon: r.URL.Query().Has("anon"), sent: sent, ok: ok, at: time.Now()})
		o.mu.Unlock()
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		// The HTTP-TS pulls hold their requests open.
		o.srv.CloseClientConnections()
		o.srv.Close()
	})
	return o
}

// requests are the requests answered since, of the streams that send the
// header (anon false) or of the one that does not.
func (o *optOrigin) requests(since time.Time, anon bool) []optReq {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []optReq
	for _, r := range o.reqs {
		if r.anon == anon && !r.at.Before(since) {
			out = append(out, r)
		}
	}
	return out
}

// served waits until the origin has forwarded, since, a request with value
// sent for a path that ends in suffix.
func (o *optOrigin) served(t *testing.T, since time.Time, sent int, suffix string) {
	t.Helper()
	pollUntil(t, serverWait, func() bool {
		return slices.ContainsFunc(o.requests(since, false), func(r optReq) bool {
			return r.ok && r.sent == sent && strings.HasSuffix(r.path, suffix)
		})
	}, "the origin forwards a request for *%s with value %d", suffix, sent)
}

// optHeaders is the server of the header scenarios: a debug-level server
// with stream src (HLS and HTTP-TS on), the origin in front of its media
// listener, and the streams hls and ts, which pull src's HLS-TS playlist
// and its HTTP-TS through the origin with optSecret1, and nohdr, which
// pulls the playlist without the header. src reads an fxClip, whose first
// pass outlasts the scenario: the looping fixture's 6 s epochs reach the pulls as
// discontinuities, each of which can close a very short segment that
// slides their HLS window faster than a reader fetches it, and a segment
// out of the window is a 404 at once (internal/output/live/http.go).
type optHeaders struct {
	m             *harness
	o             *optOrigin
	hlsURL, tsURL string
	start         time.Time
}

// hlsPath and tsPath end the paths src's outputs are served at.
const (
	hlsPath = "/hls/index.m3u8"
	tsPath  = "/stream.ts"
)

// optPull is a stream that pulls u with headers and serves HLS.
func optPull(name, u string, headers map[string]string) spec.Stream {
	return spec.Stream{Name: name, Inputs: []spec.Input{{URL: u, Headers: headers}}, Outputs: &spec.Outputs{HLS: true}}
}

// headerServer starts the server of the header scenarios and its origin.
func headerServer(t *testing.T) *optHeaders {
	t.Helper()
	clip := fxClip(t, testpeer.Require(t, "ffmpeg"))
	m := debugServer(t)
	putCreated(t, m, spec.Stream{Name: "src", Inputs: []spec.Input{{URL: clip}}, Outputs: &spec.Outputs{HLS: true, HTTPTS: true}})
	m.listed(t, "src", 2)
	o := newOrigin(t, m.addrs.HTTP)
	h := &optHeaders{
		m: m, o: o, start: time.Now(),
		hlsURL: o.srv.URL + "/live/src" + hlsPath,
		tsURL:  o.srv.URL + "/live/src" + tsPath,
	}
	require.Equal(t, m.url(stream.OutHLS, "src"), "http://"+m.addrs.HTTP+"/live/src"+hlsPath, "the HLS path")
	require.Equal(t, m.url(stream.OutHTTPTS, "src"), "http://"+m.addrs.HTTP+"/live/src"+tsPath, "the HTTP-TS path")
	auth := map[string]string{"Authorization": optSecret1}
	putCreated(t, m, optPull("hls", h.hlsURL, auth))
	putCreated(t, m, optPull("ts", h.tsURL, auth))
	putCreated(t, m, optPull("nohdr", h.hlsURL+"?anon=1", nil))
	return h
}

// TestInputOptionsHeaders: a debug-level server with stream "src" (a file, HLS and
// HTTP-TS on; an fxClip, see optHeaders). The header origin of the
// Peers section fronts it; the proxy removes Authorization before it
// forwards, so the server's own outputs never see it. Stream "hls" pulls <origin>/live/src/hls/index.m3u8 (the
// path m.url gives) and "ts" the HTTP-TS route, each with headers
// {Authorization: "Bearer M5D-SECRET-1"}; a third pulls without the header.
//   - "hls" and "ts" become live and conform passes; the origin saw the
//     header on every request, playlists and segments;
//   - the third stays down with "status 401 Unauthorized" in last_error.
func TestInputOptionsHeaders(t *testing.T) {
	t.Parallel()
	start := time.Now()
	defer testBudget(t, start, 60*time.Second)
	h := headerServer(t)
	m, o := h.m, h.o
	m.running(t, "hls")
	m.running(t, "ts")
	srvConform(t, &tlsHarness{harness: m}, "hls", "ts")
	o.served(t, h.start, 1, hlsPath)
	o.served(t, h.start, 1, ".ts") // a segment, or the HTTP-TS route
	reqs := o.requests(h.start, false)
	var playlists, segments, streams int
	for _, r := range reqs {
		assert.True(t, r.ok && r.sent == 1, "the request for %s came with the header", r.path)
		switch {
		case strings.HasSuffix(r.path, hlsPath):
			playlists++
		case r.path == "/live/src"+tsPath:
			streams++
		default:
			segments++
		}
	}
	assert.Positive(t, playlists, "playlist requests")
	assert.Positive(t, segments, "segment requests")
	assert.Positive(t, streams, "HTTP-TS requests")
	t.Logf("the origin forwarded %d playlist, %d segment and %d HTTP-TS requests, each with the header", playlists, segments, streams)

	var st stream.Status
	pollUntil(t, serverWait, func() bool {
		st = m.status(t, "nohdr")
		return strings.Contains(st.LastError, "status 401 Unauthorized")
	}, "nohdr's last error: %+v", &st)
	for range 3 {
		st = m.status(t, "nohdr")
		assert.NotEqual(t, "running", st.State, "nohdr stays down")
		assert.Equal(t, -1, st.ActiveInput, "nohdr has no active input")
		time.Sleep(time.Second)
	}
	anon := o.requests(h.start, true)
	assert.NotEmpty(t, anon, "nohdr's requests")
	for _, r := range anon {
		assert.False(t, r.ok, "nohdr's request was refused")
		assert.Zero(t, r.sent, "nohdr sent no header")
	}
	t.Logf("nohdr: %s, after %d refused requests", st.LastError, len(anon))
}

// optGet is GET /api/v1/streams/<name> as who, decoded, with its ETag.
func optGet(t *testing.T, who *harness, name string) (sp spec.Stream, body []byte, etag string) {
	t.Helper()
	r := who.do(t, http.MethodGet, "/api/v1/streams/"+name, nil)
	require.Equal(t, http.StatusOK, r.code, "GET %s as %s: %s", name, who.user, optScrub(string(r.body)))
	require.NoError(t, json.Unmarshal(r.body, &sp))
	return sp, r.body, r.header.Get("ETag")
}

// optMasked reports whether headers is {"Authorization": "xxxxx"}.
func optMasked(headers map[string]string) bool {
	return len(headers) == 1 && headers["Authorization"] == "xxxxx"
}

// optWindow is the segment URIs the HLS-TS playlist of a stream lists (its
// first variant's, for a master).
func optWindow(t *testing.T, m *harness, name string) []string {
	t.Helper()
	body := m.mediaGet(t, m.url(stream.OutHLS, name)).body
	if bytes.Contains(body, []byte("#EXT-X-STREAM-INF")) {
		body = m.mediaGet(t, m.live(name)+"hls/"+firstURI(body)).body
	}
	var uris []string
	for line := range strings.SplitSeq(string(body), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			uris = append(uris, line)
		}
	}
	return uris
}

// freshWindow waits until the stream's HLS-TS playlist lists at least
// two segments, none of them in old (the window before an edit): a reader
// started then reads what the edited stream wrote, and not a window the
// edit may have replaced under it.
func freshWindow(t *testing.T, m *harness, name string, old []string) {
	t.Helper()
	var now []string
	pollUntil(t, serverWait, func() bool {
		now = optWindow(t, m, name)
		fresh := 0
		for _, u := range now {
			if !slices.Contains(old, u) {
				fresh++
			}
		}
		return fresh >= 2 && fresh == len(now)
	}, "%s's playlist lists two segments written after the edit; before %v, now %v", name, old, &now)
}

// afterName replaces the first old after the line "- name: <name>" of a
// config text, which must hold both.
func afterName(t *testing.T, text, name, old, repl string) string {
	t.Helper()
	at := strings.Index(text, "- name: "+name+"\n")
	require.GreaterOrEqual(t, at, 0, "the entry of %s", name)
	i := strings.Index(text[at:], old)
	require.GreaterOrEqual(t, i, 0, "the entry of %s holds the text", name)
	i += at
	return text[:i] + repl + text[i+len(old):]
}

// optWriteOnly is TestInputOptionsWriteOnly's steps, on h.
func optWriteOnly(t *testing.T, h *optHeaders) {
	t.Helper()
	m, o := h.m, h.o
	eye := m.as(viewerUser, viewerPW)
	m.running(t, "hls")
	m.running(t, "ts")

	// What both roles are shown.
	for _, who := range []*harness{eye, m} {
		shown, body, _ := optGet(t, who, "hls")
		optClean(t, "GET hls as "+who.user, string(body))
		require.Len(t, shown.Inputs, 1)
		assert.True(t, optMasked(shown.Inputs[0].Headers), "GET hls as %s shows the header masked: %s", who.user, optScrub(string(body)))
	}

	// The body written back changes nothing, and the pull goes on.
	shown, _, _ := optGet(t, m, "hls")
	before := m.status(t, "hls")
	stored := m.fileText(t)
	putOK(t, m, shown, http.StatusOK, "unchanged")
	at := time.Now()
	assert.True(t, stored == m.fileText(t), "the file is unchanged")
	o.served(t, at, 1, hlsPath)
	after := m.status(t, "hls")
	assert.Equal(t, before.Generation, after.Generation, "hls's generation")
	assert.Equal(t, "running", after.State, "hls's state")

	// An outputs edit keeps the header.
	edited := shown.Clone()
	edited.Outputs.HTTPTS = true
	window := optWindow(t, m, "hls")
	code, applied := optPut(t, m, edited)
	require.Equal(t, http.StatusOK, code, "PUT hls with HTTP-TS on")
	require.Contains(t, []string{"outputs", "live"}, applied, "PUT hls with HTTP-TS on: applied")
	at = time.Now()
	o.served(t, at, 1, hlsPath)
	o.served(t, at, 1, ".ts")
	freshWindow(t, m, "hls", window)
	srvConform(t, &tlsHarness{harness: m}, "hls")
	for _, r := range o.requests(at, false) {
		assert.True(t, r.ok, "after the outputs edit, the request for %s was forwarded", r.path)
	}
	fileHolds(t, m.fileText(t), optSecret1)

	// The mask with another path is refused, and nothing is stored.
	moved := edited
	moved.Inputs = []spec.Input{{URL: h.tsURL, Headers: edited.Inputs[0].Headers}}
	stored = m.fileText(t)
	r := m.putStream(t, moved)
	assert.Equal(t, http.StatusUnprocessableEntity, r.code, "the mask with another path: %s", optScrub(string(r.body)))
	optClean(t, "the 422", string(r.body))
	ecode, errs := srvError(t, r)
	assert.Equal(t, "invalid_config", ecode)
	assert.True(t, slices.ContainsFunc(errs, func(e string) bool {
		return strings.Contains(e, `inputs[0].headers["Authorization"]`) && strings.Contains(e, maskText)
	}), "the 422 names the header: %s", optScrub(fmt.Sprintf("%q", errs)))
	assert.True(t, stored == m.fileText(t), "nothing was stored")

	// A new value, which the origin now requires.
	renewed := edited
	renewed.Inputs = []spec.Input{{URL: h.hlsURL, Headers: map[string]string{"Authorization": optSecret2}}}
	window = optWindow(t, m, "hls")
	o.want.Store(2)
	putOK(t, m, renewed, http.StatusOK, "live")
	at = time.Now()
	o.served(t, at, 2, hlsPath)
	o.served(t, at, 2, ".ts")
	freshWindow(t, m, "hls", window)
	srvConform(t, &tlsHarness{harness: m}, "hls")
	file := m.fileText(t)
	fileHolds(t, file, optSecret2, optSecret1)

	// The config editor: the mask written back keeps the value, and the mask
	// with the entry's URL edited is refused.
	text, etag := m.configText(t)
	optClean(t, "GET /api/v1/config", text)
	assert.Contains(t, text, "xxxxx", "GET /api/v1/config shows the mask")
	rc := m.putConfigRaw(t, text, etag)
	require.Equal(t, http.StatusOK, rc.code, "the config written back: %s", optScrub(string(rc.body)))
	var res api.ApplyResult
	require.NoError(t, json.Unmarshal(rc.body, &res))
	for _, oc := range res.Streams {
		assert.Equal(t, "unchanged", oc.Applied, "the config written back: %s", oc.Name)
	}
	assert.True(t, file == m.fileText(t), "the config written back leaves the file as it was")
	fileHolds(t, m.fileText(t), optSecret2)
	text, etag = m.configText(t)
	edit := afterName(t, text, "hls", h.hlsURL, h.tsURL)
	rc = m.putConfigRaw(t, edit, etag)
	assert.Equal(t, http.StatusUnprocessableEntity, rc.code, "the config with hls's url edited and the mask kept: %s", optScrub(string(rc.body)))
	optClean(t, "the config's 422", string(rc.body))
	assert.Contains(t, string(rc.body), maskText, "the config's 422 says why")
	assert.True(t, file == m.fileText(t), "nothing was stored")
}

// TestInputOptionsWriteOnly: on the server of TestInputOptionsHeaders' shape.
//   - GET /api/v1/streams/hls as viewer and as editor shows headers
//     {"Authorization": "xxxxx"};
//   - PUT of that body changes nothing ("unchanged") and the pull goes on;
//     PUT with outputs changed keeps the header (the origin still sees it
//     after the edit);
//   - PUT with the mask and the url's path changed is 422 naming
//     inputs[0].headers["Authorization"], and nothing is stored;
//   - PUT with a new value "Bearer M5D-SECRET-2", after the origin is told
//     to require it, is "live" and plays;
//   - GET /api/v1/config shows the mask; the text written back unchanged is
//     accepted and the file still holds the real value; the text with the
//     entry's url edited and the mask kept is 422.
func TestInputOptionsWriteOnly(t *testing.T) {
	t.Parallel()
	start := time.Now()
	defer testBudget(t, start, 90*time.Second)
	optWriteOnly(t, headerServer(t))
}

// TestInputOptionsNoHeaderLeak: after TestInputOptionsWriteOnly's steps, and with one more
// stream whose header is wrong (401 forever) and one commented-out input
// with a headers block in the file (hand edit, then reload): neither
// secret, nor "Bearer M5D", is in the log, in /metrics, in any GET of
// /api/v1/streams, /api/v1/streams/<name>, any status, or /api/v1/config.
// The config file holds them, and only it.
func TestInputOptionsNoHeaderLeak(t *testing.T) {
	t.Parallel()
	start := time.Now()
	defer testBudget(t, start, 120*time.Second)
	h := headerServer(t)
	m := h.m
	optWriteOnly(t, h)

	putCreated(t, m, optPull("wrong", h.hlsURL, map[string]string{"Authorization": optWrong}))
	var st stream.Status
	pollUntil(t, serverWait, func() bool {
		st = m.status(t, "wrong")
		return strings.Contains(st.LastError, "status 401 Unauthorized")
	}, "wrong's last error: %+v", &st)

	file := m.fileText(t)
	require.True(t, strings.HasSuffix(file, "\n"))
	entry := "  # spare: a hand edit, with an input commented out.\n" +
		"  - name: spare\n" +
		"    inputs:\n" +
		"      - url: \"" + fixtureSource(t) + "\"\n" +
		"      # - url: \"" + h.hlsURL + "\"\n" +
		"      #   headers:\n" +
		"      #     Authorization: \"" + optCommented + "\"\n" +
		"    outputs: {httpts: true}\n"
	m.handEdit(t, func(s string) string { return s + entry })
	res := m.reload(t)
	assert.Contains(t, res.Streams, stream.Outcome{Name: "spare", Applied: "created"})
	m.running(t, "spare")

	names := []string{"src", "hls", "ts", "nohdr", "wrong", "spare"}
	eye := m.as(viewerUser, viewerPW)
	for _, who := range []*harness{eye, m} {
		for _, rt := range api.Routes() {
			// The live feed never ends, so a read of it would wait out the
			// client's timeout; internal/server's TestServerEventsFeed
			// checks its frames for secrets instead (P-2).
			if rt.Method != http.MethodGet || rt.Path == "/api/v1/events" {
				continue
			}
			var paths []string
			switch {
			case strings.Contains(rt.Path, "/streams/{name}"):
				for _, name := range names {
					paths = append(paths, strings.ReplaceAll(rt.Path, "{name}", name))
				}
			case strings.Contains(rt.Path, "{name}"):
				paths = append(paths, strings.ReplaceAll(rt.Path, "{name}", "none.png"))
			case strings.HasSuffix(rt.Path, "/profile"), strings.HasSuffix(rt.Path, "/trace"):
				paths = append(paths, rt.Path+"?seconds=1")
			default:
				paths = append(paths, rt.Path)
			}
			for _, path := range paths {
				r := who.do(t, http.MethodGet, path, nil)
				if !strings.HasPrefix(path, "/debug/pprof/") {
					assert.Less(t, r.code, 500, "GET %s as %s: %s", path, who.user, optScrub(string(r.body)))
				}
				optClean(t, "GET "+path+" as "+who.user, string(r.body))
			}
		}
	}
	_, body := m.get(t, "/metrics")
	optClean(t, "/metrics", string(body))
	text, _ := m.configText(t)
	optClean(t, "GET /api/v1/config", text)
	assert.Contains(t, text, "Authorization: xxxxx", "the commented-out header is shown masked")
	logs := m.logs.String()
	require.NotEmpty(t, logs)
	optClean(t, "the log", logs)
	assert.Contains(t, logs, "401", "the log holds the refusals the scan looked at")
	fileHolds(t, m.fileText(t), optSecret1, optSecret2, optWrong, optCommented)
}

// optHang is a TCP listener that accepts and never answers; the
// connections are held until the test ends.
func optHang(t *testing.T) string {
	t.Helper()
	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var (
		mu    sync.Mutex
		conns []net.Conn
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	return ln.Addr().String()
}

// TestInputOptionsTimeout: a TCP listener that accepts and never answers. Stream
// "slow" has inputs [http://<it>/x.ts with timeout_sec: 1, a file]; "dflt"
// the same without timeout_sec. Both go live on the file at once: the
// supervisor always passes a layout, so every input opens together and the
// first to deliver is active. Within 3 s "slow" has "input 0: " and "start
// timeout (1s)" in last_error; at that moment "dflt" has no input-0 error,
// and it has one with "(10s)" by 12 s. A live edit of "slow" to
// timeout_sec: 2 is applied "live", its file input keeps its session (no
// epoch change), and input 0's next failure says "(2s)".
//
// slow's file is an fxClip, whose first pass outlasts the scenario, so
// that its hub has one epoch; dflt's is the looping fixture.
func TestInputOptionsTimeout(t *testing.T) {
	t.Parallel()
	start := time.Now()
	defer testBudget(t, start, 60*time.Second)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	clip := fxClip(t, ffmpeg)
	m := serverWithStreams(t, "")
	hang := "http://" + optHang(t) + "/x.ts"
	slow := spec.Stream{
		Name:    "slow",
		Inputs:  []spec.Input{{URL: hang, TimeoutSec: 1}, {URL: clip}},
		Outputs: &spec.Outputs{HTTPTS: true},
	}
	dflt := spec.Stream{
		Name:    "dflt",
		Inputs:  []spec.Input{{URL: hang}, {URL: fixtureSource(t)}},
		Outputs: &spec.Outputs{HTTPTS: true},
	}
	created := time.Now()
	putCreated(t, m, slow)
	putCreated(t, m, dflt)
	tap := m.tap(t, "slow")
	for _, name := range []string{"slow", "dflt"} {
		var st stream.Status
		pollUntil(t, serverWait, func() bool {
			st = m.status(t, name)
			return st.State == "running" && st.ActiveInput == 1
		}, "%s live on its file: %+v", name, &st)
	}

	const input0 = "input 0: "
	var st stream.Status
	pollUntil(t, time.Until(created.Add(3*time.Second)), func() bool {
		st = m.status(t, "slow")
		return strings.Contains(st.LastError, input0) && strings.Contains(st.LastError, "start timeout (1s)")
	}, "slow's input 0 times out at 1 s: %+v", &st)
	failedAt := time.Since(created)
	d := m.status(t, "dflt")
	assert.NotContains(t, d.LastError, input0, "dflt's last error when slow's input 0 has failed")
	t.Logf("slow: %q after %v; dflt then: %q", st.LastError, failedAt.Round(time.Millisecond), d.LastError)
	// The HTTP reader's own response-header budget is 10 s too (R-D12: the
	// larger of its default and timeout_sec), and it runs from the request,
	// a moment after the attempt's start: whichever 10 s timer fires first,
	// the start limit is what ran out, and the pipeline says so.
	pollUntil(t, time.Until(created.Add(12*time.Second)), func() bool {
		d = m.status(t, "dflt")
		return strings.Contains(d.LastError, input0) && strings.Contains(d.LastError, "start timeout (10s)")
	}, "dflt's input 0 times out at 10 s: %+v", &d)
	assert.NotContains(t, d.LastError, "timeout awaiting response headers", "the pipeline's text, never net/http's")
	require.NotNil(t, d.LastErrorAt)
	assert.GreaterOrEqual(t, d.LastErrorAt.Sub(created), 10*time.Second-100*time.Millisecond, "dflt's input 0 failed after 10 s")
	t.Logf("dflt: %q after %v", d.LastError, d.LastErrorAt.Sub(created).Round(time.Millisecond))

	epochs := len(srvEpochs(tap))
	require.Equal(t, 1, epochs, "slow's hub: epochs before the edit")
	before := m.status(t, "slow")
	slow.Inputs[0].TimeoutSec = 2
	putApplied(t, m, slow, "live")
	pollUntil(t, serverWait, func() bool {
		st = m.status(t, "slow")
		return strings.Contains(st.LastError, input0) && strings.Contains(st.LastError, "start timeout (2s)")
	}, "slow's input 0 times out at 2 s after the edit: %+v", &st)
	t.Logf("slow after the edit: %q", st.LastError)
	epochsStay(t, tap, 1, time.Second, "slow after the edit")
	after := m.status(t, "slow")
	assert.Equal(t, 1, after.ActiveInput, "slow's active input")
	assert.Equal(t, before.Generation, after.Generation, "slow's generation")
	assert.Equal(t, before.Switches, after.Switches, "slow's input switches")
}

// TestInputOptionsFrozen: a stream with a bare input, and the same stream written
// with program: 0, pids: [], headers: {} and timeout_sec: 0: the second PUT
// is "unchanged", the ETag is the same, and GET shows no new key.
func TestInputOptionsFrozen(t *testing.T) {
	t.Parallel()
	m := serverWithStreams(t, "")
	bare := spec.Stream{Name: "frozen", Inputs: []spec.Input{{URL: fixtureSource(t)}}, Outputs: &spec.Outputs{HTTPTS: true}}
	putCreated(t, m, bare)
	_, body, etag := optGet(t, m, "frozen")
	require.NotEmpty(t, etag)
	file := m.fileText(t)

	raw, err := json.Marshal(bare)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	inputs, ok := doc["inputs"].([]any)
	require.True(t, ok)
	in, ok := inputs[0].(map[string]any)
	require.True(t, ok)
	in["program"], in["pids"], in["headers"], in["timeout_sec"] = 0, []int{}, map[string]string{}, 0
	full, err := json.Marshal(doc)
	require.NoError(t, err)
	require.Contains(t, string(full), `"pids":[]`)
	require.Contains(t, string(full), `"headers":{}`)
	r := m.do(t, http.MethodPut, "/api/v1/streams/frozen", full, "Content-Type", "application/json")
	require.Equal(t, http.StatusOK, r.code, "%s", e2eShow(r.body))
	var put struct {
		Applied string `json:"applied"`
	}
	require.NoError(t, json.Unmarshal(r.body, &put))
	assert.Equal(t, "unchanged", put.Applied)

	_, again, etag2 := optGet(t, m, "frozen")
	assert.Equal(t, etag, etag2, "the ETag")
	assert.JSONEq(t, string(body), string(again), "GET")
	for _, key := range []string{"program", "pids", "headers", "timeout_sec"} {
		assert.NotContains(t, string(again), `"`+key+`"`, "GET")
		assert.NotContains(t, m.fileText(t), key+":", "the file")
	}
	assert.Equal(t, file, m.fileText(t), "the file")
}
