package dvr

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
)

var rolling = Request{Rolling: true, Window: DefaultWindow}

func parseMPD(t testing.TB, b []byte) dash.MPD {
	t.Helper()
	require.NotNil(t, b)
	m, err := dash.Parse(b)
	require.NoError(t, err)
	return m
}

// ticks converts ticks of a timescale to a duration, exactly enough for these tests.
func ticks(v, scale uint64) time.Duration {
	return time.Duration(v/scale)*time.Second + time.Duration(v%scale*uint64(time.Second)/scale)
}

// mpdRep is a representation as the tests read it: its set's content type, the representation and its template.
type mpdRep struct {
	kind string
	rep  dash.Representation
	tpl  dash.SegmentTemplate
}

// reps returns a period's representations, in order, each with the template that applies to it.
func reps(per dash.Period) []mpdRep {
	var out []mpdRep
	for _, as := range per.AdaptationSets {
		for _, r := range as.Representations {
			tpl := as.SegmentTemplate
			if r.SegmentTemplate != nil {
				tpl = r.SegmentTemplate
			}
			out = append(out, mpdRep{as.ContentType, r, *tpl})
		}
	}
	return out
}

// presentation returns where media time v of a template falls on the presentation timeline of a period.
func presentation(per dash.Period, tpl dash.SegmentTemplate, v uint64) time.Duration {
	at := time.Duration(per.Start)
	if v >= tpl.PresentationTimeOffset {
		return at + ticks(v-tpl.PresentationTimeOffset, uint64(tpl.Timescale))
	}
	return at - ticks(tpl.PresentationTimeOffset-v, uint64(tpl.Timescale))
}

// liveRecordedLead is liveRecorded with every video PTS lead ticks after its DTS (a composition offset), so the audio
// of each segment begins lead ticks before the video's first PTS (N10).
func liveRecordedLead(t *testing.T, rec *recording, window, secs int, lead int64) *live.Packager {
	t.Helper()
	h := hub.New(hub.Options{})
	h.SetAnchor(media.Anchor{Epoch: 1, Start: 0, Wall: t0})
	f := rec.begin(twoSec, day)
	p := live.NewPackager(h, live.Options{Window: window, Now: func() time.Time { return t0.Add(time.Hour) }, Sink: f})
	ds := synthAV(t, 1, 0, secs)
	for i := range ds {
		if ds[i].Frame.Track == 0 {
			ds[i].Frame.PTS += lead
		}
	}
	for _, d := range ds {
		p.Handle(d)
	}
	p.Flush()
	drain(t, rec)
	return p
}

