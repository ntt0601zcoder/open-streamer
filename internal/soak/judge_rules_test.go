package soak

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"runtime/debug"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// jrMachines are the lane's machines as one, for a fakeEnv, whose clock
// counts each heartbeat that is fed to one machine.
type jrMachines []machine

func (jrMachines) name() string { return "rules" }

func (ms jrMachines) feed(e judgeEnv, r Record) {
	for _, m := range ms {
		m.feed(e, r)
	}
}

func (ms jrMachines) clockStart(e judgeEnv, at time.Time) {
	for _, m := range ms {
		m.clockStart(e, at)
	}
}

func (jrMachines) state() any { return nil }

func (ms jrMachines) tables(day int) []Table {
	out := make([]Table, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.tables(day)...)
	}
	return out
}

// jrRun is a synthetic run that starts at t0, whose records go to the lane's
// machines on a fakeEnv, or to a whole Judge.
type jrRun struct {
	t  *testing.T
	at time.Time // of the next heartbeat

	env      *fakeEnv
	machines jrMachines

	judge *Judge
	fed   int64
}

// jrNew returns a run that has read nothing.
func jrNew(t *testing.T, whole bool) *jrRun {
	r := &jrRun{t: t, at: t0}
	if whole {
		r.judge = NewJudge(plan)
	} else {
		r.env, r.machines = newFakeEnv(), ruleMachines(plan)
	}
	return r
}

// jrBoth runs a named test on a fakeEnv ("env") and through Judge.Feed ("feed"),
// from a run-start and a clock-start at t0.
func jrBoth(t *testing.T, name string, test func(r *jrRun)) {
	t.Helper()
	jrBothBefore(t, name, func(r *jrRun) {
		r.feed(mark("clock-start", r.at))
		test(r)
	})
}

// jrBothBefore is jrBoth without the clock-start.
func jrBothBefore(t *testing.T, name string, test func(r *jrRun)) {
	t.Helper()
	for half, whole := range map[string]bool{"env": false, "feed": true} {
		t.Run(name+"/"+half, func(t *testing.T) {
			defer jrCatch(t)
			r := jrNew(t, whole)
			if r.env != nil {
				r.env.c.Start = time.Time{}
			}
			r.feed(mark("run-start", r.at))
			test(r)
		})
	}
}

// jrCatch makes a panic the failure of its own test, so that the others
// still run.
func jrCatch(t *testing.T) {
	if p := recover(); p != nil {
		t.Fatalf("panic: %v\n%s", p, debug.Stack())
	}
}

func (r *jrRun) feed(records ...Record) {
	for _, rec := range records {
		if r.judge != nil {
			r.fed++
			r.judge.Feed(Position{File: "20261215.jsonl", Offset: r.fed}, rec)
			continue
		}
		r.env.feed(r.machines, rec)
	}
}

// beats feeds the heartbeats of d, each changed by the edits.
func (r *jrRun) beats(d time.Duration, edits ...func(*Sample)) {
	r.beatsWith(d, nil, edits...)
}

// beatsWith is beats, with a record after each heartbeat.
func (r *jrRun) beatsWith(d time.Duration, with func(at time.Time) any, edits ...func(*Sample)) {
	for end := r.at.Add(d); r.at.Before(end); r.at = r.at.Add(SampleEvery) {
		s := heartbeat(r.at)
		for _, edit := range edits {
			edit(&s)
		}
		r.feed(rec(s))
		if with != nil {
			r.feed(rec(with(r.at)))
		}
	}
}

// sparse feeds the heartbeats of d a minute apart, the most that is no pause,
// for the runs of a day.
func (r *jrRun) sparse(d time.Duration, edits ...func(*Sample)) {
	for end := r.at.Add(d); r.at.Before(end); r.at = r.at.Add(GapPause) {
		s := heartbeat(r.at)
		for _, edit := range edits {
			edit(&s)
		}
		r.feed(rec(s))
		if r.env != nil {
			r.env.c.Counted += GapPause - SampleEvery // the fakeEnv counts 10 s for each
		}
	}
}

// start starts the clock between two heartbeats.
func (r *jrRun) start() time.Time {
	at := r.at.Add(-SampleEvery / 2)
	r.feed(mark("clock-start", at))
	return at
}

// planned opens a planned window of a stream, from the next heartbeat on.
func (r *jrRun) planned(stream string, d time.Duration) {
	if r.judge != nil {
		r.feed(rec(Event{At: r.at, Row: "failover", Kind: "planned", Streams: []string{stream}, Window: d}))
		return
	}
	r.env.windows = append(r.env.windows, fakeWindow{kind: "planned", stream: stream, from: r.at, to: r.at.Add(d)})
}

// jrWaited is a player that no test here reads.
const jrWaited = "play-s-srtl"

// pause lets d pass with no heartbeat and resumes. The player waited reports
// before it and must not report in the 900 s after it: that keeps the
// recovery window open to its end.
func (r *jrRun) pause(d time.Duration, waited string) (from, closed time.Time) {
	from = r.at.Add(-SampleEvery)
	r.feed(rec(jrPlayer(waited, from)))
	r.at = r.at.Add(d)
	closed = r.at.Add(900 * time.Second)
	if r.env != nil {
		r.env.windows = append(r.env.windows, fakeWindow{kind: "pause", from: from, to: closed, sameBoot: true})
	}
	r.feed(mark("resume", r.at))
	return from, closed
}

// of are the findings of a bound.
func (r *jrRun) of(bound string) []Finding {
	all := []Finding{}
	if r.judge != nil {
		all = r.judge.Findings()
	} else {
		all = append(all, r.env.findings()...)
	}
	return slices.DeleteFunc(all, func(f Finding) bool { return f.Bound != bound })
}

func (r *jrRun) none(bound string, msg ...any) {
	r.t.Helper()
	require.Empty(r.t, r.of(bound), msg...)
}

// one is the one finding of a bound, with a row and a severity.
func (r *jrRun) one(bound, row string, sev Severity) Finding {
	r.t.Helper()
	of := r.of(bound)
	require.Len(r.t, of, 1, "the findings of %s", bound)
	require.Equal(r.t, row, of[0].Row)
	require.Equal(r.t, sev, of[0].Severity)
	return of[0]
}

// review asserts that a finding waits for a grade and does not stop the
// clock.
func (r *jrRun) review(f Finding) {
	r.t.Helper()
	require.True(r.t, f.Review)
	require.Equal(r.t, "review-bound", f.Why)
	if r.judge != nil {
		require.NotContains(r.t, r.judge.Clock().StoppedBy, f.ID)
	}
}

// table is the one table with a title, of a day.
func (r *jrRun) table(title string, day int) Table {
	r.t.Helper()
	var machines []machine = r.machines
	if r.judge != nil {
		machines = r.judge.machines
	}
	var out []Table
	for _, m := range machines {
		for _, table := range m.tables(day) {
			if table.Title == title {
				out = append(out, table)
			}
		}
	}
	require.Len(r.t, out, 1, title)
	return out[0]
}

// row is the row of a table of the first day, by its first cell.
func (r *jrRun) row(title, first string) []string {
	r.t.Helper()
	for _, row := range r.table(title, 1).Rows {
		if row[0] == first {
			return row
		}
	}
	return nil
}

// jrPlayer is a healthy report of a row at a time.
func jrPlayer(row string, at time.Time) Progress {
	return Progress{At: at, Row: row, Connected: true, Units: uint64(at.Sub(start).Seconds()), WrapIn: -1}
}

// jrPlaying makes the reports of a row, each changed by edit.
func jrPlaying(row string, edit func(*Progress)) func(time.Time) any {
	return func(at time.Time) any {
		p := jrPlayer(row, at)
		if edit != nil {
			edit(&p)
		}
		return p
	}
}

func jrStream(s *Sample, name string) *StreamState {
	i := slices.IndexFunc(s.Streams, func(st StreamState) bool { return st.Name == name })
	return &s.Streams[i]
}

// jrCounter sets a counter by its name and its labels.
func jrCounter(v float64, name string, labels map[string]string) func(*Sample) {
	return func(s *Sample) { s.Metrics[SeriesKey(name, labels)] = v }
}

func TestJudgeRulesHealthy(t *testing.T) {
	jrBoth(t, "three healthy hours", func(r *jrRun) {
		r.beatsWith(3*time.Hour, jrPlaying("out-rtsp", nil))
		for _, bound := range jrBounds {
			r.none(bound)
		}
	})
}

