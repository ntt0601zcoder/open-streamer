package control

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
)

const (
	matchEvery = time.Minute       // a count of the matched events is recorded this often
	matchWait  = 120 * time.Second // an event not delivered so long after it was fed is missing
	matchKept  = 1024              // delivered events remembered: the feed's replay ring holds 256
)

// Matcher pairs the events of the feed with those of the webhook's
// deliveries, by their IDs, so that no ID reaches the ledger. It is safe
// for concurrent use.
type Matcher struct {
	clock Clock
	rec   func(soak.Record)

	mu      sync.Mutex
	fed     map[string]matchFed // fed, and not delivered yet
	got     map[string]bool     // the last matchKept delivered: whether each was fed too
	kept    [matchKept]string   // got's IDs, a ring; "" is free
	next    int                 // the oldest of kept
	matched uint64              // since the last count
}

// matchFed is an event that waits for its delivery.
type matchFed struct {
	own time.Time // the event's
	at  time.Time // when it was fed, by the matcher's clock
}

// NewMatcher returns a matcher that writes its records with rec, which is
// called from Run alone.
func NewMatcher(clock Clock, rec func(soak.Record)) *Matcher {
	return &Matcher{clock: clock, rec: rec, fed: map[string]matchFed{}, got: map[string]bool{}}
}

// Fed tells of an event of the feed, with the event's own time. An ID fed
// again, a replay after a reconnect, is the same event.
func (m *Matcher) Fed(id string, at time.Time) {
	if id == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if fed, delivered := m.got[id]; delivered {
		if !fed {
			m.got[id] = true
			m.matched++
		}
		return
	}
	if _, again := m.fed[id]; !again {
		m.fed[id] = matchFed{own: at, at: m.clock.Now()}
	}
}

// Delivered tells of an event of a verified delivery. It may come before
// Fed or after it, and more than once.
func (m *Matcher) Delivered(id string) {
	if id == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, again := m.got[id]; again {
		return
	}
	_, fed := m.fed[id]
	if fed {
		delete(m.fed, id)
		m.matched++
	}
	delete(m.got, m.kept[m.next])
	m.got[id], m.kept[m.next] = fed, id
	m.next = (m.next + 1) % matchKept
}

// Run records, once a minute, how many events were matched, and each event
// that was not delivered 120 s after it was fed, at that time. It ends with
// ctx, whose error it returns.
func (m *Matcher) Run(ctx context.Context) error {
	count := m.clock.Now().Add(matchEvery)
	for {
		now := m.clock.Now()
		if err := m.clock.Sleep(ctx, m.due(count).Sub(now)); err != nil {
			return err
		}
		now = m.clock.Now()
		for _, own := range m.missing(now) {
			m.rec(matchRecord(now, "missing", float64(own.UnixMilli())/1000))
		}
		if !now.Before(count) {
			m.mu.Lock()
			n := m.matched
			m.matched = 0
			m.mu.Unlock()
			m.rec(matchRecord(now, "delivered", float64(n)))
			count = now.Add(matchEvery)
		}
	}
}

// due is when Run has something to do: at the next count, or before it when
// an event goes missing. An event fed after this call does so later than
// the count.
func (m *Matcher) due(count time.Time) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range m.fed {
		if late := f.at.Add(matchWait); late.Before(count) {
			count = late
		}
	}
	return count
}

// missing takes out the events that are late at now, and returns their own
// times, the earliest first.
func (m *Matcher) missing(now time.Time) []time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []time.Time
	for id, f := range m.fed {
		if now.Sub(f.at) >= matchWait {
			out = append(out, f.own)
			delete(m.fed, id)
		}
	}
	slices.SortFunc(out, time.Time.Compare)
	return out
}

// matchRecord is a record of the webhook's deliveries.
func matchRecord(at time.Time, got string, value float64) soak.Record {
	return soak.Record{Kind: "event", Event: &soak.Event{
		At: at, Row: "webhook-http", Kind: "webhook", Expect: "delivered", Got: got, Value: value,
	}}
}
