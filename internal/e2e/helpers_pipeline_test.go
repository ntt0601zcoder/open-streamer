package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/clock"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp/rtmptest"
)

// In-process pipeline runs: the run harness, its row bounds and the
// frame and epoch counts.

func epochs(frames []media.Frame) []uint32 {
	var ids []uint32
	for _, f := range frames {
		if len(ids) == 0 || ids[len(ids)-1] != f.Epoch {
			ids = append(ids, f.Epoch)
		}
	}
	return ids
}

const (
	// clipPasses is how many times the live clip repeats h264_aac.ts: 36 s,
	// so that a row joining 3.5 s late still reads more than 30 s.
	clipPasses = 6
	gopVideo   = 25          // h264_aac.ts has closed GOPs of 25 frames at 25 fps
	gopAudio   = 47          // AAC frames in one GOP: 1 s at 48 kHz, 1024 samples each
	gopSpan    = time.Second // one GOP of h264_aac.ts
	videoRate  = 25.0
	audioRate  = 48000.0 / 1024
	// failoverSlack covers the demuxer's hold-back and scheduling in a
	// failover's gap, beyond the stall timeout and the wait for a key.
	failoverSlack = 500 * time.Millisecond
	// liveSpan is how long a live row must read, so that the Clock's drift
	// evaluation, which starts 10 s into an epoch, has 20 s to fire.
	liveSpan = 30 * time.Second
	runLimit = 2 * time.Minute // a run that has not ended by then fails
)

// demuxCounts counts the frames per kind that the ingest TS demuxer reads
// from data, as epoch 1.
func demuxCounts(t *testing.T, data []byte) kindMap {
	t.Helper()
	d, err := ts.NewDemuxerWithOptions(bytes.NewReader(data), ts.DemuxOptions{Remap: true})
	require.NoError(t, err)
	out := kindMap{}
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			return out
		}
		require.NoError(t, err)
		out[epochKind{1, f.Kind()}]++
	}
}

// kindTol is a number of frames per kind.
type kindTol struct{ video, audio int }

// within is the frames of each kind in d, rounded up.
func within(d time.Duration) kindTol {
	return kindTol{
		video: int(math.Ceil(d.Seconds() * videoRate)),
		audio: int(math.Ceil(d.Seconds() * audioRate)),
	}
}

// rowBounds bounds the frames a row delivers against its source's, per
// kind. A source frame is accounted for when it is delivered or dropped by a
// Clock start rule (video before the first keyframe or RASL, audio presented
// before the keyframe): at most short frames may be unaccounted for, and at
// most over more frames than the source's may be accounted for (the burst of
// a row joining mid-GOP, from before the join).
type rowBounds struct{ short, over kindTol }

// assertRowCounts checks got against want within b.
func assertRowCounts(t *testing.T, want, got kindMap, st clock.Stats, b rowBounds) {
	t.Helper()
	for _, k := range []struct {
		kind        media.Kind
		dropped     uint64
		short, over int
	}{
		{media.KindVideo, st.DroppedBeforeKey + st.DroppedRASL, b.short.video, b.over.video},
		{media.KindAudio, st.DroppedEarlyAudio, b.short.audio, b.over.audio},
	} {
		key := epochKind{1, k.kind}
		require.Positive(t, want[key], "source %v frames", k.kind)
		accounted := got[key] + int(k.dropped)
		assert.GreaterOrEqual(t, accounted, want[key]-k.short, "%v frames: want %s, got %s, dropped %d", k.kind, want, got, k.dropped)
		assert.LessOrEqual(t, accounted, want[key]+k.over, "%v frames: want %s, got %s, dropped %d", k.kind, want, got, k.dropped)
	}
}

func fileURL(path, query string) string {
	return (&url.URL{Scheme: "file", Path: path, RawQuery: query}).String()
}

// udpBound reports whether a UDP socket is bound to port. It reads procfs
// where there is one, so that it never takes the port from the program about
// to bind it; elsewhere it tries to bind the port.
func udpBound(port int) bool {
	suffix := fmt.Sprintf(":%04X", port)
	proc := false
	for _, name := range []string{"/proc/net/udp", "/proc/net/udp6"} {
		b, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		proc = true
		for line := range strings.SplitSeq(string(b), "\n") {
			if f := strings.Fields(line); len(f) > 1 && strings.HasSuffix(f[1], suffix) {
				return true
			}
		}
	}
	if proc {
		return false
	}
	pc, err := new(net.ListenConfig).ListenPacket(context.Background(), "udp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return true
	}
	_ = pc.Close()
	return false
}

