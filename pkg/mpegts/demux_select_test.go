package mpegts

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// PIDs of the hand-built multi-program streams.
const (
	sPMT1   = 100
	sPMT2   = 200
	sVideo1 = 256
	sVideo2 = 512
)

// selectAll runs a Demux with opt over data until it returns an error.
func selectAll(t *testing.T, data []byte, opt DemuxOptions) (*Demux, []Event, error) {
	t.Helper()
	d := NewDemuxWithOptions(bytes.NewReader(data), opt)
	var evs []Event
	for i := 0; ; i++ {
		require.Less(t, i, 1_000_000, "demux does not terminate")
		ev, err := d.Next()
		if err != nil {
			return d, evs, err
		}
		require.True(t, (ev.PMT == nil) != (ev.PES == nil), "exactly one of PMT and PES is set")
		evs = append(evs, ev)
	}
}

// selectEOF is selectAll for a stream that must end with io.EOF.
func selectEOF(t *testing.T, data []byte, opt DemuxOptions) (*Demux, []Event) {
	t.Helper()
	d, evs, err := selectAll(t, data, opt)
	require.ErrorIs(t, err, io.EOF)
	return d, evs
}

// patOf builds section num of last of a version 0 PAT with the given
// transport_stream_id from (program number, PMT PID) pairs.
func patOf(tsid uint16, num, last uint8, pairs ...uint16) []byte {
	sec := patSectionN(0, num, last, pairs...)
	sec[3], sec[4] = byte(tsid>>8), byte(tsid)
	return fixSectionCRC(sec)
}

// pesPIDs returns the PID of every PES event, in order.
func pesPIDs(evs []Event) []uint16 {
	var out []uint16
	for _, e := range evs {
		if e.PES != nil {
			out = append(out, e.PES.PID)
		}
	}
	return out
}

// programErr requires that err is a *ProgramError and returns it.
func programErr(t *testing.T, err error) *ProgramError {
	t.Helper()
	var pe *ProgramError
	require.ErrorAs(t, err, &pe)
	return pe
}

// twoPrograms is a PAT with the NIT entry and programs 1 and 2, their PMTs
// with one H.264 stream each, and one PES on each stream.
func twoPrograms() *tsBuilder {
	b := newTS().psi(0, patSection(0, 0, 16, 1, sPMT1, 2, sPMT2))
	b.psi(sPMT1, pmtSection(1, 0, sVideo1, Stream{sVideo1, tH264}))
	b.psi(sPMT2, pmtSection(2, 0, sVideo2, Stream{sVideo2, tH264}))
	b.pes(sVideo1, pesBytes(1, -1, payloadOf(300, 1), true), 0)
	b.pes(sVideo2, pesBytes(2, -1, payloadOf(300, 2), true), 0)
	return b
}

func TestDemuxProgramSelects(t *testing.T) {
	data := twoPrograms().bytes()
	for _, tc := range []struct {
		name            string
		program         uint16
		wantProgram     uint16
		wantPMT, wantES uint16
		wantPTS         int64
	}{
		{"program 2", 2, 2, sPMT2, sVideo2, 2},
		{"program 1", 1, 1, sPMT1, sVideo1, 1},
		{"program 0 is the first, as without the option", 0, 1, sPMT1, sVideo1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, evs := selectEOF(t, data, DemuxOptions{Program: tc.program})
			require.Len(t, evs, 2)
			require.NotNil(t, evs[0].PMT)
			assert.Equal(t, tc.wantProgram, evs[0].PMT.Program)
			assert.Equal(t, tc.wantPMT, evs[0].PMT.PID)
			assert.Equal(t, []Stream{{tc.wantES, tH264}}, evs[0].PMT.Streams)
			require.NotNil(t, evs[1].PES)
			assert.Equal(t, tc.wantES, evs[1].PES.PID)
			assert.Equal(t, tc.wantPTS, evs[1].PES.PTS)
			assert.Zero(t, d.Stats().PSIErrors)
			assert.Nil(t, d.AbsentPIDs(), "no PIDs were listed")
		})
	}

	// Program 0 is what a Demux without options does.
	want, _ := demuxBytes(t, data)
	_, got := selectEOF(t, data, DemuxOptions{})
	assert.Equal(t, want, got)
}

func TestDemuxProgramLastSection(t *testing.T) {
	sec0 := patSectionN(0, 0, 1, 0, 16, 1, sPMT1)
	sec1 := patSectionN(0, 1, 1, 7, sPMT2)
	pmt1 := pmtSection(1, 0, sVideo1, Stream{sVideo1, tH264})
	pmt7 := pmtSection(7, 0, sVideo2, Stream{sVideo2, tH264})

	// Section 0 alone does not make the PAT complete: no error, no event.
	b := newTS()
	for range 5 {
		b.psi(0, sec0).psi(sPMT1, pmt1).psi(sPMT2, pmt7)
		b.pes(sVideo2, pesBytes(1, -1, payloadOf(50, 1), true), 0)
	}
	_, evs := selectEOF(t, b.bytes(), DemuxOptions{Program: 7})
	assert.Empty(t, evs)

	// The last section lists it.
	b.psi(0, sec1).psi(sPMT1, pmt1).psi(sPMT2, pmt7)
	b.pes(sVideo2, pesBytes(9, -1, payloadOf(50, 9), true), 0)
	d, evs := selectEOF(t, b.bytes(), DemuxOptions{Program: 7})
	require.Len(t, evs, 2)
	require.NotNil(t, evs[0].PMT)
	assert.Equal(t, uint16(7), evs[0].PMT.Program)
	assert.Equal(t, uint16(sPMT2), evs[0].PMT.PID)
	require.NotNil(t, evs[1].PES)
	assert.Equal(t, int64(9), evs[1].PES.PTS)
	assert.Zero(t, d.Stats().PSIErrors)
}

