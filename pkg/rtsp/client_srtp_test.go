package rtsp_test

import (
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp/rtsptest"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/tlstest"
)

// The loop lengths of bigSource's tracks, in their clocks.
const (
	clBigVideoLoop = 50 * 1800
	clBigAudioLoop = 50 * 1024
)

// clRTP is what an SRTP run and a plain run of one scripted session must
// agree on. The sequence numbers are left out: an SRTP track starts in the
// lower half of the sequence space.
type clRTP struct {
	TS      uint32
	Marker  bool
	Payload string
}

// clFirstN is how many packets of each track a run is compared on.
const clFirstN = 30

// clFirst reads until both tracks have clFirstN RTP packets and returns the
// first clFirstN of each.
func clFirst(t *testing.T, c *rtsp.Client) [2][]clRTP {
	t.Helper()
	var out [2][]clRTP
	for i, ps := range firstRTP(t, c, clFirstN) {
		for _, p := range ps {
			out[i] = append(out[i], clRTP{TS: p.TS, Marker: p.Marker, Payload: p.Payload})
		}
	}
	return out
}

// clDialErr dials and returns the error Dial must fail with.
func clDialErr(t *testing.T, rawURL string, cfg rtsp.Config) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := rtsp.Dial(ctx, rawURL, cfg)
	if c != nil {
		_ = c.Close()
	}
	require.Error(t, err)
	return err
}

// clConfig is the test config over a transport, trusting ca when it is set.
func clConfig(transport string, ca *tlstest.CA) rtsp.Config {
	cfg := testConfig()
	cfg.Transport = transport
	if ca != nil {
		cfg.TLS = ca.Client()
	}
	return cfg
}

// clSetupProtocols returns the protocol of every SETUP offer the server
// received, in order.
func clSetupProtocols(t *testing.T, s *rtsptest.Server) []string {
	t.Helper()
	trs := setupTransports(t, s)
	out := make([]string, 0, len(trs))
	for _, tr := range trs {
		out = append(out, tr.Protocol)
	}
	return out
}

// TestClientSRTPForms plays the forms of SDES a source writes, over TLS and
// plain, interleaved and over UDP: the packets are those of the plain run.
func TestClientSRTPForms(t *testing.T) {
	ca := tlstest.NewCA(t)
	opt := rtsptest.ServerOptions{Media: bigSource(), Seed: 7, SendRTPInfo: true}
	want := clFirst(t, dial(t, newServer(t, opt).URL("/live/stream"), testConfig()))

	for _, mode := range []string{"sdes", "sdes-avp", "mixed"} {
		for _, tc := range []struct {
			name, transport string
			tls             bool
		}{
			{"tls tcp", "tcp", true},
			{"plain tcp", "tcp", false},
			{"plain udp", "udp", false},
		} {
			t.Run(mode+" "+tc.name, func(t *testing.T) {
				o := opt
				o.SRTP = mode
				cfg := clConfig(tc.transport, nil)
				if tc.tls {
					o.TLS = ca.Server(t)
					cfg = clConfig(tc.transport, ca)
				}
				s := newServer(t, o)
				c := dial(t, s.URL("/live/stream"), cfg)
				for _, m := range c.Description().Media {
					assert.True(t, m.SRTP, "media %d", m.Index)
					assert.Empty(t, m.Reason)
				}
				assert.Equal(t, want, clFirst(t, c))

				profile := "RTP/SAVP"
				if mode == "sdes-avp" {
					profile = "RTP/AVP"
				}
				if tc.transport == "tcp" {
					profile += "/TCP"
				}
				assert.Equal(t, []string{profile, profile}, clSetupProtocols(t, s))
				st := c.Stats()
				assert.Zero(t, st.SRTPAuthFailures)
				assert.Zero(t, st.SRTPReplays)
				assert.Zero(t, st.Dropped)
			})
		}
	}
}

