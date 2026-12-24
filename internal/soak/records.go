package soak

import "time"

// The records of the ledger. At is wall time. Mono is the monotonic time
// since the start of the ossoak process that wrote the record, in
// nanoseconds: it starts again with each process, so it is compared only
// between two records of one, never across a run-start or a resume mark.
//
// A record holds row IDs, stream names, numbers and the fixed words of
// Words: never a text of the server, a URL, a token or a path.

// Proc is one reading of a process.
type Proc struct {
	Name      string // of a child: its stream, or "thumbnailer"
	PID       int
	RSS, Swap uint64 // VmRSS and VmSwap, bytes
	Threads   int
	FDs       int     // -1: unreadable
	FDSize    int     // the size of its FD table, which any user can read; 0: unread
	CPU       float64 // utime + stime, seconds
	Start     float64 // seconds since the host's boot
}

// Mem is the resident and the swapped memory together, which every memory
// bound, the starvation rule and the memory budget read: leaked pages are
// cold, so a host that swaps moves them out of RSS first.
func (p Proc) Mem() uint64 { return p.RSS + p.Swap }

// ToolStats is a reading of the soak's own process.
type ToolStats struct {
	RSS, Heap  uint64 // bytes
	CPU        float64
	Goroutines int
}

// StreamState is what the server's status says of one stream.
type StreamState struct {
	Name, State                  string
	Runtime                      bool
	Generation                   uint64
	Since                        time.Time
	Restarts, Rebuilds, Switches uint64
	Active, TranscoderPID        int
	Transcoder                   bool   // the status has a transcoder block: a ladder's child or a thumbnailer, one child at most
	LastErr                      string // the category of last_error, a fixed word; never its text
	Pinned                       int    // pinned_input; -1: none
	InputKbps                    int    // of the active input; -1: none is active
	Rungs                        []Rung
}

// Rung is the live reading of one rendition.
type Rung struct {
	Label      string
	FPS, Speed float64 // -1: the status does not know it
}

// Host is a reading of the host.
type Host struct {
	CPUBusy  float64 // 0 to 1, from /proc/stat without the nice column
	Pressure float64 // some avg10 of /proc/pressure/cpu, percent; -1: no such file
	MemAvail uint64  // bytes
	Load1    float64
	OnAC     bool
	NTP      int // 1: synchronised; 0: not; -1: not read at this heartbeat (it is read once a minute), or the read failed
}

// Sample is the heartbeat, written every SampleEvery whatever fails.
type Sample struct {
	At      time.Time
	Mono    int64
	Boot    string // 8 hex digits of the boot ID
	Healthz bool
	// Why a read failed: "", or a category word.
	APIErr, MetricsErr, ProcErr, JournalErr string
	Server                                  Proc
	NRestarts                               int
	Children                                []Proc
	Metrics                                 map[string]float64 // by SeriesKey; the families the sampler keeps
	Series                                  int                // how many series /metrics has
	Streams                                 []StreamState
	Host                                    Host
	NVENC                                   int // encoder sessions; -1: not read at this heartbeat (it is read once a minute)
	// Sessions counts the play sessions of the sessions route by
	// "stream/output"; nil when it was not read.
	Sessions map[string]int
	DiskFree uint64 // bytes
	LogBytes int64  // of the unit's journal since the heartbeat before
	// LogSuppressed is the messages that journald suppressed since the
	// heartbeat before: the sum of the N of its "Suppressed N messages"
	// entries. It is an amount, as LogBytes is, and no running total: the
	// judge files each value above 0 as it is, and never a difference of two.
	LogSuppressed int64
	Skew          float64 // wall minus monotonic time since this process's start, seconds
	Tool          ToolStats
}

// Snapshot is every series of /metrics, every 5 minutes.
type Snapshot struct {
	At      time.Time
	Mono    int64
	Metrics map[string]float64
}

