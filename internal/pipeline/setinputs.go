package pipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
)

// ErrNotRunning is SetInputs' error once Run has returned.
var ErrNotRunning = errors.New("pipeline: not running")

// lastGone is Pipeline.last once SetInputs removed the input that was active
// last: the next activation is a switch, whichever input it is.
const lastGone = -2

// edit is a SetSources or an Activate request; Run answers on ans, which
// has room for it.
type edit struct {
	inputs   []ingest.Input
	activate int // the input Activate pins; -1 for a SetSources request
	ans      chan answer
}

// answer is Run's answer to an edit; already is Activate's.
type answer struct {
	already bool
	err     error
}

// SetInputs replaces the inputs, by priority, while Run runs, and returns
// once Run has applied the change (R-E3). An input that stays keeps its
// reader and its retry state; one that goes is closed before SetInputs
// returns; the hub changes epoch only if the active input goes, once, when
// its successor delivers. Event.Input and Stats.Active index the new list
// from then on. On an error nothing changed. Safe from any goroutine; a
// call made before Run waits for it.
//
// Inputs are matched by ingest.Input.SameSource, duplicates in order. With
// no input active after the change, every added input opens at once; a kept
// input that waits out a backoff still waits. The list in force again
// changes nothing.
// SetInputs is SetSources of bare URLs: on a pipeline whose inputs have
// options, it strips them, and an input that had any is reopened.
//
// Run applies the change between two of its steps, so SetInputs deadlocks
// when Run cannot go on: it must not be called from OnEvent, which runs in
// the Run goroutine, nor while holding a lock that OnEvent takes. Once Run
// has taken the request, SetInputs waits for the answer whatever ctx does:
// the wait lasts as long as closing the inputs that go, which waits for a
// pending Open to return. An Open must therefore honour its context.
func (p *Pipeline) SetInputs(ctx context.Context, urls []string) error {
	return p.SetSources(ctx, bareInputs(urls))
}

// SetSources is SetInputs for inputs with options, and works as SetInputs
// does but for the match. An input is kept when it is the SameSource as an
// old one (duplicates in order): it keeps its reader and its retry state,
// and takes the new Timeout, which applies from its next open; a running
// attempt keeps the limit it started with. An input whose program, PIDs or
// headers changed is closed and reopened. The list in force again (Equal)
// changes nothing. Its errors are SetInputs'.
func (p *Pipeline) SetSources(ctx context.Context, inputs []ingest.Input) error {
	if len(inputs) == 0 {
		return errors.New("pipeline: set inputs: no input")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	e := edit{inputs: cloneInputs(inputs), activate: -1, ans: make(chan answer, 1)}
	select {
	case <-p.done:
		return ErrNotRunning
	default:
	}
	select {
	case p.edits <- e:
	case <-ctx.Done():
		return ctx.Err()
	case <-p.done:
		return ErrNotRunning
	}
	// Run answers every request it takes before it does anything else, so
	// the answer is there even when Run has returned since.
	return (<-e.ans).err
}

// Inputs returns the URLs in force, by priority. Safe from any goroutine.
func (p *Pipeline) Inputs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.opt.Inputs)
}

// Sources returns the inputs in force, by priority, with their options; an
// input given by URL alone has none. Safe from any goroutine.
func (p *Pipeline) Sources() []ingest.Input {
	p.mu.Lock()
	defer p.mu.Unlock()
	return cloneInputs(p.srcs)
}

