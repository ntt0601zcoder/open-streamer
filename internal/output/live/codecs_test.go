package live

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4/fmp4test"
)

// av1Fixture is the AV1 fixture: 2 s of 320x240 at 25 fps, a key frame
// every 25 frames.
const av1Fixture = "../../../testdata/fixtures/av1_320.obu"

// av1Frames returns n frames of the AV1 fixture, looped, on track from PTS
// start: DTS = PTS, 25 fps, a key frame every 25 frames.
func av1Frames(t *testing.T, track int, epoch uint32, start int64, n int) []media.Frame {
	t.Helper()
	var out []media.Frame
	for len(out) < n {
		loop := fmp4test.AV1Frames(t, av1Fixture, track, start+int64(len(out))*fmp4test.AV1FrameTicks)
		out = append(out, loop...)
	}
	out = out[:n]
	for i := range out {
		out[i].Epoch = epoch
	}
	return out
}

// toAV1 replaces the frames of track in a synthLadder feed with the AV1
// fixture's, frame for frame: same PTS and DTS, the fixture's config, data
// and keys (every 25 frames, so at every one of the ladder's 2 s keys).
func toAV1(t *testing.T, ds []hub.Delivery, track int) {
	t.Helper()
	frames := av1Frames(t, track, 1, 0, 250)
	for i := range ds {
		f := &ds[i].Frame
		if f.Track != track {
			continue
		}
		k := int(f.PTS / fmp4test.AV1FrameTicks)
		require.Less(t, k, len(frames))
		src := frames[k]
		require.Equal(t, src.PTS, f.PTS)
		f.Config, f.Data, f.Key = src.Config, src.Data, src.Key
	}
}

// toHEVC turns the frames of track in a synthLadder feed into H.265 frames
// of h265_aac51.ts's config, an IDR at each of its keys.
func toHEVC(t *testing.T, ds []hub.Delivery, track int) {
	t.Helper()
	hevc := h265Config(t)
	for i := range ds {
		if f := &ds[i].Frame; f.Track == track {
			f.Config = hevc
			if f.Key {
				f.Data = [][]byte{{0x26, 0x01, 0xaf}} // IDR_W_RADL
			} else {
				f.Data = [][]byte{{0x02, 0x01, 0xd0}} // TRAIL_R
			}
		}
	}
}

// codecLadder packages synthLadder's tracks 0, 1 and the audio track 3, in
// ABR mode, with track 0 made by first and track 1 by second (nil keeps
// H.264).
func codecLadder(t *testing.T, opt Options, first, second func(*testing.T, []hub.Delivery, int)) *Packager {
	t.Helper()
	ds := synthLadder(t, 1, 0, 250)
	if first != nil {
		first(t, ds, 0)
	}
	if second != nil {
		second(t, ds, 1)
	}
	opt.ABR = true
	return packFeed(t, opt, keepTracks(ds, 0, 1, 3), media.Anchor{Epoch: 1, Wall: t0})
}

var (
	hevcCodecs = regexp.MustCompile(`^hvc1\.[0-9]\.[0-9A-F]+\.[LH][0-9]+(\.[0-9A-F]{1,2})*$`)
	av1Codecs  = regexp.MustCompile(`^av01\.0\.[0-9]{2}[MH]\.08$`)
)

// TestCMAFCodecStrings (Review Focus 15): the CMAF master's CODECS of each
// variant and the MPD's @codecs are media.CodecString of the track's
// config (plus the audio's in the master), hvc1 for H.265 and the short
// av01 form for AV1.
func TestCMAFCodecStrings(t *testing.T) {
	p := codecLadder(t, Options{}, toHEVC, toAV1)
	snap := p.Snapshot()
	require.Len(t, snap.Segments, 5)
	srv := serve(p)

	want := map[int]string{}
	for _, track := range []int{0, 1, 3} {
		et, ok := snap.Track(track)
		require.True(t, ok, "track %d", track)
		c, err := media.CodecString(et.Config)
		require.NoError(t, err, "track %d", track)
		assert.Equal(t, c, et.Codec, "track %d", track)
		want[track] = c
	}
	assert.Regexp(t, hevcCodecs, want[0])
	assert.Regexp(t, av1Codecs, want[1])
	assert.Equal(t, "mp4a.40.2", want[3])

	m := master(t, srv)
	require.Len(t, m.Variants, 2)
	for i, v := range m.Variants {
		assert.Equal(t, fmt.Sprintf("v%d.m3u8", i), v.URI)
		assert.Equal(t, want[i]+","+want[3], v.Codecs, "variant %d", i)
		pl := media3(t, srv, "/live/s/cmaf/"+v.URI)
		require.Len(t, pl.Segments, 5, "variant %d", i)
		for k, seg := range pl.Segments {
			assert.False(t, seg.Gap, "variant %d entry %d", i, k)
		}
	}
	assert.Equal(t, 320, m.Variants[1].Width)
	assert.Equal(t, 240, m.Variants[1].Height)

	video, audio := videoSets(t, mpdOf(t, srv))
	require.Len(t, audio, 1)
	assert.Equal(t, want[3], audio[0].Representations[0].Codecs)
	require.Len(t, video, 2, "one AdaptationSet per codec (R-B6)")
	for i, as := range video {
		require.Len(t, as.Representations, 1)
		assert.Equal(t, want[i], as.Representations[0].Codecs, "set %d", i)
	}

	// The AV1 init and parts are served.
	code, body := get(t, srv, "/live/s/cmaf/init-1-1.mp4")
	require.Equal(t, http.StatusOK, code)
	assert.Contains(t, string(body), "av01")
	assert.Contains(t, string(body), "av1C")
	code, _ = get(t, srv, "/live/s/cmaf/1-0.m4s")
	assert.Equal(t, http.StatusOK, code)
}

