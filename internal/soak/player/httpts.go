package player

import (
	"context"
	"fmt"
	"io"

	"github.com/ntt0601zcoder/open-streamer/pkg/mpegts"
)

// nullPID carries stuffing, whose counters mean nothing.
const nullPID = 0x1fff

// tsCheck follows one MPEG-TS byte stream, packet by packet: the continuity
// counter of each PID, and the PCR and the PTS on the time check. It reads
// the headers in place and keeps nothing of a packet, so it takes no memory
// once it has seen every PID.
type tsCheck struct {
	s    *session
	pids map[uint16]*tsPID
}

// tsPID is the state of one PID.
type tsPID struct {
	cc       uint8
	counting bool // cc is set
	newPTS   bool // a signalled break came since its last PTS
	newPCR   bool // and since its last PCR
	pts, pcr int  // tracks of the time check; -1: none yet
}

func newTSCheck(s *session) *tsCheck { return &tsCheck{s: s, pids: map[uint16]*tsPID{}} }

// gap forgets the counters and the times: the output declared that what lies
// between is missing.
func (c *tsCheck) gap() {
	for _, st := range c.pids {
		st.counting = false
		for _, track := range []int{st.pts, st.pcr} {
			if track >= 0 {
				c.s.tc.forget(track)
			}
		}
	}
}

// discontinuity says that the output signalled a break outside the stream
// itself, an EXT-X-DISCONTINUITY.
func (c *tsCheck) discontinuity() {
	for _, st := range c.pids {
		st.breakHere()
	}
}

// breakHere takes a signalled break of the PID: its counter, its PTS and its
// PCR start anew.
func (st *tsPID) breakHere() { st.counting, st.newPTS, st.newPCR = false, true, true }

// packet takes the next packet, and reports whether a PES packet with a PTS
// starts in it.
func (c *tsCheck) packet(p mpegts.Packet) bool {
	if p.PID == nullPID {
		return false
	}
	st := c.pids[p.PID]
	if st == nil {
		st = &tsPID{pts: -1, pcr: -1}
		c.pids[p.PID] = st
	}
	if p.Discontinuity {
		st.breakHere()
	}
	if p.PCR >= 0 {
		c.clock(st, p)
	}
	if !p.HasPayload {
		return false
	}
	// A packet that repeats the counter is a duplicate, and one that goes
	// anywhere but one on has lost packets before it.
	if st.counting && p.CC != st.cc && p.CC != (st.cc+1)&0x0f {
		c.s.c.lost.Add(1)
	}
	st.cc, st.counting = p.CC, true
	if !p.PUSI {
		return false
	}
	pts, ok := pesPTS(p.Payload)
	if !ok {
		return false
	}
	if st.pts < 0 {
		st.pts = c.s.track()
	}
	c.s.tc.Observe(st.pts, pts, st.newPTS)
	st.newPTS = false
	c.s.times()
	return true
}

// clock takes a PCR. A break of the PCR is a new time base of the whole
// program (ISO/IEC 13818-1 2.4.3.5), so the next PTS of every PID may start
// anew.
func (c *tsCheck) clock(st *tsPID, p mpegts.Packet) {
	if st.pcr < 0 {
		st.pcr = c.s.track()
	}
	c.s.tc.Observe(st.pcr, p.PCR, st.newPCR)
	st.newPCR = false
	if p.Discontinuity {
		for _, other := range c.pids {
			other.newPTS = true
		}
	}
	c.s.times()
}

// pesPTS reads the PTS of the PES header that a packet's payload starts with,
// in place. ok is false for a section, for a header cut by the packet's end
// and for a PES without a PTS.
func pesPTS(b []byte) (pts int64, ok bool) {
	if len(b) < 14 || b[0] != 0 || b[1] != 0 || b[2] != 1 {
		return 0, false
	}
	// The audio, the video and the private streams have the header that
	// starts '10' and may hold a PTS.
	if id := b[3]; id != 0xbd && id < 0xc0 || id > 0xef {
		return 0, false
	}
	if b[6]&0xc0 != 0x80 || b[7]&0x80 == 0 {
		return 0, false
	}
	b = b[9:]
	return int64(b[0]>>1&7)<<30 | int64(b[1])<<22 | int64(b[2]>>1)<<15 | int64(b[3])<<7 | int64(b[4]>>1), true
}

// liveReader counts what it reads, and starts the read timeout again.
type liveReader struct {
	r io.Reader
	s *session
}

func (l liveReader) Read(b []byte) (int, error) {
	n, err := l.r.Read(b)
	if n > 0 {
		l.s.c.bytes.Add(uint64(n))
		l.s.alive()
	}
	return n, err
}

// readTS plays an endless transport stream. Its unit is a PES packet with a
// PTS: one picture, or one packet of sound.
func (s *session) readTS(r io.Reader) error {
	check, packets := newTSCheck(s), mpegts.NewReader(liveReader{r, s})
	for {
		p, err := packets.Next()
		if err != nil {
			return fmt.Errorf("player: ts: %w", err)
		}
		if check.packet(p) {
			s.c.units.Add(1)
		}
	}
}

// playHTTPTS plays an HTTP-TS output.
func playHTTPTS(ctx context.Context, s *session) error {
	s.alive()
	resp, err := s.open(ctx, s.address())
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	s.alive()
	s.connected()
	return s.readTS(resp.Body)
}
