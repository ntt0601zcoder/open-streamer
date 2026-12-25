package rtmptest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

const (
	playStreamID = 1
	csidControl  = 2
	csidAggr     = 7

	// exchangeTimeout bounds a play server's handshake and command
	// exchange, and each write.
	exchangeTimeout = 10 * time.Second

	// Aggregates hold at most aggMaxTags tags spanning less than aggMaxSpan
	// milliseconds.
	aggMaxTags = 8
	aggMaxSpan = 1000
)

// PlayOptions script a PlayServer.
type PlayOptions struct {
	// Aggregate sends the tags as aggregate messages (type 22) of at most 8
	// tags spanning less than 1 s, with the sub-tags' own timestamps.
	Aggregate bool
	// NotFound answers play with onStatus NetStream.Play.StreamNotFound
	// and sends no media. The description echoes the play name as sent,
	// query included ("stream <name> not found"), as some servers do.
	NotFound bool
	// Hold sends nothing after the tags and never ends the stream, like a
	// live source gone silent.
	Hold bool
	// Pace sends each tag when its timestamp is due relative to the first,
	// like a live source; without it the tags are sent at once. It is not
	// combined with Aggregate.
	Pace bool
	// TLS makes the server an RTMPS one: every connection is a TLS server
	// with this config, and URL returns rtmps://.
	TLS *tls.Config
}

// PlayRequest is what a client asked a PlayServer for. Stream is the play
// name as sent, query included.
type PlayRequest struct {
	App, Stream, TCURL string
}

// PlayServer is a scripted RTMP server on 127.0.0.1 that every client may
// play from. It answers connect, createStream and play; then it sends
// StreamBegin(1), onStatus NetStream.Play.Start, the tags, onStatus
// NetStream.Play.UnpublishNotify and StreamEOF(1) (unless Hold is set), and
// keeps the connection open until the client closes it. It never pings.
type PlayServer struct {
	// Addr is the host:port the server listens on.
	Addr string

	tags []rtmp.FLVTag
	opt  PlayOptions
	ln   net.Listener
	wg   sync.WaitGroup

	mu         sync.Mutex
	conns      map[net.Conn]struct{}
	closed     bool
	reqs       []PlayRequest
	aggregates int
}

// NewPlayServer starts a play server that serves tags to every client. It is
// closed when the test ends, closing its connections and waiting for their
// goroutines.
func NewPlayServer(t testing.TB, tags []rtmp.FLVTag, opt PlayOptions) *PlayServer {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("rtmptest: play server: %v", err)
	}
	s := &PlayServer{Addr: ln.Addr().String(), tags: tags, opt: opt, ln: ln, conns: make(map[net.Conn]struct{})}
	s.wg.Add(1)
	go s.acceptLoop()
	t.Cleanup(s.close)
	return s
}

// URL returns rtmp://Addr/path, or rtmps://Addr/path with PlayOptions.TLS.
func (s *PlayServer) URL(path string) string {
	return scheme(s.opt.TLS) + s.Addr + "/" + path
}

// scheme is the URL scheme of a server with the TLS option c.
func scheme(c *tls.Config) string {
	if c != nil {
		return "rtmps://"
	}
	return "rtmp://"
}

// serverConn is the conn a server's goroutine serves c through: c itself,
// or a TLS server on it. Its handshake runs with the first read, under that
// read's deadline. The servers keep c, the raw conn, to close at the end of
// the test: closing it never waits on the peer.
func serverConn(c net.Conn, cfg *tls.Config) net.Conn {
	if cfg != nil {
		return tls.Server(c, cfg)
	}
	return c
}

// Requests returns the play requests received so far, in order.
func (s *PlayServer) Requests() []PlayRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]PlayRequest(nil), s.reqs...)
}

// Aggregates counts the aggregate messages sent so far.
func (s *PlayServer) Aggregates() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.aggregates
}

