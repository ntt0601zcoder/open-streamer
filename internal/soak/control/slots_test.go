package control

import (
	"context"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// The slots run on the real clock inside a synctest bubble: its time starts
// at midnight UTC of 2000-01-01 and moves when every goroutine waits.

// csPlan is a plan with every stream.
func csPlan() soak.Plan {
	return soak.Plan{Version: "v2.0.2", APIHost: "127.0.0.1", Ports: soak.DefaultPorts(), NVENC: true, Streams: []string{
		"s-rtmp", "s-rtmps", "s-rtsp", "s-hls", "s-srtl", "s-srtc", "s-udp", "s-rtp", "s-httpts", "s-vod", "s-fo",
		"abr-sw", "abr-nv", "abr-churn", "s-tpl", "s-churn", "abr-loop", "s-av1",
	}}
}

// csWindow is a planned window of a stream; of every stream for "".
type csWindow struct {
	stream   string
	from, to time.Time
}

// csSlots is a Slots with fakes, whose captures note what ran at once.
type csSlots struct {
	o SlotOptions
	// returns is how long the reader takes to return after its capture.
	returns time.Duration

	mu           sync.Mutex
	recs         []soak.Record
	captures     []Capture
	plans        []csWindow
	wrapIn       map[string]float64
	active, most int
}

func csNewSlots(speed float64) *csSlots {
	x := &csSlots{returns: 5 * time.Second, wrapIn: map[string]float64{}}
	random := rand.New(rand.NewPCG(12, 1)) // a seed of its own, so that a failure comes again
	x.o = SlotOptions{
		Plan: csPlan(), Speed: speed, Gate: NewGate(),
		Record: func(r soak.Record) {
			x.mu.Lock()
			defer x.mu.Unlock()
			x.recs = append(x.recs, r)
		},
		Capture: x.capture,
		Probe:   func(context.Context, string, time.Time) {},
		Planned: func(stream string, from, to time.Time) bool {
			x.mu.Lock()
			defer x.mu.Unlock()
			return slices.ContainsFunc(x.plans, func(w csWindow) bool {
				return (w.stream == "" || w.stream == stream) && !w.from.After(to) && !w.to.Before(from)
			})
		},
		Progress: func(row string) (soak.Progress, bool) {
			x.mu.Lock()
			defer x.mu.Unlock()
			in, ok := x.wrapIn[row]
			return soak.Progress{Row: row, WrapIn: in}, ok
		},
		Pick: random.IntN,
	}
	return x
}

func (x *csSlots) capture(ctx context.Context, c Capture) soak.Window {
	x.mu.Lock()
	x.captures = append(x.captures, c)
	x.active++
	x.most = max(x.most, x.active)
	x.mu.Unlock()
	begin := time.Now()
	select {
	case <-time.After(c.Duration + x.returns):
	case <-ctx.Done():
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.active--
	return soak.Window{At: begin, Dur: time.Since(begin), Frames: 1}
}

// plan opens a planned window of a stream, of every stream for "".
func (x *csSlots) plan(stream string, from, to time.Time) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.plans = append(x.plans, csWindow{stream, from, to})
}

// wrap sets what the player of a row reports.
func (x *csSlots) wrap(in float64, rows ...string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, row := range rows {
		x.wrapIn[row] = in
	}
}

// run runs the slots for d, with what does beside them, and ends them.
func (x *csSlots) run(t *testing.T, d time.Duration, does func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- NewSlots(x.o).Run(ctx) }()
	if does != nil {
		does()
	}
	require.ErrorIs(t, <-done, context.DeadlineExceeded)
}

// windows are the recorded windows that keep takes, in the order they began.
func (x *csSlots) windows(keep func(soak.Window) bool) []soak.Window {
	x.mu.Lock()
	defer x.mu.Unlock()
	var out []soak.Window
	for _, r := range x.recs {
		if r.Window != nil && keep(*r.Window) {
			out = append(out, *r.Window)
		}
	}
	slices.SortStableFunc(out, func(a, b soak.Window) int { return a.At.Compare(b.At) })
	return out
}

