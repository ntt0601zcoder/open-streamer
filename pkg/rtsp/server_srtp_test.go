package rtsp_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp/rtsptest"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/srtp"
)

// srvSDPKeys returns the key of each media of a secure SDP, in order. It
// fails unless every m= line says RTP/SAVP and has exactly one a=crypto, of
// tag 1 and the one suite, and no two media share a key. Keys are compared
// with == here and everywhere in these tests: an assertion that printed its
// operands would print a key.
func srvSDPKeys(t *testing.T, body []byte) []srtp.Keys {
	t.Helper()
	const prefix = "a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:"
	var keys []srtp.Keys
	media := 0
	for line := range strings.SplitSeq(string(body), "\r\n") {
		switch {
		case strings.HasPrefix(line, "m="):
			require.Len(t, keys, media, "one a=crypto for each media before this one")
			media++
			require.Contains(t, line, " RTP/SAVP ", "the media line")
		case strings.HasPrefix(line, "a=crypto"):
			require.Positive(t, media, "no session-level a=crypto")
			inline, ok := strings.CutPrefix(line, prefix)
			require.True(t, ok, "media %d: a=crypto has tag 1 and the suite", media-1)
			require.Len(t, inline, 40, "media %d: the inline key", media-1)
			tag, k, err := srtp.ParseCrypto(strings.TrimPrefix(line, "a=crypto:"))
			require.NoError(t, err)
			require.Equal(t, 1, tag)
			keys = append(keys, k)
		}
	}
	require.Len(t, keys, media, "one a=crypto for each media")
	for i := range keys {
		for j := range i {
			require.False(t, keys[i] == keys[j], "media %d and %d share a key", j, i)
		}
	}
	return keys
}

// srvSameKeys reports whether a and b are the same keys in the same order.
func srvSameKeys(a, b []srtp.Keys) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// srvDescribe sends DESCRIBE for the client's stream.
func srvDescribe(r *raw) *rtsp.Response {
	r.t.Helper()
	return r.do("DESCRIBE", r.base, "Accept", "application/sdp")
}

// srvSecure dials the TLS listener, sends DESCRIBE and returns the client
// with the keys of the answer.
func srvSecure(t *testing.T, ts *tlsServer) (*raw, []srtp.Keys) {
	t.Helper()
	r, _ := dialRawTLS(t, ts.addr, ts.ca.Client())
	resp := srvDescribe(r)
	require.Equal(t, 200, resp.StatusCode)
	return r, srvSDPKeys(t, resp.Body)
}

// srvContexts returns one fresh context per key, as a client holds them.
func srvContexts(keys []srtp.Keys) []*srtp.Context {
	out := make([]*srtp.Context, len(keys))
	for i, k := range keys {
		out[i] = srtp.NewContext(k)
	}
	return out
}

// srvProtectRTCP is ctx.ProtectRTCP, which must not fail.
func srvProtectRTCP(t *testing.T, ctx *srtp.Context, b []byte) []byte {
	t.Helper()
	out, err := ctx.ProtectRTCP(nil, b)
	require.NoError(t, err)
	return out
}

// srvPlainCompound reports whether b is a complete plain RTCP compound: a
// run of version 2 packets whose lengths add up to b's.
func srvPlainCompound(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for len(b) > 0 {
		if len(b) < 4 || b[0]>>6 != 2 {
			return false
		}
		n := (int(binary.BigEndian.Uint16(b[2:])) + 1) * 4
		if n > len(b) {
			return false
		}
		b = b[n:]
	}
	return true
}

// srvClock is a clock the test drives, for ServerConfig.Now.
type srvClock struct {
	mu  sync.Mutex
	now time.Time
}

func newSrvClock() *srvClock { return &srvClock{now: time.Unix(1_700_000_000, 0)} }

func (c *srvClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *srvClock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// srvStat waits until the server's counters satisfy ok.
func srvStat(t *testing.T, srv *rtsp.Server, what string, ok func(rtsp.ServerStats) bool) {
	t.Helper()
	var st rtsp.ServerStats
	if !assert.Eventually(t, func() bool {
		st = srv.Stats()
		return ok(st)
	}, 5*time.Second, time.Millisecond) {
		t.Fatalf("%s: the counters stayed at %+v", what, st)
	}
}

// srvPoke makes the connection's goroutine judge its UDP session's liveness
// now, without being a sign of life: a line that is no request is counted
// as a protocol error and skipped, and the next read deadline is taken from
// the session's idle time on the driven clock. It returns once the line is
// counted.
func srvPoke(t *testing.T, r *raw, srv *rtsp.Server) {
	t.Helper()
	before := srv.Stats().ProtocolErrors
	r.writeRaw(strings.Repeat("!", 20) + "\n")
	srvStat(t, srv, "a poke is counted", func(st rtsp.ServerStats) bool { return st.ProtocolErrors == before+1 })
}

// srvAlive checks that the session is alive on the driven clock: the
// connection reads a second poke only when the first found the session
// within its timeout.
func srvAlive(t *testing.T, r *raw, srv *rtsp.Server, s *rtsp.ServerSession) {
	t.Helper()
	srvPoke(t, r, srv)
	srvPoke(t, r, srv)
	select {
	case <-s.Done():
		t.Fatalf("the session ended: %v", s.Err())
	default:
	}
}

// srvExpired checks that the session, which the driven clock has taken past
// its timeout, ends. The connection judges that at its next read deadline:
// the poke brings one on, but the deadline it already had may come first, so
// the session may be gone, and its connection closed, before the poke is
// written or counted. Call it only after everything that needs the session
// alive is done.
func srvExpired(t *testing.T, r *raw, s *rtsp.ServerSession, what string) {
	t.Helper()
	_ = r.c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, _ = r.c.Write([]byte(strings.Repeat("!", 20) + "\n"))
	require.True(t, ended(s, 5*time.Second), what)
}

// srvSink collects the datagrams of one socket.
type srvSink struct {
	mu  sync.Mutex
	got [][]byte
}

// srvCollect reads c into a sink until c is closed, at cleanup.
func srvCollect(t *testing.T, c *net.UDPConn) *srvSink {
	t.Helper()
	s := &srvSink{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 64<<10)
		for {
			n, _, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			s.mu.Lock()
			s.got = append(s.got, bytes.Clone(buf[:n]))
			s.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = c.Close()
		<-done
	})
	return s
}

func (s *srvSink) all() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte(nil), s.got...)
}

// wait returns the datagrams once there are at least n.
func (s *srvSink) wait(t *testing.T, n int, what string) [][]byte {
	t.Helper()
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.got) >= n
	}, 5*time.Second, time.Millisecond, what)
	return s.all()
}

// srvSecurePeer is a udpPeer whose two sockets are collected.
type srvSecurePeer struct {
	*udpPeer
	rtpIn, rtcpIn *srvSink
}

func newSrvSecurePeer(t *testing.T) *srvSecurePeer {
	t.Helper()
	p := newUDPPeer(t)
	return &srvSecurePeer{udpPeer: p, rtpIn: srvCollect(t, p.rtp), rtcpIn: srvCollect(t, p.rtcp)}
}

