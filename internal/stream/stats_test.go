package stream

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// sampleOver samples s at t0, waits until the source hub has been written
// n more frames, and samples it again at t0+1s: every rate is then known
// and positive.
func sampleOver(t *testing.T, s *Supervisor, n uint64) {
	t.Helper()
	h := currentGen(s).source
	t0 := time.Now()
	s.Sample(t0)
	grown(t, h, n)
	s.Sample(t0.Add(time.Second))
}

// written returns the frames written to h's tracks so far.
func written(h *hub.Hub) uint64 {
	var n uint64
	for _, tc := range h.TrackConfigs() {
		n += tc.Frames
	}
	return n
}

// grown waits until n more frames have been written to h. A subscriber's
// count does not do: a new subscriber is first given the hub's backlog,
// frames written before it came.
func grown(t *testing.T, h *hub.Hub, n uint64) {
	t.Helper()
	want := written(h) + n
	require.Eventually(t, func() bool { return written(h) >= want }, waitFor, time.Millisecond,
		"the hub was not written %d more frames", n)
}

// copyLadder is ladderSpec("720p", "copy") with its second rung a copy.
func copyLadder() spec.Stream {
	sp := ladderSpec("720p", "copy")
	sp.Transcode.Renditions[1] = spec.Rendition{Label: "copy", Copy: true}
	return sp
}

// waitInput0 waits until input 0 is active and input 1 is not open: at the
// start another input may win the race to a first key, and input 0 then
// takes over by fail-back.
func waitInput0(t *testing.T, s *Supervisor) {
	t.Helper()
	require.Eventually(t, func() bool {
		st := s.Status()
		return st.ActiveInput == 0 && len(st.InputStats) == 2 && st.InputStats[0].State == "active" &&
			(st.InputStats[1].State == "idle" || st.InputStats[1].State == "opening")
	}, waitFor, time.Millisecond, "input 0 did not become the only open input: %+v", s.Status().InputStats)
}

func TestStatusInputStats(t *testing.T) {
	r := newRig(t)
	s := r.start(withInputs(camSpec(), urlA, urlB))
	waitRunning(t, s)
	waitInput0(t, s)

	st := s.Status()
	require.Len(t, st.InputStats, 2)
	for i, in := range st.InputStats {
		assert.Equal(t, i, in.Index)
		assert.NotNil(t, in.Errors, "input %d", i)
		assert.Empty(t, in.Errors, "input %d", i)
		assert.Nil(t, in.PacketLoss, "input %d", i)
	}
	assert.Equal(t, "active", st.InputStats[0].State)
	assert.Contains(t, []string{"idle", "opening"}, st.InputStats[1].State)
	assert.Zero(t, st.InputStats[0].BitrateKbps, "before two samples")
	assert.Zero(t, st.InputStats[1].BitrateKbps, "before two samples")

	sampleOver(t, s, 20)
	st = s.Status()
	assert.Positive(t, st.InputStats[0].BitrateKbps)

	// The JSON always has the list and each entry's errors.
	body, err := json.Marshal(st)
	require.NoError(t, err)
	var back struct {
		InputStats []map[string]any `json:"input_stats"`
	}
	require.NoError(t, json.Unmarshal(body, &back))
	require.Len(t, back.InputStats, 2)
	assert.Equal(t, []any{}, back.InputStats[0]["errors"])
	assert.NotContains(t, back.InputStats[0], "packet_loss")
}

func TestStatusTrackDetails(t *testing.T) {
	r := newRig(t)
	s := r.start(camSpec())
	waitRunning(t, s)
	sampleOver(t, s, 40)

	st := s.Status()
	want := map[int]hub.TrackConfig{}
	for _, tc := range currentGen(s).source.TrackConfigs() {
		want[tc.Track] = tc
	}
	kinds := make([]string, 0, len(st.Tracks))
	for _, tr := range st.Tracks {
		kinds = append(kinds, tr.Kind)
		cfg := want[tr.Track].Config
		require.NotNil(t, cfg, "track %d", tr.Track)
		assert.Positive(t, tr.BitrateKbps, "track %d", tr.Track)
		switch tr.Kind {
		case "video":
			assert.Equal(t, cfg.Width, tr.Width)
			assert.Equal(t, cfg.Height, tr.Height)
			assert.Positive(t, tr.Width)
			assert.Positive(t, tr.FPS)
			assert.Zero(t, tr.Channels)
			assert.Zero(t, tr.SampleRate)
		case "audio":
			assert.Equal(t, cfg.Channels, tr.Channels)
			assert.Equal(t, cfg.SampleRate, tr.SampleRate)
			assert.Positive(t, tr.SampleRate)
			assert.Zero(t, tr.Width)
			assert.Zero(t, tr.FPS, "fps is of video only")
		}
	}
	assert.ElementsMatch(t, []string{"video", "audio"}, kinds)
}

