package load_test

import (
	"net"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
)

// marksFilter is the marks' filter as a lavfi input holds it.
var marksFilter = avsync.Marks{Period: load.MarkEvery, First: load.MarkFirst}.Filter("v", "a", "out0", "out1")

func namesOf(specs []load.Spec) []string {
	out := make([]string, 0, len(specs))
	for _, s := range specs {
		out = append(out, s.Name)
	}
	return out
}

func TestSourcesTable(t *testing.T) {
	t.Parallel()
	require.NoError(t, avsync.Marks{Period: load.MarkEvery, First: load.MarkFirst}.Check())
	p := testPlan()
	p.SourceHeight = 240
	specs := load.Sources(p, testSecrets())
	want := []struct {
		name string
		to   []string // the end of its arguments
	}{
		{"src-rtmp", []string{"-f", "flv", "rtmp://127.0.0.1:21937/ingest/s-rtmp"}},
		{"src-rtmps", []string{"-f", "flv", "rtmps://127.0.0.1:21936/ingest/s-rtmps"}},
		{"src-mtx", []string{"-f", "rtsp", "-rtsp_transport", "tcp", "rtsp://127.0.0.1:28554/soak-rtsp"}},
		{"src-fo", []string{"-f", "rtsp", "-rtsp_transport", "tcp", "rtsp://127.0.0.1:28554/soak-fo"}},
		{"src-srtc", []string{"-f", "mpegts", "srt://127.0.0.1:29000?mode=caller&passphrase=made-input"}},
		{"src-srtl", []string{"-f", "mpegts", "srt://127.0.0.1:29100?mode=listener"}},
		{"src-udp", []string{"-f", "mpegts", "udp://127.0.0.1:25000?pkt_size=1316"}},
		{"src-rtp", []string{"-f", "rtp_mpegts", "rtp://127.0.0.1:25002?rtcpport=25003"}},
		{"src-ladder", []string{"-f", "mpegts", "srt://127.0.0.1:29001?mode=caller"}},
	}
	names := make([]string, 0, len(want))
	for _, w := range want {
		names = append(names, w.name)
		s := byName(t, specs, w.name)
		assert.Equal(t, w.to, s.Args[len(s.Args)-len(w.to):], w.name)
		assert.True(t, s.Detach, w.name)
		assert.Empty(t, s.Mounts, w.name)
		height := "scale=-2:240"
		if w.name == "src-ladder" {
			height = "scale=-2:720"
		}
		assert.Equal(t, []string{height}, after(s.Args, "-vf"), w.name)
		gop := "50"
		if w.name == "src-mtx" {
			gop = "100"
		}
		assert.Equal(t, []string{gop}, after(s.Args, "-g"), w.name)
		assert.Contains(t, s.Args, "-re", w.name)
	}
	assert.Equal(t, names, namesOf(specs))
	for n := range 4 {
		s := load.Publisher(p, n)
		assert.Equal(t, "rtmp://127.0.0.1:21935/soakrt/c"+string(rune('0'+n)), s.Args[len(s.Args)-1])
		assert.Equal(t, []string{"50"}, after(s.Args, "-g"))
		assert.Equal(t, []string{"scale=-2:240"}, after(s.Args, "-vf"))
		assert.False(t, s.Detach)
		specs = append(specs, s)
	}

	vod := load.VODFile(p, "/data/vod")
	assert.Equal(t, []string{"600", "6"}, after(vod.Args, "-t"))
	assert.Contains(t, vod.Args, "/data/vod/loop.mp4")
	assert.Equal(t, "/data/vod/short.mp4", vod.Args[len(vod.Args)-1])
	assert.Equal(t, []string{"+faststart", "+faststart"}, after(vod.Args, "-movflags"))
	assert.Equal(t, []load.Mount{{Host: "/data/vod", Container: "/data/vod"}}, vod.Mounts)
	assert.False(t, vod.Detach)
	assert.NotContains(t, vod.Args, "-re")

	for _, s := range append(specs, vod) {
		outputs := 1
		if s.Name == vod.Name {
			outputs = 2
		}
		assert.Equal(t, "ffmpeg", s.Entrypoint, s.Name)
		assert.Equal(t, soak.PinnedImages().FFmpeg, s.Image, s.Name)
		assert.Equal(t, []string{"-nostats", "-loglevel", "error"}, s.Args[:3], s.Name)
		in := after(s.Args, "-i")
		require.Len(t, in, 1, s.Name)
		assert.True(t, strings.HasSuffix(in[0], marksFilter), "%s: %s", s.Name, in[0])
		assert.Contains(t, in[0], ":rate=25[v]", s.Name)
		for flag, v := range map[string]string{
			"-ar": "48000", "-sc_threshold": "0", "-bf": "2", "-c:v": "libx264", "-preset": "superfast", "-c:a": "aac", "-b:a": "64k",
		} {
			assert.Equal(t, slices.Repeat([]string{v}, outputs), after(s.Args, flag), "%s %s", s.Name, flag)
		}
	}
}

