package webhook

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

// The defaults of Options and of a Target's zero fields.
const (
	defaultMinBackoff   = time.Second
	defaultMaxBackoff   = 60 * time.Second
	defaultShutdownWait = 2 * time.Second
	defaultTimeout      = 10 * time.Second
	defaultBatchMax     = 100
	defaultQueue        = 10000
	defaultMaxAttempts  = 20
	dropLogEvery        = 10 * time.Second
)

// ErrNoTarget is Test's error for a name that is not an enabled target.
var ErrNoTarget = errors.New("webhook: no such target")

// Config is what the service delivers to.
type Config struct {
	FileRoot string   // the root the server started with
	Targets  []Target // in config order
}

// Target is one webhook target, with the config's defaults filled in.
// Exactly one of URL and File is set.
type Target struct {
	Name          string
	URL           string            // http target
	File          string            // file target; absolute
	Secret        string            // http only; "" sends no signature
	Headers       map[string]string // http only
	Events        []string          // patterns, valid; empty matches as ["*"]: every event but the opt-in families (session.*)
	Streams       []string          // empty means every stream
	ExceptStreams []string          // the streams left out; the config refuses it with Streams
	Timeout       time.Duration     // http only; 0 means 10 s
	BatchMax      int               // http only; 0 means 100
	BatchWait     time.Duration     // http only; 0 sends at once
	Queue         int               // 0 means 10000
	MaxAttempts   int               // the attempts a batch gets before it is dropped; 0 means 20
	MaxBytes      int64             // file only
	Keep          int               // file only
	Disabled      bool
}

// kind returns "http" or "file".
func (t *Target) kind() string {
	if t.URL != "" {
		return "http"
	}
	return "file"
}

// same reports whether a and b are the same settings.
func (t *Target) same(o *Target) bool {
	return t.Name == o.Name && t.URL == o.URL && t.File == o.File && t.Secret == o.Secret &&
		maps.Equal(t.Headers, o.Headers) && slices.Equal(t.Events, o.Events) &&
		slices.Equal(t.Streams, o.Streams) && slices.Equal(t.ExceptStreams, o.ExceptStreams) && t.Timeout == o.Timeout && t.BatchMax == o.BatchMax &&
		t.BatchWait == o.BatchWait && t.Queue == o.Queue && t.MaxAttempts == o.MaxAttempts &&
		t.MaxBytes == o.MaxBytes && t.Keep == o.Keep && t.Disabled == o.Disabled
}

// maxAttempts returns the attempts a batch gets before it is dropped.
func (t *Target) maxAttempts() int {
	if t.MaxAttempts > 0 {
		return t.MaxAttempts
	}
	return defaultMaxAttempts
}

// queueSize returns the target's queue bound.
func (t *Target) queueSize() int {
	if t.Queue > 0 {
		return t.Queue
	}
	return defaultQueue
}

// everyEvent is the filter of a target without an events list.
var everyEvent = []string{"*"}

// matches applies R-W13's filters. webhook.test reaches a target only
// through Test. A target without an events list matches as ["*"], which
// leaves out the opt-in families (M6.4's R-SE18).
func (t *Target) matches(ev *events.Event) bool {
	if ev.Type == events.WebhookTest.Type() {
		return false
	}
	patterns := t.Events
	if len(patterns) == 0 {
		patterns = everyEvent
	}
	if !slices.ContainsFunc(patterns, func(p string) bool { return events.Match(p, ev.Type) }) {
		return false
	}
	if ev.Stream == "" {
		return true // an event of the server as a whole passes both lists
	}
	return (len(t.Streams) == 0 || slices.Contains(t.Streams, ev.Stream)) && !slices.Contains(t.ExceptStreams, ev.Stream)
}

// Options configures a Service.
type Options struct {
	Logger       *slog.Logger                         // nil discards
	Version      string                               // User-Agent: openstreamer/<Version>
	RootCAs      *x509.CertPool                       // tests only; nil means the system's
	Protected    []string                             // files no file target may write (R-W9)
	Now          func() time.Time                     // nil means time.Now
	After        func(time.Duration) <-chan time.Time // backoff, batch waits and ShutdownWait; nil means time.After
	MinBackoff   time.Duration                        // 0 means 1 s
	MaxBackoff   time.Duration                        // 0 means 60 s
	ShutdownWait time.Duration                        // 0 means 2 s
}

// entry is what belongs to a target's name: its queue and its counters.
type entry struct {
	q *queue
	c *counters
}

// worker is one generation of a target's delivery loop.
type worker struct {
	cfg    Target
	root   string
	cancel context.CancelFunc // ends its drain context
	done   chan struct{}      // closed when the loop returns
}

// tstate is a target in the snapshot.
type tstate struct {
	cfg   Target
	kind  string
	shown string // Status.Target
	e     *entry // nil when disabled
}

// snapshot is the immutable view Handle, Status and Collect read.
type snapshot struct {
	targets []*tstate
}