// events are the recorded events of a row with that Got.
func (x *csSlots) events(row, got string) []soak.Event {
	x.mu.Lock()
	defer x.mu.Unlock()
	var out []soak.Event
	for _, r := range x.recs {
		if r.Event != nil && r.Event.Row == row && r.Event.Got == got {
			out = append(out, *r.Event)
		}
	}
	return out
}

func csLong(w soak.Window) bool  { return w.Long }
func csWrap(w soak.Window) bool  { return w.Wrap }
func csChurn(w soak.Window) bool { return !w.Long && !w.Wrap }

// csAt are the times of day of windows or events, as 15:04:05.
func csAt[T any](list []T, at func(T) time.Time) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = at(v).UTC().Format("15:04:05")
	}
	return out
}

func csWindowsAt(list []soak.Window) []string {
	return csAt(list, func(w soak.Window) time.Time { return w.At })
}

func csEventsAt(list []soak.Event) []string {
	return csAt(list, func(e soak.Event) time.Time { return e.At })
}

// csTargets are the targets of events.
func csTargets(list []soak.Event) []string {
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = e.Target
	}
	return out
}

// csOverlap fails when two windows overlap.
func csOverlap(t *testing.T, list []soak.Window) {
	t.Helper()
	for i := 1; i < len(list); i++ {
		require.False(t, list[i].At.Before(list[i-1].At.Add(list[i-1].Dur)), "%s at %s and %s at %s",
			list[i-1].Row, list[i-1].At, list[i].Row, list[i].At)
	}
}

func TestTurnOf(t *testing.T) {
	rows := soak.ConformRows(csPlan())
	require.Len(t, rows, 27)
	lines := slotLines(1)
	turn := func(line int, at time.Time) string {
		l := lines[line]
		return slotTurn(rows, 2*l.number(at)+int64(l.index), slotDay(at))
	}
	slot := func(day, h, m, s int) time.Time { return time.Date(2026, 12, day, h, m, s, 0, time.UTC) }

	// The four slots of an hour follow one another, over the hour's end too.
	first := slices.Index(rows, turn(1, slot(15, 3, 15, 25)))
	require.GreaterOrEqual(t, first, 0)
	for i, at := range []time.Time{slot(15, 3, 15, 25), slot(15, 3, 17, 25), slot(15, 3, 45, 25), slot(15, 3, 47, 25), slot(15, 4, 15, 25)} {
		require.Equal(t, rows[(first+i)%27], turn(1+i%2, at), i)
	}
	// 27 slots are one turn, and a day later it has moved by a day's 96 slots
	// and one.
	require.Equal(t, rows[first], turn(2, slot(15, 9, 47, 25)))
	require.Equal(t, rows[(first+97)%27], turn(1, slot(16, 3, 15, 25)))
	// It is the number of the slot since 1970-01-01, plus the day's.
	at := slot(15, 3, 15, 25)
	require.Equal(t, rows[(at.Unix()/1800*2+at.Unix()/86400)%27], turn(1, at))

	require.Equal(t, "b", slotTurn([]string{"a", "b"}, -3, 0), "before 1970")
	require.Empty(t, slotTurn(nil, 5, 5))

	// The probes: pair after pair, every output within 13 slots, the odd one
	// beside the first of the next turn.
	probes := soak.ProbeRows(csPlan())
	require.Len(t, probes, 25)
	require.Equal(t, probes[:2], slotProbeTurn(probes, 0))
	require.Equal(t, []string{probes[24], probes[0]}, slotProbeTurn(probes, 12))
	require.Equal(t, []string{probes[24], probes[0]}, slotProbeTurn(probes, 12+25))
	seen := map[string]bool{}
	for k := int64(1000); k < 1013; k++ {
		for _, row := range slotProbeTurn(probes, k) {
			seen[row] = true
		}
	}
	require.Len(t, seen, 25)
	require.Equal(t, probes[:1], slotProbeTurn(probes[:1], 7))
	require.Empty(t, slotProbeTurn(nil, 7))
}

