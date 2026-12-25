package dvr

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
)

// ladderSession is a session of a ladder of three renditions that records the ones labelled, all with none given.
func ladderSession(labels ...string) Session {
	return Session{Target: 2 * sec, ABR: true, Labels: []string{"1080p", "720p", "480p"}, Renditions: labels}
}

// ladderEpoch is an epoch of ladderSession's packager: a video track per rendition, then the audio.
func ladderEpoch(wall time.Time) live.EpochInfo {
	return epoch(0, 0, wall, vid(0), vid(1), vid(2), aud(3))
}

// partLabels are the renditions of a segment's parts.
func partLabels(s segRec) []string {
	out := make([]string, 0, len(s.Parts))
	for _, p := range s.Parts {
		out = append(out, p.R)
	}
	return out
}

// TestTrackNames: every video track of a ladder records its rendition's label, in the chunk's index and in the ones
// after it that hold its init for a gap; audio, and a session without a ladder, records none.
func TestTrackNames(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(ladderSession(), day)
	s := newSrc(ladderEpoch(t0))
	feed(clk, f, s, 2, 2*sec)
	f.Close(StopStreamRestarted)
	drain(t, rec)
	tickNow(t, rec) // sealed: the next session writes a new chunk

	f = rec.begin(twoSec, day)
	s = newSrc(epoch(0, 0, s.end(), vid(0), aud(1)))
	feed(clk, f, s, 1, 2*sec)
	drain(t, rec)

	names := func(w window) map[mapRef]string {
		out := map[mapRef]string{}
		for m, k := range w.Tracks {
			out[m] = k.Name
		}
		return out
	}
	want := map[mapRef]string{
		{0, 0}: "1080p", {0, 1}: "720p", {0, 2}: "480p", {0, 3}: "",
		{1, 0}: "", {1, 1}: "",
	}
	assert.Equal(t, want, names(all(t, rec)))
	second := map[mapRef]string{}
	for _, r := range idxRecords(t, dir, 2) {
		if r.kind == kindTrack {
			second[mapRef{r.k.Period, r.k.Track}] = r.k.Name
		}
	}
	assert.Equal(t, map[mapRef]string{{0, 1}: "720p", {0, 2}: "480p", {1, 0}: "", {1, 1}: ""}, second,
		"the inits the gaps name")

	f.Close(StopStreamStopped)
	drain(t, rec)
	closeRec(t, rec)
	assert.Equal(t, want, names(all(t, open(t, dir, env))), "after a restart")
}

// v200Track is a track record as v2.0.0 reads it.
type v200Track struct {
	Period uint32 `json:"period"`
	Track  int    `json:"track"`
	Kind   string `json:"kind"`
	Codec  string `json:"codec,omitempty"`
	H264   bool   `json:"h264,omitempty"`
	Scale  uint32 `json:"scale"`
	Width  int    `json:"w,omitempty"`
	Height int    `json:"h,omitempty"`
	Rate   int    `json:"rate,omitempty"`
	Chans  int    `json:"ch,omitempty"`
	Init   span   `json:"init"`
}

// TestNamedRecordsReadBothWays: the label and the open-GOP mark are optional fields of version 1. v2.0.0, which
// decodes with encoding/json and ignores what it does not know, reads a record that has them; a record of v2.0.0
// reads without them (TestTrackRecWithoutIDR); and one that has neither is written as v2.0.0 wrote it.
func TestNamedRecordsReadBothWays(t *testing.T) {
	require.Equal(t, 1, formatVersion)
	k := trackRec{Period: 3, Track: 1, Kind: "video", Name: "720p", Codec: "avc1.64001f", H264: true, Scale: 90000, Width: 1280, Height: 720}
	b, err := encodeRecord(&record{kind: kindTrack, k: k})
	require.NoError(t, err)
	assert.Contains(t, string(b[recHead:]), `"name":"720p"`)
	var old v200Track
	require.NoError(t, json.Unmarshal(b[recHead:], &old))
	assert.Equal(t, v200Track{Period: 3, Track: 1, Kind: "video", Codec: "avc1.64001f", H264: true, Scale: 90000, Width: 1280, Height: 720}, old)
	r, err := decodeBody(b[recHead:])
	require.NoError(t, err)
	assert.Equal(t, k, r.k)

	sg := segRec{Parts: []partRec{{Track: 0, R: "v0", Dur: 1}, {Track: 1, R: "a0", Dur: 1}}}
	b, err = encodeRecord(&record{kind: kindSegment, s: sg})
	require.NoError(t, err)
	assert.NotContains(t, string(b[recHead:]), "open")
	sg.Parts[0].Open = true
	b, err = encodeRecord(&record{kind: kindSegment, s: sg})
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(b[recHead:]), `"open":true`))
	r, err = decodeBody(b[recHead:])
	require.NoError(t, err)
	assert.Equal(t, sg, r.s)
}

