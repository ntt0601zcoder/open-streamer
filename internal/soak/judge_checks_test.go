package soak

import (
	"encoding/json"
	"fmt"
	"math"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// jkRun is a synthetic run with a run-start and a clock-start at t0, whose
// records go to the lane's machines on a fakeEnv, or to a whole Judge. It has
// a heartbeat a minute, the most that is no pause.
type jkRun struct {
	t     *testing.T
	at    time.Time // of the next heartbeat
	start float64   // Server.Start of the heartbeats

	env      *fakeEnv
	machines []machine

	judge *Judge
	fed   int64
}

// jkBoth runs a test on a fakeEnv ("env") and through Judge.Feed ("feed").
func jkBoth(t *testing.T, test func(r *jkRun)) {
	t.Helper()
	jkBothBefore(t, func(r *jkRun) {
		r.feed(mark("clock-start", r.at))
		test(r)
	})
}

// jkBothBefore is jkBoth without the clock-start.
func jkBothBefore(t *testing.T, test func(r *jkRun)) {
	t.Helper()
	for name, whole := range map[string]bool{"env": false, "feed": true} {
		t.Run(name, func(t *testing.T) {
			// A panic fails its own test, so that the others still run.
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("panic: %v\n%s", p, debug.Stack())
				}
			}()
			r := &jkRun{t: t, at: t0, start: testStart}
			if whole {
				r.judge = NewJudge(plan)
			} else {
				r.env, r.machines = newFakeEnv(), checkMachines(plan)
				r.env.c.Start = time.Time{}
			}
			r.feed(mark("run-start", r.at))
			test(r)
		})
	}
}

func (r *jkRun) feed(records ...Record) {
	for _, rec := range records {
		if r.judge != nil {
			r.fed++
			r.judge.Feed(Position{File: "20261215.jsonl", Offset: r.fed}, rec)
			continue
		}
		counted, beats := r.env.c.Counted, r.env.beats
		for i, m := range r.machines {
			if i > 0 && rec.Sample != nil { // one heartbeat, whatever reads it
				r.env.c.Counted, r.env.beats = counted, beats
			}
			r.env.feed(m, rec)
		}
	}
}

// beats feeds the heartbeats of d, each changed by the edits.
func (r *jkRun) beats(d time.Duration, edits ...func(*Sample)) {
	for end := r.at.Add(d); r.at.Before(end); r.at = r.at.Add(time.Minute) {
		s := heartbeat(r.at)
		s.Server.Start = r.start
		for _, edit := range edits {
			edit(&s)
		}
		if r.env != nil && r.env.beats > 0 {
			r.env.c.Counted += time.Minute - SampleEvery // the fakeEnv counts 10 s for each
		}
		r.feed(rec(s))
	}
}

// now is a time between the last heartbeat and the next, at which the soak's
// own records begin.
func (r *jkRun) now() time.Time { return r.at.Add(-55 * time.Second) }

// event feeds an event that begins now, unless it has a time.
func (r *jkRun) event(ev Event) {
	if ev.At.IsZero() {
		ev.At = r.now()
	}
	r.feed(rec(ev))
}

// planned opens a planned window of a row's streams now.
func (r *jkRun) planned(row string, d time.Duration, streams ...string) {
	if r.env != nil {
		for _, s := range streams {
			r.env.windows = append(r.env.windows, fakeWindow{kind: "planned", stream: s, from: r.now(), to: r.now().Add(d)})
		}
	}
	r.event(Event{Row: row, Kind: "planned", Streams: streams, Window: d})
}

// pause lets d pass with no heartbeat. Its recovery window lasts 15 min when
// held, and is over at once when not; the webhook bounds stay excused for
// the 120 s after it either way.
func (r *jkRun) pause(d time.Duration, held bool) (from, to time.Time) {
	from, to = r.at.Add(-time.Minute), r.at.Add(d)
	if held { // a player that reported, and does not rise again
		r.feed(rec(Progress{At: r.now(), Row: "out-rtsp", Units: 1, WrapIn: -1}))
	}
	if r.env != nil {
		end := to.Add(120*time.Second + 1)
		if held {
			end = to.Add(15 * time.Minute)
		}
		r.env.windows = append(r.env.windows, fakeWindow{kind: "pause", from: from, to: end, sameBoot: true})
		r.env.c.Pauses = append(r.env.c.Pauses, Span{From: from, To: to, Why: "gap"})
		r.env.c.Counted -= time.Minute // the next heartbeat ends the pause, and counts nothing
	}
	r.at = to
	r.beats(time.Minute)
	return from, to
}

// restart shows a new server process from the next heartbeat on, after the
// mark of a planned restart when it is one.
func (r *jkRun) restart(planned bool) {
	if planned {
		if r.env != nil {
			r.env.windows = append(r.env.windows, fakeWindow{kind: "restart", from: r.now(), to: r.at})
		}
		r.feed(mark("planned-restart", r.now()))
	}
	r.start += 1000
	r.beats(time.Minute)
}

// reload writes the checkpoint and goes on from it.
func (r *jkRun) reload() {
	r.t.Helper()
	if r.judge != nil {
		b, err := json.Marshal(r.judge)
		require.NoError(r.t, err)
		r.judge, err = LoadJudge(plan, b)
		require.NoError(r.t, err)
		return
	}
	fresh := checkMachines(plan)
	for i, m := range r.machines {
		b, err := json.Marshal(m.state())
		require.NoError(r.t, err)
		require.NoError(r.t, json.Unmarshal(b, fresh[i].state()))
	}
	r.machines = fresh
}

// of are the findings of a bound.
func (r *jkRun) of(bound string) []Finding {
	var all []Finding
	if r.judge != nil {
		all = r.judge.Findings()
	} else {
		all = r.env.findings()
	}
	return slices.DeleteFunc(all, func(f Finding) bool { return f.Bound != bound })
}

func (r *jkRun) none(bounds ...string) {
	r.t.Helper()
	for _, bound := range bounds {
		require.Empty(r.t, r.of(bound), bound)
	}
}

// one is the one finding of a bound.
func (r *jkRun) one(bound, row string, sev Severity) Finding {
	r.t.Helper()
	of := r.of(bound)
	require.Len(r.t, of, 1, "the findings of %s", bound)
	require.Equal(r.t, row, of[0].Row)
	require.Equal(r.t, sev, of[0].Severity)
	return of[0]
}

// table is the one table with a title, of a day.
func (r *jkRun) table(title string, day int) Table {
	r.t.Helper()
	machines := r.machines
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
	for _, row := range out[0].Rows {
		require.Len(r.t, row, len(out[0].Head), title)
	}
	return out[0]
}

// row is the row of a table of a day, by its first cell.
func (r *jkRun) row(title string, day int, first string) []string {
	r.t.Helper()
	for _, row := range r.table(title, day).Rows {
		if row[0] == first {
			return row
		}
	}
	r.t.Fatalf("%s has no row %s", title, first)
	return nil
}

// ForTestJkBounds is jkBounds for the package soak_test.
var ForTestJkBounds = jkBounds

// jkBounds are the bounds that the lane files.
var jkBounds = []string{
	"decode-errors", "dvr-size", "dvr-gap", "auth-open", "token-bypass", "webhook-missing", "webhook-signature",
	"edit-outcome", "runtime-reap", "thumbnail-age", "docs-read", "av-offset", "av-offset-relay", "av-offset-push",
	"av-creep", "av-marks", "av-silent",
}

// jkCheck is an hourly check.
func jkCheck(row, expect, got string, value float64) Event {
	return Event{Row: row, Kind: "check", Expect: expect, Got: got, Value: value}
}

// jkProbe is a decode probe of a player row.
func jkProbe(row, got string, lines float64) Event {
	return Event{Row: "decode-probe", Kind: "probe", Target: row, Streams: []string{jkStream(row)}, Window: 30 * time.Second, Expect: "ok", Got: got, Value: lines}
}

