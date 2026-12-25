package srtp_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // HMAC-SHA1 is the authentication RFC 3711 defines for this suite.
	"encoding/binary"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/srtp"
)

func TestRoundTripRTP(t *testing.T) {
	big := make([]byte, 1200)
	for i := range big {
		big[i] = byte(i*7 + 3)
	}
	rows := []struct {
		name string
		o    rtpOpts
	}{
		{"plain header", rtpOpts{seq: 10, ssrc: 0x01020304, payload: []byte("a payload of some bytes")}},
		{"3 CSRCs", rtpOpts{seq: 11, ssrc: 0x01020304, csrcs: 3, payload: []byte("a payload of some bytes")}},
		{"extension", rtpOpts{seq: 12, ssrc: 0x01020304, ext: true, extWords: 2, payload: []byte("a payload of some bytes")}},
		{"empty extension", rtpOpts{seq: 13, ssrc: 0x01020304, ext: true, payload: []byte("a payload of some bytes")}},
		{"CSRCs and extension", rtpOpts{seq: 14, ssrc: 0x01020304, csrcs: 15, ext: true, extWords: 1, payload: []byte("p")}},
		{"padding", rtpOpts{seq: 15, ssrc: 0x01020304, padding: 7, payload: []byte("a payload of some bytes")}},
		{"empty payload", rtpOpts{seq: 16, ssrc: 0x01020304}},
		{"1200 bytes", rtpOpts{seq: 17, ssrc: 0x01020304, payload: big}},
	}
	k := keysOf(t, exampleKey)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			tx, rx := srtp.NewContext(k), srtp.NewContext(k)
			plain := rtpPacket(row.o)
			hdr := headerLen(row.o)
			orig := clone(plain)

			prot, err := tx.ProtectRTP(nil, plain)
			require.NoError(t, err)
			require.Equal(t, orig, plain, "the input is not written when dst is another slice")
			require.Len(t, prot, len(plain)+srtp.RTPOverhead)
			require.Equal(t, 10, srtp.RTPOverhead)
			require.Equal(t, plain[:hdr], prot[:hdr], "the header is clear")
			body, enc := plain[hdr:], prot[hdr:len(plain)]
			if len(body) >= 8 {
				require.NotEqual(t, body, enc)
				diff := 0
				for i := range body {
					if body[i] != enc[i] {
						diff++
					}
				}
				require.Greater(t, diff, len(body)*3/4, "the payload is encrypted")
			}
			if row.o.padding > 0 {
				pad := plain[len(plain)-row.o.padding:]
				require.Equal(t, byte(row.o.padding), pad[len(pad)-1])
				require.NotEqual(t, pad, prot[len(plain)-row.o.padding:len(plain)], "the padding is encrypted")
				require.NotEqual(t, byte(row.o.padding), prot[len(plain)-1], "the count byte is encrypted")
				require.NotZero(t, prot[0]&0x20, "the P bit stays")
			}

			got, err := rx.UnprotectRTP(nil, prot)
			require.NoError(t, err)
			require.Equal(t, orig, got)

			// In place, both ways, gives the same bytes.
			tx2, rx2 := srtp.NewContext(k), srtp.NewContext(k)
			buf := spare(plain)
			prot2, err := tx2.ProtectRTP(buf[:0], buf)
			require.NoError(t, err)
			require.Equal(t, prot, prot2)
			require.Same(t, &buf[0], &prot2[0], "no allocation with spare capacity")
			got2, err := rx2.UnprotectRTP(prot2[:0], prot2)
			require.NoError(t, err)
			require.Equal(t, orig, got2)
			require.Same(t, &prot2[0], &got2[0])

			// Without spare capacity Protect allocates and leaves the input.
			tight := clone(plain)[:len(plain):len(plain)]
			prot3, err := srtp.NewContext(k).ProtectRTP(tight[:0], tight)
			require.NoError(t, err)
			require.Equal(t, prot, prot3)
			require.Equal(t, orig, tight)

			// Appended behind what dst holds.
			prefix := []byte("prefix")
			prot4, err := srtp.NewContext(k).ProtectRTP(clone(prefix), plain)
			require.NoError(t, err)
			require.Equal(t, append(clone(prefix), prot...), prot4)
			got4, err := srtp.NewContext(k).UnprotectRTP(clone(prefix), prot)
			require.NoError(t, err)
			require.Equal(t, append(clone(prefix), orig...), got4)

			// In place behind what dst holds, with room for exactly the
			// packet and its tag: a batch protected where it was marshalled.
			// What lies behind that room is out of reach.
			batch := append(append(append(clone(prefix), plain...), make([]byte, srtp.RTPOverhead)...), "behind"...)
			end := len(prefix) + len(plain) + srtp.RTPOverhead
			prot5, err := srtp.NewContext(k).ProtectRTP(batch[:len(prefix):end], batch[len(prefix):len(prefix)+len(plain)])
			require.NoError(t, err)
			require.Same(t, &batch[0], &prot5[0], "no allocation")
			require.Equal(t, append(clone(prefix), prot...), prot5)
			require.Equal(t, "behind", string(batch[end:]))
		})
	}
}

