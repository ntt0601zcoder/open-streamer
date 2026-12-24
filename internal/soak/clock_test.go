package soak

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// ktBeat is a lean heartbeat i sample periods after t0: one server process
// that reads well and takes 0.4 of a core, on a quiet host.
func ktBeat(i int) Sample {
	d := time.Duration(i) * SampleEvery
	return Sample{
		At: t0.Add(d), Mono: int64(time.Minute + d), Boot: testBoot, Healthz: true,
		Server: Proc{PID: 1000, RSS: 300 * mib, CPU: 0.4 * d.Seconds(), Start: testStart},
		Host:   Host{CPUBusy: 0.4, MemAvail: 6 << 30},
	}
}

// ktFeed feeds the heartbeats of [from, to), each changed by edit when it is
// not nil.
func ktFeed(c *ClockState, from, to int, edit func(i int, s *Sample)) {
	for i := from; i < to; i++ {
		s := ktBeat(i)
		if edit != nil {
			edit(i, &s)
		}
		c.Feed(rec(s))
	}
}

// ktStarted is a clock whose run and whose clock start at t0.
func ktStarted() *ClockState {
	c := NewClockState()
	c.Feed(mark("run-start", t0))
	c.Feed(mark("clock-start", t0))
	return c
}

const (
	ktMinute = int(time.Minute / SampleEvery)
	ktHour   = int(time.Hour / SampleEvery)
)

func TestClockCounts(t *testing.T) {
	c := ktStarted()
	ktFeed(c, 0, 2*ktHour+1, nil)
	r := c.Result()
	require.Equal(t, plan.Version, r.Version)
	require.Equal(t, t0, r.Start)
	require.Equal(t, 2*time.Hour, r.Counted)
	require.Equal(t, 2*time.Hour, r.LongestUptime)
	require.Empty(t, r.Pauses)
	require.Zero(t, r.Paused+r.Starved)

	next := 2*ktHour + 5*ktMinute
	ktFeed(c, next, next+ktMinute+1, nil)
	r = c.Result()
	require.Equal(t, 2*time.Hour+time.Minute, r.Counted)
	require.Equal(t, 5*time.Minute, r.Paused)
	require.Equal(t, []Span{{From: ktBeat(2 * ktHour).At, To: ktBeat(next).At, Why: "gap"}}, r.Pauses)
	require.Equal(t, 2*time.Hour+time.Minute, r.LongestUptime, "the process outlives the pause")

	r.Pauses[0].Why = "changed"
	require.Equal(t, "gap", c.Result().Pauses[0].Why, "the caller owns the result")
}

func TestClockAPIDownIsNotPause(t *testing.T) {
	c := NewClockState()
	c.Feed(mark("clock-start", t0))
	for i := range 360 { // 1 h of heartbeats; minutes 10 to 20 with every read failing
		s := heartbeat(t0.Add(time.Duration(i) * 10 * time.Second))
		if i >= 60 && i < 120 {
			s.Healthz, s.APIErr, s.MetricsErr = false, "timeout", "timeout"
		}
		c.Feed(rec(s))
	}
	r := c.Result()
	require.Empty(t, r.Pauses)
	require.InDelta(t, time.Hour.Seconds(), r.Counted.Seconds(), 10)
}

func TestClockStarvedMinutesNotCounted(t *testing.T) {
	c := ktStarted()
	ktFeed(c, 0, 2*ktHour+1, func(i int, s *Sample) {
		if i > 60*ktMinute && i <= 90*ktMinute {
			s.Host.CPUBusy = 0.97
		}
	})
	r := c.Result()
	require.Equal(t, 90*time.Minute, r.Counted)
	require.Equal(t, 30*time.Minute, r.Starved)
	require.Empty(t, r.Pauses)
	require.Equal(t, 2*time.Hour, r.LongestUptime, "the process ran in the starved minutes")
}

