package ts

import (
	"errors"
	"fmt"
	"io"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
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
	// pcrFill is how far a frame of another track may run past the last
	// PCR before the PCR PID gets a PCR-only packet (40 ms, DVB's
	// recommended PCR interval): the PCR keeps flowing while the PCR PID's
	// own track is silent (ruling R-F2).
	pcrFill = 3600
	// pcrMaxStep is the longest step from one PCR to the next that the
	// muxer makes by itself (100 ms, ISO/IEC 13818-1 2.7.2's PCR
	// interval); pcrMaxLag is how far a PCR PID frame's PCR may then stay
	// below its own value (0.3 s: with the 0.7 s lead, the 1 s decoder
	// delay bound of 2.4.2.6).
	pcrMaxStep = 9000
	pcrMaxLag  = 27000
	ts33Mask   = 1<<33 - 1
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
	// ownPCR is set when lastPCR came with a PCR PID frame, of DTS ownDTS,
	// rather than in a PCR-only packet.
	ownPCR bool
	ownDTS int64
	// ownGap is the DTS step from the PCR PID frame before that one to it
	// when no PCR-only packet came between them, else 0.
	ownGap int64
	// pcrRefs maps each other track to its reference for PCR-only
	// packets: its first frame's DTS since the last PCR PID frame, or since
	// the time base began, and the PCR then; and its largest DTS since.
	pcrRefs map[int]pcrRef
	// prevDTS maps each other track to its last frame's DTS in the current
	// time base: a DTS more than the 0.7 s lead below it starts a new one.
	prevDTS map[int]int64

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
	// leftOut counts the frames of tracks the stream cannot carry (see
	// Carries), dropped by WriteFrame.
	leftOut uint64
	buf     []byte
}

// pcrRef pairs a frame's DTS with the PCR in force when it was written; top
// is the largest DTS of its track since.
type pcrRef struct{ dts, pcr, top int64 }

// NewMuxer returns a Muxer writing to w. tracks is indexed by Frame.Track; a
// nil entry is a track that is not in the output. A track whose codec the
// stream cannot carry (see Carries) is left out of the PMT, and its frames
// are dropped and counted (LeftOut); NewMuxer fails only when no track is
// left.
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
// new stream type. A track the stream cannot carry is left out, as in
// NewMuxer. The PCR PID is chosen again; the PCR goes on in the same time
// base. Nothing changes on error.
func (m *Muxer) SetTracks(tracks []*media.TrackConfig) error {
	pmt, err := buildProgram(tracks)
	if err != nil {
		return err
	}
	if err := m.w.SetProgram(pmt); err != nil {
		return fmt.Errorf("ts: mux: %w", err)
	}
	m.tracks = append([]*media.TrackConfig(nil), tracks...)
	if pmt.PCRPID != m.pcrPID {
		m.ownPCR = false // the last PCR PID frame was on another PID
	}
	m.pcrPID = pmt.PCRPID
	for i := range m.pcrRefs {
		if i >= len(tracks) || tracks[i] == nil {
			delete(m.pcrRefs, i)
		}
	}
	for i := range m.prevDTS {
		if i >= len(tracks) || tracks[i] == nil {
			delete(m.prevDTS, i)
		}
	}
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
		if tc != nil && Carries(tc.Codec) {
			m.discDue[i] = true
		}
	}
}

// LeftOut returns how many frames WriteFrame dropped because their track's
// codec is one the stream cannot carry.
func (m *Muxer) LeftOut() uint64 { return m.leftOut }

// Carries reports whether an MPEG-TS stream of this muxer can carry c:
// H.264, H.265 and AAC.
func Carries(c media.Codec) bool {
	_, ok := streamType(c)
	return ok
}

func streamType(c media.Codec) (uint8, bool) {
	switch c {
	case media.CodecH264:
		return typeH264, true
	case media.CodecH265:
		return typeH265, true
	case media.CodecAAC:
		return typeAAC, true
	case media.CodecAV1:
		return 0, false // no player or peer demuxes AOM's draft carriage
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
			continue // left out: WriteFrame drops its frames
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
		if tc != nil && tc.Codec.Kind() == media.KindVideo && Carries(tc.Codec) {
			m.setsDue[i] = true
		}
	}
	return nil
}

