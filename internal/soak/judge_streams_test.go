package soak_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// jaFailures is the series of a stream's failure restarts, and jaExits that
// of the exits of its transcoder.
func jaFailures(stream string) string {
	return soak.SeriesKey("openstreamer_stream_restarts_total", map[string]string{"stream": stream, "reason": "failure"})
}

func jaExits(stream string) string {
	return soak.SeriesKey("openstreamer_transcoder_exits_total", map[string]string{"stream": stream})
}

// jaCounting is a scene of one minute whose heartbeats show the failure
// restarts of s-udp, with the category "pipeline", and the exits of the
// child of abr-nv, as the test sets them.
func jaCounting(t testing.TB) (s *jaScene, failures, exits *float64) {
	t.Helper()
	s, failures, exits = newJaScene(t), new(float64), new(float64)
	s.sample = jaCounters(failures, exits)
	s.run(time.Minute)
	return s, failures, exits
}

// jaCounters shows the two counters of jaCounting in a heartbeat.
func jaCounters(failures, exits *float64) func(*soak.Sample) {
	return func(b *soak.Sample) {
		if b.Metrics != nil {
			b.Metrics[jaFailures("s-udp")], b.Metrics[jaExits("abr-nv")] = *failures, *exits
		}
		for i := range b.Streams {
			if b.Streams[i].Name == "s-udp" {
				b.Streams[i].Restarts, b.Streams[i].LastErr = uint64(*failures), "pipeline"
			}
		}
	}
}

// failover feeds the planned event of a failover or of a flap at the
// scene's time, and returns that time.
func (s *jaScene) failover(row string) time.Time {
	s.feed(rec(soak.Event{At: s.at, Row: row, Kind: "planned", Streams: []string{"s-fo", "s-vod"}, Window: 270 * time.Second}))
	return s.at
}

// active feeds an active-input event of a row: the backup is active, or
// the primary again.
func (s *jaScene) active(row string, at time.Time, backup bool) {
	ev := soak.Event{At: at, Row: row, Kind: "active-input", Streams: []string{"s-fo"}}
	if backup {
		ev.Value = 1
	}
	s.feed(rec(ev))
}

func TestJudgeAPIDownS1(t *testing.T) {
	j := soak.NewJudge(plan)
	feedHeartbeats(j, t0, 30*time.Minute, func(i int, s *soak.Sample) {
		if i >= 60 && i < 67 {
			s.Healthz, s.APIErr = false, "timeout"
		}
	}) // 70 s
	f := findingOf(t, soak.JaSeamOf(j).Findings(), "api-down")
	require.Equal(t, soak.S1, f.Severity)
	require.False(t, f.Review)
	require.True(t, soak.JaSeamOf(j).Clock().Stopped)
	require.Empty(t, soak.JaSeamOf(j).Clock().Pauses)
	require.Equal(t, "heartbeat", f.Row)
	require.Equal(t, t0.Add(10*time.Minute), f.At)
	require.Equal(t, t0.Add(10*time.Minute+60*time.Second), f.End)
	require.Equal(t, 70.0, f.Value)
	require.Equal(t, 6, f.Count, "the first of the seven is under the bound")
	require.Equal(t, "timeout", f.Text)
	require.Len(t, soak.JaSeamOf(j).Findings(), 1)

	// One heartbeat is under the bound, and two are S2. Each of the three
	// readings counts.
	j = soak.NewJudge(plan)
	feedHeartbeats(j, t0, 30*time.Minute, func(i int, s *soak.Sample) {
		switch i {
		case 10:
			s.Healthz = false
		case 20:
			s.APIErr = "refused"
		case 21, 81:
			s.MetricsErr = "timeout"
		case 80:
			s.MetricsErr = "parse"
		}
	})
	require.Len(t, soak.JaSeamOf(j).Findings(), 2)
	f = findingOf(t, soak.JaSeamOf(j).Findings(), "api-down")
	require.Equal(t, t0.Add(200*time.Second), f.At)
	require.Equal(t, soak.S2, f.Severity)
	require.Equal(t, 20.0, f.Value)
	require.Equal(t, "timeout", f.Text)
	require.Equal(t, 2, f.Count, "a second episode that starts in the same hour is the same finding")
	require.Equal(t, t0.Add(810*time.Second), f.End)
	parse := findingOf(t, soak.JaSeamOf(j).Findings(), "metrics-parse")
	require.Equal(t, soak.S2, parse.Severity)
	require.Equal(t, "series", parse.Row)
	require.Equal(t, t0.Add(800*time.Second), parse.At)
	require.Equal(t, 1.0, parse.Value)
	require.Equal(t, 1, parse.Count)
}

func TestJudgeStepsLeaveOutPauses(t *testing.T) {
	// A crash of the tool for 30 s is a pause, though no gap: with no player
	// to wait for, its recovery ends with the heartbeat that opens it, and
	// that heartbeat's step is no time of the server's.
	s := newJaScene(t)
	s.players = nil
	s.run(time.Minute)
	s.sample = func(b *soak.Sample) { b.Healthz = false }
	from := s.at
	s.run(soak.SampleEvery)
	s.pause("resume", 30*time.Second)
	s.run(20 * time.Second)
	f := findingOf(t, s.findings(), "api-down")
	require.Equal(t, from, f.At)
	require.Equal(t, 20.0, f.Value, "10 s before the pause and 10 s after it")

	// A heartbeat without its streams adds nothing to a stream's time, and
	// does not end it.
	s = newJaScene(t)
	s.run(time.Minute)
	from = s.at
	down := func(b *soak.Sample) { jaStates(b, "no_input", "s-hls") }
	s.sample = down
	s.run(20 * time.Second)
	s.sample = func(b *soak.Sample) { b.Streams = nil }
	s.run(40 * time.Second)
	require.Empty(t, s.findings())
	s.sample = down
	s.run(20 * time.Second)
	f = findingOf(t, s.findings(), "stream-down")
	require.Equal(t, "s-hls", f.Row)
	require.Equal(t, from, f.At)
	require.Equal(t, 40.0, f.Value)
}

// TestJudgeHealthyRun: a run in which nothing goes wrong gives no finding of
// any rule, whichever lane's. It has the records of a synthetic day but the
// guard's, which stand for a leak, the source's first report and the ends of
// the operations that are open as it stops. It lasts longer than the 24
// counted hours after which a measure that never comes is silent.
func TestJudgeHealthyRun(t *testing.T) {
	t.Parallel()
	j := soak.NewJudge(plan)
	feedStart(j, t0)
	s := synthetic{to: t0.Add(26 * time.Hour), players: soak.Players(plan)}
	table := soak.Timetable()
	for at := t0; at.Before(s.to); at = at.Add(soak.SampleEvery) {
		for _, c := range table {
			for _, begin := range starts(c, at, at.Add(soak.SampleEvery)) {
				if !begin.Add(c.Length).After(s.to) {
					s.run(c, begin)
				}
			}
		}
		s.regular(at)
		for _, r := range s.due(at) {
			if r.Guard == nil {
				feedRecords(j, r)
			}
		}
		feedRecords(j, rec(heartbeat(at)))
		for _, p := range s.players {
			feedRecords(j, rec(progressAt(p, at)))
		}
	}
	require.Empty(t, j.Findings())
	require.False(t, j.Clock().Stopped)
	require.Equal(t, 26*time.Hour-soak.SampleEvery, j.Clock().Counted)
}

