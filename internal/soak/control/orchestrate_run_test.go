package control

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync/avdash"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/player"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
)

// coFew is a plan of three streams that need no ladder.
func coFew(p *soak.Plan) { p.NVENC, p.Streams = false, []string{"s-rtmp", "s-srtl", "s-vod"} }

func TestOrchestrateResume(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		r := x.start(false)
		time.Sleep(10 * time.Minute)
		r.stop()
		first := x.runner.started()
		require.ElementsMatch(t, []string{"vodfile", "src-rtmp", "src-srtc"}, first[:3])
		checkpoint, err := os.ReadFile(filepath.Join(x.dir, "state", "judge.json"))
		require.NoError(t, err)
		j, err := soak.LoadJudge(x.plan, checkpoint)
		require.NoError(t, err)
		counted := j.Clock().Counted
		require.Greater(t, counted, 9*time.Minute)

		time.Sleep(5 * time.Minute)
		r = x.start(false)
		time.Sleep(3 * time.Minute)
		r.stop()
		marks := coMarks(x.records())
		require.Len(t, marks, 2)
		require.EqualValues(t, "run-start", marks[0].Kind)
		require.EqualValues(t, "resume", marks[1].Kind)
		require.NotContains(t, x.runner.started()[len(first):], "src-rtmp", "it was adopted")
		require.NotContains(t, x.runner.started()[len(first):], "vodfile")
		require.Equal(t, []string{"started", "adopted"}, coGot(coEvents(x.records(), "in-rtmp", "source-start")))
		checkpoint, err = os.ReadFile(filepath.Join(x.dir, "state", "judge.json"))
		require.NoError(t, err)
		j, err = soak.LoadJudge(x.plan, checkpoint)
		require.NoError(t, err)
		require.Greater(t, j.Clock().Counted, counted+2*time.Minute, "it goes on from the checkpoint")
		require.Len(t, j.Clock().Pauses, 1)

		// The plan was edited by hand, and its hash says so.
		x.plan.SourceHeight = 240
		require.NoError(t, x.plan.Save(x.dir))
		before := len(x.runner.started())
		x.newRun()
		marks = coMarks(x.records())
		require.Len(t, marks, 3)
		require.EqualValues(t, "run-start", marks[2].Kind)
		require.Len(t, x.runner.started(), before, "it drives no load")
		require.Nil(t, x.records()[len(x.records())-1].Sample, "nor a heartbeat")

		// Whatever starts the tool after it goes on with that run.
		for range 2 {
			r = x.start(false)
			time.Sleep(time.Minute)
			r.stop()
		}
		marks = coMarks(x.records())
		require.Len(t, marks, 5)
		require.EqualValues(t, "resume", marks[3].Kind)
		require.EqualValues(t, "resume", marks[4].Kind)
		require.Equal(t, 240, marks[2].SourceHeight)
		require.NotEqual(t, marks[1].PlanHash, marks[2].PlanHash)
		require.Contains(t, x.runner.started()[len(first):], "src-rtmp", "a changed spec is a new container")
		require.Contains(t, x.status(), "counted-hours 0")
		checkpoint, err = os.ReadFile(filepath.Join(x.dir, "state", "judge.json"))
		require.NoError(t, err)
		j, err = soak.LoadJudge(x.plan, checkpoint)
		require.NoError(t, err)
		require.Less(t, j.Clock().Counted, 3*time.Minute, "nothing of the run before it counts")
	})
}

// A run whose checkpoint is of no use, or points at no place of the ledger,
// is judged again from its start.
func TestOrchestrateRejudges(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		r := x.start(false)
		time.Sleep(10 * time.Minute)
		r.stop()
		file := filepath.Join(x.dir, "state", "judge.json")
		whole, err := os.ReadFile(file)
		require.NoError(t, err)
		for _, text := range []string{"{}", strings.Replace(string(whole), `"Offset":`, `"Offset":9`, 1)} {
			require.NoError(t, os.WriteFile(file, []byte(text), 0o600))
			r = x.start(false)
			time.Sleep(time.Minute)
			r.stop()
			b, err := os.ReadFile(file)
			require.NoError(t, err)
			j, err := soak.LoadJudge(x.plan, b)
			require.NoError(t, err)
			require.Greater(t, j.Clock().Counted, 9*time.Minute)
		}
		require.Contains(t, x.printed(), "judged again from its start")
	})
}

func TestMonoPerProcess(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		r := x.start(false)
		time.Sleep(20 * time.Minute)
		r.stop()
		before := len(x.records())
		begin := time.Now()
		r = x.start(false)
		time.Sleep(5 * time.Minute)
		r.stop()
		recs := x.records()
		first := coSamples(recs[:before])
		require.Greater(t, first[len(first)-1].Mono, int64(19*time.Minute))
		second := coSamples(recs[before:])
		require.Less(t, second[0].Mono, int64(2*soak.SampleEvery))
		for _, rec := range recs[before:] {
			at, mono := begin, int64(0)
			switch {
			case rec.Progress != nil:
				at, mono = rec.Progress.At, rec.Progress.Mono
			case rec.Event != nil:
				at, mono = rec.Event.At, rec.Event.Mono
			case rec.Window != nil: // it is written at its end
				at, mono = rec.Window.At.Add(rec.Window.Dur), rec.Window.Mono
			}
			require.InDelta(t, at.Sub(begin), mono, float64(time.Second), "%+v", rec)
		}
	})
}

func TestOrchestrateAPIDownAtStart(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		x.take = func(_ context.Context, start time.Time) soak.Sample {
			s := x.sample(start)
			if x.mode.Load() != coUp {
				s.Healthz, s.APIErr, s.MetricsErr = false, "refused", "refused"
			}
			return s
		}
		x.mode.Store(coRefuses)
		x.deps.SampleEvery = 500 * time.Millisecond
		r := x.start(false)
		time.Sleep(2 * time.Second)
		recs := x.records()
		require.Len(t, coMarks(recs), 1)
		require.GreaterOrEqual(t, len(coSamples(recs)), 3)
		for _, s := range coSamples(recs) {
			require.Equal(t, "refused", s.APIErr)
		}
		require.Empty(t, coEvents(recs, "", "setup"))
		require.Zero(t, len(x.targets))

		x.mode.Store(coUp)
		time.Sleep(3 * time.Second)
		setup := coEvents(x.records(), "", "setup")
		require.Len(t, setup, 2)
		require.Equal(t, "ok", setup[1].Got)
		require.NotEmpty(t, x.targets)
		r.stop()

		// The server that answers at last is another one.
		x.mode.Store(coRefuses)
		x.version.Store("v2.0.3")
		r = x.start(false)
		time.Sleep(time.Second)
		x.mode.Store(coUp)
		require.ErrorIs(t, <-r.done, errOrchVersion)
	})
}

