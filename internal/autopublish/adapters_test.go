package autopublish

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/datarhei/gosrt/packet"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// rtmpConn is one RTMP publish to path over loopback: the client's conn
// and the server's accepted conn.
func rtmpConn(t *testing.T, path string) (*rtmp.PublishConn, *rtmp.ServerConn) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	type acc struct {
		sc  *rtmp.ServerConn
		err error
	}
	ch := make(chan acc, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			ch <- acc{nil, err}
			return
		}
		sc, err := rtmp.Accept(ctx, c, rtmp.Config{}, nil)
		ch <- acc{sc, err}
	}()
	pc, err := rtmp.Publish(ctx, "rtmp://"+ln.Addr().String()+"/"+path, rtmp.Config{})
	require.NoError(t, err)
	a := <-ch
	require.NoError(t, a.err)
	t.Cleanup(func() { _ = pc.Close(); _ = a.sc.Close() })
	return pc, a.sc
}

// ended reports whether the client's conn was closed by the server
// within waitFor.
func ended(pc *rtmp.PublishConn) bool {
	select {
	case <-pc.Done():
		return true
	case <-time.After(waitFor):
		return false
	}
}

var tcpRemote = &net.TCPAddr{IP: net.IPv4(192, 0, 2, 7), Port: 5000}

// The RTMP adapter: the query reaches the token check, the sink's Busy is
// the registry's, and its Offer publishes an RTMP publisher.
func TestRTMPResolver(t *testing.T) {
	e := newEnv(t)
	res := e.svc.RTMP()

	_, ok := res.Resolve("x/hd/r1", "a=1", tcpRemote, false)
	assert.False(t, ok, "no token")
	assert.InDelta(t, 1, e.refused(t, sessions.RTMP, "missing"), 0)
	_, ok = res.Resolve("nope/r1", "", tcpRemote, false)
	assert.False(t, ok)
	assert.InDelta(t, 1, e.refused(t, sessions.RTMP, "unknown"), 0)

	sink, ok := res.Resolve("x/hd/r1", "a=1&token="+tok(t, "x-hd-r1", ""), tcpRemote, true)
	require.True(t, ok)
	assert.False(t, sink.Busy(time.Now()))
	pc, sc := rtmpConn(t, "x/hd/r1")
	require.True(t, sink.Offer(sc))
	assert.True(t, sink.Busy(time.Now()), "the registry's: parked")
	assert.InDelta(t, 1, e.refused(t, sessions.RTMP, "busy"), 0, "a busy answer is counted")
	recs := e.publishes()
	require.Len(t, recs, 1)
	assert.Equal(t, sessions.RTMP, recs[0].Output)
	assert.True(t, recs[0].Secure)
	assert.Equal(t, "192.0.2.7:5000", recs[0].Remote)
	slot, err := e.reg.Attach("x-hd-r1", true)
	require.NoError(t, err)
	t.Cleanup(slot.Close)
	got, err := nextWithin(slot, waitFor)
	require.NoError(t, err)
	assert.Equal(t, "rtmp", got.Protocol())

	// The publisher's end ends its session.
	_ = pc.Close()
	e.waitPublishes(t, 0)
}

// Two publishers of one new path both pass the listener's reserve (a
// resolved route reserves nothing): one runtime stream is made, the
// second offer is refused and its conn closed; closing it again is safe
// and counts nothing more.
func TestRTMPTwoOnOneNewPath(t *testing.T) {
	e := newEnv(t)
	res := e.svc.RTMP()
	s1, ok := res.Resolve("cams/two", "", tcpRemote, false)
	require.True(t, ok)
	s2, ok := res.Resolve("cams/two", "", tcpRemote, false)
	require.True(t, ok)
	assert.Len(t, e.streams.Runtime(), 1)
	assert.False(t, s2.Busy(time.Now()))

	pc1, c1 := rtmpConn(t, "cams/two")
	pc2, c2 := rtmpConn(t, "cams/two")
	require.True(t, s1.Offer(c1))
	require.False(t, s2.Offer(c2))
	assert.True(t, ended(pc2), "the refused publisher was closed")
	require.NoError(t, c2.Close(), "the listener's close after the sink's")
	assert.InDelta(t, 1, e.refused(t, sessions.RTMP, "busy"), 0)
	e.waitPublishes(t, 1)
	select {
	case <-pc1.Done():
		t.Fatal("the first publisher was closed")
	default:
	}
	assert.Len(t, e.streams.startCalls(), 1)
}

