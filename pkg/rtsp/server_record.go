package rtsp

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
)

// recordQueue and recordQueueBytes bound what a record session holds for
// its reader: 1024 packets and 4 MiB. Past either the connection's goroutine
// drops them (ServerStats.RecordDropped).
const (
	recordQueue      = 1024
	recordQueueBytes = 4 << 20
)

// recordMethods is the Public header (and the Allow header of a 405) of a
// server whose handler is a Recorder.
const recordMethods = "OPTIONS, DESCRIBE, ANNOUNCE, SETUP, PLAY, RECORD, GET_PARAMETER, TEARDOWN"

// RecordRefusal is an optional interface of the grant a refusing Authorize
// hook returns for an ANNOUNCE: Status 404 answers the ANNOUNCE 404 (an
// unknown path or a taken name) instead of 403. Any other status is 403.
type RecordRefusal interface{ Status() int }

// Recorder is an optional interface of a Handler: with it the server answers
// ANNOUNCE, SETUP mode=record and RECORD; without it they are 405 as before.
type Recorder interface {
	// Record runs in its own goroutine once RECORD is answered, until ctx
	// ends (the session ended). It reads with s.ReadPacket. When it returns
	// the server ends the session. A TCP record session lives while its
	// connection is open, sending or not: ending a silent one is the
	// Recorder's job, since the server times none out. A UDP record session
	// ends after SessionTimeout without a packet or a request; ReadPacket
	// then returns an error that is ErrTeardown.
	Record(ctx context.Context, s *ServerSession)
}

// announcedSDP is a connection's admitted ANNOUNCE: what its record session
// is set up from. None of it holds the ANNOUNCE URL's query.
type announcedSDP struct {
	path string // normalised, as the hook was asked
	// base is the ANNOUNCE URL's escaped path without slashes at either end;
	// cpath and rel are each media's control path, the same way, and that
	// path relative to base ("" when it is base itself or not under it).
	base       string
	cpath, rel []string
	desc       Description
	grant      any
}

// announce answers ANNOUNCE on a server whose handler is a Recorder: one per
// connection, with an application/sdp body of 1 to 16 media, admitted by the
// Authorize hook before anything is kept.
func (c *serverConn) announce(req *Request, resp *Response) {
	if c.announced != nil || c.sess != nil {
		setStatus(resp, 455)
		return
	}
	tg, err := parseTarget(req.URL)
	if err != nil || tg.track >= 0 || tg.badTrack || !isSDP(req.Header.Get("Content-Type")) || len(req.Body) == 0 {
		setStatus(resp, 400)
		return
	}
	if n := countMedia(req.Body); n == 0 || n > maxMedia {
		setStatus(resp, 400)
		return
	}
	base := trackURL(req.URL)
	desc, err := ParseSDP(req.Body, base)
	if err != nil {
		setStatus(resp, 400)
		return
	}
	grant, ok := c.authorize(req, "ANNOUNCE", tg.path, tg.query)
	if !ok {
		setStatus(resp, 403)
		if r, is := grant.(RecordRefusal); is && r.Status() == 404 {
			setStatus(resp, 404)
		}
		return
	}
	c.announced = newAnnounced(tg.path, base, desc, grant)
	setStatus(resp, 200)
}

// isSDP reports whether a Content-Type names an SDP body.
func isSDP(ct string) bool {
	mt, _, _ := strings.Cut(ct, ";")
	return strings.EqualFold(strings.TrimSpace(mt), "application/sdp")
}

// countMedia counts the media sections of an SDP body: ParseSDP keeps the
// first 16 only, and a record session refuses what it would not see.
func countMedia(body []byte) int {
	n := 0
	for line := range bytes.SplitSeq(body, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("m=")) {
			n++
		}
	}
	return n
}

