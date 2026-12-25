package soak_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestRecordRoundTrip(t *testing.T) {
	sample := heartbeat(t0)
	sample.LogSuppressed, sample.Skew = 3, 0.25
	sample.Server.Swap = 1 << 20
	sample.Streams[0].LastErr = "input"
	for kind, v := range map[string]any{
		"sample":   sample,
		"snapshot": soak.Snapshot{At: t0, Mono: 1, Metrics: map[string]float64{"go_goroutines": 7}},
		"progress": soak.Progress{
			At: t0, Mono: 2, Row: "out-rtmp", Connected: true, Units: 1, Bytes: 2, Errors: 3, Lost: 4, Reconnects: 5,
			Wraps: 6, Jumps: 7, WrapIn: -1, SessionAge: 8.5, Beyond24: true, Packets: 9, Err: "timeout",
		},
		"event": soak.Event{
			At: t0, Mono: 3, Row: "decode-probe", Kind: "probe", Target: "out-hls-ts", Streams: []string{"s-rtmp"},
			Window: 25 * time.Second, Expect: "ok", Got: "exit", Value: 2,
		},
		"window": soak.Window{
			At: t0, Mono: 4, Dur: 115 * time.Second, Row: "out-dash", Long: true, Wrap: true, Frames: 9,
			Rules: map[string]int{"dts-monotonic": 1}, Resets: 1, Err: "eof",
		},
		"scan":    soak.Scan{At: t0, Where: "journal", Kinds: map[string]int{"secret": 1}, Bytes: 10, Blind: true},
		"console": soak.ConsoleTab{At: t0, OK: true, Err: "stopped", Heap: 1, Nodes: 2, Cards: 4, Reconnects: 1},
		"mark": soak.Mark{
			At: t0, Kind: "resume", Version: "v2.0.1", Tool: "0123456789ab", Archive: "ab", BoundsHash: "cd",
			Finding: "stall.out-rtsp.20261215T03", Reason: "tool-fault", Journal: true, Severity: soak.S3,
			PlanHash: "0123456789abcdef", SourceHeight: 360,
		},
		"finding": soak.Finding{
			ID: "stall.out-rtsp.20261215T03", At: t0, End: t0.Add(time.Minute), Row: "out-rtsp", Bound: "stall",
			Severity: soak.S1, Review: true, Calibration: true, Why: "starved", Value: 130, Count: 2, Text: "input",
		},
		"guard": soak.GuardHit{At: t0, Mono: 5, Record: "sample", Kinds: []string{"secret"}},
	} {
		r := rec(v)
		require.Equal(t, kind, r.Kind)
		require.Equal(t, t0, r.Time(), kind)
		b, err := json.Marshal(r)
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(string(b), `{"k":"`+kind+`"`), "%s", b)
		require.NotContains(t, string(b), "\n")
		require.NotContains(t, string(b), "null,\"Snapshot\"", "a field that is not set is left out")
		var back soak.Record
		require.NoError(t, json.Unmarshal(b, &back))
		require.Equal(t, r, back, kind)
	}
	b, err := json.Marshal(rec(soak.Progress{At: t0, Row: "out-hls-ts"}))
	require.NoError(t, err)
	require.NotContains(t, string(b), "Packets", "only an SRT player counts them")
	require.Zero(t, soak.Record{Kind: "sample"}.Time())
	require.EqualValues(t, 301<<20, sample.Server.Mem())
}

func TestFindingIDStable(t *testing.T) {
	require.Equal(t, "stall.out-rtsp.20261215T03", soak.FindingID("stall", "out-rtsp", t0))
	require.Equal(t, "stall.out-rtsp.20261215T03", soak.FindingID("stall", "out-rtsp", time.Date(2026, 12, 15, 3, 2, 0, 0, time.UTC)))
	east := time.FixedZone("east", 7*3600)
	require.Equal(t, "stall.out-rtsp.20261215T03", soak.FindingID("stall", "out-rtsp", t0.In(east)))
}
