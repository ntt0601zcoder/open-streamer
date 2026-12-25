package ingest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp/rtmptest"
)

// heldTags is how many of the fixture's first tags a session sends to sit
// inside its hold: frames received, none of them out before the session
// ends or sends more.
const heldTags = 40

// waitHeld waits until r reports a hold, taken at at.
func waitHeld(t *testing.T, r Reader, at time.Time) {
	t.Helper()
	h, ok := r.(Holder)
	require.True(t, ok, "an RTMP reader is a Holder")
	require.Eventually(t, func() bool {
		got, held := h.HeldAt()
		return held && got.Equal(at)
	}, 10*time.Second, 2*time.Millisecond, "the reader reports the frames it holds, by Env.Now")
}

// waitReleased waits until r reports no hold.
func waitReleased(t *testing.T, r Reader) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, held := r.(Holder).HeldAt()
		return !held
	}, 10*time.Second, 2*time.Millisecond, "the reader holds nothing")
}

// Every RTMP reader reports the frames its session holds (Holder), so that
// the pipeline does not take a session inside its first second for an input
// that does not deliver; it reports none once they are out, or once the
// session is over.
func TestRTMPReadersReportTheirHold(t *testing.T) {
	tags := fixtureTags(t, "h264_aac.flv")
	require.Positive(t, heldAtEnd(t, tags[:heldTags]), "the session must stop inside its hold")
	past := pastHold(t, tags)
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	env := Env{Now: func() time.Time { return at }}

	t.Run("listen", func(t *testing.T) {
		port := freeTCPPort(t)
		url := "rtmp://127.0.0.1:" + port + "/live/s"
		ch := openAsync(t, context.Background(), rtmpListenURL(port, "live/s"), env)
		waitListening(t, "127.0.0.1:"+port)
		p := dialPublisher(t, url)
		for _, tg := range tags[:heldTags] {
			require.NoError(t, p.WriteTag(tg))
		}
		r := awaitOpen(t, ch)
		log := readAll(r)
		waitHeld(t, r, at)
		for _, tg := range tags[heldTags:past] {
			require.NoError(t, p.WriteTag(tg))
		}
		waitReleased(t, r)
		log.waitCount(t, 1)

		// The next publisher's hold is reported too, and ends with it. Close
		// returns once the server has closed the publisher, with an error
		// or not: the reader has retired it by then.
		_ = p.Close()
		p2 := dialPublisher(t, url)
		for _, tg := range tags[:heldTags] {
			require.NoError(t, p2.WriteTag(tg))
		}
		waitHeld(t, r, at)
		_ = p2.Close()
		waitReleased(t, r)
		log.stop(t, r)
		assert.Len(t, log.breaks, 1)
	})

	t.Run("pull", func(t *testing.T) {
		srv := rtmptest.NewPlayServer(t, tags[:heldTags], rtmptest.PlayOptions{Hold: true})
		r := openPull(t, context.Background(), srv.URL("live/s?mode=pull"), env)
		log := readAll(r)
		waitHeld(t, r, at)
		log.stop(t, r)

		whole := rtmptest.NewPlayServer(t, tags[:past], rtmptest.PlayOptions{Hold: true})
		r = openPull(t, context.Background(), whole.URL("live/s?mode=pull"), env)
		log = readAll(r)
		log.waitCount(t, 1)
		waitReleased(t, r)
		log.stop(t, r)
	})

	// A publish:// frame's arrival is its unit's, stamped by the publisher's
	// pump; the hold is reported by Env.Now, the time the frame was taken.
	t.Run("publish", func(t *testing.T) {
		reg := publish.NewRegistry(nil)
		t.Cleanup(reg.Close)
		ch := openPublishAsync(t, pubEnv(reg, env.Now), 0)
		pc, p := rtmpPublisher(t)
		require.NoError(t, reg.Offer(pubName, p, publish.OfferInfo{Authorized: true}))
		writeTags(t, pc, tags[:heldTags], false)
		r := awaitOpen(t, ch)
		log := readAll(r)
		waitHeld(t, r, at)
		log.stop(t, r)
	})
}
