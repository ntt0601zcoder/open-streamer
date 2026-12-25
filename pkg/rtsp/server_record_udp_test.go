package rtsp_test

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// udpRecOffer is ffmpeg's record offer over UDP from p's ports.
func udpRecOffer(p *udpPeer) string {
	ps := p.ports()
	return fmt.Sprintf("RTP/AVP/UDP;unicast;client_port=%d-%d;mode=record", ps[0], ps[1])
}

// rtpDatagram is an RTP packet with sequence number seq and payload.
func rtpDatagram(t *testing.T, seq uint16, payload ...byte) []byte {
	t.Helper()
	b, err := (&rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: seq, SSRC: 0x1234}, Payload: payload}).Marshal()
	require.NoError(t, err)
	return b
}

// sendTo sends b from c to the server's port on 127.0.0.1.
func sendTo(t *testing.T, c *net.UDPConn, b []byte, port int) {
	t.Helper()
	_, err := c.WriteToUDP(b, loopback(port))
	require.NoError(t, err)
}

// stat waits until the server's stats satisfy ok.
func stat(t *testing.T, srv *rtsp.Server, what string, ok func(rtsp.ServerStats) bool) {
	t.Helper()
	require.Eventually(t, func() bool { return ok(srv.Stats()) }, 3*time.Second, 2*time.Millisecond, what)
}

// recordUDP announces recordSDP at base, sets up media i over UDP from
// peers[i] and checks each reply.
func recordUDP(t *testing.T, r *raw, srv *rtsp.Server, base string, peers []*udpPeer) {
	t.Helper()
	require.Equal(t, 200, announce(r, base, "application/sdp", recordSDP).StatusCode)
	for i, p := range peers {
		resp := setupRecord(r, base+"/streamid="+strconv.Itoa(i), udpRecOffer(p))
		require.Equal(t, 200, resp.StatusCode)
		tr, err := rtsp.ParseTransport(resp.Header.Get("Transport"))
		require.NoError(t, err)
		assert.Equal(t, "RTP/AVP/UDP", tr.Protocol)
		assert.True(t, tr.Unicast)
		assert.Equal(t, "record", tr.Mode)
		assert.Equal(t, p.ports(), tr.ClientPort, "client_port echoed")
		assert.Equal(t, srv.UDPPorts(), tr.ServerPort, "server_port is the server's pair")
		assert.Equal(t, [2]int{}, tr.Interleaved)
	}
}

