package rtsp_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

const recordPublic = "OPTIONS, DESCRIBE, ANNOUNCE, SETUP, PLAY, RECORD, GET_PARAMETER, TEARDOWN"

// recordSDP is what ffmpeg 8.0.1 announces for the M2c fixture
// (h264_aac.mp4): an H.264 and an AAC media, controls streamid=0 and 1.
const recordSDP = "v=0\r\n" +
	"o=- 0 0 IN IP4 127.0.0.1\r\n" +
	"s=No Name\r\n" +
	"c=IN IP4 127.0.0.1\r\n" +
	"t=0 0\r\n" +
	"a=tool:libavformat 62.3.100\r\n" +
	"m=video 0 RTP/AVP 96\r\n" +
	"b=AS:299\r\n" +
	"a=framerate:25\r\n" +
	"a=rtpmap:96 H264/90000\r\n" +
	"a=fmtp:96 packetization-mode=1; sprop-parameter-sets=Z01ADeygoP2AiAAAAwAIAAADAZB4oUyw,aOvjyyA=; profile-level-id=4D400D\r\n" +
	"a=control:streamid=0\r\n" +
	"m=audio 0 RTP/AVP 97\r\n" +
	"b=AS:63\r\n" +
	"a=rtpmap:97 MPEG4-GENERIC/48000/2\r\n" +
	"a=fmtp:97 profile-level-id=1;mode=AAC-hbr;sizelength=13;indexlength=3;indexdeltalength=3; config=1190\r\n" +
	"a=control:streamid=1\r\n"

// mediaSDP is an SDP of n H.264 media, controls streamid=0 to n-1.
func mediaSDP(n int) string {
	var b strings.Builder
	b.WriteString("v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=x\r\nt=0 0\r\n")
	for i := range n {
		fmt.Fprintf(&b, "m=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:streamid=%d\r\n", i)
	}
	return b.String()
}

// recHandler is a testHandler that is also a Recorder: every record session
// is sent on recs; record, when set, reads it.
type recHandler struct {
	*testHandler
	recs   chan *rtsp.ServerSession
	record func(ctx context.Context, s *rtsp.ServerSession)
}

func newRecHandler() *recHandler {
	return &recHandler{testHandler: newHandler(), recs: make(chan *rtsp.ServerSession, 16)}
}

func (h *recHandler) Record(ctx context.Context, s *rtsp.ServerSession) {
	h.recs <- s
	if h.record != nil {
		h.record(ctx, s)
		return
	}
	<-ctx.Done()
}

func (h *recHandler) rec(t *testing.T) *rtsp.ServerSession {
	t.Helper()
	select {
	case s := <-h.recs:
		return s
	case <-time.After(3 * time.Second):
		t.Fatal("no session started recording")
		return nil
	}
}

// announce sends an ANNOUNCE with body and reads its response.
func announce(r *raw, url, ctype, body string) *rtsp.Response {
	r.t.Helper()
	r.cseq++
	h := rtsp.Header{"CSeq": {strconv.Itoa(r.cseq)}}
	if ctype != "" {
		h.Set("Content-Type", ctype)
	}
	_ = r.c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	require.NoError(r.t, (&rtsp.Request{Method: "ANNOUNCE", URL: url, Header: h, Body: []byte(body)}).Write(r.c))
	return r.resp()
}

func recOffer(a, b int) string {
	return fmt.Sprintf("RTP/AVP/TCP;unicast;interleaved=%d-%d;mode=record", a, b)
}

// setupRecord sends a record SETUP and adopts the session on success.
func setupRecord(r *raw, url, transport string) *rtsp.Response {
	r.t.Helper()
	resp := r.do("SETUP", url, "Transport", transport)
	if resp.StatusCode == 200 && r.session == "" {
		s, err := rtsp.ParseSession(resp.Header.Get("Session"))
		require.NoError(r.t, err)
		r.session = s.ID
	}
	return resp
}

