package live

import (
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
)

// livePackager is a packager on a clock that follows the media fed to it, a
// source with a keyframe every second.
type livePackager struct {
	p   *Packager
	clk *fakeNow
	at  int64 // seconds fed
	cfg *media.TrackConfig
}

func newLivePackager(t *testing.T, opt Options) *livePackager {
	t.Helper()
	h := hub.New(hub.Options{})
	h.SetAnchor(media.Anchor{Epoch: 1, Start: 0, Wall: t0})
	l := &livePackager{clk: &fakeNow{t: t0}, cfg: h264Config(t)}
	opt.Now = l.clk.Now
	l.p = NewPackager(h, opt)
	return l
}

// feed hands the packager sec seconds of video in real time.
func (l *livePackager) feed(sec int) {
	for _, d := range synthRate(l.cfg, 1, l.at*media.ClockRate, 25*sec, 3600, 25) {
		l.clk.Set(t0.Add(media.ToDuration(d.Frame.PTS)))
		l.p.Handle(d)
	}
	l.at += int64(sec)
	l.clk.Set(t0.Add(time.Duration(l.at) * time.Second))
}

// durations are the EXTINFs of a playlist, in whole seconds.
func durations(t *testing.T, h http.Handler, path string) (td int, first uint64, secs []int) {
	t.Helper()
	pl := media3(t, h, path)
	for _, s := range pl.Segments {
		assert.False(t, s.Discontinuity)
		secs = append(secs, int(s.Duration.Round(time.Second)/time.Second))
	}
	return pl.TargetDuration, pl.MediaSequence, secs
}

// TestSegmentsAndWindow: segments of 1, 4 and 10 s in windows of 3 and 12,
// as every playlist and the manifest list them.
func TestSegmentsAndWindow(t *testing.T) {
	for _, c := range []struct{ sec, window int }{{1, 3}, {1, 12}, {4, 3}, {4, 12}, {10, 3}, {10, 12}} {
		t.Run(strconv.Itoa(c.sec)+"s x "+strconv.Itoa(c.window), func(t *testing.T) {
			l := newLivePackager(t, Options{Target: int64(c.sec) * media.ClockRate, Window: c.window})
			l.feed(c.sec*(c.window+2) + 1)
			srv := serve(l.p)
			for _, path := range []string{"/live/s/hls/index.m3u8", "/live/s/cmaf/v0.m3u8"} {
				td, first, secs := durations(t, srv, path)
				assert.Equal(t, c.sec, td, path)
				assert.EqualValues(t, 2, first, path)
				assert.Len(t, secs, c.window, path)
				for _, s := range secs {
					assert.Equal(t, c.sec, s, path)
				}
			}
			m := mpdOf(t, srv)
			sec := time.Duration(c.sec) * time.Second
			assert.Equal(t, sec, time.Duration(m.MinimumUpdatePeriod))
			assert.Equal(t, sec, time.Duration(m.MinBufferTime))
			assert.Equal(t, time.Duration(c.window)*sec, time.Duration(m.TimeShiftBufferDepth))
			assert.Equal(t, 3*sec, time.Duration(m.SuggestedPresentationDelay))
			assert.LessOrEqual(t, m.SuggestedPresentationDelay, m.TimeShiftBufferDepth)

			// A slow player finishes a segment that just left the window.
			code, _ := get(t, srv, "/live/s/hls/1.ts")
			assert.Equal(t, http.StatusOK, code)
			assert.Equal(t, sec, l.p.LongestSegment())
		})
	}
}

// TestSetSegmentsShorter lowers the segments from 4 s to 1 s while playlists
// are read: nothing is lost or renumbered, and the target duration falls
// once no segment of before is listed.
func TestSetSegmentsShorter(t *testing.T) {
	l := newLivePackager(t, Options{Target: 4 * media.ClockRate, Window: 3})
	srv := serve(l.p)
	paths := []string{"/live/s/hls/index.m3u8", "/live/s/cmaf/v0.m3u8"}
	w := newWatch(t, srv, paths[1])
	l.feed(19) // 0..3 closed, the fifth 3 s in
	w.check("before")
	l.p.SetSegments(media.ClockRate, 3, 10*media.ClockRate)
	assert.EqualValues(t, media.ClockRate, l.p.Target())
	for _, c := range []struct {
		feed, td int
		first    uint64
		secs     []int
	}{
		{0, 4, 1, []int{4, 4, 4}},
		{1, 4, 2, []int{4, 4, 3}}, // the open one ended at its next keyframe
		{1, 4, 3, []int{4, 3, 1}},
		{1, 4, 4, []int{3, 1, 1}}, // it was opened before the call
		{1, 1, 5, []int{1, 1, 1}},
	} {
		l.feed(c.feed)
		w.check("after the edit")
		for _, path := range paths {
			td, first, secs := durations(t, srv, path)
			assert.Equal(t, c.td, td, path)
			assert.Equal(t, c.first, first, path)
			assert.Equal(t, c.secs, secs, path)
		}
	}
	assert.Equal(t, 4*time.Second, l.p.LongestSegment(), "the ones of 4 s are still served")
	l.feed(40)
	assert.Equal(t, time.Second, l.p.LongestSegment())
	assert.Zero(t, l.p.Errors())
}

