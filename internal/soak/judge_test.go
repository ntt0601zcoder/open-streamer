package soak

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// countMachine counts the records and the clock-starts it sees.
type countMachine struct {
	key string
	s   struct{ Fed, Starts int }
}

func (m *countMachine) name() string { return m.key }

func (m *countMachine) feed(judgeEnv, Record) { m.s.Fed++ }

func (m *countMachine) clockStart(judgeEnv, time.Time) { m.s.Starts++ }

func (m *countMachine) state() any { return &m.s }

func (m *countMachine) tables(int) []Table { return nil }

// growMachine is a countMachine that answers for one process.
type growMachine struct{ countMachine }

func (m *growMachine) grown(boot string, start float64) []string {
	if boot != testBoot || start != testStart {
		return nil
	}
	return []string{"rss-growth", "heap-growth"}
}

func countMachines(Plan) []machine {
	return []machine{&countMachine{key: "count"}, &growMachine{countMachine{key: "grow"}}}
}

func TestJudgeSkeleton(t *testing.T) {
	j := newJudge(plan, countMachines)
	fed := func(j *Judge) int { return j.machines[0].(*countMachine).s.Fed }
	require.Zero(t, j.Position())
	at := func(n int64) Position { return Position{File: "20261215.jsonl", Offset: n} }
	j.Feed(at(1), mark("run-start", t0))
	j.Feed(at(2), mark("clock-start", t0))
	j.Feed(at(3), rec(heartbeat(t0)))
	j.Feed(at(4), rec(Finding{At: t0}))
	require.Equal(t, 3, fed(j), "a finding record is skipped")
	require.Equal(t, 1, j.machines[0].(*countMachine).s.Starts)
	require.Equal(t, at(4), j.Position())

	b, err := json.Marshal(j)
	require.NoError(t, err)
	back, err := loadJudge(plan, b, countMachines)
	require.NoError(t, err)
	require.Equal(t, 3, fed(back))
	require.Equal(t, at(4), back.Position())
	require.Equal(t, []string{"heap-growth", "rss-growth"}, back.grown(testBoot, testStart))
	require.Empty(t, back.grown("ffffffff", testStart))

	back.Feed(at(5), mark("resume", t0))
	require.Equal(t, 4, fed(back), "a resume goes on")
	back.Feed(at(6), mark("run-start", t0))
	require.Equal(t, 1, fed(back), "a second run-start starts afresh")

	require.Empty(t, newJudge(plan, func(Plan) []machine { return countMachines(plan)[:1] }).grown(testBoot, testStart))
	require.Len(t, NewJudge(plan).machines, len(newMachines(plan)))
}

func TestLoadJudgeRefuses(t *testing.T) {
	b, err := json.Marshal(newJudge(plan, countMachines))
	require.NoError(t, err)
	_, err = loadJudge(plan, b, func(Plan) []machine { return countMachines(plan)[:1] })
	require.ErrorContains(t, err, "another set of machines")
	_, err = loadJudge(plan, b, func(Plan) []machine {
		return []machine{&countMachine{key: "count"}, &countMachine{key: "other"}}
	})
	require.ErrorContains(t, err, "no machine other")
	_, err = loadJudge(plan, []byte(`{"Machines":{"count":7,"grow":{}}}`), countMachines)
	require.ErrorContains(t, err, "the machine count")
	_, err = LoadJudge(plan, []byte(`{`))
	require.Error(t, err)
	_, err = loadJudge(plan, []byte(`{"Machines":{"count":{},"grow":{}}}`), countMachines)
	require.ErrorContains(t, err, "no state of the judge")
	_, err = loadJudge(plan, []byte(`{"Core":7,"Machines":{"count":{},"grow":{}}}`), countMachines)
	require.ErrorContains(t, err, "the state of the judge")
	_, err = loadJudge(plan, []byte(`{"Core":{"Clock":null},"Machines":{"count":{},"grow":{}}}`), countMachines)
	require.ErrorContains(t, err, "no clock")

	_, err = json.Marshal(newJudge(plan, func(Plan) []machine {
		return []machine{&countMachine{key: "twice"}, &countMachine{key: "twice"}}
	}))
	require.ErrorContains(t, err, "two machines have the name twice")
	_, err = json.Marshal(newJudge(plan, func(Plan) []machine { return []machine{&badState{}} }))
	require.ErrorContains(t, err, "the state of the machine bad")
}

