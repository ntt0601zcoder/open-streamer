package stream

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/dvr"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// openLib opens a recording library on dir, closed when the test ends.
func openLib(t testing.TB, dir string) *dvr.Library {
	t.Helper()
	lib, err := dvr.Open(dvr.Options{Dir: dir})
	require.NoError(t, err)
	t.Cleanup(func() { _ = lib.Close() })
	return lib
}

// dvrInfo returns the library's Info of cam, which must have a recording.
func dvrInfo(t testing.TB, lib *dvr.Library) dvr.Info {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	in, ok := lib.Info(ctx, "cam")
	require.True(t, ok, "no recording of cam")
	return in
}

// dvrSpec is camSpec recording for hours (none when 0), with HLS and DASH
// both on or both off.
func dvrSpec(hours int, hls bool) spec.Stream {
	sp := camSpec()
	sp.Outputs.HLS, sp.Outputs.DASH = hls, hls
	if hours > 0 {
		sp.DVR = &spec.DVR{RetentionHours: hours}
	}
	return sp
}

// withDVR is sp recording for hours; 0 removes the DVR.
func withDVR(sp spec.Stream, hours int) spec.Stream {
	sp.DVR = nil
	if hours > 0 {
		sp.DVR = &spec.DVR{RetentionHours: hours}
	}
	return sp
}

// tapSeg is one segment a packager handed to the recording.
type tapSeg struct {
	seg live.SegmentInfo
	ep  live.EpochInfo
}

// dvrTap is the supervisors' recording seam and their events: it records
// every session begun, every segment its feed was handed, and, from the
// bus, every start and stop of a recording ("start", or "stop <reason>").
type dvrTap struct {
	t        testing.TB
	rec      *busRec
	mu       sync.Mutex
	sessions []dvr.Session
	feeds    []*dvr.Feed
	segs     [][]tapSeg // per session
}

// newTap returns a tap with a running bus.
func newTap(t testing.TB) *dvrTap { return &dvrTap{t: t, rec: recorder(t)} }

func (d *dvrTap) tune(s *Supervisor) {
	s.sinkOf = d.sinkOf
	s.env.Events = d.rec.bus
}

func (d *dvrTap) sinkOf(f *dvr.Feed, sess dvr.Session) live.Sink {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sessions = append(d.sessions, sess)
	d.feeds = append(d.feeds, f)
	d.segs = append(d.segs, nil)
	return &tapSink{d: d, i: len(d.feeds) - 1, f: f}
}

// tapSink records a segment, then hands it to the feed.
type tapSink struct {
	d *dvrTap
	i int
	f *dvr.Feed
}

func (s *tapSink) Segment(seg live.SegmentInfo, ep live.EpochInfo) {
	s.d.mu.Lock()
	s.d.segs[s.i] = append(s.d.segs[s.i], tapSeg{seg: seg, ep: ep})
	s.d.mu.Unlock()
	s.f.Segment(seg, ep)
}

// recorded returns the recording events published so far: a marker is
// published and waited for first, so every event published before the
// call is in.
func (d *dvrTap) recorded() []string {
	d.rec.sync(d.t)
	var calls []string
	for _, e := range d.rec.all() {
		switch data := e.ev.Data.(type) {
		case events.None:
			if e.ev.Type == events.RecordingStarted.Type() {
				calls = append(calls, "start")
			}
		case events.RecordingEnd:
			calls = append(calls, "stop "+data.Reason)
		}
	}
	return calls
}

func (d *dvrTap) nSessions() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.sessions)
}

func (d *dvrTap) session(i int) (dvr.Session, []tapSeg) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sessions[i], slices.Clone(d.segs[i])
}

// last returns the last segment handed to the newest feed.
func (d *dvrTap) last(t testing.TB) tapSeg {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	require.NotEmpty(t, d.segs)
	segs := d.segs[len(d.segs)-1]
	require.NotEmpty(t, segs)
	return segs[len(segs)-1]
}

// waitSegs waits until the newest feed was handed n segments.
func (d *dvrTap) waitSegs(t testing.TB, n int) {
	t.Helper()
	require.Eventually(t, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return len(d.segs) > 0 && len(d.segs[len(d.segs)-1]) >= n
	}, waitFor, 5*time.Millisecond, "the recording was not handed %d segments", n)
}

// wallAt is the wall of stream time pts in s's epoch, in µs, as the
// recording computes it for a period that did not move.
func wallAt(s tapSeg, pts int64) int64 {
	return time.UnixMicro(s.ep.Wall.UnixMicro()).Add(media.ToDuration(pts - s.ep.Anchor.Start)).UnixMicro()
}

// wallEnd is the wall where s ends, in µs.
func wallEnd(s tapSeg) int64 { return wallAt(s, s.seg.End) }

