package srtp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // HMAC-SHA1 is the authentication RFC 3711 defines for this suite; SHA-1 is not used bare.
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
)

// The crypto suite and its sizes (RFC 3711 §5, RFC 4568 §6.2.1).
const (
	Suite        = "AES_CM_128_HMAC_SHA1_80" // the one suite
	KeyLen       = 16                        // bytes of a master key
	SaltLen      = 14                        // bytes of a master salt
	TagLen       = 10                        // bytes of an authentication tag
	RTPOverhead  = TagLen                    // what ProtectRTP adds
	RTCPOverhead = 4 + TagLen                // what ProtectRTCP adds: E flag and index, then the tag
	MaxSources   = 8                         // SSRCs a Context keeps state for, each way
)

// authKeyLen is the length of a session authentication key: 160 bits (RFC
// 3711 §5.2).
const authKeyLen = sha1.Size

// The key derivation labels of RFC 3711 §4.3.1 and §4.3.2.
const (
	labelRTPKey   = 0
	labelRTPAuth  = 1
	labelRTPSalt  = 2
	labelRTCPKey  = 3
	labelRTCPAuth = 4
	labelRTCPSalt = 5
)

const hiddenKeys = "srtp.Keys(hidden)"

// Keys is a master key and salt. It has no exported field; under every fmt
// verb, as String() and as a slog value it is "srtp.Keys(hidden)".
type Keys struct {
	key  [KeyLen]byte
	salt [SaltLen]byte
}

// NewKeys draws a master key and salt from crypto/rand.
func NewKeys() Keys {
	var k Keys
	// crypto/rand.Read never returns an error: it ends the program instead.
	_, _ = rand.Read(k.key[:])
	_, _ = rand.Read(k.salt[:])
	return k
}

// Format writes "srtp.Keys(hidden)" under every verb and flag.
func (Keys) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, hiddenKeys) }

// String is "srtp.Keys(hidden)".
func (Keys) String() string { return hiddenKeys }

// LogValue is the string "srtp.Keys(hidden)".
func (Keys) LogValue() slog.Value { return slog.StringValue(hiddenKeys) }

// sessionKeys are the six keys RFC 3711 §4.3 derives from a master key and
// salt, at a key derivation rate of zero.
type sessionKeys struct {
	rtpKey   [KeyLen]byte
	rtpSalt  [SaltLen]byte
	rtpAuth  [authKeyLen]byte
	rtcpKey  [KeyLen]byte
	rtcpSalt [SaltLen]byte
	rtcpAuth [authKeyLen]byte
}

// deriveKeys runs the key derivation of RFC 3711 §4.3.1 for the six labels.
// With a rate of zero, "index DIV rate" is zero, so the PRF's input is the
// master salt with the label XORed into its eighth byte, times 2^16.
func deriveKeys(k Keys) sessionKeys {
	block := newAES(k.key[:])
	var sk sessionKeys
	derive(block, &k.salt, labelRTPKey, sk.rtpKey[:])
	derive(block, &k.salt, labelRTPAuth, sk.rtpAuth[:])
	derive(block, &k.salt, labelRTPSalt, sk.rtpSalt[:])
	derive(block, &k.salt, labelRTCPKey, sk.rtcpKey[:])
	derive(block, &k.salt, labelRTCPAuth, sk.rtcpAuth[:])
	derive(block, &k.salt, labelRTCPSalt, sk.rtcpSalt[:])
	return sk
}

// derive fills out, which is zero, with the first len(out) bytes of the
// AES-CM keystream whose IV is (salt XOR label*2^48) * 2^16.
func derive(block cipher.Block, salt *[SaltLen]byte, label byte, out []byte) {
	var iv [aes.BlockSize]byte
	copy(iv[:], salt[:])
	iv[7] ^= label
	cipher.NewCTR(block, iv[:]).XORKeyStream(out, out)
}

// newAES is aes.NewCipher for a key of KeyLen bytes, which cannot fail.
func newAES(key []byte) cipher.Block {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic("srtp: " + err.Error()) // a key size the caller got wrong: the text holds the size only
	}
	return block
}

// xorKeystream XORs buf with the AES-CM keystream of RFC 3711 §4.1.1 for one
// packet: IV = (salt * 2^16) XOR (SSRC * 2^64) XOR (index * 2^16), counted
// up from zero in its low 16 bits. iv is scratch. A packet is shorter than
// 2^16 blocks (the callers see to it), so the count never carries into the
// index.
func xorKeystream(block cipher.Block, iv *[aes.BlockSize]byte, salt *[SaltLen]byte, ssrc uint32, index uint64, buf []byte) {
	if len(buf) == 0 {
		return
	}
	copy(iv[:], salt[:])
	iv[14], iv[15] = 0, 0
	binary.BigEndian.PutUint32(iv[4:8], binary.BigEndian.Uint32(iv[4:8])^ssrc)
	// The index is 48 bits and sits in bytes 8 to 13: the low six bytes of
	// the eight at 6, whose top two (salt bytes 6 and 7) are XORed with zero.
	binary.BigEndian.PutUint64(iv[6:14], binary.BigEndian.Uint64(iv[6:14])^(index&(1<<48-1)))
	cipher.NewCTR(block, iv[:]).XORKeyStream(buf, buf)
}

// maxPacket is the longest packet a Context takes, 2^19 bytes: half of the
// 2^16 blocks one IV may produce (RFC 3711 §4.1.1). No datagram and no
// interleaved frame is longer than 2^16 bytes.
const maxPacket = 1 << 19