// A step that fails is tried again while the heartbeats go on.
func TestOrchestrateTriesAgain(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		x.w.mu.Lock()
		x.w.refuse["POST /api/v1/reload"], x.w.refuse["GET /api/v1/streams"] = 500, 503
		x.w.mu.Unlock()
		r := x.start(false)
		time.Sleep(2 * time.Minute)
		r.stop()
		require.Equal(t, []string{"", "http-5xx", "", "ok"}, coGot(coEvents(x.records(), "", "setup")))
		require.Contains(t, x.printed(), "soak: run: prepare the server: control: ")
		require.Contains(t, x.printed(), "soak: run: read the server's state: control: ")
		require.NotEmpty(t, coEvents(x.records(), "config-put", "edit"))
	})
}

func TestLiveJudgeSeesForeignMarks(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		const every = 100 * time.Millisecond
		x.deps.SampleEvery = every
		r := x.start(false)
		time.Sleep(time.Second)
		require.Contains(t, x.status(), "clock not-started")
		x.mark(soak.Mark{Kind: "clock-start"})
		began := orchWall(time.Now())
		time.Sleep(2 * every)
		require.Contains(t, x.status(), "clock running")
		require.Contains(t, x.status(), "clock-start "+began.Format(time.RFC3339))

		// The server dies: a finding after the mark counts.
		x.mu.Lock()
		x.take = func(_ context.Context, start time.Time) soak.Sample {
			s := x.sample(start)
			s.Healthz, s.APIErr = false, "refused"
			return s
		}
		x.mu.Unlock()
		time.Sleep(70 * time.Second)
		x.mu.Lock()
		x.take = nil
		x.mu.Unlock()
		time.Sleep(2 * every)
		down := "S1 api-down.heartbeat." + began.Format("20060102T15")
		if !slices.Contains(x.status(), down) {
			t.Fatalf("no %q in %q", down, x.status())
		}
		require.Contains(t, x.status(), "clock stopped")

		id := strings.TrimPrefix(down, "S1 ")
		x.mark(soak.Mark{Kind: "grade", Finding: id, Severity: soak.SeverityNone, Reason: "tool-fault"})
		time.Sleep(2 * every)
		require.NotContains(t, x.status(), down)

		x.mark(soak.Mark{Kind: "stop-clock"})
		time.Sleep(2 * every)
		require.Contains(t, x.status(), "stopped-by stop-clock")
		r.stop()
		r = x.start(false)
		time.Sleep(time.Second)
		require.Contains(t, x.status(), "clock stopped")
		require.Contains(t, x.status(), "clock-start "+began.Format(time.RFC3339))
		require.NotContains(t, x.status(), down)
		r.stop()
	})
}

func TestStatusOnChange(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		x.deps.Skip = nil
		for _, c := range soak.Timetable() {
			x.deps.Skip = append(x.deps.Skip, c.Row) // nothing but the heartbeats and the players
		}
		// The files have the times of the host, not of the bubble: a file that
		// is written anew is another file.
		same := func(name string, does func()) bool {
			before, err := os.Stat(filepath.Join(x.dir, name))
			require.NoError(t, err)
			does()
			after, err := os.Stat(filepath.Join(x.dir, name))
			require.NoError(t, err)
			return os.SameFile(before, after)
		}
		r := x.start(false)
		time.Sleep(25 * time.Second)
		for _, id := range soak.EpilogueConditions() {
			require.Contains(t, x.status(), "pending "+id)
		}
		require.Contains(t, x.status(), "missing clock")
		time.Sleep(time.Minute)
		require.True(t, same("status.txt", func() { time.Sleep(40 * time.Minute) }), "nothing changed")

		// The gate, by a pause; the checkpoint, by the hour.
		require.NoFileExists(t, filepath.Join(x.dir, "state", "judge.json"))
		time.Sleep(20 * time.Minute)
		require.FileExists(t, filepath.Join(x.dir, "state", "judge.json"))
		x.mark(soak.Mark{Kind: "planned-restart"})
		time.Sleep(20 * time.Second)
		require.Contains(t, x.status(), "gate closed")
		x.mark(soak.Mark{Kind: "stop-clock"})
		time.Sleep(20 * time.Second)
		require.Contains(t, x.status(), "stopped-by stop-clock")
		require.False(t, same("state/judge.json", r.stop), "it is written at the end too")
	})
}

// The operations that run now, and a condition that is met.
func TestStatusShowsTheOperations(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		x.drive(time.Second)
		r := x.start(false)
		time.Sleep(15 * time.Second)
		x.mark(soak.Mark{Kind: "clock-start"})
		x.at(25 * time.Second)
		require.Contains(t, x.status(), "in-flight 0")
		x.at(45 * time.Second)
		require.Contains(t, x.status(), "in-flight 1", "runtime-churn")
		x.at(2 * time.Minute)
		require.NotContains(t, x.status(), "missing evidence:config-put")
		require.Contains(t, x.status(), "missing evidence:reload")
		x.at(3 * time.Minute)
		require.NotContains(t, x.status(), "missing evidence:reload")
		r.stop()
	})
}

func TestWatchdogExits(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		stuck := make(chan struct{})
		defer close(stuck)
		x.take = func(context.Context, time.Time) soak.Sample {
			<-stuck
			return soak.Sample{}
		}
		x.deps.SampleEvery = 50 * time.Millisecond
		begin := time.Now()
		r := x.start(false)
		require.ErrorIs(t, <-r.done, ErrWatchdog)
		require.InDelta(t, 60, time.Since(begin).Seconds(), 1)
	})
}

// TestWatchdogWaitsAMinute whatever the period is: a starved host makes a
// heartbeat take many seconds, which is no hang, however short the period of
// a test.
func TestWatchdogWaitsAMinute(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		var n atomic.Int64 // a Take may outlive the run's end
		x.take = func(_ context.Context, start time.Time) soak.Sample {
			s := x.sample(start)
			if n.Add(1)%2 == 0 {
				time.Sleep(45 * time.Second)
			}
			return s
		}
		x.deps.SampleEvery = 2 * time.Second
		r := x.start(false)
		x.at(10 * time.Minute)
		r.stop()
		require.Greater(t, n.Load(), int64(20))
	})
}

// TestOrchestrateExec: a program that was ended holds nothing up, though what
// it started still has its output open. A heartbeat waits for programs.
func TestOrchestrateExec(t *testing.T) {
	out, err := orchExec(t.Context(), "echo", "here")
	require.NoError(t, err)
	require.Equal(t, "here\n", string(out))

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	begin := time.Now()
	_, err = orchExec(ctx, "sh", "-c", "sleep 12 & wait")
	require.Error(t, err)
	require.Less(t, time.Since(begin), 10*time.Second)
}