func TestDemuxProgramTwoSections(t *testing.T) {
	sec0 := patSectionN(0, 0, 1, 7, sPMT1)
	sec1 := patSectionN(0, 1, 1, 7, sPMT2)
	for _, tc := range []struct {
		name  string
		order [][]byte
	}{
		{"section 0 first", [][]byte{sec0, sec1}},
		{"section 1 first", [][]byte{sec1, sec0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newTS()
			for i := range 4 {
				b.psi(0, tc.order[0]).psi(0, tc.order[1])
				b.psi(sPMT1, pmtSection(7, 0, sVideo1, Stream{sVideo1, tH264}))
				b.psi(sPMT2, pmtSection(7, 0, sVideo2, Stream{sVideo2, tH264}))
				b.pes(sVideo1, pesBytes(int64(i), -1, payloadOf(50, 1), true), 0)
				b.pes(sVideo2, pesBytes(int64(i), -1, payloadOf(50, 2), true), 0)
			}
			d, evs := selectEOF(t, b.bytes(), DemuxOptions{Program: 7})
			pmts := pmtsOf(evs)
			require.Len(t, pmts, 1, "the sections do not take turns")
			assert.Equal(t, uint16(sPMT1), pmts[0].PID)
			assert.Equal(t, []uint16{sVideo1, sVideo1, sVideo1, sVideo1}, pesPIDs(evs))
			assert.Zero(t, d.Stats().PSIErrors)
			assert.Zero(t, d.Stats().CCErrors)
		})
	}

	// Section 1 alone selects its PID; section 0, when it comes, wins.
	b := newTS().psi(0, sec1)
	b.psi(sPMT2, pmtSection(7, 0, sVideo2, Stream{sVideo2, tH264}))
	b.pes(sVideo2, pesBytes(1, -1, payloadOf(50, 2), true), 0)
	b.psi(0, sec0)
	b.psi(sPMT1, pmtSection(7, 0, sVideo1, Stream{sVideo1, tH264}))
	b.pes(sVideo1, pesBytes(2, -1, payloadOf(50, 1), true), 0)
	b.pes(sVideo2, pesBytes(3, -1, payloadOf(50, 2), true), 0)
	b.psi(0, sec1)
	b.pes(sVideo1, pesBytes(4, -1, payloadOf(50, 1), true), 0)
	_, evs := selectEOF(t, b.bytes(), DemuxOptions{Program: 7})
	pmts := pmtsOf(evs)
	require.Len(t, pmts, 2)
	assert.Equal(t, uint16(sPMT2), pmts[0].PID)
	assert.Equal(t, uint16(sPMT1), pmts[1].PID)
	assert.Equal(t, []uint16{sVideo2, sVideo1, sVideo1}, pesPIDs(evs))
}

func TestDemuxProgramNewTSID(t *testing.T) {
	// Section 1 of 2 of (tsid 1, version 0) lists program 7. A one-section
	// PAT of (tsid 2, version 0) does not: the held section is another
	// PAT's and no longer counts.
	b := newTS().psi(0, patOf(1, 1, 1, 7, sPMT2))
	b.psi(sPMT2, pmtSection(7, 0, sVideo2, Stream{sVideo2, tH264}))
	b.pes(sVideo2, pesBytes(1, -1, payloadOf(50, 1), true), 0)
	b.psi(0, patOf(2, 0, 0, 1, sPMT1))
	b.pes(sVideo2, pesBytes(2, -1, payloadOf(50, 2), true), 0)
	_, evs, err := selectAll(t, b.bytes(), DemuxOptions{Program: 7})
	assert.Equal(t, &ProgramError{Program: 7, Listed: []uint16{1}}, programErr(t, err))
	assert.Equal(t, []uint16{sVideo2}, pesPIDs(evs))

	// The same section under the same transport_stream_id is section 0 of
	// the PAT whose section 1 is held: the program stays.
	b = newTS().psi(0, patOf(1, 1, 1, 7, sPMT2))
	b.psi(sPMT2, pmtSection(7, 0, sVideo2, Stream{sVideo2, tH264}))
	b.psi(0, patOf(1, 0, 1, 1, sPMT1))
	b.pes(sVideo2, pesBytes(2, -1, payloadOf(50, 2), true), 0)
	_, evs = selectEOF(t, b.bytes(), DemuxOptions{Program: 7})
	assert.Equal(t, []uint16{sVideo2}, pesPIDs(evs))
}

