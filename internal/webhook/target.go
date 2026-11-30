package webhook

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/logging"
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

// newSink returns the sink of t: an HTTP sink for a URL. Task 6 adds the
// file sink.
func newSink(t Target, s *Service, root string) sink {
	if t.URL != "" {
		return newHTTPSink(t, s)
	}
	_ = root
	return noFileSink{}
}

// noFileSink fails every delivery: the file sink is Task 6's.
type noFileSink struct{}

func (noFileSink) deliver(context.Context, [][]byte) error {
	return &failure{reason: ReasonFile, err: errors.New("webhook: file: file targets are not available")}
}
func (noFileSink) batchMax() int            { return 1000 }
func (noFileSink) batchWait() time.Duration { return 0 }
func (noFileSink) close()                   {}

// work is a target's delivery loop (R-W12), for generation gen of e's
// queue; fresh is true for a queue made for a new name. It ends with ctx
// (its drain context) or, in the stop mode, when the queue is empty or an
// attempt fails. On a cancel it leaves the queue as it is: the pinned
// batch stays for the next generation.
//
// Whatever way it returns, it passes on a wakeup: the token it may have
// taken from ready can be the next generation's. A spare token is
// harmless, since every wait re-checks the queue's length.
func (s *Service) work(ctx context.Context, t Target, e *entry, sk sink, gen uint64, fresh bool, done chan struct{}) {
	defer close(done)
	defer sk.close()
	q, c := e.q, e.c
	defer q.notify()
	bmax, bwait := max(sk.batchMax(), 1), sk.batchWait()
	backoff := s.opt.MinBackoff
	for {
		// 1. Wait until the queue holds an event. A new name's queue counts
		// as empty before its first events, whether or not the worker
		// started before they came.
		waited := fresh
		fresh = false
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
			waited = true
		}
		// 2. The batch wait, when the worker woke from an empty queue.
		if waited && bwait > 0 && q.len() < bmax && !s.isStopping() {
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
			err := sk.deliver(ctx, batch)
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				s.delivered(t, q, c, gen)
				backoff = s.opt.MinBackoff
				break
			}
			f := asFailure(err)
			if f.permanent {
				s.rejected(t, q, c, gen, f)
				break
			}
			s.failed(t, q, c, gen, f)
			q.unpin(gen)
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
func (s *Service) delivered(t Target, q *queue, c *counters, gen uint64) {
	n, ok := q.ack(gen)
	if !ok {
		return
	}
	now := s.opt.Now().UTC()
	c.lastDelivered.Store(&now) // before the count: a reader that sees the count sees the time
	c.delivered.Add(uint64(n))
	if c.failing.Swap(false) {
		attrs := []any{"target", t.Name, "origin", origin(&t)}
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

// failed counts a retryable failure and logs the move from delivering to
// failing.
func (s *Service) failed(t Target, q *queue, c *counters, gen uint64, f *failure) {
	if !s.record(q, c, gen, f) {
		return
	}
	if !c.failing.Swap(true) {
		s.log.Warn("webhook: target failing", "target", t.Name, "origin", origin(&t),
			"reason", f.reason.String(), "error", f.Error())
	}
}

// record counts f and keeps its text, when gen is still the queue's.
func (s *Service) record(q *queue, c *counters, gen uint64, f *failure) bool {
	le := &lastError{text: f.Error(), at: s.opt.Now().UTC()}
	return q.live(gen, func() {
		c.lastErr.Store(le) // before the count: a reader that sees the count sees the text
		c.failures[f.reason].Add(1)
	})
}

// origin is what the log shows of a target: its URL's origin, or nothing
// for a file target.
func origin(t *Target) string {
	if t.URL != "" {
		return Origin(t.URL)
	}
	return ""
}