func TestClockStarvedBySoakCounts(t *testing.T) {
	const gib = 1 << 30
	own := func(s *Sample, i int, server, child float64) { // cores
		up := (time.Duration(i) * SampleEvery).Seconds()
		s.Server.CPU = server * up
		s.Children = []Proc{{Name: "abr-sw", PID: 1001, CPU: child * up, Start: testStart + 2, RSS: 400 * mib}}
	}
	for _, tc := range []struct {
		name    string
		starved bool
		edit    func(i int, s *Sample)
	}{
		{"busy by the server and its children", false, func(i int, s *Sample) {
			s.Host.CPUBusy = 0.97
			own(s, i, 1.5, 2)
		}},
		{"busy at the bound", false, func(i int, s *Sample) {
			s.Host.CPUBusy = 0.95
			own(s, i, 1, 2)
		}},
		{"busy at the bound by others", true, func(i int, s *Sample) {
			s.Host.CPUBusy = 0.95
			own(s, i, 0.5, 0.5)
		}},
		{"busy by the server and its children, one heartbeat without them", false, func(i int, s *Sample) {
			s.Host.CPUBusy = 0.97
			own(s, i, 1.5, 2)
			if i == 5*ktMinute { // refused by the ledger
				s.Children = nil
			}
		}},
		{"busy by others", true, func(i int, s *Sample) {
			s.Host.CPUBusy = 0.97
			own(s, i, 0.5, 0.5)
			s.Server.RSS, s.Children[0].RSS = 1*gib, 2*gib
		}},
		{"just under busy", false, func(i int, s *Sample) {
			s.Host.CPUBusy = 0.949
			own(s, i, 0.5, 0.5)
		}},
		{"short of memory by the server", false, func(_ int, s *Sample) {
			s.Host.MemAvail = 400 * mib
			s.Server.RSS, s.Server.Swap = 1536*mib, 614*mib
		}},
		{"short of memory by the server and its children", false, func(i int, s *Sample) {
			s.Host.MemAvail = 400 * mib
			own(s, i, 0.5, 0.5)
			s.Server.RSS, s.Children[0].RSS, s.Children[0].Swap = 100*mib, 3*gib, 2*gib+2*mib
		}},
		{"short of memory by others", true, func(i int, s *Sample) {
			s.Host.MemAvail = 400 * mib
			own(s, i, 0.5, 0.5)
			s.Server.RSS, s.Children[0].RSS = 205*mib, 2867*mib
		}},
		{"both, and only the CPU its own", true, func(i int, s *Sample) {
			s.Host.CPUBusy, s.Host.MemAvail = 0.97, 400*mib
			own(s, i, 1.5, 2)
		}},
		{"both, and only the memory its own", true, func(i int, s *Sample) {
			s.Host.CPUBusy, s.Host.MemAvail = 0.97, 400*mib
			own(s, i, 0.5, 0.5)
			s.Server.RSS = 3 * gib
		}},
		{"busy, and the processes unread", true, func(i int, s *Sample) {
			s.Host.CPUBusy = 0.97
			own(s, i, 1.5, 2)
			s.ProcErr = "timeout"
		}},
		{"short of memory, and the processes unread", true, func(_ int, s *Sample) {
			s.Host.MemAvail = 400 * mib
			s.Server.RSS = 3 * gib
			s.ProcErr = "timeout"
		}},
		{"the host unread", false, func(_ int, s *Sample) { s.Host = Host{NTP: -1} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := ktStarted()
			ktFeed(c, 0, 10*ktMinute+1, tc.edit)
			r := c.Result()
			want := Clock{Counted: 10 * time.Minute}
			if tc.starved {
				want = Clock{Starved: 10 * time.Minute}
			}
			require.Equal(t, want.Counted, r.Counted)
			require.Equal(t, want.Starved, r.Starved)
			require.Empty(t, r.Pauses)
		})
	}
}

// TestClockStarvedOverTheMinute: the server's own CPU is its rise over the
// last minute, whatever one heartbeat shows, and a child counts from its
// first reading only.
func TestClockStarvedOverTheMinute(t *testing.T) {
	c := ktStarted()
	cpu := 0.0
	ktFeed(c, 0, ktHour+1, func(i int, s *Sample) {
		s.Host.CPUBusy = 0.97
		if i%2 == 1 {
			cpu += 64 // 6.4 cores for 10 s, then none: 3.2 over the minute
		}
		s.Server.CPU = cpu
	})
	require.Equal(t, time.Hour, c.Result().Counted)

	c = ktStarted() // two readings at one instant are no rate
	ktFeed(c, 0, 2, func(i int, s *Sample) {
		s.Mono, s.Server.CPU, s.Host.CPUBusy = 0, float64(i), 0.97
	})
	require.False(t, c.starved(Host{CPUBusy: 0.4}))
	require.True(t, c.starved(Host{CPUBusy: 0.97}))

	c = ktStarted()
	ktFeed(c, 0, 10*ktMinute+1, func(i int, s *Sample) {
		s.Host.CPUBusy = 0.97
		if i >= 5*ktMinute { // seen now, with the CPU of a long life
			s.Children = []Proc{{Name: "abr-sw", PID: 1001, CPU: 90000, Start: testStart + 2}}
		}
	})
	require.Zero(t, c.Result().Counted)
}

