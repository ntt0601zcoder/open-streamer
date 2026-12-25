package rtspplay

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// Twenty TCP players that stopped reading play on one token; once it
// expires, one Sweep returns at once and every record is gone; each session
// then ends in its own goroutine, counted as revoked, all within one write
// timeout of each other rather than one after the other.
func TestRTSPKickStalledPlayers(t *testing.T) {
	const n = 20
	const writeTimeout = 3 * time.Second
	g := newGate(t, true)
	e := startLive(t, Options{Sessions: g.svc, Server: rtsp.ServerConfig{WriteTimeout: writeTimeout, ConnHook: shrinkSend}}, false)

	tok := g.token(t, 30*time.Second, "shared")
	for range n {
		c := dialRaw(t, e.addr, smallRcvDial)
		c.setupPlay(t, e.url+"/trackID=0?token="+tok, e.url) // and never read again
	}
	g.record(t, n)

	g.clk.Set(t0.Add(31 * time.Second))
	begin := time.Now()
	g.svc.Sweep(g.clk.Now())
	assert.Less(t, time.Since(begin), 500*time.Millisecond, "Sweep returns at once")
	assert.Empty(t, g.records(), "every record is gone")

	waitStats(t, e, func(st Stats) bool { return st.EndedRevoked == n && st.Players == 0 })
	assert.Less(t, time.Since(begin), 2*writeTimeout, "the sessions ended side by side")
	st := e.srv.Stats()
	assert.Zero(t, st.EndedDeadline+st.EndedWriteError+st.EndedLeft+st.EndedShutdown)
	assert.Positive(t, st.Server.Timeouts, "the players were stalled: their writes ran out the write timeout")
}