func TestSlotCadence(t *testing.T) {
	day := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	c := slotCadence{every: 30 * time.Minute, offset: 15*time.Minute + 25*time.Second}
	first := day.Add(c.offset)
	require.Equal(t, first, c.next(day))
	require.Equal(t, first, c.next(first.Add(-1)))
	require.Equal(t, first.Add(c.every), c.next(first), "after now, never at it")
	require.Equal(t, c.number(first)+1, c.number(first.Add(c.every)))
	require.Equal(t, c.number(first), c.number(first.Add(c.every-1)))
	require.EqualValues(t, -1, c.number(time.Unix(0, 0)))
	require.Equal(t, time.Unix(0, 0).Add(c.offset).UTC(), c.next(time.Unix(0, 0)))

	// Every row that a slot looks up is in the timetable, and at a speed both
	// the cadence and the offset are divided.
	require.Equal(t, slotCadence{15 * time.Minute, 4*time.Minute + 25*time.Second}, slotCadenceOf(slotProbe, 1))
	require.Equal(t, slotCadence{15 * time.Second, 265 * time.Second / 60}, slotCadenceOf(slotProbe, 60))
}

func TestConformWindowsAtMostTwo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(1)
		begin := time.Now()
		at := func(h, m, s int) time.Time {
			return begin.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(s)*time.Second)
		}
		// One player's time wraps at 01:16:30, inside a conform-long window.
		x.wrap(1000, "out-srt")
		for _, h := range []int{3, 9} { // the storms' planned windows
			x.plan("", at(h, 46, 30), at(h, 47, 32))
		}
		x.run(t, 13*time.Hour, func() {
			time.Sleep(time.Until(at(1, 15, 5)))
			x.wrap(85, "out-srt")
			time.Sleep(2 * time.Minute)
			x.wrap(95000, "out-srt")
		})
		require.Equal(t, 2, x.most)
		require.Len(t, x.windows(csWrap), 1)

		// Slot A: never two at once. The second window of each half hour finds
		// the slot free, though the reader of the first returned at that very
		// second.
		slotA := slices.Concat(x.windows(csLong), x.windows(csChurn))
		slices.SortFunc(slotA, func(a, b soak.Window) int { return a.At.Compare(b.At) })
		csOverlap(t, slotA)
		long := x.windows(csLong)
		require.Equal(t, []string{"00:15:25", "00:17:25", "00:45:25", "00:47:25"}, csWindowsAt(long[:4]))
		for _, w := range long {
			require.Equal(t, 120*time.Second, w.Dur)
		}
		// 52 slots, less the two of each of the two storms. Every row had one.
		require.Len(t, long, 48)
		rows := map[string]bool{}
		for _, w := range long {
			rows[w.Row] = true
		}
		require.Len(t, rows, 27)
		require.Len(t, x.events(slotLong, "skipped"), 4)

		// churn-players: every minute at :25 for 10 to 15 s, and where a
		// conform-long window holds the slot or starts at the same second, one
		// skipped event in place of the window.
		churn, skipped := x.windows(csChurn), x.events(slotChurn, "skipped")
		require.Len(t, skipped, len(long)*2+4, "and the two minutes of each storm")
		require.Equal(t, 13*60, len(churn)+len(skipped))
		require.Equal(t, []string{"00:15:25", "00:16:25", "00:17:25", "00:18:25", "00:45:25"}, csEventsAt(skipped[:5]))
		lengths := map[time.Duration]bool{}
		for _, w := range churn {
			require.Equal(t, 25, w.At.Second())
			lengths[w.Dur-x.returns] = true
		}
		require.Len(t, lengths, 6)
		for d := range lengths {
			require.True(t, d >= 10*time.Second && d <= 15*time.Second, d)
		}
	})
}

