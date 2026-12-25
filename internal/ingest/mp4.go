package ingest

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
)

// mp4Source is the file an MP4 pass reads.
type mp4Source interface {
	io.ReaderAt
	io.Closer
}

// mp4Pass is one pass over an MP4, MOV or M4V file (R-V9): fmp4.File's
// frames, stamped with their arrival. The File hands out the Config
// pointers of the shared cache itself.
type mp4Pass struct {
	file  *fmp4.File // Read goroutine only
	src   mp4Source
	now   func() time.Time
	kinds []media.Kind

	mu    sync.Mutex // guards stats
	stats fmp4.FileStats

	closeOnce sync.Once
	closeErr  error
}

// openMP4 reads the movie box of src, of size bytes, and returns its pass;
// the pass owns src, and a failed open closes it. cache is shared with the
// input's other passes.
func openMP4(src mp4Source, size int64, now func() time.Time, cache *media.ConfigCache) (*mp4Pass, error) {
	f, err := fmp4.OpenFile(src, size, fmp4.FileOptions{Cache: cache, IdleSteps: passIdleSteps})
	if err != nil {
		_ = src.Close() // read only
		return nil, fmt.Errorf("ingest: mp4: %w", err)
	}
	return &mp4Pass{file: f, src: src, now: now, kinds: f.Kinds(), stats: f.Stats()}, nil
}

// Read implements pass. After passIdleSteps steps of the file without a
// frame it returns errIdle, so the floor sees that work.
func (p *mp4Pass) Read() (Frame, error) {
	mf, err := p.file.Next()
	p.mu.Lock()
	p.stats = p.file.Stats()
	p.mu.Unlock()
	if errors.Is(err, fmp4.ErrIdle) {
		return Frame{}, errIdle
	}
	if err != nil {
		return Frame{}, err //nolint:wrapcheck // io.EOF ends the pass; File's errors carry their prefix.
	}
	return Frame{Frame: mf, Arrival: p.now()}, nil
}

// Kinds implements pass.
func (p *mp4Pass) Kinds() []media.Kind { return slices.Clone(p.kinds) }

// Stats implements pass: the keys of an HLS fMP4 run, the ignored edits,
// and the frames of a fragmented file returned out of DTS order.
func (p *mp4Pass) Stats() map[string]uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.stats
	return map[string]uint64{
		"dropped_no_config":       s.DroppedNoConfig,
		"dropped_pts_before_dts":  s.DroppedPTSBeforeDTS,
		"decode_errors":           s.DecodeErrors,
		"dropped_empty":           s.DroppedEmpty,
		"clamped_overlaps":        s.ClampedOverlaps,
		"edits_ignored":           s.EditsIgnored,
		"fragment_order_overflow": s.FragmentOrderOverflow,
	}
}

// Close implements pass.
func (p *mp4Pass) Close() error {
	p.closeOnce.Do(func() { p.closeErr = p.src.Close() })
	if p.closeErr != nil {
		return fmt.Errorf("ingest: mp4: close: %w", p.closeErr)
	}
	return nil
}
