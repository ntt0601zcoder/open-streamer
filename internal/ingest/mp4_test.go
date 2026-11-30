package ingest

import (
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
)

// closeErrFile is an MP4 source whose Close fails.
type closeErrFile struct{ *os.File }

func (f closeErrFile) Close() error {
	_ = f.File.Close()
	return errors.New("close failed")
}

func TestMP4PassStats(t *testing.T) {
	f, err := os.Open(fixturePath("h264_aac.mp4"))
	require.NoError(t, err)
	fi, err := f.Stat()
	require.NoError(t, err)
	var cache media.ConfigCache
	p, err := openMP4(closeErrFile{f}, fi.Size(), time.Now, &cache)
	require.NoError(t, err)
	assert.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, p.Kinds())
	want := []string{
		"clamped_overlaps", "decode_errors", "dropped_empty", "dropped_no_config", "dropped_pts_before_dts",
		"edits_ignored", "fragment_order_overflow",
	}
	assert.Equal(t, want, slices.Sorted(maps.Keys(p.Stats())))
	n := 0
	for {
		_, err := p.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, errIdle) {
			continue
		}
		require.NoError(t, err)
		n++
	}
	assert.Positive(t, n)
	assert.Equal(t, want, slices.Sorted(maps.Keys(p.Stats())))
	assert.EqualError(t, p.Close(), "ingest: mp4: close: close failed")
	assert.EqualError(t, p.Close(), "ingest: mp4: close: close failed", "closed once")
}
