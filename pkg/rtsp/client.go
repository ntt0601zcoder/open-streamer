package rtsp

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/srtp"
)

// Client defaults applied when a Config field is zero.
const (
	defaultTimeout        = 10 * time.Second
	defaultIdleTimeout    = 10 * time.Second
	defaultReportInterval = 5 * time.Second
	defaultSessionTimeout = 60 * time.Second
	defaultMaxAU          = 8 << 20
	defaultUDPFallback    = 3 * time.Second
	defaultPort           = "554"
	defaultTLSPort        = "322"
	packetQueue           = 1024
	teardownWait          = 100 * time.Millisecond
	userAgent             = "open-streamer"
)

// ErrClosed is returned by ReadPacket after Close.
var ErrClosed = errors.New("rtsp: client closed")

// ErrIdle is returned by ReadPacket when no RTP packet arrived on any track
// for the idle timeout.
var ErrIdle = errors.New("rtsp: read: no packet within the idle timeout")

// Config tunes a Client. A zero field means its default.
type Config struct {
	// Timeout bounds the connect, the TLS handshake of an rtsps:// URL and
	// every request/response (default 10 s).
	Timeout time.Duration
	// IdleTimeout ends the session when no RTP packet arrives on any track
	// for that long (default 10 s).
	IdleTimeout time.Duration
	// Transport is "tcp" (the default, interleaved), "udp" or "auto" (UDP,
	// falling back to a new session over TCP when the server refuses UDP or
	// no RTP arrives within UDPFallback; Dial waits for that). On an rtsps://
	// URL "auto" means "tcp", and "udp" plays only when every media that is
	// set up carries an SRTP key in the SDP: Dial fails otherwise.
	Transport string
	Limits    Limits
	// MaxAU is the access-unit bound for the depacketizers the caller
	// builds (default 8 MiB). The client itself bounds only packets.
	MaxAU int
	// ReportInterval is the RTCP receiver report period per track
	// (default 5 s).
	ReportInterval time.Duration
	// UDPFallback is how long "auto" waits for the first RTP packet over
	// UDP before it tears the session down and plays over TCP (default 3 s).
	UDPFallback time.Duration
	// Now stamps packet arrivals (default time.Now).
	Now func() time.Time
	// Dial opens the control connection ("tcp", host:port) (default a
	// net.Dialer). Its context carries the Timeout.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// TLS is the client config of an rtsps:// URL; nil means the system roots. It is cloned, and its ServerName, when empty, is
	// set to the URL's host. Ignored for rtsp://.
	TLS *tls.Config
}