// jkAV is a measure of sound against picture of a player row.
func jkAV(row, got string, value float64) Event {
	return Event{Row: "decode-probe", Kind: "av", Target: row, Streams: []string{jkStream(row)}, Window: 30 * time.Second, Expect: "paired", Got: got, Value: value}
}

func jkStream(row string) string {
	i := slices.IndexFunc(playerTable, func(p PlayerSpec) bool { return p.Row == row })
	return playerTable[i].Stream
}

// jkGap is a gap of the recording.
func jkGap(from time.Time, d time.Duration) Event {
	return Event{Row: "dvr", Kind: "check", Expect: "gap", Got: "gap", Value: float64(from.Unix()), Window: d}
}

// jkLadderGap is a gap of abr-loop's recording.
func jkLadderGap(from time.Time, d time.Duration) Event {
	ev := jkGap(from, d)
	ev.Row, ev.Target = "dvr-ladder", "abr-loop"
	return ev
}

// TestJudgeChecks: each check, edit and probe against what is expected of it.
func TestJudgeChecks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ev    Event
		bound string // "": nothing is filed
		row   string
		sev   Severity
	}{
		{"auth open", jkCheck("auth", "401", "200", 0), "auth-open", "auth", S1},
		{"auth refused", jkCheck("auth", "401", "401", 0), "", "", 0},
		{"auth broken", jkCheck("auth", "401", "500", 0), "edit-outcome", "auth", S2},
		{"token served", jkCheck("play-token", "403", "200", 0), "token-bypass", "play-token", S1},
		{"token served in part", jkCheck("play-token", "403", "206", 0), "token-bypass", "play-token", S1},
		{"token refused", jkCheck("play-token", "403", "403", 0), "", "", 0},
		{"token unread", jkCheck("play-token", "403", "timeout", 0), "edit-outcome", "play-token", S2},
		{"policy served", jkCheck("policy", "403", "200", 0), "token-bypass", "policy", S1},
		{"policy admits", jkCheck("policy", "200", "200", 0), "", "", 0},
		{"policy refuses", jkCheck("policy", "200", "403", 0), "edit-outcome", "policy", S2},
		{"policy uncounted", jkCheck("policy", "counted", "uncounted", 0), "edit-outcome", "policy", S2},
		{"policy without a session", jkCheck("policy", "200", "no-session", 0), "edit-outcome", "policy", S2},
		{"thumbnail fresh", jkCheck("thumbnail", "200", "200", 30), "", "", 0},
		{"thumbnail old", jkCheck("thumbnail", "200", "200", 70), "thumbnail-age", "thumbnail", S2},
		{"thumbnail stuck", jkCheck("thumbnail", "200", "200", 700), "thumbnail-age", "thumbnail", S1},
		{"thumbnail gone", jkCheck("thumbnail", "200", "404", 0), "edit-outcome", "thumbnail", S2},
		{"watermark", jkCheck("watermark", "ok", "error", 0), "edit-outcome", "watermark", S2},
		{"docs", jkCheck("docs", "200", "404", 0), "edit-outcome", "docs", S2},
		{"console-read", jkCheck("console-read", "200", "503", 0), "edit-outcome", "console-read", S2},
		{"dvr read", jkCheck("dvr", "200", "500", 0), "edit-outcome", "dvr", S2},
		{"edit", Event{Row: "edit-outputs", Kind: "edit", Expect: "outputs", Got: "live"}, "edit-outcome", "edit-outputs", S2},
		{"edit as expected", Event{Row: "edit-outputs", Kind: "edit", Expect: "outputs", Got: "outputs"}, "", "", 0},
		{"kick", Event{Row: "session-kick", Kind: "edit", Expect: "403", Got: "200"}, "edit-outcome", "session-kick", S2},
		{"probe", jkProbe("out-rtsp", "ok", 2), "decode-errors", "out-rtsp", S2},
		{"probe clean", jkProbe("out-rtsp", "ok", 0), "", "", 0},
		{"probe exit", jkProbe("out-rtsp", "exit", 0), "edit-outcome", "out-rtsp", S2},
		{"reaped", Event{Row: "runtime-churn", Kind: "op", Expect: "reaped", Got: "reaped", Value: 59}, "", "", 0},
		{"reaped late", Event{Row: "runtime-churn", Kind: "op", Expect: "reaped", Got: "reaped", Value: 60}, "runtime-reap", "runtime-churn", S2},
		{"listed", Event{Row: "runtime-churn", Kind: "op", Expect: "reaped", Got: "listed", Value: 300}, "runtime-reap", "runtime-churn", S1},
		{"a churn left out", Event{Row: "runtime-churn", Kind: "op", Expect: "reaped", Got: "skipped", Value: 300}, "", "", 0},
		{"another operation", Event{Row: "reload", Kind: "op", Got: "a", Value: 300}, "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jkBoth(t, func(r *jkRun) {
				r.beats(2 * time.Minute)
				r.event(tc.ev)
				for _, bound := range jkBounds {
					if bound != tc.bound {
						r.none(bound)
					}
				}
				if tc.bound != "" {
					require.Equal(r.t, r.now(), r.one(tc.bound, tc.row, tc.sev).At)
				}
			})
		})
	}
}

// TestJudgeChecksExcused: what a window excuses of the checks, and what it
// never does.
func TestJudgeChecksExcused(t *testing.T) {
	windows := map[string]func(r *jkRun, streams ...string){
		"planned":  func(r *jkRun, streams ...string) { r.planned("failover", 5*time.Minute, streams...) },
		"recovery": func(r *jkRun, _ ...string) { r.pause(10*time.Minute, true) },
	}
	for kind, open := range windows {
		t.Run(kind, func(t *testing.T) {
			jkBoth(t, func(r *jkRun) {
				r.beats(2 * time.Minute)
				open(r, "abr-sw", "s-rtmp", "s-fo")
				r.event(jkProbe("out-rtsp", "ok", 2))
				r.event(jkProbe("out-rtsp", "exit", 3))
				r.event(Event{Row: "dvr", Kind: "check", Expect: "played", Got: "failed", Window: 5 * time.Second})
				r.none("decode-errors", "edit-outcome")

				r.event(jkCheck("auth", "401", "200", 0))
				r.event(jkCheck("play-token", "403", "200", 0))
				r.one("auth-open", "auth", S1)
				r.one("token-bypass", "play-token", S1)

				r.event(jkCheck("thumbnail", "200", "200", 700))
				r.event(jkCheck("watermark", "ok", "error", 0))
				if kind == "planned" { // an edit is recorded inside the window it opens
					r.none("thumbnail-age")
					r.one("edit-outcome", "watermark", S2)
				} else {
					r.none("edit-outcome")
				}
			})
		})
	}
	t.Run("another stream", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			r.beats(2 * time.Minute)
			r.planned("edit-live", 5*time.Minute, "s-vod")
			r.event(jkCheck("thumbnail", "200", "200", 700))
			r.event(jkProbe("out-rtsp", "ok", 2))
			r.one("thumbnail-age", "thumbnail", S1)
			r.one("decode-errors", "out-rtsp", S2)
		})
	})
	t.Run("a span that began before", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			r.beats(2 * time.Minute)
			before := r.now().Add(-10 * time.Second)
			r.planned("failover", time.Minute, "s-rtmp")
			ev := jkProbe("out-rtsp", "exit", 4)
			ev.At = before
			r.event(ev)
			r.none("decode-errors", "edit-outcome")
			ev.Window = 10 * time.Second // it ended as the window opened
			r.event(ev)
			r.one("decode-errors", "out-rtsp", S2)
		})
	})
	t.Run("the push reads what s-rtsp sends", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			r.beats(2 * time.Minute)
			r.planned("storm", 5*time.Minute, plan.Streams...)
			r.event(jkProbe("out-push", "exit", 2))
			r.none("decode-errors", "edit-outcome")
		})
	})
	t.Run("the lines of the push are reported and not judged", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			r.beats(2 * time.Minute)
			r.event(jkProbe("out-push", "ok", 5))
			r.none("decode-errors", "edit-outcome")
			r.event(jkProbe("out-push", "exit", 3))
			r.none("decode-errors")
			r.one("edit-outcome", "out-push", S2)
			require.Equal(r.t, []string{"out-push", "2", "0", "1", "8", "5"}, r.row(checkTitleProbes, 1, "out-push"))
		})
	})
	t.Run("in flight as the server restarts", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			r.beats(2 * time.Minute)
			before := r.now().Add(-time.Second)
			if r.env != nil {
				r.env.windows = append(r.env.windows, fakeWindow{kind: "restart", from: r.now(), to: r.at.Add(time.Minute)})
			}
			r.feed(mark("planned-restart", r.now()))
			ev := Event{At: before, Row: "config-put", Kind: "edit", Expect: "unchanged", Got: "refused"}
			r.event(ev)
			r.none("edit-outcome")
		})
	})
}

