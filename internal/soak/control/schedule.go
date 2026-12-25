package control

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// Sources is what the scheduler asks of the load's supervisor. Each call
// returns when its perturbation is over.
type Sources interface {
	// Pause stops a source, waits d and starts it again.
	Pause(name string, d time.Duration) error
	// Toggle stops and starts a source every `every` for total, and ends
	// with it started.
	Toggle(name string, every, total time.Duration) error
	// RunFor runs the publisher n, of 0 to 3, for d.
	RunFor(n int, d time.Duration) error
}

// Players is what the scheduler asks of the long-lived players.
type Players interface {
	// DropAll closes the connection of every long-lived player but those of
	// soak.HeldRows, whose sessions nothing of the soak ends.
	DropAll()
	// Burst opens perProtocol short sessions of each protocol, each read
	// for hold.
	Burst(ctx context.Context, perProtocol int, hold time.Duration) (ok, failed int)
	// Hold plays the stream of a player row over HLS with this token, for
	// d. A session that the server refuses is an error.
	Hold(ctx context.Context, row, token string, d time.Duration) error
	// WrapIn is the smallest time, in seconds, to the next wrap of the
	// stream's players that see one; -1 when none is known.
	WrapIn(stream string) float64
}

// Options are what a Scheduler runs with.
type Options struct {
	Plan           soak.Plan
	Editor, Viewer *Client
	Sources        Sources
	Players        Players
	// The documents of the soak's config, with their secrets.
	Streams   []spec.Stream
	Templates []spec.Template
	Policies  []spec.Policy
	// ShortKbps is the bitrate of short.mp4.
	ShortKbps int
	// Marks are the two images that asset-refresh alternates.
	Marks [2][]byte
	// PlayAs is one request for a stream's HLS playlist with that
	// User-Agent, and returns the status of its answer.
	PlayAs func(ctx context.Context, stream, agent string) (status int, err error)
	// The next five are the means of player-limit, listener-move, log-level
	// and cli-token. A row whose function is nil is skipped, and its record
	// says so; without LogBytes only the two checks that read it are.
	//
	// Fill opens n SRT sessions of s-vod for the row player-limit, as
	// player.Burst does: their starts are spread over 15 s, and each stays
	// for hold. A session that the server refuses is a failed one.
	Fill func(ctx context.Context, row string, n int, hold time.Duration) (ok, failed int)
	// PlayRTSPS plays a stream over RTSPS at that port of the media host for
	// a moment. It returns "" when media came, else the category of the
	// failure, as player.Category gives it: "refused" is a closed port.
	PlayRTSPS func(ctx context.Context, stream string, port int) (failed string)
	// LogBytes is the sum of Sample.LogBytes of the heartbeats in a span;
	// false when one of them could not read the journal, or when fewer than
	// four fell in it.
	LogBytes func(from, to time.Time) (sum int64, ok bool)
	// SignCLI has the release's openstreamer sign-token sign a play token of
	// a stream with the policy soak-token.
	SignCLI func(ctx context.Context, stream string, ttl time.Duration) (token string, err error)
	// PlayTS plays a stream over HTTP-TS with that token for a moment, and
	// returns what PlayRTSPS does.
	PlayTS func(ctx context.Context, stream, token string) (failed string)
	// Record takes each record. It is called from several goroutines.
	Record func(soak.Record)
	// Guard is told of every token that the scheduler mints, signs or signs
	// in with, and of every password hash that it makes.
	Guard *soak.Guard
	// Speed divides every cadence, every offset and the length of every
	// perturbation: the failover's pause, the flap's period and length, the
	// storm's hold and a publisher's run. It never divides a bound, the
	// recovery allowance of a planned window, the manual switch's time, the
	// wait for stream-churn's file or a time of the operations in cases.go.
	// 0 is 1.
	Speed float64
	// Rehearse runs every row of RehearseTimeline once first.
	Rehearse bool
	// Skip are rows that never run.
	Skip []string
	// Clock is the time the schedule runs by; nil is RealClock.
	Clock Clock
	// Recovering reports whether a recovery window is open: no operation
	// starts while it is. nil: never.
	Recovering func() bool
}