func (c Config) withDefaults() Config {
	if c.Timeout <= 0 {
		c.Timeout = defaultTimeout
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = defaultIdleTimeout
	}
	c.Transport = strings.ToLower(strings.TrimSpace(c.Transport))
	if c.Transport == "" {
		c.Transport = "tcp"
	}
	if c.MaxAU <= 0 {
		c.MaxAU = defaultMaxAU
	}
	if c.ReportInterval <= 0 {
		c.ReportInterval = defaultReportInterval
	}
	if c.UDPFallback <= 0 {
		c.UDPFallback = defaultUDPFallback
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Dial == nil {
		c.Dial = (&net.Dialer{}).DialContext
	}
	return c
}

// Packet is one RTP or RTCP packet of a track; exactly one of RTP and RTCP
// is set. Track is the Media.Index. All slices are owned by the caller.
type Packet struct {
	Track   int
	RTP     *rtp.Packet
	RTCP    []byte
	Arrival time.Time
}

// ClientStats counts what the client has seen. Packet loss is not counted
// here: the caller's SeqTracker sees the gaps.
type ClientStats struct {
	// Resyncs counts bytes on the connection that were neither an
	// interleaved frame nor an RTSP message, skipped to the next frame or line.
	Resyncs uint64
	// UnknownChannels counts interleaved frames on channels no track uses.
	UnknownChannels uint64
	// ServerRequests counts requests the server sent to the client.
	ServerRequests uint64
	// DupPackets counts duplicate UDP packets dropped; Reordered counts UDP
	// packets that arrived after a later one and were put back in order.
	DupPackets, Reordered uint64
	// Dropped counts malformed RTP packets and, over UDP, packets dropped
	// because the queue was full or because they arrived after their
	// sequence number was skipped.
	Dropped uint64
	// FallbackTCP counts automatic switches from UDP to TCP.
	FallbackTCP uint64
	// Reauth counts re-challenges after the first challenge, such as a 401
	// mid-session or a stale nonce; the 401 that starts authentication is
	// not counted.
	Reauth uint64
	// SRTPAuthFailures and SRTPReplays count RTP and RTCP packets of an SRTP
	// media dropped because they failed authentication or were replays.
	// SRTPAuthFailures takes every drop that is no replay: a failed tag, a
	// packet too short or too malformed to carry one, a plain SR or RR on an
	// SRTP track, an authentic packet of a ninth SSRC of one media (a
	// context holds srtp.MaxSources), and RTCP that names the client's own
	// report SSRC as its sender. Over UDP a duplicate datagram is a replay,
	// not a DupPacket.
	SRTPAuthFailures, SRTPReplays uint64
}

// StatusError is a non-success RTSP status. It names the method and the
// code only, never a URL or credential.
type StatusError struct {
	Method string
	Code   int
}

func (e *StatusError) Error() string {
	return "rtsp: " + strings.ToLower(e.Method) + ": status " + strconv.Itoa(e.Code)
}

// clientTrack is one set-up media and its transport. index, rtpCh, rtcpCh,
// link and srtp are fixed once SETUP returns; rx is guarded by Client.rrMu.
type clientTrack struct {
	index         int // Media.Index
	rtpCh, rtcpCh int // interleaved channels (TCP)
	link          *udpLink
	// srtp is set for an SRTP media: what arrives for the track is
	// unprotected with it and its receiver reports are protected with it.
	srtp *srtp.Context
	rx   rxState
}

// rxState is the reception state of a track for receiver reports.
type rxState struct {
	has                 bool
	ssrc                uint32
	baseSeq, maxSeq     uint16
	cycles              uint32
	received            uint32
	expPrior, recvPrior uint32
	lsr                 uint32
	lsrAt               time.Time
}

// chanEntry maps an interleaved channel to a track.
type chanEntry struct {
	t    *clientTrack
	rtcp bool
}

// Client is a playing RTSP session. ReadPacket must be called from one
// goroutine; Stats, Description, RTPInfo and Close may be called from any.
type Client struct {
	cfg     Config
	udp     bool
	secure  bool // an rtsps:// URL
	conn    net.Conn
	br      *bufio.Reader
	auth    *Auth
	base    string // request URL, userinfo removed
	ctlBase string // base the SDP controls resolve against
	desc    Description
	sec     []mediaSecurity // by media index, beside desc; never returned
	info    []RTPInfo
	tracks  []*clientTrack
	byChan  atomic.Pointer[[256]chanEntry]

	// ssrc is our RTCP SSRC and srtpPeers the SSRCs the server sends SRTP
	// tracks as, which ssrc must differ from (clientAvoidSSRC); both are
	// guarded by rrMu.
	ssrc      uint32
	srtpPeers map[uint32]struct{}

	sessionTimeout time.Duration
	getParam       bool

	wmu sync.Mutex // serialises writes to conn

	mu         sync.Mutex // guards cseq, pending, session, challenged
	cseq       int
	pending    map[int]chan *Response
	session    string
	challenged bool

	rrMu sync.Mutex

	pkts      chan Packet
	done      chan struct{}
	err       error // set before done is closed
	failOnce  sync.Once
	closeOnce sync.Once
	closed    atomic.Bool
	wg        sync.WaitGroup

	epoch      time.Time
	lastPacket atomic.Int64 // nanoseconds since epoch
	blocked    atomic.Bool  // the reader waits on a full packet queue
	closeBy    atomic.Int64 // close deadline in Unix nanoseconds, 0 before Close

	nResyncs, nUnknown, nServerReqs, nDropped, nReauth atomic.Uint64
	nDup, nReordered, nFallback                        atomic.Uint64
	nSRTPAuth, nSRTPReplay                             atomic.Uint64
	srtpPassed                                         atomic.Bool // a packet of an SRTP track authenticated

	// UDP sockets, closed when the session ends. sockWG counts their
	// readers; draining is set once the control connection has ended and
	// the readers are reading the sockets dry (drainUDP).
	sockMu      sync.Mutex
	socks       []*net.UDPConn
	socksClosed bool
	sockWG      sync.WaitGroup
	draining    atomic.Bool
	firstRTP    chan struct{} // closed on the first RTP packet over UDP
	firstOnce   sync.Once

	// UDP reordering, used by ReadPacket only.
	ro    map[int]*reorder
	out   []Packet
	timer *time.Timer
}

// target is where Dial connects and what it requests. secure is set for an
// rtsps:// URL, whose host is the TLS server name.
type target struct {
	addr, url, user, pass string
	host                  string
	secure                bool
}

// newTarget returns the address and the credential-free URL of an rtsp://
// or rtsps:// URL; the port defaults to 554, or to 322 for rtsps://.
func newTarget(rawURL string) (target, error) {
	clean, user, pass, err := StripUserinfo(rawURL)
	if err != nil {
		return target{}, errors.New("rtsp: dial: invalid URL")
	}
	u, err := url.Parse(clean)
	if err != nil || u.Host == "" {
		return target{}, errors.New("rtsp: dial: invalid URL")
	}
	tg := target{url: clean, user: user, pass: pass, host: u.Hostname()}
	port := u.Port()
	switch {
	case strings.EqualFold(u.Scheme, "rtsp"):
		if port == "" {
			port = defaultPort
		}
	case strings.EqualFold(u.Scheme, "rtsps"):
		tg.secure = true
		if port == "" {
			port = defaultTLSPort
		}
	default:
		return target{}, errors.New("rtsp: dial: unsupported scheme")
	}
	tg.addr = net.JoinHostPort(tg.host, port)
	return tg, nil
}

// Dial connects to an rtsp:// or rtsps:// URL and starts playing: OPTIONS,
// DESCRIBE, SETUP for every supported media and PLAY. Userinfo in the URL is
// used for authentication and removed from everything sent or stored. ctx
// bounds only Dial.
//
// An rtsps:// URL is RTSP over TLS: the server is verified with Config.TLS.
// Its RTP is interleaved on the connection unless the transport is "udp",
// which plays only SRTP: when a media that would be set up has no SDES key
// in the SDP, Dial fails after DESCRIBE and before any SETUP, so RTP never
// leaves TLS in clear. "auto" plays over TCP with no UDP attempt. This is
// the one place that rule is decided.
//
// A media whose SDP section has a usable a=crypto line is SRTP, under
// rtsp:// and rtsps:// and over either transport: its packets are
// unprotected before they are returned, and the reports sent for it are
// SRTCP.
func Dial(ctx context.Context, rawURL string, cfg Config) (*Client, error) {
	cfg = cfg.withDefaults()
	switch cfg.Transport {
	case "tcp", "udp", "auto":
	default:
		return nil, errors.New("rtsp: dial: unknown transport")
	}
	tg, err := newTarget(rawURL)
	if err != nil {
		return nil, err
	}
	if cfg.Transport == "auto" && !tg.secure {
		return dialAuto(ctx, cfg, tg)
	}
	return dialSession(ctx, cfg, tg, cfg.Transport == "udp")
}

// dialSession connects and plays one session over UDP or TCP.
func dialSession(ctx context.Context, cfg Config, tg target, udp bool) (*Client, error) {
	dctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	conn, err := cfg.Dial(dctx, "tcp", tg.addr)
	cancel()
	if err == nil && conn == nil {
		err = errors.New("no connection")
	}
	if err != nil {
		return nil, fmt.Errorf("rtsp: dial: %w", err)
	}
	if tg.secure {
		if conn, err = secureConn(ctx, cfg, tg, conn); err != nil {
			return nil, err
		}
	}
	c := &Client{
		cfg: cfg, udp: udp, secure: tg.secure, conn: conn, br: bufio.NewReaderSize(conn, 64<<10), auth: NewAuth(tg.user, tg.pass),
		base: tg.url, pending: map[int]chan *Response{}, pkts: make(chan Packet, packetQueue),
		done: make(chan struct{}), epoch: time.Now(), ssrc: drawSSRC(), firstRTP: make(chan struct{}),
	}
	c.byChan.Store(&[256]chanEntry{})
	c.wg.Add(1)
	go c.readLoop()
	if err := c.handshake(ctx); err != nil {
		if c.sessionID() != "" {
			// ctx may be what ended the handshake; the teardown has its
			// own 100 ms bound.
			c.teardown(context.WithoutCancel(ctx))
		}
		c.fail(err)
		c.wg.Wait()
		return nil, err
	}
	if udp {
		c.initReorder()
	}
	c.touch()
	c.wg.Add(1)
	go c.timerLoop()
	return c, nil
}

// secureConn runs the TLS handshake of an rtsps:// dial on raw, bounded by
// ctx and the Timeout, and returns the TLS connection; a failed handshake
// closes raw.
func secureConn(ctx context.Context, cfg Config, tg target, raw net.Conn) (net.Conn, error) {
	conn := tls.Client(raw, clientTLS(cfg, tg))
	hctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	if err := conn.HandshakeContext(hctx); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("rtsp: dial: tls: %w", err)
	}
	return conn, nil
}

