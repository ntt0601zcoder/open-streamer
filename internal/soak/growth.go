package soak

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Growth is how one series of a process grew over the process's life.
type Growth struct {
	Base   float64   // the median of the hourly minima of [WarmUp, WarmUp+Baseline)
	Days   []float64 // by the day of the life, the median of its hourly minima less Base
	Rising int       // the run of days, up to the last, each above the one before
}

const (
	growthWarm = int(WarmUp / time.Hour)
	growthBase = growthWarm + int(Baseline/time.Hour)
	// growthLife is how many hours a process must have lived to be judged.
	growthLife = growthBase + 24
	// growthDayMin is how many hours make a day: the median of fewer would
	// be that of a time of the day, so a last day waits until it has them.
	growthDayMin = 12

	growthMiB = 1 << 20
)

// GrowthOf is the growth of one key's rollups, which are in the order of
// their hours; start is when its process started. The hours of the life are
// the whole hours that were read, so an hour in which the host slept or the
// read failed belongs to no day, as it adds nothing to an uptime. A life
// that ends before its baseline gives the zero value.
func GrowthOf(hourly []Rollup, start time.Time) Growth {
	low := growthMinima(hourly, start)
	if len(low) < growthBase {
		return Growth{}
	}
	g := Growth{Base: growthMedian(low[growthWarm:growthBase])}
	for day := range slices.Chunk(low, 24) {
		if len(day) >= growthDayMin {
			g.Days = append(g.Days, growthMedian(day)-g.Base)
		}
	}
	for i := len(g.Days) - 1; i > 0 && g.Days[i] > g.Days[i-1]; i-- {
		g.Rising++
	}
	return g
}

// growthMinima are the minima of the hours that began in the life of a
// process. The hour it started in is none: it is not whole, and may hold
// what another process of the same PID left.
func growthMinima(hourly []Rollup, start time.Time) []float64 {
	out := make([]float64, 0, len(hourly))
	for _, h := range hourly {
		if !h.Hour.Before(start) {
			out = append(out, h.Min)
		}
	}
	return out
}

// growthMedian is the median of v, which is not empty.
func growthMedian(v []float64) float64 {
	v = slices.Sorted(slices.Values(v))
	return (v[(len(v)-1)/2] + v[len(v)/2]) / 2
}

// growthKind is one growth series of a process, and the bound on it.
type growthKind struct {
	child   bool   // of a transcoder child, else of the server
	series  string // the last part of its rollups' key
	bound   string
	row     string // of its findings; a child's have its name
	percent bool   // the bound is on the days as a percentage of the base
}

// The rows of the server's growth: what is read of the process, and what is
// read of its metrics. The verdict asks for the bounds of the first.
const (
	growthProcess = "process"
	growthSeries  = "series"
)

var growthKinds = []growthKind{
	{series: "rss", bound: "rss-growth", row: growthProcess},
	{series: "heap", bound: "heap-growth", row: growthProcess},
	{series: "goroutines", bound: "goroutine-growth", row: growthProcess},
	{series: "fds", bound: "fd-growth", row: growthProcess},
	{series: "threads", bound: "thread-growth", row: growthProcess},
	{series: "cpu", bound: "cpu-growth", row: growthProcess},
	{series: "hub-subscribers", bound: "hub-subscriber-growth", row: growthSeries},
	{series: "series", bound: "series-growth", row: growthSeries, percent: true},
	{child: true, series: "rss", bound: "child-rss-growth"},
	{child: true, series: "cpu", bound: "child-cpu-growth"},
	{child: true, series: "threads", bound: "child-thread-growth"},
}

// growthRate is an open hour of heartbeat time of a CPU counter.
type growthRate struct {
	From    time.Time
	Elapsed time.Duration
	CPU     float64 // seconds
	N       int
}

