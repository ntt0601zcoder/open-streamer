package sessions

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/token"
)

// ErrForbidden is the one error of a refused request; it says nothing of why.
var ErrForbidden = errors.New("sessions: forbidden")

// ErrNoSecret is Mint's error while no token secret is configured.
var ErrNoSecret = errors.New("sessions: no token secret")

// ErrTTL is Mint's error for a ttl below 0 or over Settings.MaxTokenTTL.
var ErrTTL = errors.New("sessions: token lifetime out of range")

// The token lifetimes Mint applies (R-SE13).
const (
	defaultTokenTTL    = time.Hour
	defaultMaxTokenTTL = 24 * time.Hour
)

// Query is a request's raw query, which may hold token=…. It is opaque: it
// prints as nothing of its text, whatever the verb and however deep in
// another value, and json skips it. QueryOf makes one.
type Query struct{ raw *string }

// QueryOf returns the Query of a raw query (url.URL.RawQuery, or the part
// after the "?" of an RTMP play path, an RTSP URL or an SRT resource).
func QueryOf(raw string) Query {
	if raw == "" {
		return Query{}
	}
	return Query{raw: &raw}
}

// text is the raw query.
func (q Query) text() string {
	if q.raw == nil {
		return ""
	}
	return *q.raw
}

// String hides the query.
func (q Query) String() string { return "sessions.Query" }

// Format hides the query, whatever the verb, %#v included.
func (q Query) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(q.String())) }

// LogValue hides the query.
func (q Query) LogValue() slog.Value { return slog.StringValue(q.String()) }

// MarshalText hides the query.
func (q Query) MarshalText() ([]byte, error) { return []byte(q.String()), nil }

// Request is one play request. Query is the raw query that may hold
// token=…; it is never stored. A Request formats as
// "sessions.Request(<served>, <output>)", whatever the verb.
type Request struct {
	Output    Output
	Served    string
	Timeshift bool // a /dvr/ request
	Query     Query
	Remote    netip.AddrPort // the caller's: the peer, or ClientIP's answer on an HTTP output
	Secure    bool           // the caller's: TLS, or an SRT passphrase; Authorize copies it to the Grant
}

// String returns "sessions.Request(<served>, <output>)".
func (r Request) String() string {
	return "sessions.Request(" + r.Served + ", " + string(r.Output) + ")"
}

// Format is String, whatever the verb, %#v included.
func (r Request) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(r.String())) }

// LogValue is String, so slog prints nothing more.
func (r Request) LogValue() slog.Value { return slog.StringValue(r.String()) }

// MarshalText is String, so json prints nothing more.
func (r Request) MarshalText() ([]byte, error) { return []byte(r.String()), nil }

// TokenOf returns the first value of the key "token" in a raw query,
// unescaped; "" when there is none, when the value does not unescape or
// when it is longer than token.MaxBytes.
func TokenOf(rawQuery string) string {
	t, _ := tokenOf(rawQuery)
	return t
}

// tokenOf is TokenOf, and whether the query has the key at all: a key
// whose value is unusable is a token that does not verify, not a missing
// one. It reads the query once, from the left, and stops at the first
// "token" key; it allocates only to unescape a value that holds an escape.
func tokenOf(raw string) (text string, present bool) {
	for raw != "" {
		var pair string
		if i := strings.IndexByte(raw, '&'); i >= 0 {
			pair, raw = raw[:i], raw[i+1:]
		} else {
			pair, raw = raw, ""
		}
		key, val, _ := strings.Cut(pair, "=")
		if key != "token" {
			continue
		}
		if len(val) > 3*token.MaxBytes {
			return "", true
		}
		v, err := url.QueryUnescape(val)
		if err != nil || len(v) > token.MaxBytes {
			return "", true
		}
		return v, true
	}
	return "", false
}

// admission is what the gate decided of a request.
type admission struct {
	g      Grant
	token  string // the verified token's text; "" without one
	auth   bool   // the stream has play_auth
	reason string // the refusal's reason; "" when admitted
}