// A sink with the parked publisher's token ID is not busy and replaces it;
// one with another ID is not busy either, and its offer is refused; one
// without an ID is busy.
func TestRTMPSameIDSink(t *testing.T) {
	e := newEnv(t)
	res := e.svc.RTMP()
	s1, ok := res.Resolve("x/hd/id", "token="+tok(t, "x-hd-id", "cam-a"), tcpRemote, false)
	require.True(t, ok)
	pc1, c1 := rtmpConn(t, "x/hd/id")
	require.True(t, s1.Offer(c1))

	s2, ok := res.Resolve("x/hd/id", "token="+tok(t, "x-hd-id", "cam-a"), tcpRemote, false)
	require.True(t, ok, "the same ID is not refused busy")
	assert.False(t, s2.Busy(time.Now()))
	_, c2 := rtmpConn(t, "x/hd/id")
	require.True(t, s2.Offer(c2))
	assert.True(t, ended(pc1), "replaced")

	s3, ok := res.Resolve("x/hd/id", "token="+tok(t, "x-hd-id", "cam-b"), tcpRemote, false)
	require.True(t, ok)
	assert.False(t, s3.Busy(time.Now()), "the offer decides")
	pc3, c3 := rtmpConn(t, "x/hd/id")
	require.False(t, s3.Offer(c3))
	assert.True(t, ended(pc3))

	_, ok = res.Resolve("x/hd/id", "token="+tok(t, "x-hd-id", ""), tcpRemote, false)
	assert.False(t, ok, "no ID: busy at Resolve")
	e.waitPublishes(t, 1)
}

// A Resolve whose sink the listener drops (it was unregistered meanwhile:
// rejected_unknown) leaves nothing behind but the runtime stream, which
// is idle from its creation and reaped.
func TestRTMPLateResolve(t *testing.T) {
	e := newEnv(t)
	sink, ok := e.svc.RTMP().Resolve("cams/late", "", tcpRemote, false)
	require.True(t, ok)
	require.NotNil(t, sink)
	assert.Empty(t, e.publishes())
	e.clk.Add(IdleTimeout + time.Second)
	e.svc.Reap(e.clk.Now())
	assert.Equal(t, []stopCall{{"cams-late", stream.EndIdle}}, e.streams.stopCalls())
	e.svc.mu.Lock()
	assert.Empty(t, e.svc.live)
	e.svc.mu.Unlock()
}

// answer is how a fake SRT request was answered.
type answer struct {
	accepted bool
	reason   srt.RejectionReason
}

// fakeReq is an srt.ConnRequest.
type fakeReq struct {
	encrypted bool
	answers   chan answer
	conn      *fakeSRT
	mu        sync.Mutex
	n         int
}

func newReq(encrypted bool) *fakeReq {
	return &fakeReq{encrypted: encrypted, answers: make(chan answer, 4), conn: newFakeSRT()}
}

func (r *fakeReq) RemoteAddr() net.Addr                   { return &net.UDPAddr{IP: net.IPv4(192, 0, 2, 8), Port: 9000} }
func (r *fakeReq) Version() uint32                        { return 5 }
func (r *fakeReq) StreamId() string                       { return "" }
func (r *fakeReq) SocketId() uint32                       { return 1 }
func (r *fakeReq) PeerSocketId() uint32                   { return 2 }
func (r *fakeReq) IsEncrypted() bool                      { return r.encrypted }
func (r *fakeReq) SetPassphrase(string) error             { return errors.New("no") }
func (r *fakeReq) SetRejectionReason(srt.RejectionReason) {}

