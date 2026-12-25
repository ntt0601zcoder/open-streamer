package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// Transcoder runs: the ladders, the recorded renditions and their checks.

// baseLadder is the ladder of every transcode scenario: three encoded rungs and
// a copy of the source video, with the audio re-encoded to AAC at 96 kbps.
func baseLadder(binary string) transcode.Options {
	return transcode.Options{
		Binary: binary,
		Renditions: []transcode.Rendition{
			{Name: "t240", Video: transcode.Video{Height: 240, BitrateKbps: 600}},
			{Name: "t180", Video: transcode.Video{Height: 180, BitrateKbps: 300}},
			{Name: "t120", Video: transcode.Video{Height: 120, BitrateKbps: 150}},
			{Name: "src", Video: transcode.Video{Copy: true}},
		},
		Audio: transcode.Audio{BitrateKbps: 96},
		// The subscription holds a whole fixture, so the transcoder itself
		// never loses frames.
		Queue: 2048,
	}
}

// txLogger logs the transcoder's warnings into the test's output.
func txLogger(t *testing.T) *slog.Logger {
	return slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn}))
}

// hubRecorder records a rendition hub's deliveries as steps: each epoch's
// anchor, as the hub holds it when the epoch's first frame arrives, then
// the frames in delivery order.
type hubRecorder struct {
	done chan struct{}

	mu      sync.Mutex
	steps   []step
	lost    uint64
	missing []uint32 // epochs without an anchor at their first frame
}

func recordHub(h *hub.Hub) *hubRecorder {
	r := &hubRecorder{done: make(chan struct{})}
	sub := h.Subscribe("record", bigQueue)
	go func() {
		defer close(r.done)
		seen := map[uint32]bool{}
		for dl := range sub.C() {
			s := step{f: dl.Frame}
			if e := dl.Frame.Epoch; !seen[e] {
				seen[e] = true
				if a, ok := h.Anchor(e); ok {
					s.anchors = []media.Anchor{a}
				} else {
					r.mu.Lock()
					r.missing = append(r.missing, e)
					r.mu.Unlock()
				}
			}
			r.mu.Lock()
			r.steps = append(r.steps, s)
			r.lost += dl.Lost
			r.mu.Unlock()
		}
	}()
	return r
}

// transcodeRun is the recording of one transcoder run.
type transcodeRun struct {
	renditions   [][]step // per rendition, in opt.Renditions order
	presentation []step   // the presentation hub's; nil without opt.Presentation
	stats        transcode.Stats
}

// recordTranscode runs one transcoder with opt over src, written into the
// source hub, and records every rendition hub's deliveries as steps, and
// the presentation hub's too with opt.Presentation. hook, when not nil, is
// called with the transcoder before it runs, so it can subscribe to its
// hubs. Every recording must be whole: no loss and an anchor before every
// epoch; the presentation's must also hold every frame its merger wrote.
// The final stats are returned unchecked.
func recordTranscode(t *testing.T, src feed, opt transcode.Options, hook func(tr *transcode.Transcoder)) transcodeRun {
	t.Helper()
	h := hub.New(hub.Options{})
	if opt.Logger == nil {
		opt.Logger = txLogger(t)
	}
	tr, err := transcode.New(h, opt)
	require.NoError(t, err)
	recs := make([]*hubRecorder, 0, len(opt.Renditions))
	for _, rh := range tr.Hubs() {
		recs = append(recs, recordHub(rh))
	}
	var pres *hubRecorder
	if ph := tr.Presentation(); ph != nil {
		pres = recordHub(ph)
	}
	if hook != nil {
		hook(tr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), runLimit)
	defer cancel()
	runErr := make(chan error, 1)
	go func() { runErr <- tr.Run(ctx) }()
	require.Eventually(t, func() bool { return len(h.Stats()) > 0 }, 10*time.Second, time.Millisecond,
		"the transcoder subscribed")
	ferr := src(ctx, h)
	h.Close()
	require.NoError(t, <-runErr)
	require.NoError(t, ferr)
	out := transcodeRun{renditions: make([][]step, len(recs))}
	for i, r := range recs {
		out.renditions[i] = r.wait(t, opt.Renditions[i].Name)
	}
	out.stats = tr.Stats()
	if pres != nil {
		out.presentation = pres.wait(t, "presentation")
		require.EqualValues(t, out.stats.PresentationOut, len(out.presentation),
			"the presentation's recording holds every frame its merger wrote")
	}
	return out
}

// wait waits for the recorded hub to close and returns its steps, which
// must be whole: no loss and an anchor before every epoch.
func (r *hubRecorder) wait(t *testing.T, name string) []step {
	t.Helper()
	<-r.done
	require.Zero(t, r.lost, "%s: lost frames", name)
	require.Empty(t, r.missing, "%s: epochs without an anchor", name)
	require.NotEmpty(t, r.steps, name)
	return r.steps
}

// requireCleanRun checks that a transcoder run was clean: one child, no
// exit, no loss, nothing dropped.
func requireCleanRun(t *testing.T, st transcode.Stats) {
	t.Helper()
	require.EqualValues(t, 1, st.Spawns, "%+v", st)
	require.Zero(t, st.Exits, "%+v", st)
	require.Zero(t, st.Losses, "%+v", st)
	require.Zero(t, st.DroppedBeforeKey, "%+v", st)
	require.Zero(t, st.MergeDropped, "%+v", st)
}

// transcodeSteps runs one transcoder with opt over src, written into the
// source hub, and returns every rendition hub's deliveries as steps, in
// opt.Renditions order, with the transcoder's final stats. The run must be
// clean: one child, no exit, no loss, nothing dropped, an anchor before
// every epoch.
func transcodeSteps(t *testing.T, src feed, opt transcode.Options) ([][]step, transcode.Stats) {
	t.Helper()
	run := recordTranscode(t, src, opt, nil)
	for i, steps := range run.renditions {
		requireVideoFirst(t, stepFrames(steps), opt.Renditions[i].Name)
	}
	requireCleanRun(t, run.stats)
	return run.renditions, run.stats
}

// requireVideoFirst checks that each epoch of a rendition hub that has
// video starts, in hub order, with its video keyframe: no audio is written
// ahead of the rung's IDR (the child's audio leads its video by the
// encoder's delay), so a subscriber that joins on the IDR, through the GOP
// cache, gets the epoch's audio from the start.
func requireVideoFirst(t *testing.T, frames []media.Frame, name string) {
	t.Helper()
	first := map[uint32]media.Frame{}
	video := map[uint32]bool{}
	for _, f := range frames {
		if _, ok := first[f.Epoch]; !ok {
			first[f.Epoch] = f
		}
		video[f.Epoch] = video[f.Epoch] || f.Kind() == media.KindVideo
	}
	for e, f := range first {
		if video[e] {
			require.True(t, f.Kind() == media.KindVideo && f.Key,
				"%s: epoch %d starts with a frame of kind %d, PTS %d, not the video keyframe", name, e, f.Kind(), f.PTS)
		}
	}
}

