package mpegts

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
)

const (
	// pesPrefixLen is packet_start_code_prefix, stream_id and
	// PES_packet_length.
	pesPrefixLen = 6
	// pesOptHeaderLen is pesPrefixLen plus the two flag bytes and
	// PES_header_data_length.
	pesOptHeaderLen = 9
	// defaultMaxPES bounds one PES, notably a length-0 one that never sees its
	// next PUSI.
	defaultMaxPES = 8 << 20
	// defaultMaxTotal bounds all partial PES of one Demux together.
	defaultMaxTotal = 32 << 20
)

// PES is one complete PES packet of an elementary stream in the PMT.
type PES struct {
	PID           uint16
	PTS, DTS      int64 // raw 33-bit; DTS == PTS when the header has no DTS
	HasPTS        bool
	RandomAccess  bool   // from the PES's first packet
	Discontinuity bool   // data on this PID was lost before this PES
	Data          []byte // PES_packet_data_byte; owned by the caller
}

// Event is one demultiplexing result; exactly one field is set.
type Event struct {
	PMT *PMT
	PES *PES
}

// DemuxStats counts what a Demux has seen. Decoding errors are only counted,
// never returned.
type DemuxStats struct {
	Reader    ReaderStats
	CCErrors  uint64 // continuity_counter gaps on tracked PIDs
	PSIErrors uint64 // malformed PAT or PMT sections and bad CRCs
	PESErrors uint64 // unparseable PES headers and incomplete sized PES
	LostPES   uint64 // PES dropped: continuity gap, oversize, total cap, or bad header
}

// DemuxOptions sets the memory bounds of a Demux and what it demultiplexes.
type DemuxOptions struct {
	MaxPES   int // one PES; 0 means 8 << 20
	MaxTotal int // all partial PES of this demux; 0 means 32 << 20
	// Program is the program_number to demultiplex; 0 means the first
	// program of the PAT.
	Program uint16
	// PIDs, when not empty, are the elementary-stream PIDs kept of the
	// program's PMT: a PMT event lists only those, and no other PID is
	// tracked or assembled.
	PIDs []uint16
}

// maxListed is the most program numbers a ProgramError holds.
const maxListed = 16

// ProgramError reports that the complete PAT does not list the selected
// program. Listed holds the program numbers it does list, ascending, at most
// 16.
type ProgramError struct {
	Program uint16
	Listed  []uint16
	More    bool // the PAT lists more than Listed holds
}

func (e *ProgramError) Error() string {
	b := fmt.Appendf(nil, "mpegts: demux: program %d is not in the PAT (it lists ", e.Program)
	if len(e.Listed) == 0 {
		return string(append(b, "no program)"...))
	}
	for i, n := range e.Listed {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = strconv.AppendUint(b, uint64(n), 10)
	}
	if e.More {
		b = append(b, ", …"...)
	}
	return string(append(b, ')'))
}

// esState is the assembly state of one elementary-stream PID in the PMT.
type esState struct {
	typ  uint8
	pes  *pesBuf
	lost bool // a CC gap since the last PES start; marks the next PES
}

// pesBuf is a PES under assembly.
type pesBuf struct {
	raw   []byte
	known bool // the 6-byte prefix has been seen
	want  int  // total size from PES_packet_length; 0 for an unbounded PES
	ra    bool
	disc  bool
}

