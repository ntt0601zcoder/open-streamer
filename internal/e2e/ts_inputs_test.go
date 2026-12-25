package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/httpts"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

// The TS-family inputs (file, UDP, RTP, SRT, HTTP-TS, HLS pull, our own
// outputs) and the TS demuxer's PMT, open-GOP and reordered-PES cases.
//
// The TS input scenarios run each TS-family input, fed by ffmpeg or by our own
// outputs, through a pipeline into a hub, and check the frames that a hub
// subscriber collects.
//
// The reordered-PES scenario feeds the UDP input from a fixture repacked with
// several access units to a PES, through a pipeline into a hub, and checks the
// frames that a hub subscriber collects.

// lateJoin is when the rows fed by our outputs connect: mid-GOP, so the
// output starts them with a burst of the GOP so far.
const lateJoin = 3500 * time.Millisecond

// assertWithinGOP checks that got has, per kind, as many frames as want
// within one GOP's worth.
func assertWithinGOP(t *testing.T, want, got kindMap) {
	t.Helper()
	for k, tol := range map[media.Kind]int{media.KindVideo: gopVideo, media.KindAudio: gopAudio} {
		key := epochKind{1, k}
		require.Positive(t, want[key], "source %v frames", k)
		assert.InDelta(t, want[key], got[key], float64(tol), "%v frames: want %s, got %s", k, want, got)
	}
}

// waitFiles waits until every named file exists in dir.
func waitFiles(t *testing.T, dir string, names ...string) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, n := range names {
			if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
				return false
			}
		}
		return true
	}, 15*time.Second, 50*time.Millisecond, "files %v in the directory", names)
}

// ourSource runs the live clip, paced, through a pipeline into a hub. At
// the clip's end it closes ended, then the hub, so that a reader failing on
// the hub's end finds the source ended. tap collects every frame written.
func ourSource(t *testing.T, clip string) (h *hub.Hub, tap *collector, ended <-chan struct{}) {
	t.Helper()
	h = hub.New(hub.Options{})
	tap = collect(h, "tap")
	end, exited := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer close(exited)
		err := pipeline.New(h, pipeline.Options{
			Inputs: []string{fileURL(clip, "")},
			Parse:  ingest.ParseDev,
			OpenInput: func(ctx context.Context, in ingest.Input) (ingest.Reader, error) {
				return ingest.OpenDev(ctx, in, ingest.Env{})
			},
			EndOnEOF: true,
		}).Run(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("source pipeline: %v", err)
		}
		close(end)
		h.Close()
	}()
	t.Cleanup(func() {
		cancel()
		<-exited
		<-tap.done
	})
	return h, tap, end
}

// joinedSource is ourSource with a lookup for the stream "src" that records
// the frames the tap had taken at the first lookup: the subscriber's join.
type joinedSource struct {
	h       *hub.Hub
	tap     *collector
	ended   <-chan struct{}
	started time.Time

	mu    sync.Mutex
	since kindMap
}

func newJoinedSource(t *testing.T, clip string) *joinedSource {
	t.Helper()
	s := &joinedSource{started: time.Now()}
	s.h, s.tap, s.ended = ourSource(t, clip)
	return s
}

// waitMidGOP waits until lateJoin has passed since the source started and
// the tap is in the middle of a GOP, so that a reader joining now starts
// with a burst of part of a GOP however loaded the machine is: a join near a
// keyframe could subscribe after the next one, missing frames counted from
// the lookup on.
func (s *joinedSource) waitMidGOP(t *testing.T) {
	t.Helper()
	time.Sleep(time.Until(s.started.Add(lateJoin)))
	require.Eventually(t, func() bool {
		n := s.tap.sinceKey()
		return n >= gopVideo/4 && n <= gopVideo/2
	}, 10*time.Second, time.Millisecond, "the source mid-GOP")
}

func (s *joinedSource) lookup(name string) (*hub.Hub, bool) {
	if name != "src" {
		return nil, false
	}
	s.mu.Lock()
	if s.since == nil {
		s.since = s.tap.counts()
	}
	s.mu.Unlock()
	return s.h, true
}

