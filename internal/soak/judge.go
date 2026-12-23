package soak

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"time"
)

// Judge reads the ledger one record at a time and holds what its machines
// make of it: the clock, the windows and the findings. It is the judgeEnv of
// its machines, and its JSON is the checkpoint.
//
// Every time is a record's, never the wall clock's, so a second reading of
// the same ledger gives the same judge.
type Judge struct {
	plannedRun Plan
	build      func(Plan) []machine // of a fresh run
	pos        Position
	machines   []machine
	core       *coreState

	// What follows is made again from the plan, the machines and the core,
	// and is in no checkpoint.
	times   *coreTimes          // the machine that keeps the recovery times, when the build has one
	now     Clock               // the clock as of the last record fed
	changed map[string]struct{} // the findings that the record being fed opened or changed
	players map[string]bool     // the rows of the plan's long-lived players
	streams map[string][]string // the streams of each row
}

// coreState is what the judge itself keeps of a run, beside its machines'
// states.
type coreState struct {
	Clock *ClockState
	// Now is the time of the last record fed, which a finding ends at, and
	// Latest the latest time of any record so far: a capture window is
	// written at its end with the time of its start.
	Now, Latest time.Time
	Findings    map[string]*coreFinding
	Grades      map[string]coreGrade // the grade marks, by the finding's ID
	Stops       map[string]bool      // the findings that the clock was told to stop for
	// Starved: the last heartbeat fell into a starved minute.
	Starved bool
	Exits   map[string]time.Time // by stream: its source's last exit that was not expected
	Spans   coreSpans
}

// coreFinding is a finding as the judge keeps it.
type coreFinding struct {
	Finding
	// Judged is what the rules made of it, which only rises. Severity is
	// the grade's once a grade mark names the finding.
	Judged Severity
}

// coreGrade is what a grade mark says.
type coreGrade struct {
	Severity Severity
	Reason   string
}

// The slack around a finding's start in which an exit of its stream's
// source explains it: a player may show the loss a report before the exit is
// written.
const (
	coreExitBefore = 30 * time.Second
	coreExitAfter  = SampleEvery
)

// coreCallerRow is the row of the one source whose exit can be expected:
// src-srtl listens for the SRT caller of s-srtc, the row's stream, and ends
// when that caller leaves, as it does in a planned window of the stream.
const coreCallerRow = "in-srt-caller"

// NewJudge returns a judge that has read nothing.
func NewJudge(p Plan) *Judge { return newJudge(p, newMachines) }

// newJudge is NewJudge with the machines that build makes, now and at each
// run-start.
func newJudge(p Plan, build func(Plan) []machine) *Judge {
	j := &Judge{plannedRun: p, build: build, changed: map[string]struct{}{}, players: map[string]bool{}, streams: map[string][]string{}}
	for _, r := range Rows() {
		j.streams[r.ID] = r.Streams
	}
	for _, pl := range Players(p) {
		j.players[pl.Row], j.streams[pl.Row] = true, pl.streams()
	}
	j.fresh()
	return j
}

// fresh starts a run: new machines, and a core that has read nothing.
func (j *Judge) fresh() {
	j.machines = j.build(j.plannedRun)
	j.core = newCoreState()
	j.bind()
}

// bind makes what is in no checkpoint from the machines and the core.
func (j *Judge) bind() {
	j.times = nil
	for _, m := range j.machines {
		if t, ok := m.(*coreTimes); ok {
			j.times = t
		}
	}
	j.now = j.core.Clock.Result()
}

// newCoreState is the core of a run that has read nothing.
func newCoreState() *coreState {
	return &coreState{
		Clock:    NewClockState(),
		Findings: map[string]*coreFinding{},
		Grades:   map[string]coreGrade{},
		Stops:    map[string]bool{},
		Exits:    map[string]time.Time{},
		Spans:    coreSpans{Players: map[string]*coreSeen{}},
	}
}

