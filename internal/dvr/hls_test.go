package dvr

import (
	"bytes"
	"cmp"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

func itoa(n uint64) string { return strconv.FormatUint(n, 10) }

func parseMedia(t testing.TB, b []byte) hls.MediaPlaylist {
	t.Helper()
	require.NotNil(t, b)
	pl, err := hls.ParseMedia(b)
	require.NoError(t, err)
	return pl
}

func parseMaster(t testing.TB, b []byte) hls.MultivariantPlaylist {
	t.Helper()
	require.NotNil(t, b)
	pl, err := hls.ParseMultivariant(b)
	require.NoError(t, err)
	return pl
}

// all returns the window of every listed segment.
func all(t testing.TB, rec *recording) window {
	t.Helper()
	floor, next, _ := rec.bounds()
	require.Less(t, floor, next)
	w, ok := rec.run(floor, next-1)
	require.True(t, ok)
	return w
}

// runOf returns the window of seq first to last.
func runOf(t testing.TB, rec *recording, first, last uint64) window {
	t.Helper()
	w, ok := rec.run(first, last)
	require.True(t, ok)
	return w
}

// h264Config returns the video config of the h264_aac.ts fixture.
func h264Config(t testing.TB) *media.TrackConfig {
	t.Helper()
	b, err := os.ReadFile("../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	d, err := ts.NewDemuxer(bytes.NewReader(b))
	require.NoError(t, err)
	for {
		f, err := d.Read()
		require.NoError(t, err)
		if f.Kind() == media.KindVideo && f.Config != nil {
			return f.Config
		}
	}
}

// synthAV returns secs seconds of 25 fps H.264 on track 0, a keyframe every 2 s, and 48 kHz AAC on track 1, in DTS
// order, as live's own tests synthesise them.
func synthAV(t testing.TB, epoch uint32, start int64, secs int) []hub.Delivery {
	t.Helper()
	cfg := h264Config(t)
	aac, err := media.NewAACConfig([]byte{0x11, 0x90})
	require.NoError(t, err)
	var out []hub.Delivery
	for i := range secs * 25 {
		key := i%50 == 0
		data := []byte{0x41, 0x9a, byte(i)}
		if key {
			data = []byte{0x65, 0x88, byte(i)}
		}
		pts := start + int64(i)*3600
		out = append(out, hub.Delivery{Frame: media.Frame{
			Track: 0, Config: cfg, PTS: pts, DTS: pts, Key: key, Data: [][]byte{data}, Epoch: epoch,
		}})
	}
	for pts := start; pts < start+int64(secs)*sec; pts += 1920 {
		out = append(out, hub.Delivery{Frame: media.Frame{
			Track: 1, Config: aac, PTS: pts, DTS: pts, Key: true, Data: [][]byte{{0x21, 0x00, byte(pts)}}, Epoch: epoch,
		}})
	}
	slices.SortStableFunc(out, func(a, b hub.Delivery) int { return cmp.Compare(a.Frame.DTS, b.Frame.DTS) })
	return out
}

// liveRecorded packages secs seconds of synthAV with a live packager whose sink feeds rec (epoch 1 anchored at t0),
// and returns the packager's handler once the recording has written every segment.
func liveRecorded(t *testing.T, rec *recording, window, secs int) http.Handler {
	t.Helper()
	h := hub.New(hub.Options{})
	h.SetAnchor(media.Anchor{Epoch: 1, Start: 0, Wall: t0})
	f := rec.begin(twoSec, day)
	p := live.NewPackager(h, live.Options{Window: window, Now: func() time.Time { return t0.Add(time.Hour) }, Sink: f})
	for _, d := range synthAV(t, 1, 0, secs) {
		p.Handle(d)
	}
	p.Flush()
	drain(t, rec)
	return live.Handler(func(name string) (*live.Packager, bool) { return p, name == "s" })
}

func get(t *testing.T, h http.Handler, path string) []byte {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
	require.Equal(t, http.StatusOK, w.Code, path)
	return w.Body.Bytes()
}

func TestRenditionMatchesLive(t *testing.T) {
	env, _ := testEnv(t)
	rec := open(t, t.TempDir(), env)
	srv := liveRecorded(t, rec, 8, 16)
	w := all(t, rec)
	require.Len(t, w.Segs, 8)

	for _, c := range []struct {
		dvr, live string
		track     int
	}{{"v0", "v0.m3u8", 0}, {"a0", "a1.m3u8", 1}} {
		want := parseMedia(t, get(t, srv, "/live/s/cmaf/"+c.live))
		got := parseMedia(t, buildRendition(w, c.dvr, false))
		require.Len(t, got.Segments, len(want.Segments), c.dvr)
		assert.Equal(t, want.MediaSequence, got.MediaSequence, c.dvr)
		assert.Equal(t, want.DiscontinuitySequence, got.DiscontinuitySequence, c.dvr)
		assert.Equal(t, want.TargetDuration, got.TargetDuration, c.dvr)
		assert.Equal(t, want.Independent, got.Independent, c.dvr)
		assert.True(t, got.Independent, c.dvr)
		assert.Equal(t, want.Ended, got.Ended, c.dvr)
		assert.Empty(t, got.Type, c.dvr)
		for i, g := range got.Segments {
			e := want.Segments[i]
			assert.Equal(t, e.Duration, g.Duration, "%s entry %d", c.dvr, i)
			assert.Equal(t, e.Discontinuity, g.Discontinuity, "%s entry %d", c.dvr, i)
			assert.Equal(t, e.Gap, g.Gap, "%s entry %d", c.dvr, i)
			assert.True(t, e.ProgramDateTime.Equal(g.ProgramDateTime), "%s entry %d: %v, live %v", c.dvr, i, g.ProgramDateTime, e.ProgramDateTime)
			assert.Equal(t, strconv.Itoa(c.track)+"-"+itoa(uint64(i))+".m4s", g.URI, "%s entry %d", c.dvr, i)
			assert.Equal(t, e.URI, g.URI, "%s entry %d", c.dvr, i)
			assert.Equal(t, "init-"+strconv.Itoa(c.track)+"-0.mp4", g.Map, "%s entry %d", c.dvr, i)
		}
		assert.False(t, got.Segments[0].ProgramDateTime.IsZero())
	}
}

// twoSessions records two sessions of video 0 and audio 1, n segments each, the second starting 30 s after the first
// ended.
func twoSessions(t *testing.T, n int) (*recording, time.Time) {
	t.Helper()
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, n, 2*sec)
	f.Close(StopStreamRestarted)
	end1 := s.end()
	f = rec.begin(twoSec, day)
	s = newSrc(epoch(0, 0, end1.Add(30*time.Second), vid(0), aud(1)))
	feed(clk, f, s, n, 2*sec)
	drain(t, rec)
	return rec, end1
}

func TestRenditionVOD(t *testing.T) {
	rec, _ := twoSessions(t, 5)
	w := runOf(t, rec, 6, 8)
	pl := parseMedia(t, buildRendition(w, "v0", true))
	assert.Equal(t, "VOD", pl.Type)
	assert.True(t, pl.Ended)
	assert.Equal(t, uint64(6), pl.MediaSequence)
	assert.Equal(t, w.Segs[0].DSeq, pl.DiscontinuitySequence)
	assert.Equal(t, uint64(1), pl.DiscontinuitySequence, "session 2's first segment is recorded before seq 6")
	assert.Len(t, pl.Segments, 3)
	assert.Equal(t, 2, pl.TargetDuration)

	live := parseMedia(t, buildRendition(w, "v0", false))
	assert.Empty(t, live.Type)
	assert.False(t, live.Ended)
}

// TestVODTargetIsTheWindows: a VOD playlist's EXT-X-TARGETDURATION is its window's own, so a longer segment recorded
// later leaves it as it was; a rolling playlist's is the recording's, which never falls.
func TestVODTargetIsTheWindows(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 4, 2*sec)
	drain(t, rec)
	before := buildRendition(runOf(t, rec, 0, 3), "v0", true)
	feed(clk, f, s, 1, 6*sec)
	drain(t, rec)
	w := runOf(t, rec, 0, 3)
	assert.Equal(t, string(before), string(buildRendition(w, "v0", true)))
	assert.Equal(t, 2, parseMedia(t, before).TargetDuration)
	assert.Equal(t, 6, parseMedia(t, buildRendition(w, "v0", false)).TargetDuration)
	assert.Equal(t, 6, parseMedia(t, buildRendition(runOf(t, rec, 0, 4), "v0", true)).TargetDuration)
}

