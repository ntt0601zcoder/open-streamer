package soak

import (
	"maps"
	"slices"
	"strconv"
	"time"
)

// Span is a time that the clock did not count, and why: "gap", "suspend",
// "reboot" or "resume".
type Span struct {
	From, To time.Time
	Why      string
}

// Clock is what the clock of a run shows.
type Clock struct {
	Version string
	Start   time.Time // the run's clock-start; zero before it, while Counted runs from the run-start
	// Counted is the heartbeat time without the starved minutes, and Starved
	// is those: both start again at the clock-start. Paused is in neither,
	// and like Pauses and LongestUptime it is of the whole run. LongestUptime
	// is the longest life of one server process, in heartbeat time.
	Counted, LongestUptime, Paused, Starved time.Duration
	// The process of LongestUptime: its Boot and its Server.Start.
	LongestBoot  string
	LongestStart float64
	Pauses       []Span
	Stopped      bool
	StoppedBy    []string // the IDs of the findings that stop it, and "stop-clock" for the mark
	Done         bool
}

const (
	// A host is busy at this share of its CPU, and short of memory below
	// this many bytes.
	clockBusy   = 0.95
	clockMemLow = 512 << 20

	// clockMinute is the time before a heartbeat over which the CPU of the
	// server and its children is read, to tell whether they are what keeps
	// the host busy.
	clockMinute = time.Minute

	// clockStopMark stands in StoppedBy for a stop-clock mark.
	clockStopMark = "stop-clock"
)

// ClockState is the clock while it is fed. Its JSON is part of the judge's
// checkpoint, and its fields are exported for that alone. The zero value has
// read nothing.
type ClockState struct {
	Shown   Clock      // without Stopped and Done, which Result adds
	Last    *clockBeat // the last heartbeat
	Resumed bool       // a resume mark came after Last
	Started bool       // a clock-start mark came after Last
	Life    clockLife
	// Own are the readings of the server and its children of the last
	// minute, oldest first, and CPU the last counter that each process
	// showed in it; none of either is from before a pause.
	Own []clockOwn
	CPU map[string]clockCPU
}

// clockBeat is what the clock compares of two heartbeats.
type clockBeat struct {
	At   time.Time
	Mono int64
	Boot string // the last one known, "" when none is
}

// clockLife is the life of one server process.
type clockLife struct {
	Boot   string
	Start  float64
	Read   *clockBeat // the last heartbeat that read it; nil after a pause
	Uptime time.Duration
}

// clockOwn is one reading of the server and its children.
type clockOwn struct {
	Mono        int64
	CPU         float64 // seconds, from any zero: only differences count
	Server, All uint64  // the memory of the server, and of it and its children, bytes
}

// clockCPU is the CPU counter of one process, in seconds.
type clockCPU struct {
	Mono int64
	CPU  float64
}

// NewClockState returns a clock that has read nothing.
func NewClockState() *ClockState { return &ClockState{} }

// Feed reads the heartbeats and the marks, and skips every other record. A
// run-start starts everything again, a clock-start the counted and the
// starved time. A resume mark opens a pause from the last heartbeat, which
// the next one closes. A stop-clock mark stops the clock until the next
// clock-start.
func (c *ClockState) Feed(r Record) {
	switch {
	case r.Sample != nil:
		c.beat(r.Sample)
	case r.Mark != nil:
		c.mark(r.Mark)
	}
}

func (c *ClockState) mark(m *Mark) {
	switch m.Kind {
	case "run-start":
		*c = ClockState{}
	case "resume":
		c.Resumed = true
	case "clock-start":
		c.Shown.Start, c.Shown.Counted, c.Shown.Starved = m.At, 0, 0
		c.Started = true
		c.Unstop(clockStopMark)
	case "stop-clock":
		c.Stop(clockStopMark)
	}
	if m.Version != "" {
		c.Shown.Version = m.Version
	}
}