// TestClientSRTPTwinReply checks a source that writes its keys under RTP/AVP
// and answers the RTP/AVP offer of a UDP SETUP with RTP/SAVP, the profile
// its packets are: the media has a key, so the reply is UDP, and the session
// plays with no fallback to TCP.
func TestClientSRTPTwinReply(t *testing.T) {
	opt := rtsptest.ServerOptions{Media: bigSource(), Seed: 7, SendRTPInfo: true}
	want := clFirst(t, dial(t, newServer(t, opt).URL("/live/stream"), testConfig()))
	for _, transport := range []string{"udp", "auto"} {
		t.Run(transport, func(t *testing.T) {
			o := opt
			o.SRTP, o.ReplySAVP = "sdes-avp", true
			s := newServer(t, o)
			c := dial(t, s.URL("/live/stream"), clConfig(transport, nil))
			assert.Equal(t, want, clFirst(t, c))
			trs := setupTransports(t, s)
			require.Len(t, trs, 2, "one SETUP per media, no second session")
			for _, tr := range trs {
				assert.Equal(t, "RTP/AVP", tr.Protocol, "the offer")
				assert.NotZero(t, tr.ClientPort[0], "client_port")
			}
			st := c.Stats()
			assert.Zero(t, st.FallbackTCP)
			assert.Zero(t, st.SRTPAuthFailures)
			assert.Zero(t, st.SRTPReplays)
		})
	}
}

// TestClientSRTPUnusable checks an SDP whose media are all SRTP without a
// key this client can use: nothing is set up.
func TestClientSRTPUnusable(t *testing.T) {
	for _, mode := range []string{"unsupported", "nokey"} {
		for _, transport := range []string{"tcp", "udp"} {
			t.Run(mode+" "+transport, func(t *testing.T) {
				s := newServer(t, rtsptest.ServerOptions{SRTP: mode})
				err := clDialErr(t, s.URL("/live/stream"), clConfig(transport, nil))
				assert.EqualError(t, err, "rtsp: dial: no supported media")
				assert.Len(t, requestsOf(s, "DESCRIBE"), 1)
				assert.Empty(t, requestsOf(s, "SETUP"))
			})
		}
	}
}

// TestClientSRTPWrongKey checks a source that protects under another key
// than its SDP names: no packet is returned, and the session ends at the
// idle timeout with ErrSRTPKey, not ErrIdle.
func TestClientSRTPWrongKey(t *testing.T) {
	for _, transport := range []string{"tcp", "udp"} {
		t.Run(transport, func(t *testing.T) {
			s := newServer(t, rtsptest.ServerOptions{SRTP: "sdes", SRTPWrongKey: true, SRAfter: 100 * time.Millisecond})
			cfg := clConfig(transport, nil)
			// Long enough for a loaded host to deliver one packet that
			// fails: with none the session would end with ErrIdle.
			cfg.IdleTimeout = 2 * time.Second
			c := dial(t, s.URL("/live/stream"), cfg)
			start := time.Now()
			p, err := c.ReadPacket()
			require.ErrorIs(t, err, rtsp.ErrSRTPKey, "packet %+v", p)
			assert.EqualError(t, err, "rtsp: read: srtp: no packet passed authentication")
			assert.Nil(t, p.RTP)
			assert.Nil(t, p.RTCP)
			assert.GreaterOrEqual(t, time.Since(start), 500*time.Millisecond, "the idle timeout ends it")
			st := c.Stats()
			assert.Positive(t, st.SRTPAuthFailures)
			assert.Zero(t, st.SRTPReplays)
			assert.Zero(t, st.Dropped, "nothing unauthenticated reached the RTP parser")
			ok, _ := s.SRTCPFromClient()
			assert.Zero(t, ok, "no report for a track that never authenticated")
		})
	}
}