// Demux turns a transport stream into PMT and PES events for one program
// (ISO/IEC 13818-1): the first program of the PAT with a non-zero
// program_number, or the program DemuxOptions.Program names. A named program
// is looked up in every section of the PAT; once every section of the current
// PAT (one transport_stream_id and version) has been seen and none lists it,
// Next returns a *ProgramError, whether the program was never there or a new
// PAT version dropped it. With DemuxOptions.PIDs only the listed elementary
// streams of the program's PMT exist: the others are never tracked.
//
// Continuity is tracked on PID 0, the PMT PID and the PMT's elementary
// streams. A packet without payload must repeat the previous
// continuity_counter; a payload packet must advance it by one, and one that
// repeats it is a duplicate and is ignored. A gap counts one CCErrors, drops
// the PES or section in progress on that PID (the check runs before the
// payload_unit_start_indicator is handled) and marks the PID's next PES
// Discontinuity. A discontinuity_indicator restarts tracking without error:
// a payload packet carrying it becomes the new reference, and after an
// adaptation-only one the next packet does.
//
// A PES with a non-zero PES_packet_length is returned as soon as it is
// complete; one with length 0 at the next PES start on its PID, at EOF, or
// when its PID leaves the PMT. Every PES counted in LostPES (a gap,
// oversize, the total cap, a bad header, or a sized PES ended early) marks
// the PID's next PES Discontinuity. A Demux starts no goroutines and is not
// safe for concurrent use.
type Demux struct {
	r      *Reader
	stats  DemuxStats
	queue  []Event
	head   int
	eof    bool
	maxPES int
	// maxTotal bounds total, the bytes held by all partial PES.
	maxTotal int
	total    int

	havePMTPID bool
	program    uint16
	pmtPID     uint16
	// patSection and patVersion identify the PAT section the program was
	// chosen from.
	patSection uint8
	patVersion uint8
	pmt        *PMT
	es         map[uint16]*esState // the current PMT's streams
	cc         map[uint16]uint8    // last continuity_counter per tracked PID

	// want is DemuxOptions.Program. When it is not 0, patSecs holds the
	// programs of the PAT sections seen for (patTSID, patVersion), by
	// section_number; patHeld is false until the first one.
	want    uint16
	patTSID uint16
	patHeld bool
	patSecs map[uint8][]patEntry
	// failed is the error Next returns once the queue is empty, for good.
	failed error

	// keep is DemuxOptions.PIDs, ascending; absent holds those of keep the
	// current PMT does not list, and gotPMT is false until there is one.
	keep   []uint16
	absent []uint16
	gotPMT bool

	pat, pmtSec sectionAssembler
}

// NewDemux returns a Demux with the default bounds reading the transport
// stream from r.
func NewDemux(r io.Reader) *Demux {
	return NewDemuxWithOptions(r, DemuxOptions{})
}

// NewDemuxWithOptions returns a Demux reading the transport stream from r with
// the given bounds and selection; a zero field takes its default. opt.PIDs is
// copied.
func NewDemuxWithOptions(r io.Reader, opt DemuxOptions) *Demux {
	if opt.MaxPES <= 0 {
		opt.MaxPES = defaultMaxPES
	}
	if opt.MaxTotal <= 0 {
		opt.MaxTotal = defaultMaxTotal
	}
	d := &Demux{
		r:        NewReader(r),
		maxPES:   opt.MaxPES,
		maxTotal: opt.MaxTotal,
		es:       map[uint16]*esState{},
		cc:       map[uint16]uint8{},
		want:     opt.Program,
		pat:      sectionAssembler{table: tablePAT},
		pmtSec:   sectionAssembler{table: tablePMT},
	}
	if len(opt.PIDs) > 0 {
		d.keep = slices.Compact(slices.Sorted(slices.Values(opt.PIDs)))
	}
	return d
}

// AbsentPIDs returns the PIDs of DemuxOptions.PIDs that the program's current
// PMT does not list, ascending. It returns nil before the first PMT, without
// PIDs, and when the PMT lists every one of them.
func (d *Demux) AbsentPIDs() []uint16 {
	if !d.gotPMT || len(d.absent) == 0 {
		return nil
	}
	return slices.Clone(d.absent)
}

// Stats returns the demuxer's counters.
func (d *Demux) Stats() DemuxStats {
	s := d.stats
	s.Reader = d.r.Stats()
	return s
}

// Next returns the next event. At the end of the input it flushes the pending
// PES in ascending PID order and then returns io.EOF. A read error from the
// underlying reader is returned as is; a timeout leaves the partial PES in
// place and the next call continues. Decoding errors are only counted. When
// the PAT does not list DemuxOptions.Program, the pending PES are flushed the
// same way and then every call returns the *ProgramError, without reading
// further.
func (d *Demux) Next() (Event, error) {
	for {
		if d.head < len(d.queue) {
			ev := d.queue[d.head]
			d.queue[d.head] = Event{}
			d.head++
			if d.head == len(d.queue) {
				d.queue, d.head = d.queue[:0], 0
			}
			return ev, nil
		}
		if d.eof {
			return Event{}, io.EOF
		}
		if d.failed != nil {
			return Event{}, d.failed
		}
		p, err := d.r.Next()
		if errors.Is(err, io.EOF) {
			d.endAll()
			d.eof = true
			continue
		}
		if err != nil {
			return Event{}, err
		}
		d.handle(p)
	}
}