func (s *PlayServer) close() {
	_ = s.ln.Close()
	s.mu.Lock()
	s.closed = true
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *PlayServer) acceptLoop() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = c.Close()
			return
		}
		s.conns[c] = struct{}{}
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.conns, c)
				s.mu.Unlock()
				_ = c.Close()
			}()
			s.serve(serverConn(c, s.opt.TLS))
		}()
	}
}

// playConn is one client connection of a PlayServer.
type playConn struct {
	conn net.Conn
	cw   *rtmp.ChunkWriter
}

func (p *playConn) write(csid uint32, m rtmp.Message) error {
	_ = p.conn.SetWriteDeadline(time.Now().Add(exchangeTimeout))
	return p.cw.WriteMessage(csid, m)
}

func (p *playConn) command(streamID uint32, vals ...any) error {
	b, err := rtmp.EncodeAMF0(vals...)
	if err != nil {
		return err
	}
	return p.write(csidCommand, rtmp.Message{Type: rtmp.MsgCommandAMF0, StreamID: streamID, Payload: b})
}

func (p *playConn) status(level, code, desc string) error {
	return p.command(playStreamID, "onStatus", 0, nil, rtmp.Object{
		{Key: "level", Value: level}, {Key: "code", Value: code}, {Key: "description", Value: desc},
	})
}

func (p *playConn) userControl(event uint16) error {
	b := binary.BigEndian.AppendUint16(nil, event)
	b = binary.BigEndian.AppendUint32(b, playStreamID)
	return p.write(csidControl, rtmp.Message{Type: rtmp.MsgUserControl, Payload: b})
}

// serve runs one connection; any error ends it.
func (s *PlayServer) serve(c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(exchangeTimeout))
	br := bufio.NewReader(c)
	if err := rtmp.ServerHandshake(struct {
		io.Reader
		io.Writer
	}{br, c}, rand.Reader); err != nil {
		return
	}
	p := &playConn{conn: c, cw: rtmp.NewChunkWriter(c)}
	cr := rtmp.NewChunkReader(br, rtmp.ChunkLimits{})
	if !s.exchange(p, cr) {
		return
	}
	if !s.opt.NotFound && s.sendTags(p) == nil && !s.opt.Hold {
		if p.status("status", "NetStream.Play.UnpublishNotify", "stream ended") == nil {
			_ = p.userControl(1) // StreamEOF
		}
	}
	// Hold the connection until the client closes it.
	_ = c.SetReadDeadline(time.Time{})
	_, _ = io.Copy(io.Discard, br)
}

// exchange answers commands up to play and reports whether play was
// answered.
func (s *PlayServer) exchange(p *playConn, cr *rtmp.ChunkReader) bool {
	var app, tcURL string
	for {
		vals, err := readCommand(cr)
		if err != nil {
			return false
		}
		txn := vals[1]
		switch vals[0] {
		case "connect":
			if len(vals) > 2 {
				obj, _ := vals[2].(rtmp.Object)
				v, _ := obj.Get("app")
				app, _ = v.(string)
				v, _ = obj.Get("tcUrl")
				tcURL, _ = v.(string)
			}
			if p.connected(txn) != nil {
				return false
			}
		case "createStream":
			if p.command(0, "_result", txn, nil, playStreamID) != nil {
				return false
			}
		case "play":
			var name string
			if len(vals) > 3 {
				name, _ = vals[3].(string)
			}
			s.mu.Lock()
			s.reqs = append(s.reqs, PlayRequest{App: app, Stream: name, TCURL: tcURL})
			s.mu.Unlock()
			if s.opt.NotFound {
				return p.status("error", "NetStream.Play.StreamNotFound", "stream "+name+" not found") == nil
			}
			return p.userControl(0) == nil && // StreamBegin
				p.status("status", "NetStream.Play.Reset", "Playing and resetting "+name) == nil &&
				p.status("status", "NetStream.Play.Start", "Started playing "+name) == nil &&
				p.command(playStreamID, "|RtmpSampleAccess", true, true) == nil &&
				s.sendMetaData(p) == nil
		}
	}
}

