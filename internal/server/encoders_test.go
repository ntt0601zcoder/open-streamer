package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode"
)

// encodersEnv is the environment that runs the test binary as the fake
// child and, as `-probe encoders`, in the given mode of fakeEncoders.
func encodersEnv(mode string) []string {
	return fakeEnv("ok", envFakeEncoders+"="+mode)
}

// TestProbeEncoders: the encoders a transcoder prints are the list, an
// empty one included; a probe that fails, times out or prints anything else
// is nil, unknown.
func TestProbeEncoders(t *testing.T) {
	exe := testExe(t)
	for name, row := range map[string]struct {
		mode string
		want []string
	}{
		"two":                     {"print:encoders: libx264 libx265\n", []string{"libx264", "libx265"}},
		"after another line":      {"print:note\nencoders: libsvtav1\r\n", []string{"libsvtav1"}},
		"none":                    {"print:encoders:\n", []string{}},
		"exit 2":                  {"usage", nil},
		"garbage":                 {"print:\x00\xffcodecs: libx264\n", nil},
		"a name that only starts": {"print:encodersx libx264\n", nil},
		"nothing":                 {"print:", nil},
	} {
		got := probeEncoders(bg, exe, encodersEnv(row.mode))
		assert.Equal(t, row.want, got, name)
	}
	assert.Nil(t, probeEncoders(bg, filepath.Join(t.TempDir(), "gone"), nil), "no binary")

	t.Run("past the limit", func(t *testing.T) {
		saved := encodersProbeLimit
		encodersProbeLimit = 2 * time.Second
		t.Cleanup(func() { encodersProbeLimit = saved })
		pidFile := filepath.Join(t.TempDir(), "pid")
		start := time.Now()
		assert.Nil(t, probeEncoders(bg, exe, encodersEnv("sleep:"+pidFile)))
		assert.Less(t, time.Since(start), encodersProbeLimit+5*time.Second)
		b, err := os.ReadFile(pidFile)
		require.NoError(t, err)
		pid, err := strconv.Atoi(string(b))
		require.NoError(t, err)
		assert.True(t, processGone(pid), "the probe outlived its limit")
	})
}

// encodersLog is the start's log line of a transcoder whose encoders are
// unknown.
const encodersLog = `"msg":"server: the transcoder did not list its encoders: no rendition is checked against them"`

// TestServerEncoders: the server asks its transcoder once, at start, which
// encoders it has. A stream of the file that needs one it lacks is left
// stopped and an edit that adds one is refused, both naming the encoder;
// with the list unknown both run, and the start says so without the
// binary's path.
func TestServerEncoders(t *testing.T) {
	exe := testExe(t)
	hevc := func(name string) string {
		return `{"name":"` + name + `","inputs":[{"url":"rtmp://src.example/live/` + name + `"}],` +
			`"transcode":{"renditions":[{"label":"sd","codec":"h265","height":360,"bitrate_kbps":500}]},"outputs":{"hls":true}}`
	}
	const missing = "transcode.renditions[0].encoder: the transcoder has no libx265"

	t.Run("without x265", func(t *testing.T) {
		s := testConfig(t, func(su *setup) {
			su.Text = withAssets(exe, "", "  - "+hevc("cam")+"\n", ladderText("old"))
			su.Opt.TranscoderEnv = encodersEnv("print:encoders: libx264 h264_nvenc\n")
		})
		st, ok := s.Status("cam")
		require.True(t, ok)
		assert.Equal(t, "stopped", st.State)
		errs := s.status().LoadErrors
		require.Len(t, errs, 1)
		assert.Contains(t, errs[0], missing)
		s.generation("old") // an H.264 ladder runs

		r := s.do(http.MethodPut, "/api/v1/streams/two", "ops", hevc("two"))
		assert.Equal(t, http.StatusUnprocessableEntity, r.code, r.body)
		assert.Contains(t, r.body, missing)
		assert.NotContains(t, r.body, exe)
		_, ok = s.Status("two")
		assert.False(t, ok, "the refused stream was added")
		assert.NotContains(t, s.logs.String(), encodersLog)
		assert.NotContains(t, s.logs.String(), exe)
	})
	t.Run("unknown", func(t *testing.T) {
		s := testConfig(t, func(su *setup) {
			su.Text = withAssets(exe, "", "  - "+hevc("cam")+"\n")
			su.Opt.TranscoderEnv = encodersEnv("usage")
		})
		s.generation("cam")
		assert.Empty(t, s.status().LoadErrors)
		assert.Equal(t, 1, strings.Count(s.logs.String(), encodersLog))
		assert.Contains(t, s.logs.String(), transcode.BinaryKey)
		assert.NotContains(t, s.logs.String(), exe)
	})
	t.Run("no transcoder", func(t *testing.T) {
		s := testConfig(t, nil)
		assert.NotContains(t, s.logs.String(), encodersLog)
	})
}

// ladderText is a stream entry with a one-rung H.264 ladder.
func ladderText(name string) string {
	return "  - name: " + name + "\n    inputs:\n      - url: rtmp://src.example/live/" + name + "\n" +
		"    transcode:\n      renditions:\n        - {label: sd, height: 360, bitrate_kbps: 500}\n    outputs: {hls: true}\n"
}
