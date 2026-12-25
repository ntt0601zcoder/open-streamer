package policy

import (
	"encoding/binary"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/geoip"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// fakeGeo is a geoip.Lookup over a map, counting its lookups and keeping
// the last address it was asked.
type fakeGeo struct {
	m     map[netip.Addr]string
	calls atomic.Int64
	last  atomic.Value // netip.Addr
}

func (f *fakeGeo) Country(addr netip.Addr) (string, bool) {
	f.calls.Add(1)
	f.last.Store(addr)
	c, ok := f.m[addr]
	return c, ok
}

var (
	ipVN = netip.MustParseAddr("203.0.113.10")
	ipUS = netip.MustParseAddr("198.51.100.20")
	ipNo = netip.MustParseAddr("192.0.2.30") // no country known
	ip6  = netip.MustParseAddr("2001:db8::1")
)

func newGeo() *fakeGeo {
	return &fakeGeo{m: map[netip.Addr]string{ipVN: "VN", ipUS: "US", ip6: "VN"}}
}

func req(addr netip.Addr, ua, ref string) Request {
	return Request{Addr: addr, UserAgent: ua, Referer: ref}
}

func TestRulesChain(t *testing.T) {
	geo := newGeo()
	for _, tc := range []struct {
		name string
		p    spec.Policy
		r    Request
		want Reason
	}{
		{"all lists empty", spec.Policy{}, req(ipVN, "", ""), ""},
		{"all lists empty, no address", spec.Policy{}, Request{}, ""},
		{"deny ip beats allow ip", spec.Policy{AllowIPs: []string{"203.0.113.0/24"}, DenyIPs: []string{"203.0.113.10"}}, req(ipVN, "", ""), IPDenied},
		{"deny ip cidr", spec.Policy{DenyIPs: []string{"203.0.113.0/24"}}, req(ipVN, "", ""), IPDenied},
		{"deny ip miss", spec.Policy{DenyIPs: []string{"203.0.113.0/24"}}, req(ipUS, "", ""), ""},
		{"deny ipv6", spec.Policy{DenyIPs: []string{"2001:db8::/32"}}, req(ip6, "", ""), IPDenied},
		{"deny ipv6 with a zone", spec.Policy{DenyIPs: []string{"2001:db8::/32"}}, req(ip6.WithZone("eth0"), "", ""), IPDenied},
		{"deny ip, no address", spec.Policy{DenyIPs: []string{"203.0.113.0/24"}}, Request{}, ""},
		{"deny country", spec.Policy{DenyCountries: []string{"vn"}}, req(ipVN, "", ""), CountryDenied},
		{"deny country miss", spec.Policy{DenyCountries: []string{"VN"}}, req(ipUS, "", ""), ""},
		{"deny ua", spec.Policy{DenyUserAgents: []string{"Bot"}}, req(ipVN, "Mozilla GoogleBOT/2", ""), UADenied},
		{"deny ua miss", spec.Policy{DenyUserAgents: []string{"bot"}}, req(ipVN, "VLC/3", ""), ""},
		{"deny country before deny ua", spec.Policy{DenyCountries: []string{"VN"}, DenyUserAgents: []string{"vlc"}}, req(ipVN, "VLC", ""), CountryDenied},
		{"deny ua before allow ip", spec.Policy{AllowIPs: []string{"10.0.0.0/8"}, DenyUserAgents: []string{"vlc"}}, req(ipVN, "VLC", ""), UADenied},
		{"allow ip miss", spec.Policy{AllowIPs: []string{"10.0.0.0/8", "198.51.100.20"}}, req(ipVN, "", ""), IPNotAllowed},
		{"allow ip hit", spec.Policy{AllowIPs: []string{"10.0.0.0/8", "198.51.100.20"}}, req(ipUS, "", ""), ""},
		{"allow ip, no address", spec.Policy{AllowIPs: []string{"10.0.0.0/8"}}, Request{}, IPNotAllowed},
		{"allow ipv4 does not take ipv6", spec.Policy{AllowIPs: []string{"0.0.0.0/0"}}, req(ip6, "", ""), IPNotAllowed},
		{"allow country hit", spec.Policy{AllowCountries: []string{"vn", "US"}}, req(ipUS, "", ""), ""},
		{"allow country miss", spec.Policy{AllowCountries: []string{"VN"}}, req(ipUS, "", ""), CountryNotAllowed},
		{"unknown country, allow list", spec.Policy{AllowCountries: []string{"VN"}}, req(ipNo, "", ""), CountryNotAllowed},
		{"unknown country, deny list only", spec.Policy{DenyCountries: []string{"VN"}}, req(ipNo, "", ""), ""},
		{"no address, allow country", spec.Policy{AllowCountries: []string{"VN"}}, Request{}, CountryNotAllowed},
		{"allow ip before allow country", spec.Policy{AllowIPs: []string{"10.0.0.0/8"}, AllowCountries: []string{"US"}}, req(ipVN, "", ""), IPNotAllowed},
		{"allow ua hit", spec.Policy{AllowUserAgents: []string{"vlc", "ffmpeg"}}, req(ipVN, "Lavf/FFmpeg 6", ""), ""},
		{"allow ua miss", spec.Policy{AllowUserAgents: []string{"vlc"}}, req(ipVN, "curl/8", ""), UANotAllowed},
		{"empty ua, allow list", spec.Policy{AllowUserAgents: []string{"vlc"}}, req(ipVN, "", ""), UANotAllowed},
		{"empty ua, deny list only", spec.Policy{DenyUserAgents: []string{"curl"}}, req(ipVN, "", ""), ""},
		{"allow country before allow ua", spec.Policy{AllowCountries: []string{"US"}, AllowUserAgents: []string{"vlc"}}, req(ipVN, "curl", ""), CountryNotAllowed},
		{"domain exact", spec.Policy{AllowedDomains: []string{"example.com"}}, req(ipVN, "", "https://example.com/watch"), ""},
		{"domain parent", spec.Policy{AllowedDomains: []string{"example.com"}}, req(ipVN, "", "https://play.example.com/x?y=1"), ""},
		{"domain case", spec.Policy{AllowedDomains: []string{"Example.COM"}}, req(ipVN, "", "https://PLAY.Example.COM:8443/x"), ""},
		{"domain not a parent", spec.Policy{AllowedDomains: []string{"example.com"}}, req(ipVN, "", "https://notexample.com/"), DomainNotAllowed},
		{"domain child does not cover parent", spec.Policy{AllowedDomains: []string{"play.example.com"}}, req(ipVN, "", "https://example.com/"), DomainNotAllowed},
		{"domain, no referer", spec.Policy{AllowedDomains: []string{"example.com"}}, req(ipVN, "", ""), DomainNotAllowed},
		{"domain, unparseable referer", spec.Policy{AllowedDomains: []string{"example.com"}}, req(ipVN, "", "http://exa mple.com/%zz"), DomainNotAllowed},
		{"domain, referer with no host", spec.Policy{AllowedDomains: []string{"example.com"}}, req(ipVN, "", "example.com/x"), DomainNotAllowed},
		{"allow ua before domain", spec.Policy{AllowUserAgents: []string{"vlc"}, AllowedDomains: []string{"example.com"}}, req(ipVN, "curl", ""), UANotAllowed},
		{
			"every list passes",
			spec.Policy{
				AllowIPs: []string{"203.0.113.0/24"}, DenyIPs: []string{"10.0.0.0/8"},
				AllowCountries: []string{"VN"}, DenyCountries: []string{"US"},
				AllowUserAgents: []string{"vlc"}, DenyUserAgents: []string{"bot"},
				AllowedDomains: []string{"example.com"},
			},
			req(ipVN, "VLC/3.0.20", "https://www.example.com/"), "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.p.Code = "p"
			set := Compile([]spec.Policy{tc.p}, geo, 1)
			assert.Equal(t, tc.want, set.Rules("p", tc.r))
		})
	}

	set := Compile([]spec.Policy{{Code: "p"}}, geo, 1)
	assert.Equal(t, Unknown, set.Rules("q", req(ipVN, "", "")))
	assert.Equal(t, Unknown, set.Reapply("q", ipVN))
	var none *Set
	assert.Equal(t, Unknown, none.Rules("p", req(ipVN, "", "")))
	assert.Equal(t, Unknown, none.Reapply("p", ipVN))
}