// What the schedule is made of. The times that a speed divides are the
// perturbations' own; the others are the server's, or allowances.
const (
	schedGrid       = time.Minute      // an operation starts on a second :30,
	schedGridOffset = 30 * time.Second // which is 10 s after a quiet beat
	schedPoll       = time.Second      // a status is read, and a hold asked about, this often
	schedLate       = 10 * time.Second // a wake this long after its slot is no start on it: the host slept
	schedNap        = time.Minute      // no wait sleeps longer at once: the host's sleep stops a timer
	schedNearWrap   = 180.0            // seconds around a wrap in which no row touches its stream

	schedConfigured = "configured" // the lock of the config's text
)

// schedWrapPeriod is the seconds between two wraps of 33-bit time.
const schedWrapPeriod = float64(1<<33) / 90000

// schedRow is one row that the scheduler runs.
type schedRow struct {
	soak.Row
	every, offset time.Duration // the timetable's, divided by the speed
	run           func(*Scheduler, *schedOp)
}

// schedRuns are the operations, by row: every schedule row but those that
// the run itself starts (conform-wrap and srt-rekey, which have no cadence,
// among them), and planned-restart, a mark made by hand.
var schedRuns = map[string]func(*Scheduler, *schedOp){
	"failover":         (*Scheduler).failover,
	"flap":             (*Scheduler).flap,
	"storm":            (*Scheduler).storm,
	"edit-outputs":     (*Scheduler).editOutputs,
	"edit-live":        (*Scheduler).editLive,
	"edit-timeout":     (*Scheduler).editTimeout,
	"edit-rebuild":     (*Scheduler).editRebuild,
	"template-rebuild": (*Scheduler).templateRebuild,
	"config-put":       (*Scheduler).configPut,
	"reload":           (*Scheduler).reload,
	"asset-refresh":    (*Scheduler).assetRefresh,
	"stream-churn":     (*Scheduler).streamChurn,
	"runtime-churn":    (*Scheduler).runtimeChurn,
	"session-kick":     (*Scheduler).sessionKick,
	"edit-meta":        (*Scheduler).editMeta,
	"restart-stream":   (*Scheduler).restartStream,
	"sign-in":          (*Scheduler).signIn,
	"sign-in-revoke":   (*Scheduler).signInRevoke,
	"player-limit":     (*Scheduler).playerLimit,
	"listener-move":    (*Scheduler).listenerMove,
	"log-level":        (*Scheduler).logLevel,
	"cli-token":        (*Scheduler).cliToken,
}

// Scheduler runs the operations of the timetable against the server: the
// edits, the reloads, the churn of streams, sessions and assets, the
// failover, the flap and the storm. Each row has a goroutine of its own.
// Two rows that touch one stream never run at once, and nothing else
// writes the config between a read of its text and the write that follows.
type Scheduler struct {
	o     Options
	clock Clock
	speed float64
	rows  []schedRow
	crew  schedCrew
	locks map[string]*schedLock // by stream, and schedConfigured

	mu       sync.Mutex
	state    schedState
	inFlight int
	kicks    int
}

// NewScheduler returns a scheduler of the plan's active rows that are not
// skipped. Its toggles stand as the documents of o have them until
// LoadState reads the server's.
func NewScheduler(o Options) *Scheduler {
	s := &Scheduler{o: o, clock: o.Clock, speed: o.Speed, locks: map[string]*schedLock{schedConfigured: {}}}
	if s.clock == nil {
		s.clock = RealClock()
	}
	if s.speed <= 0 {
		s.speed = 1
	}
	for _, name := range o.Plan.Streams {
		s.locks[name] = &schedLock{}
	}
	for _, c := range soak.Timetable() {
		run, mine := schedRuns[c.Row]
		row, known := soak.RowByID(c.Row)
		if !mine || !known || !o.Plan.Active(row) || slices.Contains(o.Skip, c.Row) {
			continue
		}
		s.rows = append(s.rows, schedRow{Row: row, every: s.scaled(c.Every), offset: s.scaled(c.Offset), run: run})
	}
	s.state = s.written()
	return s
}

