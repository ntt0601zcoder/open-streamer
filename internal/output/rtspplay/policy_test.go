package rtspplay

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// The request's User-Agent reaches the play gate: a policy's user-agent
// rules judge it.
func TestRTSPPlayPassesUA(t *testing.T) {
	g := newGate(t, false)
	g.svc = sessions.New(sessions.Options{
		Lookup: func(served string) (sessions.Info, bool) {
			return sessions.Info{Stream: "s", Policy: "ua"}, served == "s"
		},
		Now: g.clk.Now,
	})
	g.svc.SetPolicies(policy.Compile([]spec.Policy{{Code: "ua", AllowUserAgents: []string{"vlc"}}}, nil, 1))
	e := startLive(t, Options{Sessions: g.svc}, false)

	c := dialRaw(t, e.addr, nil)
	resp := c.do(t, "DESCRIBE", e.url, rtsp.Header{"User-Agent": {"VLC/3.0.20 LibVLC/3.0.20"}})
	assert.Equal(t, 200, resp.StatusCode)
	resp = c.do(t, "DESCRIBE", e.url, rtsp.Header{"User-Agent": {"Lavf/61"}})
	assert.Equal(t, 403, resp.StatusCode)
	resp = c.do(t, "DESCRIBE", e.url, nil)
	assert.Equal(t, 403, resp.StatusCode, "no user agent matches no allow list")
	assert.Equal(t, uint64(2), g.svc.PolicyRefused("ua")["user_agent_not_allowed"])
}
