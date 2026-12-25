package srtout

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/datarhei/gosrt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

// publishCall is one request handed to a publishSpy.
type publishCall struct{ id, resource, query string }

// publishSpy is a PublishHandler that records each request and answers it
// from a goroutine of its own, as Options.Publish must: with answer, or a
// REJ_RESOURCE when answer is nil. Its goroutines end before the test's
// server closes.
type publishSpy struct {
	answer func(req srt.ConnRequest, resource string)
	wg     sync.WaitGroup

	mu    sync.Mutex
	calls []publishCall
}

// newPublishSpy returns a spy whose goroutines the test waits for.
func newPublishSpy(t *testing.T, answer func(req srt.ConnRequest, resource string)) *publishSpy {
	t.Helper()
	p := &publishSpy{answer: answer}
	t.Cleanup(p.wg.Wait)
	return p
}

func (p *publishSpy) AnswerPublish(req srt.ConnRequest, resource, query string) {
	p.mu.Lock()
	p.calls = append(p.calls, publishCall{req.StreamId(), resource, query})
	p.mu.Unlock()
	p.wg.Go(func() {
		if p.answer == nil {
			req.Reject(srt.REJ_RESOURCE)
			return
		}
		p.answer(req, resource)
	})
}

// of returns the calls for stream ID id.
func (p *publishSpy) of(id string) []publishCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []publishCall
	for _, c := range p.calls {
		if c.id == id {
			out = append(out, c)
		}
	}
	return out
}

// count returns the number of calls.
func (p *publishSpy) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func TestParseStreamMode(t *testing.T) {
	for id, want := range map[string]struct {
		res, query string
		mode       streamMode
		ok         bool
	}{
		"#!::r=cams/cam1?token=T,m=publish":   {"cams/cam1", "token=T", modePublish, true},
		"publish:cams/cam1?token=T":           {"cams/cam1", "token=T", modePublish, true},
		"publish:":                            {"", "", modePublish, true},
		"#!::m=publish":                       {"", "", modePublish, true},
		"#!::m=publish,t=stream,r=a/b":        {"a/b", "", modePublish, true},
		"#!::r=a/b,m=request,m=publish":       {"a/b", "", modePublish, true},
		"#!::r=a/b,m=publish,m=request":       {"a/b", "", modePublish, true},
		"#!::r=live/cam1,m=request":           {"live/cam1", "", modeRequest, true},
		"live/cam1":                           {"live/cam1", "", modeRequest, true},
		"cams/cam1?token=T":                   {"cams/cam1", "token=T", modeRequest, true},
		"Publish:cams/cam1":                   {"Publish:cams/cam1", "", modeRequest, true},
		"read:cams/cam1":                      {"read:cams/cam1", "", modeRequest, true},
		"#!::r=a/b,M=publish":                 {"a/b", "", modeRequest, true},
		"%23!::r=cams/cam1,m=publish":         {"%23!::r=cams/cam1,m=publish", "", modeRequest, true},
		"#!::r=cams/cam1,m=publish,t=file":    {"", "", modeRequest, false},
		"#!::r=cams/cam1,m=publish,m=bidir":   {"", "", modeRequest, false},
		"#!::r=cams/cam1,m=bidirectional":     {"", "", modeRequest, false},
		"":                                    {"", "", modeRequest, false},
		"#!::r=cams/cam1?a=1?b=2,m=publish,x": {"cams/cam1", "a=1?b=2", modePublish, true},
	} {
		res, query, mode, ok := parseStreamMode(id)
		assert.Equal(t, want.ok, ok, "%q", id)
		assert.Equal(t, want.res, res, "%q", id)
		assert.Equal(t, want.query, query, "%q", id)
		assert.Equal(t, want.mode, mode, "%q", id)
	}
	// parseStreamID, the parser of a listener without Options.Publish, is
	// HEAD's: m=publish is refused, publish:<path> is a resource.
	_, _, ok := parseStreamID("#!::r=cams/cam1,m=publish")
	assert.False(t, ok)
	res, query, ok := parseStreamID("publish:cams/cam1?token=T")
	assert.True(t, ok)
	assert.Equal(t, "publish:cams/cam1", res)
	assert.Equal(t, "token=T", query)
}

