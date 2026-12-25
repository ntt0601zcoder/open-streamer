package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/rtmpsrv"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// camsTemplate is an open prefix template cams on the prefix cams, its
// runtime streams served over HLS and HTTP-TS.
func camsTemplate() string {
	return "  - name: cams\n    prefixes: [cams]\n    max_streams: 10\n" +
		"    inputs:\n      - url: \"publish://\"\n    outputs: {hls: true, httpts: true}\n"
}

// templatesYAML is a templates section of the entries.
func templatesYAML(entries ...string) string { return "templates:\n" + strings.Join(entries, "") }

// pubClock is the clock of the publish slots and the auto-publish service
// (Options.publishNow): the wall clock plus an offset a test moves on.
type pubClock struct{ off atomic.Int64 }

func (c *pubClock) now() time.Time         { return time.Now().Add(time.Duration(c.off.Load())) }
func (c *pubClock) skip(d time.Duration)   { c.off.Add(int64(d)) }
func (c *pubClock) set(o *Options) *Reaper { return setReaper(o, c) }

// streamListDoc is GET /api/v1/streams's document.
type streamListDoc struct {
	Streams []json.RawMessage    `json:"streams"`
	Runtime []stream.RuntimeInfo `json:"runtime"`
}

// Reaper is the server's reaper pass that Options.ReapHook handed over.
type Reaper struct {
	mu   sync.Mutex
	reap func(time.Time)
	c    *pubClock
}

// setReaper gives o the clock c and the hook that keeps the reaper.
func setReaper(o *Options, c *pubClock) *Reaper {
	r := &Reaper{c: c}
	o.publishNow = c.now
	o.ReapHook = func(reap func(time.Time)) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.reap = reap
	}
	return r
}

// idle moves the clock past the idle timeout and reaps once.
func (r *Reaper) idle() {
	r.mu.Lock()
	reap := r.reap
	r.mu.Unlock()
	r.c.skip(31 * time.Second)
	reap(r.c.now())
}

// apServer starts a server from text with the real inputs (publish://
// needs them) and a reaper on a clock of the test's.
func apServer(t *testing.T, text string) (*testServer, *Reaper) {
	t.Helper()
	var r *Reaper
	s := testConfig(t, func(su *setup) {
		su.Text = text
		su.Opt.Open = nil
		r = (&pubClock{}).set(&su.Opt)
	})
	require.NotNil(t, r.reap, "New handed no reaper over")
	return s, r
}

// --- publishers ---

var flvFixture struct {
	once sync.Once
	tags []rtmp.FLVTag
	err  error
}

// flvTags are the tags of testdata/fixtures/h264_aac.flv.
func flvTags(t *testing.T) []rtmp.FLVTag {
	t.Helper()
	flvFixture.once.Do(func() {
		b, err := os.ReadFile("../../testdata/fixtures/h264_aac.flv")
		if err != nil {
			flvFixture.err = err
			return
		}
		flvFixture.tags, flvFixture.err = rtmp.ReadFLV(bytes.NewReader(b))
	})
	require.NoError(t, flvFixture.err)
	return flvFixture.tags
}

// isConfigTag reports whether tg is metadata or a sequence header.
func isConfigTag(tg rtmp.FLVTag) bool {
	switch tg.Type {
	case rtmp.MsgDataAMF0:
		return true
	case rtmp.MsgVideo, rtmp.MsgAudio:
		return len(tg.Data) > 1 && tg.Data[1] == 0
	}
	return false
}

// pusher is a publisher sending in a goroutine of its own until stop.
type pusher struct {
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
	close  func()
}

// stop ends the publish and waits for its goroutine.
func (p *pusher) stop() {
	p.once.Do(func() {
		p.cancel()
		p.close()
		<-p.done
	})
}

// pushRTMP publishes the FLV fixture in a loop to url, faster than real
// time; it fails the test when the server refuses the publish.
func pushRTMP(t *testing.T, url string, cfg rtmp.Config) (*pusher, *rtmp.PublishConn) {
	t.Helper()
	pc, err := tryRTMP(t, url, cfg)
	require.NoError(t, err)
	return loopRTMP(t, pc), pc
}

// tryRTMP opens an RTMP publish of url.
func tryRTMP(t *testing.T, url string, cfg rtmp.Config) (*rtmp.PublishConn, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cfg.WriteTimeout = 30 * time.Second
	return rtmp.Publish(ctx, url, cfg)
}

// loopRTMP sends the fixture through pc until stopped.
func loopRTMP(t *testing.T, pc *rtmp.PublishConn) *pusher {
	t.Helper()
	tags := flvTags(t)
	var span uint32
	for _, tg := range tags {
		span = max(span, tg.Timestamp)
	}
	span += 40
	ctx, cancel := context.WithCancel(context.Background())
	p := &pusher{cancel: cancel, done: make(chan struct{}), close: func() { _ = pc.Close() }}
	go func() {
		defer close(p.done)
		tk := time.NewTicker(5 * time.Millisecond)
		defer tk.Stop()
		for loop := uint32(0); ; loop++ {
			for _, tg := range tags {
				if loop > 0 && isConfigTag(tg) {
					continue
				}
				select {
				case <-ctx.Done():
					return
				case <-tk.C:
				}
				if pc.WriteMedia(rtmp.Media{Type: tg.Type, Timestamp: tg.Timestamp + loop*span, Payload: tg.Data}) != nil {
					return
				}
			}
		}
	}()
	t.Cleanup(p.stop)
	return p
}

