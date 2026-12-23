package control

import (
	"context"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
)

// Capture is one capture window that the slots ask for.
type Capture struct {
	Row      string        // the player row whose output it reads
	Duration time.Duration // of the capture; the reader may take 5 s more to return
	Policy   soak.ChurnPolicy
	// AudioLanguage is the language to expect, of a row whose policy asks
	// for the one in force; "" for the others.
	AudioLanguage string
}

// SlotOptions are what the capture slots run with. The captures, the probes
// and what other parts of the run know reach them as functions, which are
// called from several goroutines.
type SlotOptions struct {
	Plan  soak.Plan
	Clock Clock // nil: RealClock
	Gate  *Gate // nil: always open
	// Speed divides the cadences, the offsets, and the length of the windows
	// of churn-players and conform-long, down to 10 s; 0 is 1. It divides
	// nothing of conform-wrap, whose wraps come when they come.
	Speed  float64
	Skip   []string // rows that never run
	Record func(soak.Record)

	// Capture reads one output under the conform rules. It returns when ctx
	// ends, and at the latest 5 s after the capture's Duration.
	Capture func(context.Context, Capture) soak.Window
	// Probe runs one decode probe of a row's output, in the slot that began
	// at that time, and records what it finds. Two run at once.
	Probe func(ctx context.Context, row string, at time.Time)
	// Planned reports whether a planned window of the stream, or of every
	// stream, is or was open at any time from from to to, both included.
	Planned func(stream string, from, to time.Time) bool
	// Ready reports whether a row can be played now: false while its token is
	// not minted. nil: always.
	Ready func(row string) bool
	// AudioLanguage is the language in force on a stream. nil: unknown.
	AudioLanguage func(stream string) string
	// Progress is the last report of a row's long-lived player.
	Progress func(row string) (soak.Progress, bool)
	// Pick draws one of n. nil: at random.
	Pick func(n int) int
}

// The rows that the slots run.
const (
	slotChurn = "churn-players"
	slotLong  = "conform-long"
	slotWrap  = "conform-wrap"
	slotProbe = "decode-probe"
)

const (
	// A window of churn-players lasts 10 to 15 s, one of conform-long and of
	// conform-wrap 120 s, of which the reader captures 115 s: with the 5 s
	// that it may take to return it has left its slot when the next begins.
	slotChurnMin, slotChurnMax = 10 * time.Second, 15 * time.Second
	slotLongWindow             = 120 * time.Second
	slotLongCapture            = 115 * time.Second
	// slotFloor is the shortest window that a speed leaves.
	slotFloor = 10 * time.Second

	slotPoll  = time.Second      // a closed gate is asked this often
	slotNap   = 10 * time.Second // no wait is longer, so a sleep of the host moves no start by more
	slotLate  = 2 * time.Second  // a row that comes later than this to its start waits for the next second :25
	slotGrace = time.Second      // a reader may leave slot A this long after the next window's start

	slotProgress  = 10 * time.Second // a player's report is read this often
	slotWrapNear  = 90.0             // seconds to a wrap at which its window starts
	slotWrapRearm = 180.0            // seconds above which the wrap is another one
)

// slotCadence is when a row starts: at the multiples of every, counted from
// midnight UTC of 1970-01-01, plus offset. The scheduler counts its rows the
// same way.
type slotCadence struct{ every, offset time.Duration }

// number is how many starts came before the last one at or before at.
func (c slotCadence) number(at time.Time) int64 {
	since, every := at.UnixNano()-int64(c.offset), int64(c.every)
	n := since / every
	if since%every < 0 {
		n--
	}
	return n
}

// next is the first start after now.
func (c slotCadence) next(now time.Time) time.Time {
	return time.Unix(0, (c.number(now)+1)*int64(c.every)+int64(c.offset)).UTC()
}

// slotLine is one line of slot A: churn-players', or one of the two of
// conform-long.
type slotLine struct {
	slotCadence
	row    string
	index  int           // of conform-long's two lines: 0 or 1
	window time.Duration // the longest that a window of it lasts
}

// slotScaled is a time of the timetable at a speed.
func slotScaled(d time.Duration, speed float64) time.Duration {
	return max(time.Duration(float64(d)/speed), 1)
}

// slotLength is the length of a window at a speed: never under slotFloor.
func slotLength(d time.Duration, speed float64) time.Duration {
	return max(slotScaled(d, speed), min(d, slotFloor))
}

