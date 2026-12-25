package sessions

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"hash/maphash"
	"maps"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
)

// The rate of the events of inferred and HTTP-TS sessions (R-SE18): the
// outputs a client opens a session of per request, with no limit by default.
const (
	EventRate  = 50 // a second
	EventBurst = 200
)

// defaultIdle is Settings.IdleTimeout's default.
const defaultIdle = 30 * time.Second

// Info is what a stream lookup tells the service about a served name.
type Info struct {
	Stream   string // the name of the stream that serves it
	PlayAuth bool
	Policy   string // the resolved stream's playback_policy; "" none
	// Segment is the length of the longest segment its HLS and DASH list, 0
	// when unknown: a player asks for a playlist again after about one, so
	// an inferred session is never idle before two (idleAfter).
	Segment time.Duration
}

// idleAfter is how long an inferred session of a stream whose segments last
// segment may ask for nothing: Settings.IdleTimeout, or two segments when
// that is longer.
func idleAfter(set, segment time.Duration) time.Duration {
	return max(set, 2*segment)
}

// Options are what New needs. Lookup is asked for a served name; ok false
// means no such stream is served now (nil: every name is served, without
// play_auth). TimeshiftLookup is asked instead for a Timeshift request and
// session (a recording plays whether the stream runs or not, M6.2's
// R-DV15); nil means Lookup. Now is for tests; nil means time.Now.
type Options struct {
	Lookup          func(served string) (Info, bool)
	TimeshiftLookup func(served string) (Info, bool)
	Now             func() time.Time
	Events          *events.Bus // nil publishes nothing (R-SE18)
	// Country names the country of a client address, an upper-case ISO
	// 3166-1 alpha-2 code, or "" when it is not known; nil knows none. It
	// is asked once per session, at its start, and once per session.refused
	// published, with no lock held, and must not block.
	Country func(netip.Addr) string
	// Ticks is for tests: the clock's and the sweep's tick sources and
	// their stop; nil means two time.NewTicker(time.Second).
	Ticks func() (clock, sweep <-chan time.Time, stop func())
}

// Settings are the sessions section in force.
type Settings struct {
	Secret         []byte         // nil: no token verifies
	IdleTimeout    time.Duration  // 0 means 30 s; see also Info.Segment
	TrustedProxies []netip.Prefix // R-SE19
	MaxTokenTTL    time.Duration  // the longest token Mint signs; 0 means 24 h (R-SE13)
	Limits         Limits         // the player limits Take applies
}

// settingsState is the settings in force and their secret generation.
type settingsState struct {
	set Settings
	gen uint64
}

// outCounts is one stream's live play sessions by output.
type outCounts [numOutputs]atomic.Int64

// streamState is one stream's entry: its play counts and how many records
// hold it, pending ones and publishers included. refs is -1 once a prune
// took it, which it does only at 0 and under streamsMu; it is never held
// again, and a holder that meets it takes the entry that replaced it.
type streamState struct {
	counts outCounts
	refs   atomic.Int64
}