// badState is a machine whose state is no JSON.
type badState struct{ countMachine }

func (*badState) name() string { return "bad" }

func (*badState) state() any { return func() {} }

// JaSeam is the unexported seam of a Judge, for the tests in soak_test.
type JaSeam struct{ j *Judge }

// JaSeamOf is the seam of a judge.
func JaSeamOf(j *Judge) JaSeam { return JaSeam{j} }

// Excused is judgeEnv's excused.
func (s JaSeam) Excused(bound, stream string, at time.Time) bool {
	return s.j.excused(bound, stream, at)
}

// SpanExcused is judgeEnv's spanExcused.
func (s JaSeam) SpanExcused(stream string, from, to time.Time) bool {
	return s.j.spanExcused(stream, from, to)
}

// SpanOutside is judgeEnv's spanOutside.
func (s JaSeam) SpanOutside(stream string, from, to time.Time) time.Duration {
	return s.j.spanOutside(stream, from, to)
}

// RestartClosed is judgeEnv's restartClosed.
func (s JaSeam) RestartClosed() (time.Time, bool) { return s.j.restartClosed() }

// JaBounds are the bounds that the judge's core files, sorted.
// TestJaBounds holds them to the cases of Task 11a.
var JaBounds = []string{
	"api-down", "failback", "metrics-parse", "paused-hours", "pauses", "reboot-recovery", "recovery", "restart-recovery",
	"server-restart", "stall", "starved-hours", "stream-down", "stream-restart", "switch", "tool-restarts", "transcoder-exit",
}

// Findings are the judge's findings of the core's own bounds, sorted by ID.
// A test of the core that states a whole list of findings reads it here,
// never from the Judge: the rules of the other lanes read the same records,
// and a scene that is thin on purpose, such as one with a heartbeat a minute
// or without its players, rightly makes them file. That a healthy run files
// nothing at all is TestJudgeHealthyRun's.
func (s JaSeam) Findings() []Finding {
	return slices.DeleteFunc(s.j.Findings(), func(f Finding) bool { return !slices.Contains(JaBounds, f.Bound) })
}

// Clock is the judge's clock, stopped by the findings of Findings and by the
// stop-clock mark alone.
func (s JaSeam) Clock() Clock {
	c := s.j.Clock()
	c.StoppedBy = slices.DeleteFunc(c.StoppedBy, func(id string) bool {
		f := s.j.core.Findings[id]
		return f != nil && !slices.Contains(JaBounds, f.Bound)
	})
	c.Stopped = len(c.StoppedBy) > 0
	c.Done = !c.Stopped && !c.Start.IsZero() && c.Counted >= ClockLength && c.LongestUptime >= MinUptime
	return c
}

// Table is the table with a title that the machines of Task 11a give for a
// day. None, or more than one, fails the test.
func (s JaSeam) Table(t testing.TB, title string, day int) Table {
	t.Helper()
	var of []Table
	for _, m := range s.j.machines {
		if !strings.HasPrefix(m.name(), "core-") {
			continue
		}
		for _, table := range m.tables(day) {
			if table.Title == title {
				of = append(of, table)
			}
		}
	}
	require.Len(t, of, 1, "the tables with the title %s", title)
	return of[0]
}

func TestCoreMachines(t *testing.T) {
	names := map[string]bool{}
	for _, m := range coreMachines(plan) {
		require.True(t, strings.HasPrefix(m.name(), "core-"), m.name())
		names[m.name()] = true
		require.NotNil(t, m.state())
	}
	require.Len(t, names, len(coreMachines(plan)))
	require.Len(t, names, 7)
}

