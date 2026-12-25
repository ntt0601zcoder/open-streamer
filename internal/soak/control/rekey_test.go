package control

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// csRekey is a run of the held player, which reports every 10 s, with a
// heartbeat in the middle of two reports.
type csRekey struct {
	r     *Rekey
	recs  []soak.Record
	wall  time.Time
	awake time.Duration

	server             soak.Proc
	procErr            string
	connected, playing bool
	since              time.Time
	packets, units     uint64
}

func csNewRekey() *csRekey {
	x := &csRekey{wall: caT0, server: soak.Proc{PID: 100, Start: 50}, playing: true}
	x.r = NewRekey(func(r soak.Record) {
		x.recs = append(x.recs, r)
		x.r.Feed(r) // as the run's own function does
	})
	x.connect()
	return x
}

// connect begins a session.
func (x *csRekey) connect() { x.connected, x.since, x.packets = true, x.wall, 0 }

// run is time in which the host is awake: 182 packets a second, some 700 of
// them audio and video frames.
func (x *csRekey) run(d time.Duration) {
	for end := x.awake + d; x.awake < end; {
		x.pass(5 * time.Second)
		x.r.Feed(soak.Record{Kind: "sample", Sample: &soak.Sample{
			At: x.wall, Mono: int64(x.awake), Boot: "0011aabb", ProcErr: x.procErr, Server: x.server,
		}})
		x.pass(5 * time.Second)
		p := soak.Progress{At: x.wall, Mono: int64(x.awake), Row: "out-srt-long", Connected: x.connected, Units: x.units}
		if x.connected {
			p.Packets, p.SessionAge = x.packets, x.wall.Sub(x.since).Seconds()
		}
		x.r.Feed(soak.Record{Kind: "progress", Progress: &p})
		other := p
		other.Row, other.Packets, other.Connected = "out-srt-pass", 0, false
		x.r.Feed(soak.Record{Kind: "progress", Progress: &other})
	}
}

func (x *csRekey) pass(d time.Duration) {
	x.wall, x.awake = x.wall.Add(d), x.awake+d
	if x.connected {
		x.packets += uint64(182 * d.Seconds())
		if x.playing {
			x.units += uint64(70 * d.Seconds())
		}
	}
}

// to runs until the session has got so many packets.
func (x *csRekey) to(packets uint64) {
	for x.packets < packets {
		x.run(10 * time.Second)
	}
}

// got are the checks so far, each with its hour since the beginning.
func (x *csRekey) got(t *testing.T) []string {
	t.Helper()
	out := make([]string, 0, len(x.recs))
	for _, r := range x.recs {
		e := r.Event
		require.Equal(t, []any{"srt-rekey", soak.EventKind("check"), "playing"}, []any{e.Row, e.Kind, e.Expect})
		require.Contains(t, soak.Words(), e.Got)
		out = append(out, e.Got+" "+strconv.Itoa(int(e.Value))+" at "+strconv.FormatFloat(e.At.Sub(caT0).Hours(), 'f', 1, 64))
	}
	return out
}