// acquire adds a reference to r unless a prune took it (r is -1).
func acquire(r *atomic.Int64) bool {
	for {
		n := r.Load()
		if n < 0 {
			return false
		}
		if r.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

// Service tracks the play and publish sessions. Its methods are safe from
// any goroutine; Run starts and stops its goroutines.
type Service struct {
	lookup func(string) (Info, bool)
	tsLook func(string) (Info, bool) // TimeshiftLookup, or lookup
	now    func() time.Time
	land   func(netip.Addr) string // Options.Country, or one that knows none
	bus    *events.Bus
	ticks  func() (<-chan time.Time, <-chan time.Time, func())
	seeds  [2]maphash.Seed

	shards [numShards]shard
	clock  atomic.Int64 // the coarse clock, unix nanoseconds
	total  atomic.Int64 // records, pending ones included

	setMu sync.Mutex
	set   atomic.Pointer[settingsState]

	streamsMu  sync.Mutex
	streams    atomic.Pointer[map[string]*streamState] // copy on write
	forgotten  map[string]struct{}                     // guarded by streamsMu: Forget's names whose state is not yet gone
	nForgotten atomic.Int64                            // len(forgotten)
	live       [numOutputs]atomic.Int64
	started    [numOutputs]atomic.Uint64
	pubLive    [numPublish]atomic.Int64
	pubStarted [numPublish]atomic.Uint64

	holds   holdTable
	players players // the players that hold a connection (Take)

	events   bucket // session.started and session.ended of the limited sessions
	refusals bucket // session.refused

	policies   atomic.Pointer[policy.Set] // nil: no policies
	polMu      sync.Mutex                 // guards polRefused
	polRefused map[string][]atomic.Uint64 // a policy in force's refusals, in policy.Reasons' order

	kmu     sync.Mutex // guards running and the Add of kwg
	running bool
	kwg     sync.WaitGroup

	refusedN     [numOutputs][len(refuseReasons)]atomic.Uint64
	pubRefusedN  [numPublish][len(publishRefuseReasons)]atomic.Uint64
	revokedN     [numOutputs][len(revokeReasons)]atomic.Uint64
	unattributed atomic.Uint64
	untracked    atomic.Uint64
	suppressed   atomic.Uint64

	refusalSuppressed atomic.Uint64

	servedMu sync.Mutex
	served   atomic.Pointer[map[servedKey]*servedState] // copy on write

	sweepMu sync.Mutex // one sweep at a time; guards what follows and servedState's lookup
	pass    uint64
	ends    []ending
	later   []*Session

	pendingHook func(*Session) // tests: called while an open's entry is pending
}

// New returns a service. It starts no goroutine: Run does.
func New(opt Options) *Service {
	s := &Service{lookup: opt.Lookup, tsLook: opt.TimeshiftLookup, now: opt.Now, land: opt.Country, bus: opt.Events, ticks: opt.Ticks}
	if s.lookup == nil {
		s.lookup = func(string) (Info, bool) { return Info{}, true }
	}
	if s.tsLook == nil {
		s.tsLook = s.lookup
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.land == nil {
		s.land = func(netip.Addr) string { return "" }
	}
	if s.ticks == nil {
		s.ticks = func() (<-chan time.Time, <-chan time.Time, func()) {
			c, w := time.NewTicker(time.Second), time.NewTicker(time.Second)
			return c.C, w.C, func() { c.Stop(); w.Stop() }
		}
	}
	s.seeds = [2]maphash.Seed{maphash.MakeSeed(), maphash.MakeSeed()}
	for i := range s.shards {
		s.shards[i].byID = map[string]*Session{}
		s.shards[i].inferred = map[httpKey]*Session{}
	}
	now := s.now()
	s.clock.Store(now.UnixNano())
	s.set.Store(&settingsState{})
	s.streams.Store(&map[string]*streamState{})
	s.forgotten = map[string]struct{}{}
	s.served.Store(&map[servedKey]*servedState{})
	s.events.tokens, s.events.filled = EventBurst, now
	s.refusals.tokens, s.refusals.filled = EventBurst, now
	s.polRefused = map[string][]atomic.Uint64{}
	s.players.streams, s.players.addrs = map[servedLine]int{}, map[addrLine]int{}
	return s
}

// Configure replaces the settings. A changed secret starts a new secret
// generation.
func (s *Service) Configure(set Settings) {
	set.Secret = bytes.Clone(set.Secret)
	set.TrustedProxies = slices.Clone(set.TrustedProxies)
	s.setMu.Lock()
	defer s.setMu.Unlock()
	old := s.set.Load()
	gen := old.gen
	if !bytes.Equal(old.set.Secret, set.Secret) {
		gen++
	}
	s.set.Store(&settingsState{set: set, gen: gen})
}

// settings returns the settings in force and their secret generation.
// The caller must not change the slices.
func (s *Service) settings() (set Settings, gen uint64) {
	st := s.set.Load()
	return st.set, st.gen
}

// Run publishes the coarse clock and sweeps, each every second on its own
// ticker, until ctx ends; it returns once both loops and every kick
// goroutine have returned. At its end it revokes nothing (no kick func
// runs) and ends every record still there with the reason "shutdown". It
// is the only way the service's goroutines start and stop: there is no
// Close.
func (s *Service) Run(ctx context.Context) {
	s.kmu.Lock()
	s.running = true
	s.kmu.Unlock()

	clock, sweep, stop := s.ticks()
	var loops sync.WaitGroup
	loops.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-clock:
				s.clock.Store(s.now().UnixNano())
			}
		}
	})
	loops.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-sweep:
				s.Sweep(s.now())
			}
		}
	})
	<-ctx.Done()
	loops.Wait()
	stop()

	s.kmu.Lock()
	s.running = false
	s.kmu.Unlock()
	s.shutdown()
	s.kwg.Wait()
}

