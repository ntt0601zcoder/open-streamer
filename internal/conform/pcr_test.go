package conform

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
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

// pesOn writes a PES on the PCR PID, without a PCR.
func (s *pcrStream) pesOn(dts int64) {
	require.NoError(s.t, s.w.WritePES(pcrTestPCRPID, []byte{1, 2, 3}, mpegts.PESOptions{PTS: dts, PCR: -1}))
}

// pesDTS writes a PES with a DTS below its PTS.
func (s *pcrStream) pesDTS(pts, dts int64) {
	require.NoError(s.t, s.w.WritePES(pcrTestPESPID, []byte{1, 2, 3}, mpegts.PESOptions{PTS: pts, DTS: dts, HasDTS: true, PCR: -1}))
}

// teiPCR writes a PCR-only packet with transport_error_indicator set.
func (s *pcrStream) teiPCR(v int64) {
	n := s.buf.Len()
	s.pcr(v, false)
	s.buf.Bytes()[n+1] |= 0x80
}

// watch runs a pcrWatch over the stream, read one byte at a time.
func (s *pcrStream) watch(prefix ...byte) []Violation {
	s.t.Helper()
	w := &pcrWatch{r: iotest.OneByteReader(io.MultiReader(bytes.NewReader(prefix), bytes.NewReader(s.buf.Bytes())))}
	_, err := io.Copy(io.Discard, w)
	require.NoError(s.t, err)
	return w.violations()
}

// TestPCRWatch: a PCR below the PCR before it without
// discontinuity_indicator breaks RuleTSPCRInterval, and so does one more
// than 100 ms past it while the PES of one PID between them ran on more
// than 100 ms (a step across a gap in the media is not judged); so does a PES
// whose DTS is more than 1.1 s past the last PCR (by the 1 s decoder delay
// bound it came more than 100 ms after that PCR), and before the first PCR
// one more than 1.1 s past the first PES. Timestamps wrap at 2^33; a PCR,
// with or without discontinuity_indicator, is the new reference. Packets
// with transport_error_indicator are not read, nor a sync byte that the
// next packet's does not confirm.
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
		{"PCR every 100 ms", func(s *pcrStream) {
			for i := range int64(30) {
				s.pcr(1000+i*9000, false)
				s.pes(1000 + i*9000 + lead)
			}
		}, ""},
		// The PES since a PCR run on from the first one, so a PCR gap passes
		// up to 100 ms plus one PES interval: 120 ms with PES every 20 ms
		// (a run of 100 ms) passes, 140 ms (a run of 120 ms) does not.
		{"PCR every 120 ms, PES every 20 ms", func(s *pcrStream) {
			for i := range int64(10) {
				s.pcr(1000+i*10800, false)
				for j := range int64(6) {
					s.pes(1000 + i*10800 + lead + j*1800)
				}
			}
		}, ""},
		{"PCR every 140 ms, PES every 20 ms", func(s *pcrStream) {
			for i := range int64(10) {
				s.pcr(1000+i*12600, false)
				for j := range int64(7) {
					s.pes(1000 + i*12600 + lead + j*1800)
				}
			}
		}, "9 PCRs more than 100 ms after the PCR before them while one PID's PES ran on more than 100 ms (the first on PID 256, the most 140 ms)"},
		{"PCR every 400 ms, PES every 20 ms", func(s *pcrStream) {
			for i := range int64(10) {
				s.pcr(1000+i*36000, false)
				for j := range int64(20) {
					s.pes(1000 + i*36000 + lead + j*1800)
				}
			}
		}, "9 PCRs more than 100 ms after the PCR before them while one PID's PES ran on more than 100 ms (the first on PID 256, the most 400 ms)"},
		{"PCR and PES every 400 ms", func(s *pcrStream) {
			// Frames 400 ms apart: nothing flows between them, so the
			// steps are not judged.
			for i := range int64(10) {
				s.pcr(1000+i*36000, false)
				s.pes(1000 + i*36000 + lead)
			}
		}, ""},
		{"a PCR 100 ms and one tick after the last, PES running on as long", func(s *pcrStream) {
			s.pcr(1000, false)
			s.pes(1000 + lead)
			s.pes(1000 + lead + 9001)
			s.pcr(1000+9001, false)
		}, "1 PCRs more than 100 ms after"},
		{"PES running on 100 ms exactly", func(s *pcrStream) {
			s.pcr(1000, false)
			s.pes(1000 + lead)
			s.pes(1000 + lead + 9000)
			s.pcr(1000+20000, false)
		}, ""},
		{"a step across a gap in the media is not judged", func(s *pcrStream) {
			// An input switch: the last frames before it, then 160 ms
			// with nothing to send. A burst of 200 ms of audio between
			// two PCRs 40 ms apart comes first: each PCR starts the run
			// again.
			s.pcr(1000-3600, false)
			s.pes(1000 + lead - 3600)
			s.pes(1000 + lead - 3600 + 18000)
			s.pcr(1000, false)
			s.pesOn(1000 + lead)
			s.pes(1000 + lead + 3360)
			s.pcr(1000+14400, false)
			s.pesOn(1000 + lead + 14400)
		}, ""},
		{"the run is measured on each PID", func(s *pcrStream) {
			// Audio written 300 ms behind the video: 60 ms of each
			// between the PCRs, 360 ms between all their timestamps.
			s.pcr(1000, false)
			s.pesOn(1000 + lead)
			s.pes(1000 + lead - 27000)
			s.pesOn(1000 + lead + 5400)
			s.pes(1000 + lead - 27000 + 5400)
			s.pcr(1000+14400, false)
		}, ""},
		{"a PID going back does not run on", func(s *pcrStream) {
			s.pcr(1000, false)
			s.pes(1000 + lead)
			s.pes(1000 + lead - 3600)
			s.pcr(1000+14400, false)
		}, ""},
		{"a PID running on more than 100 ms among others", func(s *pcrStream) {
			s.pcr(1000, false)
			s.pesOn(1000 + lead)
			s.pes(1000 + lead - 27000)
			s.pes(1000 + lead - 27000 + 9001)
			s.pcr(1000+14400, false)
		}, "the most 160 ms"},
		{"a PCR below the last", func(s *pcrStream) {
			s.pcr(1000, false)
			s.pcr(1000+3600, false)
			s.pcr(1000+3599, false)
		}, "1 PCRs below the PCR before them"},
		{"the same PCR again", func(s *pcrStream) {
			s.pcr(1000, false)
			s.pcr(1000, false)
		}, ""},
		{"a step with discontinuity_indicator", func(s *pcrStream) {
			s.pcr(1000, false)
			s.pcr(1000+900000, true)
			s.pcr(1000, true)
		}, ""},
		{"a PES judged by its DTS", func(s *pcrStream) {
			s.pcr(1000, false)
			s.pesDTS(1000+99000+9000, 1000+99000)
		}, ""},
		{"a PES past by its DTS", func(s *pcrStream) {
			s.pcr(1000, false)
			s.pesDTS(1000+99000+9000, 1000+99001)
		}, "PID 257"},
		{"a packet with transport_error_indicator is not read", func(s *pcrStream) {
			s.pcr(1000, false)
			s.teiPCR(500000)
			s.pcr(1000+3600, false)
		}, ""},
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
		{"a step across the 2^33 wrap", func(s *pcrStream) {
			s.pcr(1<<33-1000, false)
			s.pes(1<<33 - 500)
			s.pes(9600)
			s.pcr(9000, false)
		}, "the most 111 ms"},
		{"back across the 2^33 wrap", func(s *pcrStream) {
			s.pcr(1000, false)
			s.pcr(1<<33-1000, false)
		}, "the most 22 ms below"},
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

	t.Run("a PCR oscillating by 2 s", func(t *testing.T) {
		s := newPCRStream(t)
		for i := range int64(10) {
			s.pcr(1000+i*3600, false)
			s.pes(1000 + i*3600 + lead)
			s.pes(1000 + i*3600 + lead + 18000)
			s.pcr(1000+i*3600+180000, false)
		}
		v := s.watch()
		require.Len(t, v, 2)
		assert.Equal(t, []string{RuleTSPCRInterval}, rules(v))
		assert.Contains(t, v[0].Detail, "10 PCRs more than 100 ms after the PCR before them while one PID's PES ran on more than 100 ms (the first on PID 256, the most 2000 ms)")
		assert.Contains(t, v[1].Detail, "9 PCRs below the PCR before them (the first on PID 256, the most 1960 ms below)")
	})

	t.Run("an unconfirmed sync byte", func(t *testing.T) {
		// A sync byte whose packet the next sync byte does not confirm
		// starts a PCR-only packet of PCR 5 s that is not one: read, its
		// PCR would be followed by smaller ones.
		s := newPCRStream(t)
		for i := range int64(10) {
			s.pcr(1000+i*3600, false)
		}
		fake := []byte{0x47, 0x01, 0x00, 0x20, 183, 0x10, 450000 >> 25, 450000 >> 17 & 0xFF, 450000 >> 9 & 0xFF, 450000 >> 1 & 0xFF, 0x7E, 0}
		assert.Empty(t, s.watch(fake...))
	})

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