// TestConformLongQueue: a row that cannot be played is passed over and comes
// first at the next slot, before that slot's own row, which then waits too.
func TestConformLongQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(1)
		x.o.Skip = []string{slotChurn, slotWrap, slotProbe}
		rows, lines, begin := soak.ConformRows(x.o.Plan), slotLines(1), time.Now()
		own := make([]string, 0, 52) // of each slot
		for h := range 13 {
			for half := range 2 {
				for _, l := range lines[1:] {
					at := begin.Add(time.Duration(h)*time.Hour + time.Duration(half)*30*time.Minute + l.offset)
					own = append(own, slotTurn(rows, 2*l.number(at)+int64(l.index), slotDay(at)))
				}
			}
		}
		// A planned window on the first slot's row alone, and on every stream
		// at the fifth.
		stream := func(row string) string { return NewSlots(x.o).players[row].Stream }
		x.plan(stream(own[0]), begin.Add(15*time.Minute), begin.Add(16*time.Minute))
		x.plan("", begin.Add(75*time.Minute), begin.Add(76*time.Minute))
		x.run(t, 13*time.Hour, nil)

		long, skipped := x.windows(csLong), x.events(slotLong, "skipped")
		played := make([]string, 0, len(long))
		for _, w := range long {
			played = append(played, w.Row)
		}
		// The first slot had nothing in its queue: it is skipped, and its row
		// is played at the next, whose own row moves on by one. The fifth is
		// skipped too, and then two rows wait.
		require.Equal(t, []string{"00:15:25", "01:15:25"}, csEventsAt(skipped[:2]))
		require.Equal(t, own[:5], played[:5])
		require.Equal(t, []string{"00:17:25", "00:45:25", "00:47:25", "01:17:25", "01:45:25"}, csWindowsAt(long[:5]))
		// No row is lost, and none is played twice in a turn, so none was in
		// the queue twice.
		count := map[string]int{}
		for _, row := range played[:27] {
			count[row]++
		}
		for _, row := range rows {
			require.LessOrEqual(t, count[row], 2, row)
		}
	})

	// The queue itself.
	s := NewSlots(SlotOptions{Plan: csPlan(), Planned: func(string, time.Time, time.Time) bool { return true }})
	at := time.Date(2026, 12, 15, 0, 15, 25, 0, time.UTC)
	for range 3 {
		require.Empty(t, s.pickLong("out-srt", at, slotLongWindow))
		require.Empty(t, s.pickLong("out-rtsp", at, slotLongWindow))
	}
	require.Equal(t, []string{"out-srt", "out-rtsp"}, s.queue, "each once")
	s.o.Planned = nil
	require.Equal(t, "out-srt", s.pickLong("out-srt", at, slotLongWindow), "a row that waits loses its own turn")
	require.Equal(t, "out-rtsp", s.pickLong("out-dash", at, slotLongWindow))
	require.Equal(t, []string{"out-dash"}, s.queue)
}

// TestConformLongLooksAhead: an operation that the timetable has inside the
// 120 s keeps its streams' rows out, and one that it does not have, a held
// one, brings the row back.
func TestConformLongLooksAhead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(1)
		x.o.Skip = []string{slotChurn, slotWrap, slotProbe}
		begin := time.Now()
		for h := 0; h < 24; h += 2 { // the failovers' planned windows, which take the slot of :17:25
			at := begin.Add(time.Duration(h)*time.Hour + 15*time.Minute + 30*time.Second)
			x.plan("s-fo", at, at.Add(270*time.Second))
			x.plan("s-vod", at, at.Add(270*time.Second))
		}
		x.run(t, 24*time.Hour, nil)
		n := 0
		for _, w := range x.windows(csLong) {
			if m := w.At.Sub(begin) % (2 * time.Hour); m >= 15*time.Minute && m < 20*time.Minute { // a failover's
				n++
				require.NotContains(t, []string{"play-s-fo", "play-s-vod", "play-s-tpl"}, w.Row, w.At)
			}
		}
		require.Equal(t, 24, n)
	})
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(1)
		x.o.Skip = []string{slotChurn, slotWrap, slotProbe}
		x.run(t, time.Hour, func() {
			time.Sleep(16 * time.Minute) // into the first window
			x.mu.Lock()
			row := x.captures[0].Row
			x.mu.Unlock()
			x.plan(NewSlots(x.o).players[row].Stream, time.Now(), time.Now().Add(30*time.Second))
		})
		long := x.windows(csLong)
		require.Len(t, long, 4)
		require.Equal(t, long[0].Row, long[1].Row, "it comes first at the next slot")
		require.NotEqual(t, long[1].Row, long[2].Row)
	})
}

