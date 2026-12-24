package soak

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// ForTestJoLeak feeds n operations of config-put, from a time on, of which
// each leaves some goroutines.
func ForTestJoLeak(n int, goroutines float64, from time.Time, feed func(Record)) {
	joOps(joPlan{row: "config-put", n: n, leaves: func(int) (float64, float64) { return goroutines, 0 }}, from, feed)
}

// joPlan says how joOps makes the operations of a row, i counting them from 0.
type joPlan struct {
	row string
	n   int
	// leaves is what operation i adds to the server's goroutines and FDs.
	leaves func(i int) (goroutines, fds float64)
	// states are of a toggle row: what operation i starts from and leaves.
	// nil: it alternates between "on/a" and "off/b".
	states func(i int) (from, to string)
	// edit changes the quiet beat before operation i, or the one after it.
	edit func(i int, after bool, s *Sample)
	// extra are records written 4 s before a quiet beat.
	extra func(i int, after bool, at time.Time) []Record
}

const (
	// joStep is between two operations: one starts 10 s after a quiet beat
	// and lasts 5 s, the next beat is too early for it, and the one after
	// that ends its unit.
	joStep = 3 * time.Minute
	joTook = 5 * time.Second
)

// joOps hands feed the operations of p from a time on, a whole minute, and
// their heartbeats: two a minute, of which the one that is not quiet shows
// other values, another stream and another session. It returns when the next
// operation's minute begins.
func joOps(p joPlan, from time.Time, feed func(Record)) time.Time {
	toggle := false
	if row, ok := RowByID(p.row); ok {
		toggle = row.Toggle
	}
	goroutines, fds := 900.0, 180.0
	beat := func(at time.Time) Sample {
		s := heartbeat(at)
		s.Metrics["go_goroutines"], s.Metrics["process_open_fds"] = goroutines, fds
		return s
	}
	for i := range p.n {
		begin := from.Add(time.Duration(i) * joStep)
		for m := range 3 {
			minute := begin.Add(time.Duration(m) * time.Minute)
			noise := beat(minute)
			noise.Metrics["go_goroutines"] += 50
			noise.Metrics["process_open_fds"] -= 20
			noise.Sessions["s-vod/dash"]++
			noise.Streams = append(noise.Streams, StreamState{Name: "soakrt-noise", State: "running", Runtime: true, Pinned: -1, InputKbps: 900})
			feed(rec(noise))

			at := minute.Add(20 * time.Second)
			quiet := beat(at)
			if m != 1 {
				if p.extra != nil {
					for _, r := range p.extra(i, m == 2, at.Add(-4*time.Second)) {
						feed(r)
					}
				}
				if p.edit != nil {
					p.edit(i, m == 2, &quiet)
				}
			}
			feed(rec(quiet))
			if m != 0 {
				continue
			}
			first := Event{At: at.Add(10 * time.Second), Row: p.row, Kind: "op"}
			last := Event{At: first.At.Add(joTook), Row: p.row, Kind: "op"}
			if toggle {
				states := p.states
				if states == nil {
					states = joAlternate
				}
				first.Expect, last.Got = states(i)
			}
			feed(rec(first))
			if p.leaves != nil {
				g, f := p.leaves(i)
				goroutines, fds = goroutines+g, fds+f
			}
			feed(rec(last))
		}
	}
	return from.Add(time.Duration(p.n) * joStep)
}

// joAlternate are the states of a toggle row whose edits all succeed.
func joAlternate(i int) (from, to string) {
	if i%2 == 0 {
		return "on/a", "off/b"
	}
	return "off/b", "on/a"
}

// joEach is one more goroutine for each operation.
func joEach(int) (goroutines, fds float64) { return 1, 0 }

// joHalf is one more FD for every second operation, the first among them.
func joHalf(i int) (goroutines, fds float64) { return 0, float64((i + 1) % 2) }

// joFirst applies edit to the beat after the operations before n.
func joFirst(n int, edit func(s *Sample)) func(int, bool, *Sample) {
	return func(i int, after bool, s *Sample) {
		if i < n && after {
			edit(s)
		}
	}
}

// joRuntime adds a runtime stream to a heartbeat.
func joRuntime(s *Sample) {
	s.Streams = append(s.Streams, StreamState{Name: "soakrt-c0", State: "running", Runtime: true, Pinned: -1, InputKbps: 900})
}

