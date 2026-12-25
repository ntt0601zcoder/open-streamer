package ingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// errClosed is what Read returns after Close, behind the reader's prefix
// (loopReader.closedErr): "ingest: file: closed", "ingest: vod: closed".
var errClosed = errors.New("closed")

// errIdle is returned by a pass's Read when its file gave no frame in the
// steps allowed (fmp4.ErrIdle, passIdleSteps); the next Read goes on.
var errIdle = errors.New("ingest: no frame in the steps allowed")

// pass is one read of a file from its start; tsReader and mp4Pass are passes.
type pass interface {
	Read() (Frame, error) // io.EOF at the pass's end
	Kinds() []media.Kind
	Stats() map[string]uint64
	Close() error
}

// loopReader reads a file in passes, once or in a loop. Each pass has its
// own demuxer and timestamp state, since a loop jumps back; the config cache
// is shared, so the passes of an unchanged file hand out the same Config
// pointers.
type loopReader struct {
	what string // the messages' prefix: "file" or "vod"
	id   string // the input as the messages show it: the redacted URL, "" for a file (no host path)
	loop bool
	spec Spec
	// open opens the file for a new pass; the opener shares cache.
	open func(ctx context.Context) (pass, error)
	// wrap, when set, wraps the errors of a pass's Read.
	wrap func(error) error
	// floor, when set, bounds the rate of the passes (VOD inputs).
	floor *passFloor

	cache media.ConfigCache
	// The current pass, on the Read goroutine only: its frames, its steps
	// without a frame (errIdle), and the bytes it read from its file, as
	// open counts them (nil: not counted).
	frames int
	idle   int
	read   func() uint64

	mu     sync.Mutex // guards the fields below
	cur    pass
	kinds  []media.Kind // of the latest pass, kept between passes
	closed bool
	done   map[string]uint64 // counters of finished passes
	passes uint64
	// The context the passes after the first open with, which Close
	// cancels: an open that scans a file (a .ts without a PMT) ends then.
	passCtx    context.Context
	cancelPass context.CancelFunc
}

// openFile opens a local file input (ParseDev's forms). No error it or its
// reader returns shows the file's path (hidePaths): osdev prints them.
func openFile(ctx context.Context, p parsed, env Env) (Reader, error) {
	r := &loopReader{
		what: "file", loop: p.loop, spec: p.spec, done: map[string]uint64{},
		wrap: hidePaths,
	}
	path, now, sel := p.path, env.now(), p.selection()
	r.open = func(ctx context.Context) (pass, error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("ingest: file: open: %w", hidePaths(err))
		}
		cur, err := openTS(ctx, f, now, r.spec, &r.cache, sel)
		if err != nil {
			return nil, fmt.Errorf("ingest: file: open: %w", hidePaths(err))
		}
		return cur, nil
	}
	if err := r.openPass(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

// pathlessError is an error whose text names "the file" in place of each
// host path its tree carries; errors.Is and errors.As still see the cause.
type pathlessError struct {
	err  error
	text string
}

func (e *pathlessError) Error() string { return e.text }
func (e *pathlessError) Unwrap() error { return e.err }

// hidePaths returns err with the paths of its *fs.PathError (and
// *os.LinkError, *exec.Error) values replaced by "the file" in its text.
func hidePaths(err error) error {
	paths := logging.PathsOf(err)
	if len(paths) == 0 {
		return err
	}
	return &pathlessError{err: err, text: logging.ReplacePaths(err.Error(), paths, "the file")}
}

// closedErr is errClosed behind the reader's prefix.
func (r *loopReader) closedErr() error {
	return fmt.Errorf("ingest: %s: %w", r.what, errClosed)
}

// isClosed reports whether Close was called.
func (r *loopReader) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

// passContext returns the context a pass after the first opens with:
// cancelled by Close, and already when the reader is closed.
func (r *loopReader) passContext() context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.passCtx == nil {
		r.passCtx, r.cancelPass = context.WithCancel(context.Background())
		if r.closed {
			r.cancelPass()
		}
	}
	return r.passCtx
}