// add counts a rise of the counter over a time that began at from. When that
// fills the hour it returns the hour's cores, and opens the next.
func (r *growthRate) add(from time.Time, elapsed time.Duration, rise float64) (hour growthRate, cores float64, full bool) {
	if r.N == 0 {
		r.From = from
	}
	r.Elapsed += elapsed
	r.CPU += rise
	r.N++
	if r.Elapsed < time.Hour {
		return growthRate{}, 0, false
	}
	hour, *r = *r, growthRate{}
	return hour, hour.CPU / hour.Elapsed.Seconds(), true
}

// growthProc is the life of one process, as the heartbeats saw it: it starts
// at the first of them, since a sample has the process's start in seconds
// since the host's boot and no wall time of that.
type growthProc struct {
	Key           string // its rollups' key, without the series
	Child         bool
	Boot          string
	Start         float64
	Name          string    // of a child: the last stream its samples named, else "thumbnailer"
	From, To      time.Time // the first and the last heartbeat that read it
	FromDay, Day  int       // their counted days
	First, Latest Proc
	Rate          growthRate
	Hours         map[string][]Rollup  // by the series
	Forgotten     int                  // how many hours of its life forget dropped
	Since         map[string]time.Time // when what holds was first graded: by growthKind.bound, its trend-days by "trend " and that
}

// growth is the growth of one series, in the unit of its bound, and the
// hours it was read from: growthLife of them make a life that is judged.
func (p *growthProc) growth(k growthKind) (g Growth, hours int) {
	g = GrowthOf(p.Hours[k.series], p.From)
	if k.percent && g.Base > 0 {
		for i := range g.Days {
			g.Days[i] *= 100 / g.Base
		}
	}
	return g, len(growthMinima(p.Hours[k.series], p.From))
}

// hold files a finding of an aggregate, which starts at the record that
// first graded it and goes on for as long as each grading gives a severity.
func (p *growthProc) hold(e judgeEnv, key, bound, row string, at time.Time, value float64, sev Severity) {
	if sev == SeverityNone {
		delete(p.Since, key)
		return
	}
	if _, ok := p.Since[key]; !ok {
		if p.Since == nil {
			p.Since = map[string]time.Time{}
		}
		p.Since[key] = at
	}
	e.fileAs(bound, row, p.Since[key], value, sev)
}

// grade judges one series after its hour closed, at the time of the record
// that closed it.
func (p *growthProc) grade(e judgeEnv, k growthKind, at time.Time) {
	g, hours := p.growth(k)
	if hours < growthLife {
		return
	}
	bound, _ := BoundByID(k.bound)
	row, trendRow := k.row, k.bound
	if k.child {
		row, trendRow = p.Name, k.bound+"."+p.Name
	}
	largest := slices.Max(g.Days)
	p.hold(e, k.bound, k.bound, row, at, largest, bound.Grade(largest))

	trend, _ := BoundByID("trend-days")
	sev, last := SeverityNone, g.Days[len(g.Days)-1]
	if float64(g.Rising) >= trend.S2 {
		switch {
		case last >= bound.S2:
			sev = S1
		case last >= bound.S2/4:
			sev = S2
		}
	}
	p.hold(e, "trend "+k.bound, trend.ID, trendRow, at, float64(g.Rising), sev)
}

// growthDay is what the budgets of one counted day read.
type growthDay struct {
	Day            int
	CPU            float64 // seconds of the server and its children
	Elapsed        time.Duration
	PeakCores      float64 // of a whole hour that ended in the day
	RSS, Swap, Mem uint64  // the peaks of their sums
}

// growthState is the state of the growth machine.
type growthState struct {
	Roller *Roller
	Procs  []*growthProc // in the order they were first seen
	Days   []growthDay

	// Of the last heartbeat that read the processes.
	At      time.Time
	Beat    time.Duration // the heartbeat time
	Pauses  int
	LastDay int // of a report

	Rate     growthRate // of the server and its children together
	CPUSince time.Time  // when the cpu that holds was first graded
}

// growthMachine judges the growth of the server and of its children, and
// their CPU.
type growthMachine struct{ s growthState }

