package autopublish

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// Streams is what the service needs of the manager (stream.Manager
// implements it). The server passes a late-binding adapter that reads
// s.Manager() at each call, since the listeners are built first.
type Streams interface {
	Resolved(name string) (spec.Stream, bool)
	Get(name string) (spec.Stream, bool) // raw configured
	IsRuntime(name string) bool
	Runtime() []stream.RuntimeInfo
	Templates() map[string]spec.Template
	StartRuntime(name, template string) error
	StopRuntime(name, reason string) bool
}

// Options are what New needs. Streams, Sessions and Registry are required;
// a nil Sessions verifies no token (an open route only).
type Options struct {
	Streams  Streams
	Sessions *sessions.Service
	Registry *publish.Registry
	Apps     func(protocol sessions.Output) string // the protocol's server app ("live" by default)
	OnStart  func(name string)                     // after StartRuntime succeeded (the server's DVR configure); nil: none
	Now      func() time.Time
	// Logger receives the one line a created runtime stream logs; nil
	// discards it. Nothing else is logged.
	Logger *slog.Logger
}

// Request is one publish, as a protocol named it. It formats as
// "autopublish.Request(<protocol>)", whatever the verb: its path is no
// stream name yet and may be a secret key.
type Request struct {
	Protocol sessions.Output
	Path     string // normalised, no query; never shown
	Query    sessions.Query
	Remote   netip.AddrPort
	Secure   bool
}

// String returns "autopublish.Request(<protocol>)".
func (r Request) String() string { return "autopublish.Request(" + string(r.Protocol) + ")" }

// Format is String, whatever the verb, %#v included.
func (r Request) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, r.String()) }

// LogValue is String, so slog prints nothing more.
func (r Request) LogValue() slog.Value { return slog.StringValue(r.String()) }

// MarshalText is String, so json prints nothing more.
func (r Request) MarshalText() ([]byte, error) { return []byte(r.String()), nil }

// Ticket is a resolved publish: the stream it reaches and the grant of
// its token check. It formats as "autopublish.Ticket(<name>, <protocol>)".
type Ticket struct {
	Name  string
	Grant sessions.Grant
}

// String returns "autopublish.Ticket(<name>, <protocol>)".
func (t Ticket) String() string {
	return "autopublish.Ticket(" + t.Name + ", " + string(t.Grant.Output) + ")"
}

// Format is String, whatever the verb, %#v included.
func (t Ticket) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, t.String()) }

// LogValue is String, so slog prints nothing more.
func (t Ticket) LogValue() slog.Value { return slog.StringValue(t.String()) }

// MarshalText is String, so json prints nothing more.
func (t Ticket) MarshalText() ([]byte, error) { return []byte(t.String()), nil }

// The refusals of Resolve and Publish. None carries a path, a name or a
// token.
var (
	ErrUnknown = errors.New("autopublish: unknown path")
	ErrTaken   = errors.New("autopublish: the name is taken")
	ErrBusy    = errors.New("autopublish: the stream has a live publisher")
	ErrLimit   = errors.New("autopublish: runtime stream limit")
	ErrFailed  = errors.New("autopublish: the runtime stream could not start")
	ErrRefused = errors.New("autopublish: refused") // a token reason; errors.Is finds sessions' error too
)

// The service's bounds.
const (
	IdleTimeout   = 30 * time.Second
	ReapInterval  = 5 * time.Second
	maxSRTPending = 16
)

// The reasons autopublish counts in openstreamer_publish_refused_total
// (the token reasons are sessions').
const (
	refuseUnknown   = "unknown"
	refuseTaken     = "taken"
	refuseBusy      = "busy"
	refuseLimit     = "limit"
	refuseFailed    = "failed"
	refuseEncrypted = "encrypted"
	refuseNoReader  = "no_reader"
)

// defaultApp is a protocol's app when Options.Apps gives none.
const defaultApp = "live"