// openPass opens the file for a new pass. The floor's clock starts before
// the open, which reads the file too.
func (r *loopReader) openPass(ctx context.Context) error {
	if r.floor != nil {
		r.floor.begin()
	}
	cur, err := r.open(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		_ = cur.Close()
		return r.closedErr()
	}
	r.cur = cur
	r.kinds = cur.Kinds()
	r.frames, r.idle = 0, 0
	r.passes++
	return nil
}

// bytes returns the bytes the current pass read from its file, 0 when they
// are not counted.
func (r *loopReader) bytes() uint64 {
	if r.read == nil {
		return 0
	}
	return r.read()
}

// Read implements Reader.
func (r *loopReader) Read() (Frame, error) {
	for {
		r.mu.Lock()
		cur, closed := r.cur, r.closed
		r.mu.Unlock()
		if closed {
			return Frame{}, r.closedErr()
		}
		if cur == nil {
			if err := r.openPass(r.passContext()); err != nil {
				if r.isClosed() {
					return Frame{}, r.closedErr()
				}
				return Frame{}, err
			}
			continue
		}
		f, err := cur.Read()
		switch {
		case err == nil:
			r.frames++
			if r.floor != nil {
				r.floor.frame(f.DTS)
				if !r.floor.hold(r.frames+r.idle, r.bytes()) {
					return Frame{}, r.closedErr()
				}
			}
			return f, nil
		case errors.Is(err, errIdle):
			// Steps without a frame cost wall time as frames do.
			r.idle += passIdleSteps
			if r.floor != nil && !r.floor.hold(r.frames+r.idle, r.bytes()) {
				return Frame{}, r.closedErr()
			}
			continue
		case errors.Is(err, ErrDiscontinuity):
			return Frame{}, err
		case errors.Is(err, io.EOF) && r.loop:
			return Frame{}, r.endPass(cur)
		case errors.Is(err, io.EOF):
			return Frame{}, io.EOF
		}
		if r.isClosed() {
			return Frame{}, r.closedErr()
		}
		if r.wrap != nil {
			return Frame{}, r.wrap(err)
		}
		return Frame{}, err
	}
}

// endPass retires the finished pass of a looping file: ErrLoop, an
// ErrDiscontinuity, so the next pass starts a new timeline, or an error when
// the pass held no frame, which would otherwise loop without end.
func (r *loopReader) endPass(cur pass) error {
	r.mu.Lock()
	retireStats(r.done, cur.Stats())
	r.cur = nil
	r.mu.Unlock()
	_ = cur.Close()
	if r.frames == 0 {
		if r.id == "" {
			return fmt.Errorf("ingest: %s: loop: pass produced no frame", r.what)
		}
		return fmt.Errorf("ingest: %s: loop %s: pass produced no frame", r.what, r.id)
	}
	if r.floor != nil && !r.floor.end(r.frames+r.idle, r.bytes()) {
		return r.closedErr()
	}
	return ErrLoop
}

// Kinds implements Reader.
func (r *loopReader) Kinds() []media.Kind {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur != nil {
		r.kinds = r.cur.Kinds()
	}
	return slices.Clone(r.kinds)
}

// Spec implements Reader.
func (r *loopReader) Spec() Spec { return r.spec }

// Stats implements Reader. The counters are summed over the passes;
// pids_absent is the current pass's alone, and absent between two passes.
func (r *loopReader) Stats() map[string]uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]uint64, len(r.done)+1)
	for k, v := range r.done {
		out[k] = v
	}
	if r.cur != nil {
		for k, v := range r.cur.Stats() {
			out[k] += v
		}
	}
	out["passes"] = r.passes
	return out
}

// Close implements Reader. It ends a wait of the floor and the open of a
// later pass.
func (r *loopReader) Close() error {
	r.mu.Lock()
	r.closed = true
	cur, cancel := r.cur, r.cancelPass
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if r.floor != nil {
		r.floor.stop()
	}
	if cur == nil {
		return nil
	}
	return cur.Close() //nolint:wrapcheck // a pass's Close error carries its own prefix.
}