// TestABRTSLeavesOutAV1: the TS form of an ABR presentation leaves out a
// rung TS cannot carry. hls/index.m3u8 lists the H.264 variant only, and
// hls/ of the AV1 track answers 404; cmaf/ lists both; the MPD has a set
// per codec. Leaving it out is no mux error.
func TestABRTSLeavesOutAV1(t *testing.T) {
	p := codecLadder(t, Options{}, nil, toAV1) // packFeed checks Errors is zero
	snap := p.Snapshot()
	require.Len(t, snap.Segments, 5)
	srv := serve(p)

	ts := tsMaster(t, srv)
	require.Len(t, ts.Variants, 1)
	assert.Equal(t, "v0.m3u8", ts.Variants[0].URI)
	assert.True(t, strings.HasPrefix(ts.Variants[0].Codecs, "avc1."), ts.Variants[0].Codecs)
	assert.NotContains(t, ts.Variants[0].Codecs, "av01")
	media3(t, srv, "/live/s/hls/v0.m3u8")
	code, _ := get(t, srv, "/live/s/hls/v1.m3u8")
	assert.Equal(t, http.StatusNotFound, code)
	for _, seg := range snap.Segments {
		require.Len(t, seg.VariantTS, 1)
		assert.Equal(t, 0, seg.VariantTS[0].Track)
		code, _ := get(t, srv, fmt.Sprintf("/live/s/hls/1-%d.ts", seg.Seq))
		assert.Equal(t, http.StatusNotFound, code)
		code, _ = get(t, srv, fmt.Sprintf("/live/s/hls/0-%d.ts", seg.Seq))
		assert.Equal(t, http.StatusOK, code)
	}

	m := master(t, srv)
	require.Len(t, m.Variants, 2)
	assert.Equal(t, "v1.m3u8", m.Variants[1].URI)
	assert.Contains(t, m.Variants[1].Codecs, "av01.")

	video, _ := videoSets(t, mpdOf(t, srv))
	require.Len(t, video, 2)
	assert.True(t, strings.HasPrefix(video[0].Representations[0].Codecs, "avc1."))
	assert.True(t, strings.HasPrefix(video[1].Representations[0].Codecs, "av01."))

	// Only AV1 rungs: no TS variant, so hls/ answers 404.
	only := codecLadder(t, Options{}, toAV1, toAV1)
	srv = serve(only)
	for _, path := range []string{"index.m3u8", "v0.m3u8", "v1.m3u8"} {
		code, _ := get(t, srv, "/live/s/hls/"+path)
		assert.Equal(t, http.StatusNotFound, code, path)
	}
	for _, seg := range only.Snapshot().Segments {
		assert.Empty(t, seg.VariantTS)
	}
	assert.Len(t, master(t, srv).Variants, 2)
}

// TestPackagerNoTS: with Options.NoTS nothing is muxed as TS and every hls/
// file answers 404, while cmaf/ and the MPD are served; with and without
// ABR.
func TestPackagerNoTS(t *testing.T) {
	for name, p := range map[string]*Packager{
		"single": avFeed(t, Options{NoTS: true}),
		"abr":    ladderFeed(t, Options{NoTS: true}, 0, 1, 3),
	} {
		snap := p.Snapshot()
		require.NotEmpty(t, snap.Segments, name)
		srv := serve(p)
		for _, seg := range snap.Segments {
			assert.Nil(t, seg.TS, name)
			assert.Nil(t, seg.VariantTS, name)
		}
		for _, path := range []string{"index.m3u8", "v0.m3u8", "0.ts", "0-0.ts"} {
			code, _ := get(t, srv, "/live/s/hls/"+path)
			assert.Equal(t, http.StatusNotFound, code, "%s: %s", name, path)
		}
		for _, path := range []string{"master.m3u8", "v0.m3u8", "index.mpd", "init-0-1.mp4", "0-0.m4s"} {
			code, _ := get(t, srv, "/live/s/cmaf/"+path)
			assert.Equal(t, http.StatusOK, code, "%s: %s", name, path)
		}
	}

	// Without NoTS the same feeds have their TS.
	code, _ := get(t, serve(avFeed(t, Options{})), "/live/s/hls/index.m3u8")
	assert.Equal(t, http.StatusOK, code)
}