// Progress is what a long-lived player reports every 10 s. Its counters
// start at 0 with the ossoak process.
type Progress struct {
	At                                                   time.Time
	Mono                                                 int64
	Row                                                  string
	Connected                                            bool
	Units, Bytes, Errors, Lost, Reconnects, Wraps, Jumps uint64
	WrapIn                                               float64 // seconds to the next predicted wrap; -1: unknown
	SessionAge                                           float64 // seconds since this connection began
	Beyond24                                             bool    // RTMP: the time of this session passed 0xFFFFFF ms
	Packets                                              uint64  `json:",omitempty"` // SRT: the data packets that this connection got, those sent again included
	Err                                                  string  // a category word
}

// EventKind is what an Event tells.
//
//   - "planned": a planned window of Streams opens, for Window.
//   - "op": an operation of a schedule row starts or ends, for op-leak. On a
//     toggle row the start's Expect is the state it starts from, and the
//     end's Got the state it leaves. Got "skipped": a window that its slot
//     could not take. For conform-wrap, Target is the player row.
//   - "hold": an operation waited, Got "wrap" or "recovery", Value the
//     seconds.
//   - "edit": an answer to an edit, or to a check of one, Expect against Got.
//   - "check": an hourly check, with Expect, Got and Value. Each DVR gap, a
//     hole still open included, is one more: Expect and Got "gap", Value its
//     start in Unix seconds, Window its length. So is each DVR playback:
//     Expect "played" and Got "played" or "failed", or both "unrecorded";
//     Value the listed gaps in the span it asked for, At its start and
//     Window the time it took.
//   - "probe": a decode probe. Target is the output's player row, Streams its
//     stream, Expect "ok", Got "ok" or "exit", Value the lines its ffmpeg
//     printed, At its start and Window its length. For a DASH output, Got is
//     that of ffmpeg's own live reader, Value the lines printed while the
//     segments that avdash.Fetch read beside it were decoded (0 when there
//     was no such decode), and Window lasts until both have read.
//   - "av": the measure of sound against picture taken with a decode probe.
//     Row, Target, Streams, At and Window are its probe event's; Expect
//     "paired", Got "paired", "unpaired", "no-sound" or "error"; Value the
//     median offset in ms, sound minus picture, when Got is "paired", else
//     the pairs found. None is written for a probe whose Got is "exit".
//   - "source-start": Value is the container's StartedAt in Unix seconds, Got
//     "adopted" or "started". "source-exit": a source ended. Streams of both
//     are the streams that the source feeds.
//   - "webhook" and "feed": the counts of a minute, a refused delivery (Got
//     "bad-signature"), and a missing event (Got "missing", Value its own
//     time in Unix seconds).
//   - "active-input": the active input of the failover's stream, Value.
//   - "storm", "wrap" and "setup": a storm's bursts, a player's wrap, and the
//     start and end of the setup.
type EventKind string

// Event is something the soak did, or heard.
type Event struct {
	At          time.Time
	Mono        int64
	Row         string
	Kind        EventKind
	Target      string // a probe's or a conform-wrap operation's player row, what a settings check read, abr-loop for a gap of dvr-ladder; else ""
	Streams     []string
	Window      time.Duration
	Expect, Got string
	Value       float64
}

// Window is one capture under the conform rules. [At, At+Dur) is the time
// it read in, which is what is tested against planned windows and pauses,
// for a playback of the recording too.
type Window struct {
	At         time.Time
	Mono       int64
	Dur        time.Duration
	Row        string
	Long, Wrap bool // of conform-long; of conform-wrap
	Frames     int
	Rules      map[string]int // violations, by the rule's name
	Resets     int
	Err        string // a category word
}

// Scan is a search of one place for secrets: counts, never text.
type Scan struct {
	At    time.Time
	Where string
	Kinds map[string]int // by the guard's kinds
	Bytes int64
	Blind bool // the place could not be read
}

