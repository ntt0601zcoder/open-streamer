package spec

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// polSecret is the token secret of fullPolicy.
const polSecret = "policy-secret-0123456789"

// fullPolicy is a valid policy that sets every field.
func fullPolicy() Policy {
	return Policy{
		Code: "geo-VN_1", Name: "Vietnam only", Description: "Viewers in Vietnam, with a token.",
		RequireToken: true, TokenSecret: polSecret,
		AllowIPs: []string{"10.0.0.0/8", "192.0.2.7", "2001:db8::/32", "2001:db8::1"}, DenyIPs: []string{"10.9.0.0/16"},
		AllowCountries: []string{"VN", "la"}, DenyCountries: []string{"CN"},
		AllowUserAgents: []string{"VLC", "Mozilla/5.0 (X11)"}, DenyUserAgents: []string{"curl/"},
		AllowedDomains: []string{"example.com", "play.example.net", "a-b.c0.example.org"},
	}
}

func TestValidPolicyCode(t *testing.T) {
	for _, c := range []string{"a", "geo-vn", "Geo_VN-1", strings.Repeat("A", 64), "0", "-", "_"} {
		assert.True(t, ValidPolicyCode(c), c)
	}
	for _, c := range []string{"", "a b", strings.Repeat("a", 65), "a.b", "a/b", "é", "a\n"} {
		assert.False(t, ValidPolicyCode(c), c)
	}
}

func TestPolicyValidate(t *testing.T) {
	require.NoError(t, fullPolicy().Validate())
	require.NoError(t, Policy{Code: "x"}.Validate(), "a policy that sets nothing but its code")

	list := func(n int, v string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = v
		}
		return out
	}
	rows := []struct {
		field string // the field the error names, after "spec: validate: "
		edit  func(*Policy)
	}{
		{"code", func(p *Policy) { p.Code = "" }},
		{"code", func(p *Policy) { p.Code = "a b" }},
		{"code", func(p *Policy) { p.Code = strings.Repeat("a", 65) }},
		{"name", func(p *Policy) { p.Name = strings.Repeat("n", 129) }},
		{"name", func(p *Policy) { p.Name = "a\x01b" }},
		{"name", func(p *Policy) { p.Name = "a\u0085b" }},
		{"name", func(p *Policy) { p.Name = "a\xffb" }},
		{"description", func(p *Policy) { p.Description = strings.Repeat("d", 1025) }},
		{"description", func(p *Policy) { p.Description = "line\nbreak" }},
		{"token_secret", func(p *Policy) { p.TokenSecret = strings.Repeat("s", 15) }},
		{"token_secret", func(p *Policy) { p.TokenSecret = strings.Repeat("s", 257) }},
		{"token_secret", func(p *Policy) { p.TokenSecret = redact.Mask }},
		{"token_secret", func(p *Policy) { p.TokenSecret = "replace-with-a-long-random-secret" }},
		{"token_secret", func(p *Policy) { p.TokenSecret = "policy secret 0123456789" }},
		{"allow_ips[1]", func(p *Policy) { p.AllowIPs[1] = "10.0.0.1/8" }},
		{"allow_ips[0]", func(p *Policy) { p.AllowIPs[0] = "::ffff:1.2.3.4" }},
		{"deny_ips[0]", func(p *Policy) { p.DenyIPs[0] = "x" }},
		{"deny_ips[0]", func(p *Policy) { p.DenyIPs[0] = "::ffff:10.0.0.0/104" }},
		{"allow_countries[0]", func(p *Policy) { p.AllowCountries[0] = "VNM" }},
		{"deny_countries[0]", func(p *Policy) { p.DenyCountries[0] = "V1" }},
		{"allow_user_agents[0]", func(p *Policy) { p.AllowUserAgents[0] = "" }},
		{"allow_user_agents[1]", func(p *Policy) { p.AllowUserAgents[1] = strings.Repeat("u", 257) }},
		{"deny_user_agents[0]", func(p *Policy) { p.DenyUserAgents[0] = "a\tb" }},
		{"allowed_domains[0]", func(p *Policy) { p.AllowedDomains[0] = "https://a.com" }},
		{"allowed_domains[0]", func(p *Policy) { p.AllowedDomains[0] = "a.com:80" }},
		{"allowed_domains[0]", func(p *Policy) { p.AllowedDomains[0] = "*.a.com" }},
		{"allowed_domains[0]", func(p *Policy) { p.AllowedDomains[0] = "a..com" }},
		{"allowed_domains[0]", func(p *Policy) { p.AllowedDomains[0] = "a.com/x" }},
		{"allowed_domains[0]", func(p *Policy) { p.AllowedDomains[0] = "" }},
		{"allowed_domains[0]", func(p *Policy) { p.AllowedDomains[0] = strings.Repeat("a.", 126) + "ab" }},
		{"allowed_domains[0]", func(p *Policy) { p.AllowedDomains[0] = strings.Repeat("a", 64) + ".com" }},
		{"allow_ips", func(p *Policy) { p.AllowIPs = list(257, "10.0.0.1") }},
		{"deny_ips", func(p *Policy) { p.DenyIPs = list(257, "10.0.0.1") }},
		{"allow_countries", func(p *Policy) { p.AllowCountries = list(257, "VN") }},
		{"deny_countries", func(p *Policy) { p.DenyCountries = list(257, "VN") }},
		{"allow_user_agents", func(p *Policy) { p.AllowUserAgents = list(257, "x") }},
		{"deny_user_agents", func(p *Policy) { p.DenyUserAgents = list(257, "x") }},
		{"allowed_domains", func(p *Policy) { p.AllowedDomains = list(257, "a.com") }},
	}
	for _, r := range rows {
		p := fullPolicy()
		r.edit(&p)
		err := p.Validate()
		if !assert.Error(t, err, r.field) {
			continue
		}
		assert.True(t, strings.HasPrefix(err.Error(), "spec: validate: "+r.field+": "), "%s: %v", r.field, err)
		assert.NotContains(t, err.Error(), polSecret, r.field)
		if p.TokenSecret != polSecret && len(p.TokenSecret) > len(redact.Mask) {
			assert.NotContains(t, err.Error(), p.TokenSecret, "%s: the secret is never quoted", r.field)
		}
	}

	// Exactly 256 entries, 253 bytes of domain, 256 bytes of user agent:
	// the limits themselves pass.
	p := fullPolicy()
	p.AllowIPs = list(MaxPolicyList, "10.0.0.1")
	p.AllowedDomains = []string{strings.Repeat("a.", 125) + "abc"}
	p.DenyUserAgents = []string{strings.Repeat("u", 256)}
	p.Name, p.Description = strings.Repeat("n", 128), strings.Repeat("d", 1024)
	p.TokenSecret = strings.Repeat("s", 16)
	require.Len(t, p.AllowedDomains[0], 253)
	require.NoError(t, p.Validate())
}

