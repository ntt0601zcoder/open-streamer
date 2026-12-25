package ts

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

// PIDs of mpts_2prog.ts (testdata/fixtures/README.md).
const (
	mptsVideo101 = 256
	mptsAudio101 = 257
	mptsVideo202 = 258
	mptsAudio202 = 259
)

// byKind returns the frames of the tracks of one kind, in order.
func byKind(d *Demuxer, frames []media.Frame, kind media.Kind) []media.Frame {
	kinds := d.TrackKinds()
	var out []media.Frame
	for _, f := range frames {
		if kinds[f.Track] == kind {
			out = append(out, f)
		}
	}
	return out
}

// requireSameMedia requires that got holds want's frames: the same count per
// kind and, frame by frame, the same payload, key flag and track
// configuration. Timestamps are compared as offsets from the kind's first
// frame, since a remux may move the start.
func requireSameMedia(t *testing.T, wantD *Demuxer, want []media.Frame, gotD *Demuxer, got []media.Frame) {
	t.Helper()
	require.Equal(t, wantD.TrackKinds(), gotD.TrackKinds())
	require.Len(t, got, len(want))
	for _, kind := range []media.Kind{media.KindVideo, media.KindAudio} {
		w, g := byKind(wantD, want, kind), byKind(gotD, got, kind)
		require.Len(t, g, len(w), "%v frames", kind)
		require.NotEmpty(t, w, "%v frames", kind)
		for i := range w {
			require.Equal(t, w[i].Data, g[i].Data, "%v frame %d: payload", kind, i)
			require.Equal(t, w[i].Key, g[i].Key, "%v frame %d: key", kind, i)
			require.Equal(t, w[i].RASL, g[i].RASL, "%v frame %d: RASL", kind, i)
			require.Equal(t, w[i].Config, g[i].Config, "%v frame %d: config", kind, i)
			require.Equal(t, w[i].PTS-w[0].PTS, g[i].PTS-g[0].PTS, "%v frame %d: PTS", kind, i)
			require.Equal(t, w[i].DTS-w[0].DTS, g[i].DTS-g[0].DTS, "%v frame %d: DTS", kind, i)
		}
	}
}

func TestDemuxerProgram(t *testing.T) {
	mpts := fixture(t, "mpts_2prog.ts")
	for _, tc := range []struct {
		name    string
		program uint16
		source  string
		pids    []uint16
		video   int
		audio   int
	}{
		{"program 202", 202, "h264_640_tone.ts", []uint16{mptsVideo202, mptsAudio202}, 150, 260},
		{"program 101", 101, "h264_aac.ts", []uint16{mptsVideo101, mptsAudio101}, 150, 283},
		{"program 0 is the first, 101", 0, "h264_aac.ts", []uint16{mptsVideo101, mptsAudio101}, 150, 283},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantD, want := demuxAllOpts(t, fixture(t, tc.source), DemuxOptions{Remap: true})
			gotD, got := demuxAllOpts(t, mpts, DemuxOptions{Remap: true, Program: tc.program})
			assert.Equal(t, tc.pids, gotD.TrackPIDs())
			assert.Len(t, byKind(gotD, got, media.KindVideo), tc.video)
			assert.Len(t, byKind(gotD, got, media.KindAudio), tc.audio)
			requireSameMedia(t, wantD, want, gotD, got)
			assert.Empty(t, gotD.Skipped())
			assert.Zero(t, gotD.CCErrors())
			assert.Zero(t, gotD.Stats().DecodeErrors)
			assert.Zero(t, gotD.Stats().PMTChanges)
			assert.Nil(t, gotD.AbsentPIDs())
		})
	}

	// The two programs differ in both tracks, so one cannot pass for the other.
	d1, f1 := demuxAllOpts(t, mpts, DemuxOptions{Program: 101})
	d2, f2 := demuxAllOpts(t, mpts, DemuxOptions{Program: 202})
	for _, kind := range []media.Kind{media.KindVideo, media.KindAudio} {
		assert.NotEqual(t, byKind(d1, f1, kind)[0].Data, byKind(d2, f2, kind)[0].Data, "%v", kind)
	}
	assert.NotEqual(t, f1[0].Config, f2[0].Config)
}

func TestDemuxerProgramAbsent(t *testing.T) {
	for _, opt := range []DemuxOptions{{Program: 7}, {Program: 7, Remap: true}, {Program: 7, PIDs: []uint16{mptsVideo101}}} {
		d, err := NewDemuxerWithOptions(bytes.NewReader(fixture(t, "mpts_2prog.ts")), opt)
		require.Error(t, err)
		assert.Nil(t, d)
		var pe *mpegts.ProgramError
		require.ErrorAs(t, err, &pe)
		assert.Equal(t, &mpegts.ProgramError{Program: 7, Listed: []uint16{101, 202}}, pe)
		assert.EqualError(t, err, "ts: demux: mpegts: demux: program 7 is not in the PAT (it lists 101, 202)")
	}
}