// clientTLS returns the client config of an rtsps:// dial: a clone of
// Config.TLS, or a TLS 1.2 floor with none, whose ServerName defaults to the
// URL's host. pkg/rtmp's dial is the twin of this choice.
func clientTLS(cfg Config, tg target) *tls.Config {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.TLS != nil {
		tc = cfg.TLS.Clone()
	}
	if tc.ServerName == "" {
		// An IPv6 zone is no part of a name a certificate can carry.
		tc.ServerName, _, _ = strings.Cut(tg.host, "%")
	}
	return tc
}

// closeGrace is how long closeConn lets a TLS connection send its
// close_notify before the raw connection is closed under it.
const closeGrace = 100 * time.Millisecond

// closeConn closes a connection of the client or the server without waiting
// on the peer. A *tls.Conn closed with no write in flight sends close_notify
// under crypto/tls's own 5 s write deadline, which a peer that stopped
// reading holds for all of it; so the raw connection is closed 100 ms later
// whatever the peer does. A healthy peer still gets its close_notify. Any
// other connection is closed directly.
//
// A TLS close returns nil: what tls.Conn.Close reports is a close_notify that
// was not delivered (the peer stalled, or closed first) or the raw connection
// this function closed itself, and the connection is closed either way.
//
// pkg/rtmp's closeConn is the twin of this function (the two packages do not
// import each other): the two must change together.
func closeConn(c net.Conn) error {
	tc, ok := c.(*tls.Conn)
	if !ok {
		return c.Close()
	}
	raw := tc.NetConn()
	t := time.AfterFunc(closeGrace, func() { _ = raw.Close() })
	_ = tc.Close()
	t.Stop()
	return nil
}

