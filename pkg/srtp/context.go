package srtp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // HMAC-SHA1 is the authentication RFC 3711 defines for this suite; SHA-1 is not used bare.
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"sync"
)

// The errors of the package. They are returned as they are, unwrapped, and
// quote nothing of a packet or a key.
var (
	ErrMalformed = errors.New("srtp: malformed packet")
	ErrAuth      = errors.New("srtp: authentication failed")
	ErrReplay    = errors.New("srtp: replayed packet")
	ErrExhausted = errors.New("srtp: key exhausted")
	ErrSources   = errors.New("srtp: too many sources")
	ErrCrypto    = errors.New("srtp: invalid crypto attribute")
	ErrSuite     = errors.New("srtp: unsupported crypto suite or parameter")
)

const hiddenContext = "srtp.Context(hidden)"

// replayWindow is the width of the replay window, in packets (RFC 3711
// §3.3.2 asks for 64 at least).
const replayWindow = 64

// Context protects and unprotects under one master key (one key derivation,
// no MKI). It is safe for concurrent use. It holds the session keys: under
// every fmt verb, as String() and as a slog value it is
// "srtp.Context(hidden)".
//
// Each of ProtectRTP, UnprotectRTP, ProtectRTCP and UnprotectRTCP appends its
// result to dst and returns it; on an error it returns dst as it was. dst may
// be pkt[:0]: the work is then done in place, and the Protect calls need
// RTPOverhead or RTCPOverhead bytes of spare capacity or they allocate (and
// then leave pkt alone). dst must not overlap pkt in any other way. A call
// that fails leaves pkt and the Context as they were.
type Context struct {
	mu sync.Mutex

	keys      sessionKeys
	rtpBlock  cipher.Block
	rtcpBlock cipher.Block
	// One HMAC per direction and kind, reset for each packet.
	rtpOut, rtpIn, rtcpOut, rtcpIn hash.Hash

	out, in sources // the SSRCs sent as, and those a packet authenticated from

	// Scratch, under mu: an IV, the four bytes that follow a packet under
	// the tag, and a whole HMAC.
	iv   [aes.BlockSize]byte
	word [4]byte
	sum  [sha1.Size]byte
}

// NewContext derives the session keys of k (RFC 3711 §4.3) and returns a
// Context with no source and every index at its start.
func NewContext(k Keys) *Context {
	c := &Context{keys: deriveKeys(k)}
	c.rtpBlock = newAES(c.keys.rtpKey[:])
	c.rtcpBlock = newAES(c.keys.rtcpKey[:])
	c.rtpOut = hmac.New(sha1.New, c.keys.rtpAuth[:])
	c.rtpIn = hmac.New(sha1.New, c.keys.rtpAuth[:])
	c.rtcpOut = hmac.New(sha1.New, c.keys.rtcpAuth[:])
	c.rtcpIn = hmac.New(sha1.New, c.keys.rtcpAuth[:])
	return c
}

// Format writes "srtp.Context(hidden)" under every verb and flag.
func (*Context) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, hiddenContext) }

// String is "srtp.Context(hidden)".
func (*Context) String() string { return hiddenContext }

// LogValue is the string "srtp.Context(hidden)".
func (*Context) LogValue() slog.Value { return slog.StringValue(hiddenContext) }

// tag returns the first TagLen bytes of the HMAC of data, followed by
// c.word when trailer is set (the ROC of an SRTP packet). The result is in
// c's scratch and is good until the next call.
func (c *Context) tag(mac hash.Hash, data []byte, trailer bool) []byte {
	mac.Reset()
	mac.Write(data)
	if trailer {
		mac.Write(c.word[:])
	}
	return mac.Sum(c.sum[:0])[:TagLen]
}

// source is the state of one SSRC in one direction.
type source struct {
	ssrc uint32
	// rtp.hi is the highest SRTP index, ROC * 2^16 + s_l (RFC 3711
	// §3.3.1); a sender uses nothing else of rtp.
	rtp window
	// rtcp is a receiver's SRTCP window; rtcpNext is a sender's next
	// SRTCP index.
	rtcp     window
	rtcpNext uint32
}

// sources is the state of at most MaxSources SSRCs.
type sources struct {
	n int
	s [MaxSources]source
}

// find returns the state of ssrc, or nil.
func (t *sources) find(ssrc uint32) *source {
	for i := range t.s[:t.n] {
		if t.s[i].ssrc == ssrc {
			return &t.s[i]
		}
	}
	return nil
}

// add makes the state of ssrc, which find did not return; it is nil when
// there are MaxSources already.
func (t *sources) add(ssrc uint32) *source {
	if t.n == MaxSources {
		return nil
	}
	s := &t.s[t.n]
	*s = source{ssrc: ssrc}
	t.n++
	return s
}

// window is a replay window over packet indexes: the highest index accepted
// and a bit for each of the replayWindow indexes up to it.
type window struct {
	hi   uint64
	bits uint64 // bit d is index hi-d
	seen bool   // an index has been accepted
}

// replayed reports whether index i was accepted before or is behind the
// window.
func (w *window) replayed(i uint64) bool {
	if !w.seen || i > w.hi {
		return false
	}
	d := w.hi - i
	return d >= replayWindow || w.bits&(1<<d) != 0
}

// accept records index i, which replayed did not report.
func (w *window) accept(i uint64) {
	switch {
	case !w.seen:
		w.hi, w.bits, w.seen = i, 1, true
	case i > w.hi:
		if d := i - w.hi; d >= replayWindow {
			w.bits = 1
		} else {
			w.bits = w.bits<<d | 1
		}
		w.hi = i
	default:
		w.bits |= 1 << (w.hi - i)
	}
}

// estimateROC is the pseudocode of RFC 3711 Appendix A: the rollover counter
// of the packet with sequence number seq, guessed from the highest index hi
// (the ROC and s_l). The guess is taken modulo 2^32, as there; past reports
// that it went over 2^32-1, which a sender must not do.
func estimateROC(hi uint64, seq uint16) (roc uint32, past bool) {
	roc, sl := uint32(hi>>16), uint16(hi)
	if sl < 0x8000 {
		if int(seq)-int(sl) > 0x8000 {
			return roc - 1, false
		}
		return roc, false
	}
	if int(sl)-0x8000 > int(seq) {
		return roc + 1, roc == 1<<32-1
	}
	return roc, false
}
