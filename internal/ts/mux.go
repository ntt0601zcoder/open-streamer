package ts

import (
	"errors"
	"fmt"
	"io"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/pkg/mpegts"
)

const (
	// firstPID is the PID of track 0; track i is on firstPID + i.
	firstPID = 256
	// timeOffset is added to every stream time before it is written (1.4 s),
	// so that a decoder never sees a negative DTS at a stream start.
	timeOffset = 126000
	// pcrOffset is added to the stream DTS to get the PCR. The PCR therefore
	// runs timeOffset − pcrOffset (0.7 s) behind the written DTS, which is
	// the decoder's buffer: raising pcrOffset shortens it.
	pcrOffset = 63000
	// tableInterval is the longest span without tables when the PCR PID is
	// audio.
	tableInterval = 9000
	// pcrFill is how far, in stream time, a frame of another track may run
	// past the last PCR before the PCR PID gets a PCR-only packet (40 ms,
	// DVB's recommended PCR interval): the PCR keeps flowing while the PCR
	// PID's own track is silent (ruling R-F2).
	pcrFill  = 3600
	ts33Mask = 1<<33 - 1
)

var (
	// startCode precedes every NAL unit.
	startCode = []byte{0, 0, 0, 1}
	// audH264 and audH265 are access unit delimiters allowing any slice type.
	audH264 = []byte{0x09, 0xF0}
	audH265 = []byte{0x46, 0x01, 0x50}
)

// Muxer writes media frames as an MPEG-TS stream with one program. It is not
// safe for concurrent use.
type Muxer struct {
	w      *mpegts.Writer
	tracks []*media.TrackConfig
	pcrPID uint16

	// havePCR is set once a PCR was written in the current time base;
	// lastPCR is that PCR, in stream time plus pcrOffset, not wrapped.
	havePCR bool
	lastPCR int64

	// haveTables is set once tables were written for the current track set;
	// lastTables is the DTS of the PCR PID frame they preceded.
	haveTables bool
	lastTables int64
	// explicit is set by WriteTables: the next PCR PID frame gets no
	// automatic tables and its DTS becomes lastTables.
	explicit bool
	// setsDue marks, by track, video tracks whose next frame carries the
	// parameter sets although it is not a keyframe: set by WriteTables.
	setsDue map[int]bool
	// discDue marks, by track, tracks whose next packet carries the
	// discontinuity_indicator: set by MarkDiscontinuity.
	discDue map[int]bool
	buf     []byte
}

// NewMuxer returns a Muxer writing to w. tracks is indexed by Frame.Track; a
// nil entry is a track that is not in the output.
func NewMuxer(w io.Writer, tracks []*media.TrackConfig) (*Muxer, error) {
	if w == nil {
		return nil, errors.New("ts: mux: nil writer")
	}
	m := &Muxer{w: mpegts.NewWriter(w)}
	if err := m.SetTracks(tracks); err != nil {
		return nil, err
	}
	return m, nil
}

// SetOutput redirects later output to w. Continuity counters continue.
func (m *Muxer) SetOutput(w io.Writer) { m.w.SetOutput(w) }

// SetTracks replaces the track list. Indexes present before and after keep
// their PID and continuity counter; a kept index whose codec changed gets the
// new stream type. The PCR PID is chosen again; the PCR goes on in the same
// time base. Nothing changes on error.
func (m *Muxer) SetTracks(tracks []*media.TrackConfig) error {
	pmt, err := buildProgram(tracks)
	if err != nil {
		return err
	}
	if err := m.w.SetProgram(pmt); err != nil {
		return fmt.Errorf("ts: mux: %w", err)
	}
	m.tracks = append([]*media.TrackConfig(nil), tracks...)
	m.pcrPID = pmt.PCRPID
	m.haveTables, m.explicit = false, false
	clear(m.setsDue)
	for i := range m.discDue {
		if i >= len(tracks) || tracks[i] == nil {
			delete(m.discDue, i)
		}
	}
	return nil
}