// clLoopKey identifies a packet of bigSource by its place in the loop.
func clLoopKey(track int, ts0 uint32, p *rtsp.Packet) string {
	loop := uint32(clBigVideoLoop)
	if track == 1 {
		loop = clBigAudioLoop
	}
	return fmt.Sprintf("%d %d %v %s", track, (p.RTP.Timestamp-ts0)%loop, p.RTP.Marker, p.RTP.Payload)
}

// clReadLoop reads RTP until the video track has entered its second loop
// (and, with audioToo, the audio track too) and returns each packet's key.
func clReadLoop(t *testing.T, c *rtsp.Client, audioToo bool) []string {
	t.Helper()
	info := c.RTPInfo()
	require.True(t, info[0].HasTime && info[1].HasTime)
	var keys []string
	var looped [2]bool
	readUntil(t, c, 8*time.Second, func(p rtsp.Packet) bool {
		if p.RTP == nil {
			return false
		}
		ts0 := info[p.Track].RTPTime
		keys = append(keys, clLoopKey(p.Track, ts0, &p))
		off := p.RTP.Timestamp - ts0
		looped[p.Track] = looped[p.Track] || (off < 1<<31 && off >= []uint32{clBigVideoLoop, clBigAudioLoop}[p.Track])
		return looped[0] && (looped[1] || !audioToo)
	})
	return keys
}

// TestClientSRTPTamper flips a bit in one packet of five: each is dropped
// and counted, nothing that is returned differs from the source, and the
// session reads on past the end of the clip.
func TestClientSRTPTamper(t *testing.T) {
	opt := rtsptest.ServerOptions{Media: bigSource(), Seed: 9, SendRTPInfo: true}
	source := map[string]bool{}
	for _, k := range clReadLoop(t, dial(t, newServer(t, opt).URL("/live/stream"), testConfig()), true) {
		source[k] = true
	}

	for _, transport := range []string{"tcp", "udp"} {
		t.Run(transport, func(t *testing.T) {
			o := opt
			o.SRTP, o.SRTPTamper = "sdes", 0.2
			s := newServer(t, o)
			c := dial(t, s.URL("/live/stream"), clConfig(transport, nil))
			got := clReadLoop(t, c, false)
			for _, k := range got {
				require.True(t, source[k], "a packet that is not the source's: %.40q", k)
			}
			st := c.Stats()
			assert.Positive(t, st.SRTPAuthFailures)
			assert.LessOrEqual(t, int(st.SRTPAuthFailures), s.Tampered())
			assert.Zero(t, st.SRTPReplays)
			assert.Greater(t, len(got), 500, "most packets pass")
		})
	}
}

// TestClientSRTPReplayUDP duplicates one datagram of five: the copy is a
// replay, dropped before the reorder buffer sees it.
func TestClientSRTPReplayUDP(t *testing.T) {
	s := newServer(t, rtsptest.ServerOptions{
		Media: []rtsptest.TrackSource{fastSource()}, Seed: 3, SRTP: "sdes", UDPDup: 0.2,
	})
	c := dial(t, s.URL("/live/stream"), clConfig("udp", nil))
	seen := map[uint16]bool{}
	readUntil(t, c, 5*time.Second, func(p rtsp.Packet) bool {
		if p.RTP != nil {
			require.False(t, seen[p.RTP.SequenceNumber], "sequence number %d read twice", p.RTP.SequenceNumber)
			seen[p.RTP.SequenceNumber] = true
		}
		return len(seen) >= 500
	})
	// The counters first: a duplicate is recorded after it is sent.
	st := c.Stats()
	dups := 0
	for _, in := range s.Injected() {
		if in.Kind == rtsptest.InjectDup {
			dups++
		}
	}
	assert.Positive(t, st.SRTPReplays)
	assert.LessOrEqual(t, int(st.SRTPReplays), dups)
	assert.Zero(t, st.DupPackets, "a duplicate is a replay, not a DupPacket")
	assert.Zero(t, st.SRTPAuthFailures)
}