// WriteFrame writes f as one PES packet, preceded by tables where the PCR PID
// rules call for them. f.PTS and f.DTS must be stream times; the muxer adds
// the 1.4 s offset. A frame of a track left out (see Carries) writes nothing
// and is counted in LeftOut.
//
// The PCR (ruling R-F2) is the PCR PID frame's DTS plus pcrOffset, so it
// runs 0.7 s behind the written DTS. Between PCR PID frames, as when their
// track is silent (an A/V to audio-only failover), the PCR follows the other
// tracks. Each one's first frame after a PCR PID frame is its reference,
// with the PCR then. A later frame's PCR is its own DTS plus pcrOffset, held
// to at most the reference's PCR plus its DTS since the reference; when that
// is pcrFill or more past the last PCR, a PCR-only packet on the PCR PID
// carrying it precedes the frame. The first term leaves A/V output whose
// audio is written with or behind its video as it was; the second keeps the
// PCR from running ahead of the video with audio written ahead of it, by
// however much. The PCR comes at least every 100 ms for frames up to 60 ms
// apart, and the PMT stays as it is.
//
// The muxer has no clock, only DTS. Audio written D behind the video when
// the video goes silent therefore brings no PCR until it passes the video's
// last one: in arrival terms the PCR stops for about D at the start of the
// stretch, then runs D behind until the video comes back and catches up
// (below). The muxer cannot tell that from a burst of audio after a video
// frame. Nor can it keep 100 ms with frames further apart than that, such
// as 8 kHz AAC alone, without a timer.
//
// PCRs never decrease within a time base. A PCR PID frame whose own PCR is
// below the last one by at most the 0.7 s lead carries the last one again;
// one further below starts a new time base with its own PCR and the
// discontinuity_indicator. So does another track's frame whose DTS is more
// than the lead below its previous one, in a PCR-only packet; one whose PCR
// is merely below the last PCR, as for audio written far behind its video,
// writes none. A PCR PID frame whose own PCR is more than 100 ms past the
// last one carries the last one plus 100 ms instead when the last one came
// in a PCR-only packet, or with the PID's previous frame less than 100 ms
// earlier by DTS, or with that frame's own PCR while another track's frames
// ran on more than 100 ms by DTS since it, as long as that leaves it at most
// pcrMaxLag below its own: the PCR catches up in steps of 100 ms rather than
// jumping when the video comes back further ahead of the audio than it left,
// or after a hole that audio written behind the video ran into, as at an
// input switch (the old input's audio runs on below the video's last PCR,
// then nothing comes until the new input's video). A longer jump, as after a
// gap in which nothing flowed, is taken whole; so is one whose previous
// frame's PCR is already held below its own when that frame came more than
// 100 ms after the PCR PID frame before it, with no PCR-only packet between,
// so that video further apart than 100 ms with audio written behind it
// keeps one lag rather than adding to it at every frame.
func (m *Muxer) WriteFrame(f media.Frame) error {
	if f.Track < 0 || f.Track >= len(m.tracks) || m.tracks[f.Track] == nil {
		return fmt.Errorf("ts: mux: track %d is not configured", f.Track)
	}
	tc := m.tracks[f.Track]
	if f.Config != nil && f.Config.Codec != tc.Codec {
		return fmt.Errorf("ts: mux: track %d is %s, frame is %s", f.Track, tc.Codec, f.Config.Codec)
	}
	if !Carries(tc.Codec) {
		m.leftOut++
		return nil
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
		pcr, newBase := m.framePCR(f.DTS)
		opt.PCR = pcr & ts33Mask
		opt.Discontinuity = opt.Discontinuity || newBase
		if m.needTables(f, video) {
			if err := m.w.WriteTables(); err != nil {
				return fmt.Errorf("ts: mux: %w", err)
			}
			m.haveTables, m.lastTables = true, f.DTS
		}
	} else if err := m.fillPCR(f.Track, f.DTS); err != nil {
		return err
	}
	if err := m.w.WritePES(pid, m.buf, opt); err != nil {
		return fmt.Errorf("ts: mux: %w", err)
	}
	delete(m.discDue, f.Track)
	return nil
}