// srtPublish dials the SRT listener as a publisher with the stream ID id.
func srtPublish(addr, id string) (srt.Conn, error) {
	cfg := srt.DefaultConfig()
	cfg.StreamId = id
	cfg.ConnectionTimeout = 3 * time.Second
	return srt.Dial("srt", addr, cfg)
}

// pushSRT sends the TS fixture over c in a loop, 7 packets per message.
func pushSRT(t *testing.T, c srt.Conn) *pusher {
	t.Helper()
	data, err := os.ReadFile("../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	p := &pusher{cancel: cancel, done: make(chan struct{}), close: func() { _ = c.Close() }}
	go func() {
		defer close(p.done)
		tk := time.NewTicker(5 * time.Millisecond)
		defer tk.Stop()
		for {
			for i := 0; i+1316 <= len(data); i += 1316 {
				select {
				case <-ctx.Done():
					return
				case <-tk.C:
				}
				if _, err := c.Write(data[i : i+1316]); err != nil {
					return
				}
			}
		}
	}()
	t.Cleanup(p.stop)
	return p
}

// recordRTSP is a raw RTSP client that announces the fixture's H.264 and
// AAC tracks and records them over TCP.
type recordRTSP struct {
	*rawRTSP
	mu   sync.Mutex // serialises the interleaved writes
	sess string
}

// fixtureTracks are the fixture's track descriptions, from the first
// frame of each kind.
func fixtureTracks(t *testing.T, sc *script) (video, audio *media.TrackConfig) {
	t.Helper()
	for _, f := range sc.frames {
		switch {
		case f.Kind() == media.KindVideo && video == nil:
			video = f.Config
		case f.Kind() == media.KindAudio && audio == nil:
			audio = f.Config
		}
	}
	require.NotNil(t, video)
	require.NotNil(t, audio)
	return video, audio
}

// announceRTSP sends ANNOUNCE of the fixture's SDP for u and returns the
// response status.
func announceRTSP(t *testing.T, addr, u string) (*recordRTSP, int) {
	t.Helper()
	sc := newScript(t)
	v, a := fixtureTracks(t, sc)
	sets := append(append([][]byte{}, v.SPS...), v.PPS...)
	body, err := rtsp.BuildSDP("127.0.0.1", []rtsp.TrackDesc{
		{Codec: rtsp.CodecH264, Payload: 96, ClockRate: 90000, ParamSets: sets},
		{Codec: rtsp.CodecAAC, Payload: 97, ClockRate: uint32(a.SampleRate), Channels: a.Channels, //nolint:gosec // a sample rate
			AAC: &rtsp.AACFormat{Config: a.ASC, SizeLength: 13, IndexLength: 3, IndexDeltaLength: 3}},
	})
	require.NoError(t, err)
	r := &recordRTSP{rawRTSP: dialRawRTSP(t, addr, nil)}
	r.cseq++
	req := &rtsp.Request{Method: "ANNOUNCE", URL: u, Header: rtsp.Header{}, Body: body}
	req.Header.Set("CSeq", "1")
	req.Header.Set("Content-Type", "application/sdp")
	_ = r.conn.SetDeadline(time.Now().Add(waitFor))
	require.NoError(t, req.Write(r.conn))
	resp, err := rtsp.ReadResponse(r.br, rtsp.Limits{})
	require.NoError(t, err)
	return r, resp.StatusCode
}

// record sets both tracks up for recording and sends RECORD.
func (r *recordRTSP) record(u string) {
	r.t.Helper()
	for i, ch := range []string{"0-1", "2-3"} {
		var resp *rtsp.Response
		var err error
		hdr := []string{"Transport", "RTP/AVP/TCP;unicast;interleaved=" + ch + ";mode=record"}
		if r.sess != "" {
			hdr = append(hdr, "Session", r.sess)
		}
		resp, err = r.do("SETUP", u+"/trackID="+string(rune('0'+i)), hdr...)
		require.NoError(r.t, err)
		require.Equal(r.t, http.StatusOK, resp.StatusCode)
		sess, err := rtsp.ParseSession(resp.Header.Get("Session"))
		require.NoError(r.t, err)
		r.sess = sess.ID
	}
	resp, err := r.do("RECORD", u, "Session", r.sess, "Range", "npt=0.000-")
	require.NoError(r.t, err)
	require.Equal(r.t, http.StatusOK, resp.StatusCode)
	_ = r.conn.SetDeadline(time.Time{})
}

// frame writes one interleaved frame on channel ch.
func (r *recordRTSP) frame(ch byte, b []byte) error {
	hdr := []byte{'$', ch, 0, 0}
	binary.BigEndian.PutUint16(hdr[2:], uint16(len(b))) //nolint:gosec // an RTP packet
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.conn.SetWriteDeadline(time.Now().Add(waitFor))
	_, err := r.conn.Write(append(hdr, b...))
	return err
}

// push sends the fixture's frames as RTP in a loop, about twice as fast as
// real time, with a sender report per track first.
func (r *recordRTSP) push(t *testing.T) *pusher {
	t.Helper()
	sc := newScript(t)
	_, a := fixtureTracks(t, sc)
	rate := int64(a.SampleRate)
	asc := rtsp.AACFormat{Config: a.ASC, SizeLength: 13, IndexLength: 3, IndexDeltaLength: 3}
	t0 := sc.frames[0].PTS
	for _, f := range sc.frames {
		t0 = min(t0, f.PTS)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &pusher{cancel: cancel, done: make(chan struct{}), close: func() { _ = r.conn.Close() }}
	go func() {
		defer close(p.done)
		const vssrc, assrc = 0x1111, 0x2222
		now := time.Now()
		if r.frame(1, rtsp.BuildSenderReport(vssrc, now, 0, 0, 0)) != nil ||
			r.frame(3, rtsp.BuildSenderReport(assrc, now, 0, 0, 0)) != nil {
			return
		}
		pk := rtsp.NewH264Packetizer(1200)
		var vseq, aseq uint16
		tk := time.NewTicker(10 * time.Millisecond)
		defer tk.Stop()
		for loop := int64(0); ; loop++ {
			for _, f := range sc.frames {
				ts := f.PTS - t0 + loop*sc.span
				var pkts []*rtp.Packet
				ch := byte(0)
				if f.Kind() == media.KindVideo {
					select {
					case <-ctx.Done():
						return
					case <-tk.C:
					}
					pls := pk.Packetize(f.Data)
					for j, pl := range pls {
						pkts = append(pkts, &rtp.Packet{Header: rtp.Header{
							Version: 2, PayloadType: 96, SequenceNumber: vseq, Timestamp: uint32(ts), //nolint:gosec // RTP time wraps
							SSRC: vssrc, Marker: j == len(pls)-1,
						}, Payload: pl})
						vseq++
					}
				} else {
					ch = 2
					for _, pkt := range rtsp.PacketizeAAC(f.Data, uint32(ts*rate/90000), 1024, 1200, asc) { //nolint:gosec // RTP time wraps
						pkt.SequenceNumber, pkt.SSRC, pkt.PayloadType = aseq, assrc, 97
						aseq++
						pkts = append(pkts, pkt)
					}
				}
				for _, pkt := range pkts {
					b, err := pkt.Marshal()
					if err != nil || r.frame(ch, b) != nil {
						return
					}
				}
			}
		}
	}()
	t.Cleanup(p.stop)
	return p
}

// --- what the API shows ---

// streamsDoc is GET /api/v1/streams as a viewer.
func (s *testServer) streamsDoc() streamListDoc {
	s.t.Helper()
	res := s.do(http.MethodGet, "/api/v1/streams", "eye", "")
	require.Equal(s.t, http.StatusOK, res.code, res.body)
	var out streamListDoc
	require.NoError(s.t, json.Unmarshal([]byte(res.body), &out), res.body)
	return out
}

// runtimeNames are the runtime streams GET /api/v1/streams lists.
func (s *testServer) runtimeNames() []string {
	s.t.Helper()
	rts := s.streamsDoc().Runtime
	out := make([]string, 0, len(rts))
	for _, ri := range rts {
		out = append(out, ri.Name+"<"+ri.Template)
	}
	return out
}

// playsHLS waits until the HLS playlist of name is served, within 10 s
// (R-TP1.3).
func (s *testServer) playsHLS(name string) {
	s.t.Helper()
	require.Eventually(s.t, func() bool {
		return s.mediaGet("/live/"+name+"/hls/index.m3u8") == http.StatusOK
	}, 10*time.Second, 50*time.Millisecond, "%s is not played over HLS", name)
}

// readsTS waits until HTTP-TS of name answers and sends media.
func (s *testServer) readsTS(name string) {
	s.t.Helper()
	p := s.playsTS("/live/" + name + "/stream.ts")
	require.Eventually(s.t, func() bool { return p.n.Load() > 10000 }, waitFor, 20*time.Millisecond, "%s sends nothing", name)
	p.close()
}

// endsRuntime waits until name is no runtime stream any more.
func (s *testServer) endsRuntime(name string) {
	s.t.Helper()
	require.Eventually(s.t, func() bool { return !s.Manager().IsRuntime(name) }, waitFor, 10*time.Millisecond,
		"%s is still a runtime stream", name)
}

// publishToken signs a publish token of stream under secretOne, valid for
// an hour.
func publishToken(t *testing.T, stream string) string {
	t.Helper()
	tok, err := token.Sign([]byte(secretOne), token.Claims{Action: token.Publish, Stream: stream, Expires: time.Now().Add(time.Hour)})
	require.NoError(t, err)
	return tok
}

// --- the tests ---

// An RTMP publisher of cams/cam1 makes the runtime stream cams-cam1 of
// the open template cams, which plays HLS within 10 s and is listed.
func TestServerRTMPAutopublish(t *testing.T) {
	s, _ := apServer(t, baseText()+templatesYAML(camsTemplate()))
	pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/cams/cam1", rtmp.Config{})
	s.playsHLS("cams-cam1")
	assert.Equal(t, []string{"cams-cam1<cams"}, s.runtimeNames())
	assert.Empty(t, s.streamsDoc().Streams)
	st := s.apiStatus("cams-cam1")
	assert.True(t, st.Runtime)
	assert.Equal(t, "cams", st.Template)
	recs := s.waitSessions("?direction=publish", 1)
	assert.Equal(t, "cams-cam1", recs[0].Stream)
	assert.Equal(t, "rtmp", string(recs[0].Output))
	assert.InDelta(t, 1, s.metric("openstreamer_runtime_streams_created_total", "template", "cams"), 0)
	assert.NotContains(t, s.fileText(), "cams-cam1", "a runtime stream is never written")
	// An unknown path is refused and makes nothing.
	_, err := tryRTMP(t, "rtmp://"+s.Addrs().RTMP+"/nope/cam1", rtmp.Config{})
	require.Error(t, err)
	assert.Len(t, s.Manager().Runtime(), 1)
}

// The same over RTMPS, on a publish_auth template: refused without a
// token, played with one.
func TestServerRTMPSAutopublish(t *testing.T) {
	ca, cert, key := tlsPair(t)
	text := tlsText(tlsServerYAML(cert, key)) + sessionsYAML(secretOne) +
		templatesYAML("  - name: cams\n    prefixes: [cams]\n    publish_auth: true\n"+
			"    inputs:\n      - url: \"publish://\"\n    outputs: {hls: true}\n")
	path := writeConfig(t, text)
	var r *Reaper
	s := tlsStartPath(t, path, ca, func(o *Options) {
		o.Open = nil
		r = (&pubClock{}).set(o)
	})
	require.NotNil(t, r)
	base := "rtmps://" + s.Addrs().RTMPS + "/cams/cam1"
	_, err := tryRTMP(t, base, rtmp.Config{TLS: ca.Client()})
	require.Error(t, err, "a publish_auth template takes no publisher without a token")
	assert.Empty(t, s.Manager().Runtime())
	_, err = tryRTMP(t, base+"?token="+publishToken(t, "cams-cam2"), rtmp.Config{TLS: ca.Client()})
	require.Error(t, err, "a token of another stream")
	_, err = tryRTMP(t, base+"?token="+playToken(t, secretOne, "cams-cam1"), rtmp.Config{TLS: ca.Client()})
	require.Error(t, err, "a play token")
	assert.Empty(t, s.Manager().Runtime())

	pushRTMP(t, base+"?token="+publishToken(t, "cams-cam1"), rtmp.Config{TLS: ca.Client()})
	s.playsHLS("cams-cam1")
	recs := s.waitSessions("?direction=publish", 1)
	assert.True(t, recs[0].Secure)
	assert.True(t, recs[0].Authorized)
	assert.NotContains(t, s.logs.String(), "cam1?token")
}

// An SRT publisher with m=publish makes cams-cam2, played over HTTP-TS.
func TestServerSRTAutopublish(t *testing.T) {
	s, _ := apServer(t, baseText()+templatesYAML(camsTemplate()))
	c, err := srtPublish(s.Addrs().SRT, "#!::r=cams/cam2,m=publish")
	require.NoError(t, err)
	pushSRT(t, c)
	s.readsTS("cams-cam2")
	assert.Equal(t, []string{"cams-cam2<cams"}, s.runtimeNames())
	// An unknown path is refused.
	_, err = srtPublish(s.Addrs().SRT, "publish:nope/cam2")
	require.Error(t, err)
	assert.Len(t, s.Manager().Runtime(), 1)
}

// An RTSP publisher (ANNOUNCE, RECORD over TCP) makes cams-cam3.
func TestServerRTSPAutopublish(t *testing.T) {
	s, _ := apServer(t, baseText()+templatesYAML(camsTemplate()))
	u := "rtsp://" + s.Addrs().RTSP + "/cams/cam3"
	_, code := announceRTSP(t, s.Addrs().RTSP, "rtsp://"+s.Addrs().RTSP+"/nope/cam3")
	assert.Equal(t, http.StatusNotFound, code, "an unknown path")
	r, code := announceRTSP(t, s.Addrs().RTSP, u)
	require.Equal(t, http.StatusOK, code)
	r.record(u)
	r.push(t)
	s.playsHLS("cams-cam3")
	s.readsTS("cams-cam3")
	assert.Equal(t, []string{"cams-cam3<cams"}, s.runtimeNames())
}

// PUT of a runtime stream's name creates the configured stream, which
// replaces it; with If-Match: * it is 412.
func TestServerPutOverRuntime(t *testing.T) {
	s, _ := apServer(t, withFixtures(t, baseText()+templatesYAML(camsTemplate())))
	pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/cams/cam1", rtmp.Config{})
	s.playsHLS("cams-cam1")
	doc := streamJSON("cams-cam1", loopURL(t), `{"hls":true}`)
	res := s.do(http.MethodPut, "/api/v1/streams/cams-cam1", "ops", doc)
	require.Equal(t, http.StatusCreated, res.code, res.body)
	assert.Empty(t, s.Manager().Runtime())
	assert.InDelta(t, 1, s.metric("openstreamer_runtime_streams_ended_total", "template", "cams", "reason", "replaced"), 0)
	_, ok := s.Manager().Get("cams-cam1")
	assert.True(t, ok)
	assert.Contains(t, s.fileText(), "cams-cam1")
}

func TestServerPutOverRuntimeIfMatch(t *testing.T) {
	s, _ := apServer(t, withFixtures(t, baseText()+templatesYAML(camsTemplate())))
	pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/cams/cam1", rtmp.Config{})
	s.playsHLS("cams-cam1")
	doc := streamJSON("cams-cam1", loopURL(t), `{"hls":true}`)
	res := s.do(http.MethodPut, "/api/v1/streams/cams-cam1", "ops", doc, "If-Match", "*")
	require.Equal(t, http.StatusPreconditionFailed, res.code, res.body)
	assert.True(t, s.Manager().IsRuntime("cams-cam1"))
	res = s.do(http.MethodPut, "/api/v1/streams/cams-cam1", "ops", doc)
	require.Equal(t, http.StatusCreated, res.code, res.body)
	assert.False(t, s.Manager().IsRuntime("cams-cam1"))
}

// DELETE of a runtime stream's name is 409 runtime_stream, and the file
// stays as it was.
func TestServerDeleteRuntime(t *testing.T) {
	s, _ := apServer(t, baseText()+templatesYAML(camsTemplate()))
	pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/cams/cam1", rtmp.Config{})
	s.playsHLS("cams-cam1")
	before := s.fileText()
	for _, hdr := range [][]string{nil, {"If-Match", "*"}} {
		res := s.do(http.MethodDelete, "/api/v1/streams/cams-cam1", "ops", "", hdr...)
		require.Equal(t, http.StatusConflict, res.code, res.body)
		assert.Contains(t, res.body, "runtime_stream")
	}
	assert.Equal(t, before, s.fileText())
	assert.True(t, s.Manager().IsRuntime("cams-cam1"))
}

// openstreamer_stream_sessions has the runtime stream's series while it
// lives and none once the reaper ended it; the end is counted idle.
func TestServerSessionsMetricRuntime(t *testing.T) {
	s, r := apServer(t, baseText()+templatesYAML(camsTemplate()))
	p, _ := pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/cams/cam1", rtmp.Config{})
	s.playsHLS("cams-cam1")
	// The series is there (the playlist fetches made an HLS session).
	assert.Positive(t, s.metric("openstreamer_stream_sessions", "stream", "cams-cam1", "output", "hls"))
	assert.Zero(t, s.metric("openstreamer_stream_sessions", "stream", "cams-cam1", "output", "httpts"))
	assert.InDelta(t, 1, s.metric("openstreamer_runtime_streams", "template", "cams"), 0)
	p.stop()
	s.waitSessions("?direction=publish", 0)
	r.idle()
	s.endsRuntime("cams-cam1")
	assert.Zero(t, s.metricOr("openstreamer_stream_sessions", "stream", "cams-cam1", "output", "hls"))
	samples := s.scrape()
	for _, sm := range samples {
		if sm.Name == "openstreamer_stream_sessions" {
			assert.NotEqual(t, "cams-cam1", sm.Labels["stream"])
		}
	}
	assert.InDelta(t, 1, s.metric("openstreamer_runtime_streams_ended_total", "template", "cams", "reason", "idle"), 0)
	assert.Zero(t, s.metric("openstreamer_runtime_streams", "template", "cams"))
	assert.Equal(t, http.StatusNotFound, s.do(http.MethodGet, "/api/v1/streams/cams-cam1/status", "eye", "").code)
}

// A configured stream that reads publish:// always takes a publish token,
// on its app route: the supervisors hand the reader the stream's name,
// that it needs a token and the server's slots (R-TP9, stream.Env).
func TestServerConfiguredPublish(t *testing.T) {
	s, _ := apServer(t, baseText("  - name: studio\n    inputs:\n      - url: \"publish://\"\n    outputs: {hls: true}\n")+
		sessionsYAML(secretOne))
	base := "rtmp://" + s.Addrs().RTMP + "/live/studio"
	_, err := tryRTMP(t, base, rtmp.Config{})
	require.Error(t, err, "no token")
	assert.Positive(t, s.metric("openstreamer_publish_refused_total", "protocol", "rtmp", "reason", "missing"))
	pushRTMP(t, base+"?token="+publishToken(t, "studio"), rtmp.Config{})
	s.playsHLS("studio")
	assert.Empty(t, s.Manager().Runtime())
}

// The mint route's names (R-TP16): an editor mints a publish token for a
// configured stream with publish:// and for a name a publish_auth prefix
// route makes; a play token for any configured, runtime or prefix name;
// viewers and token users never mint a publish token, and a name that
// matches nothing is 404 without being echoed.
func TestServerMintNames(t *testing.T) {
	const tokPW = "token-password-1"
	text := baseText(
		"  - name: studio\n    inputs:\n      - url: \"publish://\"\n    outputs: {hls: true}\n",
		streamYAML("plain", "{hls: true}"),
	) + sessionsYAML(secretOne) + templatesYAML(
		camsTemplate(),
		"  - name: priv\n    prefixes: [priv/hd]\n    publish_auth: true\n    inputs:\n      - url: \"publish://\"\n    outputs: {hls: true}\n",
	)
	text = strings.Replace(text, "users:\n", "users:\n  - name: tok\n    role: token\n    password: \""+hashOf(tokPW)+"\"\n", 1)
	s, _ := apServer(t, text)
	pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/cams/cam1", rtmp.Config{})
	s.playsHLS("cams-cam1")

	mint := func(user, name, action string) response {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
			"http://"+s.Addrs().API+"/api/v1/streams/"+name+"/token", strings.NewReader(`{"action":"`+action+`"}`))
		require.NoError(t, err)
		switch user {
		case "ops":
			req.SetBasicAuth("ops", editorPW)
		case "eye":
			req.SetBasicAuth("eye", viewerPW)
		case "tok":
			req.SetBasicAuth("tok", tokPW)
		}
		req.Header.Set("X-Requested-By", "test")
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		var b bytes.Buffer
		_, _ = b.ReadFrom(res.Body)
		return response{code: res.StatusCode, body: b.String()}
	}
	rows := []struct {
		user, name, action string
		want               int
	}{
		{"ops", "studio", "publish", 200},       // configured, publish://
		{"ops", "plain", "publish", 404},        // configured, no publish://
		{"ops", "priv-hd-cam9", "publish", 200}, // a publish_auth prefix route makes it
		{"ops", "cams-cam9", "publish", 404},    // an open template's route
		{"ops", "cams-cam1", "publish", 404},    // a runtime stream of the open template
		{"ops", "nothing-here", "publish", 404}, // matches nothing
		{"ops", "priv-hd-", "publish", 404},     // no segment
		{"ops", "priv-cam9", "publish", 404},    // half a prefix
		{"ops", "plain", "play", 200},           // configured
		{"ops", "cams-cam1", "play", 200},       // runtime
		{"ops", "cams-cam9", "play", 200},       // a prefix route makes it
		{"ops", "priv-hd-x", "play", 200},       // a prefix route makes it
		{"ops", "nothing-here", "play", 404},    // matches nothing
		{"tok", "studio", "publish", 403},       // the token role mints play tokens only
		{"tok", "priv-hd-cam9", "publish", 403}, //
		{"tok", "studio", "play", 200},          //
		{"eye", "studio", "publish", 403},       // a viewer mints nothing
		{"eye", "studio", "play", 403},          //
		{"ops", "Bad_Name", "publish", 404},     // not a stream name
		{"ops", "studio", "kick", 400},          // no such action
		{"ops", "nothing-here-at-all", "play", 404},
	}
	for _, row := range rows {
		res := mint(row.user, row.name, row.action)
		assert.Equal(t, row.want, res.code, "%s %s %s: %s", row.user, row.action, row.name, res.body)
		if res.code != http.StatusOK && row.name != "studio" {
			assert.NotContains(t, res.body, row.name, "the refusal echoes the name")
		}
	}
	// Directly: an invalid name never matches.
	assert.False(t, s.MayMintName(token.Publish, "Priv-hd-x"))
	assert.False(t, s.MayMintName(token.Action("kick"), "studio"))
}

// The stop ends the auto-publish service and closes the slots before the
// manager stops: the publishers are disconnected, a later offer is
// refused, both RTMP resolvers are gone from the process-wide registry,
// and no goroutine is left.
func TestServerAutopublishStops(t *testing.T) {
	client.CloseIdleConnections()
	before := runtime.NumGoroutine()
	ca, cert, key := tlsPair(t)
	text := tlsText(tlsServerYAML(cert, key)) + templatesYAML(camsTemplate())
	path := writeConfig(t, text)
	s := tlsStartPath(t, path, ca, func(o *Options) { o.Open = nil })
	a := s.Addrs()
	p1, pc1 := pushRTMP(t, "rtmp://"+a.RTMP+"/cams/cam1", rtmp.Config{})
	p2, pc2 := pushRTMP(t, "rtmps://"+a.RTMPS+"/cams/cam2", rtmp.Config{TLS: ca.Client()})
	c, err := srtPublish(a.SRT, "publish:cams/cam3")
	require.NoError(t, err)
	p3 := pushSRT(t, c)
	s.playsHLS("cams-cam1")
	s.playsHLS("cams-cam2")
	s.playsHLS("cams-cam3")

	s.stop()
	for _, pc := range []*rtmp.PublishConn{pc1, pc2} {
		select {
		case <-pc.Done():
		case <-time.After(waitFor):
			require.Fail(t, "a publisher is still connected")
		}
	}
	p1.stop()
	p2.stop()
	p3.stop()
	assert.ErrorIs(t, s.pubs.Offer("cams-cam1", nil, publish.OfferInfo{}), publish.ErrClosed)
	for _, addr := range []string{a.RTMP, a.RTMPS} {
		unreg, err := rtmpsrv.Default.RegisterResolver(addr, s.auto.RTMP())
		if err == nil {
			unreg()
		}
		assert.ErrorIs(t, err, rtmpsrv.ErrNoListener, "a resolver keeps %s open", addr)
		require.NoError(t, listenTCP(t, addr).Close())
	}
	client.CloseIdleConnections()
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	assert.LessOrEqual(t, runtime.NumGoroutine(), before)
}

// An end of a runtime stream that arrives once a newer stream of its name
// runs (a stale seq) leaves that stream's sessions and recording alone.
func TestServerStaleRuntimeEnd(t *testing.T) {
	dir := t.TempDir()
	s := testConfig(t, func(su *setup) {
		su.Text = dvrText(dir, dvrEntry("cams-cam1", "{hls: true, httpts: true}", 24))
	})
	s.generation("cams-cam1")
	s.recorded("cams-cam1", 1)
	pl := s.playsTS("/live/cams-cam1/stream.ts")
	require.Eventually(t, func() bool { return s.sessions.Counts("cams-cam1")["httpts"] == 1 }, waitFor, 10*time.Millisecond)
	// A runtime stream of this name ended long ago; its end comes now.
	s.runtimeEnded("cams-cam1", "cams", stream.EndReplaced, 7)
	assert.Equal(t, 1, s.sessions.Counts("cams-cam1")["httpts"])
	in := s.dvrDoc("cams-cam1", "")
	assert.Equal(t, 24, in.RetentionHours)
	assert.True(t, in.Recording)
	pl.close()
	require.Eventually(t, func() bool { return s.sessions.Counts("cams-cam1")["httpts"] == 0 }, waitFor, 10*time.Millisecond)
	// The name was not forgotten: a new session counts as before.
	p2 := s.playsTS("/live/cams-cam1/stream.ts")
	require.Eventually(t, func() bool { return s.sessions.Counts("cams-cam1")["httpts"] == 1 }, waitFor, 10*time.Millisecond)
	p2.close()
}

// The template's assets are in use: DELETE /api/v1/assets refuses an
// asset a template names, and names the template.
func TestServerAssetInUseByTemplate(t *testing.T) {
	adir := t.TempDir()
	require.NoError(t, os.WriteFile(adir+"/logo.png", pngOf(t, 8), 0o600))
	s := testConfig(t, func(su *setup) {
		su.Text = strings.Replace(baseText(), "server:\n", "server:\n  assets_dir: \""+adir+"\"\n", 1) + templatesYAML(
			"  - name: wm\n    transcode:\n      renditions: [{label: \"240\", height: 240, bitrate_kbps: 300}]\n"+
				"      watermark: {image: logo.png}\n")
	})
	res := s.do(http.MethodDelete, "/api/v1/assets/logo.png", "ops", "")
	require.Equal(t, http.StatusConflict, res.code, res.body)
	assert.Contains(t, res.body, "template wm")
	assert.Contains(t, res.body, "0 streams and 1 template;")
}

// Before New stores the manager, the auto-publish service sees no stream
// and starts none; each protocol's app is its section's.
func TestManagerStreamsWithoutManager(t *testing.T) {
	a := managerStreams{&Server{}}
	_, ok := a.Resolved("x")
	assert.False(t, ok)
	_, ok = a.Get("x")
	assert.False(t, ok)
	assert.False(t, a.IsRuntime("x"))
	assert.Empty(t, a.Runtime())
	assert.Empty(t, a.Templates())
	assert.ErrorIs(t, a.StartRuntime("x", "t"), stream.ErrClosed)
	assert.False(t, a.StopRuntime("x", stream.EndIdle))

	var sec config.Server
	sec.RTMP.App, sec.SRT.App, sec.RTSP.App = "r", "s", "t"
	srv := &Server{}
	srv.live.Store(&listeners{sec: sec})
	assert.Equal(t, []string{"r", "s", "t", ""},
		[]string{srv.apps(sessions.RTMP), srv.apps(sessions.SRT), srv.apps(sessions.RTSP), srv.apps(sessions.HLS)})
}

// A stream whose RTMP listen input's app overlaps a template prefix is
// refused, its error naming the input and the template, never the key: the
// server checks the config with ingest.ListenApp (final wave I1).
func TestServerListenUnderPrefix(t *testing.T) {
	s, _ := apServer(t, baseText()+templatesYAML(camsTemplate()))
	doc := streamJSON("cam", "rtmp://"+s.Addrs().RTMP+"/cams/k3yS3cr3t?mode=listen", `{"hls":true}`)
	res := s.do(http.MethodPut, "/api/v1/streams/cam", "ops", doc)
	require.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
	assert.Contains(t, res.body, "inputs[0].url: the listen input's app overlaps templates[0] (cams).prefixes[0]")
	assert.NotContains(t, res.body, "k3yS3cr3t")
	assert.NotContains(t, s.logs.String(), "k3yS3cr3t")
	_, ok := s.Manager().Get("cam")
	assert.False(t, ok)
}

// A publish session counts what its publisher sends: its bytes grow in
// GET /api/v1/sessions while it publishes, and its session.ended carries
// them (R-TP15, final wave I2).
func TestServerPublishSessionBytes(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "sess.jsonl")
	target := "    - name: sess\n      file: \"" + file + "\"\n      events: [\"session.*\"]\n"
	s, _ := apServer(t, baseText()+templatesYAML(camsTemplate())+hooksYAML(root, target))
	p, _ := pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/cams/cam1", rtmp.Config{})
	var rec sessions.Record
	require.Eventually(t, func() bool {
		recs := s.sessionList("?direction=publish")
		if len(recs) != 1 {
			return false
		}
		rec = recs[0]
		return rec.Bytes > 10000
	}, waitFor, 10*time.Millisecond, "the publish session counts no bytes")
	p.stop()
	s.waitSessions("?direction=publish", 0)
	var ended uint64
	require.Eventually(t, func() bool {
		for _, ev := range fileEvents(t, file) {
			if ev.Type == "session.ended" && ev.Data.ID == rec.ID {
				ended = ev.Data.Bytes
				return true
			}
		}
		return false
	}, waitFor, 10*time.Millisecond, "no session.ended of the publisher")
	assert.GreaterOrEqual(t, ended, rec.Bytes)
}

