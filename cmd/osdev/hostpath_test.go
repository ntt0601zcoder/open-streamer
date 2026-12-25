package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
)

// copyFixture copies the fixture into dir and returns its path there.
func copyFixture(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(fixture)
	require.NoError(t, err)
	path := filepath.Join(dir, "in.ts")
	require.NoError(t, os.WriteFile(path, b, 0o600))
	return path
}

// hostDir returns a temp directory whose name a URL escapes ("a b%20c"),
// and mark, the unique part of its path: every form of the path, escaped
// or not, holds mark.
func hostDir(t *testing.T) (dir, mark string) {
	t.Helper()
	root := t.TempDir()
	dir = filepath.Join(root, "a b%20c")
	require.NoError(t, os.Mkdir(dir, 0o700))
	return dir, filepath.Base(filepath.Dir(root))
}

// assertNoHostPath asserts that out holds no form of dir, whose mark is
// mark (hostDir).
func assertNoHostPath(t *testing.T, out, dir, mark string) {
	t.Helper()
	assert.NotContains(t, out, dir)
	assert.NotContains(t, out, mark)
}

// No refusal of the command line quotes a path the operator typed: each
// case puts a temp directory's path where a flag, a value or an argument
// goes, and the directory appears nowhere in the output.
func TestOsdevArgsHoldNoHostPath(t *testing.T) {
	dir, mark := hostDir(t)
	path := copyFixture(t, dir)
	good := "a=" + fixture
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"unknown flag":     {[]string{"-" + path, "-stream", good}, "osdev: flag provided but not defined\n"},
		"flag value":       {[]string{"-loop=" + path, "-stream", good}, "osdev: -loop: invalid value\n"},
		"duration":         {[]string{"-srt-latency", path, "-stream", good}, "osdev: -srt-latency: invalid value\n"},
		"no value":         {[]string{"-stream", good, "-stream"}, "osdev: -stream: needs a value\n"},
		"argument":         {[]string{"-stream", good, path}, "osdev: unexpected argument\n"},
		"stream no name":   {[]string{"-stream", path}, "osdev: malformed -stream (number 1), want name=URL\n"},
		"stream path name": {[]string{"-stream", good, "-stream", path + "=x.ts"}, "osdev: malformed -stream (number 2), want name=URL\n"},
		"file url query":   {[]string{"-stream", "a=file://" + path + "?pace=" + path}, "osdev: stream a: ingest: parse a file input: invalid pace=\"…\"\n"},
		"file url loop":    {[]string{"-loop", "-stream", "a=file://" + path + "?loop=" + path}, "osdev: stream a: ingest: parse a file input: invalid loop=\"…\"\n"},
		"file url host":    {[]string{"-stream", "a=file://h" + path}, ""},
		"layout":           {[]string{"-layout", path, "-stream", good}, "osdev: -layout: want video and audio, comma-separated\n"},
		"rtmp play":        {[]string{"-rtmp-play", path, "-stream", good}, "osdev: -rtmp-play: want host:port with a port from 1 to 65535\n"},
		"rtsp play":        {[]string{"-rtsp-play", path, "-stream", good}, "osdev: -rtsp-play: want host:port with a port from 1 to 65535\n"},
		"srt play":         {[]string{"-srt-play", path, "-stream", good}, "osdev: -srt-play: want host:port with a port from 1 to 65535\n"},
		"srt play host":    {[]string{"-srt-play", path + ":9000", "-stream", good, "-stream", "a=srt://:9000?mode=listener"}, ""},
		"rung":             {[]string{"-stream", good, "-rung", "a=" + path}, "osdev: -rung for stream a: invalid label\n"},
		"rung name":        {[]string{"-stream", good, "-rung", path + "=x:copy"}, ""},
		"rung fields":      {[]string{"-stream", good, "-rung", "a=x:" + path}, ""},
		"rung encoder":     {[]string{"-stream", good, "-rung", "a=x:360:800:" + path}, "osdev: -rung a_x: the encoder is not nvenc or x264\n"},
		"audio":            {[]string{"-stream", good, "-rung", "a=x:copy", "-audio", "a=aac:" + path}, ""},
		"audio codec":      {[]string{"-stream", good, "-rung", "a=x:copy", "-audio", "a=" + path}, ""},
		"watermark":        {[]string{"-stream", good, "-watermark", path}, ""},
		"watermark key":    {[]string{"-stream", good, "-watermark", "a=" + path + "=1"}, ""},
		"watermark kv":     {[]string{"-stream", good, "-watermark", "a=" + path + ",text=x"}, ""},
		"watermark pos":    {[]string{"-stream", good, "-watermark", "a=pos=" + path + ",text=x"}, ""},
		"watermark tz":     {[]string{"-stream", good, "-watermark", "a=tz=" + path + ",text=x"}, ""},
		"watermark image":  {[]string{"-stream", good, "-assets", dir, "-watermark", "a=image=" + path}, ""},
		"watermark asset":  {[]string{"-stream", good, "-assets", dir, "-watermark", "a=image=nope.png"}, ""},
		"watermark size":   {[]string{"-stream", good, "-watermark", "a=size=" + path + ",text=x"}, ""},
		"thumbnail":        {[]string{"-stream", good, "-thumbnail", "a=" + path}, ""},
		"thumbnail many":   {[]string{"-stream", good, "-thumbnail", "a=1:2:3:" + path}, ""},
		"thumbnail name":   {[]string{"-stream", good, "-thumbnail", path + "=1"}, ""},
		"push":             {[]string{"-stream", good, "-rtmp-push", "a=" + path}, ""},
		"listen":           {[]string{"-listen", path + ":0", "-stream", good}, ""},
		// An input ParseDev refuses is named by its scheme, never shown:
		// what follows the scheme may be a path.
		"vod typo":       {[]string{"-stream", "a=fiel://" + path}, "osdev: stream a: ingest: parse the fiel:// input: the path starts with /: write it from the mount's root\n"},
		"udp no host":    {[]string{"-stream", "a=udp://" + path}, ""},
		"udp loop":       {[]string{"-loop", "-stream", "a=udp://" + path}, ""},
		"srt no host":    {[]string{"-stream", "a=srt://" + path}, "osdev: stream a: ingest: parse the srt:// input: invalid port \"\"\n"},
		"srt mode":       {[]string{"-stream", "a=srt://h:9000?mode=" + path}, "osdev: stream a: ingest: parse the srt:// input: unsupported mode \"…\"\n"},
		"rtmp no host":   {[]string{"-stream", "a=rtmp://" + path}, ""},
		"rtsp no host":   {[]string{"-stream", "a=RTSP://" + path}, ""},
		"http no host":   {[]string{"-stream", "a=http://" + path}, ""},
		"copy no host":   {[]string{"-stream", "a=copy://" + path}, "osdev: stream a: ingest: parse the copy:// input: no stream name\n"},
		"file host path": {[]string{"-stream", "a=file:/" + path}, "osdev: stream a: ingest: parse a file input: file url has host \"…\"\n"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var out, errw strings.Builder
			assert.Equal(t, 2, run(ctx, tc.args, &out, &errw))
			assert.NotContains(t, out.String(), "listening")
			assert.NotEmpty(t, errw.String())
			if tc.want != "" {
				assert.Equal(t, tc.want, errw.String())
			}
			assertNoHostPath(t, errw.String(), dir, mark)
			assertNoHostPath(t, out.String(), dir, mark)
		})
	}
}