// Both publish forms reach AnswerPublish with the resource and the query;
// every other form stays a play request.
func TestPublishStreamIDForms(t *testing.T) {
	spy := newPublishSpy(t, nil)
	e := start(t, Options{Publish: spy})
	for id, want := range map[string]publishCall{
		"#!::r=cams/cam1?token=T,m=publish": {resource: "cams/cam1", query: "token=T"},
		"publish:cams/cam1?token=T":         {resource: "cams/cam1", query: "token=T"},
		"#!::m=publish":                     {},
	} {
		_, err := dial(e.addr, id, nil)
		require.Error(t, err, id)
		calls := spy.of(id)
		require.NotEmpty(t, calls, id)
		for _, c := range calls {
			assert.Equal(t, want.resource, c.resource, id)
			assert.Equal(t, want.query, c.query, id)
		}
	}
	n := spy.count()
	for _, id := range []string{"#!::r=live/cam1,m=request", "live/cam1", "cams/cam1"} {
		before := e.srv.Stats().RejectedUnknown
		_, err := dial(e.addr, id, nil)
		require.Error(t, err, id)
		assert.Greater(t, e.srv.Stats().RejectedUnknown, before, id)
	}
	// A type other than stream is refused, as for a play request.
	_, err := dial(e.addr, "#!::r=cams/cam1,m=publish,t=file", nil)
	require.Error(t, err)
	assert.Equal(t, n, spy.count(), "no play request reaches the handler")
	st := e.srv.Stats()
	assert.GreaterOrEqual(t, st.RejectedMode, uint64(1))
	assert.Equal(t, st.Rejected, rejectedSum(st))

	// A live stream plays beside the handler.
	frames := looped(t, "h264_aac.ts", 8)
	gop, rest := splitAtKey(frames, 2)
	for _, f := range gop {
		e.h.Write(f)
	}
	feeding(t, e.h, rest)
	readSome(t, e.addr, "#!::r=live/s,m=request", nil)
	readSome(t, e.addr, "live/s", nil)
	assert.Equal(t, n, spy.count())
}

// Without Options.Publish, m=publish is refused as at HEAD: REJ_RESOURCE,
// counted in RejectedMode; publish:<path> is a resource like any other,
// unknown here.
func TestPublishWithoutHandler(t *testing.T) {
	rec := newRejections()
	e := startWith(t, Options{}, func(s *Server) { s.request = rec.wrap })
	id := "#!::r=cams/cam1?token=T,m=publish"
	_, err := dial(e.addr, id, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "connection rejected")
	reasons := rec.of(id)
	require.NotEmpty(t, reasons)
	for _, r := range reasons {
		assert.Equal(t, srt.REJ_RESOURCE, r)
	}
	st := e.srv.Stats()
	assert.Equal(t, uint64(len(reasons)), st.RejectedMode)
	assert.Zero(t, st.RejectedUnknown)
	assert.Equal(t, st.Rejected, rejectedSum(st))

	plain := "publish:cams/cam1?token=T"
	_, err = dial(e.addr, plain, nil)
	require.Error(t, err)
	reasons = rec.of(plain)
	require.NotEmpty(t, reasons)
	for _, r := range reasons {
		assert.Equal(t, srt.REJ_RESOURCE, r)
	}
	after := e.srv.Stats()
	assert.Equal(t, st.RejectedMode, after.RejectedMode)
	assert.Equal(t, uint64(len(reasons)), after.RejectedUnknown)
	assert.Equal(t, after.Rejected, rejectedSum(after))
}

// With a handler, no field of Stats moves for an accepted or a refused
// publish, no player cap is taken, the play gate is not asked and no
// session is opened.
func TestPublishNotCounted(t *testing.T) {
	svc, _ := newSessions(t, "s")
	got := make(chan []byte, 1)
	spy := newPublishSpy(t, func(req srt.ConnRequest, resource string) {
		if resource != "cams/acc" {
			req.Reject(srt.REJ_RESOURCE)
			return
		}
		conn, err := req.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var data []byte
		buf := make([]byte, 2048)
		for len(data) < 3*1316 {
			n, err := conn.Read(buf)
			if err != nil {
				break
			}
			data = append(data, buf[:n]...)
		}
		select {
		case got <- data:
		default: // a retransmitted request accepted twice reports once
		}
	})
	e := start(t, Options{Publish: spy, Sessions: svc, MaxPerListener: 1, MaxPerIP: 1, MaxPerStream: 1})
	gop, rest := splitAtKey(looped(t, "h264_aac.ts", 8), 2)
	for _, f := range gop {
		e.h.Write(f)
	}

	pub, err := dial(e.addr, "publish:cams/acc?token=T", nil)
	require.NoError(t, err)
	defer pub.Close()
	chunk := bytes.Repeat([]byte{0x47}, 1316)
	for range 3 {
		_, err := pub.Write(chunk)
		require.NoError(t, err)
	}
	select {
	case data := <-got:
		assert.Len(t, data, 3*1316, "the handler owns the accepted connection")
	case <-time.After(waitFor):
		t.Fatal("the handler read nothing")
	}
	_, err = dial(e.addr, "#!::r=cams/rej?token=T,m=publish", nil)
	require.Error(t, err)
	assert.Equal(t, Stats{}, e.srv.Stats())
	for _, reason := range []string{"missing", "invalid", "expired", "held"} {
		assert.Zero(t, refusedOf(t, svc, reason), reason)
	}
	assert.Empty(t, records(svc))

	// The publish took none of the caps of 1: a player is admitted.
	feeding(t, e.h, rest)
	readSome(t, e.addr, "live/s?token="+mint(t, svc, "s"), nil)
	assert.Zero(t, e.srv.Stats().Rejected)
}