// stepFrames returns the frames of steps.
func stepFrames(steps []step) []media.Frame {
	out := make([]media.Frame, len(steps))
	for i, s := range steps {
		out[i] = s.f
	}
	return out
}

// passDelta is pacedFeed's shift between passes: the largest per-track
// (last PTS + frame duration) minus the first DTS, so that every track of
// a pass starts after every track of the one before has ended. A track's
// frame duration is the smallest step between its sorted PTS.
func passDelta(frames []media.Frame) int64 {
	pts := map[int][]int64{}
	first := frames[0].DTS
	for _, f := range frames {
		pts[f.Track] = append(pts[f.Track], f.PTS)
		first = min(first, f.DTS)
	}
	var end int64
	for _, p := range pts {
		slices.Sort(p)
		var dur int64
		for i := 1; i < len(p); i++ {
			if d := p[i] - p[i-1]; d > 0 && (dur == 0 || d < dur) {
				dur = d
			}
		}
		end = max(end, p[len(p)-1]+dur)
	}
	return end - first
}

// pacedFeed replays steps at wall-clock pace: each frame is written at its
// epoch anchor's Wall + (DTS − Start), and a loop clip is repeated n times
// with the epochs and anchors of each pass shifted, as loopClip does for
// inputs. Recorded anchor Walls are rebased to the replay start, and each
// pass is shifted by Δ = the largest per-track (last PTS + duration) − the
// first DTS. A clip with one epoch and one config stays in that epoch on
// every pass. Otherwise pass k shifts epoch numbers by k × (epochs per pass)
// and adds anchors shifted by k × Δ.
func pacedFeed(steps []step, n int) feed {
	frames := stepFrames(steps)
	delta := passDelta(frames)
	minE, maxE := frames[0].Epoch, frames[0].Epoch
	configs := map[int]*media.TrackConfig{}
	oneConfig := true
	for _, f := range frames {
		minE, maxE = min(minE, f.Epoch), max(maxE, f.Epoch)
		if c, ok := configs[f.Track]; ok && c != f.Config {
			oneConfig = false
		}
		configs[f.Track] = f.Config
	}
	var epochShift uint32
	if minE != maxE || !oneConfig {
		epochShift = maxE - minE + 1
	}
	return func(ctx context.Context, h *hub.Hub) error {
		start := time.Now()
		var rebase time.Duration
		if len(steps[0].anchors) > 0 {
			rebase = start.Sub(steps[0].anchors[0].Wall)
		}
		anchors := map[uint32]media.Anchor{}
		for k := range n {
			shift := int64(k) * delta
			for _, s := range steps {
				if k == 0 || epochShift > 0 {
					for _, a := range s.anchors {
						a.Epoch += uint32(k) * epochShift
						a.Start += shift
						a.Wall = a.Wall.Add(rebase + media.ToDuration(shift))
						h.SetAnchor(a)
						anchors[a.Epoch] = a
					}
				}
				f := s.f
				f.Epoch += uint32(k) * epochShift
				f.PTS += shift
				f.DTS += shift
				if a, ok := anchors[f.Epoch]; ok {
					due := a.Wall.Add(media.ToDuration(f.DTS - a.Start))
					if d := time.Until(due); d > 0 {
						select {
						case <-ctx.Done():
							return ctx.Err()
						case <-time.After(d):
						}
					}
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				h.Write(f)
			}
		}
		return nil
	}
}

// txSource is the source feed of a fixture: its Clock steps, anchored at
// packT0, written at the fixture's own pace (each frame at its DTS after the
// first). Pacing matters to the copy renditions: their video goes straight
// to the merger while the child encodes the audio, and the merger holds a
// track for at most 2 s of stream time, which an unpaced feed spends at
// once.
func txSource(t *testing.T, name string) feed {
	t.Helper()
	steps := clockSteps(t, name, newFakeClock(packT0).Now)
	return func(ctx context.Context, h *hub.Hub) error {
		start := time.Now()
		first := steps[0].f.DTS
		for _, s := range steps {
			if d := time.Until(start.Add(media.ToDuration(s.f.DTS - first))); d > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(d):
				}
			}
			s.write(h)
		}
		return nil
	}
}

// txRun is one transcoder run over a fixture, shared by the scenarios that
// use it.
type txRun struct {
	steps [][]step // per rendition
	stats transcode.Stats
}

// feedScenario packages and serves a recorded rendition as pipelineScenario
// does a pipeline run, reads every output back, and checks that each
// carries every frame.
func feedScenario(t *testing.T, steps []step) (*live.Packager, string, map[string]conform.Capture) {
	t.Helper()
	clk := newFakeClock(packT0)
	fd := stepsFeed(steps)
	p, written := packFeed(t, fd, clk.Now)
	content := advance(t, p, clk)
	t.Logf("written %d frames %s, content %v, %d segments, %d epochs",
		len(written), kindCounts(written), content, len(p.Snapshot().Segments), len(p.Snapshot().Epochs))
	base := serve(t, p, fd)
	caps := readAll(t, base)
	assertComplete(t, caps, written)
	return p, base, caps
}

// videoFrames returns the video frames of frames.
func videoFrames(frames []media.Frame) []media.Frame {
	var out []media.Frame
	for _, f := range frames {
		if f.Kind() == media.KindVideo {
			out = append(out, f)
		}
	}
	return out
}

// keySet returns the sorted PTS of the video keyframes of frames.
func keySet(frames []media.Frame) []int64 {
	var out []int64
	for _, f := range videoFrames(frames) {
		if f.Key {
			out = append(out, f.PTS)
		}
	}
	slices.Sort(out)
	return out
}

// shiftedSource returns the source's frames as the source hub holds them,
// shifted by D.
func shiftedSource(t *testing.T, name string) []media.Frame {
	t.Helper()
	steps := clockSteps(t, name, newFakeClock(packT0).Now)
	out := make([]media.Frame, 0, len(steps))
	for _, s := range steps {
		f := s.f
		f.PTS += transcode.Delay
		f.DTS += transcode.Delay
		out = append(out, f)
	}
	return out
}

// bframeOutputs are the HTTP outputs ffprobe reads in the b-frames rows.
// Our MPD stays dynamic after the stream ends, so ffprobe reads the first
// 5 s of DASH (as in TestOutputsMatrix).
var bframeOutputs = []struct {
	name, path string
	extra      []string
}{
	{"hls-fmp4", "cmaf/master.m3u8", nil},
	{"hls-ts", "hls/index.m3u8", nil},
	{"dash", "cmaf/index.mpd", []string{"-read_intervals", "%+5"}},
	{"http-ts", "stream.ts", nil},
}

