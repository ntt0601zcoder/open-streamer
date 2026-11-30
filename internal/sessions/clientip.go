package sessions

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// RemoteOf returns the address of a net.Addr, an IPv4-mapped address
// unmapped; the zero AddrPort when it holds no IP.
func RemoteOf(a net.Addr) netip.AddrPort {
	var ap netip.AddrPort
	switch v := a.(type) {
	case nil:
		return netip.AddrPort{}
	case *net.TCPAddr:
		if v == nil {
			return netip.AddrPort{}
		}
		ap = v.AddrPort()
	case *net.UDPAddr:
		if v == nil {
			return netip.AddrPort{}
		}
		ap = v.AddrPort()
	default:
		return RemoteOfText(a.String())
	}
	return clean(ap)
}

// RemoteOfText is RemoteOf for an "ip:port" text, such as
// http.Request.RemoteAddr.
func RemoteOfText(hostport string) netip.AddrPort {
	ap, err := netip.ParseAddrPort(hostport)
	if err != nil {
		return netip.AddrPort{}
	}
	return clean(ap)
}

// clean unmaps an address and drops its zone; the zero AddrPort for one
// that holds no IP.
func clean(ap netip.AddrPort) netip.AddrPort {
	a := ap.Addr()
	if !a.IsValid() {
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(a.Unmap().WithZone(""), ap.Port())
}

// ClientIP returns the client address of an HTTP request by R-SE19 under
// the trusted proxies in force: the peer's ip:port, or, behind a trusted
// proxy, the X-Forwarded-For address with port 0. On a nil *Service it is
// RemoteOfText(r.RemoteAddr).
func (s *Service) ClientIP(r *http.Request) netip.AddrPort {
	peer := RemoteOfText(r.RemoteAddr)
	if s == nil {
		return peer
	}
	set, _ := s.settings()
	if len(set.TrustedProxies) == 0 || !trusted(set.TrustedProxies, peer.Addr()) {
		return peer
	}
	lines := r.Header.Values("X-Forwarded-For")
	for i := len(lines) - 1; i >= 0; i-- {
		rest := lines[i]
		for {
			entry := rest
			j := strings.LastIndexByte(rest, ',')
			if j >= 0 {
				entry, rest = rest[j+1:], rest[:j]
			}
			ip, err := netip.ParseAddr(strings.Trim(entry, " \t"))
			if err != nil {
				return peer // the right-most untrusted entry is no IP
			}
			ip = ip.Unmap().WithZone("")
			if !trusted(set.TrustedProxies, ip) {
				return netip.AddrPortFrom(ip, 0)
			}
			if j < 0 {
				break
			}
		}
	}
	return peer
}

// trusted reports whether ip is inside one of list.
func trusted(list []netip.Prefix, ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	for _, p := range list {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