func TestStatusRenditions(t *testing.T) {
	r := newRig(t)
	fakeChild(t, &r.env)
	s := r.start(copyLadder())
	waitRunning(t, s)
	require.Eventually(t, func() bool {
		tr := s.Status().Transcoder
		return tr != nil && tr.Spawns == 1 && tr.PID != 0
	}, waitFor, time.Millisecond)

	st := s.Status()
	require.Len(t, st.Renditions, 2)
	assert.Equal(t, "cam_720p", st.Renditions[0].Name)
	assert.Equal(t, "720p", st.Renditions[0].Label)
	assert.Equal(t, 1000, st.Renditions[0].TargetBitrateKbps)
	assert.Equal(t, "cam_copy", st.Renditions[1].Name)
	assert.Equal(t, "copy", st.Renditions[1].Label)
	assert.Zero(t, st.Renditions[1].TargetBitrateKbps, "a copy rung has no target")
	for _, rd := range st.Renditions {
		assert.Zero(t, rd.Restarts, rd.Name)
		assert.Nil(t, rd.Speed, "%s: before two samples", rd.Name)
		assert.NotNil(t, rd.Tracks, rd.Name)
	}

	// The rungs' hubs get frames from the child.
	g := currentGen(s)
	t0 := time.Now()
	s.Sample(t0)
	grown(t, g.rungs[0].hub, 20)
	s.Sample(t0.Add(time.Second))
	st = s.Status()
	for _, rd := range st.Renditions {
		require.NotNil(t, rd.Speed, "%s: after two samples", rd.Name)
	}
	assert.Positive(t, st.Renditions[0].BitrateKbps)
	assert.NotEmpty(t, st.Renditions[0].Tracks)

	body, err := json.Marshal(st.Renditions[1])
	require.NoError(t, err)
	assert.NotContains(t, string(body), "target_bitrate_kbps")
	assert.Contains(t, string(body), `"speed":`)

	// A respawn is a restart of every rung.
	require.NoError(t, killPID(st.Transcoder.PID))
	require.Eventually(t, func() bool {
		st := s.Status()
		return len(st.Renditions) == 2 && st.Renditions[0].Restarts == 1 && st.Renditions[1].Restarts == 1
	}, waitFor, time.Millisecond)
}

// killPID kills the process pid.
func killPID(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}

func TestStatusNoLadderNoRenditions(t *testing.T) {
	r := newRig(t)
	s := r.start(camSpec())
	waitRunning(t, s)
	st := s.Status()
	assert.Nil(t, st.Renditions)
	body, err := json.Marshal(st)
	require.NoError(t, err)
	var back map[string]any
	require.NoError(t, json.Unmarshal(body, &back))
	assert.NotContains(t, back, "renditions")
	assert.Contains(t, back, "input_stats")
}

func TestStatusRenditionsFollowGeneration(t *testing.T) {
	r := newRig(t)
	fakeChild(t, &r.env)
	s := r.start(copyLadder())
	waitRunning(t, s)

	check := func(what string) {
		t.Helper()
		var st Status
		require.NotPanics(t, func() { st = s.Status() }, what)
		require.Len(t, st.Renditions, 2, what)
		assert.Equal(t, "cam_720p", st.Renditions[0].Name, what)
		assert.Equal(t, "720p", st.Renditions[0].Label, what)
		assert.Equal(t, 1000, st.Renditions[0].TargetBitrateKbps, what)
		assert.Equal(t, "cam_copy", st.Renditions[1].Name, what)
		assert.Equal(t, "copy", st.Renditions[1].Label, what)
		assert.Zero(t, st.Renditions[1].TargetBitrateKbps, what)
		require.NotPanics(t, func() { s.Sample(time.Now()) }, what)
		_, text := scrape(t, s)
		assert.NotContains(t, text, `hub="1080p"`, what)
		assert.NotContains(t, text, `hub="480p"`, what)
	}
	// The state rebuildFor leaves: the spec is the edited one while the
	// running generation is the old one.
	three := ladderSpec("1080p", "720p", "480p")
	for i := range three.Transcode.Renditions {
		three.Transcode.Renditions[i].BitrateKbps = 4000 - 1000*i
	}
	s.setSpec(three)
	check("a three-rung spec")
	s.setSpec(ladderSpec("480p"))
	check("a one-rung spec")
}

