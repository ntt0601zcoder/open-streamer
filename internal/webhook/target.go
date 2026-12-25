package webhook

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
)

// sink delivers batches to one target.
type sink interface {
	deliver(ctx context.Context, batch [][]byte) error // nil or *failure; each element one encoded event
	batchMax() int
	batchWait() time.Duration
	close()
}

// failure is what a sink's deliver returns on a failure.
type failure struct {
	reason    Reason
	permanent bool  // rejected: drop the batch
	err       error // its text goes, built by errText, to last_error and the log
}

// Error returns errText of the inner error.
func (f *failure) Error() string { return errText(f.err) }

// Unwrap returns the inner error.
func (f *failure) Unwrap() error { return f.err }

// errText is the scrubbed text of err with every *url.Error replaced by
// its Err (R-W18), so no webhook URL gets in. It walks the whole tree,
// joined errors included.
func errText(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	var found []*url.Error
	urlErrors(err, &found)
	for _, ue := range found { // outermost first: an inner one's text is inside an outer one's
		inner := "unknown error"
		if ue.Err != nil {
			inner = ue.Err.Error()
		}
		s = strings.ReplaceAll(s, ue.Error(), inner)
	}
	return logging.Scrub(s)
}

// urlErrors appends every *url.Error in err's tree to out, depth first.
func urlErrors(err error, out *[]*url.Error) {
	for err != nil {
		if ue, ok := err.(*url.Error); ok {
			*out = append(*out, ue)
		}
		switch x := err.(type) {
		case interface{ Unwrap() []error }:
			for _, e := range x.Unwrap() {
				urlErrors(e, out)
			}
			return
		case interface{ Unwrap() error }:
			err = x.Unwrap()
		default:
			return
		}
	}
}

// asFailure returns err as a *failure; any other error is a transport
// failure.
func asFailure(err error) *failure {
	var f *failure
	if errors.As(err, &f) {
		if int(f.reason) >= numReasons {
			return &failure{reason: ReasonTransport, permanent: f.permanent, err: f.err}
		}
		return f
	}
	return &failure{reason: ReasonTransport, err: err}
}

// newSink returns the sink of t: an HTTP sink for a URL, a file sink inside
// root for a file.
func newSink(t Target, s *Service, root string) sink {
	if t.URL != "" {
		return newHTTPSink(t, s)
	}
	return newFileSink(root, t.File, t.MaxBytes, t.Keep, s.opt.Protected)
}

// work is a target's delivery loop (R-W12), for generation gen of e's
// queue; where is what its logs show of the target (Status.Target). It
// ends with ctx (its drain context) or, in the stop mode, when the queue
// is empty or an attempt fails. On a cancel it leaves the queue as it is:
// the pinned batch stays for the next generation, its failed attempts
// with it.
//
// A batch gets at most max_attempts attempts: after the last one fails it
// is dropped (DropAttempts), and the next batch comes after the backoff,
// which only a success resets (a worker of the next generation starts
// its own at MinBackoff). The queue keeps the tries, so a worker of
// the next generation, after an edit of max_attempts, decides with the
// new value: a head that already failed that many attempts is dropped
// without another one. A cancelled attempt is not counted.
//
// Whatever way it returns, it passes on a wakeup: the token it may have
// taken from ready can be the next generation's. A spare token is
// harmless, since every wait re-checks the queue's length.
func (s *Service) work(ctx context.Context, t Target, where string, e *entry, sk sink, gen uint64, done chan struct{}) {
	defer close(done)
	defer sk.close()
	q, c := e.q, e.c
	defer q.notify()
	bmax, bwait := max(sk.batchMax(), 1), sk.batchWait()
	limit := t.maxAttempts()
	backoff := s.opt.MinBackoff
	for {
		// 1. Wait until the queue holds an event.
		for q.len() == 0 {
			if s.isStopping() {
				return
			}
			if s.waitHook != nil {
				s.waitHook(gen)
			}
			select {
			case <-q.ready:
			case <-ctx.Done():
				return
			case <-s.stopping:
			}
		}
		// 2. The batch wait, when an event found the queue empty, whether
		// or not this worker was already waiting for it.
		if q.arrivedEmpty() && bwait > 0 && q.len() < bmax && !s.isStopping() {
			if !s.batchWait(ctx, q, bwait, bmax) {
				return
			}
		}
		// 3 and 4. Deliver the head until it is acked.
		for {
			batch, ok := q.pin(bmax, gen)
			if !ok || ctx.Err() != nil {
				return
			}
			if len(batch) == 0 {
				break
			}
			if q.headTries() >= limit { // max_attempts was lowered by an edit
				s.exhausted(t, q, c, gen)
				continue
			}
			err := sk.deliver(ctx, batch)
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				s.delivered(t, where, q, c, gen)
				backoff = s.opt.MinBackoff
				break
			}
			f := asFailure(err)
			if f.permanent {
				s.rejected(t, q, c, gen, f)
				break
			}
			if tries, live := s.failed(t, where, q, c, gen, f); live && tries >= limit {
				s.exhausted(t, q, c, gen)
			} else {
				q.unpin(gen)
			}
			if s.isStopping() {
				return
			}
			select {
			case <-s.opt.After(backoff):
			case <-ctx.Done():
				return
			case <-s.stopping:
			}
			backoff = min(2*backoff, s.opt.MaxBackoff)
		}
	}
}

