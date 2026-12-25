package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

// The live statistics of the stream status: the rates, the pictures and the
// packet loss of the inputs, and the status of every stream at once.

// statsClip is a 6 s TS of 640x360 H.264 at 25 fps, about 2 Mb/s of it, and
// 48 kHz stereo AAC. It is made to be looped: the first packet of each PID
// carries discontinuity_indicator. Without it, a clip whose last video packet
// happens to have the continuity counter of its first one loses a keyframe at
// each loop, since the server rightly takes the first for a duplicate.
func statsClip(t *testing.T) []byte {
	t.Helper()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	out := filepath.Join(t.TempDir(), "clip.ts")
	b, err := exec.CommandContext(t.Context(), ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=25,noise=alls=40:allf=t",
		"-f", "lavfi", "-i", "sine=frequency=1000:sample_rate=48000", "-t", "6",
		"-c:v", "libx264", "-preset", "veryfast", "-profile:v", "main", "-pix_fmt", "yuv420p", "-g", "25",
		"-b:v", "2M", "-maxrate", "2M", "-bufsize", "1M",
		"-c:a", "aac", "-ac", "2", "-b:a", "96k", "-mpegts_flags", "+initial_discontinuity", "-f", "mpegts", out).CombinedOutput()
	require.NoError(t, err, "%s", e2eShow(b))
	clip, err := os.ReadFile(out)
	require.NoError(t, err)
	seen := map[uint16]bool{}
	for r := mpegts.NewReader(bytes.NewReader(clip)); ; {
		p, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if !seen[p.PID] {
			seen[p.PID] = true
			require.True(t, p.Discontinuity, "PID %#x starts with a discontinuity_indicator", p.PID)
		}
	}
	return clip
}

// payloadKbps is the media payload rate of a TS, in kilobits per second of
// its video.
func payloadKbps(t *testing.T, clip []byte) float64 {
	t.Helper()
	n, video := 0, 0
	for _, f := range tsFrames(t, clip) {
		n += f.Size()
		if f.Kind() == media.KindVideo {
			video++
		}
	}
	require.NotZero(t, video)
	return float64(n) * 8 / 1000 / (float64(video) / videoRate)
}

// TestStreamStatsLive: after 6 s of a 2 Mb/s feed the status shows the
// active input's rate within 50 % of the feeder's, the video track's size
// and frame rate, the audio track's sampling and one HLS viewer, and
// openstreamer_stream_input_bytes_total grows at the rate the status shows.
func TestStreamStatsLive(t *testing.T) {
	t.Parallel()
	clip := statsClip(t)
	want := payloadKbps(t, clip)
	require.InDelta(t, 2000, want, 600, "the feed is about 2 Mb/s")
	m := serverWithStreams(t, "")
	port := freeUDPPort(t)
	hookCreate(t, m, spec.Stream{
		Name:    "cam",
		Inputs:  []spec.Input{{URL: "udp://127.0.0.1:" + strconv.Itoa(port)}},
		Outputs: &spec.Outputs{HLS: true},
	})
	waitBound(t, port)
	sendLoop(t, port, clip)
	m.running(t, "cam")
	sessListed(t, m, "cam")
	viewer := openURL(t, m, sessHLS, m.url(stream.OutHLS, "cam"), "stats-viewer")
	viewer.started(t)
	time.Sleep(6 * time.Second)

	// The frame rate is an average over seconds: a stall of a loaded host
	// shows in it for a while.
	var st stream.Status
	pollUntil(t, serverWait, func() bool {
		st = m.status(t, "cam")
		return slices.ContainsFunc(st.Tracks, func(tr stream.Track) bool {
			return tr.Kind == "video" && math.Abs(tr.FPS-videoRate) <= 1
		})
	}, "the video track's fps is 25; the last status has %+v", &st.Tracks)
	t.Logf("the feed is %.0f kb/s: input_stats %+v, tracks %+v", want, st.InputStats, st.Tracks)
	require.Len(t, st.InputStats, 1)
	in := st.InputStats[0]
	assert.Equal(t, "active", in.State)
	assert.Empty(t, in.Errors)
	assert.Nil(t, in.PacketLoss, "a UDP input measures no loss")
	assert.InDelta(t, want, in.BitrateKbps, want/2, "input_stats[0].bitrate_kbps")
	require.Len(t, st.Tracks, 2)
	for _, tr := range st.Tracks {
		assert.Positive(t, tr.BitrateKbps, tr.Kind)
		if tr.Kind == "video" {
			assert.Equal(t, []int{640, 360}, []int{tr.Width, tr.Height}, "the picture")
			continue
		}
		assert.Equal(t, []int{2, 48000}, []int{tr.Channels, tr.SampleRate}, "the audio")
	}
	assert.Equal(t, 1, st.Sessions["hls"], "sessions.hls")
	assert.Nil(t, st.Renditions, "no ladder")

	bytesIn := func() (float64, time.Time) {
		v := m.metric(t, "openstreamer_stream_input_bytes_total", "stream", "cam", "input", "0")
		return v, time.Now()
	}
	first, at := bytesIn()
	time.Sleep(2 * time.Second)
	second, then := bytesIn()
	grown := float64(in.BitrateKbps) * 1000 / 8 * then.Sub(at).Seconds()
	assert.InDelta(t, grown, second-first, grown/2, "openstreamer_stream_input_bytes_total grows at the shown rate")
}

