package soak

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// opLeakSettle is how long after a unit's end the quiet beat that ends
	// it comes at the earliest: what an operation holds for a moment is gone.
	opLeakSettle = time.Minute
	// opLeakUnits and opLeakPairs are the valid units from which a row is
	// judged: of one operation each, and of a toggle's way there and back.
	opLeakUnits = 100
	opLeakPairs = 50
	// opLeakClear is the part of a day's units that must be valid, in
	// percent. Under it the soak disturbed its own quiet beats.
	opLeakClear = 80
)

// Why a unit is dropped, in the order in which one reason is named when
// several apply.
const (
	opLeakStreams  = "streams"  // its ends list other streams
	opLeakSessions = "sessions" // its ends count other play sessions
	opLeakWindow   = "window"   // a planned or a recovery window is open at an end
	opLeakUnread   = "unread"   // an end is missing, or did not read what is compared
)

// opLeakReasons are the reasons, in their order.
var opLeakReasons = []string{opLeakStreams, opLeakSessions, opLeakWindow, opLeakUnread}

// opLeakHeld are the rows of which every unit holds one operation of another
// toggle row, and those toggle rows. A unit of edit-outputs or of sign-in
// holds some or others of them, by the half hour in which it starts. The two
// states of each are assumed to be equal in goroutines and FDs, since the
// ends of a unit are not compared by them: were they not, an odd count of
// units would leave the median off by their difference.
//
// The toggle rows that op-leak does not judge are not named: asset-refresh,
// edit-rebuild and edit-timeout fall in some units of these rows, by the hour
// in which the unit starts, and their states are assumed to be equal too.
var opLeakHeld = map[string][]string{
	"edit-live":        {"template-rebuild"},
	"edit-meta":        {"edit-live", "template-rebuild"},
	"edit-outputs":     {"edit-live", "edit-meta", "template-rebuild"},
	"sign-in":          {"edit-live", "template-rebuild"},
	"template-rebuild": {"edit-live", "edit-meta"},
}

// The titles of the report's tables.
const (
	opLeakTitleRun = "Leaks per operation"
	opLeakTitleDay = "Units of the day's operations"
)

// opLeakBeat is what op-leak keeps of a quiet beat.
type opLeakBeat struct {
	At       time.Time
	APIErr   string
	Streams  []string
	Sessions map[string]int // nil: unread
	// Read: the two values were read.
	Read            bool
	Goroutines, FDs float64
	Window          bool // a planned or a recovery window was open
}

// sample is the beat as EndsAgree reads one.
func (b *opLeakBeat) sample() Sample {
	s := Sample{At: b.At, APIErr: b.APIErr, Sessions: b.Sessions, Streams: make([]StreamState, 0, len(b.Streams))}
	for _, name := range b.Streams {
		s.Streams = append(s.Streams, StreamState{Name: name})
	}
	return s
}

// opLeakUnit is a unit that is not judged yet: one operation, or on a toggle
// row those from a state back to it.
type opLeakUnit struct {
	Row     string
	Steps   []opLeakStep // the first is the unit's start
	Running bool         // its last operation has started and not ended
	End     time.Time    // of its last operation
}

// opLeakStep is the start of an operation of a unit. An operation that starts
// from the state of the one before it is no step of its own.
type opLeakStep struct {
	State  string      // of a toggle row
	Before *opLeakBeat // the last quiet beat before it; nil: there was none
}

// closes tells whether an operation of a toggle row that leaves a state ends
// the unit, and at which step the unit then starts: the first. An edit of two
// parts of which one fails can leave the row on states that never come back
// to that one. So a unit that comes back to a later step starts there, unless
// that step is the operation's own, which is a refused edit.
func (u *opLeakUnit) closes(state string) (start int, ok bool) {
	i := slices.IndexFunc(u.Steps, func(s opLeakStep) bool { return s.State == state })
	return i, i == 0 || i > 0 && i < len(u.Steps)-1
}

// opLeakDay counts the operations that ended and the units that were judged
// or dropped in one counted day, 0 being the time before the clock-start.
type opLeakDay struct {
	Day, Operations, Valid int
	Dropped                map[string]int // by the reason
}

// units are the valid and the dropped ones.
func (d *opLeakDay) units() int {
	n := d.Valid
	for _, dropped := range d.Dropped {
		n += dropped
	}
	return n
}

// opLeakRow is what is known of one row.
type opLeakRow struct {
	Goroutines, FDs []float64 // the deltas of its valid units, in their order
	Days            []opLeakDay
	Since           time.Time // when the leak that holds was first graded; zero: none holds
}

