package config

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

// sessionsYAML is a sessions section of the given lines, each a key and its
// value, indented under the section.
func sessionsYAML(lines ...string) string {
	s := "sessions:\n"
	for _, l := range lines {
		s += "  " + l + "\n"
	}
	return s
}

// testSecret is a valid token_secret.
const testSecret = "SECRETVALUE-0123456789"

// oneErr parses text, which must fail with exactly one error, and returns
// that error's text.
func oneErr(t *testing.T, text string) string {
	t.Helper()
	_, err := Parse([]byte(text), testOpt)
	require.Error(t, err)
	var es Errors
	require.True(t, errors.As(err, &es), "%T: %v", err, err)
	require.Len(t, es, 1, "%v", err)
	return es[0].Error()
}

func TestSessionsParse(t *testing.T) {
	// Absent: the zero section, and the defaults.
	p := parseOK(t, head())
	assert.Zero(t, p.Doc.Sessions)
	r := p.Doc.Sessions.Resolved()
	assert.Equal(t, 30, r.IdleTimeoutSec)
	assert.Equal(t, 86400, r.MaxTokenTTLSec)
	assert.Empty(t, r.TokenSecret)
	assert.Nil(t, r.Proxies())

	// A document without the section is written without it, as before.
	b, err := yaml.Marshal(p.Doc)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "sessions")

	// Values given are kept, and the document keeps the section as written.
	p = parseOK(t, head()+sessionsYAML("token_secret: "+testSecret, "idle_timeout_sec: 5", "max_token_ttl_sec: 60"))
	assert.Equal(t, Sessions{TokenSecret: testSecret, IdleTimeoutSec: 5, MaxTokenTTLSec: 60}, p.Doc.Sessions)
	assert.Equal(t, p.Doc.Sessions, p.Doc.Sessions.Resolved())
	p = parseOK(t, head()+sessionsYAML("idle_timeout_sec: 3600"))
	assert.Equal(t, 3600, p.Doc.Sessions.Resolved().IdleTimeoutSec)
	assert.Zero(t, p.Doc.Sessions.MaxTokenTTLSec, "Resolved does not change the section it is called on")
	b, err = yaml.Marshal(p.Doc)
	require.NoError(t, err)
	assert.Contains(t, string(b), "sessions:")

	// token_secret: "" or 16 to 256 bytes of 0x21 to 0x7E.
	for _, secret := range []string{strings.Repeat("a", 16), strings.Repeat("~", 256), "!" + strings.Repeat("0", 15)} {
		p = parseOK(t, head()+sessionsYAML(fmt.Sprintf("token_secret: %q", secret)))
		assert.Equal(t, secret, p.Doc.Sessions.TokenSecret)
	}
	parseOK(t, head()+sessionsYAML(`token_secret: ""`))
	for _, c := range []struct{ name, secret, yaml string }{
		{"15 bytes", "SECRET-01234567", ""},
		{"257 bytes", "SECRET" + strings.Repeat("z", 251), ""},
		{"a space", "SECRET-0123 456789", ""},
		{"a tab", "SECRET-0123\t456789", `"SECRET-0123\t456789"`},
		{"a byte 0x80", "SECRET-0123\u0080456789", `"SECRET-0123\x80456789"`},
		{"the mask", "xxxxx", ""},
		{"holds the mask", "SECRET-0123xxxxx456789", ""},
		{"the example's placeholder", "replace-with-a-token-SECRET-from-openssl-rand-hex-32", ""},
		{"a placeholder in capitals", "REPLACE-WITH-THE-SECRET", ""},
	} {
		v := c.yaml
		if v == "" {
			v = fmt.Sprintf("%q", c.secret)
		}
		msg := oneErr(t, head()+sessionsYAML("token_secret: "+v))
		assert.True(t, strings.HasPrefix(msg, "sessions.token_secret: "), "%s: %s", c.name, msg)
		assert.NotContains(t, msg, c.secret, c.name)
		assert.NotContains(t, msg, "SECRET", c.name)
	}
	assert.Equal(t, "sessions.token_secret: is a placeholder from the documentation; make a secret with openssl rand -hex 32",
		oneErr(t, head()+sessionsYAML(`token_secret: "Replace-With-0123456789abcdef"`)))
	parseOK(t, head()+sessionsYAML(`token_secret: "0123456789abcdef-replace-with"`)) // only a prefix is a placeholder

	// idle_timeout_sec: 5 to 3600, 0 is the default.
	assert.Equal(t, "sessions.idle_timeout_sec: 4, want 5 to 3600", oneErr(t, head()+sessionsYAML("idle_timeout_sec: 4")))
	assert.Equal(t, "sessions.idle_timeout_sec: 3601, want 5 to 3600", oneErr(t, head()+sessionsYAML("idle_timeout_sec: 3601")))
	assert.Equal(t, "sessions.idle_timeout_sec: -1, want 5 to 3600", oneErr(t, head()+sessionsYAML("idle_timeout_sec: -1")))
	assert.Equal(t, 30, parseOK(t, head()+sessionsYAML("idle_timeout_sec: 0")).Doc.Sessions.Resolved().IdleTimeoutSec)

	// An unknown key under the section is a syntax error.
	_, err = Parse([]byte(head()+sessionsYAML("token_secrets: "+testSecret)), testOpt)
	var se *SyntaxError
	require.ErrorAs(t, err, &se)
	assert.NotContains(t, err.Error(), testSecret)
}