func TestRenditionsOf(t *testing.T) {
	a, b := hub.New(hub.Options{}), hub.New(hub.Options{})
	t.Cleanup(func() {
		a.Close()
		b.Close()
	})
	g := &generation{rungs: []rung{
		{label: "hd", served: "cam_hd", target: 2500, hub: a},
		{label: "src", served: "cam_src", hub: b},
	}}
	got := renditionsOf(g, 3)
	require.Len(t, got, 2)
	assert.Equal(t, Rendition{Name: "cam_hd", Label: "hd", TargetBitrateKbps: 2500, Restarts: 2, Tracks: []Track{}}, got[0])
	assert.Equal(t, Rendition{Name: "cam_src", Label: "src", Restarts: 2, Tracks: []Track{}}, got[1])
	assert.Zero(t, renditionsOf(g, 0)[0].Restarts, "no spawn yet is no restart")
	assert.Nil(t, renditionsOf(&generation{}, 1))
}

// Each rendition's codecs are of its own hub's tracks, not of another
// rung's.
func TestRenditionsOfCodecs(t *testing.T) {
	aac := func(asc ...byte) *hub.Hub {
		h := hub.New(hub.Options{})
		t.Cleanup(h.Close)
		h.Write(media.Frame{
			Key: true, Data: [][]byte{{1}},
			Config: &media.TrackConfig{Codec: media.CodecAAC, SampleRate: 48000, Channels: 2, ASC: asc},
		})
		return h
	}
	g := &generation{rungs: []rung{
		{label: "lc", hub: aac(0x11, 0x90)},
		{label: "he", hub: aac(0x2B, 0x11, 0x88, 0x00)},
	}}
	got := renditionsOf(g, 1)
	require.Len(t, got, 2)
	for i, want := range []string{"mp4a.40.2", "mp4a.40.5"} {
		assert.Equal(t, want, got[i].Codecs, got[i].Label)
		require.Len(t, got[i].Tracks, 1)
		assert.Equal(t, want, got[i].Tracks[0].Codecs, got[i].Label)
	}
}

func TestTrackOf(t *testing.T) {
	video := trackOf(hub.TrackConfig{
		Track: 0, Kind: media.KindVideo,
		Config:      &media.TrackConfig{Codec: media.CodecH264, Width: 1280, Height: 720},
		BitrateKbps: 1999.5, FPS: 24.996,
	})
	assert.Equal(t, Track{Track: 0, Kind: "video", Codec: "h264", BitrateKbps: 2000, Width: 1280, Height: 720, FPS: 25}, video)
	audio := trackOf(hub.TrackConfig{
		Track: 1, Kind: media.KindAudio,
		Config:      &media.TrackConfig{Codec: media.CodecAAC, SampleRate: 48000, Channels: 2},
		BitrateKbps: 127.4, FPS: 46.875,
	})
	assert.Equal(t, Track{Track: 1, Kind: "audio", Codec: "aac", BitrateKbps: 127, Channels: 2, SampleRate: 48000}, audio)
	none := trackOf(hub.TrackConfig{Track: 2, Kind: media.KindVideo})
	assert.Equal(t, Track{Track: 2, Kind: "video", Codec: "unknown"}, none)
}

// The fixture's codecs strings: H.264 Main 1.3 and AAC-LC.
const (
	videoCodecs = "avc1.4D400D"
	audioCodecs = "mp4a.40.2"
)