// expect returns how many segments the recording holds and its newest
// wall end, in µs, once it has written every segment d's feeds were handed,
// but the last one of each session in lossy: R-DV10 moves a session's
// period forward by the shortfall, rounded up to 1 ms, when its first
// segment starts before the last wall end recorded.
func (d *dvrTap) expect(lossy map[int]bool) (n uint64, newest int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var last int64
	has := false
	for i, segs := range d.segs {
		if lossy[i] && len(segs) > 0 {
			segs = segs[:len(segs)-1]
		}
		n += uint64(len(segs))
		if len(segs) == 0 {
			continue
		}
		var shift int64
		if short := last - wallAt(segs[0], segs[0].seg.Start); has && short > 0 {
			shift = (short + 999) / 1000 * 1000
		}
		for _, sg := range segs {
			to := wallEnd(sg) + shift
			if !has {
				last, has = to, true
			}
			last = max(last, to)
		}
	}
	return n, last
}

// handled counts the segments the recording wrote or dropped.
func handled(in dvr.Info) uint64 {
	return in.Segments + in.Dropped.Empty + in.Dropped.Queue + in.Dropped.Write
}

// waitWritten waits until the recording has written every segment d's
// feeds were handed, none dropped, and ends where the last of them ends.
// Call it once the feeds are closed. A session in lossy was closed while
// its packager ran: its last segment may have been handed after the close,
// which the feed drops without a count (live.Packager.SetSink's race), so
// either outcome is accepted.
func waitWritten(t testing.TB, lib *dvr.Library, d *dvrTap, lossy ...int) {
	t.Helper()
	ways := []map[int]bool{nil}
	if len(lossy) > 0 {
		m := map[int]bool{}
		for _, i := range lossy {
			m[i] = true
		}
		ways = append(ways, m)
	}
	matches := func(in dvr.Info) bool {
		for _, w := range ways {
			if n, newest := d.expect(w); handled(in) == n && in.Newest.UnixMicro() == newest {
				return true
			}
		}
		return false
	}
	if !assert.Eventually(t, func() bool { return matches(dvrInfo(t, lib)) }, waitFor, 5*time.Millisecond) {
		in := dvrInfo(t, lib)
		n, newest := d.expect(nil)
		require.FailNow(t, "the recording did not write what it was handed",
			"%+v (newest %d), %d handed, newest %d:%s", in, in.Newest.UnixMicro(), n, newest, d.dump())
	}
	in := dvrInfo(t, lib)
	assert.Zero(t, in.Dropped, "%+v", in)
}

// A recorded stream without HLS or DASH runs its packager for the
// recording alone: the first segment is recorded, and nothing is served.
func TestDVRRecords(t *testing.T) {
	t.Run("supervisor", func(t *testing.T) {
		lib := openLib(t, t.TempDir())
		d := newTap(t)
		r := newRig(t)
		r.env.DVR = lib
		r.tune = d.tune
		s := r.start(dvrSpec(24, false))
		waitRunning(t, s)
		v := s.View()
		require.Len(t, v.Packs, 1)
		require.NotNil(t, v.Packs["cam"])
		assert.False(t, v.Outputs.HLS)
		assert.False(t, v.Outputs.DASH)

		d.waitSegs(t, 2)
		sess, segs := d.session(0)
		assert.Equal(t, dvr.Session{Target: 180000, ABR: false}, sess)
		assert.Equal(t, uint64(0), segs[0].seg.Seq, "the first segment packaged was not recorded")
		require.Eventually(t, func() bool {
			in := dvrInfo(t, lib)
			return in.Recording && in.Segments >= 2
		}, waitFor, 5*time.Millisecond)
		in := dvrInfo(t, lib)
		assert.True(t, in.Attached)
		assert.Equal(t, dvr.Limits{RetentionHours: 24}, in.Limits)
		assert.Empty(t, s.Status().LastError)
		assert.Equal(t, []string{"start"}, d.recorded())
	})
	t.Run("manager", func(t *testing.T) {
		lib := openLib(t, t.TempDir())
		r := newMrig(t, func(env *Env) { env.DVR = lib })
		r.replace(dvrSpec(24, false))
		r.waitRunning("cam")
		require.Eventually(t, func() bool { return dvrInfo(t, lib).Segments > 0 }, waitFor, 5*time.Millisecond)
		for _, out := range []Output{OutHLS, OutDASH} {
			_, ok := r.m.Packager(out, "cam")
			assert.False(t, ok, "%s is served", out)
		}
	})
}