func TestClockSuspendPauses(t *testing.T) {
	c := ktStarted()
	c.Feed(rec(ktBeat(0)))
	s := ktBeat(60)
	s.Mono = ktBeat(1).Mono
	c.Feed(rec(s))
	r := c.Result()
	require.Equal(t, []Span{{From: t0, To: t0.Add(10 * time.Minute), Why: "suspend"}}, r.Pauses)
	require.Equal(t, 10*time.Second, r.Counted)
	require.Equal(t, 10*time.Minute-10*time.Second, r.Paused)
	require.Zero(t, r.LongestUptime, "a pause adds nothing to an uptime")

	// Awake for longer than a gap besides: none of it counts.
	c = ktStarted()
	c.Feed(rec(ktBeat(0)))
	s.Mono = ktBeat(20).Mono
	c.Feed(rec(s))
	require.Zero(t, c.Result().Counted)
	require.Equal(t, 10*time.Minute, c.Result().Paused)
}

func TestClockRebootPauses(t *testing.T) {
	for _, resumed := range []bool{false, true} { // the resume mark of the new ossoak makes no second pause
		c := ktStarted()
		ktFeed(c, 0, ktHour+1, nil)
		at := t0.Add(time.Hour + 3*time.Minute)
		if resumed {
			c.Feed(mark("resume", at.Add(-time.Second)))
		}
		for i := range 30*ktMinute + 1 {
			s := ktBeat(ktHour + 3*ktMinute + i)
			s.Boot, s.Mono, s.Server.Start, s.Server.CPU = "ffffffff", int64(i)*int64(SampleEvery), 40, float64(i)
			c.Feed(rec(s))
		}
		r := c.Result()
		require.Equal(t, []Span{{From: t0.Add(time.Hour), To: at, Why: "reboot"}}, r.Pauses)
		require.Equal(t, 90*time.Minute, r.Counted)
		require.Equal(t, 3*time.Minute, r.Paused)
		require.Equal(t, time.Hour, r.LongestUptime)
		require.Equal(t, testBoot, r.LongestBoot)
		require.Equal(t, testStart, r.LongestStart)
	}
}

// TestClockBootUnread: a boot ID that could not be read is no reboot, and does
// not hide one.
func TestClockBootUnread(t *testing.T) {
	for _, procErr := range []string{"", "io"} { // of the unread heartbeat
		c := ktStarted()
		ktFeed(c, 0, ktHour+1, func(i int, s *Sample) {
			if i == 30*ktMinute {
				s.Boot, s.ProcErr = "", procErr
			}
		})
		r := c.Result()
		require.Empty(t, r.Pauses)
		require.Equal(t, time.Hour, r.Counted)
		require.Equal(t, time.Hour, r.LongestUptime)
		require.Equal(t, testBoot, r.LongestBoot)
	}

	c := ktStarted() // a new process, first seen by the unread heartbeat
	ktFeed(c, 0, ktHour+1, func(i int, s *Sample) {
		if i >= 20*ktMinute {
			s.Server.Start++
		}
		if i == 20*ktMinute {
			s.Boot = ""
		}
	})
	require.Equal(t, 40*time.Minute, c.Result().LongestUptime)
	require.Equal(t, testBoot, c.Result().LongestBoot)

	c = ktStarted()
	ktFeed(c, 0, 5, func(i int, s *Sample) {
		switch {
		case i == 2 || i == 3:
			s.Boot, s.ProcErr = "", "io"
		case i > 3:
			s.Boot = "ffffffff"
		}
	})
	require.Equal(t, []Span{{From: ktBeat(3).At, To: ktBeat(4).At, Why: "reboot"}}, c.Result().Pauses)
}