func TestJudgeFindingOnlyRises(t *testing.T) {
	j := NewJudge(plan)
	var e judgeEnv = j
	n := int64(0)
	feed := func(r Record) []Finding {
		n++
		return j.Feed(Position{File: "20261215.jsonl", Offset: n}, r)
	}
	feed(mark("run-start", t0))
	feed(mark("clock-start", t0))
	require.Equal(t, plan, e.plan())
	require.Equal(t, t0, e.clock().Start)

	// One finding with file, one with fileAs.
	feed(rec(heartbeat(t0.Add(time.Minute))))
	f := e.file("stall", "out-rtsp", t0, 25)
	require.Equal(t, Finding{
		ID: FindingID("stall", "out-rtsp", t0), At: t0, End: t0.Add(time.Minute), Row: "out-rtsp", Bound: "stall", Severity: S2, Value: 25, Count: 1,
	}, *f)
	require.Equal(t, S2, e.fileAs("log-volume", "heartbeat", t0, 3, S2).Severity)
	require.Len(t, j.Findings(), 2)

	// Within one ID the severity only rises, whichever of the two is called.
	feed(rec(heartbeat(t0.Add(2 * time.Minute))))
	require.Equal(t, S1, e.fileAs("stall", "out-rtsp", t0, 7, S1).Severity)
	f = e.file("stall", "out-rtsp", t0, 30)
	require.Equal(t, S1, f.Severity)
	require.Equal(t, 7.0, f.Value)
	require.Equal(t, 3, f.Count)
	require.Equal(t, t0.Add(2*time.Minute), f.End)
	before := *f
	require.Nil(t, e.file("stall", "out-rtsp", t0, 19))
	require.Nil(t, e.fileAs("stall", "out-rtsp", t0, 300, SeverityNone))
	require.Equal(t, before, *f)
	require.Nil(t, e.file("stall", "out-rtmp", t0, 19))
	require.Len(t, j.Findings(), 2)
	f = e.file("log-volume", "heartbeat", t0, 1500)
	require.Equal(t, S1, f.Severity)
	require.Equal(t, S1, e.fileAs("log-volume", "heartbeat", t0, 3, S2).Severity)
	require.Equal(t, 1500.0, f.Value)
	require.Equal(t, []string{f.ID, before.ID}, j.Clock().StoppedBy)

	// A grade has the last word, also after a later S1.
	changed := feed(rec(Mark{At: t0.Add(3 * time.Minute), Kind: "grade", Finding: f.ID, Severity: S3, Reason: "by-design"}))
	require.Len(t, changed, 1)
	require.Equal(t, S3, changed[0].Severity)
	require.Equal(t, []string{before.ID}, j.Clock().StoppedBy)
	f = e.fileAs("log-volume", "heartbeat", t0, 2000, S1)
	require.Equal(t, S3, f.Severity)
	require.Equal(t, 2000.0, f.Value)
	require.Equal(t, []string{before.ID}, j.Clock().StoppedBy)

	// Calibration and review.
	f = e.file("pauses", "clock", t0.Add(-time.Hour), 11)
	require.Equal(t, FindingID("pauses", "clock", t0.Add(-time.Hour))+".cal", f.ID)
	require.True(t, f.Calibration)
	f = e.file("pauses", "clock", t0, 11)
	require.False(t, f.Calibration)
	require.True(t, f.Review)
	require.Equal(t, "review-bound", f.Why)
	f = e.fileAs("stall", "out-srt", t0.Add(-time.Second), 500, S1)
	require.True(t, f.Calibration)
	require.Equal(t, []string{before.ID}, j.Clock().StoppedBy, "neither a review nor a calibration finding stops the clock")
	require.Panics(t, func() { e.file("stalls", "out-rtsp", t0, 25) })

	// Before the clock-start every finding is a calibration finding.
	j = NewJudge(plan)
	n = 0
	feed(mark("run-start", t0))
	f = j.file("stall", "out-srt", t0, 25)
	require.True(t, f.Calibration)
	require.Equal(t, FindingID("stall", "out-srt", t0)+".cal", f.ID)
	feed(mark("clock-start", t0)) // the same again, after it
	f = j.file("stall", "out-srt", t0, 25)
	require.False(t, f.Calibration)
	require.Equal(t, FindingID("stall", "out-srt", t0), f.ID)
	require.Equal(t, 1, f.Count)
	require.False(t, j.Clock().Stopped && len(j.Clock().StoppedBy) != 1)
}

