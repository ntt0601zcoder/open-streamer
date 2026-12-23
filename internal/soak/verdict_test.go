package soak

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// jvWeek is a clean run of 170 counted hours after an hour of calibration,
// stopped at some hours. The console's tab starts at hour 144.
var jvWeek = sync.OnceValue(func() map[int]*jvRun { return jvWeekOf(plan, 0, 30, 50, 80, 170) })

// jvWeekOf is such a run of a plan.
func jvWeekOf(p Plan, hours ...int) map[int]*jvRun {
	r := newJvRun(p)
	r.e.c.Start = time.Time{}
	r.beats(time.Hour)
	r.feed(mark("clock-start", r.at))
	r.tab = r.at.Add(144 * time.Hour)
	out, now := map[int]*jvRun{}, 0
	for _, hour := range hours {
		r.beats(time.Duration(hour-now) * time.Hour)
		now = hour
		out[hour] = r.clone(jvNoTest{})
	}
	return out
}

// jvPlanOf is the plan of one of the two runs, as ossoak init makes it.
func jvPlanOf(t *testing.T, id string) Plan {
	t.Helper()
	run, ok := RunByID(id)
	require.True(t, ok)
	p := plan
	p.NVENC = run.NVENC
	p.Streams = slices.DeleteFunc(slices.Clone(p.Streams), func(s string) bool {
		return slices.Contains(run.Without, s) || s == "abr-nv" && !run.NVENC
	})
	return p
}

// jvNoTest is the testing.TB of what no single test makes.
type jvNoTest struct{ testing.TB }

func (jvNoTest) Helper()                   {}
func (jvNoTest) Errorf(f string, v ...any) { panic(f) }
func (jvNoTest) FailNow()                  { panic("a clean run cannot be built") }

// jvAt is the clean week at an hour, the test's own.
func jvAt(t *testing.T, hour int) *jvRun {
	t.Helper()
	return jvWeek()[hour].clone(t)
}

// jvClockStart is the clock-start of the clean week.
var jvClockStart = t0.Add(time.Hour)

// epilogue feeds the planned restart, whose window closes after a minute,
// and the tab's samples of the ten minutes after it.
func (r *jvRun) epilogue() {
	r.feed(mark("planned-restart", r.at))
	r.e.windows = append(r.e.windows, fakeWindow{kind: "restart", from: r.at, to: r.at.Add(time.Minute)})
	r.base.Server.Start += 700000
	r.beats(11 * time.Minute)
}

func jvIDs(prefix string, rows ...string) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, prefix+r)
	}
	return out
}

func TestVerdictBeforeEpilogue(t *testing.T) {
	r := jvAt(t, 170)
	v, text := r.verdict(nil)
	require.Empty(t, v.Reasons)
	require.Equal(t, slices.Sorted(slices.Values(EpilogueConditions())), v.Pending)
	require.False(t, v.Pass)
	require.True(t, v.Go(StageBeforeRestart))
	require.False(t, v.Go(StageBeforeUninstall))
	require.False(t, v.Go(StageFinal))
	lines := strings.Split(string(text), "\n")
	require.Equal(t, "FAIL", lines[0])
	require.Subset(t, lines, v.Pending)

	// The restart, and the measure.
	r.epilogue()
	v, _ = r.verdict(nil)
	require.Empty(t, v.Reasons, "what was met stays met")
	require.Equal(t, slices.Sorted(slices.Values(UninstallConditions())), v.Pending)
	require.True(t, v.Go(StageBeforeRestart))
	require.True(t, v.Go(StageBeforeUninstall))
	require.False(t, v.Go(StageFinal))
	bad := r.clone(t)
	v, text = r.verdict(jvMeasured(r.m.s.At))
	require.True(t, v.Pass)
	require.True(t, v.Go(StageFinal))
	require.Empty(t, append(v.Reasons, v.Pending...))
	require.True(t, strings.HasPrefix(string(text), "PASS\n"))

	// A restart that did not recover is a reason, and no pending condition.
	f := bad.e.file("restart-recovery", "planned-restart", bad.m.s.At, 300)
	v, _ = bad.verdict(nil)
	require.Equal(t, []string{"finding:" + f.ID}, v.Reasons)
	require.False(t, v.Go(StageBeforeUninstall))
	require.False(t, v.Go(StageBeforeRestart))

	require.False(t, Verdict{Pass: true}.Go(Stage(9)))
}

