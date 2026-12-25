package stream

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// Set is what an edit makes the manager hold: the streams, the VOD mounts
// their VOD inputs read through (R-V16), and the templates they and the
// runtime streams resolve against (R-TP6). The templates have passed
// config's checks and have distinct names; a stream that names a
// template the set lacks runs as it is written.
//
// Listeners, when set, are the server's listeners from this edit on: every
// stream of the set is judged against them, the ones the edit leaves as
// they are included, so an edit that closes the last listener of an output
// a stream turns on, or opens a listener on an address a stream listens
// on, is refused unless it changes that stream too. nil keeps the ones in
// force.
type Set struct {
	Streams   []spec.Stream
	VOD       vod.Mounts
	Templates []spec.Template
	Listeners *Listeners
}

// VODRef is one VOD input of one stream: its index in the stream's inputs,
// and the mount and the VOD path it names, as written.
type VODRef struct {
	Stream string
	Input  int
	Mount  string
	Path   string
}

// Outcome is what an edit did to one stream.
type Outcome struct {
	Name    string `json:"name"`
	Applied string `json:"applied"` // "created", "started", "stopped", "unchanged", "metadata", "outputs", "live", "rebuild", "deleted"
}

// What an edit can do to a stream.
const (
	appliedCreated   = "created"   // the name is new
	appliedStarted   = "started"   // it existed without a supervisor and has one now
	appliedStopped   = "stopped"   // it changed and has no supervisor now: disabled
	appliedUnchanged = "unchanged" // nothing that runs differs, nor its title, description and tags
	appliedMetadata  = "metadata"  // only its title, description or tags were edited: nothing that runs was touched
	appliedOutputs   = "outputs"   // a running stream's outputs were edited in place
	appliedLive      = "live"      // a running stream's inputs, watermark, audio gain, audio language, live segments or DVR were edited in place
	appliedRebuild   = "rebuild"   // a running stream is rebuilt
	appliedDeleted   = "deleted"   // the name is gone
)

// entry is one stream of the set. It is immutable: an edit replaces it.
type entry struct {
	// raw is the document as it was given, a Clone of it (Get and List
	// return it): a runtime stream's is {Name, Template}. sp is raw
	// resolved against its template (resolveIn): what runs, is judged and
	// is diffed.
	raw, sp spec.Stream
	// runtime is set for a stream StartRuntime made: in memory only, never
	// in Get or List (R-TP10). since is when it was made, and seq the
	// order: the newest end first when the set is over spec.MaxStreams.
	runtime bool
	since   time.Time
	seq     uint64
	open    *atomic.Bool       // runtime: its supervisor's Env.openPublish
	sup     *Supervisor        // nil: the stream is disabled, or was left stopped at load
	cancel  context.CancelFunc // sup's; nil without one
	err     string             // why it was left stopped, at load or at the last edit that tried it; "" otherwise
	errAt   time.Time
	cause   error // err's errors, joined; nil without err
}

// Stopped is an enabled stream that has no supervisor because it cannot
// run: Err is why, and errors.Is finds ErrInvalid and ErrConflict in it.
type Stopped struct {
	Name string
	Err  error
}

// failed returns the entry of a stream, raw resolving to sp, that is left
// stopped for errs.
func failed(raw, sp spec.Stream, errs []*editError) *entry {
	msgs := make([]string, len(errs))
	for i, err := range errs {
		msgs[i] = err.msg
	}
	return &entry{raw: raw, sp: sp, err: strings.Join(msgs, "; "), errAt: time.Now(), cause: joined(errs)}
}

// stoppedOf returns the streams of set that are left stopped, by name.
func stoppedOf(set map[string]*entry) []Stopped {
	var out []Stopped
	for _, name := range slices.Sorted(maps.Keys(set)) {
		if e := set[name]; e.cause != nil {
			out = append(out, Stopped{Name: name, Err: e.cause})
		}
	}
	return out
}

// Stopped returns the enabled streams that have no supervisor because they
// cannot run, sorted by name: the ones Load left stopped that no edit has
// started since, each with the reason of the last time it was judged.
func (m *Manager) Stopped() []Stopped { return stoppedOf(*m.streams.Load()) }