// newAnnounced keeps an admitted ANNOUNCE with every control URL cut at its
// query; base is the ANNOUNCE URL without its query.
func newAnnounced(path, base string, desc Description, grant any) *announcedSDP {
	a := &announcedSDP{path: path, base: escapedPath(base), desc: desc, grant: grant}
	a.desc.Control = trackURL(desc.Control)
	for i := range a.desc.Media {
		m := &a.desc.Media[i]
		m.Control = trackURL(m.Control)
		cp := escapedPath(m.Control)
		rel := ""
		if a.base == "" {
			rel = cp
		} else if r, ok := strings.CutPrefix(cp, a.base+"/"); ok {
			rel = r
		}
		a.cpath = append(a.cpath, cp)
		a.rel = append(a.rel, rel)
	}
	return a
}

// escapedPath is raw's escaped path without slashes at either end, or ""
// when raw is no URL.
func escapedPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.Trim(u.EscapedPath(), "/")
}

// match finds the announced media a record SETUP URL names. The control may
// follow the path ("…/cams/cam1/streamid=0", with or without a query after
// it) or the ANNOUNCE URL's query, as ffmpeg sends it
// ("…/cams/cam1?token=abc/streamid=0"). under is false when the URL is not
// under the announced path at all.
func (a *announcedSDP) match(raw string) (index int, under bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return -1, false
	}
	sp := strings.Trim(u.EscapedPath(), "/")
	if a.base != "" && sp != a.base && !strings.HasPrefix(sp, a.base+"/") {
		return -1, false
	}
	if sp == a.base && u.RawQuery != "" {
		best := -1
		for i, r := range a.rel {
			if r != "" && strings.HasSuffix(u.RawQuery, "/"+r) && (best < 0 || len(r) > len(a.rel[best])) {
				best = i
			}
		}
		if best >= 0 {
			return best, true
		}
	}
	for i, cp := range a.cpath {
		if cp == sp {
			return i, true
		}
	}
	return -1, true
}

// offersRecord reports whether a Transport header offers mode=record.
func offersRecord(v string) bool {
	offers, err := ParseTransports(v)
	if err != nil {
		return false
	}
	for _, o := range offers {
		if strings.EqualFold(o.Mode, "record") {
			return true
		}
	}
	return false
}

// setupRecord answers a SETUP of a record session: the connection's ANNOUNCE
// names the media, its grant is the session's, and the hook is not asked
// again.
func (c *serverConn) setupRecord(req *Request, resp *Response) {
	if req.Header.Get("Session") != "" {
		if !c.sessionOK(req) {
			setStatus(resp, 454)
			return
		}
	} else if c.sess != nil {
		setStatus(resp, 455)
		return
	}
	a := c.announced
	sess := c.sess
	if c.playing || a == nil || (sess != nil && sess.queue == nil) {
		setStatus(resp, 455)
		return
	}
	index, under := a.match(req.URL)
	switch {
	case !under:
		setStatus(resp, 455)
		return
	case index < 0:
		setStatus(resp, 404)
		return
	case sess != nil && sess.tracks[index] != nil:
		setStatus(resp, 455)
		return
	case a.desc.Media[index].SRTP:
		// SRTP record is not supported: the media's packets would be
		// protected under a key the server never learns to use.
		setStatus(resp, 461)
		return
	}
	offers, err := ParseTransports(req.Header.Get("Transport"))
	if err != nil {
		setStatus(resp, 461)
		return
	}
	current := transportNone
	if sess != nil {
		current = sess.kind
	}
	pair := c.recordPair()
	offer, kind, ok := recordTransport(offers, c.peer, current, pair != nil)
	if !ok {
		setStatus(resp, 461)
		return
	}
	fresh := sess == nil
	if fresh {
		sess = newRecordSession(c, a)
	}
	var serverPorts [2]int
	if kind == transportUDP {
		// The pair takes this media's packets only from the ports offered.
		sess.pair = pair
		rtpFrom, rtcpFrom := udpAddr(c.peer, offer.ClientPort[0]), udpAddr(c.peer, offer.ClientPort[1])
		if !c.srv.claimRecord(pair, sess, index, rtpFrom, rtcpFrom) {
			if fresh {
				sess.cancel()
			}
			setStatus(resp, 461)
			return
		}
		serverPorts = pair.ports
	}
	t := sess.addTrack(index, a.desc.Media[index].Control, kind, offer)
	if c.sess == nil {
		c.srv.mu.Lock()
		c.sess = sess
		c.authPath, c.authQuery = "", ""
		c.srv.mu.Unlock()
	}
	setStatus(resp, 200)
	r := Transport{Protocol: strings.ToUpper(offer.Protocol), Unicast: true, Mode: "record"}
	switch kind {
	case transportTCP:
		r.Interleaved = t.ch
	case transportUDP, transportNone:
		// transportNone is unreachable (recordTransport never returns it
		// with ok); it is listed for the exhaustive lint.
		r.ClientPort, r.ServerPort = offer.ClientPort, serverPorts
	}
	resp.Header.Set("Transport", r.String())
	resp.Header.Set("Session", sess.header())
}