// TestCaseChecksFile: each check and edit of the cases that D27 added files
// nothing as expected, and edit-outcome with every other answer that its
// writer in internal/soak/control may give.
func TestCaseChecksFile(t *testing.T) {
	for _, tc := range []struct {
		row    string
		kind   EventKind
		expect string
		value  float64
		others []string
	}{
		{"sign-in", "check", "admitted", 0, []string{"refused", "http-5xx", "timeout"}},
		{"sign-in", "check", "signed-out", 0, []string{"http-5xx"}},
		{"sign-ins", "check", "admitted", 1797300000, []string{"refused", "http-4xx"}},
		{"sign-ins", "check", "idle", 1797300000, []string{"timeout"}},
		{"sign-ins", "check", "expired", 1797300000, []string{"http-5xx"}},
		{"sign-ins", "check", "restarted", 1797300000, []string{"http-5xx"}},
		{"sign-ins", "check", "unknown", 0, []string{"rate-limited"}},
		{"sign-ins", "check", "bounded", 9, []string{"over", "parse", "503"}},
		{"sign-in-revoke", "edit", "unchanged", 0, []string{"differs", "rebuild", "http-4xx", "error"}},
		{"sign-in-revoke", "check", "revoked", 0, []string{"http-5xx"}},
		{"sign-in-revoke", "check", "admitted", 0, []string{"refused"}},
		{"edit-meta", "edit", "metadata", 0, []string{"live", "unchanged", "http-4xx"}},
		{"restart-stream", "edit", "restarted", 0, []string{"http-4xx"}},
		{"restart-stream", "check", "running", 0, []string{"unchanged", "no_input", "timeout"}},
		{"player-limit", "check", "admitted", 47, []string{"refused"}},
		{"player-limit", "check", "limit", 0, []string{"admitted", "refused"}}, // no door: the limit does not hold
		{"listener-move", "edit", "unchanged", 0, []string{"differs"}},
		{"listener-move", "check", "open", 25554, []string{"closed"}},
		{"listener-move", "check", "closed", 25556, []string{"open"}},
		{"log-level", "edit", "ok", 0, []string{"http-5xx"}},
		{"log-level", "check", "warn", 0, []string{"info", "other"}},
		{"log-level", "check", "info", 0, []string{"warn"}},
		{"log-level", "check", "quiet", 4096, []string{"lines"}},
		{"log-level", "check", "lines", 4096, []string{"quiet"}},
		{"log-level", "check", "skipped", 0, nil}, // the heartbeats did not tell, and both words say so
		{"cli-token", "check", "admitted", 0, []string{"refused", "error", "timeout"}},
		{"srt-rekey", "check", "playing", 1, []string{"cut"}},
		{"settings", "check", "set", 0, []string{"differs", "404", "parse"}},
		{"dvr-ladder", "check", "first", 1, []string{"all", "404", "parse"}},
		{"dvr-ladder", "check", "bounded", 3600, []string{"over", "404", "timeout"}},
		{"dvr-ladder", "check", "played", 0, []string{"failed"}},
		{"dvr-ladder", "check", "unrecorded", 0, nil},
		{"webhook-http", "check", "left-out", 40, []string{"delivered"}},
		{"webhook-file", "check", "filtered", 6, []string{"unfiltered"}},
	} {
		t.Run(tc.row+"/"+tc.expect, func(t *testing.T) {
			jkBoth(t, func(r *jkRun) {
				r.beats(2 * time.Minute)
				ev := Event{Row: tc.row, Kind: tc.kind, Expect: tc.expect, Got: tc.expect, Value: tc.value}
				r.event(ev)
				r.none(jkBounds...)
				for i, got := range tc.others {
					r.beats(time.Minute)
					ev.Got = got
					r.event(ev)
					f := r.one("edit-outcome", tc.row, S2) // one for the hour, which counts them
					require.Equal(r.t, i+1, f.Count, got)
					require.Equal(r.t, r.now(), f.End)
				}
				for _, bound := range jkBounds {
					if bound != "edit-outcome" {
						r.none(bound)
					}
				}
			})
		})
	}

	// The rule has no list of rows: one that is added has it too.
	for _, kind := range []EventKind{"check", "edit"} {
		t.Run("every row/"+string(kind), func(t *testing.T) {
			jkBoth(t, func(r *jkRun) {
				r.beats(2 * time.Minute)
				rows := Rows()
				want := make([]string, 0, len(rows))
				for _, row := range rows {
					want = append(want, row.ID)
					r.event(Event{Row: row.ID, Kind: kind, Expect: "set", Got: "differs"})
				}
				require.ElementsMatch(r.t, want, jkRowsOf(r.of("edit-outcome")))
			})
		})
	}
}

// TestSignInOpenIsAuthOpen: a sign-in that is let in after its end is an open
// door, which no window excuses.
func TestSignInOpenIsAuthOpen(t *testing.T) {
	for row, ends := range map[string][]string{
		"sign-in":        {"signed-out"},
		"sign-ins":       {"idle", "expired", "restarted", "unknown"},
		"sign-in-revoke": {"revoked"},
	} {
		for _, expect := range ends {
			t.Run(row+"/"+expect, func(t *testing.T) {
				jkBoth(t, func(r *jkRun) {
					r.beats(2 * time.Minute)
					r.event(jkCheck(row, expect, "admitted", 1797300000))
					f := r.one("auth-open", row, S1)
					require.Equal(r.t, r.now(), f.At)
					require.Equal(r.t, 1.0, f.Value)
					r.none("edit-outcome", "token-bypass")
					if r.judge != nil {
						require.Contains(r.t, r.judge.Clock().StoppedBy, f.ID)
					}
				})
			})
		}
	}
	t.Run("in a recovery window", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			r.beats(2 * time.Minute)
			r.pause(10*time.Minute, true)
			r.event(jkCheck("sign-in", "admitted", "refused", 0))
			r.event(jkCheck("sign-ins", "bounded", "over", 9))
			r.none("auth-open", "edit-outcome")
			r.event(jkCheck("sign-ins", "restarted", "admitted", 1797300000))
			r.one("auth-open", "sign-ins", S1)
			r.none("edit-outcome")
		})
	})
}