// rtpFrame is an interleaved RTP packet on ch with sequence number seq.
func rtpFrame(t *testing.T, ch byte, seq uint16, payload ...byte) []byte {
	t.Helper()
	b, err := (&rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: seq, SSRC: 0x1234}, Payload: payload}).Marshal()
	require.NoError(t, err)
	return frameOf(ch, b)
}

func frameOf(ch byte, b []byte) []byte {
	f := make([]byte, 4+len(b))
	f[0], f[1] = '$', ch
	binary.BigEndian.PutUint16(f[2:], uint16(len(b)))
	copy(f[4:], b)
	return f
}

func readPacket(t *testing.T, s *rtsp.ServerSession) rtsp.Packet {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	p, err := s.ReadPacket(ctx)
	require.NoError(t, err)
	return p
}

// startRecording announces recordSDP at base (which may carry a query), sets
// up both media at base+"/streamid=N" over TCP and sends RECORD.
func startRecording(t *testing.T, r *raw, h *recHandler, base string) *rtsp.ServerSession {
	t.Helper()
	require.Equal(t, 200, announce(r, base, "application/sdp", recordSDP).StatusCode)
	for i, ch := range []int{0, 2} {
		resp := setupRecord(r, base+"/streamid="+strconv.Itoa(i), recOffer(ch, ch+1))
		require.Equal(t, 200, resp.StatusCode)
		tr, err := rtsp.ParseTransport(resp.Header.Get("Transport"))
		require.NoError(t, err)
		assert.Equal(t, [2]int{ch, ch + 1}, tr.Interleaved, "the client's channels")
		assert.Equal(t, "record", tr.Mode)
	}
	require.Equal(t, 200, r.do("RECORD", base, "Range", "npt=0.000-").StatusCode)
	return h.rec(t)
}

func recordFlow(t *testing.T, r *raw, srv *rtsp.Server, h *recHandler, hook *authHook, base string, secure bool) {
	t.Helper()
	resp := r.do("OPTIONS", base)
	assert.Equal(t, recordPublic, resp.Header.Get("Public"))
	s := startRecording(t, r, h, base)
	reqs := hook.requests()
	require.Len(t, reqs, 1, "asked once, at ANNOUNCE")
	assert.Equal(t, "ANNOUNCE", reqs[0].Method)
	assert.Equal(t, "cams/cam1", reqs[0].Path)
	assert.Equal(t, "token=abc", reqs[0].Query)
	assert.Equal(t, secure, reqs[0].TLS)
	assert.Equal(t, "grant-ANNOUNCE-1", s.Grant())
	assert.True(t, s.Recording())
	assert.Equal(t, "cams/cam1", s.Path())
	assert.Equal(t, []int{0, 1}, s.Tracks())

	sr := rtsp.BuildSenderReport(0x1234, time.Now(), 90000, 1, 3)
	var buf bytes.Buffer
	buf.Write(rtpFrame(t, 0, 7, 0x65, 1))
	buf.Write(frameOf(1, sr))
	buf.Write(rtpFrame(t, 2, 9, 0x21))
	buf.Write(frameOf(3, sr))
	r.writeRaw(buf.String())
	p := readPacket(t, s)
	require.NotNil(t, p.RTP)
	assert.Equal(t, 0, p.Track)
	assert.Equal(t, uint16(7), p.RTP.SequenceNumber)
	assert.Equal(t, []byte{0x65, 1}, p.RTP.Payload)
	assert.False(t, p.Arrival.IsZero())
	p = readPacket(t, s)
	assert.Equal(t, 0, p.Track)
	assert.Nil(t, p.RTP)
	assert.Equal(t, sr, p.RTCP)
	p = readPacket(t, s)
	require.NotNil(t, p.RTP)
	assert.Equal(t, 1, p.Track)
	assert.Equal(t, uint16(9), p.RTP.SequenceNumber)
	p = readPacket(t, s)
	assert.Equal(t, 1, p.Track)
	assert.Equal(t, sr, p.RTCP)

	st := srv.Stats()
	assert.Equal(t, 1, st.RecordSessions)
	assert.Equal(t, 0, st.Sessions)
	assert.Equal(t, 200, r.do("GET_PARAMETER", base).StatusCode, "keep-alive")
	assert.Equal(t, 200, r.do("TEARDOWN", base).StatusCode)
	_, err := s.ReadPacket(context.Background())
	require.ErrorIs(t, err, rtsp.ErrTeardown)
	assert.True(t, r.eof(2*time.Second))
	assert.Zero(t, srv.Stats().ProtocolErrors)
	require.Eventually(t, func() bool { st := srv.Stats(); return st.RecordSessions == 0 && st.Connections == 0 },
		2*time.Second, 10*time.Millisecond)
}

