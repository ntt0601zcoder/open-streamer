package sessions

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

// ErrForbidden is the one error of a refused request; it says nothing of why.
var ErrForbidden = errors.New("sessions: forbidden")

// refusal is a publish refusal's error: it says why, and is ErrForbidden
// to errors.Is.
type refusal struct{ msg string }

func (e *refusal) Error() string { return e.msg }

// Unwrap is ErrForbidden.
func (e *refusal) Unwrap() error { return ErrForbidden }

// The errors of a refused publish (R-TP9). Each wraps ErrForbidden.
var (
	ErrMissing error = &refusal{"sessions: no token"}
	ErrInvalid error = &refusal{"sessions: invalid token"}
	ErrExpired error = &refusal{"sessions: expired token"}
	ErrHeld    error = &refusal{"sessions: held after a kick"}
)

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
// token=…; it is never stored. UserAgent and Referer are what a playback
// policy judges; they are transient, never stored, logged or formatted. A
// Request formats as "sessions.Request(<served>, <output>)", whatever the
// verb.
type Request struct {
	Output    Output
	Served    string
	Timeshift bool // a /dvr/ request
	Query     Query
	Remote    netip.AddrPort // the caller's: the peer, or ClientIP's answer on an HTTP output
	Secure    bool           // the caller's: TLS, or an SRT passphrase; Authorize copies it to the Grant
	UserAgent string         // HTTP's User-Agent, RTSP's, or RTMP's connect flashVer; "" none
	Referer   string         // HTTP's Referer; "" none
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

// PublishRequest is one publish request, its route resolved to a stream.
// Query is the raw query that may hold token=…; it is never stored. A
// PublishRequest formats as "sessions.PublishRequest(<stream>,
// <protocol>)", whatever the verb.
type PublishRequest struct {
	Protocol Output // RTMP, SRT or RTSP
	Stream   string // the resolved stream name
	Query    Query
	Remote   netip.AddrPort
	Secure   bool
	Required bool // the route needs a token (R-TP9); false: a token is verified when present, else the grant is unauthorized
}

// String returns "sessions.PublishRequest(<stream>, <protocol>)".
func (r PublishRequest) String() string {
	return "sessions.PublishRequest(" + r.Stream + ", " + string(r.Protocol) + ")"
}

// Format is String, whatever the verb, %#v included.
func (r PublishRequest) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(r.String())) }

// LogValue is String, so slog prints nothing more.
func (r PublishRequest) LogValue() slog.Value { return slog.StringValue(r.String()) }

// MarshalText is String, so json prints nothing more.
func (r PublishRequest) MarshalText() ([]byte, error) { return []byte(r.String()), nil }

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
	g            Grant
	token        string        // the verified token's text, a server's or a policy's; "" without one
	auth         bool          // the stream has play_auth
	reason       string        // the refusal's reason (refuseReasons); "" when admitted
	policyReason policy.Reason // the reason counted for the stream's policy; "" none
}

