// Package rtmpsrv shares one RTMP TCP listener per address between the
// inputs that take publishers on it and the outputs that serve players from
// it. A publisher is routed by its path, which is its stream key and stays
// secret, or, for a path no route has, by the listener's PublishResolver; a
// player by the app its handler registered, with the rest of its path as the
// stream name. Every rejection of a path reads the same to the client; one
// over a cap of connections says so, before the client names a path.
//
// A listener is plain (RTMP) or TLS (RTMPS) for as long as it is open, by the
// registration that opened it. An RTMPS listener runs the TLS handshake of
// each connection itself, in the session's goroutine, after the pre-publish
// caps admitted the connection and within the RTMP handshake's timeout; a
// handshake that fails is counted and reported to that listener alone.
package rtmpsrv

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// Default listener policy.
const (
	defaultMaxPrePublish       = 512
	defaultMaxPrePublishPerIP  = 32
	defaultMaxPlayersPerStream = 256
	defaultMaxPlayers          = 1024
	defaultMaxPlayersPerIP     = 64
	// maxAcceptBackoff caps the pause after a failing TCP accept (for
	// example out of file descriptors).
	maxAcceptBackoff = time.Second
	// maxRefusing is how many refused connections a listener answers at
	// once, refuseWait how long one may take to send its connect, and
	// refuseMessage the longest message it may send.
	maxRefusing   = 64
	refuseWait    = 3 * time.Second
	refuseMessage = 4 << 10
	// refusedText is what a refused connection is told.
	refusedText = "too many connections, try again later"
)

// errStreamNotAvailable rejects every request the registry turns away: an
// unknown or busy publish path, an unknown play, a publish path played, a
// stream that is not live and every cap of its own, so a client cannot
// probe which stream keys exist.
var errStreamNotAvailable = fmt.Errorf("rtmpsrv: %w", rtmp.ErrStreamNotAvailable)

// errTooManyPlayers rejects a play that a PlayLimiter refuses. Its gate has
// admitted the client, so it may know that the stream is there.
var errTooManyPlayers = fmt.Errorf("rtmpsrv: %w", rtmp.ErrTooManyPlayers)

// ErrPlainListener and ErrTLSListener refuse a registration whose kind is not
// the kind of the listener already open on the address. ErrNoTLSListener
// refuses a TLS publish route on an address that has no TLS listener.
var (
	ErrPlainListener = errors.New("the address has a plain RTMP listener")
	ErrTLSListener   = errors.New("the address has an RTMPS listener")
	ErrNoTLSListener = errors.New("the address has no RTMPS listener")
)

// ErrNoListener refuses a publish resolver on an address that has no
// listener, and ErrResolverSet a second one on a listener that has one.
var (
	ErrNoListener  = errors.New("the address has no RTMP listener")
	ErrResolverSet = errors.New("the address already has a publish resolver")
)

// TLSOptions are an RTMPS listener's, taken from the registration that opens
// it.
type TLSOptions struct {
	Config *tls.Config // must not be nil
	// OnError, when set, is called for each connection whose TLS handshake
	// failed, in the session's goroutine. That goroutine is inside the
	// listener's WaitGroup, so OnError must not block, and must not
	// unregister its own listener: the unregister would wait for it.
	//
	// Neither Config nor OnError may be modified after the registration.
	OnError func(remote net.Addr, err error)
}

// PublishSink receives the publishers of one listen path.
//
// Offer and Busy may still be called after a non-last unregister of the
// sink's route has returned: a session that reserved the route before the
// unregister goes on to offer its conn, possibly to a sink that has since
// closed. A closed sink must therefore refuse offers. The sink must never
// call unregister while holding a lock that Offer or Busy takes, since
// unregister may wait for a session that is calling them.
type PublishSink interface {
	// Offer hands over a publisher whose publish was accepted. It returns
	// false when the sink is closed; the registry then closes conn. It must
	// not block for long: unregistering waits for it.
	Offer(conn *rtmp.ServerConn) bool
	// Busy reports whether the sink has a live publisher that sent within
	// the last 2 s, in which case a new publisher is rejected.
	Busy(now time.Time) bool
}

// PlayHandler serves the players of one app. A player is routed by its
// full play path, rtmp.NormalizePath(Request.App, Request.Stream), so clients
// that split rtmp://host/<app>/<name> as app and stream name (ffmpeg) and
// clients that send the whole path as the app with an empty stream name
// (MediaMTX) reach the same handler: the handler whose app is the path up to
// its last "/", with the last segment as the stream name (see
// RegisterPlay). No method, a PlayGate's included, is called after the
// handler's unregister has returned, and the handler must never call
// unregister while holding a lock that one of them needs, since unregister
// waits for them.
type PlayHandler interface {
	// Live reports whether name can be played now; false rejects the
	// player. It is part of the play decision and must not block for long:
	// the session waits for it, and so does unregistering.
	Live(name string) bool
	// Serve plays the stream name to conn, in the session's goroutine; name
	// is the one Live accepted. It must return once ctx ends or conn.Done
	// closes; the registry then closes conn. ctx ends when the handler is
	// unregistered.
	Serve(ctx context.Context, conn *rtmp.ServerConn, name string)
}

