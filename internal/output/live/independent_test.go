package live

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// segSink keeps every segment a packager hands it.
type segSink struct{ segs []SegmentInfo }

func (s *segSink) Segment(seg SegmentInfo, _ EpochInfo) { s.segs = append(s.segs, seg) }

// recoveryPoint is a keyframe that is no IDR, as an open GOP's: an SEI with
// a recovery point of 0 frames, then a non-IDR I slice.
func recoveryPoint() [][]byte {
	return [][]byte{{0x06, 0x06, 0x01, 0xc4, 0x80}, {0x41, 0x88, 0x80, 0x01}}
}

// TestIndependentOpenGOP: an H.264 source whose keyframes are recovery
// points and not IDRs (an open GOP: the pictures presented just before the
// keyframe need the GOP before it) gets no EXT-X-INDEPENDENT-SEGMENTS in any
// playlist once a segment that starts on one is listed; a source of IDRs
// keeps it.
func TestIndependentOpenGOP(t *testing.T) {
	for name, closed := range map[string]bool{"h264_opengop.ts": false, "h264_aac.ts": true} {
		sink := &segSink{}
		p, _ := packClip(t, name, Options{Window: 100, Now: farFuture, Sink: sink})
		srv := serve(p)
		require.GreaterOrEqual(t, p.Snapshot().Listed, 2, name)
		for _, path := range []string{"hls/index.m3u8", "cmaf/v0.m3u8", "cmaf/a1.m3u8"} {
			assert.Equal(t, closed, media3(t, srv, "/live/s/"+path).Independent, "%s: %s", name, path)
		}
		assert.Equal(t, closed, master(t, srv).Independent, name)

		// The first segment starts on the IDR the source starts with. The
		// sink, which is the DVR, is told of each segment and part.
		for i, seg := range sink.segs {
			open := !closed && i > 0
			assert.Equal(t, open, seg.OpenGOP, "%s: segment %d", name, i)
			for _, part := range seg.Parts {
				assert.Equal(t, open && part.Track == 0, part.OpenGOP, "%s: segment %d, track %d", name, i, part.Track)
			}
		}
	}
}

// TestIndependentFollowsWindow: the tag is about the listed segments alone.
// It goes with the first one that starts on a keyframe that is no IDR, and
// is back once that one has left the window.
func TestIndependentFollowsWindow(t *testing.T) {
	const gop = 50
	ds := synthRate(h264Config(t), 1, 0, 4*gop, 3600, gop)
	ds[gop].Frame.Data = recoveryPoint()
	for n, want := range []bool{true, false, false, true} {
		p := packFeed(t, Options{Window: 2}, ds[:(n+1)*gop], media.Anchor{Epoch: 1, Wall: t0})
		require.Equal(t, min(n+1, 2), p.Snapshot().Listed)
		srv := serve(p)
		assert.Equal(t, want, media3(t, srv, "/live/s/cmaf/v0.m3u8").Independent, "%d segments", n+1)
		assert.Equal(t, want, media3(t, srv, "/live/s/hls/index.m3u8").Independent, "%d segments", n+1)
		assert.Equal(t, want, master(t, srv).Independent, "%d segments", n+1)
	}
}

// TestIndependentLadderOpenGOP: in a ladder with a copy rendition of an
// open-GOP source, no playlist has the tag, as with a copy rendition of
// H.265; a ladder of encoded renditions alone (EncodedKeys) is not judged
// by its NAL units.
func TestIndependentLadderOpenGOP(t *testing.T) {
	ladder := func(opt Options) *Packager {
		ds := keepTracks(synthLadder(t, 1, 0, 250), 0, 1, 3)
		keys := 0
		for i := range ds {
			if f := &ds[i].Frame; f.Track == 0 && f.Key {
				if keys++; keys == 2 {
					f.Data = recoveryPoint()
				}
			}
		}
		opt.ABR = true
		return packFeed(t, opt, ds, media.Anchor{Epoch: 1, Wall: t0})
	}
	for _, encoded := range []bool{false, true} {
		srv := serve(ladder(Options{EncodedKeys: encoded}))
		assert.Equal(t, encoded, tsMaster(t, srv).Independent)
		assert.Equal(t, encoded, master(t, srv).Independent)
		for _, path := range []string{"hls/v0.m3u8", "hls/v1.m3u8", "cmaf/v0.m3u8", "cmaf/v1.m3u8", "cmaf/a3.m3u8"} {
			assert.Equal(t, encoded, media3(t, srv, "/live/s/"+path).Independent, path)
		}
	}
}
