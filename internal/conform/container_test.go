package conform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/clock"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/httpts"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// fakeNow is a settable clock safe for concurrent use.
type fakeNow struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeNow) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeNow) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../../testdata/fixtures/" + name)
	require.NoError(t, err)
	return b
}

// runClip runs the unpaced pipeline over a fixture into h, anchors at t0.
func runClip(t *testing.T, h *hub.Hub, name string) {
	t.Helper()
	b := fixture(t, name)
	now := func() time.Time { return t0 }
	// A failed input would be retried without end: fail at once instead.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, pipeline.New(h, pipeline.Options{
		Inputs: []string{"mem"},
		Open: func(context.Context, string) (ingest.Reader, error) {
			return ingest.NewTSReader(io.NopCloser(bytes.NewReader(b)), now)
		},
		Parse:    ingest.ParseDev,
		EndOnEOF: true,
		Now:      now,
		OnEvent: func(ev pipeline.Event) {
			if ev.Kind == pipeline.EventFailed {
				t.Errorf("pipeline input failed: %v", ev.Err)
				cancel()
			}
		},
	}).Run(ctx))
}

// packClip packages a whole fixture; the packager clock is now.
func packClip(t *testing.T, name string, window int, now func() time.Time) *live.Packager {
	t.Helper()
	h := hub.New(hub.Options{})
	sub := h.Subscribe("pkg", 1<<16)
	runClip(t, h, name)
	h.Close()
	p := live.NewPackager(h, live.Options{Window: window, Now: now})
	p.Run(context.Background(), sub)
	return p
}

func farFuture() time.Time { return t0.Add(time.Hour) }

// serveLive serves a packager as stream "s", through wrap when non-nil.
func serveLive(t *testing.T, p *live.Packager, wrap func(http.Handler) http.Handler) string {
	t.Helper()
	h := live.Handler(func(name string) (*live.Packager, bool) { return p, name == "s" })
	if wrap != nil {
		h = wrap(h)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL + "/live/s/"
}

// rewrite returns a middleware that passes path's body through edit; n
// counts the requests to path, from 1.
func rewrite(path string, edit func(body []byte, n int) []byte) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		var mu sync.Mutex
		n := 0
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, path) {
				next.ServeHTTP(w, r)
				return
			}
			mu.Lock()
			n++
			k := n
			mu.Unlock()
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, r)
			for key, v := range rec.Header() {
				if key != "Content-Length" {
					w.Header()[key] = v
				}
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(edit(rec.Body.Bytes(), k))
		})
	}
}

// notFound answers 404 for path.
func notFound(path string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, path) {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// rules returns the distinct rule names of the violations, sorted.
func rules(vs []Violation) []string {
	var out []string
	for _, v := range vs {
		if !slices.Contains(out, v.Rule) {
			out = append(out, v.Rule)
		}
	}
	slices.Sort(out)
	return out
}

func once() ReadOptions { return ReadOptions{Once: true} }

func countKind(frames []media.Frame, k media.Kind) int {
	n := 0
	for _, f := range frames {
		if f.Kind() == k {
			n++
		}
	}
	return n
}

// readHTTPTS serves a fixture's pipeline output over HTTP-TS and reads it
// back to EOF.
func readHTTPTS(t *testing.T, name string) Capture {
	t.Helper()
	h := hub.New(hub.Options{})
	srv := httptest.NewServer(httpts.Handler(func(string) (*hub.Hub, bool) { return h, true }, 1<<16))
	t.Cleanup(srv.Close)
	type result struct {
		c   Capture
		err error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := ReadTS(context.Background(), srv.URL+"/live/s/stream.ts", ReadOptions{})
		ch <- result{c, err}
	}()
	require.Eventually(t, func() bool { return len(h.Stats()) > 0 }, 5*time.Second, time.Millisecond)
	runClip(t, h, name)
	h.Close()
	select {
	case r := <-ch:
		require.NoError(t, r.err)
		return r.c
	case <-time.After(10 * time.Second):
		t.Fatal("ReadTS did not finish")
		return Capture{}
	}
}

func TestReadPackagerOutputsClean(t *testing.T) {
	for _, name := range []string{
		"h264_aac.ts", "h264_aac_then_640.ts", "h264_aac_loop.ts", "h265_aac51.ts",
		"h264_aacmono_wrap.ts", "h264_aac_midgop.ts", "h264_640.ts",
	} {
		t.Run(name, func(t *testing.T) {
			p := packClip(t, name, 100, farFuture)
			snap := p.Snapshot()
			require.NotZero(t, snap.Listed)
			base := serveLive(t, p, nil)
			ctx := context.Background()
			var video int
			for _, seg := range snap.Segments {
				for _, part := range seg.Parts {
					if et, ok := epochTrack(snap, seg.Epoch, part.Track); ok && et.Config.Codec.Kind() == media.KindVideo {
						video += countFrames(t, part.Data, et.Init)
					}
				}
			}

			for _, tc := range []struct {
				name string
				read func() (Capture, error)
			}{
				{"hls-ts", func() (Capture, error) { return ReadHLS(ctx, base+"hls/index.m3u8", once()) }},
				{"hls-fmp4", func() (Capture, error) { return ReadHLS(ctx, base+"cmaf/master.m3u8", aligned()) }},
				{"dash", func() (Capture, error) { return ReadDASH(ctx, base+"cmaf/index.mpd", once()) }},
			} {
				c, err := tc.read()
				require.NoError(t, err, tc.name)
				assert.Empty(t, c.Violations, tc.name)
				assert.NotZero(t, countKind(c.Frames, media.KindAudio)+countKind(c.Frames, media.KindVideo), tc.name)
				if video > 0 {
					assert.Equal(t, video, countKind(c.Frames, media.KindVideo), tc.name)
				}
			}
			c := readHTTPTS(t, name)
			assert.Empty(t, c.Violations, "http-ts")
			assert.NotEmpty(t, c.Frames, "http-ts")
		})
	}
}

func epochTrack(s live.Snapshot, epoch uint32, track int) (live.EpochTrack, bool) {
	e, ok := s.Epoch(epoch)
	if !ok {
		return live.EpochTrack{}, false
	}
	return e.Track(track)
}

// countFrames counts the samples of a CMAF part.
func countFrames(t *testing.T, part, init []byte) int {
	t.Helper()
	in, err := parseInit(init)
	require.NoError(t, err)
	seg, err := parseSegment(part, in)
	require.NoError(t, err)
	return seg.samples
}

func TestReadMidEpoch(t *testing.T) {
	p := packClip(t, "h265_aac51.ts", 2, farFuture)
	snap := p.Snapshot()
	require.Len(t, snap.Segments, 2)
	require.NotZero(t, snap.Segments[0].Seq, "the capture starts after the epoch's first segment")
	require.False(t, snap.Segments[0].Discontinuity)
	require.Equal(t, media.CodecH265, snap.Epochs[0].Tracks[0].Config.Codec)
	base := serveLive(t, p, nil)
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		read func() (Capture, error)
	}{
		{"hls-ts", func() (Capture, error) { return ReadHLS(ctx, base+"hls/index.m3u8", once()) }},
		{"hls-fmp4", func() (Capture, error) { return ReadHLS(ctx, base+"cmaf/master.m3u8", aligned()) }},
		{"dash", func() (Capture, error) { return ReadDASH(ctx, base+"cmaf/index.mpd", once()) }},
	} {
		c, err := tc.read()
		require.NoError(t, err, tc.name)
		assert.Empty(t, c.Violations, tc.name)
		assert.NotZero(t, countKind(c.Frames, media.KindVideo), tc.name)
	}
}

// TestReadMidEpochStartRules shows the start rules still run on the epochs
// after a mid-epoch first one: the loop fixture's second epoch is checked.
func TestReadMidEpochStartRules(t *testing.T) {
	p := packClip(t, "h264_aac_loop.ts", 4, farFuture)
	snap := p.Snapshot()
	require.NotZero(t, snap.Segments[0].Seq)
	require.Len(t, snap.Epochs, 2)
	// Drop the first audio part of epoch 2, so the audio starts a segment
	// late in that epoch.
	var drop string
	for _, seg := range snap.Segments {
		if seg.Epoch == 2 {
			for _, part := range seg.Parts {
				if part.Track == 1 {
					drop = fmt.Sprintf("cmaf/1-%d.m4s", part.N)
				}
			}
			break
		}
	}
	require.NotEmpty(t, drop)
	base := serveLive(t, p, notFound(drop))
	c, err := ReadHLS(context.Background(), base+"cmaf/master.m3u8", once())
	require.NoError(t, err)
	assert.Equal(t, []string{RuleSegmentAvailable, RuleStartOffset}, rules(c.Violations))
}

// timedClip returns the frames of h264_aac.ts in stream time.
func timedClip(t *testing.T) []media.Frame {
	t.Helper()
	d, err := ts.NewDemuxer(bytes.NewReader(fixture(t, "h264_aac.ts")))
	require.NoError(t, err)
	c := clock.New(clock.Options{Kinds: d.TrackKinds()})
	var out []media.Frame
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		out = append(out, c.Push(f)...)
	}
	return append(out, c.Flush()...)
}