func waitBound(t *testing.T, port int) {
	t.Helper()
	require.Eventually(t, func() bool { return udpBound(port) }, 10*time.Second, 20*time.Millisecond,
		"udp port %d bound", port)
}

// collector takes every delivery of a hub subscriber, with the time it took
// it, until the hub closes.
type collector struct {
	done chan struct{}

	mu     sync.Mutex
	frames []media.Frame
	recv   []time.Time
	lost   uint64
}

func collect(h *hub.Hub, name string) *collector {
	c := &collector{done: make(chan struct{})}
	sub := h.Subscribe(name, bigQueue)
	go func() {
		defer close(c.done)
		for dl := range sub.C() {
			now := time.Now()
			c.mu.Lock()
			c.frames = append(c.frames, dl.Frame)
			c.recv = append(c.recv, now)
			c.lost += dl.Lost
			c.mu.Unlock()
		}
	}()
	return c
}

// counts returns the frames taken so far per kind, as epoch 1.
func (c *collector) counts() kindMap {
	c.mu.Lock()
	defer c.mu.Unlock()
	return flat(kindCounts(c.frames))
}

// sinceKey returns the video frames taken from the last video keyframe on,
// that keyframe included; 0 before the first.
func (c *collector) sinceKey() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for i := len(c.frames) - 1; i >= 0; i-- {
		f := c.frames[i]
		if f.Kind() != media.KindVideo {
			continue
		}
		n++
		if f.Key {
			return n
		}
	}
	return 0
}

// span is the time from the first frame taken to the last.
func (c *collector) span() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.recv) == 0 {
		return 0
	}
	return c.recv[len(c.recv)-1].Sub(c.recv[0])
}

// pipelineRun is a pipeline running into a hub with a collector. Once ended or
// source is closed, the first input failure (a passive input's stall, a pull
// input whose source has gone) cancels the run; an input that reaches its end
// ends the run by itself.
type pipelineRun struct {
	p      *pipeline.Pipeline
	h      *hub.Hub
	col    *collector
	cancel context.CancelFunc
	done   chan error
	ended  chan struct{}
	endMu  sync.Once
	stop   chan struct{} // closed once the run has ended
	active chan int      // the input of each activation

	mu     sync.Mutex
	events []pipeline.Event
	source <-chan struct{} // endWith's; nil before it

	waitOnce sync.Once
	err      error
	stats    pipeline.Stats
}

// runOptions configures startRun.
type runOptions struct {
	inputs []string
	env    ingest.Env
	open   func(ctx context.Context, url string) (ingest.Reader, error) // nil means ingest.OpenDev with env
	// prepare subscribes to the hub before the pipeline runs; the hub is
	// closed after the run, before the test's cleanups.
	prepare func(h *hub.Hub)
	// tune changes the pipeline's options before it is built: an input's
	// timeout, a limit, the layout.
	tune func(o *pipeline.Options)
}

// startRun starts a pipeline that ends at an input's end (EndOnEOF).
func startRun(t *testing.T, o runOptions) *pipelineRun {
	t.Helper()
	h := hub.New(hub.Options{})
	r := &pipelineRun{
		h:      h,
		col:    collect(h, "e2e"),
		done:   make(chan error, 1),
		ended:  make(chan struct{}),
		stop:   make(chan struct{}),
		active: make(chan int, 64),
	}
	if o.prepare != nil {
		o.prepare(h)
	}
	ctx, cancel := context.WithTimeout(context.Background(), runLimit)
	r.cancel = cancel
	popt := pipeline.Options{
		Inputs:   o.inputs,
		Env:      o.env,
		Open:     o.open,
		Parse:    ingest.ParseDev,
		EndOnEOF: true,
		OnEvent:  r.onEvent,
	}
	if o.open == nil {
		env := o.env
		popt.OpenInput = func(ctx context.Context, in ingest.Input) (ingest.Reader, error) {
			return ingest.OpenDev(ctx, in, env)
		}
	}
	if o.tune != nil {
		o.tune(&popt)
	}
	r.p = pipeline.New(h, popt)
	go func() { r.done <- r.p.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		r.wait()
	})
	return r
}