// hevcOnly returns n 25 fps H.265 frames on track 0 of epoch 1, a key every
// keyEvery frames (0: the first only), and 48 kHz AAC on track 1.
func hevcOnly(t *testing.T, n, keyEvery int) []hub.Delivery {
	t.Helper()
	ds := synthAV(t, 1, 0)
	var out []hub.Delivery
	for _, d := range ds {
		if d.Frame.Track == 1 {
			out = append(out, d)
		}
	}
	video := synth(h265Config(t), 1, 0, n)
	for i := range video {
		f := &video[i].Frame
		f.Key = i == 0 || (keyEvery > 0 && i%keyEvery == 0)
		if f.Key {
			f.Data = [][]byte{{0x26, 0x01, 0xaf}}
		} else {
			f.Data = [][]byte{{0x02, 0x01, 0xd0}}
		}
	}
	return mergeDTS(video, out)
}

// av1Only returns n frames of the AV1 fixture on track 0 of epoch 1 and
// 48 kHz AAC on track 1 over the first 4 s.
func av1Only(t *testing.T, n int) []hub.Delivery {
	t.Helper()
	frames := av1Frames(t, 0, 1, 0, n)
	video := make([]hub.Delivery, 0, len(frames))
	for _, f := range frames {
		video = append(video, hub.Delivery{Frame: f})
	}
	var audio []hub.Delivery
	for _, d := range synthAV(t, 1, 0) {
		if d.Frame.Track == 1 {
			audio = append(audio, d)
		}
	}
	return mergeDTS(video, audio)
}

// mergeDTS merges two runs of deliveries, each in DTS order, in DTS order;
// a's first at equal DTS.
func mergeDTS(a, b []hub.Delivery) []hub.Delivery {
	out := make([]hub.Delivery, 0, len(a)+len(b))
	for len(a) > 0 || len(b) > 0 {
		if len(b) == 0 || (len(a) > 0 && a[0].Frame.DTS <= b[0].Frame.DTS) {
			out, a = append(out, a[0]), a[1:]
			continue
		}
		out, b = append(out, b[0]), b[1:]
	}
	return out
}

// TestIndependentEncodedKeys: a source's H.265 keys may be CRA pictures, so
// its playlists are not independent (today's rule); with
// Options.EncodedKeys every key starts a closed GOP, and the media
// playlists and the masters of H.265 and AV1 carry
// EXT-X-INDEPENDENT-SEGMENTS. A Forced segment still removes it.
func TestIndependentEncodedKeys(t *testing.T) {
	anchor := media.Anchor{Epoch: 1, Wall: t0}
	for name, ds := range map[string][]hub.Delivery{
		"h265": hevcOnly(t, 100, 50),
		"av1":  av1Only(t, 100),
	} {
		for _, encoded := range []bool{false, true} {
			p := packFeed(t, Options{EncodedKeys: encoded}, ds, anchor)
			assert.Equal(t, encoded, p.EncodedKeys(), name)
			srv := serve(p)
			snap := p.Snapshot()
			require.NotZero(t, snap.Listed, name)
			for _, seg := range snap.Segments {
				require.False(t, seg.Forced, name)
			}
			msg := fmt.Sprintf("%s, encoded keys %v", name, encoded)
			assert.Equal(t, encoded, media3(t, srv, "/live/s/cmaf/v0.m3u8").Independent, msg)
			assert.Equal(t, encoded, master(t, srv).Independent, msg)
			if name == "h265" {
				assert.Equal(t, encoded, media3(t, srv, "/live/s/hls/index.m3u8").Independent, msg)
			}
			// The audio playlist follows the epoch's video, as with H.264.
			assert.Equal(t, encoded, media3(t, srv, "/live/s/cmaf/a1.m3u8").Independent, msg)
		}
	}

	// ABR: the TS master and variants too.
	p := codecLadder(t, Options{EncodedKeys: true}, toHEVC, toHEVC)
	srv := serve(p)
	assert.True(t, tsMaster(t, srv).Independent)
	assert.True(t, media3(t, srv, "/live/s/hls/v0.m3u8").Independent)
	assert.True(t, master(t, srv).Independent)
	p = codecLadder(t, Options{}, toHEVC, toHEVC)
	assert.False(t, tsMaster(t, serve(p)).Independent)

	// A segment cut without a key (Forced, at 5 × target) removes it.
	p = packFeed(t, Options{EncodedKeys: true}, hevcOnly(t, 300, 0), anchor)
	forced := false
	for _, seg := range p.Snapshot().Segments {
		forced = forced || seg.Forced
	}
	require.True(t, forced)
	srv = serve(p)
	assert.False(t, media3(t, srv, "/live/s/cmaf/v0.m3u8").Independent)
	assert.False(t, media3(t, srv, "/live/s/hls/index.m3u8").Independent)
	assert.False(t, master(t, srv).Independent)
}