func TestDemuxProgramAbsent(t *testing.T) {
	t.Run("one section", func(t *testing.T) {
		b := newTS().psi(0, patSection(0, 1, sPMT1, 3, 300))
		b.psi(sPMT1, pmtSection(1, 0, sVideo1, Stream{sVideo1, tH264}))
		// What follows is not read: a PAT that lists the program changes nothing.
		b.psi(0, patSection(1, 2, sPMT2))
		d := NewDemuxWithOptions(bytes.NewReader(b.bytes()), DemuxOptions{Program: 2})
		_, err := d.Next()
		pe := programErr(t, err)
		assert.Equal(t, &ProgramError{Program: 2, Listed: []uint16{1, 3}}, pe)
		assert.Equal(t, "mpegts: demux: program 2 is not in the PAT (it lists 1, 3)", err.Error())
		for range 3 {
			_, again := d.Next()
			assert.Same(t, pe, programErr(t, again))
		}
		assert.Equal(t, uint64(1), d.Stats().Reader.Packets, "it reads no further")
	})

	t.Run("a section never comes", func(t *testing.T) {
		b := newTS()
		for range 20 {
			b.psi(0, patSectionN(0, 0, 1, 1, sPMT1, 3, 300))
			b.psi(sPMT1, pmtSection(1, 0, sVideo1, Stream{sVideo1, tH264}))
		}
		_, evs := selectEOF(t, b.bytes(), DemuxOptions{Program: 2})
		assert.Empty(t, evs)
	})

	t.Run("more than the error holds", func(t *testing.T) {
		pairs := make([]uint16, 0, 36)
		for n := range uint16(18) {
			pairs = append(pairs, 27-n, 300+n) // descending in the PAT
		}
		_, _, err := selectAll(t, newTS().psi(0, patSection(0, pairs...)).bytes(), DemuxOptions{Program: 2})
		pe := programErr(t, err)
		assert.Equal(t, []uint16{10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25}, pe.Listed)
		assert.True(t, pe.More)
		assert.Equal(t, "mpegts: demux: program 2 is not in the PAT "+
			"(it lists 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, …)", err.Error())
	})

	t.Run("exactly what the error holds", func(t *testing.T) {
		pairs := make([]uint16, 0, 32)
		for n := range uint16(16) {
			pairs = append(pairs, 10+n, 300+n)
		}
		_, _, err := selectAll(t, newTS().psi(0, patSection(0, pairs...)).bytes(), DemuxOptions{Program: 2})
		pe := programErr(t, err)
		assert.Len(t, pe.Listed, 16)
		assert.False(t, pe.More)
	})

	t.Run("two sections, a program in both", func(t *testing.T) {
		b := newTS().psi(0, patSectionN(0, 1, 1, 5, 500, 3, 300)).psi(0, patSectionN(0, 0, 1, 3, 300, 1, sPMT1))
		_, _, err := selectAll(t, b.bytes(), DemuxOptions{Program: 2})
		assert.Equal(t, &ProgramError{Program: 2, Listed: []uint16{1, 3, 5}}, programErr(t, err))
	})

	t.Run("only program 0", func(t *testing.T) {
		_, _, err := selectAll(t, newTS().psi(0, patSection(0, 0, 16)).bytes(), DemuxOptions{Program: 2})
		pe := programErr(t, err)
		assert.Empty(t, pe.Listed)
		assert.False(t, pe.More)
		assert.Equal(t, "mpegts: demux: program 2 is not in the PAT (it lists no program)", err.Error())
	})

	t.Run("a section for later use is not the PAT", func(t *testing.T) {
		next := patSection(0, 1, sPMT1)
		next[5] &^= 0x01 // current_next_indicator 0
		_, evs := selectEOF(t, newTS().psi(0, fixSectionCRC(next)).bytes(), DemuxOptions{Program: 2})
		assert.Empty(t, evs)
	})

	t.Run("a broken section is not held", func(t *testing.T) {
		// A program loop of 6 bytes: counted, and the PAT stays incomplete.
		bad := section(0x00, 1, 0, true, []byte{0, 1, 0xE0, sPMT1, 0, 3})
		d, evs := selectEOF(t, newTS().psi(0, bad).bytes(), DemuxOptions{Program: 2})
		assert.Empty(t, evs)
		assert.Equal(t, uint64(1), d.Stats().PSIErrors)
	})
}

func TestDemuxProgramErrorText(t *testing.T) {
	assert.Equal(t, "mpegts: demux: program 202 is not in the PAT (it lists 101, 303)",
		(&ProgramError{Program: 202, Listed: []uint16{101, 303}}).Error())
	assert.Equal(t, "mpegts: demux: program 202 is not in the PAT (it lists 1, 2, …)",
		(&ProgramError{Program: 202, Listed: []uint16{1, 2}, More: true}).Error())
	assert.Equal(t, "mpegts: demux: program 202 is not in the PAT (it lists no program)",
		(&ProgramError{Program: 202}).Error())
}

