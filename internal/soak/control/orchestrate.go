package control

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync/avdash"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/player"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
)

// Deps are what a run reaches the host and the server through.
type Deps struct {
	// Runner runs the sources, the publishers and the probes: load.Docker,
	// or load.Host in a test.
	Runner load.Runner
	// Docker is the docker client. With "" the containers of an earlier run
	// are not looked for, and neither MediaMTX nor a decode probe runs; the
	// VOD files and the sources are made all the same, on Runner.
	Docker string
	// Exec runs a program of the host and returns its standard output; nil
	// runs it.
	Exec func(ctx context.Context, name string, args ...string) ([]byte, error)
	// HTTP makes the players' requests, and trusts the soak's CA.
	HTTP *http.Client
	// Unit is the server's systemd unit, of the user's manager with UserUnit.
	// With "" the server's PID comes from PID, and no journal is read.
	Unit     string
	UserUnit bool
	PID      func(ctx context.Context) (int, error)
	Proc     string // "" is /proc
	// DiskPath is where the server's disk is measured: Plan.Layout.StateDir.
	DiskPath string
	// Speed divides the cadences, as Options.Speed does; 0 is 1.
	Speed float64
	// Rehearse runs every row of RehearseTimeline once first.
	Rehearse bool
	// Skip are rows that never run.
	Skip []string
	// SampleEvery is the period of the heartbeats, of the players' reports
	// and of the live judge; 0 is soak.SampleEvery. No Speed divides it. A
	// read of a heartbeat takes a third of it at most: whatever hangs, the
	// heartbeat is written within its period, where the host has the CPU for
	// it. The watchdog waits for a minute, however short the period.
	SampleEvery time.Duration
	// OnSetup is called once, when the server has the files that its streams
	// need.
	OnSetup func()
}

// The refusals of a run.
var (
	errOrchVersion = errors.New("soak: run: the server's version is not the one of this run: a new version needs a new run")
	errOrchBounds  = errors.New("soak: run: the bounds are not those that the run's clock-start recorded: a run goes on under its own")
)

// errOrchStopped ends a start whose context ended before its mark was written.
var errOrchStopped = errors.New("soak: run: it was stopped while it started")

const (
	orchAsk        = 3500 * time.Millisecond // the version is asked for this long
	orchAgain      = 5 * time.Second         // before a step that failed is tried again
	orchCheckpoint = time.Hour
	orchGrace      = 30 * time.Second // what the parts of a run have to end in
	orchStray      = 5                // a heartbeat that comes later than a fifth of a period to its place waits for the next
	orchBeats      = 120              // the heartbeats that are kept for LogBytes
	orchWindows    = time.Hour        // how long a planned window is kept after its end

	orchSnapshot = "snapshot"

	orchToolUnit      = "osv2-soak" // the user units that ossoak run runs in
	orchRehearsalUnit = "osv2-soak-rehearsal"

	orchStateDir = "state"

	orchJournalTries = 5 // of a journalctl that fails, orchJournalAgain apart
	orchJournalAgain = time.Second
)

// orchParts are the parts that reach the network or the host by themselves,
// and that a test replaces.
type orchParts struct {
	stderr    io.Writer
	revision  func() string
	dial      func(ctx context.Context, network, addr string) (net.Conn, error) // to the API; nil: the network
	sampler   func(sample.Options) orchSampler
	receiver  func(addr, secret, header string, g *soak.Guard, m *Matcher, rec func(soak.Record)) (io.Closer, error)
	newPlayer func(player.Target) (player.Player, error)
	churn     func(context.Context, player.Target, player.ChurnOptions) soak.Window
	burst     func(ctx context.Context, t player.Target, n int, hold time.Duration) (ok, failed int)
	fetch     func(ctx context.Context, c *http.Client, u string, d time.Duration) (*avdash.Presentation, error)
}

// orchSampler is what a run asks of the sampler.
type orchSampler interface {
	Take(ctx context.Context, start time.Time) soak.Sample
	Snapshot(ctx context.Context) (soak.Snapshot, error)
	Scan(ctx context.Context) []soak.Scan
}