// Once the stop begins no runtime stream is made: a publish that comes
// after server.stopping is refused, counted failed, and makes nothing
// (final wave M5).
func TestServerNoRuntimeAfterStopping(t *testing.T) {
	s, _ := apServer(t, baseText()+templatesYAML(camsTemplate()))
	pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/cams/cam1", rtmp.Config{})
	s.waitSessions("?direction=publish", 1)
	s.announceStop() // what Run does first at the stop
	_, err := tryRTMP(t, "rtmp://"+s.Addrs().RTMP+"/cams/cam2", rtmp.Config{})
	require.Error(t, err, "a runtime stream was made after server.stopping")
	assert.Equal(t, []string{"cams-cam1"}, runtimeNamesOf(s))
	assert.InDelta(t, 1, s.metric("openstreamer_runtime_streams_created_total", "template", "cams"), 0)
	assert.Positive(t, s.metric("openstreamer_publish_refused_total", "protocol", "rtmp", "reason", "failed"))
}

// runtimeNamesOf is the names of the manager's runtime streams.
func runtimeNamesOf(s *testServer) []string {
	rts := s.Manager().Runtime()
	out := make([]string, 0, len(rts))
	for _, ri := range rts {
		out = append(out, ri.Name)
	}
	return out
}

// Per-name state does not outlive its name: after a churn of runtime
// streams the reaper ended, and after an apply deleted a configured
// stream, the sessions service tracks no name and the reaper no stream
// (R-TP15). It pins both Forget call sites, apply's and runtimeEnded's,
// and that runtimeEnded hands the reaper the ended stream's seq (final
// wave T1, T2).
func TestServerForgetsChurn(t *testing.T) {
	s, r := apServer(t, baseText("  - name: studio\n    inputs:\n      - url: \"publish://\"\n    outputs: {hls: true}\n")+
		sessionsYAML(secretOne)+templatesYAML(camsTemplate()))
	require.Zero(t, s.sessions.TrackedNames())
	cams := []string{"cam1", "cam2", "cam3"}
	for _, cam := range cams {
		p, _ := pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/cams/"+cam, rtmp.Config{})
		s.waitSessions("?direction=publish", 1)
		p.stop()
		s.waitSessions("?direction=publish", 0)
	}
	assert.Positive(t, s.sessions.TrackedNames(), "the publish sessions made state")
	assert.Equal(t, len(cams), s.auto.TrackedRuntime())
	r.idle()
	for _, cam := range cams {
		s.endsRuntime("cams-" + cam)
	}
	require.Eventually(t, func() bool { return s.sessions.TrackedNames() == 0 }, waitFor, 10*time.Millisecond,
		"the ended runtime streams' names are tracked: %d", s.sessions.TrackedNames())
	assert.Zero(t, s.auto.TrackedRuntime(), "the reaper keeps the ended streams' state")

	// A configured stream's publisher, then an apply that deletes it.
	p, _ := pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/live/studio?token="+publishToken(t, "studio"), rtmp.Config{})
	s.waitSessions("?direction=publish", 1)
	p.stop()
	s.waitSessions("?direction=publish", 0)
	require.Positive(t, s.sessions.TrackedNames())
	res := s.do(http.MethodDelete, "/api/v1/streams/studio", "ops", "")
	require.Equal(t, http.StatusNoContent, res.code, res.body)
	require.Eventually(t, func() bool { return s.sessions.TrackedNames() == 0 }, waitFor, 10*time.Millisecond,
		"the deleted name is tracked: %d", s.sessions.TrackedNames())
}

