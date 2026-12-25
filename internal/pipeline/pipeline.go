// Package pipeline runs a stream's inputs into its hub: each input is an
// ingest reader whose frames go through the stream's Clock, onto a fixed
// track layout, and into the hub.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/clock"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/meter"
)

// DefaultStallTimeout is Options.StallTimeout when it is zero; exported for
// tests that bound a failover. It is just above the silence of a TCP source
// whose network was down for 3 s (3.3 s at a round trip of 2 ms, 4.3 s at
// 60 ms: its sender waits for the next retransmission), so that such a
// source is not left for a backup. Each second more is one more second of
// freeze at every real failure: an HLS player's three segments of 2 s hide
// about 3 s of silence before the switch.
const DefaultStallTimeout = 5 * time.Second

// DefaultSoleStallTimeout is Options.SoleStallTimeout when both limits are
// zero. With no input to switch to, a stall only reopens the same source: it
// helps when the connection died without a sign, and costs a source that
// merely paused its late frames and a new epoch. It is above the silence
// after 6 s without a network (6.9 s and 8.6 s), and above that of a stream
// that fails over and is read by copy:// or by a pull.
const DefaultSoleStallTimeout = 10 * time.Second

const (
	defaultStartTimeout  = 10 * time.Second
	defaultStallTimeout  = DefaultStallTimeout
	defaultRetryInterval = 10 * time.Second
	defaultFailbackHold  = 10 * time.Second

	defaultSoleStallTimeout = DefaultSoleStallTimeout

	firstRetry    = 500 * time.Millisecond // the first retry wait, doubled up to RetryInterval
	healthyReset  = 10 * time.Second       // reading this long without failure resets the backoff
	liveMaxDrift  = 2 * time.Second        // Clock MaxDrift for live inputs
	writeRun      = 64                     // the most frames the writer hands a live hub as one step
	maxProbeBytes = 32 << 20               // a probe drops its held frames over this, until its next key
	// paceSlack bounds how far from now a paced probe's frame may be due,
	// ahead or behind, before its pace is anchored again (paceProbe).
	paceSlack = 2 * time.Second
)

var (
	errNoStart = errors.New("no frame within the start timeout")
	errStalled = errors.New("no frame within the stall timeout")
	errEnded   = errors.New("pipeline: input ended")
)

// Options configures a Pipeline. Zero durations select the defaults.
type Options struct {
	Inputs []string // URLs by priority, first highest; the short form of Sources; SetInputs replaces them
	// Sources are the inputs with their options, by priority, first highest. When it is not empty it is used and
	// Inputs is ignored; one of the two holds at least one input. SetSources replaces them.
	Sources []ingest.Input
	Env     ingest.Env
	Open    func(ctx context.Context, url string) (ingest.Reader, error) // tests: it opens in.URL and sees no option
	// OpenInput opens an input; nil means Open on the input's URL when the caller set Open, else ingest.OpenInput
	// with Env.
	OpenInput func(ctx context.Context, in ingest.Input) (ingest.Reader, error)
	Parse     func(url string) (ingest.Spec, error) // nil means ingest.Parse; it sees the URL, since no option changes Passive
	Layout    []media.Kind                          // nil: input 0's kinds
	EndOnEOF  bool                                  // io.EOF from the active input ends Run with nil

	// StartTimeout bounds an input's open until its first frame (10 s); an
	// input's own Timeout replaces it for that input. Input 0's claim on the
	// layout (Layout nil) always lasts StartTimeout.
	// StallTimeout bounds Run's wait for the next frame, excluding its pacing
	// sleeps (5 s), and SoleStallTimeout replaces it while the pipeline has
	// one input (10 s, or StallTimeout when only that is set); a reader's
	// Spec().StallTimeout raises either. A frame that a
	// reader has received and holds (ingest.Holder) counts for both limits
	// as one it returned: see held. Such an input that goes quiet before its
	// first frame comes out fails one stall limit after its last held frame
	// (lookSooner), and at its start limit when it held none. A failed input
	// is retried after 0.5 s, doubling up to RetryInterval (10 s), reset by
	// 10 s of reading without failure. FailbackHold is how long an input above
	// the active one must read without a stall before Run fails back to it
	// (10 s).
	StartTimeout, StallTimeout, SoleStallTimeout, RetryInterval, FailbackHold time.Duration

	Now     func() time.Time                                 // nil means time.Now; also the Clock's and, when Env.Now is nil, the readers'
	Sleep   func(ctx context.Context, d time.Duration) error // pacing waits; nil means a timer that honours ctx
	After   func(d time.Duration) <-chan time.Time           // every timeout and retry wait; nil means time.After
	OnEvent func(Event)                                      // optional, called from the Run goroutine
	// Scrub is applied to the text of each failure InputStats records,
	// before it is bounded; nil keeps the text.
	Scrub func(string) string
}

// EventKind identifies an Event.
type EventKind uint8

// Event kinds.
const (
	EventActive EventKind = iota + 1 // the input delivered its first frame and feeds the hub
	// EventFailed reports an input's failure (Err). The input was closed and
	// is retried after its backoff, except a passive input that timed out,
	// which keeps listening.
	EventFailed
	EventDiscontinuity // the active input reported a timeline break
)

// Event reports a change of an input's state. Switched, Previous, Reason
// and AfterEOF are set on EventActive only, and Active on EventFailed only;
// on the other kinds they are zero.
type Event struct {
	Kind  EventKind
	Input int // index in Inputs()
	// Switched: this activation counted a switch (Stats.Switches): another
	// input than the one active last, or any input once SetInputs removed
	// that one.
	Switched bool
	// Previous: on a switching activation, the input active before, or -1
	// when SetInputs removed it; 0 when Switched is false.
	Previous int
	// Reason: on a switching activation, why it happened; "" when Switched
	// is false.
	Reason SwitchReason
	// Active: the failed input was the active one.
	Active bool
	// AfterEOF: this input's latest failure was io.EOF. It is set at every
	// failure of the input, so a later failure of another kind clears it,
	// and an attempt stopped without a failure leaves it as it was; the
	// flag follows the input when SetInputs moves it to another index. It
	// marks the reopening of an input that ends with io.EOF; a looping VOD
	// input never does, as its reader reports each loop as a
	// discontinuity (ingest.ErrLoop).
	AfterEOF bool
	Err      error
}

// Stats is a snapshot of a pipeline's counters.
type Stats struct {
	Active   int // index of the active input, -1 when none
	Switches uint64
	Unmapped uint64 // frames of reader tracks outside the layout
	Clock    clock.Stats
	Input    map[string]uint64 // the active reader's Stats()
}