// TestVerdictFollowsPlan: each of the two runs passes on its own, and asks
// for nothing of a stream that it leaves out.
func TestVerdictFollowsPlan(t *testing.T) {
	t.Parallel()
	for id, c := range map[string]struct {
		rows  int      // that the run leaves out
		spans []string // of what only that run has
	}{
		"ladders": {39, []string{
			"child-span:abr-nv", "child-span:abr-sw", "generation-span:abr-nv", "generation-span:abr-sw", "generation-span:s-rtmp",
			"pid-span:abr-nv", "pid-span:abr-sw", "source-span:in-srt-listener",
			"wrap-seen:out-abr-nv", "wrap-seen:out-abr-sw", "wrap-seen:out-hls-ts", "wrap-seen:out-httpts", "wrap-seen:out-srt",
		}},
		"protocols": {17, []string{ // 16 of streams, and gpu
			"child-span:abr-loop", "generation-span:s-fo", "generation-span:s-rtmp",
			"source-span:in-hls", "source-span:in-httpts", "source-span:in-rtp", "source-span:in-rtsp", "source-span:in-srt-caller", "source-span:in-udp",
			"wrap-seen:out-hls-ts", "wrap-seen:out-httpts", "wrap-seen:out-srt", "wrap-seen:play-s-fo",
		}},
	} {
		t.Run(id, func(t *testing.T) {
			p := jvPlanOf(t, id)
			week := jvWeekOf(p, 0, 170)

			// At its start it asks for the spans of its own streams, rows and sources.
			r := week[0]
			v, _ := r.verdict(nil)
			spans := slices.DeleteFunc(slices.Clone(v.Reasons), func(id string) bool {
				return !strings.Contains(id, "-span:") && !strings.HasPrefix(id, "wrap-seen:")
			})
			require.Equal(t, c.spans, spans)
			for _, r := range Rows() {
				if !p.Active(r) {
					require.NotContains(t, v.Reasons, "evidence:"+r.ID)
				}
			}
			require.Contains(t, v.Reasons, "evidence:sign-ins")
			require.Contains(t, v.Reasons, "srt-span")

			r = week[170]
			v, _ = r.verdict(nil)
			require.Empty(t, v.Reasons)
			require.True(t, v.Go(StageBeforeRestart))
			r.epilogue()
			u := jvMeasured(r.m.s.At)
			if id == "ladders" {
				u.DVRBytes = 4096 // it records nothing
			}
			v, text := r.verdict(u)
			require.True(t, v.Pass, "%v %v", v.Reasons, v.Pending)

			// The text and the report say what the run does not hold.
			out := jvParse(t, text).rows["Rows not in this run"]
			require.Len(t, out, c.rows+1, "the head is one")
			report, _ := r.report(t, 7)
			require.Equal(t, out, report.rows["Rows not in this run"])
			require.Len(t, report.rows["Rows"], len(Rows())-c.rows+1)
		})
	}
}

