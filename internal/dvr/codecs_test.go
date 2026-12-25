package dvr

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4/fmp4test"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
)

// synthAV1 returns secs seconds of the AV1 fixture (320x240, 25 fps, a key
// frame every 25 frames), looped, on track 0, and 48 kHz AAC on track 1, in
// DTS order.
func synthAV1(t testing.TB, epoch uint32, secs int) []hub.Delivery {
	t.Helper()
	var out []hub.Delivery
	for n := 0; n < secs*25; {
		for _, f := range fmp4test.AV1Frames(t, "../../testdata/fixtures/av1_320.obu", 0, int64(n)*fmp4test.AV1FrameTicks) {
			if n == secs*25 {
				break
			}
			f.Epoch = epoch
			out = append(out, hub.Delivery{Frame: f})
			n++
		}
	}
	aac, err := media.NewAACConfig([]byte{0x11, 0x90})
	require.NoError(t, err)
	for pts := int64(0); pts < int64(secs)*sec; pts += 1920 {
		out = append(out, hub.Delivery{Frame: media.Frame{
			Track: 1, Config: aac, PTS: pts, DTS: pts, Key: true, Data: [][]byte{{0x21, 0x00, byte(pts)}}, Epoch: epoch,
		}})
	}
	slices.SortStableFunc(out, func(a, b hub.Delivery) int { return cmp.Compare(a.Frame.DTS, b.Frame.DTS) })
	return out
}

// recordAV1 packages secs seconds of synthAV1 with a live packager whose sink feeds rec, and returns the packager
// once the recording has written every segment.
func recordAV1(t *testing.T, rec *recording, secs int) *live.Packager {
	t.Helper()
	h := hub.New(hub.Options{})
	h.SetAnchor(media.Anchor{Epoch: 1, Start: 0, Wall: t0})
	f := rec.begin(twoSec, day)
	p := live.NewPackager(h, live.Options{Window: 100, Now: func() time.Time { return t0.Add(time.Hour) }, Sink: f})
	for _, d := range synthAV1(t, 1, secs) {
		p.Handle(d)
	}
	p.Flush()
	require.Zero(t, p.Errors())
	drain(t, rec)
	return p
}

// checkAV1Recording checks what a recording of recordAV1 serves: the av01 init the packager wrote, and the
// time-shifted playlists and MPD with the AV1 codecs string.
func checkAV1Recording(t *testing.T, rec *recording, init []byte, codec string) {
	t.Helper()
	w := all(t, rec)
	require.NotEmpty(t, w.Segs)
	k := w.Tracks[mapRef{0, 0}]
	assert.Equal(t, "video", k.Kind)
	assert.Equal(t, codec, k.Codec)
	assert.False(t, k.H264)
	assert.False(t, k.IDR, "a session without EncodedKeys")
	assert.Equal(t, 320, k.Width)
	assert.Equal(t, 240, k.Height)

	path, sp, ok := rec.locateInit(context.Background(), 0, 0)
	require.True(t, ok)
	got := readPath(t, path, sp)
	assert.Equal(t, init, got)
	assert.True(t, bytes.Contains(got, []byte("av01")) && bytes.Contains(got, []byte("av1C")))

	pl := parseMedia(t, buildRendition(w, "v0", false))
	require.Len(t, pl.Segments, len(w.Segs))
	for i, e := range pl.Segments {
		assert.False(t, e.Gap, "entry %d", i)
		assert.Equal(t, "init-0-0.mp4", e.Map, "entry %d", i)
	}
	assert.False(t, pl.Independent, "AV1 of a source: today's H.264 rule")

	m := parseMaster(t, buildMaster(w, "", ""))
	require.Len(t, m.Variants, 1)
	assert.Equal(t, codec+",mp4a.40.2", m.Variants[0].Codecs)
	assert.Equal(t, 320, m.Variants[0].Width)

	mpd := parseMPD(t, buildMPD(w, rolling, t0.Add(time.Hour), ""))
	require.Len(t, mpd.Periods, 1)
	rs := reps(mpd.Periods[0])
	codecs := make([]string, 0, len(rs))
	for _, r := range rs {
		codecs = append(codecs, r.rep.Codecs)
	}
	assert.Equal(t, []string{codec, "mp4a.40.2"}, codecs)
}

// TestRecordAV1: a recording of a packager whose hub carries AV1 stores the av01 init and the parts, and serves the
// time-shifted cmaf/ playlists and the MPD with the AV1 codecs string; a recovery after a crash keeps them.
func TestRecordAV1(t *testing.T) {
	dir := t.TempDir()
	env, _ := testEnv(t)
	k := &killFS{fileOps: osFiles}
	env.fs = k
	rec := open(t, dir, env)
	p := recordAV1(t, rec, 8)

	snap := p.Snapshot()
	require.NotEmpty(t, snap.Epochs)
	et, ok := snap.Epochs[0].Track(0)
	require.True(t, ok)
	require.Equal(t, media.CodecAV1, et.Config.Codec)
	require.True(t, strings.HasPrefix(et.Codec, "av01.0."), et.Codec)
	checkAV1Recording(t, rec, et.Init, et.Codec)
	segs := rec.info().Segments
	require.Positive(t, segs)

	abandon(t, rec, k) // killed with the session open
	env2, _ := testEnv(t)
	again := open(t, dir, env2)
	require.NoError(t, again.opened())
	assert.Equal(t, segs, again.info().Segments)
	checkAV1Recording(t, again, et.Init, et.Codec)
}