func TestRenditionGap(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 3, 2*sec) // seq 0–2
	// seq 3 and 4: audio only
	for _, d := range []int64{2 * sec, 3 * sec} {
		g := s.next(d, 1)
		clk.Set(s.end())
		f.Segment(g, s.ep)
		settle(rec)
	}
	feed(clk, f, s, 2, 2*sec) // seq 5–6
	drain(t, rec)

	check := func(pl hls.MediaPlaylist, first uint64) {
		t.Helper()
		assert.Equal(t, first, pl.MediaSequence)
		for i, e := range pl.Segments {
			seq := first + uint64(i)
			assert.Equal(t, "init-0-0.mp4", e.Map, "seq %d", seq)
			switch seq {
			case 3, 4:
				assert.True(t, e.Gap, "seq %d", seq)
				assert.Equal(t, "gap-v0-"+itoa(seq)+".m4s", e.URI)
			default:
				assert.False(t, e.Gap, "seq %d", seq)
			}
		}
	}
	whole := parseMedia(t, buildRendition(runOf(t, rec, 0, 6), "v0", false))
	check(whole, 0)
	assert.Equal(t, 2*time.Second, whole.Segments[3].Duration)
	assert.Equal(t, 3*time.Second, whole.Segments[4].Duration, "a gap's EXTINF is its segment's duration")
	// The window slid past the last real entry before the gaps: they carry the map themselves.
	slid := buildRendition(runOf(t, rec, 3, 6), "v0", false)
	assert.Contains(t, string(slid), "#EXT-X-MAP:URI=\"init-0-0.mp4\"\n#EXT-X-PROGRAM-DATE-TIME:")
	slidPL := parseMedia(t, slid)
	check(slidPL, 3)
	assert.Equal(t, whole.Segments[3:], func() []hls.Segment {
		out := slices.Clone(slidPL.Segments)
		out[0].ProgramDateTime = time.Time{} // the first entry of a playlist has one
		return out
	}())
	// A gap's date-time is its segment's start.
	from3, _, _ := rec.walls(3)
	assert.True(t, slidPL.Segments[0].ProgramDateTime.Equal(from3.Truncate(time.Millisecond)))
	// a0 is real throughout.
	for _, e := range parseMedia(t, buildRendition(runOf(t, rec, 0, 6), "a0", false)).Segments {
		assert.False(t, e.Gap)
	}
	// Only gaps in the window: no playlist.
	assert.Nil(t, buildRendition(runOf(t, rec, 3, 4), "v0", false))
}

