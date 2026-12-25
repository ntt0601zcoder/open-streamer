package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/geoip"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/geoip/geoiptest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// tsStreamYAML is a stream entry named name that serves HTTP-TS and names
// the policy code ("" names none).
func tsStreamYAML(name, code string) string {
	entry := "  - name: " + name + "\n"
	if code != "" {
		entry += "    playback_policy: " + code + "\n"
	}
	return entry + "    inputs:\n      - url: rtmp://src.example/live/" + name + "\n    outputs: {httpts: true}\n"
}

// policyText is a whole config with the streams, the policy entries and,
// when geo is set, sessions.geoip_db.
func policyText(geo string, policies []string, streams ...string) string {
	text := baseText(streams...)
	if geo != "" {
		text = strings.Replace(text, "users:\n", "sessions:\n  geoip_db: "+geo+"\n"+"users:\n", 1)
	}
	if len(policies) > 0 {
		text += policiesYAML(policies...)
	}
	return text
}

// authorizeTS asks the play gate about an HTTP-TS play of served from
// remote, as the HTTP-TS output does.
func (s *testServer) authorizeTS(served, remote string) (sessions.Grant, error) {
	return s.sessions.Authorize(sessions.Request{
		Output: sessions.HTTPTS, Served: served, Remote: netip.MustParseAddrPort(remote),
	})
}

// putConfigText applies text as PUT /api/v1/config does, with the ETag in
// force.
func (s *testServer) putConfigText(text string) error {
	s.t.Helper()
	_, etag := s.ConfigText()
	_, err := s.PutConfig(bg, []byte(text), etag)
	return err
}

// A policy edit is in force for the play gate as soon as the PUT returns;
// one whose write fails leaves the set in force as it was.
func TestApplySwapsPolicies(t *testing.T) {
	text := policyText("", []string{"  - code: p\n"}, tsStreamYAML("cam", "p"))
	s := testConfig(t, func(su *setup) { su.Text = text })
	s.generation("cam")
	_, err := s.authorizeTS("cam", "192.0.2.1:5000")
	require.NoError(t, err)

	_, _, err = s.PutPolicy(bg, spec.Policy{Code: "p", DenyIPs: []string{"192.0.2.1"}}, "")
	require.NoError(t, err)
	_, err = s.authorizeTS("cam", "192.0.2.1:5000")
	require.ErrorIs(t, err, sessions.ErrForbidden)
	assert.Equal(t, uint64(1), s.sessions.PolicyRefused("p")["ip_denied"])
	_, err = s.authorizeTS("cam", "192.0.2.2:5000")
	require.NoError(t, err)

	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("the directory cannot be made read-only for this user")
	}
	dir := filepath.Dir(s.path)
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, _, err = s.PutPolicy(bg, spec.Policy{Code: "p"}, "")
	require.Error(t, err, "the write fails")
	_, err = s.authorizeTS("cam", "192.0.2.1:5000")
	require.ErrorIs(t, err, sessions.ErrForbidden, "the old set stays in force")
	assert.Equal(t, []string{"192.0.2.1"}, s.Policies()[0].DenyIPs)
}

// policyStatusDoc is GET /api/v1/policies/{code}/status as a viewer.
func (s *testServer) policyStatusDoc(code string) (int, api.PolicyStatus) {
	s.t.Helper()
	res := s.do(http.MethodGet, "/api/v1/policies/"+code+"/status", "eye", "")
	var st api.PolicyStatus
	if res.code == http.StatusOK {
		require.NoError(s.t, json.Unmarshal([]byte(res.body), &st), res.body)
	}
	return res.code, st
}