func TestStatusCodecs(t *testing.T) {
	r := newRig(t)
	fakeChild(t, &r.env)
	s := r.start(copyLadder())
	waitRunning(t, s)
	require.Eventually(t, func() bool {
		st := s.Status()
		return len(st.Tracks) == 2 && len(st.Renditions) == 2 &&
			len(st.Renditions[0].Tracks) == 2 && len(st.Renditions[1].Tracks) == 2
	}, waitFor, time.Millisecond)

	want := map[string]string{"video": videoCodecs, "audio": audioCodecs}
	st := s.Status()
	for _, tr := range st.Tracks {
		assert.Equal(t, want[tr.Kind], tr.Codecs, "source %s", tr.Kind)
	}
	for _, rd := range st.Renditions {
		assert.Equal(t, videoCodecs+","+audioCodecs, rd.Codecs, rd.Name)
		for _, tr := range rd.Tracks {
			assert.Equal(t, want[tr.Kind], tr.Codecs, "%s %s", rd.Name, tr.Kind)
		}
	}
	body, err := json.Marshal(st)
	require.NoError(t, err)
	assert.Contains(t, string(body), `"codecs":"`+videoCodecs+`"`)
	assert.Contains(t, string(body), `"codecs":"`+videoCodecs+","+audioCodecs+`"`)

	// Without a config there is no string, and no key.
	body, err = json.Marshal(trackOf(hub.TrackConfig{Track: 0, Kind: media.KindVideo}))
	require.NoError(t, err)
	assert.NotContains(t, string(body), "codecs")
	h := hub.New(hub.Options{})
	t.Cleanup(h.Close)
	body, err = json.Marshal(renditionsOf(&generation{rungs: []rung{{label: "hd", served: "cam_hd", hub: h}}}, 1))
	require.NoError(t, err)
	assert.NotContains(t, string(body), "codecs")
}

func TestCodecsOf(t *testing.T) {
	v := func(track int, c string) hub.TrackConfig {
		return hub.TrackConfig{Track: track, Kind: media.KindVideo, Codecs: c}
	}
	a := func(track int, c string) hub.TrackConfig {
		return hub.TrackConfig{Track: track, Kind: media.KindAudio, Codecs: c}
	}
	for _, tc := range []struct {
		name string
		in   []hub.TrackConfig
		want string
	}{
		{"no track", nil, ""},
		{"video and audio", []hub.TrackConfig{v(0, "av01.0.08M.08"), a(1, "mp4a.40.2")}, "av01.0.08M.08,mp4a.40.2"},
		{"the audio track first", []hub.TrackConfig{a(0, "mp4a.40.2"), v(1, "hvc1.1.6.L93.B0")}, "hvc1.1.6.L93.B0,mp4a.40.2"},
		{"the lowest of each kind", []hub.TrackConfig{v(0, "avc1.64001F"), v(1, "avc1.4D400D"), a(2, "mp4a.40.2"), a(3, "mp4a.40.5")}, "avc1.64001F,mp4a.40.2"},
		{"video only", []hub.TrackConfig{v(0, "avc1.64001F")}, "avc1.64001F"},
		{"audio only", []hub.TrackConfig{a(1, "mp4a.40.2")}, "mp4a.40.2"},
		{"a video without a string", []hub.TrackConfig{v(0, ""), a(1, "mp4a.40.2")}, ""},
		{"an audio without a string", []hub.TrackConfig{v(0, "avc1.64001F"), a(1, "")}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, codecsOf(tc.in)) })
	}
}

// Review Focus 15: a rendition's codecs are its variant's CODECS in the
// CMAF master of the same running stream.
func TestStatusCodecsMatchMaster(t *testing.T) {
	r := newRig(t)
	fakeChild(t, &r.env)
	// At most 200 frames a second, under 3 times real time: a segment is
	// listed once its media time has passed, and at the script's 2 ms a
	// frame, near 7 times, a fast host evicts each one before that.
	r.sc.set(func(s *script) { s.delay = 5 * time.Millisecond })
	s := r.start(copyLadder())
	waitRunning(t, s)
	srv := live.Handler(func(name string) (*live.Packager, bool) {
		p, ok := s.View().Packs[name]
		return p, ok
	})
	var m hls.MultivariantPlaylist
	require.Eventually(t, func() bool {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/live/cam/cmaf/master.m3u8", nil))
		if rec.Code != http.StatusOK {
			return false
		}
		var err error
		m, err = hls.ParseMultivariant(rec.Body.Bytes())
		return err == nil && len(m.Variants) == 2
	}, waitFor, 5*time.Millisecond, "no master with both renditions")

	st := s.Status()
	require.Len(t, st.Renditions, 2)
	for i, rd := range st.Renditions { // the master's variants are in rendition order
		assert.NotEmpty(t, rd.Codecs, rd.Name)
		assert.Equal(t, m.Variants[i].Codecs, rd.Codecs, rd.Name)
	}
}

