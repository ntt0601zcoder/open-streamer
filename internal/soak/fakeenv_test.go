package soak

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeEnv is a judgeEnv for the tests of one machine: it records what the
// machine files, and its clock and its windows are what the test sets. It
// applies no grade, no starvation and no source's exit, and stops no clock.
type fakeEnv struct {
	p Plan
	// c is the clock. newFakeEnv starts it at t0, and feed counts each
	// heartbeat after the first into Counted. A finding that starts before
	// c.Start, or while c.Start is zero, is a calibration finding.
	c       Clock
	windows []fakeWindow
	// growth is what grown answers for every process.
	growth []string

	now   time.Time // of the record being fed
	beats int
	filed map[string]*Finding
}

// fakeWindow is [from, to), in which bounds are excused.
type fakeWindow struct {
	kind     string // "planned", "restart" or "pause"
	stream   string // of a planned window
	from, to time.Time
	sameBoot bool // of a pause
}

var _ judgeEnv = (*fakeEnv)(nil)

// newFakeEnv has the plan with every stream, a clock-start at t0 and no
// window.
func newFakeEnv() *fakeEnv {
	return &fakeEnv{p: plan, c: Clock{Version: plan.Version, Start: t0}, filed: map[string]*Finding{}}
}

// feed hands records to a machine, as the judge does: a clock-start mark
// calls clockStart first.
func (e *fakeEnv) feed(m machine, records ...Record) {
	for _, r := range records {
		e.now = r.Time()
		if r.Sample != nil {
			if e.beats > 0 {
				e.c.Counted += SampleEvery
			}
			e.beats++
		}
		if r.Mark != nil && r.Mark.Kind == "clock-start" {
			e.c.Start, e.c.Counted = r.Mark.At, 0
			m.clockStart(e, r.Mark.At)
		}
		m.feed(e, r)
	}
}

// findings are what was filed, sorted by ID.
func (e *fakeEnv) findings() []Finding {
	out := make([]Finding, 0, len(e.filed))
	for _, f := range e.filed {
		out = append(out, *f)
	}
	slices.SortFunc(out, func(a, b Finding) int {
		if a.ID < b.ID {
			return -1
		}
		return 1
	})
	return out
}

func (e *fakeEnv) plan() Plan { return e.p }

func (e *fakeEnv) clock() Clock { return e.c }

func (e *fakeEnv) excused(bound, stream string, at time.Time) bool {
	return slices.ContainsFunc(e.windows, func(w fakeWindow) bool {
		if at.Before(w.from) || !at.Before(w.to) {
			return false
		}
		switch w.kind {
		case "planned":
			return (stream == "" || w.stream == stream) && slices.Contains(PlannedExcused(), bound)
		case "restart":
			return slices.Contains(RecoveryExcused(), bound)
		case "pause":
			return slices.Contains(PauseExcused(w.sameBoot), bound)
		}
		return false
	})
}

func (e *fakeEnv) spanExcused(stream string, from, to time.Time) bool {
	return len(e.spans(stream, from, to)) > 0
}

func (e *fakeEnv) spanOutside(stream string, from, to time.Time) time.Duration {
	out, at := time.Duration(0), from
	for _, w := range e.spans(stream, from, to) {
		if w.from.After(at) {
			out += w.from.Sub(at)
		}
		if w.to.After(at) {
			at = w.to
		}
	}
	if to.After(at) {
		out += to.Sub(at)
	}
	return out
}

// spans are the windows that excuse a span of stream and overlap [from, to),
// by their start.
func (e *fakeEnv) spans(stream string, from, to time.Time) []fakeWindow {
	var out []fakeWindow
	for _, w := range e.windows {
		mine := w.kind != "planned" || stream == "" || w.stream == stream
		if mine && w.from.Before(to) && from.Before(w.to) {
			out = append(out, w)
		}
	}
	slices.SortFunc(out, func(a, b fakeWindow) int { return a.from.Compare(b.from) })
	return out
}