// TestClockPauseForgets: nothing read before a pause is compared with what is
// read after it.
func TestClockPauseForgets(t *testing.T) {
	// The server keeps the host busy, before a resume and after it.
	c := ktStarted()
	busy := func(i int, s *Sample) { s.Host.CPUBusy, s.Server.CPU = 0.97, float64(i)*35 }
	ktFeed(c, 0, ktHour+1, busy)
	c.Feed(mark("resume", ktBeat(ktHour).At.Add(5*time.Second)))
	ktFeed(c, ktHour+1, 2*ktHour+2, func(i int, s *Sample) {
		busy(i, s)
		s.Mono = int64(i-ktHour) * int64(SampleEvery)
	})
	require.Equal(t, 2*time.Hour, c.Result().Counted)
	require.Zero(t, c.Result().Starved)

	// Mono starts again close to where it was, which looks like no pause.
	c = ktStarted()
	ktFeed(c, 0, 1, nil)
	c.Feed(mark("resume", ktBeat(0).At.Add(5*time.Second)))
	ktFeed(c, 1, 2, nil)
	require.Len(t, c.Result().Pauses, 1)
	require.Zero(t, c.Result().LongestUptime)

	// A child that is back only after the first heartbeat of a resume took
	// its CPU of the pause at no known time: not in the minute that others
	// keep busy.
	c = ktStarted()
	child := func(s *Sample, cpu float64) { s.Children = []Proc{{PID: 2000, CPU: cpu, Start: testStart}} }
	ktFeed(c, 0, ktMinute+1, func(_ int, s *Sample) { child(s, 1) })
	c.Feed(mark("resume", ktBeat(ktMinute).At.Add(5*time.Second)))
	ktFeed(c, ktMinute+1, 2*ktMinute+1, func(i int, s *Sample) {
		s.Mono -= int64(time.Minute)
		s.Host.CPUBusy = 0.97
		if i > ktMinute+1 {
			child(s, 9000)
		}
	})
	require.Equal(t, 50*time.Second, c.Result().Starved)
	require.Equal(t, time.Minute, c.Result().Counted)

	// Another boot is another process, whatever its start.
	c = ktStarted()
	ktFeed(c, 0, 2*ktHour, func(i int, s *Sample) {
		if i > ktHour {
			s.Boot = "ffffffff"
		}
	})
	require.Equal(t, time.Hour, c.Result().LongestUptime)
	require.Equal(t, testBoot, c.Result().LongestBoot)
}

// TestClockForgetsChildren: the children that ended leave nothing behind in
// the checkpoint.
func TestClockForgetsChildren(t *testing.T) {
	c := ktStarted()
	ktFeed(c, 0, ktHour, func(i int, s *Sample) {
		s.Children = []Proc{{PID: 2000 + i, CPU: 1, Start: float64(i)}}
	})
	require.LessOrEqual(t, len(c.CPU), 2+ktMinute)
}

// TestClockSetBack: no time that a clock shows goes down, whichever clock of
// the host does.
func TestClockSetBack(t *testing.T) {
	c := ktStarted()
	ktFeed(c, 0, ktMinute+1, nil)
	s := ktBeat(ktMinute + 1)
	s.Boot, s.At = "ffffffff", s.At.Add(-time.Hour)
	c.Feed(rec(s))
	require.Len(t, c.Result().Pauses, 1)
	require.Zero(t, c.Result().Paused)
	require.Equal(t, time.Minute, c.Result().Counted)

	c = ktStarted() // Mono starts again, and no mark tells
	ktFeed(c, 0, ktMinute+1, nil)
	s = ktBeat(ktMinute + 1)
	s.Mono = 0
	c.Feed(rec(s))
	require.Equal(t, time.Minute, c.Result().Counted)
	require.Equal(t, SampleEvery, c.Result().Paused)
}

