package soak

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"
)

// Bound is one measured limit of the soak. A value at or above S1 is an S1
// finding, else at or above S2 an S2 one; a level of 0 does not exist.
type Bound struct {
	// Unit is the unit alone: that a bound is judged downward, or is a
	// review bound, is in the two fields below.
	ID, Unit string
	S2, S1   float64
	Below    bool // judged downward: at or below
	Review   bool // a finding waits for a grade and never stops the clock by itself
}

// The constants of a run.
const (
	ClockLength     = 168 * time.Hour  // the counted time that passes
	MinUptime       = 96 * time.Hour   // of one server process
	WarmUp          = 6 * time.Hour    // of a process, outside its baseline
	Baseline        = 6 * time.Hour    // from WarmUp to WarmUp+Baseline after a process's start
	SampleEvery     = 10 * time.Second // the heartbeat, on the wall clock's multiples of it
	GapPause        = 60 * time.Second // a heartbeat gap above this is a pause
	SuspendSkew     = 30 * time.Second // wall minus monotonic time above this is a suspend
	WrapRun         = 27 * time.Hour   // past one wrap of 33-bit time
	ChildRun        = 96 * time.Hour   // of one transcoder child, which its growth needs
	JumpTicks       = 10 * 90000       // a step of output time above 10 s is a jump
	ShortVODSeconds = 6                // the length of short.mp4: shorter than the 10 s hold of a fail-back
	MemBudget       = 5 << 30          // bytes, for the whole soak; the server and its children above it explain a host short of memory
	GapEdge         = 30 * time.Second // of a DVR gap that touches an excusing window, the longest part outside it that files nothing; a longer part is graded whole
	SparseBeats     = 324              // of the 360 heartbeats due in a whole counted hour; fewer is heartbeat-sparse
)

// The constants of the cases added on 2026-12-23.
const (
	// PlayersPerStream is sessions.max_players_per_stream in the soak's
	// config, which player-limit fills on the SRT output of s-vod: above
	// the 30 short sessions of a storm beside a stream's own players and
	// windows, and far enough below the 64 that one address may hold on a
	// listener for the stream's limit to refuse first.
	PlayersPerStream = 48
	// SignInsMost is the most live sign-ins that the soak can account for:
	// its two standing ones, the console's tab, and those of an operation
	// in flight. openstreamer_api_sign_ins above it is a sign-in that was
	// not ended.
	SignInsMost = 8
	// LadderDVRSpan is the longest span that the recording of abr-loop may
	// list. The route lists nothing older than its retention of one hour:
	// each sweep, every 10 s, passes the segments that are, whatever stays
	// on disk. The rest is room for a segment and a busy host.
	LadderDVRSpan = time.Hour + 5*time.Minute
)

// HookExceptStreams is except_streams of the soak's HTTP webhook target:
// one stream of each run, whose events that target must leave out.
func HookExceptStreams() []string { return []string{"s-tpl", "s-srtl"} }

// HookFileStreams is streams of the soak's file webhook target: the one
// stream whose events it takes, which both runs have.
func HookFileStreams() []string { return []string{"s-rtmp"} }