func TestHeartbeatOnTheGrid(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		x.at(3700 * time.Millisecond)
		n := 0
		x.take = func(_ context.Context, start time.Time) soak.Sample {
			s := x.sample(start)
			if n++; n == 20 {
				time.Sleep(12 * time.Second)
			}
			return s
		}
		r := x.start(false)
		x.at(29*time.Minute + 55*time.Second)
		r.stop()
		beats := coSamples(x.records())
		quiet := 0
		for i, s := range beats {
			require.Zero(t, s.At.Sub(cbT0)%soak.SampleEvery, s.At)
			if soak.QuietBeat(s.At) {
				quiet++
			}
			want := soak.SampleEvery
			if i == 20 {
				want *= 2 // the late one's own next multiple
			}
			if i > 0 {
				require.Equal(t, want, s.At.Sub(beats[i-1].At), i)
			}
		}
		require.Len(t, beats, 178)
		require.Equal(t, 30, quiet, "one a minute")

		short := 0
		for _, c := range x.churned {
			if c.o.Duration > 15*time.Second {
				continue // conform-long's
			}
			short++
			require.Equal(t, 25, c.at.Second())
			require.GreaterOrEqual(t, c.o.Duration, 10*time.Second)
		}
		require.Greater(t, short, 20)
	})
}

// A heartbeat that a sleep of the host made late waits for its next place.
func TestLateBeatWaits(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		o := &orchRun{every: soak.SampleEvery, clock: coLate{RealClock(), 3 * time.Second}}
		require.NoError(t, o.toBeat(t.Context()))
		require.Equal(t, cbT0.Add(23*time.Second), orchWall(time.Now()), "once: it is late again there")
		o.clock = coLate{RealClock(), time.Second}
		require.NoError(t, o.toBeat(t.Context()))
		require.Equal(t, cbT0.Add(31*time.Second), orchWall(time.Now()))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.Error(t, o.toBeat(ctx))
	})
}

// coLate is a clock whose sleeps end late.
type coLate struct {
	Clock
	by time.Duration
}

func (c coLate) Sleep(ctx context.Context, d time.Duration) error { return c.Clock.Sleep(ctx, d+c.by) }

func TestGateHoldsRows(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		x.drive(time.Second)
		x.deps.Docker = x.docker(t)
		const file = "state/judge.json"
		x.at(10 * time.Minute)
		r := x.start(false)
		x.at(72 * time.Minute) // the first hour's checkpoint is there
		old, err := os.ReadFile(filepath.Join(x.dir, file))
		require.NoError(t, err)
		x.at(105 * time.Minute)
		r.stop()

		// A crash leaves the checkpoint of half an hour ago. The next process
		// finds the streams down and the players still.
		require.NoError(t, os.WriteFile(filepath.Join(x.dir, file), old, 0o600))
		x.mu.Lock()
		x.down, x.stuck = true, true
		x.churned, x.snaps, x.scans = nil, 0, 0
		x.mu.Unlock()
		probes := len(x.runner.probed())
		before := len(x.records())
		// Between two heartbeats, and just before a window of churn-players: it
		// is due before the judge has read a heartbeat of this process.
		x.at(106*time.Minute + 21*time.Second)
		r = x.start(false)
		up := cbT0.Add(116 * time.Minute)
		time.Sleep(time.Until(up))
		require.Contains(t, x.status(), "gate closed")
		recs := x.records()[before:]
		require.GreaterOrEqual(t, len(coSamples(recs)), 55)
		x.mu.Lock() // which nothing may fail under: the run waits for it
		churned, scans, snaps := len(x.churned), x.scans, x.snaps
		x.down, x.stuck = false, false
		x.mu.Unlock()
		require.Zero(t, churned)
		require.Zero(t, scans)
		require.Equal(t, 2, snaps)
		require.Len(t, x.runner.probed(), probes)
		skipped := 0
		for _, rec := range recs {
			ev := rec.Event
			if ev == nil {
				continue
			}
			require.NotContains(t, []soak.EventKind{"edit", "check", "probe", "planned"}, ev.Kind, "%+v", *ev)
			if ev.Kind == "op" {
				require.Equal(t, "churn-players", ev.Row)
				require.Equal(t, "skipped", ev.Got)
				skipped++
			}
		}
		require.Equal(t, 10, skipped)

		x.at(135 * time.Minute)
		require.Contains(t, x.status(), "gate open")
		held := map[string]bool{}
		opened := time.Time{}
		for _, rec := range x.records()[before:] {
			switch ev := rec.Event; {
			case ev == nil:
			case ev.Kind == "hold":
				require.Equal(t, "recovery", ev.Got)
				held[ev.Row] = true
			case ev.Kind == "check" || ev.Kind == "edit" || ev.Kind == "op" && ev.Got != "skipped":
				if opened.IsZero() {
					opened = ev.At
				}
			}
		}
		require.True(t, opened.After(up))
		for _, row := range []string{"config-put", "reload", "decode-probe", "auth", "conform-long"} {
			require.True(t, held[row], "%s in %v", row, held)
		}

		// Another process says that the server is about to start again.
		x.mark(soak.Mark{Kind: "planned-restart"})
		time.Sleep(2 * soak.SampleEvery)
		require.Contains(t, x.status(), "gate closed")
		r.stop()
	})
}

// A suspend closes the gate with the heartbeat that shows it, before the
// judge has read it.
func TestSuspendClosesTheGate(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		o := x.run(t)
		slept, beats := time.Duration(0), 0
		x.take = func(_ context.Context, start time.Time) soak.Sample {
			s := x.sample(start)
			if beats++; beats == 4 {
				slept = 5 * time.Minute
			}
			s.At = s.At.Add(slept)
			return s
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			o.heartbeats(ctx)
		}()
		time.Sleep(3*soak.SampleEvery + time.Second)
		require.False(t, o.gate.Closed())
		time.Sleep(soak.SampleEvery)
		require.True(t, o.gate.Closed())
		cancel()
		<-done
	})
}

// run is a run of x that was opened and of which nothing runs.
func (x *coSoak) run(t *testing.T) *orchRun {
	t.Helper()
	o := &orchRun{
		d: x.deps, parts: x.parts, start: time.Now(), clock: RealClock(), gate: NewGate(), loaded: make(chan struct{}), probes: make(chan int, 2),
		players: map[string]player.Player{}, progress: map[string]soak.Progress{}, minted: map[string]bool{}, held: map[string]orchToken{},
	}
	o.probes <- 0
	o.probes <- 1
	_, _, err := o.open(t.Context(), x.dir, true)
	require.NoError(t, err)
	t.Cleanup(func() { _ = o.ledger.Close() })
	return o
}