func TestRulesUnmapIPv4(t *testing.T) {
	geo := newGeo()
	mapped := netip.MustParseAddr("::ffff:10.1.2.3")
	unmapped := netip.MustParseAddr("10.1.2.3")
	geo.m[unmapped] = "VN"

	set := Compile([]spec.Policy{
		{Code: "allow", AllowIPs: []string{"10.0.0.0/8"}},
		{Code: "deny", DenyIPs: []string{"10.1.2.3"}},
		{Code: "country", AllowCountries: []string{"VN"}},
	}, geo, 1)
	assert.Equal(t, Reason(""), set.Rules("allow", req(mapped, "", "")))
	assert.Equal(t, IPDenied, set.Rules("deny", req(mapped, "", "")))
	assert.Equal(t, Reason(""), set.Rules("allow", req(mapped.WithZone("eth0"), "", "")))
	assert.Equal(t, Reason(""), set.Reapply("allow", mapped))
	assert.Equal(t, IPDenied, set.Reapply("deny", mapped))

	assert.Equal(t, Reason(""), set.Rules("country", req(mapped, "", "")))
	assert.Equal(t, unmapped, geo.last.Load(), "the lookup gets the unmapped address")
	assert.Equal(t, Reason(""), set.Reapply("country", mapped))
	assert.Equal(t, unmapped, geo.last.Load())
}

