package srtp

import (
	"crypto/subtle"
	"encoding/binary"
	"slices"
)

// rtpHeader returns the length of the part of an RTP packet that SRTP leaves
// clear (RFC 3711 §3.1): the fixed header, the CSRCs and the extension. ok is
// false when pkt is not RTP version 2 or is shorter than its header says, or
// is too long to protect.
func rtpHeader(pkt []byte) (n int, ok bool) {
	if len(pkt) < 12 || pkt[0]>>6 != 2 || len(pkt) > maxPacket {
		return 0, false
	}
	n = 12 + 4*int(pkt[0]&0x0F)
	if pkt[0]&0x10 != 0 {
		if len(pkt) < n+4 {
			return 0, false
		}
		n += 4 + 4*int(binary.BigEndian.Uint16(pkt[n+2:]))
	}
	return n, len(pkt) >= n
}

// ProtectRTP appends the SRTP packet of the RTP packet pkt to dst: the
// header in clear, the payload (with any RTP padding and its count byte)
// encrypted, and the tag over both and the rollover counter. The packet's
// index is estimated from the highest sequence number sent as its SSRC, so a
// packet may be sent out of order, but a sender's sequence numbers must stay
// within 2^15 of the highest sent: one further ahead reads as an old packet
// of the rollover counter before, and at rollover counter 0, where there is
// none before, it is refused with ErrMalformed and changes nothing.
// ProtectRTP also fails with ErrMalformed for a packet that is not RTP, with
// ErrSources for a ninth SSRC, and with ErrExhausted when the rollover
// counter would pass 2^32-1.
//
// pkt may lie where the result goes: when dst ends where pkt begins and has
// room for the packet and its tag (pkt is dst[len(dst):len(dst)+len(pkt)],
// and cap(dst) is at least len(dst)+len(pkt)+TagLen), the packet is
// protected in place and nothing is allocated. Any other overlap of the two
// is not allowed.
func (c *Context) ProtectRTP(dst, pkt []byte) ([]byte, error) {
	hdr, ok := rtpHeader(pkt)
	if !ok {
		return dst, ErrMalformed
	}
	seq, ssrc := binary.BigEndian.Uint16(pkt[2:]), binary.BigEndian.Uint32(pkt[8:])

	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.out.find(ssrc)
	if s == nil {
		if s = c.out.add(ssrc); s == nil {
			return dst, ErrSources
		}
	}
	var roc uint32
	if s.rtp.seen {
		var past bool
		if roc, past = estimateROC(s.rtp.hi, seq); past {
			return dst, ErrExhausted
		}
		if roc == 1<<32-1 && s.rtp.hi>>16 == 0 {
			// The estimate fell below rollover counter 0: a sequence
			// number more than 2^15 ahead of the highest sent reads as
			// one from before the first. There is no such index.
			return dst, ErrMalformed
		}
	}
	index := uint64(roc)<<16 | uint64(seq)

	start := len(dst)
	out := append(slices.Grow(dst, len(pkt)+TagLen), pkt...)
	body := out[start:]
	xorKeystream(c.rtpBlock, &c.iv, &c.keys.rtpSalt, ssrc, index, body[hdr:])
	binary.BigEndian.PutUint32(c.word[:], roc)
	out = append(out, c.tag(c.rtpOut, body, true)...)

	if !s.rtp.seen || index > s.rtp.hi {
		s.rtp.hi, s.rtp.seen = index, true
	}
	return out, nil
}

// UnprotectRTP appends the RTP packet of the SRTP packet pkt to dst. It
// checks, in this order: the shape (ErrMalformed), the estimated index
// against the replay window of the packet's SSRC (ErrReplay), and the tag
// (ErrAuth); then it decrypts and moves the SSRC's highest index and window.
// An authentic packet of a ninth SSRC is ErrSources. A new SSRC starts at
// rollover counter 0.
func (c *Context) UnprotectRTP(dst, pkt []byte) ([]byte, error) {
	hdr, ok := rtpHeader(pkt)
	if !ok || len(pkt) < hdr+TagLen {
		return dst, ErrMalformed
	}
	end := len(pkt) - TagLen
	seq, ssrc := binary.BigEndian.Uint16(pkt[2:]), binary.BigEndian.Uint32(pkt[8:])

	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.in.find(ssrc)
	var roc uint32
	if s != nil && s.rtp.seen {
		roc, _ = estimateROC(s.rtp.hi, seq)
	}
	index := uint64(roc)<<16 | uint64(seq)
	if s != nil && s.rtp.replayed(index) {
		return dst, ErrReplay
	}
	binary.BigEndian.PutUint32(c.word[:], roc)
	if subtle.ConstantTimeCompare(c.tag(c.rtpIn, pkt[:end], true), pkt[end:]) != 1 {
		return dst, ErrAuth
	}
	if s == nil {
		if s = c.in.add(ssrc); s == nil {
			return dst, ErrSources
		}
	}

	start := len(dst)
	out := append(dst, pkt[:end]...)
	xorKeystream(c.rtpBlock, &c.iv, &c.keys.rtpSalt, ssrc, index, out[start+hdr:])
	s.rtp.accept(index)
	return out, nil
}