// Feed reads the next record, pos being the position after its line, and
// returns the findings that it opened or changed, sorted by ID. A run-start
// mark starts a fresh run. A finding record is the judge's own cache, and is
// skipped.
func (j *Judge) Feed(pos Position, r Record) []Finding {
	j.pos = pos
	if r.Finding != nil {
		return nil
	}
	clear(j.changed)
	if r.Mark != nil && r.Mark.Kind == "run-start" {
		j.fresh()
	}
	j.coreFeed(r)
	if r.Mark != nil && r.Mark.Kind == "clock-start" {
		for _, m := range j.machines {
			m.clockStart(j, r.Mark.At)
		}
	}
	for _, m := range j.machines {
		m.feed(j, r)
	}
	if len(j.changed) == 0 {
		return nil
	}
	out := make([]Finding, 0, len(j.changed))
	for id := range j.changed {
		out = append(out, j.core.Findings[id].Finding)
	}
	coreSortFindings(out)
	return out
}

// coreFeed is the judge's own reading of a record, before its machines': the
// clock, the windows, the grades, and what makes a finding wait for one.
func (j *Judge) coreFeed(r Record) {
	c := j.core
	if at := r.Time(); !at.IsZero() {
		c.Now = at
		if at.After(c.Latest) {
			c.Latest = at
		}
		if r.Sample == nil && at.After(c.Spans.Ahead) { // a heartbeat starts it again
			c.Spans.Ahead = at
		}
	}
	if r.Sample != nil || r.Mark != nil { // the clock reads nothing else
		c.Clock.Feed(r)
		j.now = c.Clock.Result()
	}
	// A window that reached its limit closes before a record is read, but
	// for a heartbeat and a mark, which may show or open a pause first.
	if r.Sample == nil && r.Mark == nil {
		j.coreDue(c.Now)
	}
	switch {
	case r.Mark != nil:
		j.coreMark(r.Mark)
		j.coreDue(c.Now)
	case r.Sample != nil:
		// The clock's own rule, with D11's attribution. The heartbeat that
		// ends a pause may be starved too, though it adds no time.
		c.Starved = c.Clock.starved(r.Sample.Host)
		j.coreSample(r.Sample)
	case r.Progress != nil:
		j.coreProgress(r.Progress)
	case r.Event != nil:
		j.coreEvent(r.Event)
	}
}

// coreMark reads the marks that are the judge's own to apply.
func (j *Judge) coreMark(m *Mark) {
	c := j.core
	switch m.Kind {
	case "planned-restart":
		c.Spans.Restarts = append(c.Spans.Restarts, coreRestart{Mark: m.At, From: m.At, Due: m.At.Add(coreRestartWait)})
	case "resume":
		c.Spans.Resumed = true
	case "grade":
		c.Grades[m.Finding] = coreGrade{Severity: m.Severity, Reason: m.Reason}
		if f := c.Findings[m.Finding]; f != nil {
			j.coreSettle(f)
		}
	}
}

// coreEvent reads the planned windows and the sources' exits.
func (j *Judge) coreEvent(ev *Event) {
	switch ev.Kind {
	case "planned":
		if ev.Window > 0 && len(ev.Streams) > 0 {
			j.core.Spans.Planned = append(j.core.Spans.Planned, corePlanned{
				Streams: slices.Clone(ev.Streams), From: ev.At, To: ev.At.Add(ev.Window),
			})
		}
	case "source-exit":
		for _, stream := range ev.Streams {
			if ev.Row == coreCallerRow && j.core.Spans.planned(stream, ev.At) {
				continue
			}
			j.core.Exits[stream] = ev.At
		}
	}
}

// Findings are the findings so far, sorted by ID, with the grades applied.
func (j *Judge) Findings() []Finding {
	out := make([]Finding, 0, len(j.core.Findings))
	for _, f := range j.core.Findings {
		out = append(out, f.Finding)
	}
	coreSortFindings(out)
	return out
}