// srvProducer is producer with a sender report on every set-up track each
// srEvery ticks.
func srvProducer(tick time.Duration, srEvery int) func(ctx context.Context, s *rtsp.ServerSession) {
	return func(ctx context.Context, s *rtsp.ServerSession) {
		tk := time.NewTicker(tick)
		defer tk.Stop()
		for i := 0; ; i++ {
			for _, tr := range s.Tracks() {
				ssrc, _, base := s.Origin(tr)
				ts := base + uint32(i)*3600
				ps := []*rtp.Packet{
					{Header: rtp.Header{Timestamp: ts}, Payload: []byte{0x7c, 0x85, byte(tr), byte(i), byte(i >> 8)}},
					{Header: rtp.Header{Timestamp: ts, Marker: true}, Payload: []byte{0x7c, 0x45, byte(tr), byte(i), byte(i >> 8)}},
				}
				if s.WritePackets(tr, ps) != nil {
					return
				}
				if i%srEvery == 0 && s.WriteRTCP(tr, rtsp.BuildSenderReport(ssrc, time.Now(), ts, uint32(2*i), uint32(10*i))) != nil {
					return
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
			}
		}
	}
}

func TestServerSRTPDescribe(t *testing.T) {
	h := newHandler()
	// The pending caps are raised: these connections never play, and one a
	// subtest has closed may not be released yet when the next one dials.
	ts := startTLSServer(t, h, rtsp.ServerConfig{SRTP: true, MaxPendingPerIP: 64})

	t.Run("the TLS listener", func(t *testing.T) {
		a, first := srvSecure(t, ts)
		require.Len(t, first, 2)
		resp := srvDescribe(a)
		require.Equal(t, 200, resp.StatusCode)
		second := srvSDPKeys(t, resp.Body)
		assert.False(t, srvSameKeys(first, second), "a second DESCRIBE draws other keys")
		assert.False(t, first[0] == second[0] || first[1] == second[1] || first[0] == second[1] || first[1] == second[0])

		_, other := srvSecure(t, ts)
		assert.False(t, srvSameKeys(second, other), "another connection has other keys")
		assert.False(t, other[0] == second[0] || other[1] == second[1])

		// After SETUP the session's keys are frozen: those of the last
		// DESCRIBE before it.
		require.Equal(t, 200, a.setup(0, tcpOffer(0, 1)).StatusCode)
		resp = srvDescribe(a)
		require.Equal(t, 200, resp.StatusCode)
		assert.True(t, srvSameKeys(second, srvSDPKeys(t, resp.Body)), "DESCRIBE after SETUP carries the session's keys")

		// The stream gains a track: the session's SDP does not.
		h.mu.Lock()
		h.tracks["live/cam"] = append(testTracks(), testTracks()[1])
		h.mu.Unlock()
		defer func() {
			h.mu.Lock()
			h.tracks["live/cam"] = testTracks()
			h.mu.Unlock()
		}()
		described := len(h.describePaths())
		resp = srvDescribe(a)
		require.Equal(t, 200, resp.StatusCode)
		frozen := srvSDPKeys(t, resp.Body)
		assert.True(t, srvSameKeys(second, frozen), "the session's frozen tracks and keys")
		assert.Equal(t, 2, strings.Count(string(resp.Body), "\r\nm="))
		assert.Len(t, h.describePaths(), described, "the handler is not asked for a session's SDP")
		_, grown := srvSecure(t, ts)
		assert.Len(t, grown, 3, "a new connection sees the stream as it is now")

		// Another path on that connection is described afresh.
		resp = a.do("DESCRIBE", strings.Replace(a.base, "live/cam", "live/other", 1), "Accept", "application/sdp")
		require.Equal(t, 200, resp.StatusCode)
		assert.False(t, srvSameKeys(second, srvSDPKeys(t, resp.Body)))
	})

	plainSDP := func(t *testing.T, r *raw) {
		t.Helper()
		resp := srvDescribe(r)
		require.Equal(t, 200, resp.StatusCode)
		body := string(resp.Body)
		assert.NotContains(t, body, "crypto")
		assert.NotContains(t, body, "SAVP")
		assert.Equal(t, 2, strings.Count(body, " RTP/AVP "), "both media say RTP/AVP")
	}
	t.Run("the plain listener", func(t *testing.T) { plainSDP(t, dialRaw(t, ts.plain)) })
	t.Run("TLS without SRTP", func(t *testing.T) {
		off := startTLSServer(t, newHandler(), rtsp.ServerConfig{MaxPendingPerIP: 64})
		r, _ := dialRawTLS(t, off.addr, off.ca.Client())
		plainSDP(t, r)
	})
}

func TestServerSRTPSetup(t *testing.T) {
	const keyMgmt = `prot=mikey;uri="rtsps://127.0.0.1/live/cam";data="AQAFgAAAAAAAAAAAAAAAAAAA"`
	// transportOf is the reply's Transport, parsed, and its text.
	transportOf := func(t *testing.T, resp *rtsp.Response) (rtsp.Transport, string) {
		t.Helper()
		v := resp.Header.Get("Transport")
		tr, err := rtsp.ParseTransport(v)
		require.NoError(t, err)
		return tr, v
	}

	for _, withPair := range []bool{true, false} {
		name := "without a UDP pair"
		// The pending caps are raised: these connections never play, and
		// one a row has closed may not be released yet when the next dials.
		cfg := rtsp.ServerConfig{SRTP: true, MaxPendingPerIP: 64}
		if withPair {
			name, cfg.UDPHost = "with a UDP pair", "127.0.0.1"
		}
		t.Run(name, func(t *testing.T) {
			h := newHandler()
			ts := startTLSServer(t, h, cfg)
			var ports [2]int
			if withPair {
				ports = srvUDPPorts(t, ts.srv)
			}
			// row sends one SETUP on a fresh SRTP connection after DESCRIBE,
			// with and without a KeyMgmt header, which changes nothing.
			row := func(t *testing.T, offer func(p *udpPeer) string, check func(t *testing.T, p *udpPeer, resp *rtsp.Response)) {
				t.Helper()
				for _, mgmt := range []bool{false, true} {
					r, _ := srvSecure(t, ts)
					p := newUDPPeer(t)
					kv := []string{"Transport", offer(p)}
					if mgmt {
						kv = append(kv, "KeyMgmt", keyMgmt)
					}
					resp := r.do("SETUP", r.base+"/trackID=0", kv...)
					check(t, p, resp)
					assert.Empty(t, resp.Header.Get("KeyMgmt"), "KeyMgmt is not answered")
				}
			}
			for _, profile := range []string{"RTP/AVP/TCP", "RTP/SAVP/TCP"} {
				t.Run(profile, func(t *testing.T) {
					row(t, func(*udpPeer) string { return profile + ";unicast;interleaved=0-1" },
						func(t *testing.T, _ *udpPeer, resp *rtsp.Response) {
							require.Equal(t, 200, resp.StatusCode)
							tr, text := transportOf(t, resp)
							assert.True(t, strings.HasPrefix(text, profile+";unicast;interleaved=0-1;ssrc="), text)
							assert.Zero(t, tr.ServerPort)
						})
				})
			}
			for _, profile := range []string{"RTP/AVP", "RTP/AVP/UDP", "RTP/SAVP", "RTP/SAVP/UDP"} {
				t.Run(profile, func(t *testing.T) {
					row(t, func(p *udpPeer) string {
						return fmt.Sprintf("%s;unicast;client_port=%d-%d", profile, p.ports()[0], p.ports()[1])
					}, func(t *testing.T, p *udpPeer, resp *rtsp.Response) {
						if !withPair {
							assert.Equal(t, 461, resp.StatusCode)
							return
						}
						require.Equal(t, 200, resp.StatusCode)
						tr, text := transportOf(t, resp)
						assert.Equal(t, profile, tr.Protocol, "the offered profile is echoed")
						assert.True(t, strings.HasPrefix(text, profile+";unicast;client_port="), text)
						assert.Equal(t, p.ports(), tr.ClientPort)
						assert.Equal(t, ports, tr.ServerPort)
					})
				})
			}
			t.Run("UDP then TCP offered", func(t *testing.T) {
				row(t, func(p *udpPeer) string {
					return fmt.Sprintf("RTP/AVP;unicast;client_port=%d-%d,RTP/AVP/TCP;unicast;interleaved=0-1", p.ports()[0], p.ports()[1])
				}, func(t *testing.T, _ *udpPeer, resp *rtsp.Response) {
					require.Equal(t, 200, resp.StatusCode)
					tr, _ := transportOf(t, resp)
					if withPair {
						assert.Equal(t, "RTP/AVP", tr.Protocol, "the first offer is served")
						return
					}
					assert.Equal(t, "RTP/AVP/TCP", tr.Protocol)
					assert.Equal(t, [2]int{0, 1}, tr.Interleaved)
				})
			})
			t.Run("one session, one transport, both profiles", func(t *testing.T) {
				r, _ := srvSecure(t, ts)
				require.Equal(t, 200, r.setup(0, "RTP/SAVP/TCP;unicast;interleaved=0-1").StatusCode)
				resp := r.setup(1, "RTP/AVP/TCP;unicast;interleaved=2-3")
				require.Equal(t, 200, resp.StatusCode)
				assert.True(t, strings.HasPrefix(resp.Header.Get("Transport"), "RTP/AVP/TCP;unicast;interleaved=2-3;"))
			})

			t.Run("no DESCRIBE", func(t *testing.T) {
				before := h.describePaths()
				r, _ := dialRawTLS(t, ts.addr, ts.ca.Client())
				for _, offer := range []string{tcpOffer(0, 1), "RTP/SAVP/TCP;unicast;interleaved=0-1", "RTP/AVP;unicast;client_port=5000-5001"} {
					for _, mgmt := range []bool{false, true} {
						kv := []string{"Transport", offer}
						if mgmt {
							kv = append(kv, "KeyMgmt", keyMgmt)
						}
						resp := r.do("SETUP", r.base+"/trackID=0", kv...)
						assert.Equal(t, 455, resp.StatusCode, offer)
						assert.Empty(t, resp.Header.Get("Session"))
					}
				}
				assert.Equal(t, 455, r.do("PLAY", r.base+"/").StatusCode, "no session was made")
				assert.Equal(t, before, h.describePaths(), "Describe is not called for a SETUP without a key")
			})
			t.Run("DESCRIBE of another path", func(t *testing.T) {
				r, _ := dialRawTLS(t, ts.addr, ts.ca.Client())
				other := strings.Replace(r.base, "live/cam", "live/other", 1)
				require.Equal(t, 200, r.do("DESCRIBE", other, "Accept", "application/sdp").StatusCode)
				before := h.describePaths()
				assert.Equal(t, 455, r.setup(0, tcpOffer(0, 1)).StatusCode)
				assert.Equal(t, before, h.describePaths(), "Describe is not called for a SETUP without a key")
				// A failed DESCRIBE leaves no key either.
				require.Equal(t, 200, srvDescribe(r).StatusCode)
				require.Equal(t, 404, r.do("DESCRIBE", strings.Replace(r.base, "live/cam", "live/nope", 1)).StatusCode)
				assert.Equal(t, 455, r.setup(0, tcpOffer(0, 1)).StatusCode)
				// The path described last is set up.
				require.Equal(t, 200, srvDescribe(r).StatusCode)
				assert.Equal(t, 200, r.setup(0, tcpOffer(0, 1)).StatusCode)
			})

			t.Run("the plain listener", func(t *testing.T) {
				p := newUDPPeer(t)
				for _, offer := range []string{
					"RTP/SAVP/TCP;unicast;interleaved=0-1",
					fmt.Sprintf("RTP/SAVP;unicast;client_port=%d-%d", p.ports()[0], p.ports()[1]),
					fmt.Sprintf("RTP/SAVP/UDP;unicast;client_port=%d-%d", p.ports()[0], p.ports()[1]),
				} {
					r := dialRaw(t, ts.plain)
					require.Equal(t, 200, srvDescribe(r).StatusCode)
					assert.Equal(t, 461, r.setup(0, offer).StatusCode, offer)
				}
				// As at HEAD: no DESCRIBE is needed, and the profile is AVP.
				r := dialRaw(t, ts.plain)
				resp := r.setup(0, tcpOffer(0, 1))
				require.Equal(t, 200, resp.StatusCode)
				assert.True(t, strings.HasPrefix(resp.Header.Get("Transport"), "RTP/AVP/TCP;unicast;interleaved=0-1;"))
			})
		})
	}

	t.Run("TLS without SRTP", func(t *testing.T) {
		ts := startTLSServer(t, newHandler(), rtsp.ServerConfig{UDPHost: "127.0.0.1", MaxPendingPerIP: 64})
		p := newUDPPeer(t)
		for _, offer := range []string{
			"RTP/SAVP/TCP;unicast;interleaved=0-1",
			fmt.Sprintf("RTP/SAVP;unicast;client_port=%d-%d", p.ports()[0], p.ports()[1]),
			p.offer(), // UDP, as at HEAD
		} {
			r, _ := dialRawTLS(t, ts.addr, ts.ca.Client())
			require.Equal(t, 200, srvDescribe(r).StatusCode)
			assert.Equal(t, 461, r.setup(0, offer).StatusCode, offer)
		}
		r, _ := dialRawTLS(t, ts.addr, ts.ca.Client())
		assert.Equal(t, 200, r.setup(0, tcpOffer(0, 1)).StatusCode, "no DESCRIBE is needed without SRTP")
	})
}

// srvRun is one SRTP session played to its end: what the handler wrote and
// what the client received.
type srvRun struct {
	keys  []srtp.Keys
	seq0  [2]uint16
	wrote [2]map[uint16][]byte // the plain packets by sequence number, stamped
	srs   [2][]byte            // the plain sender report of each track
	rtp   [2][][]byte          // what arrived on the RTP channel or port
	rtcp  [2][][]byte          // what arrived on the RTCP channel or port
}

const srvRunPackets = 300 // per track

// srvPlayRun plays one SRTP session over TCP or UDP: the handler writes
// srvRunPackets known packets on each of two tracks, then a sender report on
// each; then the session is closed, which sends a BYE on each.
func srvPlayRun(t *testing.T, udp bool) *srvRun {
	t.Helper()
	run := &srvRun{}
	wrote := make(chan struct{})
	h := newHandler()
	h.play = func(ctx context.Context, s *rtsp.ServerSession) {
		if !s.SRTP() {
			<-ctx.Done()
			return
		}
		var ssrc [2]uint32
		var base [2]uint32
		for tr := range 2 {
			ssrc[tr], run.seq0[tr], base[tr] = s.Origin(tr)
			run.wrote[tr] = map[uint16][]byte{}
		}
		for i := range srvRunPackets / 2 {
			for tr := range 2 {
				ts := base[tr] + uint32(i)*3000
				ps := []*rtp.Packet{
					{Header: rtp.Header{Timestamp: ts}, Payload: fmt.Appendf(nil, "track %d packet %d of the handler, first", tr, i)},
					{Header: rtp.Header{Timestamp: ts, Marker: true}, Payload: fmt.Appendf(nil, "track %d packet %d of the handler, last.", tr, i)},
				}
				if !assert.NoError(t, s.WritePackets(tr, ps)) {
					return
				}
				for _, p := range ps {
					b, err := p.Marshal()
					if !assert.NoError(t, err) {
						return
					}
					run.wrote[tr][p.SequenceNumber] = b
				}
			}
			if i%15 == 14 {
				time.Sleep(time.Millisecond) // a receiver's socket buffer is finite
			}
		}
		for tr := range 2 {
			run.srs[tr] = rtsp.BuildSenderReport(ssrc[tr], time.Unix(1_700_000_000+int64(tr), 0), base[tr], srvRunPackets, 12345)
			if !assert.NoError(t, s.WriteRTCP(tr, run.srs[tr])) {
				return
			}
		}
		close(wrote)
		<-ctx.Done()
	}
	ts := startTLSServer(t, h, rtsp.ServerConfig{SRTP: true, UDPHost: "127.0.0.1"})
	r, keys := srvSecure(t, ts)
	run.keys = keys
	require.Len(t, keys, 2)
	var peers [2]*srvSecurePeer
	for tr := range 2 {
		offer := tcpOffer(2*tr, 2*tr+1)
		if udp {
			peers[tr] = newSrvSecurePeer(t)
			offer = peers[tr].offer()
		}
		require.Equal(t, 200, r.setup(tr, offer).StatusCode)
	}
	require.Equal(t, 200, r.play().StatusCode)
	s := h.session(t)
	assert.True(t, s.SRTP())
	assert.Equal(t, udp, s.UDP())
	select {
	case <-wrote:
	case <-time.After(10 * time.Second):
		t.Fatal("the handler did not finish writing")
	}
	if udp {
		// Every datagram has arrived before the BYE is asked for.
		for tr := range 2 {
			peers[tr].rtpIn.wait(t, srvRunPackets, "the RTP packets")
			peers[tr].rtcpIn.wait(t, 1, "the sender report")
		}
	}
	s.Close()
	if udp {
		for tr := range 2 {
			run.rtp[tr] = peers[tr].rtpIn.all()
			run.rtcp[tr] = peers[tr].rtcpIn.wait(t, 2, "the BYE")
		}
		return run
	}
	for {
		f, err := r.frame()
		if err != nil {
			require.ErrorIs(t, err, io.EOF, "the connection ends after the BYE")
			break
		}
		require.Less(t, f.ch, byte(4), "a frame on a channel of the session")
		if f.ch%2 == 0 {
			run.rtp[f.ch/2] = append(run.rtp[f.ch/2], f.data)
		} else {
			run.rtcp[f.ch/2] = append(run.rtcp[f.ch/2], f.data)
		}
	}
	return run
}

func TestServerSRTPPlay(t *testing.T) {
	for _, udp := range []bool{false, true} {
		name := "tcp"
		if udp {
			name = "udp"
		}
		t.Run(name, func(t *testing.T) {
			run := srvPlayRun(t, udp)
			for tr := range 2 {
				assert.Less(t, run.seq0[tr], uint16(1<<15), "track %d: the first sequence number", tr)
				require.Len(t, run.rtp[tr], srvRunPackets, "track %d", tr)
				require.Len(t, run.wrote[tr], srvRunPackets, "track %d", tr)
				ctx, wrong := srtp.NewContext(run.keys[tr]), srtp.NewContext(run.keys[1-tr])
				for i, b := range run.rtp[tr] {
					got, err := ctx.UnprotectRTP(nil, b)
					require.NoError(t, err, "track %d packet %d", tr, i)
					var p rtp.Packet
					require.NoError(t, p.Unmarshal(got))
					if i == 0 {
						assert.Equal(t, run.seq0[tr], p.SequenceNumber, "track %d: the first packet", tr)
					}
					want, ok := run.wrote[tr][p.SequenceNumber]
					require.True(t, ok, "track %d: sequence number %d was written", tr, p.SequenceNumber)
					require.Equal(t, want, got, "track %d packet %d", tr, i)
					assert.Len(t, b, len(want)+srtp.RTPOverhead)
					_, err = wrong.UnprotectRTP(nil, b)
					require.ErrorIs(t, err, srtp.ErrAuth, "track %d packet %d under the other track's key", tr, i)
				}
				require.Len(t, run.rtcp[tr], 2, "track %d: a sender report and a BYE", tr)
				for _, b := range run.rtcp[tr] {
					_, err := wrong.UnprotectRTCP(nil, b)
					require.ErrorIs(t, err, srtp.ErrAuth, "track %d RTCP under the other track's key", tr)
					assert.NotZero(t, b[len(b)-srtp.RTCPOverhead]&0x80, "the E flag is set")
				}
				sr, err := ctx.UnprotectRTCP(nil, run.rtcp[tr][0])
				require.NoError(t, err)
				assert.Equal(t, run.srs[tr], sr, "track %d: the sender report", tr)
				assert.Equal(t, []byte{0x80, 0, 0, 0}, run.rtcp[tr][0][len(run.rtcp[tr][0])-srtp.RTCPOverhead:][:4], "the first SRTCP index is 0")
				bye, err := ctx.UnprotectRTCP(nil, run.rtcp[tr][1])
				require.NoError(t, err)
				assert.Equal(t, []byte{200, 202, 203}, rtcpTypes(bye), "track %d: SR + SDES + BYE", tr)
				assert.True(t, bytes.HasPrefix(bye, run.srs[tr]), "the BYE is led by the last sender report")
			}
		})
	}

	t.Run("the plain listener is not SRTP", func(t *testing.T) {
		h := newHandler()
		h.play = producer(5 * time.Millisecond)
		ts := startTLSServer(t, h, rtsp.ServerConfig{SRTP: true})
		r := dialRaw(t, ts.plain)
		require.Equal(t, 200, r.setup(0, tcpOffer(0, 1)).StatusCode)
		require.Equal(t, 200, r.play().StatusCode)
		s := h.session(t)
		assert.False(t, s.SRTP())
		f, err := r.frame()
		require.NoError(t, err)
		var p rtp.Packet
		require.NoError(t, p.Unmarshal(f.data))
		assert.Equal(t, []byte{0x7c, 0x85, 0}, p.Payload, "plain RTP")
	})
}

// TestServerSRTPNeverPlain checks, on the same run, that nothing an SRTP
// session sends is readable: no RTP packet is, or holds, what the handler
// wrote, and no RTCP packet is a plain compound.
func TestServerSRTPNeverPlain(t *testing.T) {
	for _, udp := range []bool{false, true} {
		name := "tcp"
		if udp {
			name = "udp"
		}
		t.Run(name, func(t *testing.T) {
			run := srvPlayRun(t, udp)
			for tr := range 2 {
				require.Len(t, run.rtp[tr], srvRunPackets)
				for i, b := range run.rtp[tr] {
					var p rtp.Packet
					require.NoError(t, p.Unmarshal(b), "the header is in clear")
					want, ok := run.wrote[tr][p.SequenceNumber]
					require.True(t, ok)
					var plain rtp.Packet
					require.NoError(t, plain.Unmarshal(want))
					require.NotEqual(t, want, b, "track %d packet %d", tr, i)
					require.NotEqual(t, plain.Payload, p.Payload, "track %d packet %d", tr, i)
					require.False(t, bytes.Contains(b, plain.Payload), "track %d packet %d holds the payload", tr, i)
					require.False(t, bytes.Contains(b, []byte("handler")), "track %d packet %d holds plain text", tr, i)
				}
				require.Len(t, run.rtcp[tr], 2)
				for i, b := range run.rtcp[tr] {
					require.False(t, srvPlainCompound(b), "track %d RTCP %d is a plain compound", tr, i)
					require.False(t, bytes.Contains(b, run.srs[tr][8:]), "track %d RTCP %d holds the sender info", tr, i)
					require.False(t, bytes.Contains(b, []byte("open-streamer")), "track %d RTCP %d holds the CNAME", tr, i)
				}
			}
		})
	}
}

// TestServerSRTPBatchFails checks that a batch refused at marshal sends
// nothing and uses no sequence number on an SRTP track: the next batch has
// the numbers the failed one would have used and unprotects, so the context
// did not move and no index was used twice.
func TestServerSRTPBatchFails(t *testing.T) {
	for _, udp := range []bool{false, true} {
		name := "tcp"
		if udp {
			name = "udp"
		}
		t.Run(name, func(t *testing.T) {
			h := newHandler()
			errc := make(chan error, 2)
			h.play = func(ctx context.Context, s *rtsp.ServerSession) {
				refused := &rtp.Packet{Header: rtp.Header{Extension: true, ExtensionProfile: 0x1234}, Payload: []byte("failed 3")}
				// An RFC 3550 extension must be whole 32-bit words: pion
				// takes these three bytes and refuses to marshal them.
				if !assert.NoError(t, refused.SetExtension(0, []byte{1, 2, 3})) {
					return
				}
				errc <- s.WritePackets(0, []*rtp.Packet{{Payload: []byte("failed 1")}, {Payload: []byte("failed 2")}, refused})
				errc <- s.WritePackets(0, []*rtp.Packet{{Payload: []byte("sent 1")}, {Payload: []byte("sent 2")}, {Payload: []byte("sent 3")}})
				<-ctx.Done()
			}
			ts := startTLSServer(t, h, rtsp.ServerConfig{SRTP: true, UDPHost: "127.0.0.1"})
			r, keys := srvSecure(t, ts)
			offer := tcpOffer(0, 1)
			var peer *srvSecurePeer
			if udp {
				peer = newSrvSecurePeer(t)
				offer = peer.offer()
			}
			require.Equal(t, 200, r.setup(0, offer).StatusCode)
			require.Equal(t, 200, r.play().StatusCode)
			s := h.session(t)
			require.Error(t, <-errc, "the batch whose last packet cannot be marshalled")
			require.NoError(t, <-errc)
			var got [][]byte
			if udp {
				got = peer.rtpIn.wait(t, 3, "the second batch")
			} else {
				for range 3 {
					f, err := r.frame()
					require.NoError(t, err)
					require.EqualValues(t, 0, f.ch)
					got = append(got, f.data)
				}
			}
			_, seq0, _ := s.Origin(0)
			ctx := srtp.NewContext(keys[0])
			for i, b := range got[:3] {
				plain, err := ctx.UnprotectRTP(nil, b)
				require.NoError(t, err, "packet %d", i)
				var p rtp.Packet
				require.NoError(t, p.Unmarshal(plain))
				assert.Equal(t, seq0+uint16(i), p.SequenceNumber, "the refused batch used no sequence number")
				assert.Equal(t, fmt.Sprintf("sent %d", i+1), string(p.Payload))
			}
			// Nothing of the failed batch was sent, before or after.
			assert.NoError(t, r.c.SetReadDeadline(time.Now().Add(2*time.Second)))
			assert.Equal(t, 200, r.do("GET_PARAMETER", r.base+"/").StatusCode)
			assert.Empty(t, r.frames)
			if udp {
				assert.Len(t, peer.rtpIn.all(), 3)
			}
			assert.Nil(t, s.Err(), "a refused batch does not end the session")
		})
	}
}

// srvUDPPorts returns the server's UDP pair once the first Serve has bound
// it, and checks that it is consecutive: players send RTCP to the RTP port
// plus one, whatever the reply's second number says (ffmpeg does).
func srvUDPPorts(t *testing.T, srv *rtsp.Server) [2]int {
	t.Helper()
	var ports [2]int
	require.Eventually(t, func() bool {
		ports = srv.UDPPorts()
		return ports[0] != 0
	}, 2*time.Second, time.Millisecond)
	require.Zero(t, ports[0]%2, "the RTP port is even")
	require.Equal(t, ports[0]+1, ports[1], "the RTCP port is the RTP port plus 1")
	return ports
}

// TestServerSRTCPBetweenSetups runs, under -race, the RTCP reader of the UDP
// pair against a session that is still being set up: two tracks share one
// client RTCP port, and reports come from it without pause.
func TestServerSRTCPBetweenSetups(t *testing.T) {
	clock := newSrvClock()
	h := newHandler()
	h.play = srvProducer(5*time.Millisecond, 20)
	ts := startTLSServer(t, h, rtsp.ServerConfig{SRTP: true, UDPHost: "127.0.0.1", SessionTimeout: 10 * time.Second, Now: clock.Now})
	srv := ts.srv
	ports := srvUDPPorts(t, srv)
	r, keys := srvSecure(t, ts)
	p := newSrvSecurePeer(t)
	to := loopback(ports[1])
	send := func(b []byte) {
		_, err := p.rtcp.WriteToUDP(b, to)
		assert.NoError(t, err)
	}

	// The flood: reports under track 0's key, each with a fresh index, and
	// plain ones. Before the address is claimed they are a stranger's;
	// between the claim and the track they meet a session with no context.
	const floodSSRC, probeSSRC = 0x0f100d, 0x9a0be
	// floodWindow is how many of the flood's plain reports may be unread:
	// with the protected ones between them, far fewer datagrams than the
	// smallest default socket buffer holds.
	const floodWindow = 32
	flood := srtp.NewContext(keys[0])
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var sent atomic.Int64
	wg.Go(func() {
		plain := rtsp.ReceiverReport(floodSSRC, nil)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			b := plain
			if i%2 == 0 {
				var err error
				if b, err = flood.ProtectRTCP(nil, plain); err != nil {
					return
				}
			}
			_, _ = p.rtcp.WriteToUDP(b, to)
			sent.Add(1)
			if i%2 == 0 {
				continue
			}
			// The flood goes as fast as the server reads, and no faster:
			// past that the server's socket buffer overflows and the kernel
			// drops datagrams, the test's own single reports among them.
			// Every plain report of the flood is counted, as plain or as a
			// stranger's, and at least half of the strangers (rounded down)
			// are plain ones, since the two kinds alternate.
			for plainSent := uint64(i/2 + 1); ; runtime.Gosched() {
				st := srv.Stats()
				if plainSent <= st.SRTCPPlain+st.UDPStrangers/2+floodWindow {
					break
				}
				select {
				case <-stop:
					return
				default:
				}
			}
		}
	})
	stopped := false
	stopFlood := func() {
		if !stopped {
			stopped = true
			close(stop)
			wg.Wait()
		}
	}
	defer stopFlood()
	flowing := func() {
		t.Helper()
		n := sent.Load()
		require.Eventually(t, func() bool { return sent.Load() > n+50 }, 5*time.Second, time.Millisecond, "the flood goes on")
	}

	flowing()
	require.Equal(t, 200, r.setup(0, p.offer()).StatusCode)
	flowing()
	// Between the SETUPs a report under track 1's key meets track 0's
	// context only. Its SSRC is one that context has never seen: the replay
	// check comes before the tag, and would answer for an SSRC and index
	// the flood had used.
	assert.Zero(t, srv.Stats().SRTCPAuthFailures)
	early := srtp.NewContext(keys[1])
	send(srvProtectRTCP(t, early, rtsp.ReceiverReport(probeSSRC, nil)))
	srvStat(t, srv, "the report under track 1's key before its SETUP", func(st rtsp.ServerStats) bool { return st.SRTCPAuthFailures == 1 })
	require.Equal(t, 200, r.setup(1, p.offer()).StatusCode, "the second track shares the first's ports")
	flowing()
	require.Equal(t, 200, r.play().StatusCode)
	s := h.session(t)
	flowing()
	stopFlood()

	// A marker tells when the reader has gone through the flood: the last
	// flood report again is a replay, counted once.
	clients := srvContexts(keys)
	marker := srvProtectRTCP(t, clients[0], rtsp.ReceiverReport(1, nil))
	send(marker)
	replays := srv.Stats().SRTCPReplays
	require.Zero(t, replays, "the flood never repeated a report")
	send(marker)
	srvStat(t, srv, "the flood is read", func(st rtsp.ServerStats) bool { return st.SRTCPReplays == 1 })
	st := srv.Stats()
	assert.Equal(t, uint64(1), st.SRTCPAuthFailures, "only the report sent between the SETUPs failed authentication")
	assert.NotZero(t, st.SRTCPPlain, "the flood's plain reports")

	// After PLAY a report under either key is a sign of life. Each is
	// followed by itself: once that replay is counted, the report before it
	// has been read.
	for tr, ctx := range clients {
		clock.add(8 * time.Second) // within the timeout of the last sign of life, beyond the one before
		srvAlive(t, r, srv, s)
		report := srvProtectRTCP(t, ctx, rtsp.ReceiverReport(uint32(2+tr), nil))
		send(report)
		send(report)
		want := uint64(2 + tr)
		srvStat(t, srv, "a report under a track's key", func(st rtsp.ServerStats) bool { return st.SRTCPReplays == want })
	}
	clock.add(8 * time.Second)
	srvAlive(t, r, srv, s)
	assert.Equal(t, uint64(1), srv.Stats().SRTCPAuthFailures)
	assert.Zero(t, srv.Stats().Timeouts)
	// And without one the session ends.
	clock.add(8 * time.Second)
	srvExpired(t, r, s, "the session times out once the reports stop")
	assert.Equal(t, uint64(1), srv.Stats().Timeouts)
}

