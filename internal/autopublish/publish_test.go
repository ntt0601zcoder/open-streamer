package autopublish

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
)

// endedReasons lists session.ended's reasons, by stream.
func (e *env) endedReasons() map[string][]string {
	out := map[string][]string{}
	for _, ev := range e.rec.of(events.SessionEnded.Type()) {
		d, ok := ev.Data.(events.SessionEnd)
		if ok {
			out[ev.Stream] = append(out[ev.Stream], d.Reason)
		}
	}
	return out
}

// nextWithin is the slot's Next with a short deadline.
func nextWithin(s *publish.Slot, d time.Duration) (publish.Publisher, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return s.Next(ctx)
}

// The offer carries the grant: an open runtime publish is unauthorized
// with no token ID (a reader that needs a token closes it); a token
// publish is authorized with the token's ID (a reconnect of that ID
// replaces its parked publisher).
func TestOfferCarriesAuth(t *testing.T) {
	e := newEnv(t)
	tk, err := e.svc.Resolve(req(sessions.RTMP, "cams/o1", ""))
	require.NoError(t, err)
	assert.False(t, tk.Grant.Authorized)
	assert.Empty(t, tk.Grant.TokenID)
	p1 := newPub("rtmp")
	require.NoError(t, e.svc.Publish(tk, p1))
	slot, err := e.reg.Attach("cams-o1", true)
	require.NoError(t, err)
	_, err = nextWithin(slot, 50*time.Millisecond)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.True(t, p1.closed(), "a reader that needs a token closed the unauthorized publisher")
	slot.Close()

	tk, err = e.svc.Resolve(req(sessions.SRT, "x/hd/t1", tok(t, "x-hd-t1", "cam-a")))
	require.NoError(t, err)
	assert.True(t, tk.Grant.Authorized)
	assert.Equal(t, "cam-a", tk.Grant.TokenID)
	p2 := newPub("srt")
	require.NoError(t, e.svc.Publish(tk, p2))
	slot, err = e.reg.Attach("x-hd-t1", true)
	require.NoError(t, err)
	got, err := nextWithin(slot, waitFor)
	require.NoError(t, err)
	assert.Equal(t, "srt", got.Protocol())
	slot.Close() // re-parks p2
	require.True(t, e.reg.Busy("x-hd-t1"))
	assert.False(t, p2.closed())
}

// A reconnect with the parked publisher's token ID passes Resolve's busy
// check and replaces it; a busy path with no token ID is refused at
// Resolve, and one with another ID at the offer.
func TestSameIDReplacement(t *testing.T) {
	e := newEnv(t)
	first := newPub("rtmp")
	tk, err := e.svc.Resolve(req(sessions.RTMP, "x/hd/r1", tok(t, "x-hd-r1", "cam-a")))
	require.NoError(t, err)
	require.NoError(t, e.svc.Publish(tk, first))
	require.True(t, e.reg.Busy("x-hd-r1"), "parked")

	tk, err = e.svc.Resolve(req(sessions.RTMP, "x/hd/r1", tok(t, "x-hd-r1", "cam-a")))
	require.NoError(t, err, "the same token ID is not refused busy")
	second := newPub("rtmp")
	require.NoError(t, e.svc.Publish(tk, second))
	assert.True(t, first.closed(), "replaced")
	assert.False(t, second.closed())

	_, err = e.svc.Resolve(req(sessions.RTMP, "x/hd/r1", tok(t, "x-hd-r1", "")))
	require.ErrorIs(t, err, ErrBusy, "no token ID")
	tk, err = e.svc.Resolve(req(sessions.RTMP, "x/hd/r1", tok(t, "x-hd-r1", "cam-b")))
	require.NoError(t, err, "another ID reaches the offer")
	third := newPub("rtmp")
	require.ErrorIs(t, e.svc.Publish(tk, third), ErrBusy)
	require.ErrorIs(t, e.svc.Publish(tk, third), publish.ErrBusy, "the registry's error too")
	assert.False(t, second.closed())
	assert.InDelta(t, 3, e.refused(t, sessions.RTMP, "busy"), 0)
	e.waitPublishes(t, 1)
}

// Two publishes of one new name: one StartRuntime makes the stream, the
// other finds it, then meets a busy slot at Publish and opens no session.
func TestCreateRace(t *testing.T) {
	e := newEnv(t)
	entered, block := make(chan string, 2), make(chan struct{})
	e.streams.entered, e.streams.block = entered, block
	type res struct {
		tk  Ticket
		err error
	}
	out := make(chan res, 2)
	for range 2 {
		go func() {
			tk, err := e.svc.Resolve(req(sessions.SRT, "cams/race", ""))
			out <- res{tk, err}
		}()
	}
	<-entered
	<-entered // both passed every check before either made the stream
	e.streams.mu.Lock()
	e.streams.entered, e.streams.block = nil, nil
	e.streams.mu.Unlock()
	close(block)
	a, b := <-out, <-out
	require.NoError(t, a.err)
	require.NoError(t, b.err)
	assert.Equal(t, "cams-race", a.tk.Name)
	assert.Equal(t, "cams-race", b.tk.Name)
	assert.Len(t, e.streams.Runtime(), 1)
	assert.Len(t, e.streams.startCalls(), 2, "the loser's StartRuntime was ErrNameTaken")
	assert.Len(t, e.started, 1)

	p1, p2 := newPub("srt"), newPub("srt")
	require.NoError(t, e.svc.Publish(a.tk, p1))
	require.ErrorIs(t, e.svc.Publish(b.tk, p2), ErrBusy)
	_ = p2.Close()
	_ = p2.Close() // the adapter's close, then the transport's: harmless
	assert.InDelta(t, 1, e.refused(t, sessions.SRT, "busy"), 0, "counted once")
	e.waitPublishes(t, 1)
	require.Eventually(t, func() bool { return len(e.rec.of(events.SessionStarted.Type())) == 1 }, waitFor, time.Millisecond)
	assert.False(t, p1.closed())
}

