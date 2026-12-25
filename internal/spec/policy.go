package spec

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// Limits on the policies section and on one policy (the API contract's C).
// MaxPolicyBytes bounds a policy's compact JSON encoding (Validate), so a
// policy the config takes always fits the policy route's body,
// MaxPolicyBody (DecodePolicy, the route's 413), indented included.
const (
	MaxPolicies    = 100
	MaxPolicyList  = 256
	MaxPolicyBytes = 64 << 10
	MaxPolicyBody  = 2 * MaxPolicyBytes
)

// The lengths of a policy's text fields, in bytes.
const (
	maxPolicyNameBytes = 128
	maxPolicyDescBytes = 1024
	maxUserAgentBytes  = 256
	maxDomainBytes     = 253
	maxDomainLabel     = 63
)

// ErrPolicyTooLarge is Validate's error, wrapped, for a policy whose
// compact JSON encoding is over MaxPolicyBytes. It names no field: the
// config shows it after the entry's name ("policies[0] (geo): the policy
// is larger than 65536 bytes encoded").
var ErrPolicyTooLarge = fmt.Errorf("the policy is larger than %d bytes encoded", MaxPolicyBytes)

// Policy is a named playback policy: the rules that admit a viewer to a
// stream that names it (playback_policy). A list left out or empty is no
// rule. TokenSecret is write-only (Redacted, Unmask).
type Policy struct {
	Code            string   `json:"code" yaml:"code"`
	Name            string   `json:"name,omitempty" yaml:"name,omitempty"`
	Description     string   `json:"description,omitempty" yaml:"description,omitempty"`
	RequireToken    bool     `json:"require_token,omitempty" yaml:"require_token,omitempty"`
	TokenSecret     string   `json:"token_secret,omitempty" yaml:"token_secret,omitempty"`
	AllowIPs        []string `json:"allow_ips,omitempty" yaml:"allow_ips,omitempty"`
	DenyIPs         []string `json:"deny_ips,omitempty" yaml:"deny_ips,omitempty"`
	AllowCountries  []string `json:"allow_countries,omitempty" yaml:"allow_countries,omitempty"`
	DenyCountries   []string `json:"deny_countries,omitempty" yaml:"deny_countries,omitempty"`
	AllowUserAgents []string `json:"allow_user_agents,omitempty" yaml:"allow_user_agents,omitempty"`
	DenyUserAgents  []string `json:"deny_user_agents,omitempty" yaml:"deny_user_agents,omitempty"`
	AllowedDomains  []string `json:"allowed_domains,omitempty" yaml:"allowed_domains,omitempty"`
}

// policyCodeRE is the shape of a policy's code.
var policyCodeRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// countryRE is the shape of a country code: ISO 3166-1 alpha-2, in either
// case.
var countryRE = regexp.MustCompile(`^[A-Za-z]{2}$`)

// ValidPolicyCode reports whether s may be a policy's code:
// ^[A-Za-z0-9_-]{1,64}$.
func ValidPolicyCode(s string) bool { return policyCodeRE.MatchString(s) }