// srvInboundRows are the RTCP packets of TestServerSRTCPInbound that are
// dropped, with the one counter each moves (none, for an empty datagram). ctx is the client's context and
// has protected nothing yet; mirror is a second receiver under the same key,
// which shows what the server's context says of a packet.
type srvInboundRow struct {
	name string
	pkt  []byte
	want func(st *rtsp.ServerStats)
}

func srvInboundRows(t *testing.T, key srtp.Keys, ctx *srtp.Context, udp bool) (accepted []byte, rows []srvInboundRow) {
	t.Helper()
	const ssrc = 0x51c0de
	mirror := srtp.NewContext(key)
	accepted = srvProtectRTCP(t, ctx, rtsp.ReceiverReport(ssrc, nil)) // index 0
	_, err := mirror.UnprotectRTCP(nil, accepted)
	require.NoError(t, err)

	flipped := srvProtectRTCP(t, ctx, rtsp.ReceiverReport(ssrc, []rtsp.ReportBlock{{SSRC: 1}})) // index 1
	flipped[13] ^= 0x04                                                                         // one bit of the encrypted report block
	_, err = mirror.UnprotectRTCP(nil, flipped)
	require.ErrorIs(t, err, srtp.ErrAuth)

	short := rtsp.ReceiverReport(ssrc, nil)
	require.Len(t, short, 8)
	_, err = mirror.UnprotectRTCP(nil, short)
	require.ErrorIs(t, err, srtp.ErrMalformed, "8 bytes are shorter than any SRTCP packet")

	// A plain RR with one report block is 32 bytes. Read as SRTCP its last
	// 14 are the E flag and index, then the tag: bytes 18 to 21, the low
	// half of the highest sequence number and the high half of the jitter,
	// are index 0, which this SSRC has used.
	old := rtsp.ReceiverReport(ssrc, []rtsp.ReportBlock{{SSRC: 1, HighestSeq: 0x12340000, Jitter: 0x0000abcd}})
	require.Len(t, old, 32)
	_, err = mirror.UnprotectRTCP(nil, old)
	require.ErrorIs(t, err, srtp.ErrReplay, "the plain report reads as a replay")

	rows = []srvInboundRow{
		{"one flipped bit", flipped, func(st *rtsp.ServerStats) { st.SRTCPAuthFailures++ }},
		{"the accepted report again", accepted, func(st *rtsp.ServerStats) { st.SRTCPReplays++ }},
		// An empty frame on the RTCP channel is no report. An empty datagram
		// is a NAT punch and is ignored: the row after it, which is counted
		// alone, shows that it moved nothing.
		{"an empty packet", []byte{}, func(st *rtsp.ServerStats) {
			if !udp {
				st.ProtocolErrors++
			}
		}},
		{"7 random bytes", []byte{0x91, 0x3c, 0x07, 0xee, 0x52, 0xa8, 0x19}, func(st *rtsp.ServerStats) { st.ProtocolErrors++ }},
		{"a plain empty RR", short, func(st *rtsp.ServerStats) { st.SRTCPPlain++ }},
		{"a plain RR whose tail reads as an old index", old, func(st *rtsp.ServerStats) { st.SRTCPPlain++ }},
	}
	return accepted, rows
}