func TestSignInLife(t *testing.T) {
	const day = 24 * time.Hour
	opened := t0
	// Each case is a run of its own: what the hourly checks answer, and a
	// heartbeat where one matters.
	life := func() (r *jvRun, admitted func(after time.Duration, opened time.Time), expired func(after time.Duration)) {
		r = newJvRun(plan)
		r.beats(SampleEvery)
		admitted = func(after time.Duration, opened time.Time) { r.feed(jvSignIn(t0.Add(after), "admitted", opened)) }
		expired = func(after time.Duration) { r.feed(jvSignIn(t0.Add(after), "expired", opened)) }
		return r, admitted, expired
	}
	missing := func(r *jvRun) bool { return len(r.reasons("sign-in-life")) == 1 }
	// row is the condition's row in a report.
	row := func(t *testing.T, r *jvRun) []string {
		got, _ := r.report(t, 1)
		return got.rows["Pass conditions still missing"]["sign-in-life"]
	}
	at := func(x time.Time) string { return x.Format("2006-01-02 15:04:05") }
	pause := func(r *jvRun, from, d time.Duration, why string) {
		r.e.c.Pauses = append(r.e.c.Pauses, Span{From: t0.Add(from), To: t0.Add(from + d), Why: why})
	}

	t.Run("met", func(t *testing.T) {
		r, admitted, expired := life()
		require.True(t, missing(r))
		require.Equal(t, "-", row(t, r)[5], "nothing was opened")
		for h := range 7 * 24 {
			admitted(time.Duration(h)*time.Hour+time.Minute, opened)
		}
		require.True(t, missing(r))
		require.Equal(t, []string{"sign-in-life", "missing", "-", "-", "-", at(opened.Add(7 * day))}, row(t, r))
		expired(7*day + 2*time.Minute)
		require.False(t, missing(r))
		require.Nil(t, row(t, r))
		// The next one is no change, and what comes of it takes nothing back.
		admitted(7*day+time.Hour, opened.Add(7*day+2*time.Minute))
		admitted(7*day+2*time.Hour, opened.Add(7*day+90*time.Minute))
		require.False(t, missing(r))
	})

	t.Run("met late, after a suspend", func(t *testing.T) {
		r, admitted, expired := life()
		admitted(3*day, opened)
		pause(r, 3*day+time.Hour, 10*time.Hour, "suspend")
		admitted(7*day+5*time.Hour, opened) // by wall time its life is over
		require.True(t, missing(r))
		require.Equal(t, at(opened.Add(7*day+10*time.Hour)), row(t, r)[5])
		expired(7*day + 11*time.Hour)
		require.False(t, missing(r))
	})

	t.Run("the earliest time", func(t *testing.T) {
		r, admitted, _ := life()
		opened := t0.Add(5 * time.Hour)
		admitted(6*time.Hour, opened)
		pause(r, time.Hour, time.Hour, "suspend") // before it was opened
		pause(r, 4*time.Hour, 90*time.Minute, "suspend")
		require.Equal(t, at(opened.Add(7*day+30*time.Minute)), row(t, r)[5], "of one that it was opened in, the rest")
		pause(r, 10*time.Hour, 20*time.Minute, "resume")
		pause(r, 11*time.Hour, 3*time.Hour, "suspend")
		pause(r, 20*time.Hour, 2*time.Hour, "gap") // the host was awake
		require.Equal(t, at(opened.Add(7*day+3*time.Hour+50*time.Minute)), row(t, r)[5])
	})

	t.Run("waived by a server start", func(t *testing.T) {
		r, admitted, expired := life()
		admitted(time.Hour, opened)
		r.base.Server.Start += 100
		r.beats(SampleEvery)
		require.True(t, missing(r), "the first one stands until another is seen")
		admitted(3*time.Hour, opened.Add(2*time.Hour))
		require.False(t, missing(r))
		require.Equal(t, []string{"sign-in-life", "waived: the server started again", "-", "-", "-", "-"}, row(t, r))
		_, text := r.verdict(nil)
		require.Contains(t, strings.Split(string(text), "\n"), "sign-in-life: the server started again")
		// It may be shown all the same, by a run that goes on.
		expired(9 * day)
		require.Nil(t, row(t, r))
	})

	t.Run("waived by the time without a check", func(t *testing.T) {
		r, admitted, _ := life()
		admitted(time.Hour, opened)
		admitted(14*time.Hour, opened.Add(time.Hour+11*time.Hour+56*time.Minute))
		require.False(t, missing(r))
		require.Equal(t, "waived: 11 h 55 min or more without a check that admitted it", row(t, r)[1])
	})

	t.Run("missing without a reason", func(t *testing.T) {
		for name, after := range map[string]time.Duration{"the next hour": 0, "after 11:50": 11*time.Hour + 50*time.Minute} {
			t.Run(name, func(t *testing.T) {
				r, admitted, expired := life()
				admitted(time.Hour, opened)
				next := opened.Add(time.Hour + after)
				admitted(2*time.Hour+after, next)
				require.True(t, missing(r))
				require.Equal(t, at(next.Add(7*day)), row(t, r)[5], "the one that is in use now can show it")
				// A server start after it is no excuse for it.
				r.base.Server.Start += 100
				r.beats(SampleEvery)
				admitted(20*time.Hour, opened.Add(19*time.Hour))
				require.True(t, missing(r))
				expired(9 * day)
				require.False(t, missing(r))
			})
		}
	})

	t.Run("other answers", func(t *testing.T) {
		r, admitted, _ := life()
		admitted(time.Hour, opened)
		for _, c := range [][3]string{{"admitted", "refused"}, {"expired", "admitted"}, {"expired", "timeout"}, {"idle", "idle"}, {"restarted", "restarted"}} {
			r.feed(rec(Event{At: t0.Add(2 * time.Hour), Row: "sign-ins", Kind: "check", Expect: c[0], Got: c[1], Value: float64(t0.Add(time.Minute).Unix())}))
		}
		r.feed(rec(Event{At: t0.Add(2 * time.Hour), Row: "sign-in", Kind: "check", Expect: "admitted", Got: "admitted"}))
		require.True(t, missing(r))
		require.Equal(t, at(opened.Add(7*day)), row(t, r)[5])
	})

	t.Run("the clock-start", func(t *testing.T) {
		r, admitted, expired := life()
		admitted(time.Hour, opened)
		expired(2 * time.Hour)
		r.feed(mark("clock-start", r.at))
		require.True(t, missing(r), "what the calibration showed is not the run's")
		r, admitted, _ = life()
		admitted(time.Hour, opened)
		r.feed(mark("clock-start", r.at))
		require.Equal(t, at(opened.Add(7*day)), row(t, r)[5], "the sign-in goes on across it")
	})
}

