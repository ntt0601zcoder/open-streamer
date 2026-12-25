package dvr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// Options configure a Library.
type Options struct {
	Dir    string
	Now    func() time.Time            // nil means time.Now
	Logger *slog.Logger                // nil discards
	OnDrop func(stream, reason string) // called at the first drop of each run of drops, "queue" or "write"; must not block; nil: nothing
	Tuning Tuning                      // tests only; cmd/openstreamer never sets it

	files fileOps // tests only: the file system; nil means the real one
}

// Stream is what Configure gives for one stream that asks for a recording.
type Stream struct {
	Limits        Limits
	AudioLanguage string // for the playlists (R-DV12); "" for none
}

// The bounds of the library's own waits (R-DV22).
const (
	defaultSweepEvery = 10 * time.Second // R-DV14
	defaultTickEvery  = time.Second      // M-10: each recording syncs on its own phase, to within a second
	closeBound        = 5 * time.Second
)

// checkFile is the file Open creates and removes to check that Dir can be written.
const checkFile = ".open-check.tmp"

// Library owns every recording under Dir whose directory name is a valid stream name (R-DV6). It lists them at Open
// and opens each at its first use (R-DV22): a Recorder, an Info or Timeline, or a sweep.
type Library struct {
	dir        string
	fs         fileOps
	now        func() time.Time
	log        *slog.Logger
	onDrop     func(stream, reason string)
	tuning     Tuning
	closeWait  time.Duration // closeBound; tests shorten it
	bodies     *bodyCache    // the playlists and MPDs the handler built (R-DV22)
	buildSlots chan struct{} // a slot per playlist or MPD being built (maxBuilds)

	mu       sync.Mutex
	closed   bool
	halting  bool // Stopping was called
	entries  map[string]*entry
	streams  map[string]Stream
	removing map[string]removal // a recording's directory being removed
}

// removal is a removal of an empty recording's directory in progress.
type removal struct {
	gone chan struct{}   // closed when the removal has ended
	prev <-chan struct{} // the removed recording's writer's done
}

// entry is one recording the library knows: listed by Open, or named by a Recorder.
type entry struct {
	rec  *recording // nil until its first use
	held bool       // a Recorder was handed out: never removed in this process
}

// Open creates Dir if it is absent (0750), checks that a file can be created in it, and lists the recordings in it.
// It reads no recording: each is opened at its first use (R-DV22). A directory entry that is not a directory with a
// valid stream name is ignored, with one warning, and never deleted.
func Open(opt Options) (*Library, error) {
	l := &Library{
		dir:        opt.Dir,
		fs:         opt.files,
		now:        opt.Now,
		log:        opt.Logger,
		onDrop:     opt.OnDrop,
		tuning:     opt.Tuning,
		closeWait:  closeBound,
		bodies:     newBodyCache(),
		buildSlots: make(chan struct{}, maxBuilds),
		entries:    map[string]*entry{},
		streams:    map[string]Stream{},
		removing:   map[string]removal{},
	}
	if l.fs == nil {
		l.fs = osFiles
	}
	if l.now == nil {
		l.now = time.Now
	}
	if l.log == nil {
		l.log = slog.New(slog.DiscardHandler)
	}
	if l.dir == "" {
		return nil, errors.New("dvr: open: no directory")
	}
	if err := l.fs.MkdirAll(l.dir, dirMode); err != nil {
		return nil, fmt.Errorf("dvr: open: %w", noPath(err))
	}
	check := filepath.Join(l.dir, checkFile)
	f, err := l.fs.OpenFile(check, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|oNoFollow, fileMode)
	if err != nil {
		return nil, fmt.Errorf("dvr: open: %w", noPath(err))
	}
	cerr := f.Close()
	if err := l.fs.Remove(check); err != nil {
		return nil, fmt.Errorf("dvr: open: %w", noPath(err))
	}
	if cerr != nil {
		return nil, fmt.Errorf("dvr: open: %w", noPath(cerr))
	}
	des, err := l.fs.ReadDir(l.dir)
	if err != nil {
		return nil, fmt.Errorf("dvr: open: %w", noPath(err))
	}
	for _, de := range des {
		if de.IsDir() && spec.ValidName(de.Name()) {
			l.entries[de.Name()] = &entry{}
			continue
		}
		l.log.Warn("dvr: an entry of the directory that is not a recording is ignored", "name", de.Name())
	}
	return l, nil
}