// joWindow is a planned window of s-rtp that is open for 8 s from a time.
func joWindow(at time.Time) Record {
	return rec(Event{At: at, Row: "failover", Kind: "planned", Streams: []string{"s-rtp"}, Window: 8 * time.Second})
}

// joCase is a case of op-leak, and what the machine makes of it.
type joCase struct {
	name string
	joPlan
	value   float64 // of the one finding, an S2; 0: there is none
	valid   int
	dropped map[string]int
}

// joCases are the cases, which run on a fakeEnv and through a judge.
func joCases() []joCase {
	wobble := func(i int) (float64, float64) { // the unit i has a delta of -2 to +2
		return float64(i%5 - 2), float64((i+2)%5 - 2)
	}
	window := func(atEnd bool) func(int, bool, time.Time) []Record {
		return func(_ int, after bool, at time.Time) []Record {
			if after == atEnd {
				return []Record{joWindow(at)}
			}
			return nil
		}
	}
	// The refused edit is the first of its unit, and leaves nothing.
	refused := func(i int) (string, string) {
		if i < 30 {
			return joAlternate(i)
		}
		if i == 30 {
			return "on/a", "on/a"
		}
		return joAlternate(i - 31)
	}
	refusedLeaves := func(i int) (float64, float64) {
		if i < 30 {
			return joHalf(i)
		}
		if i == 30 {
			return 0, 0
		}
		return joHalf(i - 31)
	}
	return []joCase{
		{name: "a goroutine for each", joPlan: joPlan{row: "config-put", n: 120, leaves: joEach}, value: 1, valid: 120},
		{name: "around 0", joPlan: joPlan{row: "config-put", n: 120, leaves: wobble}, valid: 120},
		{name: "99 operations", joPlan: joPlan{row: "config-put", n: 99, leaves: joEach}, valid: 99},
		{name: "100 operations", joPlan: joPlan{row: "config-put", n: 100, leaves: joEach}, value: 1, valid: 100},
		{name: "a median between two values", joPlan: joPlan{row: "config-put", n: 100, leaves: func(i int) (float64, float64) {
			return float64(i % 2), 0
		}}, valid: 100},
		{name: "sign-in", joPlan: joPlan{row: "sign-in", n: 100, leaves: joEach}, value: 1, valid: 100},
		{name: "restart-stream", joPlan: joPlan{row: "restart-stream", n: 100, leaves: joEach}, value: 1, valid: 100},
		{name: "edit-meta", joPlan: joPlan{row: "edit-meta", n: 100, leaves: joHalf, states: func(i int) (string, string) {
			return [2]string{"a", "b"}[i%2], [2]string{"b", "a"}[i%2]
		}}, value: 1, valid: 50},
		{name: "a toggle's two states differ", joPlan: joPlan{row: "edit-outputs", n: 101, leaves: func(i int) (float64, float64) {
			return 3 - 6*float64(i%2), 3 - 6*float64(i%2)
		}}, valid: 50},
		{name: "an FD for each toggle unit", joPlan: joPlan{row: "edit-outputs", n: 120, leaves: joHalf}, value: 1, valid: 60},
		{name: "a refused edit", joPlan: joPlan{row: "edit-outputs", n: 120, leaves: refusedLeaves, states: refused}, value: 1, valid: 15 + 1 + 44},
		{name: "from the other state", joPlan: joPlan{row: "edit-outputs", n: 120, leaves: joHalf, states: func(i int) (string, string) {
			return joAlternate(i + 1)
		}}, value: 1, valid: 60},
		{name: "streams", joPlan: joPlan{row: "session-kick", n: 120, leaves: func(int) (float64, float64) { return 2, 0 }, edit: joFirst(120, joRuntime)}, dropped: map[string]int{"streams": 120}},
		{name: "sessions", joPlan: joPlan{row: "session-kick", n: 120, leaves: func(int) (float64, float64) { return 2, 0 }, edit: joFirst(120, func(s *Sample) {
			s.Sessions["abr-sw/hls"]++
		})}, dropped: map[string]int{"sessions": 120}},
		{name: "window before", joPlan: joPlan{row: "session-kick", n: 120, leaves: joEach, extra: window(false)}, dropped: map[string]int{"window": 120}},
		{name: "window after", joPlan: joPlan{row: "session-kick", n: 120, leaves: joEach, extra: window(true)}, dropped: map[string]int{"window": 120}},
		{name: "unread", joPlan: joPlan{row: "session-kick", n: 120, leaves: joEach, edit: joFirst(120, func(s *Sample) {
			s.APIErr, s.Streams, s.Sessions = "timeout", nil, nil
		})}, dropped: map[string]int{"unread": 120}},
		{name: "110 valid of 150", joPlan: joPlan{row: "config-put", n: 150, leaves: joEach, edit: joFirst(40, joRuntime)}, value: 1, valid: 110, dropped: map[string]int{"streams": 40}},
		{name: "90 valid of 150", joPlan: joPlan{row: "config-put", n: 150, leaves: joEach, edit: joFirst(60, joRuntime)}, valid: 90, dropped: map[string]int{"streams": 60}},
		{name: "48 valid toggle units", joPlan: joPlan{row: "edit-outputs", n: 120, leaves: joHalf, edit: joFirst(24, joRuntime)}, valid: 48, dropped: map[string]int{"streams": 12}},
		{name: "50 valid toggle units", joPlan: joPlan{row: "edit-outputs", n: 124, leaves: joHalf, edit: joFirst(24, joRuntime)}, value: 1, valid: 50, dropped: map[string]int{"streams": 12}},
	}
}