func (r *fakeReq) Accept() (srt.Conn, error) {
	r.count()
	r.answers <- answer{accepted: true}
	return r.conn, nil
}

func (r *fakeReq) Reject(reason srt.RejectionReason) {
	r.count()
	r.answers <- answer{reason: reason}
}

func (r *fakeReq) count() {
	r.mu.Lock()
	r.n++
	r.mu.Unlock()
}

func (r *fakeReq) answered() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n
}

func (r *fakeReq) wait(t *testing.T) answer {
	t.Helper()
	select {
	case a := <-r.answers:
		return a
	case <-time.After(waitFor):
		t.Fatal("the request was not answered")
		return answer{}
	}
}

// fakeSRT is an accepted SRT conn that reads nothing until it is closed.
type fakeSRT struct {
	srt.Conn // nil: unused
	closed   chan struct{}
	once     sync.Once
}

func newFakeSRT() *fakeSRT { return &fakeSRT{closed: make(chan struct{})} }

func (f *fakeSRT) ReadPacket() (packet.Packet, error) {
	<-f.closed
	return nil, io.EOF
}

func (f *fakeSRT) RemoteAddr() net.Addr { return &net.UDPAddr{IP: net.IPv4(192, 0, 2, 8), Port: 9000} }

func (f *fakeSRT) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

func (f *fakeSRT) isClosed() bool { return isDone(f.closed) }

// The SRT adapter answers from a goroutine of its own, at most 16 at a
// time, and answers every request.
func TestSRTHandler(t *testing.T) {
	e := newEnv(t)
	h := e.svc.SRT()

	// Accepted and published.
	r := newReq(false)
	h.AnswerPublish(r, "cams/s1", "a=1")
	require.True(t, r.wait(t).accepted)
	e.waitPublishes(t, 1)
	recs := e.publishes()
	assert.Equal(t, sessions.SRT, recs[0].Output)
	assert.Equal(t, "192.0.2.8:9000", recs[0].Remote)
	assert.False(t, recs[0].Secure)

	// A busy one is refused at Resolve.
	r = newReq(false)
	h.AnswerPublish(r, "cams/s1", "")
	assert.Equal(t, answer{reason: srt.REJ_RESOURCE}, r.wait(t))
	assert.InDelta(t, 1, e.refused(t, sessions.SRT, "busy"), 0)

	r = newReq(true)
	h.AnswerPublish(r, "cams/s2", "")
	assert.Equal(t, answer{reason: srt.REJ_RESOURCE}, r.wait(t))
	assert.InDelta(t, 1, e.refused(t, sessions.SRT, "encrypted"), 0)

	r = newReq(false)
	h.AnswerPublish(r, "x/hd/s3", "token=bad")
	assert.Equal(t, answer{reason: srt.REJX_UNAUTHORIZED}, r.wait(t))
	assert.InDelta(t, 1, e.refused(t, sessions.SRT, "invalid"), 0)

	r = newReq(false)
	h.AnswerPublish(r, "nope/s4", "")
	assert.Equal(t, answer{reason: srt.REJ_RESOURCE}, r.wait(t))
	assert.InDelta(t, 1, e.refused(t, sessions.SRT, "unknown"), 0)

	// An offer refused after the accept closes the conn: a retired slot,
	// which a token ID's publish reaches (its Resolve skips the busy
	// check).
	_, err := e.svc.Resolve(req(sessions.SRT, "x/hd/s5", tok(t, "x-hd-s5", "")))
	require.NoError(t, err)
	slot, err := e.reg.Attach("x-hd-s5", true)
	require.NoError(t, err)
	t.Cleanup(slot.Close)
	e.clk.Add(IdleTimeout + time.Second)
	require.True(t, e.reg.Retire("x-hd-s5", IdleTimeout))
	r = newReq(false)
	h.AnswerPublish(r, "x/hd/s5", "token="+tok(t, "x-hd-s5", "cam-5"))
	require.True(t, r.wait(t).accepted)
	require.Eventually(t, r.conn.isClosed, waitFor, time.Millisecond)
	assert.InDelta(t, 2, e.refused(t, sessions.SRT, "busy"), 0)
	assert.Equal(t, 1, r.answered())
}