// Publish offers, then opens the session; the publisher's end ends it;
// a kick closes the publisher; a refused offer opens nothing.
func TestPublishSessionLifecycle(t *testing.T) {
	e := newEnv(t)
	tk, err := e.svc.Resolve(req(sessions.RTSP, "live/cam7", tok(t, "cam7", "k7")))
	require.NoError(t, err)
	p := newPub("rtsp")
	require.NoError(t, e.svc.Publish(tk, p))
	recs := e.publishes()
	require.Len(t, recs, 1)
	assert.Equal(t, "cam7", recs[0].Stream)
	assert.Equal(t, sessions.RTSP, recs[0].Output)
	assert.Equal(t, sessions.DirPublish, recs[0].Direction)
	assert.True(t, recs[0].Authorized)
	assert.Equal(t, "k7", recs[0].TokenID)

	_ = p.Close() // the publisher ends
	e.waitPublishes(t, 0)
	require.Eventually(t, func() bool { return len(e.endedReasons()["cam7"]) == 1 }, waitFor, time.Millisecond)
	assert.Equal(t, []string{"closed"}, e.endedReasons()["cam7"])

	// A kick closes the publisher, and its end changes nothing more.
	e.clk.Add(time.Minute)
	tk, err = e.svc.Resolve(req(sessions.RTSP, "live/cam7", tok(t, "cam7", "k8")))
	require.NoError(t, err)
	p = newPub("rtsp")
	require.NoError(t, e.svc.Publish(tk, p))
	recs = e.publishes()
	require.Len(t, recs, 1)
	require.True(t, e.sess.Kick(recs[0].ID))
	require.Eventually(t, p.closed, waitFor, time.Millisecond)
	e.waitPublishes(t, 0)
	require.Eventually(t, func() bool { return len(e.endedReasons()["cam7"]) == 2 }, waitFor, time.Millisecond)
	assert.Equal(t, []string{"closed", "kicked"}, e.endedReasons()["cam7"])
	// The watcher forgets a publisher after its session's end is reported.
	require.Eventually(t, func() bool {
		e.svc.mu.Lock()
		defer e.svc.mu.Unlock()
		return len(e.svc.live) == 0
	}, waitFor, time.Millisecond, "the watcher forgot both")

	// A refused offer opens no session: a closed registry.
	tk, err = e.svc.Resolve(req(sessions.RTMP, "cams/z1", ""))
	require.NoError(t, err)
	e.reg.Close()
	p = newPub("rtmp")
	require.ErrorIs(t, e.svc.Publish(tk, p), publish.ErrClosed)
	assert.Empty(t, e.publishes())
	assert.Len(t, e.rec.of(events.SessionStarted.Type()), 2)
}

// Turning publish_auth on ends the tokenless publishers of the template's
// runtime streams ("auth", once each) and keeps the one with a token;
// new tokenless pushes are refused, and one resolved before the change
// whose Publish runs after it is revoked at once.
func TestPublishAuthTurnedOn(t *testing.T) {
	e := newEnv(t)
	pubs := map[string]*fakePub{}
	for _, c := range []struct{ seg, tok string }{{"a1", ""}, {"a2", ""}, {"a3", tok(t, "cams-a3", "")}} {
		tk, err := e.svc.Resolve(req(sessions.RTMP, "cams/"+c.seg, c.tok))
		require.NoError(t, err)
		pubs[c.seg] = newPub("rtmp")
		require.NoError(t, e.svc.Publish(tk, pubs[c.seg]))
	}
	// A configured stream of the template, with a token: untouched.
	tk, err := e.svc.Resolve(req(sessions.SRT, "cams/cam9", tok(t, "cams-cam9", "")))
	require.NoError(t, err)
	cfg := newPub("srt")
	require.NoError(t, e.svc.Publish(tk, cfg))
	e.waitPublishes(t, 4)

	// Configure with the template unchanged ends nothing.
	e.svc.Configure(e.streams.Templates())
	assert.Len(t, e.publishes(), 4)

	cams := e.streams.Templates()["cams"]
	cams.PublishAuth = true
	e.streams.setTemplate(cams)
	e.svc.Configure(e.streams.Templates())
	require.Eventually(t, func() bool { return pubs["a1"].closed() && pubs["a2"].closed() }, waitFor, time.Millisecond)
	e.waitPublishes(t, 2)
	require.Eventually(t, func() bool {
		r := e.endedReasons()
		return len(r["cams-a1"]) == 1 && len(r["cams-a2"]) == 1
	}, waitFor, time.Millisecond)
	assert.Equal(t, []string{"auth"}, e.endedReasons()["cams-a1"])
	assert.Equal(t, []string{"auth"}, e.endedReasons()["cams-a2"])
	assert.False(t, pubs["a3"].closed())
	assert.False(t, cfg.closed())

	_, err = e.svc.Resolve(req(sessions.RTMP, "cams/a4", ""))
	require.ErrorIs(t, err, sessions.ErrMissing)

	// Resolved under the open template; the change lands before Publish.
	cams.PublishAuth = false
	e.streams.setTemplate(cams)
	tk, err = e.svc.Resolve(req(sessions.RTMP, "cams/a5", ""))
	require.NoError(t, err)
	cams.PublishAuth = true
	e.streams.setTemplate(cams)
	late := newPub("rtmp")
	require.NoError(t, e.svc.Publish(tk, late))
	require.Eventually(t, late.closed, waitFor, time.Millisecond)
	require.Eventually(t, func() bool { return len(e.endedReasons()["cams-a5"]) == 1 }, waitFor, time.Millisecond)
	assert.Equal(t, []string{"auth"}, e.endedReasons()["cams-a5"])
	e.waitPublishes(t, 2)
}

