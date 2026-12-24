package clock

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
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
	// The backlog is one GOP: its first second is too early, and the rest
	// has no keyframe to start on.
	assert.Equal(t, framesIn(time.Second), st.DroppedLead)
	assert.Equal(t, uint64(leadGOP), st.DroppedLead+st.DroppedBeforeKey)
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

	// Video alone, one keyframe a pass: the stream is 3 s ahead, the first
	// pass's keyframe is too early, and its frames after the first 2 s have
	// no keyframe to start on. They do not join the epoch, so the second
	// pass's keyframe, whose DTS is below theirs, starts it.
	t.Run("video alone", func(t *testing.T) {
		r := newLeadRun(t, Options{Kinds: vOnly, MaxDrift: driftMax})
		r.input(videoRun(timeline(0), leadTen), 3*time.Second, 0)
		r.c.Break(true)
		feed(r, 3, func() []media.Frame { return gopRun(0, h264, timeline(1), 75, 75) })
		st := r.c.Stats()
		assert.Zero(t, st.DroppedBackStep)
		assert.Equal(t, uint64(75), st.DroppedLead+st.DroppedBeforeKey, "the first pass")
		assert.Equal(t, framesIn(leadBurst), st.DroppedLead)
		require.Len(t, r.c.Epochs(), 3)
		assert.Len(t, inEpoch(r.out, 2), 75, "the second pass")
		assert.Len(t, inEpoch(r.out, 3), 75, "the third pass")
		requireNoOverlap(t, r.c)
		requireConform(t, r.out)
	})
}
