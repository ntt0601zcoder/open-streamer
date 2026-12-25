package soak_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// jaScene feeds a judge the heartbeats of a run and, after each, the reports
// of every long-lived player, and lets a test change what they show.
type jaScene struct {
	t  testing.TB
	j  *soak.Judge
	at time.Time // of the next heartbeat

	began    time.Time     // when the ossoak process started, which Mono counts from
	slept    time.Duration // how long the host was suspended since
	boot     string        // "": the builders'
	start    float64       // the server's Start; 0: the builders'
	restarts int           // NRestarts

	sample  func(s *soak.Sample)  // changes every heartbeat; nil: none
	frozen  func(row string) bool // the players whose units stand still; nil: none
	units   map[string]uint64
	players []soak.PlayerSpec
}

// newJaScene is a run whose clock started at t0, with nothing fed after it.
func newJaScene(t testing.TB) *jaScene {
	t.Helper()
	s := &jaScene{t: t, j: soak.NewJudge(plan), at: t0, began: start, units: map[string]uint64{}, players: soak.Players(plan)}
	feedStart(s.j, t0)
	return s
}

// feed hands records to the judge.
func (s *jaScene) feed(records ...soak.Record) []soak.Finding { return feedRecords(s.j, records...) }

// run feeds the heartbeats of the next d, one every 10 s.
func (s *jaScene) run(d time.Duration) {
	for end := s.at.Add(d); s.at.Before(end); s.at = s.at.Add(soak.SampleEvery) {
		b := heartbeat(s.at)
		b.Mono, b.NRestarts = int64(s.at.Sub(s.began)-s.slept), s.restarts
		if s.boot != "" {
			b.Boot = s.boot
		}
		if s.start != 0 {
			b.Server.Start = s.start
		}
		if s.sample != nil {
			s.sample(&b)
		}
		s.feed(rec(b))
		for _, p := range s.players {
			if s.frozen == nil || !s.frozen(p.Row) {
				s.units[p.Row] += 5
			}
			s.feed(rec(soak.Progress{At: s.at, Row: p.Row, Connected: true, Units: 1000 + s.units[p.Row]}))
		}
	}
}

// minutes feeds n heartbeats a minute apart, which is no pause.
func (s *jaScene) minutes(n int) {
	for range n {
		s.run(soak.SampleEvery)
		s.at = s.at.Add(time.Minute - soak.SampleEvery)
	}
}

// pause lets d pass with no heartbeat: a "gap", a "suspend" of the host, a
// "reboot" of it, or a crash of the tool that ends with a "resume" mark. A
// reboot ends with one too, and with a new server whose unit never failed.
func (s *jaScene) pause(kind string, d time.Duration) {
	s.at = s.at.Add(d)
	switch kind {
	case "suspend":
		s.slept += d
	case "reboot":
		s.boot, s.start, s.restarts = "5e6f7a8b", 45, 0
		fallthrough
	case "resume":
		s.began, s.slept = s.at, 0
		clear(s.units) // the players are new processes
		s.feed(mark("resume", s.at))
	}
}

// all is a frozen that holds every player.
func (*jaScene) all(string) bool { return true }

// seam is the judge's unexported seam.
func (s *jaScene) seam() soak.JaSeam { return soak.JaSeamOf(s.j) }

// findings and clock are the judge's as the core alone makes them. The
// tests on scenes read no other, but for a healthy scene that demands no
// finding of any rule.
func (s *jaScene) findings() []soak.Finding { return s.seam().Findings() }

func (s *jaScene) clock() soak.Clock { return s.seam().Clock() }

// bounds are the bounds of the core's findings, sorted, one for each
// finding.
func (s *jaScene) bounds() []string {
	findings := s.findings()
	out := make([]string, 0, len(findings))
	for _, f := range findings {
		out = append(out, f.Bound)
	}
	slices.Sort(out)
	return out
}

// jaStates gives streams a state in a heartbeat.
func jaStates(s *soak.Sample, state string, names ...string) {
	for i := range s.Streams {
		if slices.Contains(names, s.Streams[i].Name) {
			s.Streams[i].State = state
		}
	}
}

// jaRow is the row of a table with a first cell. None fails the test.
func jaRow(t testing.TB, table soak.Table, first string) []string {
	t.Helper()
	for _, row := range table.Rows {
		if row[0] == first {
			require.Len(t, row, len(table.Head))
			return row
		}
	}
	require.Fail(t, "the table has no such row", "%s: %s", table.Title, first)
	return nil
}

// times is the row of a kind in the table of the recovery times of the
// first day.
func (s *jaScene) times(kind string) []string {
	s.t.Helper()
	return jaRow(s.t, s.seam().Table(s.t, "Recovery times", 1), kind)
}

