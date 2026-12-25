package clock

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// Lead tests switch inputs on fake arrival times. An input is a run of 25 fps
// video (with audio in one test) on a timeline of its own, whose first frames
// arrive at once (its backlog: a relay's last GOP, a copy from the hub's last
// keyframe, an origin's buffer) and the rest at real time.

var leadT0 = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// leadRun feeds inputs to a Clock and measures how far the stream runs ahead
// of arrival.
type leadRun struct {
	t   *testing.T
	c   *Clock
	now time.Time
	out []media.Frame
	// ends is, per input fed, the lead of its last frame: its wall minus its
	// arrival. kept is the number of frames it emitted.
	ends []time.Duration
	kept []int
	max  time.Duration // the largest lead of any frame emitted on its own push
}

func newLeadRun(t *testing.T, opt Options) *leadRun {
	t.Helper()
	return &leadRun{t: t, c: New(opt), now: leadT0}
}

// wallOf is the wall of an emitted frame's DTS.
func (r *leadRun) wallOf(f media.Frame) time.Time {
	r.t.Helper()
	for _, e := range r.c.Epochs() {
		if e.ID == f.Epoch {
			return e.Wall.Add(media.ToDuration(f.DTS - e.Start))
		}
	}
	require.Failf(r.t, "no epoch", "epoch %d of a frame", f.Epoch)
	return time.Time{}
}

// push pushes f at the run's time.
func (r *leadRun) push(f media.Frame) {
	r.t.Helper()
	out := r.c.PushAt(f, r.now)
	r.out = append(r.out, out...)
	r.kept[len(r.kept)-1] += len(out)
	if n := len(out); n > 0 {
		lead := r.wallOf(out[n-1]).Sub(r.now)
		r.max = max(r.max, lead)
		r.ends[len(r.ends)-1] = lead
	}
}

// input feeds frames as one input: the frames with a DTS in the first
// backlog of the run arrive now, the others at real time after them. gap
// passes first.
func (r *leadRun) input(frames []media.Frame, backlog, gap time.Duration) {
	r.t.Helper()
	r.ends, r.kept = append(r.ends, 0), append(r.kept, 0)
	r.now = r.now.Add(gap)
	from, start := frames[0].DTS, r.now
	for _, f := range frames {
		if at := start.Add(media.ToDuration(f.DTS-from) - backlog); at.After(r.now) {
			r.now = at
		}
		r.push(f)
	}
}

// timeline is the first DTS of input n: every input has a timeline of its own.
func timeline(n int) int64 { return int64(n) * 100_000 * vDur }

const (
	leadGOP   = 50              // 2 s
	leadFrame = frameDur        // between two inputs: the next one's first frame is one frame after the last
	leadSlack = 2 * leadFrame   // the last frame's duration, and a millisecond's rounding
	leadTen   = 10 * videoGOP   // frames in 10 s
	leadBurst = 2 * time.Second // the backlog of most inputs here
)

// The fault of v2.0.2: every input hands over 2 s at once, and the stream ran
// 2 s further ahead of arrival at each switch, without end. The lead is
// bounded by the input's own backlog plus MaxAnchorLead, however often the
// input changes, and epochs neither overlap nor go back.
func TestLeadBoundedAcrossSwitches(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
	const inputs = 40
	for n := range inputs {
		if n > 0 {
			r.c.Break(true)
		}
		r.input(gopRun(0, h264, timeline(n), leadTen, leadGOP), leadBurst, leadFrame)
	}
	bound := leadBurst + media.MaxAnchorLead + leadSlack
	assert.LessOrEqual(t, r.max, bound, "the largest lead")
	for n, lead := range r.ends {
		assert.LessOrEqual(t, lead, bound, "input %d ends ahead", n)
		assert.GreaterOrEqual(t, lead, time.Duration(0), "input %d ends behind", n)
	}
	eps := r.c.Epochs()
	require.Len(t, eps, inputs)
	requireNoOverlap(t, r.c)
	for _, e := range eps {
		assert.Equal(t, e.Wall, e.Wall.Truncate(time.Millisecond), "epoch %d", e.ID)
	}
	st := r.c.Stats()
	assert.Positive(t, st.DroppedLead)
	assert.Zero(t, st.DriftBreaks)
	requireConform(t, r.out)
}