func TestJudgeMemoryFlat(t *testing.T) {
	j := soak.NewJudge(plan)
	h2 := feedSyntheticDay(t, j, 2*time.Hour) // 300 series per sample; returns HeapInuse after runtime.GC
	h24 := feedSyntheticDay(t, j, 22*time.Hour)
	require.Less(t, h24, h2+16<<20)
	// The day holds a record of the guard at every full hour, which is a
	// secret, and the mark that grades it none. No rule files anything else.
	findings := j.Findings()
	require.Len(t, findings, 24)
	for _, f := range findings {
		require.Equal(t, "secret", f.Bound, f.ID)
		require.Equal(t, soak.SeverityNone, f.Severity, f.ID)
	}
	require.False(t, j.Recovering())
	c := j.Clock()
	require.Equal(t, 24*time.Hour-soak.SampleEvery, c.Counted)
	require.False(t, c.Stopped)
	require.Empty(t, c.Pauses)

	// The failovers of the day were timed, and nothing else was.
	times := soak.JaSeamOf(j).Table(t, "Recovery times", 1)
	require.Equal(t, []string{"8", "8"}, jaRow(t, times, "switch")[2:])
	require.Equal(t, []string{"12", "12"}, jaRow(t, times, "failback")[2:])
	require.NotEqual(t, "0", jaRow(t, times, "switch")[1])
	require.Equal(t, []string{"reboot-recovery", "0", "-", "-"}, jaRow(t, times, "reboot-recovery"))
}

func TestJudgeCoreTables(t *testing.T) {
	t.Parallel()
	s := newJaScene(t)
	n := 0.0
	s.sample = func(b *soak.Sample) {
		jaCounters(&n, new(float64))(b)
		delete(b.Metrics, jaFailures("s-tpl")) // a series that no heartbeat holds
	}
	s.run(time.Minute)
	n = 1
	begin := s.failover("failover")
	s.run(10 * time.Second)
	s.active("failover", begin.Add(8*time.Second), true)
	s.run(190 * time.Second)
	s.active("failover", begin.Add(192*time.Second), false)
	resume := mark("resume", s.at.Add(20*time.Second))
	resume.Mark.PlanHash = "fedcba9876543210"
	s.at = s.at.Add(20 * time.Second)
	s.feed(resume)
	s.run(time.Minute)

	seam := s.seam()
	restarts := seam.Table(t, "Failure restarts", 1)
	require.Equal(t, []string{"Stream", "Counted", "Excused", "Counted by category", "Excused by category"}, restarts.Head)
	require.Len(t, restarts.Rows, len(plan.Streams))
	require.Equal(t, []string{"s-udp", "1", "0", "pipeline 1", "-"}, jaRow(t, restarts, "s-udp"))
	require.Equal(t, []string{"s-vod", "0", "0", "-", "-"}, jaRow(t, restarts, "s-vod"))
	require.Equal(t, []string{"s-tpl", "-", "-", "-", "-"}, jaRow(t, restarts, "s-tpl"))
	require.Equal(t, []string{"s-udp", "-", "-", "-", "-"}, jaRow(t, seam.Table(t, "Failure restarts", 0), "s-udp"), "nothing was read before the clock-start")

	times := seam.Table(t, "Recovery times", 1)
	require.Equal(t, []string{"Kind", "Count", "Max s", "p99 s"}, times.Head)
	require.Equal(t, [][]string{
		{"recovery", "0", "-", "-"},
		{"switch", "1", "8", "8"},
		{"failback", "1", "12", "12"},
		{"restart-recovery", "0", "-", "-"},
		{"reboot-recovery", "1", "10", "10"},
	}, times.Rows)

	starts := seam.Table(t, "Run starts", 1)
	require.Equal(t, []string{"At", "Mark", "Plan", "Plan changed"}, starts.Head)
	require.Equal(t, [][]string{
		{"2026-12-15T03:41:00Z", "run-start", "0123456789abcdef", "no"},
		{"2026-12-15T03:41:00Z", "clock-start", "-", "no"},
		{"2026-12-15T03:45:40Z", "resume", "fedcba9876543210", "yes"},
	}, starts.Rows)
	require.Equal(t, starts, seam.Table(t, "Run starts", 3), "the starts of the run are in every day's report")

	// The 99th percentile is under the longest of a hundred and more.
	s.players = nil
	for i := range 120 {
		begin = s.failover("failover")
		s.run(10 * time.Second)
		s.active("failover", begin.Add(time.Duration(1+i%3)*time.Second), true)
		s.run(190 * time.Second)
		s.active("failover", begin.Add(190*time.Second), false)
	}
	begin = s.failover("failover")
	s.run(20 * time.Second)
	s.active("failover", begin.Add(15*time.Second), true)
	require.Equal(t, []string{"switch", "122", "15", "8"}, jaRow(t, seam.Table(t, "Recovery times", 1), "switch"))

	// Every start above the 64 that the table lists is counted.
	for range 70 {
		s.feed(mark("resume", s.at))
	}
	starts = seam.Table(t, "Run starts", 1)
	require.Len(t, starts.Rows, 65)
	require.Equal(t, []string{"-", "and 9 more", "-", "-"}, starts.Rows[64])
}

func TestJudgeStallOutsideWindow(t *testing.T) {
	s := newJaScene(t)
	s.run(time.Minute)
	rose := s.at.Add(-soak.SampleEvery) // the last report that rose
	s.feed(rec(soak.Event{At: s.at, Row: "edit-live", Kind: "planned", Streams: []string{"s-rtp"}, Window: 5 * time.Minute}))
	s.frozen = func(row string) bool { return row == "out-rtsp" }
	s.run(20 * time.Second)
	require.Empty(t, s.findings(), "10 s without progress")
	s.run(10 * time.Second)
	f := findingOf(t, s.findings(), "stall")
	require.Equal(t, soak.FindingID("stall", "out-rtsp", rose), f.ID)
	require.Equal(t, soak.S2, f.Severity)
	require.Equal(t, "out-rtsp", f.Row)
	require.Equal(t, rose, f.At)
	require.Equal(t, 20.0, f.Value)
	require.False(t, f.Review)
	require.True(t, s.clock().Stopped)
	s.run(100 * time.Second)
	f = findingOf(t, s.findings(), "stall")
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, 120.0, f.Value)
	require.Equal(t, s.at.Add(-soak.SampleEvery), f.End)
	require.Len(t, s.findings(), 1)

	// A player that starts again counts from 0, which is no stall, and a
	// report of a row that is no player's is not read.
	s = newJaScene(t)
	s.run(time.Minute)
	clear(s.units)
	s.run(time.Minute)
	s.feed(rec(soak.Progress{At: s.at, Row: "decode-probe", Units: 7}), rec(soak.Progress{At: s.at, Row: "decode-probe", Units: 7}))
	s.run(time.Minute)
	require.Empty(t, s.findings())
}

