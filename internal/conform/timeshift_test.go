package conform

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// clipRun returns n one-second segments of h264_aac.ts's video and audio,
// back to back from stream time at: the clip's keyframe-cut segments
// repeated, each audio segment trimmed to one second's 47 frames.
func clipRun(t *testing.T, n int, at int64) (video, audio [][]media.Frame) {
	t.Helper()
	vs := videoSegs(t)
	as := audioSegs(t, vs)
	k := len(vs)
	for i := range n {
		d := at + int64(i/k*k)*media.ClockRate
		video = append(video, shifted(vs[i%k], d))
		audio = append(audio, shifted(as[i%k][:47], d))
	}
	return video, audio
}

// moved returns the segments moved later by d ticks.
func moved(segs [][]media.Frame, d int64) [][]media.Frame {
	out := make([][]media.Frame, len(segs))
	for i, s := range segs {
		out[i] = shifted(s, d)
	}
	return out
}

// hlsRun is one run of a video and audio HLS presentation.
type hlsRun struct {
	video, audio [][]media.Frame
	disc         bool      // its first entry carries EXT-X-DISCONTINUITY
	pdt          time.Time // its first entry's program date-time; zero for none
}

// runPlaylist writes the media playlist name.m3u8 of one kind of the runs, as
// fMP4, into m.
func runPlaylist(t *testing.T, m map[string][]byte, name, typ string, ended bool, runs []hlsRun, kind func(hlsRun) [][]media.Frame) {
	t.Helper()
	cfg := kind(runs[0])[0][0].Config
	init, err := fmp4.Init(cfg)
	require.NoError(t, err)
	m["/init-"+name+".mp4"] = init
	pl := hls.MediaPlaylist{Version: 7, TargetDuration: 2, Type: typ, Ended: ended}
	n := 0
	for _, r := range runs {
		for i, fr := range kind(r) {
			data, tm, err := fmp4.Segment(fr, cfg, uint32(n+1))
			require.NoError(t, err)
			uri := name + "-" + strconv.Itoa(n) + ".m4s"
			m["/"+uri] = data
			s := hls.Segment{
				URI: uri, Map: "init-" + name + ".mp4",
				Duration: media.ToDuration(media.SampleTime(int64(tm.Duration), int(fmp4.Timescale(cfg)))),
			}
			if i == 0 {
				s.Discontinuity, s.ProgramDateTime = r.disc, r.pdt
			}
			pl.Segments = append(pl.Segments, s)
			n++
		}
	}
	m["/"+name+".m3u8"] = pl.Encode()
}

// runFiles writes master.m3u8 with the video playlist v.m3u8 and the audio
// rendition a.m3u8 of the runs into m.
func runFiles(t *testing.T, m map[string][]byte, typ string, runs ...hlsRun) {
	t.Helper()
	runPlaylist(t, m, "v", typ, true, runs, func(r hlsRun) [][]media.Frame { return r.video })
	runPlaylist(t, m, "a", typ, true, runs, func(r hlsRun) [][]media.Frame { return r.audio })
	vc, err := media.CodecString(runs[0].video[0][0].Config)
	require.NoError(t, err)
	ac, err := media.CodecString(runs[0].audio[0][0].Config)
	require.NoError(t, err)
	m["/master.m3u8"] = hls.MultivariantPlaylist{
		Version:    7,
		Renditions: []hls.Rendition{{Type: "AUDIO", GroupID: "aud", Name: "a", URI: "a.m3u8", Default: true}},
		Variants:   []hls.Variant{{URI: "v.m3u8", Codecs: vc + "," + ac, Audio: "aud", Bandwidth: 1e7}},
	}.Encode()
}

// readRuns serves the runs as a VOD presentation and reads its master.
func readRuns(t *testing.T, opt ReadOptions, runs ...hlsRun) Capture {
	t.Helper()
	m := map[string][]byte{}
	runFiles(t, m, "VOD", runs...)
	c, err := ReadHLS(context.Background(), files(t, m)+"/master.m3u8", opt)
	require.NoError(t, err)
	return c
}