// orchRealParts are the parts of a run outside tests.
func orchRealParts() orchParts {
	return orchParts{
		stderr:   os.Stderr,
		revision: orchRevision,
		sampler:  func(o sample.Options) orchSampler { return sample.New(o) },
		receiver: func(addr, secret, header string, g *soak.Guard, m *Matcher, rec func(soak.Record)) (io.Closer, error) {
			srv, err := Receiver(addr, secret, header, g, m, rec)
			if err != nil {
				return nil, err // and no server, which would be one that is no nil
			}
			return srv, nil
		},
		newPlayer: player.New, churn: player.Churn, burst: player.Burst, fetch: avdash.Fetch,
	}
}

// orchRevision is the commit that this program was built from, in 12 hex
// digits; "" when the build does not say.
func orchRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return s.Value[:min(len(s.Value), 12)]
		}
	}
	return ""
}

// Orchestrate runs the soak of the data directory dir until ctx ends, and
// then returns nil: the heartbeats, the load, the players, the operations of
// the timetable, and the judge that reads the ledger while it grows.
//
// The first call on a directory starts a run, and any other goes on with the
// run that the ledger holds, after a pause. One with newRun writes the start
// mark of another run and returns nil: it never drives one, so that no unit
// that restarts by itself starts a run twice. A call refuses to go on under
// other bounds than the run's clock-start recorded, or against a server of
// another version. A server that does not answer is no refusal: the
// heartbeats begin, and the rest waits for its first answer. A call whose ctx
// ends while it starts writes no mark, which with newRun is an error.
//
// It returns ErrWatchdog when no heartbeat was written for six periods, of
// soak.SampleEvery at least.
func Orchestrate(ctx context.Context, dir string, newRun bool, d Deps) error {
	return orchestrate(ctx, dir, newRun, d, orchRealParts())
}

// orchRun is one run of the tool.
type orchRun struct {
	d       Deps
	parts   orchParts
	dir     string    // absolute
	start   time.Time // of the process: its monotonic reading is what every Mono counts from
	every   time.Duration
	plan    soak.Plan
	secrets soak.Secrets
	guard   *soak.Guard
	tls     *tls.Config       // trusts the soak's CA
	marks   [2][]byte         // the two watermark images
	table   []soak.PlayerSpec // the plan's players
	version string            // of the run

	editor, viewer *Client
	clock          Clock
	ledger         *soak.Ledger
	log            *orchLog
	gate           *Gate
	pace           slotPace
	sampler        orchSampler
	rekey          *Rekey
	watchdog       *Watchdog
	sched          atomic.Pointer[Scheduler]
	supervisor     *load.Supervisor // once loaded is closed
	loaded         chan struct{}
	probes         chan int // the free probe slots
	work           sync.WaitGroup

	mu       sync.Mutex
	beats    []orchBeat
	windows  []soak.Event // the planned windows
	resets   uint64       // the feed's reset frames
	players  map[string]player.Player
	progress map[string]soak.Progress
	minted   map[string]bool      // the rows whose token was minted once
	held     map[string]orchToken // by row of soak.HeldRows
}

// orchBeat is what LogBytes reads of a heartbeat.
type orchBeat struct {
	at   time.Time
	logs int64
	read bool
}