// srvCounters is the part of the stats the inbound rule moves.
func srvCounters(st rtsp.ServerStats) rtsp.ServerStats {
	return rtsp.ServerStats{
		ProtocolErrors: st.ProtocolErrors, UDPStrangers: st.UDPStrangers, Timeouts: st.Timeouts,
		SRTCPAuthFailures: st.SRTCPAuthFailures, SRTCPReplays: st.SRTCPReplays, SRTCPPlain: st.SRTCPPlain,
	}
}

func TestServerSRTCPInbound(t *testing.T) {
	clock := newSrvClock()
	h := newHandler()
	h.play = srvProducer(5*time.Millisecond, 20)
	ts := startTLSServer(t, h, rtsp.ServerConfig{SRTP: true, UDPHost: "127.0.0.1", SessionTimeout: 10 * time.Second, Now: clock.Now})
	srv := ts.srv
	ports := srvUDPPorts(t, srv)
	to := loopback(ports[1])

	// udpSession sets up track 0 over UDP and plays.
	udpSession := func(t *testing.T) (*raw, *srvSecurePeer, srtp.Keys, *rtsp.ServerSession) {
		t.Helper()
		r, keys := srvSecure(t, ts)
		p := newSrvSecurePeer(t)
		require.Equal(t, 200, r.setup(0, p.offer()).StatusCode)
		require.Equal(t, 200, r.play().StatusCode)
		return r, p, keys[0], h.session(t)
	}
	// playsOn checks that media still arrives and unprotects.
	playsOn := func(t *testing.T, in *srvSink, ctx *srtp.Context, s *rtsp.ServerSession) {
		t.Helper()
		got := in.wait(t, len(in.all())+2, "the session plays on")
		_, err := ctx.UnprotectRTP(nil, got[len(got)-1])
		require.NoError(t, err)
		require.Nil(t, s.Err())
	}

	t.Run("only an authenticated report is a sign of life", func(t *testing.T) {
		r, p, key, s := udpSession(t)
		ctx := srtp.NewContext(key)
		base := srvCounters(srv.Stats())
		// A protected receiver report every 4 s keeps the session alive
		// past 30 s. Each is followed by itself: once that replay is
		// counted, the report before it has been read.
		for i := range 8 {
			clock.add(4 * time.Second)
			srvAlive(t, r, srv, s)
			report := srvProtectRTCP(t, ctx, rtsp.ReceiverReport(7, nil))
			for range 2 {
				_, err := p.rtcp.WriteToUDP(report, to)
				require.NoError(t, err)
			}
			want := base.SRTCPReplays + uint64(i) + 1
			srvStat(t, srv, "a protected report", func(st rtsp.ServerStats) bool { return st.SRTCPReplays == want })
		}
		clock.add(4 * time.Second)
		srvAlive(t, r, srv, s)
		playsOn(t, p.rtpIn, ctx, s)
		st := srvCounters(srv.Stats())
		assert.Equal(t, base.SRTCPAuthFailures, st.SRTCPAuthFailures)
		assert.Equal(t, base.SRTCPPlain, st.SRTCPPlain)
		assert.Equal(t, base.Timeouts, st.Timeouts)

		// Then plain receiver reports only: counted, and no sign of life.
		plain := rtsp.ReceiverReport(7, []rtsp.ReportBlock{{SSRC: 1}})
		// The last sign of life was 4 s ago: at 6 and 8 s the session is
		// within its 10 s, at 10 s it is not, although a plain report came
		// every 2 s.
		// The third report is read while the session is still within its
		// timeout, and only then does the clock pass it: past the timeout the
		// session ends at its connection's next read deadline, poke or not,
		// and a report read after that would be a stranger's.
		for i := range 3 {
			if i < 2 {
				clock.add(2 * time.Second)
			}
			_, err := p.rtcp.WriteToUDP(plain, to)
			require.NoError(t, err)
			want := base.SRTCPPlain + uint64(i) + 1
			srvStat(t, srv, "a plain report", func(st rtsp.ServerStats) bool { return st.SRTCPPlain == want })
			if i < 2 {
				srvAlive(t, r, srv, s)
			}
		}
		clock.add(2 * time.Second)
		srvExpired(t, r, s, "plain reports do not keep the session alive")
		assert.Equal(t, base.Timeouts+1, srv.Stats().Timeouts)
		assert.True(t, r.eof(2*time.Second))
	})

	// SDES gives both ends one key, so the server's own context unprotects
	// what it protected: its sender reports, sent back to it from the
	// client's RTCP address with the fresh index each carries, must not hold
	// the session open.
	t.Run("a reflected sender report is no sign of life", func(t *testing.T) {
		r, p, key, s := udpSession(t)
		mirror := srtp.NewContext(key)
		base := srvCounters(srv.Stats())
		seen := 0
		// The last sign of life was the PLAY: at 4 and 8 s the session is
		// within its 10 s, at 12 s it is not, although one of the server's
		// own reports came back at 4 s and twice at 8 s. The last is read
		// before the clock passes the timeout: past it the session ends at
		// its connection's next read deadline, poke or not.
		for i := range 3 {
			if i < 2 {
				clock.add(4 * time.Second)
			}
			got := p.rtcpIn.wait(t, seen+1, "the server's next sender report")
			seen = len(got)
			sr := got[seen-1]
			_, err := mirror.UnprotectRTCP(nil, sr)
			require.NoError(t, err, "the report is the server's, whole and never seen")
			_, err = p.rtcp.WriteToUDP(sr, to)
			require.NoError(t, err)
			want := base
			want.SRTCPAuthFailures += uint64(i) + 1
			srvStat(t, srv, "a reflected sender report", func(st rtsp.ServerStats) bool {
				got := srvCounters(st)
				got.ProtocolErrors = base.ProtocolErrors // the pokes
				return got == want
			})
			if i < 2 {
				srvAlive(t, r, srv, s)
			}
		}
		clock.add(4 * time.Second)
		srvExpired(t, r, s, "the server's own reports do not keep the session alive")
		assert.Equal(t, base.Timeouts+1, srv.Stats().Timeouts)
		assert.True(t, r.eof(2*time.Second))
	})

	t.Run("udp", func(t *testing.T) {
		r, p, key, s := udpSession(t)
		ctx := srtp.NewContext(key)
		accepted, rows := srvInboundRows(t, key, ctx, true)
		want := srvCounters(srv.Stats())
		step := func(name string, from *net.UDPConn, pkt []byte, move func(*rtsp.ServerStats)) {
			t.Helper()
			_, err := from.WriteToUDP(pkt, to)
			require.NoError(t, err, name)
			move(&want)
			srvStat(t, srv, name, func(st rtsp.ServerStats) bool { return srvCounters(st) == want })
			playsOn(t, p.rtpIn, ctx, s)
		}
		_, err := p.rtcp.WriteToUDP(accepted, to)
		require.NoError(t, err)
		for _, row := range rows {
			step(row.name, p.rtcp, row.pkt, row.want)
		}
		// From another address nothing is unprotected: a stranger's.
		stranger, err := net.ListenUDP("udp", loopback(0))
		require.NoError(t, err)
		defer stranger.Close()
		step("a protected report from another address", stranger,
			srvProtectRTCP(t, ctx, rtsp.ReceiverReport(7, nil)), func(st *rtsp.ServerStats) { st.UDPStrangers++ })
		step("the accepted report from another address", stranger, accepted, func(st *rtsp.ServerStats) { st.UDPStrangers++ })
		// The context is where it was: the next report is accepted, and
		// then is a replay.
		next := srvProtectRTCP(t, ctx, rtsp.ReceiverReport(7, nil))
		_, err = p.rtcp.WriteToUDP(next, to)
		require.NoError(t, err)
		step("the next report again", p.rtcp, next, func(st *rtsp.ServerStats) { st.SRTCPReplays++ })
		assert.Equal(t, 200, r.do("GET_PARAMETER", r.base+"/").StatusCode)
	})

	t.Run("interleaved", func(t *testing.T) {
		r, keys := srvSecure(t, ts)
		require.Equal(t, 200, r.setup(0, tcpOffer(0, 1)).StatusCode)
		require.Equal(t, 200, r.play().StatusCode)
		s := h.session(t)
		ctx := srtp.NewContext(keys[0])
		accepted, rows := srvInboundRows(t, keys[0], ctx, false)
		frame := func(ch byte, b []byte) {
			r.writeRaw(string(append([]byte{'$', ch, byte(len(b) >> 8), byte(len(b))}, b...)))
		}
		want := srvCounters(srv.Stats())
		frame(1, accepted)
		for _, row := range rows {
			frame(1, row.pkt)
			row.want(&want)
			srvStat(t, srv, row.name, func(st rtsp.ServerStats) bool { return srvCounters(st) == want })
		}
		// The server's own sender report, sent back on the RTCP channel: the
		// one key unprotects it, and it is refused.
		for {
			f, err := r.frame()
			require.NoError(t, err)
			if f.ch == 1 {
				_, err = srtp.NewContext(keys[0]).UnprotectRTCP(nil, f.data)
				require.NoError(t, err, "the report is the server's, whole")
				frame(1, f.data)
				break
			}
		}
		want.SRTCPAuthFailures++
		srvStat(t, srv, "a reflected sender report", func(st rtsp.ServerStats) bool { return srvCounters(st) == want })
		// On another channel nothing is judged.
		frame(0, accepted)
		frame(5, accepted)
		next := srvProtectRTCP(t, ctx, rtsp.ReceiverReport(7, nil))
		frame(1, next)
		frame(1, next)
		want.SRTCPReplays++
		srvStat(t, srv, "the next report again", func(st rtsp.ServerStats) bool { return srvCounters(st) == want })
		// The session plays on: a frame still unprotects.
		for {
			f, err := r.frame()
			require.NoError(t, err)
			if f.ch == 0 {
				_, err = ctx.UnprotectRTP(nil, f.data)
				require.NoError(t, err)
				break
			}
		}
		assert.Nil(t, s.Err())
	})
}