// dashPeriod is one period of a video and audio MPD.
type dashPeriod struct {
	video, audio [][]media.Frame
	start, dur   time.Duration
	pto          time.Duration // presentationTimeOffset
}

// runMPD writes the representations of the periods into m and returns the
// MPD, of type typ, with a mediaPresentationDuration that sums the periods'
// durations. Each period's representations v and a number their segments on
// from the period before, so no two periods share a segment.
func runMPD(t *testing.T, m map[string][]byte, typ string, periods ...dashPeriod) dash.MPD {
	t.Helper()
	mpd := dash.MPD{Type: typ}
	var total time.Duration
	start := uint64(1)
	for i, p := range periods {
		per := dash.Period{ID: "p" + strconv.Itoa(i+1), Start: dash.Duration(p.start), Duration: dash.Duration(p.dur)}
		for _, kind := range []struct {
			id   string
			segs [][]media.Frame
		}{{"v", p.video}, {"a", p.audio}} {
			if kind.segs == nil {
				continue
			}
			rep := dashRepFiles(t, m, kind.id, kind.segs, nil, start)
			rate := int64(rep.SegmentTemplate.Timescale)
			rep.SegmentTemplate.PresentationTimeOffset = uint64(media.FromDuration(p.pto) * rate / media.ClockRate)
			ct := "video"
			if kind.id == "a" {
				ct = "audio"
			}
			per.AdaptationSets = append(per.AdaptationSets, dash.AdaptationSet{
				ContentType: ct, MimeType: ct + "/mp4", Representations: []dash.Representation{rep},
			})
		}
		start += uint64(len(p.video))
		total += p.dur
		mpd.Periods = append(mpd.Periods, per)
	}
	mpd.MediaPresentationDuration = dash.Duration(total)
	return mpd
}

// readMPD serves an MPD and the files of m and reads it.
func readMPD(t *testing.T, m map[string][]byte, mpd dash.MPD, opt ReadOptions) Capture {
	t.Helper()
	m["/index.mpd"] = mpd.Encode()
	c, err := ReadDASH(context.Background(), files(t, m)+"/index.mpd", opt)
	require.NoError(t, err)
	return c
}

// readPeriods reads a static MPD of the periods.
func readPeriods(t *testing.T, opt ReadOptions, periods ...dashPeriod) Capture {
	t.Helper()
	m := map[string][]byte{}
	return readMPD(t, m, runMPD(t, m, "static", periods...), opt)
}

// timeWentBack reports whether the violations hold dts-monotonic or
// epoch-no-overlap.
func timeWentBack(vs []Violation) bool {
	return countRule(vs, RuleDTS)+countRule(vs, RuleOverlap) > 0
}

func resets() ReadOptions { return ReadOptions{TimeResets: true} }