// MarkDiscontinuity sets the discontinuity_indicator on the next packet of
// every track configured now, for output that resumes after a gap: each
// track's next PES signals that its timestamps jump and, on the PCR PID, that
// the PCR starts a new time base (ISO/IEC 13818-1 2.4.3.5). Tables are not
// marked; their continuity counters never jump. A track kept by SetTracks
// stays marked until its next frame. The next PCR is the first of the new
// time base, which need not follow the last one.
func (m *Muxer) MarkDiscontinuity() {
	m.havePCR = false
	if m.discDue == nil {
		m.discDue = map[int]bool{}
	}
	for i, tc := range m.tracks {
		if tc != nil {
			m.discDue[i] = true
		}
	}
}

func streamType(c media.Codec) (uint8, bool) {
	switch c {
	case media.CodecH264:
		return typeH264, true
	case media.CodecH265:
		return typeH265, true
	case media.CodecAAC:
		return typeAAC, true
	default:
		return 0, false
	}
}

func buildProgram(tracks []*media.TrackConfig) (mpegts.PMT, error) {
	var pmt mpegts.PMT
	for i, c := range tracks {
		if c == nil {
			continue
		}
		typ, ok := streamType(c.Codec)
		if !ok {
			return pmt, fmt.Errorf("ts: mux: track %d: unsupported codec %d", i, c.Codec)
		}
		pid := uint16(firstPID + i)
		pmt.Streams = append(pmt.Streams, mpegts.Stream{PID: pid, Type: typ})
		if pmt.PCRPID == 0 && c.Codec.Kind() == media.KindVideo {
			pmt.PCRPID = pid
		}
	}
	if len(pmt.Streams) == 0 {
		return pmt, errors.New("ts: mux: no tracks")
	}
	if pmt.PCRPID == 0 {
		pmt.PCRPID = pmt.Streams[0].PID
	}
	return pmt, nil
}

// WriteTables writes the PAT and PMT now. The next frame on the PCR PID gets
// no automatic tables, and the next frame of every video track carries its
// parameter sets even when it is not a keyframe, so output that starts here
// is self-describing.
func (m *Muxer) WriteTables() error {
	if err := m.w.WriteTables(); err != nil {
		return fmt.Errorf("ts: mux: %w", err)
	}
	m.explicit = true
	if m.setsDue == nil {
		m.setsDue = map[int]bool{}
	}
	for i, tc := range m.tracks {
		if tc != nil && tc.Codec.Kind() == media.KindVideo {
			m.setsDue[i] = true
		}
	}
	return nil
}

// WriteFrame writes f as one PES packet, preceded by tables where the PCR PID
// rules call for them. f.PTS and f.DTS must be stream times; the muxer adds
// the 1.4 s offset.
//
// The PCR (ruling R-F2) is the PCR PID frame's DTS plus pcrOffset, so it runs
// 0.7 s behind the written DTS. A frame of another track whose DTS plus
// pcrOffset is pcrFill or more past the last PCR, as when the PCR PID's track
// is silent (an A/V to audio-only failover), is preceded by a PCR-only packet
// on the PCR PID carrying that value: the PCR then follows the tracks that
// flow, at least every 100 ms for frames in DTS order up to 60 ms apart, and
// the PMT stays as it is. PCRs never decrease within a time base: a PCR PID frame whose own
// PCR is below the last one, by less than the 0.7 s lead, carries the last
// one again; one further below starts again from its own value.
func (m *Muxer) WriteFrame(f media.Frame) error {
	if f.Track < 0 || f.Track >= len(m.tracks) || m.tracks[f.Track] == nil {
		return fmt.Errorf("ts: mux: track %d is not configured", f.Track)
	}
	tc := m.tracks[f.Track]
	if f.Config != nil && f.Config.Codec != tc.Codec {
		return fmt.Errorf("ts: mux: track %d is %s, frame is %s", f.Track, tc.Codec, f.Config.Codec)
	}
	var err error
	if tc.Codec.Kind() == media.KindVideo {
		err = m.buildVideo(tc, f)
	} else {
		err = m.buildAudio(tc, f)
	}
	if err != nil {
		return err
	}

	pid := uint16(firstPID + f.Track)
	video := tc.Codec.Kind() == media.KindVideo
	opt := mpegts.PESOptions{
		PTS:           (f.PTS + timeOffset) & ts33Mask,
		DTS:           (f.DTS + timeOffset) & ts33Mask,
		HasDTS:        video && f.DTS != f.PTS,
		RandomAccess:  f.Key && video,
		PCR:           -1,
		Video:         video,
		Discontinuity: m.discDue[f.Track],
	}
	if pid == m.pcrPID {
		opt.PCR = m.framePCR(f.DTS) & ts33Mask
		if m.needTables(f, video) {
			if err := m.w.WriteTables(); err != nil {
				return fmt.Errorf("ts: mux: %w", err)
			}
			m.haveTables, m.lastTables = true, f.DTS
		}
	} else if err := m.fillPCR(f.DTS); err != nil {
		return err
	}
	if err := m.w.WritePES(pid, m.buf, opt); err != nil {
		return fmt.Errorf("ts: mux: %w", err)
	}
	delete(m.discDue, f.Track)
	return nil
}

