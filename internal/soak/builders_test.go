package soak

import (
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The builders of the records that the tests of every lane feed. They are in
// this package, so that the tests on the unexported seam reach them; a test
// in soak_test takes them by the names below (jt_test.go does). What they
// make is healthy: a judge that reads nothing else has nothing to file.
var (
	// t0 is where the synthetic runs begin.
	t0 = time.Date(2026, 12, 15, 3, 41, 0, 0, time.UTC)
	// start is when the server's process, and ossoak's, of every heartbeat
	// started: an hour and 41 minutes before t0, on the hour.
	start = time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)
	// plan has every stream. A test that changes a slice of it clones it first.
	plan = Plan{
		Version: "v2.0.1", APIHost: "127.0.0.1", Ports: DefaultPorts(), Layout: InstallLayout(), Images: PinnedImages(),
		NVENC: true, SourceHeight: 360, VODSeconds: 600,
		Streams: []string{
			"s-rtmp", "s-rtmps", "s-rtsp", "s-hls", "s-srtl", "s-srtc", "s-udp", "s-rtp", "s-httpts", "s-vod", "s-fo",
			"abr-sw", "abr-nv", "abr-churn", "s-tpl", "s-churn", "abr-loop", "s-av1",
		},
	}
)

// The same, for the package soak_test.
var (
	ForTestT0        = t0
	ForTestStart     = start
	ForTestPlan      = plan
	ForTestMark      = mark
	ForTestHeartbeat = heartbeat
	ForTestRec       = rec
	ForTestHourly    = hourly

	ForTestBoundsHash = boundsHash
)

const (
	testBoot = "1a2b3c4d"
	// testStart is Server.Start of every heartbeat, in seconds since the
	// host's boot.
	testStart = 120.0
	mib       = 1 << 20
)

// mark is a mark record. A start carries what a start does, and a
// clock-start the hash of the bounds; a grade's Finding, Reason and Severity
// are the test's to set.
func mark(kind MarkKind, at time.Time) Record {
	m := &Mark{At: at, Kind: kind, Version: plan.Version}
	switch kind {
	case "run-start", "resume":
		m.Tool, m.PlanHash, m.SourceHeight, m.Journal = "0123456789ab", "0123456789abcdef", plan.SourceHeight, true
	case "clock-start":
		m.BoundsHash = BoundsHash()
	}
	return rec(m)
}

// rec is the ledger record of v: a Sample, a Snapshot, a Progress, an Event,
// a Window, a Scan, a ConsoleTab, a Mark, a Finding or a GuardHit, or a
// pointer to one.
func rec(v any) Record {
	switch v := v.(type) {
	case Sample:
		return Record{Kind: "sample", Sample: &v}
	case *Sample:
		return Record{Kind: "sample", Sample: v}
	case Snapshot:
		return Record{Kind: "snapshot", Snapshot: &v}
	case *Snapshot:
		return Record{Kind: "snapshot", Snapshot: v}
	case Progress:
		return Record{Kind: "progress", Progress: &v}
	case *Progress:
		return Record{Kind: "progress", Progress: v}
	case Event:
		return Record{Kind: "event", Event: &v}
	case *Event:
		return Record{Kind: "event", Event: v}
	case Window:
		return Record{Kind: "window", Window: &v}
	case *Window:
		return Record{Kind: "window", Window: v}
	case Scan:
		return Record{Kind: "scan", Scan: &v}
	case *Scan:
		return Record{Kind: "scan", Scan: v}
	case ConsoleTab:
		return Record{Kind: "console", Console: &v}
	case *ConsoleTab:
		return Record{Kind: "console", Console: v}
	case Mark:
		return Record{Kind: "mark", Mark: &v}
	case *Mark:
		return Record{Kind: "mark", Mark: v}
	case Finding:
		return Record{Kind: "finding", Finding: &v}
	case *Finding:
		return Record{Kind: "finding", Finding: v}
	case GuardHit:
		return Record{Kind: "guard", Guard: &v}
	case *GuardHit:
		return Record{Kind: "guard", Guard: v}
	}
	panic(fmt.Sprintf("rec: %T is no record", v))
}

// testChildren are the transcoder children of a heartbeat, and the CPU that
// each takes, in cores.
var testChildren = []struct {
	name  string
	cores float64
}{{"abr-sw", 0.95}, {"abr-nv", 0.4}, {"abr-churn", 0.16}, {"thumbnailer", 0.05}, {"abr-loop", 0.25}}

// testRungs are the renditions of the ladders.
var testRungs = map[string][]string{
	"abr-sw": {"480p", "360p"}, "abr-nv": {"720p", "360p", "240p"}, "abr-churn": {"240p"},
	"abr-loop": {"240p", "144p"},
}

// testSessions are the play sessions of a heartbeat: the long-lived
// players', and the pull of s-udp by s-httpts.
var testSessions = sync.OnceValue(func() map[string]int {
	out := map[string]int{"s-udp/httpts": 1}
	for _, p := range Players(plan) {
		if o := p.SessionOutput(); o != "" {
			out[p.Stream+"/"+o]++
		}
	}
	return out
})