func (e *fakeEnv) restartClosed() (at time.Time, ok bool) {
	for _, w := range e.windows {
		if w.kind == "restart" && !w.to.After(e.now) && w.to.After(at) {
			at, ok = w.to, true
		}
	}
	return at, ok
}

func (e *fakeEnv) grown(string, float64) []string { return e.growth }

func (e *fakeEnv) file(bound, row string, start time.Time, value float64) *Finding {
	return e.fileAs(bound, row, start, value, mustBound(bound).Grade(value))
}

func (e *fakeEnv) fileAs(bound, row string, start time.Time, value float64, sev Severity) *Finding {
	b := mustBound(bound)
	if sev == SeverityNone {
		return nil
	}
	id, calibration := FindingID(bound, row, start), e.c.Start.IsZero() || start.Before(e.c.Start)
	if calibration {
		id += ".cal"
	}
	f := e.filed[id]
	if f == nil {
		f = &Finding{ID: id, At: start, Row: row, Bound: bound, Calibration: calibration, Review: b.Review}
		if b.Review {
			f.Why = "review-bound"
		}
		e.filed[id] = f
	}
	f.End = e.now
	f.Count++
	if sev >= f.Severity {
		f.Severity, f.Value = sev, value
	}
	return f
}

// mustBound is a bound of the table: a machine that files another has a
// wrong ID.
func mustBound(id string) Bound {
	b, ok := BoundByID(id)
	if !ok {
		panic("no bound " + id)
	}
	return b
}

// fakeRule files a stall for each progress record whose player has no unit.
type fakeRule struct{ started int }

func (*fakeRule) name() string { return "fake" }

func (*fakeRule) feed(e judgeEnv, r Record) {
	if r.Progress != nil && r.Progress.Units == 0 {
		e.file("stall", r.Progress.Row, r.Progress.At, r.Progress.WrapIn)
	}
}

func (m *fakeRule) clockStart(judgeEnv, time.Time) { m.started++ }

func (*fakeRule) state() any { return &struct{}{} }

func (*fakeRule) tables(int) []Table { return nil }

func TestFakeEnv(t *testing.T) {
	e := newFakeEnv()
	require.Equal(t, plan, e.plan())

	// One finding with file, one with fileAs.
	e.now = t0.Add(time.Minute)
	f := e.file("stall", "out-rtsp", t0, 25)
	require.Equal(t, Finding{ID: FindingID("stall", "out-rtsp", t0), At: t0, End: e.now, Row: "out-rtsp", Bound: "stall", Severity: S2, Value: 25, Count: 1}, *f)
	require.Equal(t, S2, e.fileAs("log-volume", "heartbeat", t0, 3, S2).Severity)
	require.Len(t, e.findings(), 2)

	// Within one ID the severity only rises, whichever of the two is called.
	e.now = t0.Add(2 * time.Minute)
	require.Equal(t, S1, e.fileAs("stall", "out-rtsp", t0, 7, S1).Severity)
	f = e.file("stall", "out-rtsp", t0, 30)
	require.Equal(t, S1, f.Severity)
	require.Equal(t, 7.0, f.Value)
	require.Equal(t, 3, f.Count)
	require.Equal(t, e.now, f.End)
	before := *f
	require.Nil(t, e.file("stall", "out-rtsp", t0, 19))
	require.Equal(t, before, *f)
	require.Nil(t, e.file("stall", "out-rtmp", t0, 19))
	require.Len(t, e.findings(), 2)

	// Calibration and review.
	require.Equal(t, FindingID("pauses", "clock", t0.Add(-time.Hour))+".cal", e.file("pauses", "clock", t0.Add(-time.Hour), 11).ID)
	f = e.file("pauses", "clock", t0, 11)
	require.False(t, f.Calibration)
	require.True(t, f.Review)
	require.Equal(t, "review-bound", f.Why)
	e.c = Clock{Version: plan.Version} // before the clock-start
	f = e.file("stall", "out-srt", t0, 25)
	require.True(t, f.Calibration)
	require.Equal(t, FindingID("stall", "out-srt", t0)+".cal", f.ID)
	e.feed(&fakeRule{}, mark("clock-start", t0)) // the same again, after it
	f = e.file("stall", "out-srt", t0, 25)
	require.False(t, f.Calibration)
	require.Equal(t, FindingID("stall", "out-srt", t0), f.ID)
	require.Equal(t, 1, f.Count)
	require.Panics(t, func() { e.file("stalls", "out-rtsp", t0, 25) })
}

