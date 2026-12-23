package ingest

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"
	"weak"
)

// The reader budgets that a longer Input.Timeout replaces (R-D12). They are the defaults of pkg/rtsp
// (Config.Timeout), pkg/rtmp (Config.CommandTimeout) and of the HTTP client (httpTimeout); pkg/rtmp exports its
// handshake default and gosrt's is in its default config.
const (
	rtspOpenTimeout    = 10 * time.Second
	rtmpCommandTimeout = 10 * time.Second
)

// errHeaderName is the refusal of a header name that is no token. It echoes nothing: a value written in the name's
// place must not come back (R-D9).
var errHeaderName = errors.New("a header name is not a token")

// budget is a reader's open budget under R-D12: the larger of def and timeout. An Input.Timeout below a reader's
// default never shortens it; the pipeline's start limit does that, by cancelling the open's context.
func budget(def, timeout time.Duration) time.Duration {
	return max(def, timeout)
}

// dialer returns the dialer of an HTTP transport whose connect timeout is d.
func dialer(d time.Duration) *net.Dialer {
	return &net.Dialer{Timeout: d}
}

// effectivePort returns the port u names: the one it writes, else its scheme's default; "" for a scheme that is
// neither http nor https.
func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch u.Scheme {
	case schemeHTTP:
		return "80"
	case schemeHTTPS:
		return "443"
	}
	return ""
}

// sendsTo reports whether the headers of an input whose URL is origin go on a request to u (R-D8): the hostnames are
// equal, ASCII case alone ignored, and either the schemes and the effective ports are equal, or origin is http on port 80
// and u is https on port 443 (the default-port upgrade). Nothing else: no other host, no other port, and never an
// http request when origin is https. The fold is ASCII's, not Unicode's: net/http dials two names that differ only by
// a Unicode fold ("σ" and "ς", "k" and the Kelvin sign) as two hosts.
func sendsTo(origin, u *url.URL) bool {
	if origin == nil || u == nil || asciiLower(origin.Hostname()) != asciiLower(u.Hostname()) {
		return false
	}
	op, up := effectivePort(origin), effectivePort(u)
	if op == "" || up == "" {
		return false
	}
	if origin.Scheme == u.Scheme {
		return op == up
	}
	return origin.Scheme == schemeHTTP && op == "80" && u.Scheme == schemeHTTPS && up == "443"
}

// headerTransport adds an input's headers to each request it carries to the input's host and port. It never changes
// the request it is given: it sends a clone, with Header.Set for each name. The reader puts no input header on a
// request it builds, so a redirect has none to copy: each hop passes here and is judged alone.
type headerTransport struct {
	base    http.RoundTripper
	origin  *url.URL
	headers Headers
}

// RoundTrip implements http.RoundTripper. A name or a value that HTTP cannot carry fails the request here, with an
// error that quotes no value, before any transport can quote it.
func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !sendsTo(t.origin, req.URL) {
		return t.base.RoundTrip(req) //nolint:wrapcheck // http.RoundTripper contract: the base's error passes through.
	}
	out := req.Clone(req.Context())
	for name, values := range t.headers.header() {
		if !headerToken(name) {
			return nil, errHeaderName
		}
		for i, v := range values {
			if !headerText(v) {
				return nil, fmt.Errorf("the value of header %q is not valid", name)
			}
			if i == 0 {
				out.Header.Set(name, v)
			} else {
				out.Header.Add(name, v)
			}
		}
	}
	return t.base.RoundTrip(out) //nolint:wrapcheck // http.RoundTripper contract: the base's error passes through.
}