func orchestrate(ctx context.Context, dir string, newRun bool, d Deps, parts orchParts) error {
	o := &orchRun{
		d: d, parts: parts, start: time.Now(), clock: RealClock(), gate: NewGate(), loaded: make(chan struct{}), probes: make(chan int, 2),
		players: map[string]player.Player{}, progress: map[string]soak.Progress{}, minted: map[string]bool{}, held: map[string]orchToken{},
	}
	o.probes <- 0
	o.probes <- 1
	mark, fresh, err := o.open(ctx, dir, newRun)
	if errors.Is(err, errOrchStopped) && !newRun {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = o.ledger.Close() }()
	if newRun {
		return nil
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	o.work.Go(func() { o.heartbeats(ctx) })
	o.work.Go(func() { o.judge(ctx, mark, fresh) })
	o.work.Go(func() { o.load(ctx) })
	o.work.Go(func() {
		if err := o.rows(ctx); err != nil {
			cancel(err)
		}
	})
	go func() {
		if err := o.watchdog.Run(ctx); errors.Is(err, ErrWatchdog) {
			cancel(err)
		}
	}()
	<-ctx.Done()
	why := context.Cause(ctx)

	ended := make(chan struct{})
	go func() {
		o.work.Wait()
		close(ended)
	}()
	grace := orchGrace
	if errors.Is(why, ErrWatchdog) {
		grace = o.every // something hangs: it would not end by itself
	}
	select {
	case <-ended:
	case <-time.After(grace):
	}
	if errors.Is(why, ErrWatchdog) || errors.Is(why, errOrchVersion) {
		return why
	}
	return nil
}

// open reads the data directory, refuses what must be refused, and writes
// the start mark, which it returns. fresh says that the mark starts a run.
func (o *orchRun) open(ctx context.Context, dir string, newRun bool) (mark soak.Mark, fresh bool, err error) {
	fail := func(err error) (soak.Mark, bool, error) { return soak.Mark{}, false, err }
	if err := o.read(dir); err != nil {
		return fail(err)
	}
	last, _, err := soak.LastRunStart(o.dir)
	first := errors.Is(err, fs.ErrNotExist)
	if err != nil && !first {
		return fail(err)
	}
	fresh, o.version = first || newRun, o.plan.Version
	if !fresh {
		o.version = last.Version
		if err := orchSameBounds(o.dir, last); err != nil {
			return fail(err)
		}
	}
	if version, ok := o.askVersion(ctx); ok && version != o.version {
		if !newRun {
			return fail(errOrchVersion)
		}
		o.version = version
	}

	plan, err := os.ReadFile(filepath.Join(o.dir, "plan.json"))
	if err != nil {
		return fail(fmt.Errorf("soak: run: read plan.json: %w", orchPathless(err)))
	}
	sum := sha256.Sum256(plan)
	journal := o.journal(ctx)
	if ctx.Err() != nil {
		return fail(errOrchStopped) // what a stop cut short says nothing of the journal, and a mark is for good
	}
	mark = soak.Mark{
		At: time.Now().Round(0).UTC(), Kind: "resume", Version: o.version, Tool: o.parts.revision(), Archive: o.plan.ArchiveSHA256,
		Journal: journal, PlanHash: hex.EncodeToString(sum[:])[:16], SourceHeight: o.plan.SourceHeight,
	}
	if fresh {
		mark.Kind = "run-start"
	} else {
		o.gate.Pause(0)
	}
	if err := soak.AppendMark(o.dir, o.guard, mark); err != nil {
		return fail(err)
	}
	if o.ledger, err = soak.OpenLedger(o.dir, o.guard, nil); err != nil {
		return fail(err)
	}
	return mark, fresh, nil
}

// read reads the plan, the secrets and the files of the data directory, and
// makes the parts that need nothing else.
func (o *orchRun) read(dir string) (err error) {
	if o.dir, err = filepath.Abs(dir); err != nil {
		return errors.New("soak: run: the working directory cannot be read")
	}
	if o.plan, err = soak.LoadPlan(o.dir); err != nil {
		return err
	}
	if o.secrets, err = soak.LoadSecrets(o.dir); err != nil {
		return err
	}
	o.table = soak.Players(o.plan)
	file := func(name string) ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(o.dir, name))
		if err != nil {
			return nil, fmt.Errorf("soak: run: read %s: %w", name, orchPathless(err))
		}
		return b, nil
	}
	ca, err := file("tls/ca.pem")
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return errors.New("soak: run: tls/ca.pem holds no certificate")
	}
	o.tls = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	for i, name := range []string{"assets/mark-a.png", "assets/mark-b.png"} {
		if o.marks[i], err = file(name); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Join(o.dir, orchStateDir), 0o700); err != nil {
		return fmt.Errorf("soak: run: make the state directory: %w", orchPathless(err))
	}

	if o.d.Exec == nil {
		o.d.Exec = orchExec
	}
	if o.d.Speed <= 0 {
		o.d.Speed = 1
	}
	if o.d.Docker == "" {
		o.d.Skip = append(slices.Clone(o.d.Skip), slotProbe)
	}
	if o.every = o.d.SampleEvery; o.every <= 0 {
		o.every = soak.SampleEvery
	}
	o.guard = soak.NewGuard(o.plan.GuardPaths(), o.secrets.List()...)
	o.log = &orchLog{w: o.parts.stderr, guard: o.guard, record: o.record, said: map[string]time.Time{}}
	o.pace = newSlotPace(o.clock, o.gate, o.d.Speed, o.record)
	o.rekey = NewRekey(o.record)
	// Parts of a heartbeat have no time limit: the walk over the host's
	// processes, the reading of this one, the guard's search of the record.
	// Where the tool gets little of the CPU they take seconds, which is no
	// hang. So a period that is shorter than the soak's shortens no wait.
	o.watchdog = NewWatchdog(o.clock, max(o.every, soak.SampleEvery))
	base := "http://" + net.JoinHostPort(o.plan.APIHost, strconv.Itoa(o.plan.Ports.API))
	o.editor, o.viewer = NewClient(base, o.secrets.Editor), NewClient(base, o.secrets.Viewer)
	so := sample.Options{
		API: base, User: o.secrets.Viewer, Editor: o.secrets.Editor, Proc: o.d.Proc, DiskPath: o.d.DiskPath,
		Unit: o.d.Unit, UserUnit: o.d.UserUnit, PID: o.d.PID, Exec: o.d.Exec, NVENC: o.plan.NVENC,
		StateDir: filepath.Join(o.dir, orchStateDir), Since: o.firstStart(), Guard: o.guard,
		Timeout: o.every * 7 / 20, // of the two stages of a Take: 3.5 s each at 10 s
	}
	if o.d.Unit != "" {
		so.ToolUnit = orchToolUnit
		if o.d.Rehearse {
			so.ToolUnit = orchRehearsalUnit
		}
	}
	if dial := o.parts.dial; dial != nil {
		for _, c := range []*Client{o.editor, o.viewer} {
			c.HTTP.Transport = &http.Transport{DialContext: dial, DisableKeepAlives: true}
		}
		so.HTTP = &http.Client{Transport: &http.Transport{DialContext: dial, MaxIdleConnsPerHost: 8}}
	}
	o.sampler = o.parts.sampler(so)
	return nil
}