func TestRulesCountryLookupOnlyWhenNeeded(t *testing.T) {
	geo := newGeo()
	set := Compile([]spec.Policy{
		{Code: "plain", AllowIPs: []string{"203.0.113.0/24"}, DenyUserAgents: []string{"bot"}, AllowedDomains: []string{"example.com"}},
		{Code: "geo", DenyCountries: []string{"US"}, AllowCountries: []string{"VN"}},
	}, geo, 1)
	set.Rules("plain", req(ipVN, "vlc", "https://example.com/"))
	set.Reapply("plain", ipVN)
	assert.Zero(t, geo.calls.Load(), "a policy without country rules never looks up")

	// One lookup per judgement, though both lists need the country.
	assert.Equal(t, Reason(""), set.Rules("geo", req(ipVN, "", "")))
	assert.Equal(t, int64(1), geo.calls.Load())
	// A deny IP match needs no lookup.
	set2 := Compile([]spec.Policy{{Code: "g", DenyIPs: []string{"203.0.113.10"}, DenyCountries: []string{"US"}}}, geo, 1)
	assert.Equal(t, IPDenied, set2.Rules("g", req(ipVN, "", "")))
	assert.Equal(t, int64(1), geo.calls.Load())
}

func TestRulesGeoIPUnavailable(t *testing.T) {
	list := []spec.Policy{
		{Code: "deny", DenyCountries: []string{"US"}, AllowIPs: []string{"203.0.113.0/24"}},
		{Code: "allow", AllowCountries: []string{"VN"}},
		{Code: "plain", AllowIPs: []string{"203.0.113.0/24"}},
		{Code: "denyip", DenyIPs: []string{"203.0.113.10"}, DenyCountries: []string{"US"}},
	}
	for name, geo := range map[string]geoip.Lookup{
		"nil":     nil,
		"nil *DB": (*geoip.DB)(nil), // a caller that forgot lookupOf still fails closed
	} {
		t.Run(name, func(t *testing.T) {
			set := Compile(list, geo, 1)
			assert.Equal(t, GeoIPUnavailable, set.Rules("deny", req(ipVN, "", "")), "an allowed IP is refused: a deny list never fails open")
			assert.Equal(t, GeoIPUnavailable, set.Rules("allow", req(ipVN, "", "")))
			assert.Equal(t, Reason(""), set.Rules("plain", req(ipVN, "", "")))
			assert.Equal(t, IPDenied, set.Rules("denyip", req(ipVN, "", "")), "the IP deny list is judged first")
			assert.Equal(t, GeoIPUnavailable, set.Rules("denyip", req(ipUS, "", "")))

			assert.Equal(t, GeoIPUnavailable, set.Reapply("deny", ipVN))
			assert.Equal(t, GeoIPUnavailable, set.Reapply("allow", ipVN))
			assert.Equal(t, Reason(""), set.Reapply("plain", ipVN))
			assert.Equal(t, IPDenied, set.Reapply("denyip", ipVN))
			assert.Equal(t, GeoIPUnavailable, set.Reapply("denyip", ipUS))
		})
	}

	// A DB that does not know the address is no missing DB: as in v1, an
	// unknown country passes a deny list and fails an allow list.
	set := Compile(list, newGeo(), 1)
	assert.Equal(t, Reason(""), set.Rules("deny", req(netip.MustParseAddr("203.0.113.99"), "", "")))
	assert.Equal(t, CountryNotAllowed, set.Rules("allow", req(ipNo, "", "")))
	assert.Equal(t, Reason(""), set.Reapply("deny", netip.MustParseAddr("203.0.113.99")))
	assert.Equal(t, CountryNotAllowed, set.Reapply("allow", ipNo))
}

