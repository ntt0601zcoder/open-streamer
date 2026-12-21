//go:build libav

package native

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
)

func TestVideoDecoderName(t *testing.T) {
	for c, want := range map[media.Codec]string{media.CodecH264: "h264", media.CodecH265: "hevc"} {
		got, err := videoDecoderName(c)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	_, err := videoDecoderName(media.CodecAV1)
	assert.EqualError(t, err, "codec av1: no decoder")
	_, err = videoDecoderName(media.CodecAAC)
	assert.EqualError(t, err, "codec aac is not video")
	_, err = videoDecoderName(99)
	assert.EqualError(t, err, "unknown codec 99")
}
