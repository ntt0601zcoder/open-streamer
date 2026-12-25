package rtmptest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// silentServer accepts TCP connections and never answers.
func silentServer(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(io.Discard, c)
			}()
		}
	}()
	return "rtmp://" + ln.Addr().String() + "/live/s"
}

func TestDialDefaultDeadline(t *testing.T) {
	old := dialTimeout
	dialTimeout = 100 * time.Millisecond
	t.Cleanup(func() { dialTimeout = old })
	url := silentServer(t)

	start := time.Now()
	p, _, err := Dial(context.Background(), url)
	if p != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Dial: %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Dial to a silent server failed after %v", elapsed)
	}

	// A ctx deadline of its own is used as is.
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, _, err := Dial(ctx, url); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Dial: %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed < 300*time.Millisecond {
		t.Fatalf("Dial with a 400 ms ctx gave up after %v", elapsed)
	}
}

// resetServer accepts one publish with rtmp.Accept and reads media: all of
// it until ReadMedia fails (io.EOF on FCUnpublish), or only the first n
// messages. It reports how reading ended on ended, then waits for the test
// to call closeNow and closes the connection: with rst, under SO_LINGER 0,
// so the client gets a RST, as from a server that closes with bytes unread
// or that gets bytes after its close; without, with a plain FIN. done is
// closed once it has. The test's end closes everything and waits for the
// goroutine, wherever it stands.
type resetServer struct {
	url   string
	ended chan error
	reset chan struct{}
	done  chan struct{}
	once  sync.Once

	mu   sync.Mutex
	conn net.Conn // the accepted connection, once there is one
}