// A handler that holds a request in its own goroutine does not hold the
// accept loop: a play request on the same listener is admitted meanwhile.
func TestPublishDoesNotBlockPlayers(t *testing.T) {
	release := make(chan struct{})
	spy := newPublishSpy(t, func(req srt.ConnRequest, _ string) {
		select {
		case <-release:
		case <-time.After(3 * time.Second):
		}
		req.Reject(srt.REJ_RESOURCE)
	})
	// Registered after the spy's wait, so it runs first.
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	e := start(t, Options{Publish: spy})
	gop, rest := splitAtKey(looped(t, "h264_aac.ts", 8), 2)
	for _, f := range gop {
		e.h.Write(f)
	}
	feeding(t, e.h, rest)

	id := "#!::r=cams/cam1?token=T,m=publish"
	dialed := make(chan error, 1)
	go func() {
		_, err := dial(e.addr, id, nil)
		dialed <- err
	}()
	require.Eventually(t, func() bool { return len(spy.of(id)) > 0 }, waitFor, 5*time.Millisecond)

	begin := time.Now()
	c, err := dial(e.addr, "live/s", nil)
	took := time.Since(begin)
	require.NoError(t, err)
	defer c.Close()
	assert.Less(t, took, time.Second, "a play request waited on a held publish request")
	got := waitCapture(t, receive(c, nil, atLeast(20*mpegts.PacketSize)))
	require.NoError(t, got.err)

	close(release)
	select {
	case err := <-dialed:
		require.Error(t, err)
	case <-time.After(waitFor):
		t.Fatal("the publish caller did not return")
	}
}

// logCapture is a slog handler that keeps every record as text.
type logCapture struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
	h   slog.Handler
}

func newLogCapture() *logCapture {
	buf := &bytes.Buffer{}
	return &logCapture{mu: &sync.Mutex{}, buf: buf, h: slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})}
}

func (l *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (l *logCapture) Handle(ctx context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.h.Handle(ctx, r)
}

func (l *logCapture) WithAttrs(as []slog.Attr) slog.Handler {
	return &logCapture{mu: l.mu, buf: l.buf, h: l.h.WithAttrs(as)}
}

func (l *logCapture) WithGroup(name string) slog.Handler {
	return &logCapture{mu: l.mu, buf: l.buf, h: l.h.WithGroup(name)}
}

func (l *logCapture) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// Nothing of a publish request's query reaches Stats, a log or an error,
// with or without a handler, for an accepted or a refused request.
func TestPublishQueryNotKept(t *testing.T) {
	const secret = "S3CR3Tq7"
	logs := newLogCapture()
	prev := slog.Default()
	slog.SetDefault(slog.New(logs))
	t.Cleanup(func() { slog.SetDefault(prev) })

	accepted := make(chan struct{})
	var once sync.Once
	spy := newPublishSpy(t, func(req srt.ConnRequest, resource string) {
		if resource != "cams/acc" {
			req.Reject(srt.REJ_RESOURCE)
			return
		}
		if conn, err := req.Accept(); err == nil {
			_ = conn.Close()
		}
		once.Do(func() { close(accepted) })
	})
	with := start(t, Options{Publish: spy})
	without := start(t, Options{})
	texts := make([]string, 0, 9)
	for _, e := range []*env{with, without} {
		for _, id := range []string{
			"publish:cams/rej?token=" + secret,
			"#!::r=cams/rej?token=" + secret + ",m=publish",
			"publish:cams/rej?" + secret,
		} {
			_, err := dial(e.addr, id, nil)
			require.Error(t, err, id)
			texts = append(texts, err.Error())
		}
	}
	c, err := dial(with.addr, "#!::r=cams/acc?token="+secret+",m=publish", nil)
	require.NoError(t, err)
	_ = c.Close()
	select {
	case <-accepted:
	case <-time.After(waitFor):
		t.Fatal("the handler did not accept")
	}
	for _, e := range []*env{with, without} {
		st := e.srv.Stats()
		texts = append(texts, fmt.Sprintf("%v %+v %#v", st, st, st))
	}
	texts = append(texts, logs.String())
	for _, s := range texts {
		assert.NotContains(t, s, secret)
		assert.NotContains(t, s, "cams/")
	}
}

// After Close, a publish request that reaches answer is refused and the
// handler is not called.
func TestPublishAfterClose(t *testing.T) {
	spy := newPublishSpy(t, nil)
	srv := New(func(string) (*hub.Hub, bool) { return nil, false }, Options{Publish: spy})
	require.NoError(t, srv.Close())
	req := &fakeRequest{id: "publish:cams/cam1?token=T"}
	srv.answer(req)
	assert.Equal(t, []srt.RejectionReason{srt.REJ_RESOURCE}, req.rejected)
	assert.Zero(t, spy.count())
	assert.Equal(t, Stats{}, srv.Stats())
}

// fakeRequest is a connection request that records its rejections.
type fakeRequest struct {
	srt.ConnRequest
	id       string
	rejected []srt.RejectionReason
}

func (r *fakeRequest) StreamId() string                  { return r.id }
func (r *fakeRequest) Reject(reason srt.RejectionReason) { r.rejected = append(r.rejected, reason) }