func TestTurnsFromWallClock(t *testing.T) {
	coBubble(t, nil, func(t *testing.T, x *coSoak) {
		x.drive(time.Second)
		x.deps.Docker, x.seldom, x.deps.SampleEvery = x.docker(t), time.Minute, 30*time.Second
		for _, c := range soak.Timetable() { // what moves a turn, and nothing else
			if !slices.Contains([]string{slotLong, slotProbe, "storm", "failover"}, c.Row) {
				x.deps.Skip = append(x.deps.Skip, c.Row)
			}
		}
		rows, probes := soak.ConformRows(x.plan), soak.ProbeRows(x.plan)
		own := func(at time.Time) string {
			i := 0
			if at.Minute()%30 == 17 {
				i = 1
			}
			return rows[(at.Unix()/1800*2+int64(i)+at.Unix()/86400)%int64(len(rows))]
		}
		long := func() (out []coChurn) {
			x.mu.Lock()
			defer x.mu.Unlock()
			for _, c := range x.churned {
				if c.o.Duration == 115*time.Second {
					out = append(out, c)
				}
			}
			return out
		}

		r := x.start(false)
		x.at(7*time.Hour + time.Minute)
		r.stop()
		played := map[string]bool{}
		for _, c := range long() {
			played[c.t.Row] = true
		}
		require.NotContains(t, played, "out-push")
		// 28 slots, less the storm's two, are fewer than the 27 rows with those
		// that a planned window moved: each row has had its turn or waits for it.
		for h := range 7 {
			for _, m := range []int{15, 17, 45, 47} {
				row := own(cbT0.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute))
				require.True(t, played[row] || h >= 6, "%s at %d:%d", row, h, m)
			}
		}
		last := map[string]time.Time{}
		for _, ev := range coEvents(x.records(), slotProbe, "probe") {
			if was, ok := last[ev.Target]; ok {
				require.LessOrEqual(t, ev.At.Sub(was), 3*time.Hour+15*time.Minute)
			}
			last[ev.Target] = ev.At
		}
		require.Len(t, last, len(probes))
		require.NotEqual(t, own(cbT0.Add(75*time.Minute)), own(cbT0.Add(99*time.Hour/99*24+75*time.Minute)), "the next day")

		// Another process, 40 min later, goes on where the clock says.
		x.mu.Lock()
		x.churned = nil
		x.mu.Unlock()
		n := len(coEvents(x.records(), slotProbe, "probe"))
		x.at(7*time.Hour + 41*time.Minute)
		r = x.start(false)
		x.at(8*time.Hour + 6*time.Minute)
		r.stop()
		first := long()[0]
		require.Equal(t, own(first.at), first.t.Row, first.at)
		next := coEvents(x.records(), slotProbe, "probe")[n:]
		k := next[0].At.Unix() / 900
		require.ElementsMatch(t, slotProbeTurn(probes, k), []string{next[0].Target, next[1].Target})
	})
}

// docker is a docker client that has no container.
func (x *coSoak) docker(t *testing.T) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "docker")
	require.NoError(t, os.WriteFile(name, []byte("#!/bin/sh\nexit 0\n"), 0o700)) //nolint:gosec // a program
	return name
}

func TestRehearsePass(t *testing.T) {
	pres := coPresentation(t)
	for _, tc := range []struct {
		name     string
		rehearse bool
	}{{"a rehearsal", true}, {"a run", false}} {
		t.Run(tc.name, func(t *testing.T) {
			coBubble(t, nil, func(t *testing.T, x *coSoak) {
				x.drive(time.Second)
				x.deps.Docker, x.deps.Rehearse = x.docker(t), tc.rehearse
				fetches := map[string]int{}
				x.parts.fetch = func(ctx context.Context, _ *http.Client, u string, d time.Duration) (*avdash.Presentation, error) {
					require.Equal(t, load.ProbeSpan, d)
					until, ok := ctx.Deadline()
					require.True(t, ok)
					require.Equal(t, load.FetchLimit, time.Until(until))
					x.mu.Lock()
					fetches[u]++
					x.mu.Unlock()
					time.Sleep(15 * time.Second)
					switch {
					case strings.Contains(u, "/s-hls/"):
						return nil, errors.New("a segment left")
					case strings.Contains(u, "/s-rtsp/"):
						return nil, nil
					}
					return pres, nil
				}
				x.runner.exits = func(s load.Spec) bool {
					return slices.ContainsFunc(s.Args, func(a string) bool {
						return strings.Contains(a, "/s-udp/stream.ts") || strings.Contains(a, "/s-av1/")
					})
				}
				x.runner.lines = func(s load.Spec) int {
					switch {
					case len(s.Mounts) > 0:
						return 2 // of the segments that were fetched
					case slices.ContainsFunc(s.Args, func(a string) bool { return strings.HasSuffix(a, ".mpd") }):
						return 475 // of ffmpeg's reader of live DASH, which counts for nothing
					case slices.ContainsFunc(s.Args, func(a string) bool { return strings.Contains(a, "/soak-push") }):
						return 5
					}
					return 0
				}
				x.at(5 * time.Minute) // after the slot of the first probes
				r := x.start(false)
				x.at(14 * time.Minute) // before the slot of the next ones
				if tc.rehearse {
					x.at(24 * time.Minute)
				}
				r.stop()

				recs := x.records()
				probes, avs := coEvents(recs, slotProbe, "probe"), coEvents(recs, slotProbe, "av")
				docs := coEvents(recs, "docs", "check")
				if !tc.rehearse {
					require.Empty(t, probes)
					require.Empty(t, docs)
					return
				}
				rows := soak.ProbeRows(x.plan)
				var order []string
				for i, ev := range probes {
					order = append(order, ev.Target)
					want := "ok"
					if ev.Target == "play-s-udp" || ev.Target == "play-s-av1" {
						want = "exit"
					}
					require.Equal(t, want, ev.Got)
					lines := map[string]float64{"out-dash": 2, "out-push": 5}
					require.InDelta(t, lines[ev.Target], ev.Value, 0, "%s: a DASH probe or fetch that failed has no lines", ev.Target)
					if i >= 2 {
						require.False(t, ev.At.Before(probes[i-2].At.Add(probes[i-2].Window)), "two at a time")
					}
				}
				require.ElementsMatch(t, rows, order)
				require.Len(t, avs, len(rows)-2, "the probes that failed have none")
				for _, av := range avs {
					i := slices.IndexFunc(probes, func(p soak.Event) bool { return p.Target == av.Target })
					require.Equal(t, probes[i].At, av.At)
					require.Equal(t, probes[i].Window, av.Window)
					require.Equal(t, probes[i].Streams, av.Streams)
					require.Equal(t, "paired", av.Expect)
					if av.Target == "play-s-hls" || av.Target == "play-s-rtsp" {
						require.Equal(t, "error", av.Got)
						continue
					}
					require.Equal(t, "paired", av.Got, av.Target)
					require.InDelta(t, 5, av.Value, 0.1)
				}
				require.Len(t, fetches, 4, "the DASH rows")
				for _, run := range x.runner.probed() {
					for _, other := range x.runner.probed() {
						if run.decode && !other.decode && other.name == run.name {
							require.False(t, run.from.Before(other.to) && other.from.Before(run.to), "it waits for its probe")
						}
					}
				}
				require.NoDirExists(t, filepath.Join(x.dir, "state", "av-0"))

				var checked []string
				for _, rec := range recs {
					if ev := rec.Event; ev != nil && ev.Kind == "check" {
						checked = append(checked, ev.Row)
					}
				}
				require.Len(t, docs, 2)
				require.Equal(t, "docs", checked[slices.Index(checked, "docs")+1], "one after the other")
				long := 0
				for _, c := range x.churned {
					if c.o.Duration > time.Minute {
						long++
					}
				}
				for _, ev := range coEvents(recs, slotLong, "op") {
					if ev.Got == "skipped" {
						long++ // a storm's window is open
					}
				}
				require.Positive(t, long)
				require.GreaterOrEqual(t, x.scans, 1)
			})
		})
	}
}