// The tag is HMAC-SHA1 over the packet and the ROC, cut to 80 bits, and the
// payload is the plain one XOR the keystream of the packet's index: computed
// here from the session keys, for a packet at ROC 1.
func TestRTPWire(t *testing.T) {
	k := keysOf(t, exampleKey)
	tx := srtp.NewContext(k)
	sk := tx.SessionKeys()
	const ssrc = 0xCAFEBABE
	tx.SetSendROC(ssrc, 0, 65535)
	plain := rtpPacket(rtpOpts{seq: 2, ssrc: ssrc, csrcs: 1, payload: []byte("the payload at rollover one")})
	prot := mustProtectRTP(t, tx, plain)

	hdr := 16
	ks := srtp.Keystream(sk.RTPKey, sk.RTPSalt, ssrc, 1<<16|2, len(plain)-hdr)
	want := clone(plain)
	for i := range ks {
		want[hdr+i] ^= ks[i]
	}
	require.Equal(t, want, prot[:len(plain)])
	mac := hmac.New(sha1.New, sk.RTPAuth)
	mac.Write(want)
	mac.Write([]byte{0, 0, 0, 1})
	require.Equal(t, mac.Sum(nil)[:srtp.TagLen], prot[len(plain):])
}

func rtcpIndex(pkt []byte) (e bool, index uint32) {
	w := binary.BigEndian.Uint32(pkt[len(pkt)-srtp.RTCPOverhead:])
	return w>>31 == 1, w & 0x7FFFFFFF
}

func TestRoundTripRTCP(t *testing.T) {
	k := keysOf(t, exampleKey)
	const ssrc = 0x0A0B0C0D
	for _, row := range []struct {
		name  string
		plain []byte
	}{
		{"sender report", senderReport(ssrc, 3)},
		{"SR, SDES and BYE", compound(ssrc)},
		{"header only", senderReport(ssrc, 3)[:8]},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx, rx := srtp.NewContext(k), srtp.NewContext(k)
			orig := clone(row.plain)
			var first []byte
			for want := range uint32(3) {
				prot, err := tx.ProtectRTCP(nil, row.plain)
				require.NoError(t, err)
				require.Equal(t, orig, row.plain)
				require.Len(t, prot, len(orig)+srtp.RTCPOverhead)
				require.Equal(t, 14, srtp.RTCPOverhead)
				require.Equal(t, orig[:8], prot[:8], "the first 8 bytes are clear")
				if len(orig) >= 16 {
					require.NotEqual(t, orig[8:], prot[8:len(orig)])
				}
				e, index := rtcpIndex(prot)
				require.True(t, e, "the E bit")
				require.Equal(t, want, index)
				if want == 0 {
					first = prot
				} else if len(orig) >= 16 {
					require.NotEqual(t, first[8:len(orig)], prot[8:len(orig)], "another index, another keystream")
				}
				got, err := rx.UnprotectRTCP(nil, prot)
				require.NoError(t, err)
				require.Equal(t, orig, got)
			}

			tx2, rx2 := srtp.NewContext(k), srtp.NewContext(k)
			buf := spare(row.plain)
			prot2, err := tx2.ProtectRTCP(buf[:0], buf)
			require.NoError(t, err)
			require.Equal(t, first, prot2)
			require.Same(t, &buf[0], &prot2[0])
			got2, err := rx2.UnprotectRTCP(prot2[:0], prot2)
			require.NoError(t, err)
			require.Equal(t, orig, got2)

			tight := clone(row.plain)[:len(orig):len(orig)]
			prot3, err := srtp.NewContext(k).ProtectRTCP(tight[:0], tight)
			require.NoError(t, err)
			require.Equal(t, first, prot3)
			require.Equal(t, orig, tight)

			prot4, err := srtp.NewContext(k).ProtectRTCP([]byte("prefix"), row.plain)
			require.NoError(t, err)
			require.Equal(t, append([]byte("prefix"), first...), prot4)
			got4, err := srtp.NewContext(k).UnprotectRTCP([]byte("prefix"), first)
			require.NoError(t, err)
			require.Equal(t, append([]byte("prefix"), orig...), got4)
		})
	}
}

// plainSRTCP is an SRTCP packet with the E flag clear: the compound in clear,
// the index, and a right tag.
func plainSRTCP(authKey, compound []byte, index uint32) []byte {
	pkt := binary.BigEndian.AppendUint32(clone(compound), index&0x7FFFFFFF)
	mac := hmac.New(sha1.New, authKey)
	mac.Write(pkt)
	return append(pkt, mac.Sum(nil)[:srtp.TagLen]...)
}

func TestRTCPUnencrypted(t *testing.T) {
	k := keysOf(t, exampleKey)
	rx := srtp.NewContext(k)
	sk := rx.SessionKeys()
	plain := compound(0x0A0B0C0D)

	pkt := plainSRTCP(sk.RTCPAuth, plain, 5)
	got, err := rx.UnprotectRTCP(nil, pkt)
	require.NoError(t, err)
	require.Equal(t, plain, got)

	_, err = rx.UnprotectRTCP(nil, pkt)
	require.ErrorIs(t, err, srtp.ErrReplay)

	bad := plainSRTCP(sk.RTPAuth, plain, 6)
	_, err = rx.UnprotectRTCP(nil, bad)
	require.ErrorIs(t, err, srtp.ErrAuth, "the tag is under the SRTCP key, not the SRTP one")

	// The tag of an encrypted packet is the same construction.
	tx := srtp.NewContext(k)
	prot := mustProtectRTCP(t, tx, plain)
	mac := hmac.New(sha1.New, sk.RTCPAuth)
	mac.Write(prot[:len(prot)-srtp.TagLen])
	require.Equal(t, mac.Sum(nil)[:srtp.TagLen], prot[len(prot)-srtp.TagLen:])
	ks := srtp.Keystream(sk.RTCPKey, sk.RTCPSalt, 0x0A0B0C0D, 0, len(plain)-8)
	for i := range ks {
		require.Equal(t, plain[8+i]^ks[i], prot[8+i], "byte %d", 8+i)
	}
}

