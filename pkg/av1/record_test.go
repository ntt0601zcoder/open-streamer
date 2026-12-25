package av1_test

import (
	"testing"

	mp4av1 "github.com/Eyevinn/mp4ff/av1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/av1"
)

func TestConfigRecord(t *testing.T) {
	tests := map[string][]byte{
		"fixture": fixtureSH(t),
		"10-bit high tier": shSpec{
			ops: []op{{level: 12, tier: 1}}, highBitDepth: true, chromaPos: 1,
		}.build(),
		"12-bit mono": shSpec{profile: 2, highBitDepth: true, twelve: true, mono: true}.build(),
	}
	for name, sh := range tests {
		t.Run(name, func(t *testing.T) {
			h, err := av1.ParseSequenceHeader(sh)
			require.NoError(t, err)
			rec, err := av1.ConfigRecord(sh)
			require.NoError(t, err)
			got, err := mp4av1.DecodeAV1CodecConfRec(rec)
			require.NoError(t, err)
			assert.Equal(t, byte(1), got.Version)
			assert.Equal(t, h.Profile, got.SeqProfile)
			assert.Equal(t, h.Level, got.SeqLevelIdx0)
			assert.Equal(t, h.Tier, got.SeqTier0)
			assert.Equal(t, b2u(h.BitDepth > 8), got.HighBitdepth)
			assert.Equal(t, b2u(h.BitDepth == 12), got.TwelveBit)
			assert.Equal(t, b2u(h.Mono), got.MonoChrome)
			assert.Equal(t, b2u(h.SubX), got.ChromaSubsamplingX)
			assert.Equal(t, b2u(h.SubY), got.ChromaSubsamplingY)
			assert.Equal(t, h.ChromaPosition, got.ChromaSamplePosition)
			assert.Equal(t, byte(0), got.InitialPresentationDelayPresent)
			assert.Equal(t, sh, got.ConfigOBUs)
		})
	}

	_, err := av1.ConfigRecord([]byte{0x12, 0x00})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "av1: config record:")
}

func b2u(b bool) byte {
	if b {
		return 1
	}
	return 0
}