// orchExec runs a program of the host. What holds its output open after it
// was ended is not waited for: a heartbeat waits for the programs that it runs.
func orchExec(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	return cmd.Output()
}

// orchSameBounds refuses a run whose clock-start recorded other bounds than
// this tool has.
func orchSameBounds(dir string, start soak.Mark) error {
	marks, err := orchMarks(dir)
	if err != nil {
		return fmt.Errorf("soak: run: read the index of marks: %w", orchPathless(err))
	}
	in := false // the marks of this run come after its start
	for _, m := range marks {
		switch m.Kind { //nolint:exhaustive // the other marks say nothing of the bounds
		case "run-start":
			in = m.At.Equal(start.At)
		case "clock-start":
			if in && m.BoundsHash != soak.BoundsHash() {
				return errOrchBounds
			}
		}
	}
	return nil
}

// firstStart is when the data directory's first run started; without one,
// this process starts it. An index that cannot be read ends the start later.
func (o *orchRun) firstStart() time.Time {
	marks, _ := orchMarks(o.dir)
	for _, m := range marks {
		if m.Kind == "run-start" {
			return m.At
		}
	}
	return o.start
}

// orchMarks are the marks of the index, without a line that a crash cut.
func orchMarks(dir string) ([]soak.Mark, error) {
	b, err := os.ReadFile(filepath.Join(dir, "ledger", "marks.jsonl"))
	if err != nil {
		return nil, err
	}
	var out []soak.Mark
	for line := range strings.Lines(string(b)) {
		var x struct {
			Mark soak.Mark `json:"mark"`
		}
		if json.Unmarshal([]byte(line), &x) == nil {
			out = append(out, x.Mark)
		}
	}
	return out, nil
}

// askVersion asks the server for its version; false when it did not say.
func (o *orchRun) askVersion(ctx context.Context) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, orchAsk)
	defer cancel()
	status, body, err := o.viewer.Get(ctx, "/api/v1/version")
	var v struct {
		Version string `json:"version"`
	}
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &v) != nil || v.Version == "" {
		return "", false
	}
	return v.Version, true
}

// journal reports whether an entry that the unit's processes wrote can be
// read. A journalctl that fails is run again a few times: one start mark
// without the journal is enough for the run never to pass.
func (o *orchRun) journal(ctx context.Context) bool {
	if o.d.Unit == "" {
		return false
	}
	args := []string{"-u", o.d.Unit, "_TRANSPORT=stdout", "-n", "1", "-o", "json", "-q"}
	if o.d.UserUnit {
		args = append([]string{"--user"}, args...)
	}
	for try := 1; ; try++ {
		out, err := o.d.Exec(ctx, "journalctl", args...)
		if err == nil {
			return len(strings.TrimSpace(string(out))) > 0
		}
		if try == orchJournalTries || o.clock.Sleep(ctx, orchJournalAgain) != nil {
			return false
		}
	}
}