// An input that takes over a stream that is level with arrival keeps its
// whole backlog: nothing is dropped while the lead is within MaxAnchorLead.
// The next input finds the stream 2 s ahead: its backlog, which would be
// shown 2 s after it came, is dropped, and it starts at its next keyframe.
func TestLeadKeepsBacklogWhenLevel(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
	r.input(gopRun(0, h264, timeline(0), leadTen, leadGOP), 0, 0)
	r.c.Break(true)
	r.input(gopRun(0, h264, timeline(1), leadTen, leadGOP), leadBurst, leadFrame)
	assert.Zero(t, r.c.Stats().DroppedLead)
	assert.Equal(t, []int{leadTen, leadTen}, r.kept)
	eps := r.c.Epochs()
	require.Len(t, eps, 2)
	// Its wall is where the first input's presentation ends: its arrival.
	assert.Equal(t, leadT0.Add(10*time.Second), eps[1].Wall)
	assert.InDelta(t, leadBurst, r.ends[1], float64(leadSlack))

	r.c.Break(true)
	r.input(gopRun(0, h264, timeline(2), leadTen, leadGOP), leadBurst, leadFrame)
	st := r.c.Stats()
	// The backlog is one GOP, which the next keyframe replaces: it arrives
	// before the previous epoch's end.
	assert.Equal(t, uint64(leadGOP), st.DroppedLead)
	assert.Zero(t, st.DroppedBeforeKey)
	assert.Equal(t, leadTen-leadGOP, r.kept[2])
	assert.InDelta(t, leadBurst, r.ends[2], float64(leadSlack), "no further ahead than before")
	requireNoOverlap(t, r.c)
	requireConform(t, r.out)
}

// A stream that is already far ahead (its first input handed over 10 s) gives
// the lead back at the switch: the next input's frames are dropped until its
// arrival is within MaxAnchorLead of the previous epoch's end, so viewers,
// who are that far behind, see the old input to its end and then the new one.
func TestLeadGivenBackWhenAhead(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
	r.input(videoRun(timeline(0), 2*leadTen), 10*time.Second, 0)
	assert.InDelta(t, 10*time.Second, r.ends[0], float64(leadSlack))
	r.c.Break(true)
	r.input(videoRun(timeline(1), 2*leadTen), 0, leadFrame)

	st := r.c.Stats()
	// 9 s of arrivals, then up to the keyframe at 9 s.
	assert.Equal(t, framesIn(9*time.Second), st.DroppedLead+st.DroppedBeforeKey)
	assert.GreaterOrEqual(t, st.DroppedLead, framesIn(9*time.Second)-videoGOP)
	assert.LessOrEqual(t, r.ends[1], media.MaxAnchorLead+leadSlack)
	assert.GreaterOrEqual(t, r.ends[1], time.Duration(0))
	requireNoOverlap(t, r.c)
	requireConform(t, r.out)
}

// Only the backlog's excess goes. The stream is 3 s ahead and the input hands
// over 4 s in GOPs of 1 s: its first 2 s would start more than MaxAnchorLead
// before the previous epoch's end, the rest is kept.
func TestLeadDropsOnlyTheExcess(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
	r.input(videoRun(timeline(0), leadTen), 3*time.Second, 0)
	r.c.Break(true)
	r.input(videoRun(timeline(1), leadTen), 4*time.Second, leadFrame)
	st := r.c.Stats()
	assert.Equal(t, framesIn(leadBurst), st.DroppedLead)
	assert.Zero(t, st.DroppedBeforeKey)
	assert.Equal(t, leadTen-int(framesIn(leadBurst)), r.kept[1])
	// 3 s ahead at the switch, and 2 s of backlog kept: its own 4 s plus 1 s.
	assert.InDelta(t, 5*time.Second, r.ends[1], float64(leadSlack))
	requireNoOverlap(t, r.c)
}