// PlayGate is an optional interface of a PlayHandler. When a handler has it,
// Admit is asked after Live and before the player caps (or the handler's
// own, when it is a PlayLimiter), and ServeGranted is called in place of
// Serve.
//
// The gate is play only. Its publish-side twin is the listener's
// PublishResolver (RegisterResolver).
type PlayGate interface {
	// Admit decides a play of name. query is the request's raw query
	// (rtmp.Request.Query: the queries of the app and of the play name,
	// joined with "&", app's first); it may hold a credential and must not
	// be logged. ua is the connect's flashVer (rtmp.Request.FlashVer), the
	// client's user agent, which is never logged either. remote is the
	// client's TCP address, and secure is true on an RTMPS listener. ok false rejects the player exactly as a stream
	// that is not Live, and moves none of the listener's counters. It is
	// called with no registry lock held and must not block for long: the
	// session waits for it, and so does unregistering.
	//
	// An admitted player can still be rejected by a player cap, or fail
	// before it plays; its grant is then dropped. A grant must therefore
	// hold no resource that needs releasing (a PlayLimiter's seat is freed).
	Admit(name, query, ua string, remote net.Addr, secure bool) (grant any, ok bool)
	// ServeGranted is Serve with the grant Admit returned for this player.
	// To end a player early (a kick, an expiry), the handler returns from
	// it; the registry then closes conn.
	ServeGranted(ctx context.Context, conn *rtmp.ServerConn, name string, grant any)
}

// PlayLimiter is a PlayGate that limits its players itself.
type PlayLimiter interface {
	PlayGate
	// TakeSeat is asked after Admit, with the grant it returned. ok false
	// rejects the player with NetStream.Play.Failed, counted as a play over
	// a cap. With ok, free is called once, when the player has ended or has
	// failed before it played, and before the handler's unregister returns;
	// a nil free takes no seat, and leaves the player to the player caps of
	// the listener's Policy.
	// Neither is called with a registry lock held, and neither may block.
	TakeSeat(grant any) (free func(), ok bool)
}

// PublishResolver is asked, from the publish decision (reserve), for a path no
// publish route has. It is the publish twin of PlayGate. path is the
// publish's full path (rtmp.NormalizePath of the request's app and stream
// name: "<app>/<stream>", a multi-segment app whole), and is a stream key:
// like query it must not be logged. query is the request's raw query (the
// queries of the app and of the stream name, joined with "&", app's first);
// it may hold a credential and must not be logged. remote is the client's
// TCP address; secure is true on an RTMPS listener. It returns a sink for
// this one publisher, or ok false, which rejects it as an unknown path. It
// is called with no registry lock held and must not block for long: the
// session waits for it, and so does unregistering.
//
// A sink it returns is asked Busy, then offered the conn, as a route's sink
// is; a busy sink rejects the publisher as a busy path. The publisher can
// still fail before the offer (the replies fail, the listener closes), and
// is then dropped with no call to the sink, so a sink must hold no resource
// that only an Offer releases. No method of the resolver or of a sink it
// returned is called by the registry after the resolver's unregister has
// returned.
type PublishResolver interface {
	Resolve(path, query string, remote net.Addr, secure bool) (sink PublishSink, ok bool)
}

// Policy bounds the sessions of one TCP listener. MaxPrePublish and
// MaxPrePublishPerIP bound the sessions that have neither published nor
// started to play (default 512 and 32: a wall of players, or an encoder with
// a push for each of its channels, connects them all at once). One more is
// refused: its connect is answered with _error NetConnection.Connect.Rejected,
// and the connection ends. A connection to an RTMPS listener is closed at
// once instead, before its TLS handshake, and so is every other while 64
// refused ones still wait for that answer, each for 3 s at most.
//
// MaxPlayersPerStream, MaxPlayers and MaxPlayersPerIP bound the players of
// one stream, of the listener and of one peer (default 256, 1024 and 64),
// but for a PlayLimiter's with a seat. A zero field takes its default. A
// per-IP bound counts an IPv6 peer by its /64.
type Policy struct {
	MaxPrePublish, MaxPrePublishPerIP                int
	MaxPlayersPerStream, MaxPlayers, MaxPlayersPerIP int
}

func (p Policy) withDefaults() Policy {
	for _, f := range []struct {
		v   *int
		def int
	}{
		{&p.MaxPrePublish, defaultMaxPrePublish},
		{&p.MaxPrePublishPerIP, defaultMaxPrePublishPerIP},
		{&p.MaxPlayersPerStream, defaultMaxPlayersPerStream},
		{&p.MaxPlayers, defaultMaxPlayers},
		{&p.MaxPlayersPerIP, defaultMaxPlayersPerIP},
	} {
		if *f.v <= 0 {
			*f.v = f.def
		}
	}
	return p
}

// acceptFunc is rtmp.Accept; tests replace it.
type acceptFunc func(ctx context.Context, c net.Conn, cfg rtmp.Config, decide func(rtmp.Request) error) (*rtmp.ServerConn, error)

// Registry shares one TCP listener per address between every publish route
// and play handler on it. The zero value is ready to use; ConnHook is set
// before the first register.
type Registry struct {
	// ConnHook, when set, is called with every connection a listener takes
	// a session for, before the handshake, in the session's goroutine. It
	// is the TCP connection, on an RTMPS listener too. Tests use it to
	// shrink socket buffers.
	ConnHook func(net.Conn)

	accept acceptFunc // nil means rtmp.Accept
	// listen binds a listener's socket; nil means net.ListenConfig's. Tests
	// replace it to hand over a socket that they bound.
	listen func(ctx context.Context, network, address string) (net.Listener, error)

	// mu guards listeners, seq and every listener's routes and plays. It is
	// never held while calling a sink or a handler, nor while taking a
	// listener's mu.
	mu        sync.Mutex
	listeners map[string]*listener
	seq       uint64 // the last listener id
}