// joMachine is a machine of its own on a fakeEnv, whose planned windows are
// those of the planned events that feed gets.
func joMachine() (e *fakeEnv, m *opLeakMachine, feed func(Record)) {
	e, m = newFakeEnv(), opLeakMachines(plan)[0].(*opLeakMachine)
	return e, m, func(r Record) {
		if ev := r.Event; ev != nil && ev.Kind == "planned" {
			for _, s := range ev.Streams {
				e.windows = append(e.windows, fakeWindow{kind: "planned", stream: s, from: ev.At, to: ev.At.Add(ev.Window)})
			}
		}
		e.feed(m, r)
	}
}

// joCheck holds a row's counts, and the findings of op-leak, to a case.
func (c joCase) joCheck(t *testing.T, m *opLeakMachine, findings []Finding) {
	t.Helper()
	all := m.s.Rows[c.row].count(func(int) bool { return true })
	want := c.dropped
	if want == nil {
		want = map[string]int{}
	}
	require.Equal(t, opLeakDay{Operations: c.n, Valid: c.valid, Dropped: want}, all)

	findings = slices.DeleteFunc(findings, func(f Finding) bool { return f.Bound != "op-leak" })
	if c.value == 0 {
		require.Empty(t, findings)
		return
	}
	require.Len(t, findings, 1)
	f := findings[0]
	require.Equal(t, c.row, f.Row)
	require.Equal(t, S2, f.Severity)
	require.Equal(t, c.value, f.Value)
	require.False(t, f.Calibration)
	require.False(t, f.Review)
	require.True(t, QuietBeat(f.At), "it starts at the record that graded it first")
	require.Greater(t, f.At.Sub(t0), 98*joStep)
}

func TestOpLeakMachine(t *testing.T) {
	for _, c := range joCases() {
		t.Run(c.name, func(t *testing.T) {
			e, m, feed := joMachine()
			joOps(c.joPlan, t0, feed)
			c.joCheck(t, m, e.findings())
		})
	}
}

// TestJudgeOpLeak runs the same cases through Judge.Feed, with the judge's
// own windows.
func TestJudgeOpLeak(t *testing.T) {
	t.Parallel()
	for _, c := range joCases() {
		t.Run(c.name, func(t *testing.T) {
			j := NewJudge(plan)
			feed := func(r Record) {
				p := j.Position()
				j.Feed(Position{File: "20261215.jsonl", Offset: p.Offset + 1}, r)
			}
			feed(mark("run-start", t0))
			feed(mark("clock-start", t0))
			joOps(c.joPlan, t0, feed)
			i := slices.IndexFunc(j.machines, func(m machine) bool { return m.name() == "op-leak" })
			c.joCheck(t, j.machines[i].(*opLeakMachine), j.Findings())
		})
	}
}