// TestConformLongSlotHeld: a window whose start finds the slot held is
// skipped, and never queued. A reader that is a moment late is waited for.
func TestConformLongSlotHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(1)
		x.o.Skip = []string{slotWrap, slotProbe}
		x.returns = 20 * time.Second // 135 s in all
		x.run(t, 19*time.Minute, nil)
		require.Equal(t, []string{"00:15:25"}, csWindowsAt(x.windows(csLong)))
		require.Equal(t, []string{"00:17:25"}, csEventsAt(x.events(slotLong, "skipped")))
		require.Equal(t, []string{"00:15:25", "00:16:25", "00:17:25"}, csEventsAt(x.events(slotChurn, "skipped")))
		require.Equal(t, "00:18:25", csWindowsAt(x.windows(csChurn))[15])
	})
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(1)
		x.o.Skip = []string{slotChurn, slotWrap, slotProbe}
		x.returns = 5*time.Second + 300*time.Millisecond
		x.run(t, 20*time.Minute, nil)
		require.Equal(t, []string{"00:15:25", "00:17:25"}, csWindowsAt(x.windows(csLong)))
		require.Empty(t, x.events(slotLong, "skipped"))
	})
}

// TestSlotAOneWindowASecond: of two windows that start at one second only
// the first runs, though its reader failed at once and the slot is free
// again.
func TestSlotAOneWindowASecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(1)
		x.o.Capture = func(context.Context, Capture) soak.Window { return soak.Window{Err: "refused"} }
		s := NewSlots(x.o)
		at := time.Now()
		for _, l := range []slotLine{s.lines[0], s.lines[2], s.lines[1]} {
			s.start(context.Background(), l, at, at)
			s.work.Wait()
		}
		require.Len(t, x.windows(csLong), 1)
		require.Empty(t, x.windows(csChurn))
		require.Len(t, x.events(slotChurn, "skipped"), 1)
		require.Len(t, x.events(slotLong, "skipped"), 1)
		later := at.Add(time.Second)
		s.start(context.Background(), s.lines[2], later, later)
		s.work.Wait()
		require.Len(t, x.windows(csChurn), 1)
	})
}