// files serves fixed bodies by path; missing paths are 404.
func files(t *testing.T, m map[string][]byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := m[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// fmp4Playlist hand-builds an HLS-fMP4 video playlist from the video frames
// of h264_aac.ts cut at the given frame indexes; extinf adjusts each
// segment's EXTINF in ticks.
func fmp4Playlist(t *testing.T, cuts []int, extinf map[int]int64) map[string][]byte {
	t.Helper()
	var video []media.Frame
	for _, f := range timedClip(t) {
		if f.Kind() == media.KindVideo {
			video = append(video, f)
		}
	}
	cfg := video[0].Config
	init, err := fmp4.Init(cfg)
	require.NoError(t, err)
	m := map[string][]byte{"/init.mp4": init}
	pl := hls.MediaPlaylist{Version: 7, TargetDuration: 4, Ended: true}
	for i := 0; i+1 < len(cuts); i++ {
		data, tm, err := fmp4.Segment(video[cuts[i]:cuts[i+1]], cfg, uint32(i+1))
		require.NoError(t, err)
		name := strconv.Itoa(i) + ".m4s"
		m["/"+name] = data
		pl.Segments = append(pl.Segments, hls.Segment{
			URI: name, Map: "init.mp4", Duration: media.ToDuration(int64(tm.Duration) + extinf[i]),
		})
	}
	m["/v.m3u8"] = pl.Encode()
	return m
}

// keyframes returns the indexes of the video keyframes of h264_aac.ts.
func keyframes(t *testing.T) []int {
	t.Helper()
	var out []int
	i := 0
	for _, f := range timedClip(t) {
		if f.Kind() != media.KindVideo {
			continue
		}
		if f.Key {
			out = append(out, i)
		}
		i++
	}
	return out
}

func TestReadSegmentStartsOnPFrame(t *testing.T) {
	keys := keyframes(t)
	require.GreaterOrEqual(t, len(keys), 3)
	good := fmp4Playlist(t, []int{0, keys[1], keys[2]}, nil)
	c, err := ReadHLS(context.Background(), files(t, good)+"/v.m3u8", once())
	require.NoError(t, err)
	assert.Empty(t, c.Violations)

	bad := fmp4Playlist(t, []int{0, keys[1] + 3, keys[2]}, nil)
	c, err = ReadHLS(context.Background(), files(t, bad)+"/v.m3u8", once())
	require.NoError(t, err)
	assert.Equal(t, []string{RuleSegmentKey}, rules(c.Violations))
	require.Len(t, c.Violations, 1)
}

func TestReadExtinfOff(t *testing.T) {
	keys := keyframes(t)
	m := fmp4Playlist(t, []int{0, keys[1], keys[2]}, map[int]int64{0: 2 * 3600})
	c, err := ReadHLS(context.Background(), files(t, m)+"/v.m3u8", once())
	require.NoError(t, err)
	assert.Equal(t, []string{RuleExtinf}, rules(c.Violations))
	require.Len(t, c.Violations, 1)

	// One frame off is within tolerance.
	m = fmp4Playlist(t, []int{0, keys[1], keys[2]}, map[int]int64{0: 3600})
	c, err = ReadHLS(context.Background(), files(t, m)+"/v.m3u8", once())
	require.NoError(t, err)
	assert.Empty(t, c.Violations)
}

func TestReadExtinfOffTS(t *testing.T) {
	p := packClip(t, "h264_aac.ts", 100, farFuture)
	base := serveLive(t, p, rewrite("hls/index.m3u8", func(b []byte, _ int) []byte {
		pl, err := hls.ParseMedia(b)
		require.NoError(t, err)
		pl.Segments[1].Duration += 80 * time.Millisecond
		return pl.Encode()
	}))
	c, err := ReadHLS(context.Background(), base+"hls/index.m3u8", once())
	require.NoError(t, err)
	assert.Equal(t, []string{RuleExtinf}, rules(c.Violations))
	require.Len(t, c.Violations, 1)
	assert.Contains(t, c.Violations[0].Detail, "/1.ts")
}

func TestReadWrongCodecString(t *testing.T) {
	p := packClip(t, "h264_aac.ts", 100, farFuture)
	t.Run("dash", func(t *testing.T) {
		base := serveLive(t, p, rewrite("cmaf/index.mpd", func(b []byte, _ int) []byte {
			m, err := dash.Parse(b)
			require.NoError(t, err)
			m.Periods[0].AdaptationSets[0].Representations[0].Codecs = "avc1.4d401e"
			return m.Encode()
		}))
		c, err := ReadDASH(context.Background(), base+"cmaf/index.mpd", once())
		require.NoError(t, err)
		assert.Equal(t, []string{RuleCodecString}, rules(c.Violations))
		require.Len(t, c.Violations, 1)
	})
	t.Run("hls", func(t *testing.T) {
		base := serveLive(t, p, rewrite("cmaf/master.m3u8", func(b []byte, _ int) []byte {
			m, err := hls.ParseMultivariant(b)
			require.NoError(t, err)
			m.Variants[0].Codecs = "avc1.4d401e,mp4a.40.2"
			return m.Encode()
		}))
		c, err := ReadHLS(context.Background(), base+"cmaf/master.m3u8", once())
		require.NoError(t, err)
		assert.Equal(t, []string{RuleCodecString}, rules(c.Violations))
		require.Len(t, c.Violations, 1)
	})
}

func TestReadConfigChangeWithoutDiscontinuity(t *testing.T) {
	p := packClip(t, "h264_aac_then_640.ts", 100, farFuture)
	strip := func(b []byte, _ int) []byte {
		require.Contains(t, string(b), "#EXT-X-DISCONTINUITY\n")
		return bytes.ReplaceAll(b, []byte("#EXT-X-DISCONTINUITY\n"), nil)
	}
	want := []string{RuleConfigChange, RuleConfigSignalled}

	// fMP4: EXTINF is the summed sample durations, unaffected by the epoch.
	base := serveLive(t, p, rewrite("cmaf/v0.m3u8", strip))
	c, err := ReadHLS(context.Background(), base+"cmaf/v0.m3u8", once())
	require.NoError(t, err)
	assert.Equal(t, want, rules(c.Violations))

	// TS: without the discontinuity the segment before the change is
	// measured up to the next segment's keyframe, across the gap the Clock
	// leaves between epochs, so extinf-matches fires too.
	base = serveLive(t, p, rewrite("hls/index.m3u8", strip))
	c, err = ReadHLS(context.Background(), base+"hls/index.m3u8", once())
	require.NoError(t, err)
	assert.Equal(t, []string{RuleConfigChange, RuleConfigSignalled, RuleExtinf}, rules(c.Violations))
}

// liveMPD serves a packager whose clock lists one more segment on every MPD
// request, with minimumUpdatePeriod cut to 100 ms; edit may alter the MPD.
func liveMPD(t *testing.T, edit func(m *dash.MPD, n int), extra ...func(http.Handler) http.Handler) (string, time.Duration) {
	t.Helper()
	clk := &fakeNow{t: farFuture()}
	p := packClip(t, "h264_aac.ts", 100, clk.Now)
	snap := p.Snapshot()
	ep := snap.Epochs[0]
	var total int64
	for _, seg := range snap.Segments {
		total += seg.Duration
	}
	ends := make([]time.Time, len(snap.Segments))
	for i, seg := range snap.Segments {
		ends[i] = ep.WallAt(seg.End)
	}
	clk.Set(ends[0])
	step := 0
	var mu sync.Mutex
	mpd := rewrite("cmaf/index.mpd", func(b []byte, n int) []byte {
		m, err := dash.Parse(b)
		require.NoError(t, err)
		m.MinimumUpdatePeriod = dash.Duration(100 * time.Millisecond)
		if edit != nil {
			edit(&m, n)
		}
		mu.Lock()
		if step+1 < len(ends) {
			step++
			clk.Set(ends[step])
		}
		mu.Unlock()
		return m.Encode()
	})
	base := serveLive(t, p, func(h http.Handler) http.Handler {
		for _, w := range extra {
			h = w(h)
		}
		return mpd(h)
	})
	return base, media.ToDuration(total)
}

func TestReadDASHPolling(t *testing.T) {
	base, total := liveMPD(t, nil)
	c, err := ReadDASH(context.Background(), base+"cmaf/index.mpd", ReadOptions{Duration: total - 100*time.Millisecond})
	require.NoError(t, err)
	assert.Empty(t, c.Violations)
	assert.NotZero(t, countKind(c.Frames, media.KindVideo))
}

func TestReadASTChanges(t *testing.T) {
	base, total := liveMPD(t, func(m *dash.MPD, n int) {
		if n >= 2 {
			ast := m.AvailabilityStartTime.Add(time.Second)
			m.AvailabilityStartTime = &ast
		}
	})
	c, err := ReadDASH(context.Background(), base+"cmaf/index.mpd", ReadOptions{Duration: total - 100*time.Millisecond})
	require.NoError(t, err)
	assert.Equal(t, []string{RuleASTStable}, rules(c.Violations))
}

func TestReadHLSPolling(t *testing.T) {
	clk := &fakeNow{t: farFuture()}
	p := packClip(t, "h264_aac.ts", 100, clk.Now)
	snap := p.Snapshot()
	ep := snap.Epochs[0]
	clk.Set(ep.WallAt(snap.Segments[0].End))
	var mu sync.Mutex
	step := 0
	base := serveLive(t, p, rewrite("hls/index.m3u8", func(b []byte, _ int) []byte {
		pl, err := hls.ParseMedia(b)
		require.NoError(t, err)
		pl.TargetDuration = 0 // poll at the minimum interval
		mu.Lock()
		if step+1 < len(snap.Segments) {
			step++
			clk.Set(ep.WallAt(snap.Segments[step].End))
		}
		mu.Unlock()
		return pl.Encode()
	}))
	var total int64
	for _, seg := range snap.Segments {
		total += seg.Duration
	}
	c, err := ReadHLS(context.Background(), base+"hls/index.m3u8", ReadOptions{Duration: media.ToDuration(total) - 100*time.Millisecond})
	require.NoError(t, err)
	assert.Empty(t, c.Violations)
	once, err := ReadHLS(context.Background(), base+"hls/index.m3u8", once())
	require.NoError(t, err)
	assert.Len(t, c.Frames, len(once.Frames))
}

func TestReadSegmentMissing(t *testing.T) {
	p := packClip(t, "h264_aac.ts", 100, farFuture)
	t.Run("hls-ts", func(t *testing.T) {
		base := serveLive(t, p, notFound("hls/1.ts"))
		c, err := ReadHLS(context.Background(), base+"hls/index.m3u8", once())
		require.NoError(t, err)
		assert.Equal(t, []string{RuleSegmentAvailable}, rules(c.Violations))
		require.Len(t, c.Violations, 1)
	})
	t.Run("dash", func(t *testing.T) {
		base := serveLive(t, p, notFound("cmaf/0-1.m4s"))
		c, err := ReadDASH(context.Background(), base+"cmaf/index.mpd", once())
		require.NoError(t, err)
		assert.Equal(t, []string{RuleSegmentAvailable}, rules(c.Violations))
	})
	t.Run("dash-first-audio", func(t *testing.T) {
		// The capture starts at the period's first segment (tfdt equals
		// presentationTimeOffset), so the start rules apply: audio now starts
		// a segment late.
		base := serveLive(t, p, notFound("cmaf/1-0.m4s"))
		c, err := ReadDASH(context.Background(), base+"cmaf/index.mpd", once())
		require.NoError(t, err)
		assert.Equal(t, []string{RuleSegmentAvailable, RuleStartOffset}, rules(c.Violations))
	})
	t.Run("init", func(t *testing.T) {
		base := serveLive(t, p, notFound("cmaf/init-1-1.mp4"))
		c, err := ReadHLS(context.Background(), base+"cmaf/master.m3u8", once())
		require.NoError(t, err)
		assert.Equal(t, []string{RuleSegmentAvailable}, rules(c.Violations))
		assert.Len(t, c.Violations, 1, "a missing init is fetched and reported once")
		c, err = ReadDASH(context.Background(), base+"cmaf/index.mpd", once())
		require.NoError(t, err)
		assert.Equal(t, []string{RuleSegmentAvailable}, rules(c.Violations))
	})
}

func TestReadTimelineAndPeriodOrder(t *testing.T) {
	p := packClip(t, "h264_aac_then_640.ts", 100, farFuture)
	base := serveLive(t, p, rewrite("cmaf/index.mpd", func(b []byte, _ int) []byte {
		m, err := dash.Parse(b)
		require.NoError(t, err)
		require.Len(t, m.Periods, 2)
		m.Periods[1].Start = m.Periods[0].Start + dash.Duration(time.Second)
		s := &m.Periods[0].AdaptationSets[0].SegmentTemplate.Timeline.S[1]
		s.D++
		return m.Encode()
	}))
	c, err := ReadDASH(context.Background(), base+"cmaf/index.mpd", once())
	require.NoError(t, err)
	assert.Equal(t, []string{RulePeriodOrder, RuleTimeline}, rules(c.Violations))
}

func TestReadDroppedNoConfig(t *testing.T) {
	p := packClip(t, "h264_aac.ts", 100, farFuture)
	snap := p.Snapshot()
	// Turn every SPS of segment 1 into an unknown NAL type in place, so its
	// demuxer never has a video config and drops all its video frames.
	base := serveLive(t, p, rewrite("hls/1.ts", func(b []byte, _ int) []byte {
		require.Equal(t, snap.Segments[1].TS, b)
		out := bytes.ReplaceAll(b, []byte{0, 0, 0, 1, 0x67}, []byte{0, 0, 0, 1, 0x7f})
		require.NotEqual(t, b, out)
		return out
	}))
	c, err := ReadHLS(context.Background(), base+"hls/index.m3u8", once())
	require.NoError(t, err)
	// Without video, segment 1's anchor is its audio. The segmenter cuts
	// audio at the video keyframe's PTS (ruling R-F3), so the audio spans
	// the video EXTINF and only segment-starts-on-key follows from the
	// dropped frames.
	assert.Equal(t, []string{RuleSegmentKey}, rules(c.Violations))
}

func TestReadErrors(t *testing.T) {
	ctx := context.Background()
	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(fail.Close)
	_, err := ReadHLS(ctx, fail.URL+"/x.m3u8", once())
	assert.ErrorContains(t, err, "status 500")
	_, err = ReadDASH(ctx, fail.URL+"/x.mpd", once())
	assert.ErrorContains(t, err, "status 500")
	_, err = ReadTS(ctx, fail.URL+"/x.ts", ReadOptions{})
	assert.ErrorContains(t, err, "status 500")

	keys := keyframes(t)
	good := fmp4Playlist(t, []int{0, keys[1]}, nil)
	trunc := func(b []byte) []byte { return b[:len(b)-10] }
	srv := files(t, map[string][]byte{
		"/bad.m3u8":         []byte("not a playlist"),
		"/badmaster.m3u8":   []byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\n"),
		"/emptymaster.m3u8": []byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nnone.m3u8\n"),
		"/bad.mpd":          []byte("<MPD"),
		"/trunc.m3u8":       []byte("#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:2,\n0.m4s\n"),
		"/truncinit.m3u8":   []byte("#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXT-X-MAP:URI=\"tinit.mp4\"\n#EXTINF:2,\n0.m4s\n"),
		"/badts.m3u8":       []byte("#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:2,\n0.ts\n"),
		"/init.mp4":         good["/init.mp4"],
		"/tinit.mp4":        trunc(good["/init.mp4"]),
		"/0.m4s":            trunc(good["/0.m4s"]),
		"/0.ts":             []byte("garbage"),
		"/notimeline.mpd": dash.MPD{Periods: []dash.Period{{AdaptationSets: []dash.AdaptationSet{{
			Representations: []dash.Representation{{ID: "0"}},
		}}}}}.Encode(),
		"/huge.mpd": dash.MPD{Periods: []dash.Period{{AdaptationSets: []dash.AdaptationSet{{
			SegmentTemplate: &dash.SegmentTemplate{Timeline: &dash.SegmentTimeline{S: []dash.S{{D: 1, R: 60000}, {D: 1, R: 60000}}}},
			Representations: []dash.Representation{{ID: "0"}},
		}}}}}.Encode(),
		"/ts.ts": []byte("garbage"),
	})
	for _, u := range []string{"/bad.m3u8", "/badmaster.m3u8", "/trunc.m3u8", "/truncinit.m3u8", "/badts.m3u8"} {
		_, err := ReadHLS(ctx, srv+u, once())
		assert.Error(t, err, u)
	}
	_, err = ReadHLS(ctx, srv+"/emptymaster.m3u8", once())
	assert.ErrorContains(t, err, "status 404")
	for _, u := range []string{"/bad.mpd", "/notimeline.mpd", "/huge.mpd"} {
		_, err := ReadDASH(ctx, srv+u, once())
		assert.Error(t, err, u)
	}
	// A TS body without PSI is a violation, not a read error.
	c, err := ReadTS(ctx, srv+"/ts.ts", ReadOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{RuleTSPSI}, rules(c.Violations))
	_, err = ReadHLS(ctx, "http://[::1]:namedport/x", once())
	assert.Error(t, err)
	_, err = ReadTS(ctx, "http://[::1]:namedport/x", ReadOptions{})
	assert.Error(t, err)
	_, err = ReadHLS(ctx, srv+"\x7f", once())
	assert.Error(t, err)
	_, err = ReadTS(ctx, srv+"\x7f", ReadOptions{})
	assert.Error(t, err)
}

func TestReadNilClientUsesDefault(t *testing.T) {
	keys := keyframes(t)
	srv := files(t, fmp4Playlist(t, []int{0, keys[1]}, nil))
	c, err := ReadHLS(context.Background(), srv+"/v.m3u8", ReadOptions{Once: true, Client: nil})
	require.NoError(t, err)
	assert.NotEmpty(t, c.Frames)
	c, err = ReadHLS(context.Background(), srv+"/v.m3u8", ReadOptions{Once: true, Client: &http.Client{}})
	require.NoError(t, err)
	assert.NotEmpty(t, c.Frames)
}

func TestReadPollingStopsOnCancel(t *testing.T) {
	keys := keyframes(t)
	m := fmp4Playlist(t, []int{0, keys[1]}, nil)
	pl, err := hls.ParseMedia(m["/v.m3u8"])
	require.NoError(t, err)
	pl.Ended, pl.TargetDuration = false, 1
	m["/v.m3u8"] = pl.Encode()
	mpd := dash.MPD{Type: "dynamic", MinimumUpdatePeriod: dash.Duration(time.Second)}
	m["/x.mpd"] = mpd.Encode()
	srv := files(t, m)

	for _, read := range []func(context.Context) error{
		func(ctx context.Context) error {
			_, err := ReadHLS(ctx, srv+"/v.m3u8", ReadOptions{Duration: time.Hour})
			return err
		},
		func(ctx context.Context) error {
			_, err := ReadDASH(ctx, srv+"/x.mpd", ReadOptions{Duration: time.Hour})
			return err
		},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		start := time.Now()
		err := read(ctx)
		cancel()
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Less(t, time.Since(start), 2*time.Second)
	}
}

func TestReadTSDuration(t *testing.T) {
	h := hub.New(hub.Options{})
	srv := httptest.NewServer(httpts.Handler(func(string) (*hub.Hub, bool) { return h, true }, 1<<16))
	t.Cleanup(srv.Close)
	ch := make(chan Capture, 1)
	go func() {
		c, err := ReadTS(context.Background(), srv.URL+"/live/s/stream.ts", ReadOptions{Duration: time.Second})
		assert.NoError(t, err)
		ch <- c
	}()
	require.Eventually(t, func() bool { return len(h.Stats()) > 0 }, 5*time.Second, time.Millisecond)
	runClip(t, h, "h264_aac.ts")
	c := <-ch
	h.Close()
	require.NotEmpty(t, c.Frames)
	span := c.Frames[len(c.Frames)-1].DTS - c.Frames[0].DTS
	assert.GreaterOrEqual(t, span, int64(media.ClockRate))
	assert.Less(t, span, int64(2*media.ClockRate))
}

func TestReadTSCancel(t *testing.T) {
	h := hub.New(hub.Options{})
	t.Cleanup(h.Close)
	srv := httptest.NewServer(httpts.Handler(func(string) (*hub.Hub, bool) { return h, true }, 1<<16))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan error, 1)
	go func() {
		_, err := ReadTS(ctx, srv.URL+"/live/s/stream.ts", ReadOptions{})
		ch <- err
	}()
	require.Eventually(t, func() bool { return len(h.Stats()) > 0 }, 5*time.Second, time.Millisecond)
	for _, f := range timedClip(t) {
		h.Write(f)
	}
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-ch:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("ReadTS did not stop on cancel")
	}
}

