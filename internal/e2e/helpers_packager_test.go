package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/clock"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/httpts"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// The packager on a fake clock: steps, feeds, the HTTP server of a run
// and its playlists.

// packT0 is the fake wallclock every epoch is anchored at.
var packT0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

const (
	packWindow = 100     // holds every segment of every fixture
	bigQueue   = 1 << 16 // holds a whole clip
)

// fakeClock is a settable wallclock safe for concurrent use.
type fakeClock struct{ ns atomic.Int64 }

func newFakeClock(t time.Time) *fakeClock {
	c := &fakeClock{}
	c.Set(t)
	return c
}

func (c *fakeClock) Now() time.Time { return time.Unix(0, c.ns.Load()).UTC() }

func (c *fakeClock) Set(t time.Time) { c.ns.Store(t.UnixNano()) }

// feed writes one stream into a hub and returns at its end; it does not
// close the hub.
type feed func(ctx context.Context, h *hub.Hub) error

// pipelineFeed runs the unpaced pipeline over data, anchored on now.
func pipelineFeed(data []byte, now func() time.Time) feed {
	return func(ctx context.Context, h *hub.Hub) error {
		// A failed input would be retried without end: return its error.
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		var failed error
		err := pipeline.New(h, pipeline.Options{
			Inputs: []string{"mem"},
			Open: func(context.Context, string) (ingest.Reader, error) {
				return ingest.NewTSReader(io.NopCloser(bytes.NewReader(data)), now)
			},
			Parse:    ingest.ParseDev,
			EndOnEOF: true,
			Now:      now,
			OnEvent: func(ev pipeline.Event) {
				if ev.Kind == pipeline.EventFailed && failed == nil {
					failed = ev.Err
					cancel()
				}
			},
		}).Run(ctx)
		if failed != nil {
			return failed
		}
		return err
	}
}

// step is one frame of Clock output and the anchors to record before it.
type step struct {
	anchors []media.Anchor
	f       media.Frame
}

// clockSteps runs a fixture through demux and a Clock whose wallclock is
// now, recording each epoch's anchor before its first frame, as the
// pipeline does.
func clockSteps(t *testing.T, name string, now func() time.Time) []step {
	t.Helper()
	return dataSteps(t, fixtureBytes(t, name), now)
}

// dataSteps is clockSteps over the MPEG-TS bytes data.
func dataSteps(t *testing.T, data []byte, now func() time.Time) []step {
	t.Helper()
	d, err := ts.NewDemuxer(bytes.NewReader(data))
	require.NoError(t, err)
	c := clock.New(clock.Options{Kinds: d.TrackKinds(), Now: now})
	var out []step
	var anchored uint32
	add := func(frames []media.Frame) {
		for _, f := range frames {
			s := step{f: f}
			if f.Epoch > anchored {
				for _, e := range c.Epochs() {
					if e.ID > anchored {
						s.anchors = append(s.anchors, media.Anchor{Epoch: e.ID, Start: e.Start, Wall: e.Wall})
						anchored = e.ID
					}
				}
			}
			out = append(out, s)
		}
	}
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		add(c.Push(f))
	}
	add(c.Flush())
	return out
}

// write records the step's anchors, then writes its frame.
func (s step) write(h *hub.Hub) {
	for _, a := range s.anchors {
		h.SetAnchor(a)
	}
	h.Write(s.f)
}

func stepsFeed(steps []step) feed {
	return func(ctx context.Context, h *hub.Hub) error {
		for _, s := range steps {
			if err := ctx.Err(); err != nil {
				return err
			}
			s.write(h)
		}
		return nil
	}
}

// packFeed packages a feed with a whole-clip packager subscriber running
// concurrently with the writes. It returns the packager and every frame
// written to the hub.
func packFeed(t *testing.T, fd feed, now func() time.Time) (*live.Packager, []media.Frame) {
	t.Helper()
	h := hub.New(hub.Options{})
	sub := h.Subscribe("packager", bigQueue)
	tap := h.Subscribe("tap", bigQueue)
	p := live.NewPackager(h, live.Options{Window: packWindow, Now: now})
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Run(context.Background(), sub)
	}()
	require.NoError(t, fd(context.Background(), h))
	h.Close()
	<-done
	var written []media.Frame
	for dl := range tap.C() {
		require.Zero(t, dl.Lost)
		written = append(written, dl.Frame)
	}
	require.Zero(t, p.Errors())
	require.Zero(t, p.FallbackAnchors())
	return p, written
}

// advance moves clk to the wall where the window's last media ends plus
// one second, so every segment is listed.
func advance(t *testing.T, p *live.Packager, clk *fakeClock) time.Duration {
	t.Helper()
	s := p.Snapshot()
	require.NotEmpty(t, s.Segments)
	var end time.Time
	for _, seg := range s.Segments {
		e, ok := s.Epoch(seg.Epoch)
		require.True(t, ok)
		if w := e.WallAt(seg.End); w.After(end) {
			end = w
		}
	}
	content := end.Sub(packT0)
	clk.Set(end.Add(time.Second))
	s = p.Snapshot()
	require.Len(t, s.Segments, s.Listed, "every segment is listed")
	return content
}