// encodedLen is the length of p's compact JSON.
func encodedLen(t *testing.T, p Policy) int {
	t.Helper()
	b, err := json.Marshal(p)
	require.NoError(t, err)
	return len(b)
}

func TestPolicyEncodedSize(t *testing.T) {
	// Every list within its limits, the whole over 65536 bytes.
	big := Policy{Code: "big"}
	for range MaxPolicyList {
		big.AllowUserAgents = append(big.AllowUserAgents, strings.Repeat("a", 256))
	}
	require.Greater(t, encodedLen(t, big), MaxPolicyBytes)
	err := big.Validate()
	require.Error(t, err)
	assert.Equal(t, "spec: validate: the policy is larger than 65536 bytes encoded", err.Error())
	require.ErrorIs(t, err, ErrPolicyTooLarge)

	// One built to land within 64 bytes under the limit passes, and its
	// indented JSON fits the route's body.
	fits := Policy{Code: "fits", AllowUserAgents: slices.Clone(big.AllowUserAgents[:MaxPolicyList-6])}
	fits.DenyUserAgents = []string{"b"}
	for n := encodedLen(t, fits); n <= MaxPolicyBytes-64 || n > MaxPolicyBytes; n = encodedLen(t, fits) {
		last := &fits.DenyUserAgents[len(fits.DenyUserAgents)-1]
		switch room := 256 - len(*last); {
		case n > MaxPolicyBytes:
			t.Fatalf("overshot: %d", n)
		case room == 0:
			fits.DenyUserAgents = append(fits.DenyUserAgents, "b")
		default:
			*last += strings.Repeat("b", min(room, MaxPolicyBytes-32-n))
		}
	}
	require.NoError(t, fits.Validate())
	indented, err := json.MarshalIndent(fits, "", "  ")
	require.NoError(t, err)
	assert.Less(t, len(indented), MaxPolicyBody)
	back, err := DecodePolicy(bytes.NewReader(indented))
	require.NoError(t, err)
	assert.Equal(t, fits, back, "it round-trips through the route's body")
}

func TestPolicyRedactedUnmask(t *testing.T) {
	stored := fullPolicy()
	r := stored.Redacted()
	assert.Equal(t, redact.Mask, r.TokenSecret)
	b, err := json.Marshal(r)
	require.NoError(t, err)
	assert.NotContains(t, string(b), polSecret)
	assert.Equal(t, polSecret, stored.TokenSecret, "the receiver keeps its secret")
	r.AllowIPs[0] = "changed"
	assert.Equal(t, "10.0.0.0/8", stored.AllowIPs[0], "Redacted shares no list")

	assert.Empty(t, Policy{Code: "x"}.Redacted().TokenSecret, "no secret, no mask")

	back, err := stored.Redacted().Unmask(&stored)
	require.NoError(t, err)
	assert.Equal(t, stored, back, "the mask written back keeps the stored secret")

	sent := stored.Redacted()
	sent.TokenSecret = "another-secret-0123456789"
	back, err = sent.Unmask(&stored)
	require.NoError(t, err)
	assert.Equal(t, "another-secret-0123456789", back.TokenSecret, "a real value is taken as sent")

	for name, st := range map[string]*Policy{"nil": nil, "no secret": {Code: stored.Code}} {
		_, err = stored.Redacted().Unmask(st)
		var ue UnmaskError
		require.ErrorAs(t, err, &ue, name)
		assert.Equal(t, UnmaskError{"token_secret: holds the redaction mask and no secret is stored; send the real value"}, ue, name)
	}
}