// startLocked returns e's recording, starting it (and so its open, on its own goroutine) when it has none, or when
// its recording was stopped by a removal that then failed. It does no I/O. A new recording opens only once a removal
// of the directory has ended and once the writer it replaces has ended, so two writers never share a directory. It
// returns nil for a closed library whose entry was never started. l.mu is held.
func (l *Library) startLocked(name string, e *entry) *recording {
	if l.closed || (e.rec != nil && !e.rec.stopped()) {
		return e.rec
	}
	env := recEnv{fs: l.fs, now: l.now, log: l.log, tuning: l.tuning}
	if r, ok := l.removing[name]; ok {
		env.after, env.prev = r.gone, r.prev
	}
	if e.rec != nil {
		env.prev = e.rec.done
	}
	rec := newRecording(name, filepath.Join(l.dir, name), env)
	if f := l.onDrop; f != nil {
		rec.setOnDrop(func(reason string) { f(name, reason) })
	}
	if l.halting {
		rec.stopping()
	}
	if s, ok := l.streams[name]; ok {
		rec.setLimits(s.Limits)
	}
	e.rec = rec
	return rec
}

// Run sweeps every 10 s and ticks every second until ctx ends (R-DV14, M-10).
func (l *Library) Run(ctx context.Context) {
	sweepEvery, tickEvery := l.tuning.SweepEvery, l.tuning.TickEvery
	if sweepEvery <= 0 {
		sweepEvery = defaultSweepEvery
	}
	if tickEvery <= 0 {
		tickEvery = defaultTickEvery
	}
	sweep, tick := time.NewTicker(sweepEvery), time.NewTicker(tickEvery)
	defer sweep.Stop()
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			l.Tick()
		case <-sweep.C:
			l.sweep(ctx, l.now())
		}
	}
}

// Close stops every open recording's writer, all at once, waiting at most 5 s in all (R-DV22). A closed library
// hands out no Recorder and sweeps nothing; what it read stays readable.
func (l *Library) Close() error {
	l.mu.Lock()
	l.closed = true
	recs := l.recsLocked()
	l.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), l.closeWait)
	defer cancel()
	var failed atomic.Int64
	var wg sync.WaitGroup
	for _, rec := range recs {
		wg.Go(func() {
			if rec.close(ctx) != nil {
				failed.Add(1)
			}
		})
	}
	wg.Wait()
	if n := failed.Load(); n > 0 {
		return fmt.Errorf("dvr: close: %d of %d writers did not stop: %w", n, len(recs), ctx.Err())
	}
	return nil
}

// recsLocked returns the started recordings, by name.
func (l *Library) recsLocked() []*recording {
	recs := make([]*recording, 0, len(l.entries))
	for _, name := range slices.Sorted(maps.Keys(l.entries)) {
		if rec := l.entries[name].rec; rec != nil {
			recs = append(recs, rec)
		}
	}
	return recs
}

// Configure gives the limits of every stream that asks for a recording, and its audio language. It stores them and
// does no I/O: a named stream's recording takes them (setLimits) now if it is open, else when it opens; a recording
// not named keeps its own (R-DV6, R-DV22). Limits above R-DV4's cap are capped; a stream with no retention is taken
// as not named.
func (l *Library) Configure(streams map[string]Stream) {
	next := make(map[string]Stream, len(streams))
	for name, s := range streams {
		if lim, ok := normLimits(s.Limits); ok {
			s.Limits = lim
			next[name] = s
		}
	}
	type set struct {
		rec *recording
		lim Limits
	}
	var sets []set
	l.mu.Lock()
	l.streams = next
	for name, s := range next {
		if e, ok := l.entries[name]; ok && e.rec != nil {
			sets = append(sets, set{e.rec, s.Limits})
		}
	}
	l.mu.Unlock()
	for _, s := range sets {
		s.rec.setLimits(s.lim) // stores and posts a coalesced request: the writer rewrites limits.json
	}
}

// normLimits caps the hours at 8760 (X3) and refuses limits with no retention or a negative cap.
func normLimits(lim Limits) (Limits, bool) {
	if lim.RetentionHours < 1 || lim.MaxBytes < 0 {
		return Limits{}, false
	}
	lim.RetentionHours = min(lim.RetentionHours, defaultRetentionHours)
	return lim, true
}