func TestJudgeStallAtAWindowsEnd(t *testing.T) {
	// A player that stops in the last seconds of a planned window, where no
	// heartbeat sees it stand still: the time is recovery's.
	s := newJaScene(t)
	s.run(time.Minute)
	begin := s.at
	s.feed(rec(soak.Event{At: begin, Row: "edit-live", Kind: "planned", Streams: []string{"s-rtp"}, Window: 25 * time.Second}))
	s.run(20 * time.Second)
	s.frozen = func(row string) bool { return row == "out-rtsp-udp" }
	s.run(40 * time.Second) // to 25 s after the window
	require.Empty(t, s.findings())
	s.run(10 * time.Second)
	f := findingOf(t, s.findings(), "recovery")
	require.Equal(t, begin.Add(25*time.Second), f.At)
	require.Equal(t, 35.0, f.Value)
	require.Equal(t, []string{"recovery"}, s.bounds())

	// One that stops after the window stalls.
	s = newJaScene(t)
	s.run(time.Minute)
	s.feed(rec(soak.Event{At: s.at, Row: "edit-live", Kind: "planned", Streams: []string{"s-rtp"}, Window: 20 * time.Second}))
	s.run(30 * time.Second)
	s.frozen = func(row string) bool { return row == "out-rtsp-udp" }
	s.run(30 * time.Second)
	require.Equal(t, []string{"stall"}, s.bounds())
}

func TestJudgeSwitchAndFailback(t *testing.T) {
	// window is a failover whose backup is active after on, and whose
	// primary is again after back from its return; a negative time is an
	// event that never comes. It is fed for d.
	window := func(row string, on, back, d time.Duration) *jaScene {
		s := newJaScene(t)
		s.run(time.Minute)
		begin := s.failover(row)
		away := 3 * time.Minute
		if row == "flap" {
			away = 2 * time.Minute
		}
		for end := begin.Add(d); s.at.Before(end); {
			next := s.at.Add(soak.SampleEvery)
			s.run(soak.SampleEvery)
			if at := begin.Add(on); on >= 0 && !at.Before(s.at.Add(-soak.SampleEvery)) && at.Before(next) {
				s.active(row, at, true)
			}
			if at := begin.Add(away + back); back >= 0 && !at.Before(s.at.Add(-soak.SampleEvery)) && at.Before(next) {
				s.active(row, at, false)
			}
		}
		return s
	}

	s := window("failover", 25*time.Second, 50*time.Second, 6*time.Minute)
	begin := t0.Add(time.Minute)
	f := findingOf(t, s.findings(), "switch")
	require.Equal(t, soak.S2, f.Severity)
	require.Equal(t, "failover", f.Row)
	require.Equal(t, begin, f.At)
	require.Equal(t, 25.0, f.Value)
	f = findingOf(t, s.findings(), "failback")
	require.Equal(t, soak.S2, f.Severity)
	require.Equal(t, begin.Add(3*time.Minute), f.At)
	require.Equal(t, 50.0, f.Value)
	require.Equal(t, []string{"failback", "switch"}, s.bounds())
	require.Equal(t, []string{"switch", "1", "25", "25"}, s.times("switch"))
	require.Equal(t, []string{"failback", "1", "50", "50"}, s.times("failback"))
	// Only up to the window's first fail-back.
	s.active("failover", s.at, true)
	s.active("failover", s.at.Add(5*time.Minute), false)
	s.run(time.Minute)
	require.Equal(t, []string{"failback", "1", "50", "50"}, s.times("failback"))
	require.Len(t, s.findings(), 2)

	// In time, both.
	s = window("failover", 8*time.Second, 12*time.Second, 6*time.Minute)
	require.Empty(t, s.findings())
	require.Equal(t, []string{"failback", "1", "12", "12"}, s.times("failback"))
	// A primary that is active before the 3 minutes are over is in time.
	s = newJaScene(t)
	s.run(time.Minute)
	s.failover("failover")
	s.active("failover", begin.Add(8*time.Second), true)
	s.run(3 * time.Minute)
	s.active("failover", begin.Add(176*time.Second), false)
	s.run(3 * time.Minute)
	require.Empty(t, s.findings())
	require.Equal(t, []string{"failback", "1", "0", "0"}, s.times("failback"))

	// A server that never leaves its lost primary, and one that never
	// leaves the backup.
	s = window("failover", -1, -1, 6*time.Minute)
	f = findingOf(t, s.findings(), "switch")
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, 180.0, f.Value)
	require.Equal(t, []string{"switch"}, s.bounds())
	require.Equal(t, []string{"switch", "1", "180", "180"}, s.times("switch"))
	s = window("failover", 8*time.Second, -1, 10*time.Minute)
	f = findingOf(t, s.findings(), "failback")
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, 180.0, f.Value)
	require.Equal(t, []string{"failback"}, s.bounds())

	// A flap's primary is back every 10 s: staying on it is right, and its
	// fail-back counts from the flap's end.
	s = window("flap", -1, -1, 6*time.Minute)
	require.Empty(t, s.findings())
	s = window("flap", 5*time.Second, 50*time.Second, 6*time.Minute)
	f = findingOf(t, s.findings(), "failback")
	require.Equal(t, "flap", f.Row)
	require.Equal(t, soak.S2, f.Severity)
	require.Equal(t, begin.Add(2*time.Minute), f.At)
	require.Equal(t, []string{"failback"}, s.bounds())

	// In the middle of a flap a server goes to and fro. Its fail-back is the
	// first return from the flap's end on, or none at all.
	fro := func(back time.Duration) *jaScene {
		s := newJaScene(t)
		s.run(time.Minute)
		s.failover("flap")
		s.active("flap", begin.Add(5*time.Second), true)
		s.run(40 * time.Second)
		s.active("flap", begin.Add(35*time.Second), false)
		s.run(30 * time.Second)
		if back != 0 {
			s.active("flap", begin.Add(65*time.Second), true)
			s.run(50 * time.Second)
		}
		if back > 0 {
			s.run(back)
			s.active("flap", begin.Add(2*time.Minute+back), false)
		}
		s.run(5 * time.Minute)
		return s
	}
	s = fro(-1)
	f = findingOf(t, s.findings(), "failback")
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, begin.Add(2*time.Minute), f.At)
	require.Equal(t, []string{"failback", "1", "180", "180"}, s.times("failback"))
	s = fro(50 * time.Second)
	require.Equal(t, 50.0, findingOf(t, s.findings(), "failback").Value)
	require.Equal(t, []string{"failback"}, s.bounds())
	require.Equal(t, []string{"switch", "1", "5", "5"}, s.times("switch"), "the first of the window")
	s = fro(0) // on the primary at the flap's end
	require.Empty(t, s.findings())
	require.Equal(t, []string{"failback", "1", "0", "0"}, s.times("failback"))
	// An event may come before the heartbeat that would settle it.
	s = newJaScene(t)
	s.run(time.Minute)
	s.failover("flap")
	s.active("flap", begin.Add(5*time.Second), true)
	s.run(2 * time.Minute)
	s.active("flap", begin.Add(115*time.Second), false)
	s.active("flap", begin.Add(125*time.Second), true)
	s.run(5 * time.Minute)
	require.Empty(t, s.findings())
	require.Equal(t, []string{"failback", "1", "0", "0"}, s.times("failback"))

	// A pause in the window ends its reading.
	s = newJaScene(t)
	s.run(time.Minute)
	s.failover("failover")
	s.run(10 * time.Second)
	s.pause("gap", 5*time.Minute)
	s.run(5 * time.Minute)
	require.Empty(t, s.findings())
	s.failover("failover")
	s.pause("gap", 2*time.Minute)
	s.active("failover", s.at, true)
	s.run(time.Minute)
	require.Empty(t, s.findings())
}