// TestJudgePlaybacks: a recording that never plays across a hole files at the
// first playback, though the hour between plays.
func TestJudgePlaybacks(t *testing.T) {
	play := func(expect, got string) Event {
		return Event{Row: "dvr", Kind: "check", Expect: expect, Got: got, Value: 1, Window: 5 * time.Second}
	}
	jkBoth(t, func(r *jkRun) {
		r.beats(2 * time.Minute)
		r.event(play("unrecorded", "unrecorded"))
		r.event(play("played", "played"))
		r.none("edit-outcome")
		first := r.now()
		r.event(play("played", "failed"))
		require.Equal(r.t, first, r.one("edit-outcome", "dvr", S2).At)
		for i := range 4 {
			r.beats(time.Hour)
			r.event(play("played", []string{"played", "failed"}[i%2]))
		}
		require.Len(r.t, r.of("edit-outcome"), 3, "one for each hour with a failed one")
	})

	// Each recording has the windows of its own stream.
	ladder := play("played", "failed")
	ladder.Row = "dvr-ladder"
	for window, row := range map[string]string{"abr-loop": "dvr", "s-fo": "dvr-ladder"} {
		t.Run("a window of "+window, func(t *testing.T) {
			jkBoth(t, func(r *jkRun) {
				r.beats(2 * time.Minute)
				r.planned("storm", 2*time.Minute, window)
				r.event(ladder)
				r.event(play("played", "failed"))
				r.one("edit-outcome", row, S2)
			})
		})
	}
}

// TestJudgeLadderAnswers: which renditions a recording holds, and how much of
// them, are answers and no playbacks, so a planned window of the stream does
// not excuse them.
func TestJudgeLadderAnswers(t *testing.T) {
	for expect, got := range map[string]string{"first": "all", "bounded": "over"} {
		jkBoth(t, func(r *jkRun) {
			r.beats(2 * time.Minute)
			r.planned("storm", 2*time.Minute, "abr-loop")
			r.beats(time.Minute)
			r.event(jkCheck("dvr-ladder", expect, got, 1))
			r.one("edit-outcome", "dvr-ladder", S2)
		})
	}
}

func TestJudgeWebhookExcusedInPause(t *testing.T) {
	missing := func(at time.Time) Event {
		return Event{Row: "webhook-http", Kind: "webhook", Expect: "delivered", Got: "missing", Value: float64(at.Unix())}
	}
	jkBoth(t, func(r *jkRun) {
		r.beats(5 * time.Minute)
		from, to := r.pause(10*time.Minute, false)
		r.beats(4 * time.Minute) // the 120 s deadline of each is over
		r.event(missing(from.Add(time.Minute)))
		r.event(missing(to))
		r.event(missing(to.Add(120 * time.Second)))
		r.none("webhook-missing")
		r.event(missing(to.Add(121 * time.Second)))
		require.Equal(r.t, to.Add(121*time.Second), r.one("webhook-missing", "webhook-http", S2).At)
		r.none("webhook-signature")
		r.event(Event{Row: "webhook-http", Kind: "webhook", Expect: "delivered", Got: "bad-signature"})
		r.one("webhook-signature", "webhook-http", S2)
		require.Equal(r.t, [][]string{{"0", "1", "3", "1"}}, r.table(checkTitleHooks, 1).Rows)
	})
	jkBothBefore(t, func(r *jkRun) { // by its own time it is a calibration finding
		r.beats(5 * time.Minute)
		own := r.now()
		r.beats(time.Minute)
		r.feed(mark("clock-start", r.now()))
		r.beats(2 * time.Minute)
		r.event(missing(own))
		require.True(r.t, r.one("webhook-missing", "webhook-http", S2).Calibration)
	})
}

// jkPlay feeds d of heartbeats beside the reports of play-s-fo, which reads
// at 100 kB/s since start, with a size of the recording. The edits change
// each heartbeat after that.
func (r *jkRun) jkPlay(d time.Duration, size func(at time.Time) float64, edits ...func(*Sample)) {
	key := SeriesKey("openstreamer_dvr_bytes", map[string]string{"stream": "s-fo"})
	for end := r.at.Add(d); r.at.Before(end); {
		at := r.at
		r.beats(time.Minute, append([]func(*Sample){func(s *Sample) { s.Metrics[key] = size(at) }}, edits...)...)
		r.feed(rec(Progress{At: at, Row: "play-s-fo", Connected: true, Units: uint64(at.Unix()), Bytes: uint64(at.Sub(start).Seconds()) * 100e3, WrapIn: -1}))
	}
}

func TestJudgeDVRSize(t *testing.T) {
	flat := func(mb float64) func(time.Time) float64 { return func(time.Time) float64 { return mb * 1e6 } }
	jkBoth(t, func(r *jkRun) {
		r.jkPlay(3*time.Hour+time.Minute, flat(720))
		r.none("dvr-size")
		r.jkPlay(59*time.Minute, flat(900))
		r.none("dvr-size")
		graded := r.at
		r.jkPlay(time.Minute, flat(900))
		f := r.one("dvr-size", "dvr", S2)
		require.InDelta(r.t, 1.25, f.Value, 1e-9)
		require.Equal(r.t, graded, f.At, "it starts when it is first graded")
		r.jkPlay(2*time.Hour, flat(1500))
		f = r.one("dvr-size", "dvr", S1)
		require.Equal(r.t, graded, f.At)
		require.Equal(r.t, 3, f.Count)
	})
	jkBoth(t, func(r *jkRun) { // two rotations, up to two chunks and one kept for its grace
		r.jkPlay(8*time.Hour, func(at time.Time) float64 {
			return 1e6 * (450 + 360*math.Mod(at.Sub(t0).Hours(), 1))
		})
		r.none("dvr-size")
	})
	jkBoth(t, func(r *jkRun) { // the player's counters start again with ossoak
		r.jkPlay(30*time.Minute, flat(720))
		r.feed(rec(Progress{At: r.now(), Row: "play-s-fo", Bytes: 0, WrapIn: -1}))
		r.jkPlay(20*time.Minute, flat(720))
		r.none("dvr-size")
	})
	for name, unread := range map[string]func(*Sample){
		"the metrics unread": func(s *Sample) { s.MetricsErr = "timeout" },
		"no series":          func(s *Sample) { delete(s.Metrics, checkDVRBytes) },
	} {
		t.Run(name, func(t *testing.T) {
			jkBoth(t, func(r *jkRun) { // an hour without a size grades none, not the last one again
				r.jkPlay(61*time.Minute, flat(900))
				require.Equal(r.t, 1, r.one("dvr-size", "dvr", S2).Count)
				r.jkPlay(time.Hour, flat(1500), unread)
				require.Equal(r.t, 1, r.one("dvr-size", "dvr", S2).Count)
				r.jkPlay(time.Hour, flat(900))
				require.Equal(r.t, 2, r.one("dvr-size", "dvr", S2).Count)
			})
		})
	}
	jkBoth(t, func(r *jkRun) { // back within the bound, then a second finding
		r.jkPlay(61*time.Minute, flat(900))
		first := r.one("dvr-size", "dvr", S2).At
		r.jkPlay(time.Hour, flat(720))
		r.jkPlay(time.Hour, flat(900))
		of := r.of("dvr-size")
		require.Len(r.t, of, 2)
		require.ElementsMatch(r.t, []time.Time{first, first.Add(2 * time.Hour)}, []time.Time{of[0].At, of[1].At})
	})
	jkBoth(t, func(r *jkRun) { // no rate, no measure
		r.beats(3*time.Hour, func(*Sample) { r.feed(rec(Progress{At: r.now(), Row: "play-s-fo", Bytes: 7, WrapIn: -1})) })
		r.none("dvr-size")
	})
	jkBothBefore(t, func(r *jkRun) { // what holds at the clock-start counts from the next hour
		r.jkPlay(2*time.Hour+time.Minute, flat(950))
		require.True(r.t, r.one("dvr-size", "dvr", S2).Calibration)
		r.feed(mark("clock-start", r.now()))
		r.jkPlay(61*time.Minute, flat(950))
		of := r.of("dvr-size")
		require.Len(r.t, of, 2)
		require.False(r.t, of[1].Calibration && of[0].Calibration)
	})
}