func TestDemuxProgramGone(t *testing.T) {
	b := newTS().psi(0, patSection(0, 1, sPMT1, 2, sPMT2))
	b.psi(sPMT2, pmtSection(2, 0, sVideo2, Stream{sVideo2, tH264}))
	b.pes(sVideo2, pesBytes(1, -1, payloadOf(300, 1), true), 0)
	// A PES of length 0 is pending when the PAT drops the program.
	b.pes(sVideo2, pesBytes(2, -1, payloadOf(300, 2), false), 0)
	b.psi(0, patSection(1, 1, sPMT1))
	// Not read any more.
	b.pes(sVideo2, pesBytes(3, -1, payloadOf(300, 3), true), 0)
	b.psi(0, patSection(2, 1, sPMT1, 2, sPMT2))

	d, evs, err := selectAll(t, b.bytes(), DemuxOptions{Program: 2})
	pe := programErr(t, err)
	assert.Equal(t, &ProgramError{Program: 2, Listed: []uint16{1}}, pe)
	require.Len(t, evs, 3)
	require.NotNil(t, evs[0].PMT)
	require.NotNil(t, evs[1].PES)
	require.NotNil(t, evs[2].PES, "the pending PES comes before the error")
	assert.Equal(t, int64(2), evs[2].PES.PTS)
	assert.Equal(t, payloadOf(300, 2), evs[2].PES.Data)
	_, again := d.Next()
	assert.Same(t, pe, programErr(t, again))
	assert.Zero(t, d.Stats().PESErrors)
	assert.Zero(t, d.Stats().LostPES)
}

func TestDemuxProgramGoneFromLaterSection(t *testing.T) {
	// Version 0 lists program 7 in section 1 of 2. Version 1 is one section
	// without it: section 1 of version 0 is not part of it.
	b := newTS().psi(0, patSectionN(0, 0, 1, 1, sPMT1)).psi(0, patSectionN(0, 1, 1, 7, sPMT2))
	b.psi(sPMT2, pmtSection(7, 0, sVideo2, Stream{sVideo2, tH264}))
	b.pes(sVideo2, pesBytes(1, -1, payloadOf(50, 1), true), 0)
	b.psi(0, patSectionN(1, 0, 0, 1, sPMT1, 4, 400))
	_, evs, err := selectAll(t, b.bytes(), DemuxOptions{Program: 7})
	assert.Equal(t, &ProgramError{Program: 7, Listed: []uint16{1, 4}}, programErr(t, err))
	assert.Equal(t, []uint16{sVideo2}, pesPIDs(evs))
}

func TestDemuxProgramShrinkingPAT(t *testing.T) {
	// Version 0 has two sections, program 7 in section 1. The PAT then
	// shrinks to one section under the same transport_stream_id and
	// version, without it: section 1 is no longer part of the PAT.
	b := newTS().psi(0, patSectionN(0, 0, 1, 1, sPMT1)).psi(0, patSectionN(0, 1, 1, 7, sPMT2, 9, 900))
	b.psi(sPMT2, pmtSection(7, 0, sVideo2, Stream{sVideo2, tH264}))
	b.pes(sVideo2, pesBytes(1, -1, payloadOf(50, 1), true), 0)
	b.psi(0, patSectionN(0, 0, 0, 1, sPMT1, 4, 400))
	b.pes(sVideo2, pesBytes(2, -1, payloadOf(50, 2), true), 0)
	_, evs, err := selectAll(t, b.bytes(), DemuxOptions{Program: 7})
	assert.Equal(t, &ProgramError{Program: 7, Listed: []uint16{1, 4}}, programErr(t, err),
		"the dropped section's programs are not listed")
	assert.Equal(t, []uint16{sVideo2}, pesPIDs(evs))
}

func TestDemuxProgramSameVersionDrops(t *testing.T) {
	// The PAT's content drops the program without a new version.
	b := newTS().psi(0, patSection(0, 1, sPMT1, 2, sPMT2))
	b.psi(sPMT2, pmtSection(2, 0, sVideo2, Stream{sVideo2, tH264}))
	b.pes(sVideo2, pesBytes(1, -1, payloadOf(50, 1), true), 0)
	b.psi(0, patSection(0, 1, sPMT1))
	b.pes(sVideo2, pesBytes(2, -1, payloadOf(50, 2), true), 0)
	_, evs, err := selectAll(t, b.bytes(), DemuxOptions{Program: 2})
	assert.Equal(t, &ProgramError{Program: 2, Listed: []uint16{1}}, programErr(t, err))
	assert.Equal(t, []uint16{sVideo2}, pesPIDs(evs))
}

func TestDemuxProgramsShareAPMTPID(t *testing.T) {
	// Both programs' PMT sections are carried on one PID.
	b := newTS().psi(0, patSection(0, 1, sPMT1, 2, sPMT1))
	for i := range 3 {
		b.psi(sPMT1, pmtSection(1, 0, sVideo1, Stream{sVideo1, tH264}),
			pmtSection(2, 0, sVideo2, Stream{sVideo2, tH264}))
		b.pes(sVideo1, pesBytes(int64(i), -1, payloadOf(50, 1), true), 0)
		b.pes(sVideo2, pesBytes(int64(i), -1, payloadOf(50, 2), true), 0)
	}
	for program, video := range map[uint16]uint16{1: sVideo1, 2: sVideo2} {
		d, evs := selectEOF(t, b.bytes(), DemuxOptions{Program: program})
		pmts := pmtsOf(evs)
		require.Len(t, pmts, 1, "program %d", program)
		assert.Equal(t, program, pmts[0].Program)
		assert.Equal(t, uint16(sPMT1), pmts[0].PID)
		assert.Equal(t, []Stream{{video, tH264}}, pmts[0].Streams)
		assert.Equal(t, []uint16{video, video, video}, pesPIDs(evs), "program %d", program)
		assert.Zero(t, d.Stats().PSIErrors)
		assert.Zero(t, d.Stats().CCErrors)
	}
}