// Run reads the toggles' state from the server, releases a pin that a run
// before this one left on s-fo, and puts back the listener and the log level
// that it left changed. Then it runs every row at its cadence until ctx
// ends, and returns ctx's error. It returns at once, with the error, when
// the state cannot be read. A call of the sources that is under way when ctx
// ends is not waited for: the sources take no context, and end such a call
// themselves.
func (s *Scheduler) Run(ctx context.Context) error {
	s.crew.enter()
	defer s.crew.leave()
	if err := s.LoadState(ctx); err != nil {
		return fmt.Errorf("control: run the schedule: %w", err)
	}
	s.letGoLeft(ctx)
	s.putBackLeft(ctx)
	begin := s.clock.Now()
	first := map[string]time.Duration{}
	if s.o.Rehearse {
		for _, slot := range RehearseTimeline(s.o.Plan, s.speed, s.o.Skip) {
			first[slot.Row] = slot.At
		}
	}
	tasks := make([]*schedTask, 0, len(s.rows))
	for _, r := range s.rows {
		tasks = append(tasks, s.crew.spawn(func() {
			if at, ok := first[r.ID]; ok {
				if s.sleepUntil(ctx, begin.Add(at)) != nil {
					return
				}
				s.operate(ctx, r)
			}
			var last time.Time
			for {
				slot := s.slot(r, last)
				if s.sleepUntil(ctx, slot) != nil {
					return
				}
				last = slot
				// The host slept through the slot, and woke anywhere in a
				// minute: the row starts on the grid, as after a hold, and its
				// next slot is its own again.
				if s.clock.Now().Sub(slot) >= s.scaled(schedLate) && s.toGrid(ctx) != nil {
					return
				}
				s.operate(ctx, r)
			}
		}))
	}
	// Every wait of a row ends with ctx, so they all end soon after it.
	for _, t := range tasks {
		t.wait(context.WithoutCancel(ctx))
	}
	return ctx.Err()
}

// slot is the first slot of a row after now, and after last, the slot that
// it took before: a wall clock that went back gives no slot twice.
func (s *Scheduler) slot(r schedRow, last time.Time) time.Time {
	from := s.clock.Now()
	if from.Before(last) {
		from = last
	}
	return schedNext(from, r.every, r.offset)
}

// onGrid is the first second :30 at or after now.
func (s *Scheduler) onGrid(now time.Time) time.Time {
	return schedNext(now.Add(-1), s.scaled(schedGrid), s.scaled(schedGridOffset))
}

// toGrid waits for the next second :30, and for another one when the host
// slept through it. No speed divides how late is late here: a loaded host
// would never be in time.
func (s *Scheduler) toGrid(ctx context.Context) error {
	for {
		at := s.onGrid(s.clock.Now())
		if err := s.sleepUntil(ctx, at); err != nil {
			return err
		}
		if s.clock.Now().Sub(at) < schedLate {
			return nil
		}
	}
}

// InFlight is how many operations run now, their planned windows included.
func (s *Scheduler) InFlight() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inFlight
}

// schedOp is one operation of a row while it runs.
type schedOp struct {
	ctx context.Context
	row schedRow
	// window is when the operation's planned window closes; zero for none.
	// The row keeps its streams until then.
	window time.Time
	// end is the end event's Expect, Got and Value, of a row that has them.
	end soak.Event
}

// operate runs one operation of a row, which is due now: it waits out a
// hold, then brackets the operation with its two op events, keeps the
// row's streams from the first to the close of its planned window, and
// returns after that.
func (s *Scheduler) operate(ctx context.Context, r schedRow) {
	if !s.hold(ctx, r, s.clock.Now()) {
		return
	}
	s.flight(1)
	defer s.flight(-1)
	op := &schedOp{ctx: ctx, row: r}
	begin := soak.Event{Row: r.ID, Kind: "op"}
	if r.Toggle {
		begin.Expect = s.word(r.ID)
	}
	s.event(op, begin)

	names := s.streamsOf(r)
	free := func() {
		for _, name := range slices.Backward(names) {
			s.crew.unlock(s.locks[name])
		}
	}
	for {
		for _, name := range names {
			s.crew.lock(s.locks[name])
		}
		if ctx.Err() != nil || s.held(r) == "" {
			break
		}
		// A recovery window opened, or a wrap came near, while it waited for
		// its streams: it waits that out too, and leaves them to others.
		free()
		if !s.hold(ctx, r, s.clock.Now()) {
			return
		}
	}
	defer free()
	if ctx.Err() != nil {
		return // the run ended while it waited for its streams: it perturbs nothing
	}
	r.run(s, op)
	op.end.Row, op.end.Kind = r.ID, "op"
	if r.Toggle {
		op.end.Got = s.word(r.ID)
	}
	s.event(op, op.end)
	if !op.window.IsZero() {
		_ = s.sleepUntil(ctx, op.window) // an end of the run ends the wait too
	}
}