func TestClockResumePauses(t *testing.T) {
	c := ktStarted()
	ktFeed(c, 0, ktHour+1, nil)
	last := ktBeat(ktHour).At
	c.Feed(mark("resume", last.Add(25*time.Second)))
	c.Feed(mark("resume", last.Add(28*time.Second))) // it crashed once more, before a heartbeat
	require.Empty(t, c.Result().Pauses, "the pause lasts until the next heartbeat")
	next := func(i int) Sample { // of the new process
		s := ktBeat(ktHour + 3 + i)
		s.Mono = int64(2*time.Second) + int64(i)*int64(SampleEvery)
		return s
	}
	c.Feed(rec(next(0)))
	want := []Span{{From: last, To: last.Add(30 * time.Second), Why: "resume"}}
	r := c.Result()
	require.Equal(t, want, r.Pauses)
	require.Equal(t, time.Hour, r.Counted)
	require.Equal(t, 30*time.Second, r.Paused)
	require.Equal(t, time.Hour, r.LongestUptime)

	c.Feed(rec(next(1)))
	c.Feed(rec(next(2)))
	r = c.Result()
	require.Equal(t, want, r.Pauses)
	require.Equal(t, time.Hour+20*time.Second, r.Counted)
	require.Equal(t, time.Hour+20*time.Second, r.LongestUptime)

	c.Feed(rec(next(9)))
	require.Len(t, c.Result().Pauses, 2)
	require.Equal(t, "gap", c.Result().Pauses[1].Why)

	c = ktStarted() // no heartbeat yet, so nothing paused
	c.Feed(mark("resume", t0.Add(25*time.Second)))
	c.Feed(rec(next(0)))
	require.Empty(t, c.Result().Pauses)
}

func TestPauseBetween(t *testing.T) {
	prev := heartbeat(t0)
	after := func(wall, mono time.Duration, boot string) Sample {
		s := heartbeat(t0.Add(wall))
		s.Mono, s.Boot = prev.Mono+int64(mono), boot
		return s
	}
	for _, tc := range []struct {
		name string
		cur  Sample
		why  string
	}{
		{"10 s", after(10*time.Second, 10*time.Second, testBoot), ""},
		{"60 s", after(time.Minute, time.Minute, testBoot), ""},
		{"70 s", after(70*time.Second, 70*time.Second, testBoot), "gap"},
		{"a skew of 30 s", after(40*time.Second, 10*time.Second, testBoot), ""},
		{"a skew of 31 s", after(41*time.Second, 10*time.Second, testBoot), "suspend"},
		{"10 min of suspend", after(10*time.Minute, 10*time.Second, testBoot), "suspend"},
		{"a reboot in 10 s", after(10*time.Second, 10*time.Second, "ffffffff"), "reboot"},
		{"a reboot in 10 min", after(10*time.Minute, 10*time.Second, "ffffffff"), "reboot"},
		{"the boot unread", after(10*time.Second, 10*time.Second, ""), ""},
		{"70 s, and the boot unread", after(70*time.Second, 70*time.Second, ""), "gap"},
		{"10 min of suspend, and the boot unread", after(10*time.Minute, 10*time.Second, ""), "suspend"},
		{"the wall clock set back", after(-time.Hour, 10*time.Second, testBoot), ""},
		{"70 s, and the wall clock set back", after(-time.Hour, 70*time.Second, testBoot), "gap"},
	} {
		why, paused := PauseBetween(prev, tc.cur)
		require.Equal(t, tc.why, why, tc.name)
		require.Equal(t, tc.why != "", paused, tc.name)
	}

	unread := prev
	unread.Boot = ""
	why, paused := PauseBetween(unread, after(10*time.Second, 10*time.Second, testBoot))
	require.Empty(t, why, "the boot of the first unread")
	require.False(t, paused)
}

// TestClockStartsAgain: the counted and the starved time start again at the
// clock-start, between two heartbeats too. The pauses and the uptime are of
// the whole run, and a run-start starts everything again.
func TestClockStartsAgain(t *testing.T) {
	c := NewClockState()
	require.Equal(t, Clock{}, c.Result())
	c.Feed(mark("run-start", t0))
	busy := func(i int, s *Sample) {
		if i > 50*ktMinute {
			s.Host.CPUBusy = 0.97
		}
	}
	ktFeed(c, 0, 10*ktMinute, busy)
	ktFeed(c, 12*ktMinute, ktHour+1, busy)
	r := c.Result()
	require.Zero(t, r.Start)
	require.NotZero(t, r.Counted)
	require.Equal(t, 10*time.Minute, r.Starved)
	uptime := r.LongestUptime

	at := ktBeat(ktHour).At.Add(7 * time.Second)
	c.Feed(mark("clock-start", at))
	r = c.Result()
	require.Equal(t, at, r.Start)
	require.Zero(t, r.Counted+r.Starved)
	require.Len(t, r.Pauses, 1)
	require.NotZero(t, r.Paused)
	require.Equal(t, uptime, r.LongestUptime)
	ktFeed(c, ktHour+1, ktHour+3, nil)
	require.Equal(t, 13*time.Second, c.Result().Counted)

	c.Stop("stall.out-srt.20261215T03")
	c.Feed(mark("run-start", at))
	require.Equal(t, Clock{Version: plan.Version}, c.Result())
}

