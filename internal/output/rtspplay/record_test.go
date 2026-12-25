package rtspplay

import (
	"context"
	"io"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// playPublic is the Public header of a server that only plays (HEAD's).
const playPublic = "OPTIONS, DESCRIBE, SETUP, PLAY, GET_PARAMETER, TEARDOWN"

// recordPublic is the Public header of a server with Options.Record.
const recordPublic = "OPTIONS, DESCRIBE, ANNOUNCE, SETUP, PLAY, RECORD, GET_PARAMETER, TEARDOWN"

// publishSDP is an SDP of one H.264 media, control streamid=0.
const publishSDP = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=x\r\nt=0 0\r\n" +
	"m=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:streamid=0\r\n"

// fakeRecorder is an Options.Record that sends each session it gets on
// recs and holds it until its context ends.
type fakeRecorder struct{ recs chan *rtsp.ServerSession }

func newFakeRecorder() *fakeRecorder { return &fakeRecorder{recs: make(chan *rtsp.ServerSession, 4)} }

func (f *fakeRecorder) Record(ctx context.Context, s *rtsp.ServerSession) {
	f.recs <- s
	<-ctx.Done()
}

// announceHook is an Options.Announce that keeps its requests and answers
// with grant and ok.
type announceHook struct {
	mu    sync.Mutex
	reqs  []rtsp.AuthRequest
	grant any
	ok    bool
}

func (a *announceHook) announce(r rtsp.AuthRequest) (any, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reqs = append(a.reqs, r)
	return a.grant, a.ok
}

func (a *announceHook) requests() []rtsp.AuthRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]rtsp.AuthRequest(nil), a.reqs...)
}

// refusal is an announce grant refusing with a status.
type refusal int

func (r refusal) Status() int { return int(r) }

// announce sends an ANNOUNCE of publishSDP to u on c and returns the
// response.
func (c *rawConn) announce(t *testing.T, u string) *rtsp.Response {
	t.Helper()
	h := rtsp.Header{}
	h.Set("Content-Type", "application/sdp")
	return c.send(t, &rtsp.Request{Method: "ANNOUNCE", URL: u, Header: h, Body: []byte(publishSDP)})
}

// send writes req with the next CSeq and reads its response.
func (c *rawConn) send(t *testing.T, req *rtsp.Request) *rtsp.Response {
	t.Helper()
	c.cseq++
	req.Header.Set("CSeq", strconv.Itoa(c.cseq))
	require.NoError(t, req.Write(c))
	_ = c.SetReadDeadline(time.Now().Add(waitFor))
	resp, err := rtsp.ReadResponse(c.br, rtsp.Limits{})
	require.NoError(t, err)
	return resp
}

// Options.Announce sees every ANNOUNCE, in the play app or not, with its
// path and query; the grant it returns is the record session's, which goes
// to Options.Record.
func TestAnnounceForwarded(t *testing.T) {
	g := newGate(t, true)
	hook := &announceHook{grant: "publish-grant", ok: true}
	rec := newFakeRecorder()
	e := start(t, Options{Sessions: g.svc, Announce: hook.announce, Record: rec}, false)

	for _, path := range []string{"cams/cam1", "live/s"} {
		t.Run(path, func(t *testing.T) {
			base := "rtsp://" + e.addr + "/" + path
			c := dialRaw(t, e.addr, nil)
			assert.Equal(t, recordPublic, c.do(t, "OPTIONS", base, nil).Header.Get("Public"))
			require.Equal(t, 200, c.announce(t, base+"?token=abc").StatusCode)
			last := hook.requests()[len(hook.requests())-1]
			assert.Equal(t, "ANNOUNCE", last.Method)
			assert.Equal(t, path, last.Path)
			assert.Equal(t, "token=abc", last.Query)
			assert.False(t, last.TLS)
			resp := c.request(t, "SETUP", base+"?token=abc/streamid=0",
				rtsp.Header{"Transport": {"RTP/AVP/TCP;unicast;interleaved=0-1;mode=record"}})
			sess, err := rtsp.ParseSession(resp.Header.Get("Session"))
			require.NoError(t, err)
			c.request(t, "RECORD", base+"?token=abc", rtsp.Header{"Session": {sess.ID}})
			var s *rtsp.ServerSession
			select {
			case s = <-rec.recs:
			case <-time.After(waitFor):
				t.Fatal("Record was not called")
			}
			assert.Equal(t, "publish-grant", s.Grant())
			assert.True(t, s.Recording())
			assert.Equal(t, path, s.Path())
			c.request(t, "TEARDOWN", base, rtsp.Header{"Session": {sess.ID}})
			_, err = s.ReadPacket(context.Background())
			require.ErrorIs(t, err, rtsp.ErrTeardown)
		})
	}
	assert.Len(t, hook.requests(), 2, "asked once per ANNOUNCE, never for its SETUP or RECORD")
	assert.Equal(t, noneRefused, g.refused(t), "the play gate is not asked about a publish")
	assert.Empty(t, g.records())

	// A refusal is 403, or 404 when its grant says so.
	for _, c := range []struct {
		grant any
		want  int
	}{{nil, 403}, {refusal(404), 404}, {refusal(403), 403}} {
		hook.mu.Lock()
		hook.grant, hook.ok = c.grant, false
		hook.mu.Unlock()
		conn := dialRaw(t, e.addr, nil)
		assert.Equal(t, c.want, conn.announce(t, "rtsp://"+e.addr+"/cams/cam1").StatusCode)
	}
}