// TestOpLeakReasons: the first reason of the order is named when several
// apply, and an end that read nothing names no difference.
func TestOpLeakReasons(t *testing.T) {
	unread := func(s *Sample) { s.APIErr, s.Streams, s.Sessions = "timeout", nil, nil }
	session := func(s *Sample) { s.Sessions["s-vod/hls"]++ }
	metrics := func(s *Sample) { s.MetricsErr, s.Metrics = "timeout", nil }
	for _, tc := range []struct {
		name   string
		window bool // open at both beats
		edits  []func(s *Sample)
		want   string
	}{
		{"nothing", false, nil, ""},
		{"all but unread", true, []func(*Sample){joRuntime, session, metrics}, "streams"},
		{"sessions and window", true, []func(*Sample){session, metrics}, "sessions"},
		{"window and unread", true, []func(*Sample){unread}, "window"},
		{"no status", false, []func(*Sample){unread}, "unread"},
		{"no sessions", false, []func(*Sample){func(s *Sample) { s.Sessions = nil }}, "unread"},
		{"a refused heartbeat", false, []func(*Sample){func(s *Sample) { s.Streams, s.Sessions = nil, nil }}, "unread"},
		{"streams, no sessions", false, []func(*Sample){joRuntime, func(s *Sample) { s.Sessions = nil }}, "streams"},
		{"no metrics", false, []func(*Sample){metrics}, "unread"},
		{"a refused body", false, []func(*Sample){func(s *Sample) { s.MetricsErr = "parse" }}, "unread"},
		{"no FDs", false, []func(*Sample){func(s *Sample) { delete(s.Metrics, "process_open_fds") }}, "unread"},
	} {
		for _, atEnd := range []bool{false, true} {
			t.Run(tc.name+" "+strconv.FormatBool(atEnd), func(t *testing.T) {
				_, m, feed := joMachine()
				p := joPlan{row: "reload", n: 1, edit: func(_ int, after bool, s *Sample) {
					if after == atEnd {
						for _, edit := range tc.edits {
							edit(s)
						}
					}
				}}
				if tc.window {
					p.extra = func(_ int, _ bool, at time.Time) []Record { return []Record{joWindow(at)} }
				}
				joOps(p, t0, feed)
				want := opLeakDay{Day: 1, Operations: 1, Dropped: map[string]int{}}
				if tc.want == "" {
					want.Valid = 1
				} else {
					want.Dropped[tc.want] = 1
				}
				require.Equal(t, []opLeakDay{want}, m.s.Rows["reload"].Days)
			})
		}
	}
}

// joOp is an op event of a row, some time after t0.
func joOp(row string, after time.Duration, expect, got string) Record {
	return rec(Event{At: t0.Add(after), Row: row, Kind: "op", Expect: expect, Got: got})
}

// joBeat is a healthy quiet beat of a minute after t0.
func joBeat(minute int) Record {
	return rec(heartbeat(t0.Add(time.Duration(minute)*time.Minute + 20*time.Second)))
}

// joCount are a row's operations, and its valid and dropped units.
func (m *opLeakMachine) joCount(row string) [3]int {
	r := m.s.Rows[row]
	if r == nil {
		return [3]int{}
	}
	d := r.count(func(int) bool { return true })
	return [3]int{d.Operations, d.Valid, d.units() - d.Valid}
}

