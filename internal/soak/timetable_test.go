package soak_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestTimetableCoversRows(t *testing.T) {
	const m, s = time.Minute, time.Second
	checks := []time.Duration{54*m + 40*s}
	startsAt := map[string][]time.Duration{ // the Timetable table's "Starts at"
		"runtime-churn": {30 * s}, "config-put": {m + 30*s}, "reload": {2*m + 30*s}, "edit-rebuild": {6*m + 30*s},
		"edit-timeout": {7*m + 30*s}, "asset-refresh": {time.Hour + 7*m + 30*s}, "session-kick": {9*m + 30*s},
		"edit-outputs": {13*m + 30*s}, "failover": {15*m + 30*s}, "edit-live": {27*m + 30*s},
		"stream-churn": {37*m + 30*s}, "storm": {3*time.Hour + 46*m + 30*s}, "flap": {4*time.Hour + 46*m + 30*s},
		"template-rebuild": {57*m + 30*s}, "churn-players": {25 * s}, "conform-long": {15*m + 25*s, 17*m + 25*s},
		"decode-probe": {4*m + 25*s}, "snapshot": {3*m + 30*s},
		"thumbnail": checks, "watermark": checks, "dvr": checks, "auth": checks, "policy": checks, "docs": checks,
		"console-read": checks, "secret-scan": checks,
		// The cases added on 2026-12-23: two operations of every hour or half
		// hour, three hourly checks, and the operations of once a day.
		"sign-in": {26*m + 30*s}, "edit-meta": {28*m + 30*s}, "restart-stream": {58*m + 30*s},
		"sign-ins": checks, "settings": checks, "dvr-ladder": checks,
		"listener-move": {5*time.Hour + 46*m + 30*s}, "sign-in-revoke": {6*time.Hour + 46*m + 30*s},
		"player-limit": {7*time.Hour + 46*m + 30*s}, "log-level": {8*time.Hour + 46*m + 30*s},
		"cli-token": {10*time.Hour + 46*m + 30*s},
	}
	got := map[string][]time.Duration{}
	for _, c := range soak.Timetable() {
		row := mustRow(c.Row)
		require.Equal(t, row.Every, c.Every, c.Row)
		require.Less(t, c.Offset, c.Every, c.Row)
		require.Zero(t, 24*time.Hour%c.Every, c.Row)
		require.Positive(t, c.Length, c.Row)
		got[c.Row] = append(got[c.Row], c.Offset)
		second := c.Offset % m
		require.GreaterOrEqual(t, second, 25*s, c.Row)
		if row.Kind == soak.RowSchedule && !slices.Contains([]string{"churn-players", "conform-long", "decode-probe", "docs", "console-read"}, c.Row) {
			require.Equal(t, 30*s, second, "%s is an operation of the scheduler", c.Row)
		}
	}
	require.Equal(t, startsAt, got)
	for _, r := range soak.Rows() {
		if r.Kind == soak.RowSchedule && !slices.Contains([]string{"conform-wrap", "console-tab", "planned-restart", "srt-rekey"}, r.ID) {
			require.Contains(t, got, r.ID)
		}
	}
}

// unit is one unit of op-leak: an operation, or two in a row of a toggle.
type unit struct {
	row        string
	start, end time.Time // the first start, and the last start plus Length
}

// TestTimetableQuietBeats holds the table to what op-leak needs: the two
// beats of every unit see nothing of another row.
func TestTimetableQuietBeats(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	midnight := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	// The span around the day, for the units that cross its ends.
	from, to := midnight.Add(-day), midnight.Add(2*day)
	type busy struct {
		row      string
		from, to time.Time
	}
	var all []busy
	var runs [][2]time.Time // the publishers' runs, in which the runtime stream has its publisher
	var units []unit
	idempotent := []string{"config-put", "reload", "session-kick", "stream-churn", "runtime-churn", "sign-in", "restart-stream"}
	toggles := []string{"edit-outputs", "edit-live", "template-rebuild", "edit-meta"}
	for _, c := range soak.Timetable() {
		at := starts(c, from, to)
		for i, s := range at {
			if c.Busy > 0 {
				all = append(all, busy{c.Row, s, s.Add(c.Busy)})
			}
			if c.Row == "runtime-churn" {
				runs = append(runs, [2]time.Time{s.Add(10 * time.Second), s.Add(soak.PublisherRun)})
			}
			if s.Before(midnight) || !s.Before(midnight.Add(day)) {
				continue
			}
			if slices.Contains(idempotent, c.Row) {
				units = append(units, unit{c.Row, s, s.Add(c.Length)})
			}
			if slices.Contains(toggles, c.Row) { // from every operation, so in both pairings
				units = append(units, unit{c.Row, s, at[i+1].Add(c.Length)})
			}
		}
	}
	require.Len(t, units, 144+144+96+24+96+48+24+24+48+24+24)

	nearest := day
	for _, u := range units {
		before := u.start.Truncate(time.Minute).Add(20 * time.Second)
		if !before.Before(u.start) {
			before = before.Add(-time.Minute)
		}
		after := u.end.Add(time.Minute).Truncate(time.Minute).Add(20 * time.Second)
		if after.Before(u.end.Add(time.Minute)) {
			after = after.Add(time.Minute)
		}
		require.True(t, soak.QuietBeat(before) && soak.QuietBeat(after))
		oneRun := slices.ContainsFunc(runs, func(r [2]time.Time) bool {
			return !before.Before(r[0]) && before.Before(r[1]) && !after.Before(r[0]) && after.Before(r[1])
		})
		for _, b := range all {
			own := b.row == u.row && !b.from.Before(u.start) && b.from.Before(u.end)
			if own || b.row == "runtime-churn" && oneRun {
				continue
			}
			for _, beat := range []time.Time{before, after} {
				if !beat.Before(b.from) && beat.Before(b.to) {
					t.Errorf("%s from %s: its beat %s is in %s from %s",
						u.row, u.start.Format(time.TimeOnly), beat.Format(time.TimeOnly), b.row, b.from.Format(time.TimeOnly))
				}
				nearest = min(nearest, max(b.from.Sub(beat), beat.Sub(b.to))) // negative inside
			}
		}
	}
	require.GreaterOrEqual(t, nearest, 4*time.Second)
}

