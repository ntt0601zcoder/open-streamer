package control

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

const (
	matchEvery = time.Minute       // a count of the matched events is recorded this often
	matchWait  = 120 * time.Second // an event not delivered so long after it was fed is missing
	matchHour  = time.Hour         // a count of the events left out is recorded this often
	matchKept  = 1024              // events remembered, delivered and left out: the feed's replay ring holds 256
)

// Matcher pairs the events of the feed with those of the webhook's
// deliveries, by their IDs, so that no ID reaches the ledger, and holds the
// deliveries to the target's filter of streams. It is safe for concurrent
// use.
type Matcher struct {
	clock Clock
	rec   func(soak.Record)

	mu       sync.Mutex
	fed      map[string]matchFed  // fed, and not delivered yet
	got      map[string]bool      // the last matchKept delivered: whether the feed told of each too
	gotRing  matchRing            // got's IDs
	matched  uint64               // since the last count
	left     map[string]matchLeft // the last matchKept left out, but those delivered all the same
	leftRing matchRing            // left's IDs
	leftOut  int                  // left out and not delivered, since the last hourly count
	hour     int                  // the hourly counts so far
	fileFed  uint64
}

// matchFed is an event that waits for its delivery.
type matchFed struct {
	own time.Time // the event's
	at  time.Time // when it was fed, by the matcher's clock
}

// matchLeft is an event that must not be delivered.
type matchLeft struct {
	own  time.Time // the event's
	hour int       // the hourly counts before it
}

// matchRing remembers the last matchKept IDs.
type matchRing struct {
	ids  [matchKept]string // "" is free
	next int               // the oldest
}

// put remembers id, and returns the ID that it forgets for it.
func (r *matchRing) put(id string) (old string) {
	old, r.ids[r.next] = r.ids[r.next], id
	r.next = (r.next + 1) % matchKept
	return old
}

// NewMatcher returns a matcher that writes its records with rec, which is
// called from Run, LeftOut and Delivered, so from several goroutines.
func NewMatcher(clock Clock, rec func(soak.Record)) *Matcher {
	return &Matcher{clock: clock, rec: rec, fed: map[string]matchFed{}, got: map[string]bool{}, left: map[string]matchLeft{}}
}

// Fed tells of an event of the feed, with the event's own time. An ID fed
// again, a replay after a reconnect, is the same event.
func (m *Matcher) Fed(id string, at time.Time) { m.feed(id, at, false) }

// feed is Fed; file tells that the event is one for the file target too.
func (m *Matcher) feed(id string, at time.Time, file bool) {
	if id == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	told, delivered := m.got[id]
	_, waits := m.fed[id]
	if told || waits {
		return
	}
	if file {
		m.fileFed++
	}
	if delivered {
		m.got[id] = true
		m.matched++
		return
	}
	m.fed[id] = matchFed{own: at, at: m.clock.Now()}
}

// FileFed is how many events that the file target must take the feed has told
// of, those of the streams of soak.HookFileStreams and those of no stream: a
// running total, in which a replay is the same event.
func (m *Matcher) FileFed() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fileFed
}

// LeftOut tells of an event of the feed that the HTTP target must not
// deliver, with the event's own time. One that was delivered is recorded at
// once; it is never missing. An ID told of again is the same event.
func (m *Matcher) LeftOut(id string, at time.Time) {
	if id != "" && m.leave(id, at) {
		m.stray(at)
	}
}

// leave notes an event left out, and reports whether it was delivered
// before.
func (m *Matcher) leave(id string, at time.Time) (delivered bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	told, delivered := m.got[id]
	_, again := m.left[id]
	switch {
	case told || again:
		return false
	case delivered:
		m.got[id] = true
		return true
	}
	delete(m.left, m.leftRing.put(id))
	m.left[id] = matchLeft{own: at, hour: m.hour}
	m.leftOut++
	return false
}

// Delivered tells of an event of a verified delivery. It may come before
// Fed or LeftOut or after it, and more than once. One that was left out is
// recorded at once.
func (m *Matcher) Delivered(id string) {
	if id == "" {
		return
	}
	if own, leftOut := m.deliver(id); leftOut {
		m.stray(own)
	}
}

// deliver notes a delivery. Of an event that was left out it returns the own
// time, the first time only.
func (m *Matcher) deliver(id string) (own time.Time, leftOut bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, again := m.got[id]; again {
		return time.Time{}, false
	}
	_, fed := m.fed[id]
	if fed {
		delete(m.fed, id)
		m.matched++
	}
	l, leftOut := m.left[id]
	if leftOut {
		delete(m.left, id)
		if l.hour == m.hour { // no evidence that the filter works
			m.leftOut--
		}
	}
	delete(m.got, m.gotRing.put(id))
	m.got[id] = fed || leftOut
	return l.own, leftOut
}

// stray records the delivery of an event that was left out, by its own time.
func (m *Matcher) stray(own time.Time) {
	m.rec(matchCheck(m.clock.Now(), "delivered", matchUnix(own)))
}

// Run records, once a minute, how many events were matched, and each event
// that was not delivered 120 s after it was fed, at that time. Once an hour
// it records how many events were left out as they must be, if any was. It
// ends with ctx, whose error it returns.
func (m *Matcher) Run(ctx context.Context) error {
	start := m.clock.Now()
	count, hour := start.Add(matchEvery), start.Add(matchHour)
	for {
		next := count
		if hour.Before(next) {
			next = hour
		}
		if err := m.clock.Sleep(ctx, m.due(next).Sub(m.clock.Now())); err != nil {
			return err
		}
		now := m.clock.Now()
		for _, own := range m.missing(now) {
			m.rec(matchRecord(now, "missing", matchUnix(own)))
		}
		if !now.Before(count) {
			m.mu.Lock()
			n := m.matched
			m.matched = 0
			m.mu.Unlock()
			m.rec(matchRecord(now, "delivered", float64(n)))
			count = now.Add(matchEvery)
		}
		if !now.Before(hour) {
			m.mu.Lock()
			n := m.leftOut
			m.leftOut = 0
			m.hour++
			m.mu.Unlock()
			if n > 0 {
				m.rec(matchCheck(now, "left-out", float64(n)))
			}
			hour = now.Add(matchHour)
		}
	}
}

// due is when Run has something to do: at the next count, or before it when
// an event goes missing. An event fed after this call does so later than
// the count, which is a minute away at most.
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

// matchCheck is a record of the filter of the HTTP target.
func matchCheck(at time.Time, got string, value float64) soak.Record {
	return soak.Record{Kind: "event", Event: &soak.Event{
		At: at, Row: "webhook-http", Kind: "check", Expect: "left-out", Got: got, Value: value,
	}}
}

// matchUnix is an event's own time as a record's Value, in Unix seconds.
func matchUnix(own time.Time) float64 { return float64(own.UnixMilli()) / 1000 }