// DecodePolicy reads one JSON policy of at most MaxPolicyBody bytes.
// Unknown fields and data after the document are errors. It does not
// validate. Its errors are encoding/json's, which name fields and types and
// quote no string value.
func DecodePolicy(r io.Reader) (Policy, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxPolicyBody+1))
	if err != nil {
		return Policy{}, fmt.Errorf("spec: decode policy: %w", err)
	}
	if len(body) > MaxPolicyBody {
		return Policy{}, fmt.Errorf("spec: decode policy: the document is larger than %d bytes", MaxPolicyBody)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var p Policy
	if err := dec.Decode(&p); err != nil {
		return Policy{}, fmt.Errorf("spec: decode policy: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Policy{}, errors.New("spec: decode policy: data after the document")
	}
	return p, nil
}

// Validate checks the policy by its own rules and returns the first
// failure, naming its field ("spec: validate: allow_ips[1]: …"), or
// ErrPolicyTooLarge, wrapped. No error quotes the token secret. The rules
// across sections (a country rule needs sessions.geoip_db, require_token a
// secret) are config's.
func (p Policy) Validate() error {
	if err := p.validate(); err != nil {
		return fmt.Errorf("spec: validate: %w", err)
	}
	return nil
}

func (p Policy) validate() error {
	if !ValidPolicyCode(p.Code) {
		return fmt.Errorf("code: %s is not a policy code (1 to 64 of A-Z, a-z, 0-9, _ and -)", Quote(p.Code))
	}
	if err := checkLabel(p.Name, maxPolicyNameBytes); err != nil {
		return fmt.Errorf("name: %w", err)
	}
	if err := checkLabel(p.Description, maxPolicyDescBytes); err != nil {
		return fmt.Errorf("description: %w", err)
	}
	if p.TokenSecret != "" {
		if err := CheckTokenSecret(p.TokenSecret); err != nil {
			return fmt.Errorf("token_secret: %w", err)
		}
	}
	lists := []struct {
		field string
		list  []string
		check func(string) error
	}{
		{"allow_ips", p.AllowIPs, checkIPRule},
		{"deny_ips", p.DenyIPs, checkIPRule},
		{"allow_countries", p.AllowCountries, checkCountry},
		{"deny_countries", p.DenyCountries, checkCountry},
		{"allow_user_agents", p.AllowUserAgents, checkUserAgent},
		{"deny_user_agents", p.DenyUserAgents, checkUserAgent},
		{"allowed_domains", p.AllowedDomains, checkDomain},
	}
	for _, l := range lists {
		if n := len(l.list); n > MaxPolicyList {
			return fmt.Errorf("%s: %d entries, want at most %d", l.field, n, MaxPolicyList)
		}
		for i, v := range l.list {
			if err := l.check(v); err != nil {
				return fmt.Errorf("%s[%d]: %w", l.field, i, err)
			}
		}
	}
	b, err := json.Marshal(p)
	if err != nil {
		// A Policy holds only strings, a bool and lists of strings, which
		// always encode.
		panic(fmt.Sprintf("spec: validate policy: %v", err))
	}
	if len(b) > MaxPolicyBytes {
		return ErrPolicyTooLarge
	}
	return nil
}

// checkLabel checks a name or a description: at most limit bytes of
// UTF-8 without a control character.
func checkLabel(s string, limit int) error {
	switch {
	case len(s) > limit:
		return fmt.Errorf("%d bytes, want at most %d", len(s), limit)
	case !utf8.ValidString(s):
		return errors.New("is not UTF-8")
	case strings.ContainsFunc(s, unicode.IsControl):
		return errors.New("holds a control character")
	}
	return nil
}

// checkIPRule checks an entry of allow_ips or deny_ips: an address or a
// CIDR (CheckPrefix).
func checkIPRule(s string) error {
	_, err := CheckPrefix(s, true)
	return err
}

// CheckPrefix parses a network rule: a CIDR, or with bare also an address
// (the network of that address alone). It refuses a network with bits set
// past its length, and one that is IPv4-mapped, which never matches since
// a client's address is unmapped before it is tested. Its errors quote s
// (Quote) and name no field. sessions.trusted_proxies and a policy's IP
// lists share it.
func CheckPrefix(s string, bare bool) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil && bare {
		if a, aerr := netip.ParseAddr(s); aerr == nil && a.Zone() == "" {
			p, err = netip.PrefixFrom(a, a.BitLen()), nil
		}
	}
	switch {
	case err != nil && bare:
		return netip.Prefix{}, fmt.Errorf("%s is no address or CIDR, want one such as 192.0.2.7 or 10.0.0.0/8", Quote(s))
	case err != nil:
		return netip.Prefix{}, fmt.Errorf("%s is no CIDR, want an address and a length, as 10.0.0.0/8", Quote(s))
	case p.Addr().Is4In6():
		return netip.Prefix{}, fmt.Errorf("%s is IPv4-mapped and never matches, write it as IPv4", Quote(s))
	case p != p.Masked():
		return netip.Prefix{}, fmt.Errorf("%s has bits set past its length, want %s", Quote(s), Quote(p.Masked().String()))
	}
	return p, nil
}

// checkCountry checks a country code: two letters.
func checkCountry(s string) error {
	if !countryRE.MatchString(s) {
		return fmt.Errorf("%s is not a two-letter country code (ISO 3166-1 alpha-2), such as VN", Quote(s))
	}
	return nil
}

// checkUserAgent checks a user-agent rule: 1 to 256 bytes of printable
// ASCII, the space included.
func checkUserAgent(s string) error {
	if len(s) < 1 || len(s) > maxUserAgentBytes {
		return fmt.Errorf("%d bytes, want 1 to %d", len(s), maxUserAgentBytes)
	}
	for i := range len(s) {
		if c := s[i]; c < 0x20 || c > 0x7e {
			return errors.New("holds a byte other than printable ASCII (0x20 to 0x7E)")
		}
	}
	return nil
}

// checkDomain checks an allowed domain: a host name of at most 253 bytes,
// labels of 1 to 63 of A-Z, a-z, 0-9 and -, with no scheme, port, path or
// wildcard.
func checkDomain(s string) error {
	if len(s) < 1 || len(s) > maxDomainBytes {
		return fmt.Errorf("%d bytes, want 1 to %d", len(s), maxDomainBytes)
	}
	for label := range strings.SplitSeq(s, ".") {
		ok := len(label) >= 1 && len(label) <= maxDomainLabel
		for i := 0; ok && i < len(label); i++ {
			c := label[i]
			ok = c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-'
		}
		if !ok {
			return fmt.Errorf("%s is not a host name, such as example.com (no scheme, port, path or wildcard)", Quote(s))
		}
	}
	return nil
}

