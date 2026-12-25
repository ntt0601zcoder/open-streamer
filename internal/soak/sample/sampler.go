package sample

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// Options are what a Sampler reads, and how.
type Options struct {
	API    string       // "http://127.0.0.1:28081"
	User   soak.User    // the viewer: every read but one
	Editor soak.User    // of GET /api/v1/config alone, which is an editor's
	HTTP   *http.Client // of the heartbeats, with at least 8 idle connections kept per host; nil: a client of the sampler's own

	// Timeout bounds each read, and a journal is read in parts that fit it.
	// A Take has two stages, so with 3.5 s it is over within 8 s, whatever
	// hangs; that is what 0 gives.
	Timeout time.Duration

	Proc     string // "" is /proc
	Sys      string // the power supplies are read below it; "" is /sys
	DiskPath string // a path in the file system whose free space counts: the server's state directory; "" is none

	// Unit is the server's systemd unit, of the user's manager with
	// UserUnit. Without one the server's PID comes from PID, and no journal
	// is read.
	Unit     string
	UserUnit bool
	PID      func(ctx context.Context) (int, error)
	ToolUnit string // ossoak's own user unit, whose journal Scan reads too; "" is none

	// Exec runs a program of the host and returns its standard output; nil
	// runs it.
	Exec     func(ctx context.Context, name string, args ...string) ([]byte, error)
	NVENC    bool             // read the count of the encoder's sessions
	Now      func() time.Time // the wall clock; nil is time.Now
	StateDir string           // where the cursors of the journals are kept
	Since    time.Time        // a journal with no cursor there is read from this time on; zero: from its oldest entry
	Guard    *soak.Guard      // what Scan searches with
}

// Sampler takes the readings of one server. Take, Snapshot and Scan may run
// at the same time, but no two Takes.
type Sampler struct {
	o Options

	// once is of the reads that no heartbeat makes. It closes its
	// connections, so that the server holds the same few of the soak at
	// every heartbeat: an idle one is an FD and a goroutine of the server.
	once *http.Client

	last   cpuTimes  // of /proc/stat at the Take before
	minute time.Time // of the last reads that are made once a minute

	mu    sync.Mutex
	start time.Time // of the process: the last Take's, or when New ran
}

// New returns a sampler. It reads nothing yet.
func New(o Options) *Sampler {
	if o.Proc == "" {
		o.Proc = "/proc"
	}
	if o.Sys == "" {
		o.Sys = "/sys"
	}
	if o.Timeout <= 0 {
		o.Timeout = 3500 * time.Millisecond
	}
	if o.Exec == nil {
		o.Exec = runProgram
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.HTTP == nil {
		// The default of 2 would close and dial connections at every beat.
		o.HTTP = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 8}}
	}
	once := *o.HTTP
	if once.Transport == nil {
		once.Transport = http.DefaultTransport
	}
	if tr, ok := once.Transport.(*http.Transport); ok {
		tr = tr.Clone()
		tr.DisableKeepAlives = true
		once.Transport = tr
	}
	return &Sampler{o: o, once: &once, start: time.Now()}
}

// Take takes one heartbeat. It never fails: a read that does leaves its
// fields zero, or at the value that says so, and sets its category. start is
// when this process began, a time.Now() of its own: one read back from a
// record has no monotonic reading, so no suspend would ever show in Skew.
//
// /metrics is read first and alone, since every other request of the
// sampler is a goroutine of the server too.
func (s *Sampler) Take(ctx context.Context, start time.Time) soak.Sample {
	now, mono := s.o.Now(), time.Since(start)
	s.mu.Lock()
	s.start = start
	s.mu.Unlock()
	out := soak.Sample{
		At: wall(now), Mono: int64(mono), NVENC: -1,
		// Without their monotonic readings, so by the wall clock.
		Skew: (now.Round(0).Sub(start.Round(0)) - mono).Seconds(),
	}
	s.takeMetrics(ctx, &out)

	// Each reads fields of out that no other does.
	var wg sync.WaitGroup
	three := newLineup(3)
	var statusErr, sessionsErr, serverErr, hostErr, diskErr error
	ntp := -1
	wg.Go(func() { out.Healthz = s.healthz(ctx, three) })
	wg.Go(func() { out.Streams, statusErr = s.status(ctx, three) })
	wg.Go(func() { out.Sessions, sessionsErr = s.sessions(ctx, three) })
	wg.Go(func() { out.Server, out.NRestarts, out.Children, serverErr = s.processes(ctx) })
	wg.Go(func() { out.Boot, out.Host, hostErr = s.host() })
	if s.o.DiskPath != "" {
		wg.Go(func() { out.DiskFree, diskErr = diskFree(s.o.DiskPath) })
	}
	wg.Go(func() { out.Tool = ReadTool("/proc") })
	if s.o.Unit != "" {
		wg.Go(func() { out.LogBytes, out.LogSuppressed, out.JournalErr = s.journalSize(ctx) })
	}
	if s.minuteDue(now) {
		wg.Go(func() { ntp = s.ntp(ctx) })
		if s.o.NVENC {
			wg.Go(func() { out.NVENC = s.nvencSessions(ctx) })
		}
	}
	wg.Wait()

	out.Host.NTP = ntp
	nameChildren(out.Children, out.Streams)
	out.APIErr = firstCategory(statusErr, sessionsErr)
	out.ProcErr = firstCategory(serverErr, hostErr, diskErr)
	return out
}

// Snapshot reads every series of /metrics.
func (s *Sampler) Snapshot(ctx context.Context) (soak.Snapshot, error) {
	now := s.o.Now()
	s.mu.Lock()
	mono := time.Since(s.start)
	s.mu.Unlock()
	m, _, err := s.metrics(ctx, s.once, nil)
	if err != nil {
		return soak.Snapshot{}, err
	}
	return soak.Snapshot{At: wall(now), Mono: int64(mono), Metrics: m}, nil
}

// minuteDue reports whether the Take at now is the first of its wall-clock
// minute. A heartbeat belongs to the minute of its place in the grid, which
// it may miss by a little either way; counting the time since the last read
// instead would drop a minute now and then.
func (s *Sampler) minuteDue(now time.Time) bool {
	m := now.Round(soak.SampleEvery).Truncate(time.Minute)
	if m.Equal(s.minute) {
		return false
	}
	s.minute = m
	return true
}

// wall is t as a record holds it.
func wall(t time.Time) time.Time { return t.Round(0).UTC() }

// firstCategory is the category of the first error.
func firstCategory(errs ...error) string {
	for _, err := range errs {
		if err != nil {
			return Category(err)
		}
	}
	return ""
}