// Service queues events per target and delivers them (R-W10 to R-W16).
type Service struct {
	opt  Options
	log  *slog.Logger
	snap atomic.Pointer[snapshot]

	// mu serialises Apply, Test's lookup and Run's stop. It is never held
	// across a wait, and Handle, Status and Collect never take it.
	mu       sync.Mutex
	entries  map[string]*entry  // replaced, never changed in place
	workers  map[string]*worker // the enabled targets' current workers
	stopped  bool
	stopping chan struct{} // closed when the stop begins: the workers' stop mode
	running  atomic.Bool

	sinkSeam func(Target) sink // tests: replaces newSink
	waitHook func(gen uint64)  // tests: called between a worker's empty check and its wait
}

// New returns a service with no target. It starts no goroutine: Apply
// starts the workers and Run stops them.
func New(opt Options) *Service {
	if opt.Logger == nil {
		opt.Logger = slog.New(slog.DiscardHandler)
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.After == nil {
		opt.After = time.After
	}
	if opt.MinBackoff <= 0 {
		opt.MinBackoff = defaultMinBackoff
	}
	if opt.MaxBackoff <= 0 {
		opt.MaxBackoff = defaultMaxBackoff
	}
	opt.MaxBackoff = max(opt.MaxBackoff, opt.MinBackoff)
	if opt.ShutdownWait <= 0 {
		opt.ShutdownWait = defaultShutdownWait
	}
	s := &Service{
		opt:      opt,
		log:      opt.Logger,
		entries:  map[string]*entry{},
		workers:  map[string]*worker{},
		stopping: make(chan struct{}),
	}
	s.snap.Store(&snapshot{})
	return s
}

// Apply makes c the targets in force (R-W12). It diffs by name, never
// fails and never waits for a worker:
//   - a new name gets a queue and a worker;
//   - a removed or disabled name has its worker cancelled and its queue
//     closed, what it held counted removed;
//   - a changed target gets a worker of the next generation on the same
//     queue, which a smaller queue bound trims (overflow);
//   - an unchanged target is untouched.
//
// After Run's stop, Apply does nothing. The drops it counts are logged
// after Service.mu is released: a log write is never made under it.
func (s *Service) Apply(c Config) {
	for _, log := range s.apply(c) {
		log()
	}
}

// apply is Apply under Service.mu; it returns the drop log lines that are
// due, for Apply to write after the unlock.
func (s *Service) apply(c Config) (logs []func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil
	}
	entries := make(map[string]*entry, len(c.Targets))
	workers := make(map[string]*worker, len(c.Targets))
	snap := &snapshot{targets: make([]*tstate, 0, len(c.Targets))}
	seen := make(map[string]bool, len(c.Targets))
	for _, t := range c.Targets {
		if seen[t.Name] {
			continue // names are unique in a parsed config: the first wins
		}
		seen[t.Name] = true
		t := cloneTarget(t)
		ts := &tstate{cfg: t, kind: t.kind(), shown: shown(&t, c.FileRoot)}
		snap.targets = append(snap.targets, ts)
		if t.Disabled {
			continue
		}
		e := s.entries[t.Name]
		w := s.workers[t.Name]
		switch {
		case e == nil:
			e = &entry{q: newQueue(t.queueSize()), c: &counters{}}
			workers[t.Name] = s.start(t, c.FileRoot, e, e.q.bump())
		case w.cfg.same(&t) && (w.root == c.FileRoot || t.File == ""):
			workers[t.Name] = w
		default:
			gen := e.q.bump() // first, so the old worker's late ack is ignored
			w.cancel()
			if n := e.q.resize(t.queueSize()); n > 0 {
				logs = appendLog(logs, s.countDrop(t.Name, e.c, DropOverflow, n))
			}
			workers[t.Name] = s.start(t, c.FileRoot, e, gen)
		}
		entries[t.Name] = e
		ts.e = e
	}
	for name, e := range s.entries {
		if _, kept := entries[name]; kept {
			continue
		}
		n := e.q.close(DropRemoved)
		s.workers[name].cancel()
		if n > 0 {
			logs = appendLog(logs, s.countDrop(name, e.c, DropRemoved, n))
		}
	}
	s.entries, s.workers = entries, workers
	s.snap.Store(snap)
	return logs
}

// appendLog appends log to logs unless it is nil.
func appendLog(logs []func(), log func()) []func() {
	if log == nil {
		return logs
	}
	return append(logs, log)
}

// cloneTarget copies t's map and slices, so the caller may change its own.
func cloneTarget(t Target) Target {
	t.Headers = maps.Clone(t.Headers)
	t.Events = slices.Clone(t.Events)
	t.Streams = slices.Clone(t.Streams)
	t.ExceptStreams = slices.Clone(t.ExceptStreams)
	return t
}