// admit decides a request of served on out: the stream must be served, its
// play_auth admits the token, and, with hold, the viewer is not held on
// out. The caller counts a refusal; a name no stream serves is ok false and
// counts nothing.
func (s *Service) admit(served string, out Output, timeshift bool, raw string, remote netip.AddrPort, secure, hold bool) (a admission, ok bool) {
	info, ok := s.lookup(served)
	if !ok {
		return admission{}, false
	}
	stream := info.Stream
	if stream == "" {
		stream = served
	}
	a.auth = info.PlayAuth
	a.g = Grant{Stream: stream, Served: served, Output: out, Timeshift: timeshift, Remote: remote, Secure: secure}
	text, present := tokenOf(raw)
	var verr error
	if present {
		set, gen := s.settings()
		c, err := token.Verify(set.Secret, token.Play, stream, text, s.now())
		if err == nil {
			a.g.Authorized, a.g.TokenID, a.g.Expires, a.g.gen = true, c.ID, c.Expires, gen
			a.g.tag = s.tagOf(c.Expires, c.ID)
			a.token = text
		}
		verr = err
	}
	if a.auth && !a.g.Authorized {
		switch {
		case !present:
			a.reason = refuseMissing
		case errors.Is(verr, token.ErrExpired):
			a.reason = refuseExpired
		default:
			a.reason = refuseInvalid
		}
		return a, true
	}
	if hold && s.holds.m.Load() != nil {
		a.g.hold = s.holdOf(stream, out, remote.Addr(), a.g.tag)
		if s.held(a.g.hold) {
			a.reason = refuseHeld
		}
	}
	return a, true
}

// Authorize decides r (R-SE4, R-SE9, R-SE10): the stream must be served;
// when it has play_auth the token must verify for token.Play on the
// stream; the viewer must not be held. It returns ErrForbidden and counts
// the reason, or the Grant to Open a session with. A name no stream serves
// is ErrForbidden and counts nothing: every output answers it as unknown
// before it asks. On a nil *Service it returns a Grant of r's fields and
// no error.
func (s *Service) Authorize(r Request) (Grant, error) {
	if s == nil {
		return Grant{
			Stream: r.Served, Served: r.Served, Output: r.Output, Timeshift: r.Timeshift,
			Remote: r.Remote, Secure: r.Secure,
		}, nil
	}
	a, ok := s.admit(r.Served, r.Output, r.Timeshift, r.Query.text(), r.Remote, r.Secure, true)
	if !ok {
		return Grant{}, ErrForbidden
	}
	if a.reason != "" {
		s.refused(r.Output, a.reason)
		return Grant{}, ErrForbidden
	}
	return a.g, nil
}

// VerifyToken checks text for action on stream under the secret in force
// (R-SE17). It counts nothing. A nil *Service verifies nothing.
func (s *Service) VerifyToken(action token.Action, stream, text string) (token.Claims, error) {
	if s == nil {
		return token.Claims{}, token.ErrSignature
	}
	set, _ := s.settings()
	c, err := token.Verify(set.Secret, action, stream, text, s.now())
	if err != nil {
		return token.Claims{}, fmt.Errorf("sessions: verify token: %w", err)
	}
	return c, nil
}

// Mint signs a play token of stream under the secret in force, expiring
// ttl from now (R-SE13); a ttl of 0 is 1 h, or Settings.MaxTokenTTL when
// that is shorter. Its other errors are token.Sign's and quote nothing.
// The expiry has second precision, as the token's, and is rounded up.
func (s *Service) Mint(stream string, ttl time.Duration, id string) (text string, expires time.Time, err error) {
	if s == nil {
		return "", time.Time{}, ErrNoSecret
	}
	set, _ := s.settings()
	if len(set.Secret) == 0 {
		return "", time.Time{}, ErrNoSecret
	}
	maxTTL := set.MaxTokenTTL
	if maxTTL <= 0 {
		maxTTL = defaultMaxTokenTTL
	}
	if ttl < 0 || ttl > maxTTL {
		return "", time.Time{}, ErrTTL
	}
	if ttl == 0 {
		ttl = min(defaultTokenTTL, maxTTL)
	}
	// Rounded up to the second, so the token never lives less than ttl.
	at := s.now().Add(ttl)
	exp := at.Truncate(time.Second)
	if exp.Before(at) {
		exp = exp.Add(time.Second)
	}
	exp = time.Unix(exp.Unix(), 0)
	text, err = token.Sign(set.Secret, token.Claims{Action: token.Play, Stream: stream, Expires: exp, ID: id})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sessions: mint: %w", err)
	}
	return text, exp, nil
}