// batchWait waits d, ended early when the queue holds bmax events or the
// stop begins. It is false when ctx ended.
func (s *Service) batchWait(ctx context.Context, q *queue, d time.Duration, bmax int) bool {
	timer := s.opt.After(d)
	for {
		select {
		case <-timer:
			return true
		case <-s.stopping:
			return true
		case <-ctx.Done():
			return false
		case <-q.ready:
			if q.len() >= bmax {
				return true
			}
		}
	}
}

// delivered acks the batch and counts it.
func (s *Service) delivered(t Target, where string, q *queue, c *counters, gen uint64) {
	n, ok := q.ack(gen)
	if !ok {
		return
	}
	now := s.opt.Now().UTC()
	c.lastDelivered.Store(&now) // before the count: a reader that sees the count sees the time
	c.delivered.Add(uint64(n))
	if c.failing.Swap(false) {
		attrs := []any{"target", t.Name, "origin", where}
		if le := c.lastErr.Load(); le != nil {
			attrs = append(attrs, "after", le.text)
		}
		s.log.Info("webhook: target recovered", attrs...)
	}
}

// rejected counts the failed attempt, acks the batch and counts it dropped.
func (s *Service) rejected(t Target, q *queue, c *counters, gen uint64, f *failure) {
	if !s.record(q, c, gen, f) {
		return
	}
	if n, ok := q.ack(gen); ok && n > 0 {
		s.dropped(t.Name, c, DropRejected, n)
	}
}

// exhausted drops the pinned batch, which had its last attempt, and
// counts it.
func (s *Service) exhausted(t Target, q *queue, c *counters, gen uint64) {
	if n, ok := q.ack(gen); ok && n > 0 {
		s.dropped(t.Name, c, DropAttempts, n)
	}
}

// failed counts a retryable failure, as a failed attempt of the pinned
// batch, and logs the move from delivering to failing. It returns the
// batch's failed attempts so far; live is false when gen is no longer the
// queue's, and nothing was counted.
func (s *Service) failed(t Target, where string, q *queue, c *counters, gen uint64, f *failure) (tries int, live bool) {
	tries, live = q.fail(gen, s.count(c, f))
	if !live {
		return 0, false
	}
	if !c.failing.Swap(true) {
		s.log.Warn("webhook: target failing", "target", t.Name, "origin", where,
			"reason", f.reason.String(), "error", f.Error())
	}
	return tries, true
}

// record counts f and keeps its text, when gen is still the queue's.
func (s *Service) record(q *queue, c *counters, gen uint64, f *failure) bool {
	return q.live(gen, s.count(c, f))
}

// count returns the counting of f: its text kept, then its reason
// counted.
func (s *Service) count(c *counters, f *failure) func() {
	le := &lastError{text: f.Error(), at: s.opt.Now().UTC()}
	return func() {
		c.lastErr.Store(le) // before the count: a reader that sees the count sees the text
		c.failures[f.reason].Add(1)
	}
}
