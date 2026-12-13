package conform

import (
	"errors"
	"fmt"
	"io"

	"github.com/ntt0601zcoder/open-streamer/pkg/mpegts"
)

// RuleTSPCRInterval names the rule that a TS stream read by ReadTS (HTTP-TS
// or SRT) carries a PCR at least every 100 ms while its media flows
// (ISO/IEC 13818-1 2.7.2; ruling R-F2). With no clock but the stream's own
// it is judged by the decoder delay bound of 2.4.2.6, no data more than 1 s
// in the decoder's buffers: a PES packet whose DTS (its PTS when it has
// none) is more than 1.1 s past the last PCR before it, on any PID, arrived
// more than 100 ms after that PCR. Before the stream's first PCR, the first
// PES packet stands for it: a PES more than 1.1 s past that one arrived more
// than 100 ms after it with no PCR between. Each PCR, with or without
// discontinuity_indicator, is the new reference, and timestamps compare
// modulo 2^33; a PES before its reference is not judged. A stream that stops
// and resumes keeps the rule as long as a PCR comes first; one whose PCR PID
// track goes silent while another track flows (an A/V to audio-only
// failover, before R-F2) breaks it about 0.4 s into the stretch at our
// muxer's 0.7 s lead. At most two violations are reported, one for each
// reference, with the count, the first PID and the largest excess.
const RuleTSPCRInterval = "ts-pcr-interval"

const (
	// pcrMaxPastRef is 1.1 s in 90 kHz ticks: the 1 s delay bound plus
	// the 100 ms PCR interval.
	pcrMaxPastRef = 99000
	// pcrTSMask keeps the 33 bits of a PCR base or a PES timestamp.
	pcrTSMask = 1<<33 - 1
)

// pcrBreach counts the PES packets that broke RuleTSPCRInterval against one
// kind of reference.
type pcrBreach struct {
	n        int
	firstPID uint16
	most     int64 // the largest DTS − reference, in ticks
}

func (b *pcrBreach) add(pid uint16, past int64) {
	if b.n == 0 {
		b.firstPID = pid
	}
	b.n++
	b.most = max(b.most, past)
}

// pcrWatch sees every byte a TS reader reads through it and judges
// RuleTSPCRInterval on the packets: it parses only the adaptation field's
// PCR and the PES header's timestamps, and never fails the read.
type pcrWatch struct {
	r    io.Reader
	pend []byte
	eof  bool

	ref     int64 // the last PCR, else the first PES timestamp
	haveRef bool
	pcrSeen bool

	afterPCR, noPCR pcrBreach
}

func (w *pcrWatch) Read(b []byte) (int, error) {
	n, err := w.r.Read(b)
	if errors.Is(err, io.EOF) {
		w.eof = true
	}
	w.feed(b[:n])
	return n, err
}

// feed takes the next bytes and judges every whole packet. A sync byte
// counts once the next packet's sync byte confirms it, or at the end of the
// stream.
func (w *pcrWatch) feed(b []byte) {
	w.pend = append(w.pend, b...)
	i := 0
	for len(w.pend)-i >= mpegts.PacketSize {
		if w.pend[i] != 0x47 {
			i++
			continue
		}
		if len(w.pend)-i < 2*mpegts.PacketSize {
			if !w.eof {
				break
			}
		} else if w.pend[i+mpegts.PacketSize] != 0x47 {
			i++
			continue
		}
		w.packet(w.pend[i : i+mpegts.PacketSize])
		i += mpegts.PacketSize
	}
	w.pend = append(w.pend[:0], w.pend[i:]...)
}

// packet judges one packet: its PCR first, then the PES that starts in it.
func (w *pcrWatch) packet(b []byte) {
	if b[1]&0x80 != 0 { // transport_error_indicator
		return
	}
	pid := uint16(b[1]&0x1F)<<8 | uint16(b[2])
	afc := b[3] >> 4 & 0x03
	pl := b[4:]
	if afc&0x02 != 0 {
		n := int(pl[0])
		if n+1 > len(pl) {
			return
		}
		if n >= 7 && pl[1]&0x10 != 0 {
			w.ref = int64(pl[2])<<25 | int64(pl[3])<<17 | int64(pl[4])<<9 | int64(pl[5])<<1 | int64(pl[6])>>7
			w.haveRef, w.pcrSeen = true, true
		}
		pl = pl[n+1:]
	}
	if afc&0x01 == 0 || b[1]&0x40 == 0 {
		return
	}
	ts, ok := pesTime(pl)
	if !ok {
		return
	}
	if !w.haveRef {
		w.ref, w.haveRef = ts, true
		return
	}
	past := (ts - w.ref) & pcrTSMask
	if past <= pcrMaxPastRef || past >= 1<<32 {
		return
	}
	if w.pcrSeen {
		w.afterPCR.add(pid, past)
	} else {
		w.noPCR.add(pid, past)
	}
}

// pesTime returns the DTS, else the PTS, of the PES header at the start of
// pl; ok is false when pl starts no PES with a timestamp.
func pesTime(pl []byte) (int64, bool) {
	if len(pl) < 14 || pl[0] != 0 || pl[1] != 0 || pl[2] != 1 || pl[6]&0xC0 != 0x80 || pl[7]&0x80 == 0 {
		return 0, false
	}
	t := pl[9:14]
	if pl[7]>>6 == 3 && len(pl) >= 19 {
		t = pl[14:19]
	}
	return int64(t[0]>>1&0x07)<<30 | int64(t[1])<<22 | int64(t[2]>>1)<<15 | int64(t[3])<<7 | int64(t[4]>>1), true
}

// violations reports what the stream broke.
func (w *pcrWatch) violations() []Violation {
	var out []Violation
	if b := w.afterPCR; b.n > 0 {
		out = append(out, Violation{
			Rule: RuleTSPCRInterval, Index: -1,
			Detail: fmt.Sprintf("%d PES packets more than 1.1 s past the last PCR before them, so over 100 ms after it (the first on PID %d, the most %d ms past)",
				b.n, b.firstPID, b.most/90),
		})
	}
	if b := w.noPCR; b.n > 0 {
		out = append(out, Violation{
			Rule: RuleTSPCRInterval, Index: -1,
			Detail: fmt.Sprintf("%d PES packets more than 1.1 s past the stream's first PES with no PCR before them (the first on PID %d, the most %d ms past)",
				b.n, b.firstPID, b.most/90),
		})
	}
	return out
}