// jaPlan is a plan with four streams, for the ledgers that the tests write
// to a disk.
func jaPlan() Plan {
	p := plan
	p.Streams = []string{"s-vod", "s-udp", "abr-nv", "s-fo"}
	return p
}

// jaBeat is a small healthy heartbeat of a plan, of the ossoak process that
// started at began.
func jaBeat(p Plan, began, at time.Time) Sample {
	s := Sample{
		At: at, Mono: int64(at.Sub(began)), Boot: testBoot, Healthz: true,
		Server:  Proc{Name: "openstreamer", PID: 1000, RSS: 300 * mib, CPU: 0.4 * at.Sub(start).Seconds(), Start: testStart},
		Host:    Host{CPUBusy: 0.4, MemAvail: 6 << 30},
		Metrics: map[string]float64{},
	}
	for _, name := range p.Streams {
		s.Streams = append(s.Streams, StreamState{Name: name, State: "running", Generation: 1, Pinned: -1})
		s.Metrics[SeriesKey("openstreamer_stream_restarts_total", map[string]string{"stream": name, "reason": "failure"})] = 0
	}
	s.Metrics[SeriesKey("openstreamer_transcoder_exits_total", map[string]string{"stream": "abr-nv"})] = 0
	return s
}

// jaLedger writes a ledger whose day files follow the records' times.
type jaLedger struct {
	t   *testing.T
	dir string
	at  time.Time
	l   *Ledger
	g   *Guard
}

func newJaLedger(t *testing.T) *jaLedger {
	t.Helper()
	w := &jaLedger{t: t, dir: t.TempDir(), at: t0, g: NewGuard(nil)}
	l, err := OpenLedger(w.dir, w.g, func() time.Time { return w.at })
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	w.l = l
	return w
}

// write appends the tool's own records.
func (w *jaLedger) write(records ...Record) {
	w.t.Helper()
	for _, r := range records {
		if at := r.Time(); at.After(w.at) {
			w.at = at
		}
		require.NoError(w.t, w.l.Write(r))
	}
}

// mark appends a mark as another process does, and as a start is written:
// with its line in the index of marks.
func (w *jaLedger) mark(r Record) {
	w.t.Helper()
	if r.Mark.At.After(w.at) {
		w.at = r.Mark.At
	}
	require.NoError(w.t, ledgerAppendMark(w.dir, w.g, *r.Mark, func() time.Time { return w.at }, (*os.File).Write))
}

// minutes writes a heartbeat a minute over [from, from+d), each changed by
// edit when it is not nil. began is the start of the ossoak process.
func (w *jaLedger) minutes(p Plan, began, from time.Time, d time.Duration, edit func(at time.Time, s *Sample)) {
	w.t.Helper()
	for at := from; at.Before(from.Add(d)); at = at.Add(time.Minute) {
		s := jaBeat(p, began, at)
		if edit != nil {
			edit(at, &s)
		}
		w.write(rec(s))
	}
}

// jaRun finds the machine that judges the run's own budgets.
func jaRun(t *testing.T, j *Judge) *coreRun {
	t.Helper()
	for _, m := range j.machines {
		if run, ok := m.(*coreRun); ok {
			return run
		}
	}
	require.Fail(t, "the judge has no machine of the run")
	return nil
}

// jaSame fails unless two judges hold the same: their findings, their
// clocks, and the states of their machines and of their windows.
func jaSame(t *testing.T, want, got *Judge) {
	t.Helper()
	text := func(v any) string {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		return string(b)
	}
	require.Equal(t, text(want.Findings()), text(got.Findings()))
	require.Equal(t, text(want.Clock()), text(got.Clock()))
	require.Equal(t, text(want.core), text(got.core))
	require.Len(t, got.machines, len(want.machines))
	for i, m := range want.machines {
		require.Equal(t, text(m.state()), text(got.machines[i].state()), m.name())
	}
	require.Equal(t, want.Recovering(), got.Recovering())
}

