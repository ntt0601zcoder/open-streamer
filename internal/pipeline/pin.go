package pipeline

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrNoInput is Activate's error for an index that names no input.
var ErrNoInput = errors.New("pipeline: no such input")

// SwitchReason says why a switching activation (Event.Switched) happened.
type SwitchReason string

// The reasons of a switch.
const (
	ReasonFailover SwitchReason = "failover" // the active input failed and another took over
	ReasonFailback SwitchReason = "failback" // a higher-priority probe took over
	ReasonManual   SwitchReason = "manual"   // Activate pinned the input
	ReasonEdit     SwitchReason = "edit"     // SetSources removed the input that was active
)

// Activate makes input in the active input at its next video key (any
// frame when it maps no video), through the fail-back path, and pins it:
// while it is pinned and active, the inputs above it are not probed and no
// automatic fail-back happens. The pin clears when the input fails, before
// or after it became active, and once input 0 is active, since no input
// ranks above it. already reports that in was active when Run took the
// request; the pin is then in force at once.
//
// A pinned input that is not active yet is judged by its own limits, as
// any attempt of its kind and rank, and by the switch deadline, its start
// limit plus StallTimeout from the request: the first one reached fails it
// (EventFailed), and the active input goes on. Activating another input
// moves the pin.
//
// The errors are ErrNoInput, ErrNotRunning once Run has returned, and
// ctx's. Safe from any goroutine; a call made before Run waits for it. As
// SetSources, it must not be called from OnEvent.
func (p *Pipeline) Activate(ctx context.Context, in int) (already bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	select {
	case <-p.done:
		return false, ErrNotRunning
	default:
	}
	if in < 0 {
		return false, ErrNoInput
	}
	e := edit{activate: in, ans: make(chan answer, 1)}
	select {
	case p.edits <- e:
	case <-ctx.Done():
		return false, ctx.Err()
	case <-p.done:
		return false, ErrNotRunning
	}
	a := <-e.ans
	return a.already, a.err
}

// Pinned returns the input a manual switch pinned, -1 when none. Safe from
// any goroutine.
func (p *Pipeline) Pinned() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pinned
}

// pinTo applies an Activate request in the Run goroutine.
func (p *Pipeline) pinTo(in int) (already bool, err error) {
	if in < 0 || in >= len(p.inputs) {
		return false, ErrNoInput
	}
	if old := p.pin; old >= 0 && old != in && p.manual {
		// The pin pending until now is no longer exempt: below the active
		// input, a pull attempt stops and a listener's frames are dropped.
		if o := p.inputs[old]; o.a != nil && p.act != nil && old > p.act.in {
			if o.passive {
				o.a.resetProbe()
			} else {
				p.stopAttempt(o.a)
			}
		}
	}
	p.pin = in
	p.rearm = true
	if p.act != nil && p.act.in == in {
		p.manual, p.pinBy = false, time.Time{}
		p.quietAbove(in)
		if in == 0 {
			p.pin = -1 // nothing ranks above input 0
		}
		p.publishPin()
		return true, nil
	}
	p.manual = true
	p.pinFor = p.limit(in) + p.opt.StallTimeout
	p.pinBy = p.now().Add(p.pinFor)
	p.inputs[in].backoff, p.inputs[in].retryAt = 0, time.Time{}
	p.publishPin()
	return false, nil
}

// quietAbove stops the pull attempts above input in, the pinned active
// input, and drops what the listeners above it hold: none of them is a
// probe while the pin holds.
func (p *Pipeline) quietAbove(in int) {
	for _, o := range p.inputs[:in] {
		switch {
		case o.a == nil:
		case o.passive:
			o.a.resetProbe()
		default:
			p.stopAttempt(o.a)
		}
	}
}

// clearPin forgets the pin: the inputs above the active one are probes
// again, their retry deadlines armed from the next arm.
func (p *Pipeline) clearPin() {
	p.pin, p.manual, p.pinBy = -1, false, time.Time{}
	p.rearm = true
	p.publishPin()
}

// publishPin makes the pin Pinned's answer, and sets the states of the
// inputs that wait to match: the pin decides which of them are retried.
func (p *Pipeline) publishPin() {
	now := p.now()
	p.mu.Lock()
	p.pinned = p.pin
	p.waitStatesLocked(now)
	p.mu.Unlock()
}

// pinWaits reports whether a is the attempt of the pinned input while its
// switch is pending.
func (p *Pipeline) pinWaits(a *attempt) bool { return p.manual && a.in == p.pin }

// pinHolds reports whether the active input is the pinned one.
func (p *Pipeline) pinHolds() bool { return p.act != nil && p.pin == p.act.in }

// switchError is the failure of a pinned input that did not become active
// by its switch deadline, d after the request. It is a start failure
// (errNoStart), so a listener keeps listening.
type switchError struct{ d time.Duration }

func (e switchError) Error() string {
	return fmt.Sprintf("pipeline: switch: no key frame within %v", e.d)
}

func (switchError) Unwrap() error { return errNoStart }

// expirePin fails the pinned input when its switch deadline is due. While
// its switch is pending the pinned input has an attempt: pinTo makes it due
// at once, and whatever closes that attempt fails the input or moves the
// pin. A pin without one (defensive) is cleared and reported failed all the
// same.
func (p *Pipeline) expirePin(ctx context.Context, now time.Time) error {
	if !p.manual || now.Before(p.pinBy) {
		return nil
	}
	err := switchError{d: p.pinFor}
	if a := p.inputs[p.pin].a; a != nil {
		return p.fail(ctx, a, err)
	}
	in := p.pin
	p.clearPin()
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	p.record(p.inputs[in], err)
	p.emit(Event{Kind: EventFailed, Input: in, Err: err})
	return nil
}

// reopens reports whether schedule reopens pull input i when its backoff
// ends: as a probe above the active input, unless the active input is
// pinned; with no active input and no search running; and the pinned input
// while its switch is pending, whatever its rank. arm runs after schedule,
// so a search has a pull attempt running until it ends. schedule and arm
// both use it, so arm never arms a retry that schedule does not act on.
func (p *Pipeline) reopens(i int) bool {
	pending := p.manual && i == p.pin
	if p.act != nil {
		if p.pinHolds() {
			return false
		}
		return i < p.act.in || pending
	}
	return !p.search || pending
}