func TestLogLinesGuarded(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		o := x.run(t)
		o.log.print("soak: run: a step: failed")
		o.log.print("soak: run: a step: failed")
		o.log.print("soak: run: the password is " + x.secrets.HookSecret)
		require.Equal(t, "soak: run: a step: failed\n"+orchLogRefused+"\n", x.printed())
		time.Sleep(orchLogAgain)
		o.log.print("soak: run: a step: failed")
		require.Equal(t, 2, strings.Count(x.printed(), "a step"))
		var hits []soak.GuardHit
		for _, r := range x.records() {
			if r.Guard != nil {
				hits = append(hits, *r.Guard)
			}
		}
		require.Len(t, hits, 1)
		require.Equal(t, "log", hits[0].Record)
		require.Equal(t, []string{"secret"}, hits[0].Kinds)
	})
}

func TestOrchestrateRefusesChangedBounds(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		r := x.start(false)
		time.Sleep(time.Minute)
		x.mark(soak.Mark{Kind: "clock-start"})
		r.stop()
		r = x.start(false)
		time.Sleep(time.Minute)
		r.stop()
		m := soak.Mark{Kind: "clock-start", At: orchWall(time.Now()), BoundsHash: strings.Repeat("0", 64)}
		require.NoError(t, soak.AppendMark(x.dir, soak.NewGuard(nil), m))
		n := len(x.records())
		require.ErrorIs(t, orchestrate(t.Context(), x.dir, false, x.deps, x.parts), errOrchBounds)
		require.Len(t, x.records(), n)
		x.newRun() // it has no clock-start yet
		r = x.start(false)
		time.Sleep(time.Minute)
		r.stop()
	})
}

// A start that is stopped before its mark is written leaves none: a start
// mark that says that the journal cannot be read, when nobody has looked, can
// never be taken back.
func TestOrchestrateStoppedStart(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		x.deps.Unit = "openstreamer"
		r := x.start(false)
		time.Sleep(time.Minute)
		r.stop()
		n := len(coMarks(x.records()))

		x.mode.Store(coHangs) // the version is asked for
		r = x.start(false)
		time.Sleep(time.Second)
		r.stop()
		require.Len(t, coMarks(x.records()), n)

		x.mode.Store(coUp)
		for name, journalctl := range map[string]func(ctx context.Context) ([]byte, error){
			"it runs":    func(ctx context.Context) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() },
			"it was cut": func(ctx context.Context) ([]byte, error) { <-ctx.Done(); return nil, nil },
			// systemd stops the whole unit: its child may go first.
			"it was stopped first": func(context.Context) ([]byte, error) { return nil, errors.New("signal: terminated") },
		} {
			x.deps.Exec = func(ctx context.Context, _ string, _ ...string) ([]byte, error) { return journalctl(ctx) }
			r = x.start(false)
			time.Sleep(500 * time.Millisecond)
			r.stop()
			require.Len(t, coMarks(x.records()), n, name)
			// Of a new run the mark is all that was asked for.
			r = x.start(true)
			time.Sleep(500 * time.Millisecond)
			r.cancel()
			require.ErrorIs(t, <-r.done, errOrchStopped, name)
			require.Len(t, coMarks(x.records()), n, name)
		}
	})
}

// Whether the journal can be read is what journalctl says, not whether it ran
// at the first try.
func TestOrchestrateAsksTheJournal(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		x.deps.Unit = "openstreamer"
		for _, tc := range []struct {
			name  string
			fails int // the first tries
			says  string
			want  bool
			tries int
		}{
			{"it fails once", 1, "{}\n", true, 2},
			{"it fails until the last try", orchJournalTries - 1, "{}\n", true, orchJournalTries},
			{"it always fails", 99, "", false, orchJournalTries},
			{"it has nothing", 0, "\n", false, 1},
		} {
			tries := 0
			x.deps.Exec = func(context.Context, string, ...string) ([]byte, error) {
				if tries++; tries <= tc.fails {
					return nil, errors.New("exit status 1")
				}
				return []byte(tc.says), nil
			}
			_ = x.run(t)
			marks := coMarks(x.records())
			require.Equal(t, tc.want, marks[len(marks)-1].Journal, tc.name)
			require.Equal(t, tc.tries, tries, tc.name)
		}
	})
}

// With no cursor of its own yet, a journal is read from the start of the data
// directory's first run on: those of the units of a rehearsal, and the tool's.
func TestOrchestrateJournalSince(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		var got []sample.Options
		real := x.parts.sampler
		x.parts.sampler = func(o sample.Options) orchSampler {
			got = append(got, o)
			return real(o)
		}
		begin := time.Now()
		_ = x.run(t)
		time.Sleep(time.Hour)
		_ = x.run(t) // another run in the same directory
		time.Sleep(time.Hour)
		r := x.start(false)
		time.Sleep(time.Minute)
		r.stop()
		first := coMarks(x.records())[0].At
		require.Len(t, got, 3)
		require.WithinDuration(t, begin, got[0].Since, 0, "the first start has no mark yet")
		require.Equal(t, first, got[1].Since)
		require.Equal(t, first, got[2].Since)
	})
}