func randomSSRC() uint32 {
	var b [4]byte
	// Since Go 1.24 crypto/rand.Read does not return an error.
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}

func (c *Client) sessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session
}

func ok2xx(r *Response) bool { return r.StatusCode >= 200 && r.StatusCode < 300 }

// handshake runs OPTIONS, DESCRIBE, SETUP and PLAY. Its waits are bounded by
// ctx and Timeout and are not paused while the reader is blocked on a full
// packet queue: a server that sends more than 1024 interleaved frames before
// the PLAY response makes Dial time out.
func (c *Client) handshake(ctx context.Context) error {
	resp, err := c.request(ctx, "OPTIONS", c.base, nil)
	if err != nil {
		var se *StatusError
		if !errors.As(err, &se) {
			return err
		}
		// A second 401 on OPTIONS: DESCRIBE will fail the same way if it
		// matters; some servers only guard DESCRIBE.
	} else if ok2xx(resp) {
		c.getParam = publicHas(resp.Header, "GET_PARAMETER")
	}

	resp, err = c.request(ctx, "DESCRIBE", c.base, Header{"Accept": {"application/sdp"}})
	if err != nil {
		return err
	}
	if !ok2xx(resp) {
		return &StatusError{Method: "DESCRIBE", Code: resp.StatusCode}
	}
	c.ctlBase = c.base
	if cb := resp.Header.Get("Content-Base"); hasScheme(cb) {
		c.ctlBase = stripUserinfoString(cb)
	} else if cl := resp.Header.Get("Content-Location"); hasScheme(cl) {
		c.ctlBase = stripUserinfoString(cl)
	}
	desc, sec, err := parseSDP(resp.Body, c.ctlBase)
	if err != nil {
		return err
	}
	c.desc, c.sec = desc, sec
	if err := c.clientNeedsSRTP(); err != nil {
		return err
	}
	for _, m := range desc.Media {
		if m.Reason != "" {
			continue
		}
		setup := c.setup
		if c.udp {
			setup = c.setupUDP
		}
		if err := setup(ctx, m); err != nil {
			return err
		}
	}
	if len(c.tracks) == 0 {
		return errors.New("rtsp: dial: no supported media")
	}

	resp, err = c.request(ctx, "PLAY", c.desc.Control, Header{"Range": {"npt=0.000-"}})
	if err != nil {
		return err
	}
	if !ok2xx(resp) {
		return &StatusError{Method: "PLAY", Code: resp.StatusCode}
	}
	c.info = mapRTPInfo(ParseRTPInfo(resp.Header.Get("RTP-Info")), c.desc, c.ctlBase)
	return nil
}