func TestJudgeDocsFirstRead(t *testing.T) {
	docs := func(ms float64) Event { return jkCheck("docs", "200", "200", ms) }
	jkBoth(t, func(r *jkRun) {
		r.beats(2 * time.Minute)
		r.event(docs(4000))
		r.none("docs-read")
		r.beats(time.Hour)
		r.event(docs(999))
		r.none("docs-read")
		r.event(docs(1500))
		r.one("docs-read", "docs", S2)
		for n, planned := range []bool{true, false} {
			r.beats(time.Hour)
			r.restart(planned)
			r.beats(10 * time.Minute)
			r.reload()
			r.event(docs(4000))
			require.Len(r.t, r.of("docs-read"), n+1)
			r.beats(time.Minute, func(s *Sample) { s.ProcErr, s.Server = "timeout", Proc{} }) // says nothing of the process
			r.beats(time.Hour)
			r.event(docs(1500))
			require.Len(r.t, r.of("docs-read"), n+2)
		}
	})
}

func TestJudgeDVRGap(t *testing.T) {
	const s = time.Second
	t.Run("a failover's hole", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			r.beats(5 * time.Minute)
			hole := r.now().Add(5 * s)
			r.planned("failover", 270*s, "s-fo", "s-vod")
			r.beats(39 * time.Minute)
			r.event(jkGap(hole, 12*s))
			r.beats(time.Hour)
			r.event(jkGap(hole, 12*s))
			r.beats(27 * time.Minute)
			r.pause(5*time.Minute, false)
			r.reload()
			r.beats(27 * time.Minute)
			if r.env != nil {
				r.env.windows = nil // however long ago the window was
			}
			r.event(jkGap(hole, 12*s))
			r.none("dvr-gap")
			require.Equal(r.t, [][]string{{"s-fo", hole.Format("2006-01-02 15:04:05"), "12", "0"}}, r.table(checkTitleGaps, 1).Rows)
		})
	})
	t.Run("a planned restart's hole", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			r.beats(5 * time.Minute)
			hole := r.now()
			r.restart(true)
			r.beats(30 * time.Minute)
			r.event(jkGap(hole, 80*s)) // 25 s past the window's close
			r.none("dvr-gap")
		})
	})
	t.Run("a pause's hole", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			r.beats(5 * time.Minute)
			from, to := r.pause(20*time.Minute, true)
			r.beats(40 * time.Minute)
			r.event(jkGap(from.Add(-4*s), to.Add(time.Minute).Sub(from)))
			r.none("dvr-gap")
		})
	})
	t.Run("outside every window", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			r.beats(5 * time.Minute)
			hole := r.now()
			r.beats(5 * time.Minute)
			for range 3 {
				r.event(jkGap(hole, 5*s))
				r.beats(time.Hour)
			}
			f := r.one("dvr-gap", "dvr", S2)
			require.Equal(r.t, 1, f.Count)
			require.Equal(r.t, hole, f.At)
			require.Equal(r.t, 5.0, f.Value)
			long := r.now().Add(-10 * time.Minute)
			r.event(jkGap(long, 70*s))
			require.Len(r.t, r.of("dvr-gap"), 2)
			require.Equal(r.t, S1, r.of("dvr-gap")[1].Severity)
		})
	})
	t.Run("the ladder's recording", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			r.beats(5 * time.Minute)
			hole := r.now().Add(5 * s)
			r.planned("failover", 270*s, "s-fo", "s-vod")
			r.beats(10 * time.Minute)
			r.event(jkGap(hole, 12*s))
			r.none("dvr-gap")
			r.event(jkLadderGap(hole, 12*s)) // the same start, and no window of its stream
			f := r.one("dvr-gap", "dvr-ladder", S2)
			require.Equal(r.t, hole, f.At)
			require.Equal(r.t, 12.0, f.Value)

			r.reload()
			r.beats(time.Hour)
			r.event(jkGap(hole, 12*s))
			r.event(jkLadderGap(hole, 12*s))
			require.Equal(r.t, 1, r.one("dvr-gap", "dvr-ladder", S2).Count)
			r.event(jkLadderGap(hole, 70*s)) // it was still open
			require.Equal(r.t, 70.0, r.one("dvr-gap", "dvr-ladder", S1).Value)

			at := hole.Format("2006-01-02 15:04:05")
			require.Equal(r.t, [][]string{{"s-fo", at, "12", "0"}, {"abr-loop", at, "70", "70"}}, r.table(checkTitleGaps, 1).Rows)
		})
		jkBoth(t, func(r *jkRun) { // storm touches every stream
			r.beats(5 * time.Minute)
			hole := r.now().Add(5 * s)
			r.planned("storm", 2*time.Minute, plan.Streams...)
			r.beats(10 * time.Minute)
			r.event(jkLadderGap(hole, 12*s))
			r.none("dvr-gap")
		})
	})
	t.Run("the part outside", func(t *testing.T) {
		const window = 270 * s
		for _, tc := range []struct {
			name     string
			from, to time.Duration // from the window's start
			sev      Severity
			value    float64
		}{
			{"ends 20 s after it", 5 * s, window + 20*s, SeverityNone, 0},
			{"ends 30 s after it", 5 * s, window + GapEdge, SeverityNone, 0},
			{"ends 40 s after it", 5 * s, window + 40*s, S2, 40},
			{"ends 70 s after it", 5 * s, window + 70*s, S1, 70},
			{"still open", 5 * s, window + 35*time.Minute, S1, 2100},
			{"holds the window", -10 * time.Minute, 40 * time.Minute, S1, 2730},
		} {
			t.Run(tc.name, func(t *testing.T) {
				jkBoth(t, func(r *jkRun) {
					r.beats(15 * time.Minute)
					opened := r.now()
					r.planned("failover", window, "s-fo", "s-vod")
					r.beats(42 * time.Minute)
					r.event(jkGap(opened.Add(tc.from), tc.to-tc.from))
					if tc.sev == SeverityNone {
						r.none("dvr-gap")
						return
					}
					f := r.one("dvr-gap", "dvr", tc.sev)
					require.Equal(r.t, tc.value, f.Value)
					require.Equal(r.t, opened.Add(tc.from), f.At)
					r.beats(time.Hour) // the same start, longer
					r.event(jkGap(opened.Add(tc.from), tc.to-tc.from+time.Hour))
					longer := r.one("dvr-gap", "dvr", S1)
					require.Equal(r.t, f.ID, longer.ID)
					require.Equal(r.t, tc.value+3600, longer.Value)
					require.Len(r.t, r.table(checkTitleGaps, 1).Rows, 1)
				})
			})
		}
	})
	t.Run("before the clock-start", func(t *testing.T) {
		jkBothBefore(t, func(r *jkRun) {
			r.beats(5 * time.Minute)
			hole := r.now()
			r.beats(5 * time.Minute)
			r.feed(mark("clock-start", r.now()))
			r.beats(30 * time.Minute)
			r.event(jkGap(hole, time.Minute))
			require.True(r.t, r.one("dvr-gap", "dvr", S1).Calibration)
		})
	})
	t.Run("across the clock-start", func(t *testing.T) {
		jkBothBefore(t, func(r *jkRun) {
			r.beats(5 * time.Minute)
			hole := r.now()
			r.beats(10 * time.Minute)
			started := r.now()
			r.feed(mark("clock-start", started))
			r.beats(40 * time.Minute)
			r.event(jkGap(hole, 50*time.Minute))
			of := r.of("dvr-gap")
			require.Len(r.t, of, 2)
			i := slices.IndexFunc(of, func(f Finding) bool { return !f.Calibration })
			require.Equal(r.t, started, of[i].At)
			require.Equal(r.t, S1, of[i].Severity)
			require.Equal(r.t, 2400.0, of[i].Value)
			require.True(r.t, of[1-i].Calibration)
			require.Equal(r.t, hole, of[1-i].At)
			if r.judge != nil {
				require.Contains(r.t, r.judge.Clock().StoppedBy, of[i].ID)
			}
		})
	})
}