func TestMPDDynamicMatchesLive(t *testing.T) {
	for _, lead := range []int64{0, 1800} { // 1800 ticks: the audio begins 20 ms before the video's first PTS
		t.Run("lead "+strconv.FormatInt(lead, 10), func(t *testing.T) {
			env, _ := testEnv(t)
			rec := open(t, t.TempDir(), env)
			p := liveRecordedLead(t, rec, 8, 16, lead)
			srv := live.Handler(func(name string) (*live.Packager, bool) { return p, name == "s" })
			want := parseMPD(t, get(t, srv, "/live/s/cmaf/index.mpd"))
			w := all(t, rec)
			got := parseMPD(t, buildMPD(w, rolling, t0.Add(time.Hour), ""))

			assert.Equal(t, "dynamic", got.Type)
			assert.Equal(t, want.Profiles, got.Profiles)
			assert.Equal(t, want.MinBufferTime, got.MinBufferTime)
			assert.Equal(t, want.MinimumUpdatePeriod, got.MinimumUpdatePeriod)
			assert.Equal(t, want.SuggestedPresentationDelay, got.SuggestedPresentationDelay)
			require.NotNil(t, got.PublishTime)
			assert.True(t, got.PublishTime.Equal(t0.Add(time.Hour)))
			require.NotNil(t, got.UTCTiming)
			assert.Equal(t, want.UTCTiming.SchemeIDURI, got.UTCTiming.SchemeIDURI)
			require.Len(t, got.Periods, len(want.Periods))
			lo, hi := time.Duration(-1), time.Duration(0)
			for pi, wp := range want.Periods {
				gp := got.Periods[pi]
				assert.Equal(t, "p"+strconv.Itoa(pi), gp.ID)
				require.Len(t, gp.AdaptationSets, len(wp.AdaptationSets))
				for si, ws := range wp.AdaptationSets {
					gs := gp.AdaptationSets[si]
					assert.Equal(t, ws.ContentType, gs.ContentType)
					assert.Equal(t, ws.MimeType, gs.MimeType)
					assert.Equal(t, ws.SegmentAlignment, gs.SegmentAlignment)
				}
				wr, gr := reps(wp), reps(gp)
				require.Len(t, gr, len(wr))
				for ri := range wr {
					a, b := wr[ri], gr[ri]
					assert.Equal(t, a.rep.ID, b.rep.ID)
					assert.Equal(t, a.rep.Codecs, b.rep.Codecs)
					assert.Equal(t, a.rep.Bandwidth, b.rep.Bandwidth)
					assert.Equal(t, a.rep.Width, b.rep.Width)
					assert.Equal(t, a.rep.Height, b.rep.Height)
					assert.Equal(t, a.rep.AudioSamplingRate, b.rep.AudioSamplingRate)
					assert.Equal(t, a.rep.AudioChannelConfiguration, b.rep.AudioChannelConfiguration)
					assert.Equal(t, a.tpl.Timescale, b.tpl.Timescale)
					assert.Equal(t, a.tpl.Media, b.tpl.Media)
					assert.Equal(t, *a.tpl.StartNumber, *b.tpl.StartNumber)
					assert.Equal(t, "init-"+b.rep.ID+"-0.mp4", b.tpl.Initialization)
					ws, gs := a.tpl.Timeline.Resolve(), b.tpl.Timeline.Resolve()
					require.Len(t, gs, len(ws), b.rep.ID)
					for i := range ws {
						assert.Equal(t, ws[i].D, gs[i].D, "rep %s S %d", b.rep.ID, i)
						assert.GreaterOrEqual(t, gs[i].T, b.tpl.PresentationTimeOffset, "N10: rep %s S %d", b.rep.ID, i)
						wantAt := want.AvailabilityStartTime.Add(presentation(wp, a.tpl, ws[i].T))
						gotAt := got.AvailabilityStartTime.Add(presentation(gp, b.tpl, gs[i].T))
						assert.True(t, wantAt.Equal(gotAt), "rep %s S %d: %v, live %v", b.rep.ID, i, gotAt, wantAt)
						s, e := presentation(gp, b.tpl, gs[i].T), presentation(gp, b.tpl, gs[i].T+gs[i].D)
						if lo < 0 || s < lo {
							lo = s
						}
						hi = max(hi, e)
					}
				}
			}
			assert.Equal(t, ceilMS(hi-lo), time.Duration(got.TimeShiftBufferDepth), "the listed span")
			assert.Equal(t, ceilMS(wallSpan(w)), time.Duration(got.TimeShiftBufferDepth))
			if lead > 0 {
				assert.Positive(t, w.Segs[0].Start-w.Periods[0].First, "the audio leads the first segment")
			}
		})
	}
}

