package soak_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
)

// The tests that cross the lanes of the judge: every machine reads one
// ledger, and the reports and the verdict read them all.

// jvLanes skips a test until every lane has written its cases. It goes
// with pendingCases.
func jvLanes(t *testing.T) {
	t.Helper()
	for lane, cases := range boundCases() {
		for _, c := range cases {
			if c.Run == nil {
				t.Skipf("the lane %s has not merged yet", lane)
			}
		}
	}
}

// jvJudged feeds a judge a run: a heartbeat every 10 s and after it a report
// of every player. A test changes what they show.
type jvJudged struct {
	j       *soak.Judge
	at      time.Time // of the next heartbeat
	began   time.Time // when ossoak started, which Mono counts from
	sample  func(s *soak.Sample)
	player  func(p *soak.Progress) bool // false: no report
	players []soak.PlayerSpec
}

// newJvJudged is a run whose clock starts at t0.
func newJvJudged() *jvJudged {
	r := &jvJudged{j: soak.NewJudge(plan), at: t0, began: start, players: soak.Players(plan)}
	feedStart(r.j, t0)
	return r
}

func (r *jvJudged) feed(values ...any) {
	for _, v := range values {
		if of, ok := v.(soak.Record); ok {
			feedRecords(r.j, of)
			continue
		}
		feedRecords(r.j, rec(v))
	}
}

func (r *jvJudged) run(d time.Duration) {
	for end := r.at.Add(d); r.at.Before(end); r.at = r.at.Add(soak.SampleEvery) {
		s := heartbeat(r.at)
		s.Mono = int64(r.at.Sub(r.began))
		if r.sample != nil {
			r.sample(&s)
		}
		r.feed(s)
		for _, spec := range r.players {
			p := progressAt(spec, r.at)
			if r.player == nil || r.player(&p) {
				r.feed(p)
			}
		}
	}
}