func (d *Demux) push(ev Event) { d.queue = append(d.queue, ev) }

// endAll ends the pending PES of every stream, in ascending PID order.
func (d *Demux) endAll() {
	for _, pid := range slices.Sorted(maps.Keys(d.es)) {
		d.endPES(pid, d.es[pid])
	}
}

// fail ends the pending PES as the end of the input does and keeps err: Next
// returns the queued events, then err on every call.
func (d *Demux) fail(err error) {
	d.endAll()
	d.failed = err
}

// handle routes one packet. st is nil for the PAT and PMT PIDs.
func (d *Demux) handle(p Packet) {
	var st *esState
	switch {
	case p.PID == pidPAT, d.havePMTPID && p.PID == d.pmtPID:
	default:
		if st = d.es[p.PID]; st == nil {
			return
		}
	}
	if !d.checkCC(p, st) || !p.HasPayload {
		return
	}
	switch {
	case p.PID == pidPAT:
		d.stats.PSIErrors += uint64(d.pat.feed(p.PUSI, p.Payload, d.onPAT))
	case st == nil:
		d.stats.PSIErrors += uint64(d.pmtSec.feed(p.PUSI, p.Payload, d.onPMT))
	default:
		d.onES(p, st)
	}
}

// checkCC applies the continuity rules and reports whether the packet should
// be processed; it is false for a duplicate.
func (d *Demux) checkCC(p Packet, st *esState) bool {
	prev, ok := d.cc[p.PID]
	switch {
	case p.Discontinuity && !p.HasPayload:
		delete(d.cc, p.PID)
		return true
	case p.Discontinuity, !ok:
	case !p.HasPayload:
		if p.CC != prev {
			d.gap(p.PID, st)
		}
	case p.CC == prev:
		return false
	case p.CC != (prev+1)&0x0F:
		d.gap(p.PID, st)
	}
	d.cc[p.PID] = p.CC
	return true
}

// gap records a continuity gap and drops what was in progress on the PID.
func (d *Demux) gap(pid uint16, st *esState) {
	d.stats.CCErrors++
	switch {
	case st != nil:
		// A gap loses a PES once: a second gap in the same lost PES does not
		// count again.
		if st.pes != nil || !st.lost {
			d.stats.LostPES++
		}
		d.release(st)
		st.lost = true
	case pid == pidPAT:
		d.pat.reset()
	default:
		d.pmtSec.reset()
	}
}

func (d *Demux) onPAT(sec []byte) {
	if sec[0] != tablePAT {
		return
	}
	ls, err := parseLongSection(sec)
	if err != nil {
		d.stats.PSIErrors++
		return
	}
	if !ls.current {
		return
	}
	if d.want != 0 {
		d.onPATWanted(ls)
		return
	}
	prog, pid, ok, err := parsePAT(ls.body)
	if err != nil {
		d.stats.PSIErrors++
		return
	}
	if !ok {
		return
	}
	// The program comes from the lowest-numbered section that lists one, so
	// the sections of a multi-section PAT do not take turns choosing. A new
	// PAT version lets any section choose again.
	if d.havePMTPID && ls.version == d.patVersion && ls.number > d.patSection {
		return
	}
	d.patSection, d.patVersion = ls.number, ls.version
	if d.havePMTPID && pid == d.pmtPID && prog == d.program {
		return
	}
	d.selectProgram(prog, pid)
}