func TestRecordTCP(t *testing.T) {
	hook := &authHook{}
	h := newRecHandler()
	srv, addr := startAuthServer(t, h, hook)
	r := dialRaw(t, addr)
	recordFlow(t, r, srv, h, hook, "rtsp://"+addr+"/cams/cam1?token=abc", false)
}

func TestRecordTLS(t *testing.T) {
	hook := &authHook{}
	h := newRecHandler()
	ts := startTLSServer(t, h, rtsp.ServerConfig{Authorize: hook.authorize})
	r, _ := dialRawTLS(t, ts.addr, ts.ca.Client())
	recordFlow(t, r, ts.srv, h, hook, "rtsps://"+ts.addr+"/cams/cam1?token=abc", true)
}

func TestRecordSetupQueryForms(t *testing.T) {
	forms := map[string]func(base string, i int) string{
		"no query":            func(b string, i int) string { return fmt.Sprintf("%s/streamid=%d", b, i) },
		"control after query": func(b string, i int) string { return fmt.Sprintf("%s?token=abc/streamid=%d", b, i) },
		"query after control": func(b string, i int) string { return fmt.Sprintf("%s/streamid=%d?token=abc", b, i) },
	}
	for name, form := range forms {
		t.Run(name, func(t *testing.T) {
			hook := &authHook{}
			h := newRecHandler()
			_, addr := startAuthServer(t, h, hook)
			r := dialRaw(t, addr)
			base := "rtsp://" + addr + "/cams/cam1"
			require.Equal(t, 200, announce(r, base+"?token=abc", "application/sdp", recordSDP).StatusCode)
			// Track 1 first, on channels 0-1: the URL, not the order, names the media.
			require.Equal(t, 200, setupRecord(r, form(base, 1), recOffer(0, 1)).StatusCode)
			require.Equal(t, 200, setupRecord(r, form(base, 0), recOffer(2, 3)).StatusCode)
			require.Equal(t, 200, r.do("RECORD", base+"?token=abc").StatusCode)
			s := h.rec(t)
			assert.Equal(t, []int{0, 1}, s.Tracks())
			dump := s.TracksDump()
			assert.Contains(t, dump, "url:"+base+"/streamid=0 ")
			assert.Contains(t, dump, "url:"+base+"/streamid=1 ")
			assert.NotContains(t, dump, "token")
			assert.Len(t, hook.requests(), 1, "asked once, at ANNOUNCE")
			r.writeRaw(string(rtpFrame(t, 0, 1)))
			assert.Equal(t, 1, readPacket(t, s).Track, "channel 0 is track 1's")
		})
	}
}

// refusal is a grant that refuses with a status.
type refusal int

func (r refusal) Status() int { return int(r) }

