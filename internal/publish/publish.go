package publish

import (
	"context"
	"errors"
	"sync"
	"time"
)

// The registry's limits.
const (
	// TakeoverIdle is how long a current publisher must have sent nothing
	// before a newer one replaces it.
	TakeoverIdle = 2 * time.Second
	// ParkTimeout is how long a freshly offered publisher waits for a reader.
	ParkTimeout = 5 * time.Second
	// ReparkTimeout is how long a publisher whose reader closed waits for the
	// next reader of its name (a rebuild).
	ReparkTimeout = 15 * time.Second
)

// Errors of the registry. None carries a name, a path or a token.
var (
	ErrAttached = errors.New("publish: the stream already has a reader")
	ErrBusy     = errors.New("publish: the stream has a live publisher")
	ErrNoReader = errors.New("publish: no reader took the publisher")
	ErrClosed   = errors.New("publish: closed")
)

// OfferInfo is what the registry knows of a publisher's grant.
type OfferInfo struct {
	Authorized bool
	TokenID    string // "" without a token or without an id
}

// stopper is a timer's Stop.
type stopper interface{ Stop() bool }

// parkTimer is one park's timer; an entry's timer field names the live one.
type parkTimer struct{ t stopper }

// Registry holds the server's slots, by stream name. Its methods are safe
// from any goroutine.
type Registry struct {
	now       func() time.Time
	afterFunc func(d time.Duration, f func()) stopper

	mu       sync.Mutex // guards the fields below and every entry's fields
	slots    map[string]*entry
	closed   bool
	onExpire func(name string, p Publisher)
	timers   int // park timers created and neither stopped nor fired
}

// entry is one name's state.
type entry struct {
	name    string
	reader  *Slot          // the attached reader; nil none
	parked  chan Publisher // capacity 1: cur, while it waits for a reader's Next
	cur     Publisher      // the newest accepted publisher, parked or taken; nil none
	info    OfferInfo      // cur's
	offered time.Time      // when cur was offered
	isPark  bool           // cur is in parked
	taken   bool           // cur was given to a reader: the next one takes it over
	repark  bool           // cur's park began when a reader closed (a rebuild): ReparkTimeout
	timer   *parkTimer
	retired bool
	held    bool      // made retired by RetireAbsent: kept without reader or publisher until Unretire
	last    time.Time // the newest activity of the earlier publishers, or the entry's creation
}

// NewRegistry returns an empty registry; nil now: time.Now.
func NewRegistry(now func() time.Time) *Registry {
	if now == nil {
		now = time.Now
	}
	return &Registry{
		now: now,
		afterFunc: func(d time.Duration, f func()) stopper {
			return time.AfterFunc(d, f)
		},
		slots: map[string]*entry{},
	}
}

// OnExpire sets f, called outside the lock for each parked publisher closed
// at its park timeout (its Next then returns ErrNoReader).
func (r *Registry) OnExpire(f func(name string, p Publisher)) {
	r.mu.Lock()
	r.onExpire = f
	r.mu.Unlock()
}

// Attach makes the caller the reader of name; a second reader gets
// ErrAttached until the first closes, and every Attach after Close gets
// ErrClosed. requireAuth: the reader takes no publisher offered
// unauthorized.
func (r *Registry) Attach(name string, requireAuth bool) (*Slot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, ErrClosed
	}
	e := r.entry(name)
	if e.reader != nil {
		return nil, ErrAttached
	}
	s := &Slot{r: r, e: e, requireAuth: requireAuth, stop: make(chan struct{})}
	e.reader = s
	r.stopTimer(e)
	return s, nil
}