// Default is the process-wide registry.
var Default = &Registry{}

// route is a registered publish path, or the ephemeral route of one resolved
// publisher, which is never in a listener's routes.
type route struct {
	sink     PublishSink
	reserved bool // a publisher passed decide and is not offered yet; registry mu

	// res is set on a resolved route: the resolver registration it holds
	// (res.wg) until release. stop stops closing the publisher's raw conn
	// when res ends, and reports whether it was not closed yet.
	res  *resolverRoute
	stop func() bool
}

// resolverRoute is a registered publish resolver.
type resolverRoute struct {
	res    PublishResolver
	ctx    context.Context // ends at unregister: closes the resolved publishers not offered yet
	cancel context.CancelFunc
	// wg counts the sessions that found the resolver in their decision,
	// from before Resolve until their release, after the offer; unregister
	// waits for it.
	wg sync.WaitGroup
}

// playRoute is a registered play handler.
type playRoute struct {
	h      PlayHandler
	ctx    context.Context // Serve's; ends at unregister
	cancel context.CancelFunc
	// wg counts the sessions that found the route in their decision, until
	// they end; unregister waits for it.
	wg sync.WaitGroup

	closed bool                          // unregistered; registry mu
	conns  map[*rtmp.ServerConn]struct{} // being served; registry mu
}

// playSlot is a player's admission: its route, the slots it holds in the
// player counts, and the grant of the route's PlayGate, if it has one.
type playSlot struct {
	rt             *playRoute
	path, name, ip string
	grant          any
	stop           func() bool // stops closing the raw conn when rt ends
	free           func()      // gives a PlayLimiter's seat back; nil without one
}

// listener is one TCP listener and its sessions.
type listener struct {
	reg *Registry
	key string
	ln  net.Listener
	// tls is set on an RTMPS listener: serve runs the TLS handshake of every
	// connection with it. tlsError is the listener's TLSOptions.OnError.
	tls      *tls.Config
	tlsError func(remote net.Addr, err error)
	cfg      rtmp.Config
	pol      Policy
	accept   acceptFunc
	now      func() time.Time
	ctx      context.Context // ends every session's Accept on shutdown
	cancel   context.CancelFunc
	wg       sync.WaitGroup // the accept loop and every session

	id       uint64                // its number in the registry, from 1
	routes   map[string]*route     // publish routes by path; registry mu
	plays    map[string]*playRoute // play handlers by app; registry mu
	resolver *resolverRoute        // the publish resolver, or nil; registry mu

	mu      sync.Mutex     // guards the counts below
	pending int            // sessions that have neither published nor started to play
	perIP   map[string]int // pending by peerKey: an IPv4 address or an IPv6 /64
	// refusing is the number of connections over a pre-publish cap that still
	// wait for their answer; they are not in pending.
	refusing int
	players  int
	streams  map[string]int // players by play path
	ipPlay   map[string]int // players by peerKey

	rejectedUnknown, rejectedBusy, rejectedFlood                   atomic.Uint64
	rejectedPlayUnknown, rejectedPlayPublishPath, rejectedPlayCaps atomic.Uint64
	tlsFailures                                                    atomic.Uint64
}

// RegisterPublish routes publishers of path on addr to sink. The first
// register on an address, publish or play, opens its TCP listener with cfg
// and pol; later ones share it and their cfg and pol are ignored. The
// returned unregister removes the route; the last one on the address closes
// the listener and waits for its sessions to end. It is idempotent.
// unregister must not be called while holding a lock that the sink's Offer
// or Busy takes (see PublishSink). On an address whose listener is RTMPS it
// returns ErrTLSListener.
func (r *Registry) RegisterPublish(addr, path string, sink PublishSink, cfg rtmp.Config, pol Policy) (unregister func(), err error) {
	return r.registerPublish(addr, path, sink, func(key string, add func(*listener) error) (*listener, error) {
		return r.attach(key, cfg, pol, nil, true, add)
	})
}

// RegisterPublishTLS routes publishers of path on the RTMPS listener that is
// already open on addr. It never opens one: without a listener it returns
// ErrNoTLSListener, and on a plain one ErrPlainListener. The route and its
// unregister are RegisterPublish's.
func (r *Registry) RegisterPublishTLS(addr, path string, sink PublishSink) (unregister func(), err error) {
	return r.registerPublish(addr, path, sink, func(key string, add func(*listener) error) (*listener, error) {
		return r.attach(key, rtmp.Config{}, Policy{}, &TLSOptions{}, false, add)
	})
}

// registerPublish adds the publish route of path to the listener that attach
// finds or opens for addr.
func (r *Registry) registerPublish(addr, path string, sink PublishSink,
	attach func(key string, add func(*listener) error) (*listener, error),
) (unregister func(), err error) {
	key, err := AddrKey(addr)
	if err != nil {
		return nil, err
	}
	path, _ = rtmp.NormalizePath(path, "")
	if app, stream, ok := strings.Cut(path, "/"); !ok || app == "" || stream == "" {
		return nil, fmt.Errorf("rtmpsrv: listen %s: path %q needs an app and a stream name", key, redact.RTMPKey(path))
	}
	l, err := attach(key, func(l *listener) error {
		if _, dup := l.routes[path]; dup {
			return fmt.Errorf("rtmpsrv: listen %s: path %s is already registered", key, redact.RTMPKey(path))
		}
		l.routes[path] = &route{sink: sink}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			r.detach(l, func() func() {
				delete(l.routes, path)
				return nil
			})
		})
	}, nil
}