func TestJudgeUnplannedRestartS1(t *testing.T) {
	s := newJaScene(t)
	s.restarts = 3 // of the unit, before the run: a baseline
	s.run(time.Minute)
	require.Empty(t, s.findings())
	s.sample = func(b *soak.Sample) { b.ProcErr = "gone" }
	s.start = 9000
	s.run(20 * time.Second)
	require.Empty(t, s.findings(), "a heartbeat that did not read the process says nothing")
	s.sample = nil
	at := s.at
	s.run(time.Minute)
	f := findingOf(t, s.findings(), "server-restart")
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, "process", f.Row)
	require.Equal(t, at, f.At)
	require.Equal(t, 1.0, f.Value)
	require.Equal(t, 1, f.Count)
	require.False(t, f.Review)
	require.True(t, s.clock().Stopped)
	require.Len(t, s.findings(), 1)

	// The unit's count alone.
	s = newJaScene(t)
	s.run(time.Minute)
	s.restarts = 1
	s.run(time.Minute)
	require.Equal(t, []string{"server-restart"}, s.bounds())
}

func TestJudgePauseHidesNoCrash(t *testing.T) {
	// paused is a run that paused for two minutes, changed by then before
	// the first heartbeat after it, and went on for a minute.
	paused := func(kind string, then func(s *jaScene, failures, exits *float64)) (s *jaScene, end time.Time) {
		s, failures, exits := jaCounting(t)
		s.pause(kind, 2*time.Minute)
		then(s, failures, exits)
		end = s.at
		s.run(time.Minute)
		return s, end
	}

	s, end := paused("resume", func(s *jaScene, _, _ *float64) { s.start = 9000 })
	f := findingOf(t, s.findings(), "server-restart")
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, end, f.At, "at the pause's end")
	require.Len(t, s.findings(), 1)

	s, end = paused("resume", func(s *jaScene, _, _ *float64) { s.restarts++ })
	require.Equal(t, end, findingOf(t, s.findings(), "server-restart").At)

	s, end = paused("resume", func(_ *jaScene, failures, exits *float64) { *failures, *exits = 1, 1 })
	f = findingOf(t, s.findings(), "transcoder-exit")
	require.Equal(t, "abr-nv", f.Row)
	require.Equal(t, soak.S2, f.Severity)
	require.Equal(t, end, f.At)
	f = findingOf(t, s.findings(), "stream-restart")
	require.Equal(t, "s-udp", f.Row)
	require.Equal(t, soak.S2, f.Severity)
	require.Len(t, s.findings(), 2)
	for _, kind := range []string{"gap", "suspend"} {
		s, _ = paused(kind, func(_ *jaScene, failures, _ *float64) { *failures = 3 })
		require.Equal(t, soak.S1, findingOf(t, s.findings(), "stream-restart").Severity, kind)
		require.Len(t, s.findings(), 1)
	}

	// After a reboot every process is new, and the counters are at 0.
	s, _ = paused("reboot", func(*jaScene, *float64, *float64) {})
	require.Empty(t, s.findings())
	s, _ = paused("reboot", func(_ *jaScene, failures, exits *float64) { *failures, *exits = 2, 1 })
	require.Empty(t, s.findings(), "what failed while the host came up is recovery")
	require.Equal(t, []string{"s-udp", "0", "2", "-", "pipeline 2"}, jaRow(t, s.seam().Table(t, "Failure restarts", 1), "s-udp"))

	// Only the unit's count shows a crash on the new boot.
	s, end = paused("reboot", func(s *jaScene, _, _ *float64) { s.restarts = 1 })
	f = findingOf(t, s.findings(), "server-restart")
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, end, f.At)
	require.Len(t, s.findings(), 1)
	s, failures, exits := jaCounting(t)
	s.pause("reboot", 2*time.Minute)
	s.restarts = 2
	s.sample = func(b *soak.Sample) { b.ProcErr = "gone" }
	s.run(10 * time.Second)
	require.Empty(t, s.findings())
	s.sample = jaCounters(failures, exits)
	end = s.at
	s.run(time.Minute)
	require.Equal(t, end, findingOf(t, s.findings(), "server-restart").At)
}

