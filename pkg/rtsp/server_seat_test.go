package rtsp_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// seatHook is a ServerConfig.TakeSeat with free seats, or, when off, one
// that gives none.
type seatHook struct {
	off    bool
	mu     sync.Mutex
	free   int
	grants []any
}

func (h *seatHook) take(grant any) (func(), bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.grants = append(h.grants, grant)
	if h.off {
		return nil, true
	}
	if h.free == 0 {
		return nil, false
	}
	h.free--
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.free++
	}, true
}

func (h *seatHook) seats() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.free
}

// TakeSeat is asked at the first PLAY, with the session's grant, and holds
// in place of the session caps: a session without a seat is answered 503
// and may ask again, and a seat is free once its connection has ended.
func TestServerTakeSeat(t *testing.T) {
	hook := &seatHook{free: 2}
	srv, addr := startServer(t, newHandler(), rtsp.ServerConfig{
		MaxSessions: 1, MaxSessionsPerIP: 1, MaxSessionsPerPath: 1,
		Authorize: func(rtsp.AuthRequest) (any, bool) { return "g", true },
		TakeSeat:  hook.take,
	})
	a, b, c := dialRaw(t, addr), dialRaw(t, addr), dialRaw(t, addr)
	for _, r := range []*raw{a, b, c} {
		require.Equal(t, 200, r.setup(0, tcpOffer(0, 1)).StatusCode)
	}
	assert.Equal(t, 2, hook.seats(), "no seat is taken before PLAY")
	require.Equal(t, 200, a.play().StatusCode)
	require.Equal(t, 200, a.play().StatusCode, "a repeated PLAY takes no other seat")
	require.Equal(t, 200, b.play().StatusCode, "the caps of 1 do not hold")

	resp := c.play()
	assert.Equal(t, 503, resp.StatusCode)
	assert.Equal(t, "Service Unavailable", resp.Reason)
	assert.Equal(t, "10", resp.Header.Get("Retry-After"))
	assert.Equal(t, []any{"g", "g", "g"}, hook.grants)
	assert.Equal(t, uint64(1), srv.Stats().Rejected)
	assert.Equal(t, 2, srv.Stats().Sessions)

	_ = a.c.Close()
	require.Eventually(t, func() bool { return hook.seats() == 1 }, 2*time.Second, 5*time.Millisecond)
	assert.Equal(t, 200, c.play().StatusCode)
	require.NoError(t, srv.Close())
	assert.Equal(t, 2, hook.seats())
}

// A hook that gives no seat leaves the session to the caps.
func TestServerTakeSeatNone(t *testing.T) {
	_, addr := startServer(t, newHandler(), rtsp.ServerConfig{MaxSessionsPerPath: 1, TakeSeat: (&seatHook{off: true}).take})
	a, b := dialRaw(t, addr), dialRaw(t, addr)
	require.Equal(t, 200, a.setup(0, tcpOffer(0, 1)).StatusCode)
	require.Equal(t, 200, b.setup(0, tcpOffer(0, 1)).StatusCode)
	require.Equal(t, 200, a.play().StatusCode)
	assert.Equal(t, 404, b.play().StatusCode)
}