// record stamps a record with this process's time and writes it, and tells
// the parts of the run that live by records. It is called from many
// goroutines. A record that the guard refused is written as a guard record.
func (o *orchRun) record(r soak.Record) { _ = o.write(r) }

func (o *orchRun) write(r soak.Record) error {
	mono := int64(time.Since(o.start))
	switch {
	case r.Progress != nil:
		r.Progress.Mono, r.Progress.At = mono, orchWall(r.Progress.At)
	case r.Event != nil:
		r.Event.Mono, r.Event.At = mono, orchWall(r.Event.At)
	case r.Window != nil:
		r.Window.Mono, r.Window.At = mono, orchWall(r.Window.At)
	case r.Scan != nil:
		r.Scan.At = orchWall(r.Scan.At)
	case r.Console != nil:
		r.Console.At = orchWall(r.Console.At)
	}
	err := o.ledger.Write(r)
	if err != nil && !errors.Is(err, soak.ErrGuard) {
		o.log.print(err.Error())
	}
	if ev := r.Event; ev != nil {
		o.mu.Lock()
		if ev.Kind == "planned" {
			o.windows = append(slices.DeleteFunc(o.windows, func(w soak.Event) bool {
				return ev.At.Sub(w.At.Add(w.Window)) > orchWindows
			}), *ev)
		}
		if ev.Kind == "feed" && ev.Got == feedReset {
			o.resets++
		}
		o.mu.Unlock()
	}
	o.rekey.Feed(r)
	return err
}

// orchWall is a time as a record holds it.
func orchWall(at time.Time) time.Time { return at.Round(0).UTC() }

// planned reports whether a planned window of a stream was open at any time
// from from to to.
func (o *orchRun) planned(stream string, from, to time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.ContainsFunc(o.windows, func(w soak.Event) bool {
		return slices.Contains(w.Streams, stream) && !w.At.After(to) && !w.At.Add(w.Window).Before(from)
	})
}

// feedResets is how many reset frames the feed has sent.
func (o *orchRun) feedResets() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.resets
}

// logBytes is Options.LogBytes.
func (o *orchRun) logBytes(from, to time.Time) (sum int64, ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0
	for _, b := range o.beats {
		if b.at.Before(from) || !b.at.Before(to) {
			continue
		}
		if !b.read {
			return 0, false
		}
		n++
		sum += b.logs
	}
	return sum, n >= 4
}

// heartbeats writes a heartbeat at each multiple of the period of the wall
// clock, whatever the server does.
func (o *orchRun) heartbeats(ctx context.Context) {
	var prev *soak.Sample
	for {
		if o.toBeat(ctx) != nil {
			return
		}
		s := o.sampler.Take(ctx, o.start)
		if ctx.Err() != nil {
			return // its reads were cut short
		}
		if prev != nil {
			if _, paused := soak.PauseBetween(*prev, s); paused {
				o.gate.Pause(s.Mono)
			}
		}
		prev = &s
		o.mu.Lock()
		o.beats = append(o.beats, orchBeat{at: s.At, logs: s.LogBytes, read: s.JournalErr == ""})
		o.beats = o.beats[max(0, len(o.beats)-orchBeats):]
		o.mu.Unlock()
		if err := o.write(soak.Record{Kind: "sample", Sample: &s}); err == nil || errors.Is(err, soak.ErrGuard) {
			o.watchdog.Beat()
		}
	}
}

// toBeat waits for the next multiple of the period. A sleep stands still
// while the host is suspended, so one that ends late for its place takes the
// next, once: a loaded host may always be late.
func (o *orchRun) toBeat(ctx context.Context) error {
	next := func() time.Time { return time.Now().Round(0).Truncate(o.every).Add(o.every) }
	at, moved := next(), false
	for {
		switch d := at.Sub(time.Now().Round(0)); {
		case d > o.every: // the wall clock went back
			at = next()
		case d > 0:
			if err := o.clock.Sleep(ctx, d); err != nil {
				return err
			}
		case -d > o.every/orchStray && !moved:
			at, moved = next(), true
		default:
			return ctx.Err()
		}
	}
}