// testBFrames reads a rendition of h264_pyramid.ts back from the four
// HTTP outputs with conform and ffprobe, against ffprobe's reading of the
// source stream packaged the same way (probeBase), whose time origin on
// each output it shares.
//   - src (copied): pyramidRef's key flags and composition offsets, and
//     every packet D after the source stream's.
//   - an encoded rung: the PTS set is the source's + D, the DTS strictly
//     increase, and some packet has PTS > DTS.
func testBFrames(t *testing.T, steps []step, copied bool) {
	t.Helper()
	feedScenario(t, steps)
	ffprobe := testpeer.Require(t, "ffprobe")
	srcBase := probeBase(t, "h264_pyramid.ts")
	base := probeSteps(t, steps)
	ref := pyramidRef(t)
	srcVideo := videoFrames(stepFrames(clockSteps(t, "h264_pyramid.ts", time.Now)))
	want := map[int64]bool{}
	for _, f := range srcVideo {
		want[f.PTS+transcode.Delay] = true
	}
	const tol = 0.0015 // seconds, as assertReorder
	d := media.ToDuration(transcode.Delay).Seconds()
	for _, out := range bframeOutputs {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		srcPkts, err := probeVideoTimes(ctx, ffprobe, srcBase+out.path, out.extra...)
		require.NoError(t, err, out.name)
		pkts, err := probeVideoTimes(ctx, ffprobe, base+out.path, out.extra...)
		cancel()
		require.NoError(t, err, out.name)
		require.GreaterOrEqual(t, len(pkts), len(ref)/2, "%s: ffprobe read most of the clip", out.name)
		require.NotEmpty(t, srcPkts, out.name)
		if copied {
			reordered := assertReorder(t, ref, pkts, true)
			assert.Positive(t, reordered, out.name)
			require.LessOrEqual(t, len(pkts), len(srcPkts), out.name)
			for j, p := range pkts {
				require.InDelta(t, srcPkts[j].pts+d, p.pts, tol, "%s: packet %d pts is the source's + D", out.name, j)
				require.InDelta(t, srcPkts[j].dts+d, p.dts, tol, "%s: packet %d dts is the source's + D", out.name, j)
			}
			t.Logf("%s: %d packets, %d reordered, first at %.4f s, the source's at %.4f s", out.name, len(pkts),
				reordered, pkts[0].pts, srcPkts[0].pts)
			continue
		}
		// The output's time origin, from the source stream's first packet.
		origin := srcPkts[0].pts - float64(srcVideo[0].PTS)/90000
		got := map[int64]bool{}
		prev := math.Inf(-1)
		reordered := 0
		for j, p := range pkts {
			require.True(t, p.hasDTS, "%s: packet %d has a dts", out.name, j)
			tick := int64(math.Round((p.pts - origin) * 90000))
			require.True(t, want[tick], "%s: packet %d PTS %d is a source PTS + D", out.name, j, tick)
			got[tick] = true
			require.Greater(t, p.dts, prev, "%s: packet %d dts increasing", out.name, j)
			prev = p.dts
			if p.pts > p.dts+tol/3 {
				reordered++
			}
		}
		if len(pkts) == len(srcVideo) {
			assert.Len(t, got, len(want), "%s: the PTS set is the source's + D", out.name)
		}
		assert.Positive(t, reordered, "%s: packets with PTS > DTS", out.name)
		t.Logf("%s: %d packets, %d distinct PTS, %d with PTS > DTS", out.name, len(pkts), len(got), reordered)
	}
}

// probeSteps packages steps on the real clock with their epochs anchored in
// the past, as probeBase does, so that every segment is available, and
// serves them until the test ends. It returns the stream's base URL.
func probeSteps(t *testing.T, steps []step) string {
	t.Helper()
	var last int64
	for _, s := range steps {
		last = max(last, s.f.PTS)
	}
	t0 := time.Now().Add(-media.ToDuration(last) - 5*time.Second)
	re := slices.Clone(steps)
	shift := t0.Sub(steps[0].anchors[0].Wall)
	for i := range re {
		if len(re[i].anchors) == 0 {
			continue
		}
		re[i].anchors = slices.Clone(re[i].anchors)
		for j := range re[i].anchors {
			re[i].anchors[j].Wall = re[i].anchors[j].Wall.Add(shift)
		}
	}
	fd := stepsFeed(re)
	p, _ := packFeed(t, fd, time.Now)
	return serve(t, p, fd)
}

// abrLadder is baseLadder with the presentation hub.
func abrLadder(binary string) transcode.Options {
	opt := baseLadder(binary)
	opt.Presentation = true
	return opt
}

// lowFPS are the fixtures whose encoded rungs trail their source by
// MergeHold or more of stream time. The rendition hubs' mergers keep the
// fixed hold (M4a is frozen), so an encoded rendition's hub there can start
// with audio, ahead of its video: abrRuns does not require video first on
// the rendition hubs of these (Backlog: low-fps A/V interleave in the
// rendition hubs). The presentation is held to every requirement.
var lowFPS = map[string]bool{"h264_aac_15fps.ts": true, "h264_aac_10fps.ts": true}

// abrRun is one transcoder run over a fixture with the presentation on.
type abrRun struct {
	presentation []step
	renditions   [][]step // per rendition, in abrLadder order
}