// While an edit is applied, the running pipeline still has the old inputs:
// each entry of input_stats is of the input that inputs lists there.
func TestStatusInputStatsFollowInputs(t *testing.T) {
	r := newRig(t)
	s := r.start(withInputs(camSpec(), urlA))
	waitRunning(t, s)
	states := func(sp spec.Stream) []string {
		t.Helper()
		s.setSpec(sp) // what applyLive and rebuildFor do before the pipeline follows
		st := s.Status()
		require.Len(t, st.InputStats, len(st.Inputs))
		out := make([]string, 0, len(st.InputStats))
		for i, in := range st.InputStats {
			assert.Equal(t, i, in.Index)
			assert.NotNil(t, in.Errors)
			out = append(out, in.State)
		}
		return out
	}
	assert.Equal(t, []string{"idle", "active"}, states(withInputs(camSpec(), urlB, urlA)))
	assert.Equal(t, []string{"active", "idle"}, states(withInputs(camSpec(), urlA, urlA)), "the first entry of a source takes its input")
	assert.Equal(t, []string{"idle"}, states(withInputs(camSpec(), urlB)))
	timeout := withInputs(camSpec(), urlA)
	timeout.Inputs[0].TimeoutSec = 7
	assert.Equal(t, []string{"active"}, states(timeout), "a timeout alone is the same source")
}

func TestStatusStoppedInputStats(t *testing.T) {
	r := newMrig(t)
	sp := withInputs(camSpec(), urlA, urlB)
	sp.Disabled = true
	r.replace(sp)
	st := r.status("cam")
	require.Equal(t, "stopped", st.State)
	require.Len(t, st.InputStats, 2)
	for i, in := range st.InputStats {
		assert.Equal(t, InputStat{Index: i, State: "idle", Errors: []InputError{}}, in)
	}
	assert.Nil(t, st.Renditions)
	assert.Equal(t, -1, st.PinnedInput, "a zero would claim input 0 is pinned")
}

func TestStatusBetweenGenerationsInputStats(t *testing.T) {
	r := newRig(t)
	r.sc.set(func(s *script) { s.openErr = fmt.Errorf("refused") })
	sp := withInputs(camSpec(), urlA, urlB)
	s := NewSupervisor(sp, r.env, nil)
	// Never run: no generation.
	st := s.Status()
	require.Len(t, st.InputStats, 2)
	for i, in := range st.InputStats {
		assert.Equal(t, InputStat{Index: i, State: "idle", Errors: []InputError{}}, in)
	}
	assert.Equal(t, -1, st.PinnedInput)
	require.NotPanics(t, func() { s.Sample(time.Now()) })
}

func TestInputErrorsScrubbed(t *testing.T) {
	r := newRig(t)
	r.sc.set(func(s *script) { s.openErr = fmt.Errorf("dial rtmp://u:secret@h/app/key: refused") })
	s := r.start(camSpec())
	require.Eventually(t, func() bool {
		st := s.Status()
		return len(st.InputStats) == 1 && len(st.InputStats[0].Errors) > 0
	}, waitFor, time.Millisecond)
	for _, e := range s.Status().InputStats[0].Errors {
		assert.NotContains(t, e.Message, "secret")
		assert.NotContains(t, e.Message, "/key")
		assert.Contains(t, e.Message, "refused")
		assert.False(t, e.At.IsZero())
	}
}

// Review Focus 4: sampling and status during churn, with -race.
func TestSampleDuringTeardown(t *testing.T) {
	r := newRig(t)
	fakeChild(t, &r.env)
	sp := ladderSpec("720", "360")
	s := r.start(sp)
	waitRunning(t, s)

	quit, done := make(chan struct{}), make(chan struct{})
	var rounds atomic.Int64
	go func() {
		defer close(done)
		for {
			select {
			case <-quit:
				return
			default:
			}
			s.Sample(time.Now())
			st := s.Status()
			_, _ = json.Marshal(st)
			_, _ = scrape(t, s)
			rounds.Add(1)
		}
	}()
	for i := range 20 {
		next := sp.Clone()
		next.Layout = nil
		if i%2 == 0 {
			next.Layout = []string{"video"}
		}
		require.Equal(t, spec.ChangeRebuild, answer(t, s.Submit(next)), "edit %d", i)
		sp = next
	}
	r.stop()
	close(quit)
	<-done
	assert.Positive(t, rounds.Load())
	st := s.Status()
	assert.Equal(t, "stopped", st.State)
	assert.Nil(t, st.Renditions)
	assert.Len(t, st.InputStats, 1)
}