// hevcEpoch is epoch with its video track 0 made H.265 1280x720.
func hevcEpoch(id uint32, wall time.Time) live.EpochInfo {
	return withTrack(epoch(id, 0, wall, vid(0), aud(1)), 0, "hvc1.1.6.L93.B0", media.CodecH265, 1280, 720)
}

// TestIndependentEncodedKeys: a session whose packager has EncodedKeys records "idr": true with each video track, and
// the time-shifted playlists of its H.265 carry EXT-X-INDEPENDENT-SEGMENTS; without it they do not (an H.265
// source); a forced segment removes it.
func TestIndependentEncodedKeys(t *testing.T) {
	for _, encoded := range []bool{false, true} {
		dir := t.TempDir()
		env, clk := testEnv(t)
		rec := open(t, dir, env)
		f := rec.begin(Session{Target: 2 * sec, EncodedKeys: encoded}, day)
		feed(clk, f, newSrc(hevcEpoch(0, t0)), 3, 2*sec)
		drain(t, rec)

		w := all(t, rec)
		assert.Equal(t, encoded, w.Tracks[mapRef{0, 0}].IDR)
		assert.False(t, w.Tracks[mapRef{0, 0}].H264)
		assert.False(t, w.Tracks[mapRef{0, 1}].IDR, "an audio track records no IDR")
		assert.Equal(t, encoded, parseMedia(t, buildRendition(w, "v0", false)).Independent)
		assert.Equal(t, encoded, parseMedia(t, buildRendition(w, "a0", false)).Independent)
		assert.Equal(t, encoded, parseMaster(t, buildMaster(w, "", "")).Independent)

		// What reaches the index: "idr" only when set.
		var bodies []string
		for _, r := range idxRecords(t, dir, 0) {
			if r.kind == kindTrack && r.k.Kind == "video" {
				b, err := encodeRecord(&r)
				require.NoError(t, err)
				bodies = append(bodies, string(b[recHead:]))
			}
		}
		require.Len(t, bodies, 1)
		assert.Equal(t, encoded, strings.Contains(bodies[0], `"idr":true`), bodies[0])
		if !encoded {
			assert.NotContains(t, bodies[0], "idr")
		}
	}

	// A forced segment removes the tag.
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(Session{Target: 2 * sec, EncodedKeys: true}, day)
	s := newSrc(hevcEpoch(0, t0))
	feed(clk, f, s, 2, 2*sec)
	g := s.next(2 * sec)
	g.Forced = true
	clk.Set(s.end())
	f.Segment(g, s.ep)
	drain(t, rec)
	assert.False(t, parseMedia(t, buildRendition(all(t, rec), "v0", false)).Independent)
	assert.False(t, parseMaster(t, buildMaster(all(t, rec), "", "")).Independent)
	assert.True(t, parseMedia(t, buildRendition(runOf(t, rec, 0, 1), "v0", false)).Independent)
}

// trackRecGolden is a video track record's body as v2.0.0 writes it, before "idr" existed.
const trackRecGolden = `{"t":"k","period":3,"track":1,"kind":"video","codec":"avc1.64001f","h264":true,"scale":90000,` +
	`"w":1280,"h":720,"init":{"off":0,"len":700,"crc":3735928559}}`

// TestTrackRecWithoutIDR: a track record of today's format reads as before (no IDR), and a record without IDR
// writes today's bytes.
func TestTrackRecWithoutIDR(t *testing.T) {
	r, err := decodeBody([]byte(trackRecGolden))
	require.NoError(t, err)
	want := trackRec{
		Period: 3, Track: 1, Kind: "video", Codec: "avc1.64001f", H264: true, Scale: 90000,
		Width: 1280, Height: 720, Init: span{Off: 0, Len: 700, CRC: 0xdeadbeef},
	}
	assert.Equal(t, record{kind: kindTrack, k: want}, r)
	b, err := encodeRecord(&r)
	require.NoError(t, err)
	assert.JSONEq(t, trackRecGolden, string(b[recHead:]))
	assert.Equal(t, trackRecGolden, string(b[recHead:]))

	// An H.265 track of v2.0.0 has neither flag: its playlists are not independent, as before.
	var k trackRec
	require.NoError(t, json.Unmarshal([]byte(`{"period":0,"track":0,"kind":"video","codec":"hvc1.1.6.L93.B0","scale":90000}`), &k))
	assert.False(t, k.H264 || k.IDR)
}