// A source that stalls after its first frame cannot hold the epoch back: a
// frame that arrives within MaxAnchorLead of the previous epoch's end is
// kept, whatever its timestamp.
func TestLeadDropEndsByArrival(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
	r.input(videoRun(timeline(0), leadTen), 5*time.Second, 0)
	r.c.Break(true)
	frames := videoRun(timeline(1), leadTen)
	r.input(frames[:1], 0, leadFrame)
	r.ends, r.kept = r.ends[:1], r.kept[:1]
	r.input(frames[1:], 0, 20*time.Second) // its second frame comes 20 s later, 40 ms on in its timestamps
	st := r.c.Stats()
	assert.Equal(t, uint64(1), st.DroppedLead)
	assert.Equal(t, uint64(videoGOP-1), st.DroppedBeforeKey)
	assert.Equal(t, leadTen-videoGOP, r.kept[1])
	assert.LessOrEqual(t, r.ends[1], leadSlack)
}

// Audio and video together: the epoch still starts on a keyframe with its
// audio aligned.
func TestLeadWithAudio(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: av, MaxDrift: driftMax})
	for n := range 12 {
		if n > 0 {
			r.c.Break(true)
		}
		from := timeline(n)
		v := gopRun(0, h264, from, leadTen, leadGOP)
		a := audioRun(from, int(10*media.ClockRate/aDur))
		r.input(mux(0, v, a), leadBurst, leadFrame)
	}
	assert.LessOrEqual(t, r.max, leadBurst+media.MaxAnchorLead+leadSlack)
	assert.Positive(t, r.c.Stats().DroppedLead)
	require.Len(t, r.c.Epochs(), 12)
	requireNoOverlap(t, r.c)
	requireConform(t, r.out)
}

// What the bound leaves alone: a paced live input (HLS pull) and a file,
// which the pipeline releases at real time against the wall, so they wait a
// lead out and must lose nothing; and a reader's discontinuity or a loop,
// which is no input switch.
func TestLeadLeavesOthersAlone(t *testing.T) {
	for _, tc := range []struct {
		name     string
		opt      Options
		newInput bool
	}{
		{"paced live", Options{Kinds: vOnly, MaxDrift: driftMax, DriftPositiveOnly: true}, true},
		{"not live", Options{Kinds: vOnly}, true},
		{"discontinuity", Options{Kinds: vOnly, MaxDrift: driftMax}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLeadRun(t, tc.opt)
			for n := range 5 {
				if n > 0 {
					r.c.Break(tc.newInput)
				}
				r.input(gopRun(0, h264, timeline(n), leadTen, leadGOP), leadBurst, leadFrame)
			}
			assert.Zero(t, r.c.Stats().DroppedLead)
			assert.Equal(t, []int{leadTen, leadTen, leadTen, leadTen, leadTen}, r.kept)
			requireNoOverlap(t, r.c)
		})
	}
}

// A switch after a gap longer than the lead (a failover takes the stall
// limit) finds the stream behind arrival: nothing is dropped and the epoch's
// wall is its arrival.
func TestLeadSwitchAfterGap(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
	for n := range 10 {
		if n > 0 {
			r.c.Break(true)
		}
		r.input(gopRun(0, h264, timeline(n), leadTen, leadGOP), leadBurst, 3*time.Second)
	}
	assert.Zero(t, r.c.Stats().DroppedLead)
	assert.LessOrEqual(t, r.max, leadBurst+leadSlack)
	eps := r.c.Epochs()
	require.Len(t, eps, 10)
	for n, e := range eps {
		// Each input takes 8 s to arrive and the next comes 3 s later.
		assert.Equal(t, leadT0.Add(3*time.Second+time.Duration(n)*(11*time.Second-leadFrame)), e.Wall, "epoch %d", e.ID)
	}
}