func TestExpand(t *testing.T) {
	rep := dash.Representation{ID: "v1", Bandwidth: 5000}
	expandOK := func(tpl string, number, tm uint64) string {
		s, err := expand(tpl, rep, number, tm)
		require.NoError(t, err)
		return s
	}
	assert.Equal(t, "v1-0042-77-5000$.m4s", expandOK("$RepresentationID$-$Number%04d$-$Time$-$Bandwidth$$$.m4s", 42, 77))
	assert.Equal(t, "a$Other$b", expandOK("a$Other$b", 1, 1))
	assert.Equal(t, "open$tail", expandOK("open$tail", 1, 1))
	assert.Equal(t, strings.Repeat("0", 31)+"7", expandOK("$Number%032d$", 7, 0))
	assert.Equal(t, "123456", expandOK("$Number%02d$", 123456, 0))
	for _, bad := range []string{"$Number%033d$", "$Time%0200000d$", "$Number%0xd$", "$Bandwidth%d$"} {
		start := time.Now()
		_, err := expand(bad, rep, 1, 1)
		assert.Error(t, err, bad)
		assert.Less(t, time.Since(start), 100*time.Millisecond)
	}
	assert.EqualValues(t, 48000, rescale(90000, 90000, 48000))
	assert.EqualValues(t, 7, rescale(7, 1000, 1000))
}

func TestReadDASHBadTemplateWidth(t *testing.T) {
	m := dash.MPD{Periods: []dash.Period{{AdaptationSets: []dash.AdaptationSet{{
		SegmentTemplate: &dash.SegmentTemplate{
			Initialization: "init-$Number%0200000d$.mp4", Media: "$Number%0200000d$.m4s",
			Timeline: &dash.SegmentTimeline{S: []dash.S{{D: 1}}},
		},
		Representations: []dash.Representation{{ID: "0"}},
	}}}}}
	srv := files(t, map[string][]byte{"/x.mpd": m.Encode()})
	_, err := ReadDASH(context.Background(), srv+"/x.mpd", once())
	assert.ErrorContains(t, err, "width")
}

// timelineMPD returns an MPD with one adaptation set per timeline, each with
// its own init URL (not served).
func timelineMPD(timelines ...[]dash.S) []byte {
	sets := make([]dash.AdaptationSet, 0, len(timelines))
	for i, s := range timelines {
		sets = append(sets, dash.AdaptationSet{
			SegmentTemplate: &dash.SegmentTemplate{
				Initialization: "init-" + strconv.Itoa(i) + ".mp4", Media: strconv.Itoa(i) + "-$Number$.m4s",
				Timeline: &dash.SegmentTimeline{S: s},
			},
			Representations: []dash.Representation{{ID: strconv.Itoa(i)}},
		})
	}
	return dash.MPD{Periods: []dash.Period{{AdaptationSets: sets}}}.Encode()
}

func TestReadDASHSegmentCap(t *testing.T) {
	const maxR = int64(^uint64(0) >> 1)
	srv := files(t, map[string][]byte{
		// r = MaxInt64 must not overflow the count.
		"/overflow.mpd": timelineMPD([]dash.S{{D: 1, R: maxR}, {D: 1, R: maxR}, {D: 1, R: maxR}, {D: 1, R: maxR}}),
		// Each representation is under the cap; together they are not.
		"/many.mpd": timelineMPD(
			[]dash.S{{D: 1, R: 40000}}, []dash.S{{D: 1, R: 40000}}, []dash.S{{D: 1, R: 40000}},
		),
		"/under.mpd": timelineMPD([]dash.S{{D: 1, R: 40000}}, []dash.S{{D: 1, R: 40000}}),
	})
	for _, u := range []string{"/overflow.mpd", "/many.mpd"} {
		start := time.Now()
		_, err := ReadDASH(context.Background(), srv+u, once())
		assert.ErrorContains(t, err, "segments", u)
		assert.Less(t, time.Since(start), 2*time.Second, u)
	}
	c, err := ReadDASH(context.Background(), srv+"/under.mpd", once())
	require.NoError(t, err)
	assert.Equal(t, []string{RuleSegmentAvailable}, rules(c.Violations), "inits are not served")
}

// TestReadDASHCaptureCap: the cap also bounds the distinct segments of a
// whole capture, across representations and refreshes, even when each MPD
// lists few segments.
func TestReadDASHCaptureCap(t *testing.T) {
	old := maxSegments
	t.Cleanup(func() { maxSegments = old })
	p := packClip(t, "h264_aac.ts", 100, farFuture)
	base := serveLive(t, p, nil)
	maxSegments = 5 // the MPD lists 3 video + 3 audio segments
	_, err := ReadDASH(context.Background(), base+"cmaf/index.mpd", once())
	assert.ErrorContains(t, err, "MPD timelines above 5 segments")
	// The capture total counts 6 segments, 2 inits and 2 representations.
	maxSegments = 9
	_, err = ReadDASH(context.Background(), base+"cmaf/index.mpd", once())
	assert.ErrorContains(t, err, "capture above 9")
	maxSegments = 10
	_, err = ReadDASH(context.Background(), base+"cmaf/index.mpd", once())
	require.NoError(t, err)

	// Each refresh lists only the newest segment per representation (2 per
	// MPD), but the capture fetches 6 distinct segments in all.
	for _, tc := range []struct {
		max  int
		want string
	}{{9, "capture above 9"}, {10, ""}} {
		sliding, total := liveMPD(t, func(m *dash.MPD, _ int) {
			for i := range m.Periods[0].AdaptationSets {
				st := m.Periods[0].AdaptationSets[i].SegmentTemplate
				n := uint64(len(st.Timeline.S) - 1)
				st.Timeline.S = st.Timeline.S[n:]
				first := *st.StartNumber + n
				st.StartNumber = &first
			}
		})
		maxSegments = tc.max
		c, err := ReadDASH(context.Background(), sliding+"cmaf/index.mpd", ReadOptions{Duration: total - 100*time.Millisecond})
		if tc.want != "" {
			assert.ErrorContains(t, err, tc.want)
			continue
		}
		require.NoError(t, err)
		assert.NotZero(t, countKind(c.Frames, media.KindVideo))
	}
}

