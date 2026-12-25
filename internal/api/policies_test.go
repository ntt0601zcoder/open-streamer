package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// policySecret is the token secret of the test policies; no response may
// hold it.
const policySecret = "policy-secret-0123456789"

// geoPolicy is the policy the env's seedCam stores.
func geoPolicy() spec.Policy {
	return spec.Policy{
		Code: "geo", Name: "Vietnam only", RequireToken: true, TokenSecret: policySecret,
		AllowCountries: []string{"VN"}, DenyIPs: []string{"10.0.0.0/8"},
	}
}

// geoJSON is geoPolicy without its code, as a PUT body.
const geoJSON = `{"name":"Vietnam only","require_token":true,"token_secret":"` + policySecret +
	`","allow_countries":["VN"],"deny_ips":["10.0.0.0/8"]}`

// seedPolicy stores geoPolicy.
func (f *fakeBackend) seedPolicy() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.policies == nil {
		f.policies = map[string]spec.Policy{}
	}
	f.policies["geo"] = geoPolicy()
}

// Policies is every stored policy, unsorted on purpose.
func (f *fakeBackend) Policies() []spec.Policy {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("Policies")
	out := make([]spec.Policy, 0, len(f.policies))
	for _, p := range f.policies {
		out = append(out, p)
	}
	return out
}

func (f *fakeBackend) Policy(code string) (spec.Policy, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("Policy " + code)
	p, ok := f.policies[code]
	return p, ok
}

// PutPolicy resolves the mask and validates, as the real apply path does,
// and stores the policy.
func (f *fakeBackend) PutPolicy(_ context.Context, p spec.Policy, ifMatch string) (string, spec.Policy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("PutPolicy " + p.Code)
	f.ifMatch = append(f.ifMatch, ifMatch)
	f.gotPolicies = append(f.gotPolicies, p)
	if f.policyErr != nil {
		return "", spec.Policy{}, f.policyErr
	}
	var stored *spec.Policy
	if old, ok := f.policies[p.Code]; ok {
		stored = &old
	}
	p, err := p.Unmask(stored)
	var refused spec.UnmaskError
	if errors.As(err, &refused) {
		var list config.Errors
		for _, text := range refused {
			list = append(list, errors.New("spec: validate: "+text))
		}
		return "", spec.Policy{}, list
	}
	if err := p.Validate(); err != nil {
		// As config words it: the entry, then Validate's text without its
		// prefix.
		return "", spec.Policy{}, config.Errors{fmt.Errorf("policies[0] (%s): %w", p.Code, errors.Unwrap(err))}
	}
	applied := "created"
	if stored != nil {
		applied = "updated"
		if stored.Same(p) {
			applied = "unchanged"
		}
	}
	if f.policies == nil {
		f.policies = map[string]spec.Policy{}
	}
	f.policies[p.Code] = p
	return applied, p, nil
}

func (f *fakeBackend) DeletePolicy(_ context.Context, code, ifMatch string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("DeletePolicy " + code)
	f.ifMatch = append(f.ifMatch, ifMatch)
	if f.policyErr != nil {
		return f.policyErr
	}
	if _, ok := f.policies[code]; !ok {
		return config.ErrNoPolicy
	}
	delete(f.policies, code)
	return nil
}

// PolicyStatus answers a stored policy with fixed users and counts.
func (f *fakeBackend) PolicyStatus(code string) (PolicyStatus, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("PolicyStatus " + code)
	if _, ok := f.policies[code]; !ok {
		return PolicyStatus{}, false
	}
	return PolicyStatus{
		Code: code, Streams: []string{"cam", "cams-1"}, Templates: []string{"cams"},
		Refused: map[string]uint64{"ip_denied": 2, "missing": 0},
	}, true
}

