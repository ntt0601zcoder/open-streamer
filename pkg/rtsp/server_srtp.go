package rtsp

import (
	"encoding/binary"
	"errors"
	"net/netip"

	"github.com/ntt0601zcoder/open-streamer/pkg/srtp"
)

// srtpFirstSeq draws the first sequence number of an SRTP track, below 2^15.
// SDES signals no rollover counter, so both ends start at 0: a receiver that
// lost or reordered the first packets of a track that starts just below a
// wrap would take its first packet from after the wrap, guess rollover
// counter 0 where the sender is at 1, and never authenticate again. It is a
// variable for the tests, which start a track just below the wrap.
var srtpFirstSeq = func() uint16 { return uint16(random32()) >> 1 }

// secure reports whether c is an SRTP connection: a connection of ServeTLS on
// a server with ServerConfig.SRTP. Its DESCRIBE answers carry keys and every
// session it sets up is SRTP. A key travels only inside TLS, so a connection
// of Serve is never one.
func (c *serverConn) secure() bool { return c.tls != nil && c.srv.cfg.SRTP }

// serverDrawKeys draws one fresh master key and salt per track (RFC 4568
// section 6.1 wants every master key of an SDP unique). The keys are held by
// pointer: fmt prints the bytes of a Keys value in an unexported field.
func serverDrawKeys(n int) []*srtp.Keys {
	keys := make([]*srtp.Keys, n)
	for i := range keys {
		k := srtp.NewKeys()
		keys[i] = &k
	}
	return keys
}

// serverSecureSDP is BuildSDPSecure with keys held by pointer.
func serverSecureSDP(origin string, tracks []TrackDesc, keys []*srtp.Keys) ([]byte, error) {
	vals := make([]srtp.Keys, len(keys))
	for i, k := range keys {
		vals[i] = *k
	}
	return BuildSDPSecure(origin, tracks, vals)
}

// SRTP reports whether the session carries SRTP: its RTP and RTCP leave
// protected under the keys of the SDP its client received, one per track.
func (s *ServerSession) SRTP() bool { return s.keys != nil }

// rtcpTrack returns the set-up track of a TCP session whose interleaved
// RTCP channel is ch, or nil.
func (s *ServerSession) rtcpTrack(ch int) *serverTrack {
	if s.kind != transportTCP {
		return nil
	}
	for _, t := range s.tracks {
		if t != nil && t.ch[1] == ch {
			return t
		}
	}
	return nil
}

// srtpAt returns in dst the contexts of the session's tracks, in track
// order, whose client RTCP address is from. One session may claim one RTCP
// address for several tracks, each with its own key, so the address names
// no single context. The caller holds Server.mu, under which addTrack
// publishes a track.
func (s *ServerSession) srtpAt(from netip.AddrPort, dst []*srtp.Context) []*srtp.Context {
	for _, t := range s.tracks {
		if t != nil && t.crypt != nil && t.rtcpTo == from {
			dst = append(dst, t.crypt)
		}
	}
	return dst
}

// srtcpIn handles RTCP that the client of the SRTP session sess sent to an
// RTCP channel or to the RTCP socket; ctxs are the contexts it may be under,
// and buf is scratch. Only a packet that a context unprotects is a sign of
// life: an unauthenticated datagram must not hold a session open. A packet
// that none unprotects is dropped and counted: as plain when it is a
// complete plain compound led by an SR or RR, whatever the errors were (a
// short plain report reads as malformed, and one whose tail reads as an old
// index reads as a replay); else as a replay when any context said so; else
// as an authentication failure when any said so; else as a protocol error,
// as a non-report is on a plain session. None ends the session.
func (s *Server) srtcpIn(sess *ServerSession, ctxs []*srtp.Context, b, buf []byte) {
	var replay, auth bool
	for _, c := range ctxs {
		_, err := c.UnprotectRTCP(buf[:0], b)
		switch {
		case err == nil:
			sess.touch()
			return
		case errors.Is(err, srtp.ErrReplay):
			replay = true
		case errors.Is(err, srtp.ErrAuth):
			auth = true
		}
	}
	switch {
	case serverPlainReport(b):
		s.nSRTCPPlain.Add(1)
	case replay:
		s.nSRTCPReplays.Add(1)
	case auth:
		s.nSRTCPAuth.Add(1)
	default:
		s.nProtocol.Add(1)
	}
}

// serverPlainReport reports whether b is a complete plain RTCP compound led
// by an SR or RR: every packet of version 2, their lengths adding up to b's.
// An SRTCP packet is never one: its length is 14 more than a multiple of 4.
func serverPlainReport(b []byte) bool {
	if len(b) < rtcpHeaderLen || (b[1] != rtcpSR && b[1] != rtcpRR) {
		return false
	}
	for len(b) > 0 {
		if len(b) < rtcpHeaderLen || b[0]>>6 != rtcpVersionTop {
			return false
		}
		n := (int(binary.BigEndian.Uint16(b[2:])) + 1) * 4
		if n > len(b) {
			return false
		}
		b = b[n:]
	}
	return true
}

// protectPackets is the second pass of WritePackets on an SRTP track: it
// protects the marshalled packets of buf one by one into a new buffer, each
// RTPOverhead longer. Over UDP the packets end at ends and the new ends are
// returned; over TCP each is an interleaved frame, whose length is written
// again. It runs only once the batch's sequence numbers are committed: a
// packet protected and then not sent with its number free again would have
// its index used twice under one key.
func (t *serverTrack) protectPackets(buf []byte, ends []int) ([]byte, []int, error) {
	udp := ends != nil
	count := len(ends)
	if !udp {
		for off := 0; off < len(buf); off += 4 + int(binary.BigEndian.Uint16(buf[off+2:])) {
			count++
		}
	}
	out := make([]byte, 0, len(buf)+count*srtp.RTPOverhead)
	var err error
	if udp {
		start := 0
		for i, end := range ends {
			if out, err = t.crypt.ProtectRTP(out, buf[start:end]); err != nil {
				return nil, nil, err
			}
			start, ends[i] = end, len(out)
		}
		return out, ends, nil
	}
	for off := 0; off < len(buf); {
		n := int(binary.BigEndian.Uint16(buf[off+2:]))
		out = append(out, buf[off:off+4]...)
		at := len(out)
		if out, err = t.crypt.ProtectRTP(out, buf[off+4:off+4+n]); err != nil {
			return nil, nil, err
		}
		binary.BigEndian.PutUint16(out[at-2:], uint16(len(out)-at))
		off += 4 + n
	}
	return out, nil, nil
}