func TestJudgeStallInsideWindow(t *testing.T) {
	s := newJaScene(t)
	s.run(time.Minute)
	begin := s.at
	s.feed(rec(soak.Event{At: begin, Row: "edit-live", Kind: "planned", Streams: []string{"s-rtp"}, Window: 90 * time.Second}))
	s.frozen = func(row string) bool { return row == "out-rtsp-udp" }
	s.run(90 * time.Second)
	require.Empty(t, s.findings(), "a player of the stream stands still for the whole window")

	in := begin.Add(30 * time.Second)
	for _, bound := range soak.PlannedExcused() {
		require.True(t, s.seam().Excused(bound, "s-rtp", in), bound)
		require.True(t, s.seam().Excused(bound, "", in), bound)
		require.False(t, s.seam().Excused(bound, "s-udp", in), bound)
	}
	require.False(t, s.seam().Excused("edit-outcome", "s-rtp", in))
	require.False(t, s.seam().Excused("webhook-missing", "s-rtp", in))
	require.False(t, s.seam().Excused("recovery", "s-rtp", in))
	require.True(t, s.seam().Excused("stall", "s-rtp", begin))
	require.False(t, s.seam().Excused("stall", "s-rtp", begin.Add(-time.Second)))
	require.False(t, s.seam().Excused("stall", "s-rtp", begin.Add(90*time.Second)), "the window is half open")
	require.False(t, s.j.Recovering(), "a planned window is no recovery")

	// From the window's end the time is recovery's, and never a stall.
	end := begin.Add(90 * time.Second)
	s.run(30 * time.Second)
	require.Empty(t, s.findings(), "20 s after the window")
	s.run(10 * time.Second)
	f := findingOf(t, s.findings(), "recovery")
	require.Equal(t, soak.FindingID("recovery", "out-rtsp-udp", end), f.ID)
	require.Equal(t, soak.S2, f.Severity)
	require.Equal(t, 30.0, f.Value)
	require.Equal(t, end, f.At)
	require.Equal(t, end.Add(30*time.Second), f.End)
	require.True(t, s.clock().Stopped)
	s.frozen = nil
	s.run(20 * time.Second)
	require.Equal(t, []string{"recovery"}, s.bounds())
	require.Equal(t, []string{"recovery", "1", "40", "40"}, s.times("recovery"))

	// A second window while the player stands still starts recovery again.
	s.frozen = func(row string) bool { return row == "out-rtsp-udp" }
	s.run(20 * time.Second)
	begin = s.at
	s.feed(rec(soak.Event{At: begin, Row: "storm", Kind: "planned", Streams: plan.Streams, Window: 30 * time.Second}))
	s.run(50 * time.Second)
	s.frozen = nil
	s.run(20 * time.Second)
	require.Equal(t, []string{"recovery"}, s.bounds(), "20 s after a storm is under the bound")
	require.Equal(t, []string{"recovery", "2", "40", "40"}, s.times("recovery"))
}