// abrRuns transcodes each fixture once through abrLadder, in parallel.
// Each run must be clean as transcodeSteps requires, with nothing dropped
// by the presentation's merger, and every epoch of the presentation must
// start with rung 0's IDR, followed by the other rungs' IDRs at its PTS.
// The rendition hubs must start with video, except for lowFPS.
func abrRuns(t *testing.T, bin string, names ...string) map[string]abrRun {
	t.Helper()
	out := map[string]abrRun{}
	var mu sync.Mutex
	t.Run("transcode", func(t *testing.T) {
		for _, name := range names {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				start := time.Now()
				opt := abrLadder(bin)
				run := recordTranscode(t, txSource(t, name), opt, nil)
				for i, s := range run.renditions {
					if !lowFPS[name] {
						requireVideoFirst(t, stepFrames(s), opt.Renditions[i].Name)
					}
					t.Logf("%s: %s", opt.Renditions[i].Name, kindCounts(stepFrames(s)))
				}
				requireCleanRun(t, run.stats)
				require.Zero(t, run.stats.PresentationDropped, "%+v", run.stats)
				pres := stepFrames(run.presentation)
				requireVideoFirst(t, pres, "presentation")
				requireRungZeroFirst(t, pres, len(opt.Renditions))
				t.Logf("presentation: %s", trackCounts(pres))
				t.Logf("transcoded in %v; stats %+v", time.Since(start).Round(time.Millisecond), run.stats)
				mu.Lock()
				out[name] = abrRun{presentation: run.presentation, renditions: run.renditions}
				mu.Unlock()
			})
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	return out
}

// requireRungZeroFirst checks that each epoch of a presentation of n
// rungs starts, in hub order, with the IDRs of rungs 0 to n-1 at one PTS,
// rung 0's first (Task 2: a late subscriber's cache, anchored on track 0,
// then holds every rung's IDR).
func requireRungZeroFirst(t *testing.T, frames []media.Frame, n int) {
	t.Helper()
	first := map[uint32]int{} // epoch → index of its first frame
	for i, f := range frames {
		if _, ok := first[f.Epoch]; !ok {
			first[f.Epoch] = i
		}
	}
	for e, i := range first {
		require.GreaterOrEqual(t, len(frames)-i, n, "epoch %d", e)
		head := frames[i : i+n]
		for r, f := range head {
			require.True(t, f.Kind() == media.KindVideo && f.Key && f.Track == transcode.PresentationTrack(r) &&
				f.PTS == head[0].PTS,
				"epoch %d: frame %d of the epoch is track %d, kind %d, key %v, PTS %d; want rung %d's IDR at PTS %d",
				e, r, f.Track, f.Kind(), f.Key, f.PTS, r, head[0].PTS)
		}
	}
}

// epochTrackKey names one track of one epoch.
type epochTrackKey struct {
	epoch uint32
	track int
}

// trackCounts counts frames per epoch and track, for logs.
func trackCounts(frames []media.Frame) string {
	m := map[epochTrackKey]int{}
	for _, f := range frames {
		m[epochTrackKey{f.Epoch, f.Track}]++
	}
	keys := make([]epochTrackKey, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b epochTrackKey) int {
		if a.epoch != b.epoch {
			return int(a.epoch) - int(b.epoch)
		}
		return a.track - b.track
	})
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("e%d/t%d=%d", k.epoch, k.track, m[k]))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

// abrFormats are the outputs of an ABR presentation (ruling R-B2: no
// HTTP-TS).
var abrFormats = []struct{ name, path string }{
	{"hls-ts", "hls/index.m3u8"},
	{"hls-fmp4", "cmaf/master.m3u8"},
	{"dash", "cmaf/index.mpd"},
}

// abrScenario is one packaged and served ABR presentation.
type abrScenario struct {
	p       *live.Packager
	base    string
	caps    map[string]conform.Capture
	written []media.Frame // every frame written to the hub
	lost    uint64        // the packager subscription's Lost, summed
	losses  int           // deliveries with Lost > 0
}

// handBursts makes packABR's packager a slow consumer, as slowPackage
// does: every `every` writes, it is handed up to n deliveries.
type handBursts struct{ every, n int }

// packABR packages steps on a fake clock with live.Options{ABR: true}
// through a packager subscription of queue (0 = bigQueue), then serves the
// packager and reads every ABR output back once, with AlignedSequences.
// Without slow the packager runs concurrently with the unpaced writes and,
// with bigQueue, must lose nothing; with slow it is handed bursts on the
// writer's goroutine. Either way the packager must have no error and every
// segment Start must exceed the one before (ruling R-B8).
func packABR(t *testing.T, steps []step, queue int, slow *handBursts) abrScenario {
	t.Helper()
	if queue == 0 {
		queue = bigQueue
	}
	clk := newFakeClock(packT0)
	fd := stepsFeed(steps)
	h := hub.New(hub.Options{})
	sub := h.Subscribe("packager", queue)
	tap := h.Subscribe("tap", bigQueue)
	p := live.NewPackager(h, live.Options{Window: packWindow, Now: clk.Now, ABR: true})
	r := abrScenario{p: p}
	take := func(dl hub.Delivery) {
		if dl.Lost > 0 {
			r.lost += dl.Lost
			r.losses++
		}
		p.Handle(dl)
	}
	if slow != nil {
		for i, s := range steps {
			s.write(h)
			if (i+1)%slow.every != 0 {
				continue
			}
			for range slow.n {
				select {
				case dl := <-sub.C():
					take(dl)
				default:
				}
			}
		}
		h.Close()
		for dl := range sub.C() {
			take(dl)
		}
		p.End()
	} else {
		done := make(chan struct{})
		go func() {
			defer close(done)
			for dl := range sub.C() {
				take(dl)
			}
			p.End()
		}()
		require.NoError(t, fd(context.Background(), h))
		h.Close()
		<-done
	}
	for dl := range tap.C() {
		require.Zero(t, dl.Lost)
		r.written = append(r.written, dl.Frame)
	}
	require.Len(t, r.written, len(steps), "the hub delivered every frame from the start")
	require.Zero(t, p.Errors())
	require.Zero(t, p.FallbackAnchors())
	if queue == bigQueue {
		require.Zero(t, r.lost)
	}
	r.base, r.caps = serveABR(t, p, clk, fd, fmt.Sprintf("written %d frames %s; packager lost %d frames in %d losses",
		len(r.written), trackCounts(r.written), r.lost, r.losses))
	return r
}

// serveABR lists every segment of the ended ABR packager p (advancing clk),
// checks that every segment Start exceeds the one before (ruling R-B8),
// serves p (fd feeds stream.ts, which ABR outputs do not use) and reads
// every ABR output back with readABR. note heads the log line.
func serveABR(t *testing.T, p *live.Packager, clk *fakeClock, fd feed, note string) (string, map[string]conform.Capture) {
	t.Helper()
	content := advance(t, p, clk)
	snap := p.Snapshot()
	gaps := 0
	for i, seg := range snap.Segments {
		if i > 0 {
			prev := snap.Segments[i-1]
			require.Greater(t, seg.Start, prev.Start, "segment %d starts after segment %d", seg.Seq, prev.Seq)
		}
		gaps += len(snap.Tracks) - len(seg.Parts)
	}
	t.Logf("%s; content %v, %d segments, %d epochs, %d missing parts", note, content, len(snap.Segments),
		len(snap.Epochs), gaps)
	base := serve(t, p, fd)
	return base, readABR(t, base)
}

// feedABR packages steps with live.Options{ABR: true} through a packager
// subscription of queue (0 = bigQueue), serves them, and reads hls-ts
// (hls/index.m3u8), hls-fmp4 (cmaf/master.m3u8) and dash (cmaf/index.mpd)
// back with AlignedSequences, each free of violations.
//
//nolint:unparam // queue is part of the helper's contract for the player scenarios (Task 8)
func feedABR(t *testing.T, steps []step, queue int) (*live.Packager, string, map[string]conform.Capture) {
	t.Helper()
	r := packABR(t, steps, queue, nil)
	return r.p, r.base, r.caps
}

