package av1

import (
	"bytes"
	"fmt"

	"github.com/Eyevinn/mp4ff/av1"
)

// ConfigRecord returns the AV1CodecConfigurationRecord of a sequence
// header OBU, with configOBUs = that OBU.
func ConfigRecord(seqHdr []byte) ([]byte, error) {
	h, err := parseSequenceHeader(seqHdr)
	if err != nil {
		return nil, fmt.Errorf("av1: config record: %w", err)
	}
	rec := av1.CodecConfRec{
		Version:              1,
		SeqProfile:           h.Profile,
		SeqLevelIdx0:         h.Level,
		SeqTier0:             h.Tier,
		HighBitdepth:         byte(b01(h.BitDepth > 8)),
		TwelveBit:            byte(b01(h.BitDepth == 12)),
		MonoChrome:           byte(b01(h.Mono)),
		ChromaSubsamplingX:   byte(b01(h.SubX)),
		ChromaSubsamplingY:   byte(b01(h.SubY)),
		ChromaSamplePosition: h.ChromaPosition,
		ConfigOBUs:           bytes.Clone(seqHdr),
	}
	var buf bytes.Buffer
	if err := rec.Encode(&buf); err != nil {
		return nil, fmt.Errorf("av1: config record: %w", err)
	}
	return buf.Bytes(), nil
}
