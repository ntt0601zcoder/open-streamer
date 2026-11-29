package ingest

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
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
// equal, ASCII case ignored, and either the schemes and the effective ports are equal, or origin is http on port 80
// and u is https on port 443 (the default-port upgrade). Nothing else: no other host, no other port, and never an
// http request when origin is https.
func sendsTo(origin, u *url.URL) bool {
	if origin == nil || u == nil || !strings.EqualFold(origin.Hostname(), u.Hostname()) {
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

// inputClient returns base itself, and a closeIdle that does nothing, when in sets no header and in.Timeout is at most
// httpTimeout. Otherwise it returns a copy of base whose transport is withHeaders of: base's transport, or, when
// in.Timeout is over httpTimeout and base's transport is an *http.Transport, a Clone of it with a new DialContext (the
// dial timeout lives in that closure, and Clone copies the old one) and the two timeout fields, all at in.Timeout.
// closeIdle closes that clone's idle connections; the reader calls it from Close and when its open fails.
func inputClient(base *http.Client, in Input, origin *url.URL) (c *http.Client, closeIdle func()) {
	closeIdle = func() {}
	long := in.Timeout > httpTimeout
	if in.Headers.Len() == 0 && !long {
		return base, closeIdle
	}
	rt := base.Transport
	if rt == nil {
		rt = http.DefaultTransport // what a client without a transport uses
	} else if t, ok := rt.(*http.Transport); ok && long {
		clone := t.Clone()
		clone.DialContext = dialer(in.Timeout).DialContext
		clone.TLSHandshakeTimeout = in.Timeout
		clone.ResponseHeaderTimeout = in.Timeout
		rt, closeIdle = clone, clone.CloseIdleConnections
	}
	cp := *base
	cp.Transport = withHeaders(rt, in, origin)
	return &cp, closeIdle
}
