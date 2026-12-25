package av1_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/av1"
)

// fixtureTUs is the number of temporal units of av1_320.obu: 2 s at 25 fps
// (ffprobe -show_entries packet=size counts 50 packets).
const fixtureTUs = 50

func readFixture(t testing.TB) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fixtures", "av1_320.obu"))
	require.NoError(t, err)
	return b
}

// fixtureSH returns the fixture's first sequence header OBU.
func fixtureSH(t testing.TB) []byte {
	t.Helper()
	obus, err := av1.Split(readFixture(t))
	require.NoError(t, err)
	for _, o := range obus {
		if o.Type == av1.OBUSequenceHeader {
			return o.Data
		}
	}
	t.Fatal("no sequence header in the fixture")
	return nil
}

// obuLen reads an OBU's header and size field on its own (AV1 5.3), so the
// test does not trust Split's arithmetic: the whole OBU's length.
func obuLen(t *testing.T, b []byte) int {
	t.Helper()
	require.NotEmpty(t, b)
	n := 1
	if b[0]&0x04 != 0 {
		n++
	}
	require.NotZero(t, b[0]&0x02, "obu_has_size_field")
	var size uint64
	for i := 0; ; i++ {
		require.Less(t, n, len(b))
		size |= uint64(b[n]&0x7f) << (7 * i)
		n++
		if b[n-1]&0x80 == 0 {
			break
		}
	}
	return n + int(size)
}

func TestSplitFixture(t *testing.T) {
	data := readFixture(t)
	obus, err := av1.Split(data)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(obus), 2)

	assert.Equal(t, av1.OBUTemporalDelimiter, obus[0].Type, "each temporal unit starts with a TD")
	assert.Equal(t, av1.OBUSequenceHeader, obus[1].Type, "the first TU's second OBU is a SH")

	total, tus := 0, 0
	for i, o := range obus {
		assert.Equal(t, obuLen(t, o.Data), len(o.Data), "obu %d", i)
		assert.Equal(t, o.Type, o.Data[0]>>3&0x0f, "obu %d", i)
		total += len(o.Data)
		if o.Type == av1.OBUTemporalDelimiter {
			tus++
		}
		switch o.Type {
		case av1.OBUTemporalDelimiter, av1.OBUSequenceHeader, av1.OBUFrame, av1.OBUFrameHeader,
			av1.OBUTileGroup, av1.OBUMetadata, av1.OBUPadding:
		default:
			t.Errorf("obu %d: unexpected type %d", i, o.Type)
		}
	}
	assert.Equal(t, len(data), total, "the OBUs cover the file")
	assert.Equal(t, fixtureTUs, tus)
}

func TestSplitRefusesNoSizeField(t *testing.T) {
	td := []byte{0x12, 0x00} // a temporal delimiter with a size field
	tests := map[string][]byte{
		"no size field":       {0x10},
		"no size field later": append(append([]byte{}, td...), 0x30, 0x01),
		"size past the end":   {0x32, 0x05, 0x00, 0x00},
		"forbidden bit":       {0x92, 0x00},
		"type 0":              {0x02, 0x00},
		"reserved type 9":     {0x4a, 0x00},
		"reserved type 14":    {0x72, 0x00},
		"truncated size":      {0x32, 0x80},
		"truncated extension": {0x36},
		"size over 2^32 - 1":  {0x32, 0x80, 0x80, 0x80, 0x80, 0x10},
		"leb128 over 8 bytes": {0x32, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x00},
		"missing size":        {0x12},
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := av1.Split(in)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "av1: split:")
		})
	}

	t.Run("valid", func(t *testing.T) {
		in := []byte{
			0x12, 0x00, // TD
			0x36, 0x00, 0x02, 0xaa, 0xbb, // frame OBU with an extension byte, 2 bytes of payload
			0x7a, 0x80, 0x00, // padding whose size 0 is written in two leb128 bytes
		}
		obus, err := av1.Split(in)
		require.NoError(t, err)
		require.Len(t, obus, 3)
		assert.Equal(t, av1.OBUTemporalDelimiter, obus[0].Type)
		assert.Equal(t, av1.OBUFrame, obus[1].Type)
		assert.Equal(t, []byte{0x36, 0x00, 0x02, 0xaa, 0xbb}, obus[1].Data)
		assert.Equal(t, av1.OBUPadding, obus[2].Type)
		assert.Equal(t, []byte{0x7a, 0x80, 0x00}, obus[2].Data)
	})

	t.Run("empty", func(t *testing.T) {
		obus, err := av1.Split(nil)
		require.NoError(t, err)
		assert.Empty(t, obus)
	})
}