// recordPair is the UDP pair a record session of this connection may use:
// the server's when it reaches the peer, and only on the plain listener (a
// record session over UDP on RTSPS would carry the media outside the TLS
// connection in clear); nil otherwise.
func (c *serverConn) recordPair() *udpPair {
	if c.tls != nil {
		return nil
	}
	return c.srv.udpFor(c.peer)
}

// recordTransport returns the first offer a record session takes: a unicast
// RTP/AVP in mode record, over TCP (interleaved) or, when udpOK, over UDP
// from two distinct client ports; with no destination but the peer, and of
// the session's transport once it has one. RTP/SAVP (SRTP record) is not
// taken.
func recordTransport(offers []Transport, peer net.IP, current transportKind, udpOK bool) (Transport, transportKind, bool) {
	for _, o := range offers {
		kind := profileKind(o.Protocol, false)
		switch {
		case kind == transportNone, !strings.EqualFold(o.Mode, "record"), o.Multicast:
			continue
		case o.Destination != "" && !net.ParseIP(o.Destination).Equal(peer):
			continue
		case current != transportNone && kind != current:
			continue
		case kind == transportUDP && (!udpOK || !recordPorts(o.ClientPort)):
			continue
		}
		return o, kind, true
	}
	return Transport{}, transportNone, false
}

// recordPorts reports whether client ports name two distinct sources: the
// pair tells a record client's RTP from its RTCP by the port it comes from.
func recordPorts(p [2]int) bool { return p[0] != 0 && p[1] != 0 && p[0] != p[1] }

// recordTimedOut reports whether err, which ended the connection's loop, is
// the session timeout of a UDP record session: its client sent no packet
// and no request for SessionTimeout.
func (c *serverConn) recordTimedOut(err error) bool {
	return c.playing && c.sess.queue != nil && c.sess.kind == transportUDP && isTimeout(err)
}

// errRecordTimeout ends a UDP record session whose client went silent: a
// publisher that stops sending has left, so the session ends as one torn
// down.
var errRecordTimeout = fmt.Errorf("rtsp: session: no packet within the session timeout: %w", ErrTeardown)

// newRecordSession is a record session on the announced path, with one
// track slot per announced media and the ANNOUNCE's grant.
func newRecordSession(c *serverConn, a *announcedSDP) *ServerSession {
	s := newServerSession(c, a.path, nil)
	s.tracks = make([]*serverTrack, len(a.desc.Media))
	s.grant = a.grant
	s.announced = copyDescription(a.desc)
	s.queue = make(chan Packet, recordQueue)
	return s
}

// record answers RECORD; the returned func starts the Recorder once the
// response is out. The session moves from pending to the session caps as a
// playing one does.
func (c *serverConn) record(req *Request, resp *Response) func() {
	if c.sess == nil || c.sess.queue == nil {
		setStatus(resp, 455)
		return nil
	}
	if !c.sessionOK(req) {
		setStatus(resp, 454)
		return nil
	}
	if tg, err := parseTarget(req.URL); err != nil || tg.path != c.sess.path {
		setStatus(resp, 404)
		return nil
	}
	first := !c.playing
	if first && !c.srv.startPlaying(c) {
		setStatus(resp, 404)
		return nil
	}
	if first {
		c.shrinkReader()
	}
	setStatus(resp, 200)
	resp.Header.Set("Session", c.sess.header())
	if !first {
		return nil
	}
	return c.startRecord
}