// streamsOf are the streams whose locks an operation of r takes, sorted:
// the row's, and every stream of the plan for storm.
func (s *Scheduler) streamsOf(r schedRow) []string {
	names := slices.Clone(r.Streams)
	if r.ID == "storm" {
		names = slices.Clone(s.o.Plan.Streams)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	return slices.DeleteFunc(names, func(name string) bool { return s.locks[name] == nil })
}

// hold waits while a recovery window is open, or while a wrap is near on a
// stream of r, asking once a second. An operation that waited starts on the
// next second :30, and records how long it stood since it was due. It
// returns false when the run ended meanwhile.
func (s *Scheduler) hold(ctx context.Context, r schedRow, due time.Time) bool {
	why := ""
	for reason := s.held(r); reason != ""; reason = s.held(r) {
		for ; reason != ""; reason = s.held(r) {
			why = reason
			if s.clock.Sleep(ctx, schedPoll) != nil {
				return false
			}
		}
		// On the grid, and asked once more there.
		if s.toGrid(ctx) != nil {
			return false
		}
	}
	if why != "" {
		s.record(soak.Event{Row: r.ID, Kind: "hold", Got: why, Value: s.clock.Now().Sub(due).Seconds()})
	}
	return ctx.Err() == nil
}

// held says why an operation of r must not start now: "recovery", "wrap",
// or "" when nothing holds it.
func (s *Scheduler) held(r schedRow) string {
	if s.o.Recovering != nil && s.o.Recovering() {
		return "recovery"
	}
	if s.o.Players == nil {
		return ""
	}
	for _, name := range s.streamsOf(r) {
		// A wrap that comes within the span, or that passed less than it ago.
		if in := s.o.Players.WrapIn(name); in >= 0 && (in < schedNearWrap || in > schedWrapPeriod-schedNearWrap) {
			return "wrap"
		}
	}
	return ""
}

// scaled is a time of the schedule at the scheduler's speed.
func (s *Scheduler) scaled(d time.Duration) time.Duration {
	return time.Duration(float64(d) / s.speed)
}

// schedNext is the first time after now that is a multiple of every, since
// midnight UTC of 1970-01-01, plus offset.
func schedNext(now time.Time, every, offset time.Duration) time.Time {
	if every <= 0 {
		every = 1
	}
	since := now.UnixNano() - int64(offset)
	n := since / int64(every)
	if since < 0 && since%int64(every) != 0 {
		n--
	}
	return time.Unix(0, (n+1)*int64(every)+int64(offset)).UTC()
}

// sleepUntil waits until the clock shows at, and returns ctx's error when
// ctx ends first or has ended. A sleep is measured on the monotonic clock,
// which stands still while the host is suspended, and at is wall time. So
// it sleeps a minute at most and reads the clock again: after a suspend it
// wakes that much late, not later by the suspend. And one that ends before
// at is slept out: nothing starts ahead of its slot, to find the same slot
// still to come.
func (s *Scheduler) sleepUntil(ctx context.Context, at time.Time) error {
	at = at.Round(0) // wall time alone: two monotonic readings would hide a suspend
	for {
		d := at.Sub(s.clock.Now())
		if d <= 0 {
			return ctx.Err()
		}
		if err := s.clock.Sleep(ctx, min(d, schedNap)); err != nil {
			return err
		}
	}
}

// flight counts an operation in or out.
func (s *Scheduler) flight(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inFlight += n
}

// record writes an event, at the clock's time unless it has its own.
func (s *Scheduler) record(e soak.Event) {
	if e.At.IsZero() {
		e.At = s.clock.Now()
	}
	if s.o.Record != nil {
		s.o.Record(soak.Record{Kind: "event", Event: &e})
	}
}

// event records an event of an operation. Once the run has ended nothing
// more is recorded: what a request answers then is the run's end, not the
// server's.
func (s *Scheduler) event(op *schedOp, e soak.Event) {
	if op.ctx.Err() == nil {
		s.record(e)
	}
}

// edit records what an edit of an operation, or a check of one, answered.
func (s *Scheduler) edit(op *schedOp, streams []string, expect, got string) {
	s.event(op, soak.Event{Row: op.row.ID, Kind: "edit", Streams: streams, Expect: expect, Got: got})
}

// planned records that a planned window of streams opens now, and keeps the
// row's streams until it closes.
func (s *Scheduler) planned(op *schedOp, streams []string, window time.Duration) {
	now := s.clock.Now()
	s.event(op, soak.Event{At: now, Row: op.row.ID, Kind: "planned", Streams: streams, Window: window})
	if end := now.Add(window); end.After(op.window) {
		op.window = end
	}
}

// perturb runs a call of the sources in a goroutine of its own, and records
// its failure. The sources take no context, so an operation waits for the
// call with wait, which the end of the run ends too.
func (s *Scheduler) perturb(op *schedOp, call func() error) *schedTask {
	return s.crew.spawn(func() {
		if op.ctx.Err() == nil && call() != nil {
			s.edit(op, nil, "ok", "error")
		}
	})
}

// config runs the requests of one operation that read or write the config's
// text, with no other such request between them.
func (s *Scheduler) config(requests func()) {
	lock := s.locks[schedConfigured]
	s.crew.lock(lock)
	defer s.crew.unlock(lock)
	requests()
}

// schedBound is the S2 level of a bound in seconds, as a time.
func schedBound(id string) time.Duration {
	b, _ := soak.BoundByID(id)
	return time.Duration(b.S2 * float64(time.Second))
}

// schedApplied are the words that the server answers an edit with.
var schedApplied = []string{"created", "started", "stopped", "unchanged", "updated", "metadata", "outputs", "live", "rebuild", "deleted", "restarted"}

// schedGot is the word of an answer: what the server applied, "other" for a
// word that is none of its own, and the category of err when the request
// failed.
func schedGot(applied string, err error) string {
	switch {
	case err != nil:
		return schedKind(err)
	case slices.Contains(schedApplied, applied):
		return applied
	}
	return "other"
}

// schedDone is schedGot for a request whose answer has no word: "ok".
func schedDone(err error) string {
	if err != nil {
		return schedKind(err)
	}
	return "ok"
}

// schedKind is the category of a failed request.
func schedKind(err error) string {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Kind
	}
	return clientKind(err)
}