func TestVerdictChildSpan(t *testing.T) {
	r := jvAt(t, 80)
	f := r.e.fileAs("transcoder-exit", "abr-nv", r.at, 1, S2)
	f.Severity = SeverityNone // graded none, with gpu-busy
	r.exit("abr-nv")
	r.beats(90 * time.Hour)
	v, _ := r.verdict(nil)
	require.Equal(t, []string{"child-span:abr-nv"}, v.Reasons)
	require.False(t, v.Go(StageBeforeRestart))
	r.beats(6*time.Hour + time.Minute)
	v, _ = r.verdict(nil)
	require.True(t, v.Go(StageBeforeRestart), "%v", v.Reasons)
}

// exit replaces the child of a stream, inside its generation.
func (r *jvRun) exit(stream string) {
	r.base.Streams, r.base.Children = slices.Clone(r.base.Streams), slices.Clone(r.base.Children)
	for i := range r.base.Children {
		if r.base.Children[i].Name == stream {
			r.base.Children[i].PID += 5000
			r.base.Children[i].Start += 5000
		}
	}
	for i := range r.base.Streams {
		if r.base.Streams[i].Name == stream {
			r.base.Streams[i].TranscoderPID += 5000
		}
	}
}

func TestVerdictNeedsUptimeWrapAndEpilogue(t *testing.T) {
	t.Parallel()
	// Every case is the clean week, or a part of it that is fed again and
	// changed, then the epilogue and a clean measure. It misses one condition
	// beside those that a clean run of its length misses.
	at := func(hours float64) time.Time { return jvClockStart.Add(time.Duration(hours * float64(time.Hour))) }
	stream := func(s *Sample, name string) *StreamState {
		return &s.Streams[slices.IndexFunc(s.Streams, func(x StreamState) bool { return x.Name == name })]
	}
	// split changes something every 25 h, just before each wrap is due.
	split := func(x time.Time) int { return int(x.Sub(jvClockStart) / (25 * time.Hour)) }
	player := func(row string, edit func(p *Progress)) func(r *Record) bool {
		return func(r *Record) bool {
			if r.Progress != nil && r.Progress.Row == row {
				edit(r.Progress)
			}
			return true
		}
	}
	cases := map[string]struct {
		edit     func(r *Record) bool
		from, to int            // the hours that edit changes; to 0: 30, past the first wrap
		last     func(r *jvRun) // after the epilogue
		want     []string
	}{
		"clean":                  {},
		"clock":                  {last: func(r *jvRun) { r.e.c.Counted = ClockLength - time.Second }, want: []string{"clock"}},
		"clock, stopped by hand": {last: func(r *jvRun) { r.e.c.StoppedBy = []string{"stop-clock"} }, want: []string{"clock"}},
		"uptime": {from: 80, to: 170, edit: func(r *Record) bool {
			if r.Sample != nil && r.Sample.At.After(at(85)) {
				r.Sample.Server.Start += 9
			}
			return true
		}, want: []string{"uptime"}},
		"uptime of a process with no growth": {last: func(r *jvRun) { r.e.growth = verdictGrowth[1:] }, want: []string{"uptime"}},
		"bounds-hash":                        {last: func(r *jvRun) { r.m.s.BoundsHash = "00" }, want: []string{"bounds-hash"}},
		"bounds-hash that no mark holds":     {last: func(r *jvRun) { r.m.s.BoundsHash = "" }, want: []string{"bounds-hash"}},
		"journal": {last: func(r *jvRun) {
			k := mark("resume", r.at)
			k.Mark.Journal = false
			r.feed(k)
		}, want: []string{"journal"}},
		"generation-span": {edit: func(r *Record) bool {
			if r.Sample != nil {
				stream(r.Sample, "s-fo").Generation += uint64(split(r.Sample.At))
			}
			return true
		}, want: []string{"generation-span:s-fo"}},
		"pid-span": {edit: func(r *Record) bool {
			if r.Sample != nil {
				stream(r.Sample, "abr-sw").TranscoderPID += 100 * split(r.Sample.At)
			}
			return true
		}, want: []string{"pid-span:abr-sw"}},
		"wrap-seen": {edit: player("out-httpts", func(p *Progress) {
			if p.Wraps > 0 { // the one wrap that shows has a jump 9 min before it
				p.Wraps = 1
			}
			if p.At.After(t0.Add(jvWrap - 9*time.Minute)) {
				p.Jumps = 1
			}
		}), want: []string{"wrap-seen:out-httpts", "wrap-window:out-httpts"}},
		"wrap-seen, and a jump after it": {edit: player("out-httpts", func(p *Progress) {
			if p.At.After(t0.Add(jvWrap + 9*time.Minute)) {
				p.Jumps = 1
			}
		}), want: []string{"wrap-seen:out-httpts"}},
		"wrap-window": {edit: func(r *Record) bool {
			if r.Window != nil && r.Window.Wrap && r.Window.Row == "out-srt" {
				r.Window.Rules["ts-continuity"] = 1
			}
			return true
		}, want: []string{"wrap-window:out-srt"}},
		"rtmp-input": {edit: player("out-hls-ts", func(p *Progress) {
			if p.At.After(at(3.7)) { // where the time passes 24 bits
				p.Jumps = 1
			}
		}), want: []string{"rtmp-input"}},
		"rtmp-input with the jump on both players": {edit: func(r *Record) bool {
			if r.Progress != nil && slices.Contains(evidenceJumpRows, r.Progress.Row) && r.Progress.At.After(at(3.7)) {
				r.Progress.Jumps = 1
			}
			return true
		}, want: []string{"rtmp-input"}},
		"rtmp-output": {edit: player("out-rtmp", func(p *Progress) { p.Beyond24 = false }), want: []string{"rtmp-output"}},
		"rtmp-output with a jump in a session that is over": {edit: player("out-rtmp", func(p *Progress) {
			if p.Beyond24 {
				p.Jumps = 1
			}
			if over := at(10); p.At.After(over) {
				p.Beyond24, p.SessionAge = false, float64(int(p.At.Sub(over).Seconds())%7000)
			}
		}), want: []string{"rtmp-output"}},
		"rtmp-output with a jump in every session": {edit: player("out-rtmp", func(p *Progress) {
			if p.Beyond24 {
				p.Jumps = 1
			}
		}), want: []string{"rtmp-output"}},
		"srt-span": {edit: player("out-srt", func(p *Progress) {
			p.SessionAge = float64(int(p.SessionAge) % 7000)
		}), want: []string{"srt-span"}},
		"planned-restart":   {last: func(r *jvRun) { r.e.windows = nil }, want: []string{"planned-restart", "tab-after-restart"}},
		"tab-after-restart": {last: func(r *jvRun) { r.m.s.TabOK = r.e.windows[0].from }, want: []string{"tab-after-restart"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ended := func(r *jvRun) Verdict {
				r.epilogue()
				if c.last != nil {
					c.last(r)
				}
				v, _ := r.verdict(jvMeasured(r.m.s.At))
				return v
			}
			r, clean := jvAt(t, 170), []string(nil)
			if c.edit != nil {
				if c.to == 0 {
					c.to = 30
				}
				v := ended(jvAt(t, c.to))
				clean = append(v.Reasons, v.Pending...)
				r = jvAt(t, c.from)
				r.edit = c.edit
				r.beats(time.Duration(c.to-c.from) * time.Hour)
			}
			v := ended(r)
			got := slices.Sorted(slices.Values(append(v.Reasons, v.Pending...)))
			require.Subset(t, got, clean)
			require.Equal(t, len(got) == 0, v.Pass)
			got = slices.DeleteFunc(got, func(id string) bool { return slices.Contains(clean, id) })
			require.Equal(t, c.want, jvNil(got))
			for _, id := range v.Reasons {
				require.NotContains(t, EpilogueConditions(), id)
			}
			for _, id := range v.Pending {
				require.Contains(t, EpilogueConditions(), id)
			}
		})
	}
}