// The journal of a unit, and what lives by it.
func TestOrchestrateUnit(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		release := t.TempDir()
		var ran [][]string
		x.deps.Unit, x.deps.UserUnit, x.plan.ReleaseDir = "openstreamer", true, release
		require.NoError(t, x.plan.Save(x.dir))
		x.deps.Exec = func(_ context.Context, name string, args ...string) ([]byte, error) {
			ran = append(ran, append([]string{name}, args...))
			switch {
			case name != "journalctl" && len(ran) > 2:
				return nil, errors.New("exit status 1")
			case name != "journalctl":
				return []byte("a-token\n"), nil
			}
			return []byte("{}\n"), nil
		}
		o := x.run(t)
		require.Equal(t, []string{"journalctl", "--user", "-u", "openstreamer", "_TRANSPORT=stdout", "-n", "1", "-o", "json", "-q"}, ran[0])
		require.True(t, coMarks(x.records())[0].Journal)

		so := o.options()
		tok, err := so.SignCLI(t.Context(), "s-srtc", time.Minute)
		require.NoError(t, err)
		require.Equal(t, "a-token", tok)
		require.Equal(t, []string{
			filepath.Join(release, "openstreamer"), "sign-token", "-config", filepath.Join(x.dir, "openstreamer.yaml"),
			"-stream", "s-srtc", "-ttl", "1m0s", "-policy", "soak-token",
		}, ran[1])
		_, err = so.SignCLI(t.Context(), "s-srtc", time.Minute)
		require.Error(t, err)
		require.NotContains(t, err.Error(), release)

		// LogBytes: a span holds the heartbeats from its start on, not its end.
		for i := range 8 {
			o.beats = append(o.beats, orchBeat{at: cbT0.Add(time.Duration(i) * soak.SampleEvery), logs: 10, read: i != 6})
		}
		sum, ok := so.LogBytes(cbT0, cbT0.Add(time.Minute))
		require.True(t, ok)
		require.EqualValues(t, 60, sum)
		_, ok = so.LogBytes(cbT0.Add(time.Second), cbT0.Add(61*time.Second))
		require.False(t, ok, "a heartbeat did not read the journal")
		_, ok = so.LogBytes(cbT0, cbT0.Add(30*time.Second))
		require.False(t, ok, "three are too few")

		x.deps.Unit, x.plan.ReleaseDir = "", ""
		require.NoError(t, x.plan.Save(x.dir))
		so = x.run(t).options()
		require.Nil(t, so.LogBytes)
		require.Nil(t, so.SignCLI)
	})
}

func TestOrchestrateAddresses(t *testing.T) {
	coBubble(t, nil, func(t *testing.T, x *coSoak) {
		o := x.run(t)
		got := map[string]string{}
		for _, pl := range soak.Players(x.plan) {
			tg := o.target(pl)
			_, err := player.New(tg)
			require.NoError(t, err, pl.Row)
			require.Equal(t, pl.Token || pl.PolicyToken, tg.Token != nil, pl.Row)
			got[pl.Row] = strings.ReplaceAll(tg.URL, x.secrets.SRTPassphrase, "PASS")
		}
		for row, want := range map[string]string{
			"out-hls-ts": "http://127.0.0.1:2/live/s-rtmp/hls/index.m3u8", "out-hls-cmaf": "http://127.0.0.1:2/live/s-rtmp/cmaf/master.m3u8",
			"out-dash": "http://127.0.0.1:2/live/s-rtmp/cmaf/index.mpd", "out-httpts": "http://127.0.0.1:2/live/s-rtmp/stream.ts",
			"out-rtmp": "rtmp://127.0.0.1:6/live/s-rtmp", "out-rtsp": "rtsp://127.0.0.1:10/live/s-rtmp",
			"out-rtsp-udp": "rtsp://127.0.0.1:10/live/s-rtp?transport=udp", "out-srt": "srt://127.0.0.1:14?streamid=live/s-rtmp",
			"out-srt-pass": "srt://127.0.0.1:14?streamid=live/s-srtc&passphrase=PASS",
			"out-https":    "https://127.0.0.1:3/live/s-rtmps/hls/index.m3u8", "out-rtmps": "rtmps://127.0.0.1:8/live/s-rtmps",
			"out-rtsps": "rtsps://127.0.0.1:12/live/s-rtmps", "out-push": "rtsp://127.0.0.1:28/live/soak-push",
		} {
			require.Equal(t, want, got[row], row)
		}
		// What a probe reads shows no secret.
		for _, row := range soak.ProbeRows(x.plan) {
			pl, _ := o.row(row)
			_, err := load.Probe(x.plan, 0, o.address(pl.Output, pl.Stream), o.guard)
			require.NoError(t, err, row)
		}
	})
}

func TestOrchestratePlayers(t *testing.T) {
	coBubble(t, nil, func(t *testing.T, x *coSoak) {
		o := x.run(t)
		p := orchPlayers{o}
		require.EqualValues(t, -1, p.WrapIn("s-rtmp"))
		for row, in := range map[string]float64{"out-hls-ts": 300, "out-srt": 200, "out-rtmp": -1, "play-s-vod": 20} {
			o.progress[row] = soak.Progress{Row: row, WrapIn: in}
		}
		require.EqualValues(t, 200, p.WrapIn("s-rtmp"))

		// A wrap is an event of its own.
		pl, _ := o.row("out-srt")
		o.report(t.Context(), pl, soak.Progress{At: time.Now(), Row: "out-srt", Wraps: 1})
		o.report(t.Context(), pl, soak.Progress{At: time.Now(), Row: "out-srt", Wraps: 1})
		require.Len(t, coEvents(x.records(), "out-srt", "wrap"), 1)

		ok, failed := p.Burst(t.Context(), 30, 2*time.Second)
		require.Equal(t, 180, ok)
		require.Zero(t, failed)
		urls := map[string]bool{}
		for _, b := range x.bursts {
			urls[b.URL] = true
		}
		require.Len(t, urls, 6, "one of each protocol")

		// ready: once the server has minted a token.
		require.True(t, o.ready("out-srt-pass"))
		require.False(t, o.ready("out-abr-sw"))
		require.False(t, o.ready("no-row"))
		ladder, _ := o.row("out-abr-sw")
		tok, _, err := o.target(ladder).Token(t.Context())
		require.NoError(t, err)
		require.True(t, o.ready("out-abr-sw"))
		require.ErrorIs(t, o.guard.Check([]byte(tok)), soak.ErrGuard)
		x.mode.Store(coRefuses)
		_, _, err = o.target(ladder).Token(t.Context())
		require.Error(t, err)
		require.Error(t, p.Hold(t.Context(), "no-row", tok, time.Second))

		// A play for a moment, and what came of it.
		o.parts.churn = func(ctx context.Context, tg player.Target, co player.ChurnOptions) soak.Window {
			require.Equal(t, orchMoment, co.Duration)
			if strings.HasPrefix(tg.URL, "rtsps://127.0.0.1:34/live/s-rtmp") {
				return soak.Window{Err: "refused"}
			}
			got, _, _ := tg.Token(ctx)
			require.Equal(t, "a-token", got)
			return soak.Window{}
		}
		// The scheduler is given the run's own plays, and no row of its
		// cases is skipped for want of one.
		so := o.options()
		require.NotNil(t, so.Fill)
		require.NotNil(t, so.PlayRTSPS)
		require.NotNil(t, so.PlayTS)
		require.Equal(t, "refused", so.PlayRTSPS(t.Context(), "s-rtmp", x.plan.Ports.Spare))
		require.Empty(t, so.PlayTS(t.Context(), "s-srtc", "a-token"))

		// The players of player-limit are SRT sessions of s-vod, on the row.
		o.parts.burst = func(_ context.Context, tg player.Target, n int, hold time.Duration) (int, int) {
			require.Equal(t, "player-limit", tg.Row)
			require.Equal(t, "srt://127.0.0.1:"+strconv.Itoa(x.plan.Ports.SRT)+"?streamid=live/s-vod", tg.URL)
			require.Nil(t, tg.Token)
			require.Equal(t, 25*time.Second, hold)
			return n - 1, 1
		}
		filled, refused := so.Fill(t.Context(), "player-limit", 48, 25*time.Second)
		require.Equal(t, 47, filled)
		require.Equal(t, 1, refused)
	})
}