// startKick calls kick in a goroutine of its own: one Run waits for while
// it runs, else an untracked one, which only signals (R-SE11).
func (s *Service) startKick(kick func()) {
	s.kmu.Lock()
	if s.running {
		s.kwg.Go(kick)
		s.kmu.Unlock()
		return
	}
	s.kmu.Unlock()
	go kick()
}

// newID returns a random ID, 32 hex digits. With i >= 0 its first byte
// names shard i; else the shard is the one its first byte names.
func newID(i int) string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	if i >= 0 {
		b[0] = b[0]&^(numShards-1) | byte(i)
	}
	return hex.EncodeToString(b[:])
}

// newSession returns a session of g, not yet placed. It holds a
// reference to its stream's state and, unless it is a publisher's, to its
// served name's; finish drops them.
func (s *Service) newSession(g Grant, d Detail, out int, inferred bool) *Session {
	if g.hold == (holdKey{}) {
		g.hold = s.holdOfGrant(g)
	}
	st := s.streamOf(g.Stream)
	expires := g.Expires
	if g.polTok {
		expires = expires.Add(policy.Skew) // a policy token is valid until exp + Skew; the record shows exp
	}
	x := &Session{
		pending: true, inferred: inferred, publish: g.Publish, required: g.required, authed: g.Authorized,
		polTok: g.polTok, expires: expiryNanos(expires), gen: g.gen, pol: g.pol, polGen: g.polGen, polSecret: g.polSecret,
		svc: s, clock: &s.clock, g: g, d: d, out: out, pout: -1, st: st, counts: &st.counts, started: s.now(),
	}
	if g.Publish {
		x.pout = publishIndex(g.Output)
	} else {
		x.served = s.servedOf(g.Stream, g.Served, g.Timeshift)
	}
	x.seen.Store(s.clock.Load())
	return x
}

// Open records a play session for g and returns it. kick, which may be nil, is
// called at most once when the service revokes the session, in a
// goroutine of its own with no lock held (R-SE11). It should only signal
// (cancel a context the caller's loop watches); one that blocks delays
// nobody but itself. A nil *Service, or a Grant of no known output,
// returns a nil *Session, and every method of a nil *Session is a no-op.
func (s *Service) Open(g Grant, d Detail, kick func()) *Session {
	if s == nil {
		return nil
	}
	out := g.Output.index()
	if out < 0 || g.Publish {
		return nil
	}
	return s.place(s.newSession(g, d, out, false), kick)
}

// OpenPublish records the publish session of g, a Grant of
// AuthorizePublish, once the publisher's slot took it (R-TP15), and
// returns it. It is never rate-limited, and is not in the play counts;
// Session.Add counts the bytes received (autopublish hands it to
// publish.CountBytes). kick is as Open's: it should
// close the publisher. A nil *Service, or a Grant that is no publisher's,
// returns a nil *Session.
func (s *Service) OpenPublish(g Grant, kick func()) *Session {
	if s == nil || !g.Publish || publishIndex(g.Output) < 0 {
		return nil
	}
	g.Served = g.Stream
	return s.place(s.newSession(g, Detail{}, g.Output.index(), false), kick)
}

// place gives x an ID in its shard, then promotes it.
func (s *Service) place(x *Session, kick func()) *Session {
	x.kick = kick
	for {
		id := newID(-1)
		sh, _ := s.shardOfID(id)
		sh.mu.Lock()
		if _, dup := sh.byID[id]; !dup {
			x.id, x.sh = id, sh
			sh.byID[id] = x
			s.total.Add(1)
			sh.mu.Unlock()
			break
		}
		sh.mu.Unlock()
	}
	s.promote(x)
	return x
}

// openInferred opens the inferred session of key for g, or returns the
// one the key already has (pending or not). It returns nil, and counts
// it untracked, at MaxSessions.
func (s *Service) openInferred(key httpKey, g Grant) *Session {
	out := key.out.index()
	if out < 0 {
		return nil
	}
	g.Output = key.out
	sh, i := s.shardOf(key.v)
	sh.mu.Lock()
	if x := sh.inferred[key]; x != nil {
		sh.mu.Unlock()
		return x
	}
	if s.total.Load() >= MaxSessions {
		sh.mu.Unlock()
		s.untracked.Add(1)
		return nil
	}
	x := s.newSession(g, Detail{}, out, true)
	x.key, x.sh = key, sh
	for {
		id := newID(i)
		if _, dup := sh.byID[id]; !dup {
			x.id = id
			break
		}
	}
	sh.byID[x.id] = x
	sh.inferred[key] = x
	s.total.Add(1)
	sh.mu.Unlock()
	s.promote(x)
	return x
}