func TestIndexAcrossWrap(t *testing.T) {
	k := keysOf(t, exampleKey)
	tx, rx := srtp.NewContext(k), srtp.NewContext(k)
	const ssrc, first, count = 0x51525354, 65000, 140000

	type sent struct{ plain, prot []byte }
	pkts := make([]sent, count)
	for i := range pkts {
		plain := rtpPacket(rtpOpts{seq: uint16(first + i), ssrc: ssrc, payload: binary.BigEndian.AppendUint32(nil, uint32(i))})
		pkts[i] = sent{plain, mustProtectRTP(t, tx, plain)}
	}

	// The order of arrival: every 50th lost, the neighbours at 65535/0
	// swapped at every wrap, and one packet 40 late.
	const late = 3000
	var order []int
	for i := 0; i < count; i++ {
		seq := uint16(first + i)
		switch {
		case i%50 == 49:
			continue
		case seq == 65535:
			require.NotEqual(t, 49, (i+1)%50)
			order = append(order, i+1, i)
			i++
			continue
		case i == late:
			continue
		}
		order = append(order, i)
		if i == late+40 {
			order = append(order, late)
		}
	}
	wraps, swaps := 0, 0
	for n, i := range order {
		if n > 0 && order[n-1] > i {
			swaps++
		}
		if uint16(first+i) == 0 {
			wraps++
		}
	}
	require.Equal(t, 3, wraps, "65000, 536 packets to the first wrap, then two more in 140000")
	require.Equal(t, 4, swaps, "one at each wrap and the late packet")
	require.Len(t, order, count-count/50)

	for _, i := range order {
		got, err := rx.UnprotectRTP(nil, pkts[i].prot)
		require.NoError(t, err, "packet %d, sequence %d", i, uint16(first+i))
		require.Equal(t, pkts[i].plain, got)
	}

	// Every one of them is now a replay or behind the window.
	for _, i := range []int{0, 535, 536, late, count - 100, count - 2} {
		_, err := rx.UnprotectRTP(nil, pkts[i].prot)
		require.ErrorIs(t, err, srtp.ErrReplay, "packet %d", i)
	}
}

func TestIndexFirstPacketsSwapped(t *testing.T) {
	k := keysOf(t, exampleKey)
	for _, first := range []uint16{0x7FFF, 0, 1, 0x7FFE, 12345} {
		tx, rx := srtp.NewContext(k), srtp.NewContext(k)
		a := mustProtectRTP(t, tx, simpleRTP(first, 9))
		b := mustProtectRTP(t, tx, simpleRTP(first+1, 9))
		c := mustProtectRTP(t, tx, simpleRTP(first+2, 9))
		for _, p := range [][]byte{b, a, c} {
			_, err := rx.UnprotectRTP(nil, p)
			require.NoError(t, err, "first sequence %#x", first)
		}
	}
}

// A sender may send out of order (a retransmission): the index is estimated
// from the highest sequence sent, so the bytes are those of the first send.
func TestSenderOutOfOrder(t *testing.T) {
	k := keysOf(t, exampleKey)
	tx, ref := srtp.NewContext(k), srtp.NewContext(k)
	want := make([][]byte, 0, 4)
	for _, seq := range []uint16{65534, 65535, 0, 1} {
		want = append(want, mustProtectRTP(t, ref, simpleRTP(seq, 9)))
	}
	for _, i := range []int{0, 2, 1, 3, 1, 2} {
		seq := []uint16{65534, 65535, 0, 1}[i]
		require.Equal(t, want[i], mustProtectRTP(t, tx, simpleRTP(seq, 9)), "sequence %d", seq)
	}
}

// At rollover counter 0 a sequence number more than 2^15 ahead of the highest
// sent would be estimated at the counter before, which does not exist: it is
// refused, nothing moves, and the packets in order go on at counter 0.
func TestSenderStraySequence(t *testing.T) {
	k := keysOf(t, exampleKey)
	const ssrc = 0x41424344
	for _, row := range []struct {
		first, stray uint16
		// after is how many packets in order follow the stray one: a few,
		// or, for one row, enough to run through the first wrap.
		after int
	}{
		{10, 65530, 3},
		{100, 40000, 70000},
		{0, 32769, 3},
		{32767, 65535, 0}, // 32768 ahead is the furthest that is still ROC 0
	} {
		tx, ref, rx := srtp.NewContext(k), srtp.NewContext(k), srtp.NewContext(k)
		first := mustProtectRTP(t, tx, simpleRTP(row.first, ssrc))
		require.Equal(t, first, mustProtectRTP(t, ref, simpleRTP(row.first, ssrc)))

		orig := simpleRTP(row.stray, ssrc)
		pkt := spare(orig)
		out, err := tx.ProtectRTP(pkt[:0], pkt)
		if int(row.stray)-int(row.first) <= 32768 {
			require.NoError(t, err, "%d then %d", row.first, row.stray)
			continue
		}
		require.ErrorIs(t, err, srtp.ErrMalformed, "%d then %d", row.first, row.stray)
		require.Empty(t, out)
		require.Equal(t, orig, pkt, "a refused packet is not written")

		// The next packets in order protect at ROC 0, as if the stray one
		// had never been offered: the same bytes as a sender that never
		// saw it, and a fresh receiver reads them. The reference sender
		// and the receiver see the sampled packets only, which are near
		// enough to each other for both to follow the rollover counter.
		_, err = rx.UnprotectRTP(nil, first)
		require.NoError(t, err)
		for i := 1; i <= row.after; i++ {
			seq := row.first + uint16(i)
			prot, err := tx.ProtectRTP(nil, simpleRTP(seq, ssrc))
			require.NoError(t, err, "%d then %d: packet %d after it", row.first, row.stray, i)
			if i <= 3 || i%997 == 0 || i == row.after {
				require.Equal(t, mustProtectRTP(t, ref, simpleRTP(seq, ssrc)), prot, "packet %d", i)
				got, err := rx.UnprotectRTP(nil, prot)
				require.NoError(t, err, "packet %d", i)
				require.Equal(t, simpleRTP(seq, ssrc), got)
			}
		}
		if row.after < 1<<16 {
			continue
		}
		// The session ran on through its first wrap. Now the counter
		// before exists, and a late packet of it is protected there.
		mustProtectRTP(t, tx, simpleRTP(row.first+60000, ssrc))
	}
}

