package ingest

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
)

// udpReadBuffer is the socket receive buffer an input asks for, in bytes.
// The kernel may give less: on Linux at most net.core.rmem_max.
const udpReadBuffer = 16 << 20

const (
	tsSyncByte     = 0x47
	rtpHeaderLen   = 12
	maxUDPDatagram = 64 << 10
)

// ifaceKey is the one query key of a UDP URL.
const ifaceKey = "iface"

// maxKeyShown is the longest query key an error quotes.
const maxKeyShown = 64

// parseUDP checks the query and the user part of a udp:// URL and returns
// its network interface, "" when it names none. The interface is the value
// of iface, the user part (udp://eth1@239.1.1.1:5000) or the zone of an IPv6
// address; naming it twice is fine, naming two is not. An error quotes no
// user part, which Redact hides.
func parseUDP(u *url.URL) (string, error) {
	if err := checkUDPQuery(u.RawQuery); err != nil {
		return "", err
	}
	if _, ok := u.User.Password(); ok {
		return "", errors.New("a UDP URL takes no password")
	}
	user := u.User.Username()
	if net.ParseIP(user) != nil {
		return "", errors.New("the part before '@' is the name of a network interface: " +
			"a sender's address is not supported (source-specific multicast)")
	}
	_, zone, _ := strings.Cut(u.Hostname(), "%")
	iface := ""
	for _, name := range append([]string{user, zone}, u.Query()[ifaceKey]...) {
		if iface != "" && name != "" && name != iface {
			return "", errors.New("the URL names two interfaces that differ")
		}
		iface = cmp.Or(iface, name)
	}
	return iface, nil
}

// checkUDPQuery refuses every key of the raw query of a udp:// URL but
// iface, and a piece url.ParseQuery would drop: a UDP input sends its query
// nowhere, so what it does not know, it would ignore without a word. A key
// is quoted only when it is a plain name: any other may be a value, or hold
// a pair that Redact hides.
func checkUDPQuery(raw string) error {
	const known = ": a udp:// input takes only " + ifaceKey
	for piece := range strings.SplitSeq(raw, "&") {
		if piece == "" {
			continue
		}
		name, value, _ := strings.Cut(piece, "=")
		key, err := url.QueryUnescape(name)
		if err == nil {
			_, err = url.QueryUnescape(value)
		}
		switch {
		case err != nil || strings.Contains(piece, ";"):
			return errors.New("the query cannot be read" + known)
		case key == ifaceKey:
		case key == "source":
			return errors.New("source is not supported: the input takes its group from every sender (source-specific multicast)")
		case plainKey(key):
			return fmt.Errorf("unknown query key %q%s", key, known)
		default:
			return errors.New("unknown query key" + known)
		}
	}
	return nil
}

// plainKey reports whether key is 1 to maxKeyShown ASCII letters, digits,
// '_', '-' and '.'.
func plainKey(key string) bool {
	return key != "" && len(key) <= maxKeyShown && !strings.ContainsFunc(key, func(r rune) bool {
		letter := 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z'
		return !letter && (r < '0' || r > '9') && r != '_' && r != '-' && r != '.'
	})
}

// udpErr wraps err with the redacted URL.
func udpErr(rawURL, op string, err error) error {
	return fmt.Errorf("ingest: udp: %s %s: %w", op, Redact(rawURL), err)
}

// udpConn adapts a datagram socket to an io.ReadCloser of TS bytes: each
// datagram is unwrapped (raw TS or RTP) and handed out through Read. Read is
// called from one goroutine; Close and the counters are concurrent-safe.
type udpConn struct {
	pc  *net.UDPConn
	buf []byte
	rem []byte // unread payload of the current datagram

	haveSeq bool
	lastSeq uint16

	rtpGaps  atomic.Uint64
	nonTS    atomic.Uint64
	datagram atomic.Uint64
}

// Read implements io.Reader.
func (c *udpConn) Read(p []byte) (int, error) {
	for len(c.rem) == 0 {
		n, err := c.pc.Read(c.buf)
		if err != nil {
			return 0, err //nolint:wrapcheck // io.Reader contract: errors pass through unwrapped.
		}
		c.datagram.Add(1)
		c.rem = c.unwrap(c.buf[:n])
	}
	n := copy(p, c.rem)
	c.rem = c.rem[n:]
	return n, nil
}

// Close implements io.Closer.
func (c *udpConn) Close() error {
	err := c.pc.Close()
	if err != nil && !errors.Is(err, net.ErrClosed) {
		return err //nolint:wrapcheck // wrapped by the reader.
	}
	return nil
}