func publicHas(h Header, method string) bool {
	for _, v := range h["Public"] {
		for _, m := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(m), method) {
				return true
			}
		}
	}
	return false
}

// setup sets up one media over TCP interleaved, under the profile its m=
// line named; the channels come from the reply when it names them. The
// reply's profile is not read: the SDP decides whether the media is SRTP.
func (c *Client) setup(ctx context.Context, m Media) error {
	sec := c.sec[m.Index]
	want := [2]int{2 * m.Index, 2*m.Index + 1}
	tr := Transport{Protocol: sec.profile() + "/TCP", Unicast: true, Interleaved: want}
	resp, err := c.request(ctx, "SETUP", m.Control, Header{"Transport": {tr.String()}})
	if err != nil {
		return err
	}
	if !ok2xx(resp) {
		return &StatusError{Method: "SETUP", Code: resp.StatusCode}
	}
	if err := c.adoptSession(resp); err != nil {
		return err
	}
	ch := want
	rt, err := ParseTransport(resp.Header.Get("Transport"))
	if err == nil && rt.Interleaved != [2]int{} {
		ch = rt.Interleaved
	}
	table := *c.byChan.Load()
	if ch[0] == ch[1] || ch[0] > 255 || ch[1] > 255 || table[ch[0]].t != nil || table[ch[1]].t != nil {
		return errors.New("rtsp: setup: server chose unusable interleaved channels")
	}
	t := &clientTrack{index: m.Index, rtpCh: ch[0], rtcpCh: ch[1], srtp: sec.context()}
	if err == nil {
		c.clientReplySSRC(t, rt)
	}
	table[ch[0]] = chanEntry{t: t}
	table[ch[1]] = chanEntry{t: t, rtcp: true}
	c.byChan.Store(&table)
	c.tracks = append(c.tracks, t)
	return nil
}