// jrBounds are the bounds that the lane files.
var jrBounds = []string{
	"conform", "conform-persist", "pts-jump", "children-extra", "rss", "fds", "events-dropped", "dvr-dropped",
	"packager-errors", "rung-gaps", "disk-free", "log-volume", "secret", "scan-blind", "sample-blind",
	"webhook-dropped", "feed-overflow", "session-mismatch", "metric-mismatch", "encoder-fallback",
	"nvenc-sessions", "drift-breaks", "console-heap", "console-down", "row-silent", "window-error",
	"player-reconnects", "player-lost", "output-resyncs", "tool-rss", "heartbeat-sparse",
}

func TestJudgeChildrenExtra(t *testing.T) {
	// over adds n children to those that the streams of the heartbeat have.
	over := func(n int) func(*Sample) {
		return func(s *Sample) {
			for range n {
				s.Children = append(s.Children, Proc{Name: "thumbnailer", PID: 2000 + len(s.Children)})
			}
		}
	}
	noChild := func(s *Sample) { s.Children = nil }
	// unread has the children and no status, which alone would make each of
	// them one too many.
	unread := func(s *Sample) { s.APIErr, s.Streams = "timeout", nil }
	const beat = SampleEvery
	for name, tc := range map[string]struct {
		run  func(r *jrRun)
		want Severity
	}{
		"one too many for 130 s":   {func(r *jrRun) { r.beats(13*beat, over(1)) }, S2},
		"three too many for 130 s": {func(r *jrRun) { r.beats(13*beat, over(3)) }, S1},
		"one too many for 110 s":   {func(r *jrRun) { r.beats(11*beat, over(1)) }, SeverityNone},
		"three too many for a moment of it": {func(r *jrRun) { // graded by its largest value
			r.beats(6*beat, over(1))
			r.beats(beat, over(3))
			r.beats(6*beat, over(1))
		}, S1},
		"three too many for a moment, then none too many": {func(r *jrRun) {
			r.beats(beat, over(3))
			r.beats(beat, over(0))
			r.beats(13*beat, over(1))
		}, S2},
		"three too many for a moment of a window": {func(r *jrRun) {
			r.beats(6*beat, over(1))
			r.planned("s-tpl", 6*beat)
			r.beats(6*beat, over(3))
			r.beats(7*beat, over(1))
		}, S2},
		"a break": {func(r *jrRun) {
			r.beats(11*beat, over(1))
			r.beats(beat, over(0))
			r.beats(11*beat, over(1))
		}, SeverityNone},
		"a planned window of any stream": {func(r *jrRun) {
			r.planned("s-tpl", 5*time.Minute)
			r.beats(5*time.Minute, over(1))
		}, SeverityNone},
		"a recovery window": {func(r *jrRun) {
			r.beats(time.Minute)
			r.pause(2*time.Minute, jrWaited)
			r.beats(5*time.Minute, over(3))
		}, SeverityNone},
		"unread between, too short": {func(r *jrRun) {
			r.beats(6*beat, over(1))
			r.beats(6*beat, unread)
			r.beats(6*beat, over(1))
		}, SeverityNone},
		"unread between, long enough": {func(r *jrRun) {
			r.beats(6*beat, over(1))
			r.beats(6*beat, unread, noChild)
			r.beats(7*beat, over(1))
		}, S2},
		"no PID between": {func(r *jrRun) {
			r.beats(6*beat, over(1))
			r.beats(6*beat, func(s *Sample) { s.Server, s.Children = Proc{}, nil })
			r.beats(7*beat, over(1))
		}, S2},
		"a thumbnailer with no PID": {func(r *jrRun) {
			r.beats(13*beat, over(0), func(s *Sample) { jrStream(s, "s-tpl").TranscoderPID = 0 })
		}, SeverityNone},
	} {
		jrBoth(t, name, func(r *jrRun) {
			r.beats(time.Minute)
			tc.run(r)
			if tc.want == SeverityNone {
				r.none("children-extra")
				return
			}
			f := r.one("children-extra", "children", tc.want)
			require.Equal(r.t, map[Severity]float64{S2: 1, S1: 3}[tc.want], f.Value)
			if name != "three too many for a moment, then none too many" {
				require.Equal(r.t, t0.Add(time.Minute), f.At)
			}
		})
	}
	jrBothBefore(t, "the clock-start cuts it in two", func(r *jrRun) {
		r.beats(beat, over(3))
		r.beats(8*beat, over(1))
		at := r.start()
		r.beats(8*beat, over(1))
		r.none("children-extra")
		r.beats(6*beat, over(1))
		f := r.one("children-extra", "children", S2) // what was largest before the mark is not its
		require.Equal(r.t, at, f.At)
		require.Equal(r.t, 1.0, f.Value)
	})
}

func TestJudgeHeartbeatSparse(t *testing.T) {
	t.Parallel()
	// beats feeds n heartbeats, step apart. The clock of the fakeEnv counts 10 s
	// for each, so the rest is added.
	beats := func(r *jrRun, n int, step time.Duration) {
		for range n {
			r.feed(rec(heartbeat(r.at)))
			r.at = r.at.Add(step)
			if r.env != nil {
				r.env.c.Counted += step - SampleEvery
			}
		}
	}
	jrBoth(t, "a thin hour", func(r *jrRun) {
		beats(r, 180, 20*time.Second)
		r.none("heartbeat-sparse", "the hour is not whole yet")
		beats(r, 2, SampleEvery)
		f := r.one("heartbeat-sparse", "heartbeat", S2)
		require.InDelta(r.t, 180, f.Value, 1)
		require.Equal(r.t, t0, f.At)
		r.review(f)
	})
	jrBoth(t, "330 in an hour, then a partial one of 100, then a pause", func(r *jrRun) {
		beats(r, 300, SampleEvery)
		beats(r, 30, 20*time.Second)
		beats(r, 100, SampleEvery)
		r.pause(2*time.Hour, jrWaited)
		beats(r, 300, SampleEvery)
		r.none("heartbeat-sparse")
	})
	t.Run("starved", func(t *testing.T) { // the clock's part, by hand: 30 starved minutes are no part of the hour
		r := jrNew(t, false)
		beats(r, 100, SampleEvery)
		for range 180 {
			beats(r, 1, SampleEvery)
			r.env.c.Counted -= SampleEvery
			r.env.c.Starved += SampleEvery
		}
		beats(r, 100, 26*time.Second)
		beats(r, 5, SampleEvery)
		require.InDelta(t, 200, r.one("heartbeat-sparse", "heartbeat", S2).Value, 3)
	})
	t.Run("minutes", func(t *testing.T) { // a clock that moves once a minute
		r := jrNew(t, false)
		for i := range 2 * 360 {
			r.feed(rec(heartbeat(r.at)))
			r.at = r.at.Add(SampleEvery)
			r.env.c.Counted = time.Duration(i/6) * time.Minute
		}
		r.none("heartbeat-sparse")
	})
}

func TestJudgePTSJumpAndWrapEvidence(t *testing.T) {
	jrBoth(t, "wraps, then jumps", func(r *jrRun) {
		r.beatsWith(time.Minute, jrPlaying("out-srt", func(p *Progress) { p.Wraps = 1 }))
		r.beatsWith(time.Minute, jrPlaying("out-srt", func(p *Progress) { p.Wraps = 2 }))
		r.none("pts-jump")
		r.planned("s-rtmp", time.Hour) // no window excuses a jump
		at := r.at
		r.beatsWith(time.Minute, jrPlaying("out-srt", func(p *Progress) { p.Wraps, p.Jumps = 2, 2 }))
		f := r.one("pts-jump", "out-srt", S2)
		require.Equal(r.t, 2.0, f.Value)
		require.Equal(r.t, at, f.At)
		require.Equal(r.t, 1, f.Count)
	})
}

func TestJudgeSecretS1(t *testing.T) {
	jrBoth(t, "found, and blind", func(r *jrRun) {
		r.beats(time.Minute)
		r.feed(rec(Scan{At: r.at, Where: "journal", Kinds: map[string]int{"secret": 0}}))
		r.none("secret")
		r.feed(rec(Scan{At: r.at, Where: "journal", Kinds: map[string]int{"home-path": 1, "secret": 2}}))
		require.Equal(r.t, 3.0, r.one("secret", "secret-scan", S1).Value)
		r.none("scan-blind")
		r.feed(rec(Scan{At: r.at, Where: "journal", Blind: true}))
		r.one("scan-blind", "secret-scan", S2)
	})
	jrBoth(t, "in a recovery window a scan may be blind, and may find", func(r *jrRun) {
		r.beats(time.Minute)
		r.pause(2*time.Minute, jrWaited)
		r.beats(time.Minute)
		r.feed(rec(Scan{At: r.at, Where: "journal", Blind: true, Kinds: map[string]int{"secret": 1}}))
		r.none("scan-blind")
		r.one("secret", "secret-scan", S1)
	})
}