func TestJudgeStreamRestart(t *testing.T) {
	t.Parallel()
	s, failures, _ := jaCounting(t)
	*failures = 1
	at := s.at
	s.run(time.Minute)
	f := findingOf(t, s.findings(), "stream-restart")
	require.Equal(t, soak.FindingID("stream-restart", "s-udp", at), f.ID)
	require.Equal(t, soak.S2, f.Severity)
	require.Equal(t, "s-udp", f.Row)
	require.Equal(t, at, f.At)
	require.Equal(t, 1.0, f.Value)
	require.Equal(t, 1, f.Count)
	require.Equal(t, "pipeline", f.Text)
	require.Len(t, s.findings(), 1)
	// Three within 24 hours are S1, in the one finding.
	*failures = 2
	s.run(time.Minute)
	require.Equal(t, soak.S2, findingOf(t, s.findings(), "stream-restart").Severity)
	*failures = 3
	s.run(time.Minute)
	f = findingOf(t, s.findings(), "stream-restart")
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, 3.0, f.Value)
	require.Equal(t, at, f.At)
	require.Equal(t, []string{"s-udp", "3", "0", "pipeline 3", "-"}, jaRow(t, s.seam().Table(t, "Failure restarts", 1), "s-udp"))

	// Two that are 25 hours apart are two findings, never an S1.
	s, failures, _ = jaCounting(t)
	s.players = nil
	*failures = 1
	s.minutes(25 * 60)
	*failures = 2
	s.minutes(5)
	require.Equal(t, []string{"stream-restart", "stream-restart"}, s.bounds())
	for _, f := range s.findings() {
		require.Equal(t, soak.S2, f.Severity)
		require.Equal(t, 1.0, f.Value)
	}

	// The windows that excuse a rise count it apart.
	excused := map[string]func(s *jaScene){
		"a planned window of the stream": func(s *jaScene) {
			s.feed(rec(soak.Event{At: s.at, Row: "edit-rebuild", Kind: "planned", Streams: []string{"s-udp"}, Window: time.Minute}))
		},
		"the planned restart": func(s *jaScene) { s.feed(mark("planned-restart", s.at)) },
		"a planned restart, and a new process that counts from 0": func(s *jaScene) {
			s.feed(mark("planned-restart", s.at))
			s.start = 9000
		},
		"the recovery after a reboot": func(s *jaScene) { s.pause("reboot", 2*time.Minute) },
	}
	for name, open := range excused {
		s, failures, _ = jaCounting(t)
		open(s)
		*failures = 1
		s.run(time.Minute)
		require.Empty(t, s.findings(), name)
		require.Equal(t, []string{"s-udp", "0", "1", "-", "pipeline 1"}, jaRow(t, s.seam().Table(t, "Failure restarts", 1), "s-udp"), name)
	}
	// A rise that the heartbeat after a window shows fell in it, or not.
	s, failures, _ = jaCounting(t)
	s.feed(rec(soak.Event{At: s.at, Row: "edit-rebuild", Kind: "planned", Streams: []string{"s-udp"}, Window: 5 * time.Second}))
	s.run(10 * time.Second)
	*failures = 1
	s.run(time.Minute)
	require.Empty(t, s.findings())

	// Those that do not.
	counted := map[string]func(s *jaScene){
		"the recovery of a pause on the same boot": func(s *jaScene) { s.pause("gap", 2*time.Minute) },
		"a resume": func(s *jaScene) { s.pause("resume", 30*time.Second) },
		"a planned window of another stream": func(s *jaScene) {
			s.feed(rec(soak.Event{At: s.at, Row: "edit-live", Kind: "planned", Streams: []string{"s-rtp"}, Window: time.Minute}))
		},
		"a planned window of the stream that ended before it": func(s *jaScene) {
			s.feed(rec(soak.Event{At: s.at.Add(-time.Minute), Row: "edit-rebuild", Kind: "planned", Streams: []string{"s-udp"}, Window: 40 * time.Second}))
		},
		"a restart window that closed more than a heartbeat ago": func(s *jaScene) { s.feed(mark("planned-restart", s.at)); s.start = 9000; s.run(30 * time.Second) },
	}
	for name, open := range counted {
		s, failures, _ = jaCounting(t)
		open(s)
		*failures = 1
		s.run(time.Minute)
		f := findingOf(t, s.findings(), "stream-restart")
		require.Equal(t, soak.S2, f.Severity, name)
		require.Equal(t, []string{"stream-restart"}, s.bounds(), name)
	}

	// A counter that starts again at 0, with the server or with its stream,
	// is no rise; what a new process shows first counts from 0.
	s = newJaScene(t)
	churn := 4.0 // of the run's first heartbeat: a baseline
	s.sample = func(b *soak.Sample) { b.Metrics[jaFailures("s-churn")] = churn }
	s.run(time.Minute)
	churn = 0
	s.run(time.Minute)
	require.Empty(t, s.findings(), "the stream was made again")
	churn = 1
	s.run(time.Minute)
	f = findingOf(t, s.findings(), "stream-restart")
	require.Equal(t, "s-churn", f.Row)
	require.Equal(t, 1.0, f.Value)
	require.Empty(t, f.Text, "no category")
	require.Equal(t, []string{"s-churn", "1", "0", "other 1", "-"}, jaRow(t, s.seam().Table(t, "Failure restarts", 1), "s-churn"))

	s, failures, _ = jaCounting(t)
	*failures = 5
	s.run(time.Minute)
	*failures, s.start = 0, 9000
	s.run(time.Minute)
	require.Equal(t, []string{"server-restart", "stream-restart"}, s.bounds())
	require.Equal(t, 5.0, findingOf(t, s.findings(), "stream-restart").Value, "the new process counts from 0")
	*failures, s.start = 2, 9500
	s.run(time.Minute)
	f = findingOf(t, s.findings(), "stream-restart")
	require.Equal(t, 7.0, f.Value, "the 2 of the next process count")
	require.Equal(t, soak.S1, f.Severity)

	// A new process may show at once more than the one before it had.
	s, failures, _ = jaCounting(t)
	*failures = 1
	s.run(time.Minute)
	*failures, s.start = 2, 9000
	s.run(time.Minute)
	require.Equal(t, 3.0, findingOf(t, s.findings(), "stream-restart").Value, "1, and the 2 of the new process")

	// A stream that is made again counts from 0, though each life fails as
	// often as the one before. Between two lives neither the metrics nor the
	// status has it.
	const churned = "soakrt-c0"
	for name, hide := range map[string]func(b *soak.Sample){
		"the metrics": func(*soak.Sample) {},
		"the status":  func(b *soak.Sample) { b.MetricsErr, b.Metrics = "timeout", nil },
	} {
		s = newJaScene(t)
		s.run(time.Minute)
		lives := func(alive bool, failed uint64) {
			s.sample = func(b *soak.Sample) {
				if alive {
					b.Streams = append(b.Streams, soak.StreamState{Name: churned, State: "running", Runtime: true, Restarts: failed})
					b.Metrics[jaFailures(churned)], b.Metrics[jaExits(churned)] = float64(failed), float64(failed)
				}
				hide(b)
			}
			s.run(soak.SampleEvery)
		}
		for range 4 {
			lives(true, 0)
			lives(true, 1)
			lives(false, 0)
			lives(true, 1) // one that failed before a heartbeat saw it
			lives(false, 0)
		}
		f = findingOf(t, s.findings(), "stream-restart")
		require.Equal(t, churned, f.Row, name)
		require.Equal(t, 8.0, f.Value, name)
		require.Equal(t, soak.S1, f.Severity, name)
		if name == "the metrics" {
			require.Equal(t, 8.0, findingOf(t, s.findings(), "transcoder-exit").Value)
		}
	}
	// The exits count from 0 in every generation, while the stream stays. A
	// heartbeat that read neither says nothing of either counter.
	s, _, exits := jaCounting(t)
	*exits = 1
	s.run(10 * time.Second)
	base := s.sample
	s.sample = func(b *soak.Sample) {
		b.APIErr, b.MetricsErr, b.Streams, b.Metrics = "timeout", "timeout", nil, nil
	}
	s.run(10 * time.Second)
	s.sample = base
	s.run(10 * time.Second)
	s.sample = func(b *soak.Sample) { b.MetricsErr, b.Metrics = "timeout", nil } // the status lists the stream
	s.run(10 * time.Second)
	s.sample = base
	s.run(10 * time.Second)
	require.Equal(t, 1.0, findingOf(t, s.findings(), "transcoder-exit").Value)
	s.sample = func(b *soak.Sample) { delete(b.Metrics, jaExits("abr-nv")) }
	s.run(10 * time.Second)
	s.sample = base
	s.run(10 * time.Second)
	require.Equal(t, 2.0, findingOf(t, s.findings(), "transcoder-exit").Value)
	s.sample = func(b *soak.Sample) { // and here it does not
		b.MetricsErr, b.Metrics = "timeout", nil
		b.Streams = slices.DeleteFunc(b.Streams, func(st soak.StreamState) bool { return st.Name == "abr-nv" })
	}
	s.run(10 * time.Second)
	s.sample = base
	s.run(10 * time.Second)
	require.Equal(t, 3.0, findingOf(t, s.findings(), "transcoder-exit").Value)

	// The restarts of an edit are no failure.
	s, _, _ = jaCounting(t)
	edits := 0.0
	s.sample = func(b *soak.Sample) {
		b.Metrics[soak.SeriesKey("openstreamer_stream_restarts_total", map[string]string{"stream": "s-udp", "reason": "edit"})] = edits
	}
	for range 28 {
		edits++
		s.run(10 * time.Second)
	}
	require.Empty(t, s.findings())

	// Without the metrics, the status has the same counter.
	s, failures, _ = jaCounting(t)
	*failures = 1
	base = s.sample
	s.sample = func(b *soak.Sample) {
		base(b)
		b.MetricsErr, b.Metrics = "timeout", nil
	}
	s.run(10 * time.Second)
	s.sample = base
	s.run(time.Minute)
	f = findingOf(t, s.findings(), "stream-restart")
	require.Equal(t, 1.0, f.Value)
	require.Equal(t, 1, f.Count, "the metrics show the same rise, once")
	require.Equal(t, "pipeline", f.Text)

	// A child that dies is started again inside its stream's generation.
	s, _, exits = jaCounting(t)
	*exits = 1
	at = s.at
	s.run(time.Minute)
	f = findingOf(t, s.findings(), "transcoder-exit")
	require.Equal(t, soak.FindingID("transcoder-exit", "abr-nv", at), f.ID)
	require.Equal(t, soak.S2, f.Severity)
	require.Equal(t, "abr-nv", f.Row)
	require.Empty(t, f.Text)
	require.Equal(t, []string{"transcoder-exit"}, s.bounds())
	*exits = 3
	s.run(time.Minute)
	require.Equal(t, soak.S1, findingOf(t, s.findings(), "transcoder-exit").Severity)

	// The streams outside the plan are counted too, and forgotten once the
	// server lists many more than it has.
	s, _, _ = jaCounting(t)
	s.players = nil
	live := 0
	s.sample = func(b *soak.Sample) {
		name := "live/" + string(rune('a'+live%26)) + string(rune('a'+live/26))
		b.Streams = append(b.Streams, soak.StreamState{Name: name, State: "running", Runtime: true})
		b.Metrics[jaFailures(name)] = 0
		if live == 3 {
			b.Metrics[jaFailures(name)] = 1
		}
		live++
	}
	s.run(100 * soak.SampleEvery)
	f = findingOf(t, s.findings(), "stream-restart")
	require.Equal(t, "live/da", f.Row)
	require.Equal(t, 1.0, f.Value, "a series that comes after the run's first heartbeat counts from 0")
	rows := s.seam().Table(t, "Failure restarts", 1).Rows
	require.Len(t, rows, len(plan.Streams)+1)
	require.Equal(t, []string{"live/da", "1", "0", "other 1", "-"}, rows[len(rows)-1])
}