func TestOpLeakUnits(t *testing.T) {
	const s, m = time.Second, time.Minute
	count := func(row string, records ...Record) (*opLeakMachine, [3]int) {
		t.Helper()
		_, machine, feed := joMachine()
		for _, r := range records {
			feed(r)
		}
		return machine, machine.joCount(row)
	}

	// An end within 60 s before a quiet beat waits for the next one.
	records := []Record{joBeat(0), joOp("reload", 30*s, "", ""), joOp("reload", 21*s+m, "", ""), joBeat(2)}
	machine, got := count("reload", records...)
	require.Equal(t, [3]int{1, 0, 0}, got)
	require.Len(t, machine.s.Waiting, 1)
	_, got = count("reload", append(records, joBeat(3))...)
	require.Equal(t, [3]int{1, 1, 0}, got)
	records[2] = joOp("reload", 20*s+m, "", "")
	_, got = count("reload", records...)
	require.Equal(t, [3]int{1, 1, 0}, got, "60 s are enough")

	// No beat before the first operation; with a window at the other end that
	// is the reason.
	_, got = count("reload", joOp("reload", 0, "", ""), joOp("reload", 5*s, "", ""), joBeat(0), joBeat(1))
	require.Equal(t, [3]int{1, 0, 1}, got)
	machine, _ = count("reload", joOp("reload", 0, "", ""), joOp("reload", 5*s, "", ""), joWindow(t0.Add(78*s)), joBeat(1))
	require.Equal(t, map[string]int{"window": 1}, machine.s.Rows["reload"].Days[0].Dropped)

	// What is no operation of a row.
	_, got = count("churn-players", joBeat(0), joOp("churn-players", 25*s, "", "skipped"), joOp("churn-players", 85*s, "", "skipped"), joBeat(3))
	require.Zero(t, got)
	_, got = count("churn-players", joBeat(0), joOp("churn-players", 25*s, "", ""), joOp("churn-players", 30*s, "", "skipped"), joBeat(2))
	require.Zero(t, got, "it does not end the operation that runs")
	machine, _ = count("", joOp("out-srt", 0, "", ""), joOp("no-such-row", 0, "", ""), rec(Event{At: t0, Row: "reload", Kind: "hold", Got: "wrap"}))
	require.Empty(t, machine.s.Open)
	require.Empty(t, machine.s.Rows)

	// An end with a word, and one whose start is not known.
	_, got = count("runtime-churn", joOp("runtime-churn", 0, "reaped", "reaped"), joBeat(0),
		joOp("runtime-churn", 30*s, "", ""), joOp("runtime-churn", 4*m, "reaped", "reaped"), joBeat(5))
	require.Equal(t, [3]int{1, 1, 0}, got)

	// The operation that a killed ossoak left behind never ends: what comes
	// after the resume is a start.
	_, got = count("reload", joBeat(0), joOp("reload", 30*s, "", ""), mark("resume", t0.Add(2*m)), joBeat(3),
		joOp("reload", 3*m+30*s, "", ""), joOp("reload", 3*m+35*s, "", ""), joBeat(5))
	require.Equal(t, [3]int{1, 1, 0}, got)

	// The windows of conform-wrap run side by side, one for each target.
	wrap := func(after time.Duration, target string) Record {
		return rec(Event{At: t0.Add(after), Row: "conform-wrap", Kind: "op", Target: target})
	}
	wraps := []Record{joBeat(0), wrap(30*s, "out-srt"), wrap(31*s, "out-httpts"), wrap(150*s, "out-httpts"), wrap(151*s, "out-srt"), joBeat(4)}
	machine, _ = count("conform-wrap", wraps[:3]...)
	require.ElementsMatch(t, []string{"conform-wrap/out-srt", "conform-wrap/out-httpts"}, slices.Collect(maps.Keys(machine.s.Open)))
	machine, got = count("conform-wrap", wraps...)
	require.Equal(t, [3]int{2, 2, 0}, got)
	require.Empty(t, machine.s.Open)
}

// TestOpLeakToggles walks a toggle row through the states of its operations,
// one an entry, each from the state before it, and counts its units.
func TestOpLeakToggles(t *testing.T) {
	for _, tc := range []struct {
		name  string
		row   string
		walk  []string // the first state, then what each operation leaves
		valid int
	}{
		{"there and back", "edit-live", []string{"en", "vi", "en", "vi", "en"}, 2},
		{"refused at its start", "edit-live", []string{"en", "en", "vi", "en"}, 2},
		{"refused on the way", "edit-live", []string{"en", "vi", "vi", "vi", "en", "vi"}, 1},
		{"four states", "edit-rebuild", []string{"both/300", "video/300", "both/320", "video/320", "both/300", "video/300"}, 1},
		// The half of an edit that failed at the first operation leaves the
		// row on two states, neither of which is the first one.
		{"never back", "edit-outputs", []string{"on/a", "off/a", "on/b", "off/a", "on/b", "off/a", "on/b"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, m, feed := joMachine()
			joOps(joPlan{row: tc.row, n: len(tc.walk) - 1, states: func(i int) (string, string) { return tc.walk[i], tc.walk[i+1] }}, t0, feed)
			require.Equal(t, [3]int{len(tc.walk) - 1, tc.valid, 0}, m.joCount(tc.row))
		})
	}

	// A resume finds the other state, after an operation that never ended.
	_, m, feed := joMachine()
	joOps(joPlan{row: "edit-live", n: 1, states: func(int) (string, string) { return "en", "vi" }}, t0, feed)
	feed(mark("resume", t0.Add(3*time.Minute-time.Second))) // between two operations it changes nothing
	feed(joOp("edit-live", 3*time.Minute, "vi", ""))
	feed(mark("resume", t0.Add(5*time.Minute)))
	joOps(joPlan{row: "edit-live", n: 3, states: func(i int) (string, string) {
		return [4]string{"en", "vi", "en", "vi"}[i], [4]string{"vi", "en", "vi"}[i]
	}}, t0.Add(6*time.Minute), feed)
	require.Equal(t, 4, m.joCount("edit-live")[0], "the one that never ended is not counted")
	require.Equal(t, 1, m.joCount("edit-live")[1])

	// The same with the unit's first operation: the next one starts another.
	_, m, feed = joMachine()
	feed(joBeat(0))
	feed(joOp("edit-live", 30*time.Second, "en", ""))
	feed(mark("resume", t0.Add(2*time.Minute)))
	require.Empty(t, m.s.Open)

	// A start that does not name its state opens nothing.
	_, m, feed = joMachine()
	feed(joOp("edit-live", 0, "", ""))
	require.Empty(t, m.s.Open)
}

