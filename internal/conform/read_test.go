package conform

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// lateAudio returns one 1 s video segment and one audio segment of the
// fixture whose first PTS are exactly late ticks apart, video first, both
// from time 0 on.
func lateAudio(t *testing.T, late int64) (video, audio []media.Frame) {
	t.Helper()
	segs := videoSegs(t)
	video = segs[0]
	audio = audioSegs(t, segs)[0]
	video = shifted(video, -video[0].DTS)
	return video, shifted(audio, video[0].PTS+late-audio[0].PTS)
}

// ReadOptions.MaxStartOffset is how far apart ReadHLS and ReadDASH let the
// tracks of an epoch start; 0 is 40 ms.
func TestReadMaxStartOffset(t *testing.T) {
	for _, tc := range []struct{ limit, late, want int64 }{
		{36000, 36000, 0},
		{36000, 36001, 1},
		{0, 3600, 0},
		{0, 3601, 1},
	} {
		video, audio := lateAudio(t, tc.late)
		opt := once()
		opt.MaxStartOffset = tc.limit

		m := map[string][]byte{}
		addHLS(t, m, "v", [][]media.Frame{video}, false, nil)
		addHLS(t, m, "a", [][]media.Frame{audio}, false, nil)
		m["/master.m3u8"] = hls.MultivariantPlaylist{
			Version:    7,
			Renditions: []hls.Rendition{{Type: "AUDIO", GroupID: "aud", Name: "a", URI: "a.m3u8", Default: true}},
			Variants:   []hls.Variant{{URI: "v.m3u8", Audio: "aud", Bandwidth: 1e9}},
		}.Encode()
		c, err := ReadHLS(context.Background(), files(t, m)+"/master.m3u8", opt)
		require.NoError(t, err)
		assert.EqualValues(t, tc.want, countRule(c.Violations, RuleStartOffset), "hls %+v: %v", tc, c.Violations)

		m = map[string][]byte{}
		rv := dashRepFiles(t, m, "v", [][]media.Frame{video}, nil, 1)
		ra := dashRepFiles(t, m, "a", [][]media.Frame{audio}, nil, 1)
		d := listedDuration(rv, ra)
		m["/index.mpd"] = dash.MPD{Type: "static", MediaPresentationDuration: d, Periods: []dash.Period{{
			Duration: d, AdaptationSets: []dash.AdaptationSet{
				{Representations: []dash.Representation{rv}}, {Representations: []dash.Representation{ra}},
			},
		}}}.Encode()
		c, err = ReadDASH(context.Background(), files(t, m)+"/index.mpd", opt)
		require.NoError(t, err)
		assert.EqualValues(t, tc.want, countRule(c.Violations, RuleStartOffset), "dash %+v: %v", tc, c.Violations)
	}
}

// A capture that joins mid-epoch judges the later epochs by the same limit:
// a fail-back's epoch is one of those.
func TestReadMaxStartOffsetLaterEpoch(t *testing.T) {
	for late, want := range map[int64]int{36000: 0, 36001: 1} {
		video, audio := lateAudio(t, late)
		next := func(f []media.Frame) [][]media.Frame { return [][]media.Frame{f, shifted(f, 10*media.ClockRate)} }
		m := map[string][]byte{}
		addHLS(t, m, "v", next(video), false, nil)
		addHLS(t, m, "a", next(audio), false, nil)
		for _, name := range []string{"/v.m3u8", "/a.m3u8"} {
			p, err := hls.ParseMedia(m[name])
			require.NoError(t, err)
			p.MediaSequence, p.Segments[1].Discontinuity = 5, true
			m[name] = p.Encode()
		}
		m["/master.m3u8"] = hls.MultivariantPlaylist{
			Version:    7,
			Renditions: []hls.Rendition{{Type: "AUDIO", GroupID: "aud", Name: "a", URI: "a.m3u8", Default: true}},
			Variants:   []hls.Variant{{URI: "v.m3u8", Audio: "aud", Bandwidth: 1e9}},
		}.Encode()
		opt := once()
		opt.MaxStartOffset = 36000
		c, err := ReadHLS(context.Background(), files(t, m)+"/master.m3u8", opt)
		require.NoError(t, err)
		assert.Equal(t, want, countRule(c.Violations, RuleStartOffset), "late %d: %v", late, c.Violations)
	}
}