// jkMeasures feeds measures of one row ten minutes apart, each with a
// checkpoint after it when reload is set.
func (r *jkRun) jkMeasures(row string, reload bool, values ...float64) {
	for _, v := range values {
		r.beats(10 * time.Minute)
		r.event(jkAV(row, "paired", v))
		if reload {
			r.reload()
		}
	}
}

func TestJudgeAVOffset(t *testing.T) {
	offsets := []string{"av-offset", "av-offset-relay", "av-offset-push"}
	for _, tc := range []struct {
		row   string
		value float64
		bound string // "": none
		sev   Severity
	}{
		{"out-hls-ts", 44, "", 0},
		{"out-hls-ts", 45, "av-offset", S2},
		{"out-hls-ts", -45, "av-offset", S2},
		{"out-hls-ts", 125, "av-offset", S1},
		{"out-hls-ts", -130, "av-offset", S1},
		{"play-s-srtl", 60, "av-offset", S2},
		{"out-srt-pass", 4000, "", 0}, // no row of ProbeRows
		{"play-s-rtsp", 282, "", 0},
		{"play-s-rtsp", 439, "", 0},
		{"play-s-rtsp", 440, "av-offset-relay", S2},
		{"play-s-hls", 100, "", 0},
		{"play-s-fo", -440, "av-offset-relay", S2},
		{"out-push", 564, "", 0},
		{"out-push", 800, "av-offset-push", S2},
	} {
		t.Run(fmt.Sprintf("%s at %g", tc.row, tc.value), func(t *testing.T) {
			jkBoth(t, func(r *jkRun) {
				r.jkMeasures(tc.row, false, tc.value)
				for _, bound := range offsets {
					if bound != tc.bound {
						r.none(bound)
					}
				}
				if tc.bound != "" {
					f := r.one(tc.bound, tc.row, tc.sev)
					require.Equal(r.t, math.Abs(tc.value), f.Value)
					require.Equal(r.t, r.now(), f.At)
				}
				r.none("av-marks", "av-creep")
			})
		})
	}
	for name, open := range jkSpans {
		t.Run("in "+name, func(t *testing.T) {
			jkBoth(t, func(r *jkRun) {
				r.beats(5 * time.Minute)
				open(r, "s-rtmp")
				r.event(jkAV("out-hls-ts", "paired", 300))
				r.none(offsets...)
			})
		})
	}
}

// jkSpans open each kind of window that excuses a span, on a stream.
var jkSpans = map[string]func(r *jkRun, stream string){
	"a planned window":  func(r *jkRun, stream string) { r.planned("edit-live", 5*time.Minute, stream) },
	"a recovery window": func(r *jkRun, _ string) { r.pause(10*time.Minute, true) },
}

// TestJudgeAVPause: a probe that a pause cut is excused by the pause itself.
func TestJudgeAVPause(t *testing.T) {
	jkBoth(t, func(r *jkRun) {
		r.beats(5 * time.Minute)
		began := r.now()
		r.pause(10*time.Minute, false)
		r.beats(10 * time.Minute)
		ev := jkAV("out-hls-ts", "paired", 300)
		ev.At, ev.Window = began, 11*time.Minute
		r.event(ev)
		r.none("av-offset")
	})
}

func TestJudgeAVMarks(t *testing.T) {
	jkBoth(t, func(r *jkRun) {
		r.beats(5 * time.Minute)
		r.event(jkAV("out-srt", "unpaired", 2))
		require.Equal(r.t, 1.0, r.one("av-marks", "out-srt", S2).Value)
		r.event(jkAV("out-rtsp", "error", 0))
		r.event(jkAV("out-rtmp", "no-sound", 0))
		require.Len(r.t, r.of("av-marks"), 3)
	})
	for name, open := range jkSpans {
		t.Run("in "+name, func(t *testing.T) {
			jkBoth(t, func(r *jkRun) {
				r.beats(5 * time.Minute)
				open(r, "s-rtmp")
				for _, got := range []string{"unpaired", "error", "no-sound"} {
					r.event(jkAV("out-srt", got, 2))
				}
				r.none("av-marks")
			})
		})
	}
	t.Run("the layout of s-httpts", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			layout := func(expect, got string) Event {
				return Event{Row: "edit-rebuild", Kind: "op", Expect: expect, Got: got}
			}
			r.beats(5 * time.Minute)
			r.event(jkAV("play-s-httpts", "no-sound", 0))
			r.event(layout("both/300", ""))
			r.event(layout("", "video/300"))
			r.reload()
			r.event(jkAV("play-s-httpts", "no-sound", 0))
			r.none("av-marks")
			r.event(layout("video/300", ""))
			r.event(layout("", "both/320"))
			r.event(jkAV("play-s-httpts", "no-sound", 0))
			r.one("av-marks", "play-s-httpts", S2)
			r.beats(time.Minute)
			r.event(layout("video/300", "skipped")) // which leaves the layout
			r.event(jkAV("play-s-httpts", "no-sound", 0))
			require.Equal(r.t, 2, r.one("av-marks", "play-s-httpts", S2).Count)
		})
	})
}