// growthMachines are the machines of Task 11g: the growth bounds and the CPU.
func growthMachines(Plan) []machine {
	return []machine{&growthMachine{s: growthState{Roller: NewRoller()}}}
}

func (m *growthMachine) name() string { return "growth" }

func (m *growthMachine) state() any { return &m.s }

// clockStart ends what holds: a bound that is still reached is graded again
// within the hour, and that finding counts.
func (m *growthMachine) clockStart(e judgeEnv, _ time.Time) {
	for _, p := range m.s.Procs {
		p.Since = nil
	}
	m.s.CPUSince, m.s.Rate = time.Time{}, growthRate{}
	c := e.clock()
	m.s.Beat, m.s.Pauses = heartbeatTime(c), len(c.Pauses)
}

// feed reads the heartbeats that read the processes. Without its Start a
// server has no life that a value could belong to.
func (m *growthMachine) feed(e judgeEnv, r Record) {
	s := r.Sample
	if s == nil || s.ProcErr != "" || s.Server.PID <= 0 || s.Server.Start <= 0 {
		return
	}
	c := e.clock()
	_, day := countedBlock(c)
	// The CPU of a pause is in no hour, as its time is not.
	before, beat := m.s.At, heartbeatTime(c)
	elapsed, counted := max(beat-m.s.Beat, 0), !m.s.At.IsZero() && len(c.Pauses) == m.s.Pauses
	m.s.At, m.s.Beat, m.s.Pauses = s.At, beat, len(c.Pauses)
	_, m.s.LastDay = countedBlocks(c)

	spent, rss, swap := 0.0, uint64(0), uint64(0)
	read := func(key string, child bool, p Proc) *growthProc {
		proc := m.proc(key, child, s, p, day)
		if counted && proc.To.Before(s.At) { // a new process has one reading, and no rise yet
			rise := max(p.CPU-proc.Latest.CPU, 0)
			spent += rise
			if hour, cores, full := proc.Rate.add(proc.To, elapsed, rise); full {
				v := 100 * cores
				m.close(e, Rollup{Hour: hour.From, Key: key + "/cpu", Min: v, Median: v, Max: v, N: hour.N}, s.At)
			}
		}
		proc.To, proc.Day, proc.Latest = s.At, day, p
		rss += p.RSS
		swap += p.Swap
		m.add(e, key+"/rss", s.At, float64(p.Mem())/growthMiB)
		m.add(e, key+"/threads", s.At, float64(p.Threads))
		return proc
	}
	seen := len(m.s.Procs)
	server := read("server/"+s.Boot+"/"+strconv.FormatFloat(s.Server.Start, 'g', -1, 64), false, s.Server)
	m.metrics(e, server.Key, s)
	for _, p := range s.Children {
		read("child/"+strconv.Itoa(p.PID), true, p)
	}
	if len(m.s.Procs) > seen {
		m.forget(s.At)
	}
	m.budget(day, elapsed, counted, spent, rss, swap)
	if !counted {
		return
	}
	if _, cores, full := m.s.Rate.add(before, elapsed, spent); full {
		d := &m.s.Days[len(m.s.Days)-1]
		d.PeakCores = max(d.PeakCores, cores)
		m.cpu(e, s.At, cores)
	}
}

// proc is the process of a reading, which opens its life when it is new: a
// PID that comes again is another child.
func (m *growthMachine) proc(key string, child bool, s *Sample, p Proc, day int) *growthProc {
	for _, q := range slices.Backward(m.s.Procs) {
		if q.Key == key && q.Boot == s.Boot && q.Start == p.Start {
			if child && p.Name != "" && p.Name != "thumbnailer" {
				q.Name = p.Name
			}
			return q
		}
	}
	q := &growthProc{Key: key, Child: child, Boot: s.Boot, Start: p.Start, From: s.At, To: s.At, FromDay: day, Day: day, First: p, Latest: p}
	if child {
		q.Name = cmp.Or(p.Name, "thumbnailer")
	}
	m.s.Procs = append(m.s.Procs, q)
	return q
}