func TestReapply(t *testing.T) {
	set := Compile([]spec.Policy{{
		Code:            "p",
		DenyIPs:         []string{"10.0.0.0/8"},
		AllowIPs:        []string{"203.0.113.0/24", "198.51.100.0/24", "10.0.0.0/8"},
		DenyCountries:   []string{"US"},
		AllowUserAgents: []string{"vlc"},
		DenyUserAgents:  []string{"curl"},
		AllowedDomains:  []string{"example.com"},
	}}, newGeo(), 1)
	assert.Equal(t, Reason(""), set.Reapply("p", ipVN), "user agent and domain rules are not judged")
	assert.Equal(t, UANotAllowed, set.Rules("p", req(ipVN, "", "")))
	assert.Equal(t, CountryDenied, set.Reapply("p", ipUS))
	assert.Equal(t, IPDenied, set.Reapply("p", netip.MustParseAddr("10.0.0.1")))
	assert.Equal(t, IPNotAllowed, set.Reapply("p", ip6))

	set = Compile([]spec.Policy{{Code: "a", AllowCountries: []string{"VN"}}}, newGeo(), 1)
	assert.Equal(t, Reason(""), set.Reapply("a", ipVN))
	assert.Equal(t, CountryNotAllowed, set.Reapply("a", ipUS))
}

func TestSecretTag(t *testing.T) {
	const s1, s2 = "policy-secret-0123456789", "policy-secret-9876543210"
	set := Compile([]spec.Policy{
		{Code: "a", TokenSecret: s1},
		{Code: "b", TokenSecret: s1},
		{Code: "c", TokenSecret: s2},
		{Code: "none"},
	}, nil, 1)
	assert.NotZero(t, set.SecretTag("a"))
	assert.Equal(t, set.SecretTag("a"), set.SecretTag("b"))
	assert.NotEqual(t, set.SecretTag("a"), set.SecretTag("c"))
	assert.Zero(t, set.SecretTag("none"))
	assert.Zero(t, set.SecretTag("missing"))
	var none *Set
	assert.Zero(t, none.SecretTag("a"))

	// It is a keyed hash of the secret: redact.Tag, cut to 64 bits.
	assert.Equal(t, binary.BigEndian.Uint64(redact.Tag([]byte(s1))), set.SecretTag("a"))
	assert.NotEqual(t, binary.BigEndian.Uint64([]byte(s1)), set.SecretTag("a"))
	// Another set of the same secret has the same tag.
	assert.Equal(t, set.SecretTag("a"), Compile([]spec.Policy{{Code: "x", TokenSecret: s1}}, nil, 2).SecretTag("x"))
}

