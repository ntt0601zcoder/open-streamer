package policy

import (
	"encoding/binary"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/geoip"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// Reason is why a policy refuses a play request, or a token gate's
// refusal under a policy. "" is no refusal.
type Reason string

// The reasons. The first eight are the rules' (Rules, Reapply); Missing,
// Invalid and Expired are the token gate's, which the sessions service
// judges; Unknown is a code not in the set.
const (
	IPDenied          Reason = "ip_denied"
	IPNotAllowed      Reason = "ip_not_allowed"
	CountryDenied     Reason = "country_denied"
	CountryNotAllowed Reason = "country_not_allowed"
	UADenied          Reason = "user_agent_denied"
	UANotAllowed      Reason = "user_agent_not_allowed"
	DomainNotAllowed  Reason = "domain_not_allowed"
	GeoIPUnavailable  Reason = "geoip_unavailable"
	Missing           Reason = "missing"
	Invalid           Reason = "invalid"
	Expired           Reason = "expired"
	Unknown           Reason = "unknown_policy"
)

// Reasons are the reasons a policy in force counts, in the order of the
// metric and the status route. Unknown is not one: an unknown code has no
// counter.
var Reasons = []Reason{
	IPDenied, IPNotAllowed, CountryDenied, CountryNotAllowed,
	UADenied, UANotAllowed, DomainNotAllowed, GeoIPUnavailable,
	Missing, Invalid, Expired,
}

// Request is what the rules judge of one play request. It is transient:
// this package never stores, logs or formats it.
type Request struct {
	Addr      netip.Addr
	UserAgent string
	Referer   string
}

// Set is a compiled, immutable set of policies: safe for any number of
// goroutines, and swapped whole (sessions.SetPolicies) when the config
// changes. A nil *Set knows no code.
type Set struct {
	gen    uint64
	geo    geoip.Lookup
	byCode map[string]*compiled // the listed and the retired policies
	codes  []string             // the listed ones, sorted
}

// compiled is one policy with its lists parsed. A list's has* flag is set
// when the policy wrote the list, though no entry of it parsed: an allow
// list never fails open.
type compiled struct {
	denyIPs, allowIPs             []netip.Prefix
	hasAllowIPs                   bool
	denyCountries, allowCountries map[string]struct{}
	denyUAs, allowUAs             []string
	hasAllowUAs                   bool
	domains                       []string
	hasDomains                    bool
	requireToken                  bool
	secret                        []byte
	tag                           uint64
}

// hasCountry reports whether the policy has a country rule, allow or deny.
func (c *compiled) hasCountry() bool {
	return len(c.denyCountries) > 0 || len(c.allowCountries) > 0
}

// Compile parses list into a Set of generation gen. Nothing of list is
// kept: the Set holds its own copies.
//
// geo answers countries. With a nil geo, every policy with a country rule
// refuses every request with GeoIPUnavailable, so a deny list never fails
// open. A nil *geoip.DB is taken as a nil geo, for the same reason.
//
// retired are policies just removed from the config. Their rules stay in
// force (Rules, Reapply, RequiresToken, SecretTag, VerifyToken) for the
// streams that still name them, but Has and Codes leave them out. A code
// in both list and retired is taken from list; a code twice in one of
// them, from its first entry.
func Compile(list []spec.Policy, geo geoip.Lookup, gen uint64, retired ...spec.Policy) *Set {
	if db, ok := geo.(*geoip.DB); ok && db == nil {
		geo = nil
	}
	s := &Set{gen: gen, geo: geo, byCode: make(map[string]*compiled, len(list)+len(retired))}
	for _, p := range list {
		if _, dup := s.byCode[p.Code]; dup {
			continue
		}
		s.byCode[p.Code] = compile(p)
		s.codes = append(s.codes, p.Code)
	}
	for _, p := range retired {
		if _, dup := s.byCode[p.Code]; !dup {
			s.byCode[p.Code] = compile(p)
		}
	}
	slices.Sort(s.codes)
	return s
}

// compile parses one policy. An entry that does not parse matches nothing;
// the config's validation refuses such entries before they get here.
func compile(p spec.Policy) *compiled {
	c := &compiled{
		denyIPs:        prefixes(p.DenyIPs),
		allowIPs:       prefixes(p.AllowIPs),
		hasAllowIPs:    len(p.AllowIPs) > 0,
		denyCountries:  upperSet(p.DenyCountries),
		allowCountries: upperSet(p.AllowCountries),
		denyUAs:        lowerList(p.DenyUserAgents),
		allowUAs:       lowerList(p.AllowUserAgents),
		hasAllowUAs:    len(p.AllowUserAgents) > 0,
		domains:        lowerList(p.AllowedDomains),
		hasDomains:     len(p.AllowedDomains) > 0,
		requireToken:   p.RequireToken,
	}
	if p.TokenSecret != "" {
		c.secret = []byte(p.TokenSecret)
		c.tag = binary.BigEndian.Uint64(redact.Tag(c.secret))
		if c.tag == 0 {
			c.tag = 1 // 0 means no secret
		}
	}
	return c
}

// prefixes parses addresses and CIDRs: an address is a /32 or a /128, and
// a prefix's bits past its length are dropped.
func prefixes(in []string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range in {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
		} else if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return out
}

func upperSet(in []string) map[string]struct{} {
	if len(in) == 0 {
		return nil
	}
	m := make(map[string]struct{}, len(in))
	for _, s := range in {
		m[strings.ToUpper(s)] = struct{}{}
	}
	return m
}

// lowerList lower-cases the entries and drops the empty ones.
func lowerList(in []string) []string {
	var out []string
	for _, s := range in {
		if s != "" {
			out = append(out, strings.ToLower(s))
		}
	}
	return out
}

// Gen is the generation Compile was given.
func (s *Set) Gen() uint64 {
	if s == nil {
		return 0
	}
	return s.gen
}

// Has reports whether code is a listed policy of the set (not a retired
// one).
func (s *Set) Has(code string) bool {
	return s != nil && slices.Contains(s.codes, code)
}

// Codes are the listed policies' codes, sorted, in a new slice.
func (s *Set) Codes() []string {
	if s == nil {
		return nil
	}
	return slices.Clone(s.codes)
}

func (s *Set) policy(code string) *compiled {
	if s == nil {
		return nil
	}
	return s.byCode[code]
}

// Rules judges r by code's rules, in the order of the API contract: deny
// IP; the GeoIP check; deny country, deny user agent; then the allow lists
// of IP, country, user agent and domain. "" passes. Unknown is a code not
// in the set. The token gate is the caller's.
func (s *Set) Rules(code string, r Request) Reason {
	c := s.policy(code)
	if c == nil {
		return Unknown
	}
	addr := r.Addr.Unmap().WithZone("")
	country, why := s.judgeAddr(c, addr)
	if why != "" {
		return why
	}
	ua := strings.ToLower(r.UserAgent)
	if uaMatches(ua, c.denyUAs) {
		return UADenied
	}
	if why := c.judgeAllowAddr(addr, country); why != "" {
		return why
	}
	if c.hasAllowUAs && !uaMatches(ua, c.allowUAs) {
		return UANotAllowed
	}
	if c.hasDomains && !domainAllowed(r.Referer, c.domains) {
		return DomainNotAllowed
	}
	return ""
}

// Reapply judges addr by code's IP and country rules alone, GeoIP check
// included: what the sweep re-judges of a connection session, whose user
// agent and Referer are never kept.
func (s *Set) Reapply(code string, addr netip.Addr) Reason {
	c := s.policy(code)
	if c == nil {
		return Unknown
	}
	addr = addr.Unmap().WithZone("")
	country, why := s.judgeAddr(c, addr)
	if why != "" {
		return why
	}
	return c.judgeAllowAddr(addr, country)
}

// judgeAddr runs the deny IP rule, the GeoIP check and the deny country
// rule, and returns the country it looked up ("" when unknown or not
// needed). The country is looked up once, and only for a policy with a
// country rule.
func (s *Set) judgeAddr(c *compiled, addr netip.Addr) (country string, why Reason) {
	if inPrefixes(addr, c.denyIPs) {
		return "", IPDenied
	}
	if !c.hasCountry() {
		return "", ""
	}
	if s.geo == nil {
		return "", GeoIPUnavailable
	}
	if addr.IsValid() {
		if cc, ok := s.geo.Country(addr); ok {
			country = strings.ToUpper(cc)
		}
	}
	if _, hit := c.denyCountries[country]; hit && country != "" {
		return country, CountryDenied
	}
	return country, ""
}

// judgeAllowAddr runs the allow IP and allow country rules. An unknown
// country never matches an allow list.
func (c *compiled) judgeAllowAddr(addr netip.Addr, country string) Reason {
	if c.hasAllowIPs && !inPrefixes(addr, c.allowIPs) {
		return IPNotAllowed
	}
	if len(c.allowCountries) > 0 {
		if _, hit := c.allowCountries[country]; !hit || country == "" {
			return CountryNotAllowed
		}
	}
	return ""
}

// inPrefixes reports whether addr is in one of ps. An invalid address is
// in none.
func inPrefixes(addr netip.Addr, ps []netip.Prefix) bool {
	for _, p := range ps {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// uaMatches reports whether the lower-cased ua holds one of the patterns.
// An empty user agent matches nothing.
func uaMatches(ua string, patterns []string) bool {
	if ua == "" {
		return false
	}
	for _, p := range patterns {
		if strings.Contains(ua, p) {
			return true
		}
	}
	return false
}

// domainAllowed reports whether the Referer's host is one of domains or
// below one of them. An empty or unparseable Referer, or one with no host,
// matches nothing.
func domainAllowed(referer string, domains []string) bool {
	if referer == "" {
		return false
	}
	u, err := url.Parse(referer)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return false
	}
	for _, d := range domains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// RequiresToken reports whether code's policy has require_token. False for
// a code not in the set.
func (s *Set) RequiresToken(code string) bool {
	c := s.policy(code)
	return c != nil && c.requireToken
}

// SecretTag is a 64-bit keyed hash (redact.Tag) of code's token_secret: 0
// without a secret or for a code not in the set, and another value when
// the secret changes. It shows nothing of the secret.
func (s *Set) SecretTag(code string) uint64 {
	if c := s.policy(code); c != nil {
		return c.tag
	}
	return 0
}

// VerifyToken verifies text as a policy token of stream under code's
// token_secret (Verify). A code without a secret, or not in the set, is
// ErrNoSecret.
func (s *Set) VerifyToken(code, stream, text string, now time.Time) (expires time.Time, err error) {
	c := s.policy(code)
	if c == nil {
		return time.Time{}, ErrNoSecret
	}
	return Verify(c.secret, stream, text, now)
}
