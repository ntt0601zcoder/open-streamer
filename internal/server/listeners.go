package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/ntt0601zcoder/open-streamer/internal/config"
	"github.com/ntt0601zcoder/open-streamer/internal/output/rtspplay"
	"github.com/ntt0601zcoder/open-streamer/internal/output/srtout"
	"github.com/ntt0601zcoder/open-streamer/internal/rtmpsrv"
	"github.com/ntt0601zcoder/open-streamer/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
)

// kind names one unit of the media listeners (the package comment lists
// them with their keys).
type kind int

// The units, in the order they are started, stopped and reported.
const (
	kindHTTP kind = iota
	kindHTTPS
	kindRTMP
	kindRTMPS
	kindRTSP
	kindSRT
	numKinds
)

// String is the unit's name in a log line.
func (k kind) String() string {
	switch k {
	case kindHTTP:
		return "http"
	case kindHTTPS:
		return "https"
	case kindRTMP:
		return "rtmp"
	case kindRTMPS:
		return "rtmps"
	case kindRTSP:
		return "rtsp"
	case kindSRT:
		return "srt"
	case numKinds:
	}
	return "listener"
}

// sessionsOf selects the sessions of a unit of the kind: an HTTP
// listener's are its HTTP-TS responses (an HLS or DASH session belongs to
// no connection), plain or TLS; an RTMP listener's its players and
// publishers, plain or TLS; the RTSP server's and the SRT server's all of
// their output.
func (k kind) sessionsOf() sessions.Listener {
	switch k {
	case kindHTTP:
		return sessions.Listener{Output: sessions.HTTPTS}
	case kindHTTPS:
		return sessions.Listener{Output: sessions.HTTPTS, TLS: true}
	case kindRTMP:
		return sessions.Listener{Output: sessions.RTMP}
	case kindRTMPS:
		return sessions.Listener{Output: sessions.RTMP, TLS: true}
	case kindRTSP:
		return sessions.Listener{Output: sessions.RTSP, Both: true}
	case kindSRT:
		return sessions.Listener{Output: sessions.SRT, Both: true}
	case numKinds:
	}
	return sessions.Listener{}
}

// The keys of the server section that an apply puts in force without a
// restart: the log level and the keys of the media listeners. Those of
// liveTLSKeys are live only in a process that started with server.tls.
var (
	liveKeys = []string{
		"server.http.listen",
		"server.log.level",
		"server.rtmp.app", "server.rtmp.listen",
		"server.rtsp.app", "server.rtsp.listen", "server.rtsp.udp",
		"server.srt.app", "server.srt.latency_ms", "server.srt.listen",
	}
	liveTLSKeys = []string{
		"server.http.tls_listen",
		"server.rtmp.tls_listen",
		"server.rtsp.srtp", "server.rtsp.tls_listen",
	}
)

// LiveKeys returns the keys of the server section that are applied without
// a restart, sorted: always those of the first list, and those of the
// second only in a process that started with server.tls (without a
// certificate there is nothing to serve a TLS listener with). Every other
// key of the section is read at start only. The config reference is held
// to both lists (TestConfigRestartKeys in docs).
func LiveKeys() (always, withTLS []string) {
	return slices.Clone(liveKeys), slices.Clone(liveTLSKeys)
}

// inForce returns the server section an apply of want puts in force over
// cur, the one in force: cur with the live keys of want, both resolved. The
// TLS listeners and rtsp.srtp follow want only when tls is set, the
// process having a certificate.
func inForce(cur, want config.Server, tls bool) config.Server {
	out := cur
	out.Log.Level = want.Log.Level
	out.HTTP.Listen = want.HTTP.Listen
	out.RTMP.Listen, out.RTMP.App = want.RTMP.Listen, want.RTMP.App
	out.RTSP.Listen, out.RTSP.App, out.RTSP.UDP = want.RTSP.Listen, want.RTSP.App, want.RTSP.UDP
	out.SRT = want.SRT
	if tls {
		out.HTTP.TLSListen, out.RTMP.TLSListen = want.HTTP.TLSListen, want.RTMP.TLSListen
		out.RTSP.TLSListen, out.RTSP.SRTP = want.RTSP.TLSListen, want.RTSP.SRTP
	}
	return out
}