// TestMPDLongSegments records segments of 4 s, twice the target: the suggested delay is three of them, live's.
func TestMPDLongSegments(t *testing.T) {
	env, _ := testEnv(t)
	rec := open(t, t.TempDir(), env)
	h := hub.New(hub.Options{})
	h.SetAnchor(media.Anchor{Epoch: 1, Start: 0, Wall: t0})
	p := live.NewPackager(h, live.Options{Now: func() time.Time { return t0.Add(time.Hour) }, Sink: rec.begin(twoSec, day)})
	for _, d := range synthAV(t, 1, 0, 16) {
		if d.Frame.Track == 0 && d.Frame.PTS%(4*sec) != 0 {
			d.Frame.Key = false
		}
		p.Handle(d)
	}
	p.Flush()
	drain(t, rec)
	want := parseMPD(t, get(t, live.Handler(func(string) (*live.Packager, bool) { return p, true }), "/live/s/cmaf/index.mpd"))
	got := parseMPD(t, buildMPD(all(t, rec), rolling, t0.Add(time.Hour), ""))
	assert.Equal(t, 12*time.Second, time.Duration(got.SuggestedPresentationDelay))
	assert.Equal(t, want.SuggestedPresentationDelay, got.SuggestedPresentationDelay, "live's")
	assert.Equal(t, want.MinimumUpdatePeriod, got.MinimumUpdatePeriod, "live's")
}

// TestMPDLongSegmentLongAgo records one segment of 10 s, then seven of 2 s: the rolling manifest's suggested delay
// judges the last segments, as live's does, so the old long one no longer counts.
func TestMPDLongSegmentLongAgo(t *testing.T) {
	env, _ := testEnv(t)
	rec := open(t, t.TempDir(), env)
	h := hub.New(hub.Options{})
	const start = 2 * sec // the clock of the source need not start at 0
	h.SetAnchor(media.Anchor{Epoch: 2, Start: start, Wall: t0})
	p := live.NewPackager(h, live.Options{Now: func() time.Time { return t0.Add(time.Hour) }, Sink: rec.begin(twoSec, day)})
	for _, d := range synthAV(t, 2, start, 26) {
		if pts := d.Frame.PTS - start; d.Frame.Track == 0 && (pts > 0 && pts < 10*sec || pts%(2*sec) != 0) {
			d.Frame.Key = false
		}
		p.Handle(d)
	}
	p.Flush()
	drain(t, rec)
	w := all(t, rec)
	require.Greater(t, len(w.Segs), live.DelaySegments, "more segments than the delay judges")
	assert.Equal(t, int64(10*sec), w.Segs[0].Dur, "the first segment")
	want := parseMPD(t, get(t, live.Handler(func(string) (*live.Packager, bool) { return p, true }), "/live/s/cmaf/index.mpd"))
	got := parseMPD(t, buildMPD(w, rolling, t0.Add(time.Hour), ""))
	assert.Equal(t, 6*time.Second, time.Duration(got.SuggestedPresentationDelay))
	assert.Equal(t, want.SuggestedPresentationDelay, got.SuggestedPresentationDelay, "live's")
}

// sessionInsideEpoch records TestSessionInsideEpoch's recording: 30 segments, then a session of one segment 3 h
// later in the same epoch.
func sessionInsideEpoch(t *testing.T) *recording {
	t.Helper()
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	ep := epoch(0, 0, t0, vid(0), aud(1))
	f := rec.begin(twoSec, day)
	s := newSrc(ep)
	feed(clk, f, s, 30, 2*sec)
	f.Close(StopDVROff)
	drain(t, rec)
	f = rec.begin(twoSec, day)
	s.pts = 3 * 3600 * sec
	clk.Set(t0.Add(3*time.Hour + 4*time.Second))
	f.Segment(s.next(2*sec), ep)
	drain(t, rec)
	return rec
}