func TestDemuxPIDsInLaterPMT(t *testing.T) {
	// The kept PID is a stream only from the PMT's second version on.
	const a2 = 258
	b := newTS().psi(0, patSection(0, 1, sPMT1))
	b.psi(sPMT1, pmtSection(1, 0, sVideo1, Stream{sVideo1, tH264}))
	b.pes(a2, pesBytes(1, -1, payloadOf(50, 1), true), 0) // not a stream yet
	d := NewDemuxWithOptions(bytes.NewReader(b.bytes()), DemuxOptions{PIDs: []uint16{a2}})
	ev, err := d.Next()
	require.NoError(t, err)
	require.NotNil(t, ev.PMT)
	assert.Empty(t, ev.PMT.Streams)
	assert.Equal(t, []uint16{a2}, d.AbsentPIDs())

	b.psi(sPMT1, pmtSection(1, 1, sVideo1, Stream{sVideo1, tH264}, Stream{a2, tAAC}))
	b.pes(sVideo1, pesBytes(2, -1, payloadOf(50, 2), true), 0)
	b.pes(a2, pesBytes(3, -1, payloadOf(50, 3), true), 0)
	d, evs := selectEOF(t, b.bytes(), DemuxOptions{PIDs: []uint16{a2}})
	pmts := pmtsOf(evs)
	require.Len(t, pmts, 2)
	assert.Empty(t, pmts[0].Streams)
	assert.Equal(t, []Stream{{a2, tAAC}}, pmts[1].Streams)
	require.Equal(t, []uint16{a2}, pesPIDs(evs))
	assert.Equal(t, int64(3), evs[2].PES.PTS)
	assert.Nil(t, d.AbsentPIDs())
	assert.Zero(t, d.Stats().CCErrors)
	assert.Zero(t, d.Stats().LostPES)
}

func TestDemuxProgramMovesPMT(t *testing.T) {
	const moved = 201
	pmt := func() []byte { return pmtSection(2, 0, sVideo2, Stream{sVideo2, tH264}) }
	b := newTS().psi(0, patSection(0, 1, sPMT1, 2, sPMT2))
	b.psi(sPMT2, pmt())
	b.pes(sVideo2, pesBytes(1, -1, payloadOf(50, 1), true), 0)
	// The same version on the same PMT PID changes nothing.
	b.psi(0, patSection(0, 1, sPMT1, 2, sPMT2)).psi(sPMT2, pmt())
	// A new version that keeps the PMT PID changes nothing either.
	b.psi(0, patSection(1, 2, sPMT2, 1, sPMT1)).psi(sPMT2, pmt())
	b.pes(sVideo2, pesBytes(2, -1, payloadOf(50, 2), true), 0)
	// A new version moves the program's PMT.
	b.psi(0, patSection(2, 1, sPMT1, 2, moved))
	b.psi(sPMT2, pmtSection(2, 1, sVideo1, Stream{sVideo1, tH264})) // the old PID: ignored
	b.psi(moved, pmt())
	b.pes(sVideo2, pesBytes(3, -1, payloadOf(50, 3), true), 0)

	d, evs := selectEOF(t, b.bytes(), DemuxOptions{Program: 2})
	pmts := pmtsOf(evs)
	require.Len(t, pmts, 2)
	assert.Equal(t, uint16(sPMT2), pmts[0].PID)
	assert.Equal(t, uint16(moved), pmts[1].PID, "the same PMT on a new PID is an event again")
	assert.Equal(t, pmts[0].Streams, pmts[1].Streams)
	require.Len(t, evs, 5)
	for i, at := range []int{1, 2, 4} {
		require.NotNil(t, evs[at].PES)
		assert.Equal(t, int64(i+1), evs[at].PES.PTS)
	}
	assert.NotNil(t, evs[3].PMT)
	assert.Zero(t, d.Stats().PSIErrors)
	assert.Zero(t, d.Stats().CCErrors)
}

func TestDemuxProgramSameVersionRepeat(t *testing.T) {
	b := newTS()
	for i := range 50 {
		b.psi(0, patSection(0, 0, 16, 1, sPMT1, 2, sPMT2))
		b.psi(sPMT2, pmtSection(2, 0, sVideo2, Stream{sVideo2, tH264}))
		b.pes(sVideo2, pesBytes(int64(i), -1, payloadOf(50, byte(i)), true), 0)
	}
	d, evs := selectEOF(t, b.bytes(), DemuxOptions{Program: 2})
	assert.Len(t, pmtsOf(evs), 1)
	assert.Len(t, pesPIDs(evs), 50)
	assert.Zero(t, d.Stats().PSIErrors)
	assert.Zero(t, d.Stats().CCErrors)
}