func TestQuietBeat(t *testing.T) {
	at := func(s int, ms int) time.Time { return time.Date(2026, 12, 15, 12, 34, s, ms*1e6, time.UTC) }
	require.True(t, soak.QuietBeat(at(20, 0)))
	require.True(t, soak.QuietBeat(at(29, 900)))
	require.False(t, soak.QuietBeat(at(19, 900)))
	require.False(t, soak.QuietBeat(at(30, 0)))
	require.False(t, soak.QuietBeat(at(0, 0)))
}

func TestEndsAgree(t *testing.T) {
	a := heartbeat(t0)
	differs := func(edit func(*soak.Sample)) {
		t.Helper()
		b := heartbeat(t0.Add(2 * time.Minute))
		edit(&b)
		require.False(t, soak.EndsAgree(a, b))
		require.False(t, soak.EndsAgree(b, a))
	}
	b := heartbeat(t0.Add(2 * time.Minute))
	b.Metrics["go_goroutines"]++
	require.True(t, soak.EndsAgree(a, b))
	slices.Reverse(b.Streams)
	require.True(t, soak.EndsAgree(a, b), "the order says nothing")
	differs(func(s *soak.Sample) {
		s.Streams = append(s.Streams, soak.StreamState{Name: "soakrt-c0", Runtime: true})
	})
	differs(func(s *soak.Sample) { s.Sessions["s-vod/hls"]++ })
	differs(func(s *soak.Sample) { s.Sessions = nil })
	differs(func(s *soak.Sample) { s.APIErr = "timeout" })
	a.Sessions, b.Sessions = nil, nil
	require.False(t, soak.EndsAgree(a, b), "two that read nothing do not agree")
}

// TestTimetableLengths: the lengths that the plan of the soak gives in
// words, on which op-leak's units and the captures' look-ahead rest.
func TestTimetableLengths(t *testing.T) {
	require.Equal(t, 4*time.Minute, soak.PublisherRun)
	want := map[string][2]time.Duration{ // Length and Busy
		"runtime-churn": {276 * time.Second, 276 * time.Second},
		"session-kick":  {80 * time.Second, 80 * time.Second},
		"failover":      {225 * time.Second, 270 * time.Second},
		"stream-churn":  {22 * time.Second, 52 * time.Second},
		"flap":          {120 * time.Second, 165 * time.Second},
		"conform-long":  {120 * time.Second, 151 * time.Second},
		"churn-players": {20 * time.Second, 51 * time.Second},
		"decode-probe":  {30 * time.Second, 61 * time.Second},
		"storm":         {62 * time.Second, 120 * time.Second},
		// Once a day: the listener away for 60 s and its players back in 30 s
		// more, 49 SRT callers whose starts take 15 s and which stay 25 s, two
		// readings of a minute of the journal.
		"listener-move":  {75 * time.Second, 120 * time.Second},
		"sign-in-revoke": {15 * time.Second, 0},
		"player-limit":   {45 * time.Second, 50 * time.Second},
		"log-level":      {150 * time.Second, 0},
		"cli-token":      {15 * time.Second, 20 * time.Second},
	}
	for _, id := range []string{"thumbnail", "watermark", "dvr", "auth", "policy", "docs", "console-read", "secret-scan", "sign-ins", "settings", "dvr-ladder"} {
		want[id] = [2]time.Duration{50 * time.Second, 50 * time.Second} // the hourly checks, as one
	}
	for _, id := range []string{"edit-rebuild", "edit-outputs", "template-rebuild", "restart-stream"} { // a planned window of 30 s
		want[id] = [2]time.Duration{5 * time.Second, 30 * time.Second}
	}
	for _, id := range []string{"config-put", "reload", "edit-timeout", "asset-refresh", "edit-live", "snapshot", "sign-in", "edit-meta"} { // nothing
		want[id] = [2]time.Duration{5 * time.Second, 0}
	}
	for _, c := range soak.Timetable() {
		w, ok := want[c.Row]
		require.True(t, ok, c.Row)
		require.Equal(t, w, [2]time.Duration{c.Length, c.Busy}, c.Row)
	}
}