// admit decides a request of served on out: the stream must be served (by
// TimeshiftLookup for a timeshift request); its playback policy's rules
// admit the request (remote, ua, ref); its play_auth admits the server
// token, and its policy's require_token a server or a policy token; and,
// with hold, the viewer is not held on out. The caller counts a refusal
// (refuse); a name no stream serves is ok false and counts nothing. A
// stream without a policy takes exactly v2.0.0's path.
func (s *Service) admit(served string, out Output, timeshift bool, raw string, remote netip.AddrPort, secure, hold bool, ua, ref string) (a admission, ok bool) {
	info, ok := s.lookupOf(timeshift)(served)
	if !ok {
		return admission{}, false
	}
	stream := info.Stream
	if stream == "" {
		stream = served
	}
	a.auth = info.PlayAuth
	a.g = Grant{Stream: stream, Served: served, Output: out, Timeshift: timeshift, Remote: remote, Secure: secure}
	var set *policy.Set
	if info.Policy != "" {
		set = s.policies.Load()
		a.g.pol, a.g.polGen = info.Policy, set.Gen()
		why := set.Rules(info.Policy, policy.Request{Addr: remote.Addr().Unmap(), UserAgent: ua, Referer: ref})
		if why != "" {
			a.reason, a.policyReason = refusePolicy, why
			return a, true
		}
	}
	text, present := tokenOf(raw)
	var verr, perr error
	if present {
		st, gen := s.settings()
		c, err := token.Verify(st.Secret, token.Play, stream, text, s.now())
		if err == nil {
			a.g.Authorized, a.g.TokenID, a.g.Expires, a.g.gen = true, c.ID, c.Expires, gen
			a.g.tag = s.tagOf(c.Expires, c.ID)
			a.token = text
		}
		verr = err
		if err != nil && info.Policy != "" {
			exp, err := set.VerifyToken(info.Policy, stream, text, s.now())
			if err == nil {
				a.g.polTok, a.g.Expires, a.g.polSecret = true, exp, set.SecretTag(info.Policy)
				a.g.tag = s.tagOf(exp, "")
				a.token = text
			}
			perr = err
		}
	}
	// play_auth looks only at the server token; require_token passes on
	// either. When both refuse, the policy's gate names the reason.
	polGate := info.Policy != "" && set.RequiresToken(info.Policy) && !a.g.Authorized && !a.g.polTok
	if polGate {
		a.reason = tokenReason(present, verr, perr)
		a.policyReason = policy.Reason(a.reason)
		return a, true
	}
	if a.auth && !a.g.Authorized {
		a.reason = tokenReason(present, verr, nil)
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

// tokenReason is why a token gate refuses: missing without a token,
// expired when the server's (verr) or the policy's (perr) verification
// said so, else invalid.
func tokenReason(present bool, verr, perr error) string {
	switch {
	case !present:
		return refuseMissing
	case errors.Is(verr, token.ErrExpired), errors.Is(perr, policy.ErrExpired):
		return refuseExpired
	}
	return refuseInvalid
}

// Authorize decides r (R-SE4, R-SE9, R-SE10): the stream must be served;
// when it names a playback policy, the policy's rules must admit r;
// when it has play_auth the token must verify for token.Play on the
// stream, and when its policy has require_token a server or a policy
// token must verify; the viewer must not be held. It returns ErrForbidden,
// counts the reason and publishes session.refused, or returns the Grant
// to Open a session with. A name no stream serves is ErrForbidden and
// counts nothing: every output answers it as unknown before it asks. On a
// nil *Service it returns a Grant of r's fields and no error.
func (s *Service) Authorize(r Request) (Grant, error) {
	if s == nil {
		return Grant{
			Stream: r.Served, Served: r.Served, Output: r.Output, Timeshift: r.Timeshift,
			Remote: r.Remote, Secure: r.Secure,
		}, nil
	}
	a, ok := s.admit(r.Served, r.Output, r.Timeshift, r.Query.text(), r.Remote, r.Secure, true, r.UserAgent, r.Referer)
	if !ok {
		return Grant{}, ErrForbidden
	}
	if a.reason != "" {
		s.refuse(a, r.Output)
		return Grant{}, ErrForbidden
	}
	return a.g, nil
}

// AuthorizePublish verifies the request's token for token.Publish and
// Stream with the secret in force, and refuses a held publisher (R-TP9).
// A route that needs a token refuses a missing one (ErrMissing), one that
// fails (ErrInvalid: a bad MAC or format, a play token, no secret) and an
// expired one (ErrExpired); an open route verifies a token when present
// and ignores it when it fails. A publisher kicked within KickHold from
// the address with the token, on any protocol, is ErrHeld on both. A
// refusal is counted in openstreamer_publish_refused_total{protocol,
// reason}. A protocol other than RTMP, SRT and RTSP is ErrInvalid and
// counts nothing. On a nil *Service an open route's request is a Grant of
// its fields and a token route's is ErrInvalid.
func (s *Service) AuthorizePublish(r PublishRequest) (Grant, error) {
	g := Grant{
		Stream: r.Stream, Served: r.Stream, Output: r.Protocol, Remote: r.Remote, Secure: r.Secure,
		Publish: true, required: r.Required,
	}
	if publishIndex(r.Protocol) < 0 {
		return Grant{}, ErrInvalid
	}
	if s == nil {
		if r.Required {
			return Grant{}, ErrInvalid
		}
		return g, nil
	}
	text, present := tokenOf(r.Query.text())
	var verr error
	if present {
		set, gen := s.settings()
		c, err := token.Verify(set.Secret, token.Publish, r.Stream, text, s.now())
		if err == nil {
			g.Authorized, g.TokenID, g.Expires, g.gen = true, c.ID, c.Expires, gen
			g.tag = s.tagOf(c.Expires, c.ID)
		}
		verr = err
	}
	if r.Required && !g.Authorized {
		reason, err := refuseInvalid, ErrInvalid
		switch {
		case !present:
			reason, err = refuseMissing, ErrMissing
		case errors.Is(verr, token.ErrExpired):
			reason, err = refuseExpired, ErrExpired
		}
		s.CountRefusedPublish(r.Protocol, reason)
		return Grant{}, err
	}
	g.hold = s.holdOfGrant(g)
	if s.holds.m.Load() != nil && s.held(g.hold) {
		s.CountRefusedPublish(r.Protocol, refuseHeld)
		return Grant{}, ErrHeld
	}
	return g, nil
}

// CheckHold refuses g, a grant of AuthorizePublish, when its kick hold
// (stream, direction, IP and token, R-TP1.6) is in force now: a caller that
// uses the grant later than it was granted (an RTSP RECORD, any time after
// its ANNOUNCE) asks again, so that a kick between the two holds it too.
// A refusal is counted held, as AuthorizePublish's, and is ErrHeld. A nil
// *Service, or a grant that is no publisher's, holds nothing.
func (s *Service) CheckHold(g Grant) error {
	if s == nil || !g.Publish {
		return nil
	}
	if s.holds.m.Load() != nil && s.held(g.hold) {
		s.CountRefusedPublish(g.Output, refuseHeld)
		return ErrHeld
	}
	return nil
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

// Mint signs a token of action (token.Play or token.Publish) and stream
// under the secret in force, expiring ttl from now (R-SE13); a ttl of 0 is
// 1 h, or Settings.MaxTokenTTL when that is shorter. Who may mint which
// action is the API's to judge (R-TP16). Its other errors are token.Sign's
// and quote nothing. The expiry has second precision, as the token's, and
// is rounded up.
func (s *Service) Mint(action token.Action, stream string, ttl time.Duration, id string) (text string, expires time.Time, err error) {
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
	exp := token.ExpiresAfter(s.now(), ttl)
	text, err = token.Sign(set.Secret, token.Claims{Action: action, Stream: stream, Expires: exp, ID: id})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sessions: mint: %w", err)
	}
	return text, exp, nil
}