// The status route lists the configured and runtime streams resolved to
// the policy, the templates that name it, and every refusal reason.
func TestPolicyStatusRoute(t *testing.T) {
	tmpls := templatesYAML(
		"  - name: cams\n    prefixes: [cams]\n    max_streams: 5\n    playback_policy: geo\n"+
			"    inputs:\n      - url: \"publish://\"\n    outputs: {hls: true}\n",
		"  - name: plain\n    inputs:\n      - url: rtmp://src.example/live/plain\n    outputs: {hls: true}\n",
		"  - name: pull\n    playback_policy: geo\n    inputs:\n      - url: rtmp://src.example/live/pull\n    outputs: {hls: true}\n")
	text := policyText("", []string{"  - code: geo\n    deny_ips: [192.0.2.1]\n", "  - code: other\n"},
		tsStreamYAML("zed", "geo"), tsStreamYAML("b", "other"), tsStreamYAML("c", ""),
		"  - name: d\n    template: pull\n",
		"  - name: e\n    template: pull\n    playback_policy: \"\"\n",
		"  - name: f\n    template: plain\n    playback_policy: geo\n") + tmpls
	s := testConfig(t, func(su *setup) { su.Text = text })
	require.Empty(t, s.ConfigStatus().LoadErrors)
	require.NoError(t, s.Manager().StartRuntime("cams-x", "cams"))

	code, st := s.policyStatusDoc("geo")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "geo", st.Code)
	assert.Equal(t, []string{"cams-x", "d", "f", "zed"}, st.Streams)
	assert.Equal(t, []string{"cams", "pull"}, st.Templates)
	require.Len(t, st.Refused, len(policy.Reasons))
	for _, r := range policy.Reasons {
		assert.Contains(t, st.Refused, string(r))
		assert.Zero(t, st.Refused[string(r)], r)
	}

	s.generation("zed")
	_, err := s.authorizeTS("zed", "192.0.2.1:5000")
	require.ErrorIs(t, err, sessions.ErrForbidden)
	_, st = s.policyStatusDoc("geo")
	assert.Equal(t, uint64(1), st.Refused["ip_denied"])

	code, st = s.policyStatusDoc("other")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, []string{"b"}, st.Streams)
	assert.Equal(t, []string{}, st.Templates)
	res := s.do(http.MethodGet, "/api/v1/policies/other/status", "eye", "")
	assert.Contains(t, res.body, `"templates":[]`)

	code, _ = s.policyStatusDoc("nope")
	assert.Equal(t, http.StatusNotFound, code)
	code, _ = s.policyStatusDoc("a.b")
	assert.Equal(t, http.StatusNotFound, code)
}

// A /dvr/ request is judged by the policy of the resolved stream in force,
// whether it runs or not.
func TestTimeshiftInfoPolicy(t *testing.T) {
	text := policyText("", []string{"  - code: p\n    deny_ips: [192.0.2.1]\n"},
		tsStreamYAML("cam", "p"), "  - name: off\n    disabled: true\n    playback_policy: p\n"+
			"    inputs:\n      - url: rtmp://src.example/live/off\n    outputs: {httpts: true}\n")
	s := testConfig(t, func(su *setup) { su.Text = text })
	for _, name := range []string{"cam", "off"} {
		info, ok := s.timeshiftInfo(name)
		require.True(t, ok, name)
		assert.Equal(t, sessions.Info{Stream: name, Policy: "p"}, info, name)
		_, err := s.sessions.Authorize(sessions.Request{
			Output: sessions.HLS, Served: name, Timeshift: true, Remote: netip.MustParseAddrPort("192.0.2.1:5000"),
		})
		require.ErrorIs(t, err, sessions.ErrForbidden, name)
		_, err = s.sessions.Authorize(sessions.Request{
			Output: sessions.HLS, Served: name, Timeshift: true, Remote: netip.MustParseAddrPort("192.0.2.2:5000"),
		})
		require.NoError(t, err, name)
	}
	assert.Equal(t, uint64(2), s.sessions.PolicyRefused("p")["ip_denied"])
}