// TestServerSRTPUDPPlayer plays a UDP SRTP session as ffmpeg was measured
// to play one over UDP (Task 0, P1 and P2: over rtsps:// ffmpeg itself never
// uses UDP): header-only RTP and plain RTCP punches at SETUP, plain
// receiver reports later, and a GET_PARAMETER every half timeout, which is
// what keeps the session alive.
func TestServerSRTPUDPPlayer(t *testing.T) {
	const timeout = 4 * time.Second
	// A 76-byte RR + SDES, as ffmpeg sends: one report block, then a chunk
	// with a CNAME of 32 characters.
	rrSDES := func(ssrc uint32) []byte {
		b := rtsp.ReceiverReport(ssrc, []rtsp.ReportBlock{{SSRC: 1, HighestSeq: 40, Jitter: 3}})
		cname := "Lavf-player@" + strings.Repeat("x", 20)
		sdes := make([]byte, 44)
		sdes[0], sdes[1], sdes[3] = 0x81, 202, 10
		binary.BigEndian.PutUint32(sdes[4:], ssrc)
		sdes[8], sdes[9] = 1, byte(len(cname))
		copy(sdes[10:], cname)
		return append(b, sdes...)
	}
	require.Len(t, rrSDES(1), 76)
	require.True(t, srvPlainCompound(rrSDES(1)))

	type player struct {
		srv    *rtsp.Server
		clock  *srvClock
		r      *raw
		s      *rtsp.ServerSession
		peers  [2]*srvSecurePeer
		ctx    []*srtp.Context
		ports  [2]int
		base   rtsp.ServerStats
		punchs uint64
	}
	start := func(t *testing.T) *player {
		t.Helper()
		pl := &player{clock: newSrvClock()}
		h := newHandler()
		h.play = srvProducer(2*time.Millisecond, 10)
		ts := startTLSServer(t, h, rtsp.ServerConfig{SRTP: true, UDPHost: "127.0.0.1", SessionTimeout: timeout, Now: pl.clock.Now})
		pl.srv = ts.srv
		pl.ports = srvUDPPorts(t, pl.srv)
		var keys []srtp.Keys
		pl.r, keys = srvSecure(t, ts)
		pl.ctx = srvContexts(keys)
		pl.base = srvCounters(pl.srv.Stats())
		for tr := range 2 {
			p := newSrvSecurePeer(t)
			pl.peers[tr] = p
			resp := pl.r.setup(tr, fmt.Sprintf("RTP/AVP/UDP;unicast;client_port=%d-%d", p.ports()[0], p.ports()[1]))
			require.Equal(t, 200, resp.StatusCode)
			reply, err := rtsp.ParseTransport(resp.Header.Get("Transport"))
			require.NoError(t, err)
			assert.Equal(t, "RTP/AVP/UDP", reply.Protocol)
			assert.Equal(t, pl.ports, reply.ServerPort, "server_port is the server's consecutive pair")
			assert.Contains(t, resp.Header.Get("Session"), ";timeout=4")
			// The punches: a 12-byte RTP header (pt 0, seq 0) to the RTP
			// port, an 8-byte RR to the first server port plus 1.
			_, err = p.rtp.WriteToUDP([]byte{0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, loopback(reply.ServerPort[0]))
			require.NoError(t, err)
			_, err = p.rtcp.WriteToUDP(rtsp.ReceiverReport(0, nil), loopback(reply.ServerPort[0]+1))
			require.NoError(t, err)
			pl.punchs++
			want := pl.base
			want.SRTCPPlain += pl.punchs
			srvStat(t, pl.srv, "a punch RR is plain, and the RTP punch moves no counter", func(st rtsp.ServerStats) bool {
				return srvCounters(st) == want
			})
		}
		require.Equal(t, 200, pl.r.play().StatusCode)
		pl.s = h.session(t)
		assert.True(t, pl.s.UDP())
		assert.True(t, pl.s.SRTP())
		return pl
	}
	report := func(t *testing.T, pl *player, n uint64) {
		t.Helper()
		_, err := pl.peers[0].rtcp.WriteToUDP(rrSDES(0xff17), loopback(pl.ports[1]))
		require.NoError(t, err)
		want := pl.base.SRTCPPlain + pl.punchs + n
		srvStat(t, pl.srv, "a plain RR + SDES is counted", func(st rtsp.ServerStats) bool { return st.SRTCPPlain == want })
	}
	// unprotects checks everything the client got so far.
	unprotects := func(t *testing.T, pl *player) {
		t.Helper()
		for tr, p := range pl.peers {
			media := p.rtpIn.wait(t, 20, "media arrives")
			for i, b := range media {
				_, err := pl.ctx[tr].UnprotectRTP(nil, b)
				require.NoError(t, err, "track %d packet %d", tr, i)
			}
			reports := p.rtcpIn.wait(t, 1, "a sender report arrives")
			for i, b := range reports {
				plain, err := pl.ctx[tr].UnprotectRTCP(nil, b)
				require.NoError(t, err, "track %d report %d", tr, i)
				require.Len(t, rtsp.ParseSenderReports(plain), 1)
			}
		}
	}

	t.Run("requests keep it alive", func(t *testing.T) {
		pl := start(t)
		// 30 s of clock: a GET_PARAMETER every 2.05 s, an RR + SDES every 7 s.
		const getEvery, reportEvery, length = 2050 * time.Millisecond, 7 * time.Second, 30 * time.Second
		var at time.Duration
		reports := uint64(0)
		for nextGet, nextReport := getEvery, reportEvery; min(nextGet, nextReport) <= length; {
			if nextGet <= nextReport {
				pl.clock.add(nextGet - at)
				at = nextGet
				nextGet += getEvery
				require.Equal(t, 200, pl.r.do("GET_PARAMETER", pl.r.base+"/").StatusCode)
				continue
			}
			pl.clock.add(nextReport - at)
			at = nextReport
			nextReport += reportEvery
			reports++
			report(t, pl, reports)
		}
		pl.clock.add(length - at)
		require.EqualValues(t, 4, reports)
		st := pl.srv.Stats()
		assert.Equal(t, pl.base.ProtocolErrors, st.ProtocolErrors)
		assert.Zero(t, st.SRTCPAuthFailures)
		assert.Zero(t, st.SRTCPReplays)
		assert.Zero(t, st.UDPStrangers)
		assert.Equal(t, pl.base.SRTCPPlain+pl.punchs+reports, st.SRTCPPlain, "one per punch and per report")
		srvAlive(t, pl.r, pl.srv, pl.s)
		assert.Zero(t, pl.srv.Stats().Timeouts)
		unprotects(t, pl)
	})

	t.Run("plain reports alone do not", func(t *testing.T) {
		pl := start(t)
		// A plain report each second, no request: at 3.9 s the session is
		// still within its timeout, at 4.5 s it is not, although a fourth
		// report came at 3.9 s.
		for i := range 3 {
			pl.clock.add(time.Second)
			report(t, pl, uint64(i)+1)
		}
		pl.clock.add(900 * time.Millisecond)
		srvAlive(t, pl.r, pl.srv, pl.s)
		// Everything that needs the session alive happens before the clock
		// passes the timeout: once it has, the session ends at its
		// connection's next read deadline, which may be at once.
		unprotects(t, pl)
		report(t, pl, 4)
		pl.clock.add(600 * time.Millisecond)
		srvExpired(t, pl.r, pl.s, "the session ends with the timeout")
		assert.Equal(t, uint64(1), pl.srv.Stats().Timeouts)
		assert.Zero(t, pl.srv.Stats().SRTCPAuthFailures)
	})
}

// srvTranscript plays 50 packets over the interleaved channel of the plain
// listener at addr and returns every byte the server sent, with what is
// random by design made equal: the session id, the SSRCs, the RTP origins
// (first sequence numbers and timestamp bases), the SDP's o= line, and the
// listener's own address.
func srvTranscript(t *testing.T, addr string) []byte {
	t.Helper()
	c, err := (&net.Dialer{Timeout: 2 * time.Second}).Dial("tcp", addr)
	require.NoError(t, err)
	defer c.Close()
	var all bytes.Buffer
	r := &raw{t: t, c: c, br: bufio.NewReaderSize(io.TeeReader(c, &all), 1<<16), base: "rtsp://" + addr + "/live/cam"}
	require.Equal(t, 200, r.do("OPTIONS", "*").StatusCode)
	require.Equal(t, 200, srvDescribe(r).StatusCode)
	require.Equal(t, 200, r.setup(0, tcpOffer(0, 1)).StatusCode)
	require.Equal(t, 200, r.setup(1, tcpOffer(2, 3)).StatusCode)
	require.Equal(t, 200, r.play().StatusCode)
	for range 50 {
		_, err := r.frame()
		require.NoError(t, err)
	}
	require.Equal(t, 200, r.do("GET_PARAMETER", r.base+"/").StatusCode)
	require.Equal(t, 200, r.do("TEARDOWN", r.base+"/").StatusCode)
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, err = io.Copy(io.Discard, r.br)
	require.NoError(t, err, "the server closes after TEARDOWN")

	text := func(b []byte) []byte {
		b = bytes.ReplaceAll(b, []byte(addr), []byte("ADDR"))
		b = bytes.ReplaceAll(b, []byte(r.session), []byte("SESSION"))
		b = regexp.MustCompile(`ssrc=[0-9A-F]{8}`).ReplaceAll(b, []byte("ssrc=SSRC"))
		b = regexp.MustCompile(`seq=\d+;rtptime=\d+`).ReplaceAll(b, []byte("seq=SEQ;rtptime=TIME"))
		// The o= line carries a random id of varying length: the line goes,
		// and the body's length is counted without it.
		if o := regexp.MustCompile(`(?m)^o=[^\r\n]*\r\n`).Find(b); o != nil {
			m := regexp.MustCompile(`Content-Length: (\d+)`).FindSubmatch(b)
			require.NotNil(t, m)
			n, err := strconv.Atoi(string(m[1]))
			require.NoError(t, err)
			b = bytes.Replace(b, o, nil, 1)
			b = bytes.Replace(b, m[0], fmt.Appendf(nil, "Content-Length: %d", n-len(o)), 1)
		}
		return b
	}
	var out []byte
	type origin struct {
		seq uint16
		ts  uint32
		ok  bool
	}
	var origins [2]origin
	frames := 0
	for b := all.Bytes(); len(b) > 0; {
		if b[0] == '$' {
			n := int(binary.BigEndian.Uint16(b[2:]))
			f := bytes.Clone(b[:4+n])
			b = b[4+n:]
			require.Contains(t, []byte{0, 2}, f[1], "only RTP frames are sent")
			require.GreaterOrEqual(t, n, 12)
			o := &origins[f[1]/2]
			if !o.ok {
				*o = origin{binary.BigEndian.Uint16(f[6:]), binary.BigEndian.Uint32(f[8:]), true}
			}
			binary.BigEndian.PutUint16(f[6:], binary.BigEndian.Uint16(f[6:])-o.seq)
			binary.BigEndian.PutUint32(f[8:], binary.BigEndian.Uint32(f[8:])-o.ts)
			binary.BigEndian.PutUint32(f[12:], 0) // the SSRC
			out = append(out, f...)
			frames++
			continue
		}
		end := bytes.Index(b, []byte("\r\n\r\n"))
		require.GreaterOrEqual(t, end, 0)
		end += 4
		if m := regexp.MustCompile(`Content-Length: (\d+)`).FindSubmatch(b[:end]); m != nil {
			n, err := strconv.Atoi(string(m[1]))
			require.NoError(t, err)
			end += n
		}
		out = append(out, text(b[:end])...)
		b = b[end:]
	}
	require.Equal(t, 50, frames)
	return out
}

// TestServerSRTPOffIdentical checks that ServerConfig.SRTP changes nothing
// on the plain listener: its bytes are those of a server without it.
func TestServerSRTPOffIdentical(t *testing.T) {
	play := func(ctx context.Context, s *rtsp.ServerSession) {
		for i := range 25 {
			for tr := range 2 {
				_, _, base := s.Origin(tr)
				p := &rtp.Packet{
					Header:  rtp.Header{Timestamp: base + uint32(i)*3000, Marker: i%2 == 0},
					Payload: fmt.Appendf(nil, "track %d packet %d", tr, i),
				}
				if s.WritePackets(tr, []*rtp.Packet{p}) != nil {
					return
				}
			}
		}
		<-ctx.Done()
	}
	on, off := newHandler(), newHandler()
	on.play, off.play = play, play
	with := startTLSServer(t, on, rtsp.ServerConfig{SRTP: true, UDPHost: "127.0.0.1"})
	_, without := startServer(t, off, rtsp.ServerConfig{UDPHost: "127.0.0.1"})
	got, want := srvTranscript(t, with.plain), srvTranscript(t, without)
	assert.Equal(t, string(want), string(got))
	assert.Equal(t, 2, bytes.Count(got, []byte(" RTP/AVP ")))
	assert.Equal(t, 2, bytes.Count(got, []byte("Transport: RTP/AVP/TCP;unicast;interleaved=")))
	assert.NotContains(t, string(got), "crypto")
	assert.NotContains(t, string(got), "SAVP")
	assert.Contains(t, string(got), "track 1 packet 24", "plain RTP")
	assert.Equal(t, rtsp.ServerStats{}, srvCounters(with.srv.Stats()))
}

// srvLoopHandler serves h264_aac.ts as a live stream: the fixture looped at
// real time with continuing timestamps, a sender report per track each
// second, and the video packetised to payloads of mtu bytes.
type srvLoopHandler struct {
	video, audio rtsptest.TrackSource
	mtu          int
	sessions     chan *rtsp.ServerSession
	videoPackets atomic.Int64
}

func newSrvLoopHandler(t *testing.T, mtu int) *srvLoopHandler {
	t.Helper()
	src := fixture(t)
	return &srvLoopHandler{video: src[0], audio: src[1], mtu: mtu, sessions: make(chan *rtsp.ServerSession, 16)}
}

func (f *srvLoopHandler) Describe(path string) ([]rtsp.TrackDesc, bool) {
	if path != "live/cam" {
		return nil, false
	}
	return []rtsp.TrackDesc{
		{Codec: rtsp.CodecH264, Payload: 96, ClockRate: 90000, ParamSets: f.video.ParamSets},
		{
			Codec: rtsp.CodecAAC, Payload: 98, ClockRate: f.audio.ClockRate,
			Channels: int(f.audio.AAC.Config[1]>>3) & 0xf, AAC: f.audio.AAC,
		},
	}, true
}

func (f *srvLoopHandler) Play(ctx context.Context, s *rtsp.ServerSession) {
	f.sessions <- s
	vssrc, _, vbase := s.Origin(0)
	assrc, _, abase := s.Origin(1)
	rate := float64(f.audio.ClockRate)
	// One loop is as long as the longer track, in whole AAC frames, so that
	// neither track's timestamps step back where the fixture starts again.
	var videoEnd, audioEnd uint32
	for _, au := range f.video.AUs {
		videoEnd = max(videoEnd, au.TS+3600)
	}
	for _, au := range f.audio.AUs {
		audioEnd = max(audioEnd, au.TS+uint32(len(au.Frames))*1024)
	}
	loopSamples := max(audioEnd, uint32(float64(videoEnd)/90000*rate))
	loopSamples = (loopSamples + 1023) / 1024 * 1024
	loopSecs := float64(loopSamples) / rate
	loopTicks := uint32(loopSecs * 90000)
	pk := rtsp.NewH264Packetizer(f.mtu)
	start := time.Now()
	var lastSR time.Time
	var sent, octets [2]uint32
	for loop := 0; ; loop++ {
		vOff, aOff := uint32(loop)*loopTicks, uint32(loop)*loopSamples
		vi, ai := 0, 0
		for vi < len(f.video.AUs) || ai < len(f.audio.AUs) {
			vt, at := 1e9, 1e9
			if vi < len(f.video.AUs) {
				vt = float64(f.video.AUs[vi].TS) / 90000
			}
			if ai < len(f.audio.AUs) {
				at = float64(f.audio.AUs[ai].TS) / rate
			}
			var track int
			var ps []*rtp.Packet
			if vt <= at {
				au := f.video.AUs[vi]
				vi++
				pls := pk.Packetize(au.NALUs)
				for i, pl := range pls {
					ps = append(ps, &rtp.Packet{Header: rtp.Header{Timestamp: vbase + vOff + au.TS, Marker: i == len(pls)-1}, Payload: pl})
				}
			} else {
				au := f.audio.AUs[ai]
				ai++
				track = 1
				ps = rtsp.PacketizeAAC(au.Frames, abase+aOff+au.TS, 1024, 1200+12, *f.audio.AAC)
			}
			due := start.Add(time.Duration((float64(loop)*loopSecs + min(vt, at)) * float64(time.Second)))
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(due)):
			}
			if now := time.Now(); now.Sub(lastSR) >= time.Second {
				lastSR = now
				el := now.Sub(start).Seconds()
				if s.WriteRTCP(0, rtsp.BuildSenderReport(vssrc, now, vbase+uint32(el*90000), sent[0], octets[0])) != nil ||
					s.WriteRTCP(1, rtsp.BuildSenderReport(assrc, now, abase+uint32(el*rate), sent[1], octets[1])) != nil {
					return
				}
			}
			if s.WritePackets(track, ps) != nil {
				return
			}
			for _, p := range ps {
				sent[track]++
				octets[track] += uint32(len(p.Payload))
			}
			if track == 0 {
				f.videoPackets.Add(int64(len(ps)))
			}
		}
	}
}