func TestReplay(t *testing.T) {
	k := keysOf(t, exampleKey)
	const ssrc = 0x61626364

	t.Run("SRTP", func(t *testing.T) {
		tx, rx := srtp.NewContext(k), srtp.NewContext(k)
		pkts := make([][]byte, 0, 400)
		for i := range 400 {
			pkts = append(pkts, mustProtectRTP(t, tx, simpleRTP(uint16(65436+i), ssrc))) // wraps at 100
		}
		for _, high := range []int{80, 120, 250} {
			_, err := rx.UnprotectRTP(nil, pkts[high])
			require.NoError(t, err)
			_, err = rx.UnprotectRTP(nil, pkts[high])
			require.ErrorIs(t, err, srtp.ErrReplay, "twice")
			_, err = rx.UnprotectRTP(nil, pkts[high-64])
			require.ErrorIs(t, err, srtp.ErrReplay, "64 behind")
			_, err = rx.UnprotectRTP(nil, pkts[high-63])
			require.NoError(t, err, "63 behind, unseen")
			_, err = rx.UnprotectRTP(nil, pkts[high-63])
			require.ErrorIs(t, err, srtp.ErrReplay, "63 behind, seen")
			_, err = rx.UnprotectRTP(nil, pkts[high-1])
			require.NoError(t, err, "1 behind, unseen")
			_, err = rx.UnprotectRTP(nil, pkts[high-1])
			require.ErrorIs(t, err, srtp.ErrReplay, "1 behind, seen")
		}
		// A jump of more than the window: what was seen is behind it, and
		// the window is empty but for the new highest.
		_, err := rx.UnprotectRTP(nil, pkts[399])
		require.NoError(t, err)
		_, err = rx.UnprotectRTP(nil, pkts[250])
		require.ErrorIs(t, err, srtp.ErrReplay)
		_, err = rx.UnprotectRTP(nil, pkts[335])
		require.ErrorIs(t, err, srtp.ErrReplay)
		for _, i := range []int{336, 398, 360} {
			_, err = rx.UnprotectRTP(nil, pkts[i])
			require.NoError(t, err, "packet %d", i)
			_, err = rx.UnprotectRTP(nil, pkts[i])
			require.ErrorIs(t, err, srtp.ErrReplay, "packet %d", i)
		}
	})

	t.Run("SRTCP", func(t *testing.T) {
		tx, rx := srtp.NewContext(k), srtp.NewContext(k)
		pkts := make([][]byte, 0, 300)
		for i := range 300 {
			pkts = append(pkts, mustProtectRTCP(t, tx, senderReport(ssrc, uint32(i))))
		}
		for _, high := range []int{80, 120, 250} {
			_, err := rx.UnprotectRTCP(nil, pkts[high])
			require.NoError(t, err)
			_, err = rx.UnprotectRTCP(nil, pkts[high])
			require.ErrorIs(t, err, srtp.ErrReplay, "twice")
			_, err = rx.UnprotectRTCP(nil, pkts[high-64])
			require.ErrorIs(t, err, srtp.ErrReplay, "64 behind")
			_, err = rx.UnprotectRTCP(nil, pkts[high-63])
			require.NoError(t, err, "63 behind, unseen")
			_, err = rx.UnprotectRTCP(nil, pkts[high-63])
			require.ErrorIs(t, err, srtp.ErrReplay, "63 behind, seen")
		}
		_, err := rx.UnprotectRTCP(nil, pkts[0])
		require.ErrorIs(t, err, srtp.ErrReplay)
	})

	// The two windows of one SSRC are apart: RTCP index 5 is not RTP index 5.
	t.Run("apart", func(t *testing.T) {
		tx, rx := srtp.NewContext(k), srtp.NewContext(k)
		for i := range 6 {
			rtp := mustProtectRTP(t, tx, simpleRTP(uint16(i), ssrc))
			rtcp := mustProtectRTCP(t, tx, senderReport(ssrc, uint32(i)))
			_, err := rx.UnprotectRTCP(nil, rtcp)
			require.NoError(t, err)
			_, err = rx.UnprotectRTP(nil, rtp)
			require.NoError(t, err)
		}
	})
}

// tamper flips every bit of prot in turn and checks the error against
// allowed(byte offset), that the packet passed in is unchanged, in place and
// not, and that the untouched packet still unprotects afterwards.
func tamper(t *testing.T, prot []byte, unprotect func(dst, pkt []byte) ([]byte, error), allowed func(off int) []error) {
	t.Helper()
	counts := map[error]int{}
	for off := range prot {
		for bit := range 8 {
			bad := clone(prot)
			bad[off] ^= 1 << bit
			for _, inPlace := range []bool{false, true} {
				in := clone(bad)
				dst := []byte(nil)
				if inPlace {
					dst = in[:0]
				}
				out, err := unprotect(dst, in)
				require.Error(t, err, "byte %d bit %d", off, bit)
				ok := false
				for _, want := range allowed(off) {
					if errors.Is(err, want) {
						ok = true
						counts[want]++
					}
				}
				require.True(t, ok, "byte %d bit %d: %v", off, bit, err)
				require.Equal(t, bad, in, "byte %d bit %d: the packet was written", off, bit)
				require.Empty(t, out, "byte %d bit %d", off, bit)
			}
		}
	}
	require.Positive(t, counts[srtp.ErrAuth])
	require.Positive(t, counts[srtp.ErrMalformed])
	require.Positive(t, counts[srtp.ErrReplay])
	_, err := unprotect(nil, prot)
	require.NoError(t, err, "the untouched packet")
}