// The keys each kind of unit is started from: two units of a kind with
// equal keys are the same listener, and a unit is replaced when its keys
// change. Each is comparable.
type (
	httpCfg struct {
		listen string
		tls    bool
	}
	rtmpCfg struct {
		listen, app string
		tls         bool
	}
	rtspCfg struct {
		listen, tlsListen, app string
		udp, srtp              bool
	}
	srtCfg struct {
		listen, app string
		latencyMS   int
	}
)

// cfgOf returns the keys of the unit of kind k in the resolved section
// sec, and whether the section turns the unit on.
func cfgOf(k kind, sec config.Server) (cfg any, on bool) {
	switch k {
	case kindHTTP:
		return httpCfg{listen: sec.HTTP.Listen}, sec.HTTP.Listen != ""
	case kindHTTPS:
		return httpCfg{listen: sec.HTTP.TLSListen, tls: true}, sec.HTTP.TLSListen != ""
	case kindRTMP:
		return rtmpCfg{listen: sec.RTMP.Listen, app: sec.RTMP.App}, sec.RTMP.Listen != ""
	case kindRTMPS:
		return rtmpCfg{listen: sec.RTMP.TLSListen, app: sec.RTMP.App, tls: true}, sec.RTMP.TLSListen != ""
	case kindRTSP:
		c := rtspCfg{listen: sec.RTSP.Listen, tlsListen: sec.RTSP.TLSListen, app: sec.RTSP.App, udp: sec.RTSP.UDP, srtp: sec.RTSP.SRTP}
		return c, c.listen != "" || c.tlsListen != ""
	case kindSRT:
		return srtCfg{listen: sec.SRT.Listen, app: sec.SRT.App, latencyMS: sec.SRT.LatencyMS}, sec.SRT.Listen != ""
	case numKinds:
	}
	return nil, false
}

// sock is one address a unit binds: the config key that asks for it, the
// address as the key writes it ("" when the unit leaves it off), and its
// family.
type sock struct {
	key, addr string
	udp       bool
}

// socksOf returns the addresses a unit with the keys cfg binds, in the
// order of its addrs.
func socksOf(cfg any) []sock {
	switch c := cfg.(type) {
	case httpCfg:
		if c.tls {
			return []sock{{key: "server.http.tls_listen", addr: c.listen}}
		}
		return []sock{{key: "server.http.listen", addr: c.listen}}
	case rtmpCfg:
		if c.tls {
			return []sock{{key: "server.rtmp.tls_listen", addr: c.listen}}
		}
		return []sock{{key: "server.rtmp.listen", addr: c.listen}}
	case rtspCfg:
		return []sock{{key: "server.rtsp.listen", addr: c.listen}, {key: "server.rtsp.tls_listen", addr: c.tlsListen}}
	case srtCfg:
		return []sock{{key: "server.srt.listen", addr: c.listen, udp: true}}
	}
	return nil
}

// unit is one media listener in force: what it was started from, where it
// is bound, and how it is let go and stopped.
type unit interface {
	// cfg is the keys it was started from.
	cfg() any
	// addrs are the addresses it is bound on, one per sock of its keys, in
	// their order; "" for one it leaves off.
	addrs() []string
	// release lets it accept; before, it is bound and accepts nothing. It
	// is idempotent, and nothing for a unit that serves from its start.
	release()
	// stop closes it, ends what it serves and waits for its goroutines. It
	// is idempotent, and must never be called under the manager's edit
	// lock (the package comment says why).
	stop()
}

// listenError is a listener that could not be opened: the key that asks
// for it, the address as the config writes it ("" when the key holds
// none), and the cause. Its text names the key first, as every error of
// the config does, and of the cause only what the system said: the
// address is the operator's own, and no path is in it.
type listenError struct {
	key, addr string
	err       error
}

func (e *listenError) Error() string {
	if e.addr == "" {
		return e.key + ": " + e.err.Error()
	}
	cause := e.err.Error()
	var op *net.OpError
	if errors.As(e.err, &op) && op.Err != nil {
		cause = op.Err.Error()
	}
	return e.key + ": " + spec.Quote(e.addr) + " cannot be bound: " + cause
}