// TestGapDurationOfItsKind: a gap entry's EXTINF is the duration of its kind's part in another rendition, so a
// session's last segment, flushed with less video than audio, lists v1's gap at v0's duration; a0's entry keeps its
// own.
func TestGapDurationOfItsKind(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 2, 2*sec) // seq 0, 1
	g := s.next(2 * sec)      // seq 2: its video part is half the segment
	for i := range g.Parts {
		if g.Parts[i].Track == 0 {
			g.Parts[i].Timing.Duration /= 2
		}
	}
	clk.Set(s.end())
	f.Segment(g, s.ep)
	settle(rec)
	f.Close(StopStreamRestarted)

	f = rec.begin(Session{Target: 2 * sec, ABR: true}, day)
	s = newSrc(epoch(0, 0, s.end(), vid(0), vid(1), aud(2)))
	feed(clk, f, s, 2, 2*sec) // seq 3, 4
	drain(t, rec)

	w := all(t, rec)
	v0 := parseMedia(t, buildRendition(w, "v0", true))
	v1 := parseMedia(t, buildRendition(w, "v1", true))
	a0 := parseMedia(t, buildRendition(w, "a0", true))
	require.Len(t, v1.Segments, 5)
	for i := range 3 {
		assert.True(t, v1.Segments[i].Gap, "v1 entry %d", i)
		assert.Equal(t, v0.Segments[i].Duration, v1.Segments[i].Duration, "v1's gap %d lists v0's duration", i)
	}
	assert.Equal(t, time.Second, v1.Segments[2].Duration, "the flushed segment's video")
	assert.Equal(t, 2*time.Second, a0.Segments[2].Duration, "a0 keeps its own")
}