// afterJoin returns the frames per kind written from the join to the end.
func (s *joinedSource) afterJoin(t *testing.T) kindMap {
	t.Helper()
	<-s.ended
	<-s.tap.done
	s.mu.Lock()
	defer s.mu.Unlock()
	require.NotNil(t, s.since, "the source was looked up")
	out := s.tap.counts()
	for k, n := range s.since {
		out[k] -= n
	}
	return out
}

// flushWriter flushes each write to the client, and records whether a
// write or flush failed: the client went away.
type flushWriter struct {
	w      io.Writer
	rc     *http.ResponseController
	failed atomic.Bool
}

func (f *flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err == nil {
		err = f.rc.Flush()
	}
	if err != nil {
		f.failed.Store(true)
	}
	return n, err //nolint:wrapcheck // io.Writer contract
}

// everyRow is one input of TestTSEveryInput. prepare starts the row's
// source, or its run when the run listens; the start it returns is called
// once every row has prepared, so that the rows' waits overlap, and starts
// whatever remains.
type everyRow struct {
	name    string
	live    bool
	burst   bool // the source starts the input with a burst from its GOP cache
	bounds  rowBounds
	prepare func() (start func() rowRun)
}

// rowRun is a started row: its run, and a function that waits for the
// source's end and returns the source's frame counts.
type rowRun struct {
	r      *pipelineRun
	source func(t *testing.T) kindMap
}