func (e *listenError) Unwrap() error { return e.err }

// listenErr returns err as the failure of sock sk.
func listenErr(sk sock, err error) *listenError {
	return &listenError{key: sk.key, addr: sk.addr, err: err}
}

// listeners is the media listeners in force and the server section they
// were started from: one immutable value, replaced whole by an apply.
type listeners struct {
	// sec is the resolved server section in force: the one the process
	// started with, the live keys as the last apply left them (inForce).
	sec   config.Server
	units [numKinds]unit
	// api and apiTLS are the API listeners' addresses, bound once.
	api, apiTLS string
}

// addr returns the i-th address of the unit of kind k; "" when it is off.
func (l *listeners) addr(k kind, i int) string {
	if u := l.units[k]; u != nil {
		if a := u.addrs(); i < len(a) {
			return a[i]
		}
	}
	return ""
}

// addrs returns the addresses of every listener, as bound.
func (l *listeners) addrs() Addrs {
	return Addrs{
		HTTP: l.addr(kindHTTP, 0), HTTPS: l.addr(kindHTTPS, 0),
		API: l.api, APITLS: l.apiTLS,
		RTMP: l.addr(kindRTMP, 0), RTMPS: l.addr(kindRTMPS, 0),
		RTSP: l.addr(kindRTSP, 0), RTSPS: l.addr(kindRTSP, 1),
		SRT: l.addr(kindSRT, 0),
	}
}

// https, rtsp and srt return the unit of their kind, nil when it is off.
func (l *listeners) https() *httpUnit {
	u, _ := l.units[kindHTTPS].(*httpUnit)
	return u
}

func (l *listeners) rtsp() *rtspUnit {
	u, _ := l.units[kindRTSP].(*rtspUnit)
	return u
}

func (l *listeners) srt() *srtUnit {
	u, _ := l.units[kindSRT].(*srtUnit)
	return u
}

// forManager returns what the stream manager judges the streams against:
// the play addresses, the RTMP play app while either RTMP listener is on,
// and one claim per bound address. a are the addresses to say, which for a
// unit that is not bound yet are its keys' own.
func forManager(a Addrs, sec config.Server) (*stream.Listeners, error) {
	lis := &stream.Listeners{
		RTMPPlay: a.RTMP, RTMPSPlay: a.RTMPS,
		RTSPPlay: a.RTSP, RTSPSPlay: a.RTSPS, SRTPlay: a.SRT,
	}
	// The play app is both RTMP listeners': with only the RTMPS one on, an
	// rtmps listen input must still stay out of it.
	if a.RTMP != "" || a.RTMPS != "" {
		lis.RTMPApp = sec.RTMP.App
	}
	for _, c := range []struct {
		addr  string
		claim stream.Claim
	}{
		{a.HTTP, stream.Claim{}},
		{a.HTTPS, stream.Claim{}},
		{a.API, stream.Claim{}},
		{a.APITLS, stream.Claim{}},
		// An RTMP claim without a path: the listen inputs of its kind on
		// this address share the listener.
		{a.RTMP, stream.Claim{RTMP: true}},
		{a.RTMPS, stream.Claim{RTMP: true, TLS: true}},
		{a.RTSP, stream.Claim{}},
		{a.RTSPS, stream.Claim{}},
		{a.SRT, stream.Claim{UDP: true}},
	} {
		if c.addr == "" {
			continue
		}
		host, port, err := hostPort(c.addr)
		if err != nil {
			return nil, fmt.Errorf("server: listen: %w", err)
		}
		c.claim.Host, c.claim.Port, c.claim.Owner = host, port, "server"
		lis.Reserved = append(lis.Reserved, c.claim)
	}
	return lis, nil
}

// portsOverlap reports whether a bind of want, an address as a key writes it,
// is refused while held, a bound address of the same family, stays bound:
// the same port, not 0, on the same host or with a wildcard on either
// side.
func portsOverlap(want, held string) bool {
	wh, wp, err := hostPort(want)
	if err != nil || wp == 0 {
		return false
	}
	hh, hp, err := hostPort(held)
	if err != nil || hp != wp {
		return false
	}
	return wh == hh || wh == "" || hh == ""
}