// readABR reads the ABR outputs back once with AlignedSequences, so the
// variant-aligned and variant-bandwidth rules apply, and checks that none
// has a violation.
func readABR(t *testing.T, base string) map[string]conform.Capture {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	opt := conform.ReadOptions{Once: true, AlignedSequences: true}
	out := map[string]conform.Capture{}
	for _, f := range abrFormats {
		var (
			c   conform.Capture
			err error
		)
		start := time.Now()
		if f.name == "dash" {
			c, err = conform.ReadDASH(ctx, base+f.path, opt)
		} else {
			c, err = conform.ReadHLS(ctx, base+f.path, opt)
		}
		require.NoError(t, err, f.name)
		assert.Empty(t, c.Violations, f.name)
		assert.NotEmpty(t, c.Frames, f.name)
		t.Logf("%-8s %4d frames in %v; per epoch/track %s; %d gaps; violations %v",
			f.name, len(c.Frames), time.Since(start).Round(time.Millisecond), trackCounts(c.Frames), c.HLSGaps, c.Violations)
		out[f.name] = c
	}
	return out
}

// byTrack splits frames by kind and track.
func byTrack(frames []media.Frame) (video, audio map[int][]media.Frame) {
	video, audio = map[int][]media.Frame{}, map[int][]media.Frame{}
	for _, f := range frames {
		switch f.Kind() {
		case media.KindVideo:
			video[f.Track] = append(video[f.Track], f)
		case media.KindAudio:
			audio[f.Track] = append(audio[f.Track], f)
		default:
		}
	}
	return video, audio
}

func sortedKeys(m map[int][]media.Frame) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// epochShape is what assertCompleteABR compares per track: per epoch, the
// frame count, the DTS relative to the epoch's first, and the first
// frame's picture size.
type epochShape struct {
	count         int
	dts           []int64
	width, height int
}

func shapes(frames []media.Frame) map[uint32]epochShape {
	byEpoch := map[uint32][]media.Frame{}
	for _, f := range frames {
		byEpoch[f.Epoch] = append(byEpoch[f.Epoch], f)
	}
	out := map[uint32]epochShape{}
	for e, fs := range byEpoch {
		dts := make([]int64, len(fs))
		for i, f := range fs {
			dts[i] = f.DTS
		}
		slices.Sort(dts)
		for i := len(dts) - 1; i >= 0; i-- {
			dts[i] -= dts[0]
		}
		s := epochShape{count: len(fs), dts: dts}
		if c := fs[0].Config; c != nil {
			s.width, s.height = c.Width, c.Height
		}
		out[e] = s
	}
	return out
}

// assertCompleteABR checks, per ABR format, that every written video frame
// of every track is captured once (capture video tracks, in order, are the
// presentation's video tracks, in order: per epoch the same count, DTS
// steps and picture size), and the audio track (the presentations have
// one) once per hls-ts variant, once in hls-fmp4 and in dash, with the
// same count and DTS steps per epoch. Formats missing from caps are not
// checked.
func assertCompleteABR(t *testing.T, caps map[string]conform.Capture, written []media.Frame) {
	t.Helper()
	wv, wa := byTrack(written)
	vtracks := sortedKeys(wv)
	require.LessOrEqual(t, len(wa), 1, "one audio track at most")
	var audio []media.Frame
	for _, tr := range sortedKeys(wa) {
		audio = wa[tr]
	}
	for _, f := range abrFormats {
		c, ok := caps[f.name]
		if !ok {
			continue
		}
		cv, ca := byTrack(c.Frames)
		ctracks := sortedKeys(cv)
		if !assert.Len(t, ctracks, len(vtracks), "%s: video tracks", f.name) {
			continue
		}
		for i, tr := range vtracks {
			assert.Equal(t, shapes(wv[tr]), shapes(cv[ctracks[i]]),
				"%s: video track %d (capture track %d)", f.name, tr, ctracks[i])
		}
		n := 1
		if f.name == "hls-ts" {
			n = len(vtracks)
		}
		if len(audio) == 0 {
			assert.Empty(t, ca, "%s: no audio", f.name)
			continue
		}
		if !assert.Len(t, ca, n, "%s: audio captures", f.name) {
			continue
		}
		want := shapes(audio)
		for tr, fs := range ca {
			assert.Equal(t, want, shapes(fs), "%s: audio capture track %d", f.name, tr)
		}
	}
}

// multivariant fetches and parses a multivariant playlist.
func multivariant(t *testing.T, u string) hls.MultivariantPlaylist {
	t.Helper()
	m, err := hls.ParseMultivariant(get(t, u))
	require.NoError(t, err)
	return m
}

// abrPlaylists returns the media playlist URLs of the ABR presentation at
// base: hls-ts its variants, hls-fmp4 its variants then its renditions.
func abrPlaylists(t *testing.T, base string) map[string][]string {
	t.Helper()
	variants := multivariant(t, base+"hls/index.m3u8").Variants
	ts := make([]string, 0, len(variants))
	for _, v := range variants {
		ts = append(ts, base+"hls/"+v.URI)
	}
	return map[string][]string{"hls-ts": ts, "hls-fmp4": cmafPlaylists(t, base)}
}

// discMSNs returns the media sequence numbers of pl's entries that carry
// EXT-X-DISCONTINUITY.
func discMSNs(pl hls.MediaPlaylist) []uint64 {
	var out []uint64
	for i, s := range pl.Segments {
		if s.Discontinuity {
			out = append(out, pl.MediaSequence+uint64(i))
		}
	}
	return out
}

// assertDiscontinuitiesAligned checks that every playlist of both HLS
// formats has its discontinuities at the same media sequence numbers, and
// returns them.
func assertDiscontinuitiesAligned(t *testing.T, base string) []uint64 {
	t.Helper()
	var ref []uint64
	refURL := ""
	for _, f := range []string{"hls-ts", "hls-fmp4"} {
		for _, u := range abrPlaylists(t, base)[f] {
			got := discMSNs(mediaPlaylist(t, u))
			if refURL == "" {
				ref, refURL = got, u
				continue
			}
			assert.Equal(t, ref, got, "discontinuities of %s against %s", u, refURL)
		}
	}
	return ref
}

// presentationTrackFrames returns the frames of presentation track tr.
func presentationTrackFrames(frames []media.Frame, tr int) []media.Frame {
	var out []media.Frame
	for _, f := range frames {
		if f.Track == tr {
			out = append(out, f)
		}
	}
	return out
}