// RegisterPlay hands the players of app on addr to h: a play of
// rtmp://host/<app>/<name> reaches h with the stream name <name>, whether
// the client sends app "<app>" and stream "<name>" or app "<app>/<name>" and
// an empty stream. The play path is routed whole: its last segment is the
// name and the rest the app, so a play whose remainder after app is empty or
// contains "/" is not h's and is rejected with the usual
// NetStream.Play.StreamNotFound. app is the only source of the play app. A
// play whose path is a registered publish path is rejected before h is
// asked, so a publish key is never playable. The listener is shared as with
// RegisterPublish. The returned unregister cancels the ctx of every Serve,
// closes the players, waits for every session that reached h, and closes
// the listener when it was the address's last registration. It is
// idempotent. On an address whose listener is RTMPS it returns
// ErrTLSListener.
func (r *Registry) RegisterPlay(addr, app string, h PlayHandler, cfg rtmp.Config, pol Policy) (unregister func(), err error) {
	return r.registerPlay(addr, app, h, cfg, pol, nil)
}

// RegisterPlayTLS is RegisterPlay on an RTMPS listener: the first
// registration on the address opens it and wraps every connection with
// opt.Config; later ones share it, and their opt is ignored as their cfg and
// pol are. The TLS handshake of a connection is bounded by
// cfg.HandshakeTimeout (rtmp.DefaultHandshakeTimeout when zero), and the RTMP
// handshake's own timeout starts after it. A handshake that fails is counted
// in Stats.TLSHandshakeFailures and reported to opt.OnError, unless the
// listener was closing. On an address whose listener is plain it returns
// ErrPlainListener.
func (r *Registry) RegisterPlayTLS(addr, app string, h PlayHandler, cfg rtmp.Config, pol Policy, opt TLSOptions) (unregister func(), err error) {
	if opt.Config == nil {
		return nil, fmt.Errorf("rtmpsrv: listen %s: an RTMPS listener needs a TLS config", addr)
	}
	return r.registerPlay(addr, app, h, cfg, pol, &opt)
}

// registerPlay adds the play handler of app to the listener on addr, which
// is RTMPS when opt is set and plain otherwise.
func (r *Registry) registerPlay(addr, app string, h PlayHandler, cfg rtmp.Config, pol Policy, opt *TLSOptions) (unregister func(), err error) {
	key, err := AddrKey(addr)
	if err != nil {
		return nil, err
	}
	app, _ = rtmp.NormalizePath(app, "")
	if app == "" {
		return nil, fmt.Errorf("rtmpsrv: listen %s: play needs an app", key)
	}
	var pr *playRoute
	l, err := r.attach(key, cfg, pol, opt, true, func(l *listener) error {
		if _, dup := l.plays[app]; dup {
			return fmt.Errorf("rtmpsrv: listen %s: play app %q is already registered", key, app)
		}
		ctx, cancel := context.WithCancel(l.ctx)
		pr = &playRoute{h: h, ctx: ctx, cancel: cancel, conns: map[*rtmp.ServerConn]struct{}{}}
		l.plays[app] = pr
		return nil
	})
	if err != nil {
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			r.detach(l, func() func() {
				delete(l.plays, app)
				pr.closed = true
				conns := make([]*rtmp.ServerConn, 0, len(pr.conns))
				for c := range pr.conns {
					conns = append(conns, c)
				}
				return func() {
					pr.cancel()
					// Each on its own: closing a TLS player that stopped
					// reading takes 100 ms (rtmp.ServerConn.Close).
					var closing sync.WaitGroup
					for _, c := range conns {
						closing.Go(func() { _ = c.Close() })
					}
					closing.Wait()
					pr.wg.Wait()
				}
			})
		})
	}, nil
}

// RegisterResolver sets res as the publish resolver of the listener already
// open on addr, plain or RTMPS: a publish whose path no publish route has is
// handed to res (see PublishResolver), and a route registered on the path
// later wins over it. It never opens a listener: without one it returns
// ErrNoListener, and on a listener that already has a resolver
// ErrResolverSet. The resolver keeps the listener open as a route does. The
// returned unregister removes it, closes the raw conns of the publishers it
// resolved that are not offered yet, waits for every Resolve, Busy and Offer
// in flight, and closes the listener when it was the address's last
// registration. It is idempotent, and must not be called while holding a
// lock that Resolve or a resolved sink's Offer or Busy takes.
func (r *Registry) RegisterResolver(addr string, res PublishResolver) (unregister func(), err error) {
	key, err := AddrKey(addr)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	l := r.listeners[key]
	switch {
	case l == nil:
		r.mu.Unlock()
		return nil, fmt.Errorf("rtmpsrv: resolver %s: %w", key, ErrNoListener)
	case l.resolver != nil:
		r.mu.Unlock()
		return nil, fmt.Errorf("rtmpsrv: resolver %s: %w", key, ErrResolverSet)
	}
	ctx, cancel := context.WithCancel(l.ctx)
	rr := &resolverRoute{res: res, ctx: ctx, cancel: cancel}
	l.resolver = rr
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.detach(l, func() func() {
				l.resolver = nil
				return func() {
					rr.cancel()
					rr.wg.Wait()
				}
			})
		})
	}, nil
}