// day is the count of a counted day, which is the last one so far.
func (r *opLeakRow) day(day int) *opLeakDay {
	if n := len(r.Days); n == 0 || r.Days[n-1].Day != day {
		r.Days = append(r.Days, opLeakDay{Day: day, Dropped: map[string]int{}})
	}
	return &r.Days[len(r.Days)-1]
}

// opLeakState is the state of the op-leak machine.
type opLeakState struct {
	Quiet   *opLeakBeat           // the last quiet beat
	Open    map[string]opLeakUnit // the units that have not ended, by opLeakKey
	Waiting []opLeakUnit          // the units that wait for the quiet beat after their end
	Rows    map[string]*opLeakRow
	LastDay int // of a report
}

// opLeakMachine judges what each operation of the schedule leaves behind in
// the server: the median over a row's units of the goroutines and of the FDs
// at a quiet beat after the unit, less those at the last one before it. A
// unit whose two ends do not show the same streams and sessions, or that has
// a window open at one of them, is dropped: its difference is not the
// operation's.
type opLeakMachine struct {
	p Plan
	s opLeakState
}

// opLeakMachines are the machines of Task 11o: the leaks of the operations.
func opLeakMachines(p Plan) []machine {
	return []machine{&opLeakMachine{p: p, s: opLeakState{Open: map[string]opLeakUnit{}, Rows: map[string]*opLeakRow{}}}}
}

func (m *opLeakMachine) name() string { return "op-leak" }

func (m *opLeakMachine) state() any { return &m.s }

// clockStart ends what holds, and makes all that was counted the time before
// the mark, also the days of a clock that starts again. The units stay: a
// row that still shows a leak is graded again from the mark on, and that
// finding counts.
func (m *opLeakMachine) clockStart(e judgeEnv, at time.Time) {
	_, m.s.LastDay = countedBlocks(e.clock())
	for _, id := range slices.Sorted(maps.Keys(m.s.Rows)) {
		r := m.s.Rows[id]
		for i := range r.Days {
			r.Days[i].Day = 0
		}
		r.Since = time.Time{}
		m.grade(e, id, at)
	}
}

func (m *opLeakMachine) feed(e judgeEnv, r Record) {
	switch {
	case r.Sample != nil:
		_, m.s.LastDay = countedBlocks(e.clock())
		if QuietBeat(r.Sample.At) {
			m.beat(e, r.Sample)
		}
	case r.Event != nil && r.Event.Kind == "op":
		m.operation(e, r.Event)
	case r.Mark != nil && r.Mark.Kind == "resume":
		m.resume()
	}
}

// resume forgets the operations that had not ended: the ossoak that ran them
// is gone, and their ends never come. The unit of a toggle row goes on
// without its last one, since each event says which state it is about.
func (m *opLeakMachine) resume() {
	for key, u := range m.s.Open {
		if !u.Running {
			continue
		}
		u.Running, u.Steps = false, u.Steps[:len(u.Steps)-1]
		if len(u.Steps) == 0 {
			delete(m.s.Open, key)
			continue
		}
		m.s.Open[key] = u
	}
}

// opLeakKey is the key of a row's open unit. The windows of conform-wrap run
// side by side, one for each Target.
func opLeakKey(ev *Event) string { return ev.Row + "/" + ev.Target }

// operation reads the start or the end of an operation. On a toggle row the
// start names the state it starts from and the end the one it leaves; on
// another row the two come in turn, and an end may have a word.
func (m *opLeakMachine) operation(e judgeEnv, ev *Event) {
	row, ok := RowByID(ev.Row)
	if !ok || row.Kind != RowSchedule || ev.Got == "skipped" {
		return
	}
	key := opLeakKey(ev)
	u, open := m.s.Open[key]
	running := open && u.Running
	if ev.Got == "" && (row.Toggle || !running) {
		state := ""
		if row.Toggle {
			if state = ev.Expect; state == "" {
				return // it does not say what its unit has to come back to
			}
		}
		u.Row, u.Running = ev.Row, true
		if !open || u.Steps[len(u.Steps)-1].State != state {
			u.Steps = append(u.Steps, opLeakStep{State: state, Before: m.before(ev.At)})
		}
		m.s.Open[key] = u
		return
	}
	if !running {
		return // an end whose start is not known
	}
	_, day := countedBlock(e.clock())
	m.row(ev.Row).day(day).Operations++
	u.Running, u.End = false, ev.At
	if row.Toggle {
		start, ok := u.closes(ev.Got)
		if !ok {
			m.s.Open[key] = u
			return
		}
		u.Steps = u.Steps[start:]
	}
	u.Steps = u.Steps[:1]
	delete(m.s.Open, key)
	m.s.Waiting = append(m.s.Waiting, u)
}

