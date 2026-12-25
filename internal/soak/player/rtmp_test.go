package player

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp/rtmptest"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/tlstest"
)

func TestRTMPPlayerReconnects(t *testing.T) {
	// The server ends the stream after its tags: an unpublish.
	tags := []rtmp.FLVTag{
		{Type: rtmp.FLVScript, Data: []byte{2, 0, 10, 'o', 'n', 'M', 'e', 't', 'a', 'D', 'a', 't', 'a', 8, 0, 0, 0, 0, 0, 0, 9}},
		{Type: rtmp.FLVAudio, Timestamp: 0, Data: []byte{0xaf, 0, 0x11, 0x90}},
		avc(60000), aac(60010), avc(60040),
	}
	ca := tlstest.NewCA(t)
	s := rtmptest.NewPlayServer(t, tags, rtmptest.PlayOptions{TLS: ca.Server(t)})
	r := start(t, Target{URL: s.URL("live/s"), TLS: ca.Client()})
	p := r.until("the end", func(p soak.Progress) bool { return p.Errors == 1 })
	assert.EqualValues(t, 3, p.Units, "coded messages: neither the header nor the metadata is one")
	assert.Equal(t, "eof", p.Err)
	assert.Zero(t, p.Jumps, "a header stamped 0 says nothing")
	p = r.until("the second session", units(6))
	assert.EqualValues(t, 1, p.Reconnects)
	assert.Zero(t, p.Jumps, "a session start is a new origin")
	assert.InDelta(t, -1, p.WrapIn, 0)

	p = start(t, Target{URL: s.URL("live/s")}).until("no CA", func(p soak.Progress) bool { return p.Errors > 0 })
	assert.Equal(t, "tls", p.Err)
}

func TestRTMPBeyond24(t *testing.T) {
	play := func(tags ...rtmp.FLVTag) soak.Progress {
		s := rtmptest.NewPlayServer(t, tags, rtmptest.PlayOptions{Hold: true})
		return start(t, Target{URL: s.URL("live/s")}).until("every tag", units(uint64(len(tags))))
	}
	p := play(avc(0xfffff0), aac(0xfffff8), avc(0xffffff), avc(0x1000010), aac(0x1000018))
	assert.True(t, p.Beyond24)
	assert.Zero(t, p.Jumps)
	p = play(avc(0xfffff0), avc(0xffffff), avc(0), avc(40))
	assert.False(t, p.Beyond24)
	assert.EqualValues(t, 1, p.Jumps)
}

// The limit is 10 s of RTMP's own clock, milliseconds, on either track.
func TestRTMPJumpLimit(t *testing.T) {
	for _, tag := range []func(uint32) rtmp.FLVTag{avc, aac} {
		for step, want := range map[uint32]uint64{9000: 0, 20000: 1} {
			s := rtmptest.NewPlayServer(t, []rtmp.FLVTag{tag(1000), tag(1000 + step)}, rtmptest.PlayOptions{Hold: true})
			p := start(t, Target{URL: s.URL("live/s")}).until("both", units(2))
			assert.Equal(t, want, p.Jumps, "a step of %d ms", step)
		}
	}
}

// Beyond24 is of one session: the next starts below the boundary again.
func TestRTMPBeyond24Resets(t *testing.T) {
	p, err := newPlayer(Target{Row: "out-rtmp", URL: "rtmp://127.0.0.1/live/s"})
	require.NoError(t, err)
	for _, tc := range []struct {
		at   uint32
		want bool
	}{{max24 + 1, true}, {40, false}} {
		p.t.URL = rtmptest.NewPlayServer(t, []rtmp.FLVTag{avc(tc.at)}, rtmptest.PlayOptions{}).URL("live/s")
		assert.Equal(t, "eof", Category(p.session(t.Context(), func() {})))
		assert.Equal(t, tc.want, p.c.beyond24.Load(), "time %d", tc.at)
	}
}

func TestRTMPPlayerRefused(t *testing.T) {
	s := rtmptest.NewPlayServer(t, nil, rtmptest.PlayOptions{NotFound: true})
	p := start(t, Target{URL: s.URL("live/s")}).until("the refusal", func(p soak.Progress) bool { return p.Errors > 0 })
	assert.Equal(t, "refused", p.Err)
	assert.False(t, p.Connected)
	assert.Zero(t, p.Reconnects, "it never was connected")
}