// What the other parts of a run are asked while it goes on.
func TestOrchestrateHears(t *testing.T) {
	coBubble(t, coFew, func(t *testing.T, x *coSoak) {
		o := x.run(t)
		o.record(soak.Record{Kind: "event", Event: &soak.Event{At: cbT0, Row: "event-feed", Kind: "feed", Got: "reset"}})
		require.EqualValues(t, 1, o.feedResets())
		o.record(soak.Record{Kind: "event", Event: &soak.Event{At: cbT0, Row: "edit-outputs", Kind: "planned", Streams: []string{"s-srtl"}, Window: time.Minute}})
		require.True(t, o.planned("s-srtl", cbT0.Add(time.Minute), cbT0.Add(2*time.Minute)))
		require.False(t, o.planned("s-srtl", cbT0.Add(61*time.Second), cbT0.Add(2*time.Minute)))
		require.False(t, o.planned("s-vod", cbT0, cbT0))
		require.NoError(t, o.ledger.Close())
		o.record(soak.Record{Kind: "event", Event: &soak.Event{At: cbT0.Add(2 * time.Hour), Row: "flap", Kind: "planned", Streams: []string{"s-fo"}, Window: time.Minute}})
		require.Len(t, o.windows, 1, "the old one is forgotten")
		require.Contains(t, x.printed(), "write the ledger")
		require.NotContains(t, x.printed(), x.dir)
	})
}

// What the server and the console tell a run is heard, and comes to the
// records that the verdict asks for.
func TestOrchestrateHearsTheServer(t *testing.T) {
	coBubble(t, func(p *soak.Plan) { p.NVENC, p.Streams = false, []string{"s-rtmp", "s-srtl", "s-srtc"} }, func(t *testing.T, x *coSoak) {
		x.seldom, x.deps.SampleEvery = time.Minute, time.Minute
		for _, c := range soak.Timetable() {
			x.deps.Skip = append(x.deps.Skip, c.Row)
		}
		tab := filepath.Join(x.dir, "console", "console-tab.jsonl")
		require.NoError(t, os.MkdirAll(filepath.Dir(tab), 0o700))
		say := func(line string) {
			f, err := os.OpenFile(tab, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			require.NoError(t, err)
			_, err = f.WriteString(line + "\n")
			require.NoError(t, errors.Join(err, f.Close()))
		}
		say(`{"at":"2026-12-15T00:00:00Z","ok":true}`) // the process before this one has recorded it
		send := func(id, stream string) {
			x.feed <- "id: " + id + "\nevent: stream.started\ndata: {\"time\":\"" + time.Now().UTC().Format(time.RFC3339) + "\",\"stream\":\"" + stream + "\"}\n\n"
		}
		deliver := func(id string) {
			x.mu.Lock()
			m := x.matcher
			x.mu.Unlock()
			require.NotNil(t, m, "the receiver runs")
			m.Delivered(id)
			x.filed.Add(1)
		}

		x.at(50 * time.Minute)
		r := x.start(false)
		x.at(51 * time.Minute)
		say(`{"at":"2026-12-15T00:51:00Z","ok":true,"nodes":7}`)
		send("e-1", "s-rtmp")
		deliver("e-1")
		send("e-2", "s-srtl") // the HTTP target leaves it out
		x.at(80 * time.Minute)
		x.mu.Lock()
		x.packets["out-srt-long"] = soak.SRTKeyPackets + 2*soak.SRTKeyMargin
		x.mu.Unlock()
		// The passes of the checks are at 0:54:40 and every hour after it. An
		// event comes between each two, and in the second hour a reset too.
		for i, id := range []string{"e-3", "e-4", "e-5"} {
			x.at(80*time.Minute + time.Duration(i)*time.Hour)
			send(id, "s-rtmp")
			deliver(id)
			if i == 1 {
				x.feed <- "event: reset\ndata: {}\n\n"
			}
		}
		x.at(3*time.Hour + 56*time.Minute)
		r.stop()

		recs := x.records()
		matched := 0.0
		for _, ev := range coEvents(recs, "webhook-http", "webhook") {
			require.Equal(t, "delivered", ev.Got)
			matched += ev.Value
		}
		require.EqualValues(t, 4, matched)
		left := coEvents(recs, "webhook-http", "check")
		require.Equal(t, []string{"left-out"}, coGot(left))
		require.EqualValues(t, 1, left[0].Value)

		read, resets := 0.0, 0
		for _, ev := range coEvents(recs, "event-feed", "feed") {
			read += ev.Value
			if ev.Got == "reset" {
				resets++
			}
		}
		require.EqualValues(t, 5, read)
		require.Equal(t, 1, resets)
		filed := coEvents(recs, "webhook-file", "check")
		require.Equal(t, []string{"filtered", "filtered"}, coGot(filed), "the hour of the reset says nothing")
		for i, at := range []time.Duration{time.Hour, 3 * time.Hour} {
			require.WithinDuration(t, cbT0.Add(at+54*time.Minute+50*time.Second), filed[i].At, 5*time.Second)
		}

		var tabs []soak.ConsoleTab
		for _, rec := range recs {
			if rec.Console != nil {
				tabs = append(tabs, *rec.Console)
			}
		}
		require.Len(t, tabs, 1)
		require.EqualValues(t, 7, tabs[0].Nodes)

		rekeys := coEvents(recs, "srt-rekey", "check")
		require.Equal(t, []string{"playing"}, coGot(rekeys))
		require.EqualValues(t, 1, rekeys[0].Value)

		// Each user logs in with one request before it sends several at once.
		for _, user := range []string{x.secrets.Editor.Name, x.secrets.Viewer.Name} {
			i := slices.IndexFunc(x.asked, func(a string) bool {
				return strings.HasPrefix(a, user+" ") && !strings.HasSuffix(a, "/api/v1/version")
			})
			require.Equal(t, user+" /api/v1/me", x.asked[i])
		}
	})
}

// A capture asks the run what it may play, and what it has to expect: no
// stream whose planned window is open, though the process before this one
// opened it, no row without its token, and the audio language in force.
func TestCapturesAskTheRun(t *testing.T) {
	coBubble(t, func(p *soak.Plan) { p.NVENC, p.Streams = false, []string{"s-vod", "abr-sw"} }, func(t *testing.T, x *coSoak) {
		x.drive(time.Second)
		x.seldom, x.deps.SampleEvery = time.Minute, 30*time.Second
		for _, c := range soak.Timetable() {
			if !slices.Contains([]string{slotChurn, slotLong, "edit-live"}, c.Row) {
				x.deps.Skip = append(x.deps.Skip, c.Row)
			}
		}
		x.mintless.Store(true)
		x.at(time.Hour)
		r := x.start(false)
		x.at(61 * time.Minute)
		r.stop()
		l, err := soak.OpenLedger(x.dir, soak.NewGuard(nil), nil)
		require.NoError(t, err)
		require.NoError(t, l.Write(soak.Record{Kind: "event", Event: &soak.Event{
			At: orchWall(time.Now()), Row: "edit-live", Kind: "planned", Streams: []string{"s-vod"}, Window: 59 * time.Minute,
		}}))
		require.NoError(t, l.Close())
		played := func() map[string][]coChurn { // since the last call, by row
			x.mu.Lock()
			defer x.mu.Unlock()
			out := map[string][]coChurn{}
			for _, c := range x.churned {
				out[c.t.Row] = append(out[c.t.Row], c)
			}
			x.churned = nil
			return out
		}
		played()

		r = x.start(false)
		x.at(119 * time.Minute)
		require.Contains(t, x.status(), "gate open")
		require.Empty(t, played(), "one is in its window, and the other has no token")
		x.at(150 * time.Minute)
		some := played()
		require.NotContains(t, some, "out-abr-sw")
		langs := map[string]bool{}
		for _, c := range some["play-s-vod"] {
			require.NotEmpty(t, c.lang)
			require.Equal(t, c.lang, c.o.AudioLanguage)
			langs[c.lang] = true
			// A window is told what its row may show: the file starts again.
			require.NotZero(t, c.o.Policy)
			require.Equal(t, soak.ChurnPolicyFor("play-s-vod"), c.o.Policy)
		}
		require.Len(t, langs, 2, "edit-live changed it at 2:27:30")
		x.mintless.Store(false)
		x.at(180 * time.Minute)
		require.NotEmpty(t, played()["out-abr-sw"])
		r.stop()
	})
}

// The hourly checks are given the run's own means: a token of the policy
// soak-token that the server admits, and the run's guard, which is told of
// each sign-in before its token is used.
func TestChecksAskTheRun(t *testing.T) {
	// The checks dial the media listener themselves, so it is a real one.
	var (
		mu     sync.Mutex
		secret []byte
		now    time.Time
		asked  []string
	)
	media := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/live/s-srtc/stream.ts" {
			rw.WriteHeader(http.StatusNotFound)
			return
		}
		tok := r.URL.Query().Get("token")
		mu.Lock()
		asked = append(asked, tok)
		_, err := policy.Verify(secret, "s-srtc", tok, now)
		mu.Unlock()
		if err != nil {
			rw.WriteHeader(http.StatusForbidden)
		}
	}))
	t.Cleanup(media.Close)
	port := media.Listener.Addr().(*net.TCPAddr).Port

	coBubble(t, func(p *soak.Plan) { p.Ports.HTTP = port }, func(t *testing.T, x *coSoak) {
		x.drive(time.Second)
		mu.Lock()
		secret, now = []byte(x.secrets.PolicySecret), time.Now()
		mu.Unlock()
		o := x.run(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			o.checks(ctx, NewScheduler(o.options()), NewMatcher(o.clock, o.record), time.Now(), map[string]time.Duration{"docs": 0})
		}()
		time.Sleep(30 * time.Minute)
		cancel()
		<-done

		// The play that the policy must admit carried a token that it admits.
		// The other plays of the check are those that the policy refuses.
		mu.Lock()
		good := 0
		for _, tok := range asked {
			if _, err := policy.Verify(secret, "s-srtc", tok, now); err == nil {
				good++
				require.ErrorIs(t, o.guard.Check([]byte(tok)), soak.ErrGuard)
			}
		}
		mu.Unlock()
		require.Equal(t, 1, good)
		admitted := 0
		for _, ev := range coEvents(x.records(), "policy", "check") {
			if ev.Expect == "200" {
				admitted++
				require.Equal(t, "no-session", ev.Got, "the token was admitted; the fake lists no session")
			}
		}
		require.Equal(t, 1, admitted)

		// The standing sign-ins are known to the run's guard.
		b, err := os.ReadFile(filepath.Join(x.dir, checkSignInsFile))
		require.NoError(t, err)
		var doc checkSignInsDoc
		require.NoError(t, json.Unmarshal(b, &doc))
		require.NotNil(t, doc.Used)
		require.NotNil(t, doc.Idle)
		for _, in := range []*checkSignIn{doc.Used, doc.Idle} {
			require.NotEmpty(t, in.Token)
			require.ErrorIs(t, o.guard.Check([]byte(in.Token)), soak.ErrGuard)
		}
	})
}