// TestReadTSPCRAcrossInputSwitch: our muxer's output of an input switch on
// a live stream (the CI failure of TestLiveEditInputs) passes
// RuleTSPCRInterval. The old input's audio, written 200 ms behind its video,
// runs on for 200 ms after the video's last frame, then nothing comes for
// 160 ms until the new input's video: the PCR steps at most 100 ms.
func TestReadTSPCRAcrossInputSwitch(t *testing.T) {
	const lag, hole = 18000, 14400
	clip := streamClip(t, "h264_aac.ts")
	var tracks []*media.TrackConfig
	var video []int64
	for _, f := range clip {
		for len(tracks) <= f.Track {
			tracks = append(tracks, nil)
		}
		if f.Config != nil && tracks[f.Track] == nil {
			tracks[f.Track] = f.Config
		}
		if f.Kind() == media.KindVideo {
			video = append(video, f.DTS)
		}
	}
	slices.Sort(video)
	last := video[50]
	at := func(f media.Frame) int64 {
		if f.Kind() == media.KindVideo {
			return f.DTS
		}
		return f.DTS + lag
	}
	ordered := slices.Clone(clip)
	slices.SortStableFunc(ordered, func(a, b media.Frame) int {
		return cmp.Or(cmp.Compare(at(a), at(b)), cmp.Compare(a.Track, b.Track))
	})
	first := slices.IndexFunc(ordered, func(f media.Frame) bool { return f.Kind() == media.KindVideo })
	var before, after []media.Frame
	for _, f := range ordered[first:] {
		switch {
		case f.DTS <= last:
			before = append(before, f)
		case f.DTS >= last+hole:
			after = append(after, f)
		}
	}
	frames := append(before, after...)
	c, err := checkTS(context.Background(), bytes.NewReader(muxTSWith(t, tracks, frames, true)), ReadOptions{}, false, func(err error) error { return err })
	require.NoError(t, err)
	assert.Empty(t, c.Violations)
	assert.Len(t, c.Frames, len(frames))
}