// The packagers run while HLS or DASH is on or the stream records, through
// every combination of edits, and no session of the stream ends.
func TestDVRPackagerLifecycle(t *testing.T) {
	lib := openLib(t, t.TempDir())
	d := newTap(t)
	r := newRig(t)
	r.env.DVR = lib
	r.tune = d.tune
	sp := dvrSpec(24, false)
	s := r.start(sp)
	waitRunning(t, s)
	session := tap(t, s.View().Single["cam"], "httpts cam")
	require.Len(t, s.View().Packs, 1)
	assert.True(t, dvrInfo(t, lib).Attached)
	d.waitSegs(t, 1)

	hls := func(sp spec.Stream, on bool) spec.Stream { return outputEdit(sp, OutHLS, on) }
	// pack counts the segments the View's packager of cam has cut.
	pack := func(v *View) uint64 {
		segs := v.Packs["cam"].Snapshot().Segments
		if len(segs) == 0 {
			return 0
		}
		return segs[len(segs)-1].Seq + 1
	}
	steps := []struct {
		name     string
		edit     func(spec.Stream) spec.Stream
		change   spec.Change
		packs    int
		attached bool
		same     bool // the packager running before the edit is kept
	}{
		{"hls on", func(sp spec.Stream) spec.Stream { return hls(sp, true) }, spec.ChangeOutputs, 1, true, true},
		{"dvr 0", func(sp spec.Stream) spec.Stream { return withDVR(sp, 0) }, spec.ChangeLive, 1, false, true},
		{"hls off", func(sp spec.Stream) spec.Stream { return hls(sp, false) }, spec.ChangeOutputs, 0, false, false},
		{"hls on again", func(sp spec.Stream) spec.Stream { return hls(sp, true) }, spec.ChangeOutputs, 1, false, false},
		{"dvr 24", func(sp spec.Stream) spec.Stream { return withDVR(sp, 24) }, spec.ChangeLive, 1, true, true},
		{"hls off with dvr", func(sp spec.Stream) spec.Stream { return hls(sp, false) }, spec.ChangeOutputs, 1, true, true},
	}
	for _, st := range steps {
		before := s.View().Packs["cam"]
		sp = st.edit(sp)
		require.Equal(t, st.change, answer(t, s.Submit(sp)), st.name)
		v := s.View()
		assert.Len(t, v.Packs, st.packs, st.name)
		assert.Equal(t, st.attached, dvrInfo(t, lib).Attached, st.name)
		if st.same {
			assert.Same(t, before, v.Packs["cam"], "%s: the packager was replaced", st.name)
		}
		if st.attached {
			d.waitSegs(t, 1) // the feed in force is handed segments
		}
		if st.name == "dvr 0" {
			// The packager runs on for HLS without its sink: the closed
			// session is handed nothing more (but for a segment that was
			// being packaged as the sink went).
			_, segs := d.session(0)
			had := len(segs)
			cut := pack(v)
			require.Eventually(t, func() bool { return pack(v) >= cut+2 }, waitFor, 5*time.Millisecond)
			_, segs = d.session(0)
			assert.LessOrEqual(t, len(segs), had+1, "the packager still feeds the closed session")
		}
		session.more(t, 10)
	}

	// dvr removed: the packager stops, and the segment Flush closed is the
	// recording's last (TestDVRFlushClosesOpenSegment pins the Flush).
	final := s.View().Packs["cam"]
	require.NotNil(t, final)
	sp = withDVR(sp, 0)
	require.Equal(t, spec.ChangeLive, answer(t, s.Submit(sp)))
	assert.Empty(t, s.View().Packs)
	assert.False(t, dvrInfo(t, lib).Attached)
	snap := final.Snapshot()
	require.NotEmpty(t, snap.Segments)
	lastSnap := snap.Segments[len(snap.Segments)-1]
	last := d.last(t)
	assert.Equal(t, lastSnap.Seq, last.seg.Seq, "the packager's last segment was not handed to the recording")
	assert.Equal(t, lastSnap.End, last.seg.End)
	waitWritten(t, lib, d, 0) // session 0 ended while HLS kept its packager running
	assert.Equal(t, []string{"start", "stop dvr_off", "start", "stop dvr_off"}, d.recorded())

	session.more(t, 10)
	assert.False(t, session.closed(), "the HTTP-TS session ended")
	assert.Zero(t, session.lost.Load())
}

// A ladder records its presentation packager as an ABR session; the
// rendition packagers feed nothing.
func TestDVRLadder(t *testing.T) {
	lib := openLib(t, t.TempDir())
	d := newTap(t)
	r := newRig(t)
	r.env.DVR = lib
	r.tune = d.tune
	fakeChild(t, &r.env)
	sp := ladderSpec("720", "360")
	sp.DVR = &spec.DVR{RetentionHours: 24}
	s := r.start(sp)
	waitRunning(t, s)
	require.Len(t, s.View().Packs, 3)
	d.waitSegs(t, 3)
	r.stop()

	require.Equal(t, 1, d.nSessions(), "one feed for the stream")
	sess, segs := d.session(0)
	assert.Equal(t, dvr.Session{Target: 180000, ABR: true, EncodedKeys: true, Labels: []string{"720", "360"}}, sess)
	videos := 0
	for _, p := range segs[len(segs)-1].seg.Parts {
		tr, ok := segs[len(segs)-1].ep.Track(p.Track)
		require.True(t, ok)
		if tr.Config.Codec.Kind() == media.KindVideo {
			videos++
		}
	}
	assert.Equal(t, 2, videos, "the feed is not on the presentation packager")
	// Every segment recorded is one the presentation packager handed: the
	// rendition packagers have no sink.
	waitWritten(t, lib, d)
}