func TestVerifyTokenThroughSet(t *testing.T) {
	const s1, s2 = "policy-secret-0123456789", "policy-secret-9876543210"
	set := Compile([]spec.Policy{
		{Code: "a", TokenSecret: s1, RequireToken: true},
		{Code: "b", TokenSecret: s2},
		{Code: "none"},
	}, nil, 1)
	now := time.Unix(1_800_000_000, 0)
	exp := now.Add(time.Hour)
	text := Sign([]byte(s1), "cam1", exp)

	got, err := set.VerifyToken("a", "cam1", text, now)
	require.NoError(t, err)
	assert.True(t, got.Equal(exp))
	_, err = set.VerifyToken("b", "cam1", text, now)
	require.ErrorIs(t, err, ErrSignature, "b's secret")
	_, err = set.VerifyToken("a", "cam2", text, now)
	require.ErrorIs(t, err, ErrSignature)
	_, err = set.VerifyToken("a", "cam1", text, exp.Add(Skew+time.Second))
	require.ErrorIs(t, err, ErrExpired)
	_, err = set.VerifyToken("none", "cam1", text, now)
	require.ErrorIs(t, err, ErrNoSecret)
	_, err = set.VerifyToken("missing", "cam1", text, now)
	require.ErrorIs(t, err, ErrNoSecret)
	var nilSet *Set
	_, err = nilSet.VerifyToken("a", "cam1", text, now)
	require.ErrorIs(t, err, ErrNoSecret)

	assert.True(t, set.RequiresToken("a"))
	assert.False(t, set.RequiresToken("b"))
	assert.False(t, set.RequiresToken("missing"))
	assert.False(t, nilSet.RequiresToken("a"))
}

func TestCompileSharesNothing(t *testing.T) {
	list := []spec.Policy{{
		Code:            "p",
		TokenSecret:     "policy-secret-0123456789",
		RequireToken:    true,
		DenyIPs:         []string{"203.0.113.10"},
		AllowCountries:  []string{"VN"},
		AllowUserAgents: []string{"vlc"},
		AllowedDomains:  []string{"example.com"},
	}}
	geo := newGeo()
	geo.m[netip.MustParseAddr("203.0.113.11")] = "VN"
	set := Compile(list, geo, 7)
	tag := set.SecretTag("p")

	list[0].DenyIPs[0] = "198.51.100.20"
	list[0].AllowCountries[0] = "US"
	list[0].AllowUserAgents[0] = "curl"
	list[0].AllowedDomains[0] = "evil.test"
	list[0].TokenSecret = "another-secret-0123456789"
	list[0].RequireToken = false
	list[0] = spec.Policy{Code: "q"}

	assert.True(t, set.Has("p"))
	assert.False(t, set.Has("q"))
	assert.Equal(t, uint64(7), set.Gen())
	assert.Equal(t, IPDenied, set.Rules("p", req(ipVN, "vlc", "https://example.com/")))
	assert.Equal(t, Reason(""), set.Rules("p", req(netip.MustParseAddr("203.0.113.11"), "vlc", "https://example.com/")), "VN, vlc, example.com")
	assert.Equal(t, CountryNotAllowed, set.Rules("p", req(ipUS, "vlc", "https://example.com/")))
	assert.True(t, set.RequiresToken("p"))
	assert.Equal(t, tag, set.SecretTag("p"))

	codes := set.Codes()
	codes[0] = "changed"
	assert.Equal(t, []string{"p"}, set.Codes(), "Codes returns a copy")
}

func TestCompileRetired(t *testing.T) {
	const sa, sb = "policy-secret-aaaaaaaaaa", "policy-secret-bbbbbbbbbb"
	geo := newGeo()
	a := spec.Policy{Code: "a", AllowIPs: []string{"198.51.100.0/24"}}
	b := spec.Policy{Code: "b", DenyIPs: []string{"203.0.113.10"}, DenyCountries: []string{"US"}, AllowUserAgents: []string{"vlc"}, RequireToken: true, TokenSecret: sb}

	set := Compile([]spec.Policy{a}, geo, 2, b)
	assert.Equal(t, uint64(2), set.Gen())
	assert.True(t, set.Has("a"))
	assert.False(t, set.Has("b"), "a retired policy is not listed")
	assert.Equal(t, []string{"a"}, set.Codes())
	assert.Equal(t, IPDenied, set.Rules("b", req(ipVN, "vlc", "")), "b's rules stay in force")
	assert.Equal(t, UANotAllowed, set.Rules("b", req(netip.MustParseAddr("203.0.113.11"), "curl", "")))
	assert.Equal(t, CountryDenied, set.Reapply("b", ipUS))
	assert.True(t, set.RequiresToken("b"))
	assert.Equal(t, binary.BigEndian.Uint64(redact.Tag([]byte(sb))), set.SecretTag("b"))
	now := time.Unix(1_800_000_000, 0)
	_, err := set.VerifyToken("b", "cam", Sign([]byte(sb), "cam", now.Add(time.Minute)), now)
	require.NoError(t, err)

	// A code in both is taken from the list.
	a2 := spec.Policy{Code: "a", DenyIPs: []string{"198.51.100.20"}, TokenSecret: sa}
	set = Compile([]spec.Policy{a2}, geo, 3, a)
	assert.True(t, set.Has("a"))
	assert.Equal(t, []string{"a"}, set.Codes())
	assert.Equal(t, IPDenied, set.Rules("a", req(ipUS, "", "")))
	assert.Equal(t, Reason(""), set.Rules("a", req(ipVN, "", "")), "a2 has no allow list")
	assert.Equal(t, binary.BigEndian.Uint64(redact.Tag([]byte(sa))), set.SecretTag("a"))
}

