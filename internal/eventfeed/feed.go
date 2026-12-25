package eventfeed

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
)

// The feed's sizes and limits (R-CN12).
const (
	Ring       = 256 // the events held for a resume
	Buffer     = 256 // the live buffer; the replay is a snapshot outside it
	MaxSubs    = 16  // subscriptions in all
	MaxPerUser = 4   // subscriptions per named user; the user "" (auth off) has no cap of its own
)

// Subscribe's errors.
var (
	ErrFull   = errors.New("eventfeed: full")
	ErrClosed = errors.New("eventfeed: closed")
)

// Reset is the first frame's Type when the resume point was not held; its ID is "" and its Data
// "{}".
const Reset events.Type = "reset"

// Frame is one frame of the feed: an event's ID, its type and its JSON. Data is shared between
// subscribers and must not be changed.
type Frame struct {
	ID   string
	Type events.Type
	Data []byte
}

// held is one event of the ring.
type held struct {
	seq   uint64
	frame Frame
}

// Feed fans the bus's events out to its subscribers and holds the last Ring for a resume.
type Feed struct {
	mu        sync.Mutex // a leaf lock: nothing else is taken while it is held
	closed    bool
	boot      string     // the boot of every held event
	ring      [Ring]held // circular: the oldest at start
	start, n  int
	evicted   uint64 // the seq of the last event pushed out of the ring, when hasEvicted
	hasEvict  bool
	subs      map[*Sub]struct{}
	perUser   map[string]int
	overflows uint64
}

// Sub is one subscription. Next, Close, the feed's Handle and the feed's Close may be called
// from different goroutines.
type Sub struct {
	f     *Feed
	user  string
	match func(events.Type) bool
	ch    chan Frame    // the live buffer; never closed
	done  chan struct{} // closed once when the sub ends: cut, Close or the feed's Close
	once  sync.Once

	mu    sync.Mutex // a leaf lock, never held with Feed.mu or while Next waits
	first []Frame    // the reset and the replay, drained before ch
}

// New returns an empty feed. It starts no goroutine.
func New() *Feed {
	return &Feed{subs: map[*Sub]struct{}{}, perUser: map[string]int{}}
}

// splitID splits an event ID at its last "-" into a boot and a decimal seq.
func splitID(id string) (boot string, seq uint64, ok bool) {
	i := strings.LastIndexByte(id, '-')
	if i < 0 {
		return "", 0, false
	}
	digits := id[i+1:]
	if digits == "" || digits[0] < '0' || digits[0] > '9' {
		return "", 0, false
	}
	seq, err := strconv.ParseUint(digits, 10, 64)
	if err != nil {
		return "", 0, false
	}
	return id[:i], seq, true
}

// at is the i-th held event, oldest first. f.mu is held.
func (f *Feed) at(i int) *held { return &f.ring[(f.start+i)%Ring] }

// hold puts an event into the ring, starting it again on a new boot. f.mu is held.
func (f *Feed) hold(boot string, seq uint64, fr Frame) {
	if boot != f.boot {
		clear(f.ring[:])
		f.boot, f.start, f.n = boot, 0, 0
		f.evicted, f.hasEvict = 0, false
	}
	if f.n < Ring {
		*f.at(f.n) = held{seq: seq, frame: fr}
		f.n++
		return
	}
	f.evicted, f.hasEvict = f.ring[f.start].seq, true
	f.ring[f.start] = held{seq: seq, frame: fr}
	f.start = (f.start + 1) % Ring
}

// Handle hands the feed one event and its JSON (the bus's handler, after the webhooks). It never
// blocks: a subscriber whose live buffer is full is cut and counted. body is copied. After Close
// it does nothing.
func (f *Feed) Handle(ev events.Event, body []byte) {
	fr := Frame{ID: ev.ID, Type: ev.Type, Data: bytes.Clone(body)}
	boot, seq, stamped := splitID(ev.ID)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	if stamped {
		f.hold(boot, seq, fr)
	}
	for s := range f.subs {
		if !s.match(fr.Type) {
			continue
		}
		select {
		case s.ch <- fr:
		default:
			// Cut: it has ended, and what its buffer holds is never delivered.
			s.end()
			f.remove(s)
			f.overflows++
		}
	}
}

// resetFrame is the frame that opens a resume the feed could not serve.
func resetFrame() Frame { return Frame{Type: Reset, Data: []byte("{}")} }

// resume is what a subscription after lastID gets before the live buffer: nothing, the reset,
// or the held events after it that match takes. f.mu is held.
func (f *Feed) resume(lastID string, match func(events.Type) bool) []Frame {
	if lastID == "" {
		return nil
	}
	boot, seq, ok := splitID(lastID)
	if !ok || f.n == 0 || boot != f.boot {
		return []Frame{resetFrame()}
	}
	// Every event handled after the last one evicted is held, so a client
	// that saw that one or later missed nothing the feed handled; a seq the
	// bus dropped (a gap) causes no reset.
	if seq > f.at(f.n-1).seq || (f.hasEvict && seq < f.evicted) {
		return []Frame{resetFrame()}
	}
	var out []Frame
	for i := range f.n {
		h := f.at(i)
		if h.seq > seq && match(h.frame.Type) {
			out = append(out, h.frame)
		}
	}
	return out
}