// clReportSSRCs returns the sender SSRC of every RTCP packet the server got
// from clients: the SSRC of an SRTCP packet is in clear.
func clReportSSRCs(t *testing.T, s *rtsptest.Server) []uint32 {
	t.Helper()
	frames := s.FromClient()
	out := make([]uint32, 0, len(frames))
	for _, f := range frames {
		require.Equal(t, 1, f.Channel%2, "RTCP only")
		require.GreaterOrEqual(t, len(f.Data), 8)
		out = append(out, binary.BigEndian.Uint32(f.Data[4:]))
	}
	return out
}

// clAwaitReports reads until the server has authenticated more than n of the
// client's reports.
func clAwaitReports(t *testing.T, c *rtsp.Client, s *rtsptest.Server, n int) {
	t.Helper()
	readUntil(t, c, 8*time.Second, func(rtsp.Packet) bool {
		ok, _ := s.SRTCPFromClient()
		return ok > n
	})
}

// TestClientSRTPReports checks that the receiver reports of an SRTP track go
// out as SRTCP the server authenticates, and that they never carry an SSRC
// the server sends as.
func TestClientSRTPReports(t *testing.T) {
	for _, transport := range []string{"tcp", "udp"} {
		t.Run(transport, func(t *testing.T) {
			s := newServer(t, rtsptest.ServerOptions{SRTP: "sdes", SRAfter: 100 * time.Millisecond})
			cfg := clConfig(transport, nil)
			cfg.ReportInterval = 200 * time.Millisecond
			c := dial(t, s.URL("/live/stream"), cfg)
			clAwaitReports(t, c, s, 2)
			_, bad := s.SRTCPFromClient()
			assert.Zero(t, bad)
			for _, f := range s.FromClient() {
				// A plain receiver report with one block is 32 bytes; SRTCP
				// adds the index and the tag.
				assert.Len(t, f.Data, 32+14)
			}
			st := c.Stats()
			assert.Zero(t, st.SRTPAuthFailures, "the server's sender reports authenticate")
			assert.Zero(t, st.SRTPReplays)
		})
	}

	// The SSRC the server's first session sends its one track as, which
	// depends on the seed only.
	one := rtsptest.ServerOptions{Media: bigSource()[:1], Seed: 11}
	probe := dial(t, newServer(t, one).URL("/live/stream"), testConfig())
	var serverSSRC uint32
	readUntil(t, probe, 5*time.Second, func(p rtsp.Packet) bool {
		if p.RTP != nil {
			serverSSRC = p.RTP.SSRC
		}
		return p.RTP != nil
	})
	const second = 0x5EC0FD01
	require.NotEqual(t, uint32(second), serverSSRC)

	for _, tc := range []struct {
		name   string
		noSSRC bool
	}{
		{"the reply names ssrc=", false},
		{"no ssrc= in the reply", true},
	} {
		for _, transport := range []string{"tcp", "udp"} {
			t.Run(tc.name+" "+transport, func(t *testing.T) {
				var draws atomic.Int32
				restore := rtsp.ClientSetDrawSSRC(func() uint32 {
					if draws.Add(1) == 1 {
						return serverSSRC
					}
					return second
				})
				// Before the server and the dial: cleanups run last in first
				// out, so the draw is put back only once the client, whose
				// goroutines call it, is closed.
				t.Cleanup(restore)

				o := one
				o.SRTP, o.NoSSRC = "sdes", tc.noSSRC
				s := newServer(t, o)
				cfg := clConfig(transport, nil)
				cfg.ReportInterval = 200 * time.Millisecond
				c := dial(t, s.URL("/live/stream"), cfg)
				if !tc.noSSRC {
					assert.EqualValues(t, 2, draws.Load(), "redrawn at the SETUP reply")
				}
				clAwaitReports(t, c, s, 2)
				assert.EqualValues(t, 2, draws.Load())
				ssrcs := clReportSSRCs(t, s)
				require.NotEmpty(t, ssrcs)
				for _, v := range ssrcs {
					assert.Equal(t, uint32(second), v, "a report under the server's SSRC or an unexpected one")
				}
				_, bad := s.SRTCPFromClient()
				assert.Zero(t, bad)
			})
		}
	}
}

