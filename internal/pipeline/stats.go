package pipeline

import (
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
)

// InputState is what an input is doing, as InputStats reports it.
type InputState string

// The input states.
const (
	InputIdle    InputState = "idle"    // not open
	InputOpening InputState = "opening" // open or listening, no frame yet
	InputStandby InputState = "standby" // open and delivering, not active: a fail-back probe or a listener (one quiet for over its stall limit is opening)
	InputActive  InputState = "active"  // feeds the hub
	InputBackoff InputState = "backoff" // failed, waiting to retry
)

// MaxInputErrors is how many of its latest failures an input keeps.
const MaxInputErrors = 5

// MaxInputErrorBytes is the most bytes of a recorded failure's text, after
// Options.Scrub; a longer one is cut at a UTF-8 boundary and marked, and fits
// with its mark.
const MaxInputErrorBytes = 512

// cutMark ends a recorded failure's text that was cut.
const cutMark = "… (cut)"

// InputError is one failure of an input: when, and its text, scrubbed and
// bounded.
type InputError struct {
	At      time.Time
	Message string
}

// InputStat is one input's statistics since Run started.
type InputStat struct {
	Source        ingest.Input // the input it is of, as Sources lists it; read only
	State         InputState
	Bytes, Frames uint64 // what its readers delivered, every frame Read returned
	// IndexBytes and IndexFrames count what the inputs at this index
	// delivered while they were there. They never fall: SetSources moves an
	// input's Bytes and Frames with it, and leaves these.
	IndexBytes, IndexFrames uint64
	BitrateKbps             float64 // the rate of Bytes, kilobits per second; 0 before two samples
	Errors                  []InputError
	// Lost and Received are its open reader's loss counts; Loss reports
	// that the reader is an ingest.LossCounter that measures now.
	Lost, Received uint64
	Loss           bool
}

// bound cuts s at a UTF-8 boundary so that, with the mark of the cut, it is
// at most MaxInputErrorBytes long.
func bound(s string) string {
	if len(s) <= MaxInputErrorBytes {
		return s
	}
	return strings.ToValidUTF8(s[:MaxInputErrorBytes-len(cutMark)], "") + cutMark
}

// setState sets in's state. The Run goroutine is the only writer, so it
// reads the state without the lock.
func (p *Pipeline) setState(in *input, st InputState) {
	if in.state == st {
		return
	}
	p.mu.Lock()
	in.state = st
	p.mu.Unlock()
}

// waitStatesLocked sets the state of each pull input without an attempt
// from whether schedule retries it (reopens): one below the active input is
// not retried while that input plays, nor is one above it while it is
// pinned, so it is idle; any other waiting out its backoff (retryAt after
// now) is backoff. During a search every backoff counts, since the search
// ends. A running attempt's retryAt has passed, so an input stopped without
// a failure stays idle. Called by the Run goroutine with p.mu held, after
// the active input, the pin or the list changed.
func (p *Pipeline) waitStatesLocked(now time.Time) {
	for i, in := range p.inputs {
		if in.passive || in.a != nil {
			continue
		}
		switch {
		case p.act != nil && !p.reopens(i):
			if in.state == InputBackoff {
				in.state = InputIdle
			}
		case in.state == InputIdle && now.Before(in.retryAt):
			in.state = InputBackoff
		}
	}
}

// record keeps cause as in's latest failure, at now, scrubbed then bounded.
// Without EndOnEOF an input that ends is restarted, a looping one at every
// loop: its io.EOF is no failure, and would push the real ones out.
func (p *Pipeline) record(in *input, cause error) {
	if !p.opt.EndOnEOF && errors.Is(cause, io.EOF) {
		return
	}
	msg := cause.Error()
	if p.opt.Scrub != nil {
		msg = p.opt.Scrub(msg)
	}
	e := InputError{At: p.now(), Message: bound(msg)}
	p.mu.Lock()
	in.errs = append(in.errs, e)
	if n := len(in.errs) - MaxInputErrors; n > 0 {
		in.errs = slices.Delete(in.errs, 0, n)
	}
	p.mu.Unlock()
}