func TestVerdictSourceSpans(t *testing.T) {
	t.Parallel()
	// The sources of s-udp and of the relay start again every 25 hours.
	r := jvAt(t, 0)
	next := jvClockStart
	r.edit = func(x *Record) bool {
		if x.Sample != nil && x.Sample.At.Sub(next) >= 25*time.Hour {
			next = x.Sample.At
			for _, s := range [][2]string{{"in-udp", "s-udp"}, {"in-rtsp", "s-hls,s-rtsp"}} {
				r.e.feed(r.m, jvSource("source-exit", s[0], s[1], next, next), jvSource("source-start", s[0], s[1], next, next))
			}
		}
		return true
	}
	r.beats(30 * time.Hour)
	require.Equal(t, jvIDs("source-span:", "in-hls", "in-httpts", "in-rtsp", "in-udp"), r.reasons("source-span:"))

	// One that exited and did not come back does not go on.
	r = jvAt(t, 0)
	r.beats(20 * time.Hour)
	r.feed(jvSource("source-exit", "in-udp", "s-udp", r.at, r.at))
	r.beats(10 * time.Hour)
	require.Equal(t, jvIDs("source-span:", "in-httpts", "in-udp"), r.reasons("source-span:"))

	// A resume adopts the containers, and ends no span.
	r = jvAt(t, 0)
	r.beats(20 * time.Hour)
	r.start("resume")
	r.beats(8 * time.Hour)
	require.Empty(t, r.reasons("source-span:"))

	// A new server process begins every one of them again.
	r = jvAt(t, 0)
	r.beats(20 * time.Hour)
	r.base.Server.Start += 100
	r.beats(26 * time.Hour)
	require.Len(t, r.reasons("source-span:"), len(evidenceSources))
	r.beats(2 * time.Hour)
	require.Empty(t, r.reasons("source-span:"))

	// So does the clock-start.
	r = jvAt(t, 0)
	r.beats(26 * time.Hour)
	r.feed(mark("clock-start", r.at))
	r.beats(26 * time.Hour)
	require.Len(t, r.reasons("source-span:"), len(evidenceSources))
	require.Empty(t, r.reasons("generation-span:"), "a generation goes on across it")
}