func TestMPDSessionInsideEpoch(t *testing.T) {
	rec := sessionInsideEpoch(t)
	w := all(t, rec)
	m := parseMPD(t, buildMPD(w, rolling, t0.Add(3*time.Hour+4*time.Second), ""))
	require.Len(t, m.Periods, 2)
	assert.Equal(t, []string{"p0", "p1"}, []string{m.Periods[0].ID, m.Periods[1].ID})
	from30, _, ok := rec.walls(30)
	require.True(t, ok)
	p1 := m.Periods[1]
	assert.Equal(t, from30.Sub(*m.AvailabilityStartTime), time.Duration(p1.Start))
	assert.Equal(t, 3*time.Hour+astLead, time.Duration(p1.Start))
	for _, r := range reps(p1) {
		assert.Equal(t, rescaleDown(3*3600*sec, r.tpl.Timescale), r.tpl.PresentationTimeOffset, r.rep.ID)
		assert.Equal(t, r.tpl.PresentationTimeOffset, r.tpl.Timeline.Resolve()[0].T, "that segment's start")
	}
	var end0 time.Duration
	for _, r := range reps(m.Periods[0]) {
		segs := r.tpl.Timeline.Resolve()
		end0 = max(end0, presentation(m.Periods[0], r.tpl, segs[len(segs)-1].T+segs[len(segs)-1].D))
	}
	assert.LessOrEqual(t, end0, time.Duration(p1.Start), "the two do not overlap")
	assert.Equal(t, time.Minute+astLead, end0)
}

func TestMPDDelayShiftsAST(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 60, 2*sec)
	drain(t, rec)
	now := clk.Now()

	zero := parseMPD(t, buildMPD(all(t, rec), rolling, now, ""))
	delayed := Request{Rolling: true, Delay: 30 * time.Second, Window: 10 * time.Minute}
	first, last, ok := selectRun(rec, delayed, now)
	require.True(t, ok)
	require.Less(t, last, uint64(59))
	m := parseMPD(t, buildMPD(runOf(t, rec, first, last), delayed, now, ""))
	assert.True(t, m.AvailabilityStartTime.Equal(zero.AvailabilityStartTime.Add(30*time.Second)), "%v", m.AvailabilityStartTime)
	assert.True(t, zero.AvailabilityStartTime.Equal(micro(t0).Add(-astLead)))
	n := 0
	for _, per := range m.Periods {
		for _, r := range reps(per) {
			for _, s := range r.tpl.Timeline.Resolve() {
				end := m.AvailabilityStartTime.Add(presentation(per, r.tpl, s.T+s.D))
				assert.False(t, end.After(now), "available at %v, after now %v", end, now)
				n++
			}
		}
	}
	assert.Positive(t, n)
	// The newest listed segment is available exactly at its wall end plus the delay.
	_, to, _ := rec.walls(last)
	r := reps(m.Periods[0])[0]
	segs := r.tpl.Timeline.Resolve()
	at := m.AvailabilityStartTime.Add(presentation(m.Periods[0], r.tpl, segs[len(segs)-1].T+segs[len(segs)-1].D))
	assert.True(t, at.Equal(to.Add(30*time.Second)), "%v, want %v", at, to.Add(30*time.Second))
}

// holeSessions records two sessions of n segments each, the second 10 minutes after the first.
func holeSessions(t *testing.T, n int) (*recording, *fakeClock) {
	t.Helper()
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, n, 2*sec)
	f.Close(StopStreamRestarted)
	f = rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, s.end().Add(10*time.Minute), vid(0), aud(1))), n, 2*sec)
	drain(t, rec)
	return rec, clk
}