func TestJudgePlannedRestartWindow(t *testing.T) {
	failures := soak.SeriesKey("openstreamer_stream_restarts_total", map[string]string{"stream": "abr-nv", "reason": "failure"})
	s := newJaScene(t)
	s.run(time.Minute)
	m := s.at
	s.feed(mark("planned-restart", m))
	require.True(t, s.j.Recovering())
	_, ok := s.seam().RestartClosed()
	require.False(t, ok)

	// 40 s in which the server does not answer.
	s.frozen = s.all
	s.sample = func(b *soak.Sample) {
		b.Healthz, b.APIErr, b.MetricsErr, b.ProcErr = false, "refused", "refused", "gone"
		b.Streams, b.Metrics, b.Children = nil, nil, nil
	}
	s.run(40 * time.Second)
	// A new process, whose streams start, and one build of abr-nv failed.
	s.start = heartbeat(t0).Server.Start + 500
	s.sample = func(b *soak.Sample) {
		jaStates(b, "starting", "abr-nv", "s-fo")
		b.Metrics[failures] = 1
		for i := range b.Streams {
			if b.Streams[i].Name == "abr-nv" {
				b.Streams[i].Restarts, b.Streams[i].LastErr = 1, "build"
			}
		}
	}
	s.run(30 * time.Second)
	require.True(t, s.j.Recovering())
	// Every stream runs and every player progresses, 70 s after the mark.
	s.sample = func(b *soak.Sample) { b.Metrics[failures] = 1 }
	s.frozen = nil
	s.run(60 * time.Second)

	require.Empty(t, s.findings())
	require.False(t, s.j.Recovering())
	require.Equal(t, []string{"restart-recovery", "1", "70", "70"}, s.times("restart-recovery"))
	closed, ok := s.seam().RestartClosed()
	require.True(t, ok)
	require.Equal(t, m.Add(70*time.Second), closed)
	restarts := s.seam().Table(t, "Failure restarts", 1)
	require.Equal(t, []string{"abr-nv", "0", "1", "-", "build 1"}, jaRow(t, restarts, "abr-nv"))

	// What the window excuses, and until when.
	started := m.Add(40 * time.Second)
	for _, bound := range soak.RecoveryExcused() {
		require.True(t, s.seam().Excused(bound, "", m), bound)
		require.True(t, s.seam().Excused(bound, "abr-nv", closed.Add(-time.Second)), bound)
	}
	require.False(t, s.seam().Excused("edit-outcome", "", m.Add(-time.Second)))
	require.False(t, s.seam().Excused("edit-outcome", "", closed.Add(time.Second)))
	require.False(t, s.seam().Excused("conform", "", m.Add(time.Second)), "a bound of the span rule")
	for _, bound := range []string{"webhook-missing", "webhook-dropped"} {
		require.True(t, s.seam().Excused(bound, "", closed.Add(time.Second)), bound)
		require.True(t, s.seam().Excused(bound, "", started.Add(120*time.Second)), bound)
		require.False(t, s.seam().Excused(bound, "", started.Add(121*time.Second)), bound)
	}
	require.True(t, s.seam().SpanExcused("s-udp", m.Add(-time.Minute), m.Add(time.Second)))
	require.False(t, s.seam().SpanExcused("s-udp", closed, closed.Add(time.Minute)))
	require.Equal(t, 20*time.Second, s.seam().SpanOutside("", m.Add(-10*time.Second), closed.Add(10*time.Second)))

	// A restart that never comes.
	s = newJaScene(t)
	s.run(time.Minute)
	m = s.at
	s.feed(mark("planned-restart", m))
	s.run(10 * time.Minute)
	require.Empty(t, s.findings())
	require.True(t, s.j.Recovering())
	require.True(t, s.seam().SpanExcused("", s.at, s.at.Add(time.Hour)), "an open window has no end yet")
	s.run(10 * time.Second)
	f := findingOf(t, s.findings(), "restart-recovery")
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, "planned-restart", f.Row)
	require.Equal(t, m, f.At)
	require.Equal(t, 600.0, f.Value)
	require.False(t, s.j.Recovering())
	require.True(t, s.clock().Stopped)

	// A server that starts again and does not recover is cut off 300 s
	// after its new start.
	s = newJaScene(t)
	s.run(time.Minute)
	m = s.at
	s.feed(mark("planned-restart", m))
	s.start = heartbeat(t0).Server.Start + 500
	s.sample = func(b *soak.Sample) { jaStates(b, "backoff", "s-hls") }
	s.run(310 * time.Second)
	f = findingOf(t, s.findings(), "restart-recovery")
	require.Equal(t, 300.0, f.Value)
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, []string{"restart-recovery"}, s.bounds(), "the stream is down for 10 s yet")
	s.run(30 * time.Second)
	require.Equal(t, []string{"restart-recovery", "stream-down"}, s.bounds())
}

// The recovery of a planned restart is timed from the restart, however long
// its mark waited for the hand that makes it.
func TestJudgeRestartRecoveryStartsAtTheRestart(t *testing.T) {
	down := func(b *soak.Sample) {
		b.Healthz, b.APIErr, b.MetricsErr, b.ProcErr = false, "refused", "refused", "gone"
		b.Streams, b.Metrics, b.Children = nil, nil, nil
	}
	for name, wait := range map[string]func(s *jaScene){
		"an owner that comes late": func(s *jaScene) { s.run(4 * time.Minute) },
		"a suspend before it": func(s *jaScene) {
			s.run(time.Minute)
			s.pause("suspend", time.Hour)
			s.run(2 * time.Minute)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newJaScene(t)
			s.run(time.Minute)
			m := s.at
			s.feed(mark("planned-restart", m))
			wait(s)
			s.frozen, s.sample = s.all, down
			s.run(40 * time.Second)
			s.start, s.sample = 9000, nil
			s.run(20 * time.Second)
			s.frozen = nil
			s.run(time.Minute)
			require.Empty(t, s.findings())
			require.False(t, s.j.Recovering())
			// 10 s from the last heartbeat that read the old process.
			require.Equal(t, []string{"restart-recovery", "1", "70", "70"}, s.times("restart-recovery"))
			require.True(t, s.seam().Excused("edit-outcome", "", m), "the window is open from the mark on")
		})
	}
}

// A mark that no restart followed is no planned restart, whatever the grade
// of its finding: the verdict goes on asking for one.
func TestVerdictPlannedRestartNotMade(t *testing.T) {
	s := newJaScene(t)
	s.run(time.Minute)
	s.feed(mark("planned-restart", s.at))
	s.run(10*time.Minute + soak.SampleEvery)
	f := findingOf(t, s.findings(), "restart-recovery")
	require.Equal(t, soak.S1, f.Severity)
	s.feed(rec(soak.Mark{At: s.at, Kind: "grade", Finding: f.ID, Reason: "tool-fault"}))
	require.False(t, s.j.Recovering())
	v, _ := soak.FinalVerdict(s.j, nil)
	require.NotContains(t, v.Reasons, "finding:"+f.ID)
	require.Subset(t, v.Pending, []string{"planned-restart", "tab-after-restart"})

	s.feed(mark("planned-restart", s.at))
	s.start = 9000
	s.run(time.Minute)
	v, _ = soak.FinalVerdict(s.j, nil)
	require.NotContains(t, v.Pending, "planned-restart")
}