// metrics adds the series that a heartbeat's metrics hold.
func (m *growthMachine) metrics(e judgeEnv, key string, s *Sample) {
	if s.MetricsErr != "" {
		return
	}
	if v, ok := s.Metrics["go_memstats_heap_inuse_bytes"]; ok {
		m.add(e, key+"/heap", s.At, v/growthMiB)
	}
	if v, ok := s.Metrics["go_goroutines"]; ok {
		m.add(e, key+"/goroutines", s.At, v)
	}
	if v, ok := s.Metrics["process_open_fds"]; ok {
		m.add(e, key+"/fds", s.At, v)
	}
	if s.Series > 0 {
		m.add(e, key+"/series", s.At, float64(s.Series))
	}
	subscribers, read := 0.0, false
	for k, v := range s.Metrics {
		if family, _, _ := strings.Cut(k, "{"); family == "openstreamer_hub_subscribers" {
			subscribers, read = subscribers+v, true
		}
	}
	if read {
		m.add(e, key+"/hub-subscribers", s.At, subscribers)
	}
}

// add adds a value of a series, and judges the hours that it closed.
func (m *growthMachine) add(e judgeEnv, key string, at time.Time, v float64) {
	for _, hour := range m.s.Roller.Add(key, at, v) {
		m.close(e, hour, at)
	}
}

// close keeps a closed hour with the last process of its key, and judges it.
func (m *growthMachine) close(e judgeEnv, hour Rollup, at time.Time) {
	i := strings.LastIndexByte(hour.Key, '/')
	for _, p := range slices.Backward(m.s.Procs) {
		if p.Key != hour.Key[:i] {
			continue
		}
		hour.Name = p.Name
		if p.Hours == nil {
			p.Hours = map[string][]Rollup{}
		}
		series := hour.Key[i+1:]
		p.Hours[series] = append(p.Hours[series], hour)
		for _, k := range growthKinds {
			if k.child == p.Child && k.series == series {
				p.grade(e, k, at)
			}
		}
		return
	}
}

// forget drops the hours of the children that ended too young to be judged:
// a rebuild makes a child, and a week has some two hundred of them. Their
// number stays, for the report.
func (m *growthMachine) forget(at time.Time) {
	for _, p := range m.s.Procs {
		if p.Child && at.Sub(p.To) > time.Hour && len(p.Hours["rss"]) < growthLife {
			p.Forgotten += len(growthMinima(p.Hours["rss"], p.From))
			p.Hours = nil
		}
	}
}

// budget adds a heartbeat to its day.
func (m *growthMachine) budget(day int, elapsed time.Duration, counted bool, spent float64, rss, swap uint64) {
	if n := len(m.s.Days); n == 0 || m.s.Days[n-1].Day != day {
		m.s.Days = append(m.s.Days, growthDay{Day: day})
	}
	d := &m.s.Days[len(m.s.Days)-1]
	if counted {
		d.CPU += spent
		d.Elapsed += elapsed
	}
	d.RSS, d.Swap, d.Mem = max(d.RSS, rss), max(d.Swap, swap), max(d.Mem, rss+swap)
}

// cpu grades an hour of the server and its children together.
func (m *growthMachine) cpu(e judgeEnv, at time.Time, cores float64) {
	bound, _ := BoundByID("cpu")
	if bound.Grade(cores) == SeverityNone {
		m.s.CPUSince = time.Time{}
		return
	}
	if m.s.CPUSince.IsZero() {
		m.s.CPUSince = at
	}
	e.file(bound.ID, growthProcess, m.s.CPUSince, cores)
}

// grown are the bounds on the server's process that were computed for one
// server process, which makes the machine the judge's grower.
func (m *growthMachine) grown(boot string, start float64) []string {
	var out []string
	for _, p := range m.s.Procs {
		if p.Child || p.Boot != boot || p.Start != start {
			continue
		}
		for _, k := range growthKinds {
			if k.child || k.row != growthProcess {
				continue
			}
			if _, hours := p.growth(k); hours >= growthLife {
				out = append(out, k.bound)
			}
		}
	}
	slices.Sort(out)
	return out
}

