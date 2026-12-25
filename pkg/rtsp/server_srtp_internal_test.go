package rtsp

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/srtp"
)

// ServerSetSRTPFirstSeq makes every SRTP track set up during the test start
// at seq, where the server draws it below 2^15. Call it before the server
// starts: the old draw comes back at cleanup, after the server has closed.
func ServerSetSRTPFirstSeq(t testing.TB, seq uint16) {
	t.Helper()
	old := srtpFirstSeq
	srtpFirstSeq = func() uint16 { return seq }
	t.Cleanup(func() { srtpFirstSeq = old })
}

func TestServerSRTPFirstSeqDraw(t *testing.T) {
	high := false
	for range 4096 {
		seq := srtpFirstSeq()
		require.Less(t, seq, uint16(1<<15))
		high = high || seq >= 1<<14
	}
	assert.True(t, high, "the draw uses all 15 bits")
}

func TestServerProfileKindSecure(t *testing.T) {
	for _, c := range []struct {
		protocol      string
		plain, secure transportKind
	}{
		{"RTP/AVP/TCP", transportTCP, transportTCP},
		{"rtp/avp", transportUDP, transportUDP},
		{"RTP/AVP/UDP", transportUDP, transportUDP},
		{"RTP/SAVP/TCP", transportNone, transportTCP},
		{"rtp/savp", transportNone, transportUDP},
		{"RTP/SAVP/UDP", transportNone, transportUDP},
		{"RTP/SAVPF", transportNone, transportNone},
		{"", transportNone, transportNone},
	} {
		assert.Equal(t, c.plain, profileKind(c.protocol, false), c.protocol)
		assert.Equal(t, c.secure, profileKind(c.protocol, true), c.protocol)
	}
	peer := net.ParseIP("192.0.2.7")
	savp := Transport{Protocol: "RTP/SAVP", Unicast: true, ClientPort: [2]int{5000, 5001}}
	savpTCP := Transport{Protocol: "RTP/SAVP/TCP", Unicast: true, Interleaved: [2]int{0, 1}}
	got, kind, ok := serverSelectTransport([]Transport{savp, savpTCP}, peer, true, transportNone, true)
	require.True(t, ok)
	assert.Equal(t, transportUDP, kind)
	assert.Equal(t, savp, got)
	got, kind, ok = serverSelectTransport([]Transport{savp, savpTCP}, peer, false, transportNone, true)
	require.True(t, ok, "without a pair the next offer is taken")
	assert.Equal(t, transportTCP, kind)
	assert.Equal(t, savpTCP, got)
	_, _, ok = serverSelectTransport([]Transport{savp, savpTCP}, peer, true, transportNone, false)
	assert.False(t, ok, "SAVP is unknown to a connection that is not SRTP")
	assert.Equal(t, "RTP/SAVP/TCP;unicast;interleaved=4-5;ssrc=00000002",
		transportReply(transportTCP, Transport{Protocol: "rtp/savp/tcp"}, [2]int{4, 5}, [2]int{}, 2), "the offered profile is echoed for TCP")
	assert.Equal(t, "RTP/SAVP;unicast;client_port=5000-5001;server_port=6970-6971;ssrc=00000003",
		transportReply(transportUDP, savp, [2]int{}, [2]int{6970, 6971}, 3))
}

func TestServerPlainReport(t *testing.T) {
	rr := ReceiverReport(7, nil)
	block := ReceiverReport(7, []ReportBlock{{SSRC: 9}})
	sr := BuildSenderReport(7, time.Unix(1, 0), 1, 1, 1)
	bye := BuildBye(7, "c", nil) // RR + SDES + BYE
	for _, b := range [][]byte{rr, block, sr, bye} {
		assert.True(t, serverPlainReport(b), "% x", b)
	}
	ctx := srtp.NewContext(srtp.NewKeys())
	protected := make([][]byte, 0, 4)
	for _, b := range [][]byte{rr, block, sr, bye} {
		p, err := ctx.ProtectRTCP(nil, b)
		require.NoError(t, err)
		protected = append(protected, p)
	}
	for _, b := range append(protected,
		nil, []byte{0x80}, rr[:6], bye[8:], // not led by a report
		append(bytes.Clone(rr), 0xff),                     // a tail that is no packet
		append(bytes.Clone(rr), 0x40, rtcpRR, 0, 0),       // a tail of another version
		append(bytes.Clone(rr), 0x80, rtcpRR, 0, 1, 0, 0), // a tail cut short
		[]byte{0x40, rtcpRR, 0, 1, 0, 0, 0, 7},            // version 1
		[]byte{0x80, 96, 0, 1, 0, 0, 0, 0},                // RTP
		[]byte{0x80, rtcpRR, 0, 2, 0, 0, 0, 7},            // longer than the datagram
		append(bytes.Clone(rr), make([]byte, 14)...),      // an SRTCP packet's length
		append(bytes.Clone(block), bytes.Repeat([]byte{0x80}, 14)...),
	) {
		assert.False(t, serverPlainReport(b), "% x", b)
	}
}