// attach runs add on the listener for key, which must be RTMPS when opt is
// set and plain when it is nil. When there is none and open is set, it opens
// one of that kind with cfg, pol and opt; without open it refuses. A listener
// opened for an add that fails is closed again, and a refused call opens and
// changes nothing.
func (r *Registry) attach(key string, cfg rtmp.Config, pol Policy, opt *TLSOptions, open bool, add func(*listener) error) (*listener, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if l := r.listeners[key]; l != nil {
		switch {
		case opt != nil && l.tls == nil:
			return nil, fmt.Errorf("rtmpsrv: listen %s: %w", key, ErrPlainListener)
		case opt == nil && l.tls != nil:
			return nil, fmt.Errorf("rtmpsrv: listen %s: %w", key, ErrTLSListener)
		}
		if err := add(l); err != nil {
			return nil, err
		}
		return l, nil
	}
	if !open {
		return nil, fmt.Errorf("rtmpsrv: listen %s: %w", key, ErrNoTLSListener)
	}
	l, err := r.bind(key, cfg, pol, opt)
	if err != nil {
		return nil, err
	}
	if err := add(l); err != nil {
		l.cancel()
		_ = l.ln.Close()
		return nil, err
	}
	if r.listeners == nil {
		r.listeners = map[string]*listener{}
	}
	r.listeners[key] = l
	l.wg.Add(1)
	go l.acceptLoop()
	return l, nil
}

// bind opens the TCP listener for key, an RTMPS one when opt is set; attach
// starts its accept loop. r.mu is held.
func (r *Registry) bind(key string, cfg rtmp.Config, pol Policy, opt *TLSOptions) (*listener, error) {
	listen := r.listen
	if listen == nil {
		listen = new(net.ListenConfig).Listen
	}
	ln, err := listen(context.Background(), "tcp", key)
	if err != nil {
		return nil, fmt.Errorf("rtmpsrv: listen %s: %w", key, err)
	}
	accept := r.accept
	if accept == nil {
		accept = rtmp.Accept
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.seq++
	l := &listener{
		reg: r, key: key, id: r.seq, ln: ln, cfg: cfg, pol: pol.withDefaults(), accept: accept, now: now,
		ctx: ctx, cancel: cancel, routes: map[string]*route{}, plays: map[string]*playRoute{},
		perIP: map[string]int{}, streams: map[string]int{}, ipPlay: map[string]int{},
	}
	if opt != nil {
		l.tls, l.tlsError = opt.Config, opt.OnError
	}
	return l, nil
}

// detach runs remove under r.mu, then the function it returns, if any,
// outside it. The last registration removes l and closes its TCP listener
// under r.mu, so a register racing it binds the port afresh, then waits
// outside the lock for the accept loop and every session.
func (r *Registry) detach(l *listener, remove func() (after func())) {
	r.mu.Lock()
	after := remove()
	last := len(l.routes) == 0 && len(l.plays) == 0 && l.resolver == nil
	if last {
		delete(r.listeners, l.key)
		_ = l.ln.Close()
	}
	r.mu.Unlock()
	if after != nil {
		after()
	}
	if last {
		l.cancel()
		l.wg.Wait()
	}
}

// lookup returns the listener on addr, or nil.
func (r *Registry) lookup(addr string) *listener {
	key, err := AddrKey(addr)
	if err != nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.listeners[key]
}

// Stats describes the listener on one address.
type Stats struct {
	// ID is the listener's number in its registry, from 1, so a test can
	// tell a listener from its successor; 0 when nothing listens.
	ID uint64
	// Routes is the number of publish paths registered, Apps the number of
	// play handlers.
	Routes, Apps int
	// PrePublish is the number of sessions that have neither published nor
	// started to play.
	PrePublish int
	// RejectedUnknown counts publishes to an unknown path, RejectedBusy
	// publishes to a path whose publisher is live, and RejectedFlood
	// connections over the pre-publish caps, answered or not.
	RejectedUnknown, RejectedBusy, RejectedFlood uint64
	// RejectedPlayUnknown counts plays of an app no handler serves or of a
	// stream that is not live, RejectedPlayPublishPath plays of a publish
	// path, and RejectedPlayCaps plays over a player cap. A play a PlayGate
	// refuses is counted by the gate's owner, not here.
	RejectedPlayUnknown, RejectedPlayPublishPath, RejectedPlayCaps uint64
	// Players is the number of players admitted and not ended;
	// StreamPlayers counts them by play path (<app>/<name>).
	Players       int
	StreamPlayers map[string]int
	// TLSHandshakeFailures counts the connections of an RTMPS listener whose
	// TLS handshake failed, those that the closing listener cut short left
	// out. It is read with Stats(addr), like every other counter of the
	// listener, and Counters leaves it out.
	TLSHandshakeFailures uint64
}

// Counters returns the rejection counters by their stats names. It has no
// TLSHandshakeFailures: an RTMP listen input reports every key of it.
func (s Stats) Counters() map[string]uint64 {
	return map[string]uint64{
		"rejected_unknown":           s.RejectedUnknown,
		"rejected_busy":              s.RejectedBusy,
		"rejected_flood":             s.RejectedFlood,
		"rejected_play_unknown":      s.RejectedPlayUnknown,
		"rejected_play_publish_path": s.RejectedPlayPublishPath,
		"rejected_play_caps":         s.RejectedPlayCaps,
	}
}

// Stats returns the stats of the listener on addr; the zero Stats when
// nothing listens there.
func (r *Registry) Stats(addr string) Stats {
	l := r.lookup(addr)
	if l == nil {
		return Stats{}
	}
	r.mu.Lock()
	st := Stats{ID: l.id, Routes: len(l.routes), Apps: len(l.plays)}
	r.mu.Unlock()
	l.mu.Lock()
	st.PrePublish = l.pending
	st.Players = l.players
	st.StreamPlayers = maps.Clone(l.streams)
	l.mu.Unlock()
	st.RejectedUnknown = l.rejectedUnknown.Load()
	st.RejectedBusy = l.rejectedBusy.Load()
	st.RejectedFlood = l.rejectedFlood.Load()
	st.RejectedPlayUnknown = l.rejectedPlayUnknown.Load()
	st.RejectedPlayPublishPath = l.rejectedPlayPublishPath.Load()
	st.RejectedPlayCaps = l.rejectedPlayCaps.Load()
	st.TLSHandshakeFailures = l.tlsFailures.Load()
	return st
}

// AddrKey normalises a listen address to one key per bind: the port is
// written as a number (1..65535); an empty host and every unspecified IP
// address (0.0.0.0, [::], their other spellings) become ":port"; any other
// IP address is written canonically, IPv4-mapped IPv6 as IPv4; a host name
// is kept.
func AddrKey(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("rtmpsrv: listen address %q: %w", addr, err)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("rtmpsrv: listen address %q: bad port", addr)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.Unmap().String()
		if ip.Unmap().IsUnspecified() {
			host = ""
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(n)), nil
}

// acceptLoop accepts TCP connections until the listener closes. One over a
// pre-publish cap is refused: a client told nothing takes the closed
// connection for a broken server, so its goroutine answers its connect first.
func (l *listener) acceptLoop() {
	defer l.wg.Done()
	var backoff time.Duration
	for {
		c, err := l.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			backoff = min(max(2*backoff, 5*time.Millisecond), maxAcceptBackoff)
			t := time.NewTimer(backoff)
			select {
			case <-t.C:
			case <-l.ctx.Done():
				t.Stop()
				return
			}
			continue
		}
		backoff = 0
		ip := peerKey(c.RemoteAddr())
		l.mu.Lock()
		if l.pending >= l.pol.MaxPrePublish || l.perIP[ip] >= l.pol.MaxPrePublishPerIP {
			answer := l.tls == nil && l.refusing < maxRefusing
			if answer {
				l.refusing++
			}
			l.mu.Unlock()
			l.rejectedFlood.Add(1)
			if answer {
				l.wg.Go(func() { l.refuse(c) })
			} else {
				_ = c.Close()
			}
			continue
		}
		l.pending++
		l.perIP[ip]++
		l.mu.Unlock()
		l.wg.Add(1) // the loop's own count keeps wg above zero here
		go l.serve(c, ip)
	}
}