func TestJudgeRecovering(t *testing.T) {
	quiet := newJaScene(t)
	quiet.run(10 * time.Minute)
	require.False(t, quiet.j.Recovering())
	require.Empty(t, quiet.j.Findings(), "of any rule: the scene is healthy")

	for _, kind := range []string{"gap", "suspend", "reboot", "resume"} {
		t.Run(kind, func(t *testing.T) {
			s := newJaScene(t)
			s.run(time.Minute)
			s.pause(kind, 5*time.Minute)
			require.False(t, s.j.Recovering(), "no heartbeat has ended the pause yet")
			end := s.at
			s.frozen = s.all
			s.run(10 * time.Second)
			require.True(t, s.j.Recovering())
			require.Len(t, s.clock().Pauses, 1)
			require.Equal(t, kind, s.clock().Pauses[0].Why)
			s.run(30 * time.Second)
			s.frozen = nil
			s.run(10 * time.Second)
			require.False(t, s.j.Recovering(), "every player progresses again")
			require.Empty(t, s.findings())
			require.Equal(t, []string{"reboot-recovery", "1", "40", "40"}, s.times("reboot-recovery"))

			// The webhook bounds have 120 s from the pause's end.
			s.run(time.Minute)
			for _, bound := range []string{"webhook-missing", "webhook-dropped"} {
				require.True(t, s.seam().Excused(bound, "", end.Add(120*time.Second)), bound)
				require.False(t, s.seam().Excused(bound, "", end.Add(121*time.Second)), bound)
			}
			require.False(t, s.seam().Excused("edit-outcome", "", end.Add(41*time.Second)))
			require.True(t, s.seam().Excused("edit-outcome", "", end.Add(39*time.Second)))
			require.True(t, s.seam().Excused("stall", "s-udp", end.Add(-2*time.Minute)), "inside the pause")
			require.False(t, s.seam().Excused("stall", "s-udp", end.Add(-6*time.Minute)), "before it")

			// A recovery that never comes is cut off at 900 s.
			s.pause(kind, 5*time.Minute)
			end = s.at
			s.frozen = s.all
			s.run(900 * time.Second)
			require.True(t, s.j.Recovering())
			require.Empty(t, s.findings())
			s.run(10 * time.Second)
			require.False(t, s.j.Recovering())
			f := findingOf(t, s.findings(), "reboot-recovery")
			require.Equal(t, soak.S1, f.Severity)
			require.Equal(t, "clock", f.Row)
			require.Equal(t, end, f.At)
			require.Equal(t, 900.0, f.Value)
		})
	}
}

func TestJudgeRebootWindow(t *testing.T) {
	// after is a run that rebooted, and whose sources and players are back
	// took after the first heartbeat.
	after := func(t *testing.T, kind string, away, took time.Duration) (s *jaScene, end time.Time) {
		t.Helper()
		s = newJaScene(t)
		s.run(time.Minute)
		s.pause(kind, away)
		end = s.at
		s.frozen = s.all
		s.sample = func(b *soak.Sample) { jaStates(b, "no_input", "s-rtsp", "s-fo") }
		s.run(took / 2)
		s.sample = func(b *soak.Sample) { jaStates(b, "backoff", "s-rtsp", "s-fo") }
		s.feed(rec(soak.Event{At: s.at, Row: "failover", Kind: "active-input", Streams: []string{"s-fo"}, Value: 1}))
		s.run(took - took/2)
		s.sample, s.frozen = nil, nil
		return s, end
	}

	s, end := after(t, "reboot", 10*time.Minute, 200*time.Second)
	require.True(t, s.j.Recovering())
	s.run(time.Minute)
	require.Empty(t, s.findings())
	require.Equal(t, []string{"reboot-recovery", "1", "200", "200"}, s.times("reboot-recovery"))
	require.Equal(t, "reboot", s.clock().Pauses[0].Why)

	// The spans that touch the pause or its recovery window.
	from, closed := s.clock().Pauses[0].From, end.Add(200*time.Second)
	require.Equal(t, end, s.clock().Pauses[0].To)
	seam := s.seam()
	require.True(t, seam.SpanExcused("s-udp", from.Add(-time.Minute), from.Add(time.Second)))
	require.False(t, seam.SpanExcused("s-udp", from.Add(-time.Minute), from))
	require.True(t, seam.SpanExcused("", closed.Add(-time.Second), closed.Add(time.Minute)))
	require.False(t, seam.SpanExcused("", closed.Add(5*time.Second), closed.Add(time.Minute)))
	require.Equal(t, 24*time.Second, seam.SpanOutside("s-udp", from.Add(-4*time.Second), closed.Add(20*time.Second)))
	s.feed(rec(soak.Event{At: from.Add(-2 * time.Second), Row: "edit-live", Kind: "planned", Streams: []string{"s-udp"}, Window: time.Minute}))
	require.Equal(t, 22*time.Second, seam.SpanOutside("s-udp", from.Add(-4*time.Second), closed.Add(20*time.Second)), "a union, not a sum")
	require.Equal(t, 24*time.Second, seam.SpanOutside("s-rtp", from.Add(-4*time.Second), closed.Add(20*time.Second)), "the planned window is another stream's")
	require.Zero(t, seam.SpanOutside("", from, closed))

	s, end = after(t, "reboot", 10*time.Minute, 400*time.Second)
	s.run(time.Minute)
	f := findingOf(t, s.findings(), "reboot-recovery")
	require.Equal(t, soak.S2, f.Severity)
	require.Equal(t, 400.0, f.Value)
	require.Equal(t, end, f.At)
	require.Equal(t, []string{"reboot-recovery"}, s.bounds())

	// With no recovery the window closes at 900 s, and its bounds apply
	// again.
	s, end = after(t, "reboot", 10*time.Minute, 900*time.Second)
	require.Empty(t, s.findings())
	s.frozen = func(row string) bool { return row == "out-srt" }
	s.sample = func(b *soak.Sample) { jaStates(b, "backoff", "s-rtsp") }
	s.run(10 * time.Second)
	f = findingOf(t, s.findings(), "reboot-recovery")
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, 900.0, f.Value)
	require.Equal(t, end, f.At)
	require.False(t, s.j.Recovering())
	s.run(40 * time.Second)
	require.Equal(t, []string{"reboot-recovery", "stall", "stream-down"}, s.bounds())
	require.Equal(t, "s-rtsp", findingOf(t, s.findings(), "stream-down").Row)
	require.Equal(t, "out-srt", findingOf(t, s.findings(), "stall").Row)

	// The tool alone, for 25 s.
	s, end = after(t, "resume", 25*time.Second, 200*time.Second)
	require.True(t, s.j.Recovering())
	s.run(time.Minute)
	require.Empty(t, s.findings())
	require.Equal(t, []string{"reboot-recovery", "1", "200", "200"}, s.times("reboot-recovery"))
	require.Equal(t, []soak.Span{{From: end.Add(-25*time.Second - soak.SampleEvery), To: end, Why: "resume"}}, s.clock().Pauses)
}