// coreSortFindings sorts findings by ID.
func coreSortFindings(f []Finding) {
	slices.SortFunc(f, func(a, b Finding) int { return cmp.Compare(a.ID, b.ID) })
}

// Clock is the run's clock. The caller owns the result.
func (j *Judge) Clock() Clock {
	c := j.now
	c.Pauses, c.StoppedBy = slices.Clone(c.Pauses), slices.Clone(c.StoppedBy)
	return c
}

// Position is the position after the last record fed.
func (j *Judge) Position() Position { return j.pos }

// Recovering reports whether, as of the last record fed, a planned
// restart's window or a pause's recovery window is open.
func (j *Judge) Recovering() bool { return j.core.Spans.open() }

// judgeCheckpoint is the judge's JSON.
type judgeCheckpoint struct {
	Position Position
	Core     json.RawMessage            // the judge's own state
	Machines map[string]json.RawMessage // the states, by the machine's name
}

// MarshalJSON writes the checkpoint, which LoadJudge reads.
func (j *Judge) MarshalJSON() ([]byte, error) {
	c := judgeCheckpoint{Position: j.pos, Machines: map[string]json.RawMessage{}}
	for _, m := range j.machines {
		if _, ok := c.Machines[m.name()]; ok {
			return nil, fmt.Errorf("soak: two machines have the name %s", m.name())
		}
		b, err := json.Marshal(m.state())
		if err != nil {
			return nil, fmt.Errorf("soak: the state of the machine %s: %w", m.name(), err)
		}
		c.Machines[m.name()] = b
	}
	core, err := json.Marshal(j.core)
	if err != nil {
		return nil, fmt.Errorf("soak: the state of the judge: %w", err)
	}
	c.Core = core
	return json.Marshal(c)
}

// LoadJudge returns the judge of a checkpoint written with json.Marshal. A
// checkpoint of other machines than this build's is an error: read the
// ledger again instead.
func LoadJudge(p Plan, b []byte) (*Judge, error) { return loadJudge(p, b, newMachines) }

// loadJudge is LoadJudge with the machines that build makes.
func loadJudge(p Plan, b []byte, build func(Plan) []machine) (*Judge, error) {
	var c judgeCheckpoint
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("soak: read a checkpoint: %w", err)
	}
	j := newJudge(p, build)
	j.pos = c.Position
	if len(c.Machines) != len(j.machines) {
		return nil, errors.New("soak: read a checkpoint: it is of another set of machines")
	}
	for _, m := range j.machines {
		state, ok := c.Machines[m.name()]
		if !ok {
			return nil, fmt.Errorf("soak: read a checkpoint: it has no machine %s", m.name())
		}
		if err := json.Unmarshal(state, m.state()); err != nil {
			return nil, fmt.Errorf("soak: read a checkpoint: the machine %s: %w", m.name(), err)
		}
	}
	if len(c.Core) == 0 {
		return nil, errors.New("soak: read a checkpoint: it has no state of the judge")
	}
	// Into the fresh core, so that the clock is one that NewClockState made.
	if err := json.Unmarshal(c.Core, j.core); err != nil {
		return nil, fmt.Errorf("soak: read a checkpoint: the state of the judge: %w", err)
	}
	if j.core.Clock == nil {
		return nil, errors.New("soak: read a checkpoint: it has no clock")
	}
	j.bind()
	return j, nil
}

// Rejudge returns a fresh judge that has read a data directory's ledger from
// its last run-start mark on, or from its start when the index of marks
// names none: the judge starts a run at every run-start it meets.
func Rejudge(dir string, p Plan) (*Judge, error) {
	_, from, err := LastRunStart(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("soak: judge the ledger: %w", err)
		}
		from = Position{}
	}
	j := NewJudge(p)
	end, err := ScanLedger(dir, from, func(pos Position, r Record) error {
		j.Feed(pos, r)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("soak: judge the ledger: %w", err)
	}
	j.pos = end
	return j, nil
}