// onPATWanted handles a current PAT section when DemuxOptions.Program names
// the program. The sections of one (transport_stream_id, version) are held;
// the program's PMT PID is that of the lowest-numbered held section that
// lists it, so two sections that both list it do not take turns. Held
// sections above the section's last_section_number are dropped. When
// sections 0 to last_section_number are all held and none lists it, the
// demux fails.
func (d *Demux) onPATWanted(ls longSection) {
	if d.failed != nil {
		return // a later section of the packet that failed
	}
	if !d.patHeld || ls.idExt != d.patTSID || ls.version != d.patVersion {
		clear(d.patSecs)
		d.patTSID, d.patVersion, d.patHeld = ls.idExt, ls.version, true
	}
	// A PAT that shrank under the same pair: the sections above its last
	// are no longer part of it.
	maps.DeleteFunc(d.patSecs, func(n uint8, _ []patEntry) bool { return n > ls.last })
	if d.patSecs == nil {
		d.patSecs = map[uint8][]patEntry{}
	}
	list, err := patPrograms(d.patSecs[ls.number][:0], ls.body)
	if err != nil {
		d.stats.PSIErrors++
		return
	}
	d.patSecs[ls.number] = list

	numbers := slices.Sorted(maps.Keys(d.patSecs))
	for _, n := range numbers {
		for _, e := range d.patSecs[n] {
			if e.program != d.want {
				continue
			}
			if !d.havePMTPID || e.pmtPID != d.pmtPID {
				d.selectProgram(d.want, e.pmtPID)
			}
			return
		}
	}
	for n := 0; n <= int(ls.last); n++ {
		if _, held := d.patSecs[uint8(n)]; !held {
			return
		}
	}
	perr := &ProgramError{Program: d.want}
	for _, n := range numbers {
		for _, e := range d.patSecs[n] {
			perr.Listed = append(perr.Listed, e.program)
		}
	}
	slices.Sort(perr.Listed)
	perr.Listed = slices.Compact(perr.Listed)
	if len(perr.Listed) > maxListed {
		perr.Listed, perr.More = slices.Clip(perr.Listed[:maxListed]), true
	}
	d.fail(perr)
}

// selectProgram switches to a new program or PMT PID: pending length-0 PES
// are flushed, sized ones dropped, and the old PMT's PIDs forgotten, so the
// next PMT counts as a change.
func (d *Demux) selectProgram(prog, pid uint16) {
	if d.havePMTPID {
		for _, esPID := range slices.Sorted(maps.Keys(d.es)) {
			d.endPES(esPID, d.es[esPID])
			delete(d.cc, esPID)
		}
		delete(d.cc, d.pmtPID)
		clear(d.es)
	}
	d.pmt = nil
	d.absent, d.gotPMT = d.absent[:0], false
	d.program, d.pmtPID, d.havePMTPID = prog, pid, true
	d.pmtSec.reset()
}

func (d *Demux) onPMT(sec []byte) {
	if sec[0] != tablePMT {
		return
	}
	ls, err := parseLongSection(sec)
	if err != nil {
		d.stats.PSIErrors++
		return
	}
	if !ls.current || ls.idExt != d.program {
		return
	}
	pmt, err := parsePMT(ls, d.pmtPID)
	if err != nil {
		d.stats.PSIErrors++
		return
	}
	if len(d.keep) > 0 {
		d.cut(pmt)
	}
	d.applyPMT(pmt)
}

// cut drops from the PMT every stream whose PID is not in keep, and notes
// the PIDs of keep that the PMT, before the cut, does not list.
func (d *Demux) cut(pmt *PMT) {
	d.absent, d.gotPMT = d.absent[:0], true
	for _, pid := range d.keep {
		if !slices.ContainsFunc(pmt.Streams, func(s Stream) bool { return s.PID == pid }) {
			d.absent = append(d.absent, pid)
		}
	}
	pmt.Streams = slices.DeleteFunc(pmt.Streams, func(s Stream) bool {
		_, kept := slices.BinarySearch(d.keep, s.PID)
		return !kept
	})
}

// applyPMT installs a changed PMT. Streams that left it, or whose type
// changed, end their pending PES first, so those events precede the PMT's.
func (d *Demux) applyPMT(n *PMT) {
	if d.pmt != nil && d.pmt.equal(n) {
		return
	}
	types := make(map[uint16]uint8, len(n.Streams))
	for _, s := range n.Streams {
		types[s.PID] = s.Type
	}
	for _, pid := range slices.Sorted(maps.Keys(d.es)) {
		st := d.es[pid]
		typ, ok := types[pid]
		switch {
		case !ok:
			d.endPES(pid, st)
			delete(d.es, pid)
			delete(d.cc, pid)
		case typ != st.typ:
			d.endPES(pid, st)
			d.es[pid] = &esState{typ: typ}
		}
	}
	for pid, typ := range types {
		if d.es[pid] == nil {
			d.es[pid] = &esState{typ: typ}
		}
	}
	d.pmt = n
	d.push(Event{PMT: n.clone()})
}