// Sweep runs retention once, as of now (R-DV14). The first Sweep starts the open of every recording Open only
// listed and skips those not open yet; a later one sweeps them. A recording whose open failed is asked to open
// again, but for one refused as written by a newer version, which is left alone. A recording left empty is removed
// with its directory, unless a Recorder was handed out for it.
func (l *Library) Sweep(now time.Time) { l.sweep(context.Background(), now) }

// sweep is Sweep under ctx: a removal's close of a stalled writer waits no longer than ctx (nor than its own bound).
func (l *Library) sweep(ctx context.Context, now time.Time) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	type item struct {
		name string
		e    *entry
		rec  *recording
	}
	var items []item
	for _, name := range slices.Sorted(maps.Keys(l.entries)) {
		e := l.entries[name]
		if e.rec == nil {
			l.startLocked(name, e)
			continue
		}
		items = append(items, item{name, e, e.rec})
	}
	l.mu.Unlock()
	for _, it := range items {
		rec := it.rec
		select {
		case <-rec.ready():
		default:
			continue // not open yet
		}
		if err := rec.opened(); err != nil {
			if !errors.Is(err, errNewer) {
				rec.reopen()
			}
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if rec.sweep(now) {
			l.removeEmpty(ctx, it.name, it.e, rec)
		}
	}
}

// removeEmpty removes a recording left empty, and its directory, unless a Recorder was handed out for it (R-DV6). It
// stops the recording's writer first; a Recorder asked for meanwhile gets a new recording, which opens once the
// removal and the old writer have ended. A writer that does not stop within the bound puts the entry back, so the
// next sweep tries again. Only the recording's own files are removed: a directory holding anything else stays.
func (l *Library) removeEmpty(ctx context.Context, name string, e *entry, rec *recording) {
	l.mu.Lock()
	if e.held || l.closed || l.entries[name] != e || e.rec != rec {
		l.mu.Unlock()
		return
	}
	delete(l.entries, name)
	gone := make(chan struct{})
	l.removing[name] = removal{gone: gone, prev: rec.done}
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		delete(l.removing, name)
		l.mu.Unlock()
		close(gone)
	}()

	ctx, cancel := context.WithTimeout(ctx, l.closeWait)
	defer cancel()
	if err := rec.close(ctx); err != nil {
		l.log.Warn("dvr: an empty recording was not removed; tried again at the next sweep", "stream", name,
			"error", err.Error())
		l.mu.Lock()
		if l.entries[name] == nil {
			l.entries[name] = e // its next use starts a recording that waits for this writer to end
		}
		l.mu.Unlock()
		return
	}
	dir := filepath.Join(l.dir, name)
	des, err := l.fs.ReadDir(dir)
	if err != nil {
		l.log.Warn("dvr: an empty recording was not removed", "stream", name, "error", noPath(err).Error())
		return
	}
	for _, de := range des {
		n := de.Name()
		if _, _, chunkFile := parseChunkName(n); de.IsDir() ||
			(!chunkFile && n != metaFile && n != limitsFile && n != stateFile && !strings.HasSuffix(n, ".tmp")) {
			continue
		}
		if err := removeIfExists(l.fs, filepath.Join(dir, n)); err != nil {
			l.log.Warn("dvr: an empty recording was not removed", "stream", name, "error", err.Error())
			return
		}
	}
	if err := l.fs.Remove(dir); err != nil {
		l.log.Warn("dvr: the directory of an empty recording holds other files and stays", "stream", name,
			"error", noPath(err).Error())
	}
}

// Tick asks every open recording to sync on its phase, or to seal its chunk when no feed is attached (R-DV8).
func (l *Library) Tick() {
	l.mu.Lock()
	recs := l.recsLocked()
	l.mu.Unlock()
	for _, rec := range recs {
		rec.tick()
	}
}

// Recorder returns the stream's recorder at once: it does no I/O (the writer creates the directory and opens the
// recording, R-DV22), so a failure to open shows later, in Info's LastError and Dropped.Write, and recording resumes
// once a sweep's reopen succeeds. name is a valid stream name. A recording a Recorder was handed out for is never
// removed in this process. The error is for a library that is closed, or a name that is not valid.
func (l *Library) Recorder(name string) (*Recorder, error) {
	if !spec.ValidName(name) {
		return nil, errors.New("dvr: recorder: not a valid stream name")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, errors.New("dvr: recorder: the library is closed")
	}
	e := l.entries[name]
	if e == nil {
		e = &entry{}
		l.entries[name] = e
	}
	e.held = true
	return &Recorder{rec: l.startLocked(name, e)}, nil
}