// TestReadHLSPollingAcrossConfigChange: the master's CODECS grows when the
// window reaches the new config; polling re-reads the master.
func TestReadHLSPollingAcrossConfigChange(t *testing.T) {
	for _, window := range []int{3, 100} {
		t.Run(strconv.Itoa(window), func(t *testing.T) {
			clk := &fakeNow{t: farFuture()}
			p := packClip(t, "h264_aac_then_640.ts", window, clk.Now)
			snap := p.Snapshot()
			require.Len(t, snap.Epochs, 2)
			at := func(i int) time.Time {
				e, _ := snap.Epoch(snap.Segments[i].Epoch)
				return e.WallAt(snap.Segments[i].End)
			}
			clk.Set(at(0))
			var mu sync.Mutex
			step := 0
			var masters []string
			fast := func(b []byte, _ int) []byte {
				pl, err := hls.ParseMedia(b)
				require.NoError(t, err)
				pl.TargetDuration = 0 // poll at the minimum interval
				return pl.Encode()
			}
			mw := rewrite("cmaf/master.m3u8", func(b []byte, _ int) []byte {
				mu.Lock()
				defer mu.Unlock()
				masters = append(masters, string(b))
				if step+1 < len(snap.Segments) {
					step++
					clk.Set(at(step))
				}
				return b
			})
			base := serveLive(t, p, func(h http.Handler) http.Handler {
				return mw(rewrite("cmaf/v0.m3u8", fast)(rewrite("cmaf/a1.m3u8", fast)(h)))
			})
			var total int64
			for _, seg := range snap.Segments {
				total += seg.Duration
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			c, err := ReadHLS(ctx, base+"cmaf/master.m3u8",
				ReadOptions{Duration: media.ToDuration(total) - 100*time.Millisecond})
			require.NoError(t, err)
			assert.Empty(t, c.Violations)
			mu.Lock()
			defer mu.Unlock()
			require.GreaterOrEqual(t, len(masters), 2)
			assert.NotEqual(t, masters[0], masters[len(masters)-1], "CODECS changed during the capture")
		})
	}
}

// TestReadTSTracksByPID: a TS segment without the video PID keeps the audio
// on the same capture track.
func TestReadTSTracksByPID(t *testing.T) {
	frames := timedClip(t)
	var vcfg, acfg *media.TrackConfig
	for _, f := range frames {
		if f.Track == 0 && vcfg == nil {
			vcfg = f.Config
		}
		if f.Track == 1 && acfg == nil {
			acfg = f.Config
		}
	}
	half := frames[len(frames)/2].DTS
	mux := func(tracks []*media.TrackConfig, keep func(media.Frame) bool) []byte {
		var buf bytes.Buffer
		m, err := ts.NewMuxer(&buf, tracks)
		require.NoError(t, err)
		require.NoError(t, m.WriteTables())
		for _, f := range frames {
			if keep(f) {
				require.NoError(t, m.WriteFrame(f))
			}
		}
		return buf.Bytes()
	}
	seg0 := mux([]*media.TrackConfig{vcfg, acfg}, func(f media.Frame) bool { return f.DTS < half })
	seg1 := mux([]*media.TrackConfig{nil, acfg}, func(f media.Frame) bool { return f.DTS >= half && f.Track == 1 })
	pl := hls.MediaPlaylist{Version: 3, TargetDuration: 4, Ended: true, Segments: []hls.Segment{
		{URI: "0.ts", Duration: time.Second}, {URI: "1.ts", Duration: time.Second},
	}}
	srv := files(t, map[string][]byte{"/i.m3u8": pl.Encode(), "/0.ts": seg0, "/1.ts": seg1})
	c, err := ReadHLS(context.Background(), srv+"/i.m3u8", once())
	require.NoError(t, err)
	tracks := map[media.Kind]map[int]bool{media.KindVideo: {}, media.KindAudio: {}}
	var lastAudio int64
	for _, f := range c.Frames {
		tracks[f.Kind()][f.Track] = true
		if f.Kind() == media.KindAudio {
			lastAudio = f.DTS
		}
	}
	assert.Len(t, tracks[media.KindVideo], 1)
	assert.Len(t, tracks[media.KindAudio], 1, "audio keeps one capture track")
	assert.NotEqual(t, tracks[media.KindVideo], tracks[media.KindAudio])
	assert.Greater(t, lastAudio, int64(0))
	for _, v := range c.Violations {
		assert.NotEqual(t, RuleDTS, v.Rule, v.String())
	}
}

func TestSplitNALUs(t *testing.T) {
	got, err := splitNALUs([]byte{0, 1, 0xaa, 0, 0, 0, 2, 0xbb, 0xcc}, 2)
	require.NoError(t, err)
	assert.Equal(t, [][]byte{{0xaa}, {0xbb, 0xcc}}, got)
	_, err = splitNALUs([]byte{0, 9, 1}, 2)
	assert.Error(t, err)
	_, err = splitNALUs([]byte{0}, 2)
	assert.Error(t, err)
}

func TestParseInitErrors(t *testing.T) {
	_, err := parseInit([]byte{0, 0, 0, 8, 'f', 'r', 'e', 'e'})
	assert.ErrorContains(t, err, "no moov")
	_, err = parseInit([]byte{0, 0, 0, 9, 'm', 'o', 'o'})
	assert.Error(t, err)
	_, err = parseSegment([]byte{0, 0, 0, 8, 'f', 'r', 'e', 'e'}, fmp4Init{cfg: &media.TrackConfig{Codec: media.CodecAAC}, timescale: 48000})
	assert.ErrorContains(t, err, "no samples")
}

// TestReadRenditionStartsMidEpoch: the video playlist starts at its epoch's
// first segment but the audio playlist does not, so the first epoch's start
// rules are skipped.
func TestReadRenditionStartsMidEpoch(t *testing.T) {
	p := packClip(t, "h264_aac.ts", 100, farFuture)
	base := serveLive(t, p, rewrite("cmaf/a1.m3u8", func(b []byte, _ int) []byte {
		pl, err := hls.ParseMedia(b)
		require.NoError(t, err)
		pl.Segments = pl.Segments[1:]
		pl.MediaSequence++
		return pl.Encode()
	}))
	c, err := ReadHLS(context.Background(), base+"cmaf/master.m3u8", once())
	require.NoError(t, err)
	assert.Empty(t, c.Violations)
}

// TestReadDASHInitsCounted: representations with empty timelines and their
// own (missing) inits still count toward the capture cap.
func TestReadDASHInitsCounted(t *testing.T) {
	old := maxSegments
	t.Cleanup(func() { maxSegments = old })
	maxSegments = 10
	timelines := make([][]dash.S, 20)
	srv := files(t, map[string][]byte{"/x.mpd": timelineMPD(timelines...)})
	_, err := ReadDASH(context.Background(), srv+"/x.mpd", once())
	assert.ErrorContains(t, err, "capture above 10")
}

func TestReadDASHTemplateTooLong(t *testing.T) {
	long := strings.Repeat("a", 2049)
	for _, tpl := range []dash.SegmentTemplate{
		{Initialization: long, Media: "$Number$.m4s"},
		{Initialization: "init.mp4", Media: long},
	} {
		tpl.Timeline = &dash.SegmentTimeline{S: []dash.S{{D: 1}}}
		m := dash.MPD{Periods: []dash.Period{{AdaptationSets: []dash.AdaptationSet{{
			SegmentTemplate: &tpl, Representations: []dash.Representation{{ID: "0"}},
		}}}}}
		srv := files(t, map[string][]byte{"/x.mpd": m.Encode()})
		_, err := ReadDASH(context.Background(), srv+"/x.mpd", once())
		assert.ErrorContains(t, err, "template")
	}
}

// TestReadDASHInit404Cached: a missing init is fetched and reported once,
// not on every refresh.
func TestReadDASHInit404Cached(t *testing.T) {
	var mu sync.Mutex
	gets := 0
	count := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "cmaf/init-1-1.mp4") {
				mu.Lock()
				gets++
				mu.Unlock()
			}
			next.ServeHTTP(w, r)
		})
	}
	base, total := liveMPD(t, nil, notFound("cmaf/init-1-1.mp4"), count)
	c, err := ReadDASH(context.Background(), base+"cmaf/index.mpd", ReadOptions{Duration: total - 100*time.Millisecond})
	require.NoError(t, err)
	assert.Equal(t, []string{RuleSegmentAvailable}, rules(c.Violations))
	assert.Len(t, c.Violations, 1)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, gets)
}

// masterServer serves a hand-built fMP4 capture under two media playlists,
// a.m3u8 (ended) and b.m3u8 (live, never ending), and a master whose answer
// to its n-th request (from 1) master chooses.
func masterServer(t *testing.T, master func(n int, both, onlyA []byte) (int, []byte)) (string, *int) {
	t.Helper()
	keys := keyframes(t)
	m := fmp4Playlist(t, []int{0, keys[1]}, nil)
	pl, err := hls.ParseMedia(m["/v.m3u8"])
	require.NoError(t, err)
	pl.TargetDuration = 1
	m["/a.m3u8"] = pl.Encode()
	pl.Ended = false
	m["/b.m3u8"] = pl.Encode()
	in, err := parseInit(m["/init.mp4"])
	require.NoError(t, err)
	codec, err := media.CodecString(in.cfg)
	require.NoError(t, err)
	variant := func(uri string) hls.Variant { return hls.Variant{URI: uri, Codecs: codec, Bandwidth: 1} }
	both := hls.MultivariantPlaylist{Version: 7, Variants: []hls.Variant{variant("a.m3u8"), variant("b.m3u8")}}.Encode()
	onlyA := hls.MultivariantPlaylist{Version: 7, Variants: []hls.Variant{variant("a.m3u8")}}.Encode()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/master.m3u8" {
			mu.Lock()
			n++
			code, body := master(n, both, onlyA)
			mu.Unlock()
			w.WriteHeader(code)
			_, _ = w.Write(body)
			return
		}
		b, ok := m[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/master.m3u8", &n
}

// TestReadMasterDropsRendition: once the master stops listing the live
// playlist and the rest have ended, polling stops.
func TestReadMasterDropsRendition(t *testing.T) {
	u, _ := masterServer(t, func(n int, both, onlyA []byte) (int, []byte) {
		if n == 1 {
			return http.StatusOK, both
		}
		return http.StatusOK, onlyA
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := ReadHLS(ctx, u, ReadOptions{Duration: time.Hour})
	require.NoError(t, err)
	assert.NotEmpty(t, c.Frames)
	assert.Empty(t, c.Violations)
}

// TestReadFinalMasterFails: a failing last master read keeps the capture,
// and Once reads the master only once.
func TestReadFinalMasterFails(t *testing.T) {
	u, n := masterServer(t, func(n int, _, onlyA []byte) (int, []byte) {
		if n == 1 {
			return http.StatusOK, onlyA
		}
		return http.StatusInternalServerError, nil
	})
	c, err := ReadHLS(context.Background(), u, ReadOptions{Duration: time.Hour})
	require.NoError(t, err)
	assert.NotEmpty(t, c.Frames)
	assert.Empty(t, c.Violations)
	assert.Equal(t, 2, *n, "the final master read was tried")

	u, n = masterServer(t, func(_ int, _, onlyA []byte) (int, []byte) { return http.StatusOK, onlyA })
	c, err = ReadHLS(context.Background(), u, once())
	require.NoError(t, err)
	assert.Empty(t, c.Violations)
	assert.Equal(t, 1, *n, "Once reads the master once")

	// A master that turns unparsable is ignored the same way.
	u, _ = masterServer(t, func(n int, _, onlyA []byte) (int, []byte) {
		if n == 1 {
			return http.StatusOK, onlyA
		}
		return http.StatusOK, []byte("garbage")
	})
	_, err = ReadHLS(context.Background(), u, ReadOptions{Duration: time.Hour})
	require.NoError(t, err)
}

// A server that stops sending does not hang a reader: each request is
// bounded by ReadOptions.Timeout, and an HTTP-TS stream by the stall between
// body reads.
func TestReadTimeout(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "headers.m3u8"):
			// never answers
		case strings.HasSuffix(r.URL.Path, ".ts"):
			w.Header().Set("Content-Type", "video/mp2t")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte{0x47, 0x1f, 0xff, 0x10}, 47)) // a null packet
			w.(http.Flusher).Flush()
		default:
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("#EXTM3U\n"))
			w.(http.Flusher).Flush()
		}
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(stop)

	opt := ReadOptions{Once: true, Timeout: 200 * time.Millisecond}
	for _, u := range []string{"/headers.m3u8", "/body.m3u8"} {
		start := time.Now()
		_, err := ReadHLS(context.Background(), srv.URL+u, opt)
		require.Error(t, err, u)
		assert.Less(t, time.Since(start), 5*time.Second, u)
	}
	start := time.Now()
	_, err := ReadTS(context.Background(), srv.URL+"/stream.ts", opt)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stalled")
	assert.Less(t, time.Since(start), 5*time.Second)
}