// srvPeerDeadline bounds every ffmpeg and ffprobe run of these tests: with
// a key it cannot use, ffmpeg waits past -t for ever.
const srvPeerDeadline = 30 * time.Second

// srvFFmpeg runs ffmpeg -xerror on url for secs seconds of media, decoding
// to the null muxer, and returns the video frames it wrote. The process is
// killed at the deadline, which fails the test.
func srvFFmpeg(t *testing.T, ffmpeg string, transport, url string, secs int) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), srvPeerDeadline)
	defer cancel()
	args := []string{"-nostdin", "-v", "error", "-xerror", "-progress", "pipe:1", "-nostats"}
	if transport != "" {
		args = append(args, "-rtsp_transport", transport)
	}
	args = append(args, "-i", url, "-t", strconv.Itoa(secs), "-f", "null", "-")
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	cmd.WaitDelay = 2 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, ctx.Err(), "ffmpeg was killed at its %v deadline: %s", srvPeerDeadline, stderr.String())
	require.NoError(t, err, "ffmpeg: %s", stderr.String())
	assert.Empty(t, stderr.String(), "ffmpeg reported errors")
	frames := regexp.MustCompile(`(?m)^frame=\s*(\d+)`).FindAllSubmatch(out, -1)
	require.NotEmpty(t, frames, "ffmpeg reported no progress")
	n, err := strconv.Atoi(string(frames[len(frames)-1][1]))
	require.NoError(t, err)
	return n
}