// placeholderPrefix starts the placeholder secrets of the example config
// and the README, in any case: such a secret is published, and anyone could
// mint tokens with it.
const placeholderPrefix = "replace-with"

// The lengths of a token secret, in bytes (R-SE3): internal/token's
// MinSecretBytes and MaxSecretBytes.
const (
	MinTokenSecretBytes = 16
	MaxTokenSecretBytes = 256
)

// CheckTokenSecret checks a token secret that is not empty (R-SE3): not
// the mask nor holding it, not a placeholder (placeholderPrefix), 16 to
// 256 bytes of 0x21 to 0x7E. Its errors never quote it, and name no
// field: sessions.token_secret and a policy's token_secret share it.
func CheckTokenSecret(s string) error {
	if strings.Contains(s, redact.Mask) {
		return errors.New(maskNotSecret)
	}
	if len(s) >= len(placeholderPrefix) && strings.EqualFold(s[:len(placeholderPrefix)], placeholderPrefix) {
		return errors.New("is a placeholder from the documentation; make a secret with openssl rand -hex 32")
	}
	for i := range len(s) {
		if c := s[i]; c < 0x21 || c > 0x7e {
			return errors.New("holds a byte other than printable ASCII without the space (0x21 to 0x7E)")
		}
	}
	if len(s) < MinTokenSecretBytes || len(s) > MaxTokenSecretBytes {
		return fmt.Errorf("%d bytes, want %d to %d", len(s), MinTokenSecretBytes, MaxTokenSecretBytes)
	}
	return nil
}

// policyMaskRefusal is Unmask's text for a masked token_secret with no
// secret stored.
const policyMaskRefusal = "token_secret: holds the redaction mask and no secret is stored; send the real value"

// Redacted returns a deep copy of p with a token secret that is set
// replaced by the mask, for responses.
func (p Policy) Redacted() Policy {
	c := p.Clone()
	if c.TokenSecret != "" {
		c.TokenSecret = redact.Mask
	}
	return c
}

// Unmask returns p with a TokenSecret equal to the mask replaced by
// stored's (spec.KeepPassphrase); stored is nil when no policy of p's code
// is stored. When the mask stands for no stored secret, the error is an
// UnmaskError naming token_secret, and p is returned unchanged with it.
func (p Policy) Unmask(stored *Policy) (Policy, error) {
	kept := ""
	if stored != nil {
		kept = stored.TokenSecret
	}
	secret, ok := KeepPassphrase(p.TokenSecret, kept)
	if !ok {
		return p, UnmaskError{policyMaskRefusal}
	}
	out := p.Clone()
	out.TokenSecret = secret
	return out, nil
}

// ETag is the policy's entity tag, as Stream.ETag: `"` + the first 16 hex
// digits of redact.Tag (keyed, new at every start) of its JSON, nil and
// empty lists alike, + `"`. It is computed from the raw policy, the secret
// included, so a change of the secret changes it; being keyed, it tells a
// viewer nothing of the secret.
func (p Policy) ETag() string {
	b, err := json.Marshal(p.normal())
	if err != nil {
		// See validate: a Policy always encodes.
		panic(fmt.Sprintf("spec: policy etag: %v", err))
	}
	return `"` + hex.EncodeToString(redact.Tag(b)[:8]) + `"`
}

// Clone returns a deep copy of p; nil lists stay nil and empty ones empty.
func (p Policy) Clone() Policy {
	p.AllowIPs = slices.Clone(p.AllowIPs)
	p.DenyIPs = slices.Clone(p.DenyIPs)
	p.AllowCountries = slices.Clone(p.AllowCountries)
	p.DenyCountries = slices.Clone(p.DenyCountries)
	p.AllowUserAgents = slices.Clone(p.AllowUserAgents)
	p.DenyUserAgents = slices.Clone(p.DenyUserAgents)
	p.AllowedDomains = slices.Clone(p.AllowedDomains)
	return p
}

// normal returns a deep copy of p with every empty list nil.
func (p Policy) normal() Policy {
	c := p.Clone()
	c.AllowIPs = nilIfEmpty(c.AllowIPs)
	c.DenyIPs = nilIfEmpty(c.DenyIPs)
	c.AllowCountries = nilIfEmpty(c.AllowCountries)
	c.DenyCountries = nilIfEmpty(c.DenyCountries)
	c.AllowUserAgents = nilIfEmpty(c.AllowUserAgents)
	c.DenyUserAgents = nilIfEmpty(c.DenyUserAgents)
	c.AllowedDomains = nilIfEmpty(c.AllowedDomains)
	return c
}

// Same reports whether p and o are the same policy: equal but for nil and
// empty lists. It is what ETag compares.
func (p Policy) Same(o Policy) bool {
	return reflect.DeepEqual(p.normal(), o.normal())
}

// HasCountryRules reports whether p has a country rule, allow or deny.
func (p Policy) HasCountryRules() bool {
	return len(p.AllowCountries) > 0 || len(p.DenyCountries) > 0
}