// Pipeline runs a stream's inputs into its hub.
type Pipeline struct {
	opt Options
	w   writer

	// Run goroutine only.
	layout      []media.Kind
	inputs      []*input
	act         *attempt   // the active input's attempt, nil when none
	search      bool       // the active input failed: other pull inputs are tried one at a time
	items       chan item  // from every attempt's goroutine
	layoutAt    time.Time  // when input 0's claim on the layout ends
	waiting     []*attempt // opened attempts waiting for the layout, in opening order
	timer       <-chan time.Time
	timerAt     time.Time // the deadline timer is armed for; zero when none
	rearm       bool      // arm a new timer even for an unchanged deadline
	reached     time.Time // the latest deadline whose timer fired
	last        int       // input active last, -1 before the first, lastGone once SetInputs removed it
	stall       time.Duration
	activeSince time.Time      // when the active input delivered its first frame
	lastFrame   time.Time      // when the active input last delivered a mapped frame
	wg          sync.WaitGroup // input goroutines

	// The pin (pin.go): the input Activate pinned, -1 when none; manual
	// while its switch is pending, until pinBy, pinFor after the request.
	pin    int
	manual bool
	pinBy  time.Time
	pinFor time.Duration

	edits chan edit     // SetInputs' requests, taken by Run
	done  chan struct{} // closed when Run returns

	// For a test's fake clock, which must not move while Run has work.
	idle  chan chan bool // nil outside tests: a nil channel's case never fires
	owed  atomic.Int64   // the items attempts owe Run
	moved bool           // Run goroutine only: Run took a step since it last answered on idle

	// mu guards st, cur, probePeak, sampled, sampledAt, pinned, bases, the
	// writes of inputs and each input's state, errs, rd and seeded (stats.go)
	// and, for Inputs and Sources, opt.Inputs and srcs. It is a leaf: nothing
	// that takes another lock is called under it.
	mu        sync.Mutex
	srcs      []ingest.Input // the inputs in force; opt.Inputs holds their URLs; written by the Run goroutine only
	st        Stats          // Input unset
	cur       ingest.Reader
	probePeak int       // the most frames a probe has held, for tests
	sampled   bool      // Sample ran
	sampledAt time.Time // the last Sample's time
	pinned    int       // pin, for Pinned
	bases     []totals  // by index: indexTotalsLocked less the totals of the input there
}

// input is the retry state of one input of Sources(), and its statistics.
type input struct {
	passive bool
	tried   bool          // failed or tried since the active input failed (search)
	a       *attempt      // the running attempt, nil when none
	backoff time.Duration // the last retry wait, 0 before the first
	retryAt time.Time     // the input is not reopened before this
	eof     bool          // its last failure was io.EOF (Event.AfterEOF)

	// Statistics (stats.go). state, errs, rd and stall are written under
	// p.mu by the Run goroutine; seeded, moved, movedAt and quiet under p.mu
	// by Sample; count is atomic, and bits has its own lock.
	state   InputState
	errs    []InputError  // the latest failures, oldest first, at most MaxInputErrors
	rd      ingest.Reader // the attempt's open reader, nil when none
	stall   time.Duration // the open reader's stall limit
	seeded  bool          // Sample has seen it
	moved   uint64        // the frames Sample last saw
	movedAt time.Time     // the Sample that saw them change
	quiet   bool          // no frame for over stall up to the last Sample
	count   meter.Counter // frames Read returned and their bytes
	bits    meter.EWMA    // the rate of count's bytes, in bits
}

// New returns a pipeline that writes to h.
func New(h *hub.Hub, opt Options) *Pipeline {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Env.Now == nil {
		opt.Env.Now = opt.Now
	}
	if opt.Sleep == nil {
		opt.Sleep = sleep
	}
	if opt.After == nil {
		opt.After = time.After
	}
	if opt.Parse == nil {
		opt.Parse = ingest.Parse
	}
	// OpenInput is decided from what the caller passed, before any default:
	// a default Open would drop every option.
	switch {
	case opt.OpenInput != nil:
	case opt.Open != nil:
		open := opt.Open
		opt.OpenInput = func(ctx context.Context, in ingest.Input) (ingest.Reader, error) { return open(ctx, in.URL) }
	default:
		env := opt.Env
		opt.OpenInput = func(ctx context.Context, in ingest.Input) (ingest.Reader, error) {
			return ingest.OpenInput(ctx, in, env)
		}
	}
	srcs := cloneInputs(opt.Sources)
	if len(srcs) == 0 {
		srcs = bareInputs(opt.Inputs)
	}
	opt.Sources = nil
	opt.Inputs = urlsOf(srcs)
	opt.StartTimeout = orDefault(opt.StartTimeout, defaultStartTimeout)
	if opt.SoleStallTimeout <= 0 {
		opt.SoleStallTimeout = orDefault(opt.StallTimeout, defaultSoleStallTimeout)
	}
	opt.StallTimeout = orDefault(opt.StallTimeout, defaultStallTimeout)
	opt.RetryInterval = orDefault(opt.RetryInterval, defaultRetryInterval)
	opt.FailbackHold = orDefault(opt.FailbackHold, defaultFailbackHold)
	return &Pipeline{
		opt:    opt,
		srcs:   srcs,
		w:      writer{h: h, now: opt.Now, sleep: opt.Sleep, anchors: map[uint32]media.Anchor{}},
		layout: append([]media.Kind(nil), opt.Layout...),
		last:   -1,
		pin:    -1,
		pinned: -1,
		edits:  make(chan edit),
		done:   make(chan struct{}),
		st:     Stats{Active: -1},
	}
}

// cloneInputs returns a copy of ins whose PIDs are copies too; nil for none.
func cloneInputs(ins []ingest.Input) []ingest.Input {
	if len(ins) == 0 {
		return nil
	}
	out := slices.Clone(ins)
	for i := range out {
		out[i].PIDs = slices.Clone(out[i].PIDs)
	}
	return out
}

// bareInputs returns the inputs of urls, without options.
func bareInputs(urls []string) []ingest.Input {
	if len(urls) == 0 {
		return nil
	}
	out := make([]ingest.Input, len(urls))
	for i, u := range urls {
		out[i] = ingest.Input{URL: u}
	}
	return out
}

// urlsOf returns the URLs of ins.
func urlsOf(ins []ingest.Input) []string {
	if len(ins) == 0 {
		return nil
	}
	out := make([]string, len(ins))
	for i, in := range ins {
		out[i] = in.URL
	}
	return out
}

// limit is input in's start limit: its Timeout when set, else StartTimeout.
func (p *Pipeline) limit(in int) time.Duration {
	if d := p.srcs[in].Timeout; d > 0 {
		return d
	}
	return p.opt.StartTimeout
}