// tables are the growth of the processes that lived in a day, as of now, and
// the day's budgets. The last day of the report has what is kept under a
// later one.
func (m *growthMachine) tables(day int) []Table {
	in := func(from, to int) bool { return to >= day && (from <= day || day == m.s.LastDay) }
	server := Table{
		Title: "Growth of the server",
		Head:  []string{"Boot", "Start (s)", "Bound", "Hours", "Base", "Largest day", "Last day", "Days rising"},
	}
	children := Table{
		Title: "Growth of the children",
		Head: []string{
			"Child", "PID", "Hours", "First RSS (MiB)", "Last RSS (MiB)", "First swap (MiB)", "Last swap (MiB)",
			"First FD table", "Last FD table", "RSS and swap growth (MiB)", "CPU growth (% of a core)", "Thread growth",
		},
	}
	for _, p := range m.s.Procs {
		if !in(p.FromDay, p.Day) {
			continue
		}
		row := []string{
			p.Name, strconv.Itoa(p.Latest.PID), strconv.Itoa(p.Forgotten + len(growthMinima(p.Hours["rss"], p.From))),
			growthMem(p.First.RSS), growthMem(p.Latest.RSS), growthMem(p.First.Swap), growthMem(p.Latest.Swap),
			strconv.Itoa(p.First.FDSize), strconv.Itoa(p.Latest.FDSize),
		}
		for _, k := range growthKinds {
			if k.child != p.Child {
				continue
			}
			g, hours := p.growth(k)
			base, largest, last, rising := "-", "-", "-", "-"
			if hours >= growthBase {
				base = growthNumber(g.Base)
			}
			if hours >= growthLife {
				largest, last, rising = growthNumber(slices.Max(g.Days)), growthNumber(g.Days[len(g.Days)-1]), strconv.Itoa(g.Rising)
			}
			row = append(row, largest)
			if !p.Child {
				server.Rows = append(server.Rows, []string{
					p.Boot, strconv.FormatFloat(p.Start, 'f', -1, 64), k.bound,
					strconv.Itoa(hours), base, largest, last, rising,
				})
			}
		}
		if p.Child {
			children.Rows = append(children.Rows, row)
		}
	}

	budget := Table{
		Title: "CPU and memory",
		Head: []string{
			"Mean CPU (cores)", "Highest hour (cores)", "CPU bound (cores)",
			"Peak RSS (MiB)", "Peak swap (MiB)", "Peak RSS and swap (MiB)", "Memory budget (MiB)",
		},
	}
	var sum growthDay
	for _, d := range m.s.Days {
		if in(d.Day, d.Day) {
			sum.CPU += d.CPU
			sum.Elapsed += d.Elapsed
			sum.PeakCores = max(sum.PeakCores, d.PeakCores)
			sum.RSS, sum.Swap, sum.Mem = max(sum.RSS, d.RSS), max(sum.Swap, d.Swap), max(sum.Mem, d.Mem)
		}
	}
	if sum.Mem > 0 {
		mean, highest := "-", "-"
		if sum.Elapsed > 0 {
			mean = growthNumber(sum.CPU / sum.Elapsed.Seconds())
		}
		if sum.PeakCores > 0 {
			highest = growthNumber(sum.PeakCores)
		}
		bound, _ := BoundByID("cpu")
		budget.Rows = [][]string{{
			mean, highest, growthNumber(bound.S2),
			growthMem(sum.RSS), growthMem(sum.Swap), growthMem(sum.Mem), growthMem(MemBudget),
		}}
	}
	return []Table{server, children, budget}
}

// growthNumber writes a number of a table.
func growthNumber(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }

// growthMem writes bytes as whole MiB.
func growthMem(b uint64) string { return strconv.FormatUint(b/growthMiB, 10) }
