package av1_test

import (
	"testing"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/av1"
)

func FuzzSplit(f *testing.F) {
	data := readFixture(f)
	f.Add(data[:min(len(data), 4096)])
	f.Add([]byte{0x12, 0x00, 0x36, 0x00, 0x02, 0xaa, 0xbb})
	f.Add([]byte{0x32, 0x80, 0x80, 0x80, 0x80, 0x10})
	f.Add([]byte{0x10})
	f.Fuzz(func(t *testing.T, b []byte) {
		obus, err := av1.Split(b)
		if err != nil {
			return
		}
		// The OBUs tile the input in order, each aliasing its own span.
		off := 0
		for i, o := range obus {
			if len(o.Data) == 0 || off+len(o.Data) > len(b) || &o.Data[0] != &b[off] {
				t.Fatalf("obu %d lies outside the input", i)
			}
			if o.Type != o.Data[0]>>3&0x0f {
				t.Fatalf("obu %d: type %d, header says %d", i, o.Type, o.Data[0]>>3&0x0f)
			}
			off += len(o.Data)
		}
		if off != len(b) {
			t.Fatalf("the OBUs cover %d of %d bytes", off, len(b))
		}
	})
}