// AnswerPublish returns at once, even while Resolve waits on the manager;
// the 17th request in flight is refused "limit"; every request is
// answered, including the ones in flight when Run's context ends and
// the ones after it.
func TestSRTHandlerBounded(t *testing.T) {
	e := newEnv(t)
	entered, block := make(chan string, maxSRTPending), make(chan struct{})
	e.streams.entered, e.streams.block = entered, block
	h := e.svc.SRT()
	reqs := make([]*fakeReq, 0, maxSRTPending)
	for i := range maxSRTPending {
		r := newReq(false)
		reqs = append(reqs, r)
		returned := make(chan struct{})
		go func() {
			h.AnswerPublish(r, "cams/b"+strconv.Itoa(i), "")
			close(returned)
		}()
		select {
		case <-returned:
		case <-time.After(waitFor):
			t.Fatal("AnswerPublish blocked")
		}
	}
	for range maxSRTPending {
		<-entered
	}
	over := newReq(false)
	h.AnswerPublish(over, "cams/over", "")
	assert.Equal(t, answer{reason: srt.REJ_RESOURCE}, over.wait(t))
	assert.InDelta(t, 1, e.refused(t, sessions.SRT, "limit"), 0)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.svc.Run(ctx)
	}()
	cancel()
	<-done
	late := newReq(false)
	h.AnswerPublish(late, "cams/late", "")
	assert.Equal(t, answer{reason: srt.REJ_CLOSE}, late.wait(t))

	close(block)
	for _, r := range reqs {
		a := r.wait(t)
		assert.True(t, a.accepted || a.reason == srt.REJ_RESOURCE, "answered: %+v", a)
		assert.Equal(t, 1, r.answered())
	}
	require.Eventually(t, func() bool { return len(e.svc.srtSlots) == 0 }, waitFor, time.Millisecond)
	// Their publishers park, and the registry's close ends them.
	e.reg.Close()
	for _, r := range reqs {
		require.Eventually(t, r.conn.isClosed, waitFor, time.Millisecond)
	}
}

// rtspHandler is a pkg/rtsp handler that plays nothing and records
// through the service.
type rtspHandler struct {
	rtsp.Recorder
	recorded chan struct{}
}

func (h *rtspHandler) Describe(string) ([]rtsp.TrackDesc, bool)  { return nil, false }
func (h *rtspHandler) Play(context.Context, *rtsp.ServerSession) {}

func (h *rtspHandler) Record(ctx context.Context, s *rtsp.ServerSession) {
	h.Recorder.Record(ctx, s)
	h.recorded <- struct{}{}
}

const recordSDP = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=x\r\nt=0 0\r\n" +
	"m=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:streamid=0\r\n"

// rtspClient is a scripted RTSP client.
type rtspClient struct {
	t    *testing.T
	c    net.Conn
	br   *bufio.Reader
	cseq int
	sess string
}