func aligned() ReadOptions { return ReadOptions{Once: true, AlignedSequences: true} }

// TestReadHLSGap reads a master whose audio rendition has gap entries for
// the video-only epoch 2 of h264_aac_then_640.ts.
func TestReadHLSGap(t *testing.T) {
	p := packClip(t, "h264_aac_then_640.ts", 100, farFuture)
	snap := p.Snapshot()
	gaps := 0
	for _, seg := range snap.Segments {
		if seg.Epoch == 2 {
			gaps++
		}
	}
	require.Positive(t, gaps)
	ctx := context.Background()

	// editAudio rewrites the audio playlist; fetched counts gap requests.
	var mu sync.Mutex
	fetchedGaps := 0
	countGaps := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/gap-") {
				mu.Lock()
				fetchedGaps++
				mu.Unlock()
			}
			next.ServeHTTP(w, r)
		})
	}
	editAudio := func(edit func(pl *hls.MediaPlaylist)) string {
		return serveLive(t, p, func(h http.Handler) http.Handler {
			return countGaps(rewrite("cmaf/a1.m3u8", func(b []byte, _ int) []byte {
				pl, err := hls.ParseMedia(b)
				require.NoError(t, err)
				edit(&pl)
				return pl.Encode()
			})(h))
		})
	}
	firstGap := func(pl *hls.MediaPlaylist) *hls.Segment {
		for i := range pl.Segments {
			if pl.Segments[i].Gap {
				return &pl.Segments[i]
			}
		}
		t.Fatal("no gap entry")
		return nil
	}

	t.Run("clean", func(t *testing.T) {
		base := serveLive(t, p, countGaps)
		for _, opt := range []ReadOptions{once(), aligned()} {
			c, err := ReadHLS(ctx, base+"cmaf/master.m3u8", opt)
			require.NoError(t, err)
			assert.Empty(t, c.Violations)
			assert.Equal(t, gaps, c.HLSGaps)
			assert.NotZero(t, countKind(c.Frames, media.KindAudio))
		}
		assert.Zero(t, fetchedGaps, "gap entries are never fetched")
	})
	t.Run("gap duration", func(t *testing.T) {
		base := editAudio(func(pl *hls.MediaPlaylist) { firstGap(pl).Duration += 500 * time.Millisecond })
		c, err := ReadHLS(ctx, base+"cmaf/master.m3u8", aligned())
		require.NoError(t, err)
		assert.Equal(t, []string{RuleGapDuration}, rules(c.Violations))
		require.Len(t, c.Violations, 1)
		// Without aligned sequences the same segment cannot be found.
		c, err = ReadHLS(ctx, base+"cmaf/master.m3u8", once())
		require.NoError(t, err)
		assert.Empty(t, c.Violations)
	})
	t.Run("media sequence", func(t *testing.T) {
		base := editAudio(func(pl *hls.MediaPlaylist) { pl.MediaSequence += 3 })
		c, err := ReadHLS(ctx, base+"cmaf/master.m3u8", aligned())
		require.NoError(t, err)
		assert.Equal(t, []string{RuleRenditionSequence}, rules(c.Violations))
		require.Len(t, c.Violations, 1)
		c, err = ReadHLS(ctx, base+"cmaf/master.m3u8", once())
		require.NoError(t, err)
		assert.Empty(t, c.Violations, "other servers may number renditions independently")
	})
	t.Run("discontinuity count", func(t *testing.T) {
		base := editAudio(func(pl *hls.MediaPlaylist) {
			g := firstGap(pl)
			require.True(t, g.Discontinuity)
			g.Discontinuity = false
		})
		for _, opt := range []ReadOptions{once(), aligned()} {
			c, err := ReadHLS(ctx, base+"cmaf/master.m3u8", opt)
			require.NoError(t, err)
			assert.Equal(t, []string{RuleRenditionDiscontinuity}, rules(c.Violations), "aligned %v", opt.AlignedSequences)
			require.Len(t, c.Violations, 1)
		}
	})
}

// TestReadHLSRenditionLag: without aligned sequences, renditions that
// disagree on the discontinuity count during one pass are reported only when
// the next pass still disagrees.
func TestReadHLSRenditionLag(t *testing.T) {
	p := packClip(t, "h264_aac_then_640.ts", 100, farFuture)
	// edit hides ENDLIST from the first live reads of a playlist (three per
	// pass) and polls at the minimum interval; lagged reads also lose the
	// discontinuity of the audio's first gap.
	edit := func(live int, lagged func(k int) bool) func(b []byte, k int) []byte {
		return func(b []byte, k int) []byte {
			pl, err := hls.ParseMedia(b)
			require.NoError(t, err)
			pl.TargetDuration = 0
			pl.Ended = pl.Ended && k > live
			if lagged != nil && lagged(k) {
				for i := range pl.Segments {
					if pl.Segments[i].Gap && pl.Segments[i].Discontinuity {
						pl.Segments[i].Discontinuity = false
						break
					}
				}
			}
			return pl.Encode()
		}
	}
	read := func(live int, lagged func(k int) bool) Capture {
		v := rewrite("cmaf/v0.m3u8", edit(live, nil))
		a := rewrite("cmaf/a1.m3u8", edit(live, lagged))
		base := serveLive(t, p, func(h http.Handler) http.Handler { return v(a(h)) })
		c, err := ReadHLS(context.Background(), base+"cmaf/master.m3u8", ReadOptions{Duration: time.Hour})
		require.NoError(t, err)
		return c
	}
	c := read(3, func(k int) bool { return k <= 3 })
	assert.Empty(t, c.Violations, "a lag during one pass only")
	// Two live passes that both disagree: reported by the second.
	c = read(6, func(k int) bool { return k <= 6 })
	assert.Equal(t, []string{RuleRenditionDiscontinuity}, rules(c.Violations), "a lag that persists")
	require.Len(t, c.Violations, 1)
}

// ---- ABR variants ----

// videoSegs cuts the video frames of h264_aac.ts at its keyframes.
func videoSegs(t *testing.T) [][]media.Frame {
	t.Helper()
	var video []media.Frame
	for _, f := range timedClip(t) {
		if f.Kind() == media.KindVideo {
			video = append(video, f)
		}
	}
	keys := keyframes(t)
	require.GreaterOrEqual(t, len(keys), 5)
	var out [][]media.Frame
	for i := 0; i+1 < len(keys); i++ {
		out = append(out, slices.Clone(video[keys[i]:keys[i+1]]))
	}
	return out
}

// audioSegs cuts the audio frames of h264_aac.ts at the PTS of each video
// segment's first frame.
func audioSegs(t *testing.T, video [][]media.Frame) [][]media.Frame {
	t.Helper()
	out := make([][]media.Frame, len(video))
	for _, f := range timedClip(t) {
		if f.Kind() != media.KindAudio {
			continue
		}
		for i := len(video) - 1; i >= 0; i-- {
			if f.PTS >= video[i][0].PTS {
				out[i] = append(out[i], f)
				break
			}
		}
	}
	for i := range out {
		require.NotEmpty(t, out[i])
	}
	return out
}

// shifted returns frames moved later by d ticks.
func shifted(frames []media.Frame, d int64) []media.Frame {
	out := slices.Clone(frames)
	for i := range out {
		out[i].PTS += d
		out[i].DTS += d
	}
	return out
}

// segTicks returns the media duration of a segment in ticks: DTS span plus
// one frame.
func segTicks(frames []media.Frame) int64 {
	return frames[len(frames)-1].DTS - frames[0].DTS + videoFrameTicks
}

// addHLS writes a media playlist named name+".m3u8" and its segments into m.
// Entries in gaps are EXT-X-GAP placeholders.
func addHLS(t *testing.T, m map[string][]byte, name string, segs [][]media.Frame, tsSegs bool, gaps map[int]bool) {
	t.Helper()
	pl := hls.MediaPlaylist{Version: 7, TargetDuration: 4, Ended: true}
	cfg := segs[0][0].Config
	if !tsSegs {
		init, err := fmp4.Init(cfg)
		require.NoError(t, err)
		m["/init-"+name+".mp4"] = init
	}
	for i, fr := range segs {
		s := hls.Segment{Duration: media.ToDuration(segTicks(segs[i]))}
		switch {
		case gaps[i]:
			s.Gap, s.URI = true, "gap-"+name+"-"+strconv.Itoa(i)+".ts"
		case tsSegs:
			var buf bytes.Buffer
			mx, err := ts.NewMuxer(&buf, []*media.TrackConfig{cfg})
			require.NoError(t, err)
			for _, f := range fr {
				f.Track = 0
				require.NoError(t, mx.WriteFrame(f))
			}
			s.URI = name + "-" + strconv.Itoa(i) + ".ts"
			m["/"+s.URI] = buf.Bytes()
		default:
			data, _, err := fmp4.Segment(fr, cfg, uint32(i+1))
			require.NoError(t, err)
			s.URI, s.Map = name+"-"+strconv.Itoa(i)+".m4s", "init-"+name+".mp4"
			m["/"+s.URI] = data
		}
		pl.Segments = append(pl.Segments, s)
	}
	m["/"+name+".m3u8"] = pl.Encode()
}

// readABR serves m and reads its master.m3u8 with aligned sequences.
func readABR(t *testing.T, m map[string][]byte) Capture {
	t.Helper()
	c, err := ReadHLS(context.Background(), files(t, m)+"/master.m3u8", aligned())
	require.NoError(t, err)
	return c
}

func countRule(vs []Violation, rule string) int {
	n := 0
	for _, v := range vs {
		if v.Rule == rule {
			n++
		}
	}
	return n
}

// abrMaster writes a master with the variants a and b.
func abrMaster(m map[string][]byte) {
	m["/master.m3u8"] = hls.MultivariantPlaylist{Version: 7, Variants: []hls.Variant{
		{URI: "a.m3u8", Bandwidth: 1e9}, {URI: "b.m3u8", Bandwidth: 1e9},
	}}.Encode()
}

func TestVariantAlignedHLS(t *testing.T) {
	for _, tsSegs := range []bool{false, true} {
		t.Run("ts="+strconv.FormatBool(tsSegs), func(t *testing.T) {
			segs := videoSegs(t)
			m := map[string][]byte{}
			addHLS(t, m, "a", segs, tsSegs, nil)
			addHLS(t, m, "b", segs, tsSegs, nil)
			abrMaster(m)
			c := readABR(t, m)
			assert.Zero(t, countRule(c.Violations, RuleVariantAlignment), "%v", c.Violations)
		})
	}
}

func TestVariantMisalignedHLS(t *testing.T) {
	for _, tsSegs := range []bool{false, true} {
		t.Run("ts="+strconv.FormatBool(tsSegs), func(t *testing.T) {
			segs := videoSegs(t)
			skewed := slices.Clone(segs)
			skewed[2] = shifted(segs[2], 3600)
			m := map[string][]byte{}
			addHLS(t, m, "a", segs, tsSegs, nil)
			addHLS(t, m, "b", skewed, tsSegs, nil)
			abrMaster(m)
			c := readABR(t, m)
			assert.Equal(t, 1, countRule(c.Violations, RuleVariantAlignment), "%v", c.Violations)
			// Without aligned sequences the entries cannot be matched.
			c, err := ReadHLS(context.Background(), files(t, m)+"/master.m3u8", once())
			require.NoError(t, err)
			assert.Zero(t, countRule(c.Violations, RuleVariantAlignment))
		})
	}
}

func TestVariantAlignedIgnoresGaps(t *testing.T) {
	segs := videoSegs(t)
	skewed := slices.Clone(segs)
	skewed[2] = shifted(segs[2], 3600) // never fetched: the entry is a gap
	m := map[string][]byte{}
	addHLS(t, m, "a", segs, false, nil)
	addHLS(t, m, "b", skewed, false, map[int]bool{2: true})
	abrMaster(m)
	c := readABR(t, m)
	assert.Zero(t, countRule(c.Violations, RuleVariantAlignment), "%v", c.Violations)
	assert.Equal(t, 1, c.HLSGaps)
}

