package sessions

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// strAddr is a net.Addr of another kind than TCP or UDP.
type strAddr string

func (a strAddr) Network() string { return "x" }
func (a strAddr) String() string  { return string(a) }

func TestRemoteOf(t *testing.T) {
	ap := netip.MustParseAddrPort
	var nilTCP *net.TCPAddr
	var nilUDP *net.UDPAddr
	for name, c := range map[string]struct {
		in   net.Addr
		want netip.AddrPort
	}{
		"tcp":         {&net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 5}, ap("192.0.2.1:5")},
		"udp":         {&net.UDPAddr{IP: net.ParseIP("2001:db8::1"), Port: 6}, ap("[2001:db8::1]:6")},
		"mapped":      {&net.TCPAddr{IP: net.ParseIP("::ffff:192.0.2.1"), Port: 7}, ap("192.0.2.1:7")},
		"mapped 16":   {&net.UDPAddr{IP: net.IPv4(192, 0, 2, 1).To16(), Port: 7}, ap("192.0.2.1:7")},
		"zone":        {&net.TCPAddr{IP: net.ParseIP("fe80::1"), Port: 8, Zone: "eth0"}, ap("[fe80::1]:8")},
		"no ip":       {&net.TCPAddr{Port: 9}, netip.AddrPort{}},
		"nil":         {nil, netip.AddrPort{}},
		"nil tcp":     {nilTCP, netip.AddrPort{}},
		"nil udp":     {nilUDP, netip.AddrPort{}},
		"other":       {strAddr("[::ffff:10.0.0.1]:10"), ap("10.0.0.1:10")},
		"other no ip": {strAddr("@sock"), netip.AddrPort{}},
	} {
		assert.Equal(t, c.want, RemoteOf(c.in), name)
	}
	for in, want := range map[string]netip.AddrPort{
		"192.0.2.1:5":          ap("192.0.2.1:5"),
		"[2001:db8::1]:5":      ap("[2001:db8::1]:5"),
		"[::ffff:192.0.2.1]:5": ap("192.0.2.1:5"),
		"[fe80::1%eth0]:5":     ap("[fe80::1]:5"),
		"":                     {},
		"x":                    {},
		"192.0.2.1":            {},
	} {
		assert.Equal(t, want, RemoteOfText(in), in)
	}
}