func TestMPDStatic(t *testing.T) {
	rec, clk := holeSessions(t, 5)
	r := Request{From: t0.Truncate(time.Second), Dur: 12 * time.Minute}
	first, last, ok := selectRun(rec, r, clk.Now())
	require.True(t, ok)
	require.Equal(t, [2]uint64{0, 9}, [2]uint64{first, last})
	w := runOf(t, rec, first, last)
	body := buildMPD(w, r, clk.Now(), "")
	assert.Equal(t, string(body), string(buildMPD(w, r, clk.Now().Add(time.Hour), "")), "nothing depends on now")
	m := parseMPD(t, body)
	assert.Equal(t, "static", m.Type)
	assert.Nil(t, m.AvailabilityStartTime)
	assert.Nil(t, m.PublishTime)
	assert.Zero(t, m.MinimumUpdatePeriod)
	assert.Zero(t, m.TimeShiftBufferDepth)
	assert.Nil(t, m.UTCTiming)
	assert.NotContains(t, string(body), "availabilityStartTime")
	assert.NotContains(t, string(body), "UTCTiming")
	require.Len(t, m.Periods, 2)
	assert.Zero(t, m.Periods[0].Start)
	assert.Equal(t, m.Periods[0].Duration, m.Periods[1].Start, "back to back: the hole is not in the presentation")
	var sum time.Duration
	for pi, per := range m.Periods {
		assert.Equal(t, 10*time.Second, time.Duration(per.Duration), "period %d: its listed media span", pi)
		sum += time.Duration(per.Duration)
		seg0 := w.Segs[pi*5]
		for _, rp := range reps(per) {
			assert.Equal(t, rescaleDown(seg0.Start, rp.tpl.Timescale), rp.tpl.PresentationTimeOffset, "period %d rep %s", pi, rp.rep.ID)
			segs := rp.tpl.Timeline.Resolve()
			assert.Equal(t, time.Duration(per.Duration), presentation(per, rp.tpl, segs[len(segs)-1].T+segs[len(segs)-1].D)-time.Duration(per.Start))
		}
	}
	assert.Equal(t, sum, time.Duration(m.MediaPresentationDuration))
}

// ladder records TestPlaylistAcrossLadderChange's recording, with the codec of the ABR session's track 1 given.
func ladder(t *testing.T, codec1 string, c1 media.Codec) *recording {
	t.Helper()
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 2, 2*sec)
	f.Close(StopStreamRestarted)
	f = rec.begin(Session{Target: 2 * sec, ABR: true}, day)
	ep := epoch(0, 0, s.end(), vid(0), vid(1), vid(2), aud(3))
	ep = withTrack(ep, 0, "avc1.640028", media.CodecH264, 1920, 1080)
	ep = withTrack(ep, 1, codec1, c1, 1280, 720)
	ep = withTrack(ep, 2, "avc1.64001e", media.CodecH264, 640, 360)
	ep = withTrack(ep, 3, "mp4a.40.5", media.CodecAAC, 0, 0)
	s = newSrc(ep)
	feed(clk, f, s, 2, 2*sec)
	f.Close(StopStreamRestarted)
	f = rec.begin(twoSec, day)
	feed(clk, f, newSrc(withTrack(epoch(0, 0, s.end(), vid(0), aud(1)), 0, "avc1.64001f", media.CodecH264, 960, 540)), 2, 2*sec)
	drain(t, rec)
	return rec
}