func newResetServer(t *testing.T, n int, rst bool) *resetServer {
	t.Helper()
	if runtime.GOOS == "windows" {
		// A reset is a WSA error there, which peerGone does not match.
		t.Skip("rtmptest: the reset tests expect Unix errnos")
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &resetServer{
		url:   "rtmp://" + ln.Addr().String() + "/live/s",
		ended: make(chan error, 1),
		reset: make(chan struct{}),
		done:  make(chan struct{}),
	}
	t.Cleanup(func() {
		s.closeReset()
		_ = ln.Close()
		s.mu.Lock()
		if s.conn != nil {
			_ = s.conn.Close()
		}
		s.mu.Unlock()
		<-s.done
	})
	go func() {
		defer close(s.done)
		c, err := ln.Accept()
		_ = ln.Close()
		if err != nil {
			s.ended <- err
			return
		}
		tc := c.(*net.TCPConn)
		s.mu.Lock()
		s.conn = tc
		s.mu.Unlock()
		defer func() { _ = tc.Close() }()
		sc, err := rtmp.Accept(context.Background(), tc, rtmp.Config{}, func(rtmp.Request) error { return nil })
		if err != nil {
			s.ended <- err
			return
		}
		err = nil
		for i := 0; n <= 0 || i < n; i++ {
			if _, err = sc.ReadMedia(); err != nil {
				break
			}
		}
		s.ended <- err
		<-s.reset
		if rst {
			_ = tc.SetLinger(0)
		}
		_ = sc.Close()
	}()
	return s
}

func (s *resetServer) closeReset() {
	s.once.Do(func() { close(s.reset) })
}

// closeNow makes the server close the connection and waits until p has
// read the close: the drain goroutine ends (ECONNRESET after a RST, EOF
// after a FIN). After a RST the socket is closed on our side, so a write
// now fails with EPIPE and shutdown with ENOTCONN.
func (s *resetServer) closeNow(p *Publisher) {
	s.closeReset()
	<-s.done
	<-p.drained
}

func testTags() []rtmp.FLVTag {
	tags := make([]rtmp.FLVTag, 3)
	for i := range tags {
		tags[i] = rtmp.FLVTag{Type: rtmp.FLVAudio, Timestamp: uint32(i * 23), Data: []byte{0xAF, 0x01, byte(i), 0x00}}
	}
	return tags
}

// closeWriteHook is p.conn with CloseWrite run behind a hook, and its
// error recorded.
type closeWriteHook struct {
	*net.TCPConn
	before func()
	err    error
}

func (c *closeWriteHook) CloseWrite() error {
	c.before()
	c.err = c.TCPConn.CloseWrite()
	return c.err
}

// writeHook is p.conn for a ChunkWriter: the first write that carries
// match runs behind a hook, and its error is recorded.
type writeHook struct {
	net.Conn
	match  []byte
	before func()
	hooked bool
	err    error
}

func (w *writeHook) Write(b []byte) (int, error) {
	if w.hooked || !bytes.Contains(b, w.match) {
		return w.Conn.Write(b)
	}
	w.hooked = true
	w.before()
	n, err := w.Conn.Write(b)
	w.err = err
	return n, err
}

// A server that ends the stream on FCUnpublish and closes at once may reset
// the connection before the rest of our goodbye: deleteStream then fails
// with EPIPE, or the FIN with ENOTCONN. Every tag and FCUnpublish were
// written, so the publish has succeeded.
func TestCloseAfterServerReset(t *testing.T) {
	t.Run("before FIN", func(t *testing.T) {
		s := newResetServer(t, 0, true)
		p, _, err := Dial(context.Background(), s.url)
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		for _, tag := range testTags() {
			if err := p.WriteTag(tag); err != nil {
				t.Fatalf("WriteTag: %v", err)
			}
		}
		hook := &closeWriteHook{TCPConn: p.conn.(*net.TCPConn), before: func() { s.closeNow(p) }}
		p.conn = hook
		if err := p.Close(); err != nil {
			t.Fatalf("Close: %v, want nil", err)
		}
		if !peerGone(hook.err) {
			t.Fatalf("CloseWrite: %v, want ENOTCONN", hook.err)
		}
		if err := <-s.ended; !errors.Is(err, io.EOF) {
			t.Fatalf("server's ReadMedia: %v, want io.EOF", err)
		}
	})
	t.Run("before deleteStream", func(t *testing.T) {
		s := newResetServer(t, 0, true)
		p, _, err := Dial(context.Background(), s.url)
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		for _, tag := range testTags() {
			if err := p.WriteTag(tag); err != nil {
				t.Fatalf("WriteTag: %v", err)
			}
		}
		// Commands fit one chunk, so a fresh ChunkWriter frames them as
		// the server expects.
		hook := &writeHook{Conn: p.conn, match: []byte("deleteStream"), before: func() { s.closeNow(p) }}
		p.cw = rtmp.NewChunkWriter(hook)
		if err := p.Close(); err != nil {
			t.Fatalf("Close: %v, want nil", err)
		}
		if !peerGone(hook.err) {
			t.Fatalf("deleteStream write: %v, want EPIPE or ECONNRESET", hook.err)
		}
		if err := <-s.ended; !errors.Is(err, io.EOF) {
			t.Fatalf("server's ReadMedia: %v, want io.EOF", err)
		}
	})
}

// A server that resets the connection before our FCUnpublish has not been
// told the stream ended: Close reports it.
func TestCloseResetBeforeGoodbye(t *testing.T) {
	tags := testTags()
	s := newResetServer(t, len(tags), true)
	p, _, err := Dial(context.Background(), s.url)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	for _, tag := range tags {
		if err := p.WriteTag(tag); err != nil {
			t.Fatalf("WriteTag: %v", err)
		}
	}
	if err := <-s.ended; err != nil {
		t.Fatalf("server's ReadMedia: %v", err)
	}
	s.closeNow(p)
	err = p.Close()
	if !peerGone(err) || !strings.HasPrefix(err.Error(), "rtmptest: ") {
		t.Fatalf("Close: %v, want an rtmptest error with EPIPE or ECONNRESET", err)
	}
}

// A server that reads the tags and closes cleanly, before our FCUnpublish,
// has not been told the stream ended either, though FCUnpublish still goes
// into the socket buffer: Close reports it.
func TestCloseServerLeftBeforeGoodbye(t *testing.T) {
	tags := testTags()
	s := newResetServer(t, len(tags), false)
	p, _, err := Dial(context.Background(), s.url)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	for _, tag := range tags {
		if err := p.WriteTag(tag); err != nil {
			t.Fatalf("WriteTag: %v", err)
		}
	}
	if err := <-s.ended; err != nil {
		t.Fatalf("server's ReadMedia: %v", err)
	}
	s.closeNow(p)
	err = p.Close()
	if err == nil || !strings.HasPrefix(err.Error(), "rtmptest: ") {
		t.Fatalf("Close: %v, want an rtmptest error", err)
	}
}
