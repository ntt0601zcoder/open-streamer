package rtmpplay

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// A kick of a player that stopped reading, its server stalled in a write,
// still returns at once; the player ends by the write timeout at the
// latest, counted as revoked.
func TestRTMPKickStalledPlayer(t *testing.T) {
	const writeTimeout = 3 * time.Second
	svc := sessions.New(sessions.Options{})
	e := start(t, Options{Queue: 32, WriteTimeout: writeTimeout, Sessions: svc}, shrinkSend)
	frames := looped(t, "h264_aac.ts", 4)
	gop, rest := firstGOP(frames)
	for _, f := range gop {
		e.h.Write(f)
	}
	play(t, e.url, rtmp.Config{Dial: smallRcvDial}) // never read
	rec := onlyRecord(t, svc)
	ctx, cancel := context.WithCancel(context.Background())
	done := feed(ctx, e.h, rest, 8)
	t.Cleanup(func() { cancel(); <-done })

	// Its queue overflowing means the server is blocked writing to it.
	require.Eventually(t, func() bool {
		st := e.h.Stats()
		return len(st) == 1 && st[0].Dropped > 0
	}, writeTimeout/2, time.Millisecond, "the player stalled")

	at := time.Now()
	require.True(t, svc.Kick(rec.ID), "the session is still open")
	assert.Less(t, time.Since(at), 100*time.Millisecond, "Kick returns at once")
	require.Eventually(t, func() bool { return e.srv.Stats().EndedRevoked == 1 },
		writeTimeout+time.Second, time.Millisecond, "ended by the write timeout at the latest")
	st := e.srv.Stats()
	assert.Zero(t, st.Players)
	assert.Zero(t, st.EndedDeadline, "a revoke, not a deadline")
	assert.Zero(t, st.EndedShutdown)
	assert.Zero(t, st.EndedWriteError)
	assert.Empty(t, e.h.Stats(), "unsubscribed")
}