// ConsoleTab is one sample of the console's long-lived tab.
type ConsoleTab struct {
	At          time.Time
	OK          bool
	Err         string // "timeout", "signed-out", "no-dashboard", "page-error" or "other"; "stopped" on the tab's last line
	Heap, Nodes uint64
	Cards       int // stat cards with a value: 4 on a good page
	Reconnects  int
}

// MarkKind is what a Mark says: "run-start" (a new run), "resume" (any other
// start of ossoak run), "clock-start", "stop-clock", "planned-restart" or
// "grade".
type MarkKind string

// Mark is a boundary of the run, or a decision about it.
type Mark struct {
	At                                                  time.Time
	Kind                                                MarkKind
	Version, Tool, Archive, BoundsHash, Finding, Reason string
	Journal                                             bool // the journal was readable, at a start
	Severity                                            Severity
	PlanHash                                            string // of a start: 16 hex digits of the SHA-256 of plan.json
	SourceHeight                                        int    // of a start: the plan's
}

// Finding is one bound reached on one row, from one hour on.
type Finding struct {
	ID          string
	At, End     time.Time
	Row, Bound  string
	Severity    Severity
	Review      bool   // it waits for a grade
	Calibration bool   // it started before the run's clock-start, or the run has none yet
	Why         string // why Review is set: "source-exit", "starved" or "review-bound"
	Value       float64
	Count       int
	Text        string // fixed words only
}

// GuardHit stands for a record that the guard refused, and never holds its
// text.
type GuardHit struct {
	At     time.Time
	Mono   int64
	Record string   // the refused record's kind, or "log" for a line of ossoak's own log
	Kinds  []string // the guard's kinds
}

// FindingID names the finding of a bound, on a row, that starts in an hour:
// <bound>.<row>.<UTC hour>. The judge adds ".cal" for a calibration finding,
// so the one that opens again at clock-start in the same hour differs.
func FindingID(bound, row string, start time.Time) string {
	return bound + "." + row + "." + start.UTC().Format("20060102T15")
}

// Rollup is one hour of one growth series.
type Rollup struct {
	Hour time.Time
	Key  string // "server/<boot>/<start>/<series>", "child/<pid>/<series>" or "tool/<series>"
	// Name is a child's stream, or "thumbnailer". It is beside the key and
	// never in it: a child sampled while the API is down has no stream name.
	Name             string
	Min, Median, Max float64
	N                int
}

// Record is one line of the ledger, {"k":"sample",…}. Kind says which of
// the fields is set: "sample", "snapshot", "progress", "event", "window",
// "scan", "console", "mark", "finding" or "guard".
type Record struct {
	Kind     string      `json:"k"`
	Sample   *Sample     `json:",omitempty"`
	Snapshot *Snapshot   `json:",omitempty"`
	Progress *Progress   `json:",omitempty"`
	Event    *Event      `json:",omitempty"`
	Window   *Window     `json:",omitempty"`
	Scan     *Scan       `json:",omitempty"`
	Console  *ConsoleTab `json:",omitempty"`
	Mark     *Mark       `json:",omitempty"`
	Finding  *Finding    `json:",omitempty"`
	Guard    *GuardHit   `json:",omitempty"`
}

// Time is the At of the record's one field, and the zero time for a record
// with none.
func (r Record) Time() time.Time {
	switch {
	case r.Sample != nil:
		return r.Sample.At
	case r.Snapshot != nil:
		return r.Snapshot.At
	case r.Progress != nil:
		return r.Progress.At
	case r.Event != nil:
		return r.Event.At
	case r.Window != nil:
		return r.Window.At
	case r.Scan != nil:
		return r.Scan.At
	case r.Console != nil:
		return r.Console.At
	case r.Mark != nil:
		return r.Mark.At
	case r.Finding != nil:
		return r.Finding.At
	case r.Guard != nil:
		return r.Guard.At
	}
	return time.Time{}
}