func TestVerdictPauseEndsNoSpan(t *testing.T) {
	// 26 h, a suspend of 10 h, and 2 h: 28 h of heartbeat time.
	r := jvAt(t, 0)
	r.beats(25 * time.Hour)
	r.at = r.at.Add(10 * time.Hour)
	r.e.c.Counted -= SampleEvery
	r.e.c.Paused += 10 * time.Hour
	r.e.c.Pauses = append(r.e.c.Pauses, Span{From: r.at.Add(-10 * time.Hour), To: r.at, Why: "suspend"})
	r.beats(time.Hour)
	require.NotEmpty(t, r.reasons("generation-span:"), "a pause adds nothing")
	r.beats(90 * time.Minute)
	require.Empty(t, r.reasons("generation-span:"))
	require.Equal(t, 10*time.Hour, r.m.s.Days[2].Paused)
	require.Equal(t, 1, r.m.s.Days[2].Pauses)
}

// TestVerdictUnreadEndsNoSpan: one heartbeat that did not read something says
// nothing about what lasts.
func TestVerdictUnreadEndsNoSpan(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(s *Sample){
		"an unread boot ID":                   func(s *Sample) { s.Boot, s.ProcErr = "", "unreadable" },
		"the API down for the sessions alone": func(s *Sample) { s.APIErr, s.Streams[0].Generation, s.Streams[0].State = "timeout", 99, "backoff" },
		"no boot ID, and no error either":     func(s *Sample) { s.Boot = "" },
		// Ledger.Write leaves these out, and sets no error.
		"refused by the guard": func(s *Sample) { s.Metrics, s.Streams, s.Children = nil, nil, nil },
		"refused by the guard, with the API down": func(s *Sample) {
			s.APIErr, s.Metrics, s.Streams, s.Children = "timeout", nil, nil, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := jvAt(t, 0)
			r.beats(20 * time.Hour)
			r.edit = func(x *Record) bool {
				if x.Sample != nil {
					edit(x.Sample)
				}
				return true
			}
			r.beats(SampleEvery)
			hour := r.m.s.Hours[len(r.m.s.Hours)-1]
			require.Empty(t, hour.Down)
			r.edit = nil
			r.beats(10*time.Hour - SampleEvery)
			for _, prefix := range []string{"generation-span:", "pid-span:", "source-span:"} {
				require.Empty(t, r.reasons(prefix))
			}
			for _, stream := range evidenceChildren {
				require.Equal(t, 31*time.Hour-SampleEvery, r.m.s.Spans["child-span:"+stream].Longest)
			}
			require.Equal(t, 31*time.Hour-SampleEvery, r.m.s.Spans[evidenceProcess].Longest)
		})
	}

	// Another boot ends them all.
	r := jvAt(t, 0)
	r.beats(20 * time.Hour)
	r.base.Boot = "5e6f7a8b"
	r.beats(10 * time.Hour)
	require.Len(t, r.reasons("generation-span:"), len(evidenceLongStreams))
	require.Len(t, r.reasons("pid-span:"), len(evidenceLadders))
	require.Equal(t, 21*time.Hour-SampleEvery, r.m.s.Spans["child-span:abr-sw"].Longest)
}

