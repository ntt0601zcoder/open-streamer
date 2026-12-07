package eventfeed

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"

	"github.com/ntt0601zcoder/open-streamer/internal/events"
	"github.com/ntt0601zcoder/open-streamer/internal/metrics"
)

// The feed's sizes and limits (R-CN12).
const (
	Ring       = 256 // the events held for a resume
	Buffer     = 256 // the live buffer; the replay is a snapshot outside it
	MaxSubs    = 16  // subscriptions in all
	MaxPerUser = 4   // subscriptions per user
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
	subs      map[*Sub]struct{}
	perUser   map[string]int
	overflows uint64
}

// Sub is one subscription. Next is called from one goroutine at a time; Close from any.
type Sub struct {
	f     *Feed
	user  string
	match func(events.Type) bool
	first []Frame       // the reset and the replay, drained before ch; Next's alone
	ch    chan Frame    // the live buffer; closed when the sub is cut
	done  chan struct{} // closed by Close or the feed's Close: Next is false at once
	once  sync.Once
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
	}
	if f.n < Ring {
		*f.at(f.n) = held{seq: seq, frame: fr}
		f.n++
		return
	}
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
			// Cut: its Next reads what the buffer took, then is false.
			close(s.ch)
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
	oldest, newest := f.at(0).seq, f.at(f.n-1).seq
	if seq > newest || seq+1 < oldest {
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
// in all or MaxPerUser for the user, and ErrClosed after Close.
func (f *Feed) Subscribe(user string, match func(events.Type) bool, lastID string) (*Sub, error) {
	if match == nil {
		match = func(events.Type) bool { return true }
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.closed:
		return nil, ErrClosed
	case len(f.subs) >= MaxSubs, f.perUser[user] >= MaxPerUser:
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
	f.perUser[user]++
	return s, nil
}

// remove takes s out of the subscribers, once. f.mu is held.
func (f *Feed) remove(s *Sub) {
	if _, ok := f.subs[s]; !ok {
		return
	}
	delete(f.subs, s)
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

// Next returns the next frame: the reset, then the replay snapshot, then the live buffer,
// waiting for one. It is false in two cases:
//   - ctx has ended. No frame is consumed: one that was pending stays for the next Next on a
//     live context, so a frame is never dropped while the subscription is live.
//   - The subscription has ended: closed, or the feed closed, at once, with any frame not yet
//     read never delivered; cut as a slow consumer, once it has read what its buffer took. From
//     then on Next is false at once, even on a live context.
//
// A ctx that ends while a frame arrives may still return that frame.
func (s *Sub) Next(ctx context.Context) (Frame, bool) {
	select {
	case <-s.done:
		return Frame{}, false
	default:
	}
	if ctx.Err() != nil {
		return Frame{}, false
	}
	if len(s.first) > 0 {
		fr := s.first[0]
		s.first[0] = Frame{}
		s.first = s.first[1:]
		return fr, true
	}
	select {
	case <-s.done:
		return Frame{}, false
	case <-ctx.Done():
		return Frame{}, false
	case fr, ok := <-s.ch:
		return fr, ok
	}
}

// Close ends the subscription and frees its slot; Next is false at once. It may be called more
// than once, and after the sub was cut or the feed closed.
func (s *Sub) Close() {
	s.end()
	s.f.mu.Lock()
	s.f.remove(s)
	s.f.mu.Unlock()
}