// TestDialRTSPSUDP checks rtsps:// with the udp transport: it plays SRTP,
// and fails before any SETUP when a media would leave TLS in clear.
func TestDialRTSPSUDP(t *testing.T) {
	ca := tlstest.NewCA(t)
	opt := rtsptest.ServerOptions{Media: bigSource(), Seed: 7, SendRTPInfo: true}
	want := clFirst(t, dial(t, newServer(t, opt).URL("/live/stream"), testConfig()))
	secure := func(t *testing.T, mode string) *rtsptest.Server {
		t.Helper()
		o := opt
		o.SRTP, o.TLS = mode, ca.Server(t)
		s := newServer(t, o)
		require.True(t, strings.HasPrefix(s.URL("/x"), "rtsps://"))
		return s
	}
	const needsSRTP = "rtsp: dial: rtsps over udp needs SRTP in the SDP"

	t.Run("sdes over udp plays", func(t *testing.T) {
		s := secure(t, "sdes")
		c := dial(t, s.URL("/live/stream"), clConfig("udp", ca))
		assert.Equal(t, want, clFirst(t, c))
		trs := setupTransports(t, s)
		require.Len(t, trs, 2)
		for _, tr := range trs {
			assert.Equal(t, "RTP/SAVP", tr.Protocol)
			assert.NotZero(t, tr.ClientPort[0], "client_port")
			assert.Equal(t, [2]int{}, tr.Interleaved)
		}
		assert.Zero(t, c.Stats().SRTPAuthFailures)
		assert.Zero(t, c.Stats().FallbackTCP)
	})

	t.Run("no SRTP over udp is refused before SETUP", func(t *testing.T) {
		s := secure(t, "")
		err := clDialErr(t, s.URL("/live/stream"), clConfig("udp", ca))
		assert.EqualError(t, err, needsSRTP)
		assert.Len(t, requestsOf(s, "DESCRIBE"), 1)
		assert.Empty(t, requestsOf(s, "SETUP"))
	})

	t.Run("auto plays interleaved", func(t *testing.T) {
		s := secure(t, "sdes")
		c := dial(t, s.URL("/live/stream"), clConfig("auto", ca))
		assert.Equal(t, want, clFirst(t, c))
		trs := setupTransports(t, s)
		require.Len(t, trs, 2, "one session, no UDP attempt")
		for _, tr := range trs {
			assert.Equal(t, "RTP/SAVP/TCP", tr.Protocol)
			assert.Zero(t, tr.ClientPort[0], "no client_port")
		}
		assert.Zero(t, c.Stats().FallbackTCP)
	})

	t.Run("one plain media over udp is refused before SETUP", func(t *testing.T) {
		s := secure(t, "first")
		err := clDialErr(t, s.URL("/live/stream"), clConfig("udp", ca))
		assert.EqualError(t, err, needsSRTP)
		assert.Len(t, requestsOf(s, "DESCRIBE"), 1)
		assert.Empty(t, requestsOf(s, "SETUP"), "a plain media would leave TLS in clear")
	})

	t.Run("one plain media over tcp plays", func(t *testing.T) {
		s := secure(t, "first")
		c := dial(t, s.URL("/live/stream"), clConfig("tcp", ca))
		d := c.Description()
		require.Len(t, d.Media, 2)
		assert.True(t, d.Media[0].SRTP)
		assert.False(t, d.Media[1].SRTP)
		assert.Equal(t, want, clFirst(t, c))
		assert.Equal(t, []string{"RTP/SAVP/TCP", "RTP/AVP/TCP"}, clSetupProtocols(t, s))
		assert.Zero(t, c.Stats().SRTPAuthFailures)
	})
}