func TestDemuxOtherProgramsCostNothing(t *testing.T) {
	const audio1 = 257
	b := newTS().psi(0, patSection(0, 1, sPMT1, 2, sPMT2))
	b.psi(sPMT1, pmtSection(1, 0, sVideo1, Stream{sVideo1, tH264}, Stream{audio1, tAAC}))
	b.psi(sPMT2, pmtSection(2, 0, sVideo2, Stream{sVideo2, tH264}))
	b.pes(sVideo2, pesBytes(1, -1, payloadOf(300, 1), true), 0)
	// Program 1: continuity gaps on its PMT and on both streams, a PES
	// start that is no PES, and a 2 MiB PES, over this demux's bounds.
	b.raw(buildPacket(sPMT1, 9, true, nil, append([]byte{0}, pmtSection(1, 1, sVideo1, Stream{sVideo1, tH264})...)))
	b.raw(esPacket(sVideo1, 7, true, 0, pesBytes(1, -1, payloadOf(100, 1), true)))
	b.raw(esPacket(sVideo1, 3, false, 0, payloadOf(184, 2)))
	b.raw(esPacket(audio1, 12, true, 0, payloadOf(184, 3)))
	b.raw(esPacket(audio1, 2, false, 0, payloadOf(184, 4)))
	b.pes(sVideo1, pesBytes(2, -1, payloadOf(2<<20, 5), false), 0)
	b.pes(sVideo2, pesBytes(2, -1, payloadOf(300, 2), true), 0)

	d, evs := selectEOF(t, b.bytes(), DemuxOptions{Program: 2, MaxPES: 1 << 20, MaxTotal: 1 << 20})
	assert.Len(t, pmtsOf(evs), 1)
	assert.Equal(t, []uint16{sVideo2, sVideo2}, pesPIDs(evs), "no PES of program 1")
	st := d.Stats()
	assert.Zero(t, st.CCErrors)
	assert.Zero(t, st.LostPES)
	assert.Zero(t, st.PESErrors)
	assert.Zero(t, st.PSIErrors)

	// The same stream read as program 1 does pay for them.
	d, _ = selectEOF(t, b.bytes(), DemuxOptions{Program: 1, MaxPES: 1 << 20, MaxTotal: 1 << 20})
	assert.NotZero(t, d.Stats().CCErrors)
	assert.NotZero(t, d.Stats().LostPES)
}

func TestDemuxPIDsKeep(t *testing.T) {
	const a1, a2 = 257, 258
	b := newTS().psi(0, patSection(0, 1, sPMT1))
	b.psi(sPMT1, pmtSection(1, 0, sVideo1, Stream{sVideo1, tH264}, Stream{a1, tAAC}, Stream{a2, tAAC}))
	b.pes(sVideo1, pesBytes(1, -1, payloadOf(300, 1), true), 0)
	b.pes(a1, pesBytes(1, -1, payloadOf(300, 2), true), 0)
	b.pes(a2, pesBytes(1, -1, payloadOf(300, 3), true), 0)
	// The dropped streams are not tracked: gaps and a broken PES on them
	// count nothing.
	b.raw(esPacket(sVideo1, 9, true, 0, payloadOf(184, 4)))
	b.raw(esPacket(a1, 9, false, 0, payloadOf(184, 5)))
	// The same version, another type on a dropped stream: no event.
	b.psi(sPMT1, pmtSection(1, 0, sVideo1, Stream{sVideo1, tH264}, Stream{a1, 0x03}, Stream{a2, tAAC}))
	b.pes(a2, pesBytes(2, -1, payloadOf(300, 6), true), 0)
	data := b.bytes()

	d, evs := selectEOF(t, data, DemuxOptions{PIDs: []uint16{0, sPMT1, a2}})
	pmts := pmtsOf(evs)
	require.Len(t, pmts, 1)
	assert.Equal(t, []Stream{{a2, tAAC}}, pmts[0].Streams)
	assert.Equal(t, uint16(sVideo1), pmts[0].PCRPID, "the PCR PID is the PMT's, kept or not")
	assert.Equal(t, []uint16{a2, a2}, pesPIDs(evs))
	assert.Equal(t, []uint16{0, sPMT1}, d.AbsentPIDs())
	st := d.Stats()
	assert.Zero(t, st.CCErrors)
	assert.Zero(t, st.LostPES)
	assert.Zero(t, st.PESErrors)

	// A new version is an event, as without the list.
	b.psi(sPMT1, pmtSection(1, 1, sVideo1, Stream{sVideo1, tH264}, Stream{a1, 0x03}, Stream{a2, tAAC}))
	b.pes(a2, pesBytes(3, -1, payloadOf(300, 7), true), 0)
	// A PMT that drops the kept stream: an event with no stream, and the
	// PID is absent.
	b.psi(sPMT1, pmtSection(1, 2, sVideo1, Stream{sVideo1, tH264}, Stream{a1, tAAC}))
	b.pes(a2, pesBytes(4, -1, payloadOf(300, 8), true), 0)
	d, evs = selectEOF(t, b.bytes(), DemuxOptions{PIDs: []uint16{0, sPMT1, a2}})
	pmts = pmtsOf(evs)
	require.Len(t, pmts, 3)
	assert.Equal(t, []Stream{{a2, tAAC}}, pmts[1].Streams)
	assert.Equal(t, uint8(1), pmts[1].Version)
	assert.Empty(t, pmts[2].Streams)
	assert.Equal(t, []uint16{a2, a2, a2}, pesPIDs(evs))
	assert.Equal(t, []uint16{0, sPMT1, a2}, d.AbsentPIDs())

	// Order and repeats of the list do not matter, the caller's slice is
	// not kept, and the result is the caller's to change.
	list := []uint16{a2, sVideo1, 9, a2, 3}
	d = NewDemuxWithOptions(bytes.NewReader(data), DemuxOptions{PIDs: list})
	assert.Nil(t, d.AbsentPIDs(), "nil before the first PMT")
	list[0], list[1] = 1, 1
	ev, err := d.Next()
	require.NoError(t, err)
	require.NotNil(t, ev.PMT)
	assert.Equal(t, []Stream{{sVideo1, tH264}, {a2, tAAC}}, ev.PMT.Streams)
	got := d.AbsentPIDs()
	assert.Equal(t, []uint16{3, 9}, got)
	got[0] = 77
	assert.Equal(t, []uint16{3, 9}, d.AbsentPIDs())

	// Every listed PID is a stream of the PMT: nothing is absent.
	d, _ = selectEOF(t, data, DemuxOptions{PIDs: []uint16{a1, a2}})
	assert.Nil(t, d.AbsentPIDs())
}