// TestOddNameIsKept: a label this build would not write does not make a record torn, which would cut the recording
// there.
func TestOddNameIsKept(t *testing.T) {
	ix := newIndex(0)
	for _, r := range []record{
		{kind: kindHeader, h: headerRec{V: 1}},
		{kind: kindPeriod, p: periodRec{}},
	} {
		require.NoError(t, ix.check(&r, -1))
		ix.apply(&r)
	}
	assert.NoError(t, ix.check(&record{kind: kindTrack, k: trackRec{Kind: "video", Name: "4K <&> Ünïcode", Scale: 90000}}, -1))
}

// TestRecordSomeRenditions: a session that names renditions records those and the audio, from its first segment, and
// what it serves is a recording that never had the others: no gap entry, no variant, no representation.
func TestRecordSomeRenditions(t *testing.T) {
	for _, c := range []struct {
		name     string
		record   []string
		want     []string
		variants []string
	}{
		{"none named", nil, []string{"v0", "v1", "v2", "a0"}, []string{"v0.m3u8", "v1.m3u8", "v2.m3u8"}},
		{"the first", []string{"1080p"}, []string{"v0", "a0"}, []string{"v0.m3u8"}},
		{"two, in another order", []string{"480p", "720p"}, []string{"v1", "v2", "a0"}, []string{"v1.m3u8", "v2.m3u8"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			env, clk := testEnv(t)
			rec := open(t, t.TempDir(), env)
			f := rec.begin(ladderSession(c.record...), day)
			feed(clk, f, newSrc(ladderEpoch(t0)), 3, 2*sec)
			drain(t, rec)

			assert.Zero(t, rec.info().Dropped)
			w := all(t, rec)
			require.Len(t, w.Segs, 3)
			for _, sg := range w.Segs {
				assert.Equal(t, c.want, partLabels(sg))
				assert.Empty(t, sg.Gaps)
			}
			assert.Equal(t, c.want, renditions(w))
			m := parseMaster(t, buildMaster(w, "", ""))
			uris := make([]string, 0, len(m.Variants))
			for _, v := range m.Variants {
				uris = append(uris, v.URI)
				assert.Equal(t, "aud", v.Audio)
			}
			assert.Equal(t, c.variants, uris)
			mpd := parseMPD(t, buildMPD(w, rolling, t0.Add(time.Hour), ""))
			require.Len(t, mpd.Periods, 1)
			assert.Len(t, reps(mpd.Periods[0]), len(c.want))
		})
	}
}

// TestRecordRenditionsWithoutLadder: without a ladder every track is recorded, whatever the session names.
func TestRecordRenditionsWithoutLadder(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(Session{Target: 2 * sec, Renditions: []string{"720p"}}, day)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1), aud(2))), 1, 2*sec)
	drain(t, rec)
	assert.Equal(t, []string{"v0", "a0", ""}, partLabels(all(t, rec).Segs[0]))
}

