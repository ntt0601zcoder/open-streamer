package rtsp

import (
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A play-only server counts no stranger on its RTP socket, as at HEAD,
// whatever the datagram's size: only a server that records does.
func TestRecordUDPPlayOnlyCountsNoRTPStranger(t *testing.T) {
	srv := NewServer(nil, ServerConfig{UDPHost: "127.0.0.1"})
	require.Nil(t, srv.rec)
	srv.mu.Lock()
	require.NoError(t, srv.bindUDP())
	p := srv.udp
	srv.mu.Unlock()
	t.Cleanup(srv.closeUDP)

	dial := func() *net.UDPConn {
		c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	stranger, marker := dial(), dial()
	// marker poses as a record client's RTCP port: its datagram on the RTP
	// socket is a stranger's on any server, and orders the reads.
	srv.mu.Lock()
	a := marker.LocalAddr().(*net.UDPAddr).AddrPort()
	p.rec[netip.AddrPortFrom(a.Addr().Unmap(), a.Port())] = recSource{sess: &ServerSession{c: &serverConn{}}, rtcp: true}
	srv.mu.Unlock()
	to := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(p.ports[0]))
	_, err := stranger.WriteToUDPAddrPort(make([]byte, 200), to)
	require.NoError(t, err)
	_, err = marker.WriteToUDPAddrPort(make([]byte, 200), to)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return srv.nStrangers.Load() == 1 }, 3*time.Second, time.Millisecond)
	require.Equal(t, uint64(1), srv.nStrangers.Load(), "the stranger's datagram before it counted nothing")
}