func TestRenditionAcrossSessions(t *testing.T) {
	rec, end1 := twoSessions(t, 3)
	for _, r := range []string{"v0", "a0"} {
		pl := parseMedia(t, buildRendition(all(t, rec), r, false))
		require.Len(t, pl.Segments, 6)
		for i, e := range pl.Segments {
			assert.Equal(t, i == 3, e.Discontinuity, "%s entry %d", r, i)
			assert.Equal(t, i == 0 || i == 3, !e.ProgramDateTime.IsZero(), "%s entry %d", r, i)
		}
		s2 := pl.Segments[3]
		assert.False(t, s2.ProgramDateTime.Before(end1.Truncate(time.Millisecond)), r)
		track := map[string]string{"v0": "0", "a0": "1"}[r]
		assert.Equal(t, "init-"+track+"-0.mp4", pl.Segments[2].Map)
		assert.Equal(t, "init-"+track+"-1.mp4", s2.Map, "a new map")
	}
}

// withTrack returns ep with track tr's codec string, codec and resolution replaced.
func withTrack(ep live.EpochInfo, tr int, codec string, c media.Codec, width, height int) live.EpochInfo {
	ep.Tracks = slices.Clone(ep.Tracks)
	for i := range ep.Tracks {
		if ep.Tracks[i].Track != tr {
			continue
		}
		cfg := *ep.Tracks[i].Config
		cfg.Codec, cfg.Width, cfg.Height = c, width, height
		ep.Tracks[i].Config, ep.Tracks[i].Codec = &cfg, codec
	}
	return ep
}