func TestClientIP(t *testing.T) {
	pfx := func(ss ...string) []netip.Prefix {
		out := make([]netip.Prefix, 0, len(ss))
		for _, s := range ss {
			out = append(out, netip.MustParsePrefix(s))
		}
		return out
	}
	req := func(peer string, xff ...string) *http.Request {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live/cam/hls/index.m3u8", nil)
		r.RemoteAddr = peer
		for _, v := range xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		return r
	}
	ap := netip.MustParseAddrPort
	cases := []struct {
		name    string
		proxies []netip.Prefix
		r       *http.Request
		want    netip.AddrPort
	}{
		{"no trusted proxies", nil, req("10.0.0.1:5", "203.0.113.9"), ap("10.0.0.1:5")},
		{"no trusted proxies, many", nil, req("192.0.2.1:5", "203.0.113.9", "198.51.100.1"), ap("192.0.2.1:5")},
		{"trusted peer", pfx("10.0.0.1/32"), req("10.0.0.1:5", "203.0.113.9"), ap("203.0.113.9:0")},
		{"right-most untrusted", pfx("10.0.0.0/8"), req("10.0.0.1:5", "198.51.100.1, 203.0.113.9, 10.0.0.2"), ap("203.0.113.9:0")},
		{"lines joined in order", pfx("10.0.0.0/8"), req("10.0.0.1:5", "198.51.100.1, 203.0.113.9", "10.0.0.2"), ap("203.0.113.9:0")},
		{"lines joined in order 2", pfx("10.0.0.0/8"), req("10.0.0.1:5", "203.0.113.9", "198.51.100.1, 10.0.0.2"), ap("198.51.100.1:0")},
		{"forged left-most", pfx("10.0.0.0/8"), req("10.0.0.1:5", "1.2.3.4, 203.0.113.9"), ap("203.0.113.9:0")},
		{"every entry trusted", pfx("10.0.0.0/8"), req("10.0.0.1:5", "10.0.0.3, 10.0.0.2"), ap("10.0.0.1:5")},
		{"no header", pfx("10.0.0.0/8"), req("10.0.0.1:5"), ap("10.0.0.1:5")},
		{"empty header", pfx("10.0.0.0/8"), req("10.0.0.1:5", ""), ap("10.0.0.1:5")},
		{"unknown", pfx("10.0.0.0/8"), req("10.0.0.1:5", "203.0.113.9, unknown"), ap("10.0.0.1:5")},
		{"obfuscated", pfx("10.0.0.0/8"), req("10.0.0.1:5", "203.0.113.9, _x"), ap("10.0.0.1:5")},
		{"ip:port", pfx("10.0.0.0/8"), req("10.0.0.1:5", "203.0.113.9:80"), ap("10.0.0.1:5")},
		{"untrusted peer", pfx("10.0.0.0/8"), req("192.0.2.1:5", "203.0.113.9"), ap("192.0.2.1:5")},
		{"trimmed", pfx("10.0.0.0/8"), req("10.0.0.1:5", " 203.0.113.9 "), ap("203.0.113.9:0")},
		{"tab trimmed", pfx("10.0.0.0/8"), req("10.0.0.1:5", "\t203.0.113.9,\t10.0.0.2 "), ap("203.0.113.9:0")},
		{"mapped is trusted", pfx("10.0.0.0/8"), req("10.0.0.1:5", "203.0.113.9, ::ffff:10.0.0.2"), ap("203.0.113.9:0")},
		{"mapped answer unmapped", pfx("10.0.0.0/8"), req("10.0.0.1:5", "::ffff:203.0.113.9"), ap("203.0.113.9:0")},
		{"mapped peer", pfx("10.0.0.0/8"), req("[::ffff:10.0.0.1]:5", "203.0.113.9"), ap("203.0.113.9:0")},
		{"ipv6", pfx("::1/128"), req("[::1]:5", "2001:db8::7"), ap("[2001:db8::7]:0")},
		{"peer no ip", pfx("10.0.0.0/8"), req("pipe", "203.0.113.9"), netip.AddrPort{}},
	}
	for _, c := range cases {
		s := New(Options{})
		s.Configure(Settings{TrustedProxies: c.proxies})
		assert.Equal(t, c.want, s.ClientIP(c.r), c.name)
	}

	var nilSvc *Service
	assert.Equal(t, ap("192.0.2.1:5"), nilSvc.ClientIP(req("192.0.2.1:5", "203.0.113.9")))

	// 1000 entries, read from the right: the first untrusted one is taken,
	// and an unparsable entry left of it is never looked at.
	s := New(Options{})
	s.Configure(Settings{TrustedProxies: pfx("10.0.0.0/8")})
	var b strings.Builder
	b.WriteString("garbage")
	for i := range 998 {
		b.WriteString(", 203.0.113." + strconv.Itoa(i%250))
	}
	b.WriteString(", 198.51.100.7")
	assert.Equal(t, ap("198.51.100.7:0"), s.ClientIP(req("10.0.0.1:5", b.String())))
	assert.Equal(t, 1000, strings.Count(b.String(), ",")+1)

	// Secure is the hop the server sees, whatever X-Forwarded-Proto says.
	f := newFiles()
	gs := newGate(t, false)
	gs.Configure(Settings{Secret: secretA, TrustedProxies: pfx("10.0.0.0/8")})
	r := req("10.0.0.1:5", "203.0.113.9")
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("User-Agent", "ua")
	gs.HTTP(httptest.NewRecorder(), r, targetOf(r.URL.Path), f)
	r = req("10.0.0.1:5", "203.0.113.8")
	r.Header.Set("X-Forwarded-Proto", "http")
	r.TLS = &tls.ConnectionState{}
	gs.HTTP(httptest.NewRecorder(), r, targetOf(r.URL.Path), f)
	recs, _ := gs.List(Filter{})
	if assert.Len(t, recs, 2) {
		for _, rec := range recs {
			assert.Equal(t, rec.Remote == "203.0.113.8", rec.Secure, rec.Remote)
		}
	}
}