// Manager owns the set of streams: one supervisor per stream that runs, the
// listen claims between them and the server, and the lookups of the output
// servers.
//
// # Locks
//
// Edits (Load, Replace, and the start of supervisors in both) are serialised
// by edit. Readers never take it: the set is an immutable map behind an
// atomic pointer, which an edit replaces with a changed copy as its last
// step. So a lookup, a status request and a scrape never wait for an edit,
// nor for the file's fsync inside its commit.
//
// # Goroutines
//
// Each supervisor's Run is a goroutine the manager starts and Run waits for.
//
// # Views
//
// No method returns a supervisor's View: View.Outputs.Push holds push URLs
// with their stream keys. The lookups return hubs and packagers, Status and
// Collect redact, and Get and List return the specs as they were given, for
// the callers that own the config file.
type Manager struct {
	env Env
	// lis are the server's listeners in force, normal: the env's at first,
	// then those of the last edit whose Set had any. Guarded by edit.
	lis Listeners

	ctx  context.Context // every supervisor's parent; ended by Run
	stop context.CancelFunc

	streams atomic.Pointer[map[string]*entry]
	// mounts are the VOD mounts in force. An edit stores them first, before
	// it starts a supervisor or submits a spec, so a reader never opens
	// through mounts older than its spec's (R-V16).
	mounts atomic.Pointer[vod.Mounts]
	// templates are the templates in force, by name: stored with the
	// mounts, before any supervisor starts or gets an edit.
	templates atomic.Pointer[map[string]spec.Template]

	edit      sync.Mutex
	closed    bool   // Run's context has ended: no supervisor is started any more
	noRuntime bool   // CloseRuntime was called: StartRuntime refuses; under edit
	seq       uint64 // the runtime streams made; under edit
	// tails holds, per name, the Done of the last supervisor created for it,
	// also after the stream was stopped or deleted: the next supervisor of
	// the name waits for it (R-D5). A closed tail is the same as none, and is
	// dropped at the next edit.
	tails map[string]<-chan struct{}
	wg    sync.WaitGroup // the supervisors' Run goroutines; Add under edit, while not closed

	// tick, when set, returns the sampler's ticks and the func that stops
	// them, in place of a time.Ticker of sampleEvery. It is a seam for the
	// tests of the sampler; nothing sets it outside them.
	tick func() (<-chan time.Time, func())

	// submitted, when set, is called under edit right after apply has
	// submitted a stream's edit to its supervisor. It is a seam for the
	// tests of what apply stores before the supervisor rebuilds; nothing
	// sets it outside them.
	submitted func(name string)
}

// NewManager returns an empty manager. env.Lookup is replaced by the
// manager's CopyHub, and the TLS clients of env.RootCAs are built here, once
// for every supervisor. env.VOD is the first set of mounts in force: the
// one Load and Replace keep.
func NewManager(env Env) *Manager {
	m := &Manager{tails: map[string]<-chan struct{}{}}
	m.ctx, m.stop = context.WithCancel(context.Background())
	m.lis = env.listeners().normal()
	env.Lookup = m.CopyHub
	first := env.VOD
	m.mounts.Store(&first)
	m.templates.Store(&map[string]spec.Template{})
	env.mounts = m.VOD
	m.env = env.withClients()
	m.streams.Store(&map[string]*entry{})
	return m
}

// Run returns when ctx ends and every supervisor has stopped. Load and
// Replace may be called before or while it runs. It must be called once:
// the supervisors started before it are stopped by it too. Until ctx ends
// it samples every running stream's rates, once every sampleEvery.
func (m *Manager) Run(ctx context.Context) {
	m.sample(ctx)
	// Closed under edit before the wait: no supervisor is started after it
	// began.
	m.edit.Lock()
	m.closed = true
	m.edit.Unlock()
	m.stop()
	m.wg.Wait()
}

// sample feeds the rates of every stream with a supervisor at each tick,
// until ctx ends. It runs on Run's goroutine.
func (m *Manager) sample(ctx context.Context) {
	tick := m.tick
	if tick == nil {
		tick = func() (<-chan time.Time, func()) {
			t := time.NewTicker(sampleEvery)
			return t.C, t.Stop
		}
	}
	c, stop := tick()
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-c:
			for _, e := range *m.streams.Load() {
				if e.sup != nil {
					e.sup.Sample(now)
				}
			}
		}
	}
}

// start runs a supervisor for e, chained on its name's tail. A runtime
// stream's gets its own Env.openPublish, open (its template has no
// publish_auth), before its first build. edit is held, and the manager is
// not closed.
func (m *Manager) start(e *entry, open bool) {
	name := e.sp.Name
	ctx, cancel := context.WithCancel(m.ctx)
	env := m.env
	if e.runtime {
		e.open = new(atomic.Bool)
		e.open.Store(open)
		env.openPublish = e.open
	}
	sup := NewSupervisor(e.sp, env, m.tails[name])
	m.tails[name] = sup.Done()
	e.sup, e.cancel = sup, cancel
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer cancel()
		sup.Run(ctx)
	}()
}

// pruneTails drops the tails that are closed: every supervisor of the name
// has stopped, so its next one waits for nothing. edit is held.
func (m *Manager) pruneTails() {
	for name, tail := range m.tails {
		select {
		case <-tail:
			delete(m.tails, name)
		default:
		}
	}
}

// judge returns why sp, enabled, cannot run under the VOD mounts and the
// server's listeners lis, beside the claims of held and the streams of
// running, which already holds sp: Check's error, one error per claim that
// conflicts, and its copy:// cycle.
func (m *Manager) judge(sp spec.Stream, mounts vod.Mounts, lis Listeners, held []Claim, running map[string]spec.Stream) []*editError {
	var errs []*editError
	env := m.env.withListeners(lis)
	env.VOD = mounts
	if err := Check(sp, env); err != nil {
		errs = append(errs, invalid(sp.Name, err))
	}
	errs = append(errs, claimErrors(sp.Name, claimsOf(sp), held)...)
	if err := cycleError(sp.Name, running); err != nil {
		errs = append(errs, err)
	}
	return errs
}

