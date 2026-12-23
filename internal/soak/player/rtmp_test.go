package player

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/pkg/rtmp/rtmptest"
	"github.com/ntt0601zcoder/open-streamer/pkg/tlstest"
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
	assert.EqualValues(t, 4, p.Units, "a header is a message; the metadata is none")
	assert.Equal(t, "eof", p.Err)
	assert.Zero(t, p.Jumps, "a header stamped 0 says nothing")
	p = r.until("the second session", units(8))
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

func TestRTMPPlayerRefused(t *testing.T) {
	s := rtmptest.NewPlayServer(t, nil, rtmptest.PlayOptions{NotFound: true})
	p := start(t, Target{URL: s.URL("live/s")}).until("the refusal", func(p soak.Progress) bool { return p.Errors > 0 })
	assert.Equal(t, "refused", p.Err)
	assert.False(t, p.Connected)
	assert.Zero(t, p.Reconnects, "it never was connected")
}