func TestRecordRefused(t *testing.T) {
	t.Run("hook refuses", func(t *testing.T) {
		hook := &authHook{decide: func(rtsp.AuthRequest) bool { return false }}
		h := newRecHandler()
		srv, addr := startAuthServer(t, h, hook)
		r := dialRaw(t, addr)
		base := "rtsp://" + addr + "/cams/cam1?token=abc"
		assertRefused(t, announce(r, base, "application/sdp", recordSDP), "refused ANNOUNCE")
		assert.Equal(t, 455, setupRecord(r, base+"/streamid=0", recOffer(0, 1)).StatusCode, "nothing kept")
		assert.Equal(t, 455, r.do("RECORD", base).StatusCode)
		assert.Zero(t, srv.Stats().RecordSessions)
		assert.Zero(t, srv.Stats().Rejected)
	})
	for _, c := range []struct {
		status, want int
	}{{404, 404}, {403, 403}, {500, 403}} {
		t.Run(fmt.Sprintf("grant %d", c.status), func(t *testing.T) {
			h := newRecHandler()
			srv, addr := startServer(t, h, rtsp.ServerConfig{Authorize: func(rtsp.AuthRequest) (any, bool) {
				return refusal(c.status), false
			}})
			r := dialRaw(t, addr)
			resp := announce(r, "rtsp://"+addr+"/cams/cam1", "application/sdp", recordSDP)
			assert.Equal(t, c.want, resp.StatusCode)
			assert.Empty(t, resp.Body)
			if c.want == 404 {
				assert.Equal(t, uint64(1), srv.Stats().Rejected)
			}
		})
	}
	t.Run("no Recorder", func(t *testing.T) {
		h := newHandler()
		_, addr := startServer(t, h, rtsp.ServerConfig{Authorize: (&authHook{}).authorize})
		r := dialRaw(t, addr)
		assert.Equal(t, testPublic, r.do("OPTIONS", "*").Header.Get("Public"))
		resp := announce(r, "rtsp://"+addr+"/cams/cam1", "application/sdp", recordSDP)
		assert.Equal(t, 405, resp.StatusCode)
		assert.Equal(t, testPublic, resp.Header.Get("Allow"))
		resp = r.do("RECORD", "rtsp://"+addr+"/cams/cam1")
		assert.Equal(t, 405, resp.StatusCode)
		assert.Equal(t, testPublic, resp.Header.Get("Allow"))
		assert.Equal(t, 461, r.setup(0, recOffer(0, 1)).StatusCode, "mode=record as at HEAD")
	})
}