func TestClockDone(t *testing.T) {
	const hours = 168
	// Each process lives this many hours, one after the other.
	lives := func(c *ClockState, hours ...int) {
		from := 0
		for n, h := range hours {
			to := from + h*ktHour
			ktFeed(c, from, to, func(_ int, s *Sample) { s.Server.Start = testStart + float64(n) })
			from = to
		}
		ktFeed(c, from, from+1, func(_ int, s *Sample) { s.Server.Start = testStart + float64(len(hours)-1) })
	}

	c := ktStarted()
	lives(c, 20, 100, 48)
	r := c.Result()
	require.Equal(t, hours*time.Hour, r.Counted)
	require.InDelta(t, 100, r.LongestUptime.Hours(), 0.01)
	require.Equal(t, testBoot, r.LongestBoot)
	require.Equal(t, testStart+1, r.LongestStart)
	require.True(t, r.Done)

	c.Stop("x")
	c.Stop("a")
	c.Stop("x")
	r = c.Result()
	require.True(t, r.Stopped)
	require.False(t, r.Done)
	require.Equal(t, []string{"a", "x"}, r.StoppedBy)
	c.Unstop("x")
	c.Unstop("unknown")
	require.True(t, c.Result().Stopped)
	c.Unstop("a")
	r = c.Result()
	require.False(t, r.Stopped)
	require.True(t, r.Done)

	// The operator's stop, which a later clock-start takes back.
	c.Feed(mark("stop-clock", ktBeat(hours*ktHour).At))
	require.True(t, c.Result().Stopped)
	require.False(t, c.Result().Done)
	c.Feed(mark("clock-start", ktBeat(hours*ktHour).At))
	require.False(t, c.Result().Stopped)

	c = ktStarted()
	lives(c, 80, 88)
	require.Equal(t, hours*time.Hour, c.Result().Counted)
	require.False(t, c.Result().Done, "no uptime of 96 h")

	c = NewClockState()
	c.Feed(mark("run-start", t0))
	lives(c, hours)
	require.Equal(t, hours*time.Hour, c.Result().Counted)
	require.False(t, c.Result().Done, "no clock-start")

	c = ktStarted()
	ktFeed(c, 0, hours*ktHour+1, func(_ int, s *Sample) { s.ProcErr, s.Server = "timeout", Proc{} })
	r = c.Result()
	require.Equal(t, hours*time.Hour, r.Counted)
	require.Zero(t, r.LongestUptime)
	require.Empty(t, r.LongestBoot)
	require.False(t, r.Done)
}

// TestClockUptimeAcrossSuspends: a process that lives 100 h of wall time with
// four suspends of 8 h has run for 68 h.
func TestClockUptimeAcrossSuspends(t *testing.T) {
	c := ktStarted()
	asleep := time.Duration(0)
	for i := 0; i <= 100*ktHour; i++ {
		if i%(20*ktHour) == 10*ktHour && asleep < 32*time.Hour {
			i += 8 * ktHour
			asleep += 8 * time.Hour
		}
		s := ktBeat(i)
		s.Mono -= int64(asleep)
		c.Feed(rec(s))
	}
	r := c.Result()
	require.Len(t, r.Pauses, 4)
	require.Equal(t, "suspend", r.Pauses[0].Why)
	require.InDelta(t, 68, r.LongestUptime.Hours(), 0.05)
	require.InDelta(t, 68, r.Counted.Hours(), 0.05)
	require.InDelta(t, 32, r.Paused.Hours(), 0.05)
	require.False(t, r.Done)
}