// loopSteps returns steps looped n times as pacedFeed loops them, without
// pacing: pass k shifted by k × passDelta, and, for a clip with more than
// one epoch or config, its epochs shifted by k × (epochs per pass) with
// anchors to match.
func loopSteps(steps []step, n int) []step {
	frames := stepFrames(steps)
	delta := passDelta(frames)
	minE, maxE := frames[0].Epoch, frames[0].Epoch
	configs := map[int]*media.TrackConfig{}
	oneConfig := true
	for _, f := range frames {
		minE, maxE = min(minE, f.Epoch), max(maxE, f.Epoch)
		if c, ok := configs[f.Track]; ok && c != f.Config {
			oneConfig = false
		}
		configs[f.Track] = f.Config
	}
	var epochShift uint32
	if minE != maxE || !oneConfig {
		epochShift = maxE - minE + 1
	}
	out := make([]step, 0, n*len(steps))
	for k := range n {
		shift := int64(k) * delta
		for _, s := range steps {
			var anchors []media.Anchor
			if k == 0 || epochShift > 0 {
				for _, a := range s.anchors {
					a.Epoch += uint32(k) * epochShift
					a.Start += shift
					a.Wall = a.Wall.Add(media.ToDuration(shift))
					anchors = append(anchors, a)
				}
			}
			f := s.f
			f.Epoch += uint32(k) * epochShift
			f.PTS += shift
			f.DTS += shift
			out = append(out, step{anchors: anchors, f: f})
		}
	}
	return out
}

// pacedSteps writes steps at their own pace, as txSource writes a
// fixture: each frame at its DTS after the first.
func pacedSteps(steps []step) feed {
	return func(ctx context.Context, h *hub.Hub) error {
		start := time.Now()
		first := steps[0].f.DTS
		for _, s := range steps {
			if d := time.Until(start.Add(media.ToDuration(s.f.DTS - first))); d > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(d):
				}
			}
			s.write(h)
		}
		return nil
	}
}

// killAfterKeys kills tr's child once, after the n-th video keyframe has
// reached h, watching from a subscriber taken now. The returned channel
// yields the kill time and is closed once the watcher is done (also when h
// closes first, without a kill).
func killAfterKeys(t *testing.T, tr *transcode.Transcoder, h *hub.Hub, n int) <-chan time.Time {
	t.Helper()
	sub := h.Subscribe("killer", bigQueue)
	out := make(chan time.Time, 1)
	go func() {
		defer close(out)
		defer sub.Close()
		keys := 0
		for dl := range sub.C() {
			if dl.Frame.Kind() != media.KindVideo || !dl.Frame.Key {
				continue
			}
			if keys++; keys < n {
				continue
			}
			pid := tr.Stats().PID
			if pid <= 0 {
				t.Errorf("killAfterKeys: no child running at keyframe %d", keys)
				return
			}
			proc, err := os.FindProcess(pid)
			if err == nil {
				err = proc.Kill() // SIGKILL on Unix
			}
			if err != nil {
				t.Errorf("killAfterKeys: kill %d: %v", pid, err)
				return
			}
			out <- time.Now()
			return
		}
	}()
	return out
}

// playerPasses is how many times TestABRPlayers replays the
// presentation, at its pace, into each player's live packager: 4 (20 s), as
// TestTranscodeVLC, rather than 3. GStreamer 1.28's DASH client joins
// suggestedPresentationDelay (6 s) behind the live edge of a five-segment
// window (10.08 s), so at 4.08 s, and buffers 10 s before its first buffer:
// media up to 14.08 s, exactly the end of the last segment a 15 s replay
// closes (the open one never closes). VLC's DASH dump held 5.3 s of the
// 4 s it needs with 3.
const playerPasses = 4

// liveABR replays steps passes times at their pace (pacedFeed) into a hub
// packaged live, on the real clock, by an ABR packager subscribed before
// the first write, serves it as stream s, and returns the packager and the
// stream's base URL (ending in "/") once the hub has video and audio.
func liveABR(t *testing.T, steps []step, passes int) (*live.Packager, string) {
	t.Helper()
	var p *live.Packager
	done := make(chan struct{})
	r := startFeed(t, pacedFeed(steps, passes), func(h *hub.Hub) {
		p = live.NewPackager(h, live.Options{ABR: true})
		sub := h.Subscribe("packager", bigQueue)
		go func() {
			defer close(done)
			p.Run(context.Background(), sub)
		}()
	})
	t.Cleanup(func() {
		r.cancel()
		r.wait()
		<-done
	})
	origin := serveHTTP(t, "", map[string]*hub.Hub{"s": r.h}, map[string]*live.Packager{"s": p}, 0, nil)
	waitAV(t, r.h)
	return p, origin + "/live/s/"
}

// markPct is the image watermark's SizePct in every picture scenario.
const markPct = 25

// markTol is how far, per channel, a mark region's mean colour may be
// from magenta to count as carrying the mark.
const markTol = 40

// shotStep is the thumbnail interval of the picture scenarios, 2 s, in 90 kHz
// ticks.
const shotStep = 2 * media.ClockRate

// pictureLadder is the ladder of the watermark scenarios: baseLadder's three
// encoded rungs, each with Encoder set, and no copy rung, since a watermarked
// ladder may not copy its video (ruling R-C5).
func pictureLadder(binary, encoder string) transcode.Options {
	return transcode.Options{
		Binary: binary,
		Renditions: []transcode.Rendition{
			{Name: "t240", Video: transcode.Video{Height: 240, BitrateKbps: 600, Encoder: encoder}},
			{Name: "t180", Video: transcode.Video{Height: 180, BitrateKbps: 300, Encoder: encoder}},
			{Name: "t120", Video: transcode.Video{Height: 120, BitrateKbps: 150, Encoder: encoder}},
		},
		Audio: transcode.Audio{BitrateKbps: 96},
		Queue: 2048,
	}
}

// magentaPNG is a 64×64 opaque PNG of RGB 255,0,255: the image watermark.
func magentaPNG() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			img.SetNRGBA(x, y, color.NRGBA{255, 0, 255, 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err) // an in-memory encode of a valid image does not fail
	}
	return b.Bytes()
}

// imageMark is the image watermark of the picture scenarios.
func imageMark() *picture.Watermark {
	return &picture.Watermark{Image: magentaPNG(), SizePct: markPct, Position: picture.TopLeft}
}

