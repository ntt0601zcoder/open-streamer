package conform

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/pkg/mpegts"
)

// pcrStream writes TS packets for RuleTSPCRInterval's checks: one PID for
// the PCR, one for PES packets.
type pcrStream struct {
	t   *testing.T
	buf bytes.Buffer
	w   *mpegts.Writer
}

const (
	pcrTestPCRPID = 256
	pcrTestPESPID = 257
)

func newPCRStream(t *testing.T) *pcrStream {
	t.Helper()
	s := &pcrStream{t: t}
	s.w = mpegts.NewWriter(&s.buf)
	require.NoError(t, s.w.SetProgram(mpegts.PMT{PCRPID: pcrTestPCRPID, Streams: []mpegts.Stream{
		{PID: pcrTestPCRPID, Type: 0x1B}, {PID: pcrTestPESPID, Type: 0x0F},
	}}))
	require.NoError(t, s.w.WriteTables())
	return s
}

func (s *pcrStream) pcr(v int64, disc bool) {
	require.NoError(s.t, s.w.WritePCR(pcrTestPCRPID, v, disc))
}

func (s *pcrStream) pes(dts int64) {
	require.NoError(s.t, s.w.WritePES(pcrTestPESPID, []byte{1, 2, 3}, mpegts.PESOptions{PTS: dts, PCR: -1}))
}

// watch runs a pcrWatch over the stream, read one byte at a time.
func (s *pcrStream) watch(prefix ...byte) []Violation {
	s.t.Helper()
	w := &pcrWatch{r: iotest.OneByteReader(io.MultiReader(bytes.NewReader(prefix), bytes.NewReader(s.buf.Bytes())))}
	_, err := io.Copy(io.Discard, w)
	require.NoError(s.t, err)
	return w.violations()
}

// TestPCRWatch: a PES whose DTS is more than 1.1 s past the last PCR breaks
// RuleTSPCRInterval (by the 1 s decoder delay bound it came more than 100 ms
// after that PCR); before the first PCR, one more than 1.1 s past the first
// PES does. Timestamps wrap at 2^33; a PCR, with or without
// discontinuity_indicator, is the new reference.
func TestPCRWatch(t *testing.T) {
	const lead = 63000 // our muxer's DTS − PCR, 0.7 s
	for _, tc := range []struct {
		name  string
		write func(s *pcrStream)
		want  string // "" for clean, else a part of the detail
	}{
		{"PCR every 40 ms", func(s *pcrStream) {
			for i := range int64(100) {
				s.pcr(1000+i*3600, false)
				s.pes(1000 + i*3600 + lead)
			}
		}, ""},
		{"PCR stops while PES go on", func(s *pcrStream) {
			s.pcr(1000, false)
			for i := range int64(100) {
				s.pes(1000 + lead + i*1920)
			}
		}, "PES packets more than 1.1 s past the last PCR"},
		{"1.1 s past the PCR exactly", func(s *pcrStream) {
			s.pcr(1000, false)
			s.pes(1000 + 99000)
		}, ""},
		{"just over 1.1 s past the PCR", func(s *pcrStream) {
			s.pcr(1000, false)
			s.pes(1000 + 99001)
		}, "PID 257"},
		{"a PES before its PCR is not this rule's", func(s *pcrStream) {
			s.pcr(500000, false)
			s.pes(1000)
		}, ""},
		{"no PCR, 1.1 s of PES", func(s *pcrStream) {
			for i := range int64(51) {
				s.pes(1000 + i*1980)
			}
		}, ""},
		{"no PCR, 2 s of PES", func(s *pcrStream) {
			for i := range int64(100) {
				s.pes(1000 + i*1920)
			}
		}, "no PCR before them"},
		{"a discontinuity starts a new time base", func(s *pcrStream) {
			s.pcr(5000000, false)
			s.pes(5000000 + lead)
			s.pcr(1000, true)
			s.pes(1000 + lead)
		}, ""},
		{"across the 2^33 wrap", func(s *pcrStream) {
			for i := range int64(100) {
				pcr := (1<<33 - 100000 + i*3600) & (1<<33 - 1)
				s.pcr(pcr, false)
				s.pes((pcr + lead) & (1<<33 - 1))
			}
		}, ""},
		{"stopping across the 2^33 wrap", func(s *pcrStream) {
			s.pcr(1<<33-10000, false)
			s.pes(200000)
		}, "PID 257"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newPCRStream(t)
			tc.write(s)
			v := s.watch()
			if tc.want == "" {
				assert.Empty(t, v)
				return
			}
			require.Len(t, v, 1)
			assert.Equal(t, RuleTSPCRInterval, v[0].Rule)
			assert.Equal(t, -1, v[0].Index)
			assert.Contains(t, v[0].Detail, tc.want)
		})
	}

	t.Run("resynchronises after garbage", func(t *testing.T) {
		s := newPCRStream(t)
		s.pcr(1000, false)
		for i := range int64(100) {
			s.pes(1000 + lead + i*1920)
		}
		v := s.watch(0x47, 1, 2, 3, 0x47, 0x47)
		require.Len(t, v, 1)
		assert.Contains(t, v[0].Detail, "PID 257")
	})
}

// stripPCROnly removes the packets that carry a PCR and no payload: what the
// muxer wrote before R-F2.
func stripPCROnly(t *testing.T, data []byte) []byte {
	t.Helper()
	r := mpegts.NewReader(bytes.NewReader(data))
	var out []byte
	for i := 0; ; i++ {
		p, err := r.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		require.NoError(t, err)
		if p.PCR >= 0 && !p.HasPayload {
			continue
		}
		out = append(out, data[i*mpegts.PacketSize:(i+1)*mpegts.PacketSize]...)
	}
}

// TestReadTSPCRInterval: ReadTS reports RuleTSPCRInterval for our muxer's
// output of A/V, then 2 s of audio only, then A/V, and for an audio-only
// stream whose PMT names the video PID as PCR PID, without the PCR-only
// packets that R-F2 added (as before it), and passes them with those
// packets.
func TestReadTSPCRInterval(t *testing.T) {
	clip := streamClip(t, "h264_aac.ts")
	first := clip[0].DTS
	var tracks []*media.TrackConfig
	var stretch, audioOnly []media.Frame
	for _, f := range clip {
		for len(tracks) <= f.Track {
			tracks = append(tracks, nil)
		}
		if f.Config != nil && tracks[f.Track] == nil {
			tracks[f.Track] = f.Config
		}
		video := f.Kind() == media.KindVideo
		if !video || f.DTS < first+180000 || f.DTS >= first+360000 {
			stretch = append(stretch, f)
		}
		if !video {
			audioOnly = append(audioOnly, f)
		}
	}
	for name, frames := range map[string][]media.Frame{"stretch": stretch, "audio only": audioOnly} {
		t.Run(name, func(t *testing.T) {
			data := muxTSWith(t, tracks, frames, true)
			check := func(b []byte) Capture {
				t.Helper()
				c, err := checkTS(context.Background(), bytes.NewReader(b), ReadOptions{}, false, func(err error) error { return err })
				require.NoError(t, err)
				return c
			}
			c := check(data)
			assert.Empty(t, c.Violations)
			assert.Len(t, c.Frames, len(frames))

			old := stripPCROnly(t, data)
			require.Less(t, len(old), len(data))
			c = check(old)
			assert.Equal(t, []string{RuleTSPCRInterval}, rules(c.Violations), "%v", c.Violations)
		})
	}
}