// TestClockUptimeUnread: the time between two readings of one process counts
// when they are no pause apart, whatever could not be read in it.
func TestClockUptimeUnread(t *testing.T) {
	c := ktStarted()
	ktFeed(c, 0, ktHour+1, func(i int, s *Sample) {
		switch {
		case i == 10: // one unread, between two that were read
			s.ProcErr = "timeout"
		case i > 20*ktMinute && i < 40*ktMinute:
			s.Server.Start = 0
		}
	})
	r := c.Result()
	require.Equal(t, time.Hour, r.Counted)
	require.Equal(t, 40*time.Minute, r.LongestUptime)
}

func TestClockCheckpoint(t *testing.T) {
	// Every part of the state is in use: pauses, a new process, a starved
	// host, stops, and a clock-start.
	run := func(from, to int, c *ClockState) {
		for i := from; i < to; i++ {
			switch {
			case i == ktHour:
				c.Feed(mark("clock-start", ktBeat(i).At.Add(-3*time.Second)))
			case i == 20*ktHour:
				c.Stop("stall.out-srt.20261215T03")
				c.Feed(mark("resume", ktBeat(i).At))
			case i > 30*ktHour && i < 31*ktHour:
				continue
			}
			s := ktBeat(i)
			if i >= 45*ktHour {
				s.Server.Start++
			}
			if i > 49*ktHour && i < 51*ktHour {
				s.Host.CPUBusy = 0.97
				s.Server.CPU *= 7.4 // 2.96 cores
			}
			if i > 50*ktHour {
				s.Server.CPU += float64(i-50*ktHour) * 1.5 // 3.11 cores: its own
			}
			c.Feed(rec(s))
		}
	}
	const end = 60 * ktHour
	whole := ktStarted()
	run(0, end, whole)
	for _, cut := range []int{ktHour + 1, 20*ktHour + 1, 50 * ktHour, 50*ktHour + 4} {
		first := ktStarted()
		run(0, cut, first)
		b, err := json.Marshal(first)
		require.NoError(t, err)
		require.Less(t, len(b), 4096)
		back := NewClockState()
		require.NoError(t, json.Unmarshal(b, back))
		require.Equal(t, first.Result(), back.Result())
		run(cut, end, back)
		require.Equal(t, whole.Result(), back.Result())
	}
	r := whole.Result()
	require.Len(t, r.Pauses, 2)
	require.NotZero(t, r.Starved)
	require.Less(t, r.Starved, 2*time.Hour)
	require.True(t, r.Stopped)
}

func TestRefusedHeartbeatIsSecretNotPause(t *testing.T) {
	dir := t.TempDir()
	const secret = "k3y-secret-value-0001"
	l, err := OpenLedger(dir, NewGuard(InstallLayout().Paths(), secret), func() time.Time { return t0 })
	require.NoError(t, err)
	require.NoError(t, l.Write(mark("clock-start", t0)))
	for i := range 12 { // two minutes, the middle one refused
		s := heartbeat(t0.Add(time.Duration(i) * SampleEvery))
		if i >= 3 && i < 9 {
			s.Metrics[SeriesKey("openstreamer_stream_up", map[string]string{"stream": secret})] = 1
			require.ErrorIs(t, l.Write(rec(s)), ErrGuard)
			continue
		}
		require.NoError(t, l.Write(rec(s)))
	}
	require.NoError(t, l.Close())

	c := NewClockState()
	var hits []GuardHit
	bare := 0
	_, err = ScanLedger(dir, Position{}, func(_ Position, r Record) error {
		if r.Guard != nil {
			hits = append(hits, *r.Guard)
		}
		if r.Sample != nil && r.Sample.Metrics == nil {
			require.Nil(t, r.Sample.Streams)
			require.Nil(t, r.Sample.Children)
			bare++
		}
		c.Feed(r)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, hits, 6)
	require.Equal(t, "sample", hits[0].Record)
	require.Equal(t, []string{"secret"}, hits[0].Kinds)
	require.Equal(t, 6, bare)
	r := c.Result()
	require.Empty(t, r.Pauses)
	require.Equal(t, 110*time.Second, r.Counted)
	require.Equal(t, 110*time.Second, r.LongestUptime)
}
