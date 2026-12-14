package webhook

import (
	"sync"
	"sync/atomic"
)

// queue is one target's FIFO of encoded events (R-W11). It belongs to the
// target's name and outlives its workers: each worker holds a generation,
// and pin, ack and unpin from any other generation change nothing. The
// mutex is held only for slice work, never across a wait.
type queue struct {
	mu       sync.Mutex
	items    [][]byte
	pinned   int    // the head events in flight
	gen      uint64 // the generation of the worker in charge
	limit    int
	closed   bool
	closedAs Drop // why a push to the closed queue is refused
	empty    bool // a push found the queue empty since the worker last took this
	tries    int  // the failed attempts of the head batch
	tried    int  // that batch's size: a retry pins no more than it

	n     atomic.Int64  // len(items), for Status and Collect without the mutex
	ready chan struct{} // one slot: an event was pushed
}

// newQueue returns an open queue of at most limit events.
func newQueue(limit int) *queue {
	return &queue{limit: max(limit, 1), ready: make(chan struct{}, 1)}
}

// push appends b. When the queue is full it drops the oldest events not in
// flight, or b itself when every queued event is in flight, and returns how
// many it dropped (b included). queued is false when b was not queued: why
// is DropOverflow for a full queue, or what closed a closed one.
func (q *queue) push(b []byte) (overflow int, queued bool, why Drop) {
	q.mu.Lock()
	if q.closed {
		why = q.closedAs
		q.mu.Unlock()
		return 0, false, why
	}
	overflow = q.trimLocked(q.limit - 1)
	if len(q.items) >= q.limit {
		q.mu.Unlock()
		return overflow + 1, false, DropOverflow
	}
	if len(q.items) == 0 {
		q.empty = true
	}
	q.items = append(q.items, b)
	q.n.Store(int64(len(q.items)))
	q.mu.Unlock()
	q.notify()
	return overflow, true, 0
}

// arrivedEmpty reports whether a push found the queue empty since the last
// call, and clears it: R-W12's "the queue was empty before this event".
func (q *queue) arrivedEmpty() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	was := q.empty
	q.empty = false
	return was
}

// trimLocked drops the oldest events not in flight until at most keep are
// queued or every one left is in flight, and returns how many it dropped.
func (q *queue) trimLocked(keep int) int {
	drop := min(len(q.items)-keep, len(q.items)-q.pinned)
	if drop <= 0 {
		return 0
	}
	for i := q.pinned; i < q.pinned+drop; i++ {
		q.items[i] = nil
	}
	if q.pinned == 0 && q.tries > 0 {
		// The head batch lost its oldest events; the rest keep its tries.
		q.tried -= min(drop, q.tried)
		if q.tried == 0 {
			q.tries = 0
		}
	}
	q.items = append(q.items[:q.pinned], q.items[q.pinned+drop:]...)
	q.n.Store(int64(len(q.items)))
	return drop
}

// notify wakes the worker waiting on ready, if any.
func (q *queue) notify() {
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

// len returns the number of queued events, the pinned batch included.
func (q *queue) len() int { return int(q.n.Load()) }

// pin marks up to n head events as in flight and returns them, for the
// worker of generation gen. A pinned batch left by an earlier generation
// is taken over: the head is the same. A batch that failed an attempt is
// retried as it was, never with more events, so its tries are its own.
// ok is false for a stale generation or a closed queue.
func (q *queue) pin(n int, gen uint64) (batch [][]byte, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || gen != q.gen {
		return nil, false
	}
	n = max(n, 1)
	if q.tries > 0 {
		n = min(n, q.tried)
	}
	q.pinned = min(n, len(q.items))
	return append([][]byte(nil), q.items[:q.pinned]...), true
}

// ack removes the pinned batch and returns its size. An ack of a stale
// generation is ignored (ok false), so its batch counts as not acked.
func (q *queue) ack(gen uint64) (n int, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || gen != q.gen {
		return 0, false
	}
	n = q.pinned
	for i := range n {
		q.items[i] = nil
	}
	q.items = q.items[n:]
	q.pinned, q.tries, q.tried = 0, 0, 0
	q.n.Store(int64(len(q.items)))
	return n, true
}

// fail runs fn under the mutex and counts a failed attempt of the pinned
// batch, when gen is the queue's generation and the queue is open. It
// returns the batch's failed attempts so far; ok is false when it did not
// run. fn does atomic work only.
func (q *queue) fail(gen uint64, fn func()) (tries int, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || gen != q.gen {
		return 0, false
	}
	fn()
	q.tries++
	q.tried = q.pinned
	return q.tries, true
}

// headTries returns the failed attempts of the head batch.
func (q *queue) headTries() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.tries
}

// unpin leaves the pinned batch at the head, no longer in flight.
func (q *queue) unpin(gen uint64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if gen == q.gen {
		q.pinned = 0
	}
}

// live runs fn under the mutex when gen is the queue's generation and the
// queue is open, and reports whether it ran. fn does atomic work only.
func (q *queue) live(gen uint64, fn func()) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || gen != q.gen {
		return false
	}
	fn()
	return true
}

// bump starts the next generation and returns it.
func (q *queue) bump() uint64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.gen++
	return q.gen
}

// resize sets the limit and drops the oldest events not in flight beyond
// it; it returns how many it dropped.
func (q *queue) resize(limit int) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.limit = max(limit, 1)
	return q.trimLocked(q.limit)
}

// close bumps the generation, closes the queue for the reason why, empties
// it and returns how many events it held. A second close returns 0.
func (q *queue) close(why Drop) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.gen++
	if q.closed {
		return 0
	}
	q.closed, q.closedAs = true, why
	n := len(q.items)
	q.items, q.pinned, q.tries, q.tried = nil, 0, 0, 0
	q.n.Store(0)
	return n
}
