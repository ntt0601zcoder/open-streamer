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

	"github.com/ntt0601zcoder/open-streamer/internal/media"
)

// errClosed is returned by Read after Close.
var errClosed = errors.New("ingest: file: closed")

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
	id   string // the input as the messages show it: the path, or the redacted URL
	loop bool
	spec Spec
	// open opens the file for a new pass; the opener shares cache.
	open func(ctx context.Context) (pass, error)
	// wrap, when set, wraps the errors of a pass's Read.
	wrap func(error) error
	// floor, when set, bounds the rate of the passes (VOD inputs).
	floor *passFloor

	cache  media.ConfigCache
	frames int // frames of the current pass; Read goroutine only

	mu     sync.Mutex // guards the fields below
	cur    pass
	kinds  []media.Kind // of the latest pass, kept between passes
	closed bool
	done   map[string]uint64 // counters of finished passes
	passes uint64
}

func openFile(ctx context.Context, p parsed, env Env) (Reader, error) {
	r := &loopReader{what: "file", id: p.path, loop: p.loop, spec: p.spec, done: map[string]uint64{}}
	path, now, sel := p.path, env.now(), p.selection()
	r.open = func(ctx context.Context) (pass, error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("ingest: file: open: %w", err)
		}
		cur, err := openTS(ctx, f, now, r.spec, &r.cache, sel)
		if err != nil {
			return nil, fmt.Errorf("ingest: file: open %s: %w", path, err)
		}
		return cur, nil
	}
	if err := r.openPass(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

// openPass opens the file for a new pass.
func (r *loopReader) openPass(ctx context.Context) error {
	cur, err := r.open(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		_ = cur.Close()
		return errClosed
	}
	r.cur = cur
	r.kinds = cur.Kinds()
	r.frames = 0
	r.passes++
	if r.floor != nil {
		r.floor.begin()
	}
	return nil
}

// Read implements Reader.
func (r *loopReader) Read() (Frame, error) {
	r.mu.Lock()
	cur, closed := r.cur, r.closed
	r.mu.Unlock()
	if closed {
		return Frame{}, errClosed
	}
	if cur == nil {
		if err := r.openPass(context.Background()); err != nil {
			return Frame{}, err
		}
		return r.Read()
	}
	f, err := cur.Read()
	switch {
	case err == nil:
		r.frames++
		if r.floor != nil && !r.floor.hold(r.frames, f.DTS) {
			return Frame{}, errClosed
		}
		return f, nil
	case errors.Is(err, ErrDiscontinuity):
		return Frame{}, err
	case errors.Is(err, io.EOF) && r.loop:
		return Frame{}, r.endPass(cur)
	case errors.Is(err, io.EOF):
		return Frame{}, io.EOF
	}
	r.mu.Lock()
	closed = r.closed
	r.mu.Unlock()
	if closed {
		return Frame{}, errClosed
	}
	if r.wrap != nil {
		return Frame{}, r.wrap(err)
	}
	return Frame{}, err
}

// endPass retires the finished pass of a looping file: ErrDiscontinuity so
// the next pass starts a new timeline, or an error when the pass held no
// frame, which would otherwise loop without end.
func (r *loopReader) endPass(cur pass) error {
	r.mu.Lock()
	retireStats(r.done, cur.Stats())
	r.cur = nil
	r.mu.Unlock()
	_ = cur.Close()
	if r.frames == 0 {
		return fmt.Errorf("ingest: %s: loop %s: pass produced no frame", r.what, r.id)
	}
	if r.floor != nil && !r.floor.end(r.frames) {
		return errClosed
	}
	return ErrDiscontinuity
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

// Close implements Reader.
func (r *loopReader) Close() error {
	r.mu.Lock()
	r.closed = true
	cur := r.cur
	r.mu.Unlock()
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
// one DTS, a zero stts delta throughout) would otherwise be read, and looped,
// as fast as the disk serves it.
const (
	// passFrameSpacing is the least wall time a frame costs that its DTS
	// does not cover: at most 1000 such frames a second.
	passFrameSpacing = time.Millisecond
	// passBurst is the spacing a pass may run ahead of its bound.
	passBurst = 32 * time.Millisecond
	// passMinWall is the least wall time a pass's DTS must cover or the
	// pass waits out at its end: at most 10 passes a second.
	passMinWall = 100 * time.Millisecond
)

// passFloor bounds the rate of a loopReader's passes in real time: frame n
// of a pass is not returned before the pass's start + n × passFrameSpacing −
// passBurst − the DTS advance of the pass so far, and the pass does not end
// before its start + max(that bound, passMinWall) − its DTS advance. A file
// whose DTS advances never waits, even when read unpaced; one whose DTS does
// not is read at 1000 frames and 10 passes a second at most. It runs on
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

// begin starts a pass.
func (p *passFloor) begin() {
	p.start, p.seen = p.wall(), false
}

// advance returns the DTS advance of the pass so far.
func (p *passFloor) advance() time.Duration {
	return media.ToDuration(p.hi - p.first)
}

// hold waits until frame n (from 1) of the pass, of DTS dts, may be
// returned; false when the reader was closed meanwhile.
func (p *passFloor) hold(n int, dts int64) bool {
	if !p.seen {
		p.first, p.hi, p.seen = dts, dts, true
	}
	p.hi = max(p.hi, dts)
	return p.until(time.Duration(n)*passFrameSpacing - passBurst - p.advance())
}

// end waits until a pass of n frames may end; false when the reader was
// closed meanwhile.
func (p *passFloor) end(n int) bool {
	bound := max(time.Duration(n)*passFrameSpacing-passBurst, passMinWall)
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