// change is one apply's change of the media listeners: prepare starts it,
// and exactly one of commit and rollback ends it. Every method runs under
// cfg.
type change struct {
	s    *Server
	old  *listeners
	next *listeners // old's units where they stay, the new ones where they are started
	// started are the new units, by kind; nil where the kind stays or goes.
	started [numKinds]unit
	// leaving marks the kinds whose old unit next does not hold.
	leaving [numKinds]bool
	// deferred are the kinds whose new unit cannot be bound beside the old
	// ones, because a leaving unit holds its port; displace starts them.
	deferred []kind
	// displaced are the old units displace stopped to make room.
	displaced [numKinds]bool
}

// changed reports whether the change touches any unit.
func (c *change) changed() bool {
	return slices.Contains(c.leaving[:], true) || slices.ContainsFunc(c.started[:], func(u unit) bool { return u != nil }) || len(c.deferred) > 0
}

// forManager returns the listeners the manager judges the streams of this
// apply against; a unit put off is said at the address its keys write.
func (c *change) forManager() (*stream.Listeners, error) {
	next := *c.next
	for _, k := range c.deferred {
		cfg, _ := cfgOf(k, next.sec)
		next.units[k] = planned{keys: cfg}
	}
	return forManager(next.addrs(), next.sec)
}

// planned stands for a unit that is not bound yet, at the addresses its
// keys write.
type planned struct{ keys any }

func (p planned) cfg() any { return p.keys }
func (p planned) release() {}
func (p planned) stop()    {}
func (p planned) addrs() []string {
	socks := socksOf(p.keys)
	out := make([]string, len(socks))
	for i, sk := range socks {
		out[i] = sk.addr
	}
	return out
}

// prepare starts the units that an apply of the section want (resolved, as
// inForce gives it) needs and the ones in force lack, each beside the old
// one and accepting nothing yet. A unit whose port a leaving unit holds is
// not tried: it is put off to displace. A failure closes what was started
// and is returned as config.Errors, one error that names the key: nothing
// changed. The caller holds cfg.
func (s *Server) prepare(want config.Server) (*change, error) {
	if s.closed {
		return nil, fmt.Errorf("server: listeners: %w", stream.ErrClosed)
	}
	old := s.live.Load()
	c := &change{s: s, old: old, next: &listeners{sec: want, api: old.api, apiTLS: old.apiTLS}}
	for k := range numKinds {
		cfg, on := cfgOf(k, want)
		if cur := old.units[k]; cur != nil && on && cur.cfg() == cfg {
			c.next.units[k] = cur
			continue
		}
		c.leaving[k] = old.units[k] != nil
	}
	for k := range numKinds {
		cfg, on := cfgOf(k, want)
		if !on || c.next.units[k] != nil {
			continue
		}
		// Not for an RTMP unit that keeps its address: it registers on the
		// listener the old one has.
		if !sameRTMP(cfg, old.units[k]) && len(c.blockers(cfg)) > 0 {
			c.deferred = append(c.deferred, k)
			continue
		}
		u, err := s.startUnit(k, cfg, old.units[k], nil)
		if err != nil {
			c.rollback()
			return nil, config.Errors{err}
		}
		c.started[k], c.next.units[k] = u, u
	}
	return c, nil
}

// sameRTMP reports whether cfg is the keys of an RTMP unit on the address
// of cur, the unit of its kind in force: only the app differs.
func sameRTMP(cfg any, cur unit) bool {
	c, ok := cfg.(rtmpCfg)
	old, isRTMP := cur.(*rtmpUnit)
	return ok && isRTMP && old.keys.listen == c.listen && old.keys.tls == c.tls
}