func TestPlaylistAcrossLadderChange(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)

	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1))) // avc1.64001f 1280x720, mp4a.40.2
	feed(clk, f, s, 2, 2*sec)
	f.Close(StopStreamRestarted)

	f = rec.begin(Session{Target: 2 * sec, ABR: true}, day)
	ep := epoch(0, 0, s.end(), vid(0), vid(1), vid(2), aud(3))
	ep = withTrack(ep, 0, "avc1.640028", media.CodecH264, 1920, 1080)
	ep = withTrack(ep, 1, "hvc1.1.6.L93.B0", media.CodecH265, 1280, 720)
	ep = withTrack(ep, 2, "avc1.64001e", media.CodecH264, 640, 360)
	ep = withTrack(ep, 3, "mp4a.40.5", media.CodecAAC, 0, 0)
	s = newSrc(ep)
	feed(clk, f, s, 2, 2*sec)
	f.Close(StopStreamRestarted)

	f = rec.begin(twoSec, day)
	s = newSrc(withTrack(epoch(0, 0, s.end(), vid(0), aud(1)), 0, "avc1.64001f", media.CodecH264, 960, 540))
	feed(clk, f, s, 2, 2*sec)
	drain(t, rec)

	w := all(t, rec)
	require.Equal(t, []string{"v0", "v1", "v2", "a0"}, renditions(w))

	a0 := parseMedia(t, buildRendition(w, "a0", true))
	uris := make([]string, 0, len(a0.Segments))
	maps := make([]string, 0, len(a0.Segments))
	for _, e := range a0.Segments {
		assert.False(t, e.Gap)
		uris = append(uris, e.URI)
		maps = append(maps, e.Map)
	}
	// n counts a track's parts recording-wide: track 1 was v1's in the second session.
	assert.Equal(t, []string{"1-0.m4s", "1-1.m4s", "3-0.m4s", "3-1.m4s", "1-4.m4s", "1-5.m4s"}, uris)
	assert.Equal(t, []string{"init-1-0.mp4", "init-1-0.mp4", "init-3-1.mp4", "init-3-1.mp4", "init-1-2.mp4", "init-1-2.mp4"}, maps)

	v0 := parseMedia(t, buildRendition(w, "v0", true))
	for _, e := range v0.Segments {
		assert.False(t, e.Gap)
	}
	firstN := map[string]int{"v1": 2, "v2": 0}
	for _, r := range []string{"v1", "v2"} {
		track := r[1:]
		pl := parseMedia(t, buildRendition(w, r, true))
		require.Len(t, pl.Segments, 6)
		for i, e := range pl.Segments {
			switch {
			case i < 2:
				assert.True(t, e.Gap, "%s entry %d", r, i)
				assert.Empty(t, e.Map, "%s entry %d: before the rendition's first part", r, i)
				assert.Equal(t, "gap-"+r+"-"+strconv.Itoa(i)+".m4s", e.URI)
			case i < 4:
				assert.False(t, e.Gap, "%s entry %d", r, i)
				assert.Equal(t, track+"-"+strconv.Itoa(firstN[r]+i-2)+".m4s", e.URI)
				assert.Equal(t, "init-"+track+"-1.mp4", e.Map)
			default:
				assert.True(t, e.Gap, "%s entry %d", r, i)
				assert.Equal(t, "init-"+track+"-1.mp4", e.Map, "%s entry %d: the second session's init", r, i)
			}
		}
	}
	// The third session alone: v1's gaps carry the second session's init themselves.
	assert.Contains(t, string(buildRendition(w, "v1", true)), "#EXT-X-MAP:URI=\"init-1-1.mp4\"")
	assert.Nil(t, buildRendition(runOf(t, rec, 4, 5), "v1", true), "only gaps")
	assert.False(t, parseMedia(t, buildRendition(w, "v0", true)).Independent, "an HEVC part is listed")
	assert.True(t, parseMedia(t, buildRendition(runOf(t, rec, 4, 5), "v0", true)).Independent)

	m := parseMaster(t, buildMaster(w, "from=1&dur=12", ""))
	require.Len(t, m.Variants, 3)
	require.Len(t, m.Renditions, 1)
	assert.Equal(t, "a0.m3u8?from=1&dur=12", m.Renditions[0].URI)
	assert.False(t, m.Independent)
	byURI := map[string]hls.Variant{}
	for _, v := range m.Variants {
		byURI[v.URI] = v
		assert.Equal(t, "aud", v.Audio)
	}
	v := byURI["v0.m3u8?from=1&dur=12"]
	assert.Equal(t, "avc1.64001f,avc1.640028,mp4a.40.2,mp4a.40.5", v.Codecs)
	assert.Equal(t, [2]int{1920, 1080}, [2]int{v.Width, v.Height})
	v = byURI["v1.m3u8?from=1&dur=12"]
	assert.Equal(t, "hvc1.1.6.L93.B0,mp4a.40.2,mp4a.40.5", v.Codecs)
	assert.Equal(t, [2]int{1280, 720}, [2]int{v.Width, v.Height})
	v = byURI["v2.m3u8?from=1&dur=12"]
	assert.Equal(t, "avc1.64001e,mp4a.40.2,mp4a.40.5", v.Codecs)
	assert.Equal(t, [2]int{640, 360}, [2]int{v.Width, v.Height})
	assert.Equal(t, []string{"v0.m3u8?from=1&dur=12", "v1.m3u8?from=1&dur=12", "v2.m3u8?from=1&dur=12"},
		[]string{m.Variants[0].URI, m.Variants[1].URI, m.Variants[2].URI})
}