// headerToken reports whether s is an RFC 9110 token: a header name that can go on the wire.
func headerToken(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// headerText reports whether s can go on the wire as a header value: no control byte but a tab.
func headerText(s string) bool {
	for i := range len(s) {
		if c := s[i]; (c < 0x20 && c != '\t') || c == 0x7F {
			return false
		}
	}
	return true
}

// withHeaders returns rt itself when in has no header, else a headerTransport over it.
func withHeaders(rt http.RoundTripper, in Input, origin *url.URL) http.RoundTripper {
	if in.Headers.Len() == 0 {
		return rt
	}
	return &headerTransport{base: rt, origin: origin, headers: in.Headers}
}

// ourTransports holds the transports NewHTTPClient made, weakly: their DialContext is this package's, so inputClient
// may replace it. An entry leaves when its transport is collected.
var ourTransports sync.Map // weak.Pointer[http.Transport] to struct{}

// markOurs records t as a transport whose DialContext is this package's.
func markOurs(t *http.Transport) {
	key := weak.Make(t)
	ourTransports.Store(key, struct{}{})
	runtime.AddCleanup(t, func(k weak.Pointer[http.Transport]) { ourTransports.Delete(k) }, key)
}

// isOurs reports whether NewHTTPClient made t.
func isOurs(t *http.Transport) bool {
	_, ok := ourTransports.Load(weak.Make(t))
	return ok
}

// longer returns a transport's timeout field under R-D12: the larger of cur and timeout, and cur when it is 0, which
// is no limit. It is never shorter than cur.
func longer(cur, timeout time.Duration) time.Duration {
	if cur == 0 {
		return 0
	}
	return budget(cur, timeout)
}

// errInsecureProxy is why a +insecure request through an https proxy fails: net/http applies one TLS config to the
// proxy and to the origin, so the proxy's certificate would go unchecked too.
var errInsecureProxy = errors.New("an https proxy cannot carry an https+insecure input")

// insecureTransport sends an https+insecure input's requests to its own host and port (sendsTo) through open, which
// verifies no certificate, and every other one, a redirect or a playlist's URI on another host or port, through
// verified.
type insecureTransport struct {
	verified http.RoundTripper
	open     *http.Transport
	origin   *url.URL // its scheme is https
}

// RoundTrip implements http.RoundTripper.
func (t *insecureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt := t.verified
	if sendsTo(t.origin, req.URL) {
		rt = t.open
	}
	return rt.RoundTrip(req) //nolint:wrapcheck // http.RoundTripper contract: the base's error passes through.
}

// withoutCheck returns an insecureTransport over t for an input whose URL is origin; its open is a clone of t. t is
// not modified.
func withoutCheck(t *http.Transport, origin *url.URL) *insecureTransport {
	open := t.Clone()
	if open.TLSClientConfig == nil {
		open.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	open.TLSClientConfig.InsecureSkipVerify = true // for origin's host and port alone
	if proxy := open.Proxy; proxy != nil {
		open.Proxy = func(req *http.Request) (*url.URL, error) {
			u, err := proxy(req)
			if err == nil && u != nil && u.Scheme == schemeHTTPS {
				return nil, errInsecureProxy
			}
			return u, err
		}
	}
	return &insecureTransport{verified: t, open: open, origin: origin}
}

// inputClient returns base itself, and a closeIdle that does nothing, when in sets no header, in.Timeout is at most
// httpTimeout and insecure is false. Otherwise it returns a copy of base whose transport is withHeaders of base's
// transport (of http.DefaultTransport when base has none), or, when in.Timeout is over httpTimeout and that transport
// is an *http.Transport, of a Clone of it whose TLS handshake and response header timeouts are longer(the clone's,
// in.Timeout): never shorter than base's. The clone's DialContext is replaced, by one whose timeout is in.Timeout, only
// when the transport is NewHTTPClient's (the dial timeout lives in that closure, and Clone copies the old one); any
// other transport's DialContext is the caller's, and is kept with its own timeout. closeIdle closes the clone's idle
// connections; the reader calls it from Close and when its open fails.
//
// insecure is an https+insecure input's: that transport is then used through withoutCheck, and closeIdle closes its
// clone's idle connections too. A base transport that is no *http.Transport is kept, and verifies as it does.
func inputClient(base *http.Client, in Input, origin *url.URL, insecure bool) (c *http.Client, closeIdle func()) {
	closeIdle = func() {}
	long := in.Timeout > httpTimeout
	if in.Headers.Len() == 0 && !long && !insecure {
		return base, closeIdle
	}
	rt := base.Transport
	if rt == nil {
		rt = http.DefaultTransport // what a client without a transport uses
	}
	if t, ok := rt.(*http.Transport); ok && long {
		clone := t.Clone()
		if isOurs(t) {
			clone.DialContext = dialer(in.Timeout).DialContext
		}
		clone.TLSHandshakeTimeout = longer(clone.TLSHandshakeTimeout, in.Timeout)
		clone.ResponseHeaderTimeout = longer(clone.ResponseHeaderTimeout, in.Timeout)
		rt, closeIdle = clone, clone.CloseIdleConnections
	}
	if t, ok := rt.(*http.Transport); ok && insecure {
		o, closeLong := withoutCheck(t, origin), closeIdle
		rt, closeIdle = o, func() {
			closeLong()
			o.open.CloseIdleConnections()
		}
	}
	cp := *base
	cp.Transport = withHeaders(rt, in, origin)
	return &cp, closeIdle
}