func TestDecodePolicyStrict(t *testing.T) {
	p, err := DecodePolicy(strings.NewReader(`{"code":"a","allow_countries":["VN"],"require_token":true}`))
	require.NoError(t, err)
	assert.Equal(t, Policy{Code: "a", AllowCountries: []string{"VN"}, RequireToken: true}, p)

	for name, body := range map[string]string{
		"an unknown field":   `{"code":"a","colour":"red"}`,
		"data after it":      `{"code":"a"} {}`,
		"a type error":       `{"code":"a","require_token":"yes"}`,
		"not JSON":           `code: a`,
		"over MaxPolicyBody": `{"code":"a","name":"` + strings.Repeat("n", MaxPolicyBody) + `"}`,
	} {
		_, err := DecodePolicy(strings.NewReader(body))
		require.Error(t, err, name)
		assert.True(t, strings.HasPrefix(err.Error(), "spec: decode policy: "), "%s: %v", name, err)
		assert.LessOrEqual(t, len(err.Error()), 300, name)
	}
	_, err = DecodePolicy(strings.NewReader(`{"code":"a","token_secret":7}`))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "7}", "no value is quoted")
}

func TestPolicyETag(t *testing.T) {
	a, b := fullPolicy(), fullPolicy()
	assert.Equal(t, a.ETag(), b.ETag())
	assert.Regexp(t, `^"[0-9a-f]{16}"$`, a.ETag())
	b.TokenSecret = "another-secret-0123456789"
	assert.NotEqual(t, a.ETag(), b.ETag(), "a changed secret changes the tag")
	b, c := fullPolicy(), fullPolicy()
	b.DenyIPs, c.DenyIPs = nil, []string{}
	assert.Equal(t, b.ETag(), c.ETag(), "nil and empty lists are the same")
	assert.True(t, b.Same(c))
	assert.False(t, a.Same(b))

	// A keyed tag: not a plain hash of the document, nor an HMAC under a
	// zero key.
	doc, err := json.Marshal(a)
	require.NoError(t, err)
	plain := sha256.Sum256(doc)
	zero := hmac.New(sha256.New, make([]byte, 32))
	zero.Write(doc)
	for _, h := range [][]byte{plain[:], zero.Sum(nil)} {
		assert.NotContains(t, a.ETag(), hex.EncodeToString(h)[:16])
	}
	sum := hmac.New(sha256.New, []byte(polSecret))
	sum.Write(doc)
	assert.NotContains(t, a.ETag(), hex.EncodeToString(sum.Sum(nil))[:16])
}

func TestPolicyCloneAndCountries(t *testing.T) {
	p := fullPolicy()
	c := p.Clone()
	assert.Equal(t, p, c)
	scribble(t, &c)
	assert.Equal(t, fullPolicy(), p, "Clone shares nothing")

	assert.True(t, p.HasCountryRules())
	assert.True(t, Policy{DenyCountries: []string{"CN"}}.HasCountryRules())
	assert.True(t, Policy{AllowCountries: []string{"VN"}}.HasCountryRules())
	assert.False(t, Policy{AllowIPs: []string{"10.0.0.1"}}.HasCountryRules())
	assert.False(t, Policy{AllowCountries: []string{}}.HasCountryRules())
}

func TestStreamPolicy(t *testing.T) {
	s := full()
	assert.Empty(t, s.Policy())
	s.PlaybackPolicy = Lang("")
	assert.Empty(t, s.Policy())
	s.PlaybackPolicy = Lang("geo")
	assert.Equal(t, "geo", s.Policy())
	require.NoError(t, s.Validate())
	assert.Equal(t, Lang("geo"), s.Redacted().PlaybackPolicy, "the code is no secret")

	s.PlaybackPolicy = Lang("a b")
	err := s.Validate()
	require.Error(t, err)
	assert.Equal(t, `spec: validate: playback_policy: "a b" is not a policy code`, err.Error())

	tm := Template{Name: "t", PlaybackPolicy: Lang("a b")}
	err = tm.Validate()
	require.Error(t, err)
	assert.Equal(t, `spec: validate: playback_policy: "a b" is not a policy code`, err.Error())
	tm.PlaybackPolicy = Lang("")
	require.NoError(t, tm.Validate(), `"" turns the template's policy off`)

	c := s.Clone()
	*c.PlaybackPolicy = "changed"
	assert.Equal(t, "a b", *s.PlaybackPolicy, "Clone copies the pointer's value")
}
