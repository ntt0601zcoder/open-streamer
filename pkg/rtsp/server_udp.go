package rtsp

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/srtp"
)

// udpPair is the server's RTP/RTCP socket pair, shared by every UDP
// session: media leaves from it, and one goroutine per socket reads what
// clients send to it.
type udpPair struct {
	rtp, rtcp *net.UDPConn
	ports     [2]int
	local     net.IP
	wg        sync.WaitGroup
	// rec maps the addresses a record session's client sends from to what
	// it sends from there; filled by the record SETUP, emptied when the
	// session's connection is released. Guarded by Server.mu.
	rec map[netip.AddrPort]recSource
	// play counts the playing sessions' tracks by the client RTP address
	// their SETUP gave: what comes from there (NAT punches, GStreamer's
	// firewall-opening dummies) is the client's, never a stranger's.
	// Guarded by Server.mu.
	play map[netip.AddrPort]int
}

// recSource is one address a record session's client sends from: the RTP
// or the RTCP port of one of its tracks.
type recSource struct {
	sess  *ServerSession
	track int
	rtcp  bool
}

// maxPunch is the largest datagram on the RTP socket from no client that
// is never counted as a stranger's: a NAT punch, such as ffmpeg's
// header-only RTP packet (12 bytes), whatever port a NAT gave it.
const maxPunch = 12

// udpSendBuffer is the send buffer asked for the pair's RTP socket, best
// effort, so that keyframe bursts to many clients are not dropped by the
// server's own socket.
const udpSendBuffer = 4 << 20

// bindUDP binds the pair on UDPHost and starts its readers; the caller
// holds Server.mu and has checked that no pair is bound.
func (s *Server) bindUDP() error {
	rtpC, rtcpC, err := listenUDPPair(s.cfg.UDPHost)
	if err != nil {
		return fmt.Errorf("rtsp: serve: listen udp pair: %w", err)
	}
	// Best effort: the kernel caps it (net.core.wmem_max on Linux).
	_ = rtpC.SetWriteBuffer(udpSendBuffer)
	a := rtpC.LocalAddr().(*net.UDPAddr)
	p := &udpPair{
		rtp: rtpC, rtcp: rtcpC, ports: [2]int{a.Port, rtcpC.LocalAddr().(*net.UDPAddr).Port}, local: a.IP,
		rec: map[netip.AddrPort]recSource{}, play: map[netip.AddrPort]int{},
	}
	p.wg.Add(2)
	go s.readRTCP(p)
	go s.drainRTP(p)
	s.udp = p
	return nil
}

// UDPPorts returns the server's RTP and RTCP ports, or zeros while it owns
// no pair (no UDPHost, before Serve, or after Close).
func (s *Server) UDPPorts() [2]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.udp == nil {
		return [2]int{}
	}
	return s.udp.ports
}

// closeUDP closes the pair and waits for its readers.
func (s *Server) closeUDP() {
	s.mu.Lock()
	p := s.udp
	s.udp = nil
	s.mu.Unlock()
	if p == nil {
		return
	}
	_ = p.rtp.Close()
	_ = p.rtcp.Close()
	p.wg.Wait()
}