func TestSetEmpty(t *testing.T) {
	var none *Set
	assert.Zero(t, none.Gen())
	assert.False(t, none.Has("a"))
	assert.Empty(t, none.Codes())

	set := Compile(nil, nil, 5)
	assert.Equal(t, uint64(5), set.Gen())
	assert.Empty(t, set.Codes())
	assert.False(t, set.Has("a"))
	assert.Equal(t, Unknown, set.Rules("a", Request{}))

	set = Compile([]spec.Policy{{Code: "b"}, {Code: "a"}, {Code: "c"}}, nil, 1)
	assert.Equal(t, []string{"a", "b", "c"}, set.Codes(), "sorted")

	// A code twice is taken from its first entry, in the list and in the
	// retired alike.
	set = Compile(
		[]spec.Policy{{Code: "a", DenyIPs: []string{"203.0.113.10"}}, {Code: "a"}},
		nil, 1,
		spec.Policy{Code: "r", DenyIPs: []string{"203.0.113.10"}}, spec.Policy{Code: "r"},
	)
	assert.Equal(t, []string{"a"}, set.Codes())
	assert.Equal(t, IPDenied, set.Rules("a", req(ipVN, "", "")))
	assert.Equal(t, IPDenied, set.Rules("r", req(ipVN, "", "")))
}

func TestReasons(t *testing.T) {
	assert.Equal(t, []Reason{
		"ip_denied", "ip_not_allowed", "country_denied", "country_not_allowed",
		"user_agent_denied", "user_agent_not_allowed", "domain_not_allowed",
		"geoip_unavailable", "missing", "invalid", "expired",
	}, Reasons)
	assert.Equal(t, Reason("unknown_policy"), Unknown)
	assert.NotContains(t, Reasons, Unknown, "an unknown code has no counter")
}

// An entry that the config's validation would refuse is no match: an allow
// list of such entries alone refuses everything, a deny list of them
// refuses nothing. Compile is given validated policies; this pins that a
// bad one never fails open on an allow list.
func TestCompileBadEntries(t *testing.T) {
	set := Compile([]spec.Policy{
		{Code: "allow", AllowIPs: []string{"not-an-ip", "300.1.1.1/8"}},
		{Code: "deny", DenyIPs: []string{"not-an-ip"}},
		{Code: "ua", AllowUserAgents: []string{""}},
		{Code: "dom", AllowedDomains: []string{""}},
		{Code: "host", AllowIPs: []string{"203.0.113.10/24"}}, // bits past the length: masked
	}, nil, 1)
	assert.Equal(t, IPNotAllowed, set.Rules("allow", req(ipVN, "", "")))
	assert.Equal(t, Reason(""), set.Rules("deny", req(ipVN, "", "")))
	assert.Equal(t, UANotAllowed, set.Rules("ua", req(ipVN, "vlc", "")))
	assert.Equal(t, DomainNotAllowed, set.Rules("dom", req(ipVN, "", "https://example.com/")))
	assert.Equal(t, Reason(""), set.Rules("host", req(netip.MustParseAddr("203.0.113.99"), "", "")))
}