// Offer gives p to name's slot and returns at once. ErrBusy: the current
// publisher sent (or was offered) within TakeoverIdle, a publisher is
// parked (unless p's grant is authorized with the parked one's non-empty
// token ID: p replaces it), or the slot was retired. ErrClosed: the
// registry is closed. Either refuses p, which the caller closes. Otherwise
// the current publisher, if any, is closed, and p waits for the reader's
// Next, or, without a reader, parks for ParkTimeout (ReparkTimeout when it
// replaced a publisher parked by a reader that closed: the rebuild goes on).
func (r *Registry) Offer(name string, p Publisher, info OfferInfo) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return ErrClosed
	}
	e := r.entry(name)
	toClose := r.reap(e)
	err := r.offer(e, p, info, &toClose)
	r.prune(e)
	r.mu.Unlock()
	closeAll(toClose)
	return err
}

func (r *Registry) offer(e *entry, p Publisher, info OfferInfo, toClose *[]Publisher) error {
	if e.retired {
		return ErrBusy
	}
	repark := false
	if e.cur != nil {
		switch {
		case e.isPark && info.Authorized && info.TokenID != "" && info.TokenID == e.info.TokenID:
			repark = e.repark
		case e.isPark:
			return ErrBusy
		case r.now().Sub(activity(e)) < TakeoverIdle:
			return ErrBusy
		}
		*toClose = append(*toClose, r.drop(e))
	}
	e.cur, e.info, e.offered, e.taken, e.repark = p, info, r.now(), false, repark
	e.parked <- p // empty: only cur is ever in it
	e.isPark = true
	if e.reader == nil {
		r.startTimer(e, parkTimeout(repark))
	}
	return nil
}

// Busy reports whether an Offer for name would be refused for a live
// publisher: the current one sent (or was offered) within TakeoverIdle by
// the registry's clock, a publisher is parked, or the slot was retired. A
// same-token-ID offer may still replace a parked publisher.
func (r *Registry) Busy(name string) bool {
	r.mu.Lock()
	e, ok := r.slots[name]
	if !ok {
		r.mu.Unlock()
		return false
	}
	toClose := r.reap(e)
	busy := e.retired || e.cur != nil && (e.isPark || r.now().Sub(activity(e)) < TakeoverIdle)
	r.prune(e)
	r.mu.Unlock()
	closeAll(toClose)
	return busy
}

// Retire is the reaper's atomic idle test-and-set: true when name has a
// slot, no publisher is parked and the newest unit (or offer, or the slot's
// creation) is older than idle. A retired slot refuses offers (ErrBusy) and
// closes, rather than re-parks, its current publisher when its reader
// closes.
func (r *Registry) Retire(name string, idle time.Duration) bool {
	r.mu.Lock()
	e, ok := r.slots[name]
	if !ok {
		r.mu.Unlock()
		return false
	}
	toClose := r.reap(e)
	retire := (e.cur == nil || !e.isPark) && r.now().Sub(lastOf(e)) > idle
	if retire {
		e.retired = true
	}
	r.prune(e)
	r.mu.Unlock()
	closeAll(toClose)
	return retire
}

// RetireAbsent is the reaper's atomic test-and-set for a name it found
// with no slot (its reader never attached, or is between two builds) and
// judged idle: true when name still has no slot, and then a retired slot
// is made, kept without reader or publisher, that refuses every offer
// (ErrBusy) until Unretire, so that no publisher is parked into the stream
// the reaper stops. false: a slot exists now (an offer or a reader came),
// for Retire to judge. A closed registry refuses every offer already: true.
func (r *Registry) RetireAbsent(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return true
	}
	if _, ok := r.slots[name]; ok {
		return false
	}
	e := r.entry(name)
	e.retired, e.held = true, true
	return true
}

// Unretire clears name's retire mark, Retire's or RetireAbsent's: the
// reaper calls it when the stream it retired the slot for was not its to
// stop (StopRuntime found it replaced by a configured stream, whose reader
// the slot now serves), and after it stopped one RetireAbsent retired. A
// slot RetireAbsent made then goes once it has neither reader nor
// publisher.
func (r *Registry) Unretire(name string) {
	r.mu.Lock()
	e, ok := r.slots[name]
	if !ok {
		r.mu.Unlock()
		return
	}
	toClose := r.reap(e)
	e.retired, e.held = false, false
	r.prune(e)
	r.mu.Unlock()
	closeAll(toClose)
}