// A source that loops while the lead rule drops its start (its timestamps
// step back to where they began, as a looped TS file's do) starts the epoch
// on its new pass: the frames after the loop are no back steps.
func TestLeadDropAcrossLoop(t *testing.T) {
	// feed is one input of n passes, each a timeline of its own run.
	feed := func(r *leadRun, n int, pass func() []media.Frame) {
		for range n {
			r.ends, r.kept = r.ends[:1], r.kept[:1]
			r.input(pass(), 0, leadFrame)
		}
	}

	// The stream is 6 s ahead, so 5 s of arrivals are dropped, and the
	// input's passes are 3 s long: the second pass's last second is kept.
	t.Run("audio and video", func(t *testing.T) {
		r := newLeadRun(t, Options{Kinds: av, MaxDrift: driftMax})
		v := gopRun(0, h264, timeline(0), 2*leadTen, leadGOP)
		r.input(mux(0, v, audioRun(timeline(0), int(20*media.ClockRate/aDur))), 6*time.Second, 0)
		r.c.Break(true)
		feed(r, 3, func() []media.Frame {
			return mux(0, gopRun(0, h264, timeline(1), 75, videoGOP), audioRun(timeline(1), int(3*media.ClockRate/aDur)))
		})
		st := r.c.Stats()
		assert.Zero(t, st.DroppedBackStep)
		assert.Zero(t, st.DroppedStale)
		require.Len(t, r.c.Epochs(), 3) // the rest of the second pass, and the third
		assert.Len(t, onTrack(inEpoch(r.out, 2), 0), videoGOP, "the last GOP of the second pass")
		assert.LessOrEqual(t, r.ends[1], media.MaxAnchorLead+leadSlack)
		requireNoOverlap(t, r.c)
		requireConform(t, r.out)
	})

	// Video alone, one keyframe a pass: the stream is 3 s ahead, and the
	// first pass is in hand when the second one's keyframe arrives, as the
	// previous epoch ends. The first pass's frames do not join the epoch, so
	// that keyframe, whose DTS is below theirs, starts it.
	t.Run("video alone", func(t *testing.T) {
		r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
		r.input(videoRun(timeline(0), leadTen), 3*time.Second, 0)
		r.c.Break(true)
		feed(r, 3, func() []media.Frame { return gopRun(0, h264, timeline(1), 75, 75) })
		st := r.c.Stats()
		assert.Zero(t, st.DroppedBackStep)
		assert.Equal(t, uint64(75), st.DroppedLead, "the first pass")
		requireNoPause(t, r.c)
		require.Len(t, r.c.Epochs(), 3)
		assert.Len(t, inEpoch(r.out, 2), 75, "the second pass")
		assert.Len(t, inEpoch(r.out, 3), 75, "the third pass")
		requireNoOverlap(t, r.c)
		requireConform(t, r.out)
	})
}

// requireNoPause checks that every epoch starts where the previous one ends,
// to the millisecond its wall is rounded up to.
func requireNoPause(t *testing.T, c *Clock) {
	t.Helper()
	requireNoOverlap(t, c)
	eps := c.Epochs()
	for n := 1; n < len(eps); n++ {
		end := eps[n-1].Wall.Add(media.ToDuration(eps[n].Start - eps[n-1].Start))
		require.LessOrEqual(t, eps[n].Wall.Sub(end), time.Millisecond, "the pause before epoch %d", eps[n].ID)
	}
}

// requireContiguous checks that track emitted every frame of its input from
// the first one on: its DTS go on by dur.
func requireContiguous(t *testing.T, frames []media.Frame, track int, dur int64) {
	t.Helper()
	fs := onTrack(frames, track)
	require.NotEmpty(t, fs)
	for i := 1; i < len(fs); i++ {
		require.Equal(t, dur, fs[i].DTS-fs[i-1].DTS, "track %d, frame %d", track, i)
	}
}