func TestJudgeSuspendIsPauseNotStall(t *testing.T) {
	s := newJaScene(t)
	s.run(time.Minute)
	s.pause("suspend", 10*time.Minute)
	end := s.at
	// The players have what they had, and need 30 s to read again.
	s.frozen = s.all
	s.run(30 * time.Second)
	s.frozen = nil
	s.run(5 * time.Minute)

	require.Empty(t, s.findings(), "no stall")
	require.Equal(t, []string{"reboot-recovery", "1", "30", "30"}, s.times("reboot-recovery"))
	c := s.clock()
	require.Equal(t, []soak.Span{{From: end.Add(-10*time.Minute - soak.SampleEvery), To: end, Why: "suspend"}}, c.Pauses)
	require.Equal(t, 10*time.Minute, c.Paused)
	require.False(t, c.Stopped)
}

func TestJudgeWindowsAreForgotten(t *testing.T) {
	s := newJaScene(t)
	s.run(time.Minute)
	begin := s.at
	s.feed(rec(soak.Event{At: begin, Row: "edit-live", Kind: "planned", Streams: []string{"s-rtp"}, Window: time.Minute}))
	s.feed(mark("planned-restart", begin))
	s.start = heartbeat(t0).Server.Start + 500
	s.run(time.Minute)
	s.pause("gap", 5*time.Minute)
	s.run(time.Minute)
	require.True(t, s.seam().SpanExcused("s-rtp", begin, begin.Add(time.Second)))
	require.True(t, s.seam().Excused("stall", "s-rtp", begin))

	// A heartbeat a minute, for 4 hours and a little.
	s.minutes(245)
	require.False(t, s.seam().SpanExcused("", begin.Add(-time.Hour), s.at), "what ended more than 4 h ago is dropped")
	require.False(t, s.seam().Excused("stall", "s-rtp", begin))
	closed, ok := s.seam().RestartClosed()
	require.True(t, ok, "when the last restart's window closed is kept")
	require.Equal(t, begin.Add(soak.SampleEvery), closed, "with the second report of the players")
	require.Empty(t, s.findings())
}

