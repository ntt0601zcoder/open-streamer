package srtp_test

import (
	"encoding/base64"
	"encoding/binary"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/srtp"
)

// exampleKey is the key and salt of RFC 4568's example, 30 bytes in base64.
const exampleKey = "WVNfX19zZW1jdGwgKCkgewkyMjA7fQp9CnVubGVz"

// otherKey is a second key and salt, for the wrong-key rows.
const otherKey = "d0RmdmcmVCspeEc3QGZiNWpVLFJhQX1cfHAwJSoj"

func keysOf(t testing.TB, b64 string) srtp.Keys {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(b64)
	require.NoError(t, err)
	return srtp.KeysFromBytes(raw)
}

// rtpOpts shapes a test RTP packet.
type rtpOpts struct {
	seq      uint16
	ssrc     uint32
	csrcs    int
	extWords int  // with ext: the extension's length in 32-bit words
	ext      bool // an extension header follows the CSRCs
	padding  int  // bytes of RTP padding, the count byte included
	payload  []byte
}

func rtpPacket(o rtpOpts) []byte {
	pkt := make([]byte, 12, 12+4*o.csrcs+4+4*o.extWords+len(o.payload)+o.padding)
	pkt[0] = 0x80 | byte(o.csrcs)
	pkt[1] = 96
	binary.BigEndian.PutUint16(pkt[2:], o.seq)
	binary.BigEndian.PutUint32(pkt[4:], 90000+uint32(o.seq))
	binary.BigEndian.PutUint32(pkt[8:], o.ssrc)
	for i := range o.csrcs {
		pkt = binary.BigEndian.AppendUint32(pkt, 0xC0000000+uint32(i))
	}
	if o.ext {
		pkt[0] |= 0x10
		pkt = append(pkt, 0xBE, 0xDE)
		pkt = binary.BigEndian.AppendUint16(pkt, uint16(o.extWords))
		for i := range 4 * o.extWords {
			pkt = append(pkt, 0xE0+byte(i))
		}
	}
	pkt = append(pkt, o.payload...)
	if o.padding > 0 {
		pkt[0] |= 0x20
		pkt = append(pkt, make([]byte, o.padding-1)...)
		pkt = append(pkt, byte(o.padding))
	}
	return pkt
}

// headerLen is the length of the clear part of an RTP packet made by rtpPacket.
func headerLen(o rtpOpts) int {
	n := 12 + 4*o.csrcs
	if o.ext {
		n += 4 + 4*o.extWords
	}
	return n
}

func simpleRTP(seq uint16, ssrc uint32) []byte {
	return rtpPacket(rtpOpts{seq: seq, ssrc: ssrc, payload: []byte("sixteen byte pay" + "load and a tail")})
}

// senderReport is a 28-byte RTCP sender report with no report block.
func senderReport(ssrc uint32, n uint32) []byte {
	pkt := []byte{0x80, 200, 0, 6}
	pkt = binary.BigEndian.AppendUint32(pkt, ssrc)
	pkt = binary.BigEndian.AppendUint64(pkt, 0xE0E1E2E3E4E5E6E7) // NTP
	pkt = binary.BigEndian.AppendUint32(pkt, 90000+n)            // RTP time
	pkt = binary.BigEndian.AppendUint32(pkt, n)                  // packets
	pkt = binary.BigEndian.AppendUint32(pkt, 1200*n)             // octets
	return pkt
}

// compound is a sender report, an SDES with a CNAME and a BYE.
func compound(ssrc uint32) []byte {
	pkt := senderReport(ssrc, 7)
	pkt = append(pkt, 0x81, 202, 0, 3)
	pkt = binary.BigEndian.AppendUint32(pkt, ssrc)
	pkt = append(pkt, 1, 5, 'c', 'n', 'a', 'm', 'e', 0)
	pkt = append(pkt, 0x81, 203, 0, 1)
	pkt = binary.BigEndian.AppendUint32(pkt, ssrc)
	return pkt
}

func clone(b []byte) []byte { return append([]byte(nil), b...) }

// spare is a copy of b with room behind it, for the in-place calls.
func spare(b []byte) []byte {
	return append(make([]byte, 0, len(b)+srtp.RTCPOverhead), b...)
}

func mustProtectRTP(t testing.TB, c *srtp.Context, pkt []byte) []byte {
	t.Helper()
	out, err := c.ProtectRTP(nil, pkt)
	require.NoError(t, err)
	return out
}

func mustProtectRTCP(t testing.TB, c *srtp.Context, pkt []byte) []byte {
	t.Helper()
	out, err := c.ProtectRTCP(nil, pkt)
	require.NoError(t, err)
	return out
}
