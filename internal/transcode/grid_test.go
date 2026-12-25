package transcode

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// fixtureVideo returns the video frames of h264_aac.ts (1 s GOPs, B-frames,
// 25 fps) in decode order.
func fixtureVideo(t *testing.T) []media.Frame {
	t.Helper()
	var out []media.Frame
	for _, f := range frames(fixtureSteps(t, "h264_aac.ts")) {
		if f.Kind() == media.KindVideo {
			out = append(out, f)
		}
	}
	require.Greater(t, len(out), 100)
	return out
}

// sourceKeys returns the indices of fs's source keyframes.
func sourceKeys(fs []media.Frame) []int {
	var out []int
	for i, f := range fs {
		if f.Key {
			out = append(out, i)
		}
	}
	return out
}

// assertCadence checks that, from index from on, the keys of fs are those
// of a grid of interval armed at fs[from]: fs[from] is a key, and each
// later key is the first frame in decode order whose PTS is at least the
// last key's PTS + interval. keys[i] reports whether fs[i] is a key.
func assertCadence(t *testing.T, fs []media.Frame, keys []bool, from int, interval int64) {
	t.Helper()
	require.True(t, keys[from], "frame %d (PTS %d) arms the grid", from, fs[from].PTS)
	last := fs[from].PTS
	for i := from + 1; i < len(fs); i++ {
		due := fs[i].PTS >= last+interval
		assert.Equal(t, due, keys[i], "frame %d: PTS %d, last key %d", i, fs[i].PTS, last)
		if keys[i] {
			last = fs[i].PTS
		}
	}
}

// Without an interval, a frame is a key exactly when the source's is.
func TestGridSourceKeysWithoutInterval(t *testing.T) {
	fs := fixtureVideo(t)
	var g grid
	for i, f := range fs {
		assert.Equal(t, f.Key, g.key(f), "frame %d", i)
	}
	g.reset()
	for i, f := range fs {
		assert.Equal(t, f.Key, g.key(f), "after reset: frame %d", i)
	}
}

func TestGridKeysEveryInterval(t *testing.T) {
	fs := fixtureVideo(t)
	src := sourceKeys(fs)
	require.NotEmpty(t, src)
	t.Run("2 s on 1 s GOPs", func(t *testing.T) {
		g := grid{interval: 2 * media.ClockRate}
		var keyPTS []int64
		keys := make([]bool, len(fs))
		for i, f := range fs {
			keys[i] = g.key(f)
			if keys[i] {
				keyPTS = append(keyPTS, f.PTS)
			}
		}
		for i := range src[0] {
			assert.False(t, keys[i], "frame %d before the first source keyframe", i)
		}
		assertCadence(t, fs, keys, src[0], 2*media.ClockRate)
		require.GreaterOrEqual(t, len(keyPTS), 3, "a 6 s clip has keys at 0, 2 and 4 s")
		for i := 1; i < len(keyPTS); i++ {
			assert.Equal(t, int64(2*media.ClockRate), keyPTS[i]-keyPTS[i-1], "key %d", i)
		}
	})
	// An interval that is no multiple of the GOP puts keys on frames that
	// are no source keyframe, B-frames among their neighbours: a later frame
	// of smaller PTS never becomes a key, and the key PTS rise.
	t.Run("0.6 s, between source keys", func(t *testing.T) {
		const interval = 54000
		g := grid{interval: interval}
		keys := make([]bool, len(fs))
		var prev int64
		n, offGrid := 0, 0
		for i, f := range fs {
			keys[i] = g.key(f)
			if !keys[i] {
				continue
			}
			if n > 0 {
				assert.Greater(t, f.PTS, prev, "frame %d", i)
			}
			prev = f.PTS
			n++
			if !f.Key {
				offGrid++
			}
		}
		assertCadence(t, fs, keys, src[0], interval)
		assert.Greater(t, offGrid, 0, "some keys fall between the source's")
	})
}

// After reset the grid is disarmed: no frame is a key until the next
// source keyframe, even once the interval has passed; that keyframe is a
// key and the cadence restarts from it.
func TestGridResetsOnEpoch(t *testing.T) {
	fs := fixtureVideo(t)
	src := sourceKeys(fs)
	require.GreaterOrEqual(t, len(src), 3)
	at := src[2] // the source keyframe at 2 s
	const interval = 54000
	for name, resetAt := range map[string]int{"on a source keyframe": at, "10 frames before one": at - 10} {
		t.Run(name, func(t *testing.T) {
			g := grid{interval: interval}
			keys := make([]bool, len(fs))
			for i, f := range fs {
				if i == resetAt {
					g.reset()
				}
				keys[i] = g.key(f)
			}
			assertCadence(t, fs[:resetAt], keys[:resetAt], src[0], interval)
			var lastKey int64
			for i := range resetAt {
				if keys[i] {
					lastKey = fs[i].PTS
				}
			}
			passed := false
			for i := resetAt; i < at; i++ {
				assert.False(t, keys[i], "frame %d: disarmed until the source keyframe", i)
				passed = passed || fs[i].PTS >= lastKey+interval
			}
			if resetAt < at {
				assert.True(t, passed, "the interval had passed before the source keyframe")
			}
			assertCadence(t, fs, keys, at, interval)
			// Without the reset, the cadence from 0 s (0, 0.6, 1.2, 1.8,
			// 2.4 s) would not key the 2 s frame.
			var plain grid
			plain.interval = interval
			var keyed bool
			for i := 0; i <= at; i++ {
				keyed = plain.key(fs[i])
			}
			assert.False(t, keyed, "the reset is what keys the 2 s frame")
		})
	}
}