func TestTimeResetAccepted(t *testing.T) {
	v1, a1 := clipRun(t, 5, 0)
	v2, a2 := clipRun(t, 5, 0)
	late := moved(a2, 1800) // 20 ms later than the first run's audio
	for _, tc := range []struct {
		name  string
		audio [][]media.Frame
	}{{"same start", a2}, {"audio 20 ms later", late}} {
		t.Run("hls "+tc.name, func(t *testing.T) {
			runs := []hlsRun{
				{video: v1, audio: a1, pdt: t0},
				{video: v2, audio: tc.audio, disc: true, pdt: t0.Add(6 * time.Second)},
			}
			c := readRuns(t, ReadOptions{}, runs...)
			assert.True(t, timeWentBack(c.Violations), "%v", c.Violations)
			assert.Zero(t, c.TimeResets, "counted only with the option")
			c = readRuns(t, resets(), runs...)
			assert.Empty(t, c.Violations)
			assert.Equal(t, 1, c.TimeResets)
			assert.Len(t, c.Frames, 2*(len(slices.Concat(v1...))+len(slices.Concat(a1...))))
		})
		t.Run("dash "+tc.name, func(t *testing.T) {
			periods := []dashPeriod{
				{video: v1, audio: a1, dur: 6 * time.Second},
				{video: v2, audio: tc.audio, start: 6 * time.Second, dur: 6 * time.Second},
			}
			c := readPeriods(t, ReadOptions{}, periods...)
			assert.True(t, timeWentBack(c.Violations), "%v", c.Violations)
			c = readPeriods(t, resets(), periods...)
			assert.Empty(t, c.Violations)
			assert.Equal(t, 1, c.TimeResets)
		})
	}

	// 1.5 s above the first run's start is beyond ResetMargin: not a reset.
	v3, a3 := clipRun(t, 5, 135000)
	c := readRuns(t, resets(), hlsRun{video: v1, audio: a1, pdt: t0}, hlsRun{video: v3, audio: a3, disc: true, pdt: t0.Add(6 * time.Second)})
	assert.Zero(t, c.TimeResets)
	assert.True(t, timeWentBack(c.Violations), "%v", c.Violations)
	c = readPeriods(t, resets(),
		dashPeriod{video: v1, audio: a1, dur: 6 * time.Second},
		dashPeriod{video: v3, audio: a3, start: 6 * time.Second, dur: 6 * time.Second})
	assert.Zero(t, c.TimeResets)
	assert.True(t, timeWentBack(c.Violations), "%v", c.Violations)
}

func TestTimeResetOnlyWhereTimeGoesBack(t *testing.T) {
	t.Run("continued, then reset", func(t *testing.T) {
		v1, a1 := clipRun(t, 2, 0)
		v2, a2 := clipRun(t, 2, 2*media.ClockRate) // an ordinary discontinuity
		v3, a3 := clipRun(t, 2, 0)
		c := readRuns(t, resets(),
			hlsRun{video: v1, audio: a1, pdt: t0},
			hlsRun{video: v2, audio: a2, disc: true, pdt: t0.Add(2100 * time.Millisecond)},
			hlsRun{video: v3, audio: a3, disc: true, pdt: t0.Add(5 * time.Second)})
		assert.Empty(t, c.Violations)
		assert.Equal(t, 1, c.TimeResets)
	})
	t.Run("overlap beyond the margin", func(t *testing.T) {
		// The second run overlaps the last second of a 6 s first run: its
		// first DTS is 5 s above the first run's first.
		v1, a1 := clipRun(t, 6, 0)
		v2, a2 := clipRun(t, 2, 5*media.ClockRate)
		v3, a3 := clipRun(t, 2, 0)
		runs := []hlsRun{
			{video: v1, audio: a1, pdt: t0},
			{video: v2, audio: a2, disc: true, pdt: t0.Add(6 * time.Second)},
			{video: v3, audio: a3, disc: true, pdt: t0.Add(9 * time.Second)},
		}
		c := readRuns(t, resets(), runs...)
		assert.Equal(t, 1, c.TimeResets)
		var overlaps []string
		for _, v := range c.Violations {
			if v.Rule == RuleOverlap {
				overlaps = append(overlaps, v.Detail)
			}
		}
		require.Len(t, overlaps, 1, "%v", c.Violations)
		assert.Contains(t, overlaps[0], "epoch 2 smallest PTS")
		assert.NotContains(t, rules(c.Violations), RuleDateOrder)
		c = readRuns(t, ReadOptions{}, runs...)
		assert.Positive(t, countRule(c.Violations, RuleOverlap), "%v", c.Violations)
	})
	t.Run("continued after a short epoch", func(t *testing.T) {
		// A one-second run, then a continuation at 1 s behind a
		// discontinuity: within ResetMargin of the first run's start, but
		// media time went on, so it is neither a reset nor judged by
		// date-order (the continuation has no program date-time).
		v1, a1 := clipRun(t, 1, 0)
		v2, a2 := clipRun(t, 2, media.ClockRate)
		c := readRuns(t, resets(), hlsRun{video: v1, audio: a1, pdt: t0}, hlsRun{video: v2, audio: a2, disc: true})
		assert.Zero(t, c.TimeResets)
		assert.Empty(t, c.Violations)
	})
	t.Run("only the audio goes back", func(t *testing.T) {
		v1, a1 := clipRun(t, 5, 0)
		v2, _ := clipRun(t, 2, 5*media.ClockRate)
		_, a2 := clipRun(t, 2, 0)
		c := readRuns(t, resets(),
			hlsRun{video: v1, audio: a1, pdt: t0},
			hlsRun{video: v2, audio: a2, disc: true, pdt: t0.Add(5 * time.Second)})
		assert.Zero(t, c.TimeResets)
		assert.Positive(t, countRule(c.Violations, RuleDTS), "%v", c.Violations)
	})
}