// before is the last quiet beat before a time, nil when there was none.
func (m *opLeakMachine) before(at time.Time) *opLeakBeat {
	if m.s.Quiet == nil || !m.s.Quiet.At.Before(at) {
		return nil
	}
	return m.s.Quiet
}

// row is the state of a row, made at its first operation.
func (m *opLeakMachine) row(id string) *opLeakRow {
	r := m.s.Rows[id]
	if r == nil {
		r = &opLeakRow{}
		m.s.Rows[id] = r
	}
	return r
}

// beat reads a quiet beat, which ends the units that have settled.
func (m *opLeakMachine) beat(e judgeEnv, s *Sample) {
	b := &opLeakBeat{At: s.At, APIErr: s.APIErr, Sessions: maps.Clone(s.Sessions), Window: opLeakExcused(e, s.At)}
	for _, st := range s.Streams {
		b.Streams = append(b.Streams, st.Name)
	}
	if s.MetricsErr == "" {
		goroutines, ok := s.Metrics["go_goroutines"]
		fds, also := s.Metrics["process_open_fds"]
		b.Goroutines, b.FDs, b.Read = goroutines, fds, ok && also
	}
	m.s.Quiet = b

	waiting := m.s.Waiting[:0]
	for _, u := range m.s.Waiting {
		if b.At.Before(u.End.Add(opLeakSettle)) {
			waiting = append(waiting, u)
			continue
		}
		m.settle(e, u, b)
	}
	m.s.Waiting = waiting
}

// opLeakExcused reports whether a planned window of any stream, a planned
// restart's window, or a pause or its recovery window is open at a time.
func opLeakExcused(e judgeEnv, at time.Time) bool { return e.spanExcused("", at, at.Add(1)) }

// settle ends a unit with the beat after it: it is dropped, or its row is
// judged with it.
func (m *opLeakMachine) settle(e judgeEnv, u opLeakUnit, after *opLeakBeat) {
	r := m.row(u.Row)
	_, day := countedBlock(e.clock())
	d := r.day(day)
	before := u.Steps[0].Before
	if why := opLeakDropped(e, before, after); why != "" {
		d.Dropped[why]++
		return
	}
	d.Valid++
	r.Goroutines = append(r.Goroutines, after.Goroutines-before.Goroutines)
	r.FDs = append(r.FDs, after.FDs-before.FDs)
	m.grade(e, u.Row, after.At)
}

// opLeakDropped is why a unit with these two ends is dropped, "" when it is
// valid. What an end did not read is not compared, and so names no
// difference: a heartbeat that the guard refused is written without its
// streams.
func opLeakDropped(e judgeEnv, before, after *opLeakBeat) string {
	if before == nil {
		if after.Window {
			return opLeakWindow
		}
		return opLeakUnread
	}
	a, b := before.sample(), after.sample()
	status := a.APIErr == "" && b.APIErr == ""
	switch {
	case status && len(a.Streams) > 0 && len(b.Streams) > 0 && !maps.Equal(streamNames(a), streamNames(b)):
		return opLeakStreams
	case status && a.Sessions != nil && b.Sessions != nil && !maps.Equal(a.Sessions, b.Sessions):
		return opLeakSessions
	case before.Window || after.Window || opLeakExcused(e, before.At):
		// Asked again of the first end: a pause is known only once it is
		// over, and it begins at the last heartbeat before it.
		return opLeakWindow
	case !EndsAgree(a, b) || !before.Read || !after.Read:
		return opLeakUnread
	}
	return ""
}

// opLeakFloor is how many valid units a row is judged from.
func opLeakFloor(row Row) int {
	if row.Toggle {
		return opLeakPairs
	}
	return opLeakUnits
}

// grade judges a row at a time by the larger of its two medians. A leak
// starts at the time that first graded it, and is one finding for as long as
// each grading finds it.
func (m *opLeakMachine) grade(e judgeEnv, id string, at time.Time) {
	r := m.s.Rows[id]
	row, _ := RowByID(id)
	if len(r.Goroutines) < opLeakFloor(row) {
		return
	}
	bound, _ := BoundByID("op-leak")
	leak := max(opLeakMedian(r.Goroutines), opLeakMedian(r.FDs))
	if bound.Grade(leak) == SeverityNone {
		r.Since = time.Time{}
		return
	}
	if r.Since.IsZero() {
		r.Since = at
	}
	e.file(bound.ID, id, r.Since, leak)
}

// opLeakMedian is the median of v, which is not empty.
func opLeakMedian(v []float64) float64 {
	v = slices.Sorted(slices.Values(v))
	return (v[(len(v)-1)/2] + v[len(v)/2]) / 2
}