func TestJudgeResumeBeforeItsHeartbeat(t *testing.T) {
	// From a resume mark to the heartbeat after it, the pause is open: what
	// a pause on the same boot excuses is excused, and no more, since the
	// boot is not known yet.
	s := newJaScene(t)
	s.run(time.Minute)
	last := s.at.Add(-soak.SampleEvery)
	s.pause("resume", 30*time.Second)
	seam := s.seam()
	require.True(t, seam.Excused("stall", "s-udp", s.at))
	require.True(t, seam.Excused("webhook-missing", "", last))
	require.False(t, seam.Excused("stall", "s-udp", last.Add(-time.Second)))
	require.False(t, seam.Excused("transcoder-exit", "abr-nv", s.at))
	require.False(t, seam.Excused("server-restart", "", s.at))
	require.True(t, seam.SpanExcused("", s.at, s.at.Add(time.Hour)))
	require.False(t, seam.SpanExcused("", last.Add(-time.Minute), last))
	require.Equal(t, time.Second, seam.SpanOutside("s-udp", last.Add(-time.Second), s.at.Add(time.Hour)))
	require.False(t, s.j.Recovering())
	s.run(time.Minute)
	require.Empty(t, s.findings())
	require.False(t, seam.Excused("stall", "s-udp", s.at))

	// A tool that starts again before its first heartbeat: the pause has no
	// length, and no player has reported yet that the window could wait
	// for, so it closes with the heartbeat that opens it.
	s = &jaScene{t: t, j: soak.NewJudge(plan), at: t0, began: start, units: map[string]uint64{}, players: soak.Players(plan)}
	s.feed(mark("run-start", t0), mark("clock-start", t0), mark("resume", t0))
	s.run(40 * time.Second)
	require.False(t, s.j.Recovering())
	require.Empty(t, s.clock().Pauses, "the clock has no heartbeat to count from")
	require.Empty(t, s.findings())
	require.Equal(t, []string{"reboot-recovery", "1", "0", "0"}, s.times("reboot-recovery"))
	require.True(t, s.seam().Excused("webhook-missing", "", t0.Add(120*time.Second)))
}

func TestJudgeSuspendBeforeItsHeartbeat(t *testing.T) {
	// A tool that wakes from a suspend writes in no fixed order: a player's
	// report or a capture window may come before the heartbeat that shows
	// the pause. A time far enough after the last heartbeat lies in it.
	s := newJaScene(t)
	s.run(time.Minute)
	last := s.at.Add(-soak.SampleEvery)
	seam := s.seam()
	near, far := last.Add(soak.GapPause+soak.SampleEvery), last.Add(soak.GapPause+soak.SampleEvery+time.Second)
	require.False(t, seam.Excused("stall", "s-udp", near), "a heartbeat may still come in time")
	require.False(t, seam.SpanExcused("s-udp", last, near))
	require.Equal(t, near.Sub(last), seam.SpanOutside("s-udp", last, near))
	require.True(t, seam.Excused("stall", "s-udp", far))
	require.True(t, seam.Excused("player-reconnects", "s-udp", far))
	require.True(t, seam.Excused("webhook-missing", "", far))
	require.False(t, seam.Excused("transcoder-exit", "abr-nv", far), "the boot is not known yet")
	require.False(t, seam.Excused("server-restart", "", far))
	require.False(t, seam.Excused("conform", "s-udp", far), "a bound of the span rule")
	require.True(t, seam.SpanExcused("s-udp", last.Add(-time.Minute), far), "a window that was in flight")
	require.Equal(t, time.Minute, seam.SpanOutside("s-udp", last.Add(-time.Minute), far), "the pause began with the last heartbeat")
	require.False(t, s.j.Recovering())

	// The reports of the players come first, their units where they were,
	// then a capture window that was in flight, whose span is in monotonic
	// time and so ends where the host fell asleep, and then the heartbeat,
	// which ends the pause.
	asleep := last.Add(5 * time.Second)
	require.False(t, seam.SpanExcused("s-udp", asleep.Add(-8*time.Second), asleep.Add(time.Second)))
	require.False(t, seam.Excused("stall", "s-udp", asleep))
	s.pause("suspend", 10*time.Minute)
	for _, p := range s.players {
		s.feed(rec(soak.Progress{At: s.at.Add(-time.Second), Row: p.Row, Connected: true, Units: 1000 + s.units[p.Row]}))
	}
	require.True(t, seam.SpanExcused("s-udp", asleep.Add(-8*time.Second), asleep.Add(time.Second)), "a record of after the pause was read")
	require.Equal(t, 3*time.Second, seam.SpanOutside("s-udp", asleep.Add(-8*time.Second), asleep.Add(time.Second)))
	require.True(t, seam.Excused("stall", "s-udp", asleep))
	require.False(t, seam.Excused("stall", "s-udp", last.Add(-time.Second)), "before the last heartbeat")
	require.False(t, seam.SpanExcused("s-udp", last.Add(-time.Minute), last))
	require.Empty(t, s.findings())
	s.frozen = s.all
	s.run(30 * time.Second)
	require.True(t, s.j.Recovering())
	require.False(t, seam.Excused("stall", "s-udp", last.Add(-time.Second)), "before the pause")
	require.True(t, seam.Excused("stall", "s-udp", far))
	s.frozen = nil
	s.run(time.Minute)
	require.Empty(t, s.findings())
	require.Equal(t, []soak.Span{{From: last, To: last.Add(10*time.Minute + soak.SampleEvery), Why: "suspend"}}, s.clock().Pauses)

	// A wall clock that was set back leaves the records of before it ahead
	// of the heartbeats: for no longer than to the next heartbeat.
	s.feed(rec(soak.Event{At: s.at.Add(time.Hour), Row: "reload", Kind: "hold", Got: "wrap", Value: 60}))
	require.True(t, seam.Excused("stall", "s-udp", s.at))
	s.run(soak.SampleEvery)
	require.False(t, seam.Excused("stall", "s-udp", s.at))
	require.False(t, seam.SpanExcused("s-udp", s.at.Add(-time.Minute), s.at))

	// A run that has no heartbeat yet has no pause to see.
	fresh := newJaScene(t)
	require.False(t, fresh.seam().Excused("stall", "s-udp", t0.Add(time.Hour)))
	require.False(t, fresh.seam().SpanExcused("", t0, t0.Add(time.Hour)))
}