// A VOD input, which ParseDev accepts, is refused: osdev has no VOD mount,
// so the input could never open, and what follows its scheme is most often
// a host path written without its leading slash (fiel://tmp/x.ts). The
// directory holds no '%', which vod.CheckPath would refuse first.
func TestOsdevVODInputHoldsNoHostPath(t *testing.T) {
	root := t.TempDir()
	mark := filepath.Base(filepath.Dir(root))
	path := copyFixture(t, root)
	rel := strings.TrimPrefix(path, "/")
	for name, args := range map[string][]string{
		"vod":      {"-stream", "a=fiel://" + rel},
		"vod loop": {"-loop", "-stream", "a=fiel://" + rel},
		"fallback": {"-stream", "a=" + fixture, "-stream", "a=movies://" + rel},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var out, errw strings.Builder
			assert.Equal(t, 2, run(ctx, args, &out, &errw))
			assert.Empty(t, out.String())
			scheme, _, _ := strings.Cut(args[len(args)-1][len("a="):], ":")
			assert.Equal(t, "osdev: stream a: the "+scheme+":// input is a VOD input: osdev has no VOD mount\n", errw.String())
			assertNoHostPath(t, errw.String(), root, mark)
			assertNoHostPath(t, errw.String(), rel, mark)
		})
	}
}

// -h prints the usage and exits 0.
func TestOsdevHelp(t *testing.T) {
	var out, errw strings.Builder
	assert.Equal(t, 0, run(context.Background(), []string{"-h"}, &out, &errw))
	assert.Contains(t, errw.String(), "usage: osdev")
	assert.Empty(t, out.String())
}

// A stream of one missing file stops, and its message names a file input,
// not its path.
func TestOsdevMissingFileHoldsNoHostPath(t *testing.T) {
	dir := t.TempDir()
	for _, in := range []string{filepath.Join(dir, "nope.ts"), "file://" + filepath.Join(dir, "nope.ts")} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var out, errw strings.Builder
		assert.Equal(t, 1, run(ctx, []string{"-listen", "127.0.0.1:0", "-stream", "a=" + in}, &out, &errw))
		cancel()
		assert.Contains(t, errw.String(), "osdev: stream a stopped: pipeline: open: ingest: file: open: open the file: no such file or directory\n")
		assert.NotContains(t, errw.String(), dir)
		assert.NotContains(t, out.String(), dir)
	}
}