// blockers returns the kinds of the leaving units, not stopped yet, that
// hold a port a unit with the keys cfg binds: the same family, the same
// port (not 0), and hosts that overlap. It never asks the system: a UDP
// socket binds beside another of its port, and would take its datagrams.
func (c *change) blockers(cfg any) []kind {
	var out []kind
	for o := range numKinds {
		if !c.leaving[o] || c.displaced[o] {
			continue
		}
		u := c.old.units[o]
		held := u.addrs()
		if slices.ContainsFunc(socksOf(cfg), func(want sock) bool {
			for i, sk := range socksOf(u.cfg()) {
				if want.addr != "" && held[i] != "" && sk.udp == want.udp && portsOverlap(want.addr, held[i]) {
					return true
				}
			}
			return false
		}) {
			out = append(out, o)
		}
	}
	return out
}

// displace starts the units prepare put off: for each, the leaving units
// that hold its port are stopped first, their sessions ended as commit
// ends them. When one cannot be started, everything this change started
// is closed, the units it stopped are started again (rollback), and the
// failure is returned as config.Errors. The caller holds cfg, and not the
// manager's edit lock, and has asked the manager whether the streams
// would be accepted.
func (c *change) displace() error {
	for _, k := range c.deferred {
		cfg, _ := cfgOf(k, c.next.sec)
		for _, o := range c.blockers(cfg) {
			c.s.endUnit(o, c.old.units[o])
			c.displaced[o] = true
		}
		if c.s.afterDisplace != nil {
			c.s.afterDisplace(k)
		}
		u, err := c.s.startUnit(k, cfg, nil, nil)
		if err != nil {
			c.rollback()
			return config.Errors{err}
		}
		c.started[k], c.next.units[k] = u, u
	}
	c.deferred = nil
	return nil
}

// rollback undoes the change: the units it started are closed, and the
// units displace stopped are started again on the addresses they had and
// put in force in the place of the stopped ones. A unit that cannot be
// started again fails the server (fail): it must not run on without a
// listener that it reports. The caller holds cfg, and not the manager's
// edit lock.
func (c *change) rollback() {
	for k := range numKinds {
		if u := c.started[k]; u != nil {
			u.stop()
		}
	}
	if !slices.Contains(c.displaced[:], true) {
		return
	}
	restored := *c.old
	var gone []unit
	for k := range numKinds {
		if !c.displaced[k] {
			continue
		}
		prev := c.old.units[k]
		gone = append(gone, prev)
		u, err := c.s.startUnit(k, prev.cfg(), nil, prev.addrs())
		if err != nil {
			restored.units[k] = nil
			c.s.log.Error("server: listeners: a listener that an edit closed could not be opened again", "listener", k.String(), "error", err.Error())
			c.s.fail(fmt.Errorf("server: %s: the listener could not be opened again: %w", k, err))
			continue
		}
		restored.units[k] = u
	}
	c.s.swap(&restored, gone)
	for _, u := range gone {
		c.s.fold(u)
	}
	c.s.releaseUnits(&restored)
}

// commit puts the change in force; it cannot fail. The new snapshot is
// stored, each unit that left has its sessions ended with the reason
// listener_closed and is stopped and waited for, and then the new units
// accept. The caller holds cfg, and not the manager's edit lock.
func (c *change) commit() {
	s := c.s
	var gone []unit
	for k := range numKinds {
		if c.leaving[k] {
			gone = append(gone, c.old.units[k])
		}
		// An RTMP unit that only changed its app keeps its listener, and
		// with it the publish resolver of the unit it replaces.
		if nu, ok := c.started[k].(*rtmpUnit); ok {
			nu.inherit()
		}
	}
	s.swap(c.next, gone)
	for k := range numKinds {
		if !c.leaving[k] {
			continue
		}
		u := c.old.units[k]
		if !c.displaced[k] {
			s.endUnit(k, u)
		}
		s.fold(u)
		s.logUnit(k, c.old, c.next)
	}
	for k := range numKinds {
		if c.started[k] != nil && !c.leaving[k] {
			s.logUnit(k, c.old, c.next)
		}
	}
	s.releaseUnits(c.next)
}