// refuse tells the client on c, a connection over a pre-publish cap, that
// there are too many, and closes c. A client that sends no connect in time,
// or something that cannot be read, is closed without the answer.
func (l *listener) refuse(c net.Conn) {
	ctx, cancel := context.WithTimeout(l.ctx, refuseWait)
	defer cancel()
	cfg := l.cfg
	cfg.MaxPrePublishMessage, cfg.MaxPrePublishPending = refuseMessage, refuseMessage
	_ = rtmp.Refuse(ctx, c, cfg, refusedText)
	l.mu.Lock()
	l.refusing--
	l.mu.Unlock()
}

// peerKey is the key the per-IP pre-publish count uses for a remote address:
// an IPv4 address as is (an IPv4-mapped IPv6 address unmapped), and an IPv6
// address by its /64, which one host normally owns. An address that is not
// an IP falls back to its host part, or its whole string.
func peerKey(a net.Addr) string {
	var ip netip.Addr
	if t, ok := a.(*net.TCPAddr); ok {
		ip, _ = netip.AddrFromSlice(t.IP)
	} else if host, _, err := net.SplitHostPort(a.String()); err == nil {
		ip, _ = netip.ParseAddr(host)
		if !ip.IsValid() {
			return host
		}
	}
	if !ip.IsValid() {
		return a.String()
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip.String()
	}
	return netip.PrefixFrom(ip, 64).Masked().String()
}

// serve runs the command exchange on c, then offers a publisher to the
// sink of its path or plays a player through the handler of its app. On an
// RTMPS listener the TLS handshake comes first, and the session runs on the
// *tls.Conn itself, never a wrapper of it: rtmp.Accept's close rule knows no
// other TLS connection. c stays the TCP connection, whose close never waits:
// it is what the hook and admit are given.
func (l *listener) serve(c net.Conn, ip string) {
	defer l.wg.Done()
	if hook := l.reg.ConnHook; hook != nil {
		hook(c)
	}
	conn := c
	if l.tls != nil {
		tc, err := l.handshake(c)
		if err != nil {
			l.leave(ip)
			_ = c.Close()
			if l.ctx.Err() != nil {
				return // cut short by the closing listener: no failure
			}
			l.tlsFailures.Add(1)
			if l.tlsError != nil {
				l.tlsError(c.RemoteAddr(), fmt.Errorf("rtmpsrv: tls handshake: %w", err))
			}
			return
		}
		conn = tc
	}
	var (
		rt   *route
		slot *playSlot
	)
	sc, err := l.accept(l.ctx, conn, l.cfg, func(req rtmp.Request) error {
		var err error
		if req.Play {
			slot, err = l.admit(c, req, ip)
		} else {
			rt, err = l.reserve(c, req)
		}
		return err
	})
	l.leave(ip)
	if err != nil {
		// decide may have accepted, then the replies or ctx failed.
		if rt != nil {
			l.release(rt)
		}
		if slot != nil {
			l.endPlay(slot)
		}
		return
	}
	if slot != nil {
		l.play(slot, sc)
		return
	}
	if l.ctx.Err() != nil || !rt.offerable() || !rt.sink.Offer(sc) {
		_ = sc.Close()
	}
	l.release(rt)
}