// TestTSEveryInput runs every TS-family input once. The live rows read the 36 s
// live clip from ffmpeg in real time, or join our outputs fed by it 3.5 s in,
// mid-GOP, and must read for liveSpan with drift evaluated and no drift epoch.
// Each row delivers one epoch of clean frames, counted against the source's
// (the whole clip for the rows fed by ffmpeg and the file row, what the source
// hub received from the join on for the rows fed by our outputs) within the
// row's bounds (rowBounds; the Clock drops one audio frame presented before the
// first keyframe, which is accounted for):
//   - file: exact.
//   - UDP, HTTP and HLS: at most 3 frames short. A TS demuxer holds back
//     the last video frames at a source that goes quiet (Task 12).
//   - UDP over RTP: at most 10 audio frames short. ffmpeg's rtp_mpegts
//     muxer never sends its last audio PES (about ten AAC frames; ffprobe
//     on the payloads it sends counts the same).
//   - SRT: at most 0.75 s short; 0.512 s (24 audio frames, 9 video) on
//     every run measured. ffmpeg closes the connection as soon as it has
//     sent the clip: the packets still inside the receiver's latency window
//     are not delivered, the demuxer's held-back video goes with them, and
//     audio loses whole PES of several frames. 0.75 s stays under one GOP,
//     so a lost GOP still fails.
//   - Our outputs: at most 3 frames short, and at most one GOP over: they
//     start with a burst of the GOP so far.
//
// The rows run at the same time (Ruling R-PF3). They are started from the
// test itself rather than as parallel subtests, so that -parallel, which
// defaults to the CPU count, does not queue rows that mostly wait on real
// time; each row's checks then run in its own subtest. So -run selecting
// one row still starts every row; that is accepted.
func TestTSEveryInput(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg", "udp", "rtp", "srt")
	clip := liveClip(t, ffmpeg)
	data, err := os.ReadFile(clip)
	require.NoError(t, err)
	src := demuxCounts(t, data)
	whole := func(*testing.T) kindMap { return src }
	ffIn := []string{"-re", "-i", clip, "-c", "copy"}
	ffSource := func(f *ffmpegProc) func(t *testing.T) kindMap {
		return func(t *testing.T) kindMap {
			t.Helper()
			f.requireExited(t)
			return src
		}
	}

	udpRow := func(rtp bool) func() func() rowRun {
		return func() func() rowRun {
			port := freeUDPPort(t)
			r := startRun(t, runOptions{inputs: []string{fmt.Sprintf("udp://@:%d", port)}})
			return func() rowRun {
				waitBound(t, port)
				out := []string{"-f", "mpegts", fmt.Sprintf("udp://127.0.0.1:%d?pkt_size=1316", port)}
				if rtp {
					out = []string{"-f", "rtp_mpegts", fmt.Sprintf("rtp://127.0.0.1:%d?rtcpport=%d", port, freeUDPPort(t))}
				}
				f := startFFmpeg(t, ffmpeg, slices.Concat(ffIn, out)...)
				r.endWith(f.done)
				return rowRun{r, ffSource(f)}
			}
		}
	}
	// hlsRow has ffmpeg write a live HLS stream to out, waits for the files
	// listed, and pulls the playlist.
	hlsRow := func(playlist, out string, files []string, args ...string) func() func() rowRun {
		return func() func() rowRun {
			dir := t.TempDir()
			srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
			t.Cleanup(srv.Close)
			f := startFFmpeg(t, ffmpeg, slices.Concat([]string{"-re", "-i", clip}, args, []string{
				"-f", "hls", "-hls_time", "2", "-hls_list_size", "0", "-hls_flags", "temp_file",
				filepath.Join(dir, out),
			})...)
			return func() rowRun {
				waitFiles(t, dir, files...)
				r := startRun(t, runOptions{inputs: []string{srv.URL + "/" + playlist}})
				r.endWith(f.done)
				return rowRun{r, ffSource(f)}
			}
		}
	}
	// ourRow joins a source hub through the input that url and env make of
	// it, lateJoin after the source started.
	ourRow := func(input func(s *joinedSource) (string, ingest.Env)) func() func() rowRun {
		return func() func() rowRun {
			s := newJoinedSource(t, clip)
			return func() rowRun {
				s.waitMidGOP(t)
				u, env := input(s)
				r := startRun(t, runOptions{inputs: []string{u}, env: env})
				r.endWith(s.ended)
				return rowRun{r, s.afterJoin}
			}
		}
	}

	var (
		exact  rowBounds
		tsTail = rowBounds{short: kindTol{3, 3}}
		rtp    = rowBounds{short: kindTol{3, 10}}
		srt    = rowBounds{short: within(750 * time.Millisecond)}
		burst  = rowBounds{short: kindTol{3, 3}, over: kindTol{gopVideo, gopAudio}}
	)
	rows := []everyRow{
		{"file", false, false, exact, func() func() rowRun {
			return func() rowRun {
				return rowRun{startRun(t, runOptions{inputs: []string{fileURL(clip, "pace=0")}}), whole}
			}
		}},
		{"udp", true, false, tsTail, udpRow(false)},
		{"udp-rtp", true, false, rtp, udpRow(true)},
		{"srt-caller", true, false, srt, func() func() rowRun {
			port := freeUDPPort(t)
			f := startFFmpeg(t, ffmpeg, slices.Concat(ffIn, []string{
				"-f", "mpegts", fmt.Sprintf("srt://127.0.0.1:%d?mode=listener&latency=200000", port),
			})...)
			return func() rowRun {
				waitBound(t, port)
				r := startRun(t, runOptions{inputs: []string{fmt.Sprintf("srt://127.0.0.1:%d?mode=caller&latency=200", port)}})
				r.endWith(f.done)
				return rowRun{r, ffSource(f)}
			}
		}},
		{"srt-listener", true, false, srt, func() func() rowRun {
			port := freeUDPPort(t)
			r := startRun(t, runOptions{inputs: []string{
				fmt.Sprintf("srt://127.0.0.1:%d?mode=listener&streamid=cam&latency=200", port),
			}})
			return func() rowRun {
				waitBound(t, port)
				f := startFFmpeg(t, ffmpeg, slices.Concat(ffIn, []string{
					"-f", "mpegts", fmt.Sprintf("srt://127.0.0.1:%d?mode=caller&streamid=cam&latency=200000", port),
				})...)
				r.endWith(f.done)
				return rowRun{r, ffSource(f)}
			}
		}},
		{"http-ts", true, false, tsTail, func() func() rowRun {
			// The handler streams ffmpeg's output; ended closes before the
			// response ends. A client that goes away first (the run
			// cancelled on a failure path) kills ffmpeg: no error then.
			ended := make(chan struct{})
			var once sync.Once
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				defer once.Do(func() { close(ended) })
				w.Header().Set("Content-Type", "video/mp2t")
				rc := http.NewResponseController(w)
				w.WriteHeader(http.StatusOK)
				if err := rc.Flush(); err != nil {
					if req.Context().Err() == nil {
						t.Errorf("flush: %v", err)
					}
					return
				}
				cmd := exec.CommandContext(req.Context(), ffmpeg, slices.Concat(
					[]string{"-hide_banner", "-loglevel", "error", "-nostdin"}, ffIn,
					[]string{"-flush_packets", "1", "-f", "mpegts", "pipe:1"})...)
				var stderr bytes.Buffer
				out := &flushWriter{w: w, rc: rc}
				cmd.Stdout, cmd.Stderr = out, &stderr
				if err := cmd.Run(); err != nil && req.Context().Err() == nil && !out.failed.Load() {
					t.Errorf("ffmpeg: %v: %s", err, e2eShow(stderr.String()))
				}
			}))
			t.Cleanup(srv.Close)
			return func() rowRun {
				r := startRun(t, runOptions{inputs: []string{srv.URL + "/live.ts"}})
				r.endWith(ended)
				return rowRun{r, func(t *testing.T) kindMap {
					t.Helper()
					select {
					case <-ended:
					case <-time.After(10 * time.Second):
						t.Fatal("the http-ts source did not end")
					}
					return src
				}}
			}
		}},
		{"http-ts-ours", true, true, burst, ourRow(func(s *joinedSource) (string, ingest.Env) {
			srv := httptest.NewServer(httpts.Handler(s.lookup, 0))
			t.Cleanup(srv.Close)
			return srv.URL + "/live/src/stream.ts", ingest.Env{}
		})},
		{"hls-ts", true, false, tsTail, hlsRow("index.m3u8", "index.m3u8", []string{"index.m3u8"}, "-c", "copy")},
		{"hls-fmp4-audio-rendition", true, false, tsTail, hlsRow("master.m3u8", "stream_%v.m3u8",
			[]string{"master.m3u8", "stream_0.m3u8", "stream_1.m3u8"},
			"-map", "0:v", "-map", "0:a", "-c", "copy", "-bsf:a", "aac_adtstoasc",
			"-hls_segment_type", "fmp4", "-master_pl_name", "master.m3u8",
			"-var_stream_map", "v:0,agroup:aud a:0,agroup:aud,default:yes")},
		{"copy", true, true, burst, ourRow(func(s *joinedSource) (string, ingest.Env) {
			return "copy://src", ingest.Env{Lookup: s.lookup}
		})},
	}
	begin := time.Now()
	starts := make([]func() rowRun, len(rows))
	for i, row := range rows {
		starts[i] = row.prepare()
	}
	runs := make([]rowRun, len(rows))
	for i, start := range starts {
		runs[i] = start()
	}
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rr := runs[i]
			rr.r.check(t, []uint32{1})
			want := rr.source(t)
			got := rr.r.col.counts()
			assertRowCounts(t, want, got, rr.r.stats.Clock, row.bounds)
			assert.Zero(t, rr.r.stats.Switches)
			if row.live {
				assert.GreaterOrEqual(t, rr.r.col.span(), liveSpan, "read time")
				// DriftBreaks == 0 means something only if drift was judged.
				assert.Positive(t, rr.r.stats.Clock.DriftEvaluations, "drift evaluated")
			}
			if row.burst {
				video := epochKind{1, media.KindVideo}
				assert.Greater(t, got[video], want[video], "the GOP burst at the join is delivered")
			}
			t.Logf("source %s, delivered %s over %v; clock %+v; failures %v; done %v after the start",
				want, got, rr.r.col.span().Round(time.Millisecond), rr.r.stats.Clock, rr.r.failures(),
				time.Since(begin).Round(time.Millisecond))
		})
	}
}