// Recorder starts the sessions of one stream's recording.
type Recorder struct{ rec *recording }

// Begin starts a session; l becomes the recording's limits (capped at 8760 hours). It never waits and does no I/O.
// The Feed is a live.Sink.
func (r *Recorder) Begin(s Session, l Limits) *Feed {
	if n, ok := normLimits(l); ok {
		l = n
	} else {
		l = Limits{RetentionHours: defaultRetentionHours}
	}
	return r.rec.begin(s, l)
}

// started returns name's recording, starting it; ok false when the library knows no recording of that name.
func (l *Library) started(name string) (*recording, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[name]
	if e == nil {
		return nil, false
	}
	rec := l.startLocked(name, e)
	return rec, rec != nil
}

// wait waits for rec's open, at most until ctx is done; false when ctx ended first.
func wait(ctx context.Context, rec *recording) bool {
	select {
	case <-rec.ready():
		return true
	case <-ctx.Done():
		return false
	}
}

// LongestSegment returns the length of the longest segment that name's playlists may list, 0 for a recording the
// library has not opened yet, or none. It never waits and opens nothing.
func (l *Library) LongestSegment(name string) time.Duration {
	l.mu.Lock()
	var rec *recording
	if e := l.entries[name]; e != nil {
		rec = e.rec
	}
	l.mu.Unlock()
	if rec == nil {
		return 0
	}
	return rec.longestSegment()
}

// Info returns a recording's state; ok is false when the stream has none on disk. Info and Timeline wait for the
// recording's open, at most until ctx is done: then what is known so far is returned, with LastError saying that
// the open is in progress.
func (l *Library) Info(ctx context.Context, name string) (Info, bool) {
	rec, ok := l.started(name)
	if !ok {
		return Info{}, false
	}
	opened := wait(ctx, rec)
	in := rec.info()
	if !opened && in.LastError == "" {
		in.LastError = errOpening.Error()
	}
	return in, true
}

// Timeline is R-DV23's: the recorded ranges within [from, to] (zero times: unbounded), clipped to the floor, the
// gaps between them, and the oldest and newest recorded times; with more than limit ranges (limit > 0) the newest
// are kept and Truncated is set. Refusing a limit above 5000 is the caller's. ok is false when the stream has no
// recording, and when ctx ended before the recording's open did: the caller tells the two apart by ctx.Err().
func (l *Library) Timeline(ctx context.Context, name string, from, to time.Time, limit int) (Timeline, bool) {
	rec, ok := l.started(name)
	if !ok || !wait(ctx, rec) {
		return Timeline{}, false
	}
	return rec.timeline(from, to, limit), true
}

// Snapshot is Info and Timeline read together, as of one moment, so that the info's segments and newest agree with
// the timeline (the final review's Minor 9). It waits for the recording's open as Timeline does; ok is false when the
// stream has no recording, and when ctx ended before the open did.
func (l *Library) Snapshot(ctx context.Context, name string, from, to time.Time, limit int) (Info, Timeline, bool) {
	rec, ok := l.started(name)
	if !ok || !wait(ctx, rec) {
		return Info{}, Timeline{}, false
	}
	in, tl := rec.snapshot(from, to, limit)
	return in, tl, true
}

// Stopping tells every recording that the server is shutting down: every later Feed.Close returns
// StopServerStopped. The server calls it before it stops the streams.
func (l *Library) Stopping() {
	l.mu.Lock()
	l.halting = true
	recs := l.recsLocked()
	l.mu.Unlock()
	for _, rec := range recs {
		rec.stopping()
	}
}

// recording returns name's recording, starting its open when Open only listed it, and its stream's audio language;
// ok false when there is none. The caller waits for rec.ready() under its own context (R-DV22).
func (l *Library) recording(name string) (rec *recording, lang string, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[name]
	if e == nil {
		return nil, "", false
	}
	if rec = l.startLocked(name, e); rec == nil {
		return nil, "", false
	}
	return rec, l.streams[name].AudioLanguage, true
}
