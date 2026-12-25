package ingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/datarhei/gosrt"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

// defaultSRTLatency is the SRT latency in milliseconds when the URL has none.
const defaultSRTLatency = 120

// srtConfig builds the gosrt config from the URL query. A caller's
// connection timeout is gosrt's default unless the input's timeout is longer
// (R-D12).
func srtConfig(p parsed) (srt.Config, error) {
	q := p.u.Query()
	cfg := srt.DefaultConfig()
	lat := defaultSRTLatency
	if v := q.Get("latency"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return cfg, fmt.Errorf("invalid latency=%q", v)
		}
		lat = n
	}
	cfg.Latency = time.Duration(lat) * time.Millisecond
	cfg.StreamId = q.Get("streamid")
	cfg.Passphrase = q.Get("passphrase")
	if !p.spec.Passive {
		cfg.ConnectionTimeout = budget(cfg.ConnectionTimeout, p.in.Timeout)
	}
	return cfg, nil
}

func openSRT(ctx context.Context, rawURL string, p parsed, env Env) (Reader, error) {
	cfg, err := srtConfig(p)
	if err != nil {
		return nil, fmt.Errorf("ingest: srt: open %s: %w", Redact(rawURL), err)
	}
	addr := net.JoinHostPort(p.u.Hostname(), p.u.Port())
	if p.spec.Passive {
		return openSRTListener(ctx, rawURL, addr, cfg, p, env)
	}
	return openSRTCaller(ctx, rawURL, addr, cfg, p, env)
}

// srtErr wraps err with the redacted URL.
func srtErr(rawURL, op string, err error) error {
	return fmt.Errorf("ingest: srt: %s %s: %w", op, Redact(rawURL), err)
}

// srtCaller reads one SRT connection that we dialled.
type srtCaller struct {
	ts     *tsReader
	conn   srt.Conn
	rawURL string
}

func openSRTCaller(ctx context.Context, rawURL, addr string, cfg srt.Config, p parsed, env Env) (Reader, error) {
	conn, err := srt.DialWithContext(ctx, "srt", addr, cfg)
	if err != nil {
		return nil, srtErr(rawURL, "dial", err)
	}
	r, err := openTS(ctx, conn, env.now(), p.spec, &media.ConfigCache{}, p.selection())
	if err != nil {
		return nil, srtErr(rawURL, "open", err)
	}
	return &srtCaller{ts: r, conn: conn, rawURL: rawURL}, nil
}

// Read implements Reader. A disconnect is an error, not io.EOF: a live pull
// never ends cleanly.
func (c *srtCaller) Read() (Frame, error) {
	f, err := c.ts.Read()
	if err == nil || errors.Is(err, ErrDiscontinuity) {
		return f, err
	}
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return Frame{}, srtErr(c.rawURL, "read", err)
}

// Kinds implements Reader.
func (c *srtCaller) Kinds() []media.Kind { return c.ts.Kinds() }

// Spec implements Reader.
func (c *srtCaller) Spec() Spec { return c.ts.Spec() }

// Stats implements Reader.
func (c *srtCaller) Stats() map[string]uint64 { return c.ts.Stats() }

// Loss implements LossCounter: the connection's counts (see LossCounter);
// ok is always true.
func (c *srtCaller) Loss() (lost, received uint64, ok bool) {
	return srtLoss(c.conn)
}

// srtLoss is conn's loss counts: PktRecvDrop and PktRecvUnique.
func srtLoss(conn srt.Conn) (lost, received uint64, ok bool) {
	var s srt.Statistics
	conn.Stats(&s)
	return s.Accumulated.PktRecvDrop, s.Accumulated.PktRecvUnique, true
}

// Close implements Reader.
func (c *srtCaller) Close() error {
	if err := c.ts.Close(); err != nil {
		return srtErr(c.rawURL, "close", err)
	}
	return nil
}