// LastMedia is the newest unit (or offer, or the slot's creation) of name's
// slot; false: no slot.
func (r *Registry) LastMedia(name string) (time.Time, bool) {
	r.mu.Lock()
	e, ok := r.slots[name]
	if !ok {
		r.mu.Unlock()
		return time.Time{}, false
	}
	toClose := r.reap(e)
	last := lastOf(e)
	r.prune(e)
	r.mu.Unlock()
	closeAll(toClose)
	return last, true
}

// Close closes every parked publisher and stops its timer; later Offers and
// Attaches return ErrClosed. A publisher a reader holds stays its own until
// that reader closes, which then closes it rather than re-parks it.
func (r *Registry) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	var toClose []Publisher
	for _, e := range r.slots {
		if e.cur != nil && e.isPark {
			toClose = append(toClose, r.drop(e))
		}
		r.stopTimer(e)
		r.prune(e)
	}
	r.mu.Unlock()
	closeAll(toClose)
}

// entry returns name's entry, created if needed. Under r.mu.
func (r *Registry) entry(name string) *entry {
	e, ok := r.slots[name]
	if !ok {
		e = &entry{name: name, parked: make(chan Publisher, 1), last: r.now()}
		r.slots[name] = e
	}
	return e
}

// prune removes e once it has neither reader nor publisher, unless
// RetireAbsent holds it. Under r.mu.
func (r *Registry) prune(e *entry) {
	if e.reader == nil && e.cur == nil && !e.held && r.slots[e.name] == e {
		r.stopTimer(e)
		delete(r.slots, e.name)
	}
}

// reap drops e's current publisher once its pump has ended: it stops being
// current, and is closed (by the caller, outside the lock) to release its
// transport. Under r.mu.
func (r *Registry) reap(e *entry) []Publisher {
	if e.cur != nil && isClosed(e.cur.Done()) {
		return []Publisher{r.drop(e)}
	}
	return nil
}

// drop removes e's current publisher, from parked too, and returns it.
// Under r.mu.
func (r *Registry) drop(e *entry) Publisher {
	p := e.cur
	if e.isPark {
		select {
		case <-e.parked:
		default: // a Next took it and will find it is no longer current
		}
	}
	e.last = lastOf(e)
	e.cur, e.isPark, e.taken, e.repark, e.info = nil, false, false, false, OfferInfo{}
	r.stopTimer(e)
	return p
}

// activity is when cur last sent, or was offered if later. Under r.mu.
func activity(e *entry) time.Time {
	t := e.offered
	if lu := e.cur.LastUnit(); lu.After(t) {
		t = lu
	}
	return t
}

// lastOf is e's newest activity. Under r.mu.
func lastOf(e *entry) time.Time {
	last := e.last
	if e.cur != nil {
		if a := activity(e); a.After(last) {
			last = a
		}
	}
	return last
}

// parkTimeout is a park's length: ReparkTimeout for one a closing reader
// began (a rebuild), ParkTimeout for a fresh offer.
func parkTimeout(repark bool) time.Duration {
	if repark {
		return ReparkTimeout
	}
	return ParkTimeout
}

// startTimer (re)starts e's park timer. Under r.mu.
func (r *Registry) startTimer(e *entry, d time.Duration) {
	r.stopTimer(e)
	pt := &parkTimer{}
	r.timers++
	e.timer = pt
	pt.t = r.afterFunc(d, func() { r.expire(e, pt) })
}

// stopTimer stops e's park timer. A timer that already fired is counted
// down by its own expire. Under r.mu.
func (r *Registry) stopTimer(e *entry) {
	if e.timer == nil {
		return
	}
	if e.timer.t.Stop() {
		r.timers--
	}
	e.timer = nil
}

