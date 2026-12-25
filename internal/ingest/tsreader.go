package ingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

// stampReader records when its last read returned data: the arrival of the
// bytes completing the frames that follow. It is used from the Read
// goroutine only.
type stampReader struct {
	rc      io.ReadCloser
	now     func() time.Time
	arrival time.Time
}

func (s *stampReader) Read(p []byte) (int, error) {
	n, err := s.rc.Read(p)
	if n > 0 {
		s.arrival = s.now()
	}
	return n, err //nolint:wrapcheck // io.Reader contract: errors pass through unwrapped.
}

// tsReader is a Reader over an MPEG-TS byte stream.
type tsReader struct {
	rc    io.ReadCloser
	src   *stampReader
	dmx   *ts.Demuxer
	spec  Spec
	cache *media.ConfigCache

	// Read goroutine only.
	gen     uint32 // PMT generation of the frames returned so far
	pending *Frame // the frame that followed a discontinuity

	closeOnce sync.Once
	closeErr  error

	listed bool // the input lists pids: Stats has pids_absent

	mu     sync.Mutex // guards the snapshots read by Stats and Kinds
	stats  ts.DemuxStats
	cc     uint64
	kinds  []media.Kind
	absent uint64 // listed pids the current PMT lacks
}

// statPIDsAbsent is the stat of a TS reader whose input lists pids: how many
// of them are no elementary stream of the program's current PMT (R-D7). It is
// a gauge of one demuxer, not a counter: a reader that outlives its demuxers
// (a looping file, an SRT listener, an HLS playlist) reports the current
// one's and never sums it.
const statPIDsAbsent = "pids_absent"

// set reports whether s selects anything: a program, or PIDs.
func (s selection) set() bool {
	return s.program != 0 || len(s.pids) > 0
}

// retireStats adds the counters of a reader that ended to done, the totals
// its owner keeps. The gauge pids_absent is left out: it ends with its
// reader.
func retireStats(done, stats map[string]uint64) {
	for k, v := range stats {
		if k != statPIDsAbsent {
			done[k] += v
		}
	}
}

// NewTSReader reads rc up to the first PMT and returns a Reader of its
// frames, which are in source time. It blocks until the first PMT; closing rc
// aborts it. The reader owns rc: Close closes it, and so does a failed
// NewTSReader. now stamps arrivals; nil means time.Now. It selects nothing:
// the first program of the PAT, and every stream of it.
func NewTSReader(rc io.ReadCloser, now func() time.Time) (Reader, error) {
	r, err := newTSReader(rc, now, Spec{}, &media.ConfigCache{}, nil, selection{})
	if err != nil {
		return nil, err
	}
	return r, nil
}

// newTSReader is NewTSReader with a spec, a config cache shared across
// readers, the timestamp decoder (nil: a private one, whose timeline starts
// at 0), and the program and PIDs to keep. A PAT without sel's program fails
// the open, or a later Read, with an error that wraps a *mpegts.ProgramError
// (R-D5).
func newTSReader(rc io.ReadCloser, now func() time.Time, spec Spec, cache *media.ConfigCache, dec *mpegts.TimeDecoder,
	sel selection,
) (*tsReader, error) {
	if now == nil {
		now = time.Now
	}
	src := &stampReader{rc: rc, now: now, arrival: now()}
	dmx, err := ts.NewDemuxerWithOptions(src, ts.DemuxOptions{
		Remap: true, Decoder: dec, Program: sel.program, PIDs: sel.pids,
	})
	if err != nil {
		_ = rc.Close()
		return nil, fmt.Errorf("ingest: ts reader: %w", err)
	}
	r := &tsReader{rc: rc, src: src, dmx: dmx, spec: spec, cache: cache, listed: len(sel.pids) > 0}
	r.snapshot()
	r.setKinds()
	return r, nil
}

// onceCloser closes its ReadCloser once. A Close that runs while the first
// is in progress waits for it, and every Close returns the first one's error.
type onceCloser struct {
	io.ReadCloser
	once sync.Once
	err  error
}

// Close implements io.Closer.
func (c *onceCloser) Close() error {
	c.once.Do(func() { c.err = c.ReadCloser.Close() })
	return c.err
}