func TestJudgeGuardRecordIsSecret(t *testing.T) {
	jrBoth(t, "a guard record", func(r *jrRun) {
		r.beats(time.Minute)
		r.feed(rec(GuardHit{At: r.at, Record: "sample", Kinds: []string{"secret"}}))
		// The sample beside it has lost what could hold the text.
		r.beats(20*time.Minute, func(s *Sample) { s.Metrics, s.Streams, s.Children = nil, nil, nil })
		r.one("secret", "secret-scan", S1)
		for _, bound := range jrBounds {
			if bound != "secret" {
				r.none(bound)
			}
		}
		if r.judge != nil {
			require.Empty(r.t, r.judge.Clock().Pauses)
		}
	})
}

func TestJudgeRowSilentHeartbeatTime(t *testing.T) {
	jrBoth(t, "an output row", func(r *jrRun) {
		r.beatsWith(time.Minute, jrPlaying("out-rtsp", nil))
		at := r.at
		r.beats(2 * SampleEvery)
		r.none("row-silent")
		r.beats(SampleEvery)
		f := r.one("row-silent", "out-rtsp", S2)
		require.Equal(r.t, at, f.At)
		r.beats(time.Minute)
		require.Equal(r.t, 8.0, r.one("row-silent", "out-rtsp", S2).Value)
		r.beatsWith(time.Minute, jrPlaying("out-rtsp", nil))
		r.beats(2 * SampleEvery)
		require.Equal(r.t, f.At, r.one("row-silent", "out-rtsp", S2).At, "it ended with the next record")
	})
	jrBoth(t, "a pause, and its recovery window", func(r *jrRun) {
		r.beatsWith(time.Minute, jrPlaying("out-rtsp", nil))
		_, closed := r.pause(30*time.Second, "out-rtsp")
		r.beats(closed.Sub(r.at) + 2*SampleEvery)
		r.none("row-silent")
		r.beats(SampleEvery)
		require.Equal(r.t, closed, r.one("row-silent", "out-rtsp", S2).At)
	})
	jrBoth(t, "reports that come a moment before and after their heartbeat", func(r *jrRun) {
		r.beats(SampleEvery)
		for i := range 60 {
			late := time.Duration(i%2) * 20 * time.Millisecond
			report := jrPlayer("out-rtsp", r.at.Add(late-SampleEvery-10*time.Millisecond))
			if late == 0 {
				r.feed(rec(report))
				r.beats(SampleEvery)
			} else {
				r.beats(SampleEvery)
				r.feed(rec(report))
			}
		}
		r.none("row-silent")
	})
	jrBoth(t, "a schedule row", func(r *jrRun) {
		r.none("row-silent")
		for range 5 {
			r.beats(time.Minute)
			r.feed(rec(Event{At: r.at, Row: "churn-players", Kind: "op", Got: "skipped"}))
		}
		r.none("row-silent")
		at := r.at
		r.beats(2 * time.Minute)
		r.none("row-silent")
		r.beats(SampleEvery)
		require.Equal(r.t, at, r.one("row-silent", "churn-players", S2).At)
	})
	jrBoth(t, "a hold is a record", func(r *jrRun) {
		r.feed(rec(Event{At: r.at, Row: "config-put", Kind: "op"}))
		r.beats(15 * time.Minute)
		r.feed(rec(Event{At: r.at, Row: "config-put", Kind: "hold", Got: "wrap", Value: 60}))
		r.beats(15 * time.Minute)
		r.none("row-silent")
		r.beats(6 * time.Minute)
		r.one("row-silent", "config-put", S2)
	})
	jrBoth(t, "a window is a record of the row that ran it, never of the player's", func(r *jrRun) {
		r.feed(rec(jrPlayer("out-rtsp", r.at)), rec(Window{At: r.at, Row: "out-rtsp"}))
		r.beatsWith(time.Minute, func(at time.Time) any { return Window{At: at, Row: "out-rtsp"} })
		r.one("row-silent", "out-rtsp", S2)
	})
	jrBothBefore(t, "the clock-start cuts a silence in two", func(r *jrRun) {
		r.feed(rec(jrPlayer("out-rtsp", r.at)))
		r.beats(5 * time.Minute)
		require.True(r.t, r.one("row-silent", "out-rtsp", S2).Calibration)
		at := r.start()
		r.beats(5 * time.Minute)
		of := r.of("row-silent")
		require.Len(r.t, of, 2)
		require.Equal(r.t, []bool{false, true}, []bool{of[0].Calibration, of[1].Calibration})
		require.Equal(r.t, at, of[0].At)
	})
}

func TestJudgeWindowError(t *testing.T) {
	jrBoth(t, "windows in a row, by row", func(r *jrRun) {
		window := func(row, err string) {
			r.beats(time.Minute)
			r.feed(rec(Window{At: r.at.Add(-20 * time.Second), Dur: 15 * time.Second, Row: row, Err: err}))
		}
		first := r.at.Add(40 * time.Second)
		window("out-srt", "timeout")
		window("out-rtmp", "timeout")
		r.none("window-error", "one of each row")
		window("out-srt", "eof")
		f := r.one("window-error", "out-srt", S2)
		require.Equal(r.t, first, f.At)
		for range 3 {
			window("out-srt", "eof")
		}
		r.one("window-error", "out-srt", S2)
		window("out-srt", "eof")
		require.Equal(r.t, 6.0, r.one("window-error", "out-srt", S1).Value)
	})
	jrBoth(t, "a planned window, and a clean one", func(r *jrRun) {
		window := func(err string) {
			r.beats(time.Minute)
			r.feed(rec(Window{At: r.at.Add(-20 * time.Second), Dur: 15 * time.Second, Row: "play-s-udp", Err: err}))
		}
		window("timeout")
		r.planned("s-udp", time.Minute)
		window("timeout") // counts nothing
		r.none("window-error")
		r.beats(time.Minute)
		window("") // resets
		window("timeout")
		r.none("window-error")
		r.planned("s-udp", time.Minute)
		window("") // so does a clean one that is excused
		r.beats(time.Minute)
		window("timeout")
		r.none("window-error")
	})
	jrBothBefore(t, "the clock-start starts the counts again", func(r *jrRun) {
		window := func() {
			r.beats(time.Minute)
			r.feed(rec(Window{At: r.at.Add(-20 * time.Second), Dur: 15 * time.Second, Row: "play-s-udp", Err: "eof", Rules: map[string]int{"gap": 1}}))
		}
		window()
		r.start()
		window()
		r.none("window-error")
		window()
		r.none("conform-persist")
		require.False(r.t, r.one("window-error", "play-s-udp", S2).Calibration)
	})
	jrBoth(t, "the hourly read of the recording", func(r *jrRun) {
		read := func(err string) {
			r.sparse(time.Hour)
			r.feed(rec(Window{At: r.at.Add(-20 * time.Second), Dur: 5 * time.Second, Row: "dvr", Err: err, Frames: 15000, Resets: 1}))
		}
		read("")
		read("http-4xx")
		read("")
		r.none("window-error")
		read("http-4xx")
		read("http-4xx")
		r.one("window-error", "dvr", S2)
	})
}

