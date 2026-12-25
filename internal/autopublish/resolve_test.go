package autopublish

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

// Every route of R-TP8, its auth (R-TP9) and its create (R-TP10).
func TestResolveOrder(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		path, tok string
		name      string // "" with err
		err       error
		authz     bool
	}{
		{"live/cam7", tok(t, "cam7", ""), "cam7", nil, true},
		{"live/cam7", "", "", sessions.ErrMissing, false},
		{"live/cam8", "", "", ErrTaken, false},
		{"live/cam6", tok(t, "cam6", ""), "", ErrTaken, false},
		{"live/cams-cam9", tok(t, "cams-cam9", ""), "cams-cam9", nil, true},
		{"cams/cam9", "", "", sessions.ErrMissing, false}, // a configured stream needs one on every route
		{"cams/cam9", tok(t, "cams-cam9", ""), "cams-cam9", nil, true},
		{"x/hd/cam9", "", "", sessions.ErrMissing, false},
		{"x/hd/cam9", tok(t, "x-hd-cam9", ""), "x-hd-cam9", nil, true},
		{"cams/new1", "", "cams-new1", nil, false},
		{"other/new3", "", "", ErrUnknown, false},
		{"cams/a/b", "", "", ErrUnknown, false},
		{"cams/Bad", "", "", ErrUnknown, false},
		{"live/new4", "", "", ErrUnknown, false},
		{"cams/" + strings.Repeat("a", 62), "", "", ErrUnknown, false},
		{"cams/", "", "", ErrUnknown, false},
		{"live", "", "", ErrUnknown, false},
	}
	for i, c := range cases {
		got, err := e.svc.Resolve(req(sessions.RTMP, c.path, c.tok))
		if c.err != nil {
			require.ErrorIs(t, err, c.err, "case %d", i)
			assert.Equal(t, Ticket{}, got, "case %d", i)
			continue
		}
		require.NoError(t, err, "case %d", i)
		assert.Equal(t, c.name, got.Name, "case %d", i)
		assert.Equal(t, c.authz, got.Grant.Authorized, "case %d", i)
		assert.True(t, got.Grant.Publish, "case %d", i)
		assert.Equal(t, sessions.RTMP, got.Grant.Output, "case %d", i)
	}
	assert.ErrorIs(t, sessions.ErrMissing, sessions.ErrForbidden)
	assert.Equal(t, []startCall{{"x-hd-cam9", "hd"}, {"cams-new1", "cams"}}, e.streams.startCalls(),
		"only the two new names, x/hd only with a token")
	assert.Equal(t, []string{"x-hd-cam9", "cams-new1"}, e.started, "OnStart after each")

	// An existing runtime stream of the template is reached, not made again.
	got, err := e.svc.Resolve(req(sessions.SRT, "cams/new1", ""))
	require.NoError(t, err)
	assert.Equal(t, "cams-new1", got.Name)
	assert.Len(t, e.streams.startCalls(), 2)

	// A multi-segment app: the whole app is matched.
	e.mu.Lock()
	e.app = "media/live"
	e.mu.Unlock()
	got, err = e.svc.Resolve(req(sessions.RTMP, "media/live/cam7", tok(t, "cam7", "")))
	require.NoError(t, err)
	assert.Equal(t, "cam7", got.Name)
	_, err = e.svc.Resolve(req(sessions.RTMP, "media/cam7", tok(t, "cam7", "")))
	require.ErrorIs(t, err, ErrUnknown)
	_, err = e.svc.Resolve(req(sessions.RTMP, "live/cam7", tok(t, "cam7", "")))
	require.ErrorIs(t, err, ErrUnknown, "the default app is no route once another is set")
}

// A name some other stream holds is taken: a runtime stream of another
// template, a configured stream of another template or none, a runtime
// stream on an app route.
func TestResolveTaken(t *testing.T) {
	e := newEnv(t)
	e.streams.configured["cams-cam5"] = configuredStream("cams-cam5", "", true)
	e.streams.configured["cams-cam4"] = configuredStream("cams-cam4", "hd", true)
	require.NoError(t, e.streams.StartRuntime("cams-cam3", "hd")) // made under hd, named as cams' would be
	require.NoError(t, e.streams.StartRuntime("x-hd-cam2", "hd"))
	for _, c := range []struct{ path, tok string }{
		{"cams/cam5", ""},
		{"cams/cam4", ""},
		{"cams/cam3", ""},
		{"live/x-hd-cam2", tok(t, "x-hd-cam2", "")},
	} {
		_, err := e.svc.Resolve(req(sessions.RTMP, c.path, c.tok))
		require.ErrorIs(t, err, ErrTaken, c.path)
	}
	assert.InDelta(t, 4, e.refused(t, sessions.RTMP, "taken"), 0)
}