// openTS is newTSReader with ctx bounding the wait for the first PMT: when
// ctx ends first, rc is closed, which fails the open. rc is closed once, so a
// failed open returns only after that close has finished: a socket's
// blocked Read returns before its descriptor is released, and its second
// Close returns at once.
func openTS(ctx context.Context, rc io.ReadCloser, now func() time.Time, spec Spec, cache *media.ConfigCache,
	sel selection,
) (*tsReader, error) {
	rc = &onceCloser{ReadCloser: rc}
	stop := context.AfterFunc(ctx, func() { _ = rc.Close() })
	r, err := newTSReader(rc, now, spec, cache, nil, sel)
	if !stop() {
		// ctx ended before stop: wait for its close of rc to finish.
		_ = rc.Close()
		if err == nil {
			return nil, fmt.Errorf("ingest: ts reader: %w", ctx.Err())
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%w: %w", err, ctx.Err())
		}
		return nil, err
	}
	return r, nil
}

// snapshot publishes the demuxer's counters for Stats; it copies values and
// allocates nothing.
func (r *tsReader) snapshot() {
	s, cc := r.dmx.Stats(), r.dmx.CCErrors()
	r.mu.Lock()
	r.stats, r.cc = s, cc
	r.mu.Unlock()
}

// setKinds publishes, for Kinds and Stats, what a PMT decides: the tracks,
// and how many of the listed PIDs the PMT lacks. Both are read here, on the
// goroutine that reads the demuxer, which is not safe for concurrent use. The
// listed PIDs a PMT lacks are the listed ones less the streams it keeps, so
// their number changes only with the kept streams, which is a new PMT
// generation: reading it at the open and at each generation misses no change.
func (r *tsReader) setKinds() {
	kinds := r.dmx.TrackKinds()
	var absent uint64
	if r.listed {
		absent = uint64(len(r.dmx.AbsentPIDs()))
	}
	r.mu.Lock()
	r.kinds, r.absent = kinds, absent
	r.mu.Unlock()
}

// Read implements Reader.
func (r *tsReader) Read() (Frame, error) {
	if r.pending != nil {
		f := *r.pending
		r.pending = nil
		return f, nil
	}
	mf, gen, err := r.dmx.ReadGen()
	r.snapshot()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return Frame{}, io.EOF
		}
		return Frame{}, fmt.Errorf("ingest: ts reader: read: %w", err)
	}
	broke := false
	for ; r.gen < gen; r.gen++ {
		r.setKinds()
		if slots := r.dmx.TakeRemapped(r.gen + 1); len(slots) > 0 {
			broke = true
			for _, i := range slots {
				r.cache.Reset(i)
			}
		}
	}
	mf.Config = r.cache.Stable(mf.Track, mf.Config)
	f := Frame{Frame: mf, Arrival: r.src.arrival}
	if broke {
		r.pending = &f
		return Frame{}, ErrDiscontinuity
	}
	return f, nil
}

// Kinds implements Reader.
func (r *tsReader) Kinds() []media.Kind {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.kinds)
}

// Spec implements Reader.
func (r *tsReader) Spec() Spec { return r.spec }

// Stats implements Reader. The key pids_absent is there, 0 included, only
// when the input lists pids.
func (r *tsReader) Stats() map[string]uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.stats
	out := map[string]uint64{
		"lost_frames":         s.LostFrames,
		"pmt_changes":         s.PMTChanges,
		"split_aus":           s.SplitAUs,
		"split_aus_poc":       s.SplitAUsPOC,
		"split_aus_reordered": s.SplitAUsReordered,
		"split_aus_no_room":   s.SplitAUsNoRoom,
		"continued":           s.Continued,
		"cc_errors":           r.cc,
		"decode_errors":       s.DecodeErrors,
		"dropped_no_config":   s.DroppedNoConfig,
	}
	if r.listed {
		out[statPIDsAbsent] = r.absent
	}
	return out
}

// Close implements Reader.
func (r *tsReader) Close() error {
	r.closeOnce.Do(func() { r.closeErr = r.rc.Close() })
	if r.closeErr != nil {
		return fmt.Errorf("ingest: ts reader: close: %w", r.closeErr)
	}
	return nil
}