// TestServerSRTPWrapFFmpeg starts every track just below the sequence
// number wrap, where the server never draws one: ffmpeg must follow the
// sender's rollover counter to 1 and decode on. It runs interleaved, so no
// packet is lost near the wrap (R-P8 is about that loss, and is the
// server's draw, not this test).
func TestServerSRTPWrapFFmpeg(t *testing.T) {
	ffmpeg := requirePeer(t, "ffmpeg", "tls")
	const first = 65000
	rtsp.ServerSetSRTPFirstSeq(t, first)
	// Payloads of 120 bytes: the fixture then is over 1500 video packets in
	// 8 s, so the wrap, 536 packets in, comes in the first seconds.
	h := newSrvLoopHandler(t, 120)
	ts := startTLSServer(t, h, rtsp.ServerConfig{SRTP: true})
	frames := srvFFmpeg(t, ffmpeg, "tcp", "rtsps://"+ts.addr+"/live/cam", 8)
	assert.GreaterOrEqual(t, frames, 150, "video frames decoded")
	s := <-h.sessions
	assert.True(t, s.SRTP())
	_, seq, _ := s.Origin(0)
	assert.EqualValues(t, first, seq)
	assert.Greater(t, h.videoPackets.Load(), int64(1500), "the video track went far past the wrap")
	assert.Equal(t, rtsp.ServerStats{}, srvCounters(ts.srv.Stats()))
}