// A server started from a file whose inputs are network URLs without "//",
// with an empty authority, a query alone, white space before them, or
// nested in another URL's value, shows none of their credentials: not in
// a viewer's stream document or status (its inputs and last_error), nor in
// /config/status, /config, a PUT's 422 or the log (residual round, N1 and
// N2).
func TestServerHidesBareURLs(t *testing.T) {
	const pw = "PWZ9q7"
	inputs := []string{
		"rtsp:/user:" + pw + "@h/x?y=://",
		"rtsp:///user:" + pw + "@h/x",
		"rtsp://@/u:" + pw + "@h/x",
		"srt:?mode=caller&passphrase=" + pw + "0123456789",
		" rtsp:/user:" + pw + "@h/x",
		"http://127.0.0.1:1/x.m3u8?u=rtsp:/user:" + pw + "@h/x",
		"http://127.0.0.1:1/x.m3u8?u=rtsp%3A%2Fuser%3A" + pw + "%40h",
		"rtsp://127.0.0.1:1/b rtsp:/u:" + pw + "@h",
	}
	entries := make([]string, 0, len(inputs))
	for i, u := range inputs {
		entries = append(entries, fmt.Sprintf("  - name: p%d\n    inputs:\n      - url: %q\n    outputs: {hls: true}\n", i, u))
	}
	s, _ := apServer(t, baseText(entries...))
	for i := range inputs {
		name := fmt.Sprintf("p%d", i)
		require.Eventually(t, func() bool { return s.apiStatus(name).LastError != "" || s.apiStatus(name).State == "stopped" },
			waitFor, 20*time.Millisecond, "%s neither failed nor stopped", name)
		res := s.do(http.MethodGet, "/api/v1/streams/"+name, "eye", "")
		require.Equal(t, http.StatusOK, res.code, res.body)
		assert.NotContains(t, res.body, pw, "%s's document", name)
		res = s.do(http.MethodGet, "/api/v1/streams/"+name+"/status", "eye", "")
		require.Equal(t, http.StatusOK, res.code, res.body)
		assert.NotContains(t, res.body, pw, "%s's status", name)
	}
	for _, path := range []string{"/api/v1/config/status", "/api/v1/config"} {
		res := s.do(http.MethodGet, path, "ops", "")
		require.Equal(t, http.StatusOK, res.code, res.body)
		assert.NotContains(t, res.body, pw, path)
	}
	for i, u := range inputs[:5] {
		res := s.do(http.MethodPut, "/api/v1/streams/q"+strconv.Itoa(i), "ops", streamJSON("q"+strconv.Itoa(i), u, `{"hls":true}`))
		assert.NotContains(t, res.body, pw, "the PUT of %q", u)
	}
	assert.NotContains(t, s.logs.String(), pw)
}