// firstPicture muxes the first GOP of frames' video (from its first video
// keyframe to the next, in the order given) to a TS file with internal/ts,
// as track 0, and returns its first picture as ffmpeg decodes it (-frames:v
// 1 -f rawvideo -pix_fmt rgb24), at the keyframe's configured size.
func firstPicture(t *testing.T, ffmpeg string, frames []media.Frame) image.Image {
	t.Helper()
	video := videoFrames(frames)
	start := slices.IndexFunc(video, func(f media.Frame) bool { return f.Key })
	require.GreaterOrEqual(t, start, 0, "a video keyframe")
	gop := []media.Frame{video[start]}
	for _, f := range video[start+1:] {
		if f.Key {
			break
		}
		gop = append(gop, f)
	}
	return decodePictures(t, ffmpeg, gop, 1)[0]
}

// decodePictures muxes video, video frames in decode order that start on a
// keyframe and keep its config, to a TS file with internal/ts, as track 0,
// and returns the first n pictures ffmpeg decodes of it (all when n is 0),
// as rgb24 at the keyframe's configured size.
func decodePictures(t *testing.T, ffmpeg string, video []media.Frame, n int) []image.Image {
	t.Helper()
	require.NotEmpty(t, video)
	require.True(t, video[0].Key, "the frames start on a keyframe")
	cfg := video[0].Config
	require.NotNil(t, cfg, "the keyframe's config")
	var buf bytes.Buffer
	m, err := ts.NewMuxer(&buf, []*media.TrackConfig{cfg})
	require.NoError(t, err)
	for _, f := range video {
		f.Track = 0
		require.NoError(t, m.WriteFrame(f))
	}
	path := filepath.Join(t.TempDir(), "video.ts")
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o600))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	args := []string{"-nostdin", "-v", "error", "-i", path}
	if n > 0 {
		args = append(args, "-frames:v", strconv.Itoa(n))
	}
	args = append(args, "-f", "rawvideo", "-pix_fmt", "rgb24", "pipe:1")
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, e2eShow(stderr.String()))
	w, h := cfg.Width, cfg.Height
	size := w * h * 3
	require.NotZero(t, size)
	require.Zero(t, len(out)%size, "whole %dx%d rgb24 pictures; stderr %s", w, h, e2eShow(stderr.String()))
	if n > 0 {
		require.Len(t, out, n*size, "%d pictures of %dx%d; stderr %s", n, w, h, e2eShow(stderr.String()))
	}
	imgs := make([]image.Image, 0, len(out)/size)
	for ; len(out) > 0; out = out[size:] {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for i := range w * h {
			img.Pix[4*i], img.Pix[4*i+1], img.Pix[4*i+2], img.Pix[4*i+3] = out[3*i], out[3*i+1], out[3*i+2], 255
		}
		imgs = append(imgs, img)
	}
	return imgs
}

// markRegion is the mean RGB of the middle half, in each dimension, of the
// square a mark sizePct % of img's width occupies at pos, 2 % of img's
// height from its edges (picture.Margin), as the child places a square
// image watermark.
func markRegion(img image.Image, pos picture.Position, sizePct int) (r, g, b float64) {
	bd := img.Bounds()
	bw, bh := bd.Dx(), bd.Dy()
	side := int(math.Round(float64(bw) * float64(sizePct) / 100))
	m := picture.Margin(bh)
	var x, y int
	switch pos {
	case picture.TopLeft:
		x, y = m, m
	case picture.TopRight:
		x, y = bw-side-m, m
	case picture.BottomLeft:
		x, y = m, bh-side-m
	case picture.BottomRight:
		x, y = bw-side-m, bh-side-m
	case picture.Center:
		x, y = (bw-side)/2, (bh-side)/2
	}
	return regionAt(img, x, y, side)
}

// regionAt is the mean RGB of the middle half, in each dimension, of the
// square of side pixels whose corner is x, y.
func regionAt(img image.Image, x, y, side int) (r, g, b float64) {
	q := side / 4
	rect := image.Rect(x+q, y+q, x+side-q, y+side-q).Add(img.Bounds().Min)
	n := 0
	for py := rect.Min.Y; py < rect.Max.Y; py++ {
		for px := rect.Min.X; px < rect.Max.X; px++ {
			c := color.NRGBAModel.Convert(img.At(px, py)).(color.NRGBA)
			r += float64(c.R)
			g += float64(c.G)
			b += float64(c.B)
			n++
		}
	}
	return r / float64(n), g / float64(n), b / float64(n)
}

// marked reports whether img's mark region at pos is within markTol of
// magenta on every channel, and returns the region's colour for messages.
func marked(img image.Image, pos picture.Position) (bool, [3]float64) {
	return isMark(markRegion(img, pos, markPct))
}

// isMark is marked for a region's colour.
func isMark(r, g, b float64) (bool, [3]float64) {
	return math.Abs(r-255) <= markTol && g <= markTol && math.Abs(b-255) <= markTol, [3]float64{r, g, b}
}

// shotLog collects the shots of an OnShot callback.
type shotLog struct {
	mu    sync.Mutex
	shots []picture.Shot
}

func (l *shotLog) add(s picture.Shot) {
	l.mu.Lock()
	l.shots = append(l.shots, s)
	l.mu.Unlock()
}

func (l *shotLog) get() []picture.Shot {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.shots)
}

// decodeShot decodes s's JPEG, which must be s.Width × s.Height.
func decodeShot(t *testing.T, s picture.Shot) image.Image {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(s.JPEG))
	require.NoError(t, err, "shot at PTS %d", s.PTS)
	require.Equal(t, image.Pt(s.Width, s.Height), img.Bounds().Size(), "shot at PTS %d: decoded size", s.PTS)
	return img
}

// checkShots checks that every shot decodes to w × h and that, within an
// epoch, consecutive shots are at least shotStep apart and, when maxStep
// is positive, at most maxStep.
//
//nolint:unparam // the shot size is part of the helper's contract; every row so far shoots 160×120
func checkShots(t *testing.T, shots []picture.Shot, w, h int, maxStep int64) {
	t.Helper()
	pts := make([]int64, 0, len(shots))
	for i, s := range shots {
		pts = append(pts, s.PTS)
		decodeShot(t, s)
		assert.Equal(t, image.Pt(w, h), image.Pt(s.Width, s.Height), "shot %d", i)
		if i == 0 || shots[i-1].Epoch != s.Epoch {
			continue
		}
		d := s.PTS - shots[i-1].PTS
		assert.GreaterOrEqual(t, d, int64(shotStep), "shot %d: %d after shot %d", i, d, i-1)
		if maxStep > 0 {
			assert.LessOrEqual(t, d, maxStep, "shot %d: %d after shot %d", i, d, i-1)
		}
	}
	t.Logf("%d shots at PTS %v", len(shots), pts)
}

