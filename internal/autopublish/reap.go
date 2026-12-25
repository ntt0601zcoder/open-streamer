package autopublish

import (
	"context"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// Run reaps every ReapInterval until ctx ends. Once it returned, an SRT
// publish request is rejected at once (srt.REJ_CLOSE).
func (s *Service) Run(ctx context.Context) {
	tk := time.NewTicker(ReapInterval)
	defer tk.Stop()
	defer s.stopped.Store(true)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			s.Reap(s.now())
		}
	}
}

// Reap is one pass of the reaper over the runtime streams (R-TP10): one
// whose slot the registry retires (no publisher parked, nothing for
// IdleTimeout: Registry.Retire, atomic against an Offer) is stopped with
// stream.EndIdle. One with no slot at all (its reader never attached, or
// is between two builds) is stopped once its newest activity seen, its
// creation or its slot's last media, is older than IdleTimeout at now,
// and the registry still has no slot of it (Registry.RetireAbsent, atomic
// against an Offer, which is refused busy until the stop is done).
// Configured streams are never reaped: a slot retired for a runtime
// stream that a configured one replaced meanwhile is unretired at once
// (StopRuntime refuses to stop it).
func (s *Service) Reap(now time.Time) {
	for _, ri := range s.streams.Runtime() {
		name := ri.Name
		// Checked once more: a configured stream that replaced it since
		// the list was read must keep its slot.
		if !s.streams.IsRuntime(name) {
			continue
		}
		if s.reg.Retire(name, IdleTimeout) {
			if !s.streams.StopRuntime(name, stream.EndIdle) {
				// An apply replaced it since IsRuntime: the slot is the
				// configured stream's now.
				s.reg.Unretire(name)
			}
			continue
		}
		last, hasSlot := s.reg.LastMedia(name)
		s.mu.Lock()
		st := s.runtime[name]
		if st == nil || st.seq != ri.Seq {
			// A stream this service did not see made: its idle window
			// starts now.
			st = &rtState{seq: ri.Seq, last: now}
			s.runtime[name] = st
		}
		if hasSlot && last.After(st.last) {
			st.last = last
		}
		idle := !hasSlot && now.Sub(st.last) > IdleTimeout
		s.mu.Unlock()
		if idle && s.reg.RetireAbsent(name) {
			s.streams.StopRuntime(name, stream.EndIdle)
			s.reg.Unretire(name)
		}
	}
}

// TrackedRuntime returns how many runtime streams the reaper keeps state
// for. A stream's state goes when its end arrives with its creation
// number (RuntimeEnded), so it is 0 once every runtime stream ended.
func (s *Service) TrackedRuntime() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.runtime)
}

// RuntimeEnded is the server's stream.Env.OnRuntimeEnd: it counts the end
// of the runtime stream name of template for reason, and forgets the
// reaper's state of name when seq is that of the stream it holds (an end
// that arrives once a newer stream of the name started leaves the newer
// one's state alone).
func (s *Service) RuntimeEnded(name, template, reason string, seq uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.runtime[name]; st != nil && st.seq == seq {
		delete(s.runtime, name)
	}
	i := endIndex(reason)
	if template == "" || i < 0 {
		return
	}
	c := s.ended[template]
	if c == nil {
		c = new([numEnds]uint64)
		s.ended[template] = c
	}
	c[i]++
	s.labels[template] = struct{}{}
}
