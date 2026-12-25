package player

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp/rtsptest"
)

// run returns n packets of 25 fps from a sequence number and a time on.
func run(seq uint16, ts uint32, n int) []rtpPacket {
	out := make([]rtpPacket, 0, n)
	for i := range n {
		out = append(out, rtpPacket{seq: seq + uint16(i), ts: ts + uint32(i*frame), ssrc: 7})
	}
	return out
}

func TestRTSPPlayerUnwraps32(t *testing.T) {
	const from = 1<<32 - 5*second
	p := start(t, Target{URL: rtspPeer(t, run(0, from, 250)...)}).until("every packet", units(250))
	assert.EqualValues(t, 1, p.Wraps)
	assert.Zero(t, p.Jumps)
	assert.InDelta(t, float64(1<<32)/second-5, p.WrapIn, 0.1)

	p = start(t, Target{URL: rtspPeer(t, append(run(0, 0, 10), run(10, 30*second, 10)...)...)}).until("every packet", units(20))
	assert.EqualValues(t, 1, p.Jumps)
}

// Sound at 48 kHz: the time left to its wrap, and the 10 s of the limit, are
// counted on the clock that the SDP names.
func TestRTSPPlayerClockRate(t *testing.T) {
	const hz = 48000
	track := rtsp.TrackDesc{
		Codec: rtsp.CodecAAC, Payload: 96, ClockRate: hz, Channels: 2,
		AAC: &rtsp.AACFormat{Config: []byte{0x11, 0x90}, SizeLength: 13, IndexLength: 3, IndexDeltaLength: 3},
	}
	at := uint32(1<<32 - 60*hz)
	for step, want := range map[uint32]uint64{9 * hz: 0, 11 * hz: 1} {
		p := start(t, Target{URL: rtspPeerOf(t, track, rtpPacket{0, at, 7}, rtpPacket{1, at + step, 7})}).until("both packets", units(2))
		assert.Equal(t, want, p.Jumps, "a step of %d s", step/hz)
		assert.InDelta(t, 60-float64(step)/hz, p.WrapIn, 0.001)
	}
}

func TestPlayersCountLostRTSP(t *testing.T) {
	other := run(9000, 60*frame, 5)
	for i := range other {
		other[i].ssrc = 8
	}
	for name, tc := range map[string]struct {
		packets []rtpPacket
		want    uint64
	}{
		"three skipped once":  {append(run(100, 0, 10), run(113, 10*frame, 10)...), 1},
		"65535 to 0":          {run(65530, 0, 20), 0},
		"a step beyond a gap": {append(run(100, 0, 10), run(30000, 10*frame, 10)...), 1},
		"a new source":        {append(run(100, 0, 10), other...), 0},
		"repeated":            {append(run(100, 0, 10), run(109, 9*frame, 5)...), 0},
	} {
		n := uint64(len(tc.packets))
		p := start(t, Target{URL: rtspPeer(t, tc.packets...)}).until(name, units(n))
		assert.Equal(t, tc.want, p.Lost, name)
	}
}

// aus is a second of H.264 pictures and of AAC, as rtsptest loops them.
func aus() []rtsptest.TrackSource {
	v := rtsptest.TrackSource{
		Codec: rtsp.CodecH264, ClockRate: 90000,
		ParamSets: [][]byte{{0x67, 0x42, 0xc0, 0x1e, 0xd9, 0x00}, {0x68, 0xce, 0x3c, 0x80}},
	}
	for i := range uint32(25) {
		v.AUs = append(v.AUs, rtsptest.TestAU{TS: i * frame, NALUs: [][]byte{{0x41, 0, 0, 0}}})
	}
	return []rtsptest.TrackSource{v}
}

func TestRTSPPlayerUDP(t *testing.T) {
	s := rtsptest.NewServer(t, rtsptest.ServerOptions{Media: aus(), UDPGapAfter: 300 * time.Millisecond, UDPGap: 200 * time.Millisecond})
	r := start(t, Target{URL: s.URL("/live/s") + "?transport=udp"})
	p := r.until("a second of pictures", units(25))
	assert.EqualValues(t, 1, p.Lost, "one gap")
	assert.Zero(t, p.Jumps)
	assert.Zero(t, p.Errors, p.Err)
	var setup bool
	for _, q := range s.Requests() {
		assert.NotContains(t, q.URL, "transport")
		if q.Method == "SETUP" {
			setup = true
			assert.Contains(t, q.Header.Get("Transport"), "client_port")
		}
	}
	require.True(t, setup)

	no := rtsptest.NewServer(t, rtsptest.ServerOptions{Media: aus(), NoUDP: true})
	p = start(t, Target{URL: no.URL("/live/s") + "?transport=udp"}).until("no UDP", func(p soak.Progress) bool { return p.Errors > 0 })
	assert.Equal(t, "http-4xx", p.Err, "it does not fall back to TCP")
}
