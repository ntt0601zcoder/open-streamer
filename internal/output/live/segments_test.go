package live

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
)

// livePackager is a packager on a clock that follows the media fed to it, a
// source with a keyframe every key seconds, 1 at first.
type livePackager struct {
	p   *Packager
	clk *fakeNow
	at  int64 // seconds fed
	key int
	cfg *media.TrackConfig
}

func newLivePackager(t *testing.T, opt Options) *livePackager {
	t.Helper()
	h := hub.New(hub.Options{})
	h.SetAnchor(media.Anchor{Epoch: 1, Start: 0, Wall: t0})
	l := &livePackager{clk: &fakeNow{t: t0}, key: 1, cfg: h264Config(t)}
	opt.Now = l.clk.Now
	l.p = NewPackager(h, opt)
	return l
}

// feed hands the packager sec seconds of video in real time.
func (l *livePackager) feed(sec int) {
	for i, d := range synthRate(l.cfg, 1, l.at*media.ClockRate, 25*sec, 3600, 25) {
		d.Frame.Key = (int(l.at)*25+i)%(25*l.key) == 0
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
// are read: nothing is lost or renumbered. The playlists list three of the
// segments of 4 s until the last of them has gone, and as much again for the
// players that read the target duration of 4 s; only then does the window
// come down to three segments of 1 s.
func TestSetSegmentsShorter(t *testing.T) {
	l := newLivePackager(t, Options{Target: 4 * media.ClockRate, Window: 3})
	srv := serve(l.p)
	paths := []string{"/live/s/hls/index.m3u8", "/live/s/cmaf/v0.m3u8"}
	w := newWatch(t, srv, paths[1])
	l.feed(19) // 0..3 closed, the fifth 3 s in
	w.check("before")
	l.p.SetSegments(media.ClockRate, 3, 10*media.ClockRate)
	assert.EqualValues(t, media.ClockRate, l.p.Target())
	ones := func(n int, before ...int) []int { return append(before, slices.Repeat([]int{1}, n)...) }
	for _, c := range []struct {
		feed, td int
		first    uint64
		secs     []int
	}{
		{0, 4, 1, []int{4, 4, 4}},
		{1, 4, 1, []int{4, 4, 4, 3}}, // the open one ended at its next keyframe
		{1, 4, 2, ones(1, 4, 4, 3)},
		{4, 4, 3, ones(5, 4, 3)},
		{4, 4, 4, ones(9, 3)}, // it was opened before the call
		{3, 1, 5, ones(12)},
		{11, 1, 16, ones(12)},
		{1, 1, 26, ones(3)},
		{1, 1, 27, ones(3)},
	} {
		for range c.feed {
			l.feed(1)
			w.check("after the edit")
		}
		for _, path := range paths {
			td, first, secs := durations(t, srv, path)
			assert.Equal(t, c.td, td, path)
			assert.Equal(t, c.first, first, path)
			assert.Equal(t, c.secs, secs, path)
		}
		// While more is listed than the new window, the manifest says that all of it is available.
		sum := 0
		for _, s := range c.secs {
			sum += s
		}
		m := mpdOf(t, srv)
		assert.GreaterOrEqual(t, time.Duration(m.TimeShiftBufferDepth), time.Duration(sum)*time.Second, "%v listed", c.secs)
	}
	l.feed(40)
	assert.Equal(t, time.Second, l.p.LongestSegment())
	assert.Zero(t, l.p.Errors())
}

// TestSetSegmentsPollers edits the segments while players read a playlist
// once per one and a half of the target duration they read last: none of them
// misses a segment, and the playlist never loses one while the rest lasts
// less than three target durations (RFC 8216 §6.2.2).
func TestSetSegmentsPollers(t *testing.T) {
	type set struct{ sec, window int }
	for _, c := range []struct {
		name  string
		key   int // seconds between keyframes
		sets  []set
		every int // seconds between two edits
	}{
		{"10x3 to 1x3", 1, []set{{10, 3}, {1, 3}}, 0},
		{"10x6 to 1x6", 1, []set{{10, 6}, {1, 6}}, 0},
		{"10x30 to 1x3", 1, []set{{10, 30}, {1, 3}}, 0},
		{"10x6 to 2x6", 1, []set{{10, 6}, {2, 6}}, 0},
		{"4x3 to 1x3", 1, []set{{4, 3}, {1, 3}}, 0},
		{"4x3 to 1x12", 1, []set{{4, 3}, {1, 12}}, 0},
		{"1x12 to 4x3", 1, []set{{1, 12}, {4, 3}}, 0},
		{"1x60 to 10x3", 1, []set{{1, 60}, {10, 3}}, 0},
		{"segments of 3 s to 6 s", 3, []set{{1, 12}, {4, 3}}, 0},
		{"segments of 9 s to 3 s", 3, []set{{7, 3}, {1, 3}}, 0},
		{"down twice", 1, []set{{10, 3}, {4, 3}, {1, 3}}, 7},
		{"down, then up", 1, []set{{10, 3}, {1, 3}, {4, 3}}, 25},
		{"down, then up at the end", 1, []set{{10, 3}, {1, 3}, {4, 3}}, 65},
		{"down, then a shorter window", 1, []set{{10, 6}, {1, 12}, {1, 3}}, 15},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLivePackager(t, Options{Target: int64(c.sets[0].sec) * media.ClockRate, Window: c.sets[0].window})
			l.key = c.key
			srv := serve(l.p)
			const path = "/live/s/cmaf/v0.m3u8"
			type player struct {
				next int64 // when it reads the playlist again
				seen uint64
			}
			var players []*player
			start := uint64(0)
			poll := func() {
				td, first, secs := durations(t, srv, path)
				sum := 0
				for _, s := range secs {
					sum += s
				}
				if first > start {
					require.GreaterOrEqual(t, sum, 3*td, "at %d s: target duration %d, segments %v", l.at, td, secs)
				}
				start = first
				for i, p := range players {
					if l.at < p.next {
						continue
					}
					require.LessOrEqual(t, first, p.seen+1, "at %d s: player %d lost segments", l.at, i)
					p.seen, p.next = first+uint64(len(secs))-1, l.at+int64(td*3/2)
				}
			}
			l.feed(c.sets[0].window*c.sets[0].sec*3 + 40)
			td, first, secs := durations(t, srv, path)
			for i := range max(1, td*3/2) { // the players read at different times
				players = append(players, &player{next: l.at + int64(i), seen: first + uint64(len(secs)) - 1})
			}
			for range 15 {
				l.feed(1)
				poll()
			}
			for i, s := range c.sets[1:] {
				if i > 0 {
					for range c.every {
						l.feed(1)
						poll()
					}
				}
				l.p.SetSegments(int64(s.sec)*media.ClockRate, s.window, 0)
				poll()
			}
			for range 100 {
				l.feed(1)
				poll()
			}
			last := c.sets[len(c.sets)-1]
			want := (last.sec + c.key - 1) / c.key * c.key
			td, _, secs = durations(t, srv, path)
			assert.Equal(t, want, td)
			assert.Equal(t, slices.Repeat([]int{want}, last.window), secs)
		})
	}
}