func TestJudgeConform(t *testing.T) {
	jrBoth(t, "the violations of a window, and a rule that persists", func(r *jrRun) {
		window := func(err string, rules map[string]int) {
			r.beats(time.Minute)
			r.feed(rec(Window{At: r.at.Add(-20 * time.Second), Dur: 15 * time.Second, Row: "play-s-udp", Err: err, Rules: rules}))
		}
		window("", map[string]int{"gap": 0})
		r.none("conform")
		window("", map[string]int{"gap": 2, "overlap": 1})
		f := r.one("conform", "play-s-udp", S2)
		require.Equal(r.t, 3.0, f.Value)
		require.Equal(r.t, "gap overlap", f.Text)
		first := f.At
		window("timeout", nil) // it read nothing, and ends no streak
		window("", map[string]int{"gap": 1})
		r.none("conform-persist")
		r.planned("s-udp", time.Minute)
		window("", map[string]int{"gap": 1}) // nor does one that is excused, and it counts nothing
		r.none("conform-persist")
		r.beats(time.Minute)
		window("", map[string]int{"gap": 1})
		f = r.one("conform-persist", "play-s-udp", S1)
		require.Equal(r.t, "gap", f.Text)
		require.Equal(r.t, first, f.At)
		require.Equal(r.t, []string{"play-s-udp", "6", "1", "1", "5", "gap 4, overlap 1"}, r.row(ruleTitleConform, "play-s-udp"))
	})
	jrBoth(t, "two rules that persist share a finding", func(r *jrRun) {
		for _, rules := range []map[string]int{{"overlap": 1}, {"overlap": 1, "gap": 1}, {"overlap": 1, "gap": 1}, {"overlap": 1, "gap": 1}, {"overlap": 1}} {
			r.beats(time.Minute)
			r.feed(rec(Window{At: r.at, Row: "play-s-udp", Rules: rules}))
		}
		require.Equal(r.t, "gap overlap", r.one("conform-persist", "play-s-udp", S1).Text)
	})
	jrBoth(t, "three rules in turn are no streak", func(r *jrRun) {
		for i := range 9 {
			r.beats(time.Minute)
			r.feed(rec(Window{At: r.at, Row: "play-s-udp", Rules: map[string]int{fmt.Sprint(i % 3): 1}}))
		}
		r.none("conform-persist")
	})
}

func TestJudgeWindowSpan(t *testing.T) {
	broken := func(row string, at time.Time, dur time.Duration) Record {
		return rec(Window{At: at, Dur: dur, Row: row, Rules: map[string]int{"gap": 1}, Frames: 700})
	}
	jrBoth(t, "over the start of a planned window", func(r *jrRun) {
		r.beats(5 * time.Minute)
		at := r.at
		r.planned("s-fo", 4*time.Minute+30*time.Second)
		r.beats(2 * time.Minute)
		r.feed(broken("play-s-fo", at.Add(-5*time.Second), 120*time.Second))
		r.none("conform")
		r.feed(broken("play-s-fo", at.Add(-121*time.Second), 120*time.Second))
		r.one("conform", "play-s-fo", S2)
	})
	jrBoth(t, "over a suspend, and after its recovery window", func(r *jrRun) {
		r.beats(5 * time.Minute)
		from, closed := r.pause(2*time.Minute, jrWaited)
		r.beats(time.Minute)
		r.feed(broken("out-srt", from.Add(-5*time.Second), 135*time.Second))
		r.beats(closed.Sub(r.at) - time.Minute)
		r.feed(broken("out-srt", r.at.Add(-15*time.Second), 15*time.Second))
		r.none("conform")
		r.beats(2 * time.Minute)
		r.feed(broken("out-srt", closed.Add(time.Second), 15*time.Second))
		r.one("conform", "out-srt", S2)
	})
	jrBoth(t, "the recording's read is judged by when it reads", func(r *jrRun) {
		r.planned("s-fo", 4*time.Minute+30*time.Second)
		r.beats(2 * time.Minute)
		r.feed(broken("dvr", r.at.Add(-10*time.Second), 5*time.Second))
		r.none("conform")
		r.beats(10*time.Minute + 30*time.Second)
		r.feed(broken("dvr", r.at.Add(-10*time.Second), 5*time.Second))
		r.one("conform", "dvr", S2)
	})
}

func TestJudgeConsoleDown(t *testing.T) {
	jrBoth(t, "the Dashboard not shown", func(r *jrRun) {
		tab := func(ok bool, err string) {
			r.beats(time.Minute)
			r.feed(rec(ConsoleTab{At: r.at.Add(-time.Second), OK: ok, Err: err, Heap: 40e6}))
		}
		tab(true, "")
		r.planned("s-vod", time.Minute)
		tab(false, "timeout")
		r.beats(time.Minute)
		tab(false, "stopped")
		r.none("console-down")
		first := r.at.Add(time.Minute - time.Second)
		tab(false, "timeout")
		require.Equal(r.t, first, r.one("console-down", "console-tab", S2).At)
		tab(false, "timeout")
		tab(true, "")
		tab(false, "timeout")
		r.one("console-down", "console-tab", S2)
		tab(false, "timeout")
		tab(false, "timeout")
		require.Equal(r.t, 3.0, slices.MaxFunc(r.of("console-down"), func(a, b Finding) int { return int(a.Value - b.Value) }).Value)
	})
	jrBothBefore(t, "the clock-start starts the count again", func(r *jrRun) {
		down := func() {
			r.beats(time.Minute)
			r.feed(rec(ConsoleTab{At: r.at.Add(-time.Second), Err: "timeout"}))
		}
		down()
		down()
		r.start()
		down()
		of := r.of("console-down")
		require.Len(r.t, of, 2)
		f := of[slices.IndexFunc(of, func(f Finding) bool { return !f.Calibration })]
		require.Equal(r.t, 1.0, f.Value)
	})
}

func TestJudgeConsoleHeap(t *testing.T) {
	t.Parallel()
	// tabs feeds samples of the heaps, in MB, 10 min apart.
	tabs := func(r *jrRun, heaps ...uint64) {
		for _, mb := range heaps {
			r.beats(10 * time.Minute)
			r.feed(rec(ConsoleTab{At: r.at.Add(-time.Second), OK: true, Heap: mb * 1e6}))
		}
	}
	first := []uint64{40, 160, 38, 42, 20, 40} // a median of 40
	jrBoth(t, "the median of the last hour", func(r *jrRun) {
		tabs(r, first...)
		tabs(r, 59, 59, 59, 59, 59, 59)
		tabs(r, 400, 400, 59, 59, 59, 59) // two samples before a garbage collection
		r.none("console-heap")
		tabs(r, 60, 60, 60)
		r.none("console-heap", "the median is 59.5")
		at := r.at.Add(10*time.Minute - time.Second)
		tabs(r, 60)
		f := r.one("console-heap", "console-tab", S2)
		require.Equal(r.t, 1.5, f.Value)
		require.Equal(r.t, at, f.At)
	})
	jrBoth(t, "one low sample in each hour", func(r *jrRun) {
		tabs(r, first...)
		for range 2 {
			tabs(r, 130, 130, 41, 130, 130, 130)
		}
		of := r.of("console-heap")
		require.Equal(r.t, 3.25, slices.MaxFunc(of, func(a, b Finding) int { return cmp.Compare(a.Value, b.Value) }).Value)
		require.True(r.t, slices.ContainsFunc(of, func(f Finding) bool { return f.Severity == S1 }))
	})
	jrBoth(t, "the last hour before the tab stops", func(r *jrRun) {
		tabs(r, first...)
		tabs(r, 40, 40, 40)
		tabs(r, 60, 60, 60, 60)
		r.feed(rec(ConsoleTab{At: r.at, OK: true, Err: "stopped"}))
		r.one("console-heap", "console-tab", S2)
	})
	jrBoth(t, "one sample after a day without", func(r *jrRun) {
		tabs(r, first...)
		tabs(r, 40, 40, 40, 40, 40, 40)
		r.sparse(24 * time.Hour)
		tabs(r, 160)
		r.none("console-heap")
	})
	jrBothBefore(t, "still there at the clock-start", func(r *jrRun) {
		tabs(r, first...)
		tabs(r, 70, 70, 70, 70, 70, 70)
		require.True(r.t, r.one("console-heap", "console-tab", S2).Calibration)
		r.start()
		tabs(r, 70)
		of := r.of("console-heap")
		require.Len(r.t, of, 2)
		require.NotEqual(r.t, of[0].Calibration, of[1].Calibration)
	})
	jrBoth(t, "another tab is another page", func(r *jrRun) {
		for i := range 20 {
			r.beats(10 * time.Minute)
			heap := uint64(40e6)
			if i > 10 {
				heap = 200e6
			}
			r.feed(rec(ConsoleTab{At: r.at, OK: i != 10, Err: map[bool]string{true: "stopped"}[i == 10], Heap: heap}))
		}
		r.none("console-heap")
		r.none("console-down")
	})
}

func TestJudgeConsoleTabSilent(t *testing.T) {
	t.Parallel()
	jrBoth(t, "no stopped line before it", func(r *jrRun) {
		r.beats(2 * time.Hour)
		for range 3 {
			r.beats(10 * time.Minute)
			r.feed(rec(ConsoleTab{At: r.at, OK: true, Heap: 40e6}))
		}
		at := r.at
		r.beats(20 * time.Minute)
		r.none("row-silent")
		r.beats(5 * time.Minute)
		require.Equal(r.t, at, r.one("row-silent", "console-tab", S2).At)
	})
	jrBoth(t, "stopped, and started again", func(r *jrRun) {
		tab := func(ok bool, err string) { r.feed(rec(ConsoleTab{At: r.at, OK: ok, Err: err, Heap: 40e6})) }
		r.beats(2 * time.Hour)
		for range 6 {
			tab(true, "")
			r.beats(10 * time.Minute)
		}
		r.none("row-silent")
		tab(false, "stopped")
		r.beats(time.Hour)
		r.none("row-silent")
		r.none("console-down")
		r.none("console-heap")
		tab(true, "")
		at := r.at
		r.beats(25 * time.Minute)
		require.Equal(r.t, at, r.one("row-silent", "console-tab", S2).At)
	})
}