// TestSetRenditions: an edit of what is recorded, in the middle of a session, starts a new period of it at the next
// segment. No segment is lost and the wall runs on; the renditions dropped are gap entries while the window still has
// media of them, and gone after; every Period of the MPD starts where the one before ended.
func TestSetRenditions(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(ladderSession(), day)
	s := newSrc(ladderEpoch(t0))
	feed(clk, f, s, 2, 2*sec)
	f.SetRenditions([]string{"1080p"})
	feed(clk, f, s, 2, 2*sec)
	f.SetRenditions([]string{"720p", "480p"})
	feed(clk, f, s, 2, 2*sec)
	f.SetRenditions(nil)
	feed(clk, f, s, 2, 2*sec)
	drain(t, rec)

	check := func(rec *recording) {
		t.Helper()
		assert.Zero(t, rec.info().Dropped)
		w := all(t, rec)
		require.Len(t, w.Segs, 8, "no segment is lost")
		want := [][]string{{"v0", "v1", "v2", "a0"}, {"v0", "a0"}, {"v1", "v2", "a0"}, {"v0", "v1", "v2", "a0"}}
		for i, sg := range w.Segs {
			assert.Equal(t, uint64(i), sg.Seq)
			assert.Equal(t, uint32(i/2), sg.Period, "segment %d", i)
			assert.Equal(t, want[i/2], partLabels(sg), "segment %d", i)
			assert.Equal(t, i > 0 && i%2 == 0, sg.Disc, "segment %d", i)
			p := w.Periods[sg.Period]
			assert.Equal(t, uint64(0), p.Session, "one session")
			assert.Equal(t, t0.Add(time.Duration(i)*2*time.Second).UnixMicro(), wallUS(p, sg.Start), "segment %d", i)
		}
		tl := rec.timeline(time.Time{}, time.Time{}, 10)
		assert.Len(t, tl.Ranges, 1, "one recorded range")
		assert.Empty(t, tl.Gaps)

		// Of the window across the edit, the rung dropped is a gap with its last init; of the one after, it is not there.
		v1 := parseMedia(t, buildRendition(runOf(t, rec, 0, 3), "v1", true))
		require.Len(t, v1.Segments, 4)
		for i, e := range v1.Segments {
			assert.Equal(t, i >= 2, e.Gap, "entry %d", i)
			assert.Equal(t, "init-1-0.mp4", e.Map, "entry %d", i)
		}
		assert.Nil(t, buildRendition(runOf(t, rec, 2, 3), "v1", true))
		assert.Len(t, parseMaster(t, buildMaster(runOf(t, rec, 2, 3), "", "")).Variants, 1)

		mpd := parseMPD(t, buildMPD(w, rolling, t0.Add(time.Hour), ""))
		require.Len(t, mpd.Periods, 4)
		for i, per := range mpd.Periods {
			assert.Equal(t, dash.Duration(astLead+time.Duration(i)*4*time.Second), per.Start, "period %d", i)
			assert.Len(t, reps(per), len(want[i]), "period %d", i)
		}
	}
	check(rec)

	f.Close(StopStreamStopped)
	drain(t, rec)
	closeRec(t, rec)
	check(open(t, dir, env))
}

// TestSetRenditionsAfterClockStep: a session that began after the clock was stepped back has its walls moved past what
// was recorded before it (R-DV10). A period that an edit starts in the same epoch keeps that move: the wall runs on.
func TestSetRenditionsAfterClockStep(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(ladderSession(), day)
	feed(clk, f, newSrc(ladderEpoch(t0)), 2, 2*sec)
	f.Close(StopStreamRestarted)

	f = rec.begin(ladderSession(), day)
	s := newSrc(ladderEpoch(t0)) // 4 s back
	feed(clk, f, s, 1, 2*sec)
	f.SetRenditions([]string{"1080p"})
	feed(clk, f, s, 2, 2*sec)
	drain(t, rec)
	w := all(t, rec)
	require.Len(t, w.Segs, 5)
	for i, sg := range w.Segs {
		assert.Equal(t, []uint32{0, 0, 1, 2, 2}[i], sg.Period)
		at := time.UnixMicro(wallUS(w.Periods[sg.Period], sg.Start)).Sub(t0)
		assert.InDelta(t, float64(i*2), at.Seconds(), 0.001, "segment %d", i)
	}
	assert.Len(t, rec.timeline(time.Time{}, time.Time{}, 10).Ranges, 1)
}

// TestSetRenditionsAndTarget: an edit of the segment length and one of the renditions meet in one session. A period
// that starts after the length changed has the new target as its own, and one that goes on names it by segment.
func TestSetRenditionsAndTarget(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(ladderSession(), day)
	s := newSrc(ladderEpoch(t0))
	feed(clk, f, s, 1, 2*sec)
	f.SetTarget(4 * sec)
	feed(clk, f, s, 1, 4*sec)
	f.SetRenditions([]string{"1080p"})
	feed(clk, f, s, 1, 4*sec)
	f.SetTarget(sec)
	f.SetRenditions([]string{"720p"})
	feed(clk, f, s, 1, sec)
	drain(t, rec)

	w := all(t, rec)
	require.Len(t, w.Segs, 4)
	for i, want := range []struct {
		period uint32
		own    int64 // the segment's target, 0: its period's
		target int64 // the period's
	}{{0, 0, 2 * sec}, {0, 4 * sec, 2 * sec}, {1, 0, 4 * sec}, {2, 0, sec}} {
		sg := w.Segs[i]
		assert.Equal(t, want.period, sg.Period, "segment %d", i)
		assert.EqualValues(t, want.own, sg.Target, "segment %d", i)
		assert.EqualValues(t, want.target, w.Periods[sg.Period].Target, "segment %d", i)
	}
	assert.Zero(t, rec.info().Dropped)
	assert.Len(t, rec.timeline(time.Time{}, time.Time{}, 10).Ranges, 1)
}

