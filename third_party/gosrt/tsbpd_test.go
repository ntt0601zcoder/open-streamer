package srt

import (
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/datarhei/gosrt/circular"
	"github.com/datarhei/gosrt/packet"
	"github.com/stretchr/testify/require"
)

// testPeerClockOffset sends data packets from a peer whose clock started at the given offset after the local
// start and checks that they are delivered after the TSBPD delay from their arrival.
func testPeerClockOffset(t *testing.T, peerStartOffset time.Duration) {
	start := time.Now().Add(-500 * time.Millisecond)
	peerStart := start.Add(peerStartOffset)

	addr, _ := net.ResolveUDPAddr("udp", "127.0.0.1:6000")

	config := DefaultConfig()
	config.DriftTracer = true

	c := newSRTConn(srtConnConfig{
		version:                     5,
		isCaller:                    true,
		localAddr:                   addr,
		remoteAddr:                  addr,
		config:                      config,
		start:                       start,
		socketId:                    1,
		peerSocketId:                2,
		tsbpdTimeBase:               uint64(time.Since(start).Microseconds()),
		tsbpdDelay:                  uint64((120 * time.Millisecond).Microseconds()),
		peerTsbpdDelay:              uint64((120 * time.Millisecond).Microseconds()),
		initialPacketSequenceNumber: circular.New(0, packet.MAX_SEQUENCENUMBER),
		onSend:                      func(p packet.Packet) {},
		onShutdown:                  func(c *srtConn) {},
		logger:                      NewLogger(nil),
	})
	defer c.Close()

	// margin returns how long a packet that arrives now will wait for its delivery
	margin := func(seq uint32) time.Duration {
		p := packet.NewPacket(addr)
		p.Header().PacketSequenceNumber = circular.New(seq, packet.MAX_SEQUENCENUMBER)
		p.Header().MessageNumber = 1
		p.Header().Timestamp = uint32(time.Since(peerStart).Microseconds())

		c.handlePacket(p)

		now := c.tsbpdTimeBase + c.getTimestamp()

		return time.Duration(int64(p.Header().PktTsbpdTime)-int64(now)) * time.Microsecond
	}

	require.InDelta(t, 120*time.Millisecond, margin(0), float64(10*time.Millisecond))

	time.Sleep(50 * time.Millisecond)

	require.InDelta(t, 120*time.Millisecond, margin(1), float64(10*time.Millisecond))

	// On a stable link the drift samples are about 0
	for range 10 {
		c.addDriftSample(uint32(time.Since(peerStart).Microseconds()), 0)
	}

	require.InDelta(t, 0, c.driftTracer.sum/int64(c.driftTracer.span), float64(5*time.Millisecond.Microseconds()))
}

// The clock of the listener starts after the caller's start.
func TestTSBPDPeerClockLater(t *testing.T) {
	testPeerClockOffset(t, 150*time.Millisecond)
}

// The clock of the caller starts before the listener's start.
func TestTSBPDPeerClockEarlier(t *testing.T) {
	testPeerClockOffset(t, -200*time.Millisecond)
}

// The timestamps of the peer wrap after 2^32 microseconds. The period in which both sides of the wrap are expected
// ends with the first data packet from 30 s after it on, and an ACKACK may come before that packet. Its drift sample
// must not be a whole wrap off: one such sample among the 1000 of an average delays every packet by 4.3 s.
func TestTSBPDDriftAcrossTimestampWrap(t *testing.T) {
	testTimestampWrap(t, 0, 0)
}

// A peer that sends nothing from 30 to 60 s after the wrap ends the period with its next packet.
func TestTSBPDSilenceAfterTimestampWrap(t *testing.T) {
	testTimestampWrap(t, 69*time.Second, 101*time.Second)
}

// testTimestampWrap runs a session from 40 s before the wrap to 70 s after it. The peer sends nothing between the
// two given times since the start.
func testTimestampWrap(t *testing.T, silentFrom, silentTo time.Duration) {
	synctest.Test(t, func(t *testing.T) {
		const wrap = (int64(packet.MAX_TIMESTAMP) + 1) * int64(time.Microsecond)

		// 40 s before the wrap on the clock of the peer, and 3 ms, so that no data packet falls on a mark of the
		// clock itself: 30 s after the wrap, an ACKACK is the first.
		start := time.Now()
		peerStart := start.Add(-time.Duration(wrap) + 40*time.Second + 3*time.Millisecond)

		addr, _ := net.ResolveUDPAddr("udp", "127.0.0.1:6000")

		config := DefaultConfig()
		config.DriftTracer = true
		config.PeerIdleTimeout = time.Hour

		c := newSRTConn(srtConnConfig{
			version:                     5,
			isCaller:                    true,
			localAddr:                   addr,
			remoteAddr:                  addr,
			config:                      config,
			start:                       start,
			socketId:                    1,
			peerSocketId:                2,
			tsbpdDelay:                  uint64((120 * time.Millisecond).Microseconds()),
			peerTsbpdDelay:              uint64((120 * time.Millisecond).Microseconds()),
			initialPacketSequenceNumber: circular.New(0, packet.MAX_SEQUENCENUMBER),
			onSend:                      func(p packet.Packet) {},
			onShutdown:                  func(c *srtConn) {},
			logger:                      NewLogger(nil),
		})
		defer c.Close()

		// Data packets and ACKACKs alternate every 5 ms.
		for seq := uint32(0); time.Since(start) < 110*time.Second; seq++ {
			if d := time.Since(start); d >= silentFrom && d < silentTo {
				time.Sleep(silentTo - d)
			}

			p := packet.NewPacket(addr)
			p.Header().PacketSequenceNumber = circular.New(seq, packet.MAX_SEQUENCENUMBER)
			p.Header().MessageNumber = 1
			p.Header().Timestamp = uint32(time.Since(peerStart).Microseconds())

			c.handlePacket(p)

			margin := time.Duration(int64(p.Header().PktTsbpdTime)-int64(c.tsbpdTimeBase+c.getTimestamp())) * time.Microsecond
			require.Equal(t, 120*time.Millisecond, margin, "%s after the start", time.Since(start))

			time.Sleep(5 * time.Millisecond)
			c.addDriftSample(uint32(time.Since(peerStart).Microseconds()), 0)
			time.Sleep(5 * time.Millisecond)
		}

		require.False(t, c.tsbpdWrapPeriod)
		require.Equal(t, uint64(packet.MAX_TIMESTAMP)+1, c.tsbpdTimeBaseOffset)
	})
}
