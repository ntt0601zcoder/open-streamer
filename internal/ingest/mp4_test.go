package ingest

import (
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4/fmp4test"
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

// TestMP4InputSkipsAV1: AV1 is not an input codec. An MP4 file input of an AV1 and an AAC track (a fragmented file
// written with our own writer) ingests the audio only, the AV1 track skipped with its reason; the file reader reads
// both only with FileOptions.AV1, which the input leaves off.
func TestMP4InputSkipsAV1(t *testing.T) {
	video := fmp4test.AV1Frames(t, fixturePath("av1_320.obu"), 0, 900000)
	aac, err := media.NewAACConfig([]byte{0x11, 0x90})
	require.NoError(t, err)
	audio := make([]media.Frame, 94)
	for i := range audio {
		ts := 900000 + int64(i)*1920
		audio[i] = media.Frame{Track: 1, Config: aac, PTS: ts, DTS: ts, Key: true, Data: [][]byte{{0x21, 0x00, byte(i)}}}
	}
	path := filepath.Join(t.TempDir(), "av1_aac.mp4")
	require.NoError(t, os.WriteFile(path, fmp4test.FragmentedFile(t, video, audio), 0o600))

	f, err := os.Open(path)
	require.NoError(t, err)
	fi, err := f.Stat()
	require.NoError(t, err)
	var cache media.ConfigCache
	p, err := openMP4(f, fi.Size(), time.Now, &cache)
	require.NoError(t, err)
	defer func() { require.NoError(t, p.Close()) }()
	assert.Equal(t, []media.Kind{media.KindAudio}, p.Kinds())
	assert.Equal(t, []string{"track 1: av1 is not an input codec"}, p.file.Skipped())
	n := 0
	for {
		fr, err := p.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, errIdle) {
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, media.CodecAAC, fr.Config.Codec)
		n++
	}
	assert.Equal(t, len(audio), n)

	// The reader itself reads both tracks with FileOptions.AV1.
	g, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = g.Close() }() // read only
	file, err := fmp4.OpenFile(g, fi.Size(), fmp4.FileOptions{AV1: true})
	require.NoError(t, err)
	assert.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, file.Kinds())
	assert.Empty(t, file.Skipped())
	counts := map[media.Codec]int{}
	for {
		fr, err := file.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		counts[fr.Config.Codec]++
	}
	assert.Equal(t, map[media.Codec]int{media.CodecAV1: len(video), media.CodecAAC: len(audio)}, counts)
}