func TestPolicyStatus(t *testing.T) {
	e := newEnv(t)
	e.be.seedPolicy()
	rec := e.do(http.MethodGet, "/api/v1/policies/geo/status", viewer...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"code":"geo","streams":["cam","cams-1"],"templates":["cams"],"refused":{"ip_denied":2,"missing":0}}`,
		rec.Body.String())
	assert.NotContains(t, rec.Body.String(), policySecret)

	rec = e.do(http.MethodGet, "/api/v1/policies/nope/status", viewer...)
	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "no such policy", errOf(t, rec).Message)
	e.be.reset()
	rec = e.do(http.MethodGet, "/api/v1/policies/a.b/status", viewer...)
	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Empty(t, e.be.callList(), "a code no policy can have is not asked")
}

func TestListPolicies(t *testing.T) {
	e := newEnv(t)
	rec := e.do(http.MethodGet, pathPolicies, viewer...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"policies":[]}`, rec.Body.String(), "[] and never null")

	e.be.seedPolicy()
	e.be.policies["a-open"] = spec.Policy{Code: "a-open"}
	e.be.policies["zz"] = spec.Policy{Code: "zz", DenyCountries: []string{"CN"}}
	rec = e.do(http.MethodGet, pathPolicies, viewer...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	var list policyList
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list.Policies, 3)
	assert.Equal(t, []string{"a-open", "geo", "zz"},
		[]string{list.Policies[0].Code, list.Policies[1].Code, list.Policies[2].Code}, "by code")
	assert.Equal(t, geoPolicy().Redacted(), list.Policies[1])
	assert.Equal(t, redact.Mask, list.Policies[1].TokenSecret)
	assert.Empty(t, list.Policies[0].TokenSecret, "no secret, no mask")
	assert.Equal(t, policySecret, e.be.policies["geo"].TokenSecret, "the stored policy is untouched")
}

func TestGetPolicy(t *testing.T) {
	e := newEnv(t)
	e.be.seedPolicy()
	stored := geoPolicy()
	rec := e.do(http.MethodGet, "/api/v1/policies/geo", viewer...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, stored.ETag(), rec.Header().Get("ETag"), "of the raw policy")
	assert.NotEqual(t, stored.Redacted().ETag(), rec.Header().Get("ETag"), "never of the redacted one")
	var got spec.Policy
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, stored.Redacted(), got)

	// A change of the secret alone changes the tag.
	other := stored
	other.TokenSecret = "another-secret-0123456789"
	e.be.policies["geo"] = other
	rec = e.do(http.MethodGet, "/api/v1/policies/geo", viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, other.ETag(), rec.Header().Get("ETag"))
	assert.NotEqual(t, stored.ETag(), rec.Header().Get("ETag"))

	// Missing, and a code no policy can have: the backend is not asked
	// for the latter.
	rec = e.do(http.MethodGet, "/api/v1/policies/nope", viewer...)
	require.Equal(t, http.StatusNotFound, rec.Code)
	doc := errOf(t, rec)
	assert.Equal(t, codeNotFound, doc.Code)
	assert.Equal(t, "no such policy", doc.Message)
	assert.Empty(t, rec.Header().Get("ETag"))
	for _, bad := range []string{"a%20b", "a.b", strings.Repeat("a", 65)} {
		e.be.reset()
		rec = e.do(http.MethodGet, "/api/v1/policies/"+bad, viewer...)
		require.Equal(t, http.StatusNotFound, rec.Code, bad)
		assert.Equal(t, "no such policy", errOf(t, rec).Message)
		assert.Empty(t, e.be.callList(), bad)
	}
}

// putPolicyAnswer decodes a policy PUT's answer.
func putPolicyAnswer(t *testing.T, body []byte) putPolicyResult {
	t.Helper()
	var res putPolicyResult
	require.NoError(t, json.Unmarshal(body, &res), string(body))
	return res
}