// framePCR returns the PCR of a PCR PID frame of DTS dts and records it.
func (m *Muxer) framePCR(dts int64) int64 {
	pcr := dts + pcrOffset
	if m.havePCR && pcr < m.lastPCR && m.lastPCR-pcr < timeOffset-pcrOffset {
		pcr = m.lastPCR
	}
	m.havePCR, m.lastPCR = true, pcr
	return pcr
}

// fillPCR writes a PCR-only packet on the PCR PID before a frame of another
// track, of DTS dts, when its PCR would be pcrFill or more past the last one,
// or when the time base has none yet. The packet carries the PCR PID track's
// pending discontinuity_indicator: it starts the new time base.
func (m *Muxer) fillPCR(dts int64) error {
	pcr := dts + pcrOffset
	if m.havePCR && pcr-m.lastPCR < pcrFill {
		return nil
	}
	track := int(m.pcrPID) - firstPID
	if err := m.w.WritePCR(m.pcrPID, pcr&ts33Mask, m.discDue[track]); err != nil {
		return fmt.Errorf("ts: mux: %w", err)
	}
	delete(m.discDue, track)
	m.havePCR, m.lastPCR = true, pcr
	return nil
}

// needTables applies the table rules to a frame on the PCR PID.
func (m *Muxer) needTables(f media.Frame, video bool) bool {
	if m.explicit {
		m.explicit, m.haveTables, m.lastTables = false, true, f.DTS
		return false
	}
	if video {
		return f.Key
	}
	return !m.haveTables || f.DTS-m.lastTables >= tableInterval
}

// buildVideo fills m.buf with the Annex-B access unit of f: parameter sets
// first for a keyframe (from its own config) or for the track's first frame
// after WriteTables (from its config, else the track's).
func (m *Muxer) buildVideo(tc *media.TrackConfig, f media.Frame) error {
	if len(f.Data) == 0 {
		return errors.New("ts: mux: video frame has no data")
	}
	b := append(m.buf[:0], startCode...)
	if tc.Codec == media.CodecH265 {
		b = append(b, audH265...)
	} else {
		b = append(b, audH264...)
	}
	cfg := f.Config
	if f.Key && cfg == nil {
		return errors.New("ts: mux: keyframe without config")
	}
	if cfg == nil {
		cfg = tc
	}
	if f.Key || m.setsDue[f.Track] {
		delete(m.setsDue, f.Track)
		for _, sets := range [][][]byte{cfg.VPS, cfg.SPS, cfg.PPS} {
			for _, n := range sets {
				b = append(append(b, startCode...), n...)
			}
		}
	}
	for _, n := range f.Data {
		b = append(append(b, startCode...), n...)
	}
	m.buf = b
	return nil
}

// buildAudio fills m.buf with one ADTS frame.
func (m *Muxer) buildAudio(tc *media.TrackConfig, f media.Frame) error {
	if len(f.Data) != 1 {
		return fmt.Errorf("ts: mux: audio frame has %d data elements, want 1", len(f.Data))
	}
	cfg := tc
	if f.Config != nil {
		cfg = f.Config
	}
	b, err := mpegts.AppendADTS(m.buf[:0], cfg.ASC, f.Data[0])
	if err != nil {
		return fmt.Errorf("ts: mux: %w", err)
	}
	m.buf = b
	return nil
}