func TestRekey(t *testing.T) {
	const key, margin = soak.SRTKeyPackets, soak.SRTKeyMargin
	const h, m, s = time.Hour, time.Minute, time.Second

	t.Run("one session across two changes", func(t *testing.T) {
		x := csNewRekey()
		x.run(52 * h)
		// The change is at 25.6 h; it has been lived through a margin later.
		require.Equal(t, []string{"playing 1 at 25.7", "playing 2 at 51.3"}, x.got(t))
	})

	t.Run("a connection that ends 20 s after the change", func(t *testing.T) {
		x := csNewRekey()
		x.to(key)
		x.run(20 * s)
		x.connected = false
		x.run(10 * s)
		require.Empty(t, x.got(t), "nobody knows yet why it ended")
		x.connect()
		x.run(m)
		require.Equal(t, []string{"cut 1 at 25.6"}, x.got(t))
		// The next session counts from its own start.
		x.to(key + margin + 2000)
		require.Equal(t, []string{"cut 1 at 25.6", "playing 1 at 51.3"}, x.got(t))
	})

	t.Run("one that is back within a report", func(t *testing.T) {
		x := csNewRekey()
		x.to(2*key - margin + 2000)
		x.connect()
		x.run(m)
		require.Equal(t, []string{"playing 1 at 25.7", "cut 2 at 51.1"}, x.got(t))
	})

	t.Run("units that stop while the packets go on", func(t *testing.T) {
		x := csNewRekey()
		x.to(key + 100)
		x.playing = false
		stood := x.wall
		x.run(29 * s)
		require.Empty(t, x.got(t))
		x.run(2 * h)
		require.Equal(t, []string{"cut 1 at 25.6"}, x.got(t))
		require.Equal(t, 30*s, x.recs[0].Event.At.Sub(stood), "at the report that shows the standstill")
		x.playing = true
		x.run(m)
		x.connected = false
		x.run(2 * m)
		require.Equal(t, []string{"cut 1 at 25.6"}, x.got(t), "once for a change")
	})

	t.Run("units that stop before the change", func(t *testing.T) {
		x := csNewRekey()
		x.to(key - margin - 3000)
		require.Zero(t, rekeyNear(x.packets))
		x.playing = false // the packets go on, into the margin
		x.run(2 * m)
		require.Equal(t, []string{"cut 1 at " + strconv.FormatFloat(x.wall.Sub(caT0).Hours(), 'f', 1, 64)}, x.got(t))
	})

	t.Run("a heartbeat that cannot be read", func(t *testing.T) {
		x := csNewRekey()
		x.to(key)
		x.connected = false
		x.run(10 * s)
		server := x.server
		x.procErr, x.server = "unreadable", soak.Proc{}
		x.run(10 * s)
		x.procErr, x.server = "", server
		x.run(m)
		require.Equal(t, []string{"cut 1 at 25.6"}, x.got(t), "the process is the same")
	})

	t.Run("units that stand still for a moment", func(t *testing.T) {
		x := csNewRekey()
		x.to(key + 100)
		x.playing = false
		x.run(20 * s)
		x.playing = true
		x.run(h)
		require.Equal(t, []string{"playing 1 at 25.7"}, x.got(t))
	})

	t.Run("a session that ends elsewhere", func(t *testing.T) {
		for _, at := range []uint64{key / 2, key - margin - 3000, key + margin + 3000} {
			x := csNewRekey()
			x.to(at)
			before := x.got(t)
			x.connect()
			x.run(20 * h)
			require.Equal(t, before, x.got(t), at)
			x.run(6 * h)
			require.Len(t, x.got(t), len(before)+1, at)
			require.Contains(t, x.got(t)[len(before)], "playing 1 at")
		}
		x := csNewRekey()
		x.to(key / 2)
		x.playing = false
		x.run(h)
		require.Empty(t, x.got(t), "nor one that stands still there")
	})

	t.Run("a server start", func(t *testing.T) {
		x := csNewRekey()
		x.to(key + 100)
		x.connected = false // its sessions end first
		x.run(20 * s)
		x.procErr, x.server = "unreadable", soak.Proc{}
		x.run(2 * m)
		x.procErr, x.server = "", soak.Proc{PID: 200, Start: 90000}
		x.connect()
		x.run(20 * h)
		require.Empty(t, x.got(t))
	})

	t.Run("a suspend", func(t *testing.T) {
		// Before the heartbeat that shows it, and after it.
		for _, late := range []time.Duration{0, 20 * s} {
			x := csNewRekey()
			x.to(key + 100)
			x.wall = x.wall.Add(9 * h)
			x.run(late)
			x.connect()
			x.run(20 * h)
			require.Empty(t, x.got(t), late)
		}
		// One that the session outlives is no standstill, though the first
		// report after it has no new units yet.
		for _, still := range []bool{false, true} {
			x := csNewRekey()
			x.to(key + 100)
			x.wall = x.wall.Add(9 * h)
			x.playing = !still
			x.run(10 * s)
			x.playing = true
			x.run(h)
			require.Equal(t, []string{"playing 1 at 34.7"}, x.got(t), still)
		}
	})
}

func TestRekeyNear(t *testing.T) {
	const key, margin = soak.SRTKeyPackets, soak.SRTKeyMargin
	for packets, want := range map[uint64]int{
		0: 0, margin: 0, key - margin - 1: 0, key - margin: 1, key: 1, key + margin: 1, key + margin + 1: 0,
		3*key - margin - 1: 0, 3*key - margin: 3, 3*key + margin: 3, 3*key + margin + 1: 0,
	} {
		require.Equal(t, want, rekeyNear(packets), packets)
	}
	require.Equal(t, soak.HeldRows(), []string{rekeyPlayer})
	require.True(t, slices.ContainsFunc(soak.Rows(), func(r soak.Row) bool { return r.ID == rekeyRow }))
}