func TestPutPolicy(t *testing.T) {
	e := newEnv(t)
	rec := e.do(http.MethodPut, "/api/v1/policies/geo", with(editor, jsonBody(geoJSON), hdr("If-Match", `"abc"`))...)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	want := geoPolicy()
	assert.Equal(t, want.ETag(), rec.Header().Get("ETag"))
	res := putPolicyAnswer(t, rec.Body.Bytes())
	assert.Equal(t, "created", res.Applied)
	assert.Equal(t, want.Redacted(), res.Policy, "no code in the body: the path's")
	assert.Equal(t, []string{`"abc"`}, e.be.ifMatch, "If-Match reaches the backend verbatim")
	assert.Equal(t, want, e.be.policies["geo"])

	// The same policy again, its secret masked and its code in the body:
	// unchanged.
	rec = e.do(http.MethodPut, "/api/v1/policies/geo", with(editor,
		body("application/json; charset=utf-8", []byte(`{"code":"geo",`+strings.Replace(geoJSON[1:], policySecret, redact.Mask, 1))))...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "unchanged", putPolicyAnswer(t, rec.Body.Bytes()).Applied)
	assert.Equal(t, want.ETag(), rec.Header().Get("ETag"))
	assert.Equal(t, policySecret, e.be.policies["geo"].TokenSecret, "the mask kept the stored secret")

	// A change: updated.
	rec = e.do(http.MethodPut, "/api/v1/policies/geo", with(editor, jsonBody(`{"code":"geo","allow_countries":["VN","LA"]}`))...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	res = putPolicyAnswer(t, rec.Body.Bytes())
	assert.Equal(t, "updated", res.Applied)
	assert.Equal(t, []string{"VN", "LA"}, res.Policy.AllowCountries)
	assert.Equal(t, e.be.policies["geo"].ETag(), rec.Header().Get("ETag"))

	// The viewer may not write.
	e.be.reset()
	rec = e.do(http.MethodPut, "/api/v1/policies/geo", with(viewer, jsonBody(geoJSON))...)
	require.Equal(t, http.StatusForbidden, rec.Code)
	assert.Equal(t, codeForbidden, errOf(t, rec).Code)
	assert.Empty(t, e.be.callList())

	// Over the encoded limit but within the body's: the backend judges it.
	agents := make([]string, spec.MaxPolicyList)
	for i := range agents {
		agents[i] = fmt.Sprintf("%03d", i) + strings.Repeat("a", 253)
	}
	big, err := json.Marshal(spec.Policy{Code: "big", AllowUserAgents: agents})
	require.NoError(t, err)
	require.Greater(t, len(big), spec.MaxPolicyBytes)
	require.Less(t, len(big), spec.MaxPolicyBody)
	e.be.reset()
	rec = e.do(http.MethodPut, "/api/v1/policies/big", with(editor, jsonBody(string(big)))...)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	doc := errOf(t, rec)
	assert.Equal(t, codeInvalidConf, doc.Code)
	assert.Equal(t, []string{"policies[0] (big): the policy is larger than 65536 bytes encoded"}, doc.Errors)
	assert.Equal(t, []string{"PutPolicy big"}, e.be.callList())
}

func TestPutPolicyErrors(t *testing.T) {
	put := func(opts ...reqOpt) (string, string, []reqOpt) {
		return http.MethodPut, "/api/v1/policies/geo", with(editor, append([]reqOpt{jsonBody(geoJSON)}, opts...)...)
	}
	tooBig := `{"code":"geo","name":"` + strings.Repeat("a", spec.MaxPolicyBody) + `"}`
	type row struct {
		name   string
		err    error // what the Backend's PutPolicy returns
		req    func() (method, target string, opts []reqOpt)
		status int
		code   string
		errs   []string
	}
	rows := []row{
		{name: "not JSON", req: func() (string, string, []reqOpt) { return put(jsonBody(`{"name":`)) }, status: 400, code: codeBadRequest},
		{name: "two documents", req: func() (string, string, []reqOpt) { return put(jsonBody(geoJSON + geoJSON)) }, status: 400, code: codeBadRequest},
		{name: "an unknown field", req: func() (string, string, []reqOpt) { return put(jsonBody(`{"nope":1}`)) }, status: 400, code: codeBadRequest},
		{name: "an empty body", req: func() (string, string, []reqOpt) { return put(jsonBody("")) }, status: 400, code: codeBadRequest},
		{name: "another code", req: func() (string, string, []reqOpt) { return put(jsonBody(`{"code":"other"}`)) }, status: 400, code: codeBadRequest},
		{name: "too large", req: func() (string, string, []reqOpt) { return put(jsonBody(tooBig)) }, status: 413, code: codeTooLarge},
		{
			name: "too large, of unknown length", status: 413, code: codeTooLarge,
			req: func() (string, string, []reqOpt) {
				return put(jsonBody(tooBig), func(r *http.Request) { r.ContentLength = -1 })
			},
		},
		{name: "text/plain", req: func() (string, string, []reqOpt) { return put(body("text/plain", []byte(geoJSON))) }, status: 415, code: codeMediaType},
		{name: "no media type", req: func() (string, string, []reqOpt) { return put(body("", []byte(geoJSON))) }, status: 415, code: codeMediaType},
		{
			name: "an invalid config", err: config.Errors{errors.New("policies[0] (geo).allow_countries: needs sessions.geoip_db")},
			status: 422, code: codeInvalidConf, errs: []string{"policies[0] (geo).allow_countries: needs sessions.geoip_db"},
		},
		{name: "precondition failed", err: ErrPrecondition, status: 412, code: codePrecondition},
		{name: "the file changed", err: fmt.Errorf("server: %w", config.ErrStale), status: 409, code: codeChanged},
		{name: "skipped entries", err: ErrSkippedEntries, status: 409, code: codeSkipped},
		{name: "not written", err: fmt.Errorf("server: %w: disk full", config.ErrWrite), status: 500, code: codeWriteFailed},
	}
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.be.policyErr = c.err
			req := c.req
			if req == nil {
				req = func() (string, string, []reqOpt) { return put() }
			}
			method, target, opts := req()
			rec := e.do(method, target, opts...)
			require.Equal(t, c.status, rec.Code, rec.Body.String())
			doc := errOf(t, rec)
			assert.Equal(t, c.code, doc.Code)
			assert.NotEmpty(t, doc.Message)
			assert.Equal(t, c.errs, doc.Errors)
			assert.Empty(t, rec.Header().Get("ETag"), "an error has no ETag")
			assert.NotContains(t, rec.Body.String(), policySecret)
			if c.err == nil {
				assert.Empty(t, e.be.callList(), "refused before the backend")
			}
		})
	}

	// A code no policy can have is a 404, never asked of the backend.
	e := newEnv(t)
	rec := e.do(http.MethodPut, "/api/v1/policies/a%20b", with(editor, jsonBody(geoJSON))...)
	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "no such policy", errOf(t, rec).Message)
	assert.Empty(t, e.be.callList())
}

