package dvr

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sampleRecords returns one record of each kind, every field set.
func sampleRecords() []record {
	return []record{
		{kind: kindHeader, h: headerRec{V: formatVersion, First: 42}},
		{kind: kindPeriod, p: periodRec{ID: 3, Session: 2, WallUS: testWall + 1, Anchor: 900, First: 870, Target: 180000, ABR: true}},
		{kind: kindTrack, k: trackRec{
			Period: 3, Track: 1, Kind: "video", Codec: "avc1.64001f", H264: true, Scale: 90000,
			Width: 1280, Height: 720, Rate: 0, Chans: 0, Init: span{Off: 0, Len: 700, CRC: 0xdeadbeef},
		}},
		{kind: kindTrack, k: trackRec{
			Period: 3, Track: 2, Kind: "audio", Codec: "mp4a.40.2", Scale: 48000, Rate: 48000, Chans: 2,
			Init: span{Off: 700, Len: 600, CRC: 7},
		}},
		{kind: kindSegment, s: segRec{
			Seq: 42, Period: 3, Disc: true, Forced: true, Start: 900, Dur: 180000, End: 181000, DSeq: 5,
			Parts: []partRec{
				{Track: 1, N: 10, R: "v0", Data: span{Off: 1300, Len: 5000, CRC: 1}, Earliest: 900, Dur: 180000},
				{Track: 2, N: 11, R: "a0", Data: span{Off: 6300, Len: 400, CRC: 2}, Earliest: 470, Dur: 96000},
			},
			Gaps: map[string]mapRef{"v1": {Period: 1, Track: 0}},
			Gap:  GapNoInput,
		}},
		{kind: kindEnd, e: endRec{Session: 2, Reason: GapStreamStopped}},
		{kind: kindSync},
	}
}

func readOne(t *testing.T, b []byte) (record, error) {
	t.Helper()
	return newRecReader(bytes.NewReader(b), int64(len(b))).next()
}

func TestRecordRoundTrip(t *testing.T) {
	var all []byte
	for _, r := range sampleRecords() {
		b, err := encodeRecord(&r)
		require.NoError(t, err)
		n := binary.BigEndian.Uint32(b)
		require.Equal(t, int(n), len(b)-recHead, "the length is the body's")
		body := b[recHead:]
		assert.Equal(t, crc32.ChecksumIEEE(body), binary.BigEndian.Uint32(b[4:]), "the CRC is the body's")
		var probe map[string]any
		require.NoError(t, json.Unmarshal(body, &probe), "the body is JSON")
		assert.Equal(t, string(rune(r.kind)), probe["t"])

		got, err := readOne(t, b)
		require.NoError(t, err)
		assert.Equal(t, r, got)
		all = append(all, b...)
	}

	// In sequence, then a clean end.
	rr := newRecReader(bytes.NewReader(all), int64(len(all)))
	for _, want := range sampleRecords() {
		got, err := rr.next()
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	_, err := rr.next()
	assert.ErrorIs(t, err, io.EOF)
	assert.Equal(t, int64(len(all)), rr.off)

	// A body of exactly 1 MiB is a record; one byte more is refused on write and on read.
	pad := func(n int) []byte {
		b := []byte(`{"t":"y","pad":"`)
		b = append(b, bytes.Repeat([]byte("x"), n-len(b)-2)...)
		return append(b, `"}`...)
	}
	got, err := readOne(t, frame(pad(maxBody)))
	require.NoError(t, err)
	assert.Equal(t, byte(kindSync), got.kind)
	_, err = readOne(t, frame(pad(maxBody+1)))
	assert.ErrorIs(t, err, errTorn)

	big := record{kind: kindSegment, s: segRec{Parts: []partRec{{}}, Gaps: map[string]mapRef{}}}
	for i := range 60000 { // about 35 bytes each
		big.s.Gaps["v"+strconv.Itoa(i)] = mapRef{}
	}
	_, err = encodeRecord(&big)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "1 MiB")
}