// connected answers connect with Window Ack Size, Set Peer Bandwidth, Set
// Chunk Size 4096 and _result.
func (p *playConn) connected(txn any) error {
	win := binary.BigEndian.AppendUint32(nil, 2_500_000)
	if err := p.write(csidControl, rtmp.Message{Type: rtmp.MsgWindowAckSize, Payload: win}); err != nil {
		return err
	}
	if err := p.write(csidControl, rtmp.Message{Type: rtmp.MsgSetPeerBandwidth, Payload: append(win, 2)}); err != nil {
		return err
	}
	_ = p.conn.SetWriteDeadline(time.Now().Add(exchangeTimeout))
	if err := p.cw.SetChunkSize(chunkSize); err != nil {
		return err
	}
	return p.command(0, "_result", txn,
		rtmp.Object{{Key: "fmsVer", Value: "FMS/3,0,1,123"}, {Key: "capabilities", Value: 31}},
		rtmp.Object{
			{Key: "level", Value: "status"},
			{Key: "code", Value: "NetConnection.Connect.Success"},
			{Key: "description", Value: "Connection succeeded."},
			{Key: "objectEncoding", Value: 0},
		})
}

// sendMetaData sends an onMetaData data message when tags is not empty and
// does not start with its own script tag, so media never comes first.
func (s *PlayServer) sendMetaData(p *playConn) error {
	if len(s.tags) == 0 || s.tags[0].Type == rtmp.FLVScript {
		return nil
	}
	b, err := rtmp.EncodeAMF0("onMetaData", rtmp.ECMAArray{{Key: "duration", Value: 0}})
	if err != nil {
		return err
	}
	return p.write(csidData, rtmp.Message{Type: rtmp.MsgDataAMF0, StreamID: playStreamID, Payload: b})
}

// sendTags sends the tags one message each, or grouped into aggregates.
func (s *PlayServer) sendTags(p *playConn) error {
	if !s.opt.Aggregate {
		start := time.Now()
		for _, t := range s.tags {
			if s.opt.Pace {
				// A closed connection fails the write that follows.
				time.Sleep(time.Until(start.Add(time.Duration(int32(t.Timestamp-s.tags[0].Timestamp)) * time.Millisecond)))
			}
			csid := uint32(csidData)
			switch t.Type {
			case rtmp.FLVAudio:
				csid = csidAudio
			case rtmp.FLVVideo:
				csid = csidVideo
			}
			if err := p.write(csid, rtmp.Message{Type: t.Type, StreamID: playStreamID, Timestamp: t.Timestamp, Payload: t.Data}); err != nil {
				return err
			}
		}
		return nil
	}
	for i := 0; i < len(s.tags); {
		first := s.tags[i].Timestamp
		var body []byte
		n := 0
		for ; i < len(s.tags) && n < aggMaxTags; i, n = i+1, n+1 {
			t := s.tags[i]
			if n > 0 && int32(t.Timestamp-first) >= aggMaxSpan {
				break
			}
			body = appendAggregateTag(body, t)
		}
		if err := p.write(csidAggr, rtmp.Message{Type: rtmp.MsgAggregate, StreamID: playStreamID, Timestamp: first, Payload: body}); err != nil {
			return err
		}
		s.mu.Lock()
		s.aggregates++
		s.mu.Unlock()
	}
	return nil
}

// appendAggregateTag appends t as an aggregate sub-message: an FLV tag
// header (type, 24-bit size, 24+8-bit timestamp, stream id 0), the data and
// the back-pointer.
func appendAggregateTag(b []byte, t rtmp.FLVTag) []byte {
	n, ts := len(t.Data), t.Timestamp
	b = append(b, t.Type, byte(n>>16), byte(n>>8), byte(n),
		byte(ts>>16), byte(ts>>8), byte(ts), byte(ts>>24), 0, 0, 0)
	b = append(b, t.Data...)
	return binary.BigEndian.AppendUint32(b, uint32(11+n))
}