// opLeakTimed reports whether a run can judge a row: its cadence gives it
// enough units in the clock's length. The timetable keeps the quiet beats of
// those rows clear, but for some that record no start of an operation, and so
// have no unit: churn-players, conform-long, console-read, console-tab,
// decode-probe and docs.
func opLeakTimed(row Row) bool {
	if row.Every <= 0 {
		return false
	}
	n := int(ClockLength / row.Every)
	if row.Toggle {
		n /= 2
	}
	return n >= opLeakFloor(row)
}

// tables are the rows' counts and medians from the run's start to the end of
// a day, and the day's own units. The last day of a report has what is kept
// under a later one.
func (m *opLeakMachine) tables(day int) []Table {
	run := Table{
		Title: opLeakTitleRun,
		Head: []string{
			"Row", "Operations", "Valid units", "Judged from", "Dropped: streams", "Dropped: sessions", "Dropped: window",
			"Dropped: unread", "Median goroutines", "Median FDs", "Smallest goroutine leak shown by growth",
			"Smallest FD leak shown by growth", "Judged toggles in its units, the two states of each and of any other toggle taken as equal",
		},
	}
	today := Table{
		Title: opLeakTitleDay,
		Head: []string{
			"Row", "Operations", "Valid units", "Dropped: streams", "Dropped: sessions", "Dropped: window", "Dropped: unread",
			"Valid (%)", "Under " + strconv.Itoa(opLeakClear) + " %",
		},
	}
	goroutines, _ := BoundByID("goroutine-growth")
	fds, _ := BoundByID("fd-growth")
	for _, id := range slices.Sorted(maps.Keys(m.s.Rows)) {
		r := m.s.Rows[id]
		row, _ := RowByID(id)
		all := r.count(func(d int) bool { return d <= day || day == m.s.LastDay })
		if all.Operations == 0 {
			continue
		}
		cells := append([]string{id, strconv.Itoa(all.Operations), strconv.Itoa(all.Valid), strconv.Itoa(opLeakFloor(row))}, all.dropped()...)
		run.Rows = append(run.Rows, append(
			cells, opLeakCell(r.Goroutines[:all.Valid]), opLeakCell(r.FDs[:all.Valid]),
			opLeakSmallest(goroutines, all.Operations), opLeakSmallest(fds, all.Operations), m.held(id),
		))

		own := r.count(func(d int) bool { return d == day || d > day && day == m.s.LastDay })
		if own.Operations+own.units() == 0 {
			continue
		}
		valid, defect := "-", "-"
		if n := own.units(); n > 0 {
			valid = strconv.Itoa(100 * own.Valid / n)
			if day > 0 && opLeakTimed(row) && 100*own.Valid < opLeakClear*n {
				defect = "tool defect"
			}
		}
		cells = append([]string{id, strconv.Itoa(own.Operations), strconv.Itoa(own.Valid)}, own.dropped()...)
		today.Rows = append(today.Rows, append(cells, valid, defect))
	}
	return []Table{run, today}
}

// held names the toggle rows of this run that a row's units hold, for the
// table.
func (m *opLeakMachine) held(id string) string {
	var in []string
	for _, toggle := range opLeakHeld[id] {
		if row, ok := RowByID(toggle); ok && m.p.Active(row) {
			in = append(in, toggle)
		}
	}
	if len(in) == 0 {
		return "-"
	}
	return strings.Join(in, ", ")
}

// count sums the days that in picks.
func (r *opLeakRow) count(in func(day int) bool) opLeakDay {
	sum := opLeakDay{Dropped: map[string]int{}}
	for _, d := range r.Days {
		if !in(d.Day) {
			continue
		}
		sum.Operations += d.Operations
		sum.Valid += d.Valid
		for why, n := range d.Dropped {
			sum.Dropped[why] += n
		}
	}
	return sum
}

// dropped are the cells of the dropped units, by the reason.
func (d *opLeakDay) dropped() []string {
	out := make([]string, 0, len(opLeakReasons))
	for _, why := range opLeakReasons {
		out = append(out, strconv.Itoa(d.Dropped[why]))
	}
	return out
}

// opLeakCell is the median of some deltas in a table.
func opLeakCell(v []float64) string {
	if len(v) == 0 {
		return "-"
	}
	return strconv.FormatFloat(opLeakMedian(v), 'f', 1, 64)
}

// opLeakSmallest is the smallest leak of each operation that a growth bound
// shows after so many of them.
func opLeakSmallest(b Bound, operations int) string {
	return strconv.FormatFloat(b.S2/float64(operations), 'f', 3, 64)
}