func TestTamper(t *testing.T) {
	k := keysOf(t, exampleKey)
	const ssrc = 0x71727374

	t.Run("RTP", func(t *testing.T) {
		tx, rx := srtp.NewContext(k), srtp.NewContext(k)
		// The receiver has seen sequences 1000 to 1008; 1009 is the victim.
		for seq := uint16(1000); seq < 1009; seq++ {
			_, err := rx.UnprotectRTP(nil, mustProtectRTP(t, tx, simpleRTP(seq, ssrc)))
			require.NoError(t, err)
		}
		prot := mustProtectRTP(t, tx, rtpPacket(rtpOpts{seq: 1009, ssrc: ssrc, csrcs: 1, ext: true, extWords: 1, payload: []byte("payload")}))
		tamper(t, prot, rx.UnprotectRTP, func(off int) []error {
			switch off {
			case 0: // version, padding, extension and CSRC count
				return []error{srtp.ErrMalformed, srtp.ErrAuth}
			case 2, 3: // the sequence number moves the index
				return []error{srtp.ErrReplay, srtp.ErrAuth}
			case 18, 19: // the extension's length
				return []error{srtp.ErrMalformed, srtp.ErrAuth}
			}
			return []error{srtp.ErrAuth}
		})
	})

	t.Run("RTCP", func(t *testing.T) {
		tx, rx := srtp.NewContext(k), srtp.NewContext(k)
		for i := range 9 {
			_, err := rx.UnprotectRTCP(nil, mustProtectRTCP(t, tx, senderReport(ssrc, uint32(i))))
			require.NoError(t, err)
		}
		prot := mustProtectRTCP(t, tx, compound(ssrc))
		n := len(prot)
		tamper(t, prot, rx.UnprotectRTCP, func(off int) []error {
			switch {
			case off == 0:
				return []error{srtp.ErrMalformed, srtp.ErrAuth}
			case off >= n-srtp.RTCPOverhead && off < n-srtp.TagLen: // the E flag and the index
				return []error{srtp.ErrReplay, srtp.ErrAuth}
			}
			return []error{srtp.ErrAuth}
		})
	})

	// Cut short or grown, a packet does not authenticate.
	t.Run("length", func(t *testing.T) {
		tx, rx := srtp.NewContext(k), srtp.NewContext(k)
		rtp := mustProtectRTP(t, tx, simpleRTP(1, ssrc))
		rtcp := mustProtectRTCP(t, tx, compound(ssrc))
		for cut := 1; cut < len(rtp); cut++ {
			_, err := rx.UnprotectRTP(nil, rtp[:len(rtp)-cut])
			require.Error(t, err)
			require.True(t, errors.Is(err, srtp.ErrAuth) || errors.Is(err, srtp.ErrMalformed), "%v", err)
		}
		for cut := 1; cut < len(rtcp); cut++ {
			_, err := rx.UnprotectRTCP(nil, rtcp[:len(rtcp)-cut])
			require.Error(t, err)
			require.True(t, errors.Is(err, srtp.ErrAuth) || errors.Is(err, srtp.ErrMalformed), "%v", err)
		}
		_, err := rx.UnprotectRTP(nil, append(clone(rtp), 0))
		require.ErrorIs(t, err, srtp.ErrAuth)
		_, err = rx.UnprotectRTCP(nil, append(clone(rtcp), 0, 0, 0, 0))
		require.ErrorIs(t, err, srtp.ErrAuth)
		_, err = rx.UnprotectRTP(nil, rtp)
		require.NoError(t, err)
		_, err = rx.UnprotectRTCP(nil, rtcp)
		require.NoError(t, err)
		// One kind is not the other.
		_, err = rx.UnprotectRTCP(nil, mustProtectRTP(t, tx, simpleRTP(2, ssrc)))
		require.ErrorIs(t, err, srtp.ErrAuth)
		_, err = rx.UnprotectRTP(nil, mustProtectRTCP(t, tx, compound(ssrc)))
		require.ErrorIs(t, err, srtp.ErrAuth)
	})
}

func TestWrongKey(t *testing.T) {
	tx, rx := srtp.NewContext(keysOf(t, exampleKey)), srtp.NewContext(keysOf(t, exampleKey))
	wrong := srtp.NewContext(keysOf(t, otherKey))
	plainRTP, plainRTCP := simpleRTP(7, 1), compound(1)
	rtp, rtcp := mustProtectRTP(t, tx, plainRTP), mustProtectRTCP(t, tx, plainRTCP)
	rtp0, rtcp0 := clone(rtp), clone(rtcp)

	for range 3 {
		_, err := wrong.UnprotectRTP(rtp[:0], rtp)
		require.ErrorIs(t, err, srtp.ErrAuth)
		_, err = wrong.UnprotectRTCP(rtcp[:0], rtcp)
		require.ErrorIs(t, err, srtp.ErrAuth)
	}
	require.Equal(t, rtp0, rtp)
	require.Equal(t, rtcp0, rtcp)

	got, err := rx.UnprotectRTP(nil, rtp)
	require.NoError(t, err)
	require.Equal(t, plainRTP, got)
	got, err = rx.UnprotectRTCP(nil, rtcp)
	require.NoError(t, err)
	require.Equal(t, plainRTCP, got)
}