// inputLoss is packet_loss of name's input 0 and whether the key is there,
// read from the JSON as sent.
func inputLoss(t *testing.T, m *harness, name string) (loss stream.PacketLoss, ok bool) {
	t.Helper()
	code, body := m.get(t, "/api/v1/streams/"+name+"/status")
	require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
	var doc struct {
		InputStats []map[string]json.RawMessage `json:"input_stats"`
	}
	require.NoError(t, json.Unmarshal(body, &doc), "%s", e2eShow(body))
	require.NotEmpty(t, doc.InputStats)
	raw, ok := doc.InputStats[0]["packet_loss"]
	if ok {
		require.NoError(t, json.Unmarshal(raw, &loss), "%s", e2eShow(raw))
	}
	return loss, ok
}

// TestStreamStatsSRTLoss: packet_loss is there for an SRT caller input, for
// an SRT listener input once its publisher has connected and not before, and
// for a publish:// input fed over SRT; a publish:// input fed over RTMP has
// none. Nothing is lost on the loopback.
func TestStreamStatsSRTLoss(t *testing.T) {
	t.Parallel()
	ffmpeg := apFFmpegPeer(t)
	a := apStart(t, apOpt{tokens: true})
	m := a.harness
	hookCreate(t, m, spec.Stream{Name: "src", Inputs: []spec.Input{{URL: fixtureSource(t)}}, Outputs: &spec.Outputs{SRT: true}})
	m.running(t, "src")
	one := func(name, u string) {
		t.Helper()
		hookCreate(t, m, spec.Stream{Name: name, Inputs: []spec.Input{{URL: u}}, Outputs: &spec.Outputs{HTTPTS: true}})
	}
	measured := func(name string) {
		t.Helper()
		m.running(t, name)
		var loss stream.PacketLoss
		pollUntil(t, serverWait, func() bool {
			var ok bool
			loss, ok = inputLoss(t, m, name)
			return ok && loss.Received > 0
		}, "%s has packet_loss.received", name)
		assert.Zero(t, loss.Lost, "%s: packets lost", name)
	}

	// The longer latencies keep a stall of a loaded host from counting as
	// loss: SRT drops what is later than its latency.
	one("caller", "srt://"+m.addrs.SRT+"?streamid=live/src&latency=1000")
	measured("caller")

	port := freeUDPPort(t)
	one("listener", fmt.Sprintf("srt://127.0.0.1:%d?mode=listener&latency=1000", port))
	waitBound(t, port)
	pollUntil(t, serverWait, func() bool { return m.status(t, "listener").InputStats[0].State == "opening" }, "the listener waits")
	_, ok := inputLoss(t, m, "listener")
	assert.False(t, ok, "a listener without a publisher has no packet_loss key")
	p := apFFmpeg(t, ffmpeg, "srt caller", "-re", "-stream_loop", "-1", "-i", fxFixture("h264_aac.ts"), "-c", "copy",
		"-f", "mpegts", fmt.Sprintf("srt://127.0.0.1:%d?mode=caller&latency=1000000", port))
	measured("listener")
	require.True(t, apAlive(p), "%s", p.tail())

	one("pubsrt", "publish://")
	p = a.publish(t, ffmpeg, apSRT, "live/pubsrt", apHour(t, "pubsrt"))
	measured("pubsrt")
	require.True(t, apAlive(p), "%s", p.tail())

	one("pubrtmp", "publish://")
	a.publish(t, ffmpeg, apRTMP, "live/pubrtmp", apHour(t, "pubrtmp"))
	m.running(t, "pubrtmp")
	pollUntil(t, serverWait, func() bool { return m.status(t, "pubrtmp").InputStats[0].BitrateKbps > 0 }, "pubrtmp's input has a rate")
	_, ok = inputLoss(t, m, "pubrtmp")
	assert.False(t, ok, "a publisher over RTMP has no packet_loss key")
}

// TestStatusListThousandFast: with as many streams as a config may hold, a
// source and 999 copy:// streams of it that all run, GET /api/v1/status
// answers in under 2 s and holds every stream with its input_stats. The
// bound is generous: BenchmarkManagerStatuses holds the tight one.
//
// Not parallel: beside the other scenarios the request waits for their work
// and its time is not the server's, and a thousand running streams would
// disturb theirs. The fastest of ten requests counts, for the other packages'
// tests still share the host's CPUs.
func TestStatusListThousandFast(t *testing.T) {
	var b strings.Builder
	// Ten frames a second and no audio: the scenario measures the status,
	// not a thousand streams' media.
	b.WriteString("streams:\n  - name: src\n    inputs: [{url: \"fixtures://h264_aac_10fps.ts\"}]\n    layout: [video]\n    outputs: {httpts: true}\n")
	for i := range spec.MaxStreams - 1 {
		fmt.Fprintf(&b, "  - name: copy%03d\n    inputs: [{url: \"copy://src\"}]\n    layout: [video]\n    outputs: {httpts: true}\n", i)
	}
	m := serverWithStreams(t, b.String())
	require.Empty(t, m.configStatus(t).LoadErrors)

	list := func() (sts []stream.Status, took time.Duration) {
		t.Helper()
		start := time.Now()
		code, body := m.get(t, "/api/v1/status")
		took = time.Since(start)
		require.Equal(t, http.StatusOK, code)
		var doc struct {
			Streams []stream.Status `json:"streams"`
		}
		require.NoError(t, json.Unmarshal(body, &doc))
		return doc.Streams, took
	}
	pollUntil(t, runLimit, func() bool {
		sts, _ := list()
		for _, st := range sts {
			if st.State != "running" {
				return false
			}
		}
		return true
	}, "every stream runs")
	sts, fastest := list()
	for range 9 {
		_, took := list()
		fastest = min(fastest, took)
	}
	t.Logf("GET /api/v1/status of %d streams took %v at the fastest", len(sts), fastest)
	assert.Less(t, fastest, 2*time.Second)
	require.Len(t, sts, 1000)
	for _, st := range sts {
		require.Len(t, st.InputStats, 1, st.Name)
		require.Equal(t, "active", st.InputStats[0].State, st.Name)
	}
}