// startFeed starts fd writing into a hub with a collector, as startRun
// starts a pipeline: the returned run has no pipeline, ends when fd returns,
// and its check skips the pipeline's stats. prepare, when given, subscribes
// to the hub before the first write, as runOptions.prepare.
func startFeed(t *testing.T, fd feed, prepare ...func(h *hub.Hub)) *pipelineRun {
	t.Helper()
	h := hub.New(hub.Options{})
	r := &pipelineRun{
		h:      h,
		col:    collect(h, "e2e"),
		done:   make(chan error, 1),
		ended:  make(chan struct{}),
		stop:   make(chan struct{}),
		active: make(chan int, 64),
	}
	for _, p := range prepare {
		p(h)
	}
	ctx, cancel := context.WithTimeout(context.Background(), runLimit)
	r.cancel = cancel
	go func() { r.done <- fd(ctx, h) }()
	t.Cleanup(func() {
		cancel()
		r.wait()
	})
	return r
}

func (r *pipelineRun) onEvent(ev pipeline.Event) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	source := r.source
	r.mu.Unlock()
	switch ev.Kind {
	case pipeline.EventActive:
		select {
		case r.active <- ev.Input:
		default:
		}
	case pipeline.EventFailed:
		select {
		case <-r.ended:
			r.cancel()
		case <-source:
			r.cancel()
		default:
		}
	case pipeline.EventDiscontinuity:
	}
}

// end marks the source ended.
func (r *pipelineRun) end() { r.endMu.Do(func() { close(r.ended) }) }

// endWith marks the source ended once done is closed. onEvent asks done
// itself: a goroutine that passed it on could run after the failure that
// follows it, and the input would connect again and read the source twice.
func (r *pipelineRun) endWith(done <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.source = done
}

// wait waits for Run to return, then closes the hub and waits for the
// collector.
func (r *pipelineRun) wait() {
	r.waitOnce.Do(func() {
		r.err = <-r.done
		close(r.stop)
		if r.p != nil {
			r.stats = r.p.Stats()
		}
		r.h.Close()
		<-r.col.done
	})
}

// waitActive waits for the activation of input in.
func (r *pipelineRun) waitActive(t *testing.T, in int, d time.Duration) {
	t.Helper()
	select {
	case got := <-r.active:
		require.Equal(t, in, got, "activated input")
	case <-time.After(d):
		t.Fatalf("input %d not active within %v", in, d)
	}
}

// failures describes the EventFailed events.
func (r *pipelineRun) failures() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, ev := range r.events {
		if ev.Kind == pipeline.EventFailed {
			out = append(out, fmt.Sprintf("input %d: %v", ev.Input, ev.Err))
		}
	}
	return out
}

// check waits for the run to end and checks that the frames are clean, in
// the given epochs, with nothing lost in the hub and, for a pipeline, no
// drift epoch.
func (r *pipelineRun) check(t *testing.T, wantEpochs []uint32) {
	t.Helper()
	r.checkWith(t, wantEpochs, conform.FrameOptions{})
}

// checkWith is check with the frame rules tuned by opt.
func (r *pipelineRun) checkWith(t *testing.T, wantEpochs []uint32, opt conform.FrameOptions) {
	t.Helper()
	r.wait()
	require.NotErrorIs(t, r.err, context.DeadlineExceeded, "the run did not end within %v", runLimit)
	if r.err != nil {
		require.ErrorIs(t, r.err, context.Canceled)
	}
	require.NotEmpty(t, r.col.frames)
	assert.Zero(t, r.col.lost)
	assert.Nil(t, conform.CheckFrames(r.col.frames, opt))
	assert.Equal(t, wantEpochs, epochs(r.col.frames))
	if r.p == nil {
		return // a feed: no pipeline, no Clock
	}
	assert.Zero(t, r.stats.Clock.DriftBreaks, "drift breaks")
	assert.Zero(t, r.stats.Clock.DroppedDrift, "dropped by drift")
}

// pcrOf returns the PCR base (90 kHz) of a TS packet that carries one.
func pcrOf(p []byte) (int64, bool) {
	if len(p) < 12 || p[0] != 0x47 || p[3]&0x20 == 0 || p[4] < 7 || p[5]&0x10 == 0 {
		return 0, false
	}
	return int64(p[6])<<25 | int64(p[7])<<17 | int64(p[8])<<9 | int64(p[9])<<1 | int64(p[10])>>7, true
}