// srtListener accepts publishers for the reader's whole life, one at a time.
// A publisher that fails or leaves is retired and the next one is awaited,
// but for a mpegts.ProgramError: a publisher whose PAT lacks the input's
// program, at its start or later, fails the reader (R-D5), first publisher
// or not.
type srtListener struct {
	rawURL   string
	streamID string
	passcode string
	spec     Spec
	sel      selection // the program and PIDs of every publisher
	now      func() time.Time
	ln       srt.Listener
	cache    media.ConfigCache
	conns    chan srt.Conn // accepted publishers, at most one in flight
	done     chan struct{} // closed by Close
	acceptWG sync.WaitGroup
	closeMu  sync.Mutex // held for the whole of Close; taken before mu

	mu       sync.Mutex // guards the fields below
	busy     bool       // a publisher is accepted or being read
	closed   bool
	pending  srt.Conn // accepted, waiting for its PMT
	cur      *tsReader
	curConn  srt.Conn // cur's connection, for Loss
	kinds    []media.Kind
	doneStat map[string]uint64 // counters of finished publishers
	disc     bool              // a new publisher took over: report ErrDiscontinuity
}

func openSRTListener(ctx context.Context, rawURL, addr string, cfg srt.Config, p parsed, env Env) (Reader, error) {
	ln, err := srt.Listen("srt", addr, cfg)
	if err != nil {
		return nil, srtErr(rawURL, "listen", err)
	}
	l := &srtListener{
		rawURL: rawURL, streamID: cfg.StreamId, passcode: cfg.Passphrase, spec: p.spec, sel: p.selection(),
		now: env.now(), ln: ln,
		conns: make(chan srt.Conn, 1), done: make(chan struct{}), doneStat: map[string]uint64{},
	}
	l.acceptWG.Add(1)
	go l.acceptLoop()

	// The first publisher and its PMT, bounded by ctx.
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	cur, conn, err := l.nextPublisher(ctx)
	if !stop() {
		if err == nil {
			err = ctx.Err()
		}
		_ = l.Close()
	}
	if err != nil {
		_ = l.Close()
		return nil, err
	}
	l.setCur(cur, conn)
	l.mu.Lock()
	l.disc = false
	l.mu.Unlock()
	return l, nil
}

// acceptLoop answers connection requests until the listener closes.
func (l *srtListener) acceptLoop() {
	defer l.acceptWG.Done()
	for {
		req, err := l.ln.Accept2()
		if err != nil {
			return // closed, or the socket failed: Read sees done or waits for Close
		}
		l.mu.Lock()
		ok := !l.closed && !l.busy && (l.streamID == "" || req.StreamId() == l.streamID)
		if ok && l.passcode != "" && !req.IsEncrypted() {
			ok = false
		}
		if ok {
			l.busy = true
		}
		l.mu.Unlock()
		if !ok {
			req.Reject(srt.REJX_CONFLICT)
			continue
		}
		if req.IsEncrypted() {
			if err := req.SetPassphrase(l.passcode); err != nil {
				req.Reject(srt.REJ_BADSECRET)
				l.release()
				continue
			}
		}
		conn, err := req.Accept()
		if err != nil {
			l.release()
			continue
		}
		l.conns <- conn // busy was false, so the buffer is empty
	}
}

func (l *srtListener) release() {
	l.mu.Lock()
	l.busy = false
	l.mu.Unlock()
}

// nextPublisher waits for the next accepted publisher and reads up to its
// PMT. A publisher that fails before its PMT is dropped and the wait goes on,
// but for one whose PAT lacks the input's program: that fails the input
// (R-D5), since waiting would end in the start limit, without the reason.
func (l *srtListener) nextPublisher(ctx context.Context) (*tsReader, srt.Conn, error) {
	for {
		var conn srt.Conn
		select {
		case conn = <-l.conns:
		case <-l.done:
			return nil, nil, errSRTClosed
		case <-ctx.Done():
			return nil, nil, srtErr(l.rawURL, "accept", ctx.Err())
		}
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			_ = conn.Close()
			return nil, nil, errSRTClosed
		}
		l.pending = conn
		l.mu.Unlock()
		r, err := openTS(ctx, conn, l.now, l.spec, &l.cache, l.sel)
		l.mu.Lock()
		l.pending = nil
		closed := l.closed
		l.mu.Unlock()
		if err == nil {
			return r, conn, nil
		}
		l.release()
		if closed {
			return nil, nil, errSRTClosed
		}
		if ctx.Err() != nil || programAbsent(err) {
			return nil, nil, srtErr(l.rawURL, "open", err)
		}
	}
}

