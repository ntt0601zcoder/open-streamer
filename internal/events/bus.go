package events

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// defaultQueue is the bus's channel size when Options.Queue is 0.
const defaultQueue = 4096

// Options configures a Bus.
type Options struct {
	Queue   int                 // the channel's size; 0 means 4096
	Server  string              // the host name; "" omits the field
	Now     func() time.Time    // nil means time.Now
	Handler func(Event, []byte) // called by Run with each event and its JSON; nil drops after counting
}

// Stats are the bus's counters (R-W2).
type Stats struct {
	Published uint64 `json:"published"`
	Dropped   uint64 `json:"dropped"`
}

// Bus stamps events and hands them, in seq order, to one handler (R-W2).
type Bus struct {
	boot    string
	server  string
	now     func() time.Time
	handler func(Event, []byte)
	ch      chan Event

	mu     sync.Mutex
	seq    uint64
	closed bool

	tests     atomic.Uint64
	types     []Type
	published []atomic.Uint64
	dropped   atomic.Uint64
	running   atomic.Bool
}

// New returns a bus. It starts no goroutine: Run does.
func New(opt Options) *Bus {
	q := opt.Queue
	if q <= 0 {
		q = defaultQueue
	}
	now := opt.Now
	if now == nil {
		now = time.Now
	}
	var id [8]byte
	_, _ = rand.Read(id[:]) // never fails (crypto/rand)
	n := registered()
	types := make([]Type, n)
	regMu.RLock()
	for i := range types {
		types[i] = registry[i].typ
	}
	regMu.RUnlock()
	return &Bus{
		boot:      hex.EncodeToString(id[:]),
		server:    opt.Server,
		now:       now,
		handler:   opt.Handler,
		ch:        make(chan Event, q),
		types:     types,
		published: make([]atomic.Uint64, n),
	}
}

// validStream is s when it is "" or a valid stream name, else "".
func validStream(s string) string {
	if s == "" || spec.ValidName(s) {
		return s
	}
	return ""
}

// publish is Kind.Publish: under the mutex the closed check, the stamp and
// the non-blocking send; the counters after the unlock.
func (b *Bus) publish(idx int, typ Type, stream string, data any) {
	if stream != "" && !spec.ValidName(stream) {
		b.dropped.Add(1)
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		b.dropped.Add(1)
		return
	}
	b.seq++
	ev := Event{
		Version: Version,
		ID:      b.boot + "-" + strconv.FormatUint(b.seq, 10),
		Seq:     b.seq,
		Server:  b.server,
		Type:    typ,
		Time:    b.now().UTC(),
		Stream:  stream,
		Data:    data,
	}
	sent := true
	select {
	case b.ch <- ev:
	default:
		sent = false
	}
	b.mu.Unlock()
	b.count(idx)
	if !sent {
		b.dropped.Add(1)
	}
}

// detached is Kind.Detached.
func (b *Bus) detached(idx int, typ Type, stream string, data any) Event {
	n := b.tests.Add(1)
	b.count(idx)
	return Event{
		Version: Version,
		ID:      b.boot + "-t" + strconv.FormatUint(n, 10),
		Server:  b.server,
		Type:    typ,
		Time:    b.now().UTC(),
		Stream:  validStream(stream),
		Data:    data,
	}
}

// count adds one to idx's published counter. A kind declared after New
// (never, outside tests) has none.
func (b *Bus) count(idx int) {
	if idx < len(b.published) {
		b.published[idx].Add(1)
	}
}

// Run hands every event to the handler, in seq order, until ctx ends. It
// then closes the bus (a later Publish is dropped), hands what is queued
// to the handler without waiting for more, and returns. It runs once; a
// second call returns at once.
func (b *Bus) Run(ctx context.Context) {
	if b.running.Swap(true) {
		return
	}
	for {
		select {
		case ev := <-b.ch:
			b.handle(ev)
		case <-ctx.Done():
			b.mu.Lock()
			b.closed = true
			b.mu.Unlock()
			// Closed under the mutex: no send follows, so len is final.
			for n := len(b.ch); n > 0; n-- {
				b.handle(<-b.ch)
			}
			return
		}
	}
}

// handle encodes ev and calls the handler. An event that does not encode
// is counted dropped.
func (b *Bus) handle(ev Event) {
	if b.handler == nil {
		return
	}
	body, err := Encode(ev)
	if err != nil {
		b.dropped.Add(1)
		return
	}
	b.handler(ev, body)
}

// Stats returns the bus's counters.
func (b *Bus) Stats() Stats {
	var s Stats
	for i := range b.published {
		s.Published += b.published[i].Load()
	}
	s.Dropped = b.dropped.Load()
	return s
}

// Collect writes R-W14's two families: one published series per declared
// type, zero included, and the drops.
func (b *Bus) Collect(w *metrics.Writer) {
	for i, t := range b.types {
		w.Counter("openstreamer_events_published_total", "Events stamped by the event bus, by type.",
			float64(b.published[i].Load()), metrics.L("type", string(t)))
	}
	w.Counter("openstreamer_events_dropped_total",
		"Events the event bus dropped: its queue full, the bus stopped, or an invalid stream name.",
		float64(b.dropped.Load()))
}