// discNumbers returns each entry's discontinuity sequence number (RFC 8216 section 6.2.2) by its media sequence
// number.
func discNumbers(pl hls.MediaPlaylist) map[uint64]uint64 {
	out := map[uint64]uint64{}
	d := pl.DiscontinuitySequence
	for i, e := range pl.Segments {
		if e.Discontinuity {
			d++
		}
		out[pl.MediaSequence+uint64(i)] = d
	}
	return out
}

func TestDiscontinuitySequenceStable(t *testing.T) {
	rec, _ := twoSessions(t, 5) // seq 5 opens session 2
	reads := map[uint64]map[uint64]uint64{}
	for first := uint64(0); first <= 7; first++ {
		w := runOf(t, rec, first, first+2) // a window of 3 sliding past seq 5
		for _, r := range []string{"v0", "a0"} {
			pl := parseMedia(t, buildRendition(w, r, false))
			assert.Equal(t, first, pl.MediaSequence)
			for seq, d := range discNumbers(pl) {
				if prev, ok := reads[seq]; ok {
					for _, p := range prev {
						assert.Equal(t, p, d, "seq %d, window from %d", seq, first)
					}
				}
				if reads[seq] == nil {
					reads[seq] = map[uint64]uint64{}
				}
				reads[seq][first] = d
			}
		}
	}
	for seq, ds := range reads {
		want := uint64(0)
		if seq >= 5 {
			want = 1
		}
		for _, d := range ds {
			assert.Equal(t, want, d, "seq %d", seq)
		}
	}
	// The discontinuity segment itself first: its own tag is in the playlist.
	pl := parseMedia(t, buildRendition(runOf(t, rec, 5, 7), "v0", false))
	assert.Zero(t, pl.DiscontinuitySequence)
	assert.True(t, pl.Segments[0].Discontinuity)
	pl = parseMedia(t, buildRendition(runOf(t, rec, 6, 8), "v0", false))
	assert.Equal(t, uint64(1), pl.DiscontinuitySequence)
	assert.Contains(t, string(buildRendition(runOf(t, rec, 6, 8), "v0", false)), "#EXT-X-DISCONTINUITY-SEQUENCE:1\n")
}

