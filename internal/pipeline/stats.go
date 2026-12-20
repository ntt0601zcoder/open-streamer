package pipeline

import (
	"slices"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/ingest"
)

// InputState is what an input is doing, as InputStats reports it.
type InputState string

// The input states.
const (
	InputIdle    InputState = "idle"    // not open
	InputOpening InputState = "opening" // open or listening, no frame yet
	InputStandby InputState = "standby" // open and delivering, not active: a fail-back probe or a listener
	InputActive  InputState = "active"  // feeds the hub
	InputBackoff InputState = "backoff" // failed, waiting to retry
)

// MaxInputErrors is how many of its latest failures an input keeps.
const MaxInputErrors = 5

// MaxInputErrorBytes is the most bytes of a recorded failure's text, after
// Options.Scrub; a longer one is cut there, at a UTF-8 boundary, and marked.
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
	State         InputState
	Bytes, Frames uint64  // what its readers delivered, every frame Read returned
	BitrateKbps   float64 // the rate of Bytes, kilobits per second; 0 before two samples
	Errors        []InputError
	// Lost and Received are its open reader's loss counts; Loss reports
	// that the reader is an ingest.LossCounter that measures now.
	Lost, Received uint64
	Loss           bool
}

// bound cuts s to MaxInputErrorBytes at a UTF-8 boundary and marks the cut.
func bound(s string) string {
	if len(s) <= MaxInputErrorBytes {
		return s
	}
	return strings.ToValidUTF8(s[:MaxInputErrorBytes], "") + cutMark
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

// record keeps cause as in's latest failure, at now, scrubbed then bounded.
func (p *Pipeline) record(in *input, cause error) {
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

// setReader records the open reader of in, nil when none, for InputStats.
func (p *Pipeline) setReader(in *input, r ingest.Reader) {
	p.mu.Lock()
	in.rd = r
	p.mu.Unlock()
}

// InputStats returns the statistics of each input, by Sources() index. Before
// Run every input is idle. It is safe from any goroutine; a reader's loss
// counts are asked after p.mu is released.
func (p *Pipeline) InputStats() []InputStat {
	p.mu.Lock()
	if p.inputs == nil {
		out := make([]InputStat, len(p.srcs))
		for i := range out {
			out[i] = InputStat{State: InputIdle, Errors: []InputError{}}
		}
		p.mu.Unlock()
		return out
	}
	out := make([]InputStat, len(p.inputs))
	rds := make([]ingest.Reader, len(p.inputs))
	for i, in := range p.inputs {
		s := InputStat{State: in.state, Errors: slices.Clone(in.errs)}
		if s.Errors == nil {
			s.Errors = []InputError{}
		}
		s.Bytes, s.Frames = in.count.Totals()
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

// Sample feeds each input's rate with its total at now. An input added
// since the previous Sample is measured from that sample. Before Run it does
// nothing. One sampler calls it, about once a second.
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
		b, _ := in.count.Totals()
		in.bits.Sample(now, float64(b)*8)
	}
	p.sampled, p.sampledAt = true, now
}
