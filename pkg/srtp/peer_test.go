package srtp_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/srtp"
)

// requirePeer returns the path of a peer tool, which must support every
// listed protocol (checked with "-hide_banner -protocols"). When the tool or
// a protocol is missing the test is skipped, or failed when
// OS_REQUIRE_PEERS=1. pkg/ imports nothing from internal/, so this mirrors
// testpeer.Require, as pkg/rtsp and pkg/rtmp do.
func requirePeer(t *testing.T, name string, protocols ...string) string {
	t.Helper()
	missing := func(format string, args ...any) {
		t.Helper()
		if os.Getenv("OS_REQUIRE_PEERS") == "1" {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}
	path, err := exec.LookPath(name)
	if err != nil {
		missing("peer %s not found: %v", name, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "-hide_banner", "-protocols").CombinedOutput()
	if err != nil {
		missing("peer %s: listing protocols: %v", name, err)
	}
	have := map[string]bool{}
	for line := range strings.SplitSeq(string(out), "\n") {
		have[strings.TrimSpace(line)] = true
	}
	for _, p := range protocols {
		if !have[p] {
			missing("peer %s lacks protocol %s", name, p)
		}
	}
	return path
}

// udpSink reads every datagram that reaches a socket on 127.0.0.1.
type udpSink struct {
	conn     *net.UDPConn
	done     chan struct{}
	draining atomic.Bool
	mu       sync.Mutex
	got      [][]byte
}

// udpIdle is how long a draining socket must be quiet to be done.
const udpIdle = 500 * time.Millisecond

func newUDPSink(t *testing.T) *udpSink {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	require.NoError(t, conn.SetReadBuffer(8<<20))
	s := &udpSink{conn: conn, done: make(chan struct{})}
	t.Cleanup(func() {
		_ = conn.Close()
		<-s.done
	})
	go func() {
		defer close(s.done)
		buf := make([]byte, 65536)
		for {
			n, err := conn.Read(buf)
			if err != nil {
				return
			}
			s.mu.Lock()
			s.got = append(s.got, append([]byte(nil), buf[:n]...))
			s.mu.Unlock()
			if s.draining.Load() {
				// Each datagram read while draining pushes the end back.
				_ = conn.SetReadDeadline(time.Now().Add(udpIdle))
			}
		}
	}()
	return s
}

func (s *udpSink) port() int { return s.conn.LocalAddr().(*net.UDPAddr).Port }

// drain is called after the sender has gone. It returns what the socket
// read, once the socket has been idle for udpIdle: the reader ends at a
// read deadline that every datagram it reads from now on pushes back.
func (s *udpSink) drain(t *testing.T) [][]byte {
	t.Helper()
	s.draining.Store(true)
	require.NoError(t, s.conn.SetReadDeadline(time.Now().Add(udpIdle)))
	select {
	case <-s.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the UDP reader did not stop")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got
}

// ffmpeg as an SRTP source: an independent implementation's keystream, IV and
// tag, before the sequence number wraps (ROC 0) and after it (ROC 1). The
// vectors of RFC 3711 are all at ROC 0, sequence 0 and SSRC 0.
func TestFFmpegSource(t *testing.T) {
	ffmpeg := requirePeer(t, "ffmpeg", "srtp", "rtp")
	rtpSink, rtcpSink := newUDPSink(t), newUDPSink(t)

	const firstSeq = 65400
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-hide_banner", "-v", "error",
		"-re", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=25", "-t", "8",
		// -g 1: every frame is a key frame, or testsrc compresses to 325
		// packets and fewer than 200 follow the wrap.
		"-c:v", "mpeg4", "-b:v", "2M", "-g", "1",
		"-f", "rtp", "-seq", fmt.Sprint(firstSeq),
		"-srtp_out_suite", srtp.Suite, "-srtp_out_params", exampleKey,
		fmt.Sprintf("srtp://127.0.0.1:%d?rtcpport=%d", rtpSink.port(), rtcpSink.port()))
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Run(), "ffmpeg: %s", stderr.String())
	rtpGot, rtcpGot := rtpSink.drain(t), rtcpSink.drain(t)
	require.NotEmpty(t, rtpGot, "no RTP datagram; ffmpeg: %s", stderr.String())

	_, k, err := srtp.ParseCrypto("1 " + srtp.Suite + " inline:" + exampleKey)
	require.NoError(t, err)
	c := srtp.NewContext(k)
	wrong := srtp.NewContext(keysOf(t, otherKey))

	require.Equal(t, uint16(firstSeq), binary.BigEndian.Uint16(rtpGot[0][2:]),
		"the first sequence number: ffmpeg did not take -seq")

	var (
		ssrc              uint32
		prev              uint16
		wrapped           bool
		before, after     int
		vopBefore, vopAft int
	)
	for i, d := range rtpGot {
		sealed := append([]byte(nil), d...)
		_, err := wrong.UnprotectRTP(nil, d)
		require.ErrorIs(t, err, srtp.ErrAuth, "RTP datagram %d under another key", i)
		require.Equal(t, sealed, d)

		pkt, err := c.UnprotectRTP(nil, d)
		require.NoError(t, err, "RTP datagram %d of %d (%d bytes, sequence %d, after the wrap: %v)",
			i, len(rtpGot), len(d), binary.BigEndian.Uint16(d[2:]), wrapped)
		require.Len(t, pkt, len(d)-srtp.RTPOverhead)
		require.GreaterOrEqual(t, len(pkt), 12)
		require.Equal(t, byte(0x80), pkt[0]&0xC0, "RTP version 2")
		require.Equal(t, d[:12], pkt[:12], "the header is clear")
		seq, s := binary.BigEndian.Uint16(pkt[2:]), binary.BigEndian.Uint32(pkt[8:])
		if i == 0 {
			ssrc = s
		}
		require.Equal(t, ssrc, s, "one SSRC")
		if i > 0 && prev > firstSeq && seq < 1000 {
			wrapped = true
		}
		prev = seq
		// RFC 3016: a packet that starts a VOP starts with its start code,
		// which the plain payload shows and the encrypted one does not.
		vop := bytes.HasPrefix(pkt[12:], []byte{0, 0, 1, 0xB6}) || bytes.HasPrefix(pkt[12:], []byte{0, 0, 1, 0xB0})
		require.False(t, bytes.HasPrefix(d[12:], []byte{0, 0, 1}), "an encrypted payload that starts as a plain one")
		if wrapped {
			after++
			if vop {
				vopAft++
			}
		} else {
			before++
			if vop {
				vopBefore++
			}
		}
	}
	require.True(t, wrapped, "the sequence numbers did not wrap in %d packets", len(rtpGot))
	require.GreaterOrEqual(t, before, 100, "packets before the wrap")
	require.GreaterOrEqual(t, after, 200, "packets after the wrap")
	require.Positive(t, vopBefore, "no decrypted payload before the wrap starts with an MPEG-4 start code")
	require.GreaterOrEqual(t, vopAft, 20, "decrypted payloads after the wrap that start with an MPEG-4 start code")

	require.NotEmpty(t, rtcpGot, "no RTCP datagram; ffmpeg: %s", stderr.String())
	for i, d := range rtcpGot {
		_, err := wrong.UnprotectRTCP(nil, d)
		require.ErrorIs(t, err, srtp.ErrAuth, "RTCP datagram %d under another key", i)
		pkt, err := c.UnprotectRTCP(nil, d)
		require.NoError(t, err, "RTCP datagram %d of %d (%d bytes)", i, len(rtcpGot), len(d))
		require.Len(t, pkt, len(d)-srtp.RTCPOverhead)
		require.Equal(t, byte(0x80), pkt[0]&0xC0, "RTCP version 2")
		if i == 0 {
			require.Equal(t, byte(200), pkt[1], "the first report is a sender report")
			require.Equal(t, ssrc, binary.BigEndian.Uint32(pkt[4:]), "the sender report's SSRC")
		}
	}
	t.Logf("%d RTP datagrams (%d before the wrap, %d after), %d RTCP datagrams", len(rtpGot), before, after, len(rtcpGot))
}