// logUnit says, at info, what a change did to the unit of kind k: it names
// the listener and its ports, never an address.
func (s *Server) logUnit(k kind, old, next *listeners) {
	ports := func(l *listeners) string {
		var out []string
		if u := l.units[k]; u != nil {
			for _, a := range u.addrs() {
				if p := portOf(a); p != 0 {
					out = append(out, fmt.Sprint(p))
				}
			}
		}
		return strings.Join(out, ",")
	}
	switch from, to := ports(old), ports(next); {
	case old.units[k] == nil:
		s.log.Info("server: listeners: opened", "listener", k.String(), "port", to)
	case next.units[k] == nil:
		s.log.Info("server: listeners: closed", "listener", k.String(), "port", from)
	default:
		s.log.Info("server: listeners: replaced", "listener", k.String(), "port", to, "was", from)
	}
}

// endUnit ends the sessions of the unit u of kind k with the reason
// listener_closed, then stops the unit and waits for it. Not under the
// manager's edit lock.
func (s *Server) endUnit(k kind, u unit) {
	s.sessions.CloseListener(k.sessionsOf())
	if r, ok := u.(*rtmpUnit); ok && r.unresolve != nil {
		// The listener closes with this stop: its count is taken first.
		s.tally.mu.Lock()
		s.countRTMPS(r)
		s.tally.mu.Unlock()
	}
	u.stop()
}

// releaseUnits lets the units of l accept: the RTSP and the SRT ones
// always, the HTTP ones once Run serves.
func (s *Server) releaseUnits(l *listeners) {
	for k, u := range l.units {
		if u == nil || (kind(k) == kindHTTP || kind(k) == kindHTTPS) && !s.serving {
			continue
		}
		u.release()
	}
}

// startUnit starts a unit of kind k from the keys cfg, bound and, when its
// kind is held, accepting nothing until it is released. prev is the unit of
// the kind in force, nil without one: an RTMP unit whose address stays
// registers on the listener prev has. at, when set, are the addresses to
// bind in the place of the keys' own, one per sock: those a unit that is
// started again had. A failure to bind is a *listenError.
func (s *Server) startUnit(k kind, cfg any, prev unit, at []string) (unit, error) {
	socks := socksOf(cfg)
	if at == nil {
		at = make([]string, len(socks))
		for i, sk := range socks {
			at[i] = sk.addr
		}
	}
	switch c := cfg.(type) {
	case httpCfg:
		return s.startHTTP(c, socks[0], at[0])
	case rtmpCfg:
		old, _ := prev.(*rtmpUnit)
		return s.startRTMP(c, socks[0], at[0], old)
	case rtspCfg:
		return s.startRTSP(c, socks, at)
	case srtCfg:
		return s.startSRT(c, socks[0], at[0])
	}
	return nil, fmt.Errorf("server: listeners: no unit of kind %s", k)
}

// tally keeps the counters of the units that left, so that the series of
// a replaced server go on from where they were. mu also orders a swap of
// the snapshot with the scrapes: a scrape sees each unit once, in the
// snapshot or among the leaving ones, never in neither.
type tally struct {
	mu sync.Mutex
	// rtsp and srt sum the final counters of the units that left and
	// stopped; leaving are those that left the snapshot and are being
	// stopped, counted as they go.
	rtsp    rtspplay.Stats
	srt     srtout.Stats
	leaving []unit
	// rtmps counts the failed handshakes of the RTMPS listeners that left.
	rtmps uint64
}

// swap makes next the snapshot in force; gone are the units it no longer
// holds, counted as leaving until fold. The caller holds cfg.
func (s *Server) swap(next *listeners, gone []unit) {
	s.tally.mu.Lock()
	defer s.tally.mu.Unlock()
	for _, u := range gone {
		if r, ok := u.(*rtmpUnit); ok {
			// The listener of an RTMPS unit that only changed its app goes
			// on under the new unit, and its count with it.
			if next.addr(kindRTMPS, 0) != r.addr {
				s.countRTMPS(r)
			}
			continue
		}
		s.tally.leaving = append(s.tally.leaving, u)
	}
	s.live.Store(next)
}

// countRTMPS adds the failed handshakes of the RTMPS listener of u to the
// tally, once, before the listener closes: from then on the unit is not
// asked again. The caller holds tally.mu.
func (s *Server) countRTMPS(u *rtmpUnit) {
	if !u.keys.tls || u.counted {
		return
	}
	u.counted = true
	s.tally.rtmps += rtmpsrv.Default.Stats(u.addr).TLSHandshakeFailures
}