// unwrap returns the TS payload of one datagram, or nil for one that is
// neither raw TS nor RTP-wrapped TS.
func (c *udpConn) unwrap(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	if b[0] == tsSyncByte {
		return b
	}
	if b[0]>>6 != 2 || len(b) < rtpHeaderLen {
		c.nonTS.Add(1)
		return nil
	}
	off := rtpHeaderLen + 4*int(b[0]&0x0f)
	if b[0]&0x10 != 0 { // header extension
		if len(b) < off+4 {
			c.nonTS.Add(1)
			return nil
		}
		off += 4 + 4*int(binary.BigEndian.Uint16(b[off+2:]))
	}
	end := len(b)
	if b[0]&0x20 != 0 { // padding
		end -= int(b[end-1])
	}
	if off >= end || b[off] != tsSyncByte {
		c.nonTS.Add(1)
		return nil
	}
	c.countSeq(binary.BigEndian.Uint16(b[2:]))
	return b[off:end]
}

// countSeq counts forward sequence gaps; a duplicate or an older number
// (reordering) neither counts nor moves the expectation. Limits: a sender
// that restarts with a sequence number more than 0x8000 ahead or behind is
// not resynchronised until the numbers come around, so its gaps are missed;
// and a reordered pair counts one gap for the early packet, since nothing is
// reordered back. The counter is an indicator, not an exact loss figure.
func (c *udpConn) countSeq(seq uint16) {
	if !c.haveSeq {
		c.haveSeq, c.lastSeq = true, seq
		return
	}
	d := seq - c.lastSeq
	switch {
	case d == 1:
		c.lastSeq = seq
	case d > 1 && d < 0x8000:
		c.rtpGaps.Add(uint64(d - 1))
		c.lastSeq = seq
	}
}

// udpReader reads TS over UDP.
type udpReader struct {
	ts     *tsReader
	conn   *udpConn
	rawURL string
	rcvBuf uint64
	lowBuf uint64
}

func openUDP(ctx context.Context, rawURL string, p parsed, env Env) (Reader, error) {
	pc, err := listenUDP(ctx, p)
	if err != nil {
		return nil, udpErr(rawURL, "listen", err)
	}
	var low uint64
	if err := pc.SetReadBuffer(udpReadBuffer); err != nil {
		low = 1
	}
	eff := effectiveReadBuffer(pc)
	if eff < udpReadBuffer {
		low = 1 // net.core.rmem_max caps it
	}
	conn := &udpConn{pc: pc, buf: make([]byte, maxUDPDatagram)}
	r, err := openTS(ctx, conn, env.now(), p.spec, &media.ConfigCache{}, p.selection())
	if err != nil {
		return nil, udpErr(rawURL, "open", err)
	}
	return &udpReader{ts: r, conn: conn, rawURL: rawURL, rcvBuf: eff, lowBuf: low}, nil
}

// listenUDP binds the socket: a multicast group is joined on the URL's
// interface (or the system's choice), anything else is a plain listen.
func listenUDP(ctx context.Context, p parsed) (*net.UDPConn, error) {
	host, _, _ := strings.Cut(p.u.Hostname(), "%")
	if ip := net.ParseIP(host); ip != nil && ip.IsMulticast() {
		port, err := strconv.Atoi(p.u.Port())
		if err != nil {
			return nil, fmt.Errorf("port: %w", err)
		}
		var ifi *net.Interface
		if p.iface != "" {
			if ifi, err = net.InterfaceByName(p.iface); err != nil {
				return nil, fmt.Errorf("interface: %w", err)
			}
		}
		pc, err := listenGroup(ctx, ifi, &net.UDPAddr{IP: ip, Port: port})
		if err != nil {
			return nil, fmt.Errorf("join: %w", err)
		}
		return pc, nil
	}
	addr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(p.u.Hostname(), p.u.Port()))
	if err != nil {
		return nil, fmt.Errorf("resolve: %w", err)
	}
	pc, err := net.ListenUDP("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	return pc, nil
}

// Read implements Reader. A closed socket is an error: a live listener never
// ends cleanly.
func (u *udpReader) Read() (Frame, error) {
	f, err := u.ts.Read()
	if err == nil || errors.Is(err, ErrDiscontinuity) {
		return f, err
	}
	return Frame{}, udpErr(u.rawURL, "read", err)
}

// Kinds implements Reader.
func (u *udpReader) Kinds() []media.Kind { return u.ts.Kinds() }

// Spec implements Reader.
func (u *udpReader) Spec() Spec { return u.ts.Spec() }

// Stats implements Reader.
func (u *udpReader) Stats() map[string]uint64 {
	base := u.ts.Stats() // a fresh map per call, but copy rather than rely on it
	m := make(map[string]uint64, len(base)+5)
	for k, v := range base {
		m[k] = v
	}
	m["udp_read_buffer"] = u.rcvBuf
	m["udp_read_buffer_low"] = u.lowBuf
	m["rtp_gaps"] = u.conn.rtpGaps.Load()
	m["non_ts_datagrams"] = u.conn.nonTS.Load()
	m["datagrams"] = u.conn.datagram.Load()
	return m
}

// Close implements Reader.
func (u *udpReader) Close() error {
	if err := u.ts.Close(); err != nil {
		return udpErr(u.rawURL, "close", err)
	}
	return nil
}