// The report (every 30 s, and at shutdown) and a failed input of a
// failover stream name a file input, not its path.
func TestOsdevReportHoldsNoHostPath(t *testing.T) {
	dir := t.TempDir()
	path := copyFixture(t, dir)
	var errw syncBuilder
	addr, stop := startOsdev(t, []string{"-loop", "-stream", "a=" + filepath.Join(dir, "nope.ts"), "-stream", "a=" + path}, &errw)
	require.Eventually(t, func() bool {
		resp, err := httpGet("http://" + addr + "/live/a/hls/index.m3u8")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode == 200 && strings.Contains(string(b), ".ts")
	}, 15*time.Second, 50*time.Millisecond)
	assert.Equal(t, 0, stop())
	out := errw.String()
	assert.Contains(t, out, "osdev: stream a: input 0 a file input failed: pipeline: open: ingest: file: open: open the file: no such file or directory\n")
	assert.Contains(t, out, "osdev: stream a: input 1 a file input, switches ")
	assert.NotContains(t, out, dir)
}

// errText hides every form of a file input, and the paths an os error
// carries; a network input is left to its own redaction.
func TestOsdevErrText(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "in.ts")
	_, openErr := os.Open(filepath.Join(dir, "other.ts"))
	require.Error(t, openErr)
	for _, in := range []string{path, "file://" + path + "?loop=1", "file://localhost" + path} {
		err := fmt.Errorf("x %s y %s: %w", in, path, openErr)
		text := errText(err, []string{in, "srt://h:1"})
		assert.NotContains(t, text, dir, in)
		assert.Contains(t, text, "x a file input y a file input: open a file: no such file or directory", in)
	}
	assert.Equal(t, "srt://h:1 failed", errText(errors.New("srt://h:1 failed"), []string{"srt://h:1"}))
	assert.Equal(t, fileInputText, inputText(path))
	assert.Equal(t, fileInputText, inputText("file:"+path))
	assert.Equal(t, fileInputText, inputText("in.ts"))
	assert.Equal(t, "copy://b", inputText("copy://b"))
	assert.Equal(t, fileInputText, inputText(dir+"/a://b"), "no scheme before ://")
	assert.Equal(t, fileInputText, inputText(dir+"%zz://b"), "refused, no scheme before ://")
	assert.Equal(t, "<invalid url>", inputText("srt://h:1%zz"), "refused, a scheme: redacted as a network input")
}

// The report line of a stream whose active input is a file.
func TestOsdevPipelineReportFile(t *testing.T) {
	dir := t.TempDir()
	src := &source{name: "a", inputs: []string{"file://" + filepath.Join(dir, "in.ts") + "?loop=1"}}
	var sb strings.Builder
	src.reportPipeline(&sb, pipeline.Stats{Active: 0})
	assert.Equal(t, "osdev: stream a: input 0 a file input, switches 0, unmapped 0, drift breaks 0\n", sb.String())
}

// A transcoder or thumbnailer child that cannot spawn is logged by the flag
// that names its binary, -ostranscoder, never by the binary's path.
func TestOsdevSpawnFailureHoldsNoHostPath(t *testing.T) {
	dir, mark := hostDir(t)
	bin := filepath.Join(dir, "ostranscoder")
	for name, args := range map[string][]string{
		"transcoder":  {"-rung", "a=x:copy"},
		"thumbnailer": {"-thumbnail", "a=1"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			var out, errw strings.Builder
			args := append([]string{"-listen", "127.0.0.1:0", "-loop", "-stream", "a=" + fixture, "-ostranscoder", bin}, args...)
			run(ctx, args, &out, &errw)
			assert.Contains(t, errw.String(), `err="transcode: spawn: fork/exec -ostranscoder: no such file or directory"`)
			assertNoHostPath(t, errw.String(), dir, mark)
			assertNoHostPath(t, out.String(), dir, mark)
		})
	}
}

// The line of a stream that stops, and of a transcoder or thumbnailer that
// stops, shows no file input and no path an os or exec error carries.
func TestOsdevStoppedLinesHoldNoHostPath(t *testing.T) {
	dir, mark := hostDir(t)
	path := filepath.Join(dir, "in.ts")
	_, openErr := os.Open(filepath.Join(dir, "other.ts"))
	require.Error(t, openErr)
	src := &source{name: "a", inputs: []string{"file://" + path + "?loop=1", path}}
	line := stoppedLine(src, fmt.Errorf("x %s: %w", path, openErr))
	assert.Equal(t, "osdev: stream a stopped: x a file input: open a file: no such file or directory\n", line)
	assertNoHostPath(t, line, dir, mark)

	bin := filepath.Join(dir, "ostranscoder")
	_, execErr := exec.LookPath(bin)
	require.Error(t, execErr)
	for _, what := range []string{"transcoder", "thumbnailer"} {
		line := childStoppedLine("a", what, fmt.Errorf("transcode: run: %w", execErr))
		assert.Equal(t, "osdev: stream a: "+what+" stopped: transcode: run: exec: \"-ostranscoder\": stat -ostranscoder: no such file or directory\n", line)
		assertNoHostPath(t, line, dir, mark)
	}
}