// setReader records the open reader of in, nil when none, and its stall
// limit, for InputStats.
func (p *Pipeline) setReader(in *input, r ingest.Reader, stall time.Duration) {
	p.mu.Lock()
	in.rd, in.stall = r, stall
	p.mu.Unlock()
}

// InputStats returns the statistics of each input, by Sources() index. Before
// Run every input is idle. A standby input that read no frame for over its
// stall limit up to the last Sample, and none since, is reported opening: a
// listener below the active input is not judged by a timer, so its state
// stays standby after its publisher left. It is safe from any goroutine; a
// reader's loss counts are asked after p.mu is released.
func (p *Pipeline) InputStats() []InputStat {
	p.mu.Lock()
	if p.inputs == nil {
		out := make([]InputStat, len(p.srcs))
		for i := range out {
			out[i] = InputStat{Source: p.srcs[i], State: InputIdle, Errors: []InputError{}}
		}
		p.mu.Unlock()
		return out
	}
	out := make([]InputStat, len(p.inputs))
	rds := make([]ingest.Reader, len(p.inputs))
	for i, in := range p.inputs {
		s := InputStat{Source: p.srcs[i], State: in.state, Errors: slices.Clone(in.errs)}
		if s.Errors == nil {
			s.Errors = []InputError{}
		}
		s.Bytes, s.Frames = in.count.Totals()
		at := p.indexTotalsLocked(i)
		s.IndexBytes, s.IndexFrames = at.bytes, at.frames
		if s.State == InputStandby && in.quiet && s.Frames == in.moved {
			s.State = InputOpening
		}
		if r, ok := in.bits.Rate(); ok {
			s.BitrateKbps = r / 1000
		}
		out[i], rds[i] = s, in.rd
	}
	p.mu.Unlock()
	for i, r := range rds {
		if lc, ok := r.(ingest.LossCounter); ok {
			out[i].Lost, out[i].Received, out[i].Loss = lc.Loss()
			if !out[i].Loss {
				out[i].Lost, out[i].Received = 0, 0
			}
		}
	}
	return out
}

// totals is a count of bytes and frames.
type totals struct{ bytes, frames uint64 }

// indexTotalsLocked returns what the inputs at index i delivered while they
// were there: the index's base plus the totals of the input there now, if any.
// Called with p.mu held.
func (p *Pipeline) indexTotalsLocked(i int) totals {
	var t totals
	if i < len(p.bases) {
		t = p.bases[i]
	}
	if i < len(p.inputs) {
		b, f := p.inputs[i].count.Totals()
		t.bytes, t.frames = t.bytes+b, t.frames+f
	}
	return t
}

// rebaseLocked sets the base of every index for the list next, which is
// about to replace p.inputs, so that no index's totals change. A base may
// wrap below zero: an input that moved counts from its totals at the move.
// An index without an input keeps its totals for a later one. Called by the
// Run goroutine, which alone adds to the counts, with p.mu held.
func (p *Pipeline) rebaseLocked(next []*input) {
	bases := make([]totals, max(len(p.bases), len(p.inputs), len(next)))
	for i := range bases {
		bases[i] = p.indexTotalsLocked(i)
		if i < len(next) {
			b, f := next[i].count.Totals()
			bases[i].bytes -= b
			bases[i].frames -= f
		}
	}
	p.bases = bases
}

// Sample feeds each input's rate with its total at now, and notes when its
// frames last moved (InputStats). An input added since the previous Sample
// is measured from that sample. Before Run it does nothing. One sampler
// calls it, about once a second.
func (p *Pipeline) Sample(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inputs == nil {
		return
	}
	for _, in := range p.inputs {
		if !in.seeded {
			in.seeded = true
			if p.sampled {
				in.bits.Sample(p.sampledAt, 0)
			}
		}
		b, f := in.count.Totals()
		in.bits.Sample(now, float64(b)*8)
		if f != in.moved || in.movedAt.IsZero() {
			in.moved, in.movedAt = f, now
		}
		in.quiet = now.Sub(in.movedAt) > in.stall
	}
	p.sampled, p.sampledAt = true, now
}