// TestWindowThreeTargets: a playlist never loses a segment while what stays
// lasts less than three target durations (RFC 8216 §6.2.2), whatever the
// segments' length, in the steady state too: a window of 3 lists a fourth
// segment when the length is rounded up, and more after a long one.
func TestWindowThreeTargets(t *testing.T) {
	const target = 2 * media.ClockRate
	for _, c := range []struct {
		gop, long, window int // frames between keys, and once between two; 25 a second
		listed            int
	}{
		{50, 0, 3, 3},
		{60, 0, 3, 3},
		{63, 0, 3, 4},
		{65, 0, 3, 4},
		{70, 0, 3, 4},
		{63, 0, 4, 4},
		{63, 0, 6, 6},
		{50, 150, 3, 9}, // a target duration of 6 s for good
		{50, 150, 6, 9},
		{50, 150, 12, 12},
	} {
		t.Run(fmt.Sprintf("a key every %d frames, one after %d, x %d", c.gop, c.long, c.window), func(t *testing.T) {
			l := newLivePackager(t, Options{Target: target, Window: c.window})
			srv := serve(l.p)
			paths := []string{"/live/s/hls/index.m3u8", "/live/s/cmaf/v0.m3u8"}
			first := map[string]uint64{}
			key := 0
			for i, d := range synthRate(l.cfg, 1, 0, 25*120, 3600, 25) {
				gop := c.gop
				if c.long > 0 && key == 10*c.gop {
					gop = c.long
				}
				d.Frame.Key = i == 0 || i == key+gop
				if d.Frame.Key {
					key = i
				}
				l.clk.Set(t0.Add(media.ToDuration(d.Frame.PTS)))
				l.p.Handle(d)
				if !d.Frame.Key || i == 0 {
					continue
				}
				for _, path := range paths {
					pl := media3(t, srv, path)
					var sum time.Duration
					for _, s := range pl.Segments {
						sum += s.Duration
					}
					if pl.MediaSequence > first[path] {
						require.GreaterOrEqual(t, sum, 3*time.Duration(pl.TargetDuration)*time.Second,
							"%s at frame %d: %d segments, target duration %d", path, i, len(pl.Segments), pl.TargetDuration)
						first[path] = pl.MediaSequence
					}
				}
			}
			for _, path := range paths {
				assert.Len(t, media3(t, srv, path).Segments, c.listed, path)
				assert.Positive(t, first[path], path)
			}
			assert.Zero(t, l.p.Errors())
		})
	}
}