func TestLookupOfNilDB(t *testing.T) {
	assert.Nil(t, lookupOf(nil))
	path := filepath.Join(t.TempDir(), "geo.mmdb")
	require.NoError(t, os.WriteFile(path, geoiptest.Build(t, map[string]string{"10.0.0.0/8": "VN"}), 0o600))
	db, err := geoip.Open(path)
	require.NoError(t, err)
	l := lookupOf(db)
	require.NotNil(t, l)
	for _, a := range []string{"10.1.2.3", "192.0.2.1"} {
		addr := netip.MustParseAddr(a)
		gc, gok := l.Country(addr)
		wc, wok := db.Country(addr)
		assert.Equal(t, wc, gc, a)
		assert.Equal(t, wok, gok, a)
	}
}

// A start that cannot read sessions.geoip_db fails closed: a policy with a
// country rule refuses every request with geoip_unavailable, others admit
// as usual, and a reload that reads the file lifts it.
func TestStartGeoIPUnreadableFailsClosed(t *testing.T) {
	path := filepath.Join(geoDir(t), "missing.mmdb")
	text := policyText(path, []string{"  - code: geo\n    deny_countries: [ZZ]\n", "  - code: open\n    deny_ips: [192.0.2.9]\n"},
		tsStreamYAML("cam", "geo"), tsStreamYAML("cam2", "open"))
	s := testConfig(t, func(su *setup) { su.Text = text })
	require.Contains(t, s.ConfigStatus().LoadErrors, "sessions.geoip_db: the file cannot be read")
	s.generation("cam")
	s.generation("cam2")

	_, err := s.authorizeTS("cam", "10.1.2.3:5000")
	require.ErrorIs(t, err, sessions.ErrForbidden)
	assert.Equal(t, uint64(1), s.sessions.PolicyRefused("geo")["geoip_unavailable"])
	_, err = s.authorizeTS("cam2", "10.1.2.3:5000")
	require.NoError(t, err, "a policy without country rules")

	writeGeo(t, path, map[string]string{"10.0.0.0/8": "VN"}, time.Now())
	_, err = s.Reload(bg)
	require.NoError(t, err)
	_, err = s.authorizeTS("cam", "10.1.2.3:5000")
	require.NoError(t, err)
	assert.Equal(t, uint64(1), s.sessions.PolicyRefused("geo")["geoip_unavailable"])
	assert.NotContains(t, s.logs.String(), "secret-dir-123")
}

// TestPolicySwapUnderAdmits is Review Focus 6 (run it with -race):
// admissions that race applies swapping both the GeoIP DB and the policy
// set are judged by a set and the DB it was compiled with, never by one
// without the other.
func TestPolicySwapUnderAdmits(t *testing.T) {
	dir := geoDir(t)
	vn := geoiptest.Build(t, map[string]string{"10.0.0.0/8": "VN"})
	de := geoiptest.Build(t, map[string]string{"10.0.0.0/8": "DE"})
	path := filepath.Join(dir, "geo.mmdb")
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, os.WriteFile(path, vn, 0o600))
	require.NoError(t, os.Chtimes(path, time.Time{}, base))
	textOf := func(deny string) string {
		return policyText(path, []string{"  - code: geo\n    allow_countries: [VN]\n    deny_ips: " + deny + "\n"},
			tsStreamYAML("cam", "geo"))
	}
	s := testConfig(t, func(su *setup) { su.Text = textOf("[]") })
	s.generation("cam")

	var stop atomic.Bool
	var admitted, refused, wrong atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for !stop.Load() {
				g, err := s.authorizeTS("cam", "10.1.2.3:5000")
				switch {
				case err == nil:
					admitted.Add(1)
					s.sessions.Open(g, sessions.Detail{}, nil).Close()
				case errors.Is(err, sessions.ErrForbidden):
					refused.Add(1)
				default:
					wrong.Add(1)
				}
			}
		})
	}
	for i := range 50 {
		next, deny := de, `["192.0.2.1"]`
		if i%2 == 1 {
			next, deny = vn, "[]"
		}
		require.NoError(t, os.WriteFile(path, next, 0o600))
		require.NoError(t, os.Chtimes(path, time.Time{}, base.Add(time.Duration(i+1)*time.Second)))
		require.NoError(t, s.putConfigText(textOf(deny)), i)
	}
	stop.Store(true)
	wg.Wait()

	assert.Zero(t, wrong.Load())
	got := s.sessions.PolicyRefused("geo")
	for r, n := range got {
		if r != string(policy.CountryNotAllowed) {
			assert.Zero(t, n, r)
		}
	}
	assert.Equal(t, uint64(refused.Load()), got[string(policy.CountryNotAllowed)], "every refusal is country_not_allowed")
	assert.InDelta(t, float64(refused.Load()), s.metric("openstreamer_play_refused_total", "output", "httpts", "reason", "policy"), 0,
		"no refusal of another kind, unknown_policy included")
	t.Logf("admitted %d, refused %d", admitted.Load(), refused.Load())
}