func TestJudgeRecoveryNeedsNewProgress(t *testing.T) {
	// The first reports after a wake or a quick restart hold what the players
	// read before it, and the status still says that every stream runs. Then
	// nothing comes for 40 s.
	stale := func(s *jaScene) {
		s.run(soak.SampleEvery)
		require.True(t, s.j.Recovering(), "progress of before the window")
		s.frozen = s.all
		s.sample = func(b *soak.Sample) { jaStates(b, "no_input", plan.Streams...) }
		s.run(40 * time.Second)
		s.frozen, s.sample = nil, nil
		s.run(time.Minute)
	}
	s := newJaScene(t)
	s.run(time.Minute)
	s.pause("suspend", time.Hour)
	stale(s)
	require.Empty(t, s.findings())
	require.False(t, s.j.Recovering())
	require.Equal(t, []string{"reboot-recovery", "1", "50", "50"}, s.times("reboot-recovery"))

	s = newJaScene(t)
	s.run(time.Minute)
	s.feed(mark("planned-restart", s.at.Add(-5*time.Second)))
	s.start = 9000
	stale(s)
	require.Empty(t, s.findings())
	require.Equal(t, []string{"restart-recovery", "1", "55", "55"}, s.times("restart-recovery"))

	// Nor does a status of before the pause close the window.
	s = newJaScene(t)
	s.run(time.Minute)
	s.pause("gap", 5*time.Minute)
	s.sample = func(b *soak.Sample) { b.APIErr, b.Streams = "timeout", nil }
	s.run(30 * time.Second)
	require.True(t, s.j.Recovering(), "no heartbeat has read the status")
	s.sample = nil
	s.run(soak.SampleEvery)
	require.False(t, s.j.Recovering())
	require.Equal(t, []string{"reboot-recovery", "1", "30", "30"}, s.times("reboot-recovery"))

	// A heartbeat that the guard refused is written without its streams, and
	// takes nothing back.
	s = newJaScene(t)
	s.run(time.Minute)
	s.pause("gap", 5*time.Minute)
	s.frozen = s.all
	s.run(soak.SampleEvery)
	s.frozen = nil
	s.sample = func(b *soak.Sample) { b.Streams = nil }
	s.run(soak.SampleEvery)
	require.False(t, s.j.Recovering())
	require.Equal(t, []string{"reboot-recovery", "1", "10", "10"}, s.times("reboot-recovery"))
}

