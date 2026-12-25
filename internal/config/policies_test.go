package config

import (
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// polYAML is a policy entry of code with extra lines (already indented by
// 4), indented for the policies sequence.
func polYAML(code string, extra ...string) string {
	s := "  - code: " + code + "\n"
	for _, e := range extra {
		s += e + "\n"
	}
	return s
}

// polSecret is a policy's token secret in these tests.
const polSecret = "POLICYSECRET-0123456789"

// geoDB is a sessions section with a GeoIP DB and a token secret.
func geoDB() string {
	return sessionsYAML("token_secret: "+testSecret, "geoip_db: /var/lib/openstreamer/geoip/country.mmdb")
}

func TestParsePolicies(t *testing.T) {
	text := head() + geoDB() + "policies:\n" +
		polYAML("geo", "    name: Vietnam", "    allow_countries: [VN, la]", "    deny_ips: [192.0.2.7]") +
		polYAML("Tok_1", "    require_token: true", "    token_secret: "+polSecret, "    allowed_domains: [example.com]") +
		"streams:\n" + streamYAML("cam", "    playback_policy: geo") + streamYAML("off", `    playback_policy: ""`)
	p := parseOK(t, text)
	require.Len(t, p.Doc.Policies, 2)
	assert.Equal(t, "geo", p.Doc.Policies[0].Code)
	assert.Equal(t, "Tok_1", p.Doc.Policies[1].Code)
	assert.Equal(t, []string{"Tok_1", "geo"}, slices.Sorted(func(yield func(string) bool) {
		for k := range p.Policies {
			if !yield(k) {
				return
			}
		}
	}))
	assert.Equal(t, spec.Policy{Code: "geo", Name: "Vietnam", AllowCountries: []string{"VN", "la"}, DenyIPs: []string{"192.0.2.7"}}, p.Policies["geo"])
	assert.Equal(t, polSecret, p.Policies["Tok_1"].TokenSecret)
	require.Len(t, p.Doc.Streams, 2)
	assert.Equal(t, "geo", p.Doc.Streams[0].Policy())
	assert.Equal(t, spec.Lang(""), p.Doc.Streams[1].PlaybackPolicy, "the off value is kept raw")

	// No policies key: none, and a stream may not name one.
	p = parseOK(t, head()+"streams:\n"+streamYAML("cam"))
	assert.Empty(t, p.Doc.Policies)
	assert.Empty(t, p.Policies)
	p = parseOK(t, head()+"policies: []\nstreams:\n"+streamYAML("cam"))
	assert.Empty(t, p.Doc.Policies)
}

func TestParsePolicyErrors(t *testing.T) {
	big := strings.Repeat("a", 256)
	ua := make([]string, 0, spec.MaxPolicyList)
	for range spec.MaxPolicyList {
		ua = append(ua, big)
	}
	text := head() + "policies:\n" +
		polYAML("a") +
		polYAML("a", "    name: again") +
		polYAML("bad", "    allow_ips: [x]") +
		polYAML("colour", "    colour: red") +
		polYAML("big", "    deny_user_agents: ["+strings.Join(ua, ", ")+"]") +
		polYAML(`"a b"`) +
		polYAML("tok", "    token_secret: short") +
		"streams:\n" + streamYAML("cam")
	want := []string{
		`policies[1] (a).code: "a" is repeated (policies[0])`,
		`policies[2] (bad).allow_ips[0]: "x" is no address or CIDR, want one such as 192.0.2.7 or 10.0.0.0/8`,
		fmt.Sprintf("policies[3] (colour): line %d: field colour not found in type spec.Policy", lineOf(t, text, "    colour: red")),
		"policies[4] (big): the policy is larger than 65536 bytes encoded",
		`policies[5] ("a b").code: "a b" is not a policy code (1 to 64 of A-Z, a-z, 0-9, _ and -)`,
		"policies[6] (tok).token_secret: 5 bytes, want 16 to 256",
	}
	assert.Equal(t, want, errTexts(t, text, testOpt))

	// 101 policies: the entries past 100 are one error, naming the first
	// of them.
	many := head() + "policies:\n"
	for i := range spec.MaxPolicies + 3 {
		many += polYAML(fmt.Sprintf("p%d", i))
	}
	many += "streams:\n" + streamYAML("cam", "    playback_policy: p101") + streamYAML("ok", "    playback_policy: p99")
	assert.Equal(t, []string{
		"policies[100] (p100): 103 policies, want at most 100",
		fmt.Sprintf("streams[0] (cam): line %d: playback_policy: p101 was left out", lineOf(t, many, "  - name: cam")),
	}, errTexts(t, many, testOpt))
	p, skipped, err := ParseLenient([]byte(many), testOpt)
	require.NoError(t, err)
	assert.Len(t, p.Doc.Policies, spec.MaxPolicies)
	assert.Len(t, p.Policies, spec.MaxPolicies)
	assert.Len(t, skipped, 2)
	require.Len(t, p.Doc.Streams, 1)
	assert.Equal(t, "ok", p.Doc.Streams[0].Name)

	// A node-tree violation skips the entry, before every check's error.
	text = head() + "policies:\n" + polYAML("a", "    allow_ips: &x [10.0.0.1]") + polYAML("a") + "streams:\n" + streamYAML("cam")
	assert.Equal(t, []string{fmt.Sprintf("policies[0] (a): line %d: %s", lineOf(t, text, "&x"), msgAnchor)}, errTexts(t, text, testOpt))

	// A policies section that is no list is the YAML library's error.
	_, err = Parse([]byte(head()+"policies: {a: 1}\n"), testOpt)
	var se *SyntaxError
	require.ErrorAs(t, err, &se)
}

func TestPolicyCountriesNeedGeoIP(t *testing.T) {
	text := head() + "policies:\n" +
		polYAML("geo", "    allow_countries: [VN]") +
		polYAML("deny", "    deny_countries: [CN]") +
		polYAML("both", "    allow_countries: [VN]", "    deny_countries: [CN]") +
		polYAML("ips", "    allow_ips: [10.0.0.0/8]") +
		"streams:\n" + streamYAML("cam")
	assert.Equal(t, []string{
		"policies[0] (geo).allow_countries: needs sessions.geoip_db",
		"policies[1] (deny).deny_countries: needs sessions.geoip_db",
		"policies[2] (both).allow_countries: needs sessions.geoip_db",
		"policies[2] (both).deny_countries: needs sessions.geoip_db",
	}, errTexts(t, text, testOpt))

	// With geoip_db set, it parses: Parse does no I/O, and the file need
	// not exist.
	text = head() + sessionsYAML("geoip_db: /nonexistent/country.mmdb") + "policies:\n" +
		polYAML("geo", "    allow_countries: [VN]") + "streams:\n" + streamYAML("cam")
	p := parseOK(t, text)
	assert.Len(t, p.Policies, 1)
}

func TestPolicyRequireTokenNeedsSecret(t *testing.T) {
	text := head() + "policies:\n" + polYAML("tok", "    require_token: true") + "streams:\n" + streamYAML("cam")
	assert.Equal(t, []string{"policies[0] (tok).require_token: needs token_secret or sessions.token_secret"}, errTexts(t, text, testOpt))

	parseOK(t, head()+"policies:\n"+polYAML("tok", "    require_token: true", "    token_secret: "+polSecret)+"streams:\n"+streamYAML("cam"))
	parseOK(t, head()+sessionsYAML("token_secret: "+testSecret)+"policies:\n"+polYAML("tok", "    require_token: true")+"streams:\n"+streamYAML("cam"))
	// A policy secret without require_token is kept: a token it signs is
	// taken, and none is asked for.
	parseOK(t, head()+"policies:\n"+polYAML("tok", "    token_secret: "+polSecret)+"streams:\n"+streamYAML("cam"))
}

func TestStreamPolicyReference(t *testing.T) {
	text := head() + "policies:\n" + polYAML("geo", "    deny_ips: [10.0.0.0/8]") +
		"templates:\n" + tmplYAML("t", udpInput, "    playback_policy: nope") + tmplYAML("u", udpInput, "    playback_policy: geo") +
		"streams:\n" + streamYAML("cam", "    playback_policy: nope") +
		streamYAML("odd", `    playback_policy: "a b"`) +
		bareStream("inherits", "    template: u") +
		bareStream("own", "    template: u", "    playback_policy: geo") +
		bareStream("off", "    template: u", `    playback_policy: ""`)
	want := []string{
		`templates[0] (t).playback_policy: no policy named "nope"`,
		fmt.Sprintf(`streams[0] (cam): line %d: playback_policy: no policy named "nope"`, lineOf(t, text, "  - name: cam")),
		fmt.Sprintf(`streams[1] (odd): line %d: playback_policy: "a b" is not a policy code`, lineOf(t, text, "  - name: odd")),
	}
	assert.Equal(t, want, errTexts(t, text, testOpt))
	p, skipped, err := ParseLenient([]byte(text), testOpt)
	require.NoError(t, err)
	assert.Len(t, skipped, 3)
	require.Len(t, p.Doc.Streams, 3)
	assert.Equal(t, "geo", p.Resolved(p.Doc.Streams[0]).Policy(), "inherited")
	assert.Nil(t, p.Doc.Streams[0].PlaybackPolicy, "kept raw")
	assert.Equal(t, "geo", p.Resolved(p.Doc.Streams[1]).Policy())
	assert.Empty(t, p.Resolved(p.Doc.Streams[2]).Policy(), `"" turns the template's off`)

	// Lenient start: a bad policy is left out, and so is every stream and
	// template that names it.
	text = head() + "policies:\n" + polYAML("geo", "    allow_ips: [x]") + polYAML(`"a b"`) +
		"templates:\n" + tmplYAML("t", udpInput, "    playback_policy: geo") +
		"streams:\n" + streamYAML("cam", "    playback_policy: geo") + bareStream("viat", "    template: t") +
		streamYAML("quoted", `    playback_policy: "a b"`) + streamYAML("fine")
	p, skipped, err = ParseLenient([]byte(text), testOpt)
	require.NoError(t, err)
	assert.Empty(t, p.Doc.Policies)
	assert.Empty(t, p.Doc.Templates)
	require.Len(t, p.Doc.Streams, 1)
	assert.Equal(t, "fine", p.Doc.Streams[0].Name)
	got := make([]string, len(skipped))
	for i, e := range skipped {
		got[i] = e.Error()
	}
	assert.Equal(t, []string{
		`policies[0] (geo).allow_ips[0]: "x" is no address or CIDR, want one such as 192.0.2.7 or 10.0.0.0/8`,
		`policies[1] ("a b").code: "a b" is not a policy code (1 to 64 of A-Z, a-z, 0-9, _ and -)`,
		"templates[0] (t).playback_policy: geo was left out",
		fmt.Sprintf("streams[0] (cam): line %d: playback_policy: geo was left out", lineOf(t, text, "  - name: cam")),
		fmt.Sprintf("streams[1] (viat): line %d: template: t was left out", lineOf(t, text, "  - name: viat")),
		fmt.Sprintf(`streams[2] (quoted): line %d: playback_policy: "a b" is not a policy code`, lineOf(t, text, "  - name: quoted")),
	}, got)
}

func TestSetDeletePolicy(t *testing.T) {
	geo := spec.Policy{Code: "geo", Name: "Vietnam", DenyIPs: []string{"10.0.0.0/8"}}
	in := head() + "# the streams\nstreams:\n" + streamYAML("cam")
	out, err := SetPolicy([]byte(in), geo)
	require.NoError(t, err)
	assert.Equal(t, in+"policies:\n  - code: geo\n    name: Vietnam\n    deny_ips:\n      - 10.0.0.0/8\n", string(out))
	p := parseOK(t, string(out))
	assert.Equal(t, geo, p.Policies["geo"])

	// Replaced by code, the comments above it kept; another appended.
	in = head() + "policies:\n  # the geo rule\n  - code: geo\n    name: old\n  # keep me\n  - code: other\n" + "streams:\n" + streamYAML("cam")
	out, err = SetPolicy([]byte(in), geo)
	require.NoError(t, err)
	assert.Contains(t, string(out), "  # the geo rule\n  - code: geo\n    name: Vietnam\n")
	assert.Contains(t, string(out), "  # keep me\n  - code: other\n")
	assert.NotContains(t, string(out), "name: old")
	out, err = SetPolicy(out, spec.Policy{Code: "third", RequireToken: true, TokenSecret: polSecret})
	require.NoError(t, err)
	p = parseOK(t, string(out))
	codes := make([]string, len(p.Doc.Policies))
	for i, q := range p.Doc.Policies {
		codes[i] = q.Code
	}
	assert.Equal(t, []string{"geo", "other", "third"}, codes)
	assert.Equal(t, polSecret, p.Policies["third"].TokenSecret)

	// A null policies key becomes the list; a policies key that is no list
	// is refused.
	out, err = SetPolicy([]byte(head()+"policies:\nstreams:\n"+streamYAML("cam")), geo)
	require.NoError(t, err)
	assert.Len(t, parseOK(t, string(out)).Policies, 1)
	_, err = SetPolicy([]byte(head()+"policies: 7\n"), geo)
	require.EqualError(t, err, "config: set policy: policies is not a list")

	// Delete.
	in = head() + "policies:\n" + polYAML("a") + polYAML("b") + polYAML("a", "    name: twice") + "streams:\n" + streamYAML("cam")
	out, err = DeletePolicy([]byte(in), "a")
	require.NoError(t, err)
	p = parseOK(t, string(out))
	require.Len(t, p.Doc.Policies, 1)
	assert.Equal(t, "b", p.Doc.Policies[0].Code)
	_, err = DeletePolicy(out, "nope")
	require.ErrorIs(t, err, ErrNoPolicy)
	_, err = DeletePolicy([]byte(head()), "a")
	require.ErrorIs(t, err, ErrNoPolicy)
	_, err = DeletePolicy([]byte("[1, 2]\n"), "a")
	require.ErrorIs(t, err, ErrNoPolicy)
	out, err = DeletePolicy(out, "b")
	require.NoError(t, err)
	assert.Contains(t, string(out), "\npolicies: []\n")
	_, err = DeletePolicy([]byte(head()+"policies: x\n"), "a")
	require.EqualError(t, err, "config: delete policy: policies is not a list")
	_, err = SetPolicy([]byte("[1, 2]\n"), geo)
	require.EqualError(t, err, "config: set policy: the document is not a mapping")

	// Anchors are refused, as SetStream refuses them.
	anchored := head() + "policies:\n  - &p\n    code: a\n  - *p\nstreams:\n" + streamYAML("cam")
	out, err = SetPolicy([]byte(anchored), geo)
	var es Errors
	require.ErrorAs(t, err, &es)
	assert.Nil(t, out)
	out, err = DeletePolicy([]byte(anchored), "a")
	require.ErrorAs(t, err, &es)
	assert.Nil(t, out)
	_, err = SetPolicy([]byte("version: [\n"), geo)
	var se *SyntaxError
	require.ErrorAs(t, err, &se)
}

// polSecretText is a valid config with a policy secret and a sessions
// secret.
func polSecretText() string {
	return head() + sessionsYAML("token_secret: "+testSecret) + "policies:\n" +
		polYAML("geo", "    require_token: true", "    token_secret: "+polSecret) + "streams:\n" + streamYAML("cam")
}

func TestMaskPolicySecret(t *testing.T) {
	out := checkMask(t, polSecretText(), polSecret, testSecret)
	assert.Contains(t, string(out), "    token_secret: "+redact.Mask+"\n")
}

func TestUnmaskPolicySecret(t *testing.T) {
	stored := polSecretText()
	shown, err := Mask([]byte(stored))
	require.NoError(t, err)

	// The mask under the same code keeps the stored secret, also with the
	// rest of the policy changed.
	sent := strings.Replace(string(shown), "    require_token: true\n", "    deny_ips: [10.0.0.0/8]\n", 1)
	out, err := Unmask([]byte(sent), []byte(stored))
	require.NoError(t, err)
	p := parseOK(t, string(out))
	assert.Equal(t, polSecret, p.Policies["geo"].TokenSecret)
	assert.Equal(t, testSecret, p.Doc.Sessions.TokenSecret)

	// A new code with the mask is refused.
	sent = strings.Replace(string(shown), "  - code: geo\n", "  - code: x\n", 1)
	assert.Equal(t, []string{
		"policies[0] (x).token_secret: holds the redaction mask and no secret is stored; send the real value",
	}, unmaskErrors(t, sent, stored))

	// Two stored entries of the code with different secrets: the mask
	// stands for no one of them.
	twice := head() + "policies:\n" + polYAML("geo", "    token_secret: "+polSecret) + polYAML("geo", "    token_secret: OTHERSECRET-0123456789") + "streams:\n" + streamYAML("cam")
	sent = head() + "policies:\n" + polYAML("geo", "    token_secret: "+redact.Mask) + "streams:\n" + streamYAML("cam")
	assert.Equal(t, []string{
		"policies[0] (geo).token_secret: holds the redaction mask and no secret is stored; send the real value",
	}, unmaskErrors(t, sent, twice))

	// A code that is no valid code is named quoted, and an entry with no
	// code by its index alone.
	sent = head() + "policies:\n" + polYAML(`"a b"`, "    token_secret: "+redact.Mask) + "  - token_secret: " + redact.Mask + "\n" + "streams:\n" + streamYAML("cam")
	assert.Equal(t, []string{
		`policies[0] ("a b").token_secret: holds the redaction mask and no secret is stored; send the real value`,
		"policies[1].token_secret: holds the redaction mask and no secret is stored; send the real value",
	}, unmaskErrors(t, sent, stored))
}

// A long code or name is cut between two characters, as spec.Quote cuts
// every value an error quotes.
func TestRefsCutLongNames(t *testing.T) {
	long := strings.Repeat("a", 63) + strings.Repeat("é", 9)
	want := `("` + strings.Repeat("a", 63) + `"…)`
	for key, ref := range map[string]func(*yaml.Node) string{
		"code": func(e *yaml.Node) string { return policyRef(2, e) },
		"name": func(e *yaml.Node) string { return sectionRef("templates", 2, e) },
	} {
		var doc yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte("{"+key+": "+long+"}"), &doc))
		assert.Contains(t, ref(doc.Content[0]), "[2] "+want)
	}
}

// TestResolversOrder: the resolvers run in the order their refusals are
// reported: streams, webhooks, sessions, policies, users, templates.
func TestResolversOrder(t *testing.T) {
	name := func(r resolver) string {
		full := runtime.FuncForPC(reflect.ValueOf(r).Pointer()).Name()
		return full[strings.LastIndexByte(full, '.')+1:]
	}
	got := make([]string, len(resolvers))
	for i, r := range resolvers {
		got[i] = name(r)
	}
	assert.Equal(t, []string{"resolveStreams", "resolveWebhooks", "resolveSessions", "resolvePolicies", "resolveUsers", "resolveTemplates"}, got)
}