// adoptSession takes the session from the first SETUP reply.
func (c *Client) adoptSession(resp *Response) error {
	if c.sessionID() != "" {
		return nil
	}
	s, err := ParseSession(resp.Header.Get("Session"))
	if err != nil {
		return fmt.Errorf("rtsp: setup: %w", err)
	}
	c.mu.Lock()
	c.session = s.ID
	c.mu.Unlock()
	c.sessionTimeout = s.Timeout
	return nil
}

// mapRTPInfo returns one RTPInfo per media, matched by URL (exactly, then by
// the last path segment), else by order when nothing matched and the counts
// agree. Unknown entries have HasSeq and HasTime false.
func mapRTPInfo(infos []RTPInfo, d Description, base string) []RTPInfo {
	out := make([]RTPInfo, len(d.Media))
	var setUp []int
	for i, m := range d.Media {
		out[i].URL = m.Control
		if m.Reason == "" {
			setUp = append(setUp, i)
		}
	}
	norm := func(s string) string {
		if !hasScheme(s) {
			s = ResolveControl(base, s)
		}
		return strings.TrimRight(stripUserinfoString(s), "/")
	}
	used := make([]bool, len(infos))
	matched := make([]bool, len(d.Media))
	assign := func(i, j int) {
		out[i] = infos[j]
		out[i].URL = d.Media[i].Control
		used[j], matched[i] = true, true
	}
	for _, rule := range []func(ctl, info string) bool{
		func(ctl, info string) bool { return norm(ctl) == norm(info) },
		func(ctl, info string) bool {
			info = strings.TrimRight(info, "/")
			seg := info[strings.LastIndex(info, "/")+1:]
			return seg != "" && strings.HasSuffix(norm(ctl), "/"+seg)
		},
	} {
		for _, i := range setUp {
			for j := range infos {
				if !matched[i] && !used[j] && rule(d.Media[i].Control, infos[j].URL) {
					assign(i, j)
				}
			}
		}
	}
	matchedAny := false
	for _, u := range used {
		matchedAny = matchedAny || u
	}
	if !matchedAny && len(infos) == len(setUp) {
		for j, i := range setUp {
			assign(i, j)
		}
	}
	return out
}

// request sends a request and waits for its response. A 401 re-challenges
// and retries once; a second 401 is a StatusError. Other statuses are
// returned to the caller.
func (c *Client) request(ctx context.Context, method, uri string, extra Header) (*Response, error) {
	for attempt := 0; ; attempt++ {
		ch, cs, err := c.send(method, uri, extra, time.Now().Add(c.cfg.Timeout))
		if err != nil {
			return nil, err
		}
		resp, err := c.await(ctx, method, ch, cs, c.cfg.Timeout)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != 401 {
			return resp, nil
		}
		if attempt > 0 {
			return nil, &StatusError{Method: method, Code: resp.StatusCode}
		}
		if err := c.rechallenge(resp.Header); err != nil {
			return nil, fmt.Errorf("rtsp: %s: status 401: %w", strings.ToLower(method), err)
		}
	}
}

// rechallenge records a 401 challenge; every challenge after the first is
// counted as a re-authentication.
func (c *Client) rechallenge(h Header) error {
	if err := c.auth.Challenge(h); err != nil {
		return err
	}
	c.mu.Lock()
	again := c.challenged
	c.challenged = true
	c.mu.Unlock()
	if again {
		c.nReauth.Add(1)
	}
	return nil
}

// send writes a request and registers its CSeq; the response arrives on the
// returned channel.
func (c *Client) send(method, uri string, extra Header, deadline time.Time) (chan *Response, int, error) {
	req, ch, cs := c.prepare(method, uri, extra)
	if err := c.writeMsg(req, deadline); err != nil {
		c.forget(cs)
		return nil, 0, fmt.Errorf("rtsp: %s: %w", strings.ToLower(method), err)
	}
	return ch, cs, nil
}