// recordedVariants returns the variants of the time-shifted master of cam's
// recording from from on: "v0.m3u8" is the first rendition. A range that
// reaches past what is recorded is redirected to what is.
func recordedVariants(t testing.TB, lib *dvr.Library, from time.Time) []string {
	t.Helper()
	h := lib.Handler(func(string, string) bool { return true })
	path := fmt.Sprintf("/dvr/cam/index.m3u8?from=%d&dur=3600", from.Unix())
	var w *httptest.ResponseRecorder
	for range 2 {
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		if w.Code != http.StatusFound {
			break
		}
		path = w.Header().Get("Location")
	}
	require.Equal(t, http.StatusOK, w.Code, "%s", w.Body)
	pl, err := hls.ParseMultivariant(w.Body.Bytes())
	require.NoError(t, err)
	uris := make([]string, 0, len(pl.Variants))
	for _, v := range pl.Variants {
		uri, _, _ := strings.Cut(v.URI, "?")
		uris = append(uris, uri)
	}
	return uris
}

// dvr.renditions chooses what the ladder's feed records, from the first
// segment and by an edit: the edit is live, the session, the packagers and
// the transcoder go on, and every segment handed over is recorded.
func TestDVRRenditions(t *testing.T) {
	lib := openLib(t, t.TempDir())
	d := newTap(t)
	r := newRig(t)
	r.env.DVR = lib
	r.tune = d.tune
	fakeChild(t, &r.env)
	sp := ladderSpec("720", "360")
	sp.DVR = &spec.DVR{RetentionHours: 24, Renditions: &spec.DVRRenditions{Mode: spec.RecordFirst}}
	s := r.start(sp)
	waitRunning(t, s)
	d.waitSegs(t, 2)
	sess, segs := d.session(0)
	from := time.UnixMicro(wallAt(segs[0], segs[0].seg.Start))
	assert.Equal(t, []string{"720", "360"}, sess.Labels)
	assert.Equal(t, []string{"720"}, sess.Renditions)
	require.Eventually(t, func() bool { return dvrInfo(t, lib).Segments >= 2 }, waitFor, 5*time.Millisecond)
	assert.Equal(t, []string{"v0.m3u8"}, recordedVariants(t, lib, from))

	pack, before := s.View().Packs["cam"], s.Status()
	require.NotNil(t, before.Transcoder)
	sp.DVR = &spec.DVR{RetentionHours: 24, Renditions: &spec.DVRRenditions{Labels: []string{"360"}}}
	require.Equal(t, spec.ChangeLive, answer(t, s.Submit(sp)))
	_, segs = d.session(0)
	d.waitSegs(t, len(segs)+2)
	require.Eventually(t, func() bool { return dvrInfo(t, lib).Segments >= uint64(len(segs)+2) }, waitFor, 5*time.Millisecond)
	assert.Equal(t, []string{"v0.m3u8", "v1.m3u8"}, recordedVariants(t, lib, from))

	now := s.Status()
	assert.Equal(t, before.Generation, now.Generation)
	require.NotNil(t, now.Transcoder)
	assert.Equal(t, before.Transcoder.PID, now.Transcoder.PID, "the transcoder was restarted")
	assert.Same(t, pack, s.View().Packs["cam"])
	r.stop()
	assert.Equal(t, 1, d.nSessions(), "a new session began")
	waitWritten(t, lib, d)
	assert.Equal(t, []string{"start", "stop stream_stopped"}, d.recorded())
}

// An edit that rebuilds keeps one recording with a second session; no
// segment is recorded twice.
func TestDVRAcrossRebuild(t *testing.T) {
	lib := openLib(t, t.TempDir())
	d := newTap(t)
	r := newRig(t)
	r.env.DVR = lib
	r.tune = d.tune
	fakeChild(t, &r.env)
	sp := dvrSpec(24, true)
	s := r.start(sp)
	waitRunning(t, s)
	d.waitSegs(t, 2)

	sp.Thumbnail = &spec.Thumbnail{IntervalSec: 1}
	require.Equal(t, spec.ChangeRebuild, answer(t, s.Submit(sp)))
	waitGen(t, s, 2)
	require.Equal(t, 2, d.nSessions())
	d.waitSegs(t, 2)
	r.stop()

	_, first := d.session(0)
	_, second := d.session(1)
	assert.Equal(t, uint64(0), first[0].seg.Seq)
	assert.Equal(t, uint64(0), second[0].seg.Seq, "the second session is a new packager's")
	waitWritten(t, lib, d)
	assert.Equal(t, []string{"start", "stop stream_restarted", "start", "stop stream_stopped"}, d.recorded())
	tl, ok := lib.Timeline(context.Background(), "cam", time.Time{}, time.Time{}, 0)
	require.True(t, ok)
	assert.NotEmpty(t, tl.Ranges)
}