func TestJudgeHostStarvedNeedsGrade(t *testing.T) {
	s := newJaScene(t)
	s.run(2 * time.Minute)
	s.sample = func(b *soak.Sample) {
		b.Host.CPUBusy = 0.97
		jaStates(b, "backoff", "s-hls")
	}
	at := s.at
	s.run(time.Minute)
	f := findingOf(t, s.findings(), "stream-down")
	require.Equal(t, soak.FindingID("stream-down", "s-hls", at), f.ID)
	require.Equal(t, soak.S2, f.Severity)
	require.Equal(t, "backoff", f.Text)
	require.True(t, f.Review)
	require.Equal(t, "starved", f.Why)
	require.Equal(t, time.Minute, s.clock().Starved)
	require.False(t, s.clock().Stopped, "it waits for a grade")
	s.run(2 * time.Minute)
	f = findingOf(t, s.findings(), "stream-down")
	require.Equal(t, soak.S1, f.Severity)
	require.True(t, f.Review)
	require.False(t, s.clock().Stopped)

	changed := s.feed(rec(soak.Mark{At: s.at, Kind: "grade", Finding: f.ID, Severity: soak.S1, Reason: "confirmed"}))
	require.Len(t, changed, 1)
	require.False(t, changed[0].Review)
	require.Equal(t, "starved", changed[0].Why)
	require.Equal(t, soak.S1, changed[0].Severity)
	require.Equal(t, []string{f.ID}, s.clock().StoppedBy)
	s.run(10 * time.Second)
	require.False(t, findingOf(t, s.findings(), "stream-down").Review, "the grade holds when the finding goes on")
	require.True(t, s.clock().Stopped)

	// The heartbeat that ends a pause adds no time, and may be starved.
	after := newJaScene(t)
	after.run(time.Minute)
	after.pause("gap", 5*time.Minute)
	after.start = 9000
	after.sample = func(b *soak.Sample) { b.Host.CPUBusy = 0.97 }
	after.run(soak.SampleEvery)
	require.Zero(t, after.clock().Starved)
	f = findingOf(t, after.findings(), "server-restart")
	require.True(t, f.Review)
	require.Equal(t, "starved", f.Why)
	require.False(t, after.clock().Stopped)

	// A finding that opens after the starved minutes waits for nothing.
	s.sample = func(b *soak.Sample) { jaStates(b, "backoff", "s-udp") }
	s.run(time.Minute)
	require.Len(t, s.findings(), 2)
	for _, f := range s.findings() {
		require.Equal(t, f.Row == "s-hls", f.Why == "starved", f.ID)
		require.False(t, f.Review, f.ID)
	}
}

func TestJudgeSourceExitNeedsGrade(t *testing.T) {
	exit := func(s *jaScene, row string, streams ...string) {
		s.feed(rec(soak.Event{At: s.at.Add(-2 * time.Second), Row: row, Kind: "source-exit", Streams: streams, Got: "exited"}))
	}
	s := newJaScene(t)
	s.run(time.Minute)
	exit(s, "in-hls", "s-hls")
	s.frozen = func(row string) bool { return row == "play-s-hls" || row == "out-srt" }
	s.sample = func(b *soak.Sample) {
		b.Host.CPUBusy = 0.97 // a cause that the controller can check comes first
		jaStates(b, "no_input", "s-hls", "s-udp")
	}
	s.run(time.Minute)
	require.Equal(t, []string{"stall", "stall", "stream-down", "stream-down"}, s.bounds())
	for _, f := range s.findings() {
		require.True(t, f.Review, f.ID)
		if f.Row == "s-hls" || f.Row == "play-s-hls" {
			require.Equal(t, "source-exit", f.Why, f.ID)
		} else {
			require.Equal(t, "starved", f.Why, f.ID)
		}
	}
	require.False(t, s.clock().Stopped)

	// More than 30 s after the exit, a finding is the server's.
	s = newJaScene(t)
	s.run(time.Minute)
	exit(s, "in-hls", "s-hls")
	s.run(40 * time.Second)
	s.sample = func(b *soak.Sample) { jaStates(b, "no_input", "s-hls") }
	s.run(time.Minute)
	f := findingOf(t, s.findings(), "stream-down")
	require.False(t, f.Review)
	require.Empty(t, f.Why)
	require.True(t, s.clock().Stopped)

	// The source of s-srtc listens for the server's caller, and ends when a
	// planned window of the stream stops that: such an exit is expected, and
	// explains nothing. Outside a window it does.
	for _, planned := range []bool{true, false} {
		s = newJaScene(t)
		s.run(time.Minute)
		if planned {
			s.feed(rec(soak.Event{At: s.at.Add(-5 * time.Second), Row: "storm", Kind: "planned", Streams: []string{"s-srtc"}, Window: 10 * time.Second}))
		}
		exit(s, "in-srt-caller", "s-srtc")
		s.sample = func(b *soak.Sample) { jaStates(b, "no_input", "s-srtc") }
		s.run(time.Minute)
		f = findingOf(t, s.findings(), "stream-down")
		require.Equal(t, "s-srtc", f.Row)
		require.Equal(t, !planned, f.Review)
		require.Equal(t, planned, s.clock().Stopped)
	}

	// No other source is excused so: MediaMTX ends in a failover's window of
	// s-fo, and takes s-hls and s-rtsp with it.
	s = newJaScene(t)
	s.run(time.Minute)
	s.failover("failover")
	s.at = s.at.Add(soak.SampleEvery)
	exit(s, "in-rtsp", "s-fo", "s-hls", "s-rtsp")
	s.sample = func(b *soak.Sample) { jaStates(b, "no_input", "s-fo", "s-hls", "s-rtsp") }
	s.run(time.Minute)
	require.Equal(t, []string{"stream-down", "stream-down", "switch"}, s.bounds())
	for _, f := range s.findings() {
		require.True(t, f.Review, f.ID)
		require.Equal(t, "source-exit", f.Why, f.ID)
	}
	require.False(t, s.clock().Stopped)
}

