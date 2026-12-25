package av1_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/av1"
)

// fixtureUnits returns the fixture's temporal units, each its OBUs from its
// temporal delimiter on.
func fixtureUnits(t *testing.T) [][]av1.OBU {
	t.Helper()
	obus, err := av1.Split(readFixture(t))
	require.NoError(t, err)
	var tus [][]av1.OBU
	for _, o := range obus {
		if o.Type == av1.OBUTemporalDelimiter {
			tus = append(tus, nil)
		}
		require.NotEmpty(t, tus, "the fixture starts with a temporal delimiter")
		tus[len(tus)-1] = append(tus[len(tus)-1], o)
	}
	require.Len(t, tus, fixtureTUs)
	return tus
}

// TestKeyFrameFixture: the fixture's 1 s GOPs (-g 25) give a shown key frame
// at temporal units 0 and 25 and nowhere else, read from the frame headers
// alone: only unit 0 carries a sequence header.
func TestKeyFrameFixture(t *testing.T) {
	sh := fixtureSH(t)
	var keys []int
	for i, tu := range fixtureUnits(t) {
		if av1.KeyFrame(sh, tu) {
			keys = append(keys, i)
		}
		// The temporal delimiter and the sequence header make no difference.
		var frames []av1.OBU
		for _, o := range tu {
			if o.Type != av1.OBUTemporalDelimiter && o.Type != av1.OBUSequenceHeader {
				frames = append(frames, o)
			}
		}
		assert.Equal(t, av1.KeyFrame(sh, tu), av1.KeyFrame(sh, frames), "unit %d", i)
	}
	assert.Equal(t, []int{0, 25}, keys)
}

// obu returns an OBU of type typ with a size field around payload.
func obu(typ uint8, payload ...byte) av1.OBU {
	return av1.OBU{Type: typ, Data: append([]byte{typ<<3 | 0x02, byte(len(payload))}, payload...)}
}

func TestKeyFrameHeaderBits(t *testing.T) {
	sh := fixtureSH(t)
	// The first bits of uncompressed_header: show_existing_frame,
	// frame_type (2 bits), show_frame.
	const (
		shownKey   = 0b0001_0000
		hiddenKey  = 0b0000_0000
		shownInter = 0b0011_0000
		existing   = 0b1000_0000
		intraOnly  = 0b0101_0000
	)
	for name, c := range map[string]struct {
		obus []av1.OBU
		want bool
	}{
		"shown key frame":              {[]av1.OBU{obu(av1.OBUFrame, shownKey, 0xff)}, true},
		"shown key frame header":       {[]av1.OBU{obu(av1.OBUFrameHeader, shownKey), obu(av1.OBUTileGroup, 1)}, true},
		"hidden key frame":             {[]av1.OBU{obu(av1.OBUFrame, hiddenKey, 0xff)}, false},
		"inter frame":                  {[]av1.OBU{obu(av1.OBUFrame, shownInter, 0xff)}, false},
		"intra-only frame":             {[]av1.OBU{obu(av1.OBUFrame, intraOnly, 0xff)}, false},
		"shown existing frame":         {[]av1.OBU{obu(av1.OBUFrameHeader, existing)}, false},
		"the first frame decides":      {[]av1.OBU{obu(av1.OBUFrame, shownInter), obu(av1.OBUFrame, shownKey)}, false},
		"metadata before the key":      {[]av1.OBU{obu(av1.OBUMetadata, 1, 2), obu(av1.OBUFrame, shownKey)}, true},
		"no frame":                     {[]av1.OBU{obu(av1.OBUPadding, 0)}, false},
		"nothing":                      {nil, false},
		"empty frame payload":          {[]av1.OBU{obu(av1.OBUFrame)}, false},
		"frame without a size field":   {[]av1.OBU{{Type: av1.OBUFrame, Data: []byte{av1.OBUFrame << 3, shownKey}}}, false},
		"frame with an extension byte": {[]av1.OBU{{Type: av1.OBUFrame, Data: []byte{av1.OBUFrame<<3 | 0x06, 0x00, 1, shownKey}}}, true},
	} {
		assert.Equal(t, c.want, av1.KeyFrame(sh, c.obus), name)
	}

	// With reduced_still_picture_header every frame is a key frame.
	still := obu(av1.OBUSequenceHeader, 0b0001_1000, 0x40) // profile 0, still_picture, reduced_still_picture_header
	assert.True(t, av1.KeyFrame(still.Data, []av1.OBU{obu(av1.OBUFrame, shownInter)}))
	assert.False(t, av1.KeyFrame(still.Data, []av1.OBU{obu(av1.OBUPadding, 0)}), "still: no frame, no key")
	// A sequence header that is not one OBU reads as a full one.
	assert.False(t, av1.KeyFrame(nil, []av1.OBU{obu(av1.OBUFrame, shownInter)}))
	assert.True(t, av1.KeyFrame([]byte{0x0a}, []av1.OBU{obu(av1.OBUFrame, shownKey)}))
}