func TestOrchestrateRefusesBadDirectory(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(t *testing.T, dir string)
		want  string
	}{
		{"no plan", func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Remove(filepath.Join(dir, "plan.json")))
		}, "plan.json"},
		{"no secrets", func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Remove(filepath.Join(dir, "secrets.json")))
		}, "secrets.json"},
		{"no CA", func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Remove(filepath.Join(dir, "tls/ca.pem")))
		}, "tls/ca.pem"},
		{"a broken CA", func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "tls/ca.pem"), nil, 0o600))
		}, "no certificate"},
		{"no image", func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Remove(filepath.Join(dir, "assets/mark-b.png")))
		}, "mark-b.png"},
		{"a broken index", func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "ledger"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "ledger/marks.jsonl"), []byte("no line\n"), 0o600))
		}, "marks"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			coBubble(t, coFew, func(t *testing.T, x *coSoak) {
				tc.spoil(t, x.dir)
				err := orchestrate(t.Context(), x.dir, false, x.deps, x.parts)
				require.ErrorContains(t, err, tc.want)
				require.NotContains(t, err.Error(), x.dir)
			})
		})
	}
}

// The real receiver, on a port that another program has until later.
func TestOrchestrateWaitsForThePort(t *testing.T) {
	t.Parallel()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	o := &orchRun{
		parts: orchRealParts(), clock: RealClock(), secrets: soak.Secrets{HookSecret: "a-secret", HookHeader: "a-header"}, guard: soak.NewGuard(nil),
		plan: soak.Plan{Ports: soak.Ports{Hooks: ln.Addr().(*net.TCPAddr).Port}},
	}
	var logs strings.Builder
	o.log = &orchLog{w: &logs, guard: o.guard, said: map[string]time.Time{}}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	o.receive(ctx, NewMatcher(o.clock, func(soak.Record) {}))
	require.Contains(t, logs.String(), "receive the webhooks")
	require.NoError(t, ln.Close())

	ctx, cancel = context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		o.receive(ctx, NewMatcher(o.clock, func(soak.Record) {}))
	}()
	at := "http://" + ln.Addr().String()
	require.Eventually(t, func() bool {
		resp, err := http.Get(at) //nolint:noctx // a test's own server
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusMethodNotAllowed
	}, 20*time.Second, 10*time.Millisecond)
	cancel()
	<-done
	_, err = (&net.Dialer{}).DialContext(t.Context(), "tcp", ln.Addr().String())
	require.Error(t, err)
}