// stallLimit is the stall limit before a reader raises it: SoleStallTimeout
// while the pipeline has one input, else StallTimeout.
func (p *Pipeline) stallLimit() time.Duration {
	if len(p.srcs) == 1 {
		return p.opt.SoleStallTimeout
	}
	return p.opt.StallTimeout
}

// readerStall is the stall limit of an input read by r.
func (p *Pipeline) readerStall(r ingest.Reader) time.Duration {
	return max(p.stallLimit(), r.Spec().StallTimeout)
}

func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

// Stats returns a snapshot of the counters. It is safe from any goroutine.
func (p *Pipeline) Stats() Stats {
	p.mu.Lock()
	st, cur := p.st, p.cur
	p.mu.Unlock()
	if cur != nil {
		st.Input = cur.Stats()
	}
	return st
}

// Run reads the inputs into the hub until ctx is done (ctx.Err()) or, with
// EndOnEOF, the active input ends (nil). Run returns after every goroutine it
// started has ended. It must be called at most once.
//
// Inputs are tried by priority. With no active input (at start-up, or once
// every input has failed), every input is open at once, a pull input after
// its backoff and a passive one listening, and the first to deliver a frame
// becomes active. When the active input fails, the other pull inputs that are
// not waiting out a backoff are tried one at a time, highest first, each
// once, until one delivers; when none is left to try, every pull input
// reopens after its backoff, as with no active input. The attempts of the
// pull inputs below the active one are closed at every activation. A failed
// input is closed, reported (EventFailed) and retried after its backoff,
// except a passive input failing by a timeout, which keeps listening: it
// becomes active again at its next frame when no input is active. Passive
// inputs listen whenever they are not waiting out a backoff, without a start
// or stall limit, while another input is active.
//
// While an input is active, every input above it is probed for fail-back: a
// pull input reopens after its backoff, a passive one keeps listening, and
// Run takes each probe's frames as they come. A probe whose reader is paced
// (Spec.Pace), such as a file, is read at the pace of its timestamps, as it
// would be active (paceProbe): after a short jump back or a short lag it
// catches up, by paceSlack at most. The others read freely. A probe's hold
// runs from its first frame and restarts after a gap over its stall limit or
// a timeline break, but not at a loop of a file (ingest.ErrLoop), which is no
// failure; a pull probe also fails by its start and stall limits, and its
// next attempt starts a new hold. The hold and a probe's stall limit run on
// Run's clock, at the frames Run takes, so a long paced flush on the active
// input can only delay a fail-back. Once a probe has read for FailbackHold,
// it becomes active at its next video key (any frame when it maps no video),
// unless a higher-priority probe is eligible too: the active input's held
// frames are flushed, it is closed (a passive one keeps listening), and the
// probe's frames go to the hub from that key on. While it waits, a probe
// keeps only its frames from its latest key. The passive inputs below the
// active one drop their frames.
func (p *Pipeline) Run(ctx context.Context) error {
	defer close(p.done)
	if len(p.srcs) == 0 {
		return errors.New("pipeline: run: no input")
	}
	inputs := make([]*input, len(p.srcs))
	for i, src := range p.srcs {
		// Parse gives Passive, needed before open; the effective Spec comes
		// from the open reader.
		spec, err := p.opt.Parse(src.URL)
		if err != nil {
			return fmt.Errorf("pipeline: parse: %w", err)
		}
		inputs[i] = &input{passive: spec.Passive, state: InputIdle}
	}
	p.mu.Lock()
	p.inputs = inputs
	p.mu.Unlock()
	p.items = make(chan item)
	if len(p.layout) == 0 {
		// StartTimeout, not input 0's own limit (R-D12): a long Timeout on
		// input 0 must not hold every other input's frames.
		p.layoutAt = p.now().Add(p.opt.StartTimeout)
	}
	defer p.wg.Wait()
	defer p.stopAll()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		p.schedule(ctx)
		p.arm()
		var err error
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.timer:
			p.moved, err = true, p.onTimer(ctx)
		case it := <-p.items:
			p.moved, err = true, p.onItem(ctx, it)
		case e := <-p.edits:
			p.moved = true
			if e.activate >= 0 {
				already, err := p.pinTo(e.activate)
				e.ans <- answer{already: already, err: err}
			} else {
				e.ans <- answer{err: p.setInputs(ctx, e.inputs)}
			}
		case ans := <-p.idle:
			// A test asks whether Run is idle: true when no timer and no
			// item is ready and Run has taken no step since its last answer.
			select {
			case <-p.timer:
				p.moved, err = true, p.onTimer(ctx)
			case it := <-p.items:
				p.moved, err = true, p.onItem(ctx, it)
			default:
			}
			ans <- !p.moved
			p.moved = false
		}
		if errors.Is(err, errEnded) {
			p.end(ctx, p.act)
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// onTimer handles the timer's firing: the deadline it was armed for is
// reached.
func (p *Pipeline) onTimer(ctx context.Context) error {
	p.reached = latest(p.reached, p.timerAt)
	p.timer, p.timerAt = nil, time.Time{}
	return p.expire(ctx)
}

// onItem handles an item of an attempt, which no longer owes it; handling
// it asks for the next one, if any.
func (p *Pipeline) onItem(ctx context.Context, it item) error {
	it.a.paid()
	return p.handle(ctx, it)
}

// now is the time of the deadlines: the clock, or the last deadline whose
// timer fired when that is later, so that a fired timer is always due.
func (p *Pipeline) now() time.Time { return latest(p.opt.Now(), p.reached) }

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// schedule starts the attempts that are due: every passive input not waiting
// out a backoff; the pull inputs above the active one (none while it is
// pinned), or with no active input, the pull inputs as Run describes; and
// the pinned input while its switch is pending, whatever its rank.
func (p *Pipeline) schedule(ctx context.Context) {
	now := p.now()
	due := func(in *input) bool { return !in.passive && in.a == nil && !now.Before(in.retryAt) }
	for i, in := range p.inputs {
		if in.passive && in.a == nil && !now.Before(in.retryAt) {
			p.start(ctx, i)
		}
	}
	if p.act != nil || p.search {
		// Probes, and the pending pin, which a search does not wait for.
		for i, in := range p.inputs {
			if due(in) && p.reopens(i) {
				p.start(ctx, i)
			}
		}
		if p.act != nil {
			return
		}
	}
	if p.search {
		for i, in := range p.inputs {
			pending := p.manual && i == p.pin
			if !in.passive && in.a != nil && !pending {
				return // one pull input at a time
			}
		}
		if i := slices.IndexFunc(p.inputs, func(in *input) bool { return due(in) && !in.tried }); i >= 0 {
			p.inputs[i].tried = true
			p.start(ctx, i)
			return
		}
		// Every pull input failed since the active one, or waits out an
		// earlier backoff: each reopens after its backoff.
		p.search = false
	}
	for i, in := range p.inputs {
		if due(in) {
			p.start(ctx, i)
		}
	}
}

// arm sets the timer to the earliest deadline: an attempt's start or stall
// limit, a retry that schedule would start, or the end of the layout wait
// while attempts wait for it. Every deadline is absolute: a timer armed late
// fires late by the lag, and the deadline it was armed for counts as due
// when it fires (reached), whatever the clock reads. A retry stays a
// deadline until its input runs, even once past: the clock may pass it
// after schedule found it not due, and the timer then fires at once.
func (p *Pipeline) arm() {
	now := p.now()
	var next time.Time
	consider := func(t time.Time) {
		if !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	for i, in := range p.inputs {
		switch {
		case in.a != nil:
			consider(in.a.deadline)
			consider(in.a.readAt)
		case (in.passive || p.reopens(i)) && !in.retryAt.IsZero():
			consider(in.retryAt)
		}
	}
	if len(p.waiting) > 0 {
		consider(p.layoutAt)
	}
	if p.manual {
		consider(p.pinBy)
	}
	if next.Equal(p.timerAt) && !p.rearm {
		return
	}
	p.rearm = false
	p.timerAt = next
	if next.IsZero() {
		p.timer = nil
		return
	}
	p.timer = p.opt.After(next.Sub(now))
}

// expire handles the deadlines that are due: the end of the layout wait,
// the pin's switch deadline, the next Read of each paced probe, then the
// start and stall limits.
func (p *Pipeline) expire(ctx context.Context) error {
	now := p.now()
	if len(p.waiting) > 0 && !now.Before(p.layoutAt) {
		if len(p.layout) == 0 {
			p.layout = layoutOf(p.waiting[0].r.Kinds()) // the first input that opened
		}
		p.resumeWaiting()
	}
	if err := p.expirePin(ctx, now); err != nil {
		return err
	}
	for _, in := range p.inputs {
		if a := in.a; a != nil && !a.readAt.IsZero() && !now.Before(a.readAt) {
			a.readAt = time.Time{}
			a.next()
		}
	}
	for _, in := range p.inputs {
		a := in.a
		if a == nil || a.deadline.IsZero() || now.Before(a.deadline) || p.held(a, now) || p.lookSooner(a, now) {
			continue
		}
		var err error
		switch {
		case a == p.act:
			err = fmt.Errorf("pipeline: read: %w (%v)", errStalled, p.stall)
		case !a.last.IsZero() || a.started: // a probe that delivered, before a break too, or an input that held frames
			err = fmt.Errorf("pipeline: read: %w (%v)", errStalled, p.stallOf(a))
		default:
			err = startErr(a)
		}
		if err := p.fail(ctx, a, err); err != nil {
			return err
		}
	}
	return nil
}

// held reports whether a, whose limit is due, is kept by a frame its reader
// holds, and moves the limit when it is. A reader may keep the frames it
// receives for a while before Read returns them (ingest.Holder: an RTMP
// session's first second, video and the audio behind it). Such a frame is
// one the input delivered: the limit runs from the newest of them as the
// stall limit runs from a frame Read returned, so an input is not failed for
// starting or resuming inside a hold, and one that goes quiet inside a hold
// fails one stall limit after its last held frame: before its start limit
// too, since lookSooner brings that deadline forward for a Holder. An
// attempt that held a frame has started: from then on it is judged by its
// stall limit, like one that returned a frame. A hold is bounded by the
// reader, so this cannot go on without Read returning.
func (p *Pipeline) held(a *attempt, now time.Time) bool {
	h, ok := a.r.(ingest.Holder)
	if !ok {
		return false
	}
	at, ok := h.HeldAt()
	if !ok {
		return false
	}
	a.started = true
	until := at.Add(p.stallOf(a))
	if !until.After(now) {
		return false
	}
	a.deadline = until
	p.rearm = true
	return true
}

// armStart arms a's start limit, its limit from now (startBy); lookSooner
// may bring its deadline forward.
func (p *Pipeline) armStart(a *attempt, now time.Time) {
	a.startBy = now.Add(a.limit)
	a.deadline = a.startBy
	p.lookSooner(a, now)
	p.rearm = true
}

// lookSooner moves the deadline of a, judged by its start limit and not yet
// started, to one stall limit from now when its reader may hold frames
// (ingest.Holder) and that comes before the start limit, and reports
// whether it did. held then looks at the hold every stall limit until the
// start limit: an input that holds frames and goes quiet fails one stall
// limit after its last held frame, as one whose frames Read returned does,
// and not at its start limit. One that holds nothing fails at its start
// limit as before.
func (p *Pipeline) lookSooner(a *attempt, now time.Time) bool {
	if _, ok := a.r.(ingest.Holder); !ok || a.deadline.IsZero() || a.started || a == p.act ||
		!a.last.IsZero() || !now.Before(a.startBy) {
		return false
	}
	a.deadline = a.startBy
	if t := now.Add(p.stallOf(a)); t.Before(a.deadline) {
		a.deadline = t
	}
	p.rearm = true
	return true
}

// stallOf is the stall limit of a, whose reader is open: the active
// input's, a probe's own, or the one a would get at its first frame.
func (p *Pipeline) stallOf(a *attempt) time.Duration {
	switch {
	case a == p.act:
		return p.stall
	case a.stall > 0:
		return a.stall
	}
	return p.readerStall(a.r)
}

// startErr is the error of an attempt that delivered no frame within its
// start limit.
func startErr(a *attempt) error {
	return fmt.Errorf("pipeline: start: %w (%v)", errNoStart, a.limit)
}

// itemKind says what an input goroutine delivered.
type itemKind uint8

const (
	itemOpened  itemKind = iota + 1 // r is the open reader
	itemOpenErr                     // err is the open's error
	itemRead                        // f, err is one Read result
)

type item struct {
	a    *attempt
	kind itemKind
	r    ingest.Reader
	f    ingest.Frame
	err  error
}

// attempt is one open of one input and its goroutine, which opens the input,
// then reads one item per request so that reads stay in step with Run. Run
// requests the next read of an input that is not active as soon as it takes
// a frame, so probes and background listeners read freely, except a paced
// probe, whose next read waits until its frame is due (paceProbe).
type attempt struct {
	in     int
	req    chan struct{} // capacity 1: Run asks for the next Read
	done   chan struct{} // closed at stop
	exited chan struct{} // closed when the goroutine returns
	cancel context.CancelFunc
	owed   *atomic.Int64 // the pipeline's count of owed items

	// Run goroutine only.
	owes     bool          // the attempt owes Run one item: its open's result or a requested Read's
	r        ingest.Reader // set once the open reader is received
	tracks   []int         // reader track → layout track, -1 unmapped; nil to recompute
	deadline time.Time     // the start or stall limit; zero for none
	limit    time.Duration // the start limit, the input's when the attempt started: an edit does not move it
	startBy  time.Time     // when the start limit runs out (armStart); deadline may come sooner (lookSooner)
	started  bool          // its reader held a frame when a limit was due (held): a later failure is a stall

	// As a probe.
	stall    time.Duration // the stall limit, set at the first frame
	since    time.Time     // when the hold started; zero before the first frame and after a reset
	last     time.Time     // the last mapped frame; zero before the first
	held     []heldFrame   // the frames from the latest key
	heldSize int           // bytes of held

	// The pace of a probe whose reader is paced (paceProbe).
	readAt   time.Time     // when Run asks for its next Read; zero when none waits
	paceWall time.Time     // the wall time of paceDTS; zero before the first frame and after a break
	paceDTS  int64         // the DTS the pace is anchored at
	paceHi   int64         // the largest DTS since the anchor
	paceDue  time.Time     // when the latest frame is due; zero before the first
	paceStep time.Duration // the latest rise of paceHi, at most paceSlack: about a frame's duration
}

// heldFrame is a frame a probe holds, with its layout track.
type heldFrame struct {
	f ingest.Frame
	t int
}

// resetProbe drops a's held frames and restarts its hold at its next frame.
func (a *attempt) resetProbe() {
	a.since = time.Time{}
	a.held, a.heldSize = nil, 0
}

// start opens input in in a new goroutine; it delivers on p.items.
func (p *Pipeline) start(ctx context.Context, in int) {
	octx, cancel := context.WithCancel(ctx)
	a := &attempt{
		in:     in,
		req:    make(chan struct{}, 1),
		done:   make(chan struct{}),
		exited: make(chan struct{}),
		cancel: cancel,
		owed:   &p.owed,
	}
	a.owe()
	p.moved = true
	a.limit = p.limit(in)
	if !p.inputs[in].passive || p.act == nil {
		// A passive input listening in the background is not judged.
		p.armStart(a, p.now())
	}
	p.inputs[in].a = a
	p.setState(p.inputs[in], InputOpening)
	p.rearm = true
	src := p.srcs[in]
	items := p.items
	send := func(it item) bool {
		it.a = a
		select {
		case items <- it:
			return true
		case <-a.done:
			return false
		}
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer close(a.exited)
		r, err := p.opt.OpenInput(octx, src)
		if err == nil && r == nil {
			err = errors.New("no reader")
		}
		if err != nil {
			send(item{kind: itemOpenErr, err: fmt.Errorf("pipeline: open: %w", err)})
			return
		}
		if !send(item{kind: itemOpened, r: r}) {
			_ = r.Close()
			return
		}
		for {
			select {
			case <-a.done:
				return
			case <-a.req:
			}
			f, err := r.Read()
			if !send(item{kind: itemRead, f: f, err: err}) {
				return
			}
			if err != nil && !errors.Is(err, ingest.ErrDiscontinuity) {
				return
			}
		}
	}()
}

// next asks the goroutine for the next Read.
func (a *attempt) next() {
	a.owe()
	select {
	case a.req <- struct{}{}:
	default:
	}
}

// stop aborts a pending open, closes the reader, which unblocks a pending
// Read, and waits for the goroutine to exit, so the input is closed when stop
// returns. A reader the goroutine opened but Run never received is closed by
// the goroutine.
func (a *attempt) stop() {
	a.paid() // an item it never delivers is not waited for
	a.cancel()
	close(a.done)
	if a.r != nil {
		_ = a.r.Close()
	}
	// This blocks Run until a pending Open returns. Cancelling octx is what
	// ends it: every M2a Open honours its ctx (a dial, a request, the wait
	// for a first PMT), so the wait is short; an Open that ignored ctx would
	// stall Run here, failover included.
	<-a.exited
}

// owe records that a owes Run an item, once however often it is asked.
func (a *attempt) owe() {
	if !a.owes {
		a.owes = true
		a.owed.Add(1)
	}
}

// paid records that a owes Run nothing.
func (a *attempt) paid() {
	if a.owes {
		a.owes = false
		a.owed.Add(-1)
	}
}

// stopAttempt stops a and forgets it; its input is idle.
func (p *Pipeline) stopAttempt(a *attempt) { p.stopAs(a, InputIdle) }

// stopAs stops a and forgets it, and puts its input in state st. The
// reader is forgotten before it is closed, so InputStats never asks a
// closed reader.
func (p *Pipeline) stopAs(a *attempt, st InputState) {
	in := p.inputs[a.in]
	p.setReader(in, nil, 0)
	a.stop()
	in.a = nil
	p.setState(in, st)
	p.waiting = slices.DeleteFunc(p.waiting, func(w *attempt) bool { return w == a })
}

func (p *Pipeline) stopAll() {
	for _, in := range p.inputs {
		if in.a != nil {
			p.stopAttempt(in.a)
		}
	}
}

// handle processes one item of an attempt. Only frames that map onto the
// layout are progress: they activate an input and re-arm the stall limit,
// as does a discontinuity's flush when it wrote frames (it may have paced
// them); an input of unmapped tracks or bare discontinuities stalls. The
// stall limit runs from the end of each frame's processing, so pacing sleeps
// never count. A frame the reader still holds is counted when a limit comes
// due (held), whatever its track: the reader releases it within its bound.
func (p *Pipeline) handle(ctx context.Context, it item) error {
	a := it.a
	switch {
	case it.kind == itemOpenErr:
		// A reader whose own open budget equals the start limit (an HTTP
		// reader's response-header timeout at the default 10 s) can fail
		// at the deadline before expire runs: the start limit is what ran
		// out, so the failure says so whichever timer fired first (R-D12).
		// A passive input is left out: fail keeps its attempt on a start
		// timeout, and this one has no open left to wait for.
		if !a.deadline.IsZero() && !p.now().Before(a.deadline) && !p.inputs[a.in].passive {
			return p.fail(ctx, a, startErr(a))
		}
		return p.fail(ctx, a, it.err)
	case it.kind == itemOpened:
		a.r = it.r
		p.setReader(p.inputs[a.in], it.r, p.readerStall(it.r))
		p.lookSooner(a, p.now())
		p.opened(a)
		return nil
	case it.err == nil:
		p.inputs[a.in].count.Add(it.f.Size())
		return p.frame(ctx, a, it.f)
	case errors.Is(it.err, ingest.ErrDiscontinuity):
		a.tracks = nil // a remapped slot may change kind
		if errors.Is(it.err, ingest.ErrLoop) {
			// A loop of a file is no failure: a probe's hold goes on, and
			// only its held frames, which do not span a break, go.
			a.held, a.heldSize = nil, 0
		} else {
			a.resetProbe() // a probe's hold and held frames do not span a break
		}
		a.paceWall = time.Time{} // the timestamps start again
		if a == p.act {
			wrote, err := p.breakClock(ctx, false)
			if err != nil {
				return err
			}
			if wrote > 0 {
				p.restartStall(a)
			}
			p.emit(Event{Kind: EventDiscontinuity, Input: a.in})
		}
		a.next()
		return nil
	case errors.Is(it.err, io.EOF) && a == p.act && p.opt.EndOnEOF:
		return errEnded
	default:
		return p.fail(ctx, a, fmt.Errorf("pipeline: read: %w", it.err))
	}
}

// opened starts reading an open attempt, once the layout is known: input
// 0's kinds while it may still open within StartTimeout of Run's start,
// else the first input's that opens.
func (p *Pipeline) opened(a *attempt) {
	if len(p.layout) == 0 {
		if a.in != 0 && p.now().Before(p.layoutAt) {
			p.waiting = append(p.waiting, a)
			return
		}
		p.layout = layoutOf(a.r.Kinds())
	}
	a.next()
	if len(p.layout) > 0 {
		p.resumeWaiting()
	}
}

// resumeWaiting starts reading the attempts that waited for the layout. Their
// start limit runs again from now: they could not deliver while waiting.
func (p *Pipeline) resumeWaiting() {
	for _, w := range p.waiting {
		if !w.deadline.IsZero() {
			p.armStart(w, p.now())
		}
		w.next()
	}
	p.waiting = nil
}

// frame processes a frame of a: the active input's goes to the hub; with no
// active input, a's first mapped frame makes it active; a probe takes its
// mapped frames, and so does the pinned input while its switch is pending,
// whatever its rank; a passive input listening below the active one, and
// any input above a pinned active one, drops it.
func (p *Pipeline) frame(ctx context.Context, a *attempt, f ingest.Frame) error {
	if len(p.layout) == 0 {
		// The input opened without tracks; it may not be input 0 once the
		// layout wait is over.
		p.layout = layoutOf(a.r.Kinds())
		if len(p.layout) > 0 {
			p.resumeWaiting()
		}
	}
	if p.act != nil && a != p.act {
		switch {
		case p.pinHolds() && a.in < p.act.in:
			// A listener above the pinned active input: no probe.
			p.setState(p.inputs[a.in], InputStandby)
		case a.in < p.act.in || p.pinWaits(a):
			if t, ok := a.track(f.Track, p.layout); ok {
				return p.probe(ctx, a, f, t)
			}
		default:
			a.deadline = time.Time{} // a passive input listening in the background is not judged
			p.setState(p.inputs[a.in], InputStandby)
		}
		a.next()
		return nil
	}
	t, ok := a.track(f.Track, p.layout)
	if !ok {
		p.mu.Lock()
		p.st.Unmapped++
		p.mu.Unlock()
		a.next()
		return nil
	}
	if a != p.act {
		p.activate(a, ReasonFailover)
	}
	p.lastFrame = p.now()
	if err := p.push(ctx, f, t); err != nil {
		return err
	}
	p.restartStall(a)
	a.next()
	return nil
}

// restartStall restarts the active input's stall limit from now. The timer
// is armed before the next Read is requested, so it is in place by the time
// the reader blocks.
func (p *Pipeline) restartStall(a *attempt) {
	a.deadline = p.now().Add(p.stall)
	p.rearm = true
	p.arm()
}

// activate makes a the active input at its first frame. The attempts of the
// pull inputs below it are closed; those above it go on as probes; passive
// inputs keep listening. The attempt of a pin still pending is neither
// closed nor reset. When a is the pinned input, the pull attempts above it
// are closed too, and the pin holds from now on (input 0's clears). Every
// activation after the first breaks the Clock once for a new input, the
// same input reopened or resumed included; a different input than the
// last one counts as a switch, as does any input after SetInputs removed
// the last one (lastGone). EventActive reports whether it switched, from
// what and why (reason, or ReasonManual for the pinned input and
// ReasonEdit after lastGone), and whether the input's last failure was
// io.EOF.
func (p *Pipeline) activate(a *attempt, reason SwitchReason) {
	switch {
	case p.pinWaits(a):
		reason = ReasonManual
	case p.last == lastGone:
		reason = ReasonEdit
	}
	p.act = a
	p.search = false
	a.resetProbe()
	a.readAt, a.paceWall, a.paceDue = time.Time{}, time.Time{}, time.Time{} // the writer paces the active input
	for i, in := range p.inputs {
		o := in.a
		exempt := p.manual && i == p.pin && i != a.in // the pending pin
		switch {
		case o == nil || o == a:
		case in.passive:
			o.deadline = time.Time{} // listening, not judged, while another input is active
			if i > a.in && !exempt {
				o.resetProbe()
			}
		case i > a.in && !exempt:
			p.stopAttempt(o)
		}
	}
	if a.in == p.pin {
		p.manual, p.pinBy = false, time.Time{}
		p.quietAbove(a.in)
		if a.in == 0 {
			p.pin = -1 // nothing ranks above input 0
		}
		p.rearm = true
		p.publishPin()
	}
	spec := a.r.Spec()
	p.stall = p.readerStall(a.r)
	if p.w.c == nil {
		p.w.c = clock.New(clock.Options{Kinds: p.layout, Now: p.opt.Now})
	} else {
		// The previous input's end flushed the Clock, so this Break drops
		// nothing.
		p.w.c.Break(true)
	}
	if spec.Live {
		p.w.c.SetDrift(liveMaxDrift, spec.Pace, spec.ArrivalGranularity)
	} else {
		p.w.c.SetDrift(0, false, 0)
	}
	p.w.pace = spec.Pace
	p.activeSince = p.now()
	switched := p.last != -1 && p.last != a.in
	ev := Event{Kind: EventActive, Input: a.in, Switched: switched, AfterEOF: p.inputs[a.in].eof}
	if switched {
		ev.Previous, ev.Reason = p.last, reason
		if p.last == lastGone {
			ev.Previous = -1
		}
	}
	p.mu.Lock()
	if switched {
		p.st.Switches++
	}
	p.st.Active = a.in
	p.cur = a.r
	p.inputs[a.in].state = InputActive
	p.waitStatesLocked(p.now())
	p.mu.Unlock()
	p.last = a.in
	p.emit(ev)
}

// probe takes frame f of a, an input above the active one or the pinned
// input waiting for its key, mapped onto layout track t. Its hold runs from
// its first frame and restarts after a gap over its stall limit; a pull
// probe's stall limit is armed. It holds the frames from its latest key,
// video when it maps video, else any frame; at a key, once its hold is over
// and no higher-priority probe is eligible, it fails back. The pinned input
// fails back at its first key.
func (p *Pipeline) probe(ctx context.Context, a *attempt, f ingest.Frame, t int) error {
	now := p.now()
	p.setState(p.inputs[a.in], InputStandby)
	if a.stall == 0 {
		a.stall = p.readerStall(a.r)
	}
	if a.since.IsZero() || now.Sub(a.last) > a.stall {
		a.resetProbe()
		a.since = now
	}
	a.last = now
	if !p.inputs[a.in].passive {
		a.deadline = now.Add(a.stall) // arm re-arms when it is the earliest
	}
	key := !a.mapsVideo(p.layout) || (p.layout[t] == media.KindVideo && f.Key)
	if key {
		a.held, a.heldSize = a.held[:0], 0
	}
	if size := f.Size(); len(a.held) > 0 || key {
		if a.heldSize+size > maxProbeBytes {
			a.held, a.heldSize = nil, 0 // too much to hold: wait for the next key
		} else {
			a.held = append(a.held, heldFrame{f: f, t: t})
			a.heldSize += size
			if len(a.held) > p.probePeak {
				p.mu.Lock()
				p.probePeak = len(a.held)
				p.mu.Unlock()
			}
		}
	}
	if key && len(a.held) > 0 && (p.pinWaits(a) || p.eligible(a, now) &&
		!slices.ContainsFunc(p.inputs[:a.in], func(in *input) bool { return in.a != nil && p.eligible(in.a, now) })) {
		return p.failback(ctx, a)
	}
	p.paceProbe(a, f.DTS, now)
	return nil
}

// paceProbe asks for the next Read of probe a, whose frame of DTS dts Run
// took at now: at once, or, when a's reader is paced (Spec.Pace), once that
// frame is due at real time, so that a standby file is read at the pace it
// would be read at as the active input, and its rate is the file's. Run
// asks at readAt (expire); a pull probe's stall limit runs from then.
func (p *Pipeline) paceProbe(a *attempt, dts int64, now time.Time) {
	if !a.r.Spec().Pace {
		a.next()
		return
	}
	due := a.pace(dts, now)
	if !due.After(now) {
		a.next()
		return
	}
	a.readAt = due
	if !p.inputs[a.in].passive {
		a.deadline = due.Add(a.stall)
	}
	p.rearm = true
}

// pace returns when the frame of DTS dts, which Run took at now, is due: the
// pace's anchor plus the rise of the largest DTS since it, so the frames of
// two tracks keep one pace. The pace is anchored at the first frame, at the
// first after a break, and at a frame that would be due more than paceSlack
// from now: a jump of the timestamps, either way, or a reader that fell
// behind. An anchored frame is due one step after the previous frame, or
// now when that has passed, so a probe never waits long, reads at most
// paceSlack at once to catch up, and a loop of a file takes as long as the
// file.
func (a *attempt) pace(dts int64, now time.Time) time.Time {
	if !a.paceWall.IsZero() && dts >= a.paceHi-media.FromDuration(paceSlack) {
		hi := max(a.paceHi, dts)
		due := a.paceWall.Add(media.ToDuration(hi - a.paceDTS))
		if due.Sub(now) <= paceSlack && now.Sub(due) <= paceSlack {
			if rise := media.ToDuration(hi - a.paceHi); rise > 0 {
				a.paceStep = min(rise, paceSlack)
			}
			a.paceHi, a.paceDue = hi, due
			return due
		}
	}
	due := now
	if !a.paceDue.IsZero() {
		due = latest(now, a.paceDue.Add(a.paceStep))
	}
	a.paceWall, a.paceDTS, a.paceHi, a.paceDue = due, dts, dts, due
	return due
}

// eligible reports whether probe a has read without a stall for
// FailbackHold up to now.
func (p *Pipeline) eligible(a *attempt, now time.Time) bool {
	return !a.since.IsZero() && now.Sub(a.last) <= a.stall && now.Sub(a.since) >= p.opt.FailbackHold
}

// failback makes probe a, at its key, the active input: the active input is
// made inactive, which flushes the Clock, and closed by the activation (a
// passive one keeps listening; a pull one above a pinned input too); a's
// held frames, from that key, go to the hub. Run takes each probe frame as it comes, so held is that key alone;
// it would carry more only if probe frames were taken in batches.
func (p *Pipeline) failback(ctx context.Context, a *attempt) error {
	old := p.act
	if p.deactivate(ctx, old, false) >= healthyReset {
		p.inputs[old.in].backoff = 0
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	held := a.held
	p.activate(a, ReasonFailback)
	if in := p.inputs[old.in]; in.a == old {
		p.setState(in, InputStandby) // a passive input keeps listening below a
	}
	for _, h := range held {
		p.lastFrame = p.now()
		if err := p.push(ctx, h.f, h.t); err != nil {
			return err
		}
	}
	p.restartStall(a)
	a.next()
	return nil
}

// fail handles a's failure by cause. The active input's held frames are
// flushed at once, so pacing never delays failover, and the other pull
// inputs are then tried. A passive input that timed out keeps listening;
// any other failed input is closed and waits out its backoff, which 10 s of
// healthy reading (from its first frame to its last) resets. A failure of
// the pinned input clears the pin. EventFailed is not reported once ctx is
// done.
func (p *Pipeline) fail(ctx context.Context, a *attempt, cause error) error {
	in := p.inputs[a.in]
	active := a == p.act
	in.eof = errors.Is(cause, io.EOF)
	if active {
		// The search tries each other pull input once, highest first. A pull
		// input already running (a probe) is a try in flight: it is not
		// tried again in this search.
		p.search = true
		for _, o := range p.inputs {
			o.tried = !o.passive && o.a != nil
		}
		in.tried = true
		if p.deactivate(ctx, a, false) >= healthyReset {
			in.backoff = 0
		}
	}
	if !a.since.IsZero() && a.last.Sub(a.since) >= healthyReset {
		in.backoff = 0 // a probe that read long enough (only probes have since set)
	}
	if in.passive && (errors.Is(cause, errNoStart) || errors.Is(cause, errStalled)) {
		a.deadline = time.Time{}
		a.resetProbe()
		p.setState(in, InputOpening) // listening again
	} else {
		p.stopAs(a, InputBackoff)
		in.backoff = min(max(2*in.backoff, firstRetry), p.opt.RetryInterval)
		in.retryAt = p.now().Add(in.backoff)
	}
	if a.in == p.pin {
		p.clearPin()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.record(in, cause)
	p.emit(Event{Kind: EventFailed, Input: a.in, Active: active, Err: cause})
	return nil
}

// end stops the active attempt a, which ended, and flushes its held frames
// paced.
func (p *Pipeline) end(ctx context.Context, a *attempt) {
	p.stopAttempt(a)
	p.deactivate(ctx, a, true)
}

// deactivate makes a, the active input, inactive. It flushes the Clock
// (unless ctx is done) and returns how long a was healthy, from its first
// frame to its last. The flush is paced only when a ended (ended).
func (p *Pipeline) deactivate(ctx context.Context, a *attempt, ended bool) time.Duration {
	p.act = nil
	a.deadline = time.Time{}
	now := p.now()
	p.mu.Lock()
	p.st.Active = -1
	p.cur = nil
	p.waitStatesLocked(now)
	p.mu.Unlock()
	if !ended {
		p.w.pace = false // the next activation sets it again
	}
	if ctx.Err() == nil {
		// Only a cancelled context fails the flush, and Run returns then.
		_, _ = p.flush(ctx)
	}
	return p.lastFrame.Sub(p.activeSince)
}

// push runs f, mapped onto layout track t, through the Clock into the hub.
func (p *Pipeline) push(ctx context.Context, f ingest.Frame, t int) error {
	mf := f.Frame
	mf.Track = t
	out := p.w.c.PushAt(mf, f.Arrival)
	p.syncClock()
	return p.w.write(ctx, out)
}

// breakClock releases what the Clock holds, so the frames from before the
// break are written rather than dropped as stale, then breaks it. It returns
// how many frames it wrote.
func (p *Pipeline) breakClock(ctx context.Context, newInput bool) (int, error) {
	n, err := p.flush(ctx)
	if err != nil {
		return n, err
	}
	p.w.c.Break(newInput)
	return n, nil
}

// flush writes the frames the Clock holds and returns how many it wrote.
func (p *Pipeline) flush(ctx context.Context) (int, error) {
	out := p.w.c.Flush()
	p.syncClock()
	return len(out), p.w.write(ctx, out)
}

func (p *Pipeline) syncClock() {
	st := p.w.c.Stats()
	p.mu.Lock()
	p.st.Clock = st
	p.mu.Unlock()
}

func (p *Pipeline) emit(ev Event) {
	if p.opt.OnEvent != nil {
		p.opt.OnEvent(ev)
	}
}

// mapsVideo reports whether a reader track of a, among those mapped so far,
// maps onto a video track of the layout.
func (a *attempt) mapsVideo(layout []media.Kind) bool {
	return slices.ContainsFunc(a.tracks, func(t int) bool { return t >= 0 && layout[t] == media.KindVideo })
}

// layoutOf is the stream layout taken from a reader's kinds: its unknown
// (zero) entries, such as a skipped copy:// track index, are dropped, since
// no frame would ever map onto them.
func layoutOf(kinds []media.Kind) []media.Kind {
	return slices.DeleteFunc(slices.Clone(kinds), func(k media.Kind) bool { return k == 0 })
}

// track maps reader track t onto the layout by (kind, ordinal): the k-th
// reader track of a kind is the layout's k-th track of that kind.
func (a *attempt) track(t int, layout []media.Kind) (int, bool) {
	if t < 0 {
		return 0, false
	}
	if t >= len(a.tracks) {
		a.tracks = mapTracks(a.r.Kinds(), layout)
	}
	if t >= len(a.tracks) || a.tracks[t] < 0 {
		return 0, false
	}
	return a.tracks[t], true
}

func mapTracks(kinds, layout []media.Kind) []int {
	out := make([]int, len(kinds))
	seen := map[media.Kind]int{}
	for i, k := range kinds {
		out[i] = nth(layout, k, seen[k])
		seen[k]++
	}
	return out
}

// nth returns the index of the n-th (from 0) entry of kind k in layout, or -1.
func nth(layout []media.Kind, k media.Kind, n int) int {
	for i, l := range layout {
		if l != k {
			continue
		}
		if n == 0 {
			return i
		}
		n--
	}
	return -1
}

// writer feeds clock output to the hub, recording each epoch's anchor before
// its first frame and, when pace is set, pacing frames against that anchor.
// The anchor's Wall is the Clock's effective wall, the same wall the packager
// advertises, so pacing waits out each epoch's presentation-end excess and
// the walls never run ahead of the frames (see clock.Epoch).
//
// The frames of one write with nothing between them reach a hub that is not
// live yet as one step (hub.WriteAll): a Clock release whose audio arrived
// before its keyframe must not show the hub as live on the audio alone,
// since an output that reads the tracks then (an RTSP DESCRIBE) keeps what
// it read. The hub's lock is held for a step, and every other user of the
// hub waits for it, so on a hub that is live a step is writeRun frames at
// most: it has its subscribers by then (a step costs one offer per frame
// and subscriber), and nothing reads a live hub's state for its start.
type writer struct {
	h        *hub.Hub
	c        *clock.Clock
	pace     bool // release frames at real time
	now      func() time.Time
	sleep    func(ctx context.Context, d time.Duration) error
	anchored uint32 // largest epoch whose anchor was set
	anchors  map[uint32]media.Anchor
}

// write hands frames to the hub in order. A run of frames ends, and is
// written, before an anchor is recorded, before a pacing sleep, when ctx is
// done, and at writeRun frames when the hub is live; a frame is never
// written after the point where ctx was found done.
func (w *writer) write(ctx context.Context, frames []media.Frame) error {
	start := 0 // frames[start:i] is the run not written yet
	flush := func(end int) {
		if end > start {
			w.h.WriteAll(frames[start:end])
		}
		start = end
	}
	for i, f := range frames {
		if i-start >= writeRun && w.h.Live() {
			flush(i)
		}
		if f.Epoch > w.anchored {
			flush(i)
			for _, e := range w.c.Epochs() {
				if e.ID > w.anchored {
					a := media.Anchor{Epoch: e.ID, Start: e.Start, Wall: e.Wall}
					w.h.SetAnchor(a)
					w.anchors[e.ID] = a
					w.anchored = e.ID
				}
			}
		}
		for id := range w.anchors {
			if id < f.Epoch {
				delete(w.anchors, id) // pacing needs only the current epoch
			}
		}
		if w.pace {
			if a, ok := w.anchors[f.Epoch]; ok {
				due := a.Wall.Add(media.ToDuration(f.DTS - a.Start))
				if d := due.Sub(w.now()); d > 0 {
					flush(i)
					if err := w.sleep(ctx, d); err != nil {
						return err
					}
				}
			}
		}
		if err := ctx.Err(); err != nil {
			flush(i)
			return err
		}
	}
	flush(len(frames))
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