func TestContainersListenOnLoopback(t *testing.T) {
	t.Parallel()
	specs := load.Sources(testPlan(), testSecrets())
	listening := 0
	for _, s := range specs {
		for _, a := range s.Args {
			u, err := url.Parse(a)
			if err != nil || u.Host == "" {
				continue
			}
			host, _, err := net.SplitHostPort(u.Host)
			require.NoError(t, err, s.Name)
			assert.Equal(t, "127.0.0.1", host, s.Name)
			if strings.Contains(u.RawQuery, "listen") {
				listening++
				assert.Equal(t, "src-srtl", s.Name)
			}
		}
	}
	assert.Equal(t, 1, listening)
}

func TestSourcesFollowActiveStreams(t *testing.T) {
	t.Parallel()
	p := testPlan()
	drop := func(names ...string) {
		p.Streams = slices.DeleteFunc(p.Streams, func(s string) bool { return slices.Contains(names, s) })
	}
	drop("s-rtsp")
	assert.Contains(t, namesOf(load.Sources(p, testSecrets())), "src-mtx", "s-hls reads it too")
	drop("s-hls", "s-fo")
	names := namesOf(load.Sources(p, testSecrets()))
	assert.NotContains(t, names, "src-mtx")
	assert.NotContains(t, names, "src-fo")
	assert.Contains(t, names, "src-ladder")
	drop("abr-sw")
	assert.Equal(t, []string{"src-rtmp", "src-rtmps", "src-srtc", "src-srtl", "src-udp", "src-rtp"}, namesOf(load.Sources(p, testSecrets())))
	p.Streams = nil
	assert.Empty(t, load.Sources(p, testSecrets()))
}

// allSpecs is every spec that the package makes.
func allSpecs(t *testing.T) []load.Spec {
	t.Helper()
	p := testPlan()
	specs := append(load.Sources(p, testSecrets()), load.MediaMTX(p, "/data"), load.VODFile(p, "/data/vod"))
	for n := range 4 {
		specs = append(specs, load.Publisher(p, n))
	}
	for slot := range 2 {
		s, err := load.Probe(p, slot, "http://127.0.0.1:28080/live/s-rtmp/index.m3u8", soak.NewGuard(nil))
		require.NoError(t, err)
		specs = append(specs, s)
	}
	return specs
}

func TestFixedNames(t *testing.T) {
	t.Parallel()
	assert.ElementsMatch(t, []string{
		"src-rtmp", "src-rtmps", "src-mtx", "src-fo", "src-srtc", "src-srtl", "src-udp", "src-rtp", "src-ladder",
		"mtx", "vodfile", "pub-c0", "pub-c1", "pub-c2", "pub-c3", "probe-0", "probe-1",
	}, namesOf(allSpecs(t)))
}

func TestNoSecretInArgs(t *testing.T) {
	t.Parallel()
	sec := testSecrets()
	for _, s := range allSpecs(t) {
		line := strings.Join(s.Args, "\n")
		for _, v := range sec.List() {
			if s.Name == "src-srtc" && slices.Contains(sec.SourceArgs(), v) {
				assert.Contains(t, line, v)
				continue
			}
			assert.NotContains(t, line, v, s.Name)
		}
	}
	// A passphrase that a URL would not carry as it is.
	sec.SRTInPassphrase = "a&b c"
	args := byName(t, load.Sources(testPlan(), sec), "src-srtc").Args
	assert.True(t, strings.HasSuffix(args[len(args)-1], "&passphrase=a%26b+c"))
}