// TestWindowThreeTargetsOfParts: the target duration may come from what a
// playlist lists beside the segments, which round to 2 s here: an audio part
// of 2.56 s, and the TS of a rung that goes on after rung 0 has stopped. The
// playlists are read once, at the end, so none of them has said 3 s before.
func TestWindowThreeTargetsOfParts(t *testing.T) {
	aac, err := media.NewAACConfig([]byte{0x15, 0x90}) // 8 kHz: a frame lasts 128 ms
	require.NoError(t, err)
	const gop, frame = 62 * 3600, 1024 * media.ClockRate / 8000
	check := func(t *testing.T, srv http.Handler, path string) {
		t.Helper()
		pl := media3(t, srv, path)
		var sum time.Duration
		for _, s := range pl.Segments {
			sum += s.Duration
		}
		assert.Positive(t, pl.MediaSequence, path)
		assert.Equal(t, 3, pl.TargetDuration, path)
		assert.GreaterOrEqual(t, sum, 9*time.Second, "%s lists %d", path, len(pl.Segments))
	}

	t.Run("an audio part", func(t *testing.T) {
		l := newLivePackager(t, Options{Target: 2 * media.ClockRate, Window: 3})
		audio := int64(0)
		for _, d := range synthRate(l.cfg, 1, 0, 62*9+1, 3600, 62) {
			for ; audio < d.Frame.PTS; audio += frame {
				l.p.Handle(hub.Delivery{Frame: media.Frame{
					Track: 1, Config: aac, PTS: audio, DTS: audio, Key: true, Data: [][]byte{{0x21, 0x00}}, Epoch: 1,
				}})
			}
			l.clk.Set(t0.Add(media.ToDuration(d.Frame.PTS)))
			l.p.Handle(d)
		}
		check(t, serve(l.p), "/live/s/cmaf/v0.m3u8")
		assert.Zero(t, l.p.Errors())
	})

	t.Run("a rung's TS", func(t *testing.T) {
		const epochs = 9
		h := hub.New(hub.Options{})
		p := NewPackager(h, Options{Target: 2 * media.ClockRate, Window: 3, ABR: true, Now: farFuture})
		for e := range uint32(epochs) {
			start := int64(e) * (gop + 3600)
			h.SetAnchor(media.Anchor{Epoch: e + 1, Start: start, Wall: t0.Add(media.ToDuration(start))})
			for _, d := range synthLadderRate(t, e+1, start, 63, 3600, 63) {
				if d.Frame.Track == 0 && d.Frame.PTS >= start+gop {
					continue // rung 0 stops one frame early
				}
				p.Handle(d)
			}
		}
		p.End()
		check(t, serve(p), "/live/s/hls/v0.m3u8")
		assert.Zero(t, p.Errors())
	})

	// Each on its own: the parts of a ladder cover the TS of its rungs.
	e := EpochInfo{Tracks: []EpochTrack{{Track: 1, Config: aac}}}
	for name, seg := range map[string]SegmentInfo{
		"part": {Duration: gop, Parts: []CMAFPart{{Track: 1, Timing: fmp4.Timing{Duration: 20 * 1024}}}},
		"TS":   {Duration: gop, VariantTS: []VariantTS{{Track: 1, Duration: gop + 3600}}},
	} {
		assert.Equal(t, 3, longestExtinf(seg, e), name)
	}
	assert.Equal(t, 2, longestExtinf(SegmentInfo{Duration: gop}, e))
}