// A switch opens no pause that the new input's media can fill. Its GOPs are
// longer than the lead is, so the keyframe it took over on is too early and
// the next one arrives after the previous epoch's end: the epoch starts at
// the last keyframe before that end. The stream is as far ahead as that
// keyframe was early, which is no more than before, plus the input's own
// backlog; and every frame from the keyframe on is kept.
func TestLeadSwitchWithoutPause(t *testing.T) {
	const ms = time.Millisecond
	for _, tc := range []struct {
		name           string
		ahead, backlog time.Duration
		gop            int // frames
		from           int // the frame the epoch starts at
	}{
		{"1.2 s ahead, GOP 2 s", 1200 * ms, 0, 50, 0},
		{"1.5 s ahead, GOP 2 s", 1500 * ms, 0, 50, 0},
		{"1.5 s ahead, GOP 4 s", 1500 * ms, 0, 100, 0},
		{"1.5 s ahead, GOP 10 s", 1500 * ms, 0, 250, 0},
		{"3 s ahead, GOP 4 s", 3000 * ms, 0, 100, 0},
		{"3.6 s ahead, GOP 2 s", 3600 * ms, 0, 50, 50},
		{"6 s ahead, GOP 4 s", 6000 * ms, 0, 100, 100},
		{"1.5 s ahead, 0.3 s backlog, GOP 2 s", 1500 * ms, 300 * ms, 50, 0},
		{"2 s ahead, 0.5 s backlog, GOP 4 s", 2000 * ms, 500 * ms, 100, 0},
	} {
		for _, audio := range []bool{false, true} {
			name, kinds := tc.name, vOnly
			if audio {
				name, kinds = name+", with audio", av
			}
			t.Run(name, func(t *testing.T) {
				run := func(n, gop int) []media.Frame {
					v := gopRun(0, h264, timeline(n), 2*leadTen, gop)
					if !audio {
						return v
					}
					return mux(0, v, audioRun(timeline(n), int(20*media.ClockRate/aDur)))
				}
				r := newLeadRun(t, Options{Kinds: kinds, MaxDrift: driftMax})
				r.input(run(0, videoGOP), tc.ahead, 0)
				r.c.Break(true)
				r.input(run(1, tc.gop), tc.backlog, leadFrame)

				require.Len(t, r.c.Epochs(), 2)
				requireNoPause(t, r.c)
				second := inEpoch(r.out, 2)
				assert.Len(t, onTrack(second, 0), 2*leadTen-tc.from, "the video kept")
				requireContiguous(t, second, 0, vDur)
				if audio {
					requireContiguous(t, second, 1, aDur)
				}
				early := time.Duration(tc.from) * leadFrame
				assert.InDelta(t, tc.ahead-early+tc.backlog, r.ends[1], float64(leadSlack), "the lead after the switch")
				requireConform(t, r.out)
			})
		}
	}
}

// The keyframe in hand is not kept at any price: one that is more than
// maxHeldLead early would leave the stream that far ahead, so it is dropped,
// and the stream pauses until the next one.
func TestLeadHoldIsBounded(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
	r.input(videoRun(timeline(0), leadTen), 6*time.Second, 0)
	r.c.Break(true)
	r.input(gopRun(0, h264, timeline(1), 2*leadTen, leadTen), 0, leadFrame)
	eps := r.c.Epochs()
	require.Len(t, eps, 2)
	assert.Equal(t, leadTen, r.kept[1], "the second GOP")
	end := eps[0].Wall.Add(media.ToDuration(eps[1].Start - eps[0].Start))
	assert.InDelta(t, 4*time.Second, eps[1].Wall.Sub(end), float64(leadSlack), "the pause")
	assert.LessOrEqual(t, r.ends[1], leadSlack)
}

// Inputs with one keyframe each, which would keep the whole lead at every
// switch, and a backlog on top: the lead stays within maxHeldLead plus the
// backlog, also when each input is flushed before the previous epoch's end.
func TestLeadBoundedWithOneKeyframe(t *testing.T) {
	for _, frames := range []int{15, 60, leadTen} {
		r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
		for n := range 40 {
			if n > 0 {
				r.out = append(r.out, r.c.Flush()...)
				r.c.Break(true)
			}
			r.input(gopRun(0, h264, timeline(n), frames, frames), leadBurst, leadFrame)
		}
		r.out = append(r.out, r.c.Flush()...)
		last := r.out[len(r.out)-1]
		bound := maxHeldLead + leadBurst + leadSlack
		assert.LessOrEqual(t, r.max, bound, "%d frames an input", frames)
		assert.LessOrEqual(t, r.wallOf(last).Sub(r.now), bound, "%d frames an input, at the end", frames)
		requireNoOverlap(t, r.c)
		requireConform(t, r.out)
	}
}

// An input that ends before the previous epoch does gives what it has in
// hand to the stream when it is flushed.
func TestLeadFlushKeepsTheHold(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
	r.input(videoRun(timeline(0), leadTen), 3*time.Second, 0)
	r.c.Break(true)
	r.input(gopRun(0, h264, timeline(1), 25, 25), 0, leadFrame)
	assert.Zero(t, r.kept[1], "in hand")
	assert.Len(t, r.c.Flush(), 25)
	assert.Zero(t, r.c.Stats().DroppedLead)
	requireNoPause(t, r.c)
}