// TestVerdictOfCalibration: what was met before the clock-start alone is not
// met.
func TestVerdictOfCalibration(t *testing.T) {
	r := newJvRun(plan)
	r.e.c.Start, r.m.s.BoundsHash = time.Time{}, ""
	over := t0.Add(5 * time.Hour)
	r.edit = func(x *Record) bool {
		if x.Progress != nil && x.Progress.Row == "out-rtmp" && x.Progress.At.After(over) {
			x.Progress.Beyond24, x.Progress.SessionAge = false, x.Progress.At.Sub(over).Seconds()
		}
		return true
	}
	r.beats(5*time.Hour + 10*time.Minute)
	require.Empty(t, r.reasons("rtmp-output"))
	require.Empty(t, r.reasons("bounds-hash"), "without a clock-start, the clock is the reason")
	r.tab = r.at
	r.epilogue()
	v, _ := r.verdict(nil)
	require.NotContains(t, v.Pending, "planned-restart")
	r.beats(10 * time.Minute)
	r.feed(mark("clock-start", r.at))
	r.beats(time.Hour)
	require.Equal(t, []string{"rtmp-output"}, r.reasons("rtmp-output"))
	v, _ = r.verdict(nil)
	require.Subset(t, v.Pending, []string{"planned-restart", "tab-after-restart"})
}

func TestVerdictProcBlindFails(t *testing.T) {
	r := jvAt(t, 0)
	r.m.s.Spans, r.m.s.Server = map[string]*evidenceSpan{}, "" // blind from the run's start on
	r.edit = func(x *Record) bool {
		if x.Sample != nil {
			x.Sample.ProcErr, x.Sample.Server, x.Sample.Children = "unreadable", Proc{}, nil
		}
		return true
	}
	r.beats(30 * time.Hour)
	v, _ := r.verdict(nil)
	require.Contains(t, v.Reasons, "uptime")
	require.Zero(t, r.e.c.LongestUptime)
	require.Contains(t, v.Reasons, "evidence:process")
	require.Contains(t, v.Reasons, "evidence:children")
	require.NotContains(t, v.Reasons, "evidence:disk")
}