func dialRTSP(t *testing.T, addr string) *rtspClient {
	t.Helper()
	c, err := (&net.Dialer{Timeout: waitFor}).Dial("tcp", addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return &rtspClient{t: t, c: c, br: bufio.NewReader(c)}
}

func (c *rtspClient) do(method, u string, body string, kv ...string) *rtsp.Response {
	c.t.Helper()
	c.cseq++
	h := rtsp.Header{"CSeq": {strconv.Itoa(c.cseq)}}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	if c.sess != "" {
		h.Set("Session", c.sess)
	}
	_ = c.c.SetDeadline(time.Now().Add(waitFor))
	require.NoError(c.t, (&rtsp.Request{Method: method, URL: u, Header: h, Body: []byte(body)}).Write(c.c))
	resp, err := rtsp.ReadResponse(c.br, rtsp.Limits{})
	require.NoError(c.t, err)
	return resp
}

func (c *rtspClient) announce(u string) int {
	c.t.Helper()
	return c.do("ANNOUNCE", u, recordSDP, "Content-Type", "application/sdp").StatusCode
}

// The RTSP adapter: ANNOUNCE's grant is the Ticket, an unknown path is
// 404 and a bad token 403; Record offers an RTP publisher and returns
// when it ends.
func TestRTSPAnnounce(t *testing.T) {
	e := newEnv(t)
	h := &rtspHandler{Recorder: e.svc.Recorder(), recorded: make(chan struct{}, 4)}
	srv := rtsp.NewServer(h, rtsp.ServerConfig{Authorize: e.svc.Announce})
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	addr := ln.Addr().String()

	assert.Equal(t, 404, dialRTSP(t, addr).announce("rtsp://"+addr+"/nope/x"))
	assert.Equal(t, 404, dialRTSP(t, addr).announce("rtsp://"+addr+"/live/cam8"), "taken")
	assert.Equal(t, 403, dialRTSP(t, addr).announce("rtsp://"+addr+"/x/hd/r1?token=bad"))
	assert.InDelta(t, 1, e.refused(t, sessions.RTSP, "unknown"), 0)
	assert.InDelta(t, 1, e.refused(t, sessions.RTSP, "taken"), 0)
	assert.InDelta(t, 1, e.refused(t, sessions.RTSP, "invalid"), 0)

	g, ok := e.svc.Announce(rtsp.AuthRequest{Method: "ANNOUNCE", Path: "x/hd/r2", Query: "token=" + tok(t, "x-hd-r2", "")})
	require.True(t, ok)
	assert.Equal(t, "x-hd-r2", g.(Ticket).Name)

	slot, err := e.reg.Attach("cams-r3", false)
	require.NoError(t, err)
	t.Cleanup(slot.Close)
	c := dialRTSP(t, addr)
	base := "rtsp://" + addr + "/cams/r3"
	require.Equal(t, 200, c.announce(base+"?a=1"))
	resp := c.do("SETUP", base+"/streamid=0", "", "Transport", "RTP/AVP/TCP;unicast;interleaved=0-1;mode=record")
	require.Equal(t, 200, resp.StatusCode)
	s, err := rtsp.ParseSession(resp.Header.Get("Session"))
	require.NoError(t, err)
	c.sess = s.ID
	require.Equal(t, 200, c.do("RECORD", base, "").StatusCode)

	p, err := nextWithin(slot, waitFor)
	require.NoError(t, err)
	assert.Equal(t, "rtsp", p.Protocol())
	b, err := (&rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: 7, SSRC: 1}, Payload: []byte{1, 2}}).Marshal()
	require.NoError(t, err)
	frame := make([]byte, 4+len(b))
	frame[0], frame[1] = '$', 0
	binary.BigEndian.PutUint16(frame[2:], uint16(len(b)))
	copy(frame[4:], b)
	_, err = c.c.Write(frame)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	u, err := p.Next(ctx)
	require.NoError(t, err)
	require.NotNil(t, u.RTP)
	assert.Equal(t, uint16(7), u.RTP.RTP.SequenceNumber)
	// Publish opens the session once the slot took the publisher, in the
	// server's Record goroutine: the reader above may be ahead of it.
	e.waitPublishes(t, 1)
	recs := e.publishes()
	require.Len(t, recs, 1)
	assert.Equal(t, "cams-r3", recs[0].Stream)
	assert.Equal(t, sessions.RTSP, recs[0].Output)

	_ = p.Close() // the publisher ends: Record returns
	select {
	case <-h.recorded:
	case <-time.After(waitFor):
		t.Fatal("Record did not return")
	}
	e.waitPublishes(t, 0)
}