func TestDemuxPIDsNone(t *testing.T) {
	d, evs := selectEOF(t, twoPrograms().bytes(), DemuxOptions{PIDs: []uint16{999}})
	require.Len(t, evs, 1)
	require.NotNil(t, evs[0].PMT)
	assert.Equal(t, uint16(1), evs[0].PMT.Program)
	assert.Empty(t, evs[0].PMT.Streams)
	assert.Equal(t, []uint16{999}, d.AbsentPIDs())

	// A PID of another program selects nothing.
	d, evs = selectEOF(t, twoPrograms().bytes(), DemuxOptions{Program: 1, PIDs: []uint16{sVideo2}})
	require.Len(t, evs, 1)
	assert.Empty(t, evs[0].PMT.Streams)
	assert.Equal(t, []uint16{sVideo2}, d.AbsentPIDs())
}

func TestDemuxPIDsAfterProgramMoves(t *testing.T) {
	// The list is judged against the PMT in use: after the program moves
	// to another PMT PID nothing is known until that PMT comes.
	b := newTS().psi(0, patSection(0, 2, sPMT2))
	b.psi(sPMT2, pmtSection(2, 0, sVideo2, Stream{sVideo2, tH264}))
	b.psi(0, patSection(1, 2, 201))
	d := NewDemuxWithOptions(bytes.NewReader(b.bytes()), DemuxOptions{Program: 2, PIDs: []uint16{sVideo2, 77}})
	ev, err := d.Next()
	require.NoError(t, err)
	require.NotNil(t, ev.PMT)
	assert.Equal(t, []uint16{77}, d.AbsentPIDs())
	_, err = d.Next()
	require.ErrorIs(t, err, io.EOF)
	assert.Nil(t, d.AbsentPIDs())
}

func TestDemuxSharedPID(t *testing.T) {
	const shared = 300
	b := newTS().psi(0, patSection(0, 1, sPMT1, 2, sPMT2))
	b.psi(sPMT1, pmtSection(1, 0, sVideo1, Stream{sVideo1, tH264}, Stream{shared, tAAC}))
	b.psi(sPMT2, pmtSection(2, 0, sVideo2, Stream{sVideo2, tH264}, Stream{shared, tAAC}))
	for i := range 3 {
		b.pes(sVideo1, pesBytes(int64(i), -1, payloadOf(50, 1), true), 0)
		b.pes(sVideo2, pesBytes(int64(i), -1, payloadOf(50, 2), true), 0)
		b.pes(shared, pesBytes(int64(i), -1, payloadOf(50, 3), true), 0)
	}
	for program, video := range map[uint16]uint16{1: sVideo1, 2: sVideo2} {
		d, evs := selectEOF(t, b.bytes(), DemuxOptions{Program: program})
		assert.Equal(t, []uint16{video, shared, video, shared, video, shared}, pesPIDs(evs), "program %d", program)
		assert.Zero(t, d.Stats().CCErrors)
	}
}

// esOf returns, per stream_type of the first PMT, the PES payloads of the
// events: one entry per video PES, and the audio PES joined (a remux may
// group ADTS frames into PES differently).
func esOf(t *testing.T, evs []Event) (pmt *PMT, video [][]byte, audio []byte) {
	t.Helper()
	pmts := pmtsOf(evs)
	require.Len(t, pmts, 1)
	types := map[uint16]uint8{}
	for _, s := range pmts[0].Streams {
		types[s.PID] = s.Type
	}
	for _, e := range evs {
		if e.PES == nil {
			continue
		}
		switch types[e.PES.PID] {
		case tH264:
			video = append(video, e.PES.Data)
		case tAAC:
			audio = append(audio, e.PES.Data...)
		default:
			t.Fatalf("a PES on PID %d, which the PMT does not list", e.PES.PID)
		}
	}
	return pmts[0], video, audio
}

