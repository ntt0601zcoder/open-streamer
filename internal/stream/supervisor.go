package stream

import (
	"cmp"
	"context"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/dvr"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// The restart backoff: it starts at backoffMin, doubles up to backoffMax,
// and starts again after a generation that lived for healthyLife.
const (
	backoffMin  = time.Second
	backoffMax  = 30 * time.Second
	healthyLife = 60 * time.Second
)

// stop is why serve returned, or why there was nothing to serve.
type stop uint8

const (
	stopCtx     stop = iota // the supervisor's context ended
	stopEdit                // an edit asked for a rebuild; s.spec is the new one
	stopRestart             // an operator asked for a restart (Restart); s.spec stays
	stopFailed              // a part of the generation ended, or it could not be built
)

// edit is one mailbox entry: a Submit, with the new spec and where its
// answer goes, or a Refresh.
type edit struct {
	sp      spec.Stream
	ans     chan spec.Change // buffered: an answer never blocks
	refresh bool             // a Refresh: sp and ans are unset
	ref     chan error       // a Refresh's answer; buffered
}

// answer sends the edit's Change and closes its channel.
func (e edit) answer(c spec.Change) {
	e.ans <- c
	close(e.ans)
}

// refreshed sends a Refresh's answer and closes its channel.
func (e edit) refreshed(err error) {
	e.ref <- err
	close(e.ref)
}

// drop closes the entry's channel without a value.
func (e edit) drop() {
	if e.refresh {
		close(e.ref)
		return
	}
	close(e.ans)
}

// Supervisor runs one stream: it builds a generation from the spec, serves
// it, applies output, input, watermark and audio gain edits in place, and
// rebuilds it for any other edit or after a failure.
type Supervisor struct {
	name  string
	env   Env
	bins  []string // the forms of env.Transcoder's path an event hides (binaryForms)
	log   *slog.Logger
	now   func() time.Time
	wait  func(time.Duration) <-chan time.Time
	after <-chan struct{}
	done  chan struct{}

	view atomic.Pointer[View]
	eofs atomic.Uint64 // inputs that ended with io.EOF and were restarted

	// box is the mailbox: Submit appends, the Run goroutine takes. restart
	// is a flag and no entry of the queue, so that any number of calls of
	// Restart ask for one restart.
	box struct {
		sync.Mutex
		queue   []edit
		restart bool // Restart was called; the Run goroutine clears it
		closed  bool
	}
	signal chan struct{} // one slot: the mailbox may hold something

	// pending are the edits that asked for the generation being built. Run
	// goroutine only.
	pending []edit
	gens    uint64 // generations built; Run goroutine only
	// published, when set, is called by the Run goroutine right after a
	// View is swapped in, before reattach goes on. It is a seam for the
	// tests of reattach's order; nothing sets it outside them.
	published func(*View)
	// setWatermark and setInputs, when set, stand in for the transcoder's
	// SetWatermark and the pipeline's SetSources; setInputs is handed the
	// URLs alone. They are seams for the tests of the live edit; nothing sets
	// them outside them.
	setWatermark func(*transcode.Transcoder, *picture.Watermark) error
	setInputs    func(context.Context, []string) error
	// sinkOf, when set, returns the sink the packager of the stream's name
	// is handed in place of a feed that has just begun, with the session it
	// began. It is a seam for the tests of the recording; nothing sets it
	// outside them.
	sinkOf func(*dvr.Feed, dvr.Session) live.Sink

	// mu guards what Status, Shot and Collect read. Only the Run goroutine
	// writes spec, cur and pushes, so it reads them without mu.
	mu        sync.Mutex
	spec      spec.Stream
	cur       *generation // nil between generations
	pushes    []pushEntry // cur's push targets, in the spec's order; replaced, never changed
	backoff   bool        // between generations after a failure
	stopped   bool        // Run has returned
	restarts  uint64
	rebuilds  uint64
	operator  uint64 // restarts an operator asked for
	lastErr   string // "" when there was none, or a rebuild for an edit or an operator cleared it
	lastErrAt time.Time
}

// NewSupervisor returns the supervisor of sp, which has passed Check and is
// not disabled. after, when not nil, is the Done of the previous supervisor
// of the same name. Run waits for it before it builds anything, and Done is
// never closed before after is: a supervisor that is cancelled while it
// waits still waits for after before it closes Done. So the chain is
// transitive: whatever was started and cancelled in between, a supervisor
// builds only when every earlier one of its name has let go of its sockets.
func NewSupervisor(sp spec.Stream, env Env, after <-chan struct{}) *Supervisor {
	if env.Logger == nil {
		env.Logger = slog.New(slog.DiscardHandler)
	}
	env.Logger = env.Logger.With("stream", sp.Name)
	env = env.withClients() // a Manager's env has them already
	s := &Supervisor{
		name:   sp.Name,
		env:    env,
		log:    env.Logger,
		now:    env.Now,
		wait:   env.After,
		after:  after,
		done:   make(chan struct{}),
		signal: make(chan struct{}, 1),
		spec:   cloneSpec(sp),
		bins:   binaryForms(env.Transcoder),
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.wait == nil {
		s.wait = time.After
	}
	s.view.Store(&View{})
	return s
}

// cloneSpec returns a deep copy of sp (spec.Stream.Clone): the supervisor
// keeps no slice, map or pointer its caller can change, an input's PIDs and
// headers included, and every off value is kept as written. A nil Outputs
// is filled with the zero Outputs, so every spec the manager and a
// supervisor hold has one. Redacted would copy too, but it hides the URLs
// and the header values.
func cloneSpec(sp spec.Stream) spec.Stream {
	c := sp.Clone()
	if c.Outputs == nil {
		c.Outputs = &spec.Outputs{}
	}
	return c
}

// Done is closed when Run has returned.
func (s *Supervisor) Done() <-chan struct{} { return s.done }

// View returns what the current generation serves. It is never nil, and
// empty between generations.
func (s *Supervisor) View() *View { return s.view.Load() }

// Submit queues an edit and never blocks. The channel gets the Change once
// it is applied (for a rebuild: once the old generation is torn down and the
// new one's View is published, or its build has failed), and is closed
// without a value if Run ends first. sp has passed Check, has the
// supervisor's name and is not disabled.
func (s *Supervisor) Submit(sp spec.Stream) <-chan spec.Change {
	e := edit{sp: cloneSpec(sp), ans: make(chan spec.Change, 1)}
	s.post(e)
	return e.ans
}

// post queues e, or drops it when the mailbox is closed. It never blocks.
func (s *Supervisor) post(e edit) {
	s.box.Lock()
	if s.box.closed {
		s.box.Unlock()
		e.drop()
		return
	}
	s.box.queue = append(s.box.queue, e)
	s.box.Unlock()
	s.wake()
}

// wake tells the Run goroutine to look at the mailbox. It never blocks.
func (s *Supervisor) wake() {
	select {
	case s.signal <- struct{}{}:
	default:
	}
}

// take removes the oldest queued entry.
func (s *Supervisor) take() (edit, bool) {
	s.box.Lock()
	defer s.box.Unlock()
	if len(s.box.queue) == 0 {
		return edit{}, false
	}
	e := s.box.queue[0]
	s.box.queue[0] = edit{}
	s.box.queue = s.box.queue[1:]
	return e, true
}

// closeMailbox closes the channel of every edit and refresh not answered,
// and makes every later Submit and Refresh return a closed channel.
func (s *Supervisor) closeMailbox() {
	s.box.Lock()
	queue := s.box.queue
	s.box.queue, s.box.closed = nil, true
	s.box.Unlock()
	for _, e := range append(s.pending, queue...) {
		e.drop()
	}
	s.pending = nil
	s.mu.Lock()
	s.stopped, s.backoff = true, false
	s.mu.Unlock()
}

// Run runs the stream until ctx ends, and returns with everything stopped
// and waited for. It must be called once.
func (s *Supervisor) Run(ctx context.Context) {
	defer close(s.done) // runs last: after the wait for s.after below, on every path
	defer s.closeMailbox()
	if s.after != nil {
		select {
		case <-s.after: // the previous supervisor of this name has stopped
		case <-ctx.Done():
			// Cancelled while waiting: still wait, so Done stays behind
			// after. Bounded: the manager cancels a predecessor before it
			// starts a successor.
			<-s.after
			return
		}
	}
	if ctx.Err() != nil {
		return // it never ran: neither stream.started nor stream.stopped
	}
	bus := s.env.Events
	events.StreamStarted.Publish(bus, s.name, events.None{})
	// Runs first of the defers: before the mailbox closes and Done does.
	defer events.StreamStopped.Publish(bus, s.name, events.None{})
	wait := backoffMin
	for ctx.Err() == nil {
		reason, lived := stopFailed, time.Duration(0)
		var msg string // the failure that ended the generation, or its build
		// A restart asked for before this build is served by it.
		s.takeRestart()
		g, err := s.build(ctx)
		if err != nil {
			msg = s.fail("build: ", err)
			s.log.Warn("stream: build failed", "err", s.hideBinary(err.Error()), "retry_in", wait)
			s.release(nil, stopFailed)
			s.answerRebuilds()
		} else {
			// The recording first: a new session, which the packager of the
			// stream's name then starts with (reattach starts the packagers
			// for it when neither HLS nor DASH is on). So the first segment
			// is recorded, and the first View is published with the
			// recording begun, or its last error recorded.
			if s.spec.Recorded() {
				s.beginFeed(g, s.spec)
			}
			// Starts the outputs and publishes the View.
			s.reattach(g, spec.Outputs{}, s.spec.Out()) //nolint:contextcheck // the outputs run under g's context, a child of ctx
			s.answerRebuilds()
			reason, msg = s.serve(ctx, g)
			lived = s.now().Sub(g.started)
			s.teardown(g, reason)
		}
		switch reason {
		case stopCtx:
			return
		case stopEdit, stopRestart: // s.spec is what the next build takes; no wait
		case stopFailed:
			if lived >= healthyLife {
				wait = backoffMin
			}
			s.mu.Lock()
			restarts := s.restarts
			s.mu.Unlock()
			events.StreamFailed.Publish(bus, s.name, events.StreamFailure{
				Error: events.ErrorText(s.hideBinary(msg)), Restarts: restarts, RetryInMS: wait.Milliseconds(),
			})
			if !s.idle(ctx, wait) {
				return
			}
			wait = min(2*wait, backoffMax)
		}
	}
}

// serve applies the queued edits and refreshes to g, in order, until ctx
// ends, an edit asks for a rebuild, an operator for a restart, or a part of
// g ends. It returns why, and for stopFailed the message of the failure that
// ended g, as fail recorded it: an input error recorded after it does not
// replace it.
func (s *Supervisor) serve(ctx context.Context, g *generation) (stop, string) {
	for {
		if ctx.Err() != nil {
			return stopCtx, ""
		}
		if s.takeRestart() {
			// The queued edits wait for the next generation, in their order.
			s.restarted()
			return stopRestart, ""
		}
		for {
			e, ok := s.take()
			if !ok {
				break
			}
			if e.refresh {
				e.refreshed(s.refresh(g))
				continue
			}
			switch spec.Diff(s.spec, e.sp) {
			case spec.ChangeNone:
				e.answer(spec.ChangeNone)
			case spec.ChangeOutputs:
				old := s.spec.Out()
				s.setSpec(e.sp)
				s.reattach(g, old, e.sp.Out()) //nolint:contextcheck // the outputs run under g's context, a child of ctx
				e.answer(spec.ChangeOutputs)
			case spec.ChangeLive:
				s.applyLive(g, s.spec, e.sp) //nolint:contextcheck // it runs under g's context, a child of ctx
				e.answer(spec.ChangeLive)
			case spec.ChangeRebuild:
				// Answered after the next generation's reattach, or its
				// failed build. The edits behind it stay queued for that
				// generation.
				s.rebuildFor(e)
				return stopEdit, ""
			}
		}
		select {
		case <-ctx.Done():
			return stopCtx, ""
		case <-s.signal:
		case <-g.failed:
			prefix, err := g.failure()
			msg := s.fail(prefix, err)
			s.log.Warn("stream: generation failed", "generation", g.n, "part", prefix, "err", s.hideBinary(err.Error()))
			return stopFailed, msg
		}
	}
}

// idle waits out a backoff of wait. It is false when ctx ended. An edit
// that changes the spec replaces it and ends the wait, and so does an
// operator's restart; a refresh has nothing to refresh.
func (s *Supervisor) idle(ctx context.Context, wait time.Duration) bool {
	var timer <-chan time.Time
	for {
		changed := s.takeRestart()
		if changed {
			s.restarted()
		}
		for {
			e, ok := s.take()
			if !ok {
				break
			}
			if e.refresh {
				// The next build reads the asset.
				e.refreshed(ErrNoGeneration)
				continue
			}
			switch spec.Diff(s.spec, e.sp) {
			case spec.ChangeNone:
				e.answer(spec.ChangeNone)
			case spec.ChangeOutputs:
				// Nothing is attached: the next generation starts with them.
				s.setSpec(e.sp)
				e.answer(spec.ChangeOutputs)
				changed = true
			case spec.ChangeLive:
				// Nothing runs: the next generation is built from it.
				s.liveIdle(e)
				changed = true
			case spec.ChangeRebuild:
				s.rebuildFor(e)
				changed = true
			}
		}
		if changed {
			return true
		}
		if timer == nil {
			timer = s.wait(wait)
		}
		select {
		case <-ctx.Done():
			return false
		case <-timer:
			return true
		case <-s.signal:
		}
	}
}

// setSpec replaces the spec.
func (s *Supervisor) setSpec(sp spec.Stream) {
	s.mu.Lock()
	s.spec = sp
	s.mu.Unlock()
}

// rebuildFor takes e's spec for the next generation, which answers e. A
// rebuild for an edit clears the last error.
func (s *Supervisor) rebuildFor(e edit) {
	s.mu.Lock()
	s.spec = e.sp
	s.lastErr, s.lastErrAt = "", time.Time{}
	s.mu.Unlock()
	s.pending = append(s.pending, e)
}

// answerRebuilds answers the edits that asked for the generation just
// built, or whose build just failed.
func (s *Supervisor) answerRebuilds() {
	for _, e := range s.pending {
		e.answer(spec.ChangeRebuild)
	}
	s.pending = nil
}

// fail records the stream's last error, scrubbed of URL secrets and with
// the transcoder's path named by its key (hideBinary), and returns it. It
// is safe from any goroutine.
func (s *Supervisor) fail(prefix string, err error) string {
	msg := s.hideBinary(prefix + logging.Scrub(err.Error()))
	s.mu.Lock()
	s.lastErr, s.lastErrAt = msg, time.Now()
	s.mu.Unlock()
	return msg
}

// binaryKey is what a status and an event say in place of the
// transcoder's path.
const binaryKey = transcode.BinaryKey

// binaryForms returns the forms the transcoder's path bin takes in a spawn
// error, longest first and without repeats: a path as given and absolute;
// a bare name only as exec resolves it, the name being no host path.
func binaryForms(bin string) []string {
	if bin == "" {
		return nil
	}
	var forms []string
	if filepath.Base(bin) == bin {
		if lp, err := exec.LookPath(bin); err == nil {
			forms = append(forms, lp)
			if abs, err := filepath.Abs(lp); err == nil {
				forms = append(forms, abs)
			}
		}
	} else {
		forms = append(forms, bin)
		if abs, err := filepath.Abs(bin); err == nil {
			forms = append(forms, abs)
		}
	}
	slices.SortFunc(forms, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) })
	return slices.Compact(forms)
}

// hideBinary returns text with the transcoder's path replaced by
// binaryKey, the longer form first: a spawn error repeats the path, and
// neither a status nor an event (which leaves the host) holds a host path
// (R-W6).
func (s *Supervisor) hideBinary(text string) string {
	for _, p := range s.bins {
		text = strings.ReplaceAll(text, p, binaryKey)
	}
	return text
}

// release ends g's time as the current generation (g is nil after a failed
// build) and counts why.
func (s *Supervisor) release(g *generation, reason stop) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g != nil && s.cur == g {
		s.cur, s.pushes = nil, nil
	}
	switch reason {
	case stopCtx, stopRestart: // restarted counted the operator's
	case stopEdit:
		s.rebuilds++
	case stopFailed:
		s.restarts++
		s.backoff = true
	}
}