// readRTCP reads the RTCP socket until it is closed. What a record
// session's client sends from its RTCP port goes to the session (recordIn).
// A client report (an RTCP compound led by an SR or RR) from a playing
// session's client RTCP port proves that session alive; anything else from
// that port is counted as a protocol error, and a datagram from any other
// address as a stranger. An empty datagram is neither: it is what a client
// sends to open its NAT (a punch), it carries nothing to judge, and it is
// ignored whoever sent it.
//
// On an SRTP session the address names the session, not a track: one
// session may claim one RTCP address for several tracks, each with its own
// key. The contexts of its tracks at that address are copied under the lock
// that finds the session and tried outside it, in track order (srtcpIn).
// Nothing is unprotected for an address that is no session's.
func (s *Server) readRTCP(p *udpPair) {
	defer p.wg.Done()
	buf := make([]byte, maxDatagram)
	scratch := make([]byte, 0, maxDatagram)
	var held [maxSessionTracks]*srtp.Context
	for {
		n, from, err := p.rtcp.ReadFromUDPAddrPort(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// Unconnected UDP sockets report no peer errors; back off
			// anyway rather than spin.
			time.Sleep(time.Millisecond)
			continue
		}
		if n == 0 {
			continue
		}
		key := netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		var ctxs []*srtp.Context
		var own bool
		var sess *ServerSession
		s.mu.Lock()
		src, recording, isRec := p.recordAtLocked(key)
		if !isRec {
			sess = s.udpPeers[key]
		}
		secure := sess != nil && sess.keys != nil
		if secure {
			ctxs = sess.srtpAt(key, held[:0])
			own = sess.sendsAs(buf[:n])
		}
		s.mu.Unlock()
		switch {
		case isRec:
			s.recordIn(src, recording, buf[:n], true)
		case sess == nil:
			s.nStrangers.Add(1)
		case secure:
			s.srtcpIn(sess, ctxs, own, buf[:n], scratch)
		case isClientReport(buf[:n]):
			sess.touch()
		default:
			s.nProtocol.Add(1)
		}
	}
}

// drainRTP reads the RTP socket until it is closed. What a record
// session's client sends from its RTP port goes to the session (recordIn);
// anything else is discarded: a playing client sends nothing there but NAT
// punches and firewall-opening dummies (ffmpeg's header-only RTP packet,
// GStreamer's larger ones), and an SRTP session's are discarded too,
// nothing unprotected. With a Recorder handler a datagram is counted as a
// stranger's unless it comes from a playing session's client RTP address
// or is a punch (maxPunch); a play-only server counts none, as before.
func (s *Server) drainRTP(p *udpPair) {
	defer p.wg.Done()
	buf := make([]byte, maxDatagram)
	for {
		n, from, err := p.rtp.ReadFromUDPAddrPort(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(time.Millisecond)
			continue
		}
		if n == 0 {
			continue
		}
		key := netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		s.mu.Lock()
		src, recording, isRec := p.recordAtLocked(key)
		played := p.play[key] > 0
		s.mu.Unlock()
		switch {
		case isRec:
			s.recordIn(src, recording, buf[:n], false)
		case played, s.rec == nil, n <= maxPunch:
		default:
			s.nStrangers.Add(1)
		}
	}
}

// recordAtLocked returns the record source at from, whether its session
// records (RECORD was answered), and whether from is a record client's
// address at all; the caller holds Server.mu.
func (p *udpPair) recordAtLocked(from netip.AddrPort) (src recSource, recording, ok bool) {
	src, ok = p.rec[from]
	return src, ok && src.sess.c.playing, ok
}

// recordIn hands b, a datagram from src's address to the pair's RTCP socket
// (rtcp) or its RTP socket, to src's record session; recording is whether
// it records, as recordAtLocked found it. A datagram from a record client's
// other port (its RTCP port to the RTP socket, or
// the reverse) is a stranger's. One that comes before RECORD, which nothing
// would read, or after the session ended is dropped and counted in
// RecordDropped, as over TCP. RTP that does not parse is a protocol error;
// RTCP is the client's media and is queued as it is, never an error. Each
// queued packet is a sign of life: a UDP record session ends after
// SessionTimeout without one (or a request).
func (s *Server) recordIn(src recSource, recording bool, b []byte, rtcp bool) {
	switch {
	case src.rtcp != rtcp:
		s.nStrangers.Add(1)
		return
	case !recording || src.sess.Err() != nil:
		s.nRecordDropped.Add(1)
		return
	}
	pk := Packet{Track: src.track, Arrival: s.cfg.Now()}
	if rtcp {
		pk.RTCP = bytes.Clone(b)
	} else {
		r, valid := parseRTP(bytes.Clone(b))
		if !valid {
			s.nProtocol.Add(1)
			return
		}
		pk.RTP = r
	}
	src.sess.touch()
	src.sess.enqueue(pk)
}

