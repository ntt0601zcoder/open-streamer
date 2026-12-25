package soak_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// TestGuardPassesSoakVocabulary: the soak's own words, some of which name a
// secret ("play-token", "secret-scan"), are no secret.
func TestGuardPassesSoakVocabulary(t *testing.T) {
	g := soak.NewGuard(plan.GuardPaths(), "fixture-secret-0001")
	words := append(soak.Words(), plan.Streams...)
	for _, r := range soak.Rows() {
		words = append(words, r.ID)
	}
	for _, b := range soak.Bounds() {
		words = append(words, b.ID, soak.FindingID(b.ID, "play-token", t0))
	}
	require.Subset(t, words, []string{"play-token", "token-bypass", "secret", "secret-scan", "token-expired", "authorization"})

	line := func(v any) string {
		b, err := json.Marshal(rec(v))
		require.NoError(t, err)
		return string(b)
	}
	for _, w := range words {
		for _, text := range []string{
			w,
			line(soak.Event{At: t0, Row: w, Kind: soak.EventKind(w), Target: w, Streams: []string{w}, Expect: w, Got: w}),
			line(soak.Scan{At: t0, Where: w, Kinds: map[string]int{w: 1}}),
			line(soak.GuardHit{At: t0, Record: w, Kinds: []string{w, w}}),
			line(soak.Finding{ID: w, At: t0, Row: w, Bound: w, Severity: soak.S1, Why: w, Text: w}),
			line(soak.Mark{At: t0, Kind: soak.MarkKind(w), Finding: w, Reason: w}),
			line(soak.Progress{At: t0, Row: w, Err: w}),
		} {
			require.Empty(t, g.Find([]byte(text)), text)
		}
	}

	s := heartbeat(t0)
	s.APIErr, s.Streams[0].LastErr = "timeout", "input"
	for _, v := range []any{
		s,
		soak.Snapshot{At: t0, Metrics: s.Metrics},
		soak.Window{At: t0, Dur: time.Minute, Row: "conform-long", Rules: map[string]int{"pts-step": 1}, Err: "protocol"},
		soak.ConsoleTab{At: t0, OK: true, Heap: 1, Cards: 4},
	} {
		require.Empty(t, g.Find([]byte(line(v))))
	}
	for _, k := range []soak.MarkKind{"run-start", "resume", "clock-start"} {
		b, err := json.Marshal(mark(k, t0))
		require.NoError(t, err)
		require.Empty(t, g.Find(b))
	}
}