// TestSetSegmentsLonger raises the segments from 1 s to 4 s: the target
// duration rises at once, before a longer segment is listed.
func TestSetSegmentsLonger(t *testing.T) {
	l := newLivePackager(t, Options{Target: media.ClockRate, Window: 4})
	srv := serve(l.p)
	l.feed(6)
	l.p.SetSegments(4*media.ClockRate, 4, 0)
	td, _, secs := durations(t, srv, "/live/s/cmaf/v0.m3u8")
	assert.Equal(t, 4, td)
	assert.Equal(t, []int{1, 1, 1, 1}, secs)
	assert.Equal(t, 4*time.Second, l.p.LongestSegment())
	l.feed(16)
	td, _, secs = durations(t, srv, "/live/s/cmaf/v0.m3u8")
	assert.Equal(t, 4, td)
	assert.Equal(t, []int{4, 4, 4, 4}, secs)
}

// TestSetSegmentsWindow: a shorter window drops the oldest segments at once,
// from the playlists and the manifest but not from the URLs; a longer one
// fills as segments come; 0 is the default.
func TestSetSegmentsWindow(t *testing.T) {
	l := newLivePackager(t, Options{Target: media.ClockRate, Window: 12})
	srv := serve(l.p)
	l.feed(15)
	l.p.SetSegments(media.ClockRate, 3, 0)
	_, first, secs := durations(t, srv, "/live/s/hls/index.m3u8")
	assert.EqualValues(t, 11, first)
	assert.Len(t, secs, 3)
	m := mpdOf(t, srv)
	require.Len(t, m.Periods, 1)
	assert.Equal(t, 3*time.Second, time.Duration(m.TimeShiftBufferDepth))
	assert.Len(t, m.Periods[0].AdaptationSets[0].SegmentTemplate.Timeline.S, 3)
	code, _ := get(t, srv, "/live/s/hls/4.ts")
	assert.Equal(t, http.StatusOK, code, "a player at the old edge finishes")

	l.p.SetSegments(media.ClockRate, 5, 0)
	l.feed(1)
	_, first, secs = durations(t, srv, "/live/s/hls/index.m3u8")
	assert.EqualValues(t, 11, first, "a segment that left does not come back")
	assert.Len(t, secs, 4)

	l.p.SetSegments(0, 0, 0)
	snap := l.p.Snapshot()
	assert.EqualValues(t, defaultTarget, snap.Target)
	assert.Equal(t, defaultWindow, snap.Window)
}

// TestSetSegmentsLongerShorterWindow: from 12 segments of 1 s to 3 of 4 s,
// the playlists keep three target durations of what they listed (RFC 8216
// §6.2.2), and the window comes down to 3 as the longer segments come.
func TestSetSegmentsLongerShorterWindow(t *testing.T) {
	l := newLivePackager(t, Options{Target: media.ClockRate, Window: 12})
	srv := serve(l.p)
	l.feed(16) // 0..14 closed, the sixteenth open and ending at its next keyframe
	l.p.SetSegments(4*media.ClockRate, 3, 0)
	ones := func(n int, more ...int) []int { return append(slices.Repeat([]int{1}, n), more...) }
	for _, c := range []struct {
		feed  int
		first uint64
		secs  []int
	}{
		{0, 3, ones(12)},
		{4, 7, ones(8, 4)},
		{4, 11, ones(4, 4, 4)},
		{4, 15, []int{4, 4, 4}},
		{4, 16, []int{4, 4, 4}},
	} {
		l.feed(c.feed)
		for _, path := range []string{"/live/s/hls/index.m3u8", "/live/s/cmaf/v0.m3u8"} {
			td, first, secs := durations(t, srv, path)
			assert.Equal(t, 4, td, path)
			assert.Equal(t, c.first, first, path)
			assert.Equal(t, c.secs, secs, path)
		}
		m := mpdOf(t, srv)
		assert.Equal(t, 12*time.Second, time.Duration(m.TimeShiftBufferDepth))
		assert.Equal(t, 12*time.Second, time.Duration(m.SuggestedPresentationDelay))
	}
}

func TestWriteTimeout(t *testing.T) {
	const base = 10 * time.Second
	for seg, want := range map[time.Duration]time.Duration{
		0: base, 2 * time.Second: base, 5 * time.Second: base,
		10 * time.Second: 20 * time.Second, 20 * time.Second: 40 * time.Second,
	} {
		assert.Equal(t, want, WriteTimeout(base, seg), seg)
	}
}