// joined returns errs as one error that errors.Is finds every kind of.
func joined(errs []*editError) error {
	out := make([]error, len(errs))
	for i, e := range errs {
		out[i] = e
	}
	return errors.Join(out...)
}

// Load is LoadSet with the mounts and the templates in force.
func (m *Manager) Load(streams []spec.Stream) ([]Stopped, error) {
	return m.load(streams, nil)
}

// LoadSet installs the start-up set, leniently (R-D4): its mounts and its
// templates first, then, in name order, each stream resolved against its
// template, a stream that fails Check (against those mounts),
// whose claims conflict with the server's or an earlier stream's, or that
// closes a copy:// cycle with earlier streams, is kept in the set without a
// supervisor, state "stopped", the reason as its LastError and in the
// returned list, one item per such stream, sorted by name. Every later edit
// tries such a stream again (see ReplaceSet). It is called once, on an
// empty manager; the error is ErrClosed, or that it is not empty, and then
// nothing changed.
func (m *Manager) LoadSet(set Set) ([]Stopped, error) {
	return m.load(set.Streams, &set)
}

// inForce returns the mounts, the templates and the listeners of set, or,
// for a nil set, the ones in force; a set without listeners keeps the ones
// in force too. edit is held.
func (m *Manager) inForce(set *Set) (vod.Mounts, map[string]spec.Template, Listeners) {
	if set == nil {
		return m.VOD(), *m.templates.Load(), m.lis
	}
	lis := m.lis
	if set.Listeners != nil {
		lis = set.Listeners.normal()
	}
	return set.VOD, templateMap(set.Templates), lis
}

// load is LoadSet of streams, with the mounts and templates of set (nil:
// the ones in force, read under edit).
func (m *Manager) load(streams []spec.Stream, set *Set) ([]Stopped, error) {
	m.edit.Lock()
	defer m.edit.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	if len(*m.streams.Load()) > 0 {
		return nil, errors.New("stream: load: the manager is not empty")
	}
	mounts, tmpls, lis := m.inForce(set)
	m.mounts.Store(&mounts) // before any supervisor starts
	m.templates.Store(&tmpls)
	m.lis = lis
	sorted := slices.Clone(streams)
	slices.SortFunc(sorted, func(a, b spec.Stream) int { return cmp.Compare(a.Name, b.Name) })
	next := make(map[string]*entry, len(sorted))
	held := slices.Clone(lis.Reserved)
	running := map[string]spec.Stream{}
	for _, raw := range sorted {
		e := &entry{raw: raw.Clone(), sp: resolveIn(raw, tmpls)}
		next[raw.Name] = e
		if e.sp.Disabled {
			continue
		}
		running[raw.Name] = e.sp
		if errs := m.judge(e.sp, mounts, lis, held, running); len(errs) > 0 {
			delete(running, raw.Name)
			next[raw.Name] = failed(e.raw, e.sp, errs)
			continue
		}
		held = append(held, claimsOf(e.sp)...)
		m.start(e, false)
	}
	m.streams.Store(&next)
	return stoppedOf(next), nil
}

// act is what an edit does to one stream's supervisor.
type act uint8

const (
	actKeep   act = iota // the entry stays as it is
	actDrop              // deleted: cancel the supervisor, if any
	actSet               // a new entry without a supervisor; the old supervisor, if any, is cancelled
	actStart             // a new entry with a new supervisor
	actSubmit            // a new entry with the old supervisor, which gets the spec
	actFail              // the entry stays stopped, with the reason of this edit
)

// step is one stream of an edit.
type step struct {
	name    string
	old     *entry      // nil: created
	raw     spec.Stream // the new document as given; unset for a deleted stream
	sp      spec.Stream // raw resolved: the new spec; unset for a deleted stream
	act     act
	applied string
	errs    []*editError // actFail: why it still cannot run
	// runtime is set for the step of a runtime stream that stays one (or
	// ends): runtime steps never fail the edit.
	runtime bool
	// end is set when the step ends a runtime stream: its reason (EndIdle
	// excepted). With a configured stream of its name, the same step
	// creates that stream.
	end string
}