// onES assembles PES packets on an elementary-stream PID.
func (d *Demux) onES(p Packet, st *esState) {
	if p.PUSI {
		d.endPES(p.PID, st)
		st.pes = &pesBuf{ra: p.RandomAccess, disc: st.lost}
		st.lost = false
	}
	if st.pes == nil {
		return // a PES whose start was never seen
	}
	b := st.pes
	b.raw = append(b.raw, p.Payload...)
	d.total += len(p.Payload)
	if !b.known {
		if len(b.raw) < pesPrefixLen {
			return
		}
		if b.raw[0] != 0 || b.raw[1] != 0 || b.raw[2] != 1 {
			d.drop(st)
			return
		}
		b.known = true
		if n := int(be16(b.raw[4:])); n != 0 {
			b.want = pesPrefixLen + n
			if b.want > len(b.raw) {
				b.raw = slices.Grow(b.raw, b.want-len(b.raw))
			}
		}
	}
	switch {
	case b.want > 0 && len(b.raw) >= b.want:
		d.release(st)
		d.finishPES(p.PID, st, b, b.raw[:b.want])
	case len(b.raw) > d.maxPES, d.total > d.maxTotal:
		d.drop(st)
	}
}

// release detaches the PES under assembly from st and from the total.
func (d *Demux) release(st *esState) {
	if st.pes != nil {
		d.total -= len(st.pes.raw)
		st.pes = nil
	}
}

// drop discards the PES under assembly as lost and marks the next one.
func (d *Demux) drop(st *esState) {
	d.release(st)
	st.lost = true
	d.stats.PESErrors++
	d.stats.LostPES++
}

// endPES ends the PES pending on a PID: a length-0 one is complete, any
// other is incomplete, counted, and marks the PID's next PES.
func (d *Demux) endPES(pid uint16, st *esState) {
	b := st.pes
	if b == nil {
		return
	}
	d.release(st)
	if b.known && b.want == 0 {
		d.finishPES(pid, st, b, b.raw)
		return
	}
	st.lost = true
	d.stats.PESErrors++
	d.stats.LostPES++
}

// finishPES returns a complete PES. One that does not parse is lost and marks
// the PID's next PES.
func (d *Demux) finishPES(pid uint16, st *esState, b *pesBuf, raw []byte) {
	pes, err := parsePES(raw)
	if err != nil {
		st.lost = true
		d.stats.PESErrors++
		d.stats.LostPES++
		return
	}
	pes.PID = pid
	pes.RandomAccess = b.ra
	pes.Discontinuity = b.disc
	d.push(Event{PES: pes})
}

// parsePES parses a complete PES packet whose 6-byte prefix has been checked.
func parsePES(raw []byte) (*PES, error) {
	p := &PES{}
	if !hasOptionalHeader(raw[3]) {
		p.Data = raw[pesPrefixLen:len(raw):len(raw)]
		return p, nil
	}
	if len(raw) < pesOptHeaderLen {
		return nil, errors.New("mpegts: pes: header too short")
	}
	if raw[6]&0xC0 != 0x80 {
		return nil, errors.New("mpegts: pes: bad marker bits")
	}
	hdl := int(raw[8])
	start := pesOptHeaderLen + hdl
	if start > len(raw) {
		return nil, fmt.Errorf("mpegts: pes: PES_header_data_length %d beyond the packet", hdl)
	}
	switch flags := raw[7] >> 6; flags {
	case 0:
	case 2, 3:
		need := 5
		if flags == 3 {
			need = 10
		}
		if hdl < need {
			return nil, fmt.Errorf("mpegts: pes: PES_header_data_length %d too short for timestamps", hdl)
		}
		p.HasPTS = true
		p.PTS = readTimestamp(raw[9:])
		p.DTS = p.PTS
		if flags == 3 {
			p.DTS = readTimestamp(raw[14:])
		}
	default:
		return nil, errors.New("mpegts: pes: forbidden PTS_DTS_flags '01'")
	}
	p.Data = raw[start:len(raw):len(raw)]
	return p, nil
}

// hasOptionalHeader reports whether a stream_id is followed by the optional
// PES header (ISO/IEC 13818-1 Table 2-21).
func hasOptionalHeader(streamID byte) bool {
	switch streamID {
	case 0xBC, 0xBE, 0xBF, 0xF0, 0xF1, 0xF2, 0xF8, 0xFF:
		return false
	}
	return true
}

// readTimestamp decodes a 5-byte 33-bit PTS or DTS field.
func readTimestamp(b []byte) int64 {
	return int64(b[0]>>1&0x07)<<30 | int64(b[1])<<22 | int64(b[2]>>1)<<15 |
		int64(b[3])<<7 | int64(b[4]>>1)
}