func TestRecordUDP(t *testing.T) {
	hook := &authHook{}
	h := newRecHandler()
	srv, addr := startUDPServer(t, h, rtsp.ServerConfig{Authorize: hook.authorize})
	ports := srv.UDPPorts()
	r := dialRaw(t, addr)
	base := "rtsp://" + addr + "/cams/cam1?token=abc"
	peers := []*udpPeer{newUDPPeer(t), newUDPPeer(t)}
	recordUDP(t, r, srv, base, peers)

	// Before RECORD nothing would read it: dropped and counted, as over TCP.
	sendTo(t, peers[0].rtp, rtpDatagram(t, 1, 0x65), ports[0])
	stat(t, srv, "RTP before RECORD is dropped", func(st rtsp.ServerStats) bool { return st.RecordDropped == 1 })

	require.Equal(t, 200, r.do("RECORD", base, "Range", "npt=0.000-").StatusCode)
	s := h.rec(t)
	assert.True(t, s.Recording())
	assert.True(t, s.UDP())
	assert.Equal(t, []int{0, 1}, s.Tracks())
	assert.Equal(t, "grant-ANNOUNCE-1", s.Grant())
	assert.Len(t, hook.requests(), 1, "asked once, at ANNOUNCE")

	sr := rtsp.BuildSenderReport(0x1234, time.Now(), 90000, 1, 3)
	for track, p := range peers {
		seq := uint16(10 + track)
		sendTo(t, p.rtp, rtpDatagram(t, seq, 0x65, byte(track)), ports[0])
		pk := readPacket(t, s)
		require.NotNil(t, pk.RTP, "track %d", track)
		assert.Equal(t, track, pk.Track)
		assert.Equal(t, seq, pk.RTP.SequenceNumber)
		assert.Equal(t, []byte{0x65, byte(track)}, pk.RTP.Payload)
		assert.False(t, pk.Arrival.IsZero())

		sendTo(t, p.rtcp, sr, ports[1])
		pk = readPacket(t, s)
		assert.Equal(t, track, pk.Track)
		assert.Nil(t, pk.RTP)
		assert.Equal(t, sr, pk.RTCP, "a sender report is the client's media")
	}
	st := srv.Stats()
	assert.Zero(t, st.ProtocolErrors)
	assert.Zero(t, st.UDPStrangers)
	assert.Equal(t, uint64(1), st.RecordDropped)
	assert.Equal(t, 1, st.RecordSessions)

	assert.Equal(t, 200, r.do("TEARDOWN", base).StatusCode)
	_, err := s.ReadPacket(context.Background())
	require.ErrorIs(t, err, rtsp.ErrTeardown)
	assert.True(t, r.eof(2*time.Second))
	stat(t, srv, "the session is gone", func(st rtsp.ServerStats) bool {
		return st.RecordSessions == 0 && st.Connections == 0
	})

	// The ended session's ports are free: a new publisher takes them.
	r = dialRaw(t, addr)
	recordUDP(t, r, srv, base, peers)
	require.Equal(t, 200, r.do("RECORD", base).StatusCode)
	s = h.rec(t)
	sendTo(t, peers[1].rtp, rtpDatagram(t, 77), ports[0])
	pk := readPacket(t, s)
	assert.Equal(t, 1, pk.Track)
	assert.Equal(t, uint16(77), pk.RTP.SequenceNumber)
	assert.Zero(t, srv.Stats().UDPStrangers)
}

func TestRecordUDPForeignSource(t *testing.T) {
	h := newRecHandler()
	srv, addr := startUDPServer(t, h, rtsp.ServerConfig{})
	ports := srv.UDPPorts()
	r := dialRaw(t, addr)
	base := "rtsp://" + addr + "/cams/cam1"
	client := newUDPPeer(t)
	recordUDP(t, r, srv, base, []*udpPeer{client})
	require.Equal(t, 200, r.do("RECORD", base).StatusCode)
	s := h.rec(t)

	sr := rtsp.BuildSenderReport(0x1234, time.Now(), 90000, 1, 3)
	stranger := newUDPPeer(t)
	n := uint64(0)
	foreign := []struct {
		what string
		from *net.UDPConn
		b    []byte
		port int
	}{
		{"RTP from another port", stranger.rtp, rtpDatagram(t, 1, 0x65, 1), ports[0]},
		{"RTCP from another port", stranger.rtcp, sr, ports[1]},
		{"RTP from the client's RTCP port", client.rtcp, rtpDatagram(t, 2, 0x65, 2), ports[0]},
		{"RTCP from the client's RTP port", client.rtp, sr, ports[1]},
	}
	for _, f := range foreign {
		sendTo(t, f.from, f.b, f.port)
		n++
		stat(t, srv, f.what, func(st rtsp.ServerStats) bool { return st.UDPStrangers == n })
	}
	// A punch from no record client is not counted: the same socket's next
	// datagram is, so the punch was read first.
	sendTo(t, stranger.rtp, make([]byte, 12), ports[0])
	sendTo(t, stranger.rtp, rtpDatagram(t, 3, 0x65, 3), ports[0])
	n++
	stat(t, srv, "a punch is no stranger's", func(st rtsp.ServerStats) bool { return st.UDPStrangers == n })

	// None of it was read: the client's next packet comes first.
	sendTo(t, client.rtp, rtpDatagram(t, 50, 0x65), ports[0])
	pk := readPacket(t, s)
	require.NotNil(t, pk.RTP)
	assert.Equal(t, uint16(50), pk.RTP.SequenceNumber)
	assert.Zero(t, s.DiscardQueued(), "nothing else was queued")
	st := srv.Stats()
	assert.Zero(t, st.ProtocolErrors)
	assert.Zero(t, st.RecordDropped)
	assert.Equal(t, n, st.UDPStrangers)
}