// configuredStream is a configured stream of template, reading
// publish:// when publishes.
func configuredStream(name, template string, publishes bool) spec.Stream {
	s := spec.Stream{Name: name, Template: template}
	if publishes {
		s.Inputs = publishInputs()
	}
	return s
}

// Each refusal is counted once under its protocol, and none of them
// starts a runtime stream.
func TestResolveRefusals(t *testing.T) {
	e := newEnv(t)
	other := tok(t, "cams-cam1", "") // a publish token of another name
	expired := tokAt(t, "x-hd-cam1", "", t0.Add(-time.Second))
	play := func() string {
		text, _, err := e.sess.Mint(token.Play, "x-hd-cam1", time.Hour, "")
		require.NoError(t, err)
		return text
	}()

	for _, c := range []struct {
		proto  sessions.Output
		path   string
		tok    string
		err    error
		reason string
	}{
		{sessions.RTMP, "x/hd/cam1", "", sessions.ErrMissing, "missing"},
		{sessions.SRT, "x/hd/cam1", other, sessions.ErrInvalid, "invalid"},
		{sessions.RTSP, "x/hd/cam1", play, sessions.ErrInvalid, "invalid"},
		{sessions.RTMP, "x/hd/cam1", expired, sessions.ErrExpired, "expired"},
		{sessions.SRT, "nope/cam1", "", ErrUnknown, "unknown"},
		{sessions.RTSP, "live/cam8", "", ErrTaken, "taken"},
	} {
		before := e.refusedAll(t)
		_, err := e.svc.Resolve(req(c.proto, c.path, c.tok))
		require.ErrorIs(t, err, c.err, c.reason)
		if errors.Is(err, sessions.ErrForbidden) {
			require.ErrorIs(t, err, ErrRefused)
		}
		assert.InDelta(t, before+1, e.refusedAll(t), 0, c.reason)
		assert.GreaterOrEqual(t, e.refused(t, c.proto, c.reason), 1.0, c.reason)
	}
	assert.InDelta(t, 2, e.refused(t, sessions.RTMP, "missing")+e.refused(t, sessions.RTMP, "expired"), 0)
	assert.Empty(t, e.streams.startCalls())

	// held: a kicked publisher's address, on any protocol.
	tk, err := e.svc.Resolve(req(sessions.RTMP, "live/cam7", tok(t, "cam7", "k")))
	require.NoError(t, err)
	p := newPub("rtmp")
	require.NoError(t, e.svc.Publish(tk, p))
	recs := e.publishes()
	require.Len(t, recs, 1)
	require.True(t, e.sess.Kick(recs[0].ID))
	require.Eventually(t, p.closed, waitFor, time.Millisecond, "the kick closes the publisher")
	_, err = e.svc.Resolve(req(sessions.SRT, "live/cam7", tok(t, "cam7", "k")))
	require.ErrorIs(t, err, sessions.ErrHeld)
	assert.InDelta(t, 1, e.refused(t, sessions.SRT, "held"), 0)

	// busy: a slot with a live publisher.
	tk, err = e.svc.Resolve(req(sessions.RTMP, "cams/b1", ""))
	require.NoError(t, err)
	require.NoError(t, e.svc.Publish(tk, newPub("rtmp")))
	_, err = e.svc.Resolve(req(sessions.RTSP, "cams/b1", ""))
	require.ErrorIs(t, err, ErrBusy)
	assert.InDelta(t, 1, e.refused(t, sessions.RTSP, "busy"), 0)

	// limit and failed: StartRuntime's refusals.
	e.streams.startErr = stream.ErrRuntimeLimit
	_, err = e.svc.Resolve(req(sessions.SRT, "cams/l1", ""))
	require.ErrorIs(t, err, ErrLimit)
	assert.InDelta(t, 1, e.refused(t, sessions.SRT, "limit"), 0)
	e.streams.startErr = errors.New("stream: invalid")
	_, err = e.svc.Resolve(req(sessions.RTMP, "cams/f1", ""))
	require.ErrorIs(t, err, ErrFailed)
	assert.InDelta(t, 1, e.refused(t, sessions.RTMP, "failed"), 0)
	e.streams.startErr = stream.ErrNameTaken // twice: it never shows up
	_, err = e.svc.Resolve(req(sessions.RTMP, "cams/f2", ""))
	require.ErrorIs(t, err, ErrFailed)
	assert.InDelta(t, 2, e.refused(t, sessions.RTMP, "failed"), 0)
	assert.Len(t, e.streams.startCalls(), 5, "b1, l1, f1 and f2 twice")
}