func TestJudgeLogSuppressed(t *testing.T) {
	suppressed := func(n int64) func(*Sample) { return func(s *Sample) { s.LogSuppressed = n } }
	jrBoth(t, "two amounts", func(r *jrRun) {
		r.beats(time.Minute)
		r.beats(SampleEvery, suppressed(3))
		f := r.one("log-volume", "heartbeat", S2)
		require.Equal(r.t, 3.0, f.Value)
		require.Equal(r.t, 1, f.Count)
		r.beats(SampleEvery, suppressed(3)) // an amount, never a running total
		f = r.one("log-volume", "heartbeat", S2)
		require.Equal(r.t, 3.0, f.Value)
		require.Equal(r.t, 2, f.Count)
		r.beats(time.Minute)
		require.Equal(r.t, 2, r.one("log-volume", "heartbeat", S2).Count)
	})
}

func TestJudgeLogVolume(t *testing.T) {
	t.Parallel()
	jrBoth(t, "by the counted day", func(r *jrRun) {
		mb := func(n int64) { r.beats(SampleEvery, func(s *Sample) { s.LogBytes = n * 1e6 }) }
		mb(90)
		r.sparse(24 * time.Hour)
		mb(90)
		r.none("log-volume")
		at := r.at
		mb(10)
		require.Equal(r.t, at, r.one("log-volume", "process", S2).At)
		mb(900)
		require.InDelta(r.t, 1000, r.one("log-volume", "process", S1).Value, 1)
	})
}

func TestJudgeSessionsIgnoreForeignSessions(t *testing.T) {
	jrBoth(t, "an hour of them", func(r *jrRun) {
		foreign := func(s *Sample) {
			for key, n := range map[string]int{"s-udp/httpts": 1, "abr-sw/hls": 1, "s-vod/hls": 5, "s-rtp/dash": 2} {
				stream, output := cutKey(key)
				s.Sessions[key] += n
				s.Metrics[SeriesKey("openstreamer_stream_sessions", map[string]string{"stream": stream, "output": output})] = float64(s.Sessions[key])
			}
		}
		r.beatsWith(time.Hour, jrPlaying("out-push", nil), foreign)
		for _, p := range Players(plan) {
			r.feed(rec(jrPlayer(p.Row, r.at)))
		}
		r.beats(20*time.Minute, foreign)
		r.none("session-mismatch")
		r.none("metric-mismatch")
	})
}

func TestJudgeSessionsMissingPlayer(t *testing.T) {
	missing := func(s *Sample) {
		delete(s.Sessions, "s-rtmp/rtsp")
		delete(s.Metrics, SeriesKey("openstreamer_stream_sessions", map[string]string{"stream": "s-rtmp", "output": "rtsp"}))
	}
	connected := jrPlaying("out-rtsp", nil)
	for name, tc := range map[string]struct {
		run  func(r *jrRun)
		want bool
	}{
		"11 min": {func(r *jrRun) { r.beatsWith(11*time.Minute, connected, missing) }, true},
		"9 min":  {func(r *jrRun) { r.beatsWith(9*time.Minute, connected, missing) }, false},
		"9 min twice": {func(r *jrRun) {
			r.beatsWith(9*time.Minute, connected, missing)
			r.beatsWith(SampleEvery, connected)
			r.beatsWith(9*time.Minute, connected, missing)
		}, false},
		"not connected": {func(r *jrRun) {
			r.beatsWith(11*time.Minute, jrPlaying("out-rtsp", func(p *Progress) { p.Connected = false }), missing)
		}, false},
		"in a planned window": {func(r *jrRun) {
			r.planned("s-rtmp", 11*time.Minute)
			r.beatsWith(11*time.Minute, connected, missing)
		}, false},
		"in another stream's window": {func(r *jrRun) {
			r.planned("s-vod", 11*time.Minute)
			r.beatsWith(11*time.Minute, connected, missing)
		}, true},
		"in a recovery window": {func(r *jrRun) {
			r.pause(2*time.Minute, jrWaited)
			r.beatsWith(11*time.Minute, connected, missing)
		}, false},
		"the route unread": {func(r *jrRun) {
			r.beatsWith(11*time.Minute, connected, func(s *Sample) { s.Sessions = nil })
		}, false},
	} {
		jrBoth(t, name, func(r *jrRun) {
			r.beatsWith(time.Minute, connected)
			tc.run(r)
			if tc.want {
				r.one("session-mismatch", "out-rtsp", S2)
			} else {
				r.none("session-mismatch")
			}
			r.none("metric-mismatch")
		})
	}
}

func TestJudgeMetricMismatch(t *testing.T) {
	t.Parallel()
	rung := func(edit func(*Rung)) func(*Sample) {
		return func(s *Sample) { edit(&jrStream(s, "abr-sw").Rungs[1]) }
	}
	for name, tc := range map[string]struct {
		edit func(*Sample)
		row  string // "": nothing is filed
		text string
	}{
		"the route at 3, the metric at 2": {func(s *Sample) { s.Sessions["s-rtmp/hls"] = 3 }, "s-rtmp", "sessions"},
		"a series with no session":        {func(s *Sample) { delete(s.Sessions, "s-rtp/rtsp") }, "s-rtp", "sessions"},
		"up is 0":                         {jrCounter(0, "openstreamer_stream_up", map[string]string{"stream": "s-udp"}), "s-udp", "status"},
		"up is not there": {func(s *Sample) {
			delete(s.Metrics, SeriesKey("openstreamer_stream_up", map[string]string{"stream": "s-udp"}))
		}, "s-udp", "status"},
		"its active input is not there": {func(s *Sample) {
			delete(s.Metrics, SeriesKey("openstreamer_stream_active_input", map[string]string{"stream": "s-udp"}))
		}, "s-udp", "status"},
		"up is 1, and it has no input":  {func(s *Sample) { jrStream(s, "s-udp").State = "no_input" }, "s-udp", "status"},
		"another active input":          {func(s *Sample) { jrStream(s, "s-fo").Active = 1 }, "s-fo", "status"},
		"an input with 0 kbit":          {func(s *Sample) { jrStream(s, "s-udp").InputKbps = 0 }, "s-udp", "status"},
		"no input known":                {func(s *Sample) { jrStream(s, "s-udp").InputKbps = -1 }, "", ""},
		"a slow rendition":              {rung(func(r *Rung) { r.Speed = 0.8 }), "abr-sw", "status"},
		"a fast rendition":              {rung(func(r *Rung) { r.Speed = 1.2 }), "abr-sw", "status"},
		"a rendition at its limits":     {rung(func(r *Rung) { r.Speed, r.FPS = 0.9, 11.25 }), "", ""},
		"a rendition at its others":     {rung(func(r *Rung) { r.Speed, r.FPS = 1.1, 13.75 }), "", ""},
		"a rendition at the whole rate": {rung(func(r *Rung) { r.FPS = 25 }), "abr-sw", "status"},
		"an unknown speed":              {rung(func(r *Rung) { r.Speed, r.FPS = -1, -1 }), "", ""},
		"a pin left behind":             {func(s *Sample) { jrStream(s, "s-fo").Pinned = 1 }, "s-fo", "status"},
	} {
		jrBoth(t, name, func(r *jrRun) {
			r.beats(time.Minute)
			r.beats(4*time.Minute, tc.edit)
			r.beats(time.Minute)
			r.none("metric-mismatch")
			at := r.at
			r.beats(6*time.Minute, tc.edit)
			if tc.row == "" {
				r.none("metric-mismatch")
				return
			}
			f := r.one("metric-mismatch", tc.row, S2)
			require.Equal(r.t, at, f.At)
			require.Equal(r.t, tc.text, f.Text)
			require.InDelta(r.t, 6, f.Value, 0.01)
		})
	}
	jrBoth(t, "a pin inside the failover's window", func(r *jrRun) {
		r.planned("s-fo", 6*time.Minute)
		r.beats(6*time.Minute, func(s *Sample) { jrStream(s, "s-fo").Pinned = 1 })
		r.none("metric-mismatch")
	})
	jrBoth(t, "two keys, one after the other, and a stream that went away", func(r *jrRun) {
		r.beats(4*time.Minute, func(s *Sample) { s.Sessions["s-rtmp/hls"]++ })
		r.beats(4*time.Minute, func(s *Sample) { s.Sessions["s-rtmp/dash"]++ })
		gone := func(s *Sample) {
			s.Streams = append(s.Streams, StreamState{Name: "pub-a", State: "running", Pinned: -1, InputKbps: -1})
		}
		r.beats(4*time.Minute, gone)
		r.beats(time.Minute)
		r.beats(4*time.Minute, gone)
		r.none("metric-mismatch")
	})
	jrBoth(t, "sessions that went away on both sides", func(r *jrRun) {
		left := func(s *Sample) { s.Sessions["pub-a/hls"] = 1 }
		r.beats(4*time.Minute, left)
		r.beats(time.Minute)
		r.beats(4*time.Minute, left)
		r.none("metric-mismatch")
	})
	jrBoth(t, "the sessions and the status of one stream", func(r *jrRun) {
		r.beats(6*time.Minute, func(s *Sample) {
			s.Sessions["s-udp/hls"]++
			jrStream(s, "s-udp").InputKbps = 0
		})
		require.Equal(r.t, "sessions status", r.one("metric-mismatch", "s-udp", S2).Text)
	})
	jrBoth(t, "a window neither counts nor ends what holds on both sides of it", func(r *jrRun) {
		wrong := func(s *Sample) { s.Sessions["s-rtmp/hls"]++ }
		at := r.at
		r.beats(3*time.Minute, wrong)
		r.planned("s-rtmp", 4*time.Minute)
		r.beats(4*time.Minute, wrong)
		r.beats(time.Minute, wrong)
		r.none("metric-mismatch")
		r.beats(time.Minute, wrong)
		require.Equal(r.t, at, r.one("metric-mismatch", "s-rtmp", S2).At)
	})
	jrBothBefore(t, "the clock-start cuts it in two", func(r *jrRun) {
		wrong := func(s *Sample) { s.Sessions["s-rtmp/hls"]++ }
		r.beats(4*time.Minute, wrong)
		at := r.start()
		r.beats(4*time.Minute, wrong)
		r.none("metric-mismatch")
		r.beats(2*time.Minute, wrong)
		f := r.one("metric-mismatch", "s-rtmp", S2)
		require.Equal(r.t, at, f.At)
		require.False(r.t, f.Calibration)
	})
}