// filed are the bounds of the findings, each once, sorted.
func (r *jvJudged) filed() []string {
	findings := r.j.Findings()
	out := make([]string, 0, len(findings))
	for _, f := range findings {
		out = append(out, f.Bound)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// jvEdit is an edit that got another answer than the expected one.
func jvEdit(at time.Time) soak.Event {
	return soak.Event{At: at, Row: "edit-live", Kind: "edit", Streams: []string{"s-vod"}, Expect: "live", Got: "error"}
}

// jvMissing is a webhook-missing event, of an event of the feed at a time.
func jvMissing(at, event time.Time) soak.Event {
	return soak.Event{At: at, Row: "webhook-http", Kind: "webhook", Expect: "delivered", Got: "missing", Value: float64(event.Unix())}
}

// jvDisagree is a heartbeat whose sessions fit neither the players nor the
// metrics, and which could not read the server's process.
func jvDisagree(s *soak.Sample) {
	delete(s.Sessions, "s-rtmp/dash")
	s.ProcErr = "unreadable"
}

func TestJudgeWindowsExcuseTheRest(t *testing.T) {
	jvLanes(t)

	t.Run("planned restart", func(t *testing.T) {
		r := newJvJudged()
		r.run(time.Minute)
		m := r.at
		r.feed(mark("planned-restart", m))
		// The server stops 4 s after the mark, and answers again after 40 s.
		r.feed(jvEdit(m.Add(5*time.Second)), soak.Scan{At: m.Add(5 * time.Second), Where: "journal", Kinds: map[string]int{}, Blind: true})
		r.player = func(p *soak.Progress) bool { p.Units = 0; return true }
		r.sample = func(s *soak.Sample) {
			s.Healthz, s.APIErr, s.MetricsErr, s.ProcErr = false, "refused", "refused", "unreadable"
			s.Streams, s.Metrics, s.Children, s.Sessions, s.Server = nil, nil, nil, nil, soak.Proc{}
		}
		r.run(40 * time.Second)
		restarted := func(s *soak.Sample) { s.Server.Start += 500 }
		r.sample = restarted
		r.run(soak.SampleEvery)
		r.sample = func(s *soak.Sample) { restarted(s); jvDisagree(s) }
		r.run(20 * time.Second)
		r.player = nil // the window closes at the next heartbeat, 70 s after the mark
		r.run(4*time.Minute + 50*time.Second)
		require.False(t, r.j.Recovering())
		require.Empty(t, r.filed(), "the metrics disagreed for 5:10, 4:50 of it after the window")

		// Published before the server stopped, and 130 s after the new start.
		r.feed(jvMissing(r.at, m.Add(2*time.Second)))
		require.Empty(t, r.filed())
		r.feed(jvMissing(r.at, m.Add(170*time.Second)))
		require.Equal(t, []string{"webhook-missing"}, r.filed())

		// Each of them files after the window.
		r.run(6 * time.Minute)
		r.feed(jvEdit(r.at), soak.Scan{At: r.at, Where: "journal", Kinds: map[string]int{}, Blind: true})
		require.Equal(t, []string{"edit-outcome", "metric-mismatch", "sample-blind", "scan-blind", "session-mismatch", "webhook-missing"}, r.filed())
	})

	t.Run("reboot", func(t *testing.T) {
		r := newJvJudged()
		r.run(3 * time.Minute)
		from := r.at.Add(-soak.SampleEvery) // the last heartbeat before it
		r.at = r.at.Add(10 * time.Minute)
		end := r.at
		r.began = end
		r.feed(mark("resume", end))
		rebooted := func(s *soak.Sample) { s.Boot, s.Server.Start = "5e6f7a8b", 45 }
		r.sample = func(s *soak.Sample) {
			rebooted(s)
			jvDisagree(s)
			s.Children = nil
			for i := range s.Streams {
				s.Streams[i].State = "backoff"
			}
			s.Metrics[soak.SeriesKey("openstreamer_output_resyncs_total", map[string]string{"output": "rtmp"})] = 4
		}
		r.player = func(*soak.Progress) bool { return false }
		// What was in flight when the host went down.
		r.feed(
			soak.Window{At: from.Add(-time.Minute), Dur: 2 * time.Minute, Row: "out-srt", Long: true, Frames: 900, Rules: map[string]int{"gap": 2}},
			jvEdit(end.Add(time.Second)),
		)
		r.run(200 * time.Second)
		for i := range 3 {
			r.feed(soak.Window{At: end.Add(time.Duration(i) * time.Minute), Dur: 15 * time.Second, Row: "out-rtmp", Err: "eof"})
		}
		r.feed(
			soak.Scan{At: end.Add(time.Minute), Where: "journal", Kinds: map[string]int{}, Blind: true},
			soak.Event{
				At: end.Add(2 * time.Minute), Row: "decode-probe", Kind: "probe", Target: "out-dash", Streams: []string{"s-rtmp"},
				Window: 30 * time.Second, Expect: "ok", Got: "ok", Value: 3,
			},
		)
		reconnected := func(p *soak.Progress) bool { p.Reconnects = 3; return true }
		r.player = func(p *soak.Progress) bool { p.Units = 0; return reconnected(p) }
		r.run(soak.SampleEvery)
		r.sample, r.player = rebooted, reconnected
		r.run(soak.SampleEvery)
		closed := r.at
		r.run(20 * time.Second)
		require.False(t, r.j.Recovering())
		require.Empty(t, r.filed())

		r.feed(soak.Window{At: closed.Add(5 * time.Second), Dur: 15 * time.Second, Row: "out-rtmp", Frames: 300, Rules: map[string]int{"gap": 1}})
		f := findingOf(t, r.j.Findings(), "conform")
		require.Equal(t, soak.S2, f.Severity)
		require.Equal(t, []string{"conform"}, r.filed())
	})
}

func TestReportTitles(t *testing.T) {
	jvLanes(t)

	// Three hours of everything that a run writes.
	j := soak.NewJudge(plan)
	feedSyntheticDay(t, j, 3*time.Hour)
	v, _ := soak.FinalVerdict(j, nil)
	for _, id := range v.Reasons {
		require.False(t, strings.HasPrefix(id, "finding:") || strings.HasPrefix(id, "review:"), id)
		if row, ok := strings.CutPrefix(id, "evidence:"); ok { // of what no three hours hold
			require.Contains(t, []string{"conform-wrap", "flap", "storm"}, row)
		}
	}
	require.Equal(t, slices.Sorted(slices.Values(soak.EpilogueConditions())), v.Pending)

	// Each lane's tables are there and no other, whatever the day.
	order := slices.DeleteFunc(slices.Clone(soak.ForTestReportOrder), func(title string) bool { return title == "The measure" })
	for day := range 3 {
		text, worst := soak.DailyReport(j, day)
		titles, _ := soak.ForTestReport(t, text)
		require.Equal(t, order, titles)
		require.Equal(t, soak.SeverityNone, worst)
		require.Empty(t, soak.NewGuard(soak.InstallLayout().Paths(), "a-known-secret").Find(text))
	}

	// A checkpoint says the same.
	b, err := json.Marshal(j)
	require.NoError(t, err)
	back, err := soak.LoadJudge(plan, b)
	require.NoError(t, err)
	want, _ := soak.DailyReport(j, 1)
	got, _ := soak.DailyReport(back, 1)
	require.Equal(t, string(want), string(got))
	u := soak.Uninstall{MeasuredAt: nextOf(j), DVRBytes: 600e6, WebhookFileBytes: 4e6, WebhookFileLimit: 4 << 20}
	_, text := soak.FinalVerdict(back, &u)
	titles, _ := soak.ForTestReport(t, text)
	require.Contains(t, titles, "The measure")
}

func TestReportRestartsAndLosses(t *testing.T) {
	jvLanes(t)
	r := newJvJudged()
	failures := func(stream string) string {
		return soak.SeriesKey("openstreamer_stream_restarts_total", map[string]string{"stream": stream, "reason": "failure"})
	}
	resyncs := soak.SeriesKey("openstreamer_output_resyncs_total", map[string]string{"output": "srt"})
	n, lost, resynced, free := 0.0, uint64(0), 0.0, uint64(200e9)
	r.sample = func(s *soak.Sample) {
		s.Metrics[failures("abr-nv")], s.Metrics[resyncs], s.DiskFree = n, resynced, free
		delete(s.Metrics, failures("s-tpl"))
		for i := range s.Streams {
			if s.Streams[i].Name == "abr-nv" {
				s.Streams[i].Restarts, s.Streams[i].LastErr = uint64(n), "pipeline"
			}
		}
	}
	r.player = func(p *soak.Progress) bool {
		if p.Row == "out-abr-nv" {
			p.Lost, p.Reconnects = lost, lost
		}
		return true
	}
	r.run(time.Minute)
	n, lost, resynced = 1, 2, 3 // counted
	r.run(time.Minute)
	r.feed(soak.Event{At: r.at, Row: "asset-refresh", Kind: "planned", Streams: []string{"abr-nv"}, Window: 30 * time.Second})
	n, lost, resynced, free = 2, 7, 8, 199e9 // excused
	r.run(time.Minute)

	text, worst := soak.DailyReport(r.j, 1)
	require.Equal(t, soak.S2, worst)
	_, rows := soak.ForTestReport(t, text)
	require.Equal(t, []string{"abr-nv", "1", "1", "pipeline 1", "pipeline 1"}, rows["Failure restarts"]["abr-nv"])
	require.Equal(t, []string{"s-udp", "0", "0", "-", "-"}, rows["Failure restarts"]["s-udp"])
	require.Equal(t, []string{"s-tpl", "-", "-", "-", "-"}, rows["Failure restarts"]["s-tpl"])
	require.Equal(t, []string{"out-abr-nv", "2", "5", "2", "5"}, rows["Player losses and reconnects"]["out-abr-nv"])
	require.Equal(t, []string{"srt", "3", "5"}, rows["Output resyncs"]["srt"])
	require.Equal(t, []string{"199", "-1"}, rows["Disk, NVENC and ossoak"]["199"][:2])
	require.Equal(t, []string{"output-resyncs", "player-lost", "player-reconnects", "stream-restart"}, r.filed())
	require.Equal(t, "2", rows["Rows"]["out-abr-nv"][5])
}

func TestVerdictOfJudge(t *testing.T) {
	jvLanes(t)
	named := func(j *soak.Judge, u *soak.Uninstall, prefix string) []string {
		v, _ := soak.FinalVerdict(j, u)
		require.False(t, v.Pass)
		return slices.DeleteFunc(v.Reasons, func(id string) bool { return !strings.HasPrefix(id, prefix) })
	}
	grade := func(id string, severity soak.Severity, reason string) soak.Mark {
		return soak.Mark{At: t0, Kind: "grade", Finding: id, Severity: severity, Reason: reason}
	}

	t.Run("calibration", func(t *testing.T) {
		stopped := func(r *jvJudged) {
			r.player = func(p *soak.Progress) bool {
				if p.Row == "out-dash" {
					p.Units = 7
				}
				return true
			}
			r.run(time.Minute)
			r.player = nil
			r.run(time.Minute)
		}
		r := newJvJudged()
		r.j = soak.NewJudge(plan)
		r.feed(mark("run-start", t0))
		stopped(r)
		early := findingOf(t, r.j.Findings(), "stall")
		require.True(t, early.Calibration)
		r.feed(mark("clock-start", r.at))
		r.run(time.Minute)
		require.Empty(t, named(r.j, nil, "finding:"))
		stopped(r)
		reasons := named(r.j, nil, "finding:")
		require.Len(t, reasons, 1)
		require.NotContains(t, reasons[0], early.ID)
		text, _ := soak.DailyReport(r.j, 1)
		_, rows := soak.ForTestReport(t, text)
		require.Contains(t, rows["Calibration findings"], early.ID)
		require.Contains(t, rows["Findings"], strings.TrimPrefix(reasons[0], "finding:"))
	})

	t.Run("review", func(t *testing.T) {
		r := newJvJudged()
		r.sample = func(s *soak.Sample) { s.Tool.RSS = 600 << 20 }
		r.run(time.Minute)
		f := findingOf(t, r.j.Findings(), "tool-rss")
		require.Equal(t, []string{"review:" + f.ID}, named(r.j, nil, "review:"))
		require.Empty(t, named(r.j, nil, "finding:"))
		r.feed(grade(f.ID, soak.SeverityNone, "tool-fault"))
		require.Empty(t, named(r.j, nil, "review:"))
	})

	t.Run("measure", func(t *testing.T) {
		run := func(marks ...any) (*soak.Judge, *soak.Uninstall) {
			r := newJvJudged()
			r.run(time.Minute)
			r.feed(marks...)
			return r.j, &soak.Uninstall{MeasuredAt: r.at, DVRBytes: 800e6, WebhookFileLimit: 4 << 20} // 1.33 of 600 MB
		}
		j, u := run()
		id := soak.FindingID("dvr-disk", "dvr", u.MeasuredAt)
		require.Equal(t, []string{"finding:" + id}, named(j, u, "finding:"))
		j, u = run(grade(id, soak.SeverityNone, "tool-fault"))
		require.Empty(t, named(j, u, "finding:"))

		// The other three go through the judge as well.
		j, u = run()
		u.DVRBytes, u.StateOtherBytes, u.WebhookFileBytes, u.SecretFiles = 600e6, 17<<20, 5<<20, 1
		reasons := named(j, u, "finding:")
		require.Len(t, reasons, 3)
		for i, of := range [][2]string{{"secret", "secret-scan"}, {"state-other", "disk"}, {"webhook-file-size", "webhook-file"}} {
			require.Equal(t, "finding:"+soak.FindingID(of[0], of[1], u.MeasuredAt), reasons[i])
		}
	})

	t.Run("a process that is never read", func(t *testing.T) {
		r := newJvJudged()
		r.sample = func(s *soak.Sample) { s.ProcErr, s.Server, s.Children = "unreadable", soak.Proc{}, nil }
		r.run(15 * time.Minute)
		require.Equal(t, soak.S2, findingOf(t, r.j.Findings(), "sample-blind").Severity)
		require.Equal(t, []string{"uptime"}, named(r.j, nil, "uptime"))
		require.Equal(t, []string{"evidence:process"}, named(r.j, nil, "evidence:process"))
	})

	t.Run("bounds of another table", func(t *testing.T) {
		for hash, want := range map[string][]string{soak.BoundsHash(): {}, "00": {"bounds-hash"}, "": {"bounds-hash"}} {
			j := soak.NewJudge(plan)
			clock := mark("clock-start", t0)
			clock.Mark.BoundsHash = hash
			feedRecords(j, mark("run-start", t0), clock)
			for range 2 { // three segments, one clock-start
				feedHeartbeats(j, nextOf(j), 2*time.Minute, nil)
				feedRecords(j, mark("resume", nextOf(j)))
			}
			feedHeartbeats(j, nextOf(j), 2*time.Minute, nil)
			require.Equal(t, want, named(j, nil, "bounds-hash"))
		}
	})

	t.Run("journal", func(t *testing.T) {
		for _, journal := range []bool{true, false} {
			r := newJvJudged()
			r.run(time.Minute)
			resume := mark("resume", r.at)
			resume.Mark.Journal = journal
			r.feed(resume)
			r.run(time.Minute)
			require.Equal(t, !journal, len(named(r.j, nil, "journal")) == 1)
		}
	})
}

// TestBoundCasesOfCounters: a bound that three counters file has a case for
// each.
func TestBoundCasesOfCounters(t *testing.T) {
	jvLanes(t)
	n := 0
	for _, cases := range boundCases() {
		for _, c := range cases {
			if c.Bound == "encoder-fallback" {
				n++
			}
		}
	}
	require.Equal(t, 3, n)
}