// boundTable is the Bounds table.
var boundTable = []Bound{
	// The server answers, and stays up.
	{ID: "server-restart", Unit: "count", S2: 1, S1: 1},
	{ID: "api-down", Unit: "s", S2: 20, S1: 60},
	{ID: "stream-down", Unit: "s", S2: 30, S1: 120},
	{ID: "stall", Unit: "s", S2: 20, S1: 120},
	{ID: "recovery", Unit: "s", S2: 30, S1: 120},
	{ID: "switch", Unit: "s", S2: 20, S1: 60},
	{ID: "failback", Unit: "s", S2: 45, S1: 180},
	// What the outputs carry. The rehearsals of 2026-12-24 calibrated
	// av-offset-relay: play-s-fo read 348.6 ms in the first one.
	{ID: "conform", Unit: "violations", S2: 1},
	{ID: "conform-persist", Unit: "windows", S1: 3},
	{ID: "pts-jump", Unit: "count", S2: 1},
	{ID: "decode-errors", Unit: "lines", S2: 1},
	{ID: "av-offset", Unit: "ms", S2: 45, S1: 125},
	{ID: "av-offset-relay", Unit: "ms", S2: 440},
	{ID: "av-offset-push", Unit: "ms", S2: 800},
	{ID: "av-creep", Unit: "ms", S2: 20},
	{ID: "av-marks", Unit: "count", S2: 1},
	{ID: "av-silent", Unit: "h", S2: 24},
	// Growth.
	{ID: "rss-growth", Unit: "MiB", S2: 128, S1: 512},
	{ID: "heap-growth", Unit: "MiB", S2: 64, S1: 256},
	{ID: "goroutine-growth", Unit: "count", S2: 200, S1: 1000},
	{ID: "fd-growth", Unit: "count", S2: 50, S1: 250},
	{ID: "thread-growth", Unit: "count", S2: 20, S1: 100},
	{ID: "cpu-growth", Unit: "% of a core", S2: 25, S1: 100},
	{ID: "cpu", Unit: "cores", S2: 3, S1: 4.5},
	{ID: "child-rss-growth", Unit: "MiB", S2: 64, S1: 256},
	{ID: "child-cpu-growth", Unit: "% of a core", S2: 25, S1: 100},
	{ID: "child-thread-growth", Unit: "count", S2: 20, S1: 100},
	{ID: "children-extra", Unit: "count", S2: 1, S1: 3},
	{ID: "op-leak", Unit: "per op", S2: 1},
	{ID: "hub-subscriber-growth", Unit: "count", S2: 20, S1: 100},
	{ID: "series-growth", Unit: "%", S2: 10, S1: 100},
	{ID: "trend-days", Unit: "days", S2: 4, S1: 4},
	// Absolutes and counters.
	{ID: "rss", Unit: "MiB", S2: 2048, S1: 3072},
	{ID: "fds", Unit: "count", S2: 2048, S1: 4096},
	{ID: "events-dropped", Unit: "count", S2: 1},
	{ID: "dvr-dropped", Unit: "count", S2: 1},
	{ID: "packager-errors", Unit: "per 24 h", S2: 1},
	{ID: "rung-gaps", Unit: "per stream per 24 h", S2: 1, Review: true},
	{ID: "metrics-parse", Unit: "count", S2: 1},
	// The recording, the disk and the log.
	{ID: "dvr-size", Unit: "ratio", S2: 1.25, S1: 2},
	{ID: "dvr-disk", Unit: "ratio", S2: 1.25, S1: 2},
	{ID: "dvr-gap", Unit: "s", S2: 1, S1: 60},
	{ID: "disk-free", Unit: "GB", S2: 40, S1: 20, Below: true},
	{ID: "state-other", Unit: "MiB", S2: 16, S1: 256},
	{ID: "log-volume", Unit: "MB/day", S2: 100, S1: 1000},
	// Secrets, and what could not be read.
	{ID: "secret", Unit: "count", S2: 1, S1: 1},
	{ID: "scan-blind", Unit: "count", S2: 1},
	{ID: "sample-blind", Unit: "min", S2: 10},
	{ID: "auth-open", Unit: "count", S2: 1, S1: 1},
	{ID: "token-bypass", Unit: "count", S2: 1, S1: 1},
	// Webhooks, edits and events.
	{ID: "webhook-missing", Unit: "count", S2: 1},
	{ID: "webhook-dropped", Unit: "count", S2: 1},
	{ID: "webhook-signature", Unit: "count", S2: 1},
	{ID: "webhook-file-size", Unit: "ratio", S2: 1.01, S1: 2},
	{ID: "edit-outcome", Unit: "count", S2: 1},
	{ID: "runtime-reap", Unit: "s", S2: 60, S1: 300},
	{ID: "feed-overflow", Unit: "count", S2: 1},
	{ID: "session-mismatch", Unit: "min", S2: 10},
	{ID: "metric-mismatch", Unit: "min", S2: 5},
	// Streams and transcoders.
	{ID: "transcoder-exit", Unit: "per 24 h", S2: 1, S1: 3},
	{ID: "stream-restart", Unit: "per stream per 24 h", S2: 1, S1: 3},
	{ID: "encoder-fallback", Unit: "count", S2: 1},
	{ID: "nvenc-sessions", Unit: "over expected", S2: 1, S1: 3},
	{ID: "drift-breaks", Unit: "per stream per 24 h", S2: 1},
	{ID: "thumbnail-age", Unit: "s", S2: 60, S1: 600},
	// The docs and the console.
	{ID: "docs-read", Unit: "ms", S2: 1000},
	{ID: "console-heap", Unit: "ratio", S2: 1.5, S1: 3},
	{ID: "console-down", Unit: "samples", S2: 1, S1: 3},
	// The soak's own rows and players.
	{ID: "row-silent", Unit: "cadences", S2: 2},
	{ID: "window-error", Unit: "windows", S2: 2, S1: 6},
	{ID: "player-reconnects", Unit: "per row per 24 h", S2: 1, Review: true},
	{ID: "player-lost", Unit: "per row per 24 h", S2: 1, Review: true},
	{ID: "output-resyncs", Unit: "per output per 24 h", S2: 1, Review: true},
	{ID: "restart-recovery", Unit: "s", S2: 120, S1: 300},
	{ID: "reboot-recovery", Unit: "s", S2: 300, S1: 900},
	{ID: "tool-rss", Unit: "MiB", S2: 512, Review: true},
	{ID: "tool-restarts", Unit: "per 24 h", S2: 3, Review: true},
	{ID: "paused-hours", Unit: "h", S2: 24, Review: true},
	{ID: "pauses", Unit: "count", S2: 10, Review: true},
	{ID: "starved-hours", Unit: "h", S2: 12, Review: true},
	{ID: "heartbeat-sparse", Unit: "heartbeats per counted hour", S2: SparseBeats - 1, Below: true, Review: true},
}

