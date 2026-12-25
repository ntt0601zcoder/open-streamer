package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// polSecret is the token secret of the test policies.
const polSecret = "POLICY-SECRET-0123456789"

// policiesYAML is a policies section of the given entries.
func policiesYAML(entries ...string) string { return "policies:\n" + strings.Join(entries, "") }

// polStreamYAML is a stream entry named name that names the policy code.
func polStreamYAML(name, code string) string {
	return "  - name: " + name + "\n    playback_policy: " + code +
		"\n    inputs:\n      - url: rtmp://src.example/live/" + name + "\n    outputs: {hls: true}\n"
}

// tokPolicy is a policy that requires its own token.
func tokPolicy(code string) spec.Policy {
	return spec.Policy{Code: code, Name: "tokens", RequireToken: true, TokenSecret: polSecret, DenyIPs: []string{"10.0.0.0/8"}}
}

func codes(list []spec.Policy) []string {
	out := make([]string, len(list))
	for i, p := range list {
		out[i] = p.Code
	}
	return out
}

func TestPutPolicyCreatesAndWrites(t *testing.T) {
	s := testConfig(t, nil)
	ctx := context.Background()
	applied, stored, err := s.PutPolicy(ctx, tokPolicy("geo"), "")
	require.NoError(t, err)
	assert.Equal(t, "created", applied)
	assert.Equal(t, tokPolicy("geo"), stored)
	file := s.fileText()
	assert.Contains(t, file, "policies:\n")
	assert.Contains(t, file, "- code: geo\n")
	assert.Contains(t, file, polSecret, "the file holds the secret")
	assert.Equal(t, []spec.Policy{tokPolicy("geo")}, s.Policies())
	got, ok := s.Policy("geo")
	require.True(t, ok)
	assert.Equal(t, tokPolicy("geo"), got)

	// The masked secret keeps the stored one, and nothing is rewritten.
	masked := tokPolicy("geo").Redacted()
	require.Equal(t, redact.Mask, masked.TokenSecret)
	applied, stored, err = s.PutPolicy(ctx, masked, tokPolicy("geo").ETag())
	require.NoError(t, err)
	assert.Equal(t, "unchanged", applied)
	assert.Equal(t, polSecret, stored.TokenSecret)
	assert.Equal(t, file, s.fileText(), "an unchanged policy rewrites nothing")

	// An edit: updated, the secret kept.
	masked.AllowIPs = []string{"192.0.2.0/24"}
	applied, stored, err = s.PutPolicy(ctx, masked, "*")
	require.NoError(t, err)
	assert.Equal(t, "updated", applied)
	assert.Equal(t, polSecret, stored.TokenSecret)
	assert.Equal(t, []string{"192.0.2.0/24"}, stored.AllowIPs)
	assert.Contains(t, s.fileText(), "192.0.2.0/24")
	assert.Equal(t, 1, strings.Count(s.fileText(), polSecret))

	// A new code with the mask has no secret to keep.
	_, _, err = s.PutPolicy(ctx, tokPolicy("other").Redacted(), "")
	var list config.Errors
	require.ErrorAs(t, err, &list)
	assert.Equal(t, "spec: validate: token_secret: holds the redaction mask and no secret is stored; send the real value", list[0].Error())

	// Over HTTP: the routes are wired, and the secret never comes back.
	res := s.do(http.MethodPut, "/api/v1/policies/open", "ops", `{"name":"open"}`)
	require.Equal(t, http.StatusCreated, res.code, res.body)
	assert.NotEmpty(t, res.header.Get("ETag"))
	res = s.do(http.MethodGet, "/api/v1/policies", "eye", "")
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.NotContains(t, res.body, polSecret)
	var doc struct {
		Policies []spec.Policy `json:"policies"`
	}
	require.NoError(t, json.Unmarshal([]byte(res.body), &doc))
	assert.Equal(t, []string{"geo", "open"}, codes(doc.Policies))
	res = s.do(http.MethodGet, "/api/v1/policies/geo", "eye", "")
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.Equal(t, stored.ETag(), res.header.Get("ETag"))
	res = s.do(http.MethodDelete, "/api/v1/policies/open", "ops", "", "If-Match", res.header.Get("ETag"))
	assert.Equal(t, http.StatusPreconditionFailed, res.code, "geo's tag is not open's")
	res = s.do(http.MethodDelete, "/api/v1/policies/open", "ops", "")
	require.Equal(t, http.StatusNoContent, res.code, res.body)
	assert.Equal(t, []string{"geo"}, codes(s.Policies()))
}

