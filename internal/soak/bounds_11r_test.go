package soak_test

import (
	"testing"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// jrCase is a bound's case: feed hands a fresh judge what reaches the bound,
// or with under what stays one step below it.
func jrCase(bound, name string, feed func(j *soak.Judge, under bool)) boundCase {
	return boundCase{Bound: bound, Case: name, Run: func(_ *testing.T, under bool) []soak.Finding {
		j := soak.NewJudge(plan)
		feed(j, under)
		return j.Findings()
	}}
}

// jrPick is a or, for the input below the bound, b.
func jrPick[T any](under bool, b, a T) T {
	if under {
		return b
	}
	return a
}

// jrSample is a case of one heartbeat, changed by edit, after two healthy
// ones.
func jrSample(bound, name string, edit func(s *soak.Sample, under bool)) boundCase {
	return jrHeld(bound, name, soak.SampleEvery, 0, edit)
}

// jrHeld is a case of a condition that holds for d, and one heartbeat less
// when under asks for the time and not for the value.
func jrHeld(bound, name string, d, less time.Duration, edit func(s *soak.Sample, under bool)) boundCase {
	return jrCase(bound, name, func(j *soak.Judge, under bool) {
		feedHeartbeats(j, t0, 2*soak.SampleEvery, nil)
		feedHeartbeats(j, nextOf(j), d-jrPick(under, less, 0), func(_ int, s *soak.Sample) { edit(s, under) })
	})
}

// jrRise is a case of a counter that rises by 1.
func jrRise(bound, family string, labels ...string) boundCase {
	of := map[string]string{}
	for i := 0; i < len(labels); i += 2 {
		of[labels[i]] = labels[i+1]
	}
	return jrSample(bound, family, func(s *soak.Sample, under bool) { s.Metrics[soak.SeriesKey(family, of)] += jrPick(under, 0.0, 1) })
}

// jrRecords is a case of the records that make returns, after a minute.
func jrRecords(bound, name string, make func(at time.Time, under bool) []any) boundCase {
	return jrCase(bound, name, func(j *soak.Judge, under bool) {
		feedHeartbeats(j, t0, time.Minute, nil)
		for _, r := range make(nextOf(j), under) {
			feedRecords(j, rec(r))
		}
	})
}

// jrReport is a case of a player's report that follows a healthy one.
func jrReport(bound string, edit func(p *soak.Progress)) boundCase {
	return jrRecords(bound, "", func(at time.Time, under bool) []any {
		p := soak.Progress{At: at, Row: "out-rtsp-udp", Connected: true, Units: 2}
		if !under {
			edit(&p)
		}
		return []any{soak.Progress{At: at.Add(-soak.SampleEvery), Row: p.Row, Connected: true, Units: 1}, p}
	})
}

// jrWindows is a case of n windows of a row in a row, and one less below. They
// end before a heartbeat would be missed, which would be a pause.
func jrWindows(bound string, n int, w soak.Window) boundCase {
	return jrRecords(bound, "", func(at time.Time, under bool) []any {
		n := jrPick(under, n-1, n)
		out := make([]any, 0, n)
		for i := range n {
			w.At, w.Dur, w.Row = at.Add(time.Duration(i)*20*time.Second), 15*time.Second, "out-srt"
			out = append(out, w)
		}
		return out
	})
}

// boundCases11r are the cases of the bounds that Task 11r files.
func boundCases11r() []boundCase {
	const mib = 1 << 20
	return []boundCase{
		jrWindows("conform", 1, soak.Window{Rules: map[string]int{"gap": 1}}),
		jrWindows("conform-persist", 3, soak.Window{Rules: map[string]int{"gap": 1}}),
		jrWindows("window-error", 2, soak.Window{Err: "eof"}),
		jrReport("pts-jump", func(p *soak.Progress) { p.Jumps = 1 }),
		jrReport("player-lost", func(p *soak.Progress) { p.Lost = 1 }),
		jrReport("player-reconnects", func(p *soak.Progress) { p.Reconnects = 1 }),

		jrSample("rss", "", func(s *soak.Sample, under bool) { s.Server.RSS = 2048*mib - jrPick[uint64](under, 1, 0) }),
		jrSample("fds", "", func(s *soak.Sample, under bool) { s.Metrics["process_open_fds"] = jrPick(under, 2047.0, 2048) }),
		jrSample("disk-free", "", func(s *soak.Sample, under bool) { s.DiskFree = 40e9 + jrPick[uint64](under, 1e6, 0) }),
		jrSample("tool-rss", "", func(s *soak.Sample, under bool) { s.Tool.RSS = 512*mib - jrPick[uint64](under, 1, 0) }),
		jrSample("nvenc-sessions", "", func(s *soak.Sample, under bool) { s.NVENC = jrPick(under, 2, 3) }),
		jrSample("log-volume", "bytes", func(s *soak.Sample, under bool) { s.LogBytes = jrPick[int64](under, 99e6, 100e6) }),
		jrSample("log-volume", "suppressed", func(s *soak.Sample, under bool) { s.LogSuppressed = jrPick[int64](under, 0, 1) }),
		jrHeld("children-extra", "", 13*soak.SampleEvery, soak.SampleEvery, func(s *soak.Sample, _ bool) {
			s.Children = append(s.Children, soak.Proc{Name: "thumbnailer", PID: 2000})
		}),
		jrHeld("sample-blind", "", 10*time.Minute, soak.SampleEvery, func(s *soak.Sample, _ bool) { s.JournalErr = "unreadable" }),
		jrHeld("metric-mismatch", "", 5*time.Minute, soak.SampleEvery, func(s *soak.Sample, _ bool) { s.Sessions["s-rtmp/hls"]++ }),
		jrCase("session-mismatch", "", func(j *soak.Judge, under bool) {
			feedStart(j, t0)
			feedRecords(j, rec(soak.Progress{At: t0, Row: "out-dash", Connected: true}))
			feedHeartbeats(j, t0, 10*time.Minute-jrPick(under, soak.SampleEvery, 0), func(_ int, s *soak.Sample) {
				delete(s.Sessions, "s-rtmp/dash")
				delete(s.Metrics, soak.SeriesKey("openstreamer_stream_sessions", map[string]string{"stream": "s-rtmp", "output": "dash"}))
			})
		}),
		jrCase("heartbeat-sparse", "", func(j *soak.Judge, under bool) {
			// Of the hour's 360 heartbeats, 37 or 36 are not there, no two in a row.
			feedStart(j, t0)
			missing := jrPick(under, 36, 37)
			for i := range 362 {
				if i < 360 && i%2 == 1 && i/2 < missing {
					continue
				}
				feedRecords(j, rec(heartbeat(t0.Add(time.Duration(i)*soak.SampleEvery))))
			}
		}),

		jrRise("events-dropped", "openstreamer_events_dropped_total"),
		jrRise("feed-overflow", "openstreamer_event_feed_overflows_total"),
		jrRise("dvr-dropped", "openstreamer_dvr_dropped_segments_total", "stream", "s-fo", "reason", "queue"),
		jrRise("webhook-dropped", "openstreamer_webhook_dropped_total", "target", "hooks", "reason", "overflow"),
		jrRise("packager-errors", "openstreamer_packager_errors_total", "stream", "s-udp", "name", "s-udp", "kind", "codec"),
		jrRise("drift-breaks", "openstreamer_stream_drift_breaks_total", "stream", "s-udp"),
		jrRise("rung-gaps", "openstreamer_packager_rung_gaps_total", "stream", "abr-sw", "name", "abr-sw", "track", "0"),
		jrRise("output-resyncs", "openstreamer_output_resyncs_total", "output", "rtsp"),
		jrRise("encoder-fallback", "openstreamer_transcoder_encoder_fallbacks_total", "stream", "abr-nv"),
		jrRise("encoder-fallback", "openstreamer_transcoder_encoder_refusals_total", "stream", "abr-nv"),
		jrRise("encoder-fallback", "openstreamer_transcoder_bframes_capped_total", "stream", "abr-nv"),

		jrRecords("secret", "scan", func(at time.Time, under bool) []any {
			return []any{soak.Scan{At: at, Where: "journal", Kinds: map[string]int{"secret": jrPick(under, 0, 1)}}}
		}),
		jrRecords("secret", "guard", func(at time.Time, under bool) []any {
			return jrPick(under, nil, []any{soak.GuardHit{At: at, Record: "event", Kinds: []string{"secret"}}})
		}),
		jrRecords("scan-blind", "", func(at time.Time, under bool) []any {
			return []any{soak.Scan{At: at, Where: "journal", Blind: !under}}
		}),
		jrRecords("console-down", "", func(at time.Time, under bool) []any {
			return []any{soak.ConsoleTab{At: at, OK: under, Err: jrPick(under, "", "timeout")}}
		}),
		jrRecords("console-heap", "", func(at time.Time, under bool) []any {
			out := make([]any, 0, 12) // an hour of 40 MB, then one that reaches 60
			for i := range cap(out) {
				heap := jrPick(i < 6, 40e6, 60e6-jrPick[uint64](under, 1, 0))
				out = append(out, soak.ConsoleTab{At: at.Add(time.Duration(i) * 10 * time.Minute), OK: true, Heap: heap})
			}
			return out
		}),
		jrCase("row-silent", "", func(j *soak.Judge, under bool) {
			feedStart(j, t0)
			feedRecords(j, rec(soak.Progress{At: t0, Row: "out-rtsp", Connected: true}))
			feedHeartbeats(j, t0, jrPick(under, 2*soak.SampleEvery, 3*soak.SampleEvery), nil)
		}),
	}
}
