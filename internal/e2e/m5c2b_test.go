package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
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

	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/pkg/rtsp"
	"github.com/ntt0601zcoder/open-streamer/pkg/srtp"
	"github.com/ntt0601zcoder/open-streamer/pkg/tlstest"
)

// The M5c2b scenarios prove the milestone's exit criterion (R-P1) over the
// whole server (M5c1's harness) with server.rtsp.srtp on: ffmpeg 6.1 and 8
// play rtsps:// with SRTP, which is always interleaved (Task 0, P6); our own
// server pulls it over rtsps:// interleaved and over UDP, the one proof of
// SRTP over UDP; with srtp off an rtsps:// pull over UDP fails closed; and
// no key reaches a log, a metric, a status or an API answer.

const (
	// m5c2bPeer is the deadline of every ffmpeg and ffprobe run: with a key
	// it cannot use, ffmpeg waits past -t for ever (Task 0, P7). The process
	// group is killed at it.
	m5c2bPeer = 30 * time.Second
	// m5c2bSpan is the media, in seconds, an ffmpeg player decodes, and
	// m5c2bFrames the least number of video frames it must write (the
	// fixture is 25 fps: 125 in 5 s).
	m5c2bSpan   = 5
	m5c2bFrames = 100
	// m5c2bKey is the stream key of TestM5c2bFFmpeg's RTMP publish path.
	m5c2bKey = "srtpkey-0123456789"
	// m5c2bQuick is the deadline of an ffmpeg run that only reads its help
	// or copies a file.
	m5c2bQuick = 15 * time.Second
	// m5c2bTLSBytes is the most the server may send over TLS to a client
	// whose session is over UDP: RTSP answers only, where the media of the
	// same time is several hundred KB.
	m5c2bTLSBytes = 64 << 10
	// m5c2bHostile is how many datagrams of random bytes, and how many plain
	// receiver reports, TestM5c2bNoKeysLeak sends to the RTCP port.
	m5c2bHostile = 20
	// m5c2bClients is how many RTSP players TestM5c2bFFmpeg runs at once:
	// the server lets one address hold 4 connections that are not yet
	// playing (pkg/rtsp's MaxPendingPerIP), and every player is on
	// 127.0.0.1. One is spare.
	m5c2bClients = 3
)

// m5c2bSRTPLine is the rtsp line of the scenarios' servers with SRTP on:
// both listeners, SRTP for the TLS one and the one UDP pair (R-P6).
const m5c2bSRTPLine = "  rtsp: {listen: \"127.0.0.1:0\", tls_listen: \"127.0.0.1:0\", srtp: true, udp: true}\n"

// m5c2bServer is m5c1Server with srtp and udp on the RTSP listeners, and
// logging at debug level when debug is set: a leak scan must read every
// line the server can write.
func m5c2bServer(t *testing.T, debug bool) *m5c1 {
	t.Helper()
	return m5c1ServerEdit(t, "", func(text string) string {
		text = m5aOnce(t, text, "  rtsp: {listen: \"127.0.0.1:0\", tls_listen: \"127.0.0.1:0\"}\n", m5c2bSRTPLine)
		if debug {
			text = m5aOnce(t, text, "log: {level: info,", "log: {level: debug,")
		}
		return text
	})
}

// m5c2bRun is one ffmpeg or ffprobe run that has ended.
type m5c2bRun struct {
	stdout, stderr string
	err            error
	killed         bool // the deadline ended it
	took           time.Duration
}

// m5c2bExec runs bin with args through testpeer's process group, killed
// whole at m5c2bPeer or at the end of the test.
func m5c2bExec(t *testing.T, bin string, args ...string) m5c2bRun {
	t.Helper()
	return m5c2bExecFor(t, m5c2bPeer, bin, args...)
}

// m5c2bExecFor is m5c2bExec with the deadline d.
func m5c2bExecFor(t *testing.T, d time.Duration, bin string, args ...string) m5c2bRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	cmd := testpeer.Host(bin).Command(ctx, t, testpeer.Run{}, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	start := time.Now()
	err := cmd.Run()
	return m5c2bRun{out.String(), errb.String(), err, ctx.Err() != nil, time.Since(start)}
}

