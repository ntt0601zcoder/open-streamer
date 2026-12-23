package player

import (
	"encoding/binary"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func box(typ string, size uint32, body ...byte) []byte {
	return append(append(binary.BigEndian.AppendUint32(nil, size), typ...), body...)
}

func TestSegmentTime(t *testing.T) {
	in, err := readInit(initOf(t, aacConfig(t)))
	require.NoError(t, err)
	assert.EqualValues(t, 48000, in.timescale)
	good := aacSegment(t, 1<<40/480*1920, 50) // a time beyond 32 bits
	at, length, err := segmentTime(good, in)
	require.NoError(t, err)
	assert.EqualValues(t, 1<<40/480*1024, at)
	assert.EqualValues(t, 50*1024, length)

	// Two fragments: the start of the first, and the length of both.
	next := aacSegment(t, 5*second, 10)
	at, length, err = segmentTime(slices.Concat(aacSegment(t, 0, 50), next), in)
	require.NoError(t, err)
	assert.Zero(t, at)
	assert.EqualValues(t, 60*1024, length)

	// A box of 64-bit size, and one to the end.
	wide := binary.BigEndian.AppendUint64(box("free", 1), 20)
	_, _, err = segmentTime(slices.Concat(wide, []byte{1, 2, 3, 4}, good, box("mdat", 0, 1, 2)), in)
	require.NoError(t, err)

	for name, b := range map[string][]byte{
		"empty":       nil,
		"cut header":  {0, 0, 0},
		"cut 64 bits": box("moof", 1, 0, 0),
		"beyond":      box("moof", 100),
		"too small":   box("moof", 7),
		"no fragment": box("free", 8),
		"no time":     box("moof", 8),
		"garbage":     box("moof", 16, 0, 0, 0, 200, 't', 'r', 'a', 'f'),
	} {
		_, _, err := segmentTime(b, in)
		require.ErrorIs(t, err, errProtocol, name)
	}
	for name, b := range map[string][]byte{
		"empty": nil, "empty moov": box("moov", 8), "garbage": box("moov", 16, 0, 0, 0, 200, 't', 'r', 'a', 'k'),
	} {
		_, err := readInit(b)
		require.ErrorIs(t, err, errProtocol, name)
	}
}