func TestRecordRefusesTorn(t *testing.T) {
	r := sampleRecords()[4]
	b, err := encodeRecord(&r)
	require.NoError(t, err)

	t.Run("cut at every byte", func(t *testing.T) {
		for l := 1; l < len(b); l++ {
			_, err := readOne(t, b[:l])
			require.ErrorIs(t, err, errTorn, "cut at %d", l)
		}
		_, err := readOne(t, nil)
		assert.ErrorIs(t, err, io.EOF, "nothing at all is the end, not a torn record")
	})
	t.Run("every flipped bit", func(t *testing.T) {
		for i := 0; i < len(b)*8; i++ {
			c := bytes.Clone(b)
			c[i/8] ^= 1 << (i % 8)
			_, err := readOne(t, c)
			require.ErrorIs(t, err, errTorn, "bit %d", i)
		}
	})
	t.Run("a length of 0xFFFFFFFF", func(t *testing.T) {
		c := bytes.Clone(b)
		binary.BigEndian.PutUint32(c, 0xFFFFFFFF)
		_, err := readOne(t, c)
		assert.ErrorIs(t, err, errTorn)
	})
	t.Run("eight zero bytes", func(t *testing.T) {
		_, err := readOne(t, make([]byte, 8))
		assert.ErrorIs(t, err, errTorn)
		_, err = readOne(t, make([]byte, 4096))
		assert.ErrorIs(t, err, errTorn)
	})
	t.Run("a 1-byte body with its CRC", func(t *testing.T) {
		_, err := readOne(t, frame([]byte("1")))
		assert.ErrorIs(t, err, errTorn)
	})
	for name, body := range map[string]string{
		"an unknown kind":        `{"t":"z","v":1}`,
		"a kind of two letters":  `{"t":"hh"}`,
		"no kind":                `{"v":1}`,
		"not JSON":               `not json at all`,
		"JSON null":              `null`,
		"a JSON array":           `[{"t":"y"}]`,
		"a field of a bad type":  `{"t":"s","seq":"one"}`,
		"a negative unsigned":    `{"t":"p","id":-1}`,
		"a period beyond 32 bit": `{"t":"p","id":4294967296}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readOne(t, frame([]byte(body)))
			assert.ErrorIs(t, err, errTorn)
		})
	}
	t.Run("an unknown field is kept readable", func(t *testing.T) {
		got, err := readOne(t, frame([]byte(`{"t":"e","session":4,"reason":"dvr_off","later":[1,2]}`)))
		require.NoError(t, err)
		assert.Equal(t, record{kind: kindEnd, e: endRec{Session: 4, Reason: GapDVROff}}, got)
	})
	t.Run("a read error is not a torn record", func(t *testing.T) {
		rr := newRecReader(errReaderAt{}, 100)
		_, err := rr.next()
		require.Error(t, err)
		assert.NotErrorIs(t, err, errTorn)
	})
}

type errReaderAt struct{}

func (errReaderAt) ReadAt([]byte, int64) (int, error) { return 0, errors.New("disk on fire") }

// limitReaderAt fails the test when one ReadAt asks for more than a record can hold.
type limitReaderAt struct {
	t  *testing.T
	ra io.ReaderAt
}

func (l limitReaderAt) ReadAt(b []byte, off int64) (int, error) {
	if len(b) > maxBody {
		l.t.Fatalf("a read of %d bytes", len(b))
	}
	return l.ra.ReadAt(b, off)
}

// frameLines frames every line of data as a record with its right length and CRC, so a fuzzer reaches the JSON.
func frameLines(data []byte) []byte {
	out := make([]byte, 0, len(data)+64)
	for _, line := range bytes.Split(data, []byte("\n")) {
		out = append(out, frame(line)...)
	}
	return out
}

func FuzzReadRecords(f *testing.F) {
	all := make([]byte, 0, 4096)
	lines := make([][]byte, 0, 8)
	for _, r := range sampleRecords() {
		b, err := encodeRecord(&r)
		require.NoError(f, err)
		all = append(all, b...)
		lines = append(lines, b[recHead:])
	}
	f.Add(all, false)
	f.Add(bytes.Join(lines, []byte("\n")), true)
	f.Add(append(bytes.Clone(all), make([]byte, 64)...), false)
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0}, false)
	f.Fuzz(func(t *testing.T, data []byte, framed bool) {
		if framed {
			data = frameLines(data)
		}
		rr := newRecReader(limitReaderAt{t, bytes.NewReader(data)}, int64(len(data)))
		for {
			r, err := rr.next()
			if cap(rr.buf) > maxBody {
				t.Fatalf("a buffer of %d bytes", cap(rr.buf))
			}
			if errors.Is(err, io.EOF) || errors.Is(err, errTorn) {
				return
			}
			require.NoError(t, err)
			// What decodes encodes again to a body that decodes to the same encoding.
			b, err := encodeRecord(&r)
			if err != nil {
				continue // a body near 1 MiB may grow past it when re-encoded (escapes)
			}
			again, err := readOne(t, b)
			require.NoError(t, err)
			b2, err := encodeRecord(&again)
			require.NoError(t, err)
			require.Equal(t, b, b2)
		}
	})
}

// allocated returns the bytes f allocates.
func allocated(f func()) uint64 {
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	f()
	runtime.ReadMemStats(&m2)
	return m2.TotalAlloc - m1.TotalAlloc
}

// fill returns prefix, elem repeated to make the body as close to n bytes as it fits, and suffix.
func fill(prefix, elem, suffix string, n int) []byte {
	b := []byte(prefix)
	b = append(b, bytes.Repeat([]byte(elem), (n-len(prefix)-len(suffix))/len(elem))...)
	return append(b, suffix...)
}

func TestRecordBoundsDecoding(t *testing.T) {
	// 1 MiB bodies of many small values: refused before decoding, so they allocate almost nothing.
	for name, b := range map[string][]byte{
		"empty objects": fill(`{"t":"s","parts":[`, `{},`, `{}]}`, maxBody),
		"numbers":       fill(`{"t":"s","parts":[`, `1,`, `1]}`, maxBody),
		"empty arrays":  fill(`{"t":"s","parts":[`, `[],`, `[]]}`, maxBody),
		"empty strings": fill(`{"t":"s","parts":[`, `"",`, `""]}`, maxBody),
		"a map":         fill(`{"t":"s","gaps":{`, `"v1":1,`, `"v2":1}}`, maxBody),
	} {
		require.LessOrEqual(t, len(b), maxBody, name)
		var err error
		framed := frame(b)
		n := allocated(func() { _, err = readOne(t, framed) })
		require.ErrorIs(t, err, errTorn, name)
		// The reader's own buffers: the body (1 MiB) and bufio's 64 KiB. Decoded, these were 120 to 270 MiB.
		assert.Less(t, n, uint64(maxBody+256<<10), "%s: %d bytes allocated", name, n)
	}

	// body returns a segment body of n parts with a long label: 2 values each, and 1 for the record.
	body := func(n int) []byte {
		b := []byte(`{"t":"s","parts":[`)
		b = append(b, bytes.Repeat([]byte(`{"r":"`+strings.Repeat("x", 230)+`"},`), n-1)...)
		return append(b, `{}]}`...)
	}
	worst := body((maxTokens - 1) / 2)
	require.Equal(t, maxTokens, tokens(worst))
	_, err := readOne(t, frame(append([]byte(`{"t":"s","x":[],`), worst[1:]...)))
	require.ErrorIs(t, err, errTorn, "one value more than a record can hold")

	require.LessOrEqual(t, len(worst), maxBody)
	var r record
	framed := frame(worst)
	n := allocated(func() { r, err = readOne(t, framed) })
	require.NoError(t, err)
	require.Len(t, r.s.Parts, (maxTokens-1)/2)
	assert.Less(t, n, uint64(8<<20), "decoding the worst record allocates a few MiB, not %d", n)
}