// prepare builds a request with its CSeq, Session and Authorization and
// registers the CSeq for the response.
func (c *Client) prepare(method, uri string, extra Header) (*Request, chan *Response, int) {
	ch := make(chan *Response, 1)
	c.mu.Lock()
	c.cseq++
	cs := c.cseq
	c.pending[cs] = ch
	session := c.session
	c.mu.Unlock()

	h := Header{}
	for k, v := range extra {
		h[k] = append([]string(nil), v...)
	}
	h.Set("CSeq", strconv.Itoa(cs))
	h.Set("User-Agent", userAgent)
	if session != "" {
		h.Set("Session", session)
	}
	if a := c.auth.Authorize(method, uri); a != "" {
		h.Set("Authorization", a)
	}
	return &Request{Method: method, URL: uri, Header: h}, ch, cs
}

func (c *Client) forget(cs int) {
	c.mu.Lock()
	delete(c.pending, cs)
	c.mu.Unlock()
}

func (c *Client) await(ctx context.Context, method string, ch chan *Response, cs int, timeout time.Duration) (*Response, error) {
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r, nil
	case <-ctx.Done():
		c.forget(cs)
		return nil, fmt.Errorf("rtsp: %s: %w", strings.ToLower(method), ctx.Err())
	case <-t.C:
		c.forget(cs)
		return nil, fmt.Errorf("rtsp: %s: no response within %v", strings.ToLower(method), timeout)
	case <-c.done:
		return nil, c.err
	}
}

// message is a Request or a Response.
type message interface{ Write(w io.Writer) error }

// writeMsg writes a request or a response under the write mutex.
func (c *Client) writeMsg(m message, deadline time.Time) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.conn.SetWriteDeadline(c.clampDeadline(deadline))
	return m.Write(c.conn)
}

// clampDeadline shortens a write deadline to the close deadline once Close
// has started, so no write outlives the 100 ms teardown bound.
func (c *Client) clampDeadline(d time.Time) time.Time {
	if n := c.closeBy.Load(); n != 0 {
		if cb := time.Unix(0, n); cb.Before(d) {
			return cb
		}
	}
	return d
}

// lockWriteBy takes the write mutex by the deadline. While it waits it
// keeps cutting the current writer's deadline to it, which ends a write
// stuck on a full send buffer.
func (c *Client) lockWriteBy(deadline time.Time) bool {
	for !c.wmu.TryLock() {
		if !time.Now().Before(deadline) {
			return false
		}
		_ = c.conn.SetWriteDeadline(deadline)
		time.Sleep(time.Millisecond)
	}
	return true
}

// writeFrame writes one interleaved frame under the write mutex.
func (c *Client) writeFrame(ch int, data []byte) error {
	b := make([]byte, 4+len(data))
	b[0], b[1] = '$', byte(ch)
	binary.BigEndian.PutUint16(b[2:], uint16(len(data)))
	copy(b[4:], data)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.conn.SetWriteDeadline(c.clampDeadline(time.Now().Add(c.cfg.Timeout)))
	if _, err := c.conn.Write(b); err != nil {
		return fmt.Errorf("rtsp: write rtcp: %w", err)
	}
	return nil
}

// fail ends the session with err: the first call wins, closes the
// connection and wakes every waiter. It closes without the write mutex
// (only Close takes it first), so on a TLS connection a write in flight
// suppresses the close_notify: accepted, these are error paths and closes
// the server started.
func (c *Client) fail(err error) {
	c.failOnce.Do(func() {
		c.err = err
		close(c.done)
		_ = closeConn(c.conn)
		c.closeSockets()
	})
}

func (c *Client) touch() { c.lastPacket.Store(int64(time.Since(c.epoch))) }