// framePCR returns the PCR of a PCR PID frame of DTS dts, and whether it
// starts a new time base, and records it.
func (m *Muxer) framePCR(dts int64) (int64, bool) {
	pcr, newBase := dts+pcrOffset, false
	if m.havePCR {
		switch {
		case pcr < m.lastPCR-(timeOffset-pcrOffset):
			newBase = true
		case pcr <= m.lastPCR:
			pcr = m.lastPCR
		default:
			step := int64(pcrMaxStep)
			if m.ownPCR && (!m.othersRan() || m.ownGap > pcrMaxStep && m.lastPCR < m.ownDTS+pcrOffset) {
				step = max(step, dts-m.ownDTS)
			}
			if limit := m.lastPCR + step; pcr > limit && pcr-limit <= pcrMaxLag {
				pcr = limit
			}
		}
	}
	if !m.havePCR || newBase {
		clear(m.prevDTS) // the other tracks' jumps start no further base
	}
	m.ownGap = 0
	if m.ownPCR && !newBase {
		m.ownGap = dts - m.ownDTS
	}
	m.havePCR, m.lastPCR = true, pcr
	m.ownPCR, m.ownDTS = true, dts
	clear(m.pcrRefs)
	return pcr, newBase
}

// othersRan reports whether another track's frames ran on more than 100 ms
// by DTS since the last PCR PID frame (since the time base began when there
// was none).
func (m *Muxer) othersRan() bool {
	for _, r := range m.pcrRefs {
		if r.top-r.dts > pcrMaxStep {
			return true
		}
	}
	return false
}

// fillPCR writes a PCR-only packet on the PCR PID before a frame of track,
// another track, of DTS dts, when its PCR (see WriteFrame) would be pcrFill
// or more past the last PCR, or when the time base has none yet, or when
// dts is more than the 0.7 s lead below the track's previous DTS: a new
// time base, with dts plus pcrOffset. A PCR merely below the last one, as
// for audio written behind its video, writes nothing. The packet carries the
// PCR PID track's pending discontinuity_indicator, or its own for a new time
// base.
func (m *Muxer) fillPCR(track int, dts int64) error {
	if m.pcrRefs == nil {
		m.pcrRefs, m.prevDTS = map[int]pcrRef{}, map[int]int64{}
	}
	prev, seen := m.prevDTS[track]
	m.prevDTS[track] = dts
	newBase := m.havePCR && seen && dts < prev-(timeOffset-pcrOffset)
	pcr := dts + pcrOffset
	if m.havePCR && !newBase {
		ref, ok := m.pcrRefs[track]
		if !ok {
			m.pcrRefs[track] = pcrRef{dts: dts, pcr: m.lastPCR, top: dts}
			return nil
		}
		ref.top = max(ref.top, dts)
		m.pcrRefs[track] = ref
		if pcr = min(ref.pcr+dts-ref.dts, pcr); pcr-m.lastPCR < pcrFill {
			return nil
		}
	}
	pcrTrack := int(m.pcrPID) - firstPID
	if err := m.w.WritePCR(m.pcrPID, pcr&ts33Mask, newBase || m.discDue[pcrTrack]); err != nil {
		return fmt.Errorf("ts: mux: %w", err)
	}
	delete(m.discDue, pcrTrack)
	if !m.havePCR || newBase {
		clear(m.pcrRefs)
		clear(m.prevDTS)
		m.pcrRefs[track] = pcrRef{dts: dts, pcr: pcr, top: dts}
		m.prevDTS[track] = dts
	}
	m.havePCR, m.lastPCR, m.ownPCR = true, pcr, false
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