func TestJudgeAVCreep(t *testing.T) {
	t.Parallel()
	for _, reload := range []bool{false, true} {
		both := func(name string, test func(r *jkRun)) {
			t.Run(fmt.Sprintf("%s, reload %t", name, reload), func(t *testing.T) { jkBoth(t, test) })
		}
		both("direct", func(r *jkRun) {
			r.jkMeasures("out-dash", reload, 2, 4, 3, 10, 25, 12)
			r.none("av-creep")
			r.jkMeasures("out-dash", reload, 24)
			first := r.now()
			r.jkMeasures("out-dash", reload, 23)
			f := r.one("av-creep", "out-dash", S2)
			require.Equal(r.t, first, f.At)
			require.Equal(r.t, 20.0, f.Value)
			r.jkMeasures("out-dash", reload, 26) // the same episode
			f = r.one("av-creep", "out-dash", S2)
			require.Equal(r.t, first, f.At)
			require.Equal(r.t, 20.0, f.Value, "the nearer of the two, whichever came first")
		})
		both("two sides", func(r *jkRun) {
			r.jkMeasures("out-dash", reload, 2, 4, 3, 24, -23)
			r.none("av-creep")
		})
		both("an excused one between", func(r *jkRun) {
			r.jkMeasures("out-dash", reload, 2, 4, 3, 24)
			r.beats(5 * time.Minute)
			r.planned("edit-live", 5*time.Minute, "s-rtmp")
			r.event(jkAV("out-dash", "paired", 90))
			r.jkMeasures("out-dash", reload, 23)
			r.one("av-creep", "out-dash", S2)
		})
		both("two measures", func(r *jkRun) {
			r.jkMeasures("out-dash", reload, 0, 40)
			r.none("av-creep")
			r.jkMeasures("out-dash", reload, 40, 40, 40) // the median of three
			r.none("av-creep")
		})
		both("push", func(r *jkRun) {
			r.jkMeasures("out-push", reload, 150, 260, 255, 270)
			r.none("av-creep")
		})
		both("relay", func(r *jkRun) {
			r.jkMeasures("play-s-rtsp", reload, 160, 162, 181)
			r.none("av-creep")
			first := r.now()
			r.jkMeasures("play-s-rtsp", reload, 182)
			require.Equal(r.t, first, r.one("av-creep", "play-s-rtsp", S2).At)
		})

		source := func(got string, streams ...string) func(r *jkRun) {
			return func(r *jkRun) {
				r.event(Event{Row: "in-rtsp", Kind: "source-start", Streams: streams, Got: got, Value: float64(r.now().Unix())})
			}
		}
		for _, tc := range []struct {
			name, row string
			base      float64
			between   func(r *jkRun)
			then      []float64
			files     bool
		}{
			{"a storm", "play-s-rtsp", 160, func(r *jkRun) { r.planned("storm", 2*time.Minute, plan.Streams...) }, []float64{181, 182}, true},
			{"a planned window", "play-s-rtsp", 160, func(r *jkRun) { r.planned("failover", 2*time.Minute, "s-rtsp") }, []float64{240, 241, 242}, false},
			{"a pause", "play-s-rtsp", 160, func(r *jkRun) { r.pause(10*time.Minute, false) }, []float64{240, 241, 242}, false},
			{"a new server", "play-s-rtsp", 160, func(r *jkRun) { r.restart(false) }, []float64{240, 241, 242}, false},
			{"its source started", "play-s-rtsp", 160, source("started", "s-hls", "s-rtsp"), []float64{240, 241, 242}, false},
			{"its stream down", "play-s-rtsp", 160, func(r *jkRun) { r.beats(time.Minute, jkDown("s-rtsp")) }, []float64{240, 241, 242}, false},
			{"another stream down", "play-s-rtsp", 160, func(r *jkRun) { r.beats(time.Minute, jkDown("s-hls")) }, []float64{181, 182}, true},
			{"its state unread", "play-s-rtsp", 160, func(r *jkRun) {
				r.beats(time.Minute, jkDown("s-rtsp"), func(s *Sample) { s.APIErr = "timeout" })
			}, []float64{181, 182}, true},
			{"its source adopted", "play-s-rtsp", 160, source("adopted", "s-hls", "s-rtsp"), []float64{181, 182}, true},
			{"another source", "play-s-rtsp", 160, source("started", "s-fo"), []float64{181, 182}, true},
			{"the source of s-hls", "play-s-hls", 85, source("started", "s-hls", "s-rtsp"), []float64{110, 111, 112}, false},
			{"its backup's window", "play-s-fo", 160, func(r *jkRun) { r.planned("edit-live", 2*time.Minute, "s-vod") }, []float64{181, 182}, true},
			{"a direct row's source", "out-dash", 160, source("started", "s-rtmp"), []float64{160, 160, 181, 182}, true},
		} {
			both(tc.name, func(r *jkRun) {
				r.jkMeasures(tc.row, reload, tc.base)
				r.beats(5 * time.Minute)
				tc.between(r)
				r.jkMeasures(tc.row, reload, tc.then...)
				if tc.files {
					r.one("av-creep", tc.row, S2)
				} else {
					r.none("av-creep")
				}
			})
		}
	}
	t.Run("a probe that the move cut is no base", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			r.jkMeasures("play-s-rtsp", false, 160)
			r.beats(5 * time.Minute)
			cut := jkAV("play-s-rtsp", "paired", 160)
			cut.At = r.now()
			r.event(Event{At: r.now().Add(10 * time.Second), Row: "in-rtsp", Kind: "source-start", Streams: []string{"s-rtsp"}, Got: "started"})
			r.event(cut)
			r.jkMeasures("play-s-rtsp", false, 240, 241, 242)
			r.none("av-creep")
		})
	})
	t.Run("a probe that the clock-start cut is no base", func(t *testing.T) {
		jkBothBefore(t, func(r *jkRun) {
			r.beats(5 * time.Minute)
			cut := jkAV("out-dash", "paired", 40)
			cut.At = r.now()
			r.feed(mark("clock-start", r.now().Add(10*time.Second)))
			r.event(cut)
			r.jkMeasures("out-dash", false, 2, 4, 3, 24, 23)
			require.Equal(r.t, 20.0, r.one("av-creep", "out-dash", S2).Value, "from 3, and not from 4")
		})
	})
	t.Run("the clock-start", func(t *testing.T) {
		jkBothBefore(t, func(r *jkRun) {
			r.jkMeasures("out-dash", false, 90, 90, 90) // of the calibration, which makes no base
			r.jkMeasures("play-s-rtsp", false, 160, 181)
			r.beats(time.Minute)
			r.feed(mark("clock-start", r.now()))
			r.jkMeasures("out-dash", false, 2, 4, 3)
			r.jkMeasures("play-s-rtsp", false, 182)
			r.none("av-creep")
			r.jkMeasures("play-s-rtsp", false, 183)
			require.False(r.t, r.one("av-creep", "play-s-rtsp", S2).Calibration)
		})
	})
}

// jkRowsOf are the rows of findings.
func jkRowsOf(findings []Finding) []string {
	rows := make([]string, 0, len(findings))
	for _, f := range findings {
		rows = append(rows, f.Row)
	}
	return rows
}

// jkDown is a heartbeat whose status has a stream without input.
func jkDown(stream string) func(*Sample) {
	return func(s *Sample) {
		i := slices.IndexFunc(s.Streams, func(st StreamState) bool { return st.Name == stream })
		s.Streams[i].State = "no_input"
	}
}

func TestJudgeAVSilent(t *testing.T) {
	t.Parallel()
	// others keeps every other row paired, every 12 h.
	others := func(r *jkRun, but string, d time.Duration) {
		for end := r.at.Add(d); r.at.Before(end); {
			for _, row := range ProbeRows(plan) {
				if row != but {
					r.event(jkAV(row, "paired", 0))
				}
			}
			r.beats(min(12*time.Hour, end.Sub(r.at)))
		}
	}
	jkBoth(t, func(r *jkRun) {
		r.beats(time.Minute)
		r.event(jkAV("out-srt", "paired", 0))
		others(r, "out-srt", 12*time.Hour)
		r.pause(30*time.Hour, false)
		others(r, "out-srt", 11*time.Hour+50*time.Minute)
		r.none("av-silent")
		r.reload()
		others(r, "out-srt", 20*time.Minute)
		f := r.one("av-silent", "out-srt", S2)
		require.InDelta(r.t, 24.1, f.Value, 0.1)
		require.WithinDuration(r.t, r.at, f.At, 12*time.Minute)

		r.planned("edit-live", time.Minute, "s-rtmp") // excused, and it ends the silence
		r.event(jkAV("out-srt", "paired", 300))
		r.none("av-offset")
		others(r, "", 23*time.Hour+50*time.Minute)
		require.Equal(r.t, f.Value, r.one("av-silent", "out-srt", S2).Value)
		others(r, "out-srt", 25*time.Hour) // another silence
		of := r.of("av-silent")
		require.Len(r.t, of, 2)
		require.Equal(r.t, f.Value, of[0].Value)
		require.Greater(r.t, of[1].At, f.At.Add(35*time.Hour))
	})
	t.Run("never measured", func(t *testing.T) {
		jkBoth(t, func(r *jkRun) {
			r.event(jkAV("out-rtsp", "unpaired", 1)) // no measure
			r.beats(24 * time.Hour)
			r.none("av-silent")
			r.beats(2 * time.Minute)
			require.ElementsMatch(r.t, ProbeRows(plan), jkRowsOf(r.of("av-silent")))
		})
	})
	t.Run("measured before the clock-start only", func(t *testing.T) {
		jkBothBefore(t, func(r *jkRun) {
			r.beats(2 * time.Hour)
			r.event(jkAV("out-srt", "paired", 0))
			r.beats(time.Minute)
			r.feed(mark("clock-start", r.now()))
			r.beats(24*time.Hour + 2*time.Minute)
			require.ElementsMatch(r.t, ProbeRows(plan), jkRowsOf(r.of("av-silent")))
		})
	})
	t.Run("no clock-start", func(t *testing.T) {
		jkBothBefore(t, func(r *jkRun) {
			r.beats(25 * time.Hour)
			r.none("av-silent")
			r.feed(mark("clock-start", r.now()))
			r.beats(23 * time.Hour)
			r.none("av-silent")
		})
	})
	t.Run("without abr-nv", func(t *testing.T) {
		p := plan
		p.Streams = slices.DeleteFunc(slices.Clone(plan.Streams), func(s string) bool { return s == "abr-nv" })
		e, m := newFakeEnv(), newCheckSound(p)
		e.p, e.c.Counted = p, 30*time.Hour
		e.feed(m, rec(heartbeat(t0)))
		rows := jkRowsOf(e.findings())
		require.ElementsMatch(t, ProbeRows(p), rows)
		require.NotContains(t, rows, "out-abr-nv")
	})
}