func TestDateOrder(t *testing.T) {
	v1, a1 := clipRun(t, 5, 0)
	v2, a2 := clipRun(t, 5, 0)
	for _, tc := range []struct {
		name string
		pdt  time.Time
		want string
	}{
		{"before the first run's end", t0.Add(2 * time.Second), "before the entry before it ends"},
		{"no program date-time", time.Time{}, "without a program date-time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := readRuns(t, resets(), hlsRun{video: v1, audio: a1, pdt: t0}, hlsRun{video: v2, audio: a2, disc: true, pdt: tc.pdt})
			assert.Equal(t, 1, c.TimeResets)
			assert.Equal(t, []string{RuleDateOrder}, rules(c.Violations), "%v", c.Violations)
			assert.Equal(t, 2, countRule(c.Violations, RuleDateOrder), "once per playlist: %v", c.Violations)
			assert.Contains(t, c.Violations[0].Detail, tc.want)
		})
	}
	t.Run("dash", func(t *testing.T) {
		// Period 2 starts before period 1's media ends: HEAD's period-order.
		c := readPeriods(t, resets(),
			dashPeriod{video: v1, audio: a1, dur: 6 * time.Second},
			dashPeriod{video: v2, audio: a2, start: 3 * time.Second, dur: 6 * time.Second})
		assert.Equal(t, 1, c.TimeResets)
		assert.Equal(t, []string{RulePeriodOrder}, rules(c.Violations), "%v", c.Violations)
	})
}

func TestNoResetWithoutDiscontinuity(t *testing.T) {
	v1, a1 := clipRun(t, 5, 0)
	v2, a2 := clipRun(t, 5, 0)
	runs := []hlsRun{{video: v1, audio: a1, pdt: t0}, {video: v2, audio: a2}}
	for _, opt := range []ReadOptions{{}, resets()} {
		c := readRuns(t, opt, runs...)
		assert.Zero(t, c.TimeResets)
		assert.Positive(t, countRule(c.Violations, RuleDTS), "%v", c.Violations)
	}
}