// plan sorts every name of the current and the new set into steps, by name,
// and judges, against the new set's mounts, the streams the edit creates or
// changes and the running streams it keeps that name a mount it removes;
// then it tries the unchanged streams that were left stopped. Every stream
// is resolved against tmpls and diffed as resolved (R-TP6). When lis are
// not the listeners in force, the streams the edit keeps running as they
// are answer for them too (listenErrors). The runtime streams come last
// (planRuntime) and never fail the edit. It changes nothing of the
// manager: Judge calls it for its answer alone. edit is held.
func (m *Manager) plan(streams []spec.Stream, mounts vod.Mounts, tmpls map[string]spec.Template, lis Listeners) ([]step, error) {
	cur := *m.streams.Load()
	fresh := make(map[string]spec.Stream, len(streams))
	for _, sp := range streams {
		fresh[sp.Name] = sp
	}
	names := slices.Collect(maps.Keys(cur))
	for name := range fresh {
		if _, ok := cur[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	steps := make([]step, 0, len(names))
	held := slices.Clone(lis.Reserved)  // the server's claims and the holders'
	running := map[string]spec.Stream{} // the configured streams that have a supervisor after the edit
	var touched []spec.Stream           // created or changed, and enabled: judged below
	var retries []int                   // the steps of the unchanged streams left stopped: tried below
	var rts []int                       // the steps of the runtime streams that stay: judged last
	for _, name := range names {
		old := cur[name]
		raw, stays := fresh[name]
		st := step{name: name, old: old}
		if old != nil && old.runtime && !stays {
			planRuntime(&st, tmpls)
			if st.act != actDrop {
				rts = append(rts, len(steps))
			}
			steps = append(steps, st)
			continue
		}
		// Every spec held, and every one compared with one held, is
		// resolved (resolveIn): its Outputs is never nil.
		if stays {
			st.raw, st.sp = raw.Clone(), resolveIn(raw, tmpls)
		}
		if old != nil && old.runtime {
			// A configured stream takes a runtime stream's name: one step
			// ends the one and creates the other (R-TP10), as a new name.
			st.end, old = EndReplaced, nil
		}
		had := old != nil && old.sup != nil
		switch {
		case !stays:
			st.act, st.applied = actDrop, appliedDeleted
		case old == nil:
			st.act, st.applied = actStart, appliedCreated
			if st.sp.Disabled {
				st.act = actSet
			}
		case spec.Diff(old.sp, st.sp) == spec.ChangeNone:
			// The entry keeps its supervisor and takes the new raw (and
			// resolved) document: one that differs only in its template
			// key, in its title, description or tags or in an off value
			// Diff folds is what Get must show.
			st.act, st.applied = actKeep, appliedUnchanged
			if !old.sp.SameMetadata(st.sp) {
				st.applied = appliedMetadata
			}
			switch {
			case had:
				held = append(held, claimsOf(old.sp)...)
				running[name] = old.sp
			case old.err != "" && !st.sp.Disabled:
				// Left stopped because it could not run: what stood in its
				// way may be gone, with this edit or since the last one.
				retries = append(retries, len(steps))
			}
		case st.sp.Disabled:
			// It is, or stays, without a supervisor.
			st.act, st.applied = actSet, appliedStopped
		case !had:
			st.act, st.applied = actStart, appliedStarted
		default:
			st.act, st.applied = actSubmit, appliedOf(spec.Diff(old.sp, st.sp))
		}
		if st.act == actStart || st.act == actSubmit {
			touched = append(touched, st.sp)
			running[name] = st.sp
		}
		steps = append(steps, st)
	}

	// Judge only what the edit touches: against the server, the holders,
	// itself and the touched streams before it in name order. The runtime
	// streams are not there yet: they never fail an edit.
	errs := make([]*editError, 0, len(touched))
	for _, sp := range touched {
		errs = append(errs, m.judge(sp, mounts, lis, held, running)...)
		held = append(held, claimsOf(sp)...)
	}

	// Listeners the edit changes must suit the streams it keeps running as
	// they are: an output whose last listener closes, an RTMPS listen input
	// whose listener moved, a listen address the server now takes. The
	// streams the edit touches were judged above, and a runtime stream is
	// judged with the others below.
	if !lis.same(m.lis) {
		for _, st := range steps {
			if st.act == actKeep && !st.runtime && st.old != nil && st.old.sup != nil {
				errs = append(errs, m.listenErrors(st.old.sp, lis)...)
			}
		}
	}

	// A mount the edit removes (or renames) must not be one that a stream
	// it leaves running reads: that stream would fail at its next pass,
	// which may be hours away (R-V11). The edit that also changes the
	// stream's inputs judged it above; a stream without a supervisor
	// (disabled, or left stopped) holds nothing; a runtime stream is
	// judged with the others below.
	if gone := vod.Removed(m.VOD(), mounts); len(gone) > 0 {
		for _, st := range steps {
			if st.act != actKeep || st.runtime || st.old == nil || st.old.sup == nil || !namesMount(st.old.sp, gone) {
				continue
			}
			for i, in := range st.old.sp.Inputs {
				if err := checkMountsOf(i, in, mounts); err != nil {
					errs = append(errs, invalid(st.name, err))
					break // as Check: the first input that fails
				}
			}
		}
	}
	if len(errs) > 0 {
		return nil, joined(errs)
	}

	// The streams left stopped come last, in name order, so none of them
	// takes what the edit itself asks for; one that still cannot run stays
	// stopped with today's reason, and never fails the edit.
	for _, i := range retries {
		st := &steps[i]
		running[st.name] = st.sp
		if errs := m.judge(st.sp, mounts, lis, held, running); len(errs) > 0 {
			delete(running, st.name)
			st.act, st.errs = actFail, errs
			continue
		}
		held = append(held, claimsOf(st.sp)...)
		st.act, st.applied = actStart, appliedStarted
	}
	m.planRuntimeLast(steps, rts, len(fresh), mounts, lis, held, running)
	return steps, nil
}

// listenErrors returns why sp, a stream that an edit keeps running as it
// is, cannot stay under the server's listeners lis: Check's listener rules
// (checkListeners), and one error per listen claim of its own that a claim
// of the server now conflicts with.
func (m *Manager) listenErrors(sp spec.Stream, lis Listeners) []*editError {
	var errs []*editError
	if err := checkListeners(sp, m.env.withListeners(lis)); err != nil {
		errs = append(errs, invalid(sp.Name, err))
	}
	for _, c := range claimsOf(sp) {
		errs = append(errs, claimErrors(sp.Name, []Claim{c}, lis.Reserved)...)
	}
	return errs
}

// appliedOf is the outcome of a running stream's edit of class c.
func appliedOf(c spec.Change) string {
	switch c {
	case spec.ChangeNone, spec.ChangeOutputs: // ChangeNone keeps the entry: never asked
		return appliedOutputs
	case spec.ChangeLive:
		return appliedLive
	case spec.ChangeRebuild:
		return appliedRebuild
	}
	return appliedRebuild
}

// namesMount reports whether an input of sp is a VOD input on one of the
// mounts names.
func namesMount(sp spec.Stream, names []string) bool {
	for _, in := range sp.Inputs {
		if mount, _, ok := ingest.VODRef(in.URL); ok && slices.Contains(names, mount) {
			return true
		}
	}
	return false
}

// apply makes the mounts, the templates, the listeners and the steps the
// set, and returns the answers of the supervisors that got an edit and the
// runtime streams it ended, for OnRuntimeEnd. edit is held; nothing here
// waits for a teardown.
func (m *Manager) apply(mounts vod.Mounts, tmpls map[string]spec.Template, lis Listeners, steps []step) ([]<-chan spec.Change, []ended) {
	// The mounts first: a supervisor started or edited below opens through
	// them, never through the ones its spec was not judged against (R-V16).
	m.mounts.Store(&mounts)
	m.templates.Store(&tmpls)
	m.lis = lis
	m.pruneTails()
	// The events before any cancel and any start: stream.updated{stopped}
	// and stream.deleted precede the stream.stopped of the supervisor
	// cancelled below, and stream.created precedes stream.started. Publish
	// never waits on a consumer, so it is safe under edit.
	for _, st := range steps {
		m.publish(st)
	}
	// The cancels first: the sooner a stream lets go of its sockets, the
	// sooner a successor of its name builds.
	for _, st := range steps {
		if (st.act == actDrop || st.act == actSet || st.end != "") && st.old != nil && st.old.sup != nil {
			st.old.cancel()
		}
	}
	next := make(map[string]*entry, len(steps))
	var waits []<-chan spec.Change
	var ends []ended
	for _, st := range steps {
		if st.runtime && st.act != actDrop {
			// publish_auth is no unit: its edit reaches the stream's next
			// build (R-TP9). Stored before Submit, whose rebuild runs on the
			// supervisor's goroutine and reads it: the mailbox orders the two.
			st.old.open.Store(!tmpls[st.old.raw.Template].PublishAuth)
		}
		if st.end != "" {
			ends = append(ends, ended{name: st.name, template: st.old.raw.Template, reason: st.end, seq: st.old.seq})
		}
		switch st.act {
		case actKeep:
			e := *st.old
			e.raw, e.sp = st.raw, st.sp
			next[st.name] = &e
		case actDrop:
		case actSet:
			next[st.name] = &entry{raw: st.raw, sp: st.sp}
		case actStart:
			e := &entry{raw: st.raw, sp: st.sp}
			m.start(e, false)
			next[st.name] = e
		case actSubmit:
			waits = append(waits, st.old.sup.Submit(st.sp))
			if m.submitted != nil {
				m.submitted(st.name)
			}
			e := *st.old
			e.raw, e.sp = st.raw, st.sp
			next[st.name] = &e
		case actFail:
			next[st.name] = failed(st.raw, st.sp, st.errs)
		}
	}
	m.streams.Store(&next) // last: a reader sees the edit whole
	return waits, ends
}

// publish publishes the events of one step of an edit: none for an
// unchanged stream. A runtime stream a configured one replaces has its
// stream.deleted first, then the configured one's stream.created.
func (m *Manager) publish(st step) {
	bus := m.env.Events
	if st.end != "" {
		events.StreamDeleted.Publish(bus, st.name, events.Deleted{Runtime: true, Reason: st.end})
	}
	switch st.applied {
	case appliedCreated:
		events.StreamCreated.Publish(bus, st.name, events.Created{Disabled: st.sp.Disabled})
	case appliedDeleted:
		if st.end == "" {
			events.StreamDeleted.Publish(bus, st.name, events.Deleted{})
		}
	case appliedMetadata, appliedOutputs, appliedLive, appliedRebuild, appliedStopped, appliedStarted:
		events.StreamUpdated.Publish(bus, st.name, events.Updated{Applied: st.applied})
	case appliedUnchanged:
	}
}

// Replace is ReplaceSet with the mounts and the templates in force.
func (m *Manager) Replace(ctx context.Context, streams []spec.Stream, commit func() error) ([]Outcome, error) {
	return m.replace(ctx, streams, nil, commit)
}

// ReplaceSet makes set.Streams the whole set, all or nothing. Each stream
// runs, is judged and is compared resolved against its template in
// set.Templates (spec.Resolve): a template edit reaches each stream that
// inherits from it as the same edit of its resolved document would
// (R-TP6). It judges the streams that are new or changed and enabled:
// Check, their claims against the server's, each other's and those of the
// streams that have a supervisor and are not changed, and their copy://
// cycles. On any error it returns every
// one of them, joined (errors.Is finds ErrInvalid and ErrConflict, both when
// both are there), and changes nothing. Otherwise it calls commit, when not
// nil; if commit fails, its error is returned and nothing changed. Then it
// applies the difference and returns one Outcome per name of the old and the
// new set, sorted by name; a runtime stream the edit leaves unchanged has
// none.
//
// Once commit has succeeded, Replace returns a nil error, whatever happens
// to ctx: the edit is in the file and in force, and a caller that saw an
// error would keep stale bookkeeping. ctx only ends the wait for the
// supervisors to apply the edit; they finish on their own.
//
// A stream without a supervisor (disabled, or left stopped at load) holds no
// claims. A disabled one is not judged while it stays as it is; one that
// changes and stays disabled is "stopped". An edit of a title, a
// description or tags alone changes nothing that runs, and is no change
// here: the stream is not judged, its supervisor is told nothing, and its
// outcome is "metadata". An enabled stream that was left stopped because it
// could not run, and whose resolved document the edit leaves as it was, but
// maybe for its title, description and tags, is tried again by every edit,
// after the streams the edit touches: judged as a changed stream is, it
// starts ("started") when nothing stands in its way any more, and otherwise
// stays stopped ("unchanged", or "metadata") with the reason refreshed,
// which never fails the edit. The streams have passed Validate
// and have distinct names.
//
// Every stream is judged against set.VOD, the mounts after the edit. A
// mount the edit removes or renames may not be named by a stream that keeps
// its supervisor and its inputs: such an edit is refused (ErrInvalid, the
// text naming the stream and the mounts there would be). The mounts are in
// force before any supervisor starts or gets the edit (R-V16); a mount
// whose path changes is taken by each reader at its next pass (R-V11).
//
// The runtime streams never fail an edit (R-TP10). Each is re-resolved
// against its template and edited like a configured stream; it ends, with
// stream.deleted{runtime, reason}, when a configured stream takes its name
// (EndReplaced: the same step creates that stream), when its template is
// gone or takes no publish any more, or when it cannot run beside the
// edited set (EndTemplateRemoved), and, newest first, while the
// configured streams and the runtime ones are more than spec.MaxStreams
// (EndLimit). Env.OnRuntimeEnd is called for each after the edit.
func (m *Manager) ReplaceSet(ctx context.Context, set Set, commit func() error) ([]Outcome, error) {
	return m.replace(ctx, set.Streams, &set, commit)
}

// replace is ReplaceSet of streams, with the mounts and templates of set;
// a nil set is the ones in force, read under edit, so that an edit between
// the read and the plan cannot be undone by it.
func (m *Manager) replace(ctx context.Context, streams []spec.Stream, set *Set, commit func() error) ([]Outcome, error) {
	m.edit.Lock()
	if m.closed {
		m.edit.Unlock()
		return nil, ErrClosed
	}
	mounts, tmpls, lis := m.inForce(set)
	steps, err := m.plan(streams, mounts, tmpls, lis)
	if err == nil && commit != nil {
		err = commit()
	}
	if err != nil {
		m.edit.Unlock()
		return nil, err
	}
	waits, ends := m.apply(mounts, tmpls, lis, steps) //nolint:contextcheck // a supervisor outlives the call that created it: it runs under the manager's context
	m.edit.Unlock()
	m.runtimeEnded(ends)

	out := make([]Outcome, 0, len(steps))
	for _, st := range steps {
		if st.runtime && st.applied == appliedUnchanged {
			continue
		}
		out = append(out, Outcome{Name: st.name, Applied: st.applied})
	}
	// The outcomes do not depend on the answers. A channel closed without
	// one is a supervisor that stopped first: the manager is closing.
	for _, w := range waits {
		select {
		case <-w:
		case <-ctx.Done():
			return out, nil
		}
	}
	return out, nil
}

// Judge reports what ReplaceSet would refuse set for, and changes nothing:
// nil when it would be accepted (its commit aside), ErrClosed on a closed
// manager. A caller that holds whatever serialises its own edits gets the
// answer ReplaceSet gives next, since the runtime streams, which may come
// and go in between, never fail an edit.
func (m *Manager) Judge(set Set) error {
	m.edit.Lock()
	defer m.edit.Unlock()
	if m.closed {
		return ErrClosed
	}
	mounts, tmpls, lis := m.inForce(&set)
	_, err := m.plan(set.Streams, mounts, tmpls, lis)
	return err
}

// VOD returns the VOD mounts in force.
func (m *Manager) VOD() vod.Mounts { return *m.mounts.Load() }

// VODRefs returns every VOD input of every stream, resolved, running,
// disabled, left stopped or runtime, by stream name, then input index. A mount and a path are
// matched by name: an alias of a file is another reference.
//
// VOD and VODRefs read separate atomics, so an edit may fall between two
// calls: a caller that needs a consistent pair reads both under the lock
// it holds around its edits (the server's cfg).
func (m *Manager) VODRefs() []VODRef {
	cur := *m.streams.Load()
	var out []VODRef
	for _, name := range slices.Sorted(maps.Keys(cur)) {
		for i, in := range cur[name].sp.Inputs {
			if mount, path, ok := ingest.VODRef(in.URL); ok {
				out = append(out, VODRef{Stream: name, Input: i, Mount: mount, Path: path})
			}
		}
	}
	return out
}

// Get returns the document of the configured stream name as it was given,
// not resolved (Resolved is): its URLs are not redacted. A runtime stream
// has no document: ok is false for it (R-TP16).
func (m *Manager) Get(name string) (spec.Stream, bool) {
	e := (*m.streams.Load())[name]
	if e == nil || e.runtime {
		return spec.Stream{}, false
	}
	return e.raw.Clone(), true
}

// List returns every configured stream's document, sorted by name, as
// they were given: their URLs are not redacted. Runtime streams are not
// in it (Runtime lists them).
func (m *Manager) List() []spec.Stream {
	cur := *m.streams.Load()
	out := make([]spec.Stream, 0, len(cur))
	for _, name := range slices.Sorted(maps.Keys(cur)) {
		if e := cur[name]; !e.runtime {
			out = append(out, e.raw.Clone())
		}
	}
	return out
}

// Status returns the state of the stream name, configured or runtime. A
// stream without a supervisor reports state "stopped", with the reason it
// was left so, if any, as its LastError.
func (m *Manager) Status(name string) (Status, bool) {
	e := (*m.streams.Load())[name]
	if e == nil {
		return Status{}, false
	}
	if e.sup != nil {
		st := e.sup.Status()
		st.Template, st.Runtime = e.raw.Template, e.runtime
		// The document's, not the supervisor's spec: an edit of them alone
		// never reaches it.
		st.Title, st.Tags = e.raw.Labels()
		return st, true
	}
	red := e.sp.Redacted()
	st := Status{
		Name:        name,
		Title:       red.Title,
		Tags:        red.Tags,
		State:       stateStopped,
		Template:    e.raw.Template,
		LastError:   e.err,
		Served:      e.sp.Served(),
		Outputs:     red.Out(),
		Inputs:      inputsOf(red),
		ActiveInput: -1,
		PinnedInput: -1,
		InputStats:  idleInputs(len(e.sp.Inputs)),
		Tracks:      []Track{},
	}
	if e.err != "" {
		at := e.errAt
		st.LastErrorAt = &at
	}
	return st, true
}

// Refreshed is what RefreshAsset did to one stream.
type Refreshed struct {
	Stream string `json:"stream"`
	OK     bool   `json:"ok"`              // the running picture has the new bytes
	Error  string `json:"error,omitempty"` // scrubbed; "between generations: taken at the next build" for ErrNoGeneration
}

// The Error texts of RefreshAsset that are not a build's error.
const (
	refreshBetween   = "between generations: taken at the next build"
	refreshCancelled = "cancelled"
	refreshStopped   = "stopped: the stream's supervisor has ended"
)

// AssetUsers returns the names of the streams whose resolved spec refers to the asset, sorted: running, disabled,
// left stopped or runtime, so an asset only a template names is used by each stream that inherits it. It cannot see a config entry the start skipped (such an entry never became a stream): the server
// refuses asset deletes while one exists.
func (m *Manager) AssetUsers(name string) []string {
	cur := *m.streams.Load()
	var out []string
	for _, n := range slices.Sorted(maps.Keys(cur)) {
		if slices.Contains(cur[n].sp.Assets(), name) {
			out = append(out, n)
		}
	}
	return out
}

// RefreshAsset tells every stream that has a supervisor and whose resolved spec refers to the asset (runtime streams
// included) to load it again, waits for their answers (or for ctx: the rest are reported with Error "cancelled"),
// and returns one entry per such stream, by name.
//
// Every refresh is asked for before the first wait, so a stream's answer
// does not wait behind another's, and ctx ends only the waits: a refresh
// that was asked for is still done. A supervisor that stops before it
// answers is reported with OK false.
func (m *Manager) RefreshAsset(ctx context.Context, name string) []Refreshed {
	cur := *m.streams.Load()
	var out []Refreshed
	var waits []<-chan error
	for _, n := range slices.Sorted(maps.Keys(cur)) {
		e := cur[n]
		if e.sup == nil || !slices.Contains(e.sp.Assets(), name) {
			continue
		}
		out = append(out, Refreshed{Stream: n})
		waits = append(waits, e.sup.Refresh())
	}
	for i, w := range waits {
		if ctx.Err() != nil {
			out[i].Error = refreshCancelled
			continue
		}
		select {
		case err, ok := <-w:
			switch {
			case !ok:
				out[i].Error = refreshStopped
			case err == nil:
				out[i].OK = true
			case errors.Is(err, ErrNoGeneration):
				out[i].Error = refreshBetween
			default:
				out[i].Error = logging.Scrub(err.Error())
			}
		case <-ctx.Done():
			out[i].Error = refreshCancelled
		}
	}
	return out
}

// Shot returns the latest thumbnail of the stream name and when it arrived.
func (m *Manager) Shot(name string) (picture.Shot, time.Time, bool) {
	e := (*m.streams.Load())[name]
	if e == nil || e.sup == nil {
		return picture.Shot{}, time.Time{}, false
	}
	return e.sup.Shot()
}

// view returns what the stream of a served name serves now: the name is
// split at its first "_", which no stream name has.
func (m *Manager) view(served string) (*View, bool) {
	name, _, _ := strings.Cut(served, "_")
	e := (*m.streams.Load())[name]
	if e == nil || e.sup == nil {
		return nil, false
	}
	return e.sup.View(), true
}

// Hub returns the hub of a served name for the output out, which is httpts,
// rtmp, rtsp or srt; ok is false while the stream does not serve that name
// on that output.
func (m *Manager) Hub(out Output, served string) (*hub.Hub, bool) {
	v, ok := m.view(served)
	if !ok {
		return nil, false
	}
	on := false
	switch out {
	case OutHTTPTS:
		on = v.Outputs.HTTPTS
	case OutRTMP:
		on = v.Outputs.RTMP
	case OutRTSP:
		on = v.Outputs.RTSP
	case OutSRT:
		on = v.Outputs.SRT
	case OutHLS, OutDASH: // served by Packager
	}
	if h := v.Single[served]; on && h != nil {
		return h, true
	}
	return nil, false
}

// SRT returns the hub of a served name for the SRT output and the passphrase
// its callers must present ("" for none), both from one View; ok is false
// while the stream does not serve that name over SRT. It never waits for an
// edit.
func (m *Manager) SRT(served string) (h *hub.Hub, passphrase string, ok bool) {
	v, found := m.view(served)
	if !found || !v.Outputs.SRT {
		return nil, "", false
	}
	if h = v.Single[served]; h == nil {
		return nil, "", false
	}
	return h, v.Outputs.SRTPassphrase, true
}

// PlayInfo is what the play gate needs of the stream that serves a name.
type PlayInfo struct {
	Stream   string // the stream's name
	PlayAuth bool   // it requires a play token
	Policy   string // its resolved playback_policy; "" none
	// Segment is the longest segment its HLS and DASH serve now
	// (live.Packager.LongestSegment); 0 without a packager.
	Segment time.Duration
}

// PlayInfo returns the stream that serves a name on any output, whether it
// requires a play token, its playback policy and its segments, from one View; ok is false
// while no running stream serves the name, between two generations included
// (View.Gen 0), which the sessions sweep takes as "ask again" (R-SE11). It
// never waits for an edit.
func (m *Manager) PlayInfo(served string) (PlayInfo, bool) {
	v, found := m.view(served)
	if !found || v.Gen == 0 {
		return PlayInfo{}, false
	}
	if v.Single[served] == nil && v.Packs[served] == nil {
		return PlayInfo{}, false
	}
	name, _, _ := strings.Cut(served, "_")
	pi := PlayInfo{Stream: name, PlayAuth: v.Outputs.PlayAuth, Policy: v.Policy}
	if p := v.Packs[served]; p != nil {
		pi.Segment = p.LongestSegment()
	}
	return pi, true
}

// Packager returns the packager of a served name for the output out, which
// is hls or dash; ok is false while the stream does not serve that name on
// that output.
func (m *Manager) Packager(out Output, served string) (*live.Packager, bool) {
	v, ok := m.view(served)
	if !ok {
		return nil, false
	}
	on := false
	switch out {
	case OutHLS:
		on = v.Outputs.HLS
	case OutDASH:
		on = v.Outputs.DASH
	case OutHTTPTS, OutRTMP, OutRTSP, OutSRT: // served by Hub
	}
	if p := v.Packs[served]; on && p != nil {
		return p, true
	}
	return nil, false
}

// CopyHub returns what copy://name reads: <stream> is its source hub,
// <stream>_<label> that rendition's hub, whatever outputs are on.
func (m *Manager) CopyHub(name string) (*hub.Hub, bool) {
	v, ok := m.view(name)
	if !ok {
		return nil, false
	}
	h := v.Source
	if strings.Contains(name, "_") {
		h = v.Single[name]
	}
	return h, h != nil
}

// states are the states of openstreamer_streams, in the order written.
var states = []string{stateRunning, stateStarting, stateNoInput, stateBackoff, stateStopped}

// Collect writes openstreamer_streams{state} and every supervisor's series,
// by name. Only the current supervisor of a name is collected: while a
// predecessor tears down, two supervisors have the name, and its series
// written twice would fail the whole scrape.
func (m *Manager) Collect(w *metrics.Writer) {
	cur := *m.streams.Load()
	names := slices.Sorted(maps.Keys(cur))
	count := map[string]int{}
	for _, name := range names {
		if sup := cur[name].sup; sup != nil {
			count[sup.state()]++
		} else {
			count[stateStopped]++
		}
	}
	for _, state := range states {
		w.Gauge("openstreamer_streams", "Streams, by state.", float64(count[state]), metrics.L("state", state))
	}
	for _, name := range names {
		if sup := cur[name].sup; sup != nil {
			sup.Collect(w)
		}
	}
}