// udpFixtureRun sends a fixture over UDP in real time into a pipeline
// listening for it, and returns the run once its source has ended; the run
// ends when the input stalls.
func udpFixtureRun(t *testing.T, name string, open func(context.Context, string) (ingest.Reader, error)) *pipelineRun {
	t.Helper()
	port := freeUDPPort(t)
	r := startRun(t, runOptions{inputs: []string{fmt.Sprintf("udp://@:%d", port)}, open: open})
	waitBound(t, port)
	r.endWith(sendTS(t, port, fixtureBytes(t, name)))
	return r
}

// TestTSPMTChange sends h264_aac_pmtchange.ts over UDP: the PMT change
// that moves every track to new PIDs is one epoch change, and every track
// carries on.
func TestTSPMTChange(t *testing.T) {
	t.Parallel()
	start := time.Now()
	r := udpFixtureRun(t, "h264_aac_pmtchange.ts", nil)
	r.check(t, []uint32{1, 2})
	want := demuxCounts(t, fixtureBytes(t, "h264_aac_pmtchange.ts"))
	got := r.col.counts()
	assertWithinGOP(t, want, got)
	per := kindCounts(r.col.frames)
	for _, k := range []epochKind{{1, media.KindVideo}, {1, media.KindAudio}, {2, media.KindVideo}, {2, media.KindAudio}} {
		assert.Positive(t, per[k], "epoch %d %v", k.epoch, k.kind)
	}
	t.Logf("source %s, delivered %s; clock %+v; took %v", want, per, r.stats.Clock, time.Since(start).Round(time.Millisecond))
}