// startRecord runs the Recorder in its own goroutine; the session is closed
// when Record returns, and the connection's goroutine waits for it.
func (c *serverConn) startRecord() {
	c.playDone = make(chan struct{})
	sess := c.sess
	rec := c.srv.rec
	go func() {
		defer close(c.playDone)
		rec.Record(sess.ctx, sess)
		sess.Close()
	}()
}

// readRecordFrame reads the n bytes of an interleaved frame on channel ch of
// a record session into its queue: a track's RTP channel as RTP, its RTCP
// channel as RTCP. A frame on a channel no track holds, or RTP that does not
// parse, is dropped and counted as a protocol error; a frame before RECORD,
// which nothing would read, and one a full queue cannot take are dropped
// and counted in RecordDropped. It never blocks on the reader.
func (c *serverConn) readRecordFrame(ch, n int) error {
	s := c.sess
	if !c.playing {
		// Kept, frames no reader takes would pin up to a queue's worth on
		// a connection that never sends RECORD.
		c.srv.nRecordDropped.Add(1)
		if _, err := c.br.Discard(n); err != nil {
			return fmt.Errorf("rtsp: read frame: %w", err)
		}
		return nil
	}
	track, isRTCP := -1, false
	for _, t := range s.tracks {
		if t == nil {
			continue
		}
		if t.ch[0] == ch || t.ch[1] == ch {
			track, isRTCP = t.index, t.ch[1] == ch
			break
		}
	}
	if track < 0 {
		c.srv.nProtocol.Add(1)
		if _, err := c.br.Discard(n); err != nil {
			return fmt.Errorf("rtsp: read frame: %w", err)
		}
		return nil
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(c.br, b); err != nil {
		return fmt.Errorf("rtsp: read frame: %w", err)
	}
	p := Packet{Track: track, Arrival: c.srv.cfg.Now()}
	if isRTCP {
		p.RTCP = b
	} else {
		pkt, ok := parseRTP(b)
		if !ok {
			c.srv.nProtocol.Add(1)
			return nil
		}
		p.RTP = pkt
	}
	s.touch()
	s.enqueue(p)
	return nil
}

// enqueue hands p to the session's reader without blocking: a queue full
// in packets or in bytes drops it. The bytes are added before the send, so
// that concurrent senders never overshoot the budget together.
func (s *ServerSession) enqueue(p Packet) {
	n := int64(packetBytes(p))
	if s.queued.Add(n) > recordQueueBytes {
		s.queued.Add(-n)
		s.c.srv.nRecordDropped.Add(1)
		return
	}
	select {
	case s.queue <- p:
	default:
		s.queued.Add(-n)
		s.c.srv.nRecordDropped.Add(1)
	}
}

// dequeued releases p's bytes from the queue's budget and returns p.
func (s *ServerSession) dequeued(p Packet) Packet {
	s.queued.Add(-int64(packetBytes(p)))
	return p
}

// packetBytes is what a queued packet counts against the byte budget.
func packetBytes(p Packet) int {
	if p.RTP != nil {
		return p.RTP.MarshalSize()
	}
	return len(p.RTCP)
}

// copyDescription is a deep copy of d.
func copyDescription(d Description) Description {
	out := Description{Control: d.Control, Media: make([]Media, len(d.Media))}
	for i, m := range d.Media {
		if m.ParamSets != nil {
			ps := make([][]byte, len(m.ParamSets))
			for j, p := range m.ParamSets {
				ps[j] = append([]byte(nil), p...)
			}
			m.ParamSets = ps
		}
		if m.AAC != nil {
			a := *m.AAC
			a.Config = append([]byte(nil), a.Config...)
			m.AAC = &a
		}
		out.Media[i] = m
	}
	return out
}