func TestMPDAcrossLadderChange(t *testing.T) {
	rec := ladder(t, "avc1.64001f", media.CodecH264)
	m := parseMPD(t, buildMPD(all(t, rec), rolling, t0.Add(time.Minute), "vi"))
	require.Len(t, m.Periods, 3)
	audio := []string{"1", "3", "1"}
	for pi, per := range m.Periods {
		assert.Equal(t, "p"+strconv.Itoa(pi), per.ID)
		var vsets, asets []dash.AdaptationSet
		for _, as := range per.AdaptationSets {
			if as.ContentType == "audio" {
				asets = append(asets, as)
			} else {
				vsets = append(vsets, as)
			}
		}
		require.Len(t, asets, 1, "period %d", pi)
		require.Len(t, asets[0].Representations, 1)
		assert.Equal(t, audio[pi], asets[0].Representations[0].ID, "period %d: the audio representation's id is its track", pi)
		assert.Equal(t, "vi", asets[0].Lang)
		assert.Equal(t, "init-"+audio[pi]+"-"+strconv.Itoa(pi)+".mp4", asets[0].SegmentTemplate.Initialization)
		require.Len(t, vsets, 1, "period %d", pi)
		if pi != 1 {
			assert.True(t, vsets[0].SegmentAlignment)
			assert.Len(t, vsets[0].Representations, 1)
			continue
		}
		assert.False(t, vsets[0].SegmentAlignment, "an ABR set, as live's")
		require.Len(t, vsets[0].Representations, 3)
		for i, r := range vsets[0].Representations {
			assert.Equal(t, strconv.Itoa(i), r.ID)
			require.NotNil(t, r.SegmentTemplate)
			assert.Equal(t, "init-"+r.ID+"-1.mp4", r.SegmentTemplate.Initialization)
		}
		assert.Equal(t, [2]int{1920, 1080}, [2]int{vsets[0].Representations[0].Width, vsets[0].Representations[0].Height})
	}
	// n counts a track's parts recording-wide: track 1 was audio, then a rung, then audio again.
	assert.Equal(t, uint64(4), *reps(m.Periods[2])[1].tpl.StartNumber)

	// Live's rule: a rung of another codec has a set of its own.
	m = parseMPD(t, buildMPD(all(t, ladder(t, "hvc1.1.6.L93.B0", media.CodecH265)), rolling, t0.Add(time.Minute), ""))
	codecs := make([][]string, 0, len(m.Periods[1].AdaptationSets))
	for _, as := range m.Periods[1].AdaptationSets {
		var cs []string
		for _, r := range as.Representations {
			cs = append(cs, r.ID+":"+r.Codecs)
		}
		codecs = append(codecs, cs)
	}
	assert.Equal(t, [][]string{{"0:avc1.640028", "2:avc1.64001e"}, {"1:hvc1.1.6.L93.B0"}, {"3:mp4a.40.5"}}, codecs)
}

func TestMPDLeavesOutUncodec(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	feed(clk, f, newSrc(withTrack(epoch(0, 0, t0, vid(0), aud(1)), 1, "", media.CodecAAC, 0, 0)), 3, 2*sec)
	drain(t, rec)
	w := all(t, rec)
	m := parseMPD(t, buildMPD(w, rolling, clk.Now(), ""))
	require.Len(t, m.Periods, 1)
	rs := reps(m.Periods[0])
	require.Len(t, rs, 1)
	assert.Equal(t, "0", rs[0].rep.ID)

	env, clk = testEnv(t)
	rec = open(t, t.TempDir(), env)
	f = rec.begin(twoSec, day)
	feed(clk, f, newSrc(withTrack(epoch(0, 0, t0, aud(0)), 0, "", media.CodecAAC, 0, 0)), 2, 2*sec)
	drain(t, rec)
	assert.Nil(t, buildMPD(all(t, rec), rolling, clk.Now(), ""), "no representation")
	assert.Nil(t, buildMPD(all(t, rec), Request{From: t0, Dur: time.Minute}, clk.Now(), ""))
	assert.Nil(t, buildMPD(window{}, rolling, clk.Now(), ""))
}

// TestMPDFirstBeforeAST: a period whose first is more than astLead before the AST (no packager writes one) starts at
// 0, with its presentationTimeOffset moved to the time at the MPD's AST.
func TestMPDFirstBeforeAST(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 2, 2*sec)
	drain(t, rec)
	w := all(t, rec)
	w.AST = w.AST.Add(3 * time.Second)
	m := parseMPD(t, buildMPD(w, rolling, clk.Now(), ""))
	require.Len(t, m.Periods, 1)
	assert.Zero(t, m.Periods[0].Start)
	for _, r := range reps(m.Periods[0]) {
		assert.Equal(t, rescaleDown(2*sec, r.tpl.Timescale), r.tpl.PresentationTimeOffset, r.rep.ID)
	}
}