func TestRecordProtocolErrors(t *testing.T) {
	h := newRecHandler()
	srv, addr := startServer(t, h, rtsp.ServerConfig{Limits: rtsp.Limits{BodyBytes: 4096}})
	base := "rtsp://" + addr + "/cams/cam1"

	r := dialRaw(t, addr)
	assert.Equal(t, 400, announce(r, base, "application/sdp", "").StatusCode, "no body")
	assert.Equal(t, 400, announce(r, base, "", recordSDP).StatusCode, "no Content-Type")
	assert.Equal(t, 400, announce(r, base, "text/plain", recordSDP).StatusCode, "another Content-Type")
	assert.Equal(t, 400, announce(r, base, "application/sdp", mediaSDP(17)).StatusCode, "17 media")
	assert.Equal(t, 400, announce(r, base, "application/sdp", "v=0\r\nnot sdp\r\n").StatusCode, "invalid SDP")
	assert.Equal(t, 400, announce(r, base, "application/sdp", "v=0\r\no=- 0 0 IN IP4 1.2.3.4\r\ns=x\r\nt=0 0\r\n").StatusCode,
		"no media")
	assert.Equal(t, 400, announce(r, base+"/trackID=1", "application/sdp", recordSDP).StatusCode, "a track URL")
	assert.Equal(t, 455, r.do("RECORD", base).StatusCode, "RECORD before SETUP")
	assert.Equal(t, 455, setupRecord(r, base+"/streamid=0", recOffer(0, 1)).StatusCode, "SETUP before ANNOUNCE")
	require.Equal(t, 200, announce(r, base, "Application/SDP; charset=utf-8", recordSDP).StatusCode)
	assert.Equal(t, 455, announce(r, base, "application/sdp", recordSDP).StatusCode, "a second ANNOUNCE")
	assert.Equal(t, 455, setupRecord(r, "rtsp://"+addr+"/cams/other/streamid=0", recOffer(0, 1)).StatusCode,
		"SETUP record on an unannounced path")
	assert.Equal(t, 404, setupRecord(r, base+"/streamid=9", recOffer(0, 1)).StatusCode, "unknown control")
	assert.Equal(t, 461, setupRecord(r, base+"/streamid=0", "RTP/SAVP/TCP;unicast;interleaved=0-1;mode=record").StatusCode,
		"SRTP record")
	assert.Equal(t, 461, setupRecord(r, base+"/streamid=0", "RTP/SAVP;unicast;client_port=5000-5001;mode=record").StatusCode,
		"SRTP record over UDP")
	assert.Equal(t, 461, setupRecord(r, base+"/streamid=0", "RTP/AVP/UDP;unicast;client_port=5000-5001;mode=record").StatusCode,
		"UDP on a server without UDPHost")
	assert.Equal(t, 461, setupRecord(r, base+"/streamid=0", "RTP/AVP/TCP;multicast;mode=record").StatusCode, "multicast")
	assert.Equal(t, 461, setupRecord(r, base+"/streamid=0", recOffer(0, 1)+";destination=10.9.9.9").StatusCode,
		"foreign destination")
	require.Equal(t, 200, setupRecord(r, base+"/streamid=0", "RTP/AVP/TCP;unicast;interleaved=0-1;mode=\"RECORD\"").StatusCode,
		"mode in any case, quoted")
	assert.Equal(t, 455, setupRecord(r, base+"/streamid=0", recOffer(2, 3)).StatusCode, "media set up twice")
	assert.Equal(t, 461, setupRecord(r, base+"/streamid=1", tcpOffer(2, 3)).StatusCode, "a play offer on a record session")
	assert.Equal(t, 454, r.do("SETUP", base+"/streamid=1", "Transport", recOffer(2, 3), "Session", "bogus").StatusCode)
	id := r.session
	r.session = ""
	assert.Equal(t, 455, r.do("SETUP", base+"/streamid=1", "Transport", recOffer(2, 3)).StatusCode, "second session")
	assert.Equal(t, 454, r.do("RECORD", base).StatusCode, "RECORD without Session")
	r.session = id
	assert.Equal(t, 455, r.play().StatusCode, "PLAY on a record session")
	assert.Equal(t, 404, r.do("RECORD", "rtsp://"+addr+"/cams/other").StatusCode, "RECORD of another path")
	assert.Zero(t, srv.Stats().ProtocolErrors)
	require.Equal(t, 200, r.do("RECORD", base).StatusCode)
	s := h.rec(t)
	assert.Equal(t, 200, r.do("RECORD", base).StatusCode, "repeated RECORD")
	assert.Equal(t, 455, setupRecord(r, base+"/streamid=1", recOffer(2, 3)).StatusCode, "SETUP after RECORD")
	assert.Equal(t, 455, r.play().StatusCode, "PLAY after RECORD")
	assert.Error(t, s.WritePackets(0, []*rtp.Packet{{Payload: []byte{1}}}), "a record session sends no RTP")

	r.writeRaw(string(rtpFrame(t, 6, 1)) + string(frameOf(0, []byte{0x80})) + string(rtpFrame(t, 0, 2)))
	p := readPacket(t, s)
	require.NotNil(t, p.RTP)
	assert.Equal(t, uint16(2), p.RTP.SequenceNumber, "channel 6 and RTP that does not parse are dropped")
	assert.Equal(t, uint64(2), srv.Stats().ProtocolErrors)

	// A body over Limits closes the connection, as any oversized request does.
	r = dialRaw(t, addr)
	before := srv.Stats().ProtocolErrors
	big := recordSDP + strings.Repeat("a=x-pad:0123456789abcdef\r\n", 200)
	// The server may close before the whole body is written: the write's
	// result is not what is tested.
	_ = (&rtsp.Request{
		Method: "ANNOUNCE", URL: base, Header: rtsp.Header{"CSeq": {"1"}, "Content-Type": {"application/sdp"}}, Body: []byte(big),
	}).Write(r.c)
	assert.True(t, r.eof(2*time.Second))
	assert.Equal(t, before+1, srv.Stats().ProtocolErrors)

	// 16 media are taken.
	r = dialRaw(t, addr)
	assert.Equal(t, 200, announce(r, base, "application/sdp", mediaSDP(16)).StatusCode, "16 media")
	assert.Equal(t, 200, setupRecord(r, base+"/streamid=15", recOffer(0, 1)).StatusCode)
}