// TestServerSRTCPInRule checks the order of the inbound rule on the frame
// reader, without a network: unprotected, plain, replay, authentication
// failure, protocol error.
func TestServerSRTCPInRule(t *testing.T) {
	now := time.Unix(100, 0)
	srv := NewServer(nil, ServerConfig{Now: func() time.Time { return now }})
	keys := srtp.NewKeys()
	other := srtp.NewContext(srtp.NewKeys())
	client := srtp.NewContext(keys)
	protect := func(c *srtp.Context, b []byte) []byte {
		p, err := c.ProtectRTCP(nil, b)
		require.NoError(t, err)
		return p
	}
	rr := ReceiverReport(7, nil)
	good := protect(client, rr)
	flipped := protect(client, rr)
	flipped[len(flipped)-1] ^= 1
	type counts struct{ plain, replays, auth, protocol uint64 }
	read := func() counts {
		return counts{srv.nSRTCPPlain.Load(), srv.nSRTCPReplays.Load(), srv.nSRTCPAuth.Load(), srv.nProtocol.Load()}
	}
	c := &serverConn{srv: srv}
	c.sess = &ServerSession{c: c, tracks: make([]*serverTrack, 1), keys: []*srtp.Keys{&keys}}
	t0 := c.sess.addTrack(0, "u", transportTCP, Transport{Interleaved: [2]int{0, 1}})
	require.NotNil(t, t0.crypt)
	assert.Less(t, t0.seq0, uint16(1<<15))
	assert.True(t, c.sess.SRTP())
	for _, tc := range []struct {
		name  string
		in    []byte
		alive bool
		want  counts
	}{
		{"protected", good, true, counts{}},
		{"protected again", good, false, counts{replays: 1}},
		{"a flipped bit", flipped, false, counts{replays: 1, auth: 1}},
		// Another SSRC: the replay check runs before the tag, so a packet
		// under another key with an SSRC and index already seen is a replay.
		{"another key", protect(other, ReceiverReport(8, nil)), false, counts{replays: 1, auth: 2}},
		{"plain and short", rr, false, counts{plain: 1, replays: 1, auth: 2}},
		{"plain", BuildBye(7, "c", nil), false, counts{plain: 2, replays: 1, auth: 2}},
		{"empty", nil, false, counts{plain: 2, replays: 1, auth: 2, protocol: 1}},
		{"garbage", []byte{1, 2, 3, 4, 5, 6, 7}, false, counts{plain: 2, replays: 1, auth: 2, protocol: 2}},
		// The track's own SSRC as the sender, whole and under the track's
		// key, as the server's own report sent back would be.
		{"reflected", protect(client, BuildSenderReport(t0.ssrc, now, 1, 2, 3)), false, counts{plain: 2, replays: 1, auth: 3, protocol: 2}},
	} {
		frame := append([]byte{'$', 1, byte(len(tc.in) >> 8), byte(len(tc.in))}, tc.in...)
		c.br = bufio.NewReader(bytes.NewReader(frame))
		c.sess.lastSeen.Store(0)
		require.NoError(t, c.readFrame(), tc.name)
		assert.Equal(t, tc.alive, c.sess.lastSeen.Load() == now.UnixNano(), tc.name)
		assert.Equal(t, tc.want, read(), tc.name)
	}
}