// TestSetRenditionsQueued: the segments that were queued before an edit keep the renditions and the period of then.
func TestSetRenditionsQueued(t *testing.T) {
	rec, clk, b := stalled(t)
	f := rec.begin(ladderSession(), day)
	s := newSrc(ladderEpoch(t0))
	for i := range 4 {
		if i == 2 {
			f.SetRenditions([]string{"1080p"})
		}
		g := s.next(2 * sec)
		clk.Set(s.end())
		f.Segment(g, s.ep)
	}
	b.unblock()
	drain(t, rec)
	w := all(t, rec)
	require.Len(t, w.Segs, 4)
	for i, sg := range w.Segs {
		assert.Len(t, sg.Parts, []int{4, 4, 2, 2}[i], "segment %d", i)
		assert.Equal(t, []uint32{0, 0, 1, 1}[i], sg.Period, "segment %d", i)
	}
}

// TestSetRenditionsConcurrently: an edit may come while the packager hands over a segment (run it with -race).
func TestSetRenditionsConcurrently(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(ladderSession(), day)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 200 {
			f.SetRenditions([]string{ladderSession().Labels[i%3]})
		}
	}()
	feed(clk, f, newSrc(ladderEpoch(t0)), 20, 2*sec)
	<-done
	drain(t, rec)
	w := all(t, rec)
	require.Len(t, w.Segs, 20)
	for _, sg := range w.Segs {
		assert.Contains(t, partLabels(sg), "a0")
	}
}

// TestIndependentOpenGOP: the time-shifted playlists carry EXT-X-INDEPENDENT-SEGMENTS as live's do: not while a
// listed segment starts on an H.264 keyframe that is no IDR. A recording that leaves the rendition with such
// keyframes out has the tag, and so has one made before the mark existed.
func TestIndependentOpenGOP(t *testing.T) {
	h := hub.New(hub.Options{})
	h.SetAnchor(media.Anchor{Epoch: 1, Start: 0, Wall: t0})
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	p := live.NewPackager(h, live.Options{Window: 100, Now: func() time.Time { return t0.Add(time.Hour) }, Sink: rec.begin(twoSec, day)})
	ds := synthAV(t, 1, 0, 8) // a keyframe every 2 s
	for i := range ds {
		if fr := &ds[i].Frame; fr.Track == 0 && fr.Key && fr.PTS == 4*sec {
			fr.Data = [][]byte{{0x06, 0x06, 0x01, 0xc4, 0x80}, {0x41, 0x88, 0x80, 0x01}} // a recovery point, an I slice
		}
	}
	for _, d := range ds {
		p.Handle(d)
	}
	p.Flush()
	drain(t, rec)
	tag := func(w window) []bool {
		return []bool{
			parseMedia(t, buildRendition(w, "v0", false)).Independent,
			parseMedia(t, buildRendition(w, "a0", false)).Independent,
			parseMaster(t, buildMaster(w, "", "")).Independent,
		}
	}
	require.Len(t, all(t, rec).Segs, 4)
	assert.Equal(t, []bool{true, true, true}, tag(runOf(t, rec, 0, 1)))
	assert.Equal(t, []bool{false, false, false}, tag(all(t, rec)))
	assert.Equal(t, []bool{true, true, true}, tag(runOf(t, rec, 3, 3)))

	rec = open(t, t.TempDir(), env)
	f := rec.begin(ladderSession("720p"), day)
	s := newSrc(ladderEpoch(clk.Now()))
	g := s.next(2 * sec)
	g.OpenGOP, g.Parts[0].OpenGOP = true, true
	f.Segment(g, s.ep)
	drain(t, rec)
	assert.Equal(t, true, parseMedia(t, buildRendition(all(t, rec), "v1", false)).Independent)
}
