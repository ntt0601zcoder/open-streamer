package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// Playback policies: writing them over the API, their status and tokens.

const (
	// polCode is the policy of the scenarios, and polSecret its token
	// secret.
	polCode   = "pol"
	polSecret = "policy-token-secret-0123456789"
)

// sessionsSecretLine matches the secret of the sessions section, and not a
// policy's, as GET /api/v1/config shows it.
var sessionsSecretLine = regexp.MustCompile(`(?m)^  token_secret: "?xxxxx"?$`)

// loopback is every client of the scenarios.
var loopback = []string{"127.0.0.0/8"}

// policed is sp with the policy polCode.
func policed(sp spec.Stream) spec.Stream {
	code := polCode
	sp.PlaybackPolicy = &code
	return sp
}

// putPolicyRaw is PUT /api/v1/policies/{code}.
func putPolicyRaw(t *testing.T, m *harness, p spec.Policy) apiResp {
	t.Helper()
	body, err := json.Marshal(p)
	require.NoError(t, err)
	return m.do(t, http.MethodPut, "/api/v1/policies/"+p.Code, body, "Content-Type", "application/json")
}

// putPolicy is putPolicyRaw, which must answer with the given applied; it
// returns the answer's policy.
func putPolicy(t *testing.T, m *harness, p spec.Policy, applied string) spec.Policy {
	t.Helper()
	r := putPolicyRaw(t, m, p)
	want := http.StatusOK
	if applied == "created" {
		want = http.StatusCreated
	}
	require.Equal(t, want, r.code, "PUT the policy %s: %s", p.Code, e2eShow(r.body))
	var out struct {
		Policy  spec.Policy `json:"policy"`
		Applied string      `json:"applied"`
	}
	require.NoError(t, json.Unmarshal(r.body, &out), "%s", e2eShow(r.body))
	require.Equal(t, applied, out.Applied, "PUT the policy %s: applied", p.Code)
	return out.Policy
}

// policyStatus is GET /api/v1/policies/{code}/status of polCode, as the
// viewer.
func policyStatus(t *testing.T, m *harness) api.PolicyStatus {
	t.Helper()
	status, body := m.as(viewerUser, viewerPW).get(t, "/api/v1/policies/"+polCode+"/status")
	require.Equal(t, http.StatusOK, status, "%s", e2eShow(body))
	var st api.PolicyStatus
	require.NoError(t, json.Unmarshal(body, &st), "%s", e2eShow(body))
	return st
}

// polToken is a play token of name under polSecret, in the policies' token
// format, valid for an hour.
func polToken(name string) string {
	return policy.Sign([]byte(polSecret), name, time.Now().Add(time.Hour))
}

// playlistCode is the status of one request of cam's HLS playlist with tok.
func playlistCode(t *testing.T, m *harness, tok string) int {
	t.Helper()
	return m.mediaGet(t, sessHLS.url(m, "cam", tok)).code
}

// refusedWith requires that cam's HLS playlist asked for with tok is refused
// once, for the policy's reason.
func refusedWith(t *testing.T, m *harness, tok, reason string) {
	t.Helper()
	before := policyStatus(t, m).Refused[reason]
	refuseOnce(t, m, sessHLS, "cam", tok, "")
	require.Equal(t, before+1, policyStatus(t, m).Refused[reason], "the status counts a refusal for %s", reason)
	require.InDelta(t, before+1, m.metric(t, "openstreamer_policy_refused_total", "policy", polCode, "reason", reason), 0,
		"the metric counts a refusal for %s", reason)
}

// playsHLS reads 8 s of cam's HLS with tok, which is several segments, and
// requires video and audio without a violation.
func playsHLS(t *testing.T, m *harness, tok string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runLimit)
	defer cancel()
	c, err := conform.ReadHLS(ctx, sessHLS.url(m, "cam", tok), conform.ReadOptions{Duration: 8 * time.Second, Timeout: readLimit})
	avEpochs(t, "cam's HLS", c, e2eScrubErr(err))
}

// polRefusals is openstreamer_play_refused_total{reason="policy"} of out.
func polRefusals(t *testing.T, m *harness, out sessions.Output) float64 {
	t.Helper()
	return sessRefused(t, m, out, "policy")
}