func TestPutPolicyIfMatch(t *testing.T) {
	s := testConfig(t, nil)
	ctx := context.Background()
	_, _, err := s.PutPolicy(ctx, tokPolicy("geo"), "*")
	require.ErrorIs(t, err, api.ErrPrecondition, "* on a code that is not in force")
	_, _, err = s.PutPolicy(ctx, tokPolicy("geo"), `"0011223344556677"`)
	require.ErrorIs(t, err, api.ErrPrecondition)
	assert.Empty(t, s.Policies())

	_, stored, err := s.PutPolicy(ctx, tokPolicy("geo"), "")
	require.NoError(t, err)
	edit := stored
	edit.Name = "renamed"
	_, _, err = s.PutPolicy(ctx, edit, `"0011223344556677"`)
	require.ErrorIs(t, err, api.ErrPrecondition)
	_, stored, err = s.PutPolicy(ctx, edit, stored.ETag())
	require.NoError(t, err)
	assert.Equal(t, "renamed", stored.Name)

	require.ErrorIs(t, s.DeletePolicy(ctx, "geo", tokPolicy("geo").ETag()), api.ErrPrecondition, "the old tag")
	require.ErrorIs(t, s.DeletePolicy(ctx, "nope", "*"), api.ErrPrecondition)
	require.ErrorIs(t, s.DeletePolicy(ctx, "nope", ""), config.ErrNoPolicy)
	require.NoError(t, s.DeletePolicy(ctx, "geo", stored.ETag()))
	assert.Empty(t, s.Policies())
	assert.Contains(t, s.fileText(), "policies: []")

	// A hand edit that no reload took refuses both writes.
	s.handEdit(s.fileText() + "# a hand edit\n")
	_, _, err = s.PutPolicy(ctx, tokPolicy("geo"), "")
	require.ErrorIs(t, err, config.ErrStale)
	require.ErrorIs(t, s.DeletePolicy(ctx, "geo", ""), config.ErrStale)
}

func TestDeletePolicyInUse(t *testing.T) {
	s := testConfig(t, func(su *setup) {
		su.Text = baseText(polStreamYAML("cam", "geo"), polStreamYAML("door", `""`), streamYAML("hall", "{hls: true}")) +
			policiesYAML("  - code: geo\n    deny_ips: [10.0.0.0/8]\n", "  - code: spare\n") +
			templatesYAML("  - name: cams\n    playback_policy: geo\n", "  - name: plain\n    outputs: {hls: true}\n")
	})
	ctx := context.Background()
	before := s.fileText()
	err := s.DeletePolicy(ctx, "geo", "")
	var inUse *api.PolicyInUseError
	require.ErrorAs(t, err, &inUse)
	assert.Equal(t, []string{"cam"}, inUse.Streams)
	assert.Equal(t, []string{"cams"}, inUse.Templates)
	assert.Equal(t, before, s.fileText(), "nothing is written")
	assert.Equal(t, []string{"geo", "spare"}, codes(s.Policies()))

	res := s.do(http.MethodDelete, "/api/v1/policies/geo", "ops", "")
	require.Equal(t, http.StatusConflict, res.code, res.body)
	assert.Contains(t, res.body, `"code":"policy_in_use"`)
	assert.Contains(t, res.body, `"errors":["stream cam","template cams"]`)

	require.NoError(t, s.DeletePolicy(ctx, "spare", ""))
	assert.Equal(t, []string{"geo"}, codes(s.Policies()))
	assert.NotContains(t, s.fileText(), "spare")
}

func TestPutPolicyCountryWithoutGeoIP(t *testing.T) {
	s := testConfig(t, nil)
	_, _, err := s.PutPolicy(context.Background(), spec.Policy{Code: "geo", AllowCountries: []string{"VN"}}, "")
	var list config.Errors
	require.ErrorAs(t, err, &list)
	require.Len(t, list, 1)
	assert.Equal(t, "policies[0] (geo).allow_countries: needs sessions.geoip_db", list[0].Error())
	assert.Empty(t, s.Policies())
	assert.NotContains(t, s.fileText(), "policies")
}