// PublishServerOptions script a PublishServer.
type PublishServerOptions struct {
	// Reject refuses every publish: the client gets
	// NetStream.Publish.BadName "stream not available".
	Reject bool
	// CloseAfter, when positive, closes each connection once it has
	// received that many media messages.
	CloseAfter int
	// AckOnly makes the server send nothing once publishing but the
	// acknowledgements of the client's window: no pings.
	AckOnly bool
	// Config is the server's session Config (rtmp.Accept's). AckOnly
	// overrides its PingInterval.
	Config rtmp.Config
	// TLS makes the server an RTMPS one: every connection is a TLS server
	// with this config, handed to rtmp.Accept, and URL returns rtmps://.
	TLS *tls.Config
}

// PublishServer is an RTMP server on 127.0.0.1 that every client may publish
// to, built on rtmp.Accept. It records each publish request and every media
// message received (copies), in order across connections, and how each
// connection's stream ended.
type PublishServer struct {
	// Addr is the host:port the server listens on.
	Addr string

	opt PublishServerOptions
	ln  net.Listener
	wg  sync.WaitGroup

	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
	reqs   []rtmp.Request
	media  []rtmp.Media
	ends   []error
}

// NewPublishServer starts a publish server. It is closed when the test ends,
// closing its connections and waiting for their goroutines.
func NewPublishServer(t testing.TB, opt PublishServerOptions) *PublishServer {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("rtmptest: publish server: %v", err)
	}
	if opt.AckOnly {
		// Longer than any test.
		opt.Config.PingInterval = 24 * time.Hour
	}
	s := &PublishServer{Addr: ln.Addr().String(), opt: opt, ln: ln, conns: make(map[net.Conn]struct{})}
	s.wg.Add(1)
	go s.acceptLoop()
	t.Cleanup(s.close)
	return s
}

// URL returns rtmp://Addr/path, or rtmps://Addr/path with
// PublishServerOptions.TLS.
func (s *PublishServer) URL(path string) string {
	return scheme(s.opt.TLS) + s.Addr + "/" + path
}

// Requests returns the publish requests received so far, in order, rejected
// ones included.
func (s *PublishServer) Requests() []rtmp.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]rtmp.Request(nil), s.reqs...)
}

// Media returns the media messages received so far, in order. Data messages
// have their "@setDataFrame" removed, as rtmp.ServerConn.ReadMedia does.
func (s *PublishServer) Media() []rtmp.Media {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]rtmp.Media(nil), s.media...)
}

// Ends returns, for each accepted publish that has ended, ReadMedia's
// terminal error (io.EOF when the client ended the stream), or nil when the
// server closed the connection itself (CloseAfter).
func (s *PublishServer) Ends() []error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]error(nil), s.ends...)
}

func (s *PublishServer) close() {
	_ = s.ln.Close()
	s.mu.Lock()
	s.closed = true
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *PublishServer) acceptLoop() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = c.Close()
			return
		}
		s.conns[c] = struct{}{}
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.conns, c)
				s.mu.Unlock()
				_ = c.Close()
			}()
			s.serve(serverConn(c, s.opt.TLS))
		}()
	}
}

// serve runs one connection; Accept closes c on error.
func (s *PublishServer) serve(c net.Conn) {
	sc, err := rtmp.Accept(context.Background(), c, s.opt.Config, func(r rtmp.Request) error {
		s.mu.Lock()
		s.reqs = append(s.reqs, r)
		s.mu.Unlock()
		if s.opt.Reject || r.Play {
			return rtmp.ErrStreamNotAvailable
		}
		return nil
	})
	if err != nil {
		return
	}
	defer func() { _ = sc.Close() }()
	for n := 0; s.opt.CloseAfter <= 0 || n < s.opt.CloseAfter; n++ {
		m, err := sc.ReadMedia()
		if err != nil {
			s.mu.Lock()
			s.ends = append(s.ends, err)
			s.mu.Unlock()
			return
		}
		m.Payload = bytes.Clone(m.Payload)
		s.mu.Lock()
		s.media = append(s.media, m)
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.ends = append(s.ends, nil)
	s.mu.Unlock()
}