// Service is the auto-publish service. Its methods are safe from any
// goroutine. It never holds its own lock while it calls the manager, the
// sessions service or the registry.
type Service struct {
	streams Streams
	sess    *sessions.Service
	reg     *publish.Registry
	apps    func(sessions.Output) string
	onStart func(string)
	now     func() time.Time
	log     *slog.Logger

	srtSlots chan struct{} // the SRT requests being answered
	// recordIdle is how long a record session may send nothing before
	// Record closes its publisher (IdleTimeout; tests shorten it).
	recordIdle time.Duration
	stopped    atomic.Bool // Run's context ended

	mu      sync.Mutex
	live    map[string]map[*pubSession]struct{} // the live publish sessions, by stream
	runtime map[string]*rtState                 // the runtime streams' reaper state, by name
	created map[string]uint64                   // openstreamer_runtime_streams_created_total, by template
	ended   map[string]*[numEnds]uint64         // openstreamer_runtime_streams_ended_total, by template
	labels  map[string]struct{}                 // every template the series name
}

// pubSession is one live publish session.
type pubSession struct {
	name  string
	grant sessions.Grant
	sess  *sessions.Session // nil without a sessions service
	p     publish.Publisher
}

// rtState is what the reaper keeps of a runtime stream.
type rtState struct {
	seq  uint64    // its creation number (stream.RuntimeInfo.Seq); 0: unknown
	last time.Time // its newest activity seen: creation, or its slot's LastMedia
}