func TestJudgeReviewBounds(t *testing.T) {
	t.Parallel()
	s := newJaScene(t)
	s.players = nil
	s.run(time.Minute)
	for range 9 {
		s.pause("gap", 2*time.Minute)
		s.run(30 * time.Second)
	}
	require.Empty(t, s.findings(), "nine pauses")
	s.pause("gap", 2*time.Minute)
	at := s.at
	s.run(30 * time.Second)
	s.pause("gap", 2*time.Minute)
	s.run(30 * time.Second)
	require.Len(t, s.clock().Pauses, 11)
	f := findingOf(t, s.findings(), "pauses")
	require.Equal(t, soak.FindingID("pauses", "clock", at), f.ID)
	require.Equal(t, "clock", f.Row)
	require.Equal(t, soak.S2, f.Severity)
	require.Equal(t, 11.0, f.Value)
	require.True(t, f.Review)
	require.Equal(t, "review-bound", f.Why)
	require.False(t, s.clock().Stopped)
	require.Len(t, s.findings(), 1)

	changed := s.feed(rec(soak.Mark{At: s.at, Kind: "grade", Finding: f.ID, Reason: "tool-fault"}))
	require.Len(t, changed, 1)
	s.run(30 * time.Second)
	f = findingOf(t, s.findings(), "pauses")
	require.Equal(t, soak.SeverityNone, f.Severity)
	require.False(t, f.Review)
	require.False(t, s.clock().Stopped)

	// The paused time, the starts of the tool and the starved time.
	s = newJaScene(t)
	s.players = nil
	s.run(time.Minute)
	s.pause("gap", 24*time.Hour)
	s.run(time.Minute)
	f = findingOf(t, s.findings(), "paused-hours")
	require.Equal(t, "clock", f.Row)
	require.True(t, f.Review)
	require.InDelta(t, 24, f.Value, 0.01)
	require.Len(t, s.findings(), 1)

	s = newJaScene(t)
	s.players = nil
	s.run(time.Minute)
	for range 3 {
		s.pause("resume", 30*time.Second)
		s.run(time.Minute)
	}
	f = findingOf(t, s.findings(), "tool-restarts")
	require.Equal(t, "tool", f.Row)
	require.Equal(t, 3.0, f.Value)
	require.Equal(t, soak.S2, f.Severity)
	require.Equal(t, "review-bound", f.Why)
	require.Equal(t, t0.Add(time.Minute+30*time.Second), f.At, "from the first of the 24 hours")
	require.False(t, s.clock().Stopped)
	require.Len(t, s.findings(), 1)

	// Three more, once those are more than 24 hours old, are a finding from
	// the first of them on.
	s.minutes(25 * 60)
	again := s.at.Add(30 * time.Second)
	for range 3 {
		s.pause("resume", 30*time.Second)
		s.run(time.Minute)
	}
	require.Equal(t, []string{"tool-restarts", "tool-restarts"}, s.bounds())
	require.Equal(t, again, s.findings()[1].At)

	s = newJaScene(t)
	s.players = nil
	s.minutes(2)
	s.sample = func(b *soak.Sample) { b.Host.CPUBusy = 0.97 }
	s.minutes(12*60 - 1)
	require.Empty(t, s.findings())
	s.minutes(2)
	require.Equal(t, 12*time.Hour+time.Minute, s.clock().Starved)
	f = findingOf(t, s.findings(), "starved-hours")
	require.Equal(t, "host", f.Row)
	require.True(t, f.Review)
	require.Equal(t, "starved", f.Why, "the first of the reasons that hold")
	require.False(t, s.clock().Stopped)
}

func TestJudgeIgnoresPreClockStart(t *testing.T) {
	s := &jaScene{t: t, j: soak.NewJudge(plan), at: t0, began: start, units: map[string]uint64{}}
	down := func(from time.Time) func(*soak.Sample) {
		return func(b *soak.Sample) {
			if !b.At.Before(from) && b.At.Before(from.Add(5*time.Minute)) {
				jaStates(b, "no_input", "s-hls")
			}
		}
	}
	s.feed(mark("run-start", t0))
	s.sample = down(t0.Add(10 * time.Minute))
	s.run(time.Hour)
	f := findingOf(t, s.findings(), "stream-down")
	require.True(t, f.Calibration)
	require.Equal(t, soak.FindingID("stream-down", "s-hls", t0.Add(10*time.Minute))+".cal", f.ID)
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, 300.0, f.Value)
	require.False(t, s.clock().Stopped)

	s.feed(mark("clock-start", s.at))
	require.False(t, s.clock().Stopped)
	s.sample = down(s.at.Add(10 * time.Minute))
	s.run(time.Hour)
	require.Len(t, s.findings(), 2)
	f = s.findings()[1]
	require.False(t, f.Calibration)
	require.Equal(t, soak.FindingID("stream-down", "s-hls", t0.Add(70*time.Minute)), f.ID)
	require.Equal(t, soak.S1, f.Severity)
	require.Equal(t, []string{f.ID}, s.clock().StoppedBy)
	require.True(t, s.findings()[0].Calibration)
}

