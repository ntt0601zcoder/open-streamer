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

	"github.com/ntt0601zcoder/open-streamer/internal/events"
)

// The rate of the events of inferred and HTTP-TS sessions (R-SE18): the
// outputs a client opens a session of per request, with no listener cap.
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
	// Ticks is for tests: the clock's and the sweep's tick sources and
	// their stop; nil means two time.NewTicker(time.Second).
	Ticks func() (clock, sweep <-chan time.Time, stop func())
}

// Settings are the sessions section in force.
type Settings struct {
	Secret         []byte         // nil: no token verifies
	IdleTimeout    time.Duration  // 0 means 30 s
	TrustedProxies []netip.Prefix // R-SE19
	MaxTokenTTL    time.Duration  // the longest token Mint signs; 0 means 24 h (R-SE13)
}

// settingsState is the settings in force and their secret generation.
type settingsState struct {
	set Settings
	gen uint64
}

// outCounts is one stream's live sessions by output.
type outCounts [numOutputs]atomic.Int64

// Service tracks the play sessions. Its methods are safe from any
// goroutine; Run starts and stops its goroutines.
type Service struct {
	lookup func(string) (Info, bool)
	tsLook func(string) (Info, bool) // TimeshiftLookup, or lookup
	now    func() time.Time
	bus    *events.Bus
	ticks  func() (<-chan time.Time, <-chan time.Time, func())
	seeds  [2]maphash.Seed

	shards [numShards]shard
	clock  atomic.Int64 // the coarse clock, unix nanoseconds
	total  atomic.Int64 // records, pending ones included

	setMu sync.Mutex
	set   atomic.Pointer[settingsState]

	streamsMu sync.Mutex
	streams   atomic.Pointer[map[string]*outCounts] // copy on write
	live      [numOutputs]atomic.Int64
	started   [numOutputs]atomic.Uint64

	holds holdTable

	bucketMu sync.Mutex
	tokens   float64
	filled   time.Time

	kmu     sync.Mutex // guards running and the Add of kwg
	running bool
	kwg     sync.WaitGroup

	refusedN     [numOutputs][len(refuseReasons)]atomic.Uint64
	revokedN     [numOutputs][len(revokeReasons)]atomic.Uint64
	unattributed atomic.Uint64
	untracked    atomic.Uint64
	suppressed   atomic.Uint64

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
	s := &Service{lookup: opt.Lookup, tsLook: opt.TimeshiftLookup, now: opt.Now, bus: opt.Events, ticks: opt.Ticks}
	if s.lookup == nil {
		s.lookup = func(string) (Info, bool) { return Info{}, true }
	}
	if s.tsLook == nil {
		s.tsLook = s.lookup
	}
	if s.now == nil {
		s.now = time.Now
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
	s.streams.Store(&map[string]*outCounts{})
	s.served.Store(&map[servedKey]*servedState{})
	s.tokens, s.filled = EventBurst, now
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

// newSession returns a session of g, not yet placed.
func (s *Service) newSession(g Grant, d Detail, out int, inferred bool) *Session {
	if g.hold == (holdKey{}) {
		g.hold = s.holdOf(g.Stream, g.Output, g.Remote.Addr(), g.tag)
	}
	x := &Session{
		pending: true, inferred: inferred, authed: g.Authorized, expires: expiryNanos(g.Expires), gen: g.gen,
		served: s.servedOf(g.Served, g.Timeshift),
		svc:    s, clock: &s.clock, g: g, d: d, out: out, counts: s.countsOf(g.Stream), started: s.now(),
	}
	x.seen.Store(s.clock.Load())
	return x
}

// Open records a session for g and returns it. kick, which may be nil, is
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
	if out < 0 {
		return nil
	}
	x := s.newSession(g, d, out, false)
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

// promote publishes the pending x's session.started (an inferred or an
// HTTP-TS session asks the bucket first: limited) with no lock held, then
// makes it a record that every reader sees.
func (s *Service) promote(x *Session) {
	if s.pendingHook != nil {
		s.pendingHook(x)
	}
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
	x.counts[x.out].Add(1)
	s.live[x.out].Add(1)
	s.started[x.out].Add(1)
	x.sh.mu.Unlock()
}

// limited reports whether x's events take from the bucket: an inferred
// session, or an HTTP-TS one, which a client opens per GET and which no
// listener cap bounds. RTMP, RTSP and SRT sessions are bounded by their
// listeners' caps.
func (x *Session) limited() bool { return x.inferred || x.g.Output == HTTPTS }

// takeEvent takes a token from the bucket of limited sessions' events.
func (s *Service) takeEvent() bool {
	now := s.now()
	s.bucketMu.Lock()
	defer s.bucketMu.Unlock()
	if d := now.Sub(s.filled); d > 0 {
		s.tokens = min(EventBurst, s.tokens+d.Seconds()*EventRate)
		s.filled = now
	}
	if s.tokens < 1 {
		return false
	}
	s.tokens--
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
// count (its mark was set under the lock), session.ended for an announced
// session, and the kick.
func (s *Service) finish(x *Session, reason string, revoke bool) {
	if revoke {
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
// false for an unknown ID.
func (s *Service) Kick(id string) bool {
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
	x.markRevoked(Kicked)
	s.removeLocked(x)
	sh.mu.Unlock()
	s.addHold(x.g.hold, s.now())
	s.finish(x, Kicked, true)
	return true
}

// ending is a session a pass ends, and why.
type ending struct {
	x      *Session
	reason string
}

// Sweep is one sweep at now: tests call it instead of Run. It sets the
// coarse clock to now, revokes the sessions whose token expired
// (TokenExpired) or that the stream's play_auth no longer admits (Auth),
// ends the idle inferred sessions (Idle) and drops the lapsed holds. It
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
					p.pass = pass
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
}

// verdict is why the sweep ends x at at, or "". While the stream's lookup
// fails, only the idle reap applies (R-SE11). The caller holds sweepMu.
func verdict(x *Session, at int64, idle time.Duration, gen uint64) string {
	if p := x.served; p.ok {
		if x.expires != 0 && at >= x.expires {
			return TokenExpired
		}
		if p.info.PlayAuth && (!x.authed || x.gen != gen) {
			return Auth
		}
	}
	if x.inferred && at-x.seen.Load() >= int64(idle) {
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
	Stream string
	Output Output
	Limit  int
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
			if x.pending || (f.Stream != "" && x.g.Stream != f.Stream) || (f.Output != "" && x.g.Output != f.Output) {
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

// countsOf returns stream's counts, made on first use. A stream's entry
// is never removed: the names are the config's streams, which are
// bounded, and a removed entry would lose a concurrent open's count.
func (s *Service) countsOf(stream string) *outCounts {
	if c := (*s.streams.Load())[stream]; c != nil {
		return c
	}
	s.streamsMu.Lock()
	defer s.streamsMu.Unlock()
	old := *s.streams.Load()
	if c := old[stream]; c != nil {
		return c
	}
	m := make(map[string]*outCounts, len(old)+1)
	maps.Copy(m, old)
	c := &outCounts{}
	m[stream] = c
	s.streams.Store(&m)
	return c
}

// servedState is a served name, live or timeshift, and what the last
// sweep's lookup said of it. The lookup's fields are the sweep's, under
// sweepMu.
type servedState struct {
	name      string
	timeshift bool   // asked of TimeshiftLookup
	pass      uint64 // the sweep that asked; the answer is that sweep's
	info      Info
	ok        bool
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

// servedOf returns the state of a served name, live or timeshift, made on
// first use and, like countsOf's, never removed.
func (s *Service) servedOf(name string, timeshift bool) *servedState {
	k := servedKey{name: name, timeshift: timeshift}
	if p := (*s.served.Load())[k]; p != nil {
		return p
	}
	s.servedMu.Lock()
	defer s.servedMu.Unlock()
	old := *s.served.Load()
	if p := old[k]; p != nil {
		return p
	}
	m := make(map[servedKey]*servedState, len(old)+1)
	maps.Copy(m, old)
	p := &servedState{name: name, timeshift: timeshift}
	m[k] = p
	s.served.Store(&m)
	return p
}

// Counts returns the live sessions of a stream by output; outputs without
// a session are absent. It takes no shard lock.
func (s *Service) Counts(stream string) map[Output]int {
	out := map[Output]int{}
	if s == nil {
		return out
	}
	c := (*s.streams.Load())[stream]
	if c == nil {
		return out
	}
	for i, o := range Outputs {
		if n := c[i].Load(); n > 0 {
			out[o] = int(n)
		}
	}
	return out
}

// Totals returns an output's live sessions and the sessions it started
// since New, for openstreamer_output_sessions and
// openstreamer_output_sessions_started_total.
func (s *Service) Totals(out Output) (live int, started uint64) {
	i := out.index()
	if s == nil || i < 0 {
		return 0, 0
	}
	return int(s.live[i].Load()), s.started[i].Load()
}