func TestJudgeSampleBlind(t *testing.T) {
	proc := func(s *Sample) { s.ProcErr, s.Server, s.Children = "unreadable", Proc{}, nil }
	childless := func(s *Sample) {
		s.Children = slices.DeleteFunc(s.Children, func(c Proc) bool { return c.Name == "abr-sw" })
	}
	for name, tc := range map[string]struct {
		run  func(r *jrRun)
		want bool
	}{
		"the process, 11 min": {func(r *jrRun) { r.beats(11*time.Minute, proc) }, true},
		"the process, 9 min":  {func(r *jrRun) { r.beats(9*time.Minute, proc) }, false},
		"no PID":              {func(r *jrRun) { r.beats(11*time.Minute, func(s *Sample) { s.Server.PID = 0 }) }, true},
		"the journal":         {func(r *jrRun) { r.beats(11*time.Minute, func(s *Sample) { s.JournalErr = "unreadable" }) }, true},
		"a ladder's child":    {func(r *jrRun) { r.beats(11*time.Minute, childless) }, true},
		"a ladder that does not run": {func(r *jrRun) {
			r.beats(11*time.Minute, childless, func(s *Sample) { jrStream(s, "abr-sw").State = "backoff" })
		}, false},
		"a ladder's child, the API down": {func(r *jrRun) {
			r.beats(11*time.Minute, childless, func(s *Sample) { s.MetricsErr = "timeout" })
		}, false},
		"a ladder's child in its own window": {func(r *jrRun) {
			r.planned("abr-sw", 11*time.Minute)
			r.beats(11*time.Minute, childless)
		}, false},
		"a ladder's child in another's window": {func(r *jrRun) {
			r.planned("s-vod", 11*time.Minute)
			r.beats(11*time.Minute, childless)
		}, true},
		"a recovery window": {func(r *jrRun) {
			r.pause(2*time.Minute, jrWaited)
			r.beats(11*time.Minute, proc)
		}, false},
	} {
		jrBoth(t, name, func(r *jrRun) {
			r.beats(time.Minute)
			tc.run(r)
			if tc.want {
				r.one("sample-blind", "heartbeat", S2)
			} else {
				r.none("sample-blind")
			}
		})
	}
	jrBothBefore(t, "the clock-start cuts it in two", func(r *jrRun) {
		r.beats(8*time.Minute, proc)
		at := r.start()
		r.beats(8*time.Minute, proc)
		r.none("sample-blind")
		r.beats(3*time.Minute, proc)
		require.Equal(r.t, at, r.one("sample-blind", "heartbeat", S2).At)
	})
}

func TestJudgeDelivery(t *testing.T) {
	t.Parallel()
	lost := func(row string, at time.Time, lost, reconnects uint64) Record {
		p := jrPlayer(row, at)
		p.Lost, p.Reconnects = lost, reconnects
		return rec(p)
	}
	jrBoth(t, "four over an hour, which crosses the clock's", func(r *jrRun) {
		for i := range uint64(4) {
			r.beats(15 * time.Minute)
			r.feed(lost("out-rtsp-udp", r.at.Add(-time.Second), i+1, 0))
		}
		f := r.one("player-lost", "out-rtsp-udp", S2)
		require.Equal(r.t, 4.0, f.Value)
		require.Equal(r.t, t0.Add(15*time.Minute-time.Second), f.At)
		r.review(f)
		r.none("player-reconnects")
		r.sparse(25 * time.Hour)
		r.feed(lost("out-rtsp-udp", r.at.Add(-time.Second), 5, 0))
		require.Len(r.t, r.of("player-lost"), 2, "a day later it is another one")
	})
	jrBoth(t, "in the windows", func(r *jrRun) {
		r.feed(lost("out-rtsp-udp", r.at.Add(-time.Second), 0, 0))
		r.planned("s-rtp", time.Minute)
		r.beats(time.Minute)
		r.feed(lost("out-rtsp-udp", r.at.Add(-time.Second), 4, 0))
		r.beats(time.Minute)
		r.feed(lost("out-rtsp-udp", r.at.Add(-time.Second), 5, 0)) // the report before was in the window
		r.pause(2*time.Minute, jrWaited)
		r.beats(time.Minute)
		r.feed(lost("out-rtsp-udp", r.at.Add(-time.Second), 7, 1)) // of a new process: 7, not 2
		r.none("player-lost")
		r.none("player-reconnects")
		require.Equal(r.t, []string{"out-rtsp-udp", "0", "12", "0", "1"}, r.row(ruleTitlePlayers, "out-rtsp-udp"))
	})
	jrBoth(t, "reconnects, and a new process", func(r *jrRun) {
		r.beats(time.Minute)
		r.feed(lost("out-rtmp", r.at.Add(-time.Second), 0, 1))
		f := r.one("player-reconnects", "out-rtmp", S2)
		r.review(f)
		_, closed := r.pause(time.Minute, jrWaited)
		r.beats(closed.Sub(r.at) + time.Minute)
		r.feed(lost("out-rtmp", r.at.Add(-20*time.Second), 0, 0))
		r.feed(lost("out-rtmp", r.at.Add(-10*time.Second), 0, 0))
		require.Equal(r.t, f, r.one("player-reconnects", "out-rtmp", S2))
	})
	jrBoth(t, "resyncs, by output", func(r *jrRun) {
		resyncs := func(n float64) func(*Sample) {
			return jrCounter(n, "openstreamer_output_resyncs_total", map[string]string{"output": "srt"})
		}
		r.beats(time.Minute)
		r.planned("s-tpl", 30*time.Second)
		r.beats(time.Minute, resyncs(3))
		r.none("output-resyncs")
		r.beats(time.Minute, resyncs(5))
		f := r.one("output-resyncs", "srt", S2)
		require.Equal(r.t, 2.0, f.Value)
		r.review(f)
		require.Equal(r.t, []string{"srt", "2", "3"}, r.row(ruleTitleResyncs, "srt"))
	})
	jrBoth(t, "rung gaps, by stream", func(r *jrRun) {
		gaps := func(stream string) func(*Sample) {
			return jrCounter(1, "openstreamer_packager_rung_gaps_total", map[string]string{"stream": stream, "name": stream, "track": "0"})
		}
		r.beats(time.Minute)
		r.planned("abr-churn", 30*time.Second)
		r.beats(time.Minute, gaps("abr-churn"))
		r.none("rung-gaps")
		r.beats(time.Minute, gaps("abr-churn"), gaps("abr-sw"))
		r.review(r.one("rung-gaps", "abr-sw", S2))
	})
	jrBothBefore(t, "before the clock-start, and none after it", func(r *jrRun) {
		r.beats(time.Minute)
		r.feed(lost("out-rtsp-udp", r.at.Add(-6*time.Second), 4, 0))
		r.start()
		r.beats(time.Minute)
		r.feed(lost("out-rtsp-udp", r.at.Add(-time.Second), 4, 0))
		require.True(r.t, r.one("player-lost", "out-rtsp-udp", S2).Calibration)
		r.beats(time.Minute)
		r.feed(lost("out-rtsp-udp", r.at.Add(-time.Second), 5, 0))
		of := r.of("player-lost")
		require.Len(r.t, of, 2)
		require.Equal(r.t, 1.0, of[0].Value)
	})
}