// expire ends a park: the publisher is closed with ErrNoReader and reported
// to OnExpire, both outside the lock.
func (r *Registry) expire(e *entry, pt *parkTimer) {
	r.mu.Lock()
	r.timers--
	if e.timer != pt {
		r.mu.Unlock()
		return
	}
	e.timer = nil
	if e.cur == nil || !e.isPark {
		r.mu.Unlock()
		return
	}
	p := r.drop(e)
	r.prune(e)
	f := r.onExpire
	r.mu.Unlock()
	if c, ok := p.(pub); ok {
		c.closeWith(ErrNoReader)
	} else {
		_ = p.Close()
	}
	if f != nil {
		f(e.name, p)
	}
}

// closeAll closes ps; never under r.mu.
func closeAll(ps []Publisher) {
	for _, p := range ps {
		_ = p.Close()
	}
}

// Slot is one reader's attachment to a name.
type Slot struct {
	r           *Registry
	e           *entry
	requireAuth bool
	stop        chan struct{} // closed by Close
	closed      bool          // under r.mu
}

// Next returns the parked or next publisher of the slot's name, a handle
// whose Next stops at the slot's Close. A publisher another reader had
// before is handed over: an RTMP one first replays its codec
// configuration, a TS or RTP one drops what it queued and starts with
// Resync. A publisher offered unauthorized is closed instead when the slot
// requires auth, and Next waits for the next. ctx.Err() or ErrClosed (the
// slot closed) otherwise. Close on the handle closes the publisher; a reader
// that only stops (a rebuild) closes its Slot instead, which re-parks it.
func (s *Slot) Next(ctx context.Context) (Publisher, error) {
	r, e := s.r, s.e
	for {
		select {
		case p := <-e.parked:
			got, ok := s.take(p)
			if ok {
				return got, nil
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.stop:
			return nil, ErrClosed
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r.mu.Lock()
		closed := s.closed
		r.mu.Unlock()
		if closed {
			return nil, ErrClosed
		}
	}
}

// take decides what Next does with p, received from parked.
func (s *Slot) take(p Publisher) (Publisher, bool) {
	r, e := s.r, s.e
	r.mu.Lock()
	if e.cur != p || !e.isPark {
		r.mu.Unlock() // replaced or expired meanwhile: its replacer closes it
		return nil, false
	}
	if s.closed {
		e.parked <- p // the slot closed meanwhile, and its Close parked p
		r.mu.Unlock()
		return nil, false
	}
	e.isPark, e.repark = false, false
	if s.requireAuth && !e.info.Authorized {
		p = r.drop(e)
		r.mu.Unlock()
		_ = p.Close()
		return nil, false
	}
	handOver := e.taken
	e.taken = true
	got := p
	if c, ok := p.(pub); ok {
		l := &lease{stop: s.stop}
		c.attach(l, handOver)
		got = &handle{pub: c, l: l}
	}
	r.mu.Unlock()
	return got, true
}

// Close detaches the reader and ends a pending or later Next of the slot or
// of a publisher it returned (ErrClosed). The current publisher, taken or
// still waiting for this reader's Next, is re-parked for ReparkTimeout for
// the next reader of the name, or closed instead when the slot was retired
// or the registry closed. Idempotent.
func (s *Slot) Close() {
	r, e := s.r, s.e
	r.mu.Lock()
	if s.closed {
		r.mu.Unlock()
		return
	}
	s.closed = true
	close(s.stop)
	if e.reader == s {
		e.reader = nil
	}
	toClose := r.reap(e)
	if e.cur != nil {
		switch {
		case r.closed || e.retired:
			toClose = append(toClose, r.drop(e))
		default:
			if !e.isPark {
				e.parked <- e.cur // empty: cur was taken
				e.isPark = true
			}
			e.repark = true
			r.startTimer(e, ReparkTimeout)
		}
	}
	r.prune(e)
	r.mu.Unlock()
	closeAll(toClose)
}