func TestRejudgeSpansResumes(t *testing.T) {
	t.Parallel()
	p, w := jaPlan(), newJaLedger(t)
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
	w.mark(mark("run-start", t0))
	w.mark(mark("clock-start", t0))
	w.minutes(p, t0, t0, 30*time.Hour, func(at time.Time, s *Sample) {
		if since := at.Sub(t0); since >= 2*time.Hour && since < 2*time.Hour+2*time.Minute {
			s.Healthz, s.APIErr = false, "timeout"
		}
	})
	w.mark(mark("resume", at(30)))
	w.minutes(p, at(30), at(30), 30*time.Hour, nil)
	w.mark(mark("resume", at(60)))
	w.minutes(p, at(60), at(60), 20*time.Hour, nil)

	j, err := Rejudge(w.dir, p)
	require.NoError(t, err)
	c := j.Clock()
	// Each resume pauses the minute to the next heartbeat, and the last
	// heartbeat is a minute before the 80 hours.
	require.Equal(t, 80*time.Hour-3*time.Minute, c.Counted)
	require.Equal(t, []Span{
		{From: at(30).Add(-time.Minute), To: at(30), Why: "resume"}, {From: at(60).Add(-time.Minute), To: at(60), Why: "resume"},
	}, c.Pauses)
	findings := JaSeamOf(j).Findings()
	require.Len(t, findings, 1, "the finding of the first segment is kept")
	require.Equal(t, "api-down", findings[0].Bound)
	require.Equal(t, S1, findings[0].Severity)
	require.Equal(t, at(2), findings[0].At)
	require.Equal(t, 2.0, jaRun(t, j).s.Starts.Total, "the two resumes since the clock-start")
	require.False(t, j.Recovering())
	end, err := ScanLedger(w.dir, Position{}, func(Position, Record) error { return nil })
	require.NoError(t, err)
	require.Equal(t, end, j.Position())

	// A second run-start is a new run.
	w.mark(mark("run-start", at(80)))
	w.minutes(p, at(80), at(80), 10*time.Minute, nil)
	j, err = Rejudge(w.dir, p)
	require.NoError(t, err)
	require.Empty(t, JaSeamOf(j).Findings())
	require.Empty(t, j.Clock().Pauses)
	require.Equal(t, 9*time.Minute, j.Clock().Counted)
	require.Equal(t, 1.0, jaRun(t, j).s.Starts.Total)
}