func TestSessionsMaxTokenTTL(t *testing.T) {
	assert.Equal(t, 86400, parseOK(t, head()+sessionsYAML("idle_timeout_sec: 30")).Doc.Sessions.Resolved().MaxTokenTTLSec)
	for _, v := range []int{1, 3600, 86400} {
		p := parseOK(t, head()+sessionsYAML(fmt.Sprintf("max_token_ttl_sec: %d", v)))
		assert.Equal(t, v, p.Doc.Sessions.Resolved().MaxTokenTTLSec)
	}
	assert.Equal(t, "sessions.max_token_ttl_sec: -1, want 1 to 86400", oneErr(t, head()+sessionsYAML("max_token_ttl_sec: -1")))
	assert.Equal(t, "sessions.max_token_ttl_sec: 86401, want 1 to 86400", oneErr(t, head()+sessionsYAML("max_token_ttl_sec: 86401")))
}

// The player limits: absent is nil, at least 1 is a limit, -1 is none, and
// nothing else is taken.
func TestSessionsPlayerLimits(t *testing.T) {
	keys := map[string]func(Sessions) *int{
		"max_players_per_stream":  func(s Sessions) *int { return s.MaxPlayersPerStream },
		"max_players_per_address": func(s Sessions) *int { return s.MaxPlayersPerAddress },
		"max_players":             func(s Sessions) *int { return s.MaxPlayers },
	}
	for key, of := range keys {
		assert.Nil(t, of(parseOK(t, head()+sessionsYAML("idle_timeout_sec: 30")).Doc.Sessions.Resolved()), key)
		for _, v := range []int{-1, 1, 100000} {
			got := of(parseOK(t, head()+sessionsYAML(fmt.Sprintf("%s: %d", key, v))).Doc.Sessions.Resolved())
			require.NotNil(t, got, key)
			assert.Equal(t, v, *got, key)
		}
		for _, v := range []int{0, -2} {
			assert.Equal(t, fmt.Sprintf("sessions.%s: %d, want at least 1, or -1 for no limit", key, v),
				oneErr(t, head()+sessionsYAML(fmt.Sprintf("%s: %d", key, v))))
		}
	}
}

func TestSessionsTrustedProxies(t *testing.T) {
	p := parseOK(t, head()+sessionsYAML(`trusted_proxies: ["10.0.0.0/8", "::1/128", "192.0.2.7/32"]`))
	assert.Equal(t, []string{"10.0.0.0/8", "::1/128", "192.0.2.7/32"}, p.Doc.Sessions.TrustedProxies)
	assert.Equal(t, []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("192.0.2.7/32"),
	}, p.Doc.Sessions.Proxies())
	assert.Equal(t, p.Doc.Sessions.TrustedProxies, p.Doc.Sessions.Resolved().TrustedProxies)

	for _, c := range []struct {
		list string
		want string
	}{
		{`["10.0.0.0/8", "10.0.0.1"]`, "sessions.trusted_proxies[1]: "},
		{`["proxy.example"]`, "sessions.trusted_proxies[0]: "},
		{`["10.0.0.0/33"]`, "sessions.trusted_proxies[0]: "},
		{`["10.0.0.1/8"]`, "sessions.trusted_proxies[0]: "},
		{`["fe80::1%eth0/64"]`, "sessions.trusted_proxies[0]: "},
		{`["::ffff:10.0.0.0/104"]`, "sessions.trusted_proxies[0]: "},
		{`["10.0.0.0/8", "192.0.2.0/24", "10.0.0.0/8"]`, "sessions.trusted_proxies[2]: "},
		{`["::1/128", "0::1/128"]`, "sessions.trusted_proxies[1]: "},
	} {
		msg := oneErr(t, head()+sessionsYAML("trusted_proxies: "+c.list))
		assert.True(t, strings.HasPrefix(msg, c.want), "%s: %s", c.list, msg)
	}
	assert.Equal(t, `sessions.trusted_proxies[0]: "10.0.0.1/8" has bits set past its length, want "10.0.0.0/8"`,
		oneErr(t, head()+sessionsYAML(`trusted_proxies: ["10.0.0.1/8"]`)))
	assert.Equal(t, `sessions.trusted_proxies[1]: "10.0.0.0/8" repeats sessions.trusted_proxies[0]`,
		oneErr(t, head()+sessionsYAML(`trusted_proxies: ["10.0.0.0/8", "10.0.0.0/8"]`)))

	list := func(n int) string {
		e := make([]string, n)
		for i := range e {
			e[i] = fmt.Sprintf("%q", fmt.Sprintf("10.0.%d.0/24", i))
		}
		return "trusted_proxies: [" + strings.Join(e, ", ") + "]"
	}
	assert.Len(t, parseOK(t, head()+sessionsYAML(list(MaxTrustedProxies))).Doc.Sessions.Proxies(), MaxTrustedProxies)
	assert.Equal(t, "sessions.trusted_proxies: 65 entries, at most 64", oneErr(t, head()+sessionsYAML(list(65))))
}