func TestRecordQueueDrops(t *testing.T) {
	h := newRecHandler()
	srv, addr := startServer(t, h, rtsp.ServerConfig{})
	r := dialRaw(t, addr)
	base := "rtsp://" + addr + "/cams/cam1"
	require.Equal(t, 200, announce(r, base, "application/sdp", recordSDP).StatusCode)
	require.Equal(t, 200, setupRecord(r, base+"/streamid=0", recOffer(0, 1)).StatusCode)
	require.Equal(t, 200, r.do("RECORD", base).StatusCode)
	s := h.rec(t)

	const sent = 1100
	var buf bytes.Buffer
	for i := range sent {
		buf.Write(rtpFrame(t, 0, uint16(i), byte(i)))
	}
	r.writeRaw(buf.String())
	// Answered after every frame before it was read: the reader never blocked
	// the connection.
	assert.Equal(t, 200, r.do("GET_PARAMETER", base).StatusCode)
	assert.Equal(t, uint64(sent-1024), srv.Stats().RecordDropped)
	assert.Equal(t, 1024, s.DiscardQueued())
	assert.Zero(t, s.DiscardQueued())

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	_, err := s.ReadPacket(ctx)
	cancel()
	require.ErrorIs(t, err, context.DeadlineExceeded, "nothing queued")
	r.writeRaw(string(rtpFrame(t, 0, 5000)))
	p := readPacket(t, s)
	assert.Equal(t, uint16(5000), p.RTP.SequenceNumber)
	assert.Equal(t, uint64(sent-1024), srv.Stats().RecordDropped)
}

func TestRecordQueueBytes(t *testing.T) {
	h := newRecHandler()
	srv, addr := startServer(t, h, rtsp.ServerConfig{})
	r := dialRaw(t, addr)
	base := "rtsp://" + addr + "/cams/cam1"
	require.Equal(t, 200, announce(r, base, "application/sdp", recordSDP).StatusCode)
	require.Equal(t, 200, setupRecord(r, base+"/streamid=0", recOffer(0, 1)).StatusCode)
	require.Equal(t, 200, r.do("RECORD", base).StatusCode)
	s := h.rec(t)

	// 70 packets of 64012 bytes: 65 fit in 4 MiB, the rest are dropped
	// although the queue has room for 1024 packets.
	const payload, sent = 64000, 70
	const fit = (4 << 20) / (payload + 12)
	big := make([]byte, payload)
	var buf bytes.Buffer
	for i := range sent {
		buf.Write(rtpFrame(t, 0, uint16(i), big...))
	}
	r.writeRaw(buf.String())
	assert.Equal(t, 200, r.do("GET_PARAMETER", base).StatusCode)
	assert.Equal(t, uint64(sent-fit), srv.Stats().RecordDropped)
	p := readPacket(t, s)
	assert.Equal(t, uint16(0), p.RTP.SequenceNumber)
	assert.Equal(t, fit-1, s.DiscardQueued())

	// The budget is released: a full queue's worth fits again.
	buf.Reset()
	for i := range fit {
		buf.Write(rtpFrame(t, 0, uint16(1000+i), big...))
	}
	r.writeRaw(buf.String())
	assert.Equal(t, 200, r.do("GET_PARAMETER", base).StatusCode)
	assert.Equal(t, uint64(sent-fit), srv.Stats().RecordDropped)
	assert.Equal(t, fit, s.DiscardQueued())
}