// promote looks up the country of the pending x, publishes its
// session.started (an inferred or an HTTP-TS session asks the bucket
// first: limited), both with no lock held, then makes it a record that
// every reader sees.
func (s *Service) promote(x *Session) {
	if s.pendingHook != nil {
		s.pendingHook(x)
	}
	x.country = s.land(x.g.Remote.Addr().Unmap())
	announce := true
	if x.limited() {
		announce = s.takeEvent()
		if !announce {
			s.suppressed.Add(1)
		}
	}
	x.announced = announce
	if announce {
		events.SessionStarted.Publish(s.bus, x.g.Stream, x.data())
	}
	x.sh.mu.Lock()
	if r := x.deferred; r != nil {
		s.removeLocked(x)
		x.sh.mu.Unlock()
		s.finish(x, *r, false)
		return
	}
	x.pending = false
	x.counted = true
	if x.publish {
		s.pubLive[x.pout].Add(1)
		s.pubStarted[x.pout].Add(1)
	} else {
		x.counts[x.out].Add(1)
		s.live[x.out].Add(1)
		s.started[x.out].Add(1)
	}
	x.sh.mu.Unlock()
}

// limited reports whether x's events take from the bucket: an inferred
// session, or an HTTP-TS one, which a client opens per GET and which has no
// player limit by default. RTMP, RTSP and SRT sessions are bounded by the
// player limits (Take), and a publisher by its stream's one slot.
func (x *Session) limited() bool { return !x.publish && (x.inferred || x.g.Output == HTTPTS) }

// bucket is a token bucket of events: EventRate a second, EventBurst.
type bucket struct {
	mu     sync.Mutex
	tokens float64
	filled time.Time
}

// takeEvent takes a token from the bucket of limited sessions' events.
func (s *Service) takeEvent() bool { return s.take(&s.events) }