func TestConformWrapCoincident(t *testing.T) {
	five := []string{"out-hls-ts", "out-httpts", "out-srt", "out-abr-sw", "out-abr-nv"}
	// peak is the most memory, in MB, that windows hold at once, with the
	// Rows table's figure for each: what slot B may take is under 160.
	peak := func(list []soak.Window) (most int) {
		for _, at := range list { // the most is reached when a window starts
			sum := 0
			for _, w := range list {
				switch {
				case w.At.After(at.At) || !w.At.Add(w.Dur).After(at.At):
				case w.Row == "out-abr-sw" || w.Row == "out-abr-nv":
					sum += 50
				default:
					sum += 10
				}
			}
			most = max(most, sum)
		}
		return most
	}
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(1)
		// The five cross 90 s within 10 s of one another, at 00:06, while
		// churn windows run. Each then reports a falling time, and after the
		// wrap a full period.
		const period = float64(1<<33) / 90000
		wrapAt := time.Now().Add(7*time.Minute + 28*time.Second)
		x.run(t, 40*time.Minute, func() {
			for range 39 * 6 {
				for i, row := range five {
					in := time.Until(wrapAt.Add(time.Duration(i) * 2 * time.Second)).Seconds()
					if in < 0 {
						in += period
					}
					x.wrap(in, row)
				}
				time.Sleep(10 * time.Second)
			}
		})
		wraps := x.windows(csWrap)
		rows := make([]string, 0, len(wraps))
		for _, w := range wraps {
			rows = append(rows, w.Row)
			require.True(t, w.At.Before(wrapAt) && w.At.Add(w.Dur).After(wrapAt.Add(8*time.Second)), "%s has the wrap inside", w.Row)
		}
		require.ElementsMatch(t, five, rows, "one window each, whatever the reports in a row under 90 s")
		require.True(t, wraps[4].At.Before(wraps[0].At.Add(wraps[0].Dur)), "all at once")
		require.Empty(t, x.events(slotWrap, "skipped"))
		ops := x.events(slotWrap, "")
		for _, e := range ops {
			require.Equal(t, soak.EventKind("op"), e.Kind)
		}
		require.ElementsMatch(t, slices.Concat(five, five), csTargets(ops), "a start and an end each")
		require.Equal(t, 6, x.most, "the five and a churn window")
		require.Equal(t, 130, peak(wraps))
	})

	// Six rows due, a window in slot A: seven. The reports begin as unknown,
	// as a player's first do, and go unknown again on the way: neither is a
	// wrap. The next wrap has windows of its own.
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(1)
		six := soak.WrapRows()
		x.wrap(-1, six...)
		x.run(t, 60*time.Minute, func() {
			time.Sleep(15*time.Minute + 5*time.Second)
			require.Empty(t, x.windows(csWrap))
			for _, in := range []float64{100, 85, 75, -1, 60, 95, 40, 95000} {
				x.wrap(in, six...)
				time.Sleep(10 * time.Second)
			}
			time.Sleep(10 * time.Minute)
			x.wrap(50, six...)
		})
		require.Equal(t, 7, x.most)
		wraps := x.windows(csWrap)
		require.Len(t, wraps, 12)
		require.Equal(t, 140, peak(wraps), "under the 160 MB of slot B")
	})

	// The gate is closed at the crossing, or a row has no token: skipped, and
	// never made up for.
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(1)
		x.o.Gate.Pause(1)
		x.wrap(85, five...)
		x.run(t, 10*time.Minute, func() {
			time.Sleep(30 * time.Second)
			x.o.Gate.Judged(true, 1, false)
		})
		require.Empty(t, x.windows(csWrap))
		require.ElementsMatch(t, five, csTargets(x.events(slotWrap, "skipped")))
	})
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(1)
		x.o.Ready = func(row string) bool { return row != "out-abr-sw" }
		x.wrap(85, "out-abr-sw", "out-srt")
		x.run(t, 10*time.Hour, nil)
		require.Len(t, x.windows(csWrap), 1)
		require.Equal(t, "out-abr-sw", x.events(slotWrap, "skipped")[0].Target)
		for _, w := range slices.Concat(x.windows(csLong), x.windows(csChurn)) {
			require.NotEqual(t, "out-abr-sw", w.Row)
		}
	})
}

func TestChurnAvoidsOperations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(1)
		x.o.AudioLanguage = func(stream string) string { return "vi of " + stream }
		begin := time.Now()
		x.run(t, 6*time.Hour, nil)
		drawn := map[string]int{}
		for _, w := range x.windows(csChurn) {
			drawn[w.Row]++
			switch w.At.Minute() {
			case 27: // edit-live
				require.NotContains(t, []string{"play-s-vod", "out-abr-sw", "out-abr-nv"}, w.Row, w.At)
			case 13, 43: // edit-outputs
				require.NotEqual(t, "play-s-srtl", w.Row, w.At)
			}
		}
		for _, row := range soak.ConformRows(x.o.Plan) {
			require.NotZero(t, drawn[row], row)
		}
		require.Zero(t, drawn["out-push"])
		require.Contains(t, csEventsAt(x.events(slotChurn, "skipped")), "03:46:25", "the storm's minute")
		require.Equal(t, begin.Add(25*time.Second), x.windows(csChurn)[0].At)

		// What the reader is told to expect.
		for _, c := range x.captures {
			require.Equal(t, soak.ChurnPolicyFor(c.Row), c.Policy, c.Row)
			want := ""
			if c.Row == "play-s-vod" {
				want = "vi of s-vod"
			}
			require.Equal(t, want, c.AudioLanguage, c.Row)
		}
	})
}