func TestJudgeCounters(t *testing.T) {
	t.Parallel()
	const name = "openstreamer_transcoder_encoder_refusals_total"
	labels := map[string]string{"stream": "abr-nv"}
	fallback := func(v float64) func(*Sample) { return jrCounter(v, name, labels) }
	jrBoth(t, "the first heartbeat is the baseline", func(r *jrRun) {
		r.beats(time.Minute, fallback(3))
		r.none("encoder-fallback")
		r.beats(time.Minute, fallback(4))
		f := r.one("encoder-fallback", "abr-nv", S2)
		require.Equal(r.t, 1.0, f.Value)
		require.Equal(r.t, 1, f.Count)
		r.beats(time.Minute, func(s *Sample) { s.MetricsErr, s.Metrics = "timeout", nil })
		r.beats(time.Minute, fallback(4))
		require.Equal(r.t, 1, r.one("encoder-fallback", "abr-nv", S2).Count)
		// A new process counts from 0, whatever it reads.
		r.beats(time.Minute, fallback(4), func(s *Sample) { s.Server.Start = 9000 })
		f = r.one("encoder-fallback", "abr-nv", S2)
		require.Equal(r.t, 2, f.Count)
		require.Equal(r.t, 4.0, f.Value)
	})
	jrBoth(t, "a new process that is unread at first counts once", func(r *jrRun) {
		r.beats(time.Minute, fallback(5))
		r.beats(SampleEvery, fallback(2), func(s *Sample) { s.ProcErr = "unreadable" })
		r.beats(time.Minute, fallback(2), func(s *Sample) { s.Server.Start = 9000 })
		require.Equal(r.t, 1, r.one("encoder-fallback", "abr-nv", S2).Count)
	})
	jrBoth(t, "a day apart: two findings, never a sum", func(r *jrRun) {
		errs := func(v float64) func(*Sample) {
			return jrCounter(v, "openstreamer_packager_errors_total", map[string]string{"stream": "s-udp", "name": "x", "kind": "write"})
		}
		r.beats(time.Minute)
		r.sparse(10*time.Hour, errs(1))
		require.Equal(r.t, 1.0, r.one("packager-errors", "s-udp", S2).Value, "a series that was not there counts from 0")
		r.sparse(15*time.Hour, errs(3))
		require.Equal(r.t, 3.0, r.one("packager-errors", "s-udp", S2).Value)
		r.beats(time.Minute, errs(4))
		of := r.of("packager-errors")
		require.Len(r.t, of, 2)
		require.Equal(r.t, 3.0, of[1].Value, "the two and the one of the last 24 h")
	})
	jrBoth(t, "webhooks, by their target", func(r *jrRun) {
		drop := func(target string) func(*Sample) {
			return jrCounter(1, "openstreamer_webhook_dropped_total", map[string]string{"target": target, "reason": "overflow"})
		}
		r.beats(time.Minute)
		r.pause(time.Minute, jrWaited)
		r.beats(time.Minute, drop("hooks"))
		r.none("webhook-dropped")
		r.beats(20*time.Minute, drop("hooks"))
		r.beats(time.Minute, drop("hooks"), drop("hookfile"))
		r.one("webhook-dropped", "webhook-file", S2)
	})
	jrBoth(t, "a rise at the first heartbeat after a window", func(r *jrRun) {
		gaps := func(v float64) func(*Sample) {
			return jrCounter(v, ruleRungGaps, map[string]string{"stream": "abr-sw", "name": "x", "track": "0"})
		}
		r.beats(time.Minute)
		r.planned("abr-sw", 30*time.Second)
		r.beats(30 * time.Second)
		r.beats(SampleEvery, gaps(1)) // it fell between the two
		r.none("rung-gaps")
		r.beats(SampleEvery, gaps(2))
		require.Equal(r.t, 1.0, r.one("rung-gaps", "abr-sw", S2).Value)
	})
	jrBoth(t, "a webhook dropped at the first heartbeat after a window", func(r *jrRun) {
		r.beats(time.Minute)
		_, closed := r.pause(time.Minute, jrWaited)
		r.beats(closed.Sub(r.at))
		r.none("webhook-dropped")
		r.beats(SampleEvery, jrCounter(1, "openstreamer_webhook_dropped_total", map[string]string{"target": "hooks", "reason": "overflow"}))
		require.Equal(r.t, closed, r.one("webhook-dropped", "webhook-http", S2).At) // by its own time
	})
	jrBothBefore(t, "the clock-start starts the sums again", func(r *jrRun) {
		breaks := func(v float64) func(*Sample) {
			return jrCounter(v, "openstreamer_stream_drift_breaks_total", map[string]string{"stream": "s-udp"})
		}
		r.beats(time.Minute)
		r.beats(time.Minute, breaks(3))
		require.True(r.t, r.one("drift-breaks", "s-udp", S2).Calibration)
		r.start()
		r.beats(time.Minute, breaks(3))
		require.Len(r.t, r.of("drift-breaks"), 1)
		at := r.at
		r.beats(time.Minute, breaks(4))
		of := r.of("drift-breaks")
		require.Len(r.t, of, 2)
		f := of[slices.IndexFunc(of, func(f Finding) bool { return !f.Calibration })]
		require.Equal(r.t, 1.0, f.Value)
		require.Equal(r.t, at, f.At)
	})
}

func TestJudgeAbsolutes(t *testing.T) {
	jrBoth(t, "one finding for as long as it lasts, on RSS and swap", func(r *jrRun) {
		at := r.at.Add(time.Minute)
		r.beats(time.Minute)
		r.beats(2*time.Hour, func(s *Sample) { s.Server.RSS, s.Server.Swap = 1024*mib, 1024*mib })
		require.Equal(r.t, at, r.one("rss", "process", S2).At)
		r.beats(time.Minute, func(s *Sample) { s.ProcErr, s.Server = "unreadable", Proc{} })
		r.beats(time.Minute, func(s *Sample) { s.Server.RSS = 3072 * mib })
		require.Equal(r.t, at, r.one("rss", "process", S1).At)
	})
	jrBoth(t, "read once a minute", func(r *jrRun) {
		r.beats(10*time.Minute, func(s *Sample) {
			if s.NVENC >= 0 {
				s.NVENC = 3
			}
		})
		f := r.one("nvenc-sessions", "gpu", S2)
		require.Equal(r.t, t0, f.At)
		require.Equal(r.t, 10, f.Count)
	})
	jrBothBefore(t, "still there at the clock-start", func(r *jrRun) {
		full := func(s *Sample) { s.DiskFree = 30e9 }
		r.beats(time.Minute, full)
		at := r.start()
		r.beats(time.Minute, full)
		of := r.of("disk-free")
		require.Len(r.t, of, 2)
		require.Equal(r.t, at, of[0].At)
	})
	t.Run("no card", func(t *testing.T) {
		r := jrNew(t, false)
		r.env.p.NVENC = false
		r.beats(time.Minute, func(s *Sample) { s.NVENC = 9 })
		r.none("nvenc-sessions")
	})
}