// quiesce pauses the script and waits until the packager has nothing left
// to package but its open segment: for 300 ms its subscription "packager
// cam" on h is delivered no frame and its Snapshot does not change. It
// returns the Seq of the packager's last segment, of which there must be
// one.
func quiesce(t testing.TB, sc *script, h *hub.Hub, pack *live.Packager) uint64 {
	t.Helper()
	sc.pause()
	key := func() [2]uint64 {
		var k [2]uint64
		for _, st := range h.Stats() {
			if st.Name == "packager cam" {
				k[0] = st.Delivered
			}
		}
		if segs := pack.Snapshot().Segments; len(segs) > 0 {
			k[1] = segs[len(segs)-1].Seq + 1
		}
		return k
	}
	prev, since := key(), time.Now()
	require.Eventually(t, func() bool {
		if k := key(); k != prev {
			prev, since = k, time.Now()
			return false
		}
		return time.Since(since) >= 300*time.Millisecond
	}, waitFor, 10*time.Millisecond, "the packager did not settle")
	require.NotZero(t, prev[1], "no segment was packaged")
	return prev[1] - 1
}

// handedSegs counts the segments handed to every feed.
func (d *dvrTap) handedSegs() int {
	n, _ := d.expect(nil)
	return int(n)
}

// When the recording ends, the packager's open segment is packaged and is
// the recording's last: exactly one segment more than the packager had
// listed, numbered next (R-DV20).
func TestDVRFlushClosesOpenSegment(t *testing.T) {
	for _, tc := range []struct {
		name   string
		hls    bool
		end    func(r *rig, s *Supervisor)
		reason string
	}{
		{"dvr off", false, func(r *rig, s *Supervisor) {
			require.Equal(r.t, spec.ChangeLive, answer(r.t, s.Submit(dvrSpec(0, false))))
			assert.Empty(r.t, s.View().Packs)
		}, "stop dvr_off"},
		{"teardown", true, func(r *rig, _ *Supervisor) { r.stop() }, "stop stream_stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lib := openLib(t, t.TempDir())
			d := newTap(t)
			r := newRig(t)
			r.env.DVR = lib
			r.tune = d.tune
			s := r.start(dvrSpec(24, tc.hls))
			waitRunning(t, s)
			v := s.View()
			pack := v.Packs["cam"]
			d.waitSegs(t, 2)
			listed := quiesce(t, r.sc, v.Single["cam"], pack)
			require.Equal(t, listed, d.last(t).seg.Seq, "the recording lacks a listed segment")
			before := d.handedSegs()

			tc.end(r, s)
			assert.Equal(t, before+1, d.handedSegs(), "the open segment was not recorded")
			last := d.last(t)
			assert.Equal(t, listed+1, last.seg.Seq)
			assert.NotEmpty(t, last.seg.Parts)
			snap := pack.Snapshot()
			assert.Equal(t, listed+1, snap.Segments[len(snap.Segments)-1].Seq, "it is not the packager's last")
			waitWritten(t, lib, d)
			in := dvrInfo(t, lib)
			assert.Equal(t, listed+2, in.Segments)
			assert.Equal(t, wallEnd(last), in.Newest.UnixMicro())
			assert.False(t, in.Attached)
			assert.False(t, in.Recording)
			assert.Equal(t, []string{"start", tc.reason}, d.recorded())
			r.sc.resume()
		})
	}
}

// The reason each close of a feed returns, as recording.stopped says it.
func TestDVRCloseReasons(t *testing.T) {
	lib := openLib(t, t.TempDir())
	d := newTap(t)
	r := newRig(t)
	r.env.DVR = lib
	r.tune = d.tune
	fakeChild(t, &r.env)
	sp := dvrSpec(24, true)
	s := r.start(sp)
	waitRunning(t, s)
	want := []string{"start"}
	require.Equal(t, want, d.recorded())

	// An edit that rebuilds.
	sp.Thumbnail = &spec.Thumbnail{IntervalSec: 1}
	require.Equal(t, spec.ChangeRebuild, answer(t, s.Submit(sp)))
	want = append(want, "stop stream_restarted", "start")
	assert.Equal(t, want, d.recorded())

	// A failed generation.
	waitRunning(t, s)
	failGen(t, s, "part")
	r.after.fire(t)
	waitGen(t, s, 3)
	want = append(want, "stop stream_restarted", "start")
	require.Eventually(t, func() bool { return slices.Equal(want, d.recorded()) }, waitFor, time.Millisecond)

	// The hours or the cap alone: nothing.
	sp.DVR = &spec.DVR{RetentionHours: 48, MaxSizeMB: 200}
	require.Equal(t, spec.ChangeLive, answer(t, s.Submit(sp)))
	assert.Equal(t, want, d.recorded())

	// DVR cleared and set again.
	require.Equal(t, spec.ChangeLive, answer(t, s.Submit(withDVR(sp, 0))))
	require.Equal(t, spec.ChangeLive, answer(t, s.Submit(sp)))
	want = append(want, "stop dvr_off", "start")
	assert.Equal(t, want, d.recorded())

	// Disabled, then enabled: a new supervisor.
	r.stop()
	want = append(want, "stop stream_stopped")
	assert.Equal(t, want, d.recorded())
	next := r.startAfter(sp, r.s.Done())
	waitRunning(t, next)
	want = append(want, "start")
	assert.Equal(t, want, d.recorded())

	// A server shutdown.
	lib.Stopping()
	sp.Thumbnail = nil
	require.Equal(t, spec.ChangeRebuild, answer(t, next.Submit(sp)))
	want = append(want, "stop server_stopped", "start")
	assert.Equal(t, want, d.recorded())
}