// udpFor returns the pair when it can reach peer, else nil.
func (s *Server) udpFor(peer net.IP) *udpPair {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.udp == nil || !udpReaches(s.udp.local, peer) {
		return nil
	}
	return s.udp
}

// udpReaches reports whether a socket bound on local can send to peer: an
// unspecified address is dual-stack, any other reaches its own family.
func udpReaches(local, peer net.IP) bool {
	switch {
	case peer == nil:
		return false
	case local == nil || local.IsUnspecified():
		return true
	}
	return (local.To4() != nil) == (peer.To4() != nil)
}

// udpAddr is the address of a client port on the peer IP.
func udpAddr(ip net.IP, port int) netip.AddrPort {
	a, _ := netip.AddrFromSlice(ip)
	return netip.AddrPortFrom(a.Unmap(), uint16(port))
}

// claimUDP registers the client addresses of a playing session's UDP track
// on p: its RTCP address, matched to sess, and its RTP address, counted in
// p.play. It fails when another session uses the RTCP address, or a record
// session's client sends from either.
func (s *Server) claimUDP(p *udpPair, rtpFrom, rtcpFrom netip.AddrPort, sess *ServerSession) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o := s.udpPeers[rtcpFrom]; o != nil && o != sess {
		return false
	}
	for _, k := range [2]netip.AddrPort{rtpFrom, rtcpFrom} {
		if _, ok := p.rec[k]; ok {
			return false
		}
	}
	s.udpPeers[rtcpFrom] = sess
	p.play[rtpFrom]++
	return true
}

// claimRecord registers the addresses a record session's client sends a
// track's RTP and RTCP from, which must differ. It fails when any session
// uses either address already: another track of sess too, since the pair
// tells tracks apart by address only.
func (s *Server) claimRecord(p *udpPair, sess *ServerSession, track int, rtpFrom, rtcpFrom netip.AddrPort) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range [2]netip.AddrPort{rtpFrom, rtcpFrom} {
		if _, ok := p.rec[k]; ok || s.udpPeers[k] != nil || p.play[k] > 0 {
			return false
		}
	}
	p.rec[rtpFrom] = recSource{sess: sess, track: track}
	p.rec[rtcpFrom] = recSource{sess: sess, track: track, rtcp: true}
	return true
}

// unclaimUDPLocked forgets the client addresses of sess; the caller holds
// Server.mu.
func (s *Server) unclaimUDPLocked(sess *ServerSession) {
	if sess == nil || sess.kind != transportUDP {
		return
	}
	for _, t := range sess.tracks {
		if t == nil {
			continue
		}
		if s.udpPeers[t.rtcpTo] == sess {
			delete(s.udpPeers, t.rtcpTo)
		}
		if sess.pair == nil {
			continue
		}
		if sess.queue == nil {
			// Each play track claimed its RTP address once (claimUDP).
			if sess.pair.play[t.rtpTo]--; sess.pair.play[t.rtpTo] <= 0 {
				delete(sess.pair.play, t.rtpTo)
			}
			continue
		}
		for _, k := range [2]netip.AddrPort{t.rtpTo, t.rtcpTo} {
			if src, ok := sess.pair.rec[k]; ok && src.sess == sess {
				delete(sess.pair.rec, k)
			}
		}
	}
}

// sendUDPLocked sends the datagrams b[ends[i-1]:ends[i]] to to from conn
// under one WriteTimeout deadline; the caller holds the write mutex. A
// failure ends the session unless Close is ending it.
func (s *ServerSession) sendUDPLocked(conn *net.UDPConn, to netip.AddrPort, b []byte, ends []int, op string) error {
	_ = conn.SetWriteDeadline(time.Now().Add(s.c.srv.cfg.WriteTimeout))
	start := 0
	for _, end := range ends {
		if _, err := conn.WriteToUDPAddrPort(b[start:end], to); err != nil {
			return s.writeFailed(fmt.Errorf("rtsp: %s: %w", op, err))
		}
		start = end
	}
	return nil
}
