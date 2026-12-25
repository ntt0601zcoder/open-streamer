package soak_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// boundCases11k are the cases of the bounds that Task 11k files.
func boundCases11k() []boundCase {
	check := func(row, expect, got string, value float64) soak.Event {
		return soak.Event{Row: row, Kind: "check", Expect: expect, Got: got, Value: value}
	}
	webhook := func(got string) soak.Event {
		return soak.Event{Row: "webhook-http", Kind: "webhook", Expect: "delivered", Got: got, Value: float64(t0.Unix() + 5)}
	}
	playback := func(got string) soak.Event {
		return soak.Event{Row: "dvr", Kind: "check", Expect: "played", Got: got, Window: 5 * time.Second}
	}
	gap := func(row, target string, d time.Duration) soak.Event {
		return soak.Event{Row: row, Target: target, Kind: "check", Expect: "gap", Got: "gap", Value: float64(t0.Unix() + 5), Window: d}
	}
	reaped := func(after float64) soak.Event {
		return soak.Event{Row: "runtime-churn", Kind: "op", Expect: "reaped", Got: "reaped", Value: after}
	}
	return []boundCase{
		jkCase("decode-errors", "", jkProbed("probe", "out-srt", "ok", 1), jkProbed("probe", "out-srt", "ok", 0)),
		jkCase("dvr-gap", "dvr", gap("dvr", "", time.Second), gap("dvr", "", 999*time.Millisecond)),
		jkCase("dvr-gap", "dvr-ladder", gap("dvr-ladder", "abr-loop", time.Second), gap("dvr-ladder", "abr-loop", 999*time.Millisecond)),
		jkCase("auth-open", "auth", check("auth", "401", "200", 0), check("auth", "401", "401", 0)),
		jkCase("auth-open", "sign-ins", check("sign-ins", "expired", "admitted", 0), check("sign-ins", "expired", "expired", 0)),
		jkCase("token-bypass", "play-token", check("play-token", "403", "200", 0), check("play-token", "403", "403", 0)),
		jkCase("token-bypass", "policy", check("policy", "403", "200", 0), check("policy", "403", "403", 0)),
		jkCase("webhook-missing", "", webhook("missing"), webhook("delivered")),
		jkCase("webhook-signature", "", webhook("bad-signature"), webhook("delivered")),
		jkCase("edit-outcome", "check", check("watermark", "ok", "error", 0), check("watermark", "ok", "ok", 0)),
		jkCase("edit-outcome", "edit",
			soak.Event{Row: "edit-live", Kind: "edit", Expect: "live", Got: "rebuild"},
			soak.Event{Row: "edit-live", Kind: "edit", Expect: "live", Got: "live"}),
		jkCase("edit-outcome", "probe", jkProbed("probe", "out-srt", "exit", 0), jkProbed("probe", "out-srt", "ok", 0)),
		jkCase("edit-outcome", "playback", playback("failed"), playback("played")),
		jkCase("runtime-reap", "", reaped(60), reaped(59)),
		jkCase("thumbnail-age", "", check("thumbnail", "200", "200", 60), check("thumbnail", "200", "200", 59)),
		jkCase("docs-read", "", check("docs", "200", "200", 1000), check("docs", "200", "200", 999), check("docs", "200", "200", 0)),
		jkCase("av-offset", "", jkProbed("av", "out-srt", "paired", 45), jkProbed("av", "out-srt", "paired", 44.9)),
		jkCase("av-offset-relay", "", jkProbed("av", "play-s-hls", "paired", 440), jkProbed("av", "play-s-hls", "paired", 439)),
		jkCase("av-offset-push", "", jkProbed("av", "out-push", "paired", -800), jkProbed("av", "out-push", "paired", -799)),
		jkCase("av-creep", "", jkProbed("av", "out-srt", "paired", 20), jkProbed("av", "out-srt", "paired", 19.9),
			jkProbed("av", "out-srt", "paired", 0), jkProbed("av", "out-srt", "paired", 0), jkProbed("av", "out-srt", "paired", 0),
			jkProbed("av", "out-srt", "paired", 21)),
		jkCase("av-marks", "", jkProbed("av", "out-srt", "unpaired", 2), jkProbed("av", "out-srt", "paired", 0)),
		{Bound: "av-silent", Run: func(_ *testing.T, under bool) []soak.Finding {
			j, beats := soak.NewJudge(plan), 24*60
			if under {
				beats--
			}
			feedStart(j, t0)
			for i := range beats + 1 { // a minute apart, the most that is no pause
				feedRecords(j, rec(heartbeat(t0.Add(time.Duration(i)*time.Minute))))
			}
			return j.Findings()
		}},
		{Bound: "dvr-size", Run: func(_ *testing.T, under bool) []soak.Finding {
			size := 900e6 // of the 720 MB that two hours at 100 kB/s make
			if under {
				size = 899e6
			}
			players := soak.Players(plan)
			fo := players[slices.IndexFunc(players, func(p soak.PlayerSpec) bool { return p.Row == "play-s-fo" })]
			key := soak.SeriesKey("openstreamer_dvr_bytes", map[string]string{"stream": "s-fo"})
			j := soak.NewJudge(plan)
			feedStart(j, t0)
			for i := range 61 {
				beat := heartbeat(t0.Add(time.Duration(i) * time.Minute))
				beat.Metrics[key] = size
				feedRecords(j, rec(beat), rec(progressAt(fo, beat.At)))
			}
			return j.Findings()
		}},
	}
}

// jkCase is the case of a bound that one event files: reached does, and under
// is the same one step below the bound. The events before come first.
func jkCase(bound, name string, reached, under soak.Event, before ...soak.Event) boundCase {
	return boundCase{Bound: bound, Case: name, Run: func(_ *testing.T, isUnder bool) []soak.Finding {
		last := reached
		if isUnder {
			last = under
		}
		j := soak.NewJudge(plan)
		feedHeartbeats(j, t0, time.Minute, nil)
		for _, ev := range append(slices.Clone(before), last) {
			feedHeartbeats(j, nextOf(j), soak.SampleEvery, nil) // else a chain of events runs ahead of the heartbeats, as in a pause
			ev.At = nextOf(j)
			feedRecords(j, rec(ev))
		}
		return j.Findings()
	}}
}

// jkProbed is a decode probe of a player row, or with kind "av" its measure
// of sound against picture.
func jkProbed(kind soak.EventKind, row, got string, value float64) soak.Event {
	players := soak.Players(plan)
	i := slices.IndexFunc(players, func(p soak.PlayerSpec) bool { return p.Row == row })
	expect := "ok"
	if kind == "av" {
		expect = "paired"
	}
	return soak.Event{
		Row: "decode-probe", Kind: kind, Target: row, Streams: []string{players[i].Stream}, Window: 30 * time.Second,
		Expect: expect, Got: got, Value: value,
	}
}

// TestJudgeChecksCleanDay: a clean run of more than a day, with every record
// that the lane reads, files none of its bounds.
func TestJudgeChecksCleanDay(t *testing.T) {
	t.Parallel()
	j := soak.NewJudge(plan)
	feedSyntheticDay(t, j, 26*time.Hour)
	for _, f := range j.Findings() {
		require.NotContains(t, soak.ForTestJkBounds, f.Bound, f.ID)
	}
}