// beat reads a heartbeat: the time since the one before is counted, starved
// or paused.
func (c *ClockState) beat(s *Sample) {
	prev, cur := c.Last, clockBeat{At: s.At, Mono: s.Mono, Boot: s.Boot}
	resumed, started := c.Resumed, c.Started
	if prev != nil && cur.Boot == "" { // unread: the next one read tells whether it is another
		cur.Boot = prev.Boot
	}
	c.Last, c.Resumed, c.Started = &cur, false, false

	var why string
	var ran time.Duration // the heartbeat time of the step
	if prev != nil {
		why, ran = clockStep(*prev, cur, resumed)
	}
	if why != "" {
		c.Shown.Pauses = append(c.Shown.Pauses, Span{From: prev.At, To: cur.At, Why: why})
		c.Shown.Paused += max(0, cur.At.Sub(prev.At)-ran) // the wall clock may have been set back
		c.Life.Read, c.Own, c.CPU = nil, nil, nil
	}
	c.readProcesses(s, cur)
	if started { // only what lies after the mark
		ran = max(0, min(ran, cur.At.Sub(c.Shown.Start)))
	}
	if c.starved(s.Host) {
		c.Shown.Starved += ran
	} else {
		c.Shown.Counted += ran
	}
}

// clockStep is the pause between two heartbeats in a row, "" for none, and
// how much of the time between them is heartbeat time. A resume mark between
// them is a pause, which a new boot explains better. Of a suspend, the time
// that ossoak was awake is heartbeat time, unless it is a gap by itself.
func clockStep(prev, cur clockBeat, resumed bool) (why string, ran time.Duration) {
	ran = time.Duration(cur.Mono - prev.Mono)
	why = clockPause(prev, cur)
	if resumed && why != "reboot" {
		why = "resume"
	}
	if why != "" && (why != "suspend" || ran < 0 || ran > GapPause) {
		ran = 0
	}
	return why, ran
}

// readProcesses reads the server and its children of a heartbeat, when they
// were read: the uptime of the server, and what they take of the host.
func (c *ClockState) readProcesses(s *Sample, cur clockBeat) {
	old := func(mono int64) bool { return cur.Mono-mono > int64(clockMinute) }
	c.Own = slices.DeleteFunc(c.Own, func(o clockOwn) bool { return old(o.Mono) })
	maps.DeleteFunc(c.CPU, func(_ string, p clockCPU) bool { return old(p.Mono) })
	if s.ProcErr != "" || s.Server.Start <= 0 {
		return
	}

	if c.Life.Boot != cur.Boot || c.Life.Start != s.Server.Start {
		c.Life = clockLife{Boot: cur.Boot, Start: s.Server.Start}
	}
	if c.Life.Read != nil && clockPause(*c.Life.Read, cur) == "" {
		c.Life.Uptime += time.Duration(cur.Mono - c.Life.Read.Mono)
	}
	c.Life.Read = &cur
	if c.Life.Uptime > c.Shown.LongestUptime {
		c.Shown.LongestUptime, c.Shown.LongestBoot, c.Shown.LongestStart = c.Life.Uptime, c.Life.Boot, c.Life.Start
	}

	own := clockOwn{Mono: cur.Mono, Server: s.Server.Mem()}
	if n := len(c.Own); n > 0 {
		own.CPU = c.Own[n-1].CPU
	}
	if c.CPU == nil {
		c.CPU = make(map[string]clockCPU, 1+len(s.Children))
	}
	read := func(p Proc) {
		own.All += p.Mem()
		key := strconv.Itoa(p.PID) + "/" + strconv.FormatFloat(p.Start, 'g', -1, 64)
		// A process counts from its first reading on: what it took before is
		// of no known minute. One that a heartbeat leaves out, as a refused
		// one does its children, goes on from where it was.
		if last, ok := c.CPU[key]; ok {
			own.CPU += max(0, p.CPU-last.CPU)
		}
		c.CPU[key] = clockCPU{Mono: cur.Mono, CPU: p.CPU}
	}
	read(s.Server)
	for _, p := range s.Children {
		read(p)
	}
	c.Own = append(c.Own, own)
}