func TestVODFinal(t *testing.T) {
	v, a := clipRun(t, 4, 0)
	run := hlsRun{video: v, audio: a, pdt: t0}

	t.Run("final VOD playlist", func(t *testing.T) {
		c := readRuns(t, ReadOptions{}, run)
		assert.Empty(t, c.Violations)
	})
	t.Run("VOD without ENDLIST", func(t *testing.T) {
		m := map[string][]byte{}
		runPlaylist(t, m, "v", "VOD", false, []hlsRun{run}, func(r hlsRun) [][]media.Frame { return r.video })
		c, err := ReadHLS(context.Background(), files(t, m)+"/v.m3u8", ReadOptions{})
		require.NoError(t, err)
		assert.Equal(t, []string{RuleVODFinal}, rules(c.Violations), "%v", c.Violations)
	})
	t.Run("VOD that grows", func(t *testing.T) {
		m := map[string][]byte{}
		runPlaylist(t, m, "v", "VOD", true, []hlsRun{run}, func(r hlsRun) [][]media.Frame { return r.video })
		pl, err := hls.ParseMedia(m["/v.m3u8"])
		require.NoError(t, err)
		longer := pl.Encode()
		pl.Segments = pl.Segments[:len(pl.Segments)-1]
		first := pl.Encode()
		var mu sync.Mutex
		n := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v.m3u8" {
				mu.Lock()
				n++
				k := n
				mu.Unlock()
				if k == 1 {
					_, _ = w.Write(first)
				} else {
					_, _ = w.Write(longer) // one more segment at the second read
				}
				return
			}
			b, ok := m[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(b)
		}))
		t.Cleanup(srv.Close)
		c, err := ReadHLS(context.Background(), srv.URL+"/v.m3u8", ReadOptions{})
		require.NoError(t, err)
		assert.Equal(t, []string{RuleVODFinal}, rules(c.Violations), "%v", c.Violations)
		mu.Lock()
		assert.Equal(t, 2, n)
		mu.Unlock()
	})

	period := dashPeriod{video: v, audio: a, dur: 6 * time.Second}
	ast := t0
	for _, tc := range []struct {
		name string
		edit func(m *dash.MPD)
	}{
		{"no mediaPresentationDuration", func(m *dash.MPD) { m.MediaPresentationDuration = 0 }},
		{"a period without duration", func(m *dash.MPD) { m.Periods[0].Duration = 0 }},
		{"availabilityStartTime", func(m *dash.MPD) { m.AvailabilityStartTime = &ast }},
	} {
		t.Run("static MPD, "+tc.name, func(t *testing.T) {
			m := map[string][]byte{}
			mpd := runMPD(t, m, "static", period)
			tc.edit(&mpd)
			c := readMPD(t, m, mpd, ReadOptions{})
			assert.Equal(t, []string{RuleVODFinal}, rules(c.Violations), "%v", c.Violations)
			assert.Len(t, c.Violations, 1, "%v", c.Violations)
		})
	}
	t.Run("MPD without a type", func(t *testing.T) {
		// Only type="static" written out is judged.
		m := map[string][]byte{}
		mpd := runMPD(t, m, "", period)
		mpd.MediaPresentationDuration, mpd.Periods[0].Duration = 0, 0
		c := readMPD(t, m, mpd, ReadOptions{})
		assert.Empty(t, c.Violations)
	})
	t.Run("two back-to-back periods", func(t *testing.T) {
		v2, a2 := clipRun(t, 4, 6*media.ClockRate)
		c := readPeriods(t, ReadOptions{},
			dashPeriod{video: v, audio: a, dur: 6 * time.Second},
			dashPeriod{video: v2, audio: a2, start: 6 * time.Second, dur: 6 * time.Second, pto: 6 * time.Second})
		assert.Empty(t, c.Violations)
		want := len(slices.Concat(v...)) + len(slices.Concat(a...)) + len(slices.Concat(v2...)) + len(slices.Concat(a2...))
		assert.Len(t, c.Frames, want, "every frame captured once")
	})
}

func TestTimeshiftDepth(t *testing.T) {
	// Six 10 s segments: the timeline lists 60 s.
	one, _ := clipRun(t, 60, 0)
	var segs [][]media.Frame
	for i := 0; i < len(one); i += 10 {
		segs = append(segs, slices.Concat(one[i:i+10]...))
	}
	read := func(depth time.Duration, opt ReadOptions) Capture {
		m := map[string][]byte{}
		mpd := runMPD(t, m, "dynamic", dashPeriod{video: segs})
		mpd.MediaPresentationDuration, mpd.Periods[0].Duration = 0, 0
		mpd.TimeShiftBufferDepth = dash.Duration(depth)
		return readMPD(t, m, mpd, opt)
	}
	on := ReadOptions{TimeshiftDepth: true}
	c := read(30*time.Second, on)
	assert.Equal(t, []string{RuleTimeshiftDepth}, rules(c.Violations), "%v", c.Violations)
	assert.Contains(t, c.Violations[0].Detail, "lists 1m0s")
	assert.Empty(t, read(60*time.Second, on).Violations)
	assert.Empty(t, read(0, on).Violations, "an absent depth is infinite")
	assert.Empty(t, read(30*time.Second, ReadOptions{}).Violations, "judged only with the option")

	// Two periods, each listing 30 s, together 0 s to 70 s on the
	// presentation timeline: the second starts at 40 s and maps media time
	// 30 s to its start through its presentationTimeOffset.
	two := func(depth time.Duration) Capture {
		m := map[string][]byte{}
		mpd := runMPD(t, m, "dynamic",
			dashPeriod{video: segs[:3]},
			dashPeriod{video: segs[3:], start: 40 * time.Second, pto: 30 * time.Second})
		mpd.MediaPresentationDuration = 0
		mpd.TimeShiftBufferDepth = dash.Duration(depth)
		return readMPD(t, m, mpd, on)
	}
	c = two(50 * time.Second)
	assert.Equal(t, []string{RuleTimeshiftDepth}, rules(c.Violations), "%v", c.Violations)
	assert.Contains(t, c.Violations[0].Detail, "lists 1m10s")
	assert.Empty(t, two(70*time.Second).Violations)
}