// TestWindowAfterLowerTarget: a target duration that a lower target took
// back holds nothing any more, also when a playlist read once under it is
// never read again.
func TestWindowAfterLowerTarget(t *testing.T) {
	l := newLivePackager(t, Options{Target: 10 * media.ClockRate, Window: 3})
	srv := serve(l.p)
	l.feed(45)
	td, _, _ := durations(t, srv, "/live/s/hls/index.m3u8")
	assert.Equal(t, 10, td)
	l.p.SetSegments(media.ClockRate, 3, 0)
	l.feed(120)
	assert.Len(t, l.p.Snapshot().Segments, 3)
	td, _, secs := durations(t, srv, "/live/s/cmaf/v0.m3u8")
	assert.Equal(t, 1, td)
	assert.Equal(t, []int{1, 1, 1}, secs)
}

// TestSetSegmentsUnderLongerTarget lowers the segments while the playlist
// says a target duration above both targets, that of keyframes which came
// every 9 s, and lists no segment of that length any more: a player reads it
// by those 9 s all the same, so no segment leaves until the rest lasts three
// times that.
func TestSetSegmentsUnderLongerTarget(t *testing.T) {
	l := newLivePackager(t, Options{Target: 2 * media.ClockRate, Window: 3})
	srv := serve(l.p)
	const path = "/live/s/cmaf/v0.m3u8"
	l.key = 9
	l.feed(45)
	td, _, _ := durations(t, srv, path)
	require.Equal(t, 9, td)
	l.key = 1
	l.feed(40)
	td, start, secs := durations(t, srv, path)
	require.Equal(t, 9, td)
	require.Equal(t, slices.Repeat([]int{2}, 14), secs, "three times the 9 s, which hold for good")

	l.p.SetSegments(media.ClockRate, 3, 0)
	left := 0
	for range 60 {
		l.feed(1)
		var first uint64
		td, first, secs = durations(t, srv, path)
		if first > start {
			sum := 0
			for _, s := range secs {
				sum += s
			}
			require.GreaterOrEqual(t, sum, 3*td, "at %d s: target duration %d, segments %v", l.at, td, secs)
			left++
		}
		start = first
	}
	assert.Positive(t, left)
	assert.Equal(t, 1, td)
	assert.Equal(t, []int{1, 1, 1}, secs)
}

// TestSetSegmentsBeforeFirst: a change before the first segment leaves no
// playlist to keep, so the window is the new one from the start.
func TestSetSegmentsBeforeFirst(t *testing.T) {
	l := newLivePackager(t, Options{Target: 10 * media.ClockRate, Window: 3})
	srv := serve(l.p)
	l.feed(1)
	l.p.SetSegments(media.ClockRate, 3, 0)
	l.feed(8)
	td, _, secs := durations(t, srv, "/live/s/cmaf/v0.m3u8")
	assert.Equal(t, 1, td)
	assert.Equal(t, []int{1, 1, 1}, secs)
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

// deadlineWriter records the write deadline of a response.
type deadlineWriter struct {
	*httptest.ResponseRecorder
	left time.Duration
}

func (w *deadlineWriter) SetWriteDeadline(at time.Time) error {
	w.left = time.Until(at)
	return nil
}

// TestSegmentWriteDeadline: a segment of 10 s has twice the time a playlist
// has to be read.
func TestSegmentWriteDeadline(t *testing.T) {
	l := newLivePackager(t, Options{Target: 10 * media.ClockRate, Window: 3})
	l.feed(31)
	srv := serve(l.p)
	for path, want := range map[string]time.Duration{
		"/live/s/hls/index.m3u8": defaultWriteTimeout,
		"/live/s/cmaf/index.mpd": defaultWriteTimeout,
		"/live/s/hls/1.ts":       2 * defaultWriteTimeout,
		"/live/s/cmaf/0-1.m4s":   2 * defaultWriteTimeout,
	} {
		w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
		srv.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, w.Code, path)
		assert.InDelta(t, want.Seconds(), w.left.Seconds(), 5, path)
	}
}