// until runs a step until it succeeds, and reports whether it did before the
// run ended. Each failure is a line of the log.
func (o *orchRun) until(ctx context.Context, step string, do func() error) bool {
	for {
		err := do()
		if ctx.Err() != nil {
			return false
		}
		if err == nil {
			return true
		}
		o.log.print("soak: run: " + step + ": " + orchPathless(err).Error())
		if o.clock.Sleep(ctx, orchAgain) != nil {
			return false
		}
	}
}

// rows waits for the server's first answer, prepares it, and runs everything
// that is neither a heartbeat nor a source, until ctx ends. Its error is the
// refusal of a server of another version.
func (o *orchRun) rows(ctx context.Context) error {
	version, ok := o.askVersion(ctx)
	for ; !ok && ctx.Err() == nil; version, ok = o.askVersion(ctx) {
		_ = o.clock.Sleep(ctx, slotPoll) // the loop sees the end of the run
	}
	if ok && version != o.version {
		return errOrchVersion
	}
	for _, c := range []*Client{o.editor, o.viewer} {
		if !o.until(ctx, "ask the server", func() error { return c.Warm(ctx) }) {
			return nil
		}
	}
	select {
	case <-o.loaded: // Setup uploads the VOD files
	case <-ctx.Done():
		return nil
	}
	if !o.until(ctx, "prepare the server", func() error {
		o.pace.event(ctx, soak.Event{Kind: "setup"})
		err := Setup(ctx, o.editor, o.dir)
		o.pace.event(ctx, soak.Event{Kind: "setup", Expect: "ok", Got: schedDone(err)})
		return err
	}) {
		return nil
	}
	if o.d.OnSetup != nil {
		o.d.OnSetup()
	}

	m := NewMatcher(o.clock, o.record)
	o.work.Go(func() { _ = m.Run(ctx) })
	o.work.Go(func() { o.receive(ctx, m) })
	o.work.Go(func() { _ = Events(ctx, o.viewer, o.guard, m, o.record) })
	o.work.Go(func() { _ = TailConsole(ctx, filepath.Join(o.dir, "console", "console-tab.jsonl"), o.record) })
	o.play(ctx)
	sched := NewScheduler(o.options())
	o.sched.Store(sched)
	o.work.Go(func() {
		// It returns at once when the state of the toggles cannot be read,
		// and before any row began.
		o.until(ctx, "read the server's state", func() error { return sched.Run(ctx) })
	})
	begin, at := time.Now(), map[string]time.Duration{}
	if o.d.Rehearse {
		for _, slot := range RehearseTimeline(o.plan, o.d.Speed, o.d.Skip) {
			at[slot.Row] = slot.At
		}
	}
	o.work.Go(func() { o.captures(ctx, sched, begin, at) })
	o.work.Go(func() { o.checks(ctx, sched, m, begin, at) })
	o.work.Go(func() { o.snapshots(ctx, begin, at) })
	return nil
}

// receive runs the receiver of the webhook until ctx ends.
func (o *orchRun) receive(ctx context.Context, m *Matcher) {
	var srv io.Closer
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(o.plan.Ports.Hooks))
	if o.until(ctx, "receive the webhooks", func() (err error) {
		srv, err = o.parts.receiver(addr, o.secrets.HookSecret, o.secrets.HookHeader, o.guard, m, o.record)
		return err
	}) {
		<-ctx.Done()
	}
	if srv != nil {
		_ = srv.Close()
	}
}

// options are the scheduler's.
func (o *orchRun) options() Options {
	so := Options{
		Plan: o.plan, Editor: o.editor, Viewer: o.viewer,
		Sources: orchSources{o}, Players: orchPlayers{o},
		Streams: soak.StreamDocs(o.plan, o.secrets), Templates: soak.Templates(o.plan), Policies: soak.Policies(o.plan, o.secrets),
		ShortKbps: o.shortKbps(), Marks: o.marks,
		PlayAs: o.playAs, Fill: o.fill, PlayRTSPS: o.playRTSPS, PlayTS: o.playTS,
		Record: o.record, Guard: o.guard, Speed: o.d.Speed, Rehearse: o.d.Rehearse, Skip: o.d.Skip, Clock: o.clock,
		Recovering: o.gate.Closed,
	}
	if o.d.Unit != "" {
		so.LogBytes = o.logBytes
	}
	if o.plan.ReleaseDir != "" {
		so.SignCLI = o.signCLI
	}
	return so
}