func TestDemuxFixturePrograms(t *testing.T) {
	data := readFixture(t, "mpts_2prog.ts")
	type result struct {
		pmt   *PMT
		video [][]byte
		audio []byte
	}
	demux := func(name string, opt DemuxOptions) result {
		d, evs := selectEOF(t, readFixture(t, name), opt)
		st := d.Stats()
		assert.Zero(t, st.CCErrors, name)
		assert.Zero(t, st.PSIErrors, name)
		assert.Zero(t, st.PESErrors, name)
		assert.Zero(t, st.LostPES, name)
		var r result
		r.pmt, r.video, r.audio = esOf(t, evs)
		return r
	}
	p101 := demux("mpts_2prog.ts", DemuxOptions{Program: 101})
	p202 := demux("mpts_2prog.ts", DemuxOptions{Program: 202})
	first := demux("mpts_2prog.ts", DemuxOptions{})

	// The PIDs are the ones ffprobe prints (testdata/fixtures/README.md).
	assert.Equal(t, uint16(101), p101.pmt.Program)
	assert.Equal(t, uint16(4096), p101.pmt.PID)
	assert.Equal(t, uint16(256), p101.pmt.PCRPID)
	assert.Equal(t, []Stream{{256, tH264}, {257, tAAC}}, p101.pmt.Streams)
	assert.Equal(t, uint16(202), p202.pmt.Program)
	assert.Equal(t, uint16(4097), p202.pmt.PID)
	assert.Equal(t, uint16(258), p202.pmt.PCRPID)
	assert.Equal(t, []Stream{{258, tH264}, {259, tAAC}}, p202.pmt.Streams)
	assert.Equal(t, p101, first, "program 0 is the first program, 101")

	// Each program is its source clip: every video PES, and the audio
	// bytes. The two programs differ in both.
	one := demux("h264_aac.ts", DemuxOptions{})
	two := demux("h264_640_tone.ts", DemuxOptions{})
	assert.Len(t, p101.video, 150)
	assert.Len(t, p202.video, 150)
	assert.True(t, slices.EqualFunc(one.video, p101.video, bytes.Equal), "program 101's video is h264_aac.ts's")
	assert.True(t, bytes.Equal(one.audio, p101.audio), "program 101's audio is h264_aac.ts's")
	assert.True(t, slices.EqualFunc(two.video, p202.video, bytes.Equal), "program 202's video is h264_640_tone.ts's")
	assert.True(t, bytes.Equal(two.audio, p202.audio), "program 202's audio is h264_640_tone.ts's")
	assert.False(t, bytes.Equal(p101.audio, p202.audio), "the programs' audio differs")
	assert.False(t, slices.EqualFunc(p101.video, p202.video, bytes.Equal), "the programs' video differs")
	n1, err := ParseADTS(p101.audio)
	require.NoError(t, err)
	n2, err := ParseADTS(p202.audio)
	require.NoError(t, err)
	assert.Len(t, n1, 283)
	assert.Len(t, n2, 260)

	// One stream of one program.
	d, evs := selectEOF(t, data, DemuxOptions{Program: 202, PIDs: []uint16{259, 4097, 256}})
	pmt, video, audio := esOf(t, evs)
	assert.Equal(t, []Stream{{259, tAAC}}, pmt.Streams)
	assert.Empty(t, video)
	assert.True(t, bytes.Equal(two.audio, audio))
	assert.Equal(t, []uint16{256, 4097}, d.AbsentPIDs())

	// A program the fixture lacks.
	_, _, err = selectAll(t, data, DemuxOptions{Program: 7})
	require.EqualError(t, err, "mpegts: demux: program 7 is not in the PAT (it lists 101, 202)")
}

func FuzzDemuxSelect(f *testing.F) {
	f.Add(twoPrograms().bytes(), uint16(2), uint16(sVideo2))
	f.Add(twoPrograms().bytes(), uint16(3), uint16(0xFFFF))
	f.Add(newTS().psi(0, patSectionN(0, 1, 1, 7, sPMT2)).psi(0, patSectionN(1, 0, 0, 1, sPMT1)).bytes(), uint16(7), uint16(0))
	f.Add(newTS().base().pes(tVideo, pesBytes(1, 2, payloadOf(300, 1), false), 0x40).bytes(), uint16(1), uint16(tVideo))
	f.Fuzz(func(t *testing.T, data []byte, program, pid uint16) {
		opt := DemuxOptions{Program: program}
		if pid <= 0x1FFF {
			opt.PIDs = []uint16{pid}
		}
		d := NewDemuxWithOptions(bytes.NewReader(data), opt)
		var last *PMT
		for i := 0; i < 100_000; i++ {
			ev, err := d.Next()
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				var pe *ProgramError
				if !errors.As(err, &pe) || pe.Program != program || program == 0 || len(pe.Listed) > 16 ||
					!slices.IsSorted(pe.Listed) || slices.Contains(pe.Listed, program) {
					t.Fatalf("unexpected error %#v", err)
				}
				for range 3 {
					if _, again := d.Next(); again != err { //nolint:errorlint // the same value, not one like it
						t.Fatalf("after %v, Next returned %v", err, again)
					}
				}
				return
			}
			switch {
			case ev.PMT != nil:
				last = ev.PMT
				if program != 0 && last.Program != program {
					t.Fatalf("a PMT of program %d, want %d", last.Program, program)
				}
				for _, s := range last.Streams {
					if opt.PIDs != nil && s.PID != pid {
						t.Fatalf("the PMT lists PID %d, kept is %d", s.PID, pid)
					}
				}
			case ev.PES != nil:
				if last == nil || !slices.ContainsFunc(last.Streams, func(s Stream) bool { return s.PID == ev.PES.PID }) {
					t.Fatalf("a PES on PID %d, which the last PMT event does not list", ev.PES.PID)
				}
			default:
				t.Fatal("an empty event")
			}
		}
		t.Fatal("demux does not terminate")
	})
}