// The seams are optional: without them the recording runs as in
// production.
func TestDVRWithoutSeams(t *testing.T) {
	lib := openLib(t, t.TempDir())
	r := newRig(t)
	r.env.DVR = lib
	s := r.start(dvrSpec(24, false))
	waitRunning(t, s)
	require.Eventually(t, func() bool { return dvrInfo(t, lib).Segments > 0 }, waitFor, 5*time.Millisecond)
	require.Equal(t, spec.ChangeLive, answer(t, s.Submit(dvrSpec(0, false))))
	assert.False(t, dvrInfo(t, lib).Attached)
	assert.Empty(t, s.View().Packs)
}

// A server without dvr.dir runs a recorded stream without its recording,
// and says so until the stream stops asking.
func TestDVRWithoutLibrary(t *testing.T) {
	r := newRig(t)
	sp := dvrSpec(24, true)
	s := r.start(sp)
	waitRunning(t, s)
	assert.Equal(t, "dvr: the server runs without dvr.dir", s.Status().LastError)
	pack := s.View().Packs["cam"]
	require.NotNil(t, pack)
	require.Eventually(t, func() bool { return len(pack.Snapshot().Segments) > 0 }, waitFor, 5*time.Millisecond)

	sp.DVR = &spec.DVR{} // retention_hours 0
	require.Equal(t, spec.ChangeLive, answer(t, s.Submit(sp)))
	assert.Empty(t, s.Status().LastError)
	assert.Same(t, pack, s.View().Packs["cam"])
}

// A recorder the library refuses (it is closed) is the stream's last error,
// said once; the stream runs and records once it is asked again with a
// library that works.
func TestDVRLibraryClosed(t *testing.T) {
	lib := openLib(t, t.TempDir())
	require.NoError(t, lib.Close())
	r := newRig(t)
	r.env.DVR = lib
	s := r.start(dvrSpec(24, true))
	waitRunning(t, s)
	assert.Equal(t, "dvr: recorder: the library is closed", s.Status().LastError)
	assert.Len(t, s.View().Packs, 1)
}

// The recording begins before the generation's first View is published:
// a stream seen running with its View has its recorder, its feed on the
// packager from the first segment, or its "dvr: " last error. The Run
// goroutine is held at that first publish, as a loaded machine may hold it.
func TestDVRBegunBeforeFirstView(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lib     bool
		hls     bool
		lastErr string
	}{
		{"hls off", true, false, ""},
		{"hls on", true, true, ""},
		{"no library", false, true, "dvr: the server runs without dvr.dir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTap(t)
			r := newRig(t)
			var lib *dvr.Library
			if tc.lib {
				lib = openLib(t, t.TempDir())
				r.env.DVR = lib
			}
			r.tune = d.tune
			hold := make(chan struct{})
			var once sync.Once
			release := func() { once.Do(func() { close(hold) }) }
			t.Cleanup(release)
			r.published = func(v *View) {
				if v.Gen == 1 {
					<-hold
				}
			}
			s := r.start(dvrSpec(24, tc.hls))
			waitRunning(t, s)
			assert.Equal(t, tc.lastErr, s.Status().LastError)
			if tc.lib {
				ctx, cancel := context.WithTimeout(context.Background(), waitFor)
				in, ok := lib.Info(ctx, "cam")
				cancel()
				require.True(t, ok, "the View is published and the library knows no recording of cam")
				assert.True(t, in.Attached)
				assert.Equal(t, 1, d.nSessions())
				assert.Len(t, s.View().Packs, 1)
			}
			release()
			if tc.lib {
				d.waitSegs(t, 1)
				_, segs := d.session(0)
				assert.Equal(t, uint64(0), segs[0].seg.Seq, "the first segment packaged was not recorded")
			}
		})
	}
}