func TestDeletePolicy(t *testing.T) {
	e := newEnv(t)
	e.be.seedPolicy()
	rec := e.do(http.MethodDelete, "/api/v1/policies/geo", with(editor, hdr("If-Match", geoPolicy().ETag()))...)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Empty(t, rec.Body.String())
	assert.Equal(t, []string{geoPolicy().ETag()}, e.be.ifMatch)
	assert.NotContains(t, e.be.policies, "geo")

	rec = e.do(http.MethodDelete, "/api/v1/policies/geo", editor...)
	require.Equal(t, http.StatusNotFound, rec.Code, "config.ErrNoPolicy")
	doc := errOf(t, rec)
	assert.Equal(t, codeNotFound, doc.Code)
	assert.Equal(t, "no such policy", doc.Message)

	e.be.policyErr = fmt.Errorf("server: %w", &PolicyInUseError{Streams: []string{"cam1"}, Templates: []string{"cams"}})
	rec = e.do(http.MethodDelete, "/api/v1/policies/geo", editor...)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	doc = errOf(t, rec)
	assert.Equal(t, codePolicyInUse, doc.Code)
	assert.Equal(t, "the policy is in use", doc.Message)
	assert.Equal(t, []string{"stream cam1", "template cams"}, doc.Errors)

	// The list stops at config.MaxErrors names, the streams first.
	many := make([]string, config.MaxErrors)
	for i := range many {
		many[i] = fmt.Sprintf("cam%03d", i)
	}
	e.be.policyErr = &PolicyInUseError{Streams: many, Templates: []string{"cams", "more"}}
	rec = e.do(http.MethodDelete, "/api/v1/policies/geo", editor...)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	doc = errOf(t, rec)
	require.Len(t, doc.Errors, config.MaxErrors+1)
	assert.Equal(t, "stream cam099", doc.Errors[config.MaxErrors-1])
	assert.Equal(t, "and 2 more", doc.Errors[config.MaxErrors])

	e.be.policyErr = ErrPrecondition
	assert.Equal(t, http.StatusPreconditionFailed, e.do(http.MethodDelete, "/api/v1/policies/geo", editor...).Code)
	e.be.policyErr = config.ErrStale
	assert.Equal(t, codeChanged, errOf(t, e.do(http.MethodDelete, "/api/v1/policies/geo", editor...)).Code)

	e.be.reset()
	e.be.policyErr = nil
	rec = e.do(http.MethodDelete, "/api/v1/policies/geo", viewer...)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = e.do(http.MethodDelete, "/api/v1/policies/a.b", editor...)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Empty(t, e.be.callList())
}