// slotLines are the lines of slot A: churn-players' first, then
// conform-long's.
//
// At speed 1 they are the timetable's. Above it their offsets, divided too,
// would fall inside one another's windows, which the speed divides only down
// to slotFloor. So each line has a cadence of at least six of its windows,
// and starts its index times two windows after the cadence's multiple, with
// a window's length free after each.
func slotLines(speed float64) []slotLine {
	var churn, long []slotLine
	for _, c := range soak.Timetable() {
		switch l := (slotLine{slotCadence: slotCadence{c.Every, c.Offset}, row: c.Row}); c.Row {
		case slotChurn:
			l.window = slotLength(slotChurnMax, speed)
			churn = append(churn, l)
		case slotLong:
			l.window, l.index = slotLength(slotLongWindow, speed), len(long)
			long = append(long, l)
		}
	}
	lines := slices.Concat(churn, long)
	if speed > 1 {
		for i := range lines {
			l := &lines[i]
			l.every = max(slotScaled(l.every, speed), 6*l.window)
			l.offset = time.Duration(i) * 2 * l.window
		}
	}
	return lines
}

// slotCadenceOf is the cadence of a row with one line in the timetable, at a
// speed.
func slotCadenceOf(row string, speed float64) slotCadence {
	for _, c := range soak.Timetable() {
		if c.Row == row {
			return slotCadence{slotScaled(c.Every, speed), slotScaled(c.Offset, speed)}
		}
	}
	return slotCadence{every: time.Hour}
}

// slotTurn is the row of conform-long's slot n, counted from 1970-01-01 four
// an hour, on UTC day d: the wall clock alone gives it, so a restart of the
// tool goes on with the turn. The day keeps it moving, since a day's 96
// slots are four turns of 24 rows.
func slotTurn(rows []string, n, d int64) string {
	if len(rows) == 0 {
		return ""
	}
	return rows[slotMod(n+d, len(rows))]
}

// slotProbeTurn are the rows of decode-probe's slot k, counted from
// 1970-01-01: two of them, or all when there are no two.
func slotProbeTurn(rows []string, k int64) []string {
	if len(rows) < 2 {
		return rows
	}
	return []string{rows[slotMod(2*k, len(rows))], rows[slotMod(2*k+1, len(rows))]}
}

// slotMod is n modulo m, never negative.
func slotMod(n int64, m int) int { return int((n%int64(m) + int64(m)) % int64(m)) }

// slotPace is what the rows that the run starts itself have in common: the
// clock, the gate that they ask, and where they record.
type slotPace struct {
	clock  Clock
	gate   *Gate
	resume slotCadence // the starts of a row that waited: every second :25
	record func(soak.Record)
}

// newSlotPace is the pace at a speed.
func newSlotPace(clock Clock, gate *Gate, speed float64, record func(soak.Record)) slotPace {
	if clock == nil {
		clock = RealClock()
	}
	return slotPace{clock: clock, gate: gate, resume: slotLines(speed)[0].slotCadence, record: record}
}

// sleepUntil waits until the clock shows at, and returns ctx's error when
// ctx ends first or has ended. It looks at the clock again every slotNap: a
// timer stands still while the host sleeps, and the wall clock may step.
func (p slotPace) sleepUntil(ctx context.Context, at time.Time) error {
	for {
		d := at.Sub(p.clock.Now())
		if d <= 0 {
			return ctx.Err()
		}
		if err := p.clock.Sleep(ctx, min(d, slotNap)); err != nil {
			return err
		}
	}
}

// late reports whether a start is too long past to keep.
func (p slotPace) late(at time.Time) bool { return p.clock.Now().Sub(at) > slotLate }

// await waits for a row's start, then for the gate. A row that finds the
// gate closed asks it once a second and starts at the next second :25 after
// it opened. It returns the start, and held when the gate was closed; ok is
// false when ctx ended first.
func (p slotPace) await(ctx context.Context, due time.Time) (at time.Time, held, ok bool) {
	at = due
	for {
		if p.sleepUntil(ctx, at) != nil {
			return at, held, false
		}
		if !p.gate.Closed() && !p.late(at) {
			return at, held, true
		}
		for p.gate.Closed() {
			held = true
			if p.clock.Sleep(ctx, slotPoll) != nil {
				return at, held, false
			}
		}
		at = p.resume.next(p.clock.Now().Add(-1))
	}
}