// TestGapDurationOwnKind: a variant's gap is compared with the other
// variants' entries of its media sequence number, not with an audio entry
// whose segment ends elsewhere (the last segment of a stream a packager
// flushed holds the audio that had reached it). A variant's gap off the
// other variant's EXTINF still breaks the rule, and so does an audio gap,
// which has no audio peer, off the variants' EXTINF.
func TestGapDurationOwnKind(t *testing.T) {
	vsegs := videoSegs(t)
	asegs := audioSegs(t, vsegs)
	// Segment 2's audio ends 10 frames (about 213 ms) before its video;
	// the audio stays contiguous.
	cut := len(asegs[2]) - 10
	require.Positive(t, cut)
	skew := slices.Clone(asegs)
	skew[2] = slices.Clone(asegs[2][:cut])
	skew[3] = append(slices.Clone(asegs[2][cut:]), asegs[3]...)
	build := func(video, audio map[int]bool, edit func(m map[string][]byte)) Capture {
		m := map[string][]byte{}
		addHLS(t, m, "a", vsegs, false, nil)
		addHLS(t, m, "b", vsegs, false, video)
		addHLS(t, m, "au", skew, false, audio)
		if edit != nil {
			edit(m)
		}
		m["/master.m3u8"] = hls.MultivariantPlaylist{
			Version:    7,
			Renditions: []hls.Rendition{{Type: "AUDIO", GroupID: "aud", Name: "a", URI: "au.m3u8", Default: true}},
			Variants:   []hls.Variant{{URI: "a.m3u8", Bandwidth: 1e9, Audio: "aud"}, {URI: "b.m3u8", Bandwidth: 1e9, Audio: "aud"}},
		}.Encode()
		return readABR(t, m)
	}
	c := build(map[int]bool{2: true}, nil, nil)
	assert.Zero(t, countRule(c.Violations, RuleGapDuration), "a variant's gap against the other variant: %v", c.Violations)
	assert.Equal(t, 1, c.HLSGaps)

	c = build(map[int]bool{2: true}, nil, func(m map[string][]byte) {
		pl, err := hls.ParseMedia(m["/b.m3u8"])
		require.NoError(t, err)
		pl.Segments[2].Duration += 100 * time.Millisecond
		m["/b.m3u8"] = pl.Encode()
	})
	assert.Equal(t, 1, countRule(c.Violations, RuleGapDuration), "a variant's gap off the other variant: %v", c.Violations)

	c = build(nil, map[int]bool{2: true}, nil)
	assert.Equal(t, 1, countRule(c.Violations, RuleGapDuration), "an audio gap off the variants: %v", c.Violations)

	// Both variants' entries are gaps that agree with each other and are
	// off the audio's: with no real variant entry, the gaps are compared
	// with every entry.
	c = build(map[int]bool{2: true}, nil, func(m map[string][]byte) {
		addHLS(t, m, "a", vsegs, false, map[int]bool{2: true})
		for _, name := range []string{"a", "b"} {
			pl, err := hls.ParseMedia(m["/"+name+".m3u8"])
			require.NoError(t, err)
			pl.Segments[2].Duration += 500 * time.Millisecond
			m["/"+name+".m3u8"] = pl.Encode()
		}
	})
	assert.Equal(t, 2, c.HLSGaps)
	assert.Positive(t, countRule(c.Violations, RuleGapDuration), "variant gaps that agree only with each other: %v", c.Violations)
}

// TestGapDurationUncutSegment: in a segment closed without a cut (the last
// one of an epoch a transcoder respawn ended), each real variant entry
// lists its own media's span, so the variants disagree: here a holds one
// frame of the last segment and c all of it. No EXTINF is within a frame
// of both, so a gap of b there matches the rule when it matches one of
// them (each is a span its absent media could have had, RFC 8216bis
// section 6.2.1); a gap off every one of them still breaks it.
func TestGapDurationUncutSegment(t *testing.T) {
	vsegs := videoSegs(t)
	last := len(vsegs) - 1
	short := slices.Clone(vsegs)
	short[last] = vsegs[last][:1]
	require.Greater(t, len(vsegs[last]), 3)
	build := func(gap []media.Frame) Capture {
		m := map[string][]byte{}
		addHLS(t, m, "a", short, false, nil)
		b := slices.Clone(vsegs)
		b[last] = gap
		addHLS(t, m, "b", b, false, map[int]bool{last: true})
		addHLS(t, m, "c", vsegs, false, nil)
		m["/master.m3u8"] = hls.MultivariantPlaylist{Version: 7, Variants: []hls.Variant{
			{URI: "a.m3u8", Bandwidth: 1e9}, {URI: "b.m3u8", Bandwidth: 1e9}, {URI: "c.m3u8", Bandwidth: 1e9},
		}}.Encode()
		return readABR(t, m)
	}
	for _, row := range []struct {
		name string
		gap  []media.Frame
		want int
	}{
		{"the short variant's span", short[last], 0},
		{"the long variant's span", vsegs[last], 0},
		{"neither", vsegs[last][:len(vsegs[last])/2], 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := build(row.gap)
			assert.Equal(t, 1, c.HLSGaps)
			assert.Equal(t, row.want, countRule(c.Violations, RuleGapDuration), "%v", c.Violations)
		})
	}
}

// A playlist whose first entry in an epoch is a gap declares its media
// missing there: its tracks start late in the epoch without breaking
// track-start-offset, which still compares the playlists that start on
// time.
func TestStartOffsetAfterGap(t *testing.T) {
	segs := videoSegs(t)
	for _, tsSegs := range []bool{false, true} {
		m := map[string][]byte{}
		addHLS(t, m, "a", segs, tsSegs, nil)
		addHLS(t, m, "b", segs, tsSegs, map[int]bool{0: true})
		abrMaster(m)
		c := readABR(t, m)
		assert.Zero(t, countRule(c.Violations, RuleStartOffset), "ts %v: %v", tsSegs, c.Violations)
		assert.Equal(t, 1, c.HLSGaps)
	}
}

// The exemption is bounded by what the leading gaps declare: a playlist
// whose media starts later than its gaps' EXTINF say still breaks
// track-start-offset, with one leading gap or two.
func TestStartOffsetAfterGapBounded(t *testing.T) {
	segs := videoSegs(t)
	for _, gaps := range []int{1, 2} {
		late := slices.Clone(segs)
		late[gaps] = segs[gaps][5:] // 5 frames after the gaps end
		skip := map[int]bool{}
		for i := range gaps {
			skip[i] = true
		}
		for _, tsSegs := range []bool{false, true} {
			// On time after the gaps: clean.
			m := map[string][]byte{}
			addHLS(t, m, "a", segs, tsSegs, nil)
			addHLS(t, m, "b", segs, tsSegs, skip)
			abrMaster(m)
			c := readABR(t, m)
			assert.Zero(t, countRule(c.Violations, RuleStartOffset), "%d gaps, ts %v: %v", gaps, tsSegs, c.Violations)
			if tsSegs {
				continue // the test's TS muxer needs a keyframe first
			}
			m = map[string][]byte{}
			addHLS(t, m, "a", segs, tsSegs, nil)
			addHLS(t, m, "b", late, tsSegs, skip)
			abrMaster(m)
			c = readABR(t, m)
			require.Equal(t, 1, countRule(c.Violations, RuleStartOffset), "%d gaps: %v", gaps, c.Violations)
			i := slices.IndexFunc(c.Violations, func(v Violation) bool { return v.Rule == RuleStartOffset })
			assert.Contains(t, c.Violations[i].Detail, "leading gaps declare")
		}
	}
}

func TestVariantAlignedOpenGOP(t *testing.T) {
	segs := videoSegs(t)
	open := slices.Clone(segs)
	open[1] = slices.Clone(segs[1])
	// A leading picture: after the keyframe in decode order, before it in
	// presentation order.
	open[1][1].PTS = open[1][0].PTS - 3600
	m := map[string][]byte{}
	addHLS(t, m, "a", segs, false, nil)
	addHLS(t, m, "b", open, false, nil)
	abrMaster(m)
	c := readABR(t, m)
	assert.Zero(t, countRule(c.Violations, RuleVariantAlignment), "%v", c.Violations)
}

func TestVariantAlignedSkipsForced(t *testing.T) {
	segs := videoSegs(t)
	forced := slices.Clone(segs)
	forced[2] = segs[2][3:] // starts on a non-key frame, later than the others
	require.False(t, forced[2][0].Key)
	m := map[string][]byte{}
	addHLS(t, m, "a", segs, false, nil)
	addHLS(t, m, "b", forced, false, nil)
	abrMaster(m)
	c := readABR(t, m)
	assert.Zero(t, countRule(c.Violations, RuleVariantAlignment), "%v", c.Violations)
	assert.NotZero(t, countRule(c.Violations, RuleSegmentKey), "the forced entry is still not a keyframe start")
}

// TestVariantAlignedSingle: one variant, or a master without video
// variants alongside, never triggers the rule.
func TestVariantAlignedSingle(t *testing.T) {
	segs := videoSegs(t)
	m := map[string][]byte{}
	addHLS(t, m, "a", segs, false, nil)
	m["/master.m3u8"] = hls.MultivariantPlaylist{Version: 7, Variants: []hls.Variant{{URI: "a.m3u8", Bandwidth: 1}}}.Encode()
	c := readABR(t, m)
	assert.Zero(t, countRule(c.Violations, RuleVariantAlignment))
	assert.Zero(t, countRule(c.Violations, RuleVariantBandwidth))
}

// dashRepFiles writes the init and the segments of one representation into m
// and returns it. Segments in skip are left out of the timeline; numbers
// count the listed ones from start.
func dashRepFiles(t *testing.T, m map[string][]byte, id string, segs [][]media.Frame, skip map[int]bool, start uint64) dash.Representation {
	t.Helper()
	cfg := segs[0][0].Config
	init, err := fmp4.Init(cfg)
	require.NoError(t, err)
	m["/"+id+"-init.mp4"] = init
	codec, err := media.CodecString(cfg)
	require.NoError(t, err)
	var tl []dash.S
	n := start
	for i, fr := range segs {
		if skip[i] {
			continue
		}
		data, tm, err := fmp4.Segment(fr, cfg, uint32(i+1))
		require.NoError(t, err)
		m["/"+id+"-"+strconv.FormatUint(n, 10)+".m4s"] = data
		n++
		tl = append(tl, dash.S{T: &tm.Earliest, D: tm.Duration})
	}
	return dash.Representation{
		ID: id, Codecs: codec, Bandwidth: 1000,
		SegmentTemplate: &dash.SegmentTemplate{
			Timescale: fmp4.Timescale(cfg), Initialization: "$RepresentationID$-init.mp4", Media: "$RepresentationID$-$Number$.m4s",
			StartNumber: &start, Timeline: &dash.SegmentTimeline{S: tl},
		},
	}
}

// listedDuration returns the longest span the representations' timelines
// list: the mediaPresentationDuration and Period duration of a static MPD
// of one period that holds them (RuleVODFinal).
func listedDuration(reps ...dash.Representation) dash.Duration {
	var d time.Duration
	for _, r := range reps {
		if r.SegmentTemplate == nil || r.SegmentTemplate.Timeline == nil {
			continue
		}
		segs := r.SegmentTemplate.Timeline.Resolve()
		if len(segs) == 0 {
			continue
		}
		ticks := segs[len(segs)-1].T + segs[len(segs)-1].D - segs[0].T
		d = max(d, time.Duration(ticks*uint64(time.Second)/uint64(r.SegmentTemplate.Timescale)))
	}
	return dash.Duration(d)
}

func readDASHSet(t *testing.T, m map[string][]byte, align bool, reps ...dash.Representation) Capture {
	t.Helper()
	d := listedDuration(reps...)
	m["/index.mpd"] = dash.MPD{Type: "static", MediaPresentationDuration: d, Periods: []dash.Period{{Duration: d, AdaptationSets: []dash.AdaptationSet{{
		SegmentAlignment: align, Representations: reps,
	}}}}}.Encode()
	c, err := ReadDASH(context.Background(), files(t, m)+"/index.mpd", once())
	require.NoError(t, err)
	return c
}