func TestMaster(t *testing.T) {
	t.Run("non-ABR, as live", func(t *testing.T) {
		env, _ := testEnv(t)
		rec := open(t, t.TempDir(), env)
		srv := liveRecorded(t, rec, 8, 16)
		w := all(t, rec)
		want := parseMaster(t, get(t, srv, "/live/s/cmaf/master.m3u8"))
		require.Len(t, want.Variants, 1)

		got := parseMaster(t, buildMaster(w, "delay=30&window=600", ""))
		require.Len(t, got.Variants, 1)
		v := got.Variants[0]
		assert.Equal(t, "v0.m3u8?delay=30&window=600", v.URI)
		assert.Equal(t, "aud", v.Audio)
		assert.Equal(t, want.Variants[0].Codecs, v.Codecs)
		assert.Equal(t, want.Variants[0].Width, v.Width)
		assert.Equal(t, want.Variants[0].Height, v.Height)
		assert.Equal(t, want.Variants[0].Bandwidth, v.Bandwidth)
		assert.Equal(t, want.Independent, got.Independent)
		assert.Regexp(t, `^avc1\.[0-9A-Fa-f]{6},mp4a\.40\.2$`, v.Codecs)
		require.Len(t, got.Renditions, 1)
		a := got.Renditions[0]
		assert.Equal(t, hls.Rendition{Type: "AUDIO", GroupID: "aud", Name: "audio", URI: "a0.m3u8?delay=30&window=600", Default: true}, a)

		def := buildMaster(w, "", "vi")
		assert.NotContains(t, string(def), "?", "a default rolling request has no query")
		got = parseMaster(t, def)
		assert.Equal(t, "v0.m3u8", got.Variants[0].URI)
		assert.Equal(t, "a0.m3u8", got.Renditions[0].URI)
		assert.Equal(t, "vi", got.Renditions[0].Language)
		assert.NotContains(t, string(buildMaster(w, "", "not a tag\"")), "LANGUAGE")
	})
	t.Run("ABR", func(t *testing.T) {
		env, clk := testEnv(t)
		rec := open(t, t.TempDir(), env)
		f := rec.begin(Session{Target: 2 * sec, ABR: true}, day)
		s := newSrc(epoch(0, 0, t0, vid(0), vid(1), vid(2), aud(3)))
		for range 3 { // parts in descending track order: the renditions are still listed by rank
			g := s.next(2*sec, 3, 2, 1, 0)
			clk.Set(s.end())
			f.Segment(g, s.ep)
			settle(rec)
		}
		drain(t, rec)
		require.Equal(t, "v2", all(t, rec).Segs[0].Parts[1].R)
		require.Equal(t, []string{"v0", "v1", "v2", "a0"}, renditions(all(t, rec)))
		got := parseMaster(t, buildMaster(all(t, rec), "", ""))
		require.Len(t, got.Variants, 3)
		for i, v := range got.Variants {
			assert.Equal(t, "v"+strconv.Itoa(i)+".m3u8", v.URI)
			assert.Equal(t, "aud", v.Audio)
			assert.Equal(t, "avc1.64001f,mp4a.40.2", v.Codecs)
		}
		require.Len(t, got.Renditions, 1)
		assert.Equal(t, "a0.m3u8", got.Renditions[0].URI)
		assert.True(t, got.Independent)
	})
	t.Run("audio only", func(t *testing.T) {
		env, clk := testEnv(t)
		rec := open(t, t.TempDir(), env)
		f := rec.begin(twoSec, day)
		feed(clk, f, newSrc(epoch(0, 0, t0, aud(0))), 3, 2*sec)
		drain(t, rec)
		w := all(t, rec)
		require.Equal(t, []string{"a0"}, renditions(w))
		got := parseMaster(t, buildMaster(w, "", ""))
		require.Len(t, got.Variants, 1)
		assert.Equal(t, "a0.m3u8", got.Variants[0].URI)
		assert.Empty(t, got.Variants[0].Audio)
		assert.Equal(t, "mp4a.40.2", got.Variants[0].Codecs)
		assert.Empty(t, got.Renditions)
		assert.False(t, got.Independent, "no video: as live")

		got = parseMaster(t, buildMaster(w, "", "vi"))
		require.Len(t, got.Variants, 1)
		assert.Equal(t, "aud", got.Variants[0].Audio)
		assert.Equal(t, []hls.Rendition{{Type: "AUDIO", GroupID: "aud", Name: "audio", Language: "vi", Default: true}}, got.Renditions)
		assert.False(t, parseMedia(t, buildRendition(w, "a0", false)).Independent)
	})
	t.Run("forced", func(t *testing.T) {
		env, clk := testEnv(t)
		rec := open(t, t.TempDir(), env)
		f := rec.begin(twoSec, day)
		s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
		feed(clk, f, s, 2, 2*sec)
		g := s.next(2 * sec)
		g.Forced = true
		clk.Set(s.end())
		f.Segment(g, s.ep)
		drain(t, rec)
		assert.False(t, parseMaster(t, buildMaster(all(t, rec), "", "")).Independent)
		assert.False(t, parseMedia(t, buildRendition(all(t, rec), "v0", false)).Independent)
		assert.True(t, parseMedia(t, buildRendition(runOf(t, rec, 0, 1), "v0", false)).Independent)
	})
}