// starved reports whether the host is short of CPU or of memory at the
// heartbeat just read, by a cause that is not the server's own. Each cause is
// held against its own resource: the CPU that the server and its children
// took over the last minute, and the memory they had at its last reading.
// What was not read is not the server's.
func (c *ClockState) starved(h Host) bool {
	if h.CPUBusy >= clockBusy && c.cores() < clockLevel("cpu") {
		return true
	}
	if h.MemAvail == 0 || h.MemAvail >= clockMemLow { // 0: the host was not read
		return false
	}
	if len(c.Own) == 0 {
		return true
	}
	own := c.Own[len(c.Own)-1]
	return float64(own.Server) < clockLevel("rss")*(1<<20) && own.All <= MemBudget
}

// cores is the CPU that the server and its children took over the last
// minute, or over what was read of it; 0 when that is no time.
func (c *ClockState) cores() float64 {
	if len(c.Own) < 2 {
		return 0
	}
	first, last := c.Own[0], c.Own[len(c.Own)-1]
	took := time.Duration(last.Mono - first.Mono).Seconds()
	if took <= 0 {
		return 0
	}
	return (last.CPU - first.CPU) / took
}

// clockLevel is the S2 level of a bound of the table.
func clockLevel(id string) float64 {
	b, _ := BoundByID(id)
	return b.S2
}

// Stop stops the clock for a finding. The time goes on being counted, since
// Unstop takes the stop back.
func (c *ClockState) Stop(findingID string) {
	if at, ok := slices.BinarySearch(c.Shown.StoppedBy, findingID); !ok {
		c.Shown.StoppedBy = slices.Insert(c.Shown.StoppedBy, at, findingID)
	}
}

// Unstop takes a finding back, as if it had never stopped the clock.
func (c *ClockState) Unstop(findingID string) {
	if at, ok := slices.BinarySearch(c.Shown.StoppedBy, findingID); ok {
		c.Shown.StoppedBy = slices.Delete(c.Shown.StoppedBy, at, at+1)
	}
}

// Result is what the clock shows now. The caller owns it.
func (c *ClockState) Result() Clock {
	r := c.Shown
	r.Pauses, r.StoppedBy = slices.Clone(r.Pauses), slices.Clone(r.StoppedBy)
	r.Stopped = len(r.StoppedBy) > 0
	r.Done = !r.Stopped && !r.Start.IsZero() && r.Counted >= ClockLength && r.LongestUptime >= MinUptime
	return r
}

// PauseBetween is the clock's rule for two heartbeats in a row of one ossoak
// process: whether the time between them is a pause, and why: "gap",
// "suspend" or "reboot". Across a resume mark it says nothing, since Mono
// starts again there: the mark itself is the pause. A Boot of "" was not read,
// which is no reboot.
func PauseBetween(prev, cur Sample) (why string, paused bool) {
	why = clockPause(
		clockBeat{At: prev.At, Mono: prev.Mono, Boot: prev.Boot},
		clockBeat{At: cur.At, Mono: cur.Mono, Boot: cur.Boot},
	)
	return why, why != ""
}

// clockPause is PauseBetween, "" for no pause.
func clockPause(prev, cur clockBeat) string {
	wall, mono := cur.At.Sub(prev.At), time.Duration(cur.Mono-prev.Mono)
	switch {
	case prev.Boot != "" && cur.Boot != "" && cur.Boot != prev.Boot:
		return "reboot"
	case wall-mono > SuspendSkew:
		return "suspend"
	case max(wall, mono) > GapPause: // the wall clock may have been set back
		return "gap"
	}
	return ""
}