func TestMalformed(t *testing.T) {
	k := keysOf(t, exampleKey)
	c := srtp.NewContext(k)
	tag := make([]byte, srtp.TagLen)

	v1 := simpleRTP(1, 1)
	v1[0] = 0x40
	csrcPast := rtpPacket(rtpOpts{seq: 1, ssrc: 1})
	csrcPast[0] |= 3 // 3 CSRCs, none there
	extPast := rtpPacket(rtpOpts{seq: 1, ssrc: 1, ext: true, extWords: 1})
	extPast[15] = 2 // 2 words, one there
	extCut := rtpPacket(rtpOpts{seq: 1, ssrc: 1})
	extCut[0] |= 0x10 // an extension, no room for its header
	extCut = append(extCut, 0xBE, 0xDE)

	rtpRows := map[string][]byte{
		"nil": nil, "empty": {}, "1 byte": {0x80}, "11 bytes": simpleRTP(1, 1)[:11],
		"version 1": v1, "version 0": make([]byte, 40), "version 3": append([]byte{0xC0}, make([]byte, 40)...),
		"CSRC count past the end": csrcPast, "extension length past the end": extPast, "extension header cut": extCut,
	}
	for name, pkt := range rtpRows {
		orig := clone(pkt)
		out, err := c.ProtectRTP(nil, pkt)
		require.ErrorIs(t, err, srtp.ErrMalformed, "protect %s", name)
		require.Empty(t, out)
		_, err = c.UnprotectRTP(nil, pkt)
		require.ErrorIs(t, err, srtp.ErrMalformed, "unprotect %s", name)
		_, err = c.UnprotectRTP(nil, append(clone(pkt), tag...))
		require.ErrorIs(t, err, srtp.ErrMalformed, "unprotect %s with a tag", name)
		require.True(t, bytes.Equal(orig, pkt))
	}

	// Shorter than its header plus the tag.
	for _, o := range []rtpOpts{
		{seq: 1, ssrc: 1},
		{seq: 1, ssrc: 1, csrcs: 2},
		{seq: 1, ssrc: 1, ext: true, extWords: 3},
	} {
		whole := rtpPacket(o)
		for extra := range srtp.TagLen {
			_, err := c.UnprotectRTP(nil, append(clone(whole), tag[:extra]...))
			require.ErrorIs(t, err, srtp.ErrMalformed, "header %d and %d bytes", len(whole), extra)
		}
		_, err := c.UnprotectRTP(nil, append(clone(whole), tag...))
		require.ErrorIs(t, err, srtp.ErrAuth, "header and a tag is a shape")
	}

	rtcpV1 := senderReport(1, 1)
	rtcpV1[0] = 0x40
	for name, pkt := range map[string][]byte{
		"nil": nil, "1 byte": {0x80}, "7 bytes": senderReport(1, 1)[:7], "version 1": rtcpV1,
	} {
		_, err := c.ProtectRTCP(nil, pkt)
		require.ErrorIs(t, err, srtp.ErrMalformed, "protect %s", name)
		_, err = c.UnprotectRTCP(nil, pkt)
		require.ErrorIs(t, err, srtp.ErrMalformed, "unprotect %s", name)
	}
	for n := range 8 + 4 + srtp.TagLen {
		pkt := append([]byte{0x80, 200}, make([]byte, 40)...)[:n]
		_, err := c.UnprotectRTCP(nil, pkt)
		require.ErrorIs(t, err, srtp.ErrMalformed, "%d bytes", n)
	}
	_, err := c.UnprotectRTCP(nil, append([]byte{0x80, 200}, make([]byte, 20)...))
	require.ErrorIs(t, err, srtp.ErrAuth, "22 bytes is a shape")
	_, err = c.UnprotectRTCP(nil, append(clone(rtcpV1), make([]byte, 14)...))
	require.ErrorIs(t, err, srtp.ErrMalformed)

	// A packet whose encrypted part could pass the 2^16 blocks of one IV.
	huge := make([]byte, 1<<19+1)
	huge[0] = 0x80
	_, err = c.ProtectRTP(nil, huge)
	require.ErrorIs(t, err, srtp.ErrMalformed)
	_, err = c.UnprotectRTP(nil, huge)
	require.ErrorIs(t, err, srtp.ErrMalformed)
	_, err = c.ProtectRTCP(nil, huge)
	require.ErrorIs(t, err, srtp.ErrMalformed)
	_, err = c.UnprotectRTCP(nil, huge)
	require.ErrorIs(t, err, srtp.ErrMalformed)
	_, err = c.ProtectRTP(nil, huge[:1<<19])
	require.NoError(t, err)
	_, err = c.ProtectRTCP(nil, huge[:1<<19])
	require.NoError(t, err)

	// No call above made a source but the two that passed.
	for i := range uint32(srtp.MaxSources - 1) {
		mustProtectRTP(t, c, simpleRTP(1, 100+i))
	}
	_, err = c.ProtectRTP(nil, simpleRTP(1, 999))
	require.ErrorIs(t, err, srtp.ErrSources)
}