func TestVerdictTabConditions(t *testing.T) {
	r := newJvRun(plan)
	r.tab = r.at
	r.beats(23*time.Hour + SampleEvery)
	require.Equal(t, []string{"tab-day"}, r.reasons("tab-day"))
	r.beats(time.Hour)
	require.Empty(t, r.reasons("tab-day"))

	// A tab that stopped and one after it are two.
	r = newJvRun(plan)
	r.tab = r.at
	r.beats(20 * time.Hour)
	r.feed(rec(ConsoleTab{At: r.at, Err: "stopped"}))
	r.beats(20 * time.Hour)
	require.Equal(t, []string{"tab-day"}, r.reasons("tab-day"))

	pending := func() []string {
		v, _ := r.verdict(nil)
		return v.Pending
	}
	r.tab = time.Time{}
	r.e.windows = []fakeWindow{{kind: "restart", from: r.at, to: r.at.Add(time.Minute)}}
	r.beats(30 * time.Second)
	r.feed(rec(ConsoleTab{At: r.at, OK: true}))
	require.Contains(t, pending(), "planned-restart")
	r.beats(time.Minute)
	require.NotContains(t, pending(), "planned-restart")
	require.Contains(t, pending(), "tab-after-restart", "the sample was inside the window")
	r.feed(rec(ConsoleTab{At: r.at, Err: "no-dashboard"}))
	require.Contains(t, pending(), "tab-after-restart")
	r.feed(rec(ConsoleTab{At: r.at, OK: true}))
	require.NotContains(t, pending(), "tab-after-restart")
}

func TestVerdictIgnoresCalibration(t *testing.T) {
	r := jvAt(t, 170)
	early := r.e.file("stream-down", "s-rtmp", t0.Add(10*time.Minute), 300)
	require.True(t, early.Calibration)
	v, _ := r.verdict(nil)
	require.Empty(t, v.Reasons)
	require.Len(t, v.Findings, 1)
	got, worst := r.report(t, 1)
	require.Contains(t, got.rows["Calibration findings"], early.ID)
	require.Equal(t, SeverityNone, worst)

	// The same after the clock-start. It stops the clock, which is not named
	// as well.
	late := r.e.file("stream-down", "s-rtmp", jvClockStart, 300)
	r.e.c.StoppedBy = []string{late.ID}
	v, _ = r.verdict(nil)
	require.Equal(t, []string{"finding:" + late.ID}, v.Reasons)
	late.Severity, r.e.c.StoppedBy = S3, nil
	v, _ = r.verdict(nil)
	require.Empty(t, v.Reasons, "graded below S2")
}

func TestVerdictReviewUngraded(t *testing.T) {
	r := jvAt(t, 170)
	f := r.e.file("pauses", "clock", r.m.s.At, 11)
	require.True(t, f.Review)
	v, _ := r.verdict(nil)
	require.Equal(t, []string{"review:" + f.ID}, v.Reasons)
	f.Severity, f.Review = SeverityNone, false // graded none, with tool-fault
	v, _ = r.verdict(nil)
	require.Empty(t, v.Reasons)
}

func TestVerdictConditions(t *testing.T) {
	require.Len(t, Conditions(), 23)
	require.Subset(t, Conditions(), EpilogueConditions())
	require.Subset(t, EpilogueConditions(), UninstallConditions())
	guard := NewGuard(InstallLayout().Paths(), "a-known-secret")
	for _, id := range Conditions() {
		require.Empty(t, guard.Find([]byte(id)), id)
	}
	// Every ID that a run which did nothing misses is one of them.
	r := newJvRun(plan)
	r.e.file("stall", "out-srt", t0, 30)
	r.e.file("pauses", "clock", t0, 30)
	v, _ := r.verdict(nil)
	named := map[string]bool{}
	for _, id := range append(v.Reasons, v.Pending...) {
		i := slices.IndexFunc(Conditions(), func(c string) bool { return id == c || strings.HasSuffix(c, ":") && strings.HasPrefix(id, c) })
		require.GreaterOrEqual(t, i, 0, id)
		named[Conditions()[i]] = true
	}
	require.Len(t, named, len(Conditions())-2, "all but bounds-hash and journal, which the marks bring")
	require.True(t, slices.IsSorted(v.Reasons))
}

func TestParseStage(t *testing.T) {
	for s, want := range map[string]Stage{"final": StageFinal, "before-restart": StageBeforeRestart, "before-uninstall": StageBeforeUninstall} {
		got, err := ParseStage(s)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	_, err := ParseStage("hunter2")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "hunter2")
}