// With Record and no Announce, an ANNOUNCE is never admitted: 403, in the
// play app or not, and Record is never called.
func TestAnnounceWithoutHook(t *testing.T) {
	rec := newFakeRecorder()
	e := start(t, Options{Record: rec}, false)
	require.NotNil(t, e.srv.opt.Server.Authorize, "the hook is installed with Record alone")
	for _, path := range []string{"cams/cam1", "live/s", "live/nope"} {
		c := dialRaw(t, e.addr, nil)
		resp := c.announce(t, "rtsp://"+e.addr+"/"+path)
		assert.Equal(t, 403, resp.StatusCode, path)
		r := c.do(t, "SETUP", "rtsp://"+e.addr+"/"+path+"/streamid=0",
			rtsp.Header{"Transport": {"RTP/AVP/TCP;unicast;interleaved=0-1;mode=record"}})
		assert.Equal(t, 455, r.StatusCode, "nothing of the ANNOUNCE was kept")
	}
	assert.Empty(t, rec.recs)
	assert.Zero(t, e.srv.Stats().Server.RecordSessions)
}

// Without Record the server is no Recorder: OPTIONS and ANNOUNCE are
// answered as at HEAD, with or without Sessions and Announce.
func TestNoRecordIs405(t *testing.T) {
	g := newGate(t, false)
	for name, opt := range map[string]Options{
		"bare":     {},
		"sessions": {Sessions: g.svc},
		"announce": {Sessions: g.svc, Announce: (&announceHook{ok: true}).announce},
	} {
		t.Run(name, func(t *testing.T) {
			e := start(t, opt, false)
			c := dialRaw(t, e.addr, nil)
			base := "rtsp://" + e.addr + "/cams/cam1"
			assert.Equal(t, playPublic, c.do(t, "OPTIONS", "*", nil).Header.Get("Public"))
			resp := c.announce(t, base)
			assert.Equal(t, 405, resp.StatusCode)
			assert.Equal(t, playPublic, resp.Header.Get("Allow"))
			resp = c.do(t, "RECORD", base, nil)
			assert.Equal(t, 405, resp.StatusCode)
			_, isRecorder := any(e.srv).(rtsp.Recorder)
			assert.False(t, isRecorder)
		})
	}
}

// With Record set, play keeps its gate: DESCRIBE and SETUP of the play app
// go through Sessions.Authorize and DescribeGranted, and without Sessions
// every stream plays as before.
func TestPlayGateUnchanged(t *testing.T) {
	var h rtsp.Handler = recorder{}
	_, granted := h.(rtsp.GrantedDescriber)
	assert.True(t, granted, "the Recorder handler forwards DescribeGranted")
	t.Run("sessions", func(t *testing.T) {
		g := newGate(t, true)
		hook := &announceHook{ok: true}
		e := startLive(t, Options{Sessions: g.svc, Announce: hook.announce, Record: newFakeRecorder()}, false)

		r := describe(t, e.addr, e.url)
		assert.Equal(t, 403, r.StatusCode)
		assert.Empty(t, r.Body)
		assert.InDelta(t, 1.0, g.refused(t)["missing"], 0)
		assert.Equal(t, 404, describe(t, e.addr, "rtsp://"+e.addr+"/live/nope").StatusCode, "the one 404")
		assert.Equal(t, 404, describe(t, e.addr, "rtsp://"+e.addr+"/cams/cam1").StatusCode, "outside the app")
		assert.InDelta(t, 1.0, g.refused(t)["missing"], 0)

		c := dialRaw(t, e.addr, nil)
		setup := c.do(t, "SETUP", e.url+"/trackID=0", rtsp.Header{"Transport": {"RTP/AVP/TCP;unicast;interleaved=0-1"}})
		assert.Equal(t, 403, setup.StatusCode)

		c = dialRaw(t, e.addr, nil)
		desc := c.request(t, "DESCRIBE", e.url+"?token="+g.token(t, time.Hour, "viewer-1"), rtsp.Header{})
		assert.Contains(t, string(desc.Body), "m=video")
		c.setupPlay(t, e.url+"/trackID=0", e.url)
		go func() { _, _ = io.Copy(io.Discard, c.br) }()
		rec := g.record(t, 1)
		assert.True(t, rec.Authorized)
		assert.Equal(t, "viewer-1", rec.TokenID)
		assert.Empty(t, hook.requests(), "play never asks Announce")
	})
	t.Run("no sessions", func(t *testing.T) {
		e := startLive(t, Options{Record: newFakeRecorder()}, false)
		require.NotNil(t, e.srv.opt.Server.Authorize)
		assert.Equal(t, 200, describe(t, e.addr, e.url+"?token=whatever").StatusCode)
		assert.Equal(t, 404, describe(t, e.addr, "rtsp://"+e.addr+"/live/nope").StatusCode)
		c := play(t, e.url, "tcp", nil)
		res := wait(t, collect(c, videoAUs(sessionOf(c), 5)))
		require.NoError(t, res.err)
		require.NoError(t, c.Close())
		waitStats(t, e, func(st Stats) bool { return st.EndedTeardown == 1 })
	})
}