// serve serves p and, for stream.ts, a fresh hub per request: a goroutine
// waits until the handler has subscribed, writes fd into the hub and closes
// it. It returns the stream's base URL.
func serve(t *testing.T, p *live.Packager, fd feed) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
	hubLookup := func(name string) (*hub.Hub, bool) {
		if name != "s" {
			return nil, false
		}
		h := hub.New(hub.Options{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer h.Close()
			for len(h.Stats()) == 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Millisecond):
				}
			}
			if err := fd(ctx, h); err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("http-ts feed: %v", err)
			}
		}()
		return h, true
	}
	mux := http.NewServeMux()
	mux.Handle("GET /live/{stream}/stream.ts", httpts.Handler(hubLookup, 0))
	mux.Handle("/live/", live.Handler(func(name string) (*live.Packager, bool) { return p, name == "s" }))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/live/s/"
}

var formats = []string{"hls-ts", "hls-fmp4", "dash", "http-ts"}

// readAll reads the four outputs back and checks that none has a violation.
func readAll(t *testing.T, base string) map[string]conform.Capture {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	once := conform.ReadOptions{Once: true}
	out := map[string]conform.Capture{}
	for _, f := range formats {
		var (
			c   conform.Capture
			err error
		)
		start := time.Now()
		switch f {
		case "hls-ts":
			c, err = conform.ReadHLS(ctx, base+"hls/index.m3u8", once)
		case "hls-fmp4":
			c, err = conform.ReadHLS(ctx, base+"cmaf/master.m3u8", conform.ReadOptions{Once: true, AlignedSequences: true})
		case "dash":
			c, err = conform.ReadDASH(ctx, base+"cmaf/index.mpd", once)
		case "http-ts":
			c, err = conform.ReadTS(ctx, base+"stream.ts", conform.ReadOptions{})
		}
		require.NoError(t, err, f)
		assert.Empty(t, c.Violations, f)
		assert.NotEmpty(t, c.Frames, f)
		t.Logf("%-8s %4d frames in %v; per epoch/kind %s; violations %v",
			f, len(c.Frames), time.Since(start).Round(time.Millisecond), kindCounts(c.Frames), c.Violations)
		out[f] = c
	}
	return out
}

// epochKind names one kind of track within one epoch.
type epochKind struct {
	epoch uint32
	kind  media.Kind
}

type kindMap map[epochKind]int

func (m kindMap) String() string {
	keys := make([]epochKind, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].epoch != keys[j].epoch {
			return keys[i].epoch < keys[j].epoch
		}
		return keys[i].kind < keys[j].kind
	})
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("e%d/%v=%d", k.epoch, k.kind, m[k]))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

// kindCounts counts frames per epoch and kind.
func kindCounts(frames []media.Frame) kindMap {
	out := kindMap{}
	for _, f := range frames {
		out[epochKind{f.Epoch, f.Kind()}]++
	}
	return out
}

// flat counts frames per kind, every epoch as epoch 1.
func flat(m kindMap) kindMap {
	out := kindMap{}
	for k, n := range m {
		out[epochKind{1, k.kind}] += n
	}
	return out
}

// assertComplete checks that each output carries every frame written: HLS
// and DASH per epoch (their epochs follow the packager's), HTTP-TS per kind.
func assertComplete(t *testing.T, caps map[string]conform.Capture, written []media.Frame) {
	t.Helper()
	want := kindCounts(written)
	for _, f := range formats {
		got := kindCounts(caps[f].Frames)
		if f == "http-ts" {
			assert.Equal(t, flat(want), got, f)
		} else {
			assert.Equal(t, want, got, f)
		}
	}
}

// pipelineScenario packages and serves a pipeline run over data, then reads
// every output back.
func pipelineScenario(t *testing.T, data []byte) (*live.Packager, string, map[string]conform.Capture) {
	t.Helper()
	start := time.Now()
	clk := newFakeClock(packT0)
	fd := pipelineFeed(data, clk.Now)
	p, written := packFeed(t, fd, clk.Now)
	content := advance(t, p, clk)
	t.Logf("written %d frames %s, content %v, %d segments, %d epochs",
		len(written), kindCounts(written), content, len(p.Snapshot().Segments), len(p.Snapshot().Epochs))
	base := serve(t, p, fd)
	caps := readAll(t, base)
	assertComplete(t, caps, written)
	t.Logf("scenario took %v", time.Since(start).Round(time.Millisecond))
	return p, base, caps
}

func get(t *testing.T, u string) []byte {
	t.Helper()
	resp, err := http.Get(u) //nolint:noctx // test against a local server
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode, u)
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return b
}

func mediaPlaylist(t *testing.T, u string) hls.MediaPlaylist {
	t.Helper()
	pl, err := hls.ParseMedia(get(t, u))
	require.NoError(t, err)
	return pl
}

// cmafPlaylists returns the URLs of the fMP4 media playlists the master
// lists: variants first, then renditions.
func cmafPlaylists(t *testing.T, base string) []string {
	t.Helper()
	m, err := hls.ParseMultivariant(get(t, base+"cmaf/master.m3u8"))
	require.NoError(t, err)
	var out []string
	for _, v := range m.Variants {
		out = append(out, base+"cmaf/"+v.URI)
	}
	for _, r := range m.Renditions {
		if r.URI != "" {
			out = append(out, base+"cmaf/"+r.URI)
		}
	}
	require.NotEmpty(t, out)
	return out
}

func discontinuities(pl hls.MediaPlaylist) int {
	n := 0
	for _, s := range pl.Segments {
		if s.Discontinuity {
			n++
		}
	}
	return n
}

func mpd(t *testing.T, base string) dash.MPD {
	t.Helper()
	m, err := dash.Parse(get(t, base+"cmaf/index.mpd"))
	require.NoError(t, err)
	return m
}