// programAbsent reports whether err says that the PAT lacks the input's
// program.
func programAbsent(err error) bool {
	var pe *mpegts.ProgramError
	return errors.As(err, &pe)
}

// errSRTClosed is returned by Read after Close.
var errSRTClosed = errors.New("ingest: srt: closed")

// setCur makes cur, read off conn, the current publisher, with a
// discontinuity before its first frame. When Close ran since nextPublisher
// returned it, nobody else will close cur: setCur closes it and reports
// false.
func (l *srtListener) setCur(cur *tsReader, conn srt.Conn) bool {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		_ = cur.Close()
		return false
	}
	l.cur, l.curConn = cur, conn
	l.kinds = cur.Kinds()
	l.disc = true
	l.mu.Unlock()
	return true
}

// Read implements Reader.
func (l *srtListener) Read() (Frame, error) {
	for {
		l.mu.Lock()
		cur, closed, disc := l.cur, l.closed, l.disc
		if disc && cur != nil {
			l.disc = false
		}
		l.mu.Unlock()
		if closed {
			return Frame{}, errSRTClosed
		}
		if cur == nil {
			next, conn, err := l.nextPublisher(context.Background())
			if err != nil {
				return Frame{}, err
			}
			if !l.setCur(next, conn) {
				return Frame{}, errSRTClosed
			}
			continue
		}
		if disc {
			return Frame{}, ErrDiscontinuity
		}
		f, err := cur.Read()
		if err == nil || errors.Is(err, ErrDiscontinuity) {
			return f, err
		}
		l.mu.Lock()
		closed = l.closed
		l.mu.Unlock()
		if closed {
			return Frame{}, errSRTClosed
		}
		if programAbsent(err) {
			// The publisher's PAT dropped the program: the input fails (R-D5).
			return Frame{}, srtErr(l.rawURL, "read", err)
		}
		// The publisher is gone: retire it and wait for the next.
		l.retire(cur)
	}
}

func (l *srtListener) retire(cur *tsReader) {
	l.mu.Lock()
	retireStats(l.doneStat, cur.Stats())
	l.cur, l.curConn = nil, nil
	l.busy = false
	l.mu.Unlock()
	_ = cur.Close()
}

// Kinds implements Reader.
func (l *srtListener) Kinds() []media.Kind {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cur != nil {
		return l.cur.Kinds()
	}
	return slices.Clone(l.kinds)
}

// Spec implements Reader.
func (l *srtListener) Spec() Spec { return l.spec }

// Loss implements LossCounter: the current publisher's connection's counts
// (see LossCounter), which start at zero with each publisher; ok is false
// while there is none. The connection is asked outside l.mu.
func (l *srtListener) Loss() (lost, received uint64, ok bool) {
	l.mu.Lock()
	conn := l.curConn
	l.mu.Unlock()
	if conn == nil {
		return 0, 0, false
	}
	return srtLoss(conn)
}

// Stats implements Reader. The counters are summed over the publishers;
// pids_absent is the current publisher's alone, and absent while there is
// none.
func (l *srtListener) Stats() map[string]uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]uint64, len(l.doneStat))
	for k, v := range l.doneStat {
		out[k] = v
	}
	if l.cur != nil {
		for k, v := range l.cur.Stats() {
			out[k] += v
		}
	}
	return out
}

// Close implements Reader.
func (l *srtListener) Close() error {
	// A Close during another waits until the socket is closed.
	l.closeMu.Lock()
	defer l.closeMu.Unlock()
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	close(l.done)
	cur, pending := l.cur, l.pending
	l.mu.Unlock()
	l.ln.Close()
	if cur != nil {
		_ = cur.Close()
	}
	if pending != nil {
		_ = pending.Close()
	}
	l.acceptWG.Wait()
	// A publisher accepted but not yet claimed.
	select {
	case c := <-l.conns:
		_ = c.Close()
	default:
	}
	return nil
}