// srvTLSTap is a relay in front of a server's TLS listener that ends TLS on
// both sides and records what the clients send: the requests of a peer
// whose TLS connection a test cannot read, as the server sees them.
type srvTLSTap struct {
	addr string
	mu   sync.Mutex
	sent bytes.Buffer
}

func (p *srvTLSTap) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sent.Write(b)
}

// setups returns the Transport header of every SETUP seen.
func (p *srvTLSTap) setups() []string {
	p.mu.Lock()
	all := p.sent.String()
	p.mu.Unlock()
	var out []string
	for req := range strings.SplitSeq(all, "\r\n\r\n") {
		if !strings.HasPrefix(req, "SETUP ") {
			continue
		}
		for line := range strings.SplitSeq(req, "\r\n") {
			if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(k, "Transport") {
				out = append(out, strings.TrimSpace(v))
			}
		}
	}
	return out
}

func newSrvTLSTap(t *testing.T, ts *tlsServer) *srvTLSTap {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	tap := &srvTLSTap{addr: l.Addr().String()}
	serverSide := ts.ca.Server(t)
	clientSide := ts.ca.Client()
	clientSide.ServerName = "127.0.0.1"
	var wg sync.WaitGroup
	var mu sync.Mutex
	var conns []net.Conn
	keep := func(c net.Conn) {
		mu.Lock()
		conns = append(conns, c)
		mu.Unlock()
	}
	wg.Go(func() {
		for {
			nc, err := l.Accept()
			if err != nil {
				return
			}
			keep(nc)
			wg.Go(func() {
				down := tls.Server(nc, serverSide)
				defer down.Close()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				up, err := (&tls.Dialer{Config: clientSide}).DialContext(ctx, "tcp", ts.addr)
				cancel()
				if err != nil {
					return
				}
				keep(up)
				defer up.Close()
				done := make(chan struct{})
				go func() {
					defer close(done)
					_, _ = io.Copy(down, up)
					_ = down.Close()
				}()
				_, _ = io.Copy(up, io.TeeReader(down, tap))
				_ = up.Close()
				<-done
			})
		}
	})
	t.Cleanup(func() {
		_ = l.Close()
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	return tap
}

// TestServerSRTPFFmpeg plays an SRTP server with ffprobe and ffmpeg over
// rtsps://, whatever -rtsp_transport says. All three are interleaved rows:
// ffmpeg never uses UDP for rtsps:// (Task 0, P6), although the server owns
// a pair and would serve it.
func TestServerSRTPFFmpeg(t *testing.T) {
	ffmpeg := requirePeer(t, "ffmpeg", "tls")
	ffprobe := requirePeer(t, "ffprobe", "tls")
	h := newSrvLoopHandler(t, 1200)
	ts := startTLSServer(t, h, rtsp.ServerConfig{SRTP: true, UDPHost: "127.0.0.1"})
	srvUDPPorts(t, ts.srv)
	tap := newSrvTLSTap(t, ts)
	url := "rtsps://" + tap.addr + "/live/cam"

	// interleaved checks what the server saw since the last call: SETUPs
	// that offer RTP/AVP/TCP only, and sessions that are SRTP and not UDP.
	seen := 0
	interleaved := func(t *testing.T, sessions int) {
		t.Helper()
		setups := tap.setups()
		require.Len(t, setups, seen+2*sessions, "two SETUPs for each session")
		for _, offer := range setups[seen:] {
			assert.True(t, strings.HasPrefix(offer, "RTP/AVP/TCP;unicast;interleaved="), "SETUP offered %q", offer)
		}
		seen = len(setups)
		for range sessions {
			select {
			case s := <-h.sessions:
				assert.False(t, s.UDP())
				assert.True(t, s.SRTP())
			case <-time.After(3 * time.Second):
				t.Fatal("a session is missing")
			}
		}
		require.Empty(t, h.sessions, "no other session played")
	}

	for _, transport := range []string{"tcp", "udp", ""} {
		name := transport
		if name == "" {
			name = "no transport named"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), srvPeerDeadline)
			defer cancel()
			args := []string{"-v", "error"}
			if transport != "" {
				args = append(args, "-rtsp_transport", transport)
			}
			args = append(args, "-show_entries", "stream=codec_name", "-of", "csv=p=0", url)
			cmd := exec.CommandContext(ctx, ffprobe, args...)
			cmd.WaitDelay = 2 * time.Second
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			require.NoError(t, ctx.Err(), "ffprobe was killed at its %v deadline: %s", srvPeerDeadline, stderr.String())
			require.NoError(t, err, "ffprobe: %s", stderr.String())
			assert.Equal(t, []string{"h264", "aac"}, strings.Fields(string(out)), "ffprobe: %s", stderr.String())

			frames := srvFFmpeg(t, ffmpeg, transport, url, 4)
			assert.GreaterOrEqual(t, frames, 75, "video frames decoded in 4 s")
			interleaved(t, 2)
		})
	}

	// A longer play ends by -t alone: nothing of the server ends the
	// session before. That is no keep-alive proof, since an interleaved
	// session has no session timeout (TestServerSRTPUDPPlayer is that one).
	t.Run("12 s", func(t *testing.T) {
		start := time.Now()
		frames := srvFFmpeg(t, ffmpeg, "udp", url, 12)
		assert.GreaterOrEqual(t, frames, 250, "video frames decoded in 12 s")
		assert.GreaterOrEqual(t, time.Since(start), 11*time.Second, "the session lasted the whole play")
		interleaved(t, 1)
	})
	st := ts.srv.Stats()
	assert.Zero(t, st.Timeouts)
	assert.Zero(t, st.ProtocolErrors)
	assert.Zero(t, st.TLSHandshakeFailures)
	// ffmpeg sends no RTCP over TCP.
	assert.Zero(t, st.SRTCPAuthFailures)
	assert.Zero(t, st.SRTCPReplays)
	assert.Zero(t, st.SRTCPPlain)
}