// testMetrics are the judged series of a healthy server with every stream.
var testMetrics = sync.OnceValue(func() map[string]float64 {
	out := map[string]float64{
		"go_goroutines": 900, "go_memstats_heap_inuse_bytes": 120 * mib, "process_open_fds": 180,
		"openstreamer_api_sign_ins":         3, // the two standing ones and the console's
		"openstreamer_events_dropped_total": 0, "openstreamer_event_feed_overflows_total": 0,
	}
	set := func(v float64, name string, labels ...string) {
		m := map[string]string{}
		for i := 0; i < len(labels); i += 2 {
			m[labels[i]] = labels[i+1]
		}
		out[SeriesKey(name, m)] = v
	}
	for _, s := range plan.Streams {
		set(3, "openstreamer_hub_subscribers", "stream", s, "name", s)
		set(1, "openstreamer_stream_up", "stream", s)
		set(0, "openstreamer_stream_active_input", "stream", s)
		set(0, "openstreamer_stream_restarts_total", "stream", s, "reason", "failure")
		set(0, "openstreamer_stream_restarts_total", "stream", s, "reason", "edit")
		set(0, "openstreamer_stream_drift_breaks_total", "stream", s)
		set(0, "openstreamer_packager_errors_total", "stream", s, "name", s, "kind", "codec")
	}
	for _, s := range []string{"s-rtsp", "s-srtl", "s-srtc", "s-fo", "abr-sw"} { // RTSP and SRT inputs count what they lose
		set(0, "openstreamer_stream_input_packets_lost_total", "stream", s, "input", "0")
	}
	for _, s := range []string{"abr-sw", "abr-nv", "abr-churn", "abr-loop", "s-tpl"} {
		set(0, "openstreamer_transcoder_exits_total", "stream", s)
		set(0, "openstreamer_transcoder_encoder_fallbacks_total", "stream", s)
		set(0, "openstreamer_transcoder_encoder_refusals_total", "stream", s)
		set(0, "openstreamer_transcoder_bframes_capped_total", "stream", s)
		for i := range testRungs[s] {
			set(0, "openstreamer_packager_rung_gaps_total", "stream", s, "name", s, "track", strconv.Itoa(i))
		}
	}
	for key, n := range testSessions() {
		stream, output := cutKey(key)
		set(float64(n), "openstreamer_stream_sessions", "stream", stream, "output", output)
	}
	for _, o := range []string{"rtmp", "rtsp", "srt"} {
		set(0, "openstreamer_output_resyncs_total", "output", o)
	}
	set(600e6, "openstreamer_dvr_bytes", "stream", "s-fo") // of the 720 MB that dvr-size expects at 100 kB/s
	set(120e6, "openstreamer_dvr_bytes", "stream", "abr-loop")
	for _, s := range []string{"s-fo", "abr-loop"} {
		for _, r := range []string{"queue", "write", "empty"} {
			set(0, "openstreamer_dvr_dropped_segments_total", "stream", s, "reason", r)
		}
	}
	for _, target := range []string{"hooks", "hookfile"} {
		set(0, "openstreamer_webhook_delivered_total", "target", target)
		set(0, "openstreamer_webhook_dropped_total", "target", target, "reason", "overflow")
	}
	return out
})

// cutKey splits a key of Sample.Sessions.
func cutKey(key string) (stream, output string) {
	stream, output, _ = strings.Cut(key, "/")
	return stream, output
}

// heartbeat is a healthy sample at a time: every read succeeded, every
// stream runs on its first input, and the CPU counters rise since start. The
// test owns its maps and slices.
func heartbeat(at time.Time) Sample {
	up := at.Sub(start).Seconds()
	s := Sample{
		At: at, Mono: int64(at.Sub(start)), Boot: testBoot, Healthz: true,
		Server:   Proc{Name: "openstreamer", PID: 1000, RSS: 300 * mib, Threads: 24, FDs: 180, FDSize: 256, CPU: 0.4 * up, Start: testStart},
		Metrics:  maps.Clone(testMetrics()),
		Series:   900,
		Host:     Host{CPUBusy: 0.4, Pressure: 1, MemAvail: 6 << 30, Load1: 3, OnAC: true, NTP: -1},
		NVENC:    -1,
		Sessions: maps.Clone(testSessions()),
		DiskFree: 200e9, LogBytes: 400,
		Tool: ToolStats{RSS: 150 * mib, Heap: 60 * mib, CPU: 0.1 * up, Goroutines: 200},
	}
	for _, target := range []string{"hooks", "hookfile"} {
		s.Metrics[SeriesKey("openstreamer_webhook_delivered_total", map[string]string{"target": target})] = float64(int(up) / 10)
	}
	if at.Second() < 10 { // the first heartbeat of a minute reads these two
		s.Host.NTP, s.NVENC = 1, 2
	}
	pids := map[string]int{}
	for i, c := range testChildren {
		pids[c.name] = 1001 + i
		s.Children = append(s.Children, Proc{
			Name: c.name, PID: 1001 + i, RSS: 400 * mib, Threads: 40, FDs: -1, FDSize: 64, CPU: c.cores * up, Start: testStart + 2,
		})
	}
	for _, name := range plan.Streams {
		st := StreamState{
			Name: name, State: "running", Generation: 1, Since: start.Add(2 * time.Second),
			TranscoderPID: pids[name], Transcoder: pids[name] != 0 || name == "s-tpl", Pinned: -1, InputKbps: 900,
		}
		for _, r := range testRungs[name] {
			st.Rungs = append(st.Rungs, Rung{Label: r, FPS: RungFPS(name, r), Speed: 1})
		}
		s.Streams = append(s.Streams, st)
	}
	return s
}

// hourly are the rollups of one memory series of the process that started at
// start, over its first hours, which grows by perHour. They are in the unit
// of the series' bound, MiB, as GrowthOf reads them.
func hourly(t testing.TB, hours int, perHour float64) []Rollup {
	t.Helper()
	out := make([]Rollup, hours)
	for i := range out {
		low := 300 + perHour*float64(i)
		out[i] = Rollup{
			Hour: start.Add(time.Duration(i) * time.Hour), Key: fmt.Sprintf("server/%s/%g/rss", testBoot, testStart),
			Min: low, Median: low + perHour/2, Max: low + perHour, N: 360,
		}
	}
	return out
}