// The 10 000 tokenless pushes to a publish_auth prefix start nothing and
// log nothing.
func TestRefusedCreatesNothing(t *testing.T) {
	e := newEnv(t)
	var buf bytes.Buffer
	var mu sync.Mutex
	e.svc.log = slog.New(slog.NewTextHandler(&lockedWriter{w: &buf, mu: &mu}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	for i := range 10_000 {
		_, err := e.svc.Resolve(req(sessions.RTMP, "x/hd/n"+strconv.Itoa(i), ""))
		require.ErrorIs(t, err, ErrRefused)
	}
	assert.Empty(t, e.streams.startCalls())
	assert.InDelta(t, 10_000, e.refused(t, sessions.RTMP, "missing"), 0)
	mu.Lock()
	assert.Empty(t, buf.String())
	mu.Unlock()

	// A created stream logs one line, its name and template only.
	_, err := e.svc.Resolve(req(sessions.RTMP, "cams/c1", "secretquery"))
	require.NoError(t, err)
	mu.Lock()
	line := buf.String()
	mu.Unlock()
	assert.Equal(t, 1, strings.Count(line, "\n"))
	assert.Contains(t, line, `msg="autopublish: runtime stream created" stream=cams-c1 template=cams`)
	assert.NotContains(t, line, "secretquery")
	assert.NotContains(t, line, "cams/c1")
	assert.NotContains(t, line, "192.0.2.7")
}

type lockedWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// A Request formats as its protocol, a Ticket as its name and protocol:
// the path and the query are in no form of either.
func TestRequestHidden(t *testing.T) {
	const path, key = "cams/k3yS3cret", "t0k3nS3cret"
	r := Request{Protocol: sessions.SRT, Path: path, Query: sessions.QueryOf("token=" + key)}
	tk := Ticket{Name: "cams-cam1", Grant: sessions.Grant{Stream: "cams-cam1", Output: sessions.SRT, TokenID: "id1"}}
	for _, v := range []any{r, tk, &r, &tk, []any{r, tk}} {
		var buf bytes.Buffer
		slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "v", v)
		js, err := json.Marshal(v)
		require.NoError(t, err)
		for _, out := range []string{
			fmt.Sprintf("%v", v), fmt.Sprintf("%+v", v), fmt.Sprintf("%#v", v), fmt.Sprintf("%s", v),
			buf.String(), string(js),
		} {
			assert.NotContains(t, out, path)
			assert.NotContains(t, out, "k3yS3cret")
			assert.NotContains(t, out, key)
			assert.NotContains(t, out, "id1")
		}
	}
	assert.Equal(t, "autopublish.Request(srt)", fmt.Sprintf("%#v", r))
	assert.Equal(t, "autopublish.Ticket(cams-cam1, srt)", fmt.Sprintf("%+v", tk))
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "r", r, "t", tk)
	assert.Contains(t, buf.String(), `r=autopublish.Request(srt) t="autopublish.Ticket(cams-cam1, srt)"`)

	// The errors hold no path either.
	e := newEnv(t)
	for _, p := range []string{path, "x/hd/k3yS3cret", "live/k3yS3cret"} {
		_, err := e.svc.Resolve(Request{Protocol: sessions.RTMP, Path: p, Query: sessions.QueryOf("token=" + key)})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "k3yS3cret")
		assert.NotContains(t, err.Error(), key)
	}
}