// Audio that starts after the input's keyframe: once a keyframe is let
// through, the rule looks at no frame after it, so the video that follows is
// kept while the epoch waits for the audio.
func TestLeadAudioStartsLate(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: av, MaxDrift: driftMax})
	first := gopRun(0, h264, timeline(0), leadTen, leadGOP)
	r.input(mux(0, first, audioRun(timeline(0), int(10*media.ClockRate/aDur))), 500*time.Millisecond, 0)
	r.c.Break(true)
	v := gopRun(0, h264, timeline(1), leadTen, leadGOP)
	r.input(mux(0, v, audioRun(timeline(1)+5*vDur, int(9*media.ClockRate/aDur))), 0, leadFrame)
	second := inEpoch(r.out, 2)
	assert.Len(t, onTrack(second, 0), leadTen)
	requireContiguous(t, second, 0, vDur)
	st := r.c.Stats()
	assert.Zero(t, st.DroppedLead+st.DroppedBeforeKey)
}

// A pending epoch that restarts (a second Break before the epoch is
// released) is still the first of its input, whatever the second one was.
func TestLeadRestartKeepsTheRule(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
	r.input(videoRun(timeline(0), leadTen), 5*time.Second, 0)
	r.c.Break(true)
	r.input(videoRun(timeline(1), 10), 0, leadFrame)
	r.c.Break(false) // a discontinuity of the new input
	r.input(videoRun(timeline(2), leadTen), leadBurst, leadFrame)
	assert.LessOrEqual(t, r.ends[2], leadBurst+media.MaxAnchorLead+leadSlack)
	requireNoPause(t, r.c)
	requireConform(t, r.out)
}

// A jump forward of the new input's timestamps while the rule drops its
// start is no backlog: the frames after it count from their own arrival, so
// the epoch does not start seconds early on them.
func TestLeadDropAcrossJump(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
	r.input(videoRun(timeline(0), leadTen), 8*time.Second, 0)
	r.c.Break(true)
	r.input(videoRun(timeline(1), 25), 0, leadFrame)
	r.ends, r.kept = r.ends[:1], r.kept[:1]
	r.input(videoRun(timeline(1)+20*media.ClockRate, leadTen), 0, leadFrame)
	assert.LessOrEqual(t, r.ends[1], media.MaxAnchorLead+leadSlack)
	requireNoPause(t, r.c)
	requireConform(t, r.out)
}

// Audio that arrives 200 ms before the video it is shown with: when a newer
// keyframe replaces the one in hand, the audio presented from it on stays.
func TestLeadHoldKeepsEarlyAudio(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: av, MaxDrift: driftMax})
	run := func(n int) []media.Frame {
		return mux(-media.ClockRate/5, gopRun(0, h264, timeline(n), leadTen, leadGOP), audioRun(timeline(n), int(10*media.ClockRate/aDur)))
	}
	r.input(run(0), 3600*time.Millisecond, 0)
	r.c.Break(true)
	r.input(run(1), 0, leadFrame)
	second := inEpoch(r.out, 2)
	assert.Len(t, onTrack(second, 0), leadTen-leadGOP)
	assert.Less(t, onTrack(second, 1)[0].PTS-onTrack(second, 0)[0].PTS, int64(aDur), "the audio starts with the video")
	requireNoPause(t, r.c)
	requireConform(t, r.out)
}

// A configuration change of the track in hand, on a frame that is no
// keyframe: the frames in hand go with their keyframe, though the next one
// comes after the previous epoch's end, and the epoch starts on the new
// configuration alone.
func TestLeadHoldConfigChange(t *testing.T) {
	r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
	r.input(videoRun(timeline(0), leadTen), 3*time.Second, 0)
	r.c.Break(true)
	other := *h264
	frames := gopRun(0, h264, timeline(1), leadTen, leadTen)
	for i := range frames[10:] {
		frames[10+i].Config = &other
	}
	const key = 90 // 3.6 s, the stream being 3 s ahead
	frames[key].Key = true
	r.input(frames, 0, leadFrame)
	second := inEpoch(r.out, 2)
	require.Len(t, second, leadTen-key)
	for _, f := range second {
		require.Same(t, &other, f.Config)
	}
	st := r.c.Stats()
	assert.Equal(t, uint64(key), st.DroppedLead+st.DroppedBeforeKey)
	requireNoOverlap(t, r.c)
	requireConform(t, r.out)
}