func TestRenditionUnknown(t *testing.T) {
	rec, _ := twoSessions(t, 2)
	w := all(t, rec)
	for _, r := range []string{"v7", "v1", "a1", "x0", ""} {
		assert.Nil(t, buildRendition(w, r, false), r)
	}
	assert.Nil(t, buildMaster(window{}, "", ""))
	assert.Empty(t, renditions(window{}))
}

// TestProgramDateTimeOfPart: a real entry's date-time is its part's earliest time, which may be before its segment's
// start (audio ahead of the keyframe); a gap's is its segment's start.
func TestProgramDateTimeOfPart(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 1, 2*sec)
	g := s.next(2 * sec)               // seq 1, from 2 s
	g.Parts[1].Timing.Earliest -= 4800 // 100 ms at 48 kHz
	g.Parts[1].Timing.Duration += 4800
	clk.Set(s.end())
	f.Segment(g, s.ep)
	feed(clk, f, s, 1, 2*sec)
	drain(t, rec)
	w := runOf(t, rec, 1, 2)
	v0 := parseMedia(t, buildRendition(w, "v0", false))
	a0 := parseMedia(t, buildRendition(w, "a0", false))
	at2 := t0.Add(2 * time.Second)
	assert.True(t, v0.Segments[0].ProgramDateTime.Equal(at2.Truncate(time.Millisecond)), v0.Segments[0].ProgramDateTime)
	assert.True(t, a0.Segments[0].ProgramDateTime.Equal(at2.Add(-100*time.Millisecond).Truncate(time.Millisecond)), a0.Segments[0].ProgramDateTime)
	assert.Equal(t, 2100*time.Millisecond, a0.Segments[0].Duration)
}

// TestProgramDateTimeAfterClockStep (Task 9 review): after a wall clock stepped back, R-DV10 moves the new session's
// period so that its first segment starts at the last recorded wall end. The entry that opens the session takes its
// date-time from that segment start, not from its part's earliest time, which audio ahead of the keyframe puts
// earlier: the date-times stay in order (osconform's date-order rule allows 1 ms).
func TestProgramDateTimeAfterClockStep(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 3, 2*sec)
	f.Close(StopStreamRestarted)
	end1 := s.end()

	f = rec.begin(twoSec, day)
	s = newSrc(epoch(0, 10*sec, end1.Add(-5*time.Second), vid(0), aud(1))) // the clock stepped back 5 s
	g := s.next(2 * sec)
	g.Parts[1].Timing.Earliest -= 4800 // audio 100 ms ahead of the keyframe
	g.Parts[1].Timing.Duration += 4800
	clk.Set(s.end())
	f.Segment(g, s.ep)
	feed(clk, f, s, 1, 2*sec)
	drain(t, rec)
	from3, _, _ := rec.walls(3)
	require.Equal(t, end1, from3, "the period was moved by the shortfall")

	for _, r := range []string{"v0", "a0"} {
		pl := parseMedia(t, buildRendition(all(t, rec), r, false))
		require.True(t, pl.Segments[3].Discontinuity)
		chainEnd := pl.Segments[0].ProgramDateTime
		for _, e := range pl.Segments[:3] {
			chainEnd = chainEnd.Add(e.Duration)
		}
		pdt := pl.Segments[3].ProgramDateTime
		assert.True(t, pdt.Equal(end1.Truncate(time.Millisecond)), "%s: %v", r, pdt)
		assert.False(t, pdt.Before(chainEnd.Add(-time.Millisecond)), "%s: %v before the previous entry's end %v", r, pdt, chainEnd)
	}
}
