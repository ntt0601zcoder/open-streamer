package srtout

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// SRT carries no user agent and no Referer: an allow list of either
// refuses every caller, and a deny list of every printable character
// refuses none, so what reaches the gate is "".
func TestSRTNoUA(t *testing.T) {
	svc := sessions.New(sessions.Options{Lookup: func(served string) (sessions.Info, bool) {
		return sessions.Info{Stream: served, Policy: "p"}, true
	}})
	every := make([]string, 0, 0x7f-0x20)
	for c := byte(0x20); c < 0x7f; c++ {
		every = append(every, string(c))
	}
	set := func(p spec.Policy) {
		p.Code = "p"
		svc.SetPolicies(policy.Compile([]spec.Policy{p}, nil, 1))
	}
	e := start(t, Options{Sessions: svc})
	gop, rest := splitAtKey(looped(t, "h264_aac.ts", 8), 2)
	for _, f := range gop {
		e.h.Write(f)
	}
	require.True(t, e.h.Live())
	feeding(t, e.h, rest)

	set(spec.Policy{AllowUserAgents: []string{"a"}})
	_, err := dial(e.addr, "live/s", nil)
	require.Error(t, err)
	set(spec.Policy{AllowedDomains: []string{"example.com"}})
	_, err = dial(e.addr, "live/s", nil)
	require.Error(t, err)
	got := svc.PolicyRefused("p")
	assert.Equal(t, uint64(1), got["user_agent_not_allowed"])
	assert.Equal(t, uint64(1), got["domain_not_allowed"])

	set(spec.Policy{DenyUserAgents: every})
	readSome(t, e.addr, "live/s", nil)
	assert.Zero(t, svc.PolicyRefused("p")["user_agent_denied"])
}