// TestLiveOutputsUnaffected reads the live packager's outputs with default
// options: no output of HEAD fails vod-final, timeshift-depth or the time
// reset rules.
func TestLiveOutputsUnaffected(t *testing.T) {
	for _, name := range []string{"h264_aac.ts", "h264_aac_loop.ts"} {
		t.Run(name, func(t *testing.T) {
			base := serveLive(t, packClip(t, name, 100, farFuture), nil)
			ctx := context.Background()
			for _, u := range []string{"hls/index.m3u8", "cmaf/master.m3u8", "cmaf/index.mpd"} {
				read := ReadHLS
				if strings.HasSuffix(u, ".mpd") {
					read = ReadDASH
				}
				for _, opt := range []ReadOptions{{}, {TimeshiftDepth: true}, {TimeResets: true}} {
					c, err := read(ctx, base+u, opt)
					require.NoError(t, err, u)
					assert.Empty(t, c.Violations, "%s %+v", u, opt)
					assert.Zero(t, c.TimeResets, u)
					assert.NotEmpty(t, c.Frames, u)
				}
			}
		})
	}
}

func TestResets(t *testing.T) {
	// Video in epochs 1 and 3 only, audio in all three; audio resets at 3.
	frames := []media.Frame{
		vf(1, 0, 0, true), af(1, 0), vf(1, 3600, 3600, false), af(1, 1920),
		af(2, 200000),
		vf(3, 0, 0, true), af(3, 0),
	}
	assert.Equal(t, 1, Resets(frames))
	assert.Equal(t, 1, Resets(reversed(frames)), "order does not matter")
	// The video skips epoch 2: a reset between its two epochs excuses it.
	assert.Empty(t, CheckFrames(frames, FrameOptions{TimeResets: true}))
	assert.Equal(t, []string{RuleDTS, RuleOverlap}, rules(CheckFrames(frames, FrameOptions{})))

	// No track has frames in both epochs: not a reset.
	assert.Zero(t, Resets([]media.Frame{vf(1, 90000, 90000, true), af(2, 0)}))
	// One track beyond the margin: not a reset, and judged as without it.
	beyond := []media.Frame{vf(1, 0, 0, true), af(1, 0), vf(2, 0, 0, true), af(2, ResetMargin+1)}
	assert.Zero(t, Resets(beyond))
	assert.Equal(t, rules(CheckFrames(beyond, FrameOptions{})), rules(CheckFrames(beyond, FrameOptions{TimeResets: true})))
	assert.Zero(t, Resets(nil))
	// After an epoch under ResetMargin long, a continuation starts within
	// the margin of its first DTS but above its last: not a reset.
	short := []media.Frame{vf(1, 0, 0, true), vf(1, 3600, 3600, false), vf(2, 7200, 7200, true)}
	assert.Zero(t, Resets(short))
	assert.Equal(t, 1, Resets([]media.Frame{vf(1, 0, 0, true), vf(1, 3600, 3600, false), vf(2, 3600, 3600, true)}),
		"at its last DTS: time did not go on")
}

func reversed(frames []media.Frame) []media.Frame {
	out := slices.Clone(frames)
	slices.Reverse(out)
	return out
}