func TestRecordFramesBeforeRecordDropped(t *testing.T) {
	h := newRecHandler()
	srv, addr := startServer(t, h, rtsp.ServerConfig{})
	r := dialRaw(t, addr)
	base := "rtsp://" + addr + "/cams/cam1"
	require.Equal(t, 200, announce(r, base, "application/sdp", recordSDP).StatusCode)
	require.Equal(t, 200, setupRecord(r, base+"/streamid=0", recOffer(0, 1)).StatusCode)
	var buf bytes.Buffer
	for i := range 10 {
		buf.Write(rtpFrame(t, 0, uint16(i), make([]byte, 60000)...))
	}
	r.writeRaw(buf.String())
	require.Equal(t, 200, r.do("RECORD", base).StatusCode)
	s := h.rec(t)
	assert.Zero(t, s.DiscardQueued(), "nothing queued before RECORD")
	assert.Equal(t, uint64(10), srv.Stats().RecordDropped)
	assert.Zero(t, srv.Stats().ProtocolErrors)
	r.writeRaw(string(rtpFrame(t, 0, 77)))
	assert.Equal(t, uint16(77), readPacket(t, s).RTP.SequenceNumber)
}

func TestRecordNoQueryKept(t *testing.T) {
	h := newRecHandler()
	_, addr := startServer(t, h, rtsp.ServerConfig{})
	r := dialRaw(t, addr)
	base := "rtsp://" + addr + "/cams/cam1"
	// The session control and the second media's control are absolute and
	// carry the query.
	sdp := strings.Replace(recordSDP, "a=control:streamid=1", "a=control:"+base+"/streamid=1?token=abc", 1)
	sdp = strings.Replace(sdp, "a=tool:", "a=control:"+base+"?token=abc\r\na=tool:", 1)
	require.Equal(t, 200, announce(r, base+"?token=abc", "application/sdp", sdp).StatusCode)
	require.Equal(t, 200, setupRecord(r, base+"?token=abc/streamid=0", recOffer(0, 1)).StatusCode)
	require.Equal(t, 200, setupRecord(r, base+"/streamid=1?token=abc", recOffer(2, 3)).StatusCode)
	require.Equal(t, 200, r.do("RECORD", base+"?token=abc").StatusCode)
	s := h.rec(t)
	d := s.Announced()
	assert.Equal(t, base, d.Control)
	require.Len(t, d.Media, 2)
	assert.Equal(t, base+"/streamid=0", d.Media[0].Control)
	assert.Equal(t, base+"/streamid=1", d.Media[1].Control)
	assert.Equal(t, rtsp.CodecH264, d.Media[0].Codec)
	assert.Equal(t, rtsp.CodecAAC, d.Media[1].Codec)
	d.Media[0].ParamSets[0][0] = 0
	assert.Equal(t, byte(0x67), s.Announced().Media[0].ParamSets[0][0], "Announced returns a copy")
	assert.NotContains(t, s.TracksDump(), "token")
	assert.NotContains(t, fmt.Sprintf("%+v", s.Announced()), "token")

	_, err := rtsp.ParseSDP([]byte("v=0\r\nsecret-token-xyz\r\n"), base+"?token=abc")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret")
	assert.NotContains(t, err.Error(), "token")
	r = dialRaw(t, addr)
	resp := announce(r, base+"?token=abc", "application/sdp", "v=0\r\nsecret-token-xyz\r\n")
	assert.Equal(t, 400, resp.StatusCode)
	assert.Empty(t, resp.Body)

	// A playing session announced nothing and reads nothing.
	assert.False(t, (&rtsp.ServerSession{}).Recording())
	assert.Empty(t, (&rtsp.ServerSession{}).Announced().Media)
	assert.Zero(t, (&rtsp.ServerSession{}).DiscardQueued())
	_, err = (&rtsp.ServerSession{}).ReadPacket(context.Background())
	assert.Error(t, err)
}

