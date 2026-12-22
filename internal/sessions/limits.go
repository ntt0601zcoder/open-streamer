package sessions

import (
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
)

// NoLimit is the value of a field of Limits that limits nothing.
const NoLimit = -1

// The limits of a field of Limits that is 0. DefaultMaxPlayers is the sum
// of what the RTMP, RTMPS, RTSP, RTSPS and SRT listeners each admitted in
// v2.0.0, 1024.
const (
	DefaultMaxPerStream  = 256
	DefaultMaxPerAddress = 64
	DefaultMaxPlayers    = 5 * 1024
)

// ErrLimit is Take's error: a player limit is reached.
var ErrLimit = errors.New("sessions: too many players")

// Limits bound the players that hold a connection: HTTP-TS, RTMP, RTSP and
// SRT. HLS and DASH viewers hold none and are not counted, nor are
// publishers.
//
// PerStream bounds the players of one served name (a rendition is a name
// of its own), and PerAddress those of one client address (an IPv6 one by
// its /64), each counted apart on every listener: RTMP, RTMPS, RTSP, RTSPS,
// SRT, HTTP and HTTPS. Players bounds the whole server, every listener
// together.
//
// A field over 0 is the limit, NoLimit none. At 0 the limit is the Default
// const, and HTTP-TS has none: v2.0.0 had no cap on it, and a server that
// sets no limit refuses nobody that v2.0.0 admitted.
type Limits struct {
	PerStream, PerAddress, Players int
}

// limitOf is the limit of a field set on a player of HTTP-TS (httpts) or of
// another output; NoLimit for none.
func limitOf(set, def int, httpts bool) int {
	switch {
	case set > 0:
		return set
	case set < 0, httpts:
		return NoLimit
	}
	return def
}

// reached reports whether n players are at limit.
func reached(n, limit int) bool { return limit != NoLimit && n >= limit }

// line is a listener, as the per-stream and per-address limits count: an
// output, plain or TLS.
type line struct {
	out Output
	tls bool
}

// lineOf is g's listener. SRT has one, and Grant.Secure is its passphrase.
func lineOf(g Grant) line { return line{out: g.Output, tls: g.Secure && g.Output != SRT} }

// servedLine is a served name on a listener.
type servedLine struct {
	line
	served string
}

// addrLine is a client address (holdIP) on a listener.
type addrLine struct {
	line
	addr netip.Addr
}

// players counts the seats taken. Its mutex is a leaf.
type players struct {
	mu      sync.Mutex
	streams map[servedLine]int
	addrs   map[addrLine]int
	httpts  int // the seats of HTTP-TS
	others  int // the seats of RTMP, RTSP and SRT
}

// Seat is one player's place under the limits, from Take until Free. The
// methods of a nil *Seat are no-ops.
type Seat struct {
	p     *players
	name  servedLine
	addr  addrLine
	freed atomic.Bool
}

// Take gives the player of g, a Grant of Authorize, a seat under the limits
// in force (Settings.Limits), or refuses it with ErrLimit, counted under
// the reason limit and published as session.refused with address_limit,
// stream_limit or server_limit. The output takes it before it serves the
// connection, and frees it once the connection has ended. A limit that is
// lowered ends no player. HLS and DASH, a publisher, a Grant of no known
// output and a nil *Service take no seat: a nil *Seat and no error.
func (s *Service) Take(g Grant) (*Seat, error) {
	if s == nil || g.Publish || !seated(g.Output) {
		return nil, nil
	}
	set, _ := s.settings()
	l := lineOf(g)
	x := &Seat{
		p:    &s.players,
		name: servedLine{line: l, served: g.Served},
		addr: addrLine{line: l, addr: holdIP(g.Remote.Addr())},
	}
	if why := x.take(set.Limits); why != "" {
		s.refused(g.Output, refuseLimit)
		s.refusedEvent(g, g.Output, why)
		return nil, ErrLimit
	}
	return x, nil
}

// seated reports whether the players of out hold a connection.
func seated(out Output) bool {
	switch out {
	case HTTPTS, RTMP, RTSP, SRT:
		return true
	case HLS, DASH:
		return false
	}
	return false
}

// take counts x unless a limit of lim is reached, and returns that limit's
// reason in session.refused.
func (x *Seat) take(lim Limits) (why string) {
	httpts := x.name.out == HTTPTS
	p := x.p
	p.mu.Lock()
	defer p.mu.Unlock()
	total := p.others
	if lim.Players > 0 {
		total += p.httpts // by default HTTP-TS takes nothing from the others
	}
	switch {
	case reached(p.addrs[x.addr], limitOf(lim.PerAddress, DefaultMaxPerAddress, httpts)):
		return "address_limit"
	case reached(p.streams[x.name], limitOf(lim.PerStream, DefaultMaxPerStream, httpts)):
		return "stream_limit"
	case reached(total, limitOf(lim.Players, DefaultMaxPlayers, httpts)):
		return "server_limit"
	}
	p.addrs[x.addr]++
	p.streams[x.name]++
	*p.total(httpts)++
	return ""
}

// total is the count of HTTP-TS or of the other outputs. The caller holds
// p.mu.
func (p *players) total(httpts bool) *int {
	if httpts {
		return &p.httpts
	}
	return &p.others
}

// Free gives the seat back. It is idempotent and safe from any goroutine.
func (x *Seat) Free() {
	if x == nil || !x.freed.CompareAndSwap(false, true) {
		return
	}
	p := x.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.addrs[x.addr]--; p.addrs[x.addr] <= 0 {
		delete(p.addrs, x.addr)
	}
	if p.streams[x.name]--; p.streams[x.name] <= 0 {
		delete(p.streams, x.name)
	}
	*p.total(x.name.out == HTTPTS)--
}