// TestOpLeakLateWindow: a pause is known at its end, and begins at the last
// heartbeat before it, which a unit may have as its first beat.
func TestOpLeakLateWindow(t *testing.T) {
	e, m, feed := joMachine()
	feed(joBeat(0))
	feed(joOp("reload", 30*time.Second, "", ""))
	feed(joOp("reload", 35*time.Second, "", ""))
	e.windows = []fakeWindow{{kind: "pause", from: t0.Add(20 * time.Second), to: t0.Add(4 * time.Minute)}}
	feed(joBeat(5))
	require.Equal(t, map[string]int{"window": 1}, m.s.Rows["reload"].Days[0].Dropped)
}

// TestOpLeakHolds: a leak is one finding while it holds, whatever hours it
// is graded in, and one that comes again is another.
func TestOpLeakHolds(t *testing.T) {
	e, m, feed := joMachine()
	next := joOps(joPlan{row: "config-put", n: 150, leaves: joEach}, t0, feed)
	require.Len(t, e.findings(), 1)
	require.Equal(t, 51, e.findings()[0].Count)
	first := e.findings()[0].At
	next = joOps(joPlan{row: "config-put", n: 160}, next, feed) // the median falls to 0
	require.Len(t, e.findings(), 1)
	require.True(t, m.s.Rows["config-put"].Since.IsZero())
	joOps(joPlan{row: "config-put", n: 40, leaves: joEach}, next, feed)
	require.Len(t, e.findings(), 2)
	require.Equal(t, first, e.findings()[0].At)
}

// TestOpLeakClockStart: a leak that was graded before the mark is a
// calibration finding, and one that still shows at it counts from there.
func TestOpLeakClockStart(t *testing.T) {
	e, m, feed := joMachine()
	e.c.Start = time.Time{}
	next := joOps(joPlan{row: "config-put", n: 110, leaves: joEach}, t0, feed)
	require.Len(t, e.findings(), 1)
	require.True(t, e.findings()[0].Calibration)
	feed(mark("clock-start", next))
	require.Len(t, e.findings(), 2)
	f := e.findings()[slices.IndexFunc(e.findings(), func(f Finding) bool { return !f.Calibration })]
	require.Equal(t, next, f.At)
	require.Equal(t, S2, f.Severity)
	require.Empty(t, m.tables(1)[1].Rows, "all of it was before the mark")
	require.Len(t, m.tables(0)[1].Rows, 1)

	// A clock that starts again counts its days from 1 again: those of the
	// clock before are before the mark too.
	e.c.Counted = 30 * time.Hour
	next = joOps(joPlan{row: "config-put", n: 3}, next, feed)
	require.Len(t, m.s.Rows["config-put"].Days, 2)
	feed(mark("clock-start", next))
	joOps(joPlan{row: "config-put", n: 2}, next, feed)
	require.Equal(t, "2", m.tables(1)[1].Rows[0][1])
	require.Equal(t, "113", m.tables(0)[1].Rows[0][1])

	// Under the floor there is nothing to grade at the mark.
	e, _, feed = joMachine()
	e.c.Start = time.Time{}
	feed(mark("clock-start", joOps(joPlan{row: "config-put", n: 99, leaves: joEach}, t0, feed)))
	require.Empty(t, e.findings())
}

// TestOpLeakCheckpoint writes and loads the state between any two records.
func TestOpLeakCheckpoint(t *testing.T) {
	p := joPlan{row: "edit-outputs", n: 120, leaves: joHalf, edit: joFirst(8, joRuntime)}
	e, m, feed := joMachine()
	joOps(p, t0, feed)

	e2, loaded, _ := joMachine()
	joOps(p, t0, func(r Record) {
		b, err := json.Marshal(loaded.state())
		require.NoError(t, err)
		loaded = opLeakMachines(plan)[0].(*opLeakMachine)
		require.NoError(t, json.Unmarshal(b, loaded.state()))
		e2.feed(loaded, r)
	})
	require.Len(t, e.findings(), 1)
	require.Equal(t, e.findings(), e2.findings())
	require.Equal(t, m.tables(1), loaded.tables(1))
}