func TestExhausted(t *testing.T) {
	k := keysOf(t, exampleKey)
	const ssrc = 0x81828384

	tx, rx := srtp.NewContext(k), srtp.NewContext(k)
	tx.SetSendROC(ssrc, 1<<32-1, 65535)
	orig := simpleRTP(0, ssrc)
	pkt := spare(orig)
	out, err := tx.ProtectRTP(pkt[:0], pkt)
	require.ErrorIs(t, err, srtp.ErrExhausted)
	require.Empty(t, out)
	require.Equal(t, orig, pkt, "a refused packet is not written")
	_, err = tx.ProtectRTP(nil, simpleRTP(100, ssrc))
	require.ErrorIs(t, err, srtp.ErrExhausted, "it stays exhausted")
	// The last index of the key is still protected, and another source is not exhausted.
	last := mustProtectRTP(t, tx, simpleRTP(65535, ssrc))
	mustProtectRTP(t, tx, simpleRTP(0, ssrc+1))
	// The receiver starts at ROC 0, as SDES gives it no other: it cannot read that packet.
	_, err = rx.UnprotectRTP(nil, last)
	require.ErrorIs(t, err, srtp.ErrAuth)

	// One before the end: the wrap into the last ROC passes.
	tx = srtp.NewContext(k)
	tx.SetSendROC(ssrc, 1<<32-2, 65535)
	mustProtectRTP(t, tx, simpleRTP(0, ssrc))
	mustProtectRTP(t, tx, simpleRTP(30000, ssrc))
	mustProtectRTP(t, tx, simpleRTP(60000, ssrc))
	_, err = tx.ProtectRTP(nil, simpleRTP(0, ssrc))
	require.ErrorIs(t, err, srtp.ErrExhausted)

	tx = srtp.NewContext(k)
	tx.SetSendRTCPIndex(ssrc, 1<<31-1)
	prot := mustProtectRTCP(t, tx, senderReport(ssrc, 1))
	e, index := rtcpIndex(prot)
	require.True(t, e)
	require.Equal(t, uint32(1<<31-1), index)
	got, err := rx.UnprotectRTCP(nil, prot)
	require.NoError(t, err)
	require.Equal(t, senderReport(ssrc, 1), got)
	for range 2 {
		orig := senderReport(ssrc, 2)
		pkt := spare(orig)
		out, err := tx.ProtectRTCP(pkt[:0], pkt)
		require.ErrorIs(t, err, srtp.ErrExhausted)
		require.Empty(t, out)
		require.Equal(t, orig, pkt)
	}
	mustProtectRTCP(t, tx, senderReport(ssrc+1, 1))
}

func TestSources(t *testing.T) {
	k := keysOf(t, exampleKey)
	require.Equal(t, 8, srtp.MaxSources)

	t.Run("protect", func(t *testing.T) {
		tx := srtp.NewContext(k)
		for i := range uint32(srtp.MaxSources) {
			if i%2 == 0 {
				mustProtectRTP(t, tx, simpleRTP(1, 100+i))
			} else {
				mustProtectRTCP(t, tx, senderReport(100+i, 1))
			}
		}
		orig := simpleRTP(1, 999)
		pkt := spare(orig)
		_, err := tx.ProtectRTP(pkt[:0], pkt)
		require.ErrorIs(t, err, srtp.ErrSources)
		require.Equal(t, orig, pkt)
		_, err = tx.ProtectRTCP(nil, senderReport(999, 1))
		require.ErrorIs(t, err, srtp.ErrSources)
		// The eight go on, in both kinds.
		for i := range uint32(srtp.MaxSources) {
			mustProtectRTP(t, tx, simpleRTP(2, 100+i))
			mustProtectRTCP(t, tx, senderReport(100+i, 2))
		}
	})

	t.Run("unprotect", func(t *testing.T) {
		rx := srtp.NewContext(k)
		// Nine forged sources, of both kinds, make no state.
		for i := range uint32(srtp.MaxSources + 1) {
			forger := srtp.NewContext(keysOf(t, otherKey))
			_, err := rx.UnprotectRTP(nil, mustProtectRTP(t, forger, simpleRTP(1, 500+i)))
			require.ErrorIs(t, err, srtp.ErrAuth)
			_, err = rx.UnprotectRTCP(nil, mustProtectRTCP(t, forger, senderReport(600+i, 1)))
			require.ErrorIs(t, err, srtp.ErrAuth)
		}
		// Eight genuine ones still unprotect; the sending side of this
		// Context is apart from the receiving side.
		for i := range uint32(srtp.MaxSources) {
			mustProtectRTP(t, rx, simpleRTP(1, 700+i))
		}
		tx := srtp.NewContext(k)
		tx2 := srtp.NewContext(k)
		for i := range uint32(srtp.MaxSources) {
			var err error
			if i%2 == 0 {
				_, err = rx.UnprotectRTP(nil, mustProtectRTP(t, tx, simpleRTP(1, 100+i)))
			} else {
				_, err = rx.UnprotectRTCP(nil, mustProtectRTCP(t, tx, senderReport(100+i, 1)))
			}
			require.NoError(t, err)
		}
		// A ninth genuine source is refused, and is not a failed tag.
		ninth := mustProtectRTP(t, tx2, simpleRTP(1, 999))
		ninth0 := clone(ninth)
		_, err := rx.UnprotectRTP(ninth[:0], ninth)
		require.ErrorIs(t, err, srtp.ErrSources)
		require.Equal(t, ninth0, ninth)
		_, err = rx.UnprotectRTCP(nil, mustProtectRTCP(t, tx2, senderReport(999, 1)))
		require.ErrorIs(t, err, srtp.ErrSources)
		// The eight go on, each in the kind it has not used yet.
		for i := range uint32(srtp.MaxSources) {
			var err error
			if i%2 == 1 {
				_, err = rx.UnprotectRTP(nil, mustProtectRTP(t, tx, simpleRTP(1, 100+i)))
			} else {
				_, err = rx.UnprotectRTCP(nil, mustProtectRTCP(t, tx, senderReport(100+i, 1)))
			}
			require.NoError(t, err)
		}
	})
}