// take takes a token from b, refilled to now.
func (s *Service) take(b *bucket) bool {
	now := s.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if d := now.Sub(b.filled); d > 0 {
		b.tokens = min(EventBurst, b.tokens+d.Seconds()*EventRate)
		b.filled = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// removeLocked removes x, whose ended flag the caller set, from its
// shard, whose lock the caller holds, and from the counts.
func (s *Service) removeLocked(x *Session) {
	delete(x.sh.byID, x.id)
	if x.inferred && x.sh.inferred[x.key] == x {
		delete(x.sh.inferred, x.key)
	}
	s.total.Add(-1)
	if x.counted {
		x.counted = false
		if x.publish {
			s.pubLive[x.pout].Add(-1)
			return
		}
		x.counts[x.out].Add(-1)
		s.live[x.out].Add(-1)
	}
}

// markRevoked sets the reason Revoked returns. The revoke's winning CAS
// calls it before it unlocks the shard, so an output that ends after that
// unlock reads the revoke, not its own reason.
func (x *Session) markRevoked(reason string) { x.revoked.Store(&reason) }

// markEnd marks x revoked with the sweep's reason r, unless r is Idle (an
// idle reap is no revoke).
func markEnd(x *Session, r string) {
	if r != Idle {
		x.markRevoked(r)
	}
}

// finish does what follows a removal, with no lock held: the revoke's
// count (its mark was set under the lock; a player's only), session.ended
// for an announced session, the kick, and the release of x's references.
func (s *Service) finish(x *Session, reason string, revoke bool) {
	defer s.release(x)
	if revoke && !x.publish {
		if i := revokeIndex(reason); i >= 0 {
			s.revokedN[x.out][i].Add(1)
		}
	}
	if x.announced {
		events.SessionEnded.Publish(s.bus, x.g.Stream, events.SessionEnd{
			Session:    x.data(),
			Reason:     reason,
			Bytes:      x.bytes.Load(),
			DurationMS: s.now().Sub(x.started).Milliseconds(),
		})
	}
	if revoke && x.kick != nil {
		s.startKick(x.kick)
	}
}

// inferredOf returns the open inferred session of key, pending or not; nil
// when the key has none. It takes key's shard once.
func (s *Service) inferredOf(key httpKey) *Session {
	sh, _ := s.shardOf(key.v)
	sh.mu.Lock()
	x := sh.inferred[key]
	sh.mu.Unlock()
	return x
}

// pairOf returns v's hls and dash sessions, pending or not, in one
// acquisition of v's shard.
func (s *Service) pairOf(v viewer) (h, d *Session) {
	sh, _ := s.shardOf(v)
	sh.mu.Lock()
	h = sh.inferred[httpKey{v: v, out: HLS}]
	d = sh.inferred[httpKey{v: v, out: DASH}]
	sh.mu.Unlock()
	return h, d
}

// lastSeen is the one of h and d seen last, h when both were seen in the
// same tick; nil with neither.
func lastSeen(h, d *Session) *Session {
	if h == nil || (d != nil && d.seen.Load() > h.seen.Load()) {
		return d
	}
	return h
}

// Kick revokes a live session with Kicked and holds its key for KickHold;
// false for an unknown ID. A publisher's key holds its stream, address and
// token on every protocol (R-TP15).
func (s *Service) Kick(id string) bool { return s.revoke(id, Kicked, true) }

// Revoke ends a live session with reason through Kick's path, revoked
// first (its kick func runs; a later CloseWith keeps reason), with no
// hold: the server's revoke of an unauthorized publisher (Auth, R-TP9).
// reason must be Kicked, TokenExpired, Auth, RevokePolicy or ListenerClosed,
// the fixed list session.ended carries for a revoke. False: another reason,
// or no such live session.
func (s *Service) Revoke(id, reason string) bool {
	if revokeIndex(reason) < 0 {
		return false
	}
	return s.revoke(id, reason, false)
}

// revoke is Kick (hold) and Revoke.
func (s *Service) revoke(id, reason string, hold bool) bool {
	if s == nil {
		return false
	}
	sh, ok := s.shardOfID(id)
	if !ok {
		return false
	}
	sh.mu.Lock()
	x := sh.byID[id]
	if x == nil || x.pending || !x.ended.CompareAndSwap(false, true) {
		sh.mu.Unlock()
		return false
	}
	x.markRevoked(reason)
	s.removeLocked(x)
	sh.mu.Unlock()
	if hold {
		s.addHold(x.g.hold, s.now())
	}
	s.finish(x, reason, true)
	return true
}

// Listener selects the connection sessions of one of the server's
// listeners, players and publishers alike: those of Output whose Secure is
// TLS, or, with Both, every one of Output (a server that has one listener,
// or whose two listeners are replaced together).
type Listener struct {
	Output Output
	TLS    bool
	Both   bool
}

// CloseListener ends every connection session l selects, as a revoke with
// the reason ListenerClosed does: session.ended carries the reason, the
// session's kick ends its connection, and nobody is held, since the viewer
// may come back on another listener at once. An inferred session (HLS,
// DASH) belongs to no connection and is never ended here. It returns how
// many it ended; it holds one shard at a time and never waits for a kick.
func (s *Service) CloseListener(l Listener) int {
	if s == nil {
		return 0
	}
	n := 0
	var ends []*Session
	for i := range s.shards {
		sh := &s.shards[i]
		ends = ends[:0]
		sh.mu.Lock()
		for _, x := range sh.byID {
			if x.pending || x.inferred || x.g.Output != l.Output || !l.Both && x.g.Secure != l.TLS {
				continue
			}
			if x.ended.CompareAndSwap(false, true) {
				x.markRevoked(ListenerClosed)
				s.removeLocked(x)
				ends = append(ends, x)
			}
		}
		sh.mu.Unlock()
		for _, x := range ends {
			s.finish(x, ListenerClosed, true)
		}
		n += len(ends)
	}
	return n
}

// ending is a session a pass ends, and why.
type ending struct {
	x      *Session
	reason string
}

// Sweep is one sweep at now: tests call it instead of Run. It sets the
// coarse clock to now, revokes the sessions whose token expired
// (TokenExpired) or that the stream's play_auth no longer admits (Auth),
// re-judges the connection sessions of a stream whose playback policy or
// policy set changed since they were last judged, and those whose server
// token the secret in force no longer verifies (policyVerdict:
// RevokePolicy or Auth),
// revokes the publishers holding a token the secret in force no longer
// verifies (Auth), ends the idle inferred sessions (Idle), drops
// the lapsed holds and the state of the forgotten names none holds. It
// holds one shard at a time, asks Lookup once per served name with no
// lock held, and never waits for a kick. Sweeps run one at a time.
func (s *Service) Sweep(now time.Time) {
	s.sweepMu.Lock()
	defer s.sweepMu.Unlock()
	at := now.UnixNano()
	s.clock.Store(at)
	s.pass++
	pass := s.pass
	set, gen := s.settings()
	idle := set.IdleTimeout
	if idle <= 0 {
		idle = defaultIdle
	}
	for i := range s.shards {
		sh := &s.shards[i]
		s.ends, s.later = s.ends[:0], s.later[:0]
		// The served names already asked in this pass are judged under the
		// lock; a session of a name not yet asked waits for the unlock.
		sh.mu.Lock()
		for _, x := range sh.byID {
			if x.pending {
				continue
			}
			if x.publish {
				if r := publishVerdict(x, at, gen); r != "" && x.ended.CompareAndSwap(false, true) {
					x.markRevoked(r)
					s.removeLocked(x)
					s.ends = append(s.ends, ending{x: x, reason: r})
				}
				continue
			}
			if x.served.pass != pass {
				s.later = append(s.later, x)
				continue
			}
			if r := verdict(x, at, idle, gen); r != "" && x.ended.CompareAndSwap(false, true) {
				markEnd(x, r)
				s.removeLocked(x)
				s.ends = append(s.ends, ending{x: x, reason: r})
			}
		}
		sh.mu.Unlock()
		if len(s.later) > 0 {
			n := 0
			for _, x := range s.later {
				if p := x.served; p.pass != pass {
					p.info, p.ok = s.lookupOf(p.timeshift)(p.name)
					// After the lookup: an apply puts its policies in force
					// before a stream names one, so a policy that this answer
					// names is in the set.
					p.pols = s.policies.Load()
					p.pass = pass
					if p.ok {
						p.segment = p.info.Segment // kept while the lookup fails
					}
				}
				if r := verdict(x, at, idle, gen); r != "" {
					s.ends = append(s.ends, ending{x: x, reason: r})
					n++
				}
			}
			if n > 0 {
				sh.mu.Lock()
				k := len(s.ends) - n
				for _, e := range s.ends[k:] {
					if e.x.ended.CompareAndSwap(false, true) {
						markEnd(e.x, e.reason)
						s.removeLocked(e.x)
						s.ends[k] = e
						k++
					}
				}
				s.ends = s.ends[:k]
				sh.mu.Unlock()
			}
		}
		for _, e := range s.ends {
			s.finish(e.x, e.reason, e.reason != Idle)
		}
	}
	clear(s.ends[:cap(s.ends)])
	clear(s.later[:cap(s.later)])
	s.pruneHolds(now)
	s.pruneForgotten()
}

// publishVerdict is why the sweep ends the publisher x at at, or "": its
// token expired (on any route: a token present is verified, R-TP9), or it
// holds a token (a token route's always do) and the secret changed since
// it verified: a new secret ends every publisher whose token it no longer
// verifies (R-TP9). gen is the secret generation that the sweep read at its
// start; it only grows, so a publisher of a later one was admitted while
// the sweep ran, and is kept. So is an open route's without a token.
func publishVerdict(x *Session, at int64, gen uint64) string {
	if x.expires != 0 && at >= x.expires {
		return TokenExpired
	}
	if (x.required || x.authed) && x.gen < gen {
		return Auth
	}
	return ""
}

// verdict is why the sweep ends x at at, or "". While the stream's lookup
// fails, only the idle reap applies (R-SE11). A connection session is
// re-judged by its stream's playback policy in the set that was in force
// right after the lookup (policyVerdict). A token of a later secret
// generation than gen is good (publishVerdict). The caller holds sweepMu.
func verdict(x *Session, at int64, idle time.Duration, gen uint64) string {
	if p := x.served; p.ok {
		if x.expires != 0 && at >= x.expires {
			return TokenExpired
		}
		if p.info.PlayAuth && (!x.authed || x.gen < gen) {
			return Auth
		}
		if !x.inferred {
			if r := policyVerdict(x, p.info.Policy, p.pols, gen); r != "" {
				return r
			}
		}
	}
	if x.inferred && at-x.seen.Load() >= int64(idleAfter(idle, x.served.segment)) {
		return Idle
	}
	return ""
}

// shutdown is Run's last pass: every record still there is removed and
// its session.ended published with the reason shutdown; no kick runs.
func (s *Service) shutdown() {
	var ends []*Session
	for i := range s.shards {
		sh := &s.shards[i]
		ends = ends[:0]
		sh.mu.Lock()
		for _, x := range sh.byID {
			if !x.pending && x.ended.CompareAndSwap(false, true) {
				s.removeLocked(x)
				ends = append(ends, x)
			}
		}
		sh.mu.Unlock()
		for _, x := range ends {
			s.finish(x, shutdown, false)
		}
	}
}

// Filter selects records; zero fields match all. Limit 0 means no limit.
type Filter struct {
	Stream    string
	Output    Output
	Direction string // "", DirPlay or DirPublish
	Limit     int
}

// match reports whether f selects x.
func (f Filter) match(x *Session) bool {
	return (f.Stream == "" || x.g.Stream == f.Stream) && (f.Output == "" || x.g.Output == f.Output) &&
		(f.Direction == "" || x.g.direction() == f.Direction)
}

// List returns the matching records ordered by StartedAt then ID, at most
// Limit, and how many matched. It holds one shard at a time.
func (s *Service) List(f Filter) (recs []Record, total int) {
	if s == nil {
		return nil, 0
	}
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		for _, x := range sh.byID {
			if x.pending || !f.match(x) {
				continue
			}
			recs = append(recs, x.record())
		}
		sh.mu.Unlock()
	}
	slices.SortFunc(recs, func(a, b Record) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	total = len(recs)
	if f.Limit > 0 && len(recs) > f.Limit {
		recs = slices.Clip(recs[:f.Limit])
	}
	return recs, total
}

// Get returns the record of a live session.
func (s *Service) Get(id string) (Record, bool) {
	if s == nil {
		return Record{}, false
	}
	sh, ok := s.shardOfID(id)
	if !ok {
		return Record{}, false
	}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	x := sh.byID[id]
	if x == nil || x.pending {
		return Record{}, false
	}
	return x.record(), true
}

// streamOf returns stream's state with one more reference, made on first
// use. An entry is removed only once Forget named its stream and no record
// holds it, so no open's count is lost.
func (s *Service) streamOf(stream string) *streamState {
	if st := (*s.streams.Load())[stream]; st != nil && acquire(&st.refs) {
		return st
	}
	s.streamsMu.Lock()
	defer s.streamsMu.Unlock()
	old := *s.streams.Load()
	if st := old[stream]; st != nil {
		// Under streamsMu an entry in the map is never taken.
		st.refs.Add(1)
		return st
	}
	m := make(map[string]*streamState, len(old)+1)
	maps.Copy(m, old)
	st := &streamState{}
	st.refs.Store(1)
	m[stream] = st
	s.streams.Store(&m)
	return st
}

// release drops x's references, and the state of a stream Forget named
// when x held the last of it (R-TP15): its stream's, or a served name
// another stream made.
func (s *Service) release(x *Session) {
	var names [2]string
	n := 0
	if x.served != nil && x.served.refs.Add(-1) == 0 && x.served.stream != x.g.Stream {
		names[n] = x.served.stream
		n++
	}
	if x.st.refs.Add(-1) == 0 {
		names[n] = x.g.Stream
		n++
	}
	if n == 0 || s.nForgotten.Load() == 0 {
		return
	}
	s.streamsMu.Lock()
	defer s.streamsMu.Unlock()
	for _, name := range names[:n] {
		if _, ok := s.forgotten[name]; ok {
			s.pruneLocked(name)
		}
	}
}

// Forget marks stream forgotten (R-TP15): its counts and its served names'
// state go at once when no record holds them, else when the last one
// closes, or at a sweep. The server calls it for every name an apply
// deletes and every runtime stream that ends, so churning names leave
// nothing behind. A later session of the name makes its state anew.
func (s *Service) Forget(stream string) {
	if s == nil {
		return
	}
	s.streamsMu.Lock()
	defer s.streamsMu.Unlock()
	if _, ok := s.forgotten[stream]; !ok {
		s.forgotten[stream] = struct{}{}
		s.nForgotten.Add(1)
	}
	s.pruneLocked(stream)
}

// TrackedNames returns how many entries of per-name state the service
// keeps: each stream's counts, each served name's sweep state (live and
// timeshift apart) and each name Forget marked whose state a record still
// holds. A name's state is made by its first session and goes only when
// Forget prunes it, so it is 0 once every name an apply deleted or a
// runtime stream ended with was forgotten and its records closed: the
// bound on per-name state under churn (R-TP15).
func (s *Service) TrackedNames() int {
	if s == nil {
		return 0
	}
	s.streamsMu.Lock()
	n := len(*s.streams.Load()) + len(s.forgotten)
	s.streamsMu.Unlock()
	return n + len(*s.served.Load())
}

// pruneForgotten is the sweep's pass over the forgotten names.
func (s *Service) pruneForgotten() {
	if s.nForgotten.Load() == 0 {
		return
	}
	s.streamsMu.Lock()
	defer s.streamsMu.Unlock()
	for name := range s.forgotten {
		s.pruneLocked(name)
	}
}

// pruneLocked removes the forgotten stream's state, and its mark, unless a
// record holds it; its served names' state goes with it. A served name a
// record of another stream still holds keeps the mark, so that record's
// release, or a later sweep, prunes it. The caller holds streamsMu.
func (s *Service) pruneLocked(stream string) {
	old := *s.streams.Load()
	if st := old[stream]; st != nil {
		if !st.refs.CompareAndSwap(0, -1) {
			return
		}
		m := make(map[string]*streamState, len(old))
		for k, v := range old {
			if k != stream {
				m[k] = v
			}
		}
		s.streams.Store(&m)
	}
	s.servedMu.Lock()
	served := *s.served.Load()
	var m map[servedKey]*servedState
	held := false
	for k, p := range served {
		if p.stream != stream {
			continue
		}
		if !p.refs.CompareAndSwap(0, -1) {
			held = true
			continue
		}
		if m == nil {
			m = maps.Clone(served)
		}
		delete(m, k)
	}
	if m != nil {
		s.served.Store(&m)
	}
	s.servedMu.Unlock()
	if held {
		return
	}
	if _, ok := s.forgotten[stream]; ok {
		delete(s.forgotten, stream)
		s.nForgotten.Add(-1)
	}
}

// servedState is a served name, live or timeshift, and what the last
// sweep's lookup said of it. The lookup's fields are the sweep's, under
// sweepMu. refs is the records that hold it, as streamState's.
type servedState struct {
	name      string
	stream    string // the stream of the record that made it: whose Forget prunes it
	refs      atomic.Int64
	timeshift bool   // asked of TimeshiftLookup
	pass      uint64 // the sweep that asked; the answer is that sweep's
	info      Info
	ok        bool
	pols      *policy.Set   // the policies in force right after that lookup
	segment   time.Duration // Info.Segment of the last answer that was ok
}

// servedKey is what a servedState is kept by: a timeshift session of a
// name is judged by TimeshiftLookup, a live one by Lookup.
type servedKey struct {
	name      string
	timeshift bool
}

// lookupOf returns the lookup of a live (false) or a timeshift (true)
// request.
func (s *Service) lookupOf(timeshift bool) func(string) (Info, bool) {
	if timeshift {
		return s.tsLook
	}
	return s.lookup
}

// servedOf returns the state of a served name of stream, live or
// timeshift, with one more reference, made on first use and, like
// streamOf's, removed only by its stream's Forget.
func (s *Service) servedOf(stream, name string, timeshift bool) *servedState {
	k := servedKey{name: name, timeshift: timeshift}
	if p := (*s.served.Load())[k]; p != nil && acquire(&p.refs) {
		return p
	}
	s.servedMu.Lock()
	defer s.servedMu.Unlock()
	old := *s.served.Load()
	if p := old[k]; p != nil {
		p.refs.Add(1)
		return p
	}
	m := make(map[servedKey]*servedState, len(old)+1)
	maps.Copy(m, old)
	p := &servedState{name: name, stream: stream, timeshift: timeshift}
	p.refs.Store(1)
	m[k] = p
	s.served.Store(&m)
	return p
}

// Counts returns the live play sessions of a stream by output; outputs
// without a session are absent. It takes no shard lock.
func (s *Service) Counts(stream string) map[Output]int {
	out := map[Output]int{}
	if s == nil {
		return out
	}
	st := (*s.streams.Load())[stream]
	if st == nil {
		return out
	}
	for i, o := range Outputs {
		if n := st.counts[i].Load(); n > 0 {
			out[o] = int(n)
		}
	}
	return out
}

// Totals returns an output's live play sessions and the play sessions it
// started since New, for openstreamer_output_sessions and
// openstreamer_output_sessions_started_total; publishers are not in them.
func (s *Service) Totals(out Output) (live int, started uint64) {
	i := out.index()
	if s == nil || i < 0 {
		return 0, 0
	}
	return int(s.live[i].Load()), s.started[i].Load()
}