// joTimed are the lines of the timetable of the rows that op-leak can judge
// in a run. The other rows of such a cadence record no start of an operation.
func joTimed(t *testing.T) []Cadence {
	t.Helper()
	quiet := []string{"churn-players", "conform-long", "console-read", "decode-probe", "docs"}
	var out []Cadence
	for _, c := range Timetable() {
		row, ok := RowByID(c.Row)
		require.True(t, ok, c.Row)
		if row.Kind == RowSchedule && opLeakTimed(row) && !slices.Contains(quiet, c.Row) {
			out = append(out, c)
		}
	}
	return out
}

// TestOpLeakTimed: the rows that a run gives enough units are those whose
// quiet beats TestTimetableQuietBeats holds the timetable to.
func TestOpLeakTimed(t *testing.T) {
	lines := joTimed(t)
	timed := make([]string, 0, len(lines))
	for _, c := range lines {
		timed = append(timed, c.Row)
	}
	require.ElementsMatch(t, []string{
		"config-put", "edit-live", "edit-meta", "edit-outputs", "reload", "restart-stream", "runtime-churn", "session-kick", "sign-in",
		"stream-churn", "template-rebuild",
	}, timed)
	wrap, _ := RowByID("conform-wrap")
	require.False(t, opLeakTimed(wrap), "it has no cadence")
}

// TestOpLeakHeld reads from the timetable which toggle rows leave another
// state behind in the units of a row, when no unit of it is without one.
func TestOpLeakHeld(t *testing.T) {
	const day = 24 * time.Hour
	starts := func(c Cadence) (out []time.Duration) {
		for at := c.Offset; at < 3*day; at += c.Every {
			out = append(out, at)
		}
		return out
	}
	timed, held := joTimed(t), map[string][]string{}
	for _, c := range timed {
		row, _ := RowByID(c.Row)
		all, bare := map[string]bool{}, false
		for i, at := range starts(c) {
			if at < day || at >= 2*day {
				continue
			}
			end := at + c.Length
			if row.Toggle { // from every operation, so in both pairings
				end += c.Every
			}
			before := at.Truncate(time.Minute) + 20*time.Second
			after := (end + opLeakSettle).Truncate(time.Minute) + 20*time.Second
			if after < end+opLeakSettle {
				after += time.Minute
			}
			require.Less(t, before, at, "%s %d", c.Row, i)
			odd := false
			for _, other := range timed {
				if o, _ := RowByID(other.Row); !o.Toggle || other.Row == c.Row {
					continue
				}
				inside := slices.DeleteFunc(starts(other), func(d time.Duration) bool { return d < before || d > after })
				if len(inside)%2 == 1 {
					all[other.Row], odd = true, true
				}
			}
			bare = bare || !odd
		}
		if !bare {
			held[c.Row] = slices.Sorted(maps.Keys(all))
		}
	}
	require.Equal(t, held, opLeakHeld)
}

func TestOpLeakWords(t *testing.T) {
	for _, why := range opLeakReasons {
		require.Contains(t, Words(), why)
	}
}

// joTables are the tables of a day, by their titles.
func joTables(t *testing.T, m machine, day int) map[string]Table {
	t.Helper()
	out := map[string]Table{}
	for _, table := range m.tables(day) {
		for _, row := range table.Rows {
			require.Len(t, row, len(table.Head), table.Title)
		}
		out[table.Title] = table
	}
	require.ElementsMatch(t, []string{"Leaks per operation", "Units of the day's operations"}, slices.Collect(maps.Keys(out)))
	return out
}