// Without a sessions service, an open route still publishes and a late
// auth change closes the publisher directly.
func TestNoSessions(t *testing.T) {
	st := newStreams()
	reg := publish.NewRegistry(nil)
	t.Cleanup(reg.Close)
	svc := New(Options{Streams: st, Registry: reg})
	tk, err := svc.Resolve(req(sessions.RTMP, "cams/n1", ""))
	require.NoError(t, err)
	_, err = svc.Resolve(req(sessions.RTMP, "live/cam7", "x"))
	require.ErrorIs(t, err, ErrRefused)
	cams := st.Templates()["cams"]
	cams.PublishAuth = true
	st.setTemplate(cams)
	p := newPub("rtmp")
	require.NoError(t, svc.Publish(tk, p))
	assert.True(t, p.closed())
}

// Concurrent publishes, Configures and ends: run under -race.
func TestConcurrent(t *testing.T) {
	e := newEnv(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 20 {
				tk, err := e.svc.Resolve(req(sessions.RTMP, "cams/c"+string(rune('a'+i)), ""))
				if err != nil {
					continue
				}
				p := newPub("rtmp")
				if e.svc.Publish(tk, p) != nil {
					_ = p.Close()
					continue
				}
				if j%3 == 0 {
					_ = p.Close()
				}
				e.svc.Configure(e.streams.Templates())
			}
		}()
	}
	wg.Wait()
	e.reg.Close() // closes every parked publisher: no reader took any
	require.Eventually(t, func() bool {
		e.svc.mu.Lock()
		defer e.svc.mu.Unlock()
		return len(e.svc.live) == 0
	}, waitFor, time.Millisecond)
	e.waitPublishes(t, 0)
}

// The kick hold is judged at RECORD too: an RTSP publisher that announced
// on a second connection before its first was kicked cannot record on it
// within the hold (R-TP1.6, final wave M4). A token publisher of an app
// route and an open prefix route alike.
func TestHoldAtRecord(t *testing.T) {
	for _, row := range []struct{ path, name, tok string }{
		{"live/cam7", "cam7", "k"},
		{"cams/h1", "cams-h1", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := newEnv(t)
			token := ""
			if row.tok != "" {
				token = tok(t, row.name, row.tok)
			}
			// Two ANNOUNCEs from one address with one token.
			first, err := e.svc.Resolve(req(sessions.RTSP, row.path, token))
			require.NoError(t, err)
			second, err := e.svc.Resolve(req(sessions.RTSP, row.path, token))
			require.NoError(t, err)
			p := newPub("rtsp")
			require.NoError(t, e.svc.Publish(first, p))
			recs := e.publishes()
			require.Len(t, recs, 1)
			require.True(t, e.sess.Kick(recs[0].ID))
			require.Eventually(t, p.closed, waitFor, time.Millisecond)
			e.waitPublishes(t, 0)

			// The second RECORDs inside the hold: refused, counted held.
			q := newPub("rtsp")
			err = e.svc.Publish(second, q)
			require.ErrorIs(t, err, ErrRefused)
			require.ErrorIs(t, err, sessions.ErrHeld)
			assert.InDelta(t, 1, e.refused(t, sessions.RTSP, "held"), 0)
			assert.Empty(t, e.publishes())
			assert.False(t, e.reg.Busy(row.name), "nothing was offered")

			// Once the hold is over the same grant publishes.
			e.clk.Add(sessions.KickHold + time.Second)
			e.sess.Sweep(e.clk.Now()) // the sessions service's coarse clock
			require.NoError(t, e.svc.Publish(second, q))
			e.waitPublishes(t, 1)
		})
	}
}