func TestVariantAlignedDASH(t *testing.T) {
	segs := videoSegs(t)
	run := func(align bool, b func(m map[string][]byte) dash.Representation) Capture {
		m := map[string][]byte{}
		a := dashRepFiles(t, m, "a", segs, nil, 1)
		return readDASHSet(t, m, align, a, b(m))
	}
	t.Run("equal timelines, other start numbers", func(t *testing.T) {
		c := run(false, func(m map[string][]byte) dash.Representation { return dashRepFiles(t, m, "b", segs, nil, 7) })
		assert.Zero(t, countRule(c.Violations, RuleVariantAlignment), "%v", c.Violations)
		c = run(true, func(m map[string][]byte) dash.Representation { return dashRepFiles(t, m, "b", segs, nil, 7) })
		assert.Zero(t, countRule(c.Violations, RuleVariantAlignment), "%v", c.Violations)
	})
	t.Run("missing segment", func(t *testing.T) {
		c := run(false, func(m map[string][]byte) dash.Representation {
			return dashRepFiles(t, m, "b", segs, map[int]bool{2: true}, 1)
		})
		assert.Zero(t, countRule(c.Violations, RuleVariantAlignment), "%v", c.Violations)
	})
	t.Run("shifted segment", func(t *testing.T) {
		skewed := slices.Clone(segs)
		skewed[2] = shifted(segs[2], 3600)
		c := run(false, func(m map[string][]byte) dash.Representation { return dashRepFiles(t, m, "b", skewed, nil, 1) })
		assert.Equal(t, 1, countRule(c.Violations, RuleVariantAlignment), "%v", c.Violations)
	})
	t.Run("segmentAlignment with a missing segment", func(t *testing.T) {
		c := run(true, func(m map[string][]byte) dash.Representation {
			return dashRepFiles(t, m, "b", segs, map[int]bool{2: true}, 1)
		})
		assert.Equal(t, 1, countRule(c.Violations, RuleVariantAlignment), "%v", c.Violations)
	})
	t.Run("open GOP", func(t *testing.T) {
		// B's second segment carries a leading picture: it starts at S@t
		// below its keyframe's PTS, so it is not compared.
		open := slices.Clone(segs)
		open[1] = slices.Clone(segs[1])
		open[1][1].PTS = open[1][0].PTS - 3600
		c := run(false, func(m map[string][]byte) dash.Representation { return dashRepFiles(t, m, "b", open, nil, 1) })
		assert.Zero(t, countRule(c.Violations, RuleVariantAlignment), "%v", c.Violations)
	})
	t.Run("timelines overlapping themselves", func(t *testing.T) {
		// An encoder reordering across a source PTS gap: from segment 2 on
		// PTS are 8640 later, but DTS only from segment 2's third frame. So
		// segment 1's S@t + S@d (its media's decode duration) falls short
		// of segment 2's S@t and segment 2's runs past segment 3's. With
		// equal timelines in both Representations the segments still start
		// together: a segment ends at the next one's S@t when that comes
		// first.
		gapped := slices.Clone(segs)
		for i := 2; i < len(gapped); i++ {
			gapped[i] = slices.Clone(segs[i])
			for j := range gapped[i] {
				gapped[i][j].PTS += 8640
				if i > 2 || j >= 2 {
					gapped[i][j].DTS += 8640
				}
			}
		}
		m := map[string][]byte{}
		a := dashRepFiles(t, m, "a", gapped, nil, 1)
		tl := a.SegmentTemplate.Timeline.S
		require.Greater(t, *tl[2].T+tl[2].D, *tl[3].T, "segment 2 runs past segment 3's start")
		c := readDASHSet(t, m, false, a, dashRepFiles(t, m, "b", gapped, nil, 1))
		assert.Zero(t, countRule(c.Violations, RuleVariantAlignment), "%v", c.Violations)
		skewed := slices.Clone(gapped)
		skewed[3] = shifted(gapped[3], 7200)
		m = map[string][]byte{}
		c = readDASHSet(t, m, false, dashRepFiles(t, m, "a", gapped, nil, 1), dashRepFiles(t, m, "b", skewed, nil, 1))
		assert.Equal(t, 1, countRule(c.Violations, RuleVariantAlignment), "a shifted start is still found: %v", c.Violations)
	})
	t.Run("one representation", func(t *testing.T) {
		m := map[string][]byte{}
		c := readDASHSet(t, m, true, dashRepFiles(t, m, "a", segs, nil, 1))
		assert.Zero(t, countRule(c.Violations, RuleVariantAlignment))
	})
}

func TestVariantBandwidth(t *testing.T) {
	segs := videoSegs(t)
	vsegs := segs
	asegs := audioSegs(t, vsegs)

	// peak measures a playlist's rate in bit/s as the rule defines it.
	peak := func(m map[string][]byte, names ...string) int64 {
		rates := map[uint64]int64{}
		for _, name := range names {
			pl, err := hls.ParseMedia(m["/"+name+".m3u8"])
			require.NoError(t, err)
			for i, s := range pl.Segments {
				rates[uint64(i)] += int64(len(m["/"+s.URI])) * 8 * media.ClockRate / media.FromDuration(s.Duration)
			}
		}
		var p int64
		for _, r := range rates {
			p = max(p, r)
		}
		return p
	}
	build := func(bwA, bwB int, audio bool) Capture {
		m := map[string][]byte{}
		addHLS(t, m, "a", vsegs, false, nil)
		addHLS(t, m, "b", vsegs, false, nil)
		mp := hls.MultivariantPlaylist{Version: 7, Variants: []hls.Variant{
			{URI: "a.m3u8", Bandwidth: bwA}, {URI: "b.m3u8", Bandwidth: bwB},
		}}
		if audio {
			addHLS(t, m, "au", asegs, false, nil)
			mp.Variants[0].Audio, mp.Variants[1].Audio = "aud", "aud"
			mp.Renditions = []hls.Rendition{{Type: "AUDIO", GroupID: "aud", Name: "a", URI: "au.m3u8", Default: true}}
		}
		m["/master.m3u8"] = mp.Encode()
		return readABR(t, m)
	}
	m := map[string][]byte{}
	addHLS(t, m, "a", vsegs, false, nil)
	pv := peak(m, "a")
	require.Greater(t, pv, int64(10000))

	c := build(int(pv), int(pv), false)
	assert.Zero(t, countRule(c.Violations, RuleVariantBandwidth), "at the peak: %v", c.Violations)
	c = build(int(pv*91/100), int(pv), false)
	assert.Zero(t, countRule(c.Violations, RuleVariantBandwidth), "within 1.1: %v", c.Violations)
	c = build(int(pv*90/100), int(pv), false)
	assert.Equal(t, 1, countRule(c.Violations, RuleVariantBandwidth), "%v", c.Violations)
	assert.Contains(t, c.Violations[len(c.Violations)-1].Detail+fmt.Sprint(c.Violations), "a.m3u8")

	// The default audio rendition counts.
	ma := map[string][]byte{}
	addHLS(t, ma, "a", vsegs, false, nil)
	addHLS(t, ma, "au", asegs, false, nil)
	pa := peak(ma, "a", "au")
	require.Greater(t, pa, pv*11/10, "audio must add more than the slack")
	c = build(int(pv), int(pv), true)
	assert.Equal(t, 2, countRule(c.Violations, RuleVariantBandwidth), "video-only BANDWIDTH: %v", c.Violations)
	c = build(int(pa), int(pa), true)
	assert.Zero(t, countRule(c.Violations, RuleVariantBandwidth), "%v", c.Violations)
}

// TestVariantBandwidthLargestWins: the largest BANDWIDTH any master read gave
// a variant is the one checked.
func TestVariantBandwidthLargestWins(t *testing.T) {
	segs := videoSegs(t)
	m := map[string][]byte{}
	addHLS(t, m, "a", segs, false, nil)
	addHLS(t, m, "b", segs, false, nil)
	pl, err := hls.ParseMedia(m["/a.m3u8"])
	require.NoError(t, err)
	var peak int64
	for _, s := range pl.Segments {
		peak = max(peak, int64(len(m["/"+s.URI]))*8*media.ClockRate/media.FromDuration(s.Duration))
	}
	master := func(bw int) []byte {
		return hls.MultivariantPlaylist{Version: 7, Variants: []hls.Variant{
			{URI: "a.m3u8", Bandwidth: bw}, {URI: "b.m3u8", Bandwidth: bw},
		}}.Encode()
	}
	for _, tc := range []struct {
		name        string
		first, next int
		want        int
	}{
		{"larger first", int(peak), int(peak / 4), 0},
		{"larger later", int(peak / 4), int(peak), 0},
		{"always small", int(peak / 4), int(peak / 4), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			reads := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/master.m3u8" {
					mu.Lock()
					reads++
					bw := tc.next
					if reads == 1 {
						bw = tc.first
					}
					mu.Unlock()
					_, _ = w.Write(master(bw))
					return
				}
				b, ok := m[r.URL.Path]
				if !ok {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write(b)
			}))
			t.Cleanup(srv.Close)
			c, err := ReadHLS(context.Background(), srv.URL+"/master.m3u8", aligned())
			require.NoError(t, err)
			assert.Equal(t, tc.want, countRule(c.Violations, RuleVariantBandwidth), "%v", c.Violations)
		})
	}
}

// langFiles writes a video playlist a.m3u8 and an audio playlist aud.m3u8
// into m and returns their codec strings.
func langFiles(t *testing.T, m map[string][]byte) (video, audio string) {
	t.Helper()
	vsegs := videoSegs(t)
	asegs := audioSegs(t, vsegs)
	addHLS(t, m, "a", vsegs, false, nil)
	addHLS(t, m, "aud", asegs, false, nil)
	video, err := media.CodecString(vsegs[0][0].Config)
	require.NoError(t, err)
	audio, err = media.CodecString(asegs[0][0].Config)
	require.NoError(t, err)
	return video, audio
}

// langViolations returns the RuleAudioLanguage violations.
func langViolations(vs []Violation) []Violation {
	var out []Violation
	for _, v := range vs {
		if v.Rule == RuleAudioLanguage {
			out = append(out, v)
		}
	}
	return out
}