// TestRemovePolicyAndReferencesNoGap is Review Focus 8: one write that
// removes a policy and every reference to it refuses and revokes no viewer
// between the swap of the set and the streams taking their new specs.
func TestRemovePolicyAndReferencesNoGap(t *testing.T) {
	text := policyText("", []string{"  - code: p\n    deny_ips: [192.0.2.1]\n"}, tsStreamYAML("cam", "p"))
	s := testConfig(t, func(su *setup) { su.Text = text })
	gen := s.generation("cam")
	g, err := s.authorizeTS("cam", "10.1.2.3:5000")
	require.NoError(t, err)
	x := s.sessions.Open(g, sessions.Detail{}, nil)
	t.Cleanup(x.Close)
	s.sessions.Sweep(time.Now())
	require.Empty(t, x.Revoked())

	var ran atomic.Bool
	s.afterPolicySwap = func() {
		ran.Store(true)
		pi, ok := s.Manager().PlayInfo("cam")
		assert.True(t, ok)
		assert.Equal(t, "p", pi.Policy, "the hook runs before the stream takes its new spec")
		_, err := s.authorizeTS("cam", "10.1.2.3:5000")
		assert.NoError(t, err, "not unknown_policy")
		_, err = s.authorizeTS("cam", "192.0.2.1:5000")
		assert.ErrorIs(t, err, sessions.ErrForbidden, "the retired rules are in force")
		s.sessions.Sweep(time.Now())
		assert.Empty(t, x.Revoked(), "not revoked with policy")
	}
	require.NoError(t, s.putConfigText(policyText("", nil, tsStreamYAML("cam", ""))))
	s.afterPolicySwap = nil
	require.True(t, ran.Load())

	assert.Empty(t, x.Revoked())
	s.sessions.Sweep(time.Now())
	assert.Empty(t, x.Revoked())
	pi, ok := s.Manager().PlayInfo("cam")
	require.True(t, ok)
	assert.Empty(t, pi.Policy)
	assert.Equal(t, gen, s.generation("cam"))
	code, _ := s.policyStatusDoc("p")
	assert.Equal(t, http.StatusNotFound, code)
	for _, smp := range s.scrape() {
		assert.NotEqual(t, "p", smp.Labels["policy"], smp.Name)
	}
	assert.Empty(t, s.Policies())
	res := s.do(http.MethodGet, "/api/v1/policies", "eye", "")
	require.Equal(t, http.StatusOK, res.code)
	assert.JSONEq(t, `{"policies":[]}`, res.body)
	assert.Equal(t, policy.IPDenied, s.policySetInForce().Rules("p", policy.Request{Addr: netip.MustParseAddr("192.0.2.1")}),
		"retired until the next apply")

	// The next apply drops the retired p.
	require.NoError(t, s.putConfigText(policyText("", nil, tsStreamYAML("cam", ""))+"# another apply\n"))
	assert.Equal(t, policy.Unknown, s.policySetInForce().Rules("p", policy.Request{Addr: netip.MustParseAddr("10.1.2.3")}))
}