func TestCeilMS(t *testing.T) {
	assert.Equal(t, 2*time.Millisecond, ceilMS(time.Millisecond+time.Nanosecond))
	assert.Equal(t, time.Millisecond, ceilMS(time.Millisecond))
	assert.Zero(t, ceilMS(0))
	assert.Equal(t, uint64(0), rescaleDown(-5, 48000))
	assert.Equal(t, uint64(47999), rescaleDown(sec-1, 48000))
}

// maxLadder returns a window of n segments of 2 s of one ABR period with spec.MaxRenditions video renditions and
// AAC audio whose parts are whole 1024-sample frames, so their durations alternate (93 and 94 frames), as a real
// encoder's do.
func maxLadder(n int) window {
	w := window{
		AST:     t0,
		Target:  2 * sec,
		Periods: map[uint32]periodRec{0: {ID: 0, WallUS: t0.UnixMicro(), Target: 2 * sec, ABR: true}},
		Tracks:  map[mapRef]trackRec{},
	}
	for t := range spec.MaxRenditions {
		w.Tracks[mapRef{0, t}] = trackRec{Track: t, Kind: kindVideo, Codec: "avc1.640028", H264: true, Scale: 90000, Width: 1920 >> (t / 2), Height: 1080 >> (t / 2)}
	}
	a := spec.MaxRenditions
	w.Tracks[mapRef{0, a}] = trackRec{Track: a, Kind: kindAudio, Codec: "mp4a.40.2", Scale: 48000, Rate: 48000, Chans: 2}
	frames := func(i int) uint64 { return uint64(i) * 2 * 48000 / 1024 } // frames before segment i
	for i := range n {
		s := segRec{Seq: uint64(i), Start: int64(i) * 2 * sec, Dur: 2 * sec, End: int64(i+1) * 2 * sec}
		for t := range spec.MaxRenditions {
			s.Parts = append(s.Parts, partRec{Track: t, N: uint64(i), R: "v" + strconv.Itoa(t), Data: span{Len: 500_000}, Earliest: uint64(i) * 180000, Dur: 180000})
		}
		s.Parts = append(s.Parts, partRec{
			Track: a, N: uint64(i), R: audioRendition, Data: span{Len: 48_000},
			Earliest: frames(i) * 1024, Dur: (frames(i+1) - frames(i)) * 1024,
		})
		w.Segs = append(w.Segs, s)
	}
	return w
}

// TestMPDMaxLadderSize: a 6 h range of the largest ladder is well under M6.4's 4 MiB rewrite cap (one S per part
// made it 4.4 MB), and its timelines still list every part, by number, at its time.
func TestMPDMaxLadderSize(t *testing.T) {
	const n = 10800 // 6 h of 2 s segments
	w := maxLadder(n)
	for _, r := range []Request{{From: t0, Dur: MaxRange}, rolling} {
		body := buildMPD(w, r, t0.Add(MaxRange), "")
		assert.Less(t, len(body), 1<<20, "%v: %d bytes", r.Rolling, len(body))
		t.Logf("rolling %v: %d bytes", r.Rolling, len(body))
		m := parseMPD(t, body)
		require.Len(t, m.Periods, 1)
		rs := reps(m.Periods[0])
		require.Len(t, rs, spec.MaxRenditions+1)
		for _, rp := range rs {
			track, err := strconv.Atoi(rp.rep.ID)
			require.NoError(t, err)
			segs := rp.tpl.Timeline.Resolve()
			require.Len(t, segs, n, rp.rep.ID)
			for i, sg := range segs {
				p := w.Segs[i].Parts[track]
				require.Equal(t, [2]uint64{p.Earliest, p.Dur}, [2]uint64{sg.T, sg.D}, "rep %s S %d", rp.rep.ID, i)
				require.Equal(t, p.N, *rp.tpl.StartNumber+uint64(i))
			}
		}
	}
}