// setInputs applies a SetSources request in the Run goroutine. The inputs
// that go are closed first, so an added input may reuse an address; schedule
// then opens what is due. Removing the active input flushes the Clock as a
// failure does, without an event or a backoff: the next activation's Break
// is the one epoch change. The pin follows its input, and clears when it
// goes or when the edit makes it input 0 while it is active; a pending pin's
// attempt left below the active input is neither closed nor reset.
func (p *Pipeline) setInputs(ctx context.Context, srcs []ingest.Input) error {
	if slices.EqualFunc(p.srcs, srcs, ingest.Input.Equal) {
		return nil // nothing to change: a search goes on as it was
	}
	if slices.EqualFunc(p.srcs, srcs, ingest.Input.SameSource) {
		// Only timeouts changed: every input keeps its place, its attempt and
		// its retry state, and a search goes on as it was. The new timeouts
		// apply from each input's next open.
		p.mu.Lock()
		p.srcs = srcs
		p.opt.Inputs = urlsOf(srcs)
		p.mu.Unlock()
		return nil
	}
	passive := make([]bool, len(srcs))
	for i, src := range srcs {
		spec, err := p.opt.Parse(src.URL)
		if err != nil {
			return fmt.Errorf("pipeline: set inputs: parse: %w", err)
		}
		passive[i] = spec.Passive
	}
	// Match each new input, in order, to the first old entry of the same
	// source that no earlier one took. The timeout is not compared: a kept
	// input takes the new one from its next open.
	old := p.srcs
	from := make([]int, len(srcs)) // new index → old index, -1 for an added input
	to := make([]int, len(old))    // old index → new index, -1 for a removed input
	for j := range to {
		to[j] = -1
	}
	for i, u := range srcs {
		from[i] = -1
		for j, o := range old {
			if o.SameSource(u) && to[j] < 0 {
				from[i], to[j] = j, i
				break
			}
		}
	}
	for j, in := range p.inputs {
		a := in.a
		if to[j] >= 0 || a == nil {
			continue
		}
		if a == p.act {
			p.deactivate(ctx, a, false)
		}
		p.stopAttempt(a)
	}
	inputs := make([]*input, len(srcs))
	for i := range srcs {
		if j := from[i]; j >= 0 {
			inputs[i] = p.inputs[j]
			if a := inputs[i].a; a != nil {
				a.in = i
			}
			continue
		}
		inputs[i] = &input{passive: passive[i], state: InputIdle}
	}
	if p.last >= 0 {
		if p.last = to[p.last]; p.last < 0 {
			p.last = lastGone
		}
	}
	if p.pin >= 0 {
		switch p.pin = to[p.pin]; {
		case p.pin < 0:
			p.manual, p.pinBy = false, time.Time{}
		case p.pin == 0 && p.pinHolds():
			p.pin = -1 // the pinned active input is input 0 now: nothing ranks above it
		}
	}
	p.mu.Lock()
	p.pinned = p.pin
	p.rebaseLocked(inputs)
	p.inputs = inputs // with srcs, so InputStats and Sources agree
	p.srcs = srcs
	p.opt.Inputs = urlsOf(srcs)
	if p.act != nil {
		p.st.Active = p.act.in
	}
	p.waitStatesLocked(p.now())
	p.mu.Unlock()
	p.restall()
	if p.act == nil {
		// No search goes on over an edited list: every added input opens at
		// once, and the kept ones after their backoff.
		p.search = false
	} else {
		// As at an activation, for the inputs now below the active one.
		for i := p.act.in + 1; i < len(p.inputs); i++ {
			in, exempt := p.inputs[i], p.manual && i == p.pin
			switch o := in.a; {
			case o == nil:
			case in.passive:
				o.deadline = time.Time{}
				if !exempt {
					o.resetProbe()
				}
			case !exempt:
				p.stopAttempt(o)
			}
		}
	}
	p.rearm = true
	return nil
}

// restall gives each open reader the stall limit of the list in force, which
// an edit changes when it adds the first other input or takes the last one
// away. A deadline that runs under the old limit moves by the difference: it
// still counts from the last frame, and one that has passed fires at once.
func (p *Pipeline) restall() {
	for _, in := range p.inputs {
		a := in.a
		if a == nil || a.r == nil {
			continue
		}
		stall := p.readerStall(a.r)
		p.setReader(in, a.r, stall)
		cur := &a.stall
		if a == p.act {
			if a.stall > 0 {
				a.stall = stall // it was a probe
			}
			cur = &p.stall
		}
		if *cur == 0 || *cur == stall {
			// The same limit, or none yet: a is judged by its start limit.
			// One whose reader has held frames and returned none (held)
			// keeps the deadline of the old limit, so a lower limit is late
			// by the difference, once: no input is active then, and the
			// others are tried meanwhile.
			continue
		}
		if !a.deadline.IsZero() {
			a.deadline = a.deadline.Add(stall - *cur)
		}
		*cur = stall
	}
}