func TestManagerSamples(t *testing.T) {
	r := &mrig{t: t, sc: newScript(t)}
	r.m = NewManager(served(Env{Open: r.sc.Open}))
	ticks := make(chan time.Time)
	var stopped atomic.Bool
	r.m.tick = func() (<-chan time.Time, func()) {
		return ticks, func() { stopped.Store(true) }
	}
	time.Sleep(50 * time.Millisecond)
	before := runtime.NumGoroutine()
	r.run()
	r.replace(named("a"), named("b"))
	r.waitRunning("a", "b")

	t0 := time.Now()
	ticks <- t0
	// The sampler takes this tick once it is done with the first one: the
	// frames written from here on come after the first sample, and before
	// the third.
	ticks <- t0.Add(time.Millisecond)
	for _, name := range []string{"a", "b"} {
		grown(t, currentGen(r.sup(name)).source, 20)
	}
	ticks <- t0.Add(time.Second)
	// The second tick is taken; its samples may still be under way.
	require.Eventually(t, func() bool {
		for _, name := range []string{"a", "b"} {
			st := r.status(name)
			if len(st.InputStats) != 1 || st.InputStats[0].BitrateKbps == 0 {
				return false
			}
		}
		return true
	}, waitFor, time.Millisecond)

	r.stop()
	assert.True(t, stopped.Load(), "the ticker was not stopped")
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		buf := make([]byte, 1<<20)
		t.Errorf("goroutines: %d before, %d after\n%s", before, after, buf[:runtime.Stack(buf, true)])
	}
}

// The real ticker of Run: it samples by itself.
func TestManagerSamplesRealTicker(t *testing.T) {
	r := newMrig(t)
	r.replace(named("a"))
	r.waitRunning("a")
	require.Eventually(t, func() bool {
		st := r.status("a")
		return len(st.Tracks) > 0 && st.Tracks[0].BitrateKbps > 0
	}, waitFor, 10*time.Millisecond)
}

// lossReader is a reader that is an ingest.LossCounter with fixed counts.
type lossReader struct {
	ingest.Reader
	lost, received uint64
}

func (r *lossReader) Loss() (lost, received uint64, ok bool) { return r.lost, r.received, true }

