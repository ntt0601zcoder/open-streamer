package httpts

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
)

// smallBufListener shrinks the send buffer of every accepted connection.
type smallBufListener struct{ net.Listener }

func (l smallBufListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if tc, ok := c.(*net.TCPConn); ok {
		if err := tc.SetWriteBuffer(4096); err != nil {
			_ = c.Close()
			return nil, err
		}
	}
	return c, nil
}

// smallRcvBuf sets SO_RCVBUF before connect, so the window stays small.
func smallRcvBuf(_, _ string, c syscall.RawConn) error {
	var serr error
	if err := c.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4096)
	}); err != nil {
		return err
	}
	return serr
}

// stall starts a GET of stream "s" on srv from a client that reads
// nothing, over small socket buffers. Cancelling the context it returns
// closes the client's connection, unread bytes and all, which resets it.
func stall(t *testing.T, srv *httptest.Server, h *hub.Hub) context.CancelFunc {
	t.Helper()
	tr := &http.Transport{DialContext: (&net.Dialer{Control: smallRcvBuf}).DialContext}
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr}

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/live/s/stream.ts", nil)
	require.NoError(t, err)
	type got struct {
		resp *http.Response
		err  error
	}
	ch := make(chan got, 1)
	go func() {
		resp, err := client.Do(req) //nolint:bodyclose // closed below
		ch <- got{resp, err}
	}()
	t.Cleanup(func() {
		cancel()
		g := <-ch
		if g.err == nil {
			_ = g.resp.Body.Close()
		}
	})
	waitSubscribed(t, h)
	return cancel
}

// stalledServer serves h as stream "s" through svc, with small send
// buffers and the given write timeout.
func stalledServer(t *testing.T, h *hub.Hub, timeout time.Duration, svc *sessions.Service) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(newHandler(lookupOne(h), 0, timeout, svc, nil))
	srv.Listener = smallBufListener{srv.Listener}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// feed writes 16 KiB keyframes to h, one a millisecond, until done reports
// true; it fails the test past waitFor.
func feed(t *testing.T, h *hub.Hub, done func() bool) {
	t.Helper()
	frame := synth(configOf(t, "h264_aac.ts", media.CodecH264), 0, 1, 16<<10)[0]
	deadline := time.Now().Add(waitFor)
	for dts := int64(0); !done(); dts += 3600 {
		require.True(t, time.Now().Before(deadline), "the condition did not come")
		frame.DTS, frame.PTS = dts, dts
		h.Write(frame)
		time.Sleep(time.Millisecond)
	}
}

func TestHTTPTSStalledClient(t *testing.T) {
	h := hub.New(hub.Options{})
	defer h.Close()
	srv := stalledServer(t, h, 200*time.Millisecond, nil)
	stall(t, srv, h)

	// The client reads nothing; frames keep coming until the handler gives up.
	feed(t, h, func() bool { return len(h.Stats()) == 0 })
	assert.Empty(t, h.Stats(), "unsubscribed while the hub is still open")
}

func TestHTTPTSStalledClientSession(t *testing.T) {
	t.Run("deadline missed", func(t *testing.T) {
		e := &endings{}
		g := newGate(t, runBus(t, e), false)
		h := hub.New(hub.Options{})
		defer h.Close()
		srv := stalledServer(t, h, 200*time.Millisecond, g.svc)
		stall(t, srv, h)
		feed(t, h, func() bool { return len(h.Stats()) == 0 })
		gone(t, g)
		require.Eventually(t, func() bool { return len(e.all()) == 1 }, waitFor, time.Millisecond)
		assert.Equal(t, "error", e.all()[0].Reason, "a stalled client did not leave")
	})
	t.Run("reset mid-write", func(t *testing.T) {
		e := &endings{}
		g := newGate(t, runBus(t, e), false)
		h := hub.New(hub.Options{})
		defer h.Close()
		srv := stalledServer(t, h, 10*time.Second, g.svc)
		cancel := stall(t, srv, h)
		// The handler is blocked in a write once its subscription drops
		// frames; the client then hangs up.
		feed(t, h, func() bool {
			st := h.Stats()
			return len(st) == 1 && st[0].Dropped > 0 && len(g.records()) == 1
		})
		cancel()
		feed(t, h, func() bool { return len(h.Stats()) == 0 })
		gone(t, g)
		require.Eventually(t, func() bool { return len(e.all()) == 1 }, waitFor, time.Millisecond)
		assert.Equal(t, "left", e.all()[0].Reason)
	})
}