// jaRich writes a ledger of 34 hours in which every rule of Task 11a meets
// something, with marks of other processes between the tool's records, one
// of them two minutes before hour 30. It returns the ledger and its plan.
func jaRich(t *testing.T) (*jaLedger, Plan) {
	t.Helper()
	p, w := jaPlan(), newJaLedger(t)
	at := func(h, m int) time.Time { return t0.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute) }
	within := func(now, from time.Time, d time.Duration) bool { return !now.Before(from) && now.Before(from.Add(d)) }
	restarts := SeriesKey("openstreamer_stream_restarts_total", map[string]string{"stream": "s-udp", "reason": "failure"})
	exits := SeriesKey("openstreamer_transcoder_exits_total", map[string]string{"stream": "abr-nv"})
	down := func(s *Sample, name, state string) {
		for i := range s.Streams {
			if s.Streams[i].Name == name {
				s.Streams[i].State, s.Streams[i].LastErr = state, "pipeline"
			}
		}
	}
	// The events of a failover that are written after the heartbeat of a
	// minute: the backup is active 25 s into the window, and the primary
	// again 50 s after its return.
	failover := func(now time.Time) {
		for _, begin := range []time.Time{at(3, 0), at(32, 0)} {
			switch now {
			case begin:
				w.write(rec(Event{At: now.Add(25 * time.Second), Row: "failover", Kind: "active-input", Streams: []string{"s-fo"}, Value: 1}))
			case begin.Add(3 * time.Minute):
				w.write(rec(Event{At: now.Add(50 * time.Second), Row: "failover", Kind: "active-input", Streams: []string{"s-fo"}}))
			}
		}
	}

	w.mark(mark("run-start", t0))
	began, units := t0, uint64(0)
	for now := t0; now.Before(at(34, 0)); now = now.Add(time.Minute) {
		switch now {
		case at(1, 0):
			w.mark(mark("clock-start", now))
		case at(2, 10):
			w.mark(rec(Mark{At: now, Kind: "grade", Finding: FindingID("stream-down", "s-udp", at(2, 0)), Reason: "tool-fault"}))
		case at(3, 0), at(32, 0):
			w.write(rec(Event{At: now, Row: "failover", Kind: "planned", Streams: []string{"s-fo", "s-vod"}, Window: 270 * time.Second}))
		case at(8, 0):
			w.write(mark("planned-restart", now))
		case at(12, 0):
			w.mark(mark("resume", now))
			began, units = now, 0
		case at(14, 0):
			w.write(rec(Event{At: now, Row: "in-vod", Kind: "source-exit", Streams: []string{"s-vod"}, Got: "exited"}))
		case at(29, 58):
			w.mark(mark("stop-clock", now))
		}
		if within(now, at(10, 0), 10*time.Minute) {
			continue // the tool wrote nothing
		}

		s := jaBeat(p, began, now)
		switch {
		case within(now, at(0, 20), 5*time.Minute), within(now, at(2, 0), 3*time.Minute):
			down(&s, "s-udp", "no_input")
		case within(now, at(8, 0), time.Minute), within(now, at(31, 0), 2*time.Minute):
			s.Healthz, s.APIErr, s.Streams, s.Metrics = false, "refused", nil, nil
		case within(now, at(16, 0), 10*time.Minute):
			s.Host.CPUBusy = 0.97
			if !now.Before(at(16, 3)) {
				down(&s, "s-fo", "backoff")
			}
		}
		if !now.Before(at(6, 0)) && s.Metrics != nil {
			s.Metrics[restarts] = 1
			down(&s, "s-udp", "running")
		}
		if !now.Before(at(6, 30)) && s.Metrics != nil {
			s.Metrics[exits] = 2
		}
		if !now.Before(at(8, 1)) {
			s.Server.Start, s.Server.PID = testStart+30000, 2000
			if s.Metrics != nil { // the new process counts from 0
				s.Metrics[restarts], s.Metrics[exits] = 0, 0
			}
		}
		if within(now, at(8, 1), 3*time.Minute) {
			down(&s, "abr-nv", "starting")
		}
		if !now.Before(at(20, 0)) {
			s.NRestarts = 1 // the unit started the server again
		}
		w.write(rec(s))
		failover(now)

		// Two players, which stand still for three reports at hour 5, and
		// one of them after its source's exit.
		if !within(now, at(5, 0), 3*time.Minute) {
			units += 30
		}
		w.write(rec(Progress{At: now, Row: "play-s-fo", Connected: true, Units: units}))
		vod := units
		if within(now, at(14, 0), 4*time.Minute) {
			vod = 1 // it reads again from the start
		}
		w.write(rec(Progress{At: now, Row: "play-s-vod", Connected: true, Units: vod + 7}))
	}
	return w, p
}