func TestFakeEnvWindows(t *testing.T) {
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	e := newFakeEnv()
	e.windows = []fakeWindow{{kind: "planned", stream: "s-rtp", from: at(100), to: at(200)}}
	require.True(t, e.excused("stall", "s-rtp", at(100)))
	require.True(t, e.excused("stall", "", at(150)))
	require.False(t, e.excused("stall", "s-rtp", at(200)))
	require.False(t, e.excused("stall", "s-rtp", at(99)))
	require.False(t, e.excused("stall", "s-udp", at(150)))
	require.False(t, e.excused("edit-outcome", "s-rtp", at(150)))
	require.True(t, e.spanExcused("s-rtp", at(0), at(101)))
	require.True(t, e.spanExcused("", at(199), at(300)))
	require.False(t, e.spanExcused("s-rtp", at(0), at(100)))
	require.False(t, e.spanExcused("s-rtp", at(200), at(300)))
	require.False(t, e.spanExcused("s-udp", at(0), at(300)))
	require.Equal(t, 30*time.Second, e.spanOutside("s-rtp", at(80), at(210)))
	require.Equal(t, 130*time.Second, e.spanOutside("s-udp", at(80), at(210)))

	// A union, not a sum.
	e.windows = append(e.windows, fakeWindow{kind: "pause", from: at(150), to: at(250), sameBoot: true}, fakeWindow{kind: "pause", from: at(160), to: at(170)})
	require.Equal(t, 30*time.Second, e.spanOutside("s-rtp", at(80), at(260)))
	require.True(t, e.excused("webhook-missing", "", at(220)))
	require.False(t, e.excused("transcoder-exit", "", at(220)))
	require.True(t, e.excused("transcoder-exit", "", at(165)), "after a reboot")
	require.False(t, e.excused("server-restart", "", at(165)))

	_, ok := e.restartClosed()
	require.False(t, ok)
	e.windows = []fakeWindow{{kind: "restart", from: at(0), to: at(60)}}
	require.True(t, e.excused("server-restart", "", at(30)))
	e.now = at(59)
	_, ok = e.restartClosed()
	require.False(t, ok)
	e.now = at(60)
	closed, ok := e.restartClosed()
	require.True(t, ok)
	require.Equal(t, at(60), closed)
}

func TestFakeEnvFeeds(t *testing.T) {
	e, m := newFakeEnv(), &fakeRule{}
	e.growth = []string{"rss-growth"}
	require.Equal(t, []string{"rss-growth"}, e.grown(testBoot, testStart))
	at := t0.Add(time.Hour)
	e.feed(m, rec(heartbeat(t0)), rec(heartbeat(t0.Add(SampleEvery))))
	require.Equal(t, SampleEvery, e.clock().Counted)
	e.feed(m, mark("clock-start", at), rec(Progress{At: at.Add(time.Second), Row: "out-srt", WrapIn: 120}))
	require.Equal(t, 1, m.started)
	require.Equal(t, at, e.clock().Start)
	require.Zero(t, e.clock().Counted)
	require.Len(t, e.findings(), 1)
	require.Equal(t, S1, e.findings()[0].Severity)
	require.Equal(t, at.Add(time.Second), e.findings()[0].End)
}
