package rtsp

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/pkg/srtp"
)

// ClientSetDrawSSRC replaces the draw of the client's report SSRC and
// returns what puts it back; for the external tests, which cannot be in this
// package (rtsptest imports it). No test of the package runs in parallel.
func ClientSetDrawSSRC(f func() uint32) (restore func()) {
	old := drawSSRC
	drawSSRC = f
	return func() { drawSSRC = old }
}

// TestClientUnprotectHostile feeds an SRTP track what a hostile peer can
// send in place of a packet: each is dropped and counted, none panics, and
// the genuine packet after them still passes, once.
func TestClientUnprotectHostile(t *testing.T) {
	keys := srtp.NewKeys()
	sender := srtp.NewContext(keys)
	c := &Client{}
	tr := &clientTrack{srtp: srtp.NewContext(keys)}

	rtpPkt := append([]byte{0x80, 96, 0, 7, 0, 0, 0, 1, 0xAA, 0xBB, 0xCC, 0xDD}, bytes.Repeat([]byte{0x5A}, 40)...)
	good, err := sender.ProtectRTP(nil, rtpPkt)
	require.NoError(t, err)
	rr := ReceiverReport(0xAABBCCDD, nil)
	goodRTCP, err := sender.ProtectRTCP(nil, rr)
	require.NoError(t, err)
	flipped := append([]byte(nil), good...)
	flipped[len(flipped)/2] ^= 0x10

	hostile := [][]byte{nil, {}, {0x80}, rtpPkt[:12], rtpPkt, good[:len(good)-1], flipped, bytes.Repeat([]byte{0xFF}, 64), rr}
	for _, rtcp := range []bool{false, true} {
		for i, pkt := range hostile {
			in := append([]byte(nil), pkt...)
			out, ok := c.clientUnprotect(tr, in[:0], in, rtcp)
			assert.False(t, ok, "rtcp %v, packet %d", rtcp, i)
			assert.Nil(t, out)
			assert.True(t, bytes.Equal(pkt, in), "a dropped packet is left as it was")
		}
	}
	assert.EqualValues(t, 2*len(hostile), c.nSRTPAuth.Load())
	assert.Zero(t, c.nSRTPReplay.Load())
	assert.False(t, c.srtpPassed.Load())
	assert.Equal(t, ErrSRTPKey, c.clientIdleErr())

	out, ok := c.clientUnprotect(tr, nil, good, false)
	require.True(t, ok)
	assert.Equal(t, rtpPkt, out)
	out, ok = c.clientUnprotect(tr, nil, goodRTCP, true)
	require.True(t, ok)
	assert.Equal(t, rr, out)
	assert.True(t, c.srtpPassed.Load())
	assert.Equal(t, ErrIdle, c.clientIdleErr())

	_, ok = c.clientUnprotect(tr, nil, good, false)
	assert.False(t, ok)
	_, ok = c.clientUnprotect(tr, nil, goodRTCP, true)
	assert.False(t, ok)
	assert.EqualValues(t, 2, c.nSRTPReplay.Load())
	assert.EqualValues(t, 2*len(hostile), c.nSRTPAuth.Load())

	// A plain track takes everything as it is.
	plain := &clientTrack{}
	out, ok = c.clientUnprotect(plain, nil, rtpPkt, false)
	assert.True(t, ok)
	assert.Equal(t, rtpPkt, out)
}

// TestClientAvoidSSRC checks the redraw of the report SSRC against every
// SSRC the server is known to send as.
func TestClientAvoidSSRC(t *testing.T) {
	draws := []uint32{7, 8, 9}
	defer ClientSetDrawSSRC(func() uint32 {
		v := draws[0]
		draws = draws[1:]
		return v
	})()
	c := &Client{ssrc: 5}
	c.clientAvoidSSRC(6)
	assert.EqualValues(t, 5, c.ssrc, "no collision, no draw")
	c.clientAvoidSSRC(7)
	c.clientAvoidSSRC(5)
	assert.EqualValues(t, 8, c.ssrc, "redrawn past an SSRC already known")
	assert.Len(t, draws, 1)
}