func TestCollectTrackAndInputSeries(t *testing.T) {
	t.Run("plain", func(t *testing.T) {
		r := newRig(t)
		s := r.start(withInputs(camSpec(), urlA, urlB))
		waitRunning(t, s)
		sampleOver(t, s, 20)
		r.sc.pause()
		t.Cleanup(r.sc.resume)
		g := currentGen(s)
		// The totals settle once the paused readers' last frames are in.
		var samples []metricstest.Sample
		var text string
		require.Eventually(t, func() bool {
			ins := g.pipe.InputStats()
			tcs := g.source.TrackConfigs()
			samples, text = scrape(t, s)
			for i, in := range ins {
				input := strconv.Itoa(i)
				if !metricFound(samples, "openstreamer_stream_input_bytes_total", float64(in.Bytes), "stream", "cam", "input", input) ||
					!metricFound(samples, "openstreamer_stream_input_frames_total", float64(in.Frames), "stream", "cam", "input", input) {
					return false
				}
			}
			for _, tc := range tcs {
				labels := []string{"stream", "cam", "hub", "source", "track", strconv.Itoa(tc.Track), "kind", kindName(tc.Kind)}
				if !metricFound(samples, "openstreamer_track_bytes_total", float64(tc.Bytes), labels...) ||
					!metricFound(samples, "openstreamer_track_frames_total", float64(tc.Frames), labels...) {
					return false
				}
			}
			return len(tcs) == 2 && ins[0].Bytes > 0
		}, waitFor, 5*time.Millisecond)
		assert.NotContains(t, text, "openstreamer_stream_input_packets_lost_total")
		assert.NotContains(t, text, "openstreamer_stream_input_packets_received_total")
		assert.NotContains(t, text, `hub="720"`)
	})
	// A live edit that puts an input in front moves the old one: the series
	// of each index goes on from where it was, and no total jumps.
	t.Run("live edit", func(t *testing.T) {
		r := newRig(t)
		sp := withInputs(camSpec(), urlA)
		s := r.start(sp)
		waitRunning(t, s)
		const bytesName, framesName = "openstreamer_stream_input_bytes_total", "openstreamer_stream_input_frames_total"
		require.Eventually(t, func() bool {
			return metric(t, s, framesName, "stream", "cam", "input", "0") >= 50
		}, waitFor, time.Millisecond)
		r.sc.pause()
		t.Cleanup(r.sc.resume)
		// The totals settle once the paused reader's last frame is in.
		var a pipeline.InputStat
		require.Eventually(t, func() bool {
			last := a.Frames
			a = currentGen(s).pipe.InputStats()[0]
			return a.Frames == last
		}, waitFor, 10*time.Millisecond)
		require.Equal(t, spec.ChangeLive, answer(t, s.Submit(withInputs(sp, urlC, urlA))))
		assert.Equal(t, a.Bytes, currentGen(s).pipe.InputStats()[1].Bytes, "the input keeps its totals")
		for _, want := range []struct {
			name, input string
			v           float64
		}{
			{bytesName, "0", float64(a.Bytes)},
			{framesName, "0", float64(a.Frames)},
			{bytesName, "1", 0},
			{framesName, "1", 0},
		} {
			assert.InDelta(t, want.v, metric(t, s, want.name, "stream", "cam", "input", want.input), 0, "%s of input %s", want.name, want.input)
		}
	})
	t.Run("loss", func(t *testing.T) {
		r := newRig(t)
		open := r.env.Open
		r.env.Open = func(ctx context.Context, url string) (ingest.Reader, error) {
			rd, err := open(ctx, url)
			if err != nil {
				return nil, err
			}
			return &lossReader{Reader: rd, lost: 3, received: 1000}, nil
		}
		s := r.start(withInputs(camSpec(), urlA, urlB))
		waitRunning(t, s)
		waitInput0(t, s)
		// Input 1 is closed once input 0 is active: a pull input below the
		// active one is not open.
		require.Eventually(t, func() bool {
			ins := s.Status().InputStats
			pl := ins[0].PacketLoss
			return pl != nil && *pl == PacketLoss{Lost: 3, Received: 1000} && ins[1].State == "idle"
		}, waitFor, time.Millisecond)
		assert.Nil(t, s.Status().InputStats[1].PacketLoss, "input 1 has no open reader")
		samples, text := scrape(t, s)
		assert.True(t, metricFound(samples, "openstreamer_stream_input_packets_lost_total", 3, "stream", "cam", "input", "0"), text)
		assert.True(t, metricFound(samples, "openstreamer_stream_input_packets_received_total", 1000, "stream", "cam", "input", "0"), text)
		_, ok := metricstest.Find(samples, "openstreamer_stream_input_packets_lost_total", "stream", "cam", "input", "1")
		assert.False(t, ok, "input 1 has no reader")
	})
	t.Run("ladder", func(t *testing.T) {
		r := newRig(t)
		fakeChild(t, &r.env)
		s := r.start(ladderSpec("720"))
		waitRunning(t, s)
		g := currentGen(s)
		tap(t, g.rungs[0].hub, "stats test").more(t, 20)
		r.sc.pause()
		t.Cleanup(r.sc.resume)
		// The totals settle once the last frames are through the child.
		require.Eventually(t, func() bool {
			hubs := map[string][]hub.TrackConfig{"source": g.source.TrackConfigs(), "720": g.rungs[0].hub.TrackConfigs()}
			samples, _ := scrape(t, s)
			for name, tcs := range hubs {
				if len(tcs) == 0 {
					return false
				}
				for _, tc := range tcs {
					labels := []string{"stream", "cam", "hub", name, "track", strconv.Itoa(tc.Track), "kind", kindName(tc.Kind)}
					if tc.Frames == 0 ||
						!metricFound(samples, "openstreamer_track_bytes_total", float64(tc.Bytes), labels...) ||
						!metricFound(samples, "openstreamer_track_frames_total", float64(tc.Frames), labels...) {
						return false
					}
				}
			}
			return true
		}, waitFor, 5*time.Millisecond)
	})
	t.Run("a rung named source", func(t *testing.T) {
		r := newRig(t)
		fakeChild(t, &r.env)
		s := r.start(ladderSpec("source"))
		waitRunning(t, s)
		tap(t, currentGen(s).rungs[0].hub, "stats test").more(t, 20)
		// The scrape stays valid: scrape parses it strictly.
		samples, _ := scrape(t, s)
		assert.True(t, metricFound(samples, "openstreamer_stream_up", 1, "stream", "cam"))
	})
}