func TestDemuxerProgramGone(t *testing.T) {
	pes := fixturePES(t, "h264_aac.ts")
	half := len(pes) / 2
	write := func(b *tsBuilder, program uint16, part []*mpegts.PES) {
		require.NoError(t, b.w.SetProgram(mpegts.PMT{
			Program: program, PCRPID: videoPID, Streams: []mpegts.Stream{h264Stream, aacStream},
		}))
		b.tables()
		for i, p := range part {
			if i > 0 && i%40 == 0 {
				b.tables() // the tables repeat, as in a live feed
			}
			b.pes(p)
		}
	}
	// What program 5 holds, alone and to the end of the input.
	alone := newTSBuilder(t)
	write(alone, 5, pes[:half])
	_, want := demuxAllOpts(t, alone.buf.Bytes(), DemuxOptions{Remap: true})
	require.NotEmpty(t, want)

	// The same, and then the feed carries program 6 instead.
	b := newTSBuilder(t)
	write(b, 5, pes[:half])
	write(b, 6, pes[half:])

	d, err := NewDemuxerWithOptions(bytes.NewReader(b.buf.Bytes()), DemuxOptions{Remap: true, Program: 5})
	require.NoError(t, err)
	var got []media.Frame
	var final error
	for {
		f, rerr := d.Read()
		if rerr != nil {
			final = rerr
			break
		}
		got = append(got, f)
		require.LessOrEqual(t, len(got), len(want), "frames past the switch")
	}
	assert.Equal(t, want, got, "every frame before the switch, and none after")
	var pe *mpegts.ProgramError
	require.ErrorAs(t, final, &pe)
	assert.Equal(t, &mpegts.ProgramError{Program: 5, Listed: []uint16{6}}, pe)
	assert.EqualError(t, final, "ts: demux: mpegts: demux: program 5 is not in the PAT (it lists 6)")
	for range 3 {
		_, again := d.Read()
		assert.Same(t, final, again, "the error is final")
	}

	// Program 6 is not in the feed's first PAT: the open fails. Without a program, the first one is followed
	// across the switch.
	_, err = NewDemuxerWithOptions(bytes.NewReader(b.buf.Bytes()), DemuxOptions{Remap: true, Program: 6})
	require.EqualError(t, err, "ts: demux: mpegts: demux: program 6 is not in the PAT (it lists 5)")
	_, all := demuxAllOpts(t, b.buf.Bytes(), DemuxOptions{Remap: true})
	assert.Greater(t, len(all), len(want))
}

func TestDemuxerPIDs(t *testing.T) {
	data := fixture(t, "h264_aac.ts")
	full, all := demuxAllOpts(t, data, DemuxOptions{Remap: true})
	wantVideo, wantAudio := byKind(full, all, media.KindVideo), byKind(full, all, media.KindAudio)
	require.Len(t, wantVideo, 150)
	require.Len(t, wantAudio, 283)

	t.Run("the video PID", func(t *testing.T) {
		for _, remap := range []bool{true, false} {
			d, got := demuxAllOpts(t, data, DemuxOptions{Remap: remap, PIDs: []uint16{videoPID}})
			assert.Equal(t, []media.Kind{media.KindVideo}, d.TrackKinds())
			assert.Equal(t, []uint16{videoPID}, d.TrackPIDs())
			assert.Equal(t, wantVideo, got, "the video frames, and no audio frame")
			assert.Empty(t, d.Skipped())
			assert.Nil(t, d.AbsentPIDs())
		}
	})

	t.Run("the audio PID", func(t *testing.T) {
		d, got := demuxAllOpts(t, data, DemuxOptions{Remap: true, PIDs: []uint16{audioPID}})
		assert.Equal(t, []media.Kind{media.KindAudio}, d.TrackKinds())
		assert.Equal(t, []uint16{audioPID}, d.TrackPIDs())
		require.Len(t, got, len(wantAudio))
		for i, f := range got {
			w := wantAudio[i]
			w.Track = 0 // the only slot
			// The timeline starts at the first timestamp read, which is now the audio's.
			w.PTS -= wantAudio[0].PTS
			w.DTS -= wantAudio[0].DTS
			require.Equal(t, w, f, "audio frame %d", i)
		}
	})

	t.Run("a v1 list names the PAT and PMT PIDs too", func(t *testing.T) {
		d, got := demuxAllOpts(t, data, DemuxOptions{Remap: true, PIDs: []uint16{0, 4096, videoPID, audioPID}})
		assert.Equal(t, all, got)
		assert.Equal(t, []uint16{0, 4096}, d.AbsentPIDs())
	})

	t.Run("no listed PID is a stream", func(t *testing.T) {
		d, err := NewDemuxerWithOptions(bytes.NewReader(data), DemuxOptions{Remap: true, PIDs: []uint16{8000}})
		assert.Nil(t, d)
		require.EqualError(t, err, "ts: demux: no supported track among the listed pids")
	})

	t.Run("the only listed stream is unsupported", func(t *testing.T) {
		mp2 := fixture(t, "h264_mp2.ts")
		_, err := NewDemuxerWithOptions(bytes.NewReader(mp2), DemuxOptions{PIDs: []uint16{audioPID}})
		require.EqualError(t, err, "ts: demux: no supported track among the listed pids")
		// Without a list the text is as before.
		_, err = NewDemuxerWithOptions(bytes.NewReader(fixture(t, "h264_aac.ts")[:188*2]), DemuxOptions{})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "listed pids")
	})

	t.Run("one stream of one program", func(t *testing.T) {
		tone, toneAll := demuxAllOpts(t, fixture(t, "h264_640_tone.ts"), DemuxOptions{Remap: true})
		d, got := demuxAllOpts(t, fixture(t, "mpts_2prog.ts"),
			DemuxOptions{Remap: true, Program: 202, PIDs: []uint16{mptsAudio202, mptsAudio101}})
		assert.Equal(t, []media.Kind{media.KindAudio}, d.TrackKinds())
		assert.Equal(t, []uint16{mptsAudio202}, d.TrackPIDs())
		assert.Equal(t, []uint16{mptsAudio101}, d.AbsentPIDs(), "another program's PID selects nothing")
		want := byKind(tone, toneAll, media.KindAudio)
		require.Len(t, got, len(want))
		for i := range want {
			require.Equal(t, want[i].Data, got[i].Data, "audio frame %d", i)
		}
	})
}