func TestJudgeCountsStartAtClockStart(t *testing.T) {
	// counted is a run whose counters rise by 2 before the clock-start, and
	// by after an hour after it.
	counted := func(after float64) *jaScene {
		s := &jaScene{t: t, j: soak.NewJudge(plan), at: t0, began: start, units: map[string]uint64{}}
		failures, exits := new(float64), new(float64)
		s.sample = jaCounters(failures, exits)
		s.feed(mark("run-start", t0))
		s.run(time.Minute)
		for range 3 {
			s.pause("resume", 30*time.Second)
			s.run(time.Minute)
		}
		*failures, *exits = 1, 1
		s.run(time.Minute)
		*failures, *exits = 2, 2
		s.run(10 * time.Minute)
		s.feed(mark("clock-start", s.at))
		s.run(time.Hour)
		*failures, *exits = 2+after, 2+after
		s.run(time.Minute)
		return s
	}

	s := counted(1)
	require.Equal(t, []string{"stream-restart", "stream-restart", "tool-restarts", "transcoder-exit", "transcoder-exit"}, s.bounds())
	for _, bound := range []string{"stream-restart", "transcoder-exit"} {
		var cal, run []soak.Finding
		for _, f := range s.findings() {
			switch {
			case f.Bound != bound:
			case f.Calibration:
				cal = append(cal, f)
			default:
				run = append(run, f)
			}
		}
		require.Len(t, cal, 1, bound)
		require.Equal(t, 2.0, cal[0].Value, bound)
		require.Equal(t, soak.S2, cal[0].Severity, bound)
		require.Len(t, run, 1, bound)
		require.Equal(t, 1.0, run[0].Value, bound)
		require.Equal(t, soak.S2, run[0].Severity, "never an S1: the sum starts again at the mark")
	}
	f := findingOf(t, s.findings(), "tool-restarts")
	require.True(t, f.Calibration)
	require.Equal(t, 4.0, f.Value, "the start and the three resumes")
	require.Equal(t, t0, f.At)

	s = counted(0)
	for _, f := range s.findings() {
		require.True(t, f.Calibration, f.ID)
	}
	require.Len(t, s.findings(), 3)
	require.False(t, s.clock().Stopped)

	// A budget of the whole run is no count of 24 hours: one that is still
	// reached at the mark opens a finding again there.
	s = &jaScene{t: t, j: soak.NewJudge(plan), at: t0, began: start, units: map[string]uint64{}}
	s.feed(mark("run-start", t0))
	s.run(time.Minute)
	for range 10 {
		s.pause("gap", 2*time.Minute)
		s.run(30 * time.Second)
	}
	require.True(t, findingOf(t, s.findings(), "pauses").Calibration)
	began := s.at.Add(-5 * time.Second)
	s.feed(mark("clock-start", began))
	s.run(time.Minute)
	require.Equal(t, []string{"pauses", "pauses"}, s.bounds())
	f = s.findings()[0]
	require.False(t, f.Calibration)
	require.Equal(t, began, f.At)
	require.Equal(t, 10.0, f.Value)
	require.True(t, f.Review)
	require.False(t, s.clock().Stopped)
}

func TestJudgeEpisodeSpanningClockStartCounts(t *testing.T) {
	s := &jaScene{t: t, j: soak.NewJudge(plan), at: t0, began: start, units: map[string]uint64{}, players: soak.Players(plan)}
	s.feed(mark("run-start", t0))
	s.run(20 * time.Minute)
	from := s.at
	s.sample = func(b *soak.Sample) { jaStates(b, "backoff", "s-hls") }
	s.frozen = func(row string) bool { return row == "out-srt" }
	s.run(20 * time.Minute)
	began := s.at
	require.Equal(t, began.Hour(), from.Hour(), "both start in the same hour")
	s.feed(mark("clock-start", began))
	require.False(t, s.clock().Stopped)
	s.run(2 * time.Hour)

	for _, bound := range []string{"stream-down", "stall"} {
		var of []soak.Finding
		for _, f := range s.findings() {
			if f.Bound == bound {
				of = append(of, f)
			}
		}
		require.Len(t, of, 2, bound)
		run, cal := of[0], of[1]
		require.True(t, cal.Calibration, bound)
		require.Equal(t, began, cal.End, "the episode before the mark ends at it")
		require.Equal(t, soak.S1, cal.Severity, bound)
		require.False(t, run.Calibration, bound)
		require.Equal(t, began, run.At, bound)
		require.Equal(t, soak.S1, run.Severity, bound)
		require.Equal(t, s.at.Add(-soak.SampleEvery), run.End, bound)
		require.Equal(t, run.ID+".cal", cal.ID, bound)
		require.Contains(t, s.clock().StoppedBy, run.ID)
		require.NotContains(t, s.clock().StoppedBy, cal.ID)
	}
	require.Len(t, s.findings(), 4)
	require.InDelta(t, 7200, findingOf(t, s.findings()[:1], "stall").Value, 10)

	// The same for a server that does not answer, and for a player that
	// does not come back after a planned window.
	s = &jaScene{t: t, j: soak.NewJudge(plan), at: t0, began: start, units: map[string]uint64{}, players: soak.Players(plan)}
	s.feed(mark("run-start", t0))
	s.run(20 * time.Minute)
	s.feed(rec(soak.Event{At: s.at, Row: "edit-live", Kind: "planned", Streams: []string{"s-rtmp"}, Window: time.Minute}))
	s.sample = func(b *soak.Sample) { b.MetricsErr, b.Metrics = "parse", nil }
	s.frozen = func(row string) bool { return row == "out-srt" }
	s.run(5 * time.Minute)
	began = s.at
	s.feed(mark("clock-start", began))
	s.run(5 * time.Minute)
	require.Equal(t, []string{"api-down", "api-down", "metrics-parse", "metrics-parse", "recovery", "recovery"}, s.bounds())
	for i, f := range s.findings() {
		if i%2 == 0 {
			require.False(t, f.Calibration, f.ID)
			require.Equal(t, began, f.At, f.ID)
			continue
		}
		require.True(t, f.Calibration, f.ID)
		require.Equal(t, began, f.End, f.ID)
	}
	require.Equal(t, 290.0, findingOf(t, s.findings()[:1], "api-down").Value, "from the mark to the last heartbeat")
	require.Equal(t, 30.0, findingOf(t, s.findings()[2:3], "metrics-parse").Value, "the heartbeats since the mark")
	require.Equal(t, 290.0, findingOf(t, s.findings()[4:5], "recovery").Value)
	require.Equal(t, 230.0, findingOf(t, s.findings()[5:], "recovery").Value, "from the window's end to the last heartbeat before the mark")
}

func TestGradeSurvivesRejudge(t *testing.T) {
	// judged is the run with a stall of out-rtsp that lasts for d, graded
	// after 40 s of it.
	judged := func(d time.Duration) *jaScene {
		s := newJaScene(t)
		s.run(time.Minute)
		s.frozen = func(row string) bool { return row == "out-rtsp" }
		s.run(40 * time.Second)
		s.feed(rec(soak.Mark{At: s.at, Kind: "grade", Finding: "stall.out-rtsp.20261215T03", Reason: "tool-fault"}))
		s.run(d - 40*time.Second)
		s.frozen = nil
		s.run(time.Minute)
		return s
	}
	for _, d := range []time.Duration{40 * time.Second, 5 * time.Minute} {
		s := judged(d)
		f := findingOf(t, s.findings(), "stall")
		require.Equal(t, "stall.out-rtsp.20261215T03", f.ID)
		require.Equal(t, d.Seconds(), f.Value, "what the rule made of it")
		require.Equal(t, soak.SeverityNone, f.Severity, "the grade has the last word")
		require.False(t, f.Review)
		require.False(t, s.clock().Stopped)
	}

	// A grade that the ledger holds before its finding applies when the
	// finding appears: a rule that changed found it later.
	s := newJaScene(t)
	s.feed(rec(soak.Mark{At: t0, Kind: "grade", Finding: "stall.out-rtsp.20261215T03", Severity: soak.S3, Reason: "by-design"}))
	s.run(time.Minute)
	s.frozen = func(row string) bool { return row == "out-rtsp" }
	s.run(5 * time.Minute)
	f := findingOf(t, s.findings(), "stall")
	require.Equal(t, soak.S3, f.Severity)
	require.False(t, s.clock().Stopped)
}