func TestJudgeCheckpointEqualsRejudge(t *testing.T) {
	t.Parallel()
	w, p := jaRich(t)
	whole, err := Rejudge(w.dir, p)
	require.NoError(t, err)

	// The ledger is what the test means it to be.
	bounds := map[string]int{}
	for _, f := range whole.Findings() {
		bounds[f.Bound]++
	}
	for _, id := range []string{
		"api-down", "failback", "restart-recovery", "server-restart", "stall", "stream-down", "stream-restart", "switch", "transcoder-exit",
	} {
		require.NotZero(t, bounds[id], "the ledger files no %s", id)
	}
	require.Contains(t, whole.Clock().StoppedBy, "stop-clock")
	require.Len(t, whole.Clock().Pauses, 2)

	// A judge that stops before hour 30, is written, read and fed the rest.
	stop, cut := errors.New("the checkpoint"), t0.Add(30*time.Hour)
	first := NewJudge(p)
	_, err = ScanLedger(w.dir, Position{}, func(pos Position, r Record) error {
		if !r.Time().Before(cut) {
			return stop
		}
		first.Feed(pos, r)
		return nil
	})
	require.ErrorIs(t, err, stop)
	b, err := json.Marshal(first)
	require.NoError(t, err)
	second, err := LoadJudge(p, b)
	require.NoError(t, err)
	jaSame(t, first, second)
	end, err := ScanLedger(w.dir, second.Position(), func(pos Position, r Record) error {
		second.Feed(pos, r)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, end, whole.Position())
	require.Equal(t, end, second.Position())
	jaSame(t, whole, second)
	again, err := json.Marshal(second)
	require.NoError(t, err)
	all, err := json.Marshal(whole)
	require.NoError(t, err)
	require.JSONEq(t, string(all), string(again))
}

func TestJudgeRunStartResets(t *testing.T) {
	p, w := jaPlan(), newJaLedger(t)
	hour := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
	bad := func(from time.Time) func(time.Time, *Sample) {
		return func(at time.Time, s *Sample) {
			if !at.Before(from) && at.Before(from.Add(3*time.Minute)) {
				s.Streams[1].State = "no_input"
			}
		}
	}
	w.mark(mark("run-start", t0))
	w.mark(mark("clock-start", t0))
	w.minutes(p, t0, t0, 2*time.Hour, bad(t0.Add(30*time.Minute)))
	w.mark(mark("planned-restart", hour(2).Add(-time.Minute)))
	// The second start is in the ledger and not in the index of marks.
	w.write(mark("run-start", hour(2)), mark("clock-start", hour(2)))
	w.minutes(p, hour(2), hour(2), 2*time.Hour, bad(hour(3)))

	from, err := Rejudge(w.dir, p)
	require.NoError(t, err)
	second := NewJudge(p)
	_, err = ScanLedger(w.dir, Position{}, func(pos Position, r Record) error {
		if !r.Time().Before(hour(2)) {
			second.Feed(pos, r)
		}
		return nil
	})
	require.NoError(t, err)
	jaSame(t, second, from)
	findings := JaSeamOf(from).Findings()
	require.Len(t, findings, 1)
	require.Equal(t, hour(3), findings[0].At)
	require.False(t, from.Recovering(), "the first run's restart is not this run's")
}

func TestRejudgeErrors(t *testing.T) {
	// No ledger at all.
	_, err := Rejudge(t.TempDir(), plan)
	require.ErrorContains(t, err, "soak: judge the ledger")

	// A ledger without an index is read from its start.
	w := newJaLedger(t)
	w.write(mark("run-start", t0), mark("clock-start", t0))
	w.minutes(jaPlan(), t0, t0, 5*time.Minute, nil)
	j, err := Rejudge(w.dir, jaPlan())
	require.NoError(t, err)
	require.Equal(t, 4*time.Minute, j.Clock().Counted)

	// An index that does not hold, and a line that is no record.
	marks := filepath.Join(w.dir, ledgerDir, ledgerMarks)
	require.NoError(t, os.WriteFile(marks, []byte(`{"pos":{"File":"20261215.jsonl","Offset":7},"mark":{"Kind":"run-start"}}`+"\n"), 0o600))
	_, err = Rejudge(w.dir, jaPlan())
	require.ErrorContains(t, err, "soak: judge the ledger")
	require.NoError(t, os.Remove(marks))
	require.NoError(t, os.WriteFile(filepath.Join(w.dir, ledgerDir, "20261216.jsonl"), []byte("{\n"), 0o600))
	_, err = Rejudge(w.dir, jaPlan())
	require.ErrorContains(t, err, "soak: judge the ledger")
}