func TestRecordCloseNoBye(t *testing.T) {
	h := newRecHandler()
	h.record = func(ctx context.Context, s *rtsp.ServerSession) {
		if s.Path() != "cams/cam2" { // cam2's Record returns at once
			<-ctx.Done()
		}
	}
	srv, addr := startServer(t, h, rtsp.ServerConfig{})
	quiet := func(r *raw) {
		t.Helper()
		_ = r.c.SetReadDeadline(time.Now().Add(2 * time.Second))
		rest, err := io.ReadAll(r.br)
		require.NoError(t, err, "the connection closes")
		assert.Empty(t, rest, "no RTCP BYE")
	}

	// ServerSession.Close.
	r := dialRaw(t, addr)
	s := startRecording(t, r, h, "rtsp://"+addr+"/cams/cam1")
	s.Close()
	quiet(r)
	require.True(t, ended(s, time.Second))
	_, err := s.ReadPacket(context.Background())
	require.ErrorIs(t, err, rtsp.ErrSessionClosed)

	// Record returning.
	r = dialRaw(t, addr)
	s = startRecording(t, r, h, "rtsp://"+addr+"/cams/cam2")
	quiet(r)
	require.True(t, ended(s, time.Second))

	// Server.Close.
	r = dialRaw(t, addr)
	s = startRecording(t, r, h, "rtsp://"+addr+"/cams/cam3")
	require.NoError(t, srv.Close())
	quiet(r)
	require.True(t, ended(s, time.Second))
}

func TestPlayUnchanged(t *testing.T) {
	h := newRecHandler()
	h.play = producer(5 * time.Millisecond)
	srv, addr := startServer(t, h, rtsp.ServerConfig{})
	c := dial(t, "rtsp://"+addr+"/live/cam", testConfig())
	s := h.session(t)
	n := map[int]int{}
	readUntil(t, c, 3*time.Second, func(p rtsp.Packet) bool {
		if p.RTP != nil {
			n[p.Track]++
		}
		return n[0] >= 4 && n[1] >= 2
	})
	assert.False(t, s.Recording())
	assert.Equal(t, []int{0, 1}, s.Tracks())
	assert.Equal(t, 1, srv.Stats().Sessions)
	assert.Zero(t, srv.Stats().RecordSessions)

	r := dialRaw(t, addr)
	assert.Equal(t, recordPublic, r.do("OPTIONS", "*").Header.Get("Public"))
	resp := describe(r, r.base)
	require.Equal(t, 200, resp.StatusCode)
	assert.Equal(t, "application/sdp", resp.Header.Get("Content-Type"))
	assert.Equal(t, 404, describe(r, "rtsp://"+addr+"/live/nope").StatusCode)
	assert.Equal(t, 459, r.do("SETUP", r.base, "Transport", tcpOffer(0, 1)).StatusCode, "aggregate SETUP")
	assert.Equal(t, 455, r.do("PLAY", r.base).StatusCode, "PLAY before SETUP")
	assert.Equal(t, 461, r.setup(0, "RTP/AVP;unicast;client_port=5000-5001").StatusCode, "UDP without a pair")
	require.Equal(t, 200, r.setup(0, tcpOffer(0, 1)).StatusCode)
	require.Equal(t, 200, r.setup(1, tcpOffer(2, 3)).StatusCode)
	assert.Equal(t, 455, r.do("RECORD", r.base).StatusCode, "RECORD on a playing session")
	assert.Equal(t, 455, announce(r, r.base, "application/sdp", recordSDP).StatusCode, "ANNOUNCE on a playing session")
	resp = r.play()
	require.Equal(t, 200, resp.StatusCode)
	assert.NotEmpty(t, resp.Header.Get("RTP-Info"))
	f, err := r.frame()
	require.NoError(t, err)
	assert.Contains(t, []byte{0, 2}, f.ch)
	s = h.session(t)
	assert.Equal(t, 2, srv.Stats().Sessions)
	// A playing session's close still says BYE.
	s.Close()
	sawBye := false
	for {
		f, err := r.frame()
		if err != nil {
			break
		}
		if f.ch == 1 || f.ch == 3 {
			sawBye = sawBye || bytes.Contains(rtcpTypes(f.data), []byte{203})
		}
	}
	assert.True(t, sawBye)
}