// Subscribe opens a subscription of user to the events match takes (every event when match is
// nil), resuming after lastID ("" for none): see the package doc. It is ErrFull beyond MaxSubs
// in all or MaxPerUser for the user, and ErrClosed after Close. The user "" is what every client
// is when auth is off: it has no per-user cap, only MaxSubs.
//
// match is called under the feed's lock, on the bus's goroutine (Handle) and in Subscribe: it
// must be pure, fast and non-blocking, and must not call the Feed or the Sub.
func (f *Feed) Subscribe(user string, match func(events.Type) bool, lastID string) (*Sub, error) {
	if match == nil {
		match = func(events.Type) bool { return true }
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.closed:
		return nil, ErrClosed
	case len(f.subs) >= MaxSubs, user != "" && f.perUser[user] >= MaxPerUser:
		return nil, ErrFull
	}
	s := &Sub{
		f:     f,
		user:  user,
		match: match,
		first: f.resume(lastID, match),
		ch:    make(chan Frame, Buffer),
		done:  make(chan struct{}),
	}
	f.subs[s] = struct{}{}
	if user != "" {
		f.perUser[user]++
	}
	return s, nil
}

// remove takes s out of the subscribers, once. f.mu is held.
func (f *Feed) remove(s *Sub) {
	if _, ok := f.subs[s]; !ok {
		return
	}
	delete(f.subs, s)
	if s.user == "" {
		return
	}
	if f.perUser[s.user]--; f.perUser[s.user] <= 0 {
		delete(f.perUser, s.user)
	}
}

// Close ends every subscription (each Next is false at once) and the feed: a later Subscribe is
// ErrClosed and a later Handle does nothing. It may be called more than once.
func (f *Feed) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	f.closed = true
	for s := range f.subs {
		s.end()
	}
	clear(f.subs)
	clear(f.perUser)
	clear(f.ring[:])
	f.start, f.n = 0, 0
	f.evicted, f.hasEvict = 0, false
}

// Collect writes the feed's two series.
func (f *Feed) Collect(w *metrics.Writer) {
	f.mu.Lock()
	subs, overflows := len(f.subs), f.overflows
	f.mu.Unlock()
	w.Gauge("openstreamer_event_feed_subscribers", "Open subscriptions to the live event feed.", float64(subs))
	w.Counter("openstreamer_event_feed_overflows_total",
		"Event feed subscriptions cut because their live buffer was full.", float64(overflows))
}

// subscriberCount is the number of open subscriptions (tests).
func (f *Feed) subscriberCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.subs)
}

// overflowCount is the number of cut subscriptions (tests).
func (f *Feed) overflowCount() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.overflows
}

// end closes done, once.
func (s *Sub) end() { s.once.Do(func() { close(s.done) }) }

// Next returns the next frame: the reset, then the replay snapshot, then the live buffer. Its
// contract, which api.streamEvents relies on:
//  1. It blocks until a frame is ready, ctx is done, or the Sub has ended.
//  2. When it returns false because ctx is done, it has taken no frame: the next call with a
//     live ctx returns that frame.
//  3. Once the Sub has ended (cut as a slow consumer, the feed's Close or Close), every Next
//     returns false at once, even with a live ctx, and never returns true again; what was not
//     yet read is never delivered. While the Sub is open and ctx is live, Next never returns
//     false.
//  4. If ctx is already done when Next is called, it returns false before taking anything from
//     the snapshot or the live buffer.
//  5. Close is idempotent, and Next, Close, the feed's Handle and the feed's Close are safe to
//     call from different goroutines.
//
// A frame that arrives as ctx ends may still be returned (true): it is never lost.
func (s *Sub) Next(ctx context.Context) (Frame, bool) {
	if s.ended() || ctx.Err() != nil {
		return Frame{}, false
	}
	s.mu.Lock()
	if len(s.first) > 0 {
		fr := s.first[0]
		s.first[0] = Frame{}
		s.first = s.first[1:]
		s.mu.Unlock()
		return s.deliver(fr)
	}
	s.mu.Unlock()
	select {
	case <-s.done:
		return Frame{}, false
	case <-ctx.Done():
		return Frame{}, false
	case fr := <-s.ch:
		return s.deliver(fr)
	}
}

// deliver returns a frame Next has taken, unless the sub ended meanwhile: an end that came first
// wins (a select picks at random among ready cases), so nothing is returned after it.
func (s *Sub) deliver(fr Frame) (Frame, bool) {
	if s.ended() {
		return Frame{}, false
	}
	return fr, true
}

// ended reports whether the sub has ended.
func (s *Sub) ended() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// Close ends the subscription and frees its slot; every Next is false at once. It may be called
// more than once, and after the sub was cut or the feed closed.
func (s *Sub) Close() {
	s.end()
	s.f.mu.Lock()
	s.f.remove(s)
	s.f.mu.Unlock()
}