func TestScaledSlotA(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(240)
		x.returns = 0
		// Streams that no operation touches: at this speed one starts within
		// most windows of 10 s. A storm comes every 90 s, 56.6 s in.
		x.o.Plan.Streams = []string{"s-rtsp", "s-hls"}
		time.Sleep(59 * time.Second)
		x.run(t, 3*time.Minute, nil)
		require.Equal(t, []string{"00:01:00", "00:02:00", "00:03:00"}, csWindowsAt(x.windows(csChurn)))
		require.Equal(t, []string{"00:01:20", "00:01:40", "00:02:40", "00:03:20", "00:03:40"}, csWindowsAt(x.windows(csLong)))
		require.Equal(t, []string{"00:02:20"}, csEventsAt(x.events(slotLong, "skipped")), "the storm's, and none for the slot")
		require.Empty(t, x.events(slotChurn, "skipped"))
		all := slices.Concat(x.windows(csChurn), x.windows(csLong))
		for _, w := range all {
			require.Equal(t, 10*time.Second, w.Dur)
		}
		slices.SortFunc(all, func(a, b soak.Window) int { return a.At.Compare(b.At) })
		csOverlap(t, all)
	})

	// The rule: each line's cadence is never under six of its windows, and
	// starts its index times two windows after the cadence's multiple.
	for _, speed := range []float64{1.5, 2, 10, 60, 240, 3600} {
		for i, l := range slotLines(speed) {
			require.GreaterOrEqual(t, l.window, slotFloor, speed)
			require.GreaterOrEqual(t, l.every, 6*l.window, speed)
			require.Equal(t, time.Duration(2*i)*l.window, l.offset, speed)
		}
	}
	require.Equal(t, 15*time.Minute, slotLines(2)[1].every)
	require.Equal(t, 60*time.Second, slotLines(2)[1].window)
}

// TestSlotsAskTheGate: while the gate is closed a churn window is skipped
// each minute, and conform-long and the probes wait; each starts at the next
// second :25 after it opened, and says how long it stood.
func TestSlotsAskTheGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(1)
		type probe struct {
			row string
			at  time.Time
		}
		var mu sync.Mutex
		var probes []probe
		x.o.Probe = func(_ context.Context, row string, at time.Time) {
			mu.Lock()
			defer mu.Unlock()
			probes = append(probes, probe{row, at})
			require.Equal(t, at, time.Now().UTC())
		}
		begin := time.Now()
		x.run(t, 30*time.Minute, func() {
			time.Sleep(4 * time.Minute)
			x.o.Gate.Pause(1)
			time.Sleep(12*time.Minute + 10500*time.Millisecond) // to 00:16:10.5
			x.o.Gate.Judged(true, 1, false)
		})

		c := slotCadenceOf(slotProbe, 1)
		rows := slotProbeTurn(soak.ProbeRows(x.o.Plan), c.number(begin.Add(5*time.Minute)))
		held := make([]string, 0, 2)
		for _, p := range probes[:2] {
			require.Equal(t, begin.Add(16*time.Minute+25*time.Second).UTC(), p.at)
			held = append(held, p.row)
		}
		require.ElementsMatch(t, rows, held, "the pair of the slot that waited")
		require.Equal(t, begin.Add(19*time.Minute+25*time.Second).UTC(), probes[2].at, "the next slot is its own")
		require.Equal(t, []soak.Event{{At: begin.Add(16*time.Minute + 25*time.Second).UTC(), Row: slotProbe, Kind: "hold", Got: "recovery", Value: 720}},
			x.events(slotProbe, "recovery"))

		// The held window of :15:25 runs from :16:25 to :18:25, so that of
		// :17:25 finds the slot held.
		require.Equal(t, []string{"00:16:25"}, csWindowsAt(x.windows(csLong)))
		require.Equal(t, []string{"00:17:25"}, csEventsAt(x.events(slotLong, "skipped")))
		require.InDelta(t, 60, x.events(slotLong, "recovery")[0].Value, 0)
		require.Len(t, x.events(slotChurn, "skipped"), 14, "from :04:25 to :15:25, and under the long window")
	})
}