// The bounds of a VOD input's passes. A paced pipeline releases a pass's
// frames by their DTS, so a file whose DTS barely advances (every frame at
// one DTS, a zero stts delta throughout), or whose samples give no frame,
// would otherwise be read, and looped, as fast as the disk serves it.
const (
	// passFrameSpacing is the least wall time a frame, or a step of the
	// file that gave none, costs that its DTS does not cover: at most 1000
	// such a second.
	passFrameSpacing = time.Millisecond
	// passByteRate is the rate, in bytes a second, at which a pass may read
	// the bytes its DTS does not cover: 128 MiB, about 1 Gbit/s, above the
	// bitrate of any stream, so a file whose DTS advances never waits on it.
	passByteRate = 128 << 20
	// passIdleSteps is how many steps without a frame an MP4 pass takes
	// before it hands back to the floor (fmp4.FileOptions.IdleSteps).
	passIdleSteps = 64
	// passBurst is the spacing a pass may run ahead of its bound.
	passBurst = 32 * time.Millisecond
	// passMinWall is the least wall time a pass's DTS must cover or the
	// pass waits out at its end: at most 10 passes a second.
	passMinWall = 100 * time.Millisecond
)

// passFloor bounds the rate of a loopReader's passes in real time. The
// work of a pass so far is n units, its frames and its steps without a
// frame, and b bytes read from its file; it costs n × passFrameSpacing +
// b / passByteRate. Frame n of a pass is not returned, nor is the next step
// taken after a run of steps without a frame, before the pass's start +
// that cost − passBurst − the DTS advance of the pass so far; and the pass
// does not end before its start + max(that bound, passMinWall) − its DTS
// advance. The pass starts before its file is opened. A file whose DTS
// advances never waits, even when read unpaced; one whose DTS does not is
// read at 1000 units, 128 MiB and 10 passes a second at most. It runs on
// the real clock (wall), never Env.Now, which a test may hold still.
type passFloor struct {
	wall func() time.Time
	// wait waits d or until quit is closed; false when quit was closed.
	wait func(quit <-chan struct{}, d time.Duration) bool

	quit     chan struct{}
	quitOnce sync.Once

	// The current pass, on the Read goroutine only.
	start     time.Time
	seen      bool
	first, hi int64 // the pass's first and largest DTS
}

func newPassFloor() *passFloor {
	return &passFloor{wall: time.Now, wait: waitOrQuit, quit: make(chan struct{})}
}

// waitOrQuit waits d, or until quit is closed (false).
func waitOrQuit(quit <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-quit:
		return false
	case <-t.C:
		return true
	}
}

// begin starts a pass: no DTS advance until its first frame.
func (p *passFloor) begin() {
	p.start, p.seen, p.first, p.hi = p.wall(), false, 0, 0
}

// advance returns the DTS advance of the pass so far.
func (p *passFloor) advance() time.Duration {
	return media.ToDuration(p.hi - p.first)
}

// frame records the DTS of a frame of the pass.
func (p *passFloor) frame(dts int64) {
	if !p.seen {
		p.first, p.hi, p.seen = dts, dts, true
	}
	p.hi = max(p.hi, dts)
}

// cost is the wall time n units and b bytes of a pass's work cost.
func cost(n int, b uint64) time.Duration {
	// 1<<62 ns is above any real bound, and the sum stays in range.
	bytes := min(float64(b)/passByteRate*float64(time.Second), 1<<62)
	return time.Duration(n)*passFrameSpacing + time.Duration(bytes)
}

// hold waits until the pass may go on after n units (from 1) and b bytes
// of work; false when the reader was closed meanwhile.
func (p *passFloor) hold(n int, b uint64) bool {
	return p.until(cost(n, b) - passBurst - p.advance())
}

// end waits until a pass of n units and b bytes may end; false when the
// reader was closed meanwhile.
func (p *passFloor) end(n int, b uint64) bool {
	bound := max(cost(n, b)-passBurst, passMinWall)
	return p.until(bound - p.advance())
}

// until waits until the pass's start + d.
func (p *passFloor) until(d time.Duration) bool {
	if w := p.start.Add(d).Sub(p.wall()); w > 0 {
		return p.wait(p.quit, w)
	}
	select {
	case <-p.quit:
		return false
	default:
		return true
	}
}

// stop ends every wait, now and later.
func (p *passFloor) stop() {
	p.quitOnce.Do(func() { close(p.quit) })
}