// captures runs the capture windows and the decode probes: in a rehearsal
// each row once at its slot, then at their cadences.
func (o *orchRun) captures(ctx context.Context, sched *Scheduler, begin time.Time, at map[string]time.Duration) {
	slots := NewSlots(SlotOptions{
		Plan: o.plan, Clock: o.clock, Gate: o.gate, Speed: o.d.Speed, Skip: o.d.Skip, Record: o.record,
		Capture: o.capture, Probe: o.probe, Planned: o.planned, Ready: o.ready, AudioLanguage: sched.AudioLanguage, Progress: o.last,
	})
	var pass sync.WaitGroup
	pass.Go(func() {
		for _, row := range []string{slotChurn, slotLong} {
			if after, ok := at[row]; ok && o.pace.sleepUntil(ctx, begin.Add(after)) == nil {
				slots.Once(ctx, row)
			}
		}
	})
	if after, ok := at[slotProbe]; ok {
		pass.Go(func() { o.probeAll(ctx, begin.Add(after)) })
	}
	pass.Wait()
	_ = slots.Run(ctx)
}

// probeAll probes every output once, pair after pair: the rehearsal's pass,
// which calibrates the bounds of the probes.
func (o *orchRun) probeAll(ctx context.Context, from time.Time) {
	rows := soak.ProbeRows(o.plan)
	for i := 0; i < len(rows); i += 2 {
		due := from.Add(slotScaled(time.Duration(i/2)*schedRehearsal, o.d.Speed))
		if now := time.Now(); now.After(due) {
			due = now // the pair before took longer
		}
		at, held, ok := o.pace.await(ctx, due)
		if !ok {
			return
		}
		if held {
			o.pace.hold(ctx, slotProbe, due, at)
		}
		var both sync.WaitGroup
		for _, row := range rows[i:min(i+2, len(rows))] {
			both.Go(func() { o.probe(ctx, row, at) })
		}
		both.Wait()
	}
}

// checks runs the hourly checks. In a rehearsal they all run once first, at
// the slot of docs, which runs twice there: the first read of /docs/ in a
// server process builds the site, and is not judged.
func (o *orchRun) checks(ctx context.Context, sched *Scheduler, m *Matcher, begin time.Time, at map[string]time.Duration) {
	const docs = "docs"
	c := NewChecks(CheckOptions{
		Plan: o.plan, Viewer: o.viewer, Clock: o.clock, Gate: o.gate, Speed: o.d.Speed, Skip: o.d.Skip, Record: o.record,
		DeniedAgent: sched.DeniedAgent, PolicyToken: func(stream string) string { return o.sign(stream, orchTokenLife).value },
		Scan: o.sampler.Scan, Dir: o.dir, Guard: o.guard, FileFed: m.FileFed, FeedResets: o.feedResets,
	})
	if after, ok := at[docs]; ok {
		var rows []string
		for _, r := range checkRows {
			rows = append(rows, r.row)
			if r.row == docs {
				rows = append(rows, docs)
			}
		}
		if o.pace.sleepUntil(ctx, begin.Add(after)) != nil {
			return
		}
		c.Once(ctx, rows...)
	}
	_ = c.Run(ctx)
}

// snapshots keeps the whole of /metrics now and then. It never waits for
// the gate.
func (o *orchRun) snapshots(ctx context.Context, begin time.Time, at map[string]time.Duration) {
	if slices.Contains(o.d.Skip, orchSnapshot) {
		return
	}
	take := func(at time.Time) bool {
		if o.pace.sleepUntil(ctx, at) != nil {
			return false
		}
		// One that fails is missing, and the heartbeat says why.
		if s, err := o.sampler.Snapshot(ctx); err == nil && ctx.Err() == nil {
			o.record(soak.Record{Kind: "snapshot", Snapshot: &s})
		}
		return true
	}
	if after, ok := at[orchSnapshot]; ok && !take(begin.Add(after)) {
		return
	}
	for c := slotCadenceOf(orchSnapshot, o.d.Speed); take(c.next(time.Now())); {
	}
}

// orchPathless is the cause of a file error, without the path that it names.
func orchPathless(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err
	}
	var ee *exec.Error
	if errors.As(err, &ee) {
		return ee.Err
	}
	return err
}

// orchReplace replaces a file of the data directory whole, with mode 0600.
func orchReplace(name string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".tmp-*") // mode 0600
	if err != nil {
		return orchPathless(err)
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), name)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return orchPathless(err)
}
