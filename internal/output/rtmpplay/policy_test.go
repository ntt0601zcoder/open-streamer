package rtmpplay

import (
	"net"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// The connect's flashVer reaches the play gate as the user agent: a
// policy's user-agent rules judge it, through Admit and through the
// listener alike.
func TestRTMPPlayPassesFlashVer(t *testing.T) {
	svc := sessions.New(sessions.Options{Lookup: func(served string) (sessions.Info, bool) {
		return sessions.Info{Stream: "s", Policy: "ua"}, served == "s"
	}})
	svc.Configure(sessions.Settings{Secret: testSecret})
	allow := func(ua string) {
		svc.SetPolicies(policy.Compile([]spec.Policy{{Code: "ua", AllowUserAgents: []string{ua}}}, nil, 1))
	}
	allow("lnx 9")
	e := start(t, Options{Sessions: svc}, nil)
	gop, _ := firstGOP(looped(t, "h264_aac.ts", 1))
	for _, f := range gop {
		e.h.Write(f)
	}
	remote := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 7), Port: 5000}

	_, ok := e.srv.Admit("s", "", "LNX 9,0,124,2", remote, false)
	assert.True(t, ok)
	_, ok = e.srv.Admit("s", "", "curl/8", remote, false)
	assert.False(t, ok)
	_, ok = e.srv.Admit("s", "", "", remote, false)
	assert.False(t, ok, "no user agent matches no allow list")
	assert.Equal(t, uint64(2), svc.PolicyRefused("ua")["user_agent_not_allowed"])

	// Over the listener: the client's connect says LNX 9,0,124,2.
	c := play(t, e.url, rtmp.Config{})
	leave(t, e, c, nil)
	allow("vlc")
	mustNotPlay(t, e.url)
	assert.Equal(t, uint64(3), svc.PolicyRefused("ua")["user_agent_not_allowed"])
}