// The stream's directory is a file: the stream runs, the library says why
// it cannot record, and recording resumes by itself once the file is gone.
func TestDVRRecorderFails(t *testing.T) {
	dir := t.TempDir()
	lib := openLib(t, dir)
	path := filepath.Join(dir, "cam")
	require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
	r := newRig(t)
	r.env.DVR = lib
	s := r.start(dvrSpec(24, true))
	waitRunning(t, s)
	require.Eventually(t, func() bool {
		in := dvrInfo(t, lib)
		return strings.HasPrefix(in.LastError, "dvr: ") && in.Dropped.Write > 0
	}, waitFor, 5*time.Millisecond)
	in := dvrInfo(t, lib)
	assert.NotContains(t, in.LastError, dir)
	assert.Zero(t, in.Segments)
	assert.False(t, strings.HasPrefix(s.Status().LastError, prefixDVR), s.Status().LastError)
	assert.Equal(t, "running", s.Status().State)

	require.NoError(t, os.Remove(path))
	require.Eventually(t, func() bool {
		lib.Sweep(time.Now()) // asks the failed open again
		return dvrInfo(t, lib).Segments > 0
	}, waitFor, 20*time.Millisecond, "recording did not resume")
	assert.True(t, dvrInfo(t, lib).Attached)
}

// A change of the hours or of the cap alone keeps the session and the
// packagers; so does an input switch, under a ladder whose transcoder goes
// on (invariant 3).
func TestDVRHoursEditTouchesNothing(t *testing.T) {
	lib := openLib(t, t.TempDir())
	d := newTap(t)
	r := newRig(t)
	r.env.DVR = lib
	r.tune = d.tune
	fakeChild(t, &r.env)
	sp := withInputs(ladderSpec("720"), urlA)
	sp.DVR = &spec.DVR{RetentionHours: 24}
	s := r.start(sp)
	waitRunning(t, s)
	d.waitSegs(t, 1)
	pack := s.View().Packs["cam"]
	before := s.Status()
	require.NotNil(t, before.Transcoder)

	sp.DVR = &spec.DVR{RetentionHours: 48, MaxSizeMB: 200}
	require.Equal(t, spec.ChangeLive, answer(t, s.Submit(sp)))
	assert.Same(t, pack, s.View().Packs["cam"])
	assert.Equal(t, 1, d.nSessions(), "a new session began")
	assert.Equal(t, []string{"start"}, d.recorded())
	d.waitSegs(t, 2)
	// The library applies the new limits (Configure), not the supervisor.
	assert.Equal(t, dvr.Limits{RetentionHours: 24}, dvrInfo(t, lib).Limits)

	// The input switches: the recording goes on in its session.
	sp = withInputs(sp, urlB)
	require.Equal(t, spec.ChangeLive, answer(t, s.Submit(sp)))
	require.Eventually(t, func() bool { return r.sc.opened(urlB) == 1 }, waitFor, time.Millisecond)
	_, segs := d.session(0)
	d.waitSegs(t, len(segs)+2)
	now := s.Status()
	assert.Equal(t, before.Generation, now.Generation)
	require.NotNil(t, now.Transcoder)
	assert.Equal(t, before.Transcoder.PID, now.Transcoder.PID, "the transcoder was restarted")
	assert.Equal(t, before.Transcoder.Spawns, now.Transcoder.Spawns)
	assert.Same(t, pack, s.View().Packs["cam"])
	assert.Equal(t, 1, d.nSessions(), "a new session began")
	assert.Equal(t, []string{"start"}, d.recorded())
}

// Turning DVR on hands the feed to a packager that runs, even when the same
// edit turns HLS and DASH off; with none running, the edit that turns DVR
// and HLS on starts one, announced with HLS only once it runs.
func TestDVROnWithOutputEdit(t *testing.T) {
	t.Run("hls off", func(t *testing.T) {
		lib := openLib(t, t.TempDir())
		d := newTap(t)
		r := newRig(t)
		r.env.DVR = lib
		r.tune = d.tune
		s := r.start(dvrSpec(0, true))
		waitRunning(t, s)
		pack := s.View().Packs["cam"]
		require.NotNil(t, pack)

		require.Equal(t, spec.ChangeLive, answer(t, s.Submit(dvrSpec(24, false))))
		v := s.View()
		assert.False(t, v.Outputs.HLS)
		require.Len(t, v.Packs, 1)
		assert.Same(t, pack, v.Packs["cam"], "the packager was restarted")
		assert.True(t, dvrInfo(t, lib).Attached)
		sess, _ := d.session(0)
		assert.Equal(t, dvr.Session{Target: 180000}, sess)
		d.waitSegs(t, 1)
	})
	t.Run("hls on", func(t *testing.T) {
		lib := openLib(t, t.TempDir())
		d := newTap(t)
		r := newRig(t)
		r.env.DVR = lib
		r.tune = d.tune
		var mu sync.Mutex
		var views []*View
		r.published = func(v *View) {
			mu.Lock()
			defer mu.Unlock()
			views = append(views, v)
		}
		s := r.start(dvrSpec(0, false))
		waitRunning(t, s)
		require.Empty(t, s.View().Packs)
		mu.Lock()
		seen := len(views)
		mu.Unlock()

		require.Equal(t, spec.ChangeLive, answer(t, s.Submit(dvrSpec(24, true))))
		mu.Lock()
		edit := slices.Clone(views[seen:])
		mu.Unlock()
		require.Len(t, edit, 2, "the packagers' View, then the outputs'")
		assert.False(t, edit[0].Outputs.HLS, "HLS was announced before its packager ran")
		assert.True(t, edit[1].Outputs.HLS)
		require.NotNil(t, edit[0].Packs["cam"])
		assert.Same(t, edit[0].Packs["cam"], edit[1].Packs["cam"], "the packager was restarted")
		assert.True(t, dvrInfo(t, lib).Attached)
		d.waitSegs(t, 1)
	})
}