func TestRecordUDPTimeout(t *testing.T) {
	clock := newSrvClock()
	h := newRecHandler()
	srv, addr := startUDPServer(t, h, rtsp.ServerConfig{SessionTimeout: 2 * time.Second, Now: clock.Now})
	ports := srv.UDPPorts()
	r := dialRaw(t, addr)
	base := "rtsp://" + addr + "/cams/cam1"
	client := newUDPPeer(t)
	recordUDP(t, r, srv, base, []*udpPeer{client})
	resp := r.do("RECORD", base)
	require.Equal(t, 200, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Session"), ";timeout=2")
	s := h.rec(t)

	// Packets are signs of life: RTP at 1.5 s and an SR at 3 s keep the
	// session past its timeout from RECORD.
	clock.add(1500 * time.Millisecond)
	sendTo(t, client.rtp, rtpDatagram(t, 1), ports[0])
	assert.Equal(t, uint16(1), readPacket(t, s).RTP.SequenceNumber)
	clock.add(1500 * time.Millisecond)
	sendTo(t, client.rtcp, rtsp.BuildSenderReport(0x1234, time.Now(), 0, 1, 1), ports[1])
	assert.NotNil(t, readPacket(t, s).RTCP)
	clock.add(1500 * time.Millisecond)
	select {
	case <-s.Done():
		t.Fatalf("the session ended while its client sent: %v", s.Err())
	default:
	}

	// Silence past the timeout ends it at the connection's next deadline.
	clock.add(time.Second)
	require.True(t, ended(s, 5*time.Second), "a silent UDP record session times out")
	_, err := s.ReadPacket(context.Background())
	require.ErrorIs(t, err, rtsp.ErrTeardown)
	assert.True(t, r.eof(2*time.Second), "the timeout closes the connection")
	assert.Equal(t, uint64(1), srv.Stats().Timeouts)
	stat(t, srv, "the session is gone", func(st rtsp.ServerStats) bool {
		return st.RecordSessions == 0 && st.Connections == 0
	})
	// Its ports are released: what they send now is a stranger's.
	sendTo(t, client.rtcp, rtsp.BuildSenderReport(0x1234, time.Now(), 0, 1, 1), ports[1])
	stat(t, srv, "a released port is a stranger's", func(st rtsp.ServerStats) bool { return st.UDPStrangers == 1 })
}

func TestRecordUDPOnTLS(t *testing.T) {
	for _, secure := range []bool{false, true} {
		t.Run(fmt.Sprintf("srtp=%v", secure), func(t *testing.T) {
			h := newRecHandler()
			ts := startTLSServer(t, h, rtsp.ServerConfig{UDPHost: "127.0.0.1", SRTP: secure})
			srvUDPPorts(t, ts.srv)
			r, _ := dialRawTLS(t, ts.addr, ts.ca.Client())
			base := "rtsps://" + ts.addr + "/cams/cam1"
			require.Equal(t, 200, announce(r, base, "application/sdp", recordSDP).StatusCode)
			p := newUDPPeer(t)
			assert.Equal(t, 461, setupRecord(r, base+"/streamid=0", udpRecOffer(p)).StatusCode)
			// As ffmpeg does after a 461: TCP on the same connection.
			resp := setupRecord(r, base+"/streamid=0", udpRecOffer(p)+","+recOffer(0, 1))
			require.Equal(t, 200, resp.StatusCode)
			tr, err := rtsp.ParseTransport(resp.Header.Get("Transport"))
			require.NoError(t, err)
			assert.Equal(t, "RTP/AVP/TCP", tr.Protocol)
			assert.Equal(t, [2]int{0, 1}, tr.Interleaved)

			// The same server's plain listener takes UDP.
			pr := dialRaw(t, ts.plain)
			recordUDP(t, pr, ts.srv, "rtsp://"+ts.plain+"/cams/cam2", []*udpPeer{newUDPPeer(t)})
		})
	}
}

func TestRecordUDPProtocolErrors(t *testing.T) {
	h := newRecHandler()
	srv, addr := startUDPServer(t, h, rtsp.ServerConfig{})
	ports := srv.UDPPorts()
	base := "rtsp://" + addr + "/cams/cam1"
	r := dialRaw(t, addr)
	require.Equal(t, 200, announce(r, base, "application/sdp", recordSDP).StatusCode)
	p := newUDPPeer(t)
	ps := p.ports()
	for _, c := range []struct{ what, offer string }{
		{"client_port missing", "RTP/AVP/UDP;unicast;mode=record"},
		{"one client port", fmt.Sprintf("RTP/AVP;unicast;client_port=%d;mode=record", ps[0])},
		{"RTP and RTCP from one port", fmt.Sprintf("RTP/AVP;unicast;client_port=%d-%d;mode=record", ps[0], ps[0])},
		{"SRTP", fmt.Sprintf("RTP/SAVP;unicast;client_port=%d-%d;mode=record", ps[0], ps[1])},
		{"multicast", fmt.Sprintf("RTP/AVP;multicast;client_port=%d-%d;mode=record", ps[0], ps[1])},
		{"a foreign destination", udpRecOffer(p) + ";destination=10.9.9.9"},
	} {
		assert.Equal(t, 461, setupRecord(r, base+"/streamid=0", c.offer).StatusCode, c.what)
	}
	require.Equal(t, 200, setupRecord(r, base+"/streamid=0", udpRecOffer(p)).StatusCode)
	assert.Equal(t, 461, setupRecord(r, base+"/streamid=1", newUDPPeer(t).offer()).StatusCode, "a play offer")
	assert.Equal(t, 461, setupRecord(r, base+"/streamid=1", udpRecOffer(p)).StatusCode, "two media with the same client ports")
	assert.Equal(t, 461, setupRecord(r, base+"/streamid=1", recOffer(0, 1)).StatusCode, "TCP on a UDP session")
	assert.Equal(t, 455, setupRecord(r, base+"/streamid=0", udpRecOffer(newUDPPeer(t))).StatusCode, "a media set up twice")

	// Another connection may not take the ports either, to record or to play.
	r2 := dialRaw(t, addr)
	require.Equal(t, 200, announce(r2, base, "application/sdp", recordSDP).StatusCode)
	assert.Equal(t, 461, setupRecord(r2, base+"/streamid=0", udpRecOffer(p)).StatusCode, "ports of another record session")
	r3 := dialRaw(t, addr)
	rtcpAsRTP := fmt.Sprintf("RTP/AVP;unicast;client_port=%d-%d", ps[0]-2, ps[1])
	assert.Equal(t, 461, r3.setup(0, rtcpAsRTP).StatusCode, "a play session on a record client's RTCP port")

	require.Equal(t, 200, setupRecord(r, base+"/streamid=1", udpRecOffer(newUDPPeer(t))).StatusCode)
	require.Equal(t, 200, r.do("RECORD", base).StatusCode)
	s := h.rec(t)
	// RTP that does not parse is a protocol error; RTCP is queued as it
	// comes, never one.
	// Padding (0xa0) longer than the payload.
	sendTo(t, p.rtp, []byte{0xa0, 96, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0x40}, ports[0])
	stat(t, srv, "bad RTP is a protocol error", func(st rtsp.ServerStats) bool { return st.ProtocolErrors == 1 })
	sendTo(t, p.rtp, []byte{1, 2, 3}, ports[0])
	stat(t, srv, "short RTP is a protocol error", func(st rtsp.ServerStats) bool { return st.ProtocolErrors == 2 })
	sendTo(t, p.rtcp, []byte{1, 2, 3, 4}, ports[1])
	pk := readPacket(t, s)
	assert.Equal(t, []byte{1, 2, 3, 4}, pk.RTCP)
	assert.Equal(t, 0, pk.Track)
	st := srv.Stats()
	assert.Equal(t, uint64(2), st.ProtocolErrors)
	assert.Zero(t, st.UDPStrangers)
}

// A playing client's datagrams from its RTP port (GStreamer sends five
// firewall-opening dummies per track, larger than a punch) are the
// client's, not a stranger's, on a recording server too; once its session
// is gone they are a stranger's. Record and play clients never share an
// address.
func TestRecordUDPPlayClientDummies(t *testing.T) {
	h := newRecHandler()
	srv, addr := startUDPServer(t, h, rtsp.ServerConfig{})
	ports := srv.UDPPorts()
	player := newUDPPeer(t)
	pr := dialRaw(t, addr)
	require.Equal(t, 200, pr.setup(0, player.offer()).StatusCode)
	require.Equal(t, 200, pr.play().StatusCode)
	dummy := make([]byte, 200)
	for range 5 {
		sendTo(t, player.rtp, dummy, ports[0])
	}
	// The same socket's next datagram is a stranger's: the dummies were
	// read before it and counted nothing.
	stranger := newUDPPeer(t)
	sendTo(t, stranger.rtp, dummy, ports[0])
	stat(t, srv, "a stranger's datagram", func(st rtsp.ServerStats) bool { return st.UDPStrangers == 1 })

	// A record session may not take the player's ports.
	r := dialRaw(t, addr)
	base := "rtsp://" + addr + "/cams/cam1"
	require.Equal(t, 200, announce(r, base, "application/sdp", recordSDP).StatusCode)
	other := newUDPPeer(t).ports()
	pp := player.ports()
	for what, ports := range map[string][2]int{
		"the player's RTCP port": {other[0], pp[1]},
		"the player's RTP port":  {pp[0], other[1]},
	} {
		offer := fmt.Sprintf("RTP/AVP/UDP;unicast;client_port=%d-%d;mode=record", ports[0], ports[1])
		assert.Equal(t, 461, setupRecord(r, base+"/streamid=0", offer).StatusCode, what)
	}

	require.Equal(t, 200, pr.do("TEARDOWN", pr.base+"/").StatusCode)
	assert.True(t, pr.eof(2*time.Second))
	stat(t, srv, "the player is gone", func(st rtsp.ServerStats) bool { return st.Sessions == 0 && st.Connections == 1 })
	sendTo(t, player.rtp, dummy, ports[0])
	stat(t, srv, "a released RTP address is a stranger's", func(st rtsp.ServerStats) bool { return st.UDPStrangers == 2 })
}

// Packets that reach a record session after it ended, while its Recorder
// has not returned and its connection is not released yet, are dropped and
// counted, never queued.
func TestRecordUDPAfterEnd(t *testing.T) {
	h := newRecHandler()
	hold := make(chan struct{})
	var release sync.Once
	h.record = func(ctx context.Context, _ *rtsp.ServerSession) {
		<-ctx.Done()
		<-hold
	}
	srv, addr := startUDPServer(t, h, rtsp.ServerConfig{})
	// Registered after the server's cleanup, so run before it: a failing
	// test never leaves Close waiting on the held Recorder.
	t.Cleanup(func() { release.Do(func() { close(hold) }) })
	ports := srv.UDPPorts()
	r := dialRaw(t, addr)
	base := "rtsp://" + addr + "/cams/cam1"
	client := newUDPPeer(t)
	recordUDP(t, r, srv, base, []*udpPeer{client})
	require.Equal(t, 200, r.do("RECORD", base).StatusCode)
	s := h.rec(t)
	require.Equal(t, 200, r.do("TEARDOWN", base).StatusCode)
	require.True(t, ended(s, 2*time.Second))

	sendTo(t, client.rtp, rtpDatagram(t, 9, 0x65), ports[0])
	stat(t, srv, "a packet after the end is dropped", func(st rtsp.ServerStats) bool { return st.RecordDropped == 1 })
	assert.Zero(t, s.DiscardQueued(), "nothing was queued")
	_, err := s.ReadPacket(context.Background())
	require.ErrorIs(t, err, rtsp.ErrTeardown)
	release.Do(func() { close(hold) })
	stat(t, srv, "the connection is released", func(st rtsp.ServerStats) bool { return st.Connections == 0 })
	assert.Zero(t, srv.Stats().UDPStrangers)
}