// shown is a target's Status.Target: the URL's origin, or the file's path
// relative to the started root. A file outside that root (a file_root not
// yet in force) shows its base name only: no host path is shown.
func shown(t *Target, root string) string {
	if t.URL != "" {
		return Origin(t.URL)
	}
	if root != "" {
		if rel, err := filepath.Rel(root, t.File); err == nil && filepath.IsLocal(rel) {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.Base(t.File)
}

// start runs a worker of generation gen for t under a drain context of
// its own (R-W16). Called with s.mu held.
func (s *Service) start(t Target, root string, e *entry, gen uint64) *worker {
	ctx, cancel := context.WithCancel(context.Background())
	w := &worker{cfg: t, root: root, cancel: cancel, done: make(chan struct{})}
	var sk sink
	if s.sinkSeam != nil {
		sk = s.sinkSeam(t)
	} else {
		sk = newSink(t, s, root)
	}
	go s.work(ctx, t, shown(&t, root), e, sk, gen, w.done)
	return w
}

// Handle queues ev's body to every enabled target whose filters it passes
// (R-W13). It is the bus's handler and never blocks.
func (s *Service) Handle(ev events.Event, body []byte) {
	for _, t := range s.snap.Load().targets {
		if t.e != nil && t.cfg.matches(&ev) {
			s.enqueue(t.cfg.Name, t.e, body)
		}
	}
}

// enqueue pushes body to e's queue and counts what that drops. When body
// itself was not queued, queued is false and why says why.
func (s *Service) enqueue(name string, e *entry, body []byte) (queued bool, why Drop) {
	n, queued, why := e.q.push(body)
	if n > 0 {
		s.dropped(name, e.c, DropOverflow, n)
	}
	if !queued && why != DropOverflow {
		s.dropped(name, e.c, why, 1)
	}
	return queued, why
}

// dropped counts n events dropped for why and logs it, at most once every
// 10 s per target. A caller under Service.mu calls countDrop instead.
func (s *Service) dropped(name string, c *counters, why Drop, n int) {
	if log := s.countDrop(name, c, why, n); log != nil {
		log()
	}
}

// countDrop counts n events dropped for why and returns the writer of the
// log line when one is due, at most once every 10 s per target, else nil.
// It takes no lock and writes nothing, so a caller under Service.mu writes
// the line after the unlock.
func (s *Service) countDrop(name string, c *counters, why Drop, n int) func() {
	total := c.dropped[why].Add(uint64(n))
	now := s.opt.Now().UnixNano()
	last := c.dropLogged.Load()
	if last != 0 && now-last < int64(dropLogEvery) {
		return nil
	}
	if !c.dropLogged.CompareAndSwap(last, now) {
		return nil
	}
	return func() {
		s.log.Warn("webhook: events dropped", "target", name, "reason", why.String(), "dropped", total)
	}
}

// Test encodes ev and queues it to the target name alone, whatever its
// filters (R-W13). It is ErrNoTarget for a name that is not an enabled
// target, also when the target is removed or the service stops before the
// event is queued, and an error when the event is dropped at once.
func (s *Service) Test(name string, ev events.Event) error {
	s.mu.Lock()
	e := s.entries[name]
	s.mu.Unlock()
	if e == nil {
		return fmt.Errorf("webhook: test %q: %w", name, ErrNoTarget)
	}
	body, err := events.Encode(ev)
	if err != nil {
		return fmt.Errorf("webhook: test: %w", err)
	}
	queued, why := s.enqueue(name, e, body)
	switch {
	case queued:
		return nil
	case why == DropOverflow:
		return fmt.Errorf("webhook: test %q: dropped, every queued event is in flight", name)
	default: // removed by a racing Apply, or the service stopped
		return fmt.Errorf("webhook: test %q: %w", name, ErrNoTarget)
	}
}

// Run returns at ctx's end, after R-W16's bounded drain:
//  1. every worker switches to the stop mode (no backoff, no batch wait,
//     return when the queue is empty or an attempt fails), and the
//     budget of ShutdownWait is armed; no attempt in flight is cancelled;
//  2. Run waits for the workers or the budget, whichever ends first;
//  3. it cancels the drain contexts, closes every queue (which bumps its
//     generation, so a late ack changes nothing) and counts what each still
//     holds as shutdown.
//
// A worker still blocked is abandoned. Run runs once; a second call
// returns at once.
func (s *Service) Run(ctx context.Context) {
	if s.running.Swap(true) {
		return
	}
	<-ctx.Done()
	s.mu.Lock()
	s.stopped = true
	close(s.stopping)
	dones := make([]chan struct{}, 0, len(s.workers))
	for _, w := range s.workers {
		dones = append(dones, w.done)
	}
	s.mu.Unlock()

	budget := s.opt.After(s.opt.ShutdownWait)
wait:
	for _, d := range dones {
		select {
		case <-d:
		case <-budget:
			break wait
		}
	}

	var logs []func()
	s.mu.Lock()
	for name, w := range s.workers {
		e := s.entries[name]
		n := e.q.close(DropShutdown)
		w.cancel()
		if n > 0 {
			logs = appendLog(logs, s.countDrop(name, e.c, DropShutdown, n))
		}
	}
	s.mu.Unlock()
	for _, log := range logs { // after the unlock, as Apply's
		log()
	}
}

// isStopping reports whether the stop has begun.
func (s *Service) isStopping() bool {
	select {
	case <-s.stopping:
		return true
	default:
		return false
	}
}

// userAgent is the User-Agent of every request.
func (s *Service) userAgent() string {
	return "openstreamer/" + strings.TrimSpace(s.opt.Version)
}