// Between generations a DVR edit replaces the spec, and the next
// generation records.
func TestDVREditWhileIdle(t *testing.T) {
	lib := openLib(t, t.TempDir())
	d := newTap(t)
	r := newRig(t)
	r.env.DVR = lib
	r.tune = d.tune
	sp := dvrSpec(0, true)
	s := r.start(sp)
	waitRunning(t, s)
	failGen(t, s, "part")
	r.after.next(t) // the backoff; never fired
	require.Equal(t, "backoff", s.Status().State)
	assert.Zero(t, d.nSessions())

	require.Equal(t, spec.ChangeLive, answer(t, s.Submit(withDVR(sp, 24))))
	waitGen(t, s, 2)
	require.Eventually(t, func() bool { return d.nSessions() == 1 }, waitFor, time.Millisecond)
	d.waitSegs(t, 1)
	assert.True(t, dvrInfo(t, lib).Attached)
}

func TestCloneSpecCopiesDVR(t *testing.T) {
	sp := dvrSpec(24, true)
	sp.DVR.MaxSizeMB = 200
	c := cloneSpec(sp)
	require.NotNil(t, c.DVR)
	assert.NotSame(t, sp.DVR, c.DVR)
	assert.Equal(t, *sp.DVR, *c.DVR)
	c.DVR.RetentionHours = 1
	assert.Equal(t, 24, sp.DVR.RetentionHours)
	assert.Nil(t, cloneSpec(camSpec()).DVR)
}

func TestLimitsOf(t *testing.T) {
	assert.Equal(t, dvr.Limits{}, limitsOf(camSpec()))
	sp := dvrSpec(24, false)
	sp.DVR.MaxSizeMB = 100
	assert.Equal(t, dvr.Limits{RetentionHours: 24, MaxBytes: 100 << 20}, limitsOf(sp))
}

// dump lists every segment handed to each feed, for a failure's message.
func (d *dvrTap) dump() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := ""
	for i, segs := range d.segs {
		out += fmt.Sprintf("\nsession %d:", i)
		for _, sg := range segs {
			out += fmt.Sprintf(" seq=%d parts=%d start=%d end=%d wallend=%d;", sg.seg.Seq, len(sg.seg.Parts), sg.seg.Start, sg.seg.End, wallEnd(sg))
		}
	}
	return out
}

// The supervisor publishes recording.started when a session begins and
// recording.stopped, with the reason Feed.Close returned, when it ends
// (R-DV24): on the stream's name, in that order, with their JSON.
func TestDVREvents(t *testing.T) {
	lib := openLib(t, t.TempDir())
	rec := recorder(t)
	r := newRig(t)
	r.env.DVR = lib
	r.env.Events = rec.bus
	sp := dvrSpec(24, false)
	s := r.start(sp)
	waitRunning(t, s)
	started := rec.wait(t, events.RecordingStarted.Type(), "cam", 1)
	assert.Equal(t, events.None{}, started[0].Data)

	require.Equal(t, spec.ChangeLive, answer(t, s.Submit(withDVR(sp, 0))))
	rec.sync(t)
	var bodies []string
	for _, e := range rec.all() {
		if strings.HasPrefix(string(e.ev.Type), "recording.") {
			assert.Equal(t, "cam", e.ev.Stream)
			bodies = append(bodies, string(e.ev.Type)+" "+e.body)
		}
	}
	require.Len(t, bodies, 2)
	assert.Contains(t, bodies[0], "recording.started ")
	assert.Contains(t, bodies[0], `"data":{}`)
	assert.Contains(t, bodies[1], "recording.stopped ")
	assert.Contains(t, bodies[1], `"data":{"reason":"dvr_off"}`)
	assert.Equal(t, events.RecordingEnd{Reason: dvr.StopDVROff}, rec.of(events.RecordingStopped.Type(), "cam")[0].Data)
}