// tapReader records the frames its reader returns before Close. A TS reader
// returns the frames its demuxer still holds once closed; the pipeline that
// closed it never takes them.
type tapReader struct {
	ingest.Reader

	mu     sync.Mutex
	closed bool
	frames []media.Frame
}

func (r *tapReader) Read() (ingest.Frame, error) {
	f, err := r.Reader.Read()
	r.mu.Lock()
	if err == nil && !r.closed {
		r.frames = append(r.frames, f.Frame)
	}
	r.mu.Unlock()
	return f, err //nolint:wrapcheck // the reader's errors pass through
}

func (r *tapReader) Close() error {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	return r.Reader.Close() //nolint:wrapcheck // the reader's errors pass through
}

// TestTSOpenGOP sends h264_opengop_midgop.ts, an H.264 open-GOP feed cut
// mid-GOP, over UDP: video starts at its first recovery point (PTS 57600
// from the start of the file, testdata/fixtures/README.md), the leading
// pictures of that GOP are dropped, and every later video frame is
// delivered.
func TestTSOpenGOP(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var taps []*tapReader
	r := udpFixtureRun(t, "h264_opengop_midgop.ts", func(ctx context.Context, u string) (ingest.Reader, error) {
		rd, err := ingest.OpenDev(ctx, ingest.Input{URL: u}, ingest.Env{})
		if err != nil {
			return nil, err //nolint:wrapcheck // the pipeline wraps it
		}
		tr := &tapReader{Reader: rd}
		mu.Lock()
		taps = append(taps, tr)
		mu.Unlock()
		return tr, nil
	})
	r.check(t, []uint32{1})
	require.Len(t, taps, 1, "one open")

	// The reader's video frames: the first is the recovery point.
	var src []media.Frame
	for _, f := range taps[0].frames {
		if f.Kind() == media.KindVideo {
			src = append(src, f)
		}
	}
	require.NotEmpty(t, src)
	key := src[0]
	require.True(t, key.Key, "the reader starts video at a key")
	assert.Equal(t, int64(57600), key.PTS, "the first recovery point")

	// Delivered video, in source time: the key, then every frame presented
	// after it; the leading pictures presented before it are dropped.
	var got []int64
	for _, f := range r.col.frames {
		if f.Kind() == media.KindVideo {
			got = append(got, f.PTS)
		}
	}
	require.NotEmpty(t, got)
	off := got[0] - key.PTS
	for i := range got {
		got[i] -= off
	}
	var want []int64
	leading := 0
	for _, f := range src {
		if f.PTS < key.PTS {
			leading++
			continue
		}
		want = append(want, f.PTS)
	}
	assert.Equal(t, want, got)
	assert.Equal(t, 2, leading, "leading pictures of the first GOP")
	assert.Equal(t, uint64(leading), r.stats.Clock.DroppedRASL)
	t.Logf("%d video frames read, %d delivered, %d leading dropped; clock %+v", len(src), len(got), leading, r.stats.Clock)
}