// Record of a session without a Ticket, and one whose offer is refused,
// returns at once; one whose context ends closes its publisher.
func TestRecordEdges(t *testing.T) {
	e := newEnv(t)
	h := &rtspHandler{Recorder: e.svc.Recorder(), recorded: make(chan struct{}, 4)}
	grant := make(chan any, 4)
	srv := rtsp.NewServer(h, rtsp.ServerConfig{Authorize: func(r rtsp.AuthRequest) (any, bool) { return <-grant, true }})
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	addr := ln.Addr().String()

	record := func(g any) *rtspClient {
		grant <- g
		c := dialRTSP(t, addr)
		base := "rtsp://" + addr + "/cams/q"
		require.Equal(t, 200, c.announce(base))
		resp := c.do("SETUP", base+"/streamid=0", "", "Transport", "RTP/AVP/TCP;unicast;interleaved=0-1;mode=record")
		require.Equal(t, 200, resp.StatusCode)
		s, err := rtsp.ParseSession(resp.Header.Get("Session"))
		require.NoError(t, err)
		c.sess = s.ID
		require.Equal(t, 200, c.do("RECORD", base, "").StatusCode)
		return c
	}
	wait := func() {
		t.Helper()
		select {
		case <-h.recorded:
		case <-time.After(waitFor):
			t.Fatal("Record did not return")
		}
	}

	record("not a ticket")
	wait()

	tk, err := e.svc.Resolve(req(sessions.RTSP, "cams/q1", ""))
	require.NoError(t, err)
	require.NoError(t, e.svc.Publish(tk, newPub("rtsp"))) // parked: the next is busy
	record(tk)
	wait()
	assert.InDelta(t, 1, e.refused(t, sessions.RTSP, "busy"), 0)

	tk, err = e.svc.Resolve(req(sessions.RTSP, "cams/q2", ""))
	require.NoError(t, err)
	c := record(tk)
	e.waitPublishes(t, 2)
	c.do("TEARDOWN", "rtsp://"+addr+"/cams/q", "")
	wait()
	e.waitPublishes(t, 1)
}

// A publisher that arrives between Resolve and the listener's Busy makes
// the listener reject the push without an offer: the sink's busy answer
// is counted once.
func TestRTMPBusyAtSinkCounted(t *testing.T) {
	e := newEnv(t)
	sink, ok := e.svc.RTMP().Resolve("cams/nb", "", tcpRemote, false)
	require.True(t, ok)
	tk, err := e.svc.Resolve(req(sessions.SRT, "cams/nb", ""))
	require.NoError(t, err)
	require.NoError(t, e.svc.Publish(tk, newPub("srt")))
	assert.InDelta(t, 0, e.refused(t, sessions.RTMP, "busy"), 0)
	assert.True(t, sink.Busy(time.Now()))
	assert.InDelta(t, 1, e.refused(t, sessions.RTMP, "busy"), 0)
}

// recordEnv is an RTSP server recording through e's service, with the
// record idle window shortened to idle.
type recordEnv struct {
	e    *env
	h    *rtspHandler
	addr string
}

func newRecordEnv(t *testing.T, idle time.Duration) *recordEnv {
	t.Helper()
	e := newEnv(t)
	e.svc.recordIdle = idle
	h := &rtspHandler{Recorder: e.svc.Recorder(), recorded: make(chan struct{}, 4)}
	srv := rtsp.NewServer(h, rtsp.ServerConfig{Authorize: e.svc.Announce})
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return &recordEnv{e: e, h: h, addr: ln.Addr().String()}
}

// record starts a record session of the configured stream cam7 over TCP.
func (r *recordEnv) record(t *testing.T) *rtspClient {
	t.Helper()
	c := dialRTSP(t, r.addr)
	base := "rtsp://" + r.addr + "/live/cam7"
	require.Equal(t, 200, c.announce(base+"?token="+tok(t, "cam7", "")))
	resp := c.do("SETUP", base+"/streamid=0", "", "Transport", "RTP/AVP/TCP;unicast;interleaved=0-1;mode=record")
	require.Equal(t, 200, resp.StatusCode)
	s, err := rtsp.ParseSession(resp.Header.Get("Session"))
	require.NoError(t, err)
	c.sess = s.ID
	require.Equal(t, 200, c.do("RECORD", base, "").StatusCode)
	return c
}