// handshake runs the server's TLS handshake on c, within the RTMP
// handshake's timeout and the listener's life. On an error the caller closes
// c: nothing was agreed, so there is no close_notify to send.
func (l *listener) handshake(c net.Conn) (*tls.Conn, error) {
	timeout := l.cfg.HandshakeTimeout
	if timeout <= 0 {
		timeout = rtmp.DefaultHandshakeTimeout
	}
	ctx, cancel := context.WithTimeout(l.ctx, timeout)
	defer cancel()
	tc := tls.Server(c, l.tls)
	if err := tc.HandshakeContext(ctx); err != nil {
		return nil, err
	}
	return tc, nil
}

// playTarget splits a normalised play path into the app that owns it and
// the stream name: the name is the last segment and the app everything
// before it, so a registered app owns the path only when the remainder
// after it is one non-empty segment. ok is false for a path of one segment.
func playTarget(path string) (app, name string, ok bool) {
	i := strings.LastIndexByte(path, '/')
	if i <= 0 || i == len(path)-1 {
		return "", "", false
	}
	return path[:i], path[i+1:], true
}

// admit is the play decision, on the full play path (rtmp.NormalizePath of
// the request's app and stream, whichever of the two carries the stream
// name). It rejects, all with the same error, a play of a publish path
// (before anything else, so the key reaches no handler), of a path that no
// registered app owns with a one-segment remainder (no handler, an empty
// name, or a name containing "/"), of a stream that is not Live, one the
// handler's PlayGate refuses (counted nowhere here), and one over a player
// cap; one a PlayLimiter refuses is rejected as errTooManyPlayers. An
// admitted player holds its route (the route's wg), its player slots and
// its seat until endPlay, and its raw conn is closed if the route is
// unregistered meanwhile: c is the TCP connection, on an RTMPS listener
// too, so that this close never waits on the peer.
func (l *listener) admit(c net.Conn, req rtmp.Request, ip string) (*playSlot, error) {
	path, query := rtmp.NormalizePath(req.App, req.Stream)
	app, name, target := playTarget(path)
	l.reg.mu.Lock()
	if _, ok := l.routes[path]; ok {
		l.reg.mu.Unlock()
		l.rejectedPlayPublishPath.Add(1)
		return nil, errStreamNotAvailable
	}
	rt := l.plays[app]
	if !target || rt == nil {
		l.reg.mu.Unlock()
		l.rejectedPlayUnknown.Add(1)
		return nil, errStreamNotAvailable
	}
	rt.wg.Add(1) // before unregister's Wait: it marks rt closed under this lock
	l.reg.mu.Unlock()
	stop := context.AfterFunc(rt.ctx, func() { _ = c.Close() })
	if !rt.h.Live(name) { // outside the lock: the handler takes its own
		stop()
		rt.wg.Done()
		l.rejectedPlayUnknown.Add(1)
		return nil, errStreamNotAvailable
	}
	var grant any
	if g, ok := rt.h.(PlayGate); ok { // outside the lock, as Live
		// rtmp.Accept has already moved the queries into req.Query; a
		// request built otherwise may still carry them in App and Stream.
		var admitted bool
		grant, admitted = g.Admit(name, joinQuery(req.Query, query), req.FlashVer, c.RemoteAddr(), l.tls != nil)
		if !admitted {
			stop()
			rt.wg.Done()
			return nil, errStreamNotAvailable // R-SE9: no counter of ours
		}
	}
	var free func()
	if pl, ok := rt.h.(PlayLimiter); ok { // outside the lock, as Live
		var taken bool
		if free, taken = pl.TakeSeat(grant); !taken {
			stop()
			rt.wg.Done()
			l.rejectedPlayCaps.Add(1)
			return nil, errTooManyPlayers
		}
	}
	l.mu.Lock()
	if free == nil && (l.players >= l.pol.MaxPlayers || l.streams[path] >= l.pol.MaxPlayersPerStream ||
		l.ipPlay[ip] >= l.pol.MaxPlayersPerIP) {
		l.mu.Unlock()
		stop()
		rt.wg.Done()
		l.rejectedPlayCaps.Add(1)
		return nil, errStreamNotAvailable
	}
	l.players++
	l.streams[path]++
	l.ipPlay[ip]++
	l.mu.Unlock()
	return &playSlot{rt: rt, path: path, name: name, ip: ip, grant: grant, stop: stop, free: free}, nil
}

// joinQuery joins the non-empty raw queries a and b with "&".
func joinQuery(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "&" + b
}