// event records an event, at the clock's time unless it has its own. Once
// the run has ended nothing more is recorded: what a request answers then is
// the run's end, not the server's.
func (p slotPace) event(ctx context.Context, e soak.Event) {
	if e.At.IsZero() {
		e.At = p.clock.Now()
	}
	p.write(ctx, soak.Record{Kind: "event", Event: &e})
}

// hold records that a row due at due started at at, since the gate was
// closed.
func (p slotPace) hold(ctx context.Context, row string, due, at time.Time) {
	p.event(ctx, soak.Event{At: at, Row: row, Kind: "hold", Got: "recovery", Value: at.Sub(due).Seconds()})
}

// write records r, unless the run has ended.
func (p slotPace) write(ctx context.Context, r soak.Record) {
	if ctx.Err() == nil && p.record != nil {
		p.record(r)
	}
}

// Slots runs the capture windows and the decode probes. A capture holds
// every frame it read, so the windows share two slots. Slot A runs
// churn-players and conform-long, one window at a time. Slot B runs
// conform-wrap, one window for each row whose wrap is due: the rows wrap
// together, and a wrap does not wait.
type Slots struct {
	o SlotOptions
	slotPace
	speed   float64
	lines   []slotLine
	players map[string]soak.PlayerSpec
	rows    []string // of the windows of slot A
	work    sync.WaitGroup

	// Slot A. Only the loop of its lines reads and writes holder and since.
	// Whoever holds the slot owns the queue, and hands it on by closing
	// holder.
	holder chan struct{} // closed when the last window left; nil before the first
	since  time.Time     // when that window started
	queue  []string      // the rows that were passed over, each once, the first to come first
}

// NewSlots returns the slots of a plan.
func NewSlots(o SlotOptions) *Slots {
	speed := o.Speed
	if speed <= 0 {
		speed = 1
	}
	if o.Pick == nil {
		o.Pick = rand.IntN
	}
	s := &Slots{
		o: o, slotPace: newSlotPace(o.Clock, o.Gate, speed, o.Record), speed: speed,
		players: map[string]soak.PlayerSpec{}, rows: soak.ConformRows(o.Plan),
	}
	for _, p := range soak.Players(o.Plan) {
		s.players[p.Row] = p
	}
	// conform-long's lines come first: where both start at one second, it
	// takes the slot.
	lines := slotLines(speed)
	s.lines = slices.DeleteFunc(append(lines[1:], lines[0]), func(l slotLine) bool { return s.skips(l.row) })
	return s
}

// skips reports whether a row never runs.
func (s *Slots) skips(row string) bool { return slices.Contains(s.o.Skip, row) }

// Run runs the slots until ctx ends, waits for the windows and the probes
// that run then, and returns ctx's error.
func (s *Slots) Run(ctx context.Context) error {
	s.work.Go(func() { s.runA(ctx) })
	if !s.skips(slotWrap) {
		s.work.Go(func() { s.runWraps(ctx) })
	}
	if !s.skips(slotProbe) {
		s.work.Go(func() { s.runProbes(ctx) })
	}
	<-ctx.Done()
	s.work.Wait()
	return ctx.Err()
}

// Once runs one window of churn-players or of conform-long now, or once the
// gate has opened, and returns when it is over: the rehearsal's pass over
// the rows. It must not run while Run does.
func (s *Slots) Once(ctx context.Context, row string) {
	i := slices.IndexFunc(s.lines, func(l slotLine) bool { return l.row == row })
	if i < 0 {
		return
	}
	due := s.clock.Now()
	at, held, ok := s.await(ctx, due)
	if !ok {
		return
	}
	if held {
		s.hold(ctx, row, due, at)
	}
	s.start(ctx, s.lines[i], due, at)
	s.work.Wait()
}

// slotDue is the next window of a line of slot A.
type slotDue struct {
	line    slotLine
	due, at time.Time // its slot, and its start, which is later when it waited
	waits   bool      // for the gate
	held    bool      // it found the gate closed
}

// wake is when to look at the window again; poll, when it waits.
func (d slotDue) wake(poll time.Time) time.Time {
	if d.waits {
		return poll
	}
	return d.at
}