// clipInput is the fixture name repeated into one continuous clip (loopClip)
// of srvPasses times 6 s, whatever the fixture's length, as a VOD input. A
// scenario ends before the clip does, so its source is one epoch.
func clipInput(t *testing.T, ffmpeg, name string) string {
	t.Helper()
	passes := int(math.Ceil(srvPasses * 6 / fixtureSpan(t, name).Seconds()))
	return scratchURL(t, loopClip(t, ffmpeg, name, passes, 0))
}

// renditionProbe is a video stream as ffprobe reads it from an output.
type renditionProbe struct {
	Codec, Tag, Profile, PixFmt, SAR, DAR, FieldOrder string

	Level, Width, Height int
	BFrames              int     // has_b_frames: the reorder depth, 0 without B-frames
	FPS                  float64 // avg_frame_rate
}

// probeArgs are the options ffprobe needs before u: RTSP over TCP, since a
// lost UDP packet would cost the probe its parameter sets.
func probeArgs(u string) []string {
	if strings.HasPrefix(u, "rtsp://") {
		return []string{"-rtsp_transport", "tcp"}
	}
	return nil
}

// probeRendition is the first video stream ffprobe finds at u.
func probeRendition(t *testing.T, ffprobe, u string) renditionProbe {
	t.Helper()
	args := append([]string{
		"-v", "error", "-select_streams", "v:0", "-of", "json", "-show_entries",
		"stream=codec_name,codec_tag_string,profile,level,width,height,sample_aspect_ratio," +
			"display_aspect_ratio,avg_frame_rate,pix_fmt,field_order,has_b_frames",
	}, probeArgs(u)...)
	r := execFor(t, time.Minute, ffprobe, append(args, u)...)
	require.NoError(t, r.err, "ffprobe %s: %s", e2eScrub(u), e2eShow(r.stderr))
	var v struct {
		Streams []struct {
			Codec   string `json:"codec_name"`
			Tag     string `json:"codec_tag_string"`
			Profile string `json:"profile"`
			Level   int    `json:"level"`
			Width   int    `json:"width"`
			Height  int    `json:"height"`
			SAR     string `json:"sample_aspect_ratio"`
			DAR     string `json:"display_aspect_ratio"`
			Rate    string `json:"avg_frame_rate"`
			PixFmt  string `json:"pix_fmt"`
			Field   string `json:"field_order"`
			BFrames int    `json:"has_b_frames"`
		} `json:"streams"`
	}
	require.NoError(t, json.Unmarshal([]byte(r.stdout), &v), "ffprobe %s: %s", e2eScrub(u), e2eShow(r.stdout))
	require.NotEmpty(t, v.Streams, "ffprobe %s: no video stream: %s", e2eScrub(u), e2eShow(r.stderr))
	s := v.Streams[0]
	p := renditionProbe{
		Codec: s.Codec, Tag: s.Tag, Profile: s.Profile, PixFmt: s.PixFmt, SAR: s.SAR, DAR: s.DAR, FieldOrder: s.Field,
		Level: s.Level, Width: s.Width, Height: s.Height, BFrames: s.BFrames,
	}
	if num, den, ok := strings.Cut(s.Rate, "/"); ok {
		n, err := strconv.ParseFloat(num, 64)
		require.NoError(t, err, "avg_frame_rate %q", s.Rate)
		d, err := strconv.ParseFloat(den, 64)
		require.NoError(t, err, "avg_frame_rate %q", s.Rate)
		if d > 0 {
			p.FPS = n / d
		}
	}
	return p
}

// readPackets are the packets of the streams sel ("v:0", "a:0") that
// ffprobe reads from u over d.
func readPackets(t *testing.T, ffprobe, u, sel string, d time.Duration) []probeTime {
	t.Helper()
	args := append([]string{
		"-v", "error", "-select_streams", sel, "-read_intervals", fmt.Sprintf("%%+%g", d.Seconds()),
		"-show_entries", "packet=pts_time,flags", "-of", "json",
	}, probeArgs(u)...)
	r := execFor(t, d+time.Minute, ffprobe, append(args, u)...)
	require.NoError(t, r.err, "ffprobe %s: %s", e2eScrub(u), e2eShow(r.stderr))
	var v struct {
		Packets []struct {
			PTS   string `json:"pts_time"`
			Flags string `json:"flags"`
		} `json:"packets"`
	}
	require.NoError(t, json.Unmarshal([]byte(r.stdout), &v), "ffprobe %s: %s", e2eScrub(u), e2eShow(r.stdout))
	out := make([]probeTime, 0, len(v.Packets))
	for _, p := range v.Packets {
		pts, err := strconv.ParseFloat(p.PTS, 64)
		require.NoError(t, err, "ffprobe %s: pts_time", e2eScrub(u))
		out = append(out, probeTime{pts: pts, key: strings.HasPrefix(p.Flags, "K")})
	}
	require.NotEmpty(t, out, "ffprobe %s: no packets of %s", e2eScrub(u), sel)
	return out
}

// probeKeyTimes are the PTS, in seconds, of the video keyframes ffprobe
// reads from u over d.
func probeKeyTimes(t *testing.T, ffprobe, u string, d time.Duration) []float64 {
	t.Helper()
	var out []float64
	for _, p := range readPackets(t, ffprobe, u, "v:0", d) {
		if p.key {
			out = append(out, p.pts)
		}
	}
	slices.Sort(out)
	return out
}

// idetLine is the summary of ffmpeg's idet filter over the frames it saw.
var idetLine = regexp.MustCompile(`Multi frame detection: TFF: *(\d+) BFF: *(\d+) Progressive: *(\d+)`)

// idetCounts are the pictures that ffmpeg's idet filter, over d of u, finds
// top field first, bottom field first and progressive: its "Multi frame
// detection" line.
func idetCounts(t *testing.T, ffmpeg, u string, d time.Duration) (tff, bff, progressive int) {
	t.Helper()
	args := append([]string{"-hide_banner", "-nostats", "-v", "info"}, probeArgs(u)...)
	args = append(args, "-i", u, "-t", strconv.FormatFloat(d.Seconds(), 'f', -1, 64),
		"-map", "0:v:0", "-vf", "idet", "-an", "-f", "null", "-")
	r := execFor(t, d+time.Minute, ffmpeg, args...)
	require.NoError(t, r.err, "ffmpeg idet %s: %s", e2eScrub(u), srvLast(r.stderr, 5))
	m := idetLine.FindAllStringSubmatch(r.stderr, -1)
	require.NotEmpty(t, m, "ffmpeg idet %s: no summary: %s", e2eScrub(u), srvLast(r.stderr, 5))
	last := m[len(m)-1]
	n := make([]int, 3)
	for i := range n {
		v, err := strconv.Atoi(last[i+1])
		require.NoError(t, err, "idet %q", last[0])
		n[i] = v
	}
	return n[0], n[1], n[2]
}