func TestJudgePauseInsideRecovery(t *testing.T) {
	down := func(b *soak.Sample) { jaStates(b, "no_input", plan.Streams...) }

	// Awake for 20 s between two suspends: the time asleep is no recovery.
	s := newJaScene(t)
	s.run(time.Minute)
	from := s.at.Add(-soak.SampleEvery)
	s.pause("suspend", time.Hour)
	awake := s.at
	s.frozen, s.sample = s.all, down
	s.run(20 * time.Second)
	require.True(t, s.j.Recovering())
	s.pause("suspend", 8*time.Hour)
	// The players' reports and an event come before the heartbeat, and the
	// reports show progress of before the sleep.
	for _, p := range s.players {
		s.units[p.Row] += 5
		s.feed(rec(soak.Progress{At: s.at.Add(-time.Second), Row: p.Row, Connected: true, Units: 1000 + s.units[p.Row]}))
	}
	s.feed(rec(soak.Event{At: s.at.Add(-time.Second), Row: "reload", Kind: "hold", Got: "recovery", Value: 60}))
	require.True(t, s.j.Recovering())
	require.Empty(t, s.findings())
	s.run(20 * time.Second)
	s.frozen, s.sample = nil, nil
	s.run(time.Minute)
	require.Empty(t, s.findings())
	require.False(t, s.j.Recovering())
	require.Equal(t, []string{"reboot-recovery", "1", "20", "20"}, s.times("reboot-recovery"))
	require.Zero(t, s.seam().SpanOutside("", from, s.at.Add(-time.Minute)), "the two pauses and what lies between them")
	require.True(t, s.seam().Excused("stall", "s-udp", awake.Add(10*time.Second)))

	// The reports of before the heartbeat close no window, though every
	// stream ran when the host fell asleep again.
	s = newJaScene(t)
	s.run(time.Minute)
	s.pause("suspend", time.Hour)
	s.frozen = s.all
	s.run(soak.SampleEvery)
	s.pause("suspend", 8*time.Hour)
	for _, p := range s.players {
		s.units[p.Row] += 5
		s.feed(rec(soak.Progress{At: s.at.Add(-time.Second), Row: p.Row, Connected: true, Units: 1000 + s.units[p.Row]}))
	}
	require.True(t, s.j.Recovering())
	require.Empty(t, s.findings())

	// A crash of the tool 40 s before the window's limit, for 60 s, which no
	// gap alone would show.
	s = newJaScene(t)
	s.run(time.Minute)
	s.pause("suspend", time.Hour)
	s.frozen, s.sample = s.all, down
	s.run(870 * time.Second)
	s.pause("resume", 40*time.Second)
	s.run(100 * time.Second)
	require.Empty(t, s.findings())
	s.frozen, s.sample = nil, nil
	s.run(time.Minute)
	require.Empty(t, s.findings())
	require.Equal(t, []string{"reboot-recovery", "1", "100", "100"}, s.times("reboot-recovery"))

	// A suspend in the recovery after a reboot: a build that fails while the
	// host comes up is still expected, and a crash of the server is not.
	s, failures, exits := jaCounting(t)
	s.pause("reboot", 2*time.Minute)
	s.frozen = s.all
	s.run(20 * time.Second)
	s.pause("suspend", 10*time.Minute)
	*failures, *exits = 2, 1
	s.run(20 * time.Second)
	require.Empty(t, s.findings())
	s.restarts = 1
	s.run(20 * time.Second)
	require.Equal(t, []string{"server-restart"}, s.bounds())

	// The planned restart: asleep before the new start, then after it.
	s = newJaScene(t)
	s.run(time.Minute)
	s.feed(mark("planned-restart", s.at))
	s.frozen, s.sample = s.all, func(b *soak.Sample) { b.ProcErr = "gone"; down(b) }
	s.run(20 * time.Second)
	s.pause("suspend", 8*time.Hour)
	s.start, s.sample = 9000, down
	s.run(30 * time.Second)
	s.pause("suspend", time.Hour)
	s.run(40 * time.Second)
	require.Empty(t, s.findings())
	require.True(t, s.j.Recovering())
	s.frozen, s.sample = nil, nil
	s.run(time.Minute)
	require.Empty(t, s.findings())
	require.False(t, s.j.Recovering())
	// 10 s to the last heartbeat before the first sleep, 20 s to that before
	// the second, and 40 s.
	require.Equal(t, []string{"restart-recovery", "1", "70", "70"}, s.times("restart-recovery"))
	require.Equal(t, []string{"reboot-recovery", "1", "40", "40"}, s.times("reboot-recovery"))

	// Its limit counts the time awake alone, and a mark that came after the
	// last heartbeat is moved by no more than what followed it.
	s = newJaScene(t)
	s.run(time.Minute)
	s.feed(mark("planned-restart", s.at.Add(-4*time.Second)))
	s.frozen = s.all
	s.pause("suspend", 8*time.Hour)
	s.start = 9000
	s.run(100 * time.Second)
	s.pause("suspend", time.Hour)
	s.run(200 * time.Second)
	require.Empty(t, s.findings())
	require.True(t, s.j.Recovering())
	s.run(20 * time.Second)
	f := findingOf(t, s.findings(), "restart-recovery")
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, 300.0, f.Value)

	// Progress on both sides of a pause does not close the window either.
	s = newJaScene(t)
	s.run(time.Minute)
	s.feed(mark("planned-restart", s.at))
	s.start, s.sample = 9000, down
	s.run(30 * time.Second)
	s.pause("suspend", 40*time.Second)
	s.sample = nil
	s.run(soak.SampleEvery)
	require.True(t, s.j.Recovering())
	_, ok := s.seam().RestartClosed()
	require.False(t, ok)
	s.run(soak.SampleEvery)
	require.False(t, s.j.Recovering())
	require.Equal(t, []string{"restart-recovery", "1", "30", "30"}, s.times("restart-recovery"))
}

func TestJudgeCheckpointKeepsThePauses(t *testing.T) {
	// A checkpoint keeps the offset of a time and not its location: the
	// clock's last pause is the same one after it.
	s := newJaScene(t)
	s.at = s.at.In(time.FixedZone("", 20700)) // 05:45, which is no test host's own
	s.run(time.Minute)
	s.pause("gap", 5*time.Minute)
	s.run(time.Minute)
	require.False(t, s.j.Recovering())
	b, err := json.Marshal(s.j)
	require.NoError(t, err)
	s.j, err = soak.LoadJudge(plan, b)
	require.NoError(t, err)
	s.frozen = s.all
	s.run(soak.SampleEvery)
	require.False(t, s.j.Recovering(), "no pause came after the checkpoint")
	require.Len(t, s.clock().Pauses, 1)
}
