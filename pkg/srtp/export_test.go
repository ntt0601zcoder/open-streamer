package srtp

// KeysFromBytes is the Keys of a 30-byte master key and salt.
func KeysFromBytes(keySalt []byte) Keys {
	if len(keySalt) != KeyLen+SaltLen {
		panic("srtp: KeysFromBytes wants 30 bytes")
	}
	var k Keys
	copy(k.key[:], keySalt[:KeyLen])
	copy(k.salt[:], keySalt[KeyLen:])
	return k
}

// SessionKeys are the derived keys of a Context, copied.
type SessionKeys struct {
	RTPKey, RTPSalt, RTPAuth    []byte
	RTCPKey, RTCPSalt, RTCPAuth []byte
}

// SessionKeys returns c's session keys.
func (c *Context) SessionKeys() SessionKeys {
	k := c.keys
	return SessionKeys{
		RTPKey: k.rtpKey[:], RTPSalt: k.rtpSalt[:], RTPAuth: k.rtpAuth[:],
		RTCPKey: k.rtcpKey[:], RTCPSalt: k.rtcpSalt[:], RTCPAuth: k.rtcpAuth[:],
	}
}

// Keystream returns n bytes of the keystream of one packet (RFC 3711
// §4.1.1) under a session key and salt.
func Keystream(key, salt []byte, ssrc uint32, index uint64, n int) []byte {
	var iv [16]byte
	var s [SaltLen]byte
	copy(s[:], salt)
	out := make([]byte, n)
	xorKeystream(newAES(key), &iv, &s, ssrc, index, out)
	return out
}

// SetSendROC puts the sender's state of ssrc at rollover counter roc with
// seq the highest sequence number sent.
func (c *Context) SetSendROC(ssrc, roc uint32, seq uint16) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.out.find(ssrc)
	if s == nil {
		s = c.out.add(ssrc)
	}
	s.rtp.hi, s.rtp.seen = uint64(roc)<<16|uint64(seq), true
}

// SetSendRTCPIndex makes index the next SRTCP index sent as ssrc.
func (c *Context) SetSendRTCPIndex(ssrc, index uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.out.find(ssrc)
	if s == nil {
		s = c.out.add(ssrc)
	}
	s.rtcpNext = index
}