// fold adds the final counters of u, a unit that left and has stopped, to
// the tally.
func (s *Server) fold(u unit) {
	s.tally.mu.Lock()
	defer s.tally.mu.Unlock()
	i := slices.Index(s.tally.leaving, u)
	if i < 0 {
		return
	}
	s.tally.leaving = slices.Delete(s.tally.leaving, i, i+1)
	switch u := u.(type) {
	case *rtspUnit:
		sum(&s.tally.rtsp, u.srv.Stats())
	case *srtUnit:
		sum(&s.tally.srt, u.srv.Stats())
	}
}

// outputStats returns the snapshot in force and the counters of the RTSP
// and the SRT servers and of the RTMPS listeners' handshakes since the
// start: those of the units that left, of the ones leaving, and of the
// ones in force.
func (s *Server) outputStats() (cur *listeners, rtsp rtspplay.Stats, srt srtout.Stats, rtmps uint64) {
	s.tally.mu.Lock()
	defer s.tally.mu.Unlock()
	cur = s.live.Load()
	rtsp, srt, rtmps = s.tally.rtsp, s.tally.srt, s.tally.rtmps
	units := append(slices.Clone(s.tally.leaving), cur.units[kindRTSP], cur.units[kindSRT])
	for _, u := range units {
		switch u := u.(type) {
		case *rtspUnit:
			sum(&rtsp, u.srv.Stats())
		case *srtUnit:
			sum(&srt, u.srv.Stats())
		}
	}
	if u, ok := cur.units[kindRTMPS].(*rtmpUnit); ok && !u.counted {
		rtmps += rtmpsrv.Default.Stats(u.addr).TLSHandshakeFailures
	}
	return cur, rtsp, srt, rtmps
}

// sum adds every number of src, a struct of numbers and of such structs,
// to the same field of *dst.
func sum[T any](dst *T, src T) {
	addFields(reflect.ValueOf(dst).Elem(), reflect.ValueOf(src))
}

// addFields is sum on reflected values.
func addFields(dst, src reflect.Value) {
	//nolint:exhaustive // the counters are integers and structs of them
	switch dst.Kind() {
	case reflect.Struct:
		for i := range dst.NumField() {
			addFields(dst.Field(i), src.Field(i))
		}
	case reflect.Int, reflect.Int64:
		dst.SetInt(dst.Int() + src.Int())
	case reflect.Uint64:
		dst.SetUint(dst.Uint() + src.Uint())
	default:
		panic("server: sum: a counter of kind " + dst.Kind().String())
	}
}

// heldListener is a listener whose Accept waits until it is released: the
// server it is handed to binds what else it needs and accepts nothing
// meanwhile.
type heldListener struct {
	net.Listener
	open   chan struct{} // closed by release
	closed chan struct{} // closed by Close
	once   sync.Once
	end    sync.Once
}

// hold wraps ln.
func hold(ln net.Listener) *heldListener {
	return &heldListener{Listener: ln, open: make(chan struct{}), closed: make(chan struct{})}
}

// release lets Accept through; it is idempotent.
func (h *heldListener) release() { h.once.Do(func() { close(h.open) }) }

// Accept waits for the release, then accepts; after Close it fails as a
// closed listener does.
func (h *heldListener) Accept() (net.Conn, error) {
	select {
	case <-h.open:
	case <-h.closed:
		return nil, net.ErrClosed
	}
	return h.Listener.Accept()
}

// Close closes the listener and ends a held Accept.
func (h *heldListener) Close() error {
	h.end.Do(func() { close(h.closed) })
	return h.Listener.Close()
}

// stopper runs a unit's stop once and lets every later call wait for it.
type stopper struct {
	once     sync.Once
	stopping atomic.Bool
}

// do runs f the first time, with stopping set before it.
func (st *stopper) do(f func()) {
	st.once.Do(func() {
		st.stopping.Store(true)
		f()
	})
}

// bind opens a TCP listener for the sock sk on addr.
func bind(sk sock, addr string) (net.Listener, error) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
	if err != nil {
		return nil, listenErr(sk, err)
	}
	return ln, nil
}