// TestJudgeCheckTables: the lane's tables by their titles, each with the
// values that a short ledger gives.
func TestJudgeCheckTables(t *testing.T) {
	jkBoth(t, func(r *jkRun) {
		r.beats(5 * time.Minute)
		for _, lines := range []float64{0, 2, 5} {
			r.event(jkProbe("out-rtsp", "ok", lines))
		}
		r.event(jkProbe("out-rtsp", "exit", 1))
		r.event(jkAV("out-rtsp", "unpaired", 1))
		r.event(jkAV("out-rtsp", "no-sound", 0))
		r.event(jkAV("out-rtsp", "error", 0))
		r.event(Event{Row: "webhook-http", Kind: "webhook", Expect: "delivered", Got: "delivered", Value: 6})
		r.event(Event{Row: "webhook-http", Kind: "webhook", Expect: "delivered", Got: "delivered", Value: 5})
		for _, got := range []string{"played", "played", "failed", "unrecorded"} {
			expect, holes := "played", 0.0
			if got == "unrecorded" {
				expect = got
			}
			if got == "failed" {
				holes = 1
			}
			r.event(Event{Row: "dvr", Kind: "check", Expect: expect, Got: got, Value: holes, Window: time.Second})
		}
		r.event(Event{Row: "dvr-ladder", Kind: "check", Expect: "played", Got: "played", Value: 2, Window: time.Second})
		hole := r.now().Add(-10 * time.Minute)
		r.event(jkGap(hole, 5*time.Second))

		r.jkMeasures("out-rtsp", false, 2, 4, 3, 9, 11)
		r.jkMeasures("play-s-rtsp", false, 160)
		r.event(Event{Row: "in-rtsp", Kind: "source-start", Streams: []string{"s-rtsp"}, Got: "started"})
		r.jkMeasures("play-s-rtsp", false, 200)
		r.pause(10*time.Minute, false)
		r.jkMeasures("play-s-rtsp", false, 210, 211.04)
		r.jkMeasures("out-push", false, 564)
		r.beats(5 * time.Minute)
		r.planned("edit-live", time.Minute, "s-rtmp")
		r.event(jkProbe("out-rtsp", "ok", 7))
		r.event(jkAV("out-rtsp", "paired", 90))
		r.beats(time.Minute)
		r.reload()

		require.Equal(r.t, []string{"out-rtsp", "4", "1", "1", "8", "5"}, r.row(checkTitleProbes, 1, "out-rtsp"))
		require.Equal(r.t, []string{"out-srt", "0", "0", "0", "0", "0"}, r.row(checkTitleProbes, 1, "out-srt"))
		require.Len(r.t, r.table(checkTitleProbes, 1).Rows, len(ProbeRows(plan)))

		sound := func(row string) string { return strings.Join(r.row(checkTitleSound, 1, row), " ") }
		require.Equal(r.t, "Picture and sound", checkTitleSound)
		require.Equal(r.t, "out-rtsp av-offset 5 1 1 1 1 4 2 11 3 1 -", sound("out-rtsp"))
		require.Equal(r.t, "play-s-rtsp av-offset-relay 4 0 0 0 0 205 160 211 210 -5 2 (pause 1, source 1)", sound("play-s-rtsp"))
		require.Equal(r.t, "out-push av-offset-push 1 0 0 0 0 564 564 564 - - -", sound("out-push"))
		require.Equal(r.t, "out-srt av-offset 0 0 0 0 0 - - - - - -", sound("out-srt"))
		require.Equal(r.t, "play-s-hls av-offset-relay 0 0 0 0 0 - - - - - 0", sound("play-s-hls"))
		require.Len(r.t, r.table(checkTitleSound, 1).Rows, len(ProbeRows(plan)))

		require.Equal(r.t, [][]string{
			{"s-fo", "played", "2", "0", "0"},
			{"s-fo", "failed", "1", "1", "0"},
			{"s-fo", "unrecorded", "1", "0", "0"},
			{"abr-loop", "played", "1", "1", "0"},
			{"abr-loop", "failed", "0", "0", "0"},
			{"abr-loop", "unrecorded", "0", "0", "0"},
		}, r.table(checkTitlePlaybacks, 1).Rows)
		require.Equal(r.t, [][]string{{"s-fo", hole.Format("2006-01-02 15:04:05"), "5", "5"}}, r.table(checkTitleGaps, 1).Rows)
		require.Equal(r.t, [][]string{{"11", "0", "0", "0"}}, r.table(checkTitleHooks, 1).Rows)

		// A day without them, and the tables stand.
		require.Equal(r.t, []string{"out-rtsp", "0", "0", "0", "0", "0"}, r.row(checkTitleProbes, 0, "out-rtsp"))
		require.Empty(r.t, r.table(checkTitleGaps, 0).Rows)
		require.Equal(r.t, [][]string{{"0", "0", "0", "0"}}, r.table(checkTitleHooks, 0).Rows)
	})
}

// TestJudgeCheckTablesOfPlan: the playbacks of a recording that the plan does
// not have are not in the report.
func TestJudgeCheckTablesOfPlan(t *testing.T) {
	p := plan
	p.Streams = []string{"abr-loop", "s-vod"}
	rows := newCheckRecording(p).tables(1)[0].Rows
	require.Len(t, rows, 3)
	for _, row := range rows {
		require.Equal(t, "abr-loop", row[0])
	}
}

// TestJudgeCheckDays: the records of a last day that is too short to be one
// are in the day before.
func TestJudgeCheckDays(t *testing.T) {
	jkBoth(t, func(r *jkRun) {
		r.beats(time.Minute)
		r.event(jkProbe("out-srt", "ok", 0))
		r.beats(24*time.Hour + time.Minute)
		r.event(jkProbe("out-srt", "ok", 0))
		require.Equal(r.t, "2", r.row(checkTitleProbes, 1, "out-srt")[1])
		r.beats(2 * time.Hour)
		require.Equal(r.t, "1", r.row(checkTitleProbes, 1, "out-srt")[1])
		require.Equal(r.t, "1", r.row(checkTitleProbes, 2, "out-srt")[1])
	})
}

func TestCheckNumbers(t *testing.T) {
	require.Equal(t, "0", checkNumber(-0.04))
	require.Equal(t, "22.5", checkNumber(22.46))
	require.Equal(t, "720", checkNumber(720))
	require.Equal(t, 2.5, checkMedian([]float64{9, 1, 3, 2}))
	require.Equal(t, 3.0, checkMedian([]float64{9, 1, 3}))
	at := checkUnix(1797306060.25)
	require.Equal(t, int64(1797306060), at.Unix())
	require.Equal(t, 250*time.Millisecond, time.Duration(at.Nanosecond()))
	for _, got := range []string{"200", "206", "299"} {
		require.True(t, checkServed(got), got)
	}
	for _, got := range []string{"", "ok", "301", "403", "2", "2000", strconv.Itoa(199)} {
		require.False(t, checkServed(got), got)
	}
}