// schedCrew counts the goroutines of a scheduler and those of them that
// wait for a lock or for another's end. With the timers of a fake clock it
// says when every one of them waits, which is when a test may move the
// clock. A goroutine that sleeps is counted by the clock, not here.
type schedCrew struct {
	mu     sync.Mutex
	alive  int    // the goroutines
	parked int    // of them, those that wait for a lock or for a task
	moves  uint64 // grows with each change of the two
}

// schedLock is a lock that passes to the one that waited longest.
type schedLock struct {
	held  bool
	queue []chan struct{}
}

// schedTask is a goroutine of the crew that another one may wait for.
type schedTask struct {
	crew    *schedCrew
	done    bool
	waiters int
	ended   chan struct{}
}

func (c *schedCrew) enter() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.alive++
	c.moves++
}

func (c *schedCrew) leave() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.alive--
	c.moves++
}

// spawn runs f in a goroutine of the crew.
func (c *schedCrew) spawn(f func()) *schedTask {
	t := &schedTask{crew: c, ended: make(chan struct{})}
	c.enter()
	go func() {
		defer func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.alive--
			c.parked -= t.waiters
			c.moves++
			t.done = true
			close(t.ended)
		}()
		f()
	}()
	return t
}

// wait waits for the task's end, or for ctx's.
func (t *schedTask) wait(ctx context.Context) {
	c := t.crew
	c.mu.Lock()
	if t.done {
		c.mu.Unlock()
		return
	}
	t.waiters++
	c.parked++
	c.moves++
	c.mu.Unlock()
	select {
	case <-t.ended: // which took this wait out of the count
	case <-ctx.Done():
		c.mu.Lock()
		defer c.mu.Unlock()
		if !t.done {
			t.waiters--
			c.parked--
			c.moves++
		}
	}
}

// lock takes l, after those that asked before.
func (c *schedCrew) lock(l *schedLock) {
	c.mu.Lock()
	if !l.held {
		l.held = true
		c.mu.Unlock()
		return
	}
	mine := make(chan struct{})
	l.queue = append(l.queue, mine)
	c.parked++
	c.moves++
	c.mu.Unlock()
	<-mine
}

// unlock gives l to the first that waits for it, or frees it.
func (c *schedCrew) unlock(l *schedLock) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(l.queue) == 0 {
		l.held = false
		return
	}
	next := l.queue[0]
	l.queue = l.queue[1:]
	c.parked--
	c.moves++
	close(next)
}

// busy is how many goroutines of the crew neither wait for a lock nor for a
// task, and a number that changes whenever that count may have.
func (c *schedCrew) busy() (n int, moves uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.alive - c.parked, c.moves
}