// teardown sends TEARDOWN and waits for the answer, all within 100 ms:
// later writes are clamped to that deadline and a writer holding the write
// mutex is cut short; if the mutex is still not free, TEARDOWN is skipped.
func (c *Client) teardown(ctx context.Context) {
	deadline := time.Now().Add(teardownWait)
	c.closeBy.Store(deadline.UnixNano())
	req, ch, cs := c.prepare("TEARDOWN", c.desc.Control, nil)
	if !c.lockWriteBy(deadline) {
		c.forget(cs)
		return
	}
	_ = c.conn.SetWriteDeadline(deadline)
	err := req.Write(c.conn)
	c.wmu.Unlock()
	if err != nil {
		c.forget(cs)
		return
	}
	_, _ = c.await(ctx, "TEARDOWN", ch, cs, time.Until(deadline))
}

// Description returns the parsed SDP. The result is a deep copy.
func (c *Client) Description() Description {
	d := Description{Control: c.desc.Control, Media: make([]Media, len(c.desc.Media))}
	for i, m := range c.desc.Media {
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
		d.Media[i] = m
	}
	return d
}

// RTPInfo returns the PLAY response's RTP-Info, one entry per Media in
// Description order; entries the server did not send have HasSeq and
// HasTime false.
func (c *Client) RTPInfo() []RTPInfo { return append([]RTPInfo(nil), c.info...) }

// Stats returns the counters.
func (c *Client) Stats() ClientStats {
	return ClientStats{
		Resyncs:         c.nResyncs.Load(),
		UnknownChannels: c.nUnknown.Load(),
		ServerRequests:  c.nServerReqs.Load(),
		DupPackets:      c.nDup.Load(),
		Reordered:       c.nReordered.Load(),
		Dropped:         c.nDropped.Load(),
		FallbackTCP:     c.nFallback.Load(),
		Reauth:          c.nReauth.Load(),

		SRTPAuthFailures: c.nSRTPAuth.Load(),
		SRTPReplays:      c.nSRTPReplay.Load(),
	}
}

// ReadPacket returns the next packet. After the session ends it returns the
// packets still queued, then the error that ended it (ErrClosed after
// Close). Over UDP the RTP packets of each track come in sequence order,
// held back at most 200 ms (or 64 packets) behind a missing one; when the
// server ends the session by closing the control connection, the packets
// and BYEs it sent before are still returned, read from the UDP sockets for
// at most 100 ms more.
func (c *Client) ReadPacket() (Packet, error) {
	if c.closed.Load() {
		return Packet{}, ErrClosed
	}
	if c.udp {
		return c.readUDP()
	}
	select {
	case p := <-c.pkts:
		return p, nil
	case <-c.done:
		select {
		case p := <-c.pkts:
			if !c.closed.Load() {
				return p, nil
			}
		default:
		}
		return Packet{}, c.err
	}
}

// Close sends TEARDOWN (waiting at most 100 ms), closes the connection and
// waits for the client's goroutines. Over TLS the close sends close_notify,
// for at most 200 ms more when the server has stopped reading: up to 100 ms
// for a write in flight to end, and 100 ms for the close (closeConn). It is
// idempotent.
func (c *Client) Close() error {
	c.shutdown(context.Background())
	return nil
}

// shutdown is Close with the context the TEARDOWN wait is bound by (besides
// its own 100 ms).
func (c *Client) shutdown(ctx context.Context) {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		select {
		case <-c.done:
		default:
			// While the sockets drain the server has already closed the
			// connection: there is no one to send TEARDOWN to.
			if !c.draining.Load() {
				c.teardown(ctx)
			}
		}
		// A TLS connection is closed under the write mutex, taken within
		// the close grace: closed while a receiver report or a keepalive
		// is being written it would send no close_notify.
		locked := false
		if _, ok := c.conn.(*tls.Conn); ok {
			locked = c.lockWriteBy(time.Now().Add(closeGrace))
		}
		c.fail(ErrClosed)
		if locked {
			c.wmu.Unlock()
		}
		c.wg.Wait()
	})
}