// m5c2bProbe runs ffprobe with args on u and returns its streams as
// type:codec; an error carries args and what ffprobe printed, both as
// e2eShow prints them.
func m5c2bProbe(t *testing.T, ffprobe string, args []string, u string) ([]string, error) {
	t.Helper()
	argv := slices.Concat([]string{"-v", "error"}, args, []string{"-show_entries", "stream=codec_type,codec_name", "-of", "json", u})
	r := m5c2bExec(t, ffprobe, argv...)
	if r.killed {
		return nil, fmt.Errorf("ffprobe %s: killed at its %v deadline: %s", e2eShow(args), m5c2bPeer, strings.TrimSpace(e2eShow(r.stderr)))
	}
	if r.err != nil {
		return nil, fmt.Errorf("ffprobe %s: %w: %s", e2eShow(args), e2ePathless(r.err), strings.TrimSpace(e2eShow(r.stderr)))
	}
	var v struct {
		Streams []struct {
			Type  string `json:"codec_type"`
			Codec string `json:"codec_name"`
		} `json:"streams"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &v); err != nil {
		return nil, fmt.Errorf("ffprobe: %w", err)
	}
	s := make([]string, 0, len(v.Streams))
	for _, st := range v.Streams {
		s = append(s, st.Type+":"+st.Codec)
	}
	return s, nil
}

// m5c2bDecode runs ffmpeg -xerror on u, with the input options args, for
// m5c2bSpan seconds of media to the null muxer.
func m5c2bDecode(t *testing.T, ffmpeg string, args []string, u string) m5c2bRun {
	t.Helper()
	argv := slices.Concat([]string{"-hide_banner", "-nostdin", "-v", "error", "-xerror", "-progress", "pipe:1", "-nostats"},
		args, []string{"-i", u, "-t", strconv.Itoa(m5c2bSpan), "-f", "null", "-"})
	return m5c2bExec(t, ffmpeg, argv...)
}

// m5c2bDecoded requires a run of m5c2bDecode that decoded: not killed,
// exit 0, nothing logged at error level, and at least m5c2bFrames video
// frames written.
func m5c2bDecoded(t *testing.T, what string, r m5c2bRun) {
	t.Helper()
	require.False(t, r.killed, "%s: ffmpeg was killed at its %v deadline: %s", what, m5c2bPeer, e2eShow(r.stderr))
	require.NoError(t, r.err, "%s: ffmpeg: %s", what, e2eShow(r.stderr))
	assert.Empty(t, r.stderr, "%s: ffmpeg reported errors", what)
	frames, ok := m5c2aProgress(r.stdout, "frame")
	require.True(t, ok, "%s: progress %q", what, e2eShow(r.stdout))
	assert.GreaterOrEqual(t, frames, int64(m5c2bFrames), "%s: video frames decoded in %d s", what, m5c2bSpan)
	t.Logf("%-34s %d frames in %v", what, frames, r.took.Round(time.Millisecond))
}

// m5c2bVerify is the ffmpeg arguments that verify an rtsps:// server
// against the CA, or none when bin's RTSP demuxer cannot (ffmpeg 6.1). It
// asks bin's help, as m5c1RTSPVerifies does, within m5c2bQuick.
func m5c2bVerify(t *testing.T, m *m5c1, bin string) []string {
	t.Helper()
	r := m5c2bExecFor(t, m5c2bQuick, bin, "-hide_banner", "-h", "demuxer=rtsp")
	require.False(t, r.killed, "%s -h: killed at its %v deadline", filepath.Base(bin), m5c2bQuick)
	require.NoError(t, r.err, "%s -h: %s", filepath.Base(bin), e2eShow(r.stderr))
	if !strings.Contains(r.stdout, "tls_verify") || !strings.Contains(r.stdout, "ca_file") {
		return nil
	}
	return []string{"-tls_verify", "1", "-ca_file", m.caFile}
}

// m5c2bClip is loopClip's clip of passes copies of the fixture h264_aac.ts,
// made within m5c2bQuick.
func m5c2bClip(t *testing.T, ffmpeg string, passes int) string {
	t.Helper()
	src, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fixtures", "h264_aac.ts"))
	require.NoError(t, err)
	dir := t.TempDir()
	list := strings.Repeat("file '"+src+"'\n", passes)
	listPath := filepath.Join(dir, "list.txt")
	require.NoError(t, os.WriteFile(listPath, []byte(list), 0o600))
	out := filepath.Join(dir, "clip.ts")
	r := m5c2bExecFor(t, m5c2bQuick, ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "concat", "-safe", "0", "-i", listPath, "-c", "copy", "-f", "mpegts", out)
	require.False(t, r.killed, "the clip: ffmpeg killed at its %v deadline", m5c2bQuick)
	require.NoError(t, r.err, "the clip: %s", e2eShow(r.stderr))
	return out
}

// m5c2bPublish starts ffmpeg with args, which publish to the listen input
// of the stream name, in testpeer's process group, killed at limit or at
// the end of the test, and waits until the stream runs with both tracks.
// The publish route is there only once the stream has opened its input, so
// an ffmpeg that was refused is started again, as m5c1Publish does. The
// result is closed when the publisher has ended.
func m5c2bPublish(t *testing.T, m *m5c1, ffmpeg, name string, limit time.Duration, args ...string) <-chan struct{} {
	t.Helper()
	deadline := time.Now().Add(m5aWait)
	argv := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin"}, args...)
	for {
		ctx, cancel := context.WithTimeout(t.Context(), limit)
		cmd := testpeer.Host(ffmpeg).Command(ctx, t, testpeer.Run{}, argv...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		require.NoError(t, cmd.Start())
		done := make(chan struct{})
		var err error
		go func() {
			err = cmd.Wait()
			close(done)
		}()
		t.Cleanup(func() {
			cancel()
			<-done
		})
		for exited := false; !exited; {
			select {
			case <-done:
				exited = true
			case <-time.After(50 * time.Millisecond):
				if st := m.status(t, name); st.State == "running" && len(st.Tracks) == 2 {
					return done
				}
			}
		}
		require.True(t, time.Now().Before(deadline), "ffmpeg did not publish to %s: %v: %s", name, err, e2eShow(stderr.String()))
		time.Sleep(100 * time.Millisecond)
	}
}

// m5c2bConn is one RTSP connection driven by hand: each request is written
// whole and its response read whole.
type m5c2bConn struct {
	conn    net.Conn
	br      *bufio.Reader
	cseq    int
	session string
}

// m5c2bDial connects to addr, over TLS when c is set.
func m5c2bDial(t *testing.T, addr string, c *tls.Config) *m5c2bConn {
	t.Helper()
	var (
		conn net.Conn
		err  error
	)
	if c != nil {
		conn, err = m5c1Dial(t, addr, c)
	} else {
		conn, err = new(net.Dialer).DialContext(t.Context(), "tcp", addr)
	}
	require.NoError(t, err, addr)
	t.Cleanup(func() { _ = conn.Close() })
	return &m5c2bConn{conn: conn, br: bufio.NewReader(conn)}
}

// do sends one request with the header pairs kv, and the session once
// there is one, and reads its response.
func (r *m5c2bConn) do(t *testing.T, method, u string, kv ...string) *rtsp.Response {
	t.Helper()
	r.cseq++
	req := &rtsp.Request{Method: method, URL: u, Header: rtsp.Header{}}
	req.Header.Set("CSeq", strconv.Itoa(r.cseq))
	if r.session != "" {
		req.Header.Set("Session", r.session)
	}
	for i := 0; i+1 < len(kv); i += 2 {
		req.Header.Set(kv[i], kv[i+1])
	}
	require.NoError(t, r.conn.SetDeadline(time.Now().Add(m5aRead)))
	require.NoError(t, req.Write(r.conn), "%s %s", method, u)
	resp, err := rtsp.ReadResponse(r.br, rtsp.Limits{})
	require.NoError(t, err, "%s %s", method, u)
	if s := resp.Header.Get("Session"); s != "" {
		r.session, _, _ = strings.Cut(s, ";")
	}
	return resp
}

// close closes the connection.
func (r *m5c2bConn) close() { _ = r.conn.Close() }

// describe sends DESCRIBE for u until the stream is live, and returns the
// 200 response.
func (r *m5c2bConn) describe(t *testing.T, u string) *rtsp.Response {
	t.Helper()
	var resp *rtsp.Response
	m5aUntil(t, m5aWait, func() bool {
		resp = r.do(t, "DESCRIBE", u, "Accept", "application/sdp")
		return resp.StatusCode == http.StatusOK
	}, "DESCRIBE %s answers 200", u)
	return resp
}

// m5c2bMedia is one media of an SDP: its m= line, its control and its
// a=crypto values.
type m5c2bMedia struct {
	line, control string
	crypto        []string
}

// m5c2bSDP is the media of an SDP, in order.
func m5c2bSDP(body []byte) []m5c2bMedia {
	var out []m5c2bMedia
	for line := range strings.Lines(string(body)) {
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, "m=") {
			out = append(out, m5c2bMedia{line: line})
			continue
		}
		if len(out) == 0 {
			continue
		}
		m := &out[len(out)-1]
		if v, ok := strings.CutPrefix(line, "a=control:"); ok {
			m.control = v
		}
		if v, ok := strings.CutPrefix(line, "a=crypto:"); ok {
			m.crypto = append(m.crypto, v)
		}
	}
	return out
}

// m5c2bTap is a TLS relay in front of an RTSPS listener, as a TLS
// terminator would be: it presents a leaf of the test CA, opens a new TLS
// connection to the listener for each client and copies both ways, byte for
// byte, while it reads the RTSP messages and interleaved frames that pass.
// It is how a scenario sees what transport the server set up for a client
// it does not drive.
type m5c2bTap struct {
	addr string

	mu sync.Mutex
	// setups are the Transport headers of the SETUP requests, and replies
	// those of the responses that carry one.
	setups, replies []string
	// crypto are the a=crypto values of the answers' bodies: the keys the
	// server handed the clients.
	crypto []string
	// frames counts the interleaved frames from the server, and bytes every
	// byte it sent.
	frames, bytes int64
}

// m5c2bRelay starts a tap in front of the RTSPS listener of m.
func m5c2bRelay(t *testing.T, m *m5c1) *m5c2bTap {
	t.Helper()
	l, err := tls.Listen("tcp", "127.0.0.1:0", m.ca.Server(t))
	require.NoError(t, err)
	tap := &m5c2bTap{addr: l.Addr().String()}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return // the listener is closed
			}
			wg.Go(func() { tap.serve(ctx, conn, m.addrs.RTSPS, m.ca.Client()) })
		}
	})
	t.Cleanup(func() {
		cancel()
		_ = l.Close()
		wg.Wait()
	})
	return tap
}

// serve relays one client connection until either side closes or ctx
// ends.
func (tap *m5c2bTap) serve(ctx context.Context, client net.Conn, backend string, c *tls.Config) {
	defer func() { _ = client.Close() }()
	dctx, cancel := context.WithTimeout(ctx, m5aRead)
	defer cancel()
	server, err := (&tls.Dialer{Config: c}).DialContext(dctx, "tcp", backend)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = client.Close(); _ = server.Close() })
	defer stop()
	var wg sync.WaitGroup
	wg.Go(func() { tap.watch(server, client, true) })
	wg.Go(func() { tap.watch(client, &m5c2bCounter{r: server, n: &tap.bytes}, false) })
	wg.Wait()
}

// watch copies src to dst through a reader of the RTSP stream: requests
// when fromClient is set, else responses. What it cannot parse is still
// copied. The end of the copy closes both sides.
func (tap *m5c2bTap) watch(dst io.WriteCloser, src io.Reader, fromClient bool) {
	defer func() { _ = dst.Close() }()
	br := bufio.NewReader(io.TeeReader(src, dst))
	defer func() { _, _ = io.Copy(io.Discard, br) }()
	for {
		b, err := br.Peek(1)
		if err != nil {
			return
		}
		if b[0] == '$' {
			var hdr [4]byte
			if _, err := io.ReadFull(br, hdr[:]); err != nil {
				return
			}
			if _, err := io.CopyN(io.Discard, br, int64(binary.BigEndian.Uint16(hdr[2:]))); err != nil {
				return
			}
			if !fromClient {
				atomic.AddInt64(&tap.frames, 1)
			}
			continue
		}
		var (
			h      rtsp.Header
			method string
			crypto []string
		)
		if fromClient {
			req, err := rtsp.ReadRequest(br, rtsp.Limits{})
			if err != nil {
				return
			}
			h, method = req.Header, req.Method
		} else {
			resp, err := rtsp.ReadResponse(br, rtsp.Limits{})
			if err != nil {
				return
			}
			h = resp.Header
			for _, md := range m5c2bSDP(resp.Body) {
				crypto = append(crypto, md.crypto...)
			}
		}
		tr := h.Get("Transport")
		tap.mu.Lock()
		tap.crypto = append(tap.crypto, crypto...)
		switch {
		case method == "SETUP":
			tap.setups = append(tap.setups, tr)
		case !fromClient && tr != "":
			tap.replies = append(tap.replies, tr)
		}
		tap.mu.Unlock()
	}
}

// seen is the SETUP requests' and replies' Transport headers so far, and
// the interleaved frames and bytes the server sent.
func (tap *m5c2bTap) seen() (setups, replies []string, frames, n int64) {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	return slices.Clone(tap.setups), slices.Clone(tap.replies), atomic.LoadInt64(&tap.frames), atomic.LoadInt64(&tap.bytes)
}

// keys is the a=crypto values the server has handed out through the tap.
func (tap *m5c2bTap) keys() []string {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	return slices.Clone(tap.crypto)
}

// m5c2bCounter counts the bytes read through it.
type m5c2bCounter struct {
	r io.Reader
	n *int64
}

func (c *m5c2bCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	atomic.AddInt64(c.n, int64(n))
	return n, err //nolint:wrapcheck // a transparent reader
}

// m5c2bSRTCP is the server's SRTCP drops of a reason.
func m5c2bSRTCP(t *testing.T, m *m5c1, reason string) float64 {
	t.Helper()
	return m.metric(t, "openstreamer_output_srtcp_dropped_total", "output", "rtsp", "reason", reason)
}

// TestM5c2bFFmpeg is the exit criterion's ffmpeg half, ffmpeg only (it
// runs in the arm64 job too). A server with rtsp {listen, tls_listen,
// srtp: true, udp: true} and cam, published to it over RTMP. At the same
// time:
//   - ffprobe reads one H.264 and one AAC stream from rtsps:// with
//     -rtsp_transport tcp, with udp and with none, verifying the server
//     where its RTSP demuxer can (ffmpeg 8): all three play interleaved
//     SRTP, since ffmpeg never uses UDP for rtsps:// (P6);
//   - ffmpeg -xerror -t 5 -f null decodes each of the three with exit 0,
//     nothing at error level and at least 100 video frames;
//   - the plain rtsp:// URL of the same stream plays (ffprobe) over tcp and
//     udp, and its DESCRIBE answer holds no "crypto", where the RTSPS
//     listener's holds one a=crypto per media under RTP/SAVP.
//
// Every ffmpeg and ffprobe run has a 30 s deadline and its process group is
// killed at it. Then /metrics: openstreamer_output_srtcp_dropped_total
// {output="rtsp"} is 0 for reason auth and replay, and for plain too: over
// UDP ffmpeg sends a plain receiver report at SETUP (P1), so a plain count
// of 0 also says that no ffmpeg session was set up over UDP. Budget 120 s.
func TestM5c2bFFmpeg(t *testing.T) {
	t.Parallel()
	defer m5c1Budget(t, time.Now(), 120*time.Second)
	ffmpeg := testpeer.Require(t, "ffmpeg", "rtmp", "tls", "tcp")
	ffprobe := testpeer.Require(t, "ffprobe", "tls", "tcp", "udp")
	m := m5c2bServer(t, false)
	pub := "rtmp://" + m.addrs.RTMP + "/pub/" + m5c2bKey
	m.create(t, m5aSpec("cam", pub+"?mode=listen"))
	clip := m5c2bClip(t, ffmpeg, 20)
	published := m5c2bPublish(t, m, ffmpeg, "cam", 2*time.Minute, "-re", "-i", clip, "-c", "copy", "-f", "flv", pub)

	// The two DESCRIBE answers.
	// Each connection is closed once answered: one that does not play holds
	// one of the address's pending connections.
	sc := m5c2bDial(t, m.addrs.RTSPS, m.ca.Client())
	secure := sc.describe(t, m.tlsURL(stream.OutRTSP, "cam"))
	sc.close()
	media := m5c2bSDP(secure.Body)
	require.Len(t, media, 2, "the RTSPS listener's SDP: %d media", len(media))
	for i, md := range media {
		assert.Contains(t, md.line, " RTP/SAVP ", "media %d's m= line", i)
		assert.Len(t, md.crypto, 1, "media %d: one a=crypto", i)
	}
	pc := m5c2bDial(t, m.addrs.RTSP, nil)
	plain := pc.describe(t, m.url(stream.OutRTSP, "cam"))
	pc.close()
	assert.NotContains(t, string(plain.Body), "crypto", "the plain listener's SDP")
	assert.NotContains(t, string(plain.Body), "SAVP", "the plain listener's SDP")
	assert.Len(t, m5c2bSDP(plain.Body), 2, "the plain listener's SDP")

	probeVerify, decodeVerify := m5c2bVerify(t, m, ffprobe), m5c2bVerify(t, m, ffmpeg)
	secureURL, plainURL := m.tlsURL(stream.OutRTSP, "cam"), m.url(stream.OutRTSP, "cam")
	transport := func(tr string) []string {
		if tr == "" {
			return nil
		}
		return []string{"-rtsp_transport", tr}
	}
	type probeRow struct {
		what, u string
		args    []string
		streams []string
		err     error
	}
	type decodeRow struct {
		what string
		args []string
		run  m5c2bRun
	}
	probes := make([]*probeRow, 0, 5)
	decodes := make([]*decodeRow, 0, 3)
	for _, tr := range []string{"tcp", "udp", ""} {
		name := tr
		if name == "" {
			name = "no transport named"
		}
		probes = append(probes, &probeRow{what: "ffprobe rtsps, " + name, u: secureURL, args: slices.Concat(probeVerify, transport(tr))})
		decodes = append(decodes, &decodeRow{what: "ffmpeg rtsps, " + name, args: slices.Concat(decodeVerify, transport(tr))})
	}
	for _, tr := range []string{"tcp", "udp"} {
		probes = append(probes, &probeRow{what: "ffprobe rtsp, " + tr, u: plainURL, args: transport(tr)})
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, m5c2bClients)
	run := func(f func()) {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			f()
		})
	}
	// The decodes first: they take longest.
	for _, r := range decodes {
		run(func() { r.run = m5c2bDecode(t, ffmpeg, r.args, secureURL) })
	}
	for _, r := range probes {
		run(func() { r.streams, r.err = m5c2bProbe(t, ffprobe, r.args, r.u) })
	}
	wg.Wait()
	for _, r := range probes {
		m5c1AV(t, r.what, r.u, r.streams, r.err)
		t.Logf("%-34s %v %v", r.what, e2eShow(r.args), r.streams)
	}
	for _, r := range decodes {
		m5c2bDecoded(t, r.what, r.run)
	}

	for _, reason := range []string{"auth", "replay", "plain"} {
		assert.Zero(t, m5c2bSRTCP(t, m, reason), "openstreamer_output_srtcp_dropped_total{reason=%q}", reason)
	}
	select {
	case <-published:
		require.Fail(t, "the publisher ended")
	default:
	}
	assert.Equal(t, "running", m.status(t, "cam").State)
}

// m5c2bHLS is a stream that pulls input and serves HLS.
func m5c2bHLS(name, input string) spec.Stream {
	return spec.Stream{Name: name, Inputs: []spec.Input{{URL: input}}, Outputs: &spec.Outputs{HLS: true}}
}

// m5c2bConform requires that conform reads 4 s of the HLS-TS playlist of
// each named stream without a violation, the reads at the same time.
func m5c2bConform(t *testing.T, m *m5c1, names ...string) {
	t.Helper()
	chans := make([]<-chan m5aSeg, len(names))
	for i, name := range names {
		m.listed(t, name, 2)
		chans[i] = m.readSegmented(m5aHLSTS, name, 4*time.Second)
	}
	for i, name := range names {
		select {
		case s := <-chans[i]:
			m5aAV(t, "conform of "+name+"'s HLS", s.c, s.err)
			t.Logf("conform of %s's HLS: %s", name, kindCounts(s.c.Frames))
		case <-time.After(runLimit):
			require.Fail(t, "conform did not return", name)
		}
	}
}

// TestM5c2bPull is the exit criterion's pull half, with no peer but our
// own client. The server of TestM5c2bFFmpeg, with cam on the looped
// fixture. viatcp pulls rtsps://<RTSPS>/live/cam?transport=tcp and viaudp
// the same with transport=udp, the end-to-end proof of SRTP over UDP, both
// with the test CA. viaudp pulls through a tap (m5c2bTap), the one way this
// test sees the transport the server set up for a client it does not
// drive: every SETUP (two a session) offers client_port and is answered
// with client_port and server_port, never interleaved, no interleaved frame
// comes back on the TLS connection, and the server sends at most 64 KiB
// over it while conform reads 4 s. direct pulls
// rtsps://<RTSPS>/live/cam?transport=udp itself, with no relay between it
// and the listener. Each of the three becomes live, conform reads the HLS
// of viatcp and viaudp without a violation, /metrics comes to count the
// three RTSP sessions, and openstreamer_stream_input_srtp_dropped_total
// {stream=…} exists (the pull is SRTP) and is 0 for auth and replay for
// all three, as the server's SRTCP drops are for every reason. A
// server with srtp off: offudp, which pulls its rtsps:// URL with
// transport=udp, stays down with "rtsps over udp needs SRTP in the SDP" in
// its last error, also at its next try, and offtcp, with transport=tcp,
// plays, as at M5c1. Budget 90 s.
func TestM5c2bPull(t *testing.T) {
	t.Parallel()
	defer m5c1Budget(t, time.Now(), 90*time.Second)
	src := m5aSource(t)
	cam := spec.Stream{Name: "cam", Inputs: []spec.Input{{URL: src}}, Outputs: &spec.Outputs{RTSP: true}}

	m := m5c2bServer(t, false)
	m.create(t, cam)
	m.running(t, "cam")
	tap := m5c2bRelay(t, m)
	live := time.Now()
	m.create(t, m5c2bHLS("viatcp", m.tlsURL(stream.OutRTSP, "cam")+"?transport=tcp"))
	m.create(t, m5c2bHLS("viaudp", "rtsps://"+tap.addr+"/live/cam?transport=udp"))
	m.create(t, m5c2bHLS("direct", m.tlsURL(stream.OutRTSP, "cam")+"?transport=udp"))
	m.hub(t, "viatcp", live)
	m.hub(t, "viaudp", live)
	m.hub(t, "direct", live)
	m5c2bConform(t, m, "viatcp", "viaudp")

	// Two SETUPs a session: a pull that reconnected once has set up twice.
	setups, replies, frames, n := tap.seen()
	require.GreaterOrEqual(t, len(setups), 2, "viaudp's SETUPs: %q", setups)
	require.Zero(t, len(setups)%2, "viaudp's SETUPs come two to a session: %q", setups)
	require.GreaterOrEqual(t, len(replies), 2, "the replies to viaudp's SETUPs: %q", replies)
	for i, tr := range setups {
		assert.True(t, strings.HasPrefix(tr, "RTP/SAVP;unicast;client_port="), "SETUP %d offered %q", i, tr)
	}
	for i, tr := range replies {
		assert.Contains(t, tr, "client_port=", "reply %d", i)
		assert.Contains(t, tr, "server_port=", "reply %d", i)
		assert.NotContains(t, tr, "interleaved", "reply %d", i)
	}
	assert.Zero(t, frames, "interleaved frames on viaudp's TLS connection")
	// The media went elsewhere: what the server sent over TLS while conform
	// read 4 s is RTSP answers alone. (It also shows that the tap read the
	// stream to its end, not that its parser gave up before a frame.)
	assert.LessOrEqual(t, n, int64(m5c2bTLSBytes), "bytes the server sent over TLS to viaudp")
	t.Logf("viaudp: SETUP %q, replies %q; %d bytes over TLS from the server", setups, replies, n)
	var sessions float64
	m5aUntil(t, m5aWait, func() bool {
		sessions = m.metric(t, "openstreamer_output_sessions", "output", "rtsp")
		return sessions == 3
	}, "the RTSP sessions are viatcp's, viaudp's and direct's: %v", &sessions)
	for _, name := range []string{"viatcp", "viaudp", "direct"} {
		for _, reason := range []string{"auth", "replay"} {
			assert.Zero(t, m.metric(t, "openstreamer_stream_input_srtp_dropped_total", "stream", name, "reason", reason),
				"%s's input srtp drops, reason %s", name, reason)
		}
		assert.Equal(t, "running", m.status(t, name).State, name)
	}
	for _, reason := range []string{"auth", "replay", "plain"} {
		assert.Zero(t, m5c2bSRTCP(t, m, reason), "the server's srtcp drops, reason %s", reason)
	}

	// srtp off: an rtsps:// pull over UDP fails closed before any SETUP.
	off := m5c1Server(t, "")
	off.create(t, cam)
	off.running(t, "cam")
	since := time.Now()
	off.create(t, m5c2bHLS("offudp", off.tlsURL(stream.OutRTSP, "cam")+"?transport=udp"))
	off.create(t, m5c2bHLS("offtcp", off.tlsURL(stream.OutRTSP, "cam")+"?transport=tcp"))
	off.hub(t, "offtcp", since)
	const needs = "rtsps over udp needs SRTP in the SDP"
	var st stream.Status
	m5aUntil(t, m5aWait, func() bool {
		st = off.status(t, "offudp")
		return strings.Contains(st.LastError, needs)
	}, "offudp's last error says %q: %+v", needs, &st)
	first := st.LastErrorAt
	require.NotNil(t, first)
	m5aUntil(t, m5aWait, func() bool {
		st = off.status(t, "offudp")
		return st.LastErrorAt != nil && st.LastErrorAt.After(*first)
	}, "offudp tries again: %+v", &st)
	assert.Contains(t, st.LastError, needs)
	assert.NotEqual(t, "running", st.State)
	assert.Empty(t, st.Tracks)
	t.Logf("offudp: %s", st.LastError)
	m5c2bConform(t, off, "offtcp")
}

// m5c2bSecrets are the texts of keys that must never show, from a=crypto
// values: the inline value of each, and the hex of its master key and of
// its master salt, in both cases.
func m5c2bSecrets(t *testing.T, crypto []string) []string {
	t.Helper()
	out := make([]string, 0, 5*len(crypto))
	for i, c := range crypto {
		f := strings.Fields(c)
		require.Len(t, f, 3, "key %d: a=crypto has a tag, a suite and a key", i)
		inline, ok := strings.CutPrefix(f[2], "inline:")
		require.True(t, ok, "key %d: an inline key", i)
		raw, err := base64.StdEncoding.DecodeString(inline)
		require.NoError(t, err, "key %d", i)
		require.Len(t, raw, 30, "key %d: a 16-byte key and a 14-byte salt", i)
		key, salt := hex.EncodeToString(raw[:16]), hex.EncodeToString(raw[16:])
		out = append(out, inline, key, salt, strings.ToUpper(key), strings.ToUpper(salt))
	}
	return out
}

// m5c2bUDP is one track of a raw client's UDP session: its two sockets and
// the server's ports.
type m5c2bUDP struct {
	rtp, rtcp  *net.UDPConn
	serverRTCP int
	// authentic counts the datagrams on rtp that the track's key
	// unprotects.
	authentic atomic.Int64
}

// m5c2bListenUDP is a UDP socket on loopback, closed at the end of the
// test.
func m5c2bListenUDP(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// m5c2bPort is the port of a UDP socket.
func m5c2bPort(c *net.UDPConn) int { return c.LocalAddr().(*net.UDPAddr).Port } //nolint:forcetypeassert // a UDP socket

// m5c2bServerRTCP is the second server_port of a Transport reply.
func m5c2bServerRTCP(t *testing.T, tr string) int {
	t.Helper()
	for p := range strings.SplitSeq(tr, ";") {
		if v, ok := strings.CutPrefix(p, "server_port="); ok {
			_, rtcp, ok := strings.Cut(v, "-")
			require.True(t, ok, "server_port has two numbers: %q", tr)
			n, err := strconv.Atoi(rtcp)
			require.NoError(t, err, "%q", tr)
			return n
		}
	}
	require.Fail(t, "no server_port", "%q", tr)
	return 0
}

// m5c2bPlainRR is a plain RTCP receiver report with no report block.
func m5c2bPlainRR(ssrc uint32) []byte {
	b := []byte{0x80, 201, 0, 1, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(b[4:], ssrc)
	return b
}

// TestM5c2bNoKeysLeak scans for the keys with the log at debug level. A raw
// client over TLS does DESCRIBE, SETUP and PLAY of cam over UDP, reads
// SRTP that the SDP's keys unprotect, and holds the session while ffmpeg
// plays another, interleaved. pulludp pulls cam over rtsps:// with
// transport=udp and plays; it and ffmpeg go through a tap (m5c2bTap) that
// keeps the a=crypto values the server hands them, since every DESCRIBE
// draws new keys. badca pulls cam through a front that presents another
// CA's certificate and so fails, so that the pull side's log lines,
// statuses and last error are in the scan, and a client that trusts
// another CA fails a handshake with the RTSPS listener, so that the log
// holds a debug-level record. The key texts are the inline value of each
// a=crypto, of the raw client's SDP and of every answer through the tap,
// and the hex of its key and of its salt. None of them, and neither
// "inline:" nor "a=crypto", is in the log, in /metrics, in GET
// /api/v1/streams, in any stream's GET, status or last error (all of them
// as the editor and as the viewer), in GET /api/v1/config or in the config
// file. Then, after a GET_PARAMETER that keeps the raw session alive, the
// raw client sends 20 datagrams of random bytes and 20 plain receiver
// reports to the server's RTCP port from its own: the server serves on
// (the session still gets authentic SRTP and answers GET_PARAMETER, and
// the pull plays), the plain
// counter has risen by at least 20, and the scan is repeated. ffmpeg's
// reports are not counted on: over the interleaved channel it sends none
// (P1). Budget 90 s.
func TestM5c2bNoKeysLeak(t *testing.T) {
	t.Parallel()
	defer m5c1Budget(t, time.Now(), 90*time.Second)
	ffmpeg := testpeer.Require(t, "ffmpeg", "tls", "tcp")
	m := m5c2bServer(t, true)
	m.create(t, spec.Stream{Name: "cam", Inputs: []spec.Input{{URL: m5aSource(t)}}, Outputs: &spec.Outputs{RTSP: true}})
	m.running(t, "cam")
	camURL := m.tlsURL(stream.OutRTSP, "cam")

	// The raw client's session, over UDP.
	raw := m5c2bDial(t, m.addrs.RTSPS, m.ca.Client())
	desc := raw.describe(t, camURL)
	media := m5c2bSDP(desc.Body)
	require.Len(t, media, 2, "cam's SDP: %d media", len(media))
	rawKeys := make([]string, 0, len(media))
	for i, md := range media {
		require.Len(t, md.crypto, 1, "media %d: one a=crypto", i)
		rawKeys = append(rawKeys, md.crypto[0])
	}
	secrets := m5c2bSecrets(t, rawKeys)
	base := desc.Header.Get("Content-Base")
	require.NotEmpty(t, base)
	tracks := make([]*m5c2bUDP, len(media))
	for i, md := range media {
		tr := &m5c2bUDP{rtp: m5c2bListenUDP(t), rtcp: m5c2bListenUDP(t)}
		resp := raw.do(t, "SETUP", base+md.control,
			"Transport", fmt.Sprintf("RTP/SAVP;unicast;client_port=%d-%d", m5c2bPort(tr.rtp), m5c2bPort(tr.rtcp)))
		require.Equal(t, http.StatusOK, resp.StatusCode, "SETUP of media %d: %s", i, resp.Reason)
		reply := resp.Header.Get("Transport")
		require.NotContains(t, reply, "interleaved", "media %d", i)
		tr.serverRTCP = m5c2bServerRTCP(t, reply)
		_, keys, err := srtp.ParseCrypto(md.crypto[0])
		require.NoError(t, err, "media %d", i)
		ctx := srtp.NewContext(keys)
		go func() {
			buf, out := make([]byte, 2048), make([]byte, 0, 2048)
			for {
				n, err := tr.rtp.Read(buf)
				if err != nil {
					return // the socket is closed
				}
				if _, err := ctx.UnprotectRTP(out[:0], buf[:n]); err == nil {
					tr.authentic.Add(1)
				}
			}
		}()
		tracks[i] = tr
	}
	require.NotEmpty(t, raw.session)
	resp := raw.do(t, "PLAY", base)
	require.Equal(t, http.StatusOK, resp.StatusCode, "PLAY: %s", resp.Reason)
	authentic := func() bool { return tracks[0].authentic.Load() > 0 && tracks[1].authentic.Load() > 0 }
	m5aUntil(t, 5*time.Second, authentic, "both tracks get SRTP that the SDP's keys unprotect")

	// ffmpeg plays another session, interleaved, while the pulls start.
	// It and pulludp go through a tap, which keeps the keys the server
	// hands them: the scan looks for those too.
	tap := m5c2bRelay(t, m)
	tapURL := "rtsps://" + tap.addr + "/live/cam"
	played := make(chan m5c2bRun, 1)
	ffArgs := slices.Concat(m5c2bVerify(t, m, ffmpeg), []string{"-rtsp_transport", "tcp"})
	go func() { played <- m5c2bDecode(t, ffmpeg, ffArgs, tapURL) }()
	other := tlstest.NewCA(t)
	badFront := testpeer.TLSFront(t, m.addrs.RTSP, other.Server(t))
	since := time.Now()
	m.create(t, m5c2bHLS("pulludp", tapURL+"?transport=udp"))
	m.create(t, m5c2bHLS("badca", "rtsps://"+badFront+"/live/cam?transport=udp"))
	m.hub(t, "pulludp", since)
	var bad stream.Status
	m5aUntil(t, m5aWait, func() bool {
		bad = m.status(t, "badca")
		return strings.Contains(bad.LastError, "x509")
	}, "badca's last error names the certificate: %+v", &bad)
	select {
	case r := <-played:
		m5c2bDecoded(t, "ffmpeg rtsps, interleaved", r)
	case <-time.After(m5c2bPeer + 15*time.Second):
		require.Fail(t, "ffmpeg did not return")
	}
	assert.Contains(t, m.logs.String(), badFront+"/live/cam", "badca's failure is in the log")
	// A handshake the client refuses (another CA) is the server's debug
	// line: the scan reads the log at debug level.
	_, err := m5c1Dial(t, m.addrs.RTSPS, other.Client())
	require.Error(t, err, "a client that trusts another CA")
	m5aUntil(t, 5*time.Second, func() bool { return strings.Contains(m.logs.String(), `"level":"DEBUG"`) },
		"the log holds a debug-level record")

	names := []string{"cam", "pulludp", "badca"}
	eye := m.as(m5aViewer, m5aViewerPW)
	scan := func(when string) {
		t.Helper()
		// The keys handed to ffmpeg and to pulludp, at every DESCRIBE.
		handed := tap.keys()
		require.GreaterOrEqual(t, len(handed), 4, "ffmpeg's and pulludp's keys, two media each")
		forbidden := slices.Concat(secrets, m5c2bSecrets(t, handed), []string{"inline:", "a=crypto"})
		texts := map[string]string{"the log": m.logs.String()}
		for _, who := range []*m5a{m.m5a, eye} {
			paths := make([]string, 0, 2+2*len(names))
			paths = append(paths, "/metrics", "/api/v1/streams")
			for _, name := range names {
				paths = append(paths, "/api/v1/streams/"+name, "/api/v1/streams/"+name+"/status")
			}
			for _, path := range paths {
				code, body := who.get(t, path)
				require.Equal(t, http.StatusOK, code, "%s as %s", path, who.user)
				texts[path+" as "+who.user] = string(body)
			}
		}
		for _, name := range names {
			texts[name+"'s last error"] = m.status(t, name).LastError
		}
		texts["GET /api/v1/config"], _ = m.configText(t)
		texts["the config file"] = m.fileText(t)
		for what, text := range texts {
			for _, s := range forbidden {
				assert.NotContains(t, text, s, "%s, %s", what, when)
			}
		}
		t.Logf("%s: %d texts scanned for %d key texts (%d keys handed out through the tap), %d bytes of log",
			when, len(texts), len(forbidden), len(handed), len(texts["the log"]))
	}
	scan("before the hostile datagrams")

	// The raw session is kept alive across what follows: the session
	// timeout is 60 s, and an RTSP request is a sign of life.
	resp = raw.do(t, "GET_PARAMETER", base)
	require.Equal(t, http.StatusOK, resp.StatusCode, "GET_PARAMETER on the session: %s", resp.Reason)

	// Random bytes and plain reports to the RTCP port, from the raw
	// client's RTCP address of the first track.
	plainBefore := m5c2bSRTCP(t, m, "plain")
	to := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: tracks[0].serverRTCP}
	for range m5c2bHostile {
		var size [1]byte
		_, _ = rand.Read(size[:])
		junk := make([]byte, 1+int(size[0]))
		_, _ = rand.Read(junk)
		_, err := tracks[0].rtcp.WriteToUDP(junk, to)
		require.NoError(t, err)
		var ssrc [4]byte
		_, _ = rand.Read(ssrc[:])
		_, err = tracks[0].rtcp.WriteToUDP(m5c2bPlainRR(binary.BigEndian.Uint32(ssrc[:])), to)
		require.NoError(t, err)
	}
	var plainAfter float64
	m5aUntil(t, 5*time.Second, func() bool {
		plainAfter = m5c2bSRTCP(t, m, "plain")
		return plainAfter >= plainBefore+m5c2bHostile
	}, "the plain counter rises by at least %d from %v: %v", m5c2bHostile, plainBefore, &plainAfter)
	t.Logf("plain reports counted: %v before, %v after", plainBefore, plainAfter)

	// The server serves on.
	got := tracks[0].authentic.Load()
	m5aUntil(t, 5*time.Second, func() bool { return tracks[0].authentic.Load() > got }, "the raw session still gets authentic SRTP")
	resp = raw.do(t, "GET_PARAMETER", base)
	assert.Equal(t, http.StatusOK, resp.StatusCode, "GET_PARAMETER on the session: %s", resp.Reason)
	for _, name := range []string{"cam", "pulludp"} {
		assert.Equal(t, "running", m.status(t, name).State, name)
	}
	assert.NotEqual(t, "running", m.status(t, "badca").State)
	scan("after the hostile datagrams")
	resp = raw.do(t, "TEARDOWN", base)
	assert.Equal(t, http.StatusOK, resp.StatusCode, "TEARDOWN: %s", resp.Reason)
}