// The in-use error names streams and templates apart, sorted, and caps a
// long list.
func TestPolicyInUseError(t *testing.T) {
	err := &PolicyInUseError{Streams: []string{"zed", "cam1"}, Templates: []string{"cams", "a"}}
	assert.Equal(t, "api: the policy is in use by 2 streams and 2 templates", err.Error())
	assert.Equal(t, []string{"stream cam1", "stream zed", "template a", "template cams"}, err.names())
	assert.Equal(t, "api: the policy is in use by 1 stream and 0 templates",
		(&PolicyInUseError{Streams: []string{"x"}}).Error())

	many := &PolicyInUseError{}
	for i := range config.MaxErrors + 3 {
		many.Streams = append(many.Streams, fmt.Sprintf("s%03d", i))
	}
	e := newEnv(t)
	e.be.policyErr = many
	rec := e.do(http.MethodDelete, "/api/v1/policies/geo", editor...)
	require.Equal(t, http.StatusConflict, rec.Code)
	doc := errOf(t, rec)
	require.Len(t, doc.Errors, config.MaxErrors+1)
	assert.Equal(t, "and 3 more", doc.Errors[config.MaxErrors])
}

func TestPolicySecretNeverReturned(t *testing.T) {
	e := newEnv(t)
	e.be.seedPolicy()
	for _, rec := range []struct{ name, body string }{
		{"list", e.do(http.MethodGet, pathPolicies, viewer...).Body.String()},
		{"get as viewer", e.do(http.MethodGet, "/api/v1/policies/geo", viewer...).Body.String()},
		{"get as editor", e.do(http.MethodGet, "/api/v1/policies/geo", editor...).Body.String()},
		{"put", e.do(http.MethodPut, "/api/v1/policies/geo", with(editor, jsonBody(geoJSON))...).Body.String()},
		{"put new", e.do(http.MethodPut, "/api/v1/policies/other", with(editor, jsonBody(geoJSON))...).Body.String()},
	} {
		assert.NotContains(t, rec.body, policySecret, rec.name)
		assert.Contains(t, rec.body, `"token_secret":"`+redact.Mask+`"`, rec.name)
	}
	assert.NotContains(t, e.logs.String(), policySecret)
}