// repackPES writes the video frames as MPEG-TS with per access units in each
// PES, carrying only the first unit's PTS and DTS and a PCR just before
// its DTS (so that sendTS paces it). The first PES also carries the
// parameter sets: frames hold none.
func repackPES(t *testing.T, stype uint8, frames []media.Frame, per int) []byte {
	t.Helper()
	const (
		pid = 0x100
		off = 900000
	)
	var buf bytes.Buffer
	w := mpegts.NewWriter(&buf)
	require.NoError(t, w.SetProgram(mpegts.PMT{PCRPID: pid, Streams: []mpegts.Stream{{PID: pid, Type: stype}}}))
	require.NoError(t, w.WriteTables())
	cfg := frames[0].Config
	for i := 0; i < len(frames); i += per {
		var data []byte
		add := func(n []byte) { data = append(append(data, 0, 0, 0, 1), n...) }
		if i == 0 {
			for _, set := range [][][]byte{cfg.VPS, cfg.SPS, cfg.PPS} {
				for _, n := range set {
					add(n)
				}
			}
		}
		for _, f := range frames[i:min(i+per, len(frames))] {
			for _, n := range f.Data {
				add(n)
			}
		}
		f := frames[i]
		require.NoError(t, w.WritePES(pid, data, mpegts.PESOptions{
			PTS: f.PTS + off, DTS: f.DTS + off, HasDTS: f.DTS != f.PTS,
			RandomAccess: f.Key, PCR: f.DTS + off - 4500, Video: true,
		}))
	}
	return buf.Bytes()
}

// TestTSReorderedPES sends h264_pyramid.ts's video over UDP packed three
// access units to a PES, each PES carrying only its first unit's timestamps.
// The TS reader recovers the other units with the picture order counts, once
// it has calibrated them: of the 150 units, all but the 8 the calibration
// and the POC resets (IDRs at 25, 50, 100, 125) cost are delivered (the
// ts package's TestVideoPESManyAUsReordered pins which), and the frames
// are clean.
func TestTSReorderedPES(t *testing.T) {
	t.Parallel()
	d, err := ts.NewDemuxerWithOptions(bytes.NewReader(fixtureBytes(t, "h264_pyramid.ts")), ts.DemuxOptions{Remap: true})
	require.NoError(t, err)
	var src []media.Frame
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if f.Kind() == media.KindVideo {
			src = append(src, f)
		}
	}
	require.Len(t, src, 150)
	data := repackPES(t, 0x1b, src, 3)

	port := freeUDPPort(t)
	var rl readerLog
	r := startRun(t, runOptions{inputs: []string{fmt.Sprintf("udp://@:%d", port)}, open: rl.wrap(nil)})
	waitBound(t, port)
	r.endWith(sendTS(t, port, data))
	r.check(t, []uint32{1})

	st := rl.stats()
	got := r.col.counts()
	const (
		dropped   = 8
		heldAtEnd = 3 // the demuxer holds the last units back for reordering
	)
	assert.EqualValues(t, dropped, st["split_aus_reordered"], "units the calibration and POC resets drop")
	assert.EqualValues(t, len(src)-dropped-len(src)/3, st["split_aus_poc"], "units timed by POC")
	// Every delivered frame is a source unit with the source's timing (up
	// to a constant shift), and the units missing are the dropped ones and
	// the last frames the demuxer still holds when the source ends.
	out := r.col.frames
	require.NotEmpty(t, out)
	shift := out[0].PTS - src[0].PTS
	byPTS := map[int64]int{}
	for i, f := range src {
		byPTS[f.PTS] = i
	}
	idx := make([]int, 0, len(out))
	for k, f := range out {
		i, ok := byPTS[f.PTS-shift]
		require.True(t, ok, "frame %d: PTS %d is no source PTS", k, f.PTS-shift)
		assert.Equal(t, src[i].Data, f.Data, "unit %d", i)
		assert.Equal(t, src[i].Key, f.Key, "unit %d", i)
		idx = append(idx, i)
	}
	assert.True(t, slices.IsSorted(idx), "decode order")
	var missing []int
	for i := range src {
		if !slices.Contains(idx, i) {
			missing = append(missing, i)
		}
	}
	assert.Equal(t, []int{1, 2, 25, 26, 50, 100, 101, 125}, missing[:min(len(missing), dropped)], "dropped units")
	assert.LessOrEqual(t, len(missing), dropped+heldAtEnd, "units missing: %v", missing)
	assert.Equal(t, got[epochKind{1, media.KindVideo}], len(idx))
	t.Logf("source %d video units, delivered %s; clock %+v; reader %v", len(src), got, r.stats.Clock, st)
}