// runA runs the lines of slot A. A window of churn-players that cannot start
// is skipped and recorded. One of conform-long waits while the gate is
// closed; for anything else it is skipped and recorded too.
func (s *Slots) runA(ctx context.Context) {
	next := make([]slotDue, len(s.lines))
	for i, l := range s.lines {
		at := l.next(s.clock.Now())
		next[i] = slotDue{line: l, due: at, at: at}
	}
	for len(next) > 0 {
		poll := s.clock.Now().Add(slotPoll)
		wake := slices.MinFunc(next, func(a, b slotDue) int { return a.wake(poll).Compare(b.wake(poll)) }).wake(poll)
		if s.sleepUntil(ctx, wake) != nil {
			return
		}
		for i := range next {
			if s.turn(ctx, &next[i]) {
				l := next[i].line
				at := l.next(s.clock.Now())
				next[i] = slotDue{line: l, due: at, at: at}
			}
		}
	}
}

// turn starts the window d if it is due, and reports whether it is done
// with: started, or skipped.
func (s *Slots) turn(ctx context.Context, d *slotDue) bool {
	closed := s.gate.Closed()
	if d.waits {
		if closed {
			d.held = true
			return false
		}
		d.waits, d.at = false, s.resume.next(s.clock.Now().Add(-1))
	}
	if d.at.After(s.clock.Now()) {
		return false
	}
	switch {
	case !closed && !s.late(d.at):
		if d.held {
			s.hold(ctx, d.line.row, d.due, d.at)
		}
		s.start(ctx, d.line, d.due, d.at)
	case d.line.row == slotChurn:
		s.skipped(ctx, slotChurn, d.at)
	default:
		d.waits, d.held = true, d.held || closed
		return false
	}
	return true
}

// skipped records a window that did not run.
func (s *Slots) skipped(ctx context.Context, row string, at time.Time) {
	s.event(ctx, soak.Event{At: at, Row: row, Kind: "op", Got: "skipped"})
}

// start starts the window of a line that was due at due, at at, if slot A
// is free and a row can be played, and records it as skipped if not.
func (s *Slots) start(ctx context.Context, l slotLine, due, at time.Time) {
	if !s.take(ctx, at) {
		s.skipped(ctx, l.row, at)
		return
	}
	long := l.row == slotLong
	var row string
	length := l.window
	if long {
		n := 2*l.number(due) + int64(l.index)
		row = s.pickLong(slotTurn(s.rows, n, slotDay(due)), at, l.window)
	} else {
		if spread := l.window - slotLength(slotChurnMin, s.speed); spread > 0 {
			length -= time.Duration(s.o.Pick(int(spread/time.Second)+1)) * time.Second
		}
		row = s.pickChurn(at, length)
	}
	if row == "" {
		s.skipped(ctx, l.row, at)
		return
	}
	if long {
		length = slotLength(slotLongCapture, s.speed)
	}
	left := make(chan struct{})
	s.holder, s.since = left, at
	s.work.Go(func() {
		defer close(left)
		s.capture(ctx, row, length, func(w *soak.Window) { w.Long = long })
		if long && s.planned(row, at, s.clock.Now()) && !slices.Contains(s.queue, row) {
			// A held operation met the window: the row has not had its turn.
			s.queue = append(s.queue, row)
		}
	})
}

// slotDay is the UTC day of a time, counted from 1970-01-01.
func slotDay(at time.Time) int64 { return slotCadence{every: 24 * time.Hour}.number(at) }

// take reports whether slot A is free for a window that starts at at. A
// window that should have left by then has slotGrace to do so. One that
// started at that very second keeps the slot, even when its reader has
// failed and left already.
func (s *Slots) take(ctx context.Context, at time.Time) bool {
	if s.holder == nil {
		return true
	}
	if s.since.Equal(at) {
		return false
	}
	select {
	case <-s.holder:
		return true
	default:
	}
	wait := at.Add(slotGrace).Sub(s.clock.Now())
	if wait <= 0 {
		return false
	}
	t := s.clock.NewTimer(wait)
	defer t.Stop()
	select {
	case <-s.holder:
		return true
	case <-t.C():
	case <-ctx.Done():
	}
	return false
}

// pickLong takes the row of a conform-long window: the first that can be
// played of those passed over before, then the slot's own. Every other one
// waits for the next slot. It returns "" when none can.
func (s *Slots) pickLong(own string, at time.Time, window time.Duration) string {
	if own != "" && !slices.Contains(s.queue, own) {
		s.queue = append(s.queue, own)
	}
	playable := s.playable(at, window)
	i := slices.IndexFunc(s.queue, playable)
	if i < 0 {
		return ""
	}
	row := s.queue[i]
	s.queue = slices.Delete(s.queue, i, i+1)
	return row
}