// taken attaches cam7's reader and takes the record session's publisher,
// so that no park timer can end it.
func (r *recordEnv) taken(t *testing.T) publish.Publisher {
	t.Helper()
	slot, err := r.e.reg.Attach("cam7", true)
	require.NoError(t, err)
	t.Cleanup(slot.Close)
	r.record(t)
	p, err := nextWithin(slot, waitFor)
	require.NoError(t, err)
	assert.Equal(t, "rtsp", p.Protocol())
	return p
}

// A taken record session of a configured stream (which the reaper never
// ends) that sends nothing is closed after the idle window, well before
// any park timeout, and its session ends.
func TestRecordSilentClosed(t *testing.T) {
	const idle = 300 * time.Millisecond
	r := newRecordEnv(t, idle)
	start := time.Now()
	p := r.taken(t)
	r.e.waitPublishes(t, 1)
	select {
	case <-r.h.recorded:
	case <-time.After(waitFor):
		t.Fatal("the silent record session was not closed")
	}
	took := time.Since(start)
	assert.GreaterOrEqual(t, took, idle, "not before the window")
	assert.Less(t, took, publish.ParkTimeout/2, "the idle window closed it, not a park timer")
	require.Eventually(t, func() bool { return isDone(p.Done()) }, waitFor, time.Millisecond)
	r.e.waitPublishes(t, 0)
	require.Eventually(t, func() bool { return len(r.e.endedReasons()["cam7"]) == 1 }, waitFor, time.Millisecond)
}

// A record session that keeps sending outlives several idle windows: its
// last packet, not its offer, starts the window. The test is paced by its
// packets' delivery, not by sleeps.
func TestRecordSendingStays(t *testing.T) {
	const idle = 300 * time.Millisecond
	r := newRecordEnv(t, idle)
	slot, err := r.e.reg.Attach("cam7", true)
	require.NoError(t, err)
	t.Cleanup(slot.Close)
	c := r.record(t)
	start := time.Now()
	p, err := nextWithin(slot, waitFor)
	require.NoError(t, err)

	b, err := (&rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SSRC: 1}, Payload: []byte{1}}).Marshal()
	require.NoError(t, err)
	frame := make([]byte, 4+len(b))
	frame[0] = '$'
	binary.BigEndian.PutUint16(frame[2:], uint16(len(b)))
	copy(frame[4:], b)
	for seq := 0; time.Since(start) <= 3*idle; seq++ {
		binary.BigEndian.PutUint16(frame[6:], uint16(seq)) // the RTP sequence number
		_ = c.c.SetWriteDeadline(time.Now().Add(waitFor))
		_, err = c.c.Write(frame)
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), waitFor)
		u, err := p.Next(ctx)
		cancel()
		require.NoError(t, err, "the session was closed while sending")
		require.NotNil(t, u.RTP)
		assert.Equal(t, uint16(seq), u.RTP.RTP.SequenceNumber)
	}
	select {
	case <-r.h.recorded:
		t.Fatal("a sending record session was closed")
	default:
	}
	assert.False(t, isDone(p.Done()), "the publisher is open")
	assert.Len(t, r.e.publishes(), 1)
}

// The idle test reads the later of the last packet and the offer.
func TestRecordStale(t *testing.T) {
	offered := t0
	assert.False(t, stale(time.Time{}, offered, t0.Add(IdleTimeout), IdleTimeout), "a whole window from the offer")
	assert.True(t, stale(time.Time{}, offered, t0.Add(IdleTimeout+1), IdleTimeout))
	assert.False(t, stale(t0.Add(time.Minute), offered, t0.Add(time.Minute+IdleTimeout), IdleTimeout), "a packet restarts it")
	assert.True(t, stale(t0.Add(time.Minute), offered, t0.Add(time.Minute+IdleTimeout+1), IdleTimeout))
}
