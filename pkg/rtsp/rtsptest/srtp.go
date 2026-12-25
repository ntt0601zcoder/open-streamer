package rtsptest

import (
	"encoding/base64"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/srtp"
)

// The values of ServerOptions.SRTP.
const (
	srtpSDES        = "sdes"
	srtpSDESAVP     = "sdes-avp"
	srtpMixed       = "mixed"
	srtpUnsupported = "unsupported"
	srtpNoKey       = "nokey"
	srtpFirst       = "first"
)

func validSRTP(mode string) bool {
	switch mode {
	case "", srtpSDES, srtpSDESAVP, srtpMixed, srtpUnsupported, srtpNoKey, srtpFirst:
		return true
	}
	return false
}

// srtpTrack reports whether the i-th media is carried as SRTP.
func (s *Server) srtpTrack(i int) bool {
	return s.opt.SRTP != "" && (s.opt.SRTP != srtpFirst || i == 0)
}

// savpTrack reports whether the i-th media's m= line says RTP/SAVP.
func (s *Server) savpTrack(i int) bool {
	return s.srtpTrack(i) && s.opt.SRTP != srtpSDESAVP
}

// initSRTP draws the session's keys: per SRTP track the key its SDP section
// names and the context its packets are protected with, which is under
// another key with SRTPWrongKey and for "nokey".
func (ss *session) initSRTP() {
	n := len(ss.s.tracks)
	ss.keys = make([]*srtp.Keys, n)
	ss.srtp = make([]*srtp.Context, n)
	for i := range n {
		if !ss.s.srtpTrack(i) {
			continue
		}
		named := srtp.NewKeys()
		ss.keys[i] = &named
		used := named
		if ss.s.opt.SRTPWrongKey || ss.s.opt.SRTP == srtpNoKey {
			used = srtp.NewKeys()
		}
		ss.srtp[i] = srtp.NewContext(used)
		// An SRTP track starts in the lower half of the sequence space: a
		// receiver that misses its first packets across a wrap would guess
		// the wrong rollover counter, which SDES has no way to signal.
		ss.seq0[i] &= 0x7fff
	}
}

// decoyKey is the base64 of n bytes that are no key of any session.
func (ss *session) decoyKey(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(ss.rng.Uint32())
	}
	return base64.StdEncoding.EncodeToString(b)
}

// secureSDP turns the plain media section of the i-th track into the one the
// SRTP option asks for: the profile of its m= line and its a=crypto lines.
func (ss *session) secureSDP(i int, section string) string {
	if !ss.s.srtpTrack(i) {
		return section
	}
	if ss.s.savpTrack(i) {
		section = strings.Replace(section, " RTP/AVP ", " RTP/SAVP ", 1)
	}
	var sb strings.Builder
	sb.WriteString(section)
	mode := ss.s.opt.SRTP
	tag := 1
	if mode == srtpMixed || mode == srtpUnsupported {
		sb.WriteString("a=crypto:1 AES_256_CM_HMAC_SHA1_80 inline:" + ss.decoyKey(46) + "\r\n")
		sb.WriteString("a=crypto:2 AES_CM_128_HMAC_SHA1_32 inline:" + ss.decoyKey(30) + "\r\n")
		tag = 3
	}
	if mode != srtpUnsupported && mode != srtpNoKey {
		sb.WriteString("a=crypto:" + srtp.FormatCrypto(tag, *ss.keys[i]) + "\r\n")
	}
	return sb.String()
}

// setupProfile returns the RTP profile of a SETUP offer ("RTP/AVP" or
// "RTP/SAVP") and whether the i-th track takes it: RTP/SAVP is for an SRTP
// track only.
func (ss *session) setupProfile(i int, protocol string) (string, bool) {
	if strings.HasPrefix(protocol, "RTP/SAVP") {
		return "RTP/SAVP", ss.s.srtpTrack(i)
	}
	return "RTP/AVP", true
}

// protectRTP returns the packet as the i-th track sends it: protected for an
// SRTP track, and then, with the probability of SRTPTamper, with one bit
// flipped.
func (ss *session) protectRTP(i int, raw []byte) []byte {
	c := ss.srtp[i]
	if c == nil {
		return raw
	}
	out, err := c.ProtectRTP(nil, raw)
	if err != nil {
		ss.s.t.Errorf("rtsptest: protect rtp: %v", err)
		return raw
	}
	if p := ss.s.opt.SRTPTamper; p > 0 && ss.rng.Float64() < p {
		out[ss.rng.IntN(len(out))] ^= 1 << ss.rng.IntN(8)
		ss.s.mu.Lock()
		ss.s.tampered++
		ss.s.mu.Unlock()
	}
	return out
}

// protectRTCP returns the report as the i-th track sends it.
func (ss *session) protectRTCP(i int, raw []byte) []byte {
	c := ss.srtp[i]
	if c == nil {
		return raw
	}
	out, err := c.ProtectRTCP(nil, raw)
	if err != nil {
		ss.s.t.Errorf("rtsptest: protect rtcp: %v", err)
		return raw
	}
	return out
}

// countRTCP counts an RTCP packet a client sent for the i-th track of an
// SRTP session by whether it authenticates.
func (ss *session) countRTCP(i int, data []byte) {
	c := ss.srtp[i]
	if c == nil {
		return
	}
	_, err := c.UnprotectRTCP(nil, data)
	ss.s.mu.Lock()
	if err == nil {
		ss.s.srtcpOK++
	} else {
		ss.s.srtcpBad++
	}
	ss.s.mu.Unlock()
}

// SRTCPFromClient counts the RTCP packets a client sent to an SRTP session
// that authenticated and that did not.
func (s *Server) SRTCPFromClient() (ok, bad int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.srtcpOK, s.srtcpBad
}

// Tampered returns the number of RTP packets sent with a flipped bit.
func (s *Server) Tampered() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tampered
}