// pickChurn draws the row of a churn-players window, "" when none can be
// played.
func (s *Slots) pickChurn(at time.Time, window time.Duration) string {
	playable := s.playable(at, window)
	var rows []string
	for _, row := range s.rows {
		if playable(row) {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return ""
	}
	return rows[s.o.Pick(len(rows))]
}

// playable says which rows a window over [at, at+window) can play: those
// with no planned window open and no operation of the timetable due on one
// of their streams, since either changes what the reader was told to expect.
func (s *Slots) playable(at time.Time, window time.Duration) func(row string) bool {
	touched, every := soak.Touched(s.o.Plan, at, at.Add(window), s.speed)
	return func(row string) bool {
		if every || !s.ready(row) || s.planned(row, at, at) {
			return false
		}
		return !slices.ContainsFunc(slotStreams(row), func(name string) bool { return slices.Contains(touched, name) })
	}
}

// slotStreams are the streams that a row needs.
func slotStreams(row string) []string {
	r, _ := soak.RowByID(row)
	return r.Streams
}

// ready reports whether a row can be played at all.
func (s *Slots) ready(row string) bool { return s.o.Ready == nil || s.o.Ready(row) }

// planned reports whether a planned window of a stream of the row was open
// at any time from from to to.
func (s *Slots) planned(row string, from, to time.Time) bool {
	return s.o.Planned != nil && slices.ContainsFunc(slotStreams(row), func(name string) bool { return s.o.Planned(name, from, to) })
}

// capture reads a row's output for d and records the window, which mark has
// told what it is.
func (s *Slots) capture(ctx context.Context, row string, d time.Duration, mark func(*soak.Window)) {
	c := Capture{Row: row, Duration: d, Policy: soak.ChurnPolicyFor(row)}
	if c.Policy.LiveAudioLanguage && s.o.AudioLanguage != nil {
		c.AudioLanguage = s.o.AudioLanguage(s.players[row].Stream)
	}
	begin := s.clock.Now()
	w := s.o.Capture(ctx, c)
	w.Row = row
	if w.At.IsZero() {
		w.At, w.Dur = begin, s.clock.Now().Sub(begin)
	}
	mark(&w)
	s.write(ctx, soak.Record{Kind: "window", Window: &w})
}

// runWraps runs slot B: it reads the last report of each player whose output
// time wraps, and starts one window a wrap for its row.
func (s *Slots) runWraps(ctx context.Context) {
	due := map[string]bool{} // the rows whose window of the coming wrap is taken
	rows := slices.DeleteFunc(soak.WrapRows(), func(row string) bool { _, ok := s.players[row]; return !ok })
	for {
		for _, row := range rows {
			p, ok := s.o.Progress(row)
			switch {
			case !ok || p.WrapIn < 0: // unknown says nothing of the wrap
			case p.WrapIn > slotWrapRearm:
				due[row] = false
			case p.WrapIn < slotWrapNear && !due[row]:
				due[row] = true
				s.startWrap(ctx, row)
			}
		}
		if s.clock.Sleep(ctx, slotProgress) != nil {
			return
		}
	}
}

// startWrap starts the window of a row's wrap. A row that cannot run now is
// recorded as skipped, since its wrap does not wait.
func (s *Slots) startWrap(ctx context.Context, row string) {
	op := soak.Event{Row: slotWrap, Kind: "op", Target: row}
	if s.gate.Closed() || !s.ready(row) {
		op.Got = "skipped"
		s.event(ctx, op)
		return
	}
	s.event(ctx, op)
	s.work.Go(func() {
		s.capture(ctx, row, slotLongCapture, func(w *soak.Window) { w.Wrap = true })
		s.event(ctx, op)
	})
}

// runProbes runs decode-probe: the two rows whose turn it is, at once.
func (s *Slots) runProbes(ctx context.Context) {
	rows := soak.ProbeRows(s.o.Plan)
	c := slotCadenceOf(slotProbe, s.speed)
	for {
		due := c.next(s.clock.Now())
		at, held, ok := s.await(ctx, due)
		if !ok {
			return
		}
		if held {
			s.hold(ctx, slotProbe, due, at)
		}
		var both sync.WaitGroup
		for _, row := range slotProbeTurn(rows, c.number(due)) {
			both.Go(func() { s.o.Probe(ctx, row, at) })
		}
		both.Wait()
	}
}
