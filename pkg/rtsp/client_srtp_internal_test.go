package rtsp

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/srtp"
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

	// The client's own receiver report, whole and under the media's key, as
	// one sent back to it would be: the one key unprotects it, and it is
	// refused before the context sees it.
	c.ssrc = 0x0C11E477
	own, err := srtp.NewContext(keys).ProtectRTCP(nil, ReceiverReport(c.ssrc, nil))
	require.NoError(t, err)
	_, err = srtp.NewContext(keys).UnprotectRTCP(nil, own)
	require.NoError(t, err, "a context under the key takes it")
	for range 2 {
		out, ok := c.clientUnprotect(tr, nil, own, true)
		assert.False(t, ok)
		assert.Nil(t, out)
	}
	assert.EqualValues(t, 2*len(hostile)+2, c.nSRTPAuth.Load(), "counted auth both times: the context never saw it")
	assert.Zero(t, c.nSRTPReplay.Load())
	assert.False(t, c.srtpPassed.Load(), "a reflected report is no authenticated packet")
	assert.Equal(t, ErrSRTPKey, c.clientIdleErr())
	c.nSRTPAuth.Add(^uint64(1)) // the two above, for the counts below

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
	assert.NotSame(t, &rtpPkt[0], &out[0], "a copy for a caller that keeps its buffer")
	// Into the packet's own buffer it is the packet, not a copy onto itself.
	out, ok = c.clientUnprotect(plain, rtpPkt[:0], rtpPkt, false)
	assert.True(t, ok)
	assert.Equal(t, len(rtpPkt), len(out))
	assert.Same(t, &rtpPkt[0], &out[0])
	// RTCP with the client's report SSRC on a plain track is not judged.
	mine := ReceiverReport(c.ssrc, nil)
	out, ok = c.clientUnprotect(plain, nil, mine, true)
	assert.True(t, ok)
	assert.Equal(t, mine, out)
	out, ok = c.clientUnprotect(plain, nil, nil, true)
	assert.True(t, ok)
	assert.Empty(t, out)
}

// TestClientUDPProfile is the table of SETUP replies taken as UDP.
func TestClientUDPProfile(t *testing.T) {
	for _, tc := range []struct {
		reply, offered string
		keyed, want    bool
	}{
		{"RTP/AVP", "RTP/AVP", false, true},
		{"RTP/AVP/UDP", "RTP/AVP", false, true},
		{"rtp/avp", "RTP/AVP", true, true},
		{"RTP/SAVP", "RTP/SAVP", true, true},
		{"RTP/SAVP/UDP", "RTP/SAVP", true, true},
		{"RTP/AVP", "RTP/SAVP", true, true},
		// The twin of an RTP/AVP offer, for a media whose keys came under
		// RTP/AVP.
		{"RTP/SAVP", "RTP/AVP", true, true},
		{"RTP/SAVP/UDP", "RTP/AVP", true, true},
		// A plain media has nothing to unprotect RTP/SAVP with.
		{"RTP/SAVP", "RTP/AVP", false, false},
		{"RTP/AVP/TCP", "RTP/AVP", true, false},
		{"RTP/SAVP/TCP", "RTP/AVP", true, false},
		{"RTP/SAVPF", "RTP/AVP", true, false},
		{"", "RTP/AVP", true, false},
	} {
		assert.Equal(t, tc.want, clientUDPProfile(tc.reply, tc.offered, tc.keyed), "%q for %q, keyed %v", tc.reply, tc.offered, tc.keyed)
	}
}

// TestClientReport checks that a report is built and protected under the
// SSRC the client reports as at that moment, never one learned as the
// server's.
func TestClientReport(t *testing.T) {
	defer ClientSetDrawSSRC(func() uint32 { return 9 })()
	keys := srtp.NewKeys()
	c := &Client{ssrc: 5}
	tr := &clientTrack{srtp: srtp.NewContext(keys)}
	c.rrMu.Lock()
	c.clientAvoidSSRC(5)
	c.rrMu.Unlock()
	b, err := c.clientReport(tr, ReportBlock{SSRC: 5})
	require.NoError(t, err)
	got, err := srtp.NewContext(keys).UnprotectRTCP(nil, b)
	require.NoError(t, err)
	assert.Equal(t, ReceiverReport(9, []ReportBlock{{SSRC: 5}}), got)
	plain, err := c.clientReport(&clientTrack{}, ReportBlock{SSRC: 5})
	require.NoError(t, err)
	assert.Equal(t, ReceiverReport(9, []ReportBlock{{SSRC: 5}}), plain)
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