func TestPlayAuthNeedsSecret(t *testing.T) {
	streams := "streams:\n" + streamYAML("cam", "    outputs:\n      hls: true\n      play_auth: true") + streamYAML("dvr", "    outputs:\n      hls: true")
	text := head() + streams
	line := strings.Count(head(), "\n") + 2 // the streams key, then cam's first line
	want := fmt.Sprintf("streams[0] (cam): line %d: outputs.play_auth: needs sessions.token_secret", line)

	assert.Equal(t, want, oneErr(t, text))
	p, skipped, err := ParseLenient([]byte(text), testOpt)
	require.NoError(t, err)
	require.Len(t, skipped, 1)
	assert.Equal(t, want, skipped[0].Error())
	require.Len(t, p.Doc.Streams, 1)
	assert.Equal(t, "dvr", p.Doc.Streams[0].Name)

	// An empty secret is no secret.
	sec := sessionsYAML(`token_secret: ""`, "idle_timeout_sec: 10")
	assert.Equal(t, fmt.Sprintf("streams[0] (cam): line %d: outputs.play_auth: needs sessions.token_secret", line+strings.Count(sec, "\n")),
		oneErr(t, head()+sec+streams))

	// With a secret both accept, and the stream keeps play_auth.
	text = head() + sessionsYAML("token_secret: "+testSecret) + streams
	p = parseOK(t, text)
	require.Len(t, p.Doc.Streams, 2)
	assert.True(t, p.Doc.Streams[0].Outputs.PlayAuth)
	assert.False(t, p.Doc.Streams[1].Outputs.PlayAuth)
	p, skipped, err = ParseLenient([]byte(text), testOpt)
	require.NoError(t, err)
	assert.Empty(t, skipped)
	assert.Len(t, p.Doc.Streams, 2)
}

func TestSessionsServerDiffUnaffected(t *testing.T) {
	a := parseOK(t, head())
	b := parseOK(t, head()+sessionsYAML("token_secret: "+testSecret, "idle_timeout_sec: 60",
		`trusted_proxies: ["10.0.0.0/8"]`, "max_token_ttl_sec: 600"))
	require.NotEqual(t, a.Doc.Sessions, b.Doc.Sessions)
	assert.Empty(t, a.Doc.Server.Resolved().Diff(b.Doc.Server.Resolved()))
	assert.Empty(t, b.Doc.Server.Resolved().Diff(a.Doc.Server.Resolved()))
}

// A secret the config accepts is one token.Sign accepts: the API's mint
// relies on it (sessions' TestMintSignFailsOnlyForID).
func TestTokenSecretBoundsMatchToken(t *testing.T) {
	assert.Equal(t, token.MinSecretBytes, minTokenSecretBytes)
	assert.Equal(t, token.MaxSecretBytes, maxTokenSecretBytes)
}

// TestGeoIPDBKey checks sessions.geoip_db (v2.0.1): an absolute, clean
// path or "", and no error quotes it. Parse does no I/O: a file that does
// not exist parses.
func TestGeoIPDBKey(t *testing.T) {
	assert.Empty(t, parseOK(t, head()).Doc.Sessions.GeoIPDB)
	assert.Empty(t, parseOK(t, head()+sessionsYAML(`geoip_db: ""`)).Doc.Sessions.GeoIPDB)
	p := parseOK(t, head()+sessionsYAML("geoip_db: /nonexistent/secret-dir-123/GeoLite2-Country.mmdb"))
	assert.Equal(t, "/nonexistent/secret-dir-123/GeoLite2-Country.mmdb", p.Doc.Sessions.GeoIPDB)
	assert.Equal(t, p.Doc.Sessions.GeoIPDB, p.Doc.Sessions.Resolved().GeoIPDB)

	for path, want := range map[string]string{
		"relative/secret-dir-123.mmdb":      "sessions.geoip_db: must be an absolute path",
		"secret-dir-123.mmdb":               "sessions.geoip_db: must be an absolute path",
		"/srv/./secret-dir-123.mmdb":        "sessions.geoip_db: must be a clean absolute path (no ., .., empty segment or trailing separator)",
		"/srv//secret-dir-123.mmdb":         "sessions.geoip_db: must be a clean absolute path (no ., .., empty segment or trailing separator)",
		"/srv/x/../secret-dir-123.mmdb":     "sessions.geoip_db: must be a clean absolute path (no ., .., empty segment or trailing separator)",
		"/srv/secret-dir-123/":              "sessions.geoip_db: must be a clean absolute path (no ., .., empty segment or trailing separator)",
		"\"/srv/secret-dir-123\\x01.mmdb\"": "sessions.geoip_db: holds a control byte",
	} {
		msg := oneErr(t, head()+sessionsYAML("geoip_db: "+path))
		assert.Equal(t, want, msg, path)
		assert.NotContains(t, msg, "secret-dir-123", path)
	}
}