func TestJudgeRuleTables(t *testing.T) {
	jrBoth(t, "a short ledger", func(r *jrRun) {
		input := func(v float64) func(*Sample) {
			return jrCounter(v, ruleInputLost, map[string]string{"stream": "s-rtsp", "input": "0"})
		}
		r.beats(time.Minute, input(0))
		r.planned("abr-nv", 30*time.Second)
		exits := map[string]string{"stream": "abr-nv"}
		r.beats(time.Minute, jrCounter(1, ruleExits, exits), input(2))
		r.beats(time.Minute, jrCounter(3, ruleExits, exits), jrCounter(1, ruleCapped, exits), input(2), func(s *Sample) {
			jrStream(s, "abr-nv").Rungs[0].Speed = 0.95
			s.DiskFree, s.Tool.RSS = 199e9, 200*mib
			s.Sessions["s-rtmp/hls"]++
		})
		p := jrPlayer("out-rtsp", r.at.Add(-time.Second))
		p.Lost, p.Reconnects = 3, 1
		r.feed(
			rec(p),
			rec(Window{At: r.at.Add(-time.Minute), Dur: 5 * time.Second, Row: "dvr", Frames: 15000, Resets: 1, Rules: map[string]int{"gap": 0}}),
			rec(Scan{At: r.at, Where: "journal", Bytes: 2500000, Blind: true}),
			rec(Scan{At: r.at, Where: "journal", Bytes: 500000, Kinds: map[string]int{"secret": 1}}),
			rec(Event{At: r.at, Row: "reload", Kind: "hold", Got: "wrap", Value: 60}),
			rec(Event{At: r.at, Row: "reload", Kind: "hold", Got: "recovery", Value: 30}),
		)
		for _, tc := range []struct {
			title string
			row   []string
		}{
			{ruleTitleTranscoders, []string{"abr-nv", "2", "1", "0", "0", "1"}},
			{ruleTitleRenditions, []string{"abr-nv/720p", "0.95"}},
			{ruleTitlePlayers, []string{"out-rtsp", "3", "0", "1", "0"}},
			{ruleTitleResyncs, []string{"srt", "0", "0"}},
			{ruleTitleGaps, []string{"s-rtsp", "-", "-", "2", "0"}},
			{ruleTitleConform, []string{"dvr", "1", "0", "0", "0", "-"}},
			{ruleTitleDVR, []string{"2026-12-15 03:43", "15000", "1", "-"}},
			{ruleTitleSessions, []string{"s-rtmp/hls", "18", "6"}},
			{ruleTitleScans, []string{"journal", "2", "1", "1", "3"}},
			{ruleTitleBudgets, []string{"199", "-1", "2", "200"}},
			{ruleTitleHolds, []string{"reload", "2", "90"}},
		} {
			require.Equal(r.t, tc.row, r.row(tc.title, tc.row[0]), tc.title)
			require.Len(r.t, tc.row, len(r.table(tc.title, 1).Head), tc.title)
			require.Empty(r.t, r.table(tc.title, 0).Rows, tc.title)
			require.Empty(r.t, r.table(tc.title, 2).Rows, tc.title)
		}
	})
}

// TestRuleDays: a last day under two hours is part of the one before, in the
// report and in what a machine kept of it.
func TestRuleDays(t *testing.T) {
	var d ruleDays[ruleTally]
	at := func(counted time.Duration) Clock { return Clock{Start: t0, Counted: counted} }
	add := func(c Clock, n float64) {
		d.see(c)
		d.cell(c, "x").add(n, false)
	}
	sum := func(day int) float64 { return ruleSum(d.day(day)["x"], ruleCounted) }
	add(Clock{Counted: time.Hour}, 1)
	require.Equal(t, 1.0, sum(0))
	add(at(time.Hour), 2)
	add(at(25*time.Hour), 4)
	require.Equal(t, []float64{1, 6, 0}, []float64{sum(0), sum(1), sum(2)})
	d.see(at(26 * time.Hour))
	require.Equal(t, []float64{1, 2, 4}, []float64{sum(0), sum(1), sum(2)})
}

// TestRuleCheckpoint: machines that were written and read in the middle of
// every condition go on as if they had not been.
func TestRuleCheckpoint(t *testing.T) {
	run := func(stop bool) ([]Finding, []Table) {
		r := jrNew(t, false)
		beats := func(d time.Duration, i int) {
			r.beatsWith(d, jrPlaying("out-rtsp", func(p *Progress) { p.Lost, p.Jumps = uint64(i), uint64(i) }), func(s *Sample) {
				s.Server.RSS = 2048 * mib
				s.Sessions["s-rtmp/hls"]++
				s.JournalErr, s.LogBytes = "unreadable", 5e6
				s.Children = append(s.Children, Proc{Name: "thumbnailer", PID: 7})
				s.Metrics[SeriesKey(ruleFallbacks, map[string]string{"stream": "abr-sw"})] = float64(i)
				s.Metrics[SeriesKey(ruleRungGaps, map[string]string{"stream": "abr-sw", "name": "x", "track": "0"})] = float64(i)
			})
			r.feed(
				rec(Window{At: r.at, Row: "out-srt", Err: "eof", Rules: map[string]int{"gap": 1}}), rec(Window{At: r.at, Row: "dvr"}),
				rec(ConsoleTab{At: r.at, Err: "timeout"}), rec(Scan{At: r.at, Where: "journal"}),
				rec(Event{At: r.at, Row: "reload", Kind: "hold", Value: 5}),
			)
		}
		for i := range 40 {
			beats(100*time.Second, i)
			if !stop {
				continue
			}
			fresh := jrMachines(ruleMachines(plan))
			for k, m := range r.machines {
				b, err := json.Marshal(m.state())
				require.NoError(t, err)
				require.NoError(t, json.Unmarshal(b, fresh[k].state()))
			}
			r.machines = fresh
		}
		return r.env.findings(), r.machines.tables(1)
	}
	findings, tables := run(false)
	again, tablesAgain := run(true)
	require.Equal(t, findings, again)
	require.Equal(t, tables, tablesAgain)
	bounds := map[string]bool{}
	for _, f := range findings {
		bounds[f.Bound] = true
	}
	require.Equal(t, []string{
		"children-extra", "conform", "conform-persist", "console-down", "encoder-fallback", "log-volume", "metric-mismatch",
		"player-lost", "pts-jump", "rss", "rung-gaps", "sample-blind", "window-error",
	}, slices.Sorted(maps.Keys(bounds)))
}

func TestRuleLabels(t *testing.T) {
	for _, labels := range []map[string]string{nil, {"stream": "s-fo"}, {"stream": "s-fo", "name": "x", "track": "0"}} {
		family, got := ruleLabels(SeriesKey("a_total", labels))
		require.Equal(t, "a_total", family)
		require.Equal(t, labels, got)
	}
	// Every counter is one that the judge says it reads, but for the one that
	// the report alone shows.
	for _, c := range ruleCounterTable {
		i := slices.IndexFunc(JudgedSeries(), func(s Series) bool { return s.Family == c.family })
		if c.family == ruleInputLost {
			continue
		}
		require.GreaterOrEqual(t, i, 0, c.family)
		if c.label != "" {
			require.Contains(t, JudgedSeries()[i].Labels, c.label, c.family)
		}
		if c.bound != "" {
			b, ok := BoundByID(c.bound)
			require.True(t, ok, c.bound)
			require.Equal(t, c.daily, b.Unit != "count", c.bound)
		}
	}
}

func TestRuleRowOf(t *testing.T) {
	for want, r := range map[string]Record{
		"out-srt":       rec(Progress{Row: "out-srt"}),
		"dvr":           rec(Window{Row: "dvr"}),
		"conform-long":  rec(Window{Row: "out-srt", Long: true}),
		"conform-wrap":  rec(Window{Row: "out-srt", Wrap: true}),
		"churn-players": rec(Window{Row: "out-srt"}),
		"reload":        rec(Event{Row: "reload", Kind: "op"}),
		"secret-scan":   rec(Scan{Where: "journal"}),
		"snapshot":      rec(Snapshot{}),
		"console-tab":   rec(ConsoleTab{}),
		"":              rec(Event{Row: "out-srt", Kind: "wrap"}),
	} {
		require.Equal(t, want, ruleRowOf(r))
	}
	require.Empty(t, ruleRowOf(rec(Sample{})))
	require.Equal(t, "s-rtsp", ruleStreamOf("out-push"))
	require.Equal(t, "s-rtp", ruleStreamOf("out-rtsp-udp"))
	require.Equal(t, 10*time.Minute, ruleCadences["console-tab"])
	for _, row := range []string{"heartbeat", "process", "gpu", "clock", "sessions", "conform-wrap", "in-rtmp"} {
		require.Zero(t, ruleCadences[row], row)
	}
}