// Bounds are all the bounds, sorted by ID. The caller owns the result.
func Bounds() []Bound {
	out := slices.Clone(boundTable)
	slices.SortFunc(out, func(a, b Bound) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// BoundByID returns the bound with that ID.
func BoundByID(id string) (Bound, bool) {
	for _, b := range boundTable {
		if b.ID == id {
			return b, true
		}
	}
	return Bound{}, false
}

// Grade is the severity of a value: S1, S2 or none.
func (b Bound) Grade(v float64) Severity {
	reached := func(level float64) bool {
		if level == 0 {
			return false
		}
		if b.Below {
			return v <= level
		}
		return v >= level
	}
	switch {
	case reached(b.S1):
		return S1
	case reached(b.S2):
		return S2
	}
	return SeverityNone
}

// plannedExcused, sorted: the bounds that a planned window of the stream
// excuses. A bound judged over a span (conform, decode-errors, av-offset,
// av-offset-relay, av-offset-push, av-creep, av-marks, dvr-gap, …) is not
// here: it uses the span rule. Nor is av-silent, which counts counted hours.
var plannedExcused = []string{
	"children-extra", "console-down", "drift-breaks", "metric-mismatch", "output-resyncs", "packager-errors",
	"player-lost", "player-reconnects", "rung-gaps", "sample-blind", "session-mismatch", "stall",
	"stream-down", "stream-restart", "thumbnail-age", "transcoder-exit",
}

// recoveryExcused, sorted: the bounds that the planned restart's window
// excuses.
var recoveryExcused = []string{
	"api-down", "children-extra", "console-down", "edit-outcome", "failback", "metric-mismatch", "output-resyncs",
	"packager-errors", "player-lost", "player-reconnects", "recovery", "row-silent", "rung-gaps", "sample-blind",
	"scan-blind", "server-restart", "session-mismatch", "stall", "stream-down", "stream-restart", "switch",
	"transcoder-exit", "webhook-dropped", "webhook-missing", "window-error",
}

// PlannedExcused are the bounds that a planned window of the stream
// excuses, sorted.
func PlannedExcused() []string { return slices.Clone(plannedExcused) }

// RecoveryExcused are the bounds that the planned restart's window excuses,
// sorted.
func RecoveryExcused() []string { return slices.Clone(recoveryExcused) }

// PauseExcused are the bounds that the recovery window at the end of a
// pause excuses, sorted: those of RecoveryExcused without server-restart,
// and on the same boot also without transcoder-exit and stream-restart, so
// that no crash hides behind a pause.
func PauseExcused(sameBoot bool) []string {
	return slices.DeleteFunc(RecoveryExcused(), func(id string) bool {
		return id == "server-restart" || sameBoot && (id == "transcoder-exit" || id == "stream-restart")
	})
}

// BoundsHash identifies the table of bounds and the lists of excused ones,
// in 64 hex digits. The clock-start mark records it, and a run refuses to
// go on under another.
func BoundsHash() string {
	return boundsHash(Bounds(), PlannedExcused(), RecoveryExcused(), PauseExcused(false), PauseExcused(true))
}

// boundsHash is the SHA-256 of the JSON of a table and its lists.
func boundsHash(table []Bound, excused ...[]string) string {
	b, err := json.Marshal(struct {
		Bounds  []Bound
		Excused [][]string
	}{table, excused})
	if err != nil {
		panic("soak: the bounds do not marshal") // a level that is no JSON number: a mistake in the table
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