// grown joins the answers of the machines that are a grower, sorted.
func (j *Judge) grown(boot string, start float64) []string {
	var out []string
	for _, m := range j.machines {
		if g, ok := m.(grower); ok {
			out = append(out, g.grown(boot, start)...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (j *Judge) plan() Plan { return j.plannedRun }

// clock is the clock as of the record being fed. Its slices are the
// judge's: a machine reads them and changes nothing.
func (j *Judge) clock() Clock { return j.now }

func (j *Judge) file(bound, row string, start time.Time, value float64) *Finding {
	return j.fileAs(bound, row, start, value, coreBound(bound).Grade(value))
}

func (j *Judge) fileAs(bound, row string, start time.Time, value float64, sev Severity) *Finding {
	b := coreBound(bound)
	if sev == SeverityNone {
		return nil
	}
	c := j.core
	id, calibration := FindingID(bound, row, start), j.now.Start.IsZero() || start.Before(j.now.Start)
	if calibration {
		id += ".cal"
	}
	f := c.Findings[id]
	if f == nil {
		f = &coreFinding{Finding: Finding{ID: id, At: start, End: start, Row: row, Bound: bound, Calibration: calibration}}
		f.Why = j.coreWhy(b, row, start)
		c.Findings[id] = f
	}
	if c.Now.After(f.End) {
		f.End = c.Now
	}
	f.Count++
	if sev >= f.Judged {
		f.Judged, f.Value = sev, value
	}
	j.coreSettle(f)
	return &f.Finding
}

// coreBound is a bound of the table. A rule that files another has a wrong
// ID, which is a mistake in the code and never in a ledger.
func coreBound(id string) Bound {
	b, ok := BoundByID(id)
	if !ok {
		panic("soak: a rule files the unknown bound " + id)
	}
	return b
}

// coreWhy is why a new finding waits for a grade, and "" when it does not:
// the first of the three reasons that applies.
func (j *Judge) coreWhy(b Bound, row string, start time.Time) string {
	streams, ok := j.streams[row]
	if !ok {
		streams = []string{row} // a finding of a stream is filed on its name
	}
	for _, s := range streams {
		if exit, ok := j.core.Exits[s]; ok && !exit.Before(start.Add(-coreExitBefore)) && !exit.After(start.Add(coreExitAfter)) {
			return "source-exit"
		}
	}
	switch {
	case j.core.Starved:
		return "starved"
	case b.Review:
		return "review-bound"
	}
	return ""
}

// coreSettle gives a finding its grade and its review, tells the clock
// whether it stops for it, and notes it as changed.
func (j *Judge) coreSettle(f *coreFinding) {
	c := j.core
	f.Severity, f.Review = f.Judged, f.Why != ""
	if g, ok := c.Grades[f.ID]; ok {
		f.Severity, f.Review = g.Severity, false
	}
	if stop := f.Severity >= S2 && !f.Review && !f.Calibration; stop != c.Stops[f.ID] {
		if stop {
			c.Stops[f.ID] = true
			c.Clock.Stop(f.ID)
		} else {
			delete(c.Stops, f.ID)
			c.Clock.Unstop(f.ID)
		}
		j.now = c.Clock.Result()
	}
	j.changed[f.ID] = struct{}{}
}

// coreTimer is what the Judge is to its own machines beside a judgeEnv: it
// keeps the recovery times that they measure, for the report.
type coreTimer interface {
	timed(kind string, d time.Duration)
}

// timed keeps one recovery time of a kind, under the day of the record
// being fed.
func (j *Judge) timed(kind string, d time.Duration) {
	if j.times != nil {
		j.times.add(j.now, kind, d)
	}
}

// coreTimed hands a recovery time to the judge. A test's environment keeps
// none.
func coreTimed(e judgeEnv, kind string, d time.Duration) {
	if t, ok := e.(coreTimer); ok {
		t.timed(kind, d)
	}
}