// TestMPDTimelineRuns: S@r joins parts of one duration that follow each other; a hole or another duration starts a
// new S with its t.
func TestMPDTimelineRuns(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 3, 2*sec) // seq 0–2
	for range 2 {             // seq 3, 4: audio only, a hole in video
		g := s.next(2*sec, 1)
		clk.Set(s.end())
		f.Segment(g, s.ep)
		settle(rec)
	}
	feed(clk, f, s, 2, 2*sec) // seq 5, 6
	feed(clk, f, s, 1, 3*sec) // seq 7, longer
	drain(t, rec)
	m := parseMPD(t, buildMPD(all(t, rec), rolling, clk.Now(), ""))
	rs := reps(m.Periods[0])
	type ent struct {
		t, d uint64
		r    int64
	}
	got := func(i int) []ent {
		out := make([]ent, 0, len(rs[i].tpl.Timeline.S))
		for _, e := range rs[i].tpl.Timeline.S {
			require.NotNil(t, e.T)
			out = append(out, ent{*e.T, e.D, e.R})
		}
		return out
	}
	assert.Equal(t, []ent{{0, 180000, 2}, {900000, 180000, 1}, {1260000, 270000, 0}}, got(0), "video")
	assert.Equal(t, []ent{{0, 96000, 6}, {672000, 144000, 0}}, got(1), "audio")
	assert.Equal(t, uint64(0), *rs[0].tpl.StartNumber)
	assert.Len(t, rs[0].tpl.Timeline.Resolve(), 6, "n stays consecutive across the hole")
}

// TestMPDStaticSplitsHole: a hole of more than 1 s inside one period (a write drop or a stall within a session and
// epoch) splits a range's Period, so the static presentation leaves the hole out as it does between periods (the
// final review's Minor 6); a hole of 1 s or less does not. A rolling MPD keeps one Period with a jump in its timeline.
func TestMPDStaticSplitsHole(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 3, 2*sec)
	s.pts += sec // 1 s: not a hole
	feed(clk, f, s, 2, 2*sec)
	s.pts += 10 * sec // 10 s: a hole
	feed(clk, f, s, 3, 2*sec)
	drain(t, rec)
	w := runOf(t, rec, 0, 7)
	for _, sg := range w.Segs {
		require.Equal(t, uint32(0), sg.Period, "one period")
	}

	r := Request{From: t0.Truncate(time.Second), Dur: time.Minute}
	m := parseMPD(t, buildMPD(w, r, clk.Now(), ""))
	require.Len(t, m.Periods, 2)
	assert.Equal(t, "p0", m.Periods[0].ID)
	assert.Equal(t, "p0.1", m.Periods[1].ID)
	assert.Equal(t, 11*time.Second, time.Duration(m.Periods[0].Duration), "the 1 s jump stays inside")
	assert.Equal(t, 6*time.Second, time.Duration(m.Periods[1].Duration))
	assert.Equal(t, m.Periods[0].Duration, m.Periods[1].Start, "back to back: the hole is not in the presentation")
	assert.Equal(t, 17*time.Second, time.Duration(m.MediaPresentationDuration))
	for pi, per := range m.Periods {
		seg0 := w.Segs[pi*5]
		for _, rp := range reps(per) {
			assert.Equal(t, rescaleDown(seg0.Start, rp.tpl.Timescale), rp.tpl.PresentationTimeOffset, "period %d rep %s", pi, rp.rep.ID)
			assert.Equal(t, w.Segs[pi*5].Parts[0].N, *rp.tpl.StartNumber, "period %d rep %s", pi, rp.rep.ID)
			segs := rp.tpl.Timeline.Resolve()
			assert.Len(t, segs, []int{5, 3}[pi], "period %d rep %s", pi, rp.rep.ID)
		}
	}

	dyn := parseMPD(t, buildMPD(w, Request{Rolling: true, Window: time.Hour}, clk.Now(), ""))
	require.Len(t, dyn.Periods, 1)
	assert.Equal(t, "p0", dyn.Periods[0].ID)
}