func TestPolicyEditRestartsNothing(t *testing.T) {
	s := testConfig(t, func(su *setup) {
		su.Text = baseText(polStreamYAML("cam", "geo")) + policiesYAML("  - code: geo\n    deny_ips: [10.0.0.0/8]\n")
	})
	gen := s.generation("cam")
	st, ok := s.Manager().Status("cam")
	require.True(t, ok)
	rebuilds := st.Rebuilds

	edit := spec.Policy{Code: "geo", DenyIPs: []string{"10.0.0.0/8", "192.0.2.0/24"}, RequireToken: true, TokenSecret: polSecret}
	outcome, _, res, err := s.putPolicy(context.Background(), edit, "")
	require.NoError(t, err)
	assert.Equal(t, "updated", outcome)
	assert.Equal(t, "unchanged", applied(t, res, "cam"))
	st, ok = s.Manager().Status("cam")
	require.True(t, ok)
	assert.Equal(t, gen, st.Generation)
	assert.Equal(t, rebuilds, st.Rebuilds)
	assert.Equal(t, "running", st.State)
}

func TestPoliciesServedAfterStart(t *testing.T) {
	s := testConfig(t, func(su *setup) {
		su.Text = baseText(polStreamYAML("cam", "a")) + policiesYAML(
			"  - code: a\n    deny_ips: [10.0.0.0/8]\n",
			"  - code: b\n    name: second\n",
			"  - code: c\n    allow_ips: [x]\n")
	})
	assert.Equal(t, []string{"a", "b"}, codes(s.Policies()))
	got, ok := s.Policy("a")
	require.True(t, ok)
	assert.Equal(t, []string{"10.0.0.0/8"}, got.DenyIPs)
	_, ok = s.Policy("c")
	assert.False(t, ok, "the broken one is left out")
	errs := s.ConfigStatus().LoadErrors
	assert.True(t, strings.Contains(strings.Join(errs, "\n"), "policies[2] (c).allow_ips[0]"), "%q", errs)

	// The in-use check works before the first apply.
	var inUse *api.PolicyInUseError
	require.ErrorAs(t, s.DeletePolicy(context.Background(), "a", ""), &inUse)
	assert.Equal(t, []string{"cam"}, inUse.Streams)

	// A PUT of the skipped code repairs it: it is new to the policies in
	// force.
	applied, _, err := s.PutPolicy(context.Background(), spec.Policy{Code: "c", AllowIPs: []string{"192.0.2.0/24"}}, "")
	require.NoError(t, err)
	assert.Equal(t, "created", applied)
	assert.Equal(t, []string{"a", "b", "c"}, codes(s.Policies()))
	assert.Equal(t, 1, strings.Count(s.fileText(), "code: c"))

	// A config without the key serves [], never nil.
	empty := testConfig(t, nil)
	require.NotNil(t, empty.Policies())
	assert.Empty(t, empty.Policies())
	res := empty.do(http.MethodGet, "/api/v1/policies", "eye", "")
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.JSONEq(t, `{"policies":[]}`, res.body)
}

// A code written twice: the start keeps the first entry and skips the
// second. A PUT of the first, unchanged, still removes the second, which
// every other edit would be refused for.
func TestPutPolicyRepairsSkippedRepeat(t *testing.T) {
	s := testConfig(t, func(su *setup) {
		su.Text = baseText() + policiesYAML("  - code: a\n    deny_ips: [10.0.0.0/8]\n", "  - code: a\n    name: second\n")
	})
	require.NotEmpty(t, s.ConfigStatus().LoadErrors)
	cur, ok := s.Policy("a")
	require.True(t, ok)

	applied, stored, err := s.PutPolicy(context.Background(), cur, "")
	require.NoError(t, err)
	assert.Equal(t, "updated", applied)
	assert.Equal(t, cur, stored)
	assert.Equal(t, 1, strings.Count(s.fileText(), "code: a"))
	assert.Contains(t, s.fileText(), "10.0.0.0/8")
	assert.Empty(t, s.ConfigStatus().LoadErrors)
}

// Policies and Policy hand out copies: a caller that changes one changes
// nothing in force.
func TestPoliciesAreCopies(t *testing.T) {
	s := testConfig(t, func(su *setup) {
		su.Text = baseText() + policiesYAML("  - code: a\n    deny_ips: [10.0.0.0/8]\n")
	})
	list := s.Policies()
	list[0].DenyIPs[0] = "changed"
	p, ok := s.Policy("a")
	require.True(t, ok)
	p.DenyIPs[0] = "changed too"
	p, _ = s.Policy("a")
	assert.Equal(t, []string{"10.0.0.0/8"}, p.DenyIPs)
	assert.Equal(t, "10.0.0.0/8", s.Policies()[0].DenyIPs[0])
}
