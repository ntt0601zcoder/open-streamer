package httpts

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// The request's User-Agent and Referer reach the play gate: a policy's
// user-agent and domain rules judge them.
func TestHTTPTSPassesUA(t *testing.T) {
	h := hub.New(hub.Options{})
	defer h.Close()
	svc := sessions.New(sessions.Options{Lookup: func(served string) (sessions.Info, bool) {
		return sessions.Info{Stream: "s", Policy: "p"}, served == "s"
	}})
	svc.SetPolicies(policy.Compile([]spec.Policy{{
		Code: "p", AllowUserAgents: []string{"vlc"}, AllowedDomains: []string{"example.com"},
	}}, nil, 1))
	srv := gatedServer(t, h, svc)
	head := func(ua, ref string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodHead, srv.URL+"/live/s/stream.ts", nil)
		require.NoError(t, err)
		req.Header.Set("User-Agent", ua)
		if ref != "" {
			req.Header.Set("Referer", ref)
		}
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	assert.Equal(t, http.StatusOK, head("VLC/3.0.20", "https://play.example.com/x"))
	assert.Equal(t, http.StatusForbidden, head("curl/8", "https://play.example.com/x"))
	assert.Equal(t, http.StatusForbidden, head("VLC/3.0.20", ""))
	assert.Equal(t, http.StatusForbidden, head("VLC/3.0.20", "https://example.org/x"))
	got := svc.PolicyRefused("p")
	assert.Equal(t, uint64(1), got["user_agent_not_allowed"])
	assert.Equal(t, uint64(2), got["domain_not_allowed"])
}