func TestConcurrent(t *testing.T) {
	k := keysOf(t, exampleKey)
	c, peer, check := srtp.NewContext(k), srtp.NewContext(k), srtp.NewContext(k)
	const n = 10000
	in := make([][]byte, n)
	for i := range in {
		in[i] = mustProtectRTCP(t, peer, senderReport(0xB0B, uint32(i)))
	}
	inRTP := make([][]byte, n)
	for i := range inRTP {
		inRTP[i] = mustProtectRTP(t, peer, simpleRTP(uint16(60000+i), 0xB0B))
	}
	rtp, rtcp := make([][]byte, n), make([][]byte, n)
	errs := make(chan error, 4)
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		for i := range n {
			out, err := c.UnprotectRTP(nil, inRTP[i])
			if err == nil && !bytes.Equal(out, simpleRTP(uint16(60000+i), 0xB0B)) {
				err = errors.New("another RTP plaintext")
			}
			if err != nil {
				errs <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := range n {
			out, err := c.ProtectRTP(nil, simpleRTP(uint16(i), 0xA11CE))
			if err != nil {
				errs <- err
				return
			}
			rtp[i] = out
		}
	}()
	go func() {
		defer wg.Done()
		for i := range n {
			out, err := c.ProtectRTCP(nil, senderReport(0xA11CE, uint32(i)))
			if err != nil {
				errs <- err
				return
			}
			rtcp[i] = out
		}
	}()
	go func() {
		defer wg.Done()
		for i := range n {
			out, err := c.UnprotectRTCP(nil, in[i])
			if err == nil && !bytes.Equal(out, senderReport(0xB0B, uint32(i))) {
				err = errors.New("another plaintext")
			}
			if err != nil {
				errs <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	for i := range n {
		got, err := check.UnprotectRTP(nil, rtp[i])
		require.NoError(t, err)
		require.Equal(t, simpleRTP(uint16(i), 0xA11CE), got)
		got, err = check.UnprotectRTCP(nil, rtcp[i])
		require.NoError(t, err)
		require.Equal(t, senderReport(0xA11CE, uint32(i)), got)
	}
}

func FuzzUnprotect(f *testing.F) {
	k := keysOf(f, exampleKey)
	const ssrc = 0x0F0F0F0F
	tx := srtp.NewContext(k)
	var rtp, rtcp [4][]byte
	for i := range rtp {
		rtp[i] = mustProtectRTP(f, tx, simpleRTP(uint16(65534+i), ssrc))
		rtcp[i] = mustProtectRTCP(f, tx, compound(ssrc))
	}
	// Packets 0 are what the Context has seen; 1 and 2 are seeds; 3 are
	// the ones that must still unprotect, and are not seeded.
	for _, seed := range [][]byte{
		nil,
		{0x80},
		rtp[0], rtp[1], rtp[2], rtcp[0], rtcp[1], rtcp[2],
		rtp[1][:20], rtcp[1][:21], simpleRTP(5, ssrc), compound(ssrc),
		plainSRTCP(srtp.NewContext(k).SessionKeys().RTCPAuth, compound(ssrc), 9),
		rtpPacket(rtpOpts{seq: 3, ssrc: 1, csrcs: 15, ext: true, extWords: 300, payload: make([]byte, 64)}),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		rx := srtp.NewContext(k)
		_, err := rx.UnprotectRTP(nil, rtp[0])
		require.NoError(t, err)
		_, err = rx.UnprotectRTCP(nil, rtcp[0])
		require.NoError(t, err)

		for _, unprotect := range []func(dst, pkt []byte) ([]byte, error){rx.UnprotectRTP, rx.UnprotectRTCP} {
			for _, inPlace := range []bool{false, true} {
				in := clone(data)
				var dst []byte
				if inPlace {
					dst = in[:0]
				}
				out, err := unprotect(dst, in)
				if err != nil {
					require.True(t, bytes.Equal(data, in), "an input that failed was written")
					require.Empty(t, out)
					continue
				}
				require.Less(t, len(out), len(data))
			}
		}

		got, err := rx.UnprotectRTP(nil, rtp[3])
		require.NoError(t, err)
		require.Equal(t, simpleRTP(1, ssrc), got)
		got, err = rx.UnprotectRTCP(nil, rtcp[3])
		require.NoError(t, err)
		require.Equal(t, compound(ssrc), got)
	})
}

func BenchmarkProtectRTP(b *testing.B) {
	c := srtp.NewContext(keysOf(b, exampleKey))
	plain := rtpPacket(rtpOpts{ssrc: 1, payload: make([]byte, 1200)})
	buf := make([]byte, len(plain), len(plain)+srtp.RTPOverhead)
	b.SetBytes(int64(len(plain)))
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		copy(buf, plain)
		buf[2], buf[3] = byte(i>>8), byte(i)
		if _, err := c.ProtectRTP(buf[:0], buf); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkUnprotectRTP(b *testing.B) {
	k := keysOf(b, exampleKey)
	tx := srtp.NewContext(k)
	const n = 4096
	pkts := make([][]byte, n)
	for i := range pkts {
		pkts[i] = mustProtectRTP(b, tx, rtpPacket(rtpOpts{seq: uint16(i), ssrc: 1, payload: make([]byte, 1200)}))
	}
	buf := make([]byte, 0, 1300)
	rx := srtp.NewContext(k)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if i%n == 0 {
			rx = srtp.NewContext(k)
		}
		if _, err := rx.UnprotectRTP(buf, pkts[i%n]); err != nil {
			b.Fatal(err)
		}
	}
}