// TestServerProtectPackets checks the second pass of WritePackets on both
// framings: every packet unprotects to what went in, and the frame lengths
// and datagram ends follow the longer packets.
func TestServerProtectPackets(t *testing.T) {
	keys := srtp.NewKeys()
	pkt := func(seq uint16, n int) []byte {
		b := make([]byte, 12+n)
		b[0], b[1], b[2], b[3], b[11] = 0x80, 96, byte(seq>>8), byte(seq), 9
		for i := range n {
			b[12+i] = byte(seq) + byte(i)
		}
		return b
	}
	plain := [][]byte{pkt(1, 5), pkt(2, 0), pkt(3, 1200)}

	// room is what WritePackets leaves after every packet for its tag.
	room := make([]byte, srtp.RTPOverhead)
	t.Run("udp", func(t *testing.T) {
		tr := &serverTrack{crypt: srtp.NewContext(keys)}
		var buf []byte
		ends := make([]int, 0, len(plain))
		for _, p := range plain {
			buf = append(append(buf, p...), room...)
			ends = append(ends, len(buf))
		}
		require.NoError(t, tr.protectPackets(buf, ends))
		rx := srtp.NewContext(keys)
		start := 0
		for i, end := range ends {
			assert.Equal(t, len(plain[i])+srtp.RTPOverhead, end-start)
			got, err := rx.UnprotectRTP(nil, buf[start:end])
			require.NoError(t, err)
			assert.Equal(t, plain[i], got)
			start = end
		}
		assert.Equal(t, len(buf), start)
	})
	t.Run("tcp", func(t *testing.T) {
		tr := &serverTrack{crypt: srtp.NewContext(keys)}
		var buf []byte
		for _, p := range plain {
			n := len(p) + srtp.RTPOverhead
			buf = append(buf, '$', 6, byte(n>>8), byte(n))
			buf = append(append(buf, p...), room...)
		}
		require.NoError(t, tr.protectPackets(buf, nil))
		out := buf
		rx := srtp.NewContext(keys)
		for i := range plain {
			require.GreaterOrEqual(t, len(out), 4)
			n := int(out[2])<<8 | int(out[3])
			assert.Equal(t, []byte{'$', 6}, out[:2])
			assert.Equal(t, len(plain[i])+srtp.RTPOverhead, n)
			got, err := rx.UnprotectRTP(nil, out[4:4+n])
			require.NoError(t, err)
			assert.Equal(t, plain[i], got)
			out = out[4+n:]
		}
		assert.Empty(t, out)
	})
	// The bytes are those of a protection into a buffer of its own.
	t.Run("in place is the same protection", func(t *testing.T) {
		tr := &serverTrack{crypt: srtp.NewContext(keys)}
		ref := srtp.NewContext(keys)
		var buf, want []byte
		ends := make([]int, 0, len(plain))
		for _, p := range plain {
			buf = append(append(buf, p...), room...)
			ends = append(ends, len(buf))
			var err error
			want, err = ref.ProtectRTP(want, p)
			require.NoError(t, err)
		}
		require.NoError(t, tr.protectPackets(buf, ends))
		assert.True(t, bytes.Equal(want, buf))
	})
	// A packet the context refuses fails the batch.
	t.Run("an error", func(t *testing.T) {
		tr := &serverTrack{crypt: srtp.NewContext(keys)}
		buf := append(append([]byte(nil), plain[0]...), room...)
		buf[0] = 0 // not RTP version 2
		require.ErrorIs(t, tr.protectPackets(buf, []int{len(buf)}), srtp.ErrMalformed)
	})
}

// TestServerSetupSecureNeedsKeys checks the guard of SETUP: an SRTP
// connection whose DESCRIBE answer holds no keys, which no path produces,
// is answered 500 and starts no session, rather than one that plays in
// clear.
func TestServerSetupSecureNeedsKeys(t *testing.T) {
	srv := NewServer(nil, ServerConfig{SRTP: true})
	c := &serverConn{srv: srv, tls: tls.Server(nil, &tls.Config{MinVersion: tls.VersionTLS12})}
	require.True(t, c.secure())
	c.described = &describedSDP{path: "live/cam", descs: []TrackDesc{{Payload: 96}}}
	req := &Request{Method: "SETUP", URL: "rtsp://host/live/cam/trackID=0", Header: Header{}}
	req.Header.Set("Transport", "RTP/SAVP/TCP;unicast;interleaved=0-1")
	resp := &Response{Header: Header{}}
	c.setup(req, resp)
	assert.Equal(t, 500, resp.StatusCode)
	assert.Nil(t, c.sess)
	assert.Empty(t, resp.Header.Get("Session"))

	// With the keys of a DESCRIBE the same SETUP starts an SRTP session.
	c.described.keys = serverDrawKeys(1)
	resp = &Response{Header: Header{}}
	c.setup(req, resp)
	require.Equal(t, 200, resp.StatusCode)
	require.NotNil(t, c.sess)
	assert.True(t, c.sess.SRTP())
	c.sess.cancel()
}