// sendTS sends data to a local UDP port, seven TS packets per datagram, in
// real time by its PCRs. The returned channel is closed at the end.
func sendTS(t *testing.T, port int, data []byte) <-chan struct{} {
	t.Helper()
	ctx := t.Context()
	conn, err := new(net.Dialer).DialContext(ctx, "udp", "127.0.0.1:"+strconv.Itoa(port))
	require.NoError(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer conn.Close()
		const datagram = 7 * mpegts.PacketSize
		start := time.Now()
		first, reached := int64(-1), int64(0)
		for off := 0; off < len(data); off += datagram {
			chunk := data[off:min(off+datagram, len(data))]
			for p := 0; p+mpegts.PacketSize <= len(chunk); p += mpegts.PacketSize {
				if pcr, ok := pcrOf(chunk[p : p+mpegts.PacketSize]); ok {
					if first < 0 {
						first = pcr
					}
					reached = max(reached, pcr-first)
				}
			}
			if d := time.Until(start.Add(media.ToDuration(reached))); d > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(d):
				}
			}
			if _, err := conn.Write(chunk); err != nil {
				t.Errorf("send: %v", err)
				return
			}
		}
	}()
	t.Cleanup(func() { <-done })
	return done
}

// assertRTMPCounts checks got against want within b, as assertRowCounts
// does, with the audio frames that the RTMP inputs' audio grid dropped as
// ahead of it (audio_dropped_ahead) accounted for, and checks that no tag
// was bad and no frame was dropped for want of a config.
func assertRTMPCounts(t *testing.T, want, got kindMap, r *pipelineRun, st map[string]uint64, b rowBounds) {
	t.Helper()
	adjusted := kindMap{}
	for k, n := range got {
		adjusted[k] = n
	}
	adjusted[epochKind{1, media.KindAudio}] += int(st["audio_dropped_ahead"])
	assertRowCounts(t, want, adjusted, r.stats.Clock, b)
	assert.Zero(t, st["bad_tags"], "bad tags")
	assert.Zero(t, st["dropped_no_config"], "dropped for want of a config")
}

// rtmpListen is the URL of an RTMP listen input for live/s on port, and
// rtmpPublish the URL a publisher pushes to.
func rtmpListen(port int) string { return fmt.Sprintf("rtmp://127.0.0.1:%d/live/s?mode=listen", port) }

func rtmpPublish(port int) string { return fmt.Sprintf("rtmp://127.0.0.1:%d/live/s", port) }

// flvTags reads a fixture's FLV tags.
func flvTags(t *testing.T, name string) []rtmp.FLVTag {
	t.Helper()
	tags, err := rtmp.ReadFLV(bytes.NewReader(fixtureBytes(t, name)))
	require.NoError(t, err)
	require.NotEmpty(t, tags)
	return tags
}

// publishTags publishes tags with our publisher, paced, in the background;
// the returned channel is closed once the publish has ended, and err holds
// its result by then.
func publishTags(t *testing.T, url string, tags []rtmp.FLVTag) (done <-chan struct{}, err *error) {
	t.Helper()
	ch := make(chan struct{})
	var perr error
	go func() {
		defer close(ch)
		perr = rtmptest.Publish(t.Context(), url, tags, true)
	}()
	t.Cleanup(func() { <-ch })
	return ch, &perr
}

// assertCodecs checks that frames has both kinds, and that every frame of
// each kind carries the codec.
func assertCodecs(t *testing.T, frames []media.Frame, video, audio media.Codec) { //nolint:unparam // every scenario carries AAC audio; the parameter names what is checked
	t.Helper()
	want := map[media.Kind]media.Codec{media.KindVideo: video, media.KindAudio: audio}
	seen := map[media.Kind]bool{}
	for i, f := range frames {
		require.Equal(t, want[f.Kind()], f.Config.Codec, "frame %d", i)
		seen[f.Kind()] = true
	}
	assert.True(t, seen[media.KindVideo], "video delivered")
	assert.True(t, seen[media.KindAudio], "audio delivered")
}

// joinBounds bounds a pull row that joins a live source after join: the
// frames the source sent before then (burst is how far ahead of real time
// the publisher started: ffmpegBurst for ffmpeg, 0 for our publisher) and up
// to one GOP more, while MediaMTX waits for a key, may be missing.
func joinBounds(join, burst time.Duration) rowBounds {
	return rowBounds{short: within(join + burst + gopSpan + failoverSlack)}
}
