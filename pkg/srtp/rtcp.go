package srtp

import (
	"crypto/subtle"
	"encoding/binary"
	"slices"
)

const (
	rtcpClear = 8       // the bytes of an RTCP packet that stay clear: its first header and SSRC
	rtcpEFlag = 1 << 31 // the E flag, above the 31-bit SRTCP index
)

// rtcpShape reports whether pkt can be the RTCP part of an SRTCP packet: the
// first header and its SSRC, of RTP version 2.
func rtcpShape(pkt []byte) bool {
	return len(pkt) >= rtcpClear && pkt[0]>>6 == 2 && len(pkt) <= maxPacket
}

// ProtectRTCP appends the SRTCP packet of the RTCP compound pkt to dst (RFC
// 3711 §3.4): its first 8 bytes in clear, the rest encrypted, then the E
// flag (set) with the 31-bit SRTCP index, then the tag over all of it. The
// index of the packet's SSRC starts at 0 and goes up by one a packet. It
// fails with ErrMalformed, with ErrSources for a ninth SSRC, and with
// ErrExhausted after 2^31 packets.
func (c *Context) ProtectRTCP(dst, pkt []byte) ([]byte, error) {
	if !rtcpShape(pkt) {
		return dst, ErrMalformed
	}
	ssrc := binary.BigEndian.Uint32(pkt[4:])

	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.out.find(ssrc)
	if s == nil {
		if s = c.out.add(ssrc); s == nil {
			return dst, ErrSources
		}
	}
	index := s.rtcpNext
	if index >= rtcpEFlag {
		return dst, ErrExhausted
	}

	start := len(dst)
	out := append(slices.Grow(dst, len(pkt)+RTCPOverhead), pkt...)
	xorKeystream(c.rtcpBlock, &c.iv, &c.keys.rtcpSalt, ssrc, uint64(index), out[start+rtcpClear:])
	out = binary.BigEndian.AppendUint32(out, rtcpEFlag|index)
	out = append(out, c.tag(c.rtcpOut, out[start:], false)...)

	s.rtcpNext++
	return out, nil
}

// UnprotectRTCP appends the RTCP compound of the SRTCP packet pkt to dst. It
// checks, in this order: the shape (ErrMalformed), the packet's index
// against the SRTCP replay window of its SSRC (ErrReplay), and the tag
// (ErrAuth); then it decrypts, unless the E flag is clear, and moves the
// window. An authentic packet of a ninth SSRC is ErrSources.
func (c *Context) UnprotectRTCP(dst, pkt []byte) ([]byte, error) {
	if !rtcpShape(pkt) || len(pkt) < rtcpClear+RTCPOverhead {
		return dst, ErrMalformed
	}
	end := len(pkt) - RTCPOverhead
	ssrc := binary.BigEndian.Uint32(pkt[4:])
	word := binary.BigEndian.Uint32(pkt[end:])
	index := uint64(word &^ rtcpEFlag)

	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.in.find(ssrc)
	if s != nil && s.rtcp.replayed(index) {
		return dst, ErrReplay
	}
	if subtle.ConstantTimeCompare(c.tag(c.rtcpIn, pkt[:end+4], false), pkt[end+4:]) != 1 {
		return dst, ErrAuth
	}
	if s == nil {
		if s = c.in.add(ssrc); s == nil {
			return dst, ErrSources
		}
	}

	start := len(dst)
	out := append(dst, pkt[:end]...)
	if word&rtcpEFlag != 0 {
		xorKeystream(c.rtcpBlock, &c.iv, &c.keys.rtcpSalt, ssrc, index, out[start+rtcpClear:])
	}
	s.rtcp.accept(index)
	return out, nil
}