func TestReadHLSAudioLanguages(t *testing.T) {
	m := map[string][]byte{}
	video, audio := langFiles(t, m)
	both := video + "," + audio
	withURI := func(lang string) hls.MultivariantPlaylist {
		return hls.MultivariantPlaylist{
			Version:    7,
			Renditions: []hls.Rendition{{Type: "AUDIO", GroupID: "aud", Name: "audio", Language: lang, URI: "aud.m3u8", Default: true}},
			Variants:   []hls.Variant{{URI: "a.m3u8", Codecs: both, Audio: "aud", Bandwidth: 1e9}},
		}
	}
	uriless := func(lang string) hls.MultivariantPlaylist {
		mp := withURI(lang)
		mp.Renditions[0].URI = ""
		return mp
	}
	read := func(t *testing.T, mp hls.MultivariantPlaylist, want string) Capture {
		t.Helper()
		mm := maps.Clone(m)
		mm["/master.m3u8"] = mp.Encode()
		c, err := ReadHLS(context.Background(), files(t, mm)+"/master.m3u8", ReadOptions{Once: true, AudioLanguage: want})
		require.NoError(t, err)
		return c
	}

	for _, tc := range []struct {
		name string
		mp   hls.MultivariantPlaylist
		want string
		got  []string
	}{
		{"URI rendition", withURI("vi"), "", []string{"vi"}},
		{"URI rendition, expected", withURI("vi"), "vi", []string{"vi"}},
		{"URI-less rendition", uriless("en-US"), "", []string{"en-US"}},
		{"URI-less rendition, expected", uriless("en-US"), "en-US", []string{"en-US"}},
		{"private use", withURI("x-klingon"), "", []string{"x-klingon"}},
		// BCP 47 tags compare case-insensitively (RFC 5646 section 2.1.1).
		{"case", withURI("vi-VN"), "VI-vn", []string{"vi-VN"}},
		{"unlabelled", withURI(""), "", nil},
		{"no audio", hls.MultivariantPlaylist{Version: 7, Variants: []hls.Variant{{URI: "a.m3u8", Codecs: video, Bandwidth: 1e9}}}, "vi", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := read(t, tc.mp, tc.want)
			assert.Equal(t, tc.got, c.AudioLanguages)
			assert.Empty(t, c.Violations)
			assert.NotZero(t, countKind(c.Frames, media.KindVideo))
		})
	}

	t.Run("bad syntax", func(t *testing.T) {
		c := read(t, withURI("e"), "")
		assert.Equal(t, []string{"e"}, c.AudioLanguages)
		require.Len(t, c.Violations, 1, "%v", c.Violations)
		assert.Equal(t, RuleAudioLanguage, c.Violations[0].Rule)
		assert.Contains(t, c.Violations[0].Detail, `"e"`)
	})

	t.Run("other language", func(t *testing.T) {
		c := read(t, withURI("en"), "vi")
		assert.Equal(t, []string{"en"}, c.AudioLanguages)
		vs := langViolations(c.Violations)
		assert.Len(t, c.Violations, len(vs), "%v", c.Violations)
		// (b) names both values; (c) is not reported beside it.
		require.Len(t, vs, 1, "%v", vs)
		assert.Contains(t, vs[0].Detail, `"en"`)
		assert.Contains(t, vs[0].Detail, `"vi"`)
	})

	t.Run("case-insensitively distinct", func(t *testing.T) {
		// VI then vi is one language, listed as first spelled, and one (b).
		mp := withURI("VI")
		r := mp.Renditions[0]
		r.URI, r.Default, r.Language, r.Name = "", false, "vi", "audio2"
		mp.Renditions = append(mp.Renditions, r)
		c := read(t, mp, "")
		assert.Equal(t, []string{"VI"}, c.AudioLanguages)
		assert.Empty(t, c.Violations)
		c = read(t, mp, "en")
		assert.Equal(t, []string{"VI"}, c.AudioLanguages)
		vs := langViolations(c.Violations)
		assert.Len(t, c.Violations, len(vs), "%v", c.Violations)
		require.Len(t, vs, 1, "%v", vs)
		assert.Contains(t, vs[0].Detail, `"VI"`)
	})

	t.Run("audio without a rendition", func(t *testing.T) {
		// (c): CODECS lists mp4a, but no AUDIO rendition carries the language.
		mp := hls.MultivariantPlaylist{Version: 7, Variants: []hls.Variant{{URI: "a.m3u8", Codecs: both, Bandwidth: 1e9}}}
		c := read(t, mp, "vi")
		assert.Empty(t, c.AudioLanguages)
		require.Len(t, c.Violations, 1, "%v", c.Violations)
		assert.Equal(t, RuleAudioLanguage, c.Violations[0].Rule)
		assert.Contains(t, c.Violations[0].Detail, `"vi"`)

		// An AUDIO= group alone is audio too.
		mp = hls.MultivariantPlaylist{Version: 7, Variants: []hls.Variant{{URI: "a.m3u8", Codecs: video, Audio: "aud", Bandwidth: 1e9}}}
		c = read(t, mp, "vi")
		assert.Equal(t, []string{RuleAudioLanguage}, rules(c.Violations))
		// Without the option, neither is a violation.
		c = read(t, mp, "")
		assert.Empty(t, c.Violations)
	})

	t.Run("media playlist", func(t *testing.T) {
		u := files(t, m) + "/a.m3u8"
		c, err := ReadHLS(context.Background(), u, ReadOptions{Once: true, AudioLanguage: "vi"})
		require.NoError(t, err)
		require.Len(t, c.Violations, 1, "%v", c.Violations)
		assert.Equal(t, RuleAudioLanguage, c.Violations[0].Rule)
		assert.Contains(t, c.Violations[0].Detail, "no master")
		c, err = ReadHLS(context.Background(), u, once())
		require.NoError(t, err)
		assert.Empty(t, c.Violations)
	})

	t.Run("every master version", func(t *testing.T) {
		// Once with two aligned variants reads the master again at the end:
		// that version's language is read too, and each value is reported
		// once.
		mm := maps.Clone(m)
		addHLS(t, mm, "b", videoSegs(t), false, nil)
		version := func(lang string) []byte {
			mp := withURI(lang)
			mp.Variants = append(mp.Variants, hls.Variant{URI: "b.m3u8", Codecs: both, Audio: "aud", Bandwidth: 1e9})
			return mp.Encode()
		}
		var mu sync.Mutex
		n := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/master.m3u8" {
				mu.Lock()
				n++
				k := n
				mu.Unlock()
				if k == 1 {
					_, _ = w.Write(version("vi"))
				} else {
					_, _ = w.Write(version("e"))
				}
				return
			}
			b, ok := mm[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(b)
		}))
		t.Cleanup(srv.Close)
		c, err := ReadHLS(context.Background(), srv.URL+"/master.m3u8", ReadOptions{Once: true, AlignedSequences: true, AudioLanguage: "vi"})
		require.NoError(t, err)
		assert.Equal(t, 2, n)
		assert.Equal(t, []string{"vi", "e"}, c.AudioLanguages)
		// "e": (a) bad syntax and (b) not "vi"; no (c) beside (b).
		assert.Len(t, langViolations(c.Violations), 2, "%v", c.Violations)
	})
}

func TestAudioCodec(t *testing.T) {
	for _, tc := range []struct {
		codec string
		want  bool
	}{
		{"mp4a.40.2", true},
		{" MP4A.40.5", true},
		{"ac-3", true},
		{"ec-3", true},
		{"Opus", true},
		{"fLaC", true},
		{"flac", true},
		{"ac-4.02.01.01", true},
		{"AC-4", true},
		{"alac", true},
		{"mhm1.0x0D", true},
		{"MHM1", true},
		{"avc1.4d401e", false},
		{"hvc1.1.6.L93.B0", false},
		{"stpp.ttml.im1t", false},
		{"", false},
	} {
		assert.Equal(t, tc.want, audioCodec(tc.codec), "%q", tc.codec)
	}
}

// langMPD builds a static MPD of a video set and the given audio sets, each
// with its own representation of h264_aac.ts's audio, and reads it.
func langMPD(t *testing.T, want string, edit func(sets []dash.AdaptationSet)) Capture {
	t.Helper()
	m := map[string][]byte{}
	vsegs := videoSegs(t)
	asegs := audioSegs(t, vsegs)
	sets := []dash.AdaptationSet{
		{ContentType: "video", MimeType: "video/mp4", Representations: []dash.Representation{dashRepFiles(t, m, "v", vsegs, nil, 1)}},
		{ContentType: "audio", MimeType: "audio/mp4", Representations: []dash.Representation{dashRepFiles(t, m, "a", asegs, nil, 1)}},
		{ContentType: "audio", MimeType: "audio/mp4", Representations: []dash.Representation{dashRepFiles(t, m, "a2", asegs, nil, 1)}},
	}
	edit(sets)
	sets = slices.DeleteFunc(sets, func(s dash.AdaptationSet) bool { return s.Representations == nil })
	var reps []dash.Representation
	for _, s := range sets {
		reps = append(reps, s.Representations...)
	}
	d := listedDuration(reps...)
	m["/index.mpd"] = dash.MPD{Type: "static", MediaPresentationDuration: d, Periods: []dash.Period{{ID: "p0", Duration: d, AdaptationSets: sets}}}.Encode()
	c, err := ReadDASH(context.Background(), files(t, m)+"/index.mpd", ReadOptions{Once: true, AudioLanguage: want})
	require.NoError(t, err)
	assert.NotZero(t, countKind(c.Frames, media.KindAudio))
	return c
}

func TestReadDASHAudioLanguages(t *testing.T) {
	oneAudio := func(sets []dash.AdaptationSet) { sets[2].Representations = nil }
	for _, tc := range []struct {
		name string
		want string
		edit func(sets []dash.AdaptationSet)
		got  []string
		viol int
	}{
		{"audio set", "", func(s []dash.AdaptationSet) { oneAudio(s); s[1].Lang = "vi" }, []string{"vi"}, 0},
		{"audio set, expected", "vi", func(s []dash.AdaptationSet) { oneAudio(s); s[1].Lang = "vi" }, []string{"vi"}, 0},
		{"video set ignored", "vi", func(s []dash.AdaptationSet) { oneAudio(s); s[0].Lang = "en"; s[1].Lang = "vi" }, []string{"vi"}, 0},
		{"mimeType only", "vi", func(s []dash.AdaptationSet) {
			oneAudio(s)
			s[1].ContentType, s[1].Lang = "", "en"
		}, []string{"en"}, 1},
		{"representation mimeType", "vi", func(s []dash.AdaptationSet) {
			oneAudio(s)
			s[1].ContentType, s[1].MimeType, s[1].Lang = "", "", "en"
			s[1].Representations[0].MimeType = "audio/mp4"
		}, []string{"en"}, 1},
		{"not audio", "vi", func(s []dash.AdaptationSet) {
			// No contentType and no audio mimeType: not an audio set, so
			// the MPD has no audio.
			oneAudio(s)
			s[1].ContentType, s[1].MimeType, s[1].Lang = "", "", "en"
		}, nil, 0},
		{"unlabelled extra set", "vi", func(s []dash.AdaptationSet) { s[1].Lang = "vi" }, []string{"vi"}, 0},
		{"unlabelled only", "vi", oneAudio, nil, 1},
		{"unlabelled, no option", "", oneAudio, nil, 0},
		{"bad syntax", "", func(s []dash.AdaptationSet) { oneAudio(s); s[1].Lang = "e" }, []string{"e"}, 1},
		{"private use", "", func(s []dash.AdaptationSet) { oneAudio(s); s[1].Lang = "x-klingon" }, []string{"x-klingon"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := langMPD(t, tc.want, tc.edit)
			assert.Equal(t, tc.got, c.AudioLanguages)
			vs := langViolations(c.Violations)
			assert.Len(t, c.Violations, len(vs), "%v", c.Violations)
			assert.Len(t, vs, tc.viol, "%v", vs)
		})
	}

	t.Run("polling", func(t *testing.T) {
		// The MPD says "vi", then "en" twice (the last static, to end the
		// read): both are listed, and each violation is reported once.
		m := map[string][]byte{}
		vsegs := videoSegs(t)
		asegs := audioSegs(t, vsegs)
		v := dashRepFiles(t, m, "v", vsegs, nil, 1)
		a := dashRepFiles(t, m, "a", asegs, nil, 1)
		mpd := func(typ, lang string) []byte {
			// The static one is final: its durations are written
			// (RuleVODFinal).
			var d dash.Duration
			if typ == "static" {
				d = listedDuration(v, a)
			}
			return dash.MPD{Type: typ, MinimumUpdatePeriod: dash.Duration(10 * time.Millisecond), MediaPresentationDuration: d, Periods: []dash.Period{{
				ID: "p0", Duration: d, AdaptationSets: []dash.AdaptationSet{
					{ContentType: "video", MimeType: "video/mp4", Representations: []dash.Representation{v}},
					{ContentType: "audio", MimeType: "audio/mp4", Lang: lang, Representations: []dash.Representation{a}},
				},
			}}}.Encode()
		}
		var mu sync.Mutex
		n := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/index.mpd" {
				mu.Lock()
				n++
				k := n
				mu.Unlock()
				switch k {
				case 1:
					_, _ = w.Write(mpd("dynamic", "vi"))
				case 2:
					_, _ = w.Write(mpd("dynamic", "en"))
				default:
					_, _ = w.Write(mpd("static", "en"))
				}
				return
			}
			b, ok := m[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(b)
		}))
		t.Cleanup(srv.Close)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		c, err := ReadDASH(ctx, srv.URL+"/index.mpd", ReadOptions{Duration: time.Hour, AudioLanguage: "vi"})
		require.NoError(t, err)
		assert.Equal(t, 3, n)
		assert.Equal(t, []string{"vi", "en"}, c.AudioLanguages)
		vs := langViolations(c.Violations)
		assert.Len(t, c.Violations, len(vs), "%v", c.Violations)
		// (b) "en" is not "vi", once though two versions say "en"; no (c)
		// beside it.
		require.Len(t, vs, 1, "%v", vs)
		assert.Contains(t, vs[0].Detail, `"en"`)
		assert.Contains(t, vs[0].Detail, `"vi"`)
	})
}
