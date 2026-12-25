package stream

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// gopReader delivers the fixture's first GOP, then blocks until it is
// closed.
type gopReader struct {
	frames []media.Frame
	kinds  []media.Kind
	n      int // Read goroutine only
	closed chan struct{}
	once   sync.Once
}

func (r *gopReader) Read() (ingest.Frame, error) {
	if r.n < len(r.frames) {
		f := r.frames[r.n]
		r.n++
		return ingest.Frame{Frame: f, Arrival: time.Now()}, nil
	}
	<-r.closed
	return ingest.Frame{}, errScriptClosed
}

func (r *gopReader) Kinds() []media.Kind      { return r.kinds }
func (r *gopReader) Spec() ingest.Spec        { return ingest.Spec{} }
func (r *gopReader) Stats() map[string]uint64 { return nil }
func (r *gopReader) Close() error {
	r.once.Do(func() { close(r.closed) })
	return nil
}

// firstGOP returns the fixture's frames up to its second video key frame.
func firstGOP(tb testing.TB) ([]media.Frame, []media.Kind) {
	tb.Helper()
	frames, kinds, _ := fixtureFrames(tb)
	keys := 0
	for i, f := range frames {
		if f.Track >= len(kinds) || kinds[f.Track] != media.KindVideo || !f.Key {
			continue
		}
		if keys++; keys == 2 {
			return frames[:i], kinds
		}
	}
	return frames, kinds
}

// BenchmarkManagerStatuses measures Status of 1000 running streams, each
// fed one GOP: one op is a Status of every stream.
func BenchmarkManagerStatuses(b *testing.B) {
	const streams = 1000
	gop, kinds := firstGOP(b)
	open := func(context.Context, string) (ingest.Reader, error) {
		return &gopReader{frames: gop, kinds: kinds, closed: make(chan struct{})}, nil
	}
	m := NewManager(served(Env{Open: open}))
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		m.Run(ctx)
	}()
	b.Cleanup(func() {
		cancel()
		<-ran
	})
	names := make([]string, streams)
	specs := make([]spec.Stream, streams)
	for i := range specs {
		names[i] = "s" + strconv.Itoa(i)
		specs[i] = spec.Stream{
			Name:    names[i],
			Inputs:  []spec.Input{{URL: "http://source.test/" + names[i] + ".ts"}},
			Outputs: &spec.Outputs{HTTPTS: true},
		}
	}
	_, err := m.Replace(ctx, specs, nil)
	require.NoError(b, err)
	// Every stream has been running once: its hub has the GOP's tracks.
	seen := map[string]bool{}
	require.Eventually(b, func() bool {
		for _, name := range names {
			if seen[name] {
				continue
			}
			if st, ok := m.Status(name); ok && st.State == stateRunning {
				seen[name] = true
			}
		}
		return len(seen) == streams
	}, time.Minute, 10*time.Millisecond, "%d of %d streams ran", len(seen), streams)

	b.ReportAllocs()
	for b.Loop() {
		for _, name := range names {
			if _, ok := m.Status(name); !ok {
				b.Fatalf("no status of %s", name)
			}
		}
	}
}