// New returns a service. It starts no goroutine: Run does. It sets the
// registry's OnExpire, which counts no_reader.
func New(opt Options) *Service {
	s := &Service{
		streams: opt.Streams, sess: opt.Sessions, reg: opt.Registry, apps: opt.Apps,
		onStart: opt.OnStart, now: opt.Now, log: opt.Logger,
		srtSlots:   make(chan struct{}, maxSRTPending),
		recordIdle: IdleTimeout,
		live:       map[string]map[*pubSession]struct{}{},
		runtime:    map[string]*rtState{},
		created:    map[string]uint64{},
		ended:      map[string]*[numEnds]uint64{},
		labels:     map[string]struct{}{},
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	s.reg.OnExpire(func(_ string, p publish.Publisher) {
		s.sess.CountRefusedPublish(sessions.Output(p.Protocol()), refuseNoReader)
	})
	return s
}

// app is protocol's app.
func (s *Service) app(protocol sessions.Output) string {
	if s.apps != nil {
		if a := s.apps(protocol); a != "" {
			return a
		}
	}
	return defaultApp
}

// route is what a path reaches.
type route struct {
	name     string
	template string // the prefix route's template; "" for an app route
	exists   bool   // the stream exists; false: a runtime stream is to be made
	required bool   // the route needs a token
}

// Resolve decides r (R-TP8, R-TP9, R-TP10): it finds the stream r's path
// reaches, checks its token with the sessions service and that its slot
// takes a publisher, and makes the runtime stream of a new name. A
// refusal is counted once under r's protocol and logged nowhere; a token
// refusal is ErrRefused, which errors.Is also matches with the sessions
// error.
func (s *Service) Resolve(r Request) (Ticket, error) {
	for attempt := 0; ; attempt++ {
		rt, reason, err := s.route(r)
		if err != nil {
			s.sess.CountRefusedPublish(r.Protocol, reason)
			return Ticket{}, err
		}
		g, err := s.sess.AuthorizePublish(sessions.PublishRequest{
			Protocol: r.Protocol, Stream: rt.name, Query: r.Query, Remote: r.Remote, Secure: r.Secure,
			Required: rt.required,
		})
		if err != nil {
			return Ticket{}, fmt.Errorf("%w: %w", ErrRefused, err)
		}
		// A grant with a token ID may replace a parked publisher of the
		// same ID: the slot's Offer decides (R-TP14).
		if !replaces(g) && s.reg.Busy(rt.name) {
			s.sess.CountRefusedPublish(r.Protocol, refuseBusy)
			return Ticket{}, ErrBusy
		}
		t := Ticket{Name: rt.name, Grant: g}
		if rt.exists {
			return t, nil
		}
		err = s.streams.StartRuntime(rt.name, rt.template)
		switch {
		case err == nil:
			s.started(rt.name, rt.template)
			return t, nil
		case errors.Is(err, stream.ErrNameTaken) && attempt == 0:
			continue // a racing publish made it: classify it once more
		case errors.Is(err, stream.ErrRuntimeLimit):
			s.sess.CountRefusedPublish(r.Protocol, refuseLimit)
			return Ticket{}, ErrLimit
		default:
			s.sess.CountRefusedPublish(r.Protocol, refuseFailed)
			return Ticket{}, ErrFailed
		}
	}
}

// replaces reports whether g may replace a parked publisher of its own
// token ID.
func replaces(g sessions.Grant) bool { return g.Authorized && g.TokenID != "" }

// route finds what r's path reaches, or the refusal and its reason.
func (s *Service) route(r Request) (route, string, error) {
	if name, ok := oneSegment(r.Path, s.app(r.Protocol)); ok {
		return s.appRoute(name)
	}
	for _, t := range s.streams.Templates() {
		if !t.AcceptsPublish() {
			continue
		}
		for _, p := range t.Prefixes {
			if seg, ok := oneSegment(r.Path, p); ok {
				return s.prefixRoute(spec.JoinName(p, seg), t)
			}
		}
	}
	return route{}, refuseUnknown, ErrUnknown
}

// oneSegment returns the one non-empty segment that follows base in path.
func oneSegment(path, base string) (string, bool) {
	seg, ok := strings.CutPrefix(path, base+"/")
	if !ok || seg == "" || strings.Contains(seg, "/") {
		return "", false
	}
	return seg, true
}

// appRoute is the route of <app>/<name>: the enabled configured stream
// name that reads publish://, always with a token.
func (s *Service) appRoute(name string) (route, string, error) {
	sp, ok := s.streams.Resolved(name)
	if !ok {
		return route{}, refuseUnknown, ErrUnknown
	}
	raw, ok := s.streams.Get(name)
	if !ok || raw.Disabled || !sp.Publishes() {
		return route{}, refuseTaken, ErrTaken
	}
	return route{name: name, exists: true, required: true}, "", nil
}

// prefixRoute is the route of <prefix>/<seg> of t, whose stream is name:
// a runtime stream of t (t's publish_auth), a configured stream whose raw
// template is t (a token), a new runtime stream of t (t's publish_auth),
// or, for any other stream of that name, taken.
func (s *Service) prefixRoute(name string, t spec.Template) (route, string, error) {
	if !spec.ValidName(name) {
		return route{}, refuseUnknown, ErrUnknown
	}
	sp, ok := s.streams.Resolved(name)
	if !ok {
		return route{name: name, template: t.Name, required: t.PublishAuth}, "", nil
	}
	if !sp.Publishes() || sp.Template != t.Name {
		return route{}, refuseTaken, ErrTaken
	}
	if s.streams.IsRuntime(name) {
		return route{name: name, template: t.Name, exists: true, required: t.PublishAuth}, "", nil
	}
	raw, ok := s.streams.Get(name)
	if !ok || raw.Disabled {
		return route{}, refuseTaken, ErrTaken
	}
	return route{name: name, template: t.Name, exists: true, required: true}, "", nil
}

// started records the runtime stream name of template that StartRuntime
// just made: its creation number for RuntimeEnded, its creation for the
// reaper, the created count; it logs it once and calls OnStart.
func (s *Service) started(name, template string) {
	var seq uint64
	for _, ri := range s.streams.Runtime() {
		if ri.Name == name {
			seq = ri.Seq
		}
	}
	s.mu.Lock()
	if seq != 0 {
		s.runtime[name] = &rtState{seq: seq, last: s.now()}
	}
	s.created[template]++
	s.labels[template] = struct{}{}
	s.mu.Unlock()
	s.log.Info("autopublish: runtime stream created", "stream", name, "template", template)
	if s.onStart != nil {
		s.onStart(name)
	}
}

// Publish gives p to t's stream: it offers p to the stream's slot and,
// once the slot took it, opens its publish session, whose kick closes p
// and which ends when p does. A grant whose kick hold is in force now is
// refused first (sessions.CheckHold, counted held: RTSP publishes at
// RECORD, any time after the ANNOUNCE that resolved t), as ErrRefused. A
// refused offer (a live publisher, a retired slot, a closed registry) is
// counted busy and returned. On either refusal the caller closes p. A
// tokenless publisher of a runtime stream whose template now takes tokens
// is revoked ("auth") at once.
func (s *Service) Publish(t Ticket, p publish.Publisher) error {
	if err := s.sess.CheckHold(t.Grant); err != nil {
		return fmt.Errorf("%w: %w", ErrRefused, err)
	}
	err := s.reg.Offer(t.Name, p, publish.OfferInfo{Authorized: t.Grant.Authorized, TokenID: t.Grant.TokenID})
	if err != nil {
		s.sess.CountRefusedPublish(t.Grant.Output, refuseBusy)
		return fmt.Errorf("%w: %w", ErrBusy, err)
	}
	ps := &pubSession{name: t.Name, grant: t.Grant, p: p}
	ps.sess = s.sess.OpenPublish(t.Grant, func() { _ = p.Close() })
	if ps.sess != nil {
		// The session's bytes are what the publisher reads (R-TP15).
		publish.CountBytes(p, ps.sess.Add)
	}
	s.mu.Lock()
	set := s.live[t.Name]
	if set == nil {
		set = map[*pubSession]struct{}{}
		s.live[t.Name] = set
	}
	set[ps] = struct{}{}
	s.mu.Unlock()
	go s.watch(ps)
	// After the session is listed, so that a Configure running now either
	// finds it or has already stored the templates read here (r4 Minor 1).
	if !t.Grant.Authorized && s.needsToken(t.Name, s.streams.Templates()) {
		s.revoke(ps)
	}
	return nil
}

// watch ends ps's session when its publisher ends. It returns with the
// publisher's pump.
func (s *Service) watch(ps *pubSession) {
	<-ps.p.Done()
	ps.sess.CloseWith("") // "closed"; a no-op after a revoke or a kick
	s.mu.Lock()
	if set := s.live[ps.name]; set != nil {
		delete(set, ps)
		if len(set) == 0 {
			delete(s.live, ps.name)
		}
	}
	s.mu.Unlock()
}

// revoke ends ps with sessions.Auth: its kick closes the publisher. With
// no session to revoke (no sessions service, or it ended), the publisher
// is closed directly.
func (s *Service) revoke(ps *pubSession) {
	if !s.sess.Revoke(ps.sess.ID(), sessions.Auth) {
		_ = ps.p.Close()
	}
}

// needsToken reports whether name is a runtime stream whose template in
// templates has publish_auth.
func (s *Service) needsToken(name string, templates map[string]spec.Template) bool {
	if !s.streams.IsRuntime(name) {
		return false
	}
	sp, ok := s.streams.Resolved(name)
	if !ok {
		return false
	}
	t, ok := templates[sp.Template]
	return ok && t.PublishAuth
}

// Configure is called after every apply with the templates in force: it
// revokes ("auth", no hold) every live publish session that is not
// authorized and whose runtime stream's template now has publish_auth
// (R-TP9). Turning publish_auth off ends nothing.
func (s *Service) Configure(templates map[string]spec.Template) {
	var cands []*pubSession
	s.mu.Lock()
	for name, t := range templates {
		if t.AcceptsPublish() {
			s.labels[name] = struct{}{}
		}
	}
	for _, set := range s.live {
		for ps := range set {
			if !ps.grant.Authorized {
				cands = append(cands, ps)
			}
		}
	}
	s.mu.Unlock()
	for _, ps := range cands {
		if s.needsToken(ps.name, templates) {
			s.revoke(ps)
		}
	}
}
