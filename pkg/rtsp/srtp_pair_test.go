package rtsp_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// Our client against our server, over RTSPS with SRTP: the server of Task 3
// and the client of Task 4 meet here. The UDP rows are the one proof of
// SRTP over UDP on an RTSPS connection (R-P1.2): no peer plays it.

// meteredConn counts the bytes read from a connection.
type meteredConn struct {
	net.Conn
	n *atomic.Int64
}

func (c meteredConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.n.Add(int64(n))
	return n, err
}

// pairConfig is the client config of a pair test over transport, trusting
// ts's CA. The bytes the client reads from its control connection, under
// TLS, are added to read.
func pairConfig(ts *tlsServer, transport string, read *atomic.Int64) rtsp.Config {
	return rtsp.Config{
		Timeout: 2 * time.Second, IdleTimeout: 5 * time.Second, Transport: transport,
		ReportInterval: pairReportInterval, TLS: ts.ca.Client(),
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return meteredConn{Conn: c, n: read}, nil
		},
	}
}

// pairDial dials path on ts's TLS listener.
func pairDial(t *testing.T, ts *tlsServer, path string, cfg rtsp.Config) *rtsp.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := rtsp.Dial(ctx, "rtsps://"+ts.addr+"/"+path, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// pairTransports are the two transports a pair test runs over.
var pairTransports = []string{"tcp", "udp"}

const (
	pairReportInterval = 200 * time.Millisecond
	pairPackets        = 500 // per track
	pairPayload        = 200 // bytes per payload
	pairTick           = 3 * time.Millisecond
)

// pairPayloadOf is the payload of the i-th packet of track tr.
func pairPayloadOf(tr, i int) []byte {
	b := fmt.Appendf(nil, "track %d packet %d of the pair handler.", tr, i)
	for len(b) < pairPayload {
		b = append(b, byte(len(b)), byte(tr), byte(i))
	}
	return b[:pairPayload]
}

// pairNoFailure asserts that neither side counted an SRTP or SRTCP
// failure, a protocol error or a datagram from a stranger, and that the
// client never fell back to TCP. Over UDP the client punches each server
// RTCP port with an empty datagram after SETUP, which the server ignores.
func pairNoFailure(t *testing.T, c *rtsp.Client, srv *rtsp.Server) {
	t.Helper()
	cs, ss := c.Stats(), srv.Stats()
	assert.Zero(t, cs.SRTPAuthFailures, "client: SRTP auth failures")
	assert.Zero(t, cs.SRTPReplays, "client: SRTP replays")
	assert.Zero(t, cs.FallbackTCP, "client: fallbacks to TCP")
	assert.Zero(t, ss.SRTCPAuthFailures, "server: SRTCP auth failures")
	assert.Zero(t, ss.SRTCPReplays, "server: SRTCP replays")
	assert.Zero(t, ss.SRTCPPlain, "server: plain reports")
	assert.Zero(t, ss.ProtocolErrors, "server: protocol errors (a punch is none)")
	assert.Zero(t, ss.UDPStrangers, "server: strangers")
}

// TestSRTPClientServer plays an SRTP session of our server with our
// client, interleaved and over UDP: the client reads every packet the
// handler wrote, and the reports both ways authenticate.
func TestSRTPClientServer(t *testing.T) {
	for _, transport := range pairTransports {
		t.Run(transport, func(t *testing.T) {
			udp := transport == "udp"
			h := newHandler()
			h.play = func(ctx context.Context, s *rtsp.ServerSession) {
				if !s.SRTP() {
					<-ctx.Done()
					return
				}
				tk := time.NewTicker(pairTick)
				defer tk.Stop()
				for i := range pairPackets {
					for _, tr := range s.Tracks() {
						ssrc, _, base := s.Origin(tr)
						ts := base + uint32(i)*3000
						p := &rtp.Packet{Header: rtp.Header{Timestamp: ts, Marker: true}, Payload: pairPayloadOf(tr, i)}
						if s.WritePackets(tr, []*rtp.Packet{p}) != nil {
							return
						}
						if i%50 == 0 && s.WriteRTCP(tr, rtsp.BuildSenderReport(ssrc, time.Now(), ts, uint32(i), uint32(i*pairPayload))) != nil {
							return
						}
					}
					select {
					case <-ctx.Done():
						return
					case <-tk.C:
					}
				}
				<-ctx.Done()
			}
			ts := startTLSServer(t, h, rtsp.ServerConfig{SRTP: true, UDPHost: "127.0.0.1"})
			var tlsRead atomic.Int64
			c := pairDial(t, ts, "live/cam", pairConfig(ts, transport, &tlsRead))

			s := h.session(t)
			assert.True(t, s.SRTP(), "the session is SRTP")
			// The server answers UDP only to a SETUP that offers client_port
			// (R-P5): a UDP session is the proof that the client's SETUPs
			// carried one.
			assert.Equal(t, udp, s.UDP(), "the session's transport")
			for _, m := range c.Description().Media {
				assert.True(t, m.SRTP, "media %d is SRTP on the client", m.Index)
			}

			var got [2][][]byte
			var first, last time.Time
			srs := 0
			readUntil(t, c, 20*time.Second, func(p rtsp.Packet) bool {
				switch {
				case p.RTCP != nil:
					if len(rtsp.ParseSenderReports(p.RTCP)) > 0 {
						srs++
					}
				case p.RTP != nil:
					require.Contains(t, []int{0, 1}, p.Track)
					if first.IsZero() {
						first = p.Arrival
					}
					last = p.Arrival
					got[p.Track] = append(got[p.Track], bytes.Clone(p.RTP.Payload))
				}
				return len(got[0]) >= pairPackets && len(got[1]) >= pairPackets
			})
			for tr := range 2 {
				require.Len(t, got[tr], pairPackets, "track %d", tr)
				for i, b := range got[tr] {
					require.Equal(t, pairPayloadOf(tr, i), b, "track %d packet %d", tr, i)
				}
			}
			assert.Positive(t, srs, "the server's sender reports authenticated")
			// The handler is paced, so the client sent a report on each
			// track every period of the read.
			require.GreaterOrEqual(t, last.Sub(first), 5*pairReportInterval, "at least five report periods")
			pairNoFailure(t, c, ts.srv)

			media := int64(2 * pairPackets * pairPayload)
			if udp {
				assert.Less(t, tlsRead.Load(), int64(32<<10), "no media crossed the TLS connection")
			} else {
				assert.Greater(t, tlsRead.Load(), media, "the media crossed the TLS connection")
			}
		})
	}
}

const (
	pairLongPackets = 140000
	pairLongWindow  = 256 // packets the handler runs ahead of the client
	pairLongBatch   = 16
)

// pairLongPayloadOf is the payload of the i-th packet of the long run: the
// index, then bytes that depend on it.
func pairLongPayloadOf(i int) []byte {
	b := binary.BigEndian.AppendUint64(nil, uint64(i))
	for k := range 24 {
		b = append(b, byte(i*7+k))
	}
	return b
}

// TestSRTPClientServerLong plays one track over UDP for longer than two
// sequence-number wraps, written as fast as the client reads: every packet
// read is the genuine next one, and neither side counts a failure.
func TestSRTPClientServerLong(t *testing.T) {
	h := newHandler()
	h.tracks["live/one"] = testTracks()[:1]
	var read atomic.Int64 // the index after the highest the client read
	progress := make(chan struct{}, 1)
	seq0 := make(chan uint16, 1)
	h.play = func(ctx context.Context, s *rtsp.ServerSession) {
		_, sq, base := s.Origin(0)
		select {
		case seq0 <- sq:
		case <-ctx.Done():
			return
		}
		batch := make([]*rtp.Packet, 0, pairLongBatch)
		for i := 0; i < pairLongPackets; {
			for int64(i)-read.Load() >= pairLongWindow {
				select {
				case <-ctx.Done():
					return
				case <-progress:
				}
			}
			batch = batch[:0]
			for k := 0; k < pairLongBatch && i+k < pairLongPackets; k++ {
				batch = append(batch, &rtp.Packet{
					Header:  rtp.Header{Timestamp: base + uint32(i+k)*3000, Marker: true},
					Payload: pairLongPayloadOf(i + k),
				})
			}
			if s.WritePackets(0, batch) != nil {
				return
			}
			i += len(batch)
		}
		<-ctx.Done()
	}
	ts := startTLSServer(t, h, rtsp.ServerConfig{SRTP: true, UDPHost: "127.0.0.1"})
	var tlsRead atomic.Int64
	c := pairDial(t, ts, "live/one", pairConfig(ts, "udp", &tlsRead))
	s := h.session(t)
	require.True(t, s.SRTP())
	require.True(t, s.UDP())
	var first uint16
	select {
	case first = <-seq0:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler did not start")
	}
	assert.Less(t, first, uint16(1<<15), "an SRTP track starts in the lower half")

	next, wraps := 0, 0
	prev := first - 1
	readUntil(t, c, 120*time.Second, func(p rtsp.Packet) bool {
		if p.RTP == nil {
			return false
		}
		pl := p.RTP.Payload
		require.Len(t, pl, 32, "packet %d", next)
		i := int(binary.BigEndian.Uint64(pl))
		require.Equal(t, next, i, "the next packet, none lost, repeated or reordered")
		require.Equal(t, pairLongPayloadOf(i), pl, "packet %d is genuine", i)
		require.Equal(t, first+uint16(i), p.RTP.SequenceNumber, "packet %d", i)
		// Not for the first packet: a track that starts at 0 has not
		// wrapped to get there.
		if i > 0 && p.RTP.SequenceNumber < prev {
			wraps++
		}
		prev = p.RTP.SequenceNumber
		next++
		read.Store(int64(next))
		select {
		case progress <- struct{}{}:
		default:
		}
		return next == pairLongPackets
	})
	assert.Equal(t, 2, wraps, "the sequence numbers wrapped twice")
	pairNoFailure(t, c, ts.srv)
	assert.Less(t, tlsRead.Load(), int64(32<<10), "no media crossed the TLS connection")
}