func TestJudgeOpLeakTables(t *testing.T) {
	const run, day = "Leaks per operation", "Units of the day's operations"
	e, m, feed := joMachine()
	for title, table := range joTables(t, m, 1) {
		require.Empty(t, table.Rows, title)
	}

	// Ten operations on the first day, two of them dropped; five on the
	// second, two of them dropped.
	next := joOps(joPlan{row: "config-put", n: 10, leaves: joEach, edit: joFirst(2, joRuntime)}, t0, feed)
	e.c.Counted = 24 * time.Hour
	joOps(joPlan{row: "config-put", n: 5, edit: func(i int, after bool, s *Sample) {
		switch {
		case after && i == 0:
			s.Sessions["s-vod/hls"]++
		case after && i == 1:
			s.MetricsErr = "timeout"
		}
	}}, next, feed)
	e.c.Counted = 30 * time.Hour
	feed(joBeat(1000))

	first, second := joTables(t, m, 1), joTables(t, m, 2)
	require.Equal(t, [][]string{{"config-put", "10", "8", "100", "2", "0", "0", "0", "1.0", "0.0", "20.000", "5.000", "-"}}, first[run].Rows)
	require.Equal(t, [][]string{{"config-put", "10", "8", "2", "0", "0", "0", "80", "-"}}, first[day].Rows)
	require.Equal(t, [][]string{{"config-put", "15", "11", "100", "2", "1", "0", "1", "1.0", "0.0", "13.333", "3.333", "-"}}, second[run].Rows)
	require.Equal(t, [][]string{{"config-put", "5", "3", "0", "1", "0", "1", "60", "tool defect"}}, second[day].Rows)
	require.Empty(t, joTables(t, m, 0)[run].Rows)

	// What was dropped before the clock-start is no defect of a counted day.
	before, uncounted, feedBefore := joMachine()
	before.c.Start = time.Time{}
	joOps(joPlan{row: "config-put", n: 2, edit: joFirst(2, joRuntime)}, t0, feedBefore)
	require.Equal(t, [][]string{{"config-put", "2", "0", "2", "0", "0", "0", "0", "-"}}, joTables(t, uncounted, 0)[day].Rows)

	// A last day of under 2 hours is part of the one before.
	e.c.Counted = 25 * time.Hour
	feed(joBeat(1003))
	require.Equal(t, [][]string{{"config-put", "15", "11", "2", "1", "0", "1", "73", "tool defect"}}, joTables(t, m, 1)[day].Rows)
	require.Equal(t, second[run].Rows, joTables(t, m, 1)[run].Rows)
}

// TestOpLeakTableRows: what a table says of a toggle row, of a row that no
// run can judge, and of one with no unit yet.
func TestOpLeakTableRows(t *testing.T) {
	_, m, feed := joMachine()
	next := joOps(joPlan{row: "edit-outputs", n: 2}, t0, feed)
	next = joOps(joPlan{row: "failover", n: 1, edit: joFirst(1, joRuntime)}, next, feed)
	joOps(joPlan{row: "template-rebuild", n: 1, states: func(int) (string, string) { return "10", "20" }}, next, feed)
	tables := joTables(t, m, 1)
	require.Equal(t, [][]string{
		{"edit-outputs", "2", "1", "50", "0", "0", "0", "0", "0.0", "0.0", "100.000", "25.000", "edit-live, edit-meta, template-rebuild"},
		{"failover", "1", "0", "100", "1", "0", "0", "0", "-", "-", "200.000", "50.000", "-"},
		{"template-rebuild", "1", "0", "50", "0", "0", "0", "0", "-", "-", "200.000", "50.000", "edit-live, edit-meta"},
	}, tables["Leaks per operation"].Rows)
	require.Equal(t, [][]string{
		{"edit-outputs", "2", "1", "0", "0", "0", "0", "100", "-"},
		{"failover", "1", "0", "1", "0", "0", "0", "0", "-"},
		{"template-rebuild", "1", "0", "0", "0", "0", "0", "-", "-"},
	}, tables["Units of the day's operations"].Rows)
}

// TestOpLeakTableOfRuns: a table names only the toggle rows that its run has.
func TestOpLeakTableOfRuns(t *testing.T) {
	want := map[string]map[string]string{
		"ladders":   {"edit-outputs": "edit-live, edit-meta", "edit-live": "-", "edit-meta": "edit-live", "sign-in": "edit-live", "config-put": "-"},
		"protocols": {"template-rebuild": "edit-meta", "edit-meta": "template-rebuild", "sign-in": "template-rebuild", "config-put": "-"},
	}
	for _, run := range Runs() {
		p := plan
		p.Streams = slices.DeleteFunc(slices.Clone(plan.Streams), func(s string) bool {
			return slices.Contains(run.Without, s) || s == "abr-nv" && !run.NVENC
		})
		e, m := newFakeEnv(), opLeakMachines(p)[0]
		for row := range want[run.ID] {
			r, _ := RowByID(row)
			require.True(t, p.Active(r), row)
			e.feed(m, joOp(row, 0, "a", ""), joOp(row, time.Second, "a", "a"))
		}
		got := map[string]string{}
		for _, cells := range joTables(t, m, 1)["Leaks per operation"].Rows {
			got[cells[0]] = cells[len(cells)-1]
		}
		require.Equal(t, want[run.ID], got, run.ID)
	}
}