// csJump is a clock whose wall time a test moves, as a sleep of the host
// does: its timers stand still meanwhile.
type csJump struct {
	Clock
	mu sync.Mutex
	by time.Duration
}

func (c *csJump) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Clock.Now().Add(c.by).Round(0)
}

func (c *csJump) jump(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.by += d
}

// TestSlotsAfterAJump: what the host slept through is not made up for, and
// nothing starts off its second.
func TestSlotsAfterAJump(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := &csJump{Clock: RealClock()}
		x := csNewSlots(1)
		x.o.Clock = clock
		var mu sync.Mutex
		started := map[string][]string{}
		start := func(what string) {
			mu.Lock()
			defer mu.Unlock()
			started[what] = append(started[what], clock.Now().UTC().Format("15:04:05"))
		}
		x.o.Capture = func(context.Context, Capture) soak.Window { start("window"); return soak.Window{} }
		x.o.Probe = func(context.Context, string, time.Time) { start("probe") }
		x.run(t, 2*time.Minute, func() {
			time.Sleep(4 * time.Second)
			clock.jump(2*time.Hour + 14*time.Minute) // to 02:14:04, past many slots of each row
		})
		require.Equal(t, map[string][]string{
			"window": {"02:14:25", "02:15:25"},
			"probe":  {"02:14:25", "02:14:25"},
		}, started, "one conform-long window and the two probes of the slots that passed")
		require.Equal(t, []string{"02:14:25"}, csWindowsAt(x.windows(csLong))[:1])
		require.Empty(t, x.events(slotLong, "recovery"), "no gate held them")
		require.Equal(t, "00:00:25", csEventsAt(x.events(slotChurn, "skipped"))[0], "the window that passed")
	})
}

func TestSlotsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := csNewSlots(240)
		x.o.Skip = []string{slotProbe}
		x.o.Plan.Streams = []string{"s-rtsp", "s-hls"} // which no operation touches
		x.returns = 0
		s, begin := NewSlots(x.o), time.Now()
		s.Once(context.Background(), slotChurn)
		require.Equal(t, 10*time.Second, time.Since(begin))
		s.Once(context.Background(), slotLong)
		s.Once(context.Background(), slotProbe)
		require.Equal(t, 20*time.Second, time.Since(begin))
		require.Len(t, x.windows(csChurn), 1)
		require.Len(t, x.windows(csLong), 1)

		// Behind a closed gate it waits for the next start of churn-players.
		x.o.Gate.Pause(1)
		go func() {
			time.Sleep(5 * time.Second)
			x.o.Gate.Judged(true, 1, false)
		}()
		s.Once(context.Background(), slotLong)
		require.Equal(t, begin.Add(time.Minute), x.windows(csLong)[1].At)
		require.InDelta(t, 40, x.events(slotLong, "recovery")[0].Value, 0)

		// The run ends while it waits, or while it captures: nothing is
		// recorded.
		n := len(x.recs)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.Once(ctx, slotChurn)
		x.o.Gate.Pause(2)
		s.Once(ctx, slotChurn)
		require.Len(t, x.recs, n)
	})
}