// play serves an admitted player until Serve (ServeGranted, with the slot's
// grant, for a PlayGate) returns, unless its route was unregistered
// meanwhile, then closes it and frees its slots.
func (l *listener) play(s *playSlot, sc *rtmp.ServerConn) {
	defer l.endPlay(s)
	rt := s.rt
	s.stop() // the route's unregister now closes sc instead
	l.reg.mu.Lock()
	if rt.closed {
		l.reg.mu.Unlock()
		_ = sc.Close()
		return
	}
	rt.conns[sc] = struct{}{}
	l.reg.mu.Unlock()
	if g, ok := rt.h.(PlayGate); ok {
		g.ServeGranted(rt.ctx, sc, s.name, s.grant)
	} else {
		rt.h.Serve(rt.ctx, sc, s.name)
	}
	_ = sc.Close()
	l.reg.mu.Lock()
	delete(rt.conns, sc)
	l.reg.mu.Unlock()
}

// endPlay frees the player slots of s and releases its route.
func (l *listener) endPlay(s *playSlot) {
	s.stop()
	l.mu.Lock()
	l.players--
	if l.streams[s.path]--; l.streams[s.path] <= 0 {
		delete(l.streams, s.path)
	}
	if l.ipPlay[s.ip]--; l.ipPlay[s.ip] <= 0 {
		delete(l.ipPlay, s.ip)
	}
	l.mu.Unlock()
	if s.free != nil {
		s.free()
	}
	s.rt.wg.Done()
}

// leave frees the pre-publish slot of a session from ip.
func (l *listener) leave(ip string) {
	l.mu.Lock()
	l.pending--
	if l.perIP[ip]--; l.perIP[ip] <= 0 {
		delete(l.perIP, ip)
	}
	l.mu.Unlock()
}

// reserve is the publish decision: it finds the route of req and reserves
// it, or rejects an empty app or stream, an unknown path and a busy one with
// the same error. The route stays reserved until release, so two publishers
// cannot both pass before either is offered. A path no route has goes to
// the listener's resolver, if it has one (resolve). c is the TCP connection,
// on an RTMPS listener too.
func (l *listener) reserve(c net.Conn, req rtmp.Request) (*route, error) {
	path, query := rtmp.NormalizePath(req.App, req.Stream)
	app, _ := rtmp.NormalizePath(req.App, "")
	stream, _ := rtmp.NormalizePath(req.Stream, "")
	if app == "" || stream == "" {
		l.rejectedUnknown.Add(1)
		return nil, errStreamNotAvailable
	}
	l.reg.mu.Lock()
	rt := l.routes[path]
	switch {
	case rt == nil && l.resolver != nil:
		rr := l.resolver
		rr.wg.Add(1) // before unregister's Wait: it removes rr under this lock
		l.reg.mu.Unlock()
		// rtmp.Accept has already moved the queries into req.Query; a
		// request built otherwise may still carry them in App and Stream.
		return l.resolve(rr, c, path, joinQuery(req.Query, query))
	case rt == nil:
		l.reg.mu.Unlock()
		l.rejectedUnknown.Add(1)
		return nil, errStreamNotAvailable
	case rt.reserved:
		l.reg.mu.Unlock()
		l.rejectedBusy.Add(1)
		return nil, errStreamNotAvailable
	}
	rt.reserved = true
	l.reg.mu.Unlock()
	if rt.sink.Busy(l.now()) { // outside the lock: the sink takes its own
		l.release(rt)
		l.rejectedBusy.Add(1)
		return nil, errStreamNotAvailable
	}
	return rt, nil
}

// resolve asks the resolver rr, which the session holds (rr.wg), for the
// sink of path, then whether that sink is busy, outside every lock. A
// refusal, and a sink returned after rr's unregister began, is an unknown
// path, and a busy sink a busy one; each releases rr. An accepted publisher
// gets an ephemeral route that holds rr until release, and its raw conn c is
// closed if rr is unregistered before the offer. The ephemeral route
// reserves nothing: two publishers of one resolved path can both pass here,
// and the resolver or its sink tells them apart.
func (l *listener) resolve(rr *resolverRoute, c net.Conn, path, query string) (*route, error) {
	sink, ok := rr.res.Resolve(path, query, c.RemoteAddr(), l.tls != nil)
	if !ok || sink == nil || rr.ctx.Err() != nil { // refused, or rr unregistered meanwhile
		rr.wg.Done()
		l.rejectedUnknown.Add(1)
		return nil, errStreamNotAvailable
	}
	if sink.Busy(l.now()) {
		rr.wg.Done()
		l.rejectedBusy.Add(1)
		return nil, errStreamNotAvailable
	}
	stop := context.AfterFunc(rr.ctx, func() { _ = c.Close() })
	return &route{sink: sink, reserved: true, res: rr, stop: stop}, nil
}

// offerable reports whether rt's publisher may be offered: always for a
// registered route; for a resolved one, when its resolver was not
// unregistered meanwhile. From then on the unregister no longer closes the
// raw conn, and waits for the offer instead.
func (rt *route) offerable() bool {
	return rt.res == nil || rt.stop()
}

// release ends the reservation of rt; a resolved route releases its
// resolver instead.
func (l *listener) release(rt *route) {
	if rt.res != nil {
		rt.stop()
		rt.res.wg.Done()
		return
	}
	l.reg.mu.Lock()
	rt.reserved = false
	l.reg.mu.Unlock()
}
