package testpeer

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/tlstest"
)

// recorder is a testing.TB whose Skipf and Fatalf record instead of ending
// the test.
type recorder struct {
	testing.TB
	skipped, failed  bool
	skipMsg, failMsg string
}

func (r *recorder) Skipf(format string, args ...any) {
	r.skipped = true
	r.skipMsg = fmt.Sprintf(format, args...)
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.failed = true
	r.failMsg = fmt.Sprintf(format, args...)
}
func (r *recorder) Helper() {}

// TestMessagesNameNoPath: what a peer check skips or fails with names the
// program or the environment variable, never a host path: not the binary's
// path as the caller gave it, not the one inside a start failure, and not
// the one a program that cannot load starts its line with.
func TestMessagesNameNoPath(t *testing.T) {
	dir := t.TempDir()
	// What ld.so prints for a binary whose library is missing: the path
	// it was run as, then the reason; the exit status is 127.
	loader := `echo "$0: error while loading shared libraries: libavcodec.so.62: cannot open shared object file" >&2; exit 127`
	noMuxer := script(t, dir, "ffmpeg", "#!/bin/sh\necho ' E  mpegts          MPEG-TS'\n")
	fails := script(t, t.TempDir(), "ffmpeg", "#!/bin/sh\nexit 1\n")
	unloadable := fakeTranscoder(t, loader)
	unsupported := fakeTranscoder(t, `echo "$0: x" >&2; echo 'nvenc av1: no'; exit 4`)
	absent := filepath.Join(dir, "absent", "ostranscoder")
	for _, tt := range []struct {
		name string
		env  map[string]string
		run  func(t testing.TB)
		want string // the message holds it
	}{
		{"Require, an absent path", nil, func(t testing.TB) { Require(t, filepath.Join(dir, "absent", "ffprobe")) }, "peer ffprobe not found"},
		{"Require, protocols of a failing binary", nil, func(t testing.TB) { Require(t, fails, "srt") }, "peer ffmpeg: listing protocols"},
		{"Require, a protocol", nil, func(t testing.TB) { Require(t, noMuxer, "srt") }, "peer ffmpeg lacks protocol srt"},
		{"RequireMuxer, an absent path", nil, func(t testing.TB) { RequireMuxer(t, filepath.Join(dir, "absent", "ffmpeg"), "rtsp") }, "peer ffmpeg not found"},
		{"RequireMuxer, a failing binary", nil, func(t testing.TB) { RequireMuxer(t, fails, "rtsp") }, "peer ffmpeg: listing muxers"},
		{"RequireMuxer, no such muxer", nil, func(t testing.TB) { RequireMuxer(t, noMuxer, "rtsp") }, "peer ffmpeg lacks muxer rtsp"},
		{"FFmpeg8, OS_FFMPEG8 absent", map[string]string{EnvFFmpeg8: filepath.Join(dir, "absent", "ffmpeg")}, func(t testing.TB) { FFmpeg8(t) }, EnvFFmpeg8},
		{"FFmpeg8, none on PATH", map[string]string{EnvFFmpeg8: "", "PATH": dir + "/absent"}, func(t testing.TB) { FFmpeg8(t) }, "no ffmpeg on PATH"},
		{"OSTranscoder, OS_TRANSCODER absent", map[string]string{EnvTranscoder: absent}, func(t testing.TB) { OSTranscoder(t) }, EnvTranscoder + ": -version"},
		{"OSTranscoder, OS_TRANSCODER cannot load", map[string]string{EnvTranscoder: unloadable}, func(t testing.TB) { OSTranscoder(t) }, "ostranscoder: error while loading shared libraries"},
		{"OSTranscoder, PATH's cannot load", map[string]string{EnvTranscoder: "", "PATH": filepath.Dir(unloadable) + ":/usr/bin:/bin"}, func(t testing.TB) { OSTranscoder(t) }, "ostranscoder: error while loading shared libraries"},
		{"OSTranscoder, none on PATH", map[string]string{EnvTranscoder: "", "PATH": dir + "/absent"}, func(t testing.TB) { OSTranscoder(t) }, "none on PATH"},
		{"NVENC, an absent path", map[string]string{EnvNVENC: "1"}, func(t testing.TB) { NVENC(t, absent) }, "no NVENC device: "},
		{"NVENC, cannot load", map[string]string{EnvNVENC: "1"}, func(t testing.TB) { NVENC(t, unloadable) }, "ostranscoder: error while loading shared libraries"},
		{"NVENCCodec, an absent path", map[string]string{EnvNVENC: "1"}, func(t testing.TB) { NVENCCodec(t, absent, "h265") }, "no NVENC device for h265: "},
		{"NVENCCodec, cannot load", map[string]string{EnvNVENC: "1"}, func(t testing.TB) { NVENCCodec(t, unloadable, "h265") }, "ostranscoder: error while loading shared libraries"},
		{"NVENCCodec, exit 4", map[string]string{EnvNVENC: "1"}, func(t testing.TB) { NVENCCodec(t, unsupported, "av1") }, "this GPU has no av1 NVENC: nvenc av1: no (ostranscoder: x)"},
	} {
		for _, must := range []string{"", "1"} {
			t.Run(tt.name+"/require="+must, func(t *testing.T) {
				t.Setenv(EnvRequire, must)
				t.Setenv(EnvRequireNVENC, must)
				t.Setenv(EnvFFmpeg8OnHost, "")
				for k, v := range tt.env {
					t.Setenv(k, v)
				}
				rec := &recorder{TB: t}
				tt.run(rec)
				msg := rec.skipMsg + rec.failMsg
				require.True(t, rec.skipped || rec.failed, "the check skips or fails")
				// No assertion here prints msg: a message that holds a
				// path must not reach the test's output either.
				assert.True(t, strings.Contains(msg, tt.want), "the message says %q", tt.want)
				for _, p := range []string{dir, filepath.Dir(fails), filepath.Dir(unloadable), filepath.Dir(unsupported), os.TempDir()} {
					assert.False(t, strings.Contains(msg, p), "the message holds a host path")
				}
				assert.False(t, strings.Contains(msg, "/absent"), "the message holds the path it was given")
			})
		}
	}
	assert.Equal(t, "exit status 3", pathless(errors.New("exit status 3")).Error())
	assert.NoError(t, pathless(nil))
	assert.Equal(t, "ffmpeg: no", named("/opt/x/ffmpeg: no", "/opt/x/ffmpeg"))
	assert.Equal(t, "ffmpeg: no <dir>/lib", named("/opt/x/ffmpeg: no /opt/x/lib", "/opt/x/ffmpeg"))
	assert.Equal(t, "/opt/x/ffmpeg: no", named("/opt/x/ffmpeg: no", "ffmpeg"), "a bare name hides nothing")
}

func TestRequire(t *testing.T) {
	for _, tt := range []struct {
		env                  string
		binary               string
		protocols            []string
		wantSkip, wantFail   bool
		wantPathNonEmptyOnOK bool
	}{
		{"", "no-such-binary-xyz", nil, true, false, false},
		{"1", "no-such-binary-xyz", nil, false, true, false},
		{"", "sh", nil, false, false, true},
		{"", "false", []string{"srt"}, true, false, false},
		{"1", "false", []string{"srt"}, false, true, false},
	} {
		t.Run(fmt.Sprintf("%s/%s/%q", tt.env, tt.binary, tt.protocols), func(t *testing.T) {
			t.Setenv(EnvRequire, tt.env)
			rec := &recorder{TB: t}
			path := Require(rec, tt.binary, tt.protocols...)
			assert.Equal(t, tt.wantSkip, rec.skipped)
			assert.Equal(t, tt.wantFail, rec.failed)
			assert.Equal(t, tt.wantPathNonEmptyOnOK, path != "")
		})
	}
}

func TestRequireProtocols(t *testing.T) {
	path := Require(t, "ffmpeg", "file")
	assert.NotEmpty(t, path)

	t.Setenv(EnvRequire, "")
	rec := &recorder{TB: t}
	Require(rec, "ffmpeg", "no-such-protocol")
	assert.True(t, rec.skipped)
}

func TestMediaMTX(t *testing.T) {
	for _, tt := range []struct {
		addr, require      string
		wantSkip, wantFail bool
	}{
		{"", "", true, false},
		{"", "1", false, true},
		{"127.0.0.1:1935", "", false, false},
		{"127.0.0.1:1935", "1", false, false},
	} {
		t.Run(fmt.Sprintf("%q/%q", tt.addr, tt.require), func(t *testing.T) {
			t.Setenv(EnvMediaMTX, tt.addr)
			t.Setenv(EnvRequireMediaMTX, tt.require)
			rec := &recorder{TB: t}
			got := MediaMTX(rec)
			assert.Equal(t, tt.wantSkip, rec.skipped)
			assert.Equal(t, tt.wantFail, rec.failed)
			assert.Equal(t, tt.addr, got)
		})
	}
}

func TestMediaMTXRTSP(t *testing.T) {
	for _, tt := range []struct {
		addr, require      string
		wantSkip, wantFail bool
	}{
		{"", "", true, false},
		{"", "1", false, true},
		{"127.0.0.1:18554", "", false, false},
		{"127.0.0.1:18554", "1", false, false},
	} {
		t.Run(fmt.Sprintf("%q/%q", tt.addr, tt.require), func(t *testing.T) {
			t.Setenv(EnvMediaMTXRTSP, tt.addr)
			t.Setenv(EnvRequireMediaMTX, tt.require)
			rec := &recorder{TB: t}
			got := MediaMTXRTSP(rec)
			assert.Equal(t, tt.wantSkip, rec.skipped)
			assert.Equal(t, tt.wantFail, rec.failed)
			assert.Equal(t, tt.addr, got)
		})
	}
}

func TestMediaMTXPull(t *testing.T) {
	for _, tt := range []struct {
		pull, addr, require string
		wantSkip, wantFail  bool
		want                string
	}{
		{"", "127.0.0.1:18554", "", true, false, ""},
		{"", "127.0.0.1:18554", "1", false, true, ""},
		{"1", "", "", true, false, ""},
		{"1", "", "1", false, true, ""},
		{"1", "127.0.0.1:18554", "", false, false, "127.0.0.1:18554"},
		{"1", "127.0.0.1:18554", "1", false, false, "127.0.0.1:18554"},
	} {
		t.Run(fmt.Sprintf("%q/%q/%q", tt.pull, tt.addr, tt.require), func(t *testing.T) {
			t.Setenv(EnvMediaMTXPull, tt.pull)
			t.Setenv(EnvMediaMTXRTSP, tt.addr)
			t.Setenv(EnvRequireMediaMTX, tt.require)
			rec := &recorder{TB: t}
			got := MediaMTXPull(rec)
			assert.Equal(t, tt.wantSkip, rec.skipped)
			assert.Equal(t, tt.wantFail, rec.failed)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRequireMuxer(t *testing.T) {
	RequireMuxer(t, "ffmpeg", "mpegts") // every build has it

	for _, tt := range []struct {
		env, binary, muxer string
		wantSkip, wantFail bool
	}{
		{"", "ffmpeg", "no-such-muxer", true, false},
		{"1", "ffmpeg", "no-such-muxer", false, true},
		{"", "no-such-binary-xyz", "rtsp", true, false},
		{"1", "no-such-binary-xyz", "rtsp", false, true},
		{"", "false", "rtsp", true, false}, // exits with an error
		{"1", "false", "rtsp", false, true},
	} {
		t.Run(fmt.Sprintf("%s/%s/%s", tt.env, tt.binary, tt.muxer), func(t *testing.T) {
			t.Setenv(EnvRequire, tt.env)
			rec := &recorder{TB: t}
			RequireMuxer(rec, tt.binary, tt.muxer)
			assert.Equal(t, tt.wantSkip, rec.skipped)
			assert.Equal(t, tt.wantFail, rec.failed)
		})
	}
}

func TestParseFFmpegMajor(t *testing.T) {
	for line, want := range map[string]int{
		"ffmpeg version 6.1.1-3ubuntu5 Copyright (c) 2000-2023 the FFmpeg developers": 6,
		"ffmpeg version 8.0.1-3ubuntu2 Copyright (c) 2000-2025 the FFmpeg developers": 8,
		"ffprobe version n7.1 Copyright (c) 2007-2024 the FFmpeg developers":          7,
		"ffmpeg version 7.0.2-static https://johnvansickle.com/ffmpeg/":               7,
		"ffmpeg version 10 Copyright":                                                 10,
		"ffmpeg version N-118000-g1234567 Copyright":                                  -1,
		"ffmpeg version 2024-01-01-git-abc":                                           -1,
		"ffmpeg version":                                                              -1,
		"version 6.1":                                                                 -1,
		"":                                                                            -1,
	} {
		got, ok := parseFFmpegMajor(line)
		if want < 0 {
			assert.False(t, ok, line)
			continue
		}
		assert.True(t, ok, line)
		assert.Equal(t, want, got, line)
	}
}

func TestFFmpegMajor(t *testing.T) {
	_, ok := FFmpegMajor(t, "false")
	assert.False(t, ok, "a binary that fails")
	dir := t.TempDir()
	bin := dir + "/fakeffmpeg"
	assert.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\necho 'ffmpeg version 6.1.1-3ubuntu5 Copyright'\necho second\n"), 0o755))
	got, ok := FFmpegMajor(t, bin)
	assert.True(t, ok)
	assert.Equal(t, 6, got)
}

// fakeFFmpeg writes an executable named ffmpeg in a new directory that
// prints version line, and returns its path.
func fakeFFmpeg(t *testing.T, version string) string {
	t.Helper()
	bin := t.TempDir() + "/ffmpeg"
	assert.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\necho 'ffmpeg version "+version+" Copyright'\n"), 0o755))
	return bin
}

func TestFFmpeg8(t *testing.T) {
	ff8 := fakeFFmpeg(t, "8.0.1-static")
	ff6 := fakeFFmpeg(t, "6.1.1-3ubuntu5")
	dir := func(p string) string { return p[:len(p)-len("/ffmpeg")] }
	for _, tt := range []struct {
		name               string
		env, path, onHost  string
		require            string
		want               string
		wantSkip, wantFail bool
	}{
		{name: "env 8", env: ff8, path: dir(ff6), want: ff8},
		{name: "env 6", env: ff6, path: dir(ff8), wantFail: true},
		{name: "env not runnable", env: "/no/such/ffmpeg", wantFail: true},
		{name: "env 8 wins over on-host", env: ff8, onHost: "1", want: ff8},
		{name: "on host", onHost: "1", path: dir(ff8), require: "1", wantSkip: true},
		{name: "PATH 8", path: dir(ff8), want: ff8},
		{name: "PATH 6", path: dir(ff6), wantSkip: true},
		{name: "PATH 6 required", path: dir(ff6), require: "1", wantFail: true},
		{name: "none", path: t.TempDir(), wantSkip: true},
		{name: "none required", path: t.TempDir(), require: "1", wantFail: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvFFmpeg8, tt.env)
			t.Setenv(EnvFFmpeg8OnHost, tt.onHost)
			t.Setenv(EnvRequire, tt.require)
			t.Setenv("PATH", tt.path)
			rec := &recorder{TB: t}
			got := FFmpeg8(rec)
			assert.Equal(t, tt.wantSkip, rec.skipped, "skipped")
			assert.Equal(t, tt.wantFail, rec.failed, "failed")
			if !tt.wantSkip && !tt.wantFail {
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

// fakeTranscoder writes an executable named ostranscoder in a new directory
// that runs script, and returns its path.
func fakeTranscoder(t *testing.T, script string) string {
	t.Helper()
	bin := t.TempDir() + "/ostranscoder"
	assert.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o755))
	return bin
}

func TestOSTranscoderPeer(t *testing.T) {
	good := fakeTranscoder(t, "echo 'ostranscoder wire 1 libavcodec 62.28.103'")
	stub := fakeTranscoder(t, "echo 'ostranscoder: built without -tags libav' >&2; exit 2")
	other := fakeTranscoder(t, "echo 'something else'")
	dir := func(p string) string { return p[:len(p)-len("/ostranscoder")] }
	for _, tt := range []struct {
		name               string
		env, path, require string
		want               string
		wantSkip, wantFail bool
	}{
		{name: "env", env: good, path: dir(stub), want: good},
		{name: "env nonexistent", env: "/nonexistent", path: dir(good), wantFail: true},
		{name: "env stub", env: stub, path: dir(good), wantFail: true},
		{name: "env not ostranscoder", env: other, wantFail: true},
		{name: "PATH", path: dir(good), want: good},
		{name: "PATH stub", path: dir(stub), wantSkip: true},
		{name: "PATH stub required", path: dir(stub), require: "1", wantFail: true},
		{name: "none", path: t.TempDir(), wantSkip: true},
		{name: "none required", path: t.TempDir(), require: "1", wantFail: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvTranscoder, tt.env)
			t.Setenv(EnvRequire, tt.require)
			t.Setenv("PATH", tt.path)
			rec := &recorder{TB: t}
			got := OSTranscoder(rec)
			assert.Equal(t, tt.wantSkip, rec.skipped, "skipped")
			assert.Equal(t, tt.wantFail, rec.failed, "failed")
			if !tt.wantSkip && !tt.wantFail {
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

// TestNVENCProbeSkipsOrFails: opted in (OS_NVENC=1 or OS_REQUIRE_NVENC=1),
// a transcoder whose -probe nvenc exits 3 skips the test, or fails it with
// OS_REQUIRE_NVENC=1; one that exits 0 does neither.
func TestNVENCProbeSkipsOrFails(t *testing.T) {
	ok := fakeTranscoder(t, `[ "$1 $2" = "-probe nvenc" ] || exit 2; echo 'nvenc: ok'`)
	none := fakeTranscoder(t, `[ "$1 $2" = "-probe nvenc" ] || exit 2; echo 'nvenc: no device'; exit 3`)
	for _, tt := range []struct {
		name, bin, require string
		wantSkip, wantFail bool
	}{
		{"absent", none, "", true, false},
		{"absent required", none, "1", false, true},
		{"present", ok, "", false, false},
		{"present required", ok, "1", false, false},
		{"not runnable", "/nonexistent/ostranscoder", "", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvNVENC, "1")
			t.Setenv(EnvRequireNVENC, tt.require)
			t.Setenv(EnvRequire, "1") // OS_REQUIRE_PEERS has no say
			rec := &recorder{TB: t}
			NVENC(rec, tt.bin)
			assert.Equal(t, tt.wantSkip, rec.skipped, "skipped")
			assert.Equal(t, tt.wantFail, rec.failed, "failed")
			if tt.wantSkip {
				assert.True(t, strings.HasPrefix(rec.skipMsg, "no NVENC device: "), "skip %q", rec.skipMsg)
			}
		})
	}
}

// TestNVENCOptIn: without OS_NVENC=1 or OS_REQUIRE_NVENC=1 the test skips
// naming the opt-in, and the probe, which would open an NVENC session, is
// never run; OS_REQUIRE_NVENC=1 alone opts in.
func TestNVENCOptIn(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "probed")
	bin := fakeTranscoder(t, `touch '`+marker+`'; echo 'nvenc: ok'`)
	for _, nvenc := range []string{"", "0", "true"} {
		t.Run("OS_NVENC="+nvenc, func(t *testing.T) {
			t.Setenv(EnvNVENC, nvenc)
			t.Setenv(EnvRequireNVENC, "")
			assert.False(t, NVENCOptedIn())
			rec := &recorder{TB: t}
			NVENC(rec, bin)
			assert.True(t, rec.skipped, "skipped")
			assert.False(t, rec.failed, "failed")
			assert.Equal(t, "NVENC tests are opt-in: set OS_NVENC=1 (make test-nvenc does)", rec.skipMsg)
			assert.NoFileExists(t, marker, "the probe ran")
		})
	}
	for _, env := range []string{EnvNVENC, EnvRequireNVENC} {
		t.Run(env+"=1", func(t *testing.T) {
			t.Setenv(EnvNVENC, "")
			t.Setenv(EnvRequireNVENC, "")
			t.Setenv(env, "1")
			assert.True(t, NVENCOptedIn())
			rec := &recorder{TB: t}
			NVENC(rec, bin)
			assert.False(t, rec.skipped, "skipped: %s", rec.skipMsg)
			assert.False(t, rec.failed, "failed")
			assert.FileExists(t, marker, "the probe did not run")
			require.NoError(t, os.Remove(marker))
		})
	}
}

// TestNVENCCodecExit4Skips: opted in, a transcoder whose -probe nvenc CODEC
// exits 4 (the GPU has no encoder of the codec) skips the test, also with
// OS_REQUIRE_NVENC=1; any other failure skips it, or fails it with
// OS_REQUIRE_NVENC=1; exit 0 returns the B-frames printed.
func TestNVENCCodecExit4Skips(t *testing.T) {
	fake := func(codec, body string) string {
		return fakeTranscoder(t, `[ "$*" = "-probe nvenc `+codec+`" ] || exit 2; `+body)
	}
	h265 := fake("h265", `echo '[hevc_nvenc @ 0x1] Max B-frames 3 exceed 0' >&2; echo 'nvenc h265: ok, max b-frames 0'`)
	for _, tt := range []struct {
		name, codec, bin, require string
		skip, fail                string // what the message starts with
		maxB                      int
	}{
		{"exit 4", "av1", fake("av1", `echo 'nvenc av1: Codec not supported'; exit 4`), "", "this GPU has no av1 NVENC: nvenc av1: Codec not supported", "", 0},
		{"exit 4 required", "av1", fake("av1", `echo 'nvenc av1: Codec not supported'; exit 4`), "1", "this GPU has no av1 NVENC: nvenc av1: Codec not supported", "", 0},
		{"exit 3", "h265", fake("h265", `echo 'nvenc h265: no device'; exit 3`), "", "no NVENC device for h265: nvenc h265: no device", "", 0},
		{"exit 3 required", "h265", fake("h265", `echo 'nvenc h265: no device'; exit 3`), "1", "", "no NVENC device for h265: nvenc h265: no device (OS_REQUIRE_NVENC=1)", 0},
		{"not runnable required", "h265", "/nonexistent/ostranscoder", "1", "", "no NVENC device for h265: ", 0},
		{"no B-frames", "h265", h265, "1", "", "", 0},
		{"3 B-frames", "h264", fake("h264", `echo 'nvenc h264: ok, max b-frames 3'`), "", "", "", 3},
		{"no verdict", "h264", fake("h264", `echo 'nvenc: ok'`), "", "", "ostranscoder -probe nvenc h264 printed no max b-frames", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvNVENC, "1")
			t.Setenv(EnvRequireNVENC, tt.require)
			t.Setenv(EnvRequire, "1") // OS_REQUIRE_PEERS has no say
			rec := &recorder{TB: t}
			assert.Equal(t, tt.maxB, NVENCCodec(rec, tt.bin, tt.codec))
			assert.Equal(t, tt.skip != "", rec.skipped, "skipped: %s", rec.skipMsg)
			assert.Equal(t, tt.fail != "", rec.failed, "failed: %s", rec.failMsg)
			assert.True(t, strings.HasPrefix(rec.skipMsg, tt.skip), "skip %q", rec.skipMsg)
			assert.True(t, strings.HasPrefix(rec.failMsg, tt.fail), "fail %q", rec.failMsg)
		})
	}

	// Without the opt-in the probe never runs.
	marker := filepath.Join(t.TempDir(), "probed")
	t.Setenv(EnvNVENC, "")
	t.Setenv(EnvRequireNVENC, "")
	rec := &recorder{TB: t}
	NVENCCodec(rec, fakeTranscoder(t, `touch '`+marker+`'; echo 'nvenc h264: ok, max b-frames 3'`), "h264")
	assert.Equal(t, NVENCOptIn, rec.skipMsg)
	assert.NoFileExists(t, marker, "the probe ran")
}

// TestNVENCWithout: opted in, NVENCWithout returns when -probe nvenc CODEC
// exits 4, also with OS_REQUIRE_NVENC=1, and skips with SkipGPUEncodes's
// reason when it exits 0; any other failure skips or fails as for
// NVENCCodec, and without the opt-in the probe never runs.
func TestNVENCWithout(t *testing.T) {
	fake := func(body string) string {
		return fakeTranscoder(t, `[ "$*" = "-probe nvenc av1" ] || exit 2; `+body)
	}
	for _, tt := range []struct {
		name, bin, require string
		skip, fail         string // what the message starts with; both "" to go on
	}{
		{"exit 4", fake(`echo 'nvenc av1: Codec not supported'; exit 4`), "", "", ""},
		{"exit 4 required", fake(`echo 'nvenc av1: Codec not supported'; exit 4`), "1", "", ""},
		{"exit 4 without a word", fake(`exit 4`), "1", "", ""},
		{"the GPU has it", fake(`echo 'nvenc av1: ok, max b-frames 0'`), "1", "this GPU encodes av1 on NVENC: the test is of a GPU that does not", ""},
		{"exit 3", fake(`echo 'nvenc av1: no device'; exit 3`), "", "no NVENC device for av1: nvenc av1: no device", ""},
		{"exit 3 required", fake(`echo 'nvenc av1: no device'; exit 3`), "1", "", "no NVENC device for av1: nvenc av1: no device (OS_REQUIRE_NVENC=1)"},
		{"no verdict", fake(`echo 'nvenc: ok'`), "", "", "ostranscoder -probe nvenc av1 printed no max b-frames"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvNVENC, "1")
			t.Setenv(EnvRequireNVENC, tt.require)
			t.Setenv(EnvRequire, "1") // OS_REQUIRE_PEERS has no say
			rec := &recorder{TB: t}
			NVENCWithout(rec, tt.bin, "av1")
			assert.Equal(t, tt.skip != "", rec.skipped, "skipped: %s", rec.skipMsg)
			assert.Equal(t, tt.fail != "", rec.failed, "failed: %s", rec.failMsg)
			assert.True(t, strings.HasPrefix(rec.skipMsg, tt.skip), "skip %q", rec.skipMsg)
			assert.True(t, strings.HasPrefix(rec.failMsg, tt.fail), "fail %q", rec.failMsg)
		})
	}

	marker := filepath.Join(t.TempDir(), "probed")
	t.Setenv(EnvNVENC, "")
	t.Setenv(EnvRequireNVENC, "")
	rec := &recorder{TB: t}
	NVENCWithout(rec, fakeTranscoder(t, `touch '`+marker+`'; exit 4`), "av1")
	assert.Equal(t, NVENCOptIn, rec.skipMsg)
	assert.NoFileExists(t, marker, "the probe ran")

	rec = &recorder{TB: t}
	SkipGPUEncodes(rec, "h265", "B-frames")
	assert.Equal(t, "this GPU encodes h265 B-frames on NVENC: the test is of a GPU that does not", rec.skipMsg)
}

func TestProbeReason(t *testing.T) {
	err := errors.New("exit status 3")
	for _, tt := range []struct{ out, want string }{
		{
			"[h264_nvenc @ 0x1] Cannot load libcuda.so.1\nnvenc: open: Operation not permitted\n",
			"nvenc: open: Operation not permitted ([h264_nvenc @ 0x1] Cannot load libcuda.so.1)",
		},
		{"nvenc: no device\n", "nvenc: no device"},
		{"something\nelse\n", "something; else"},
		{
			"[av1_nvenc @ 0x1] Codec not supported\nnvenc av1: open: Function not implemented\n",
			"nvenc av1: open: Function not implemented ([av1_nvenc @ 0x1] Codec not supported)",
		},
		{"nvenc h265: no device\n", "nvenc h265: no device"},
		{"nvenc is busy: x\nnvenc: no\n", "nvenc: no (nvenc is busy: x)"},
		{"", "exit status 3"},
	} {
		assert.Equal(t, tt.want, probeReason(tt.out, err), "%q", tt.out)
	}
}

// echoConn is one connection an echoServer accepted; ended is closed when
// its client's side has ended.
type echoConn struct {
	net.Conn
	ended chan struct{}
}

// echoServer is a plain TCP server on 127.0.0.1:0 that echoes every
// connection; conns receives each accepted connection.
func echoServer(t *testing.T) (addr string, conns <-chan echoConn) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // a test listener
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	ch := make(chan echoConn, 8)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			ec := echoConn{c, make(chan struct{})}
			ch <- ec
			go func() {
				_, _ = io.Copy(c, c)
				_ = c.Close()
				close(ec.ended)
			}()
		}
	}()
	return l.Addr().String(), ch
}

// closed reports whether a read of c ends, without data, within 5 s.
func closed(c net.Conn) bool {
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := c.Read(make([]byte, 1))
	var ne net.Error
	return n == 0 && err != nil && (!errors.As(err, &ne) || !ne.Timeout())
}

func TestTLSFront(t *testing.T) {
	ca := tlstest.NewCA(t)
	backend, conns := echoServer(t)
	accepted := func() echoConn {
		select {
		case c := <-conns:
			return c
		case <-time.After(5 * time.Second):
			require.Fail(t, "the backend got no connection")
			return echoConn{}
		}
	}
	dial := func(addr string, cfg *tls.Config) (*tls.Conn, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		conn, err := (&tls.Dialer{Config: cfg}).DialContext(ctx, "tcp", addr)
		if err != nil {
			return nil, err
		}
		return conn.(*tls.Conn), nil
	}
	var (
		addr string
		left *tls.Conn // the connection the subtest leaves open
	)
	t.Run("serves", func(t *testing.T) {
		addr = TLSFront(t, backend, ca.Server(t))
		host, _, err := net.SplitHostPort(addr)
		require.NoError(t, err)
		assert.Equal(t, "127.0.0.1", host)

		// Bytes go both ways: what the client writes comes back from the
		// echo, more than one TLS record of it.
		c, err := dial(addr, ca.Client())
		require.NoError(t, err)
		b := accepted()
		sent := make([]byte, 100<<10)
		for i := range sent {
			sent[i] = byte(i)
		}
		go func() { _, _ = c.Write(sent) }()
		got := make([]byte, len(sent))
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err = io.ReadFull(c, got)
		require.NoError(t, err)
		assert.Equal(t, sent, got)

		// The client closes: the backend's connection ends.
		require.NoError(t, c.Close())
		select {
		case <-b.ended:
		case <-time.After(5 * time.Second):
			assert.Fail(t, "the backend's connection did not end with the client's")
		}

		// The backend closes: the client's connection ends.
		c2, err := dial(addr, ca.Client())
		require.NoError(t, err)
		require.NoError(t, accepted().Close())
		assert.True(t, closed(c2), "the client's connection ends with the backend's")
		_ = c2.Close()

		// A client that does not trust the certificate never reaches the
		// backend.
		_, err = dial(addr, tlstest.NewCA(t).Client())
		require.Error(t, err)
		select {
		case <-conns:
			assert.Fail(t, "an unverified client reached the backend")
		case <-time.After(200 * time.Millisecond):
		}

		// A backend that is not there: the connection is closed.
		gone, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // a test listener
		require.NoError(t, err)
		goneAddr := gone.Addr().String()
		require.NoError(t, gone.Close())
		c3, err := dial(TLSFront(t, goneAddr, ca.Server(t)), ca.Client())
		require.NoError(t, err)
		assert.True(t, closed(c3), "no backend: the connection is closed")
		_ = c3.Close()

		// One connection stays open to the subtest's end.
		left, err = dial(addr, ca.Client())
		require.NoError(t, err)
		_ = accepted()
	})
	// The subtest has ended: the connection it left open is closed, and so
	// is its listener.
	require.NotNil(t, left)
	assert.True(t, closed(left), "the test's end closes an open connection")
	_ = left.Close()
	_, err := net.DialTimeout("tcp", addr, time.Second) //nolint:noctx // a test dial
	require.Error(t, err, "the listener closes at the test's end")

	// A listener that cannot be made fails the test.
	rec := &recorder{TB: t}
	assert.Empty(t, TLSFront(rec, backend, &tls.Config{MinVersion: tls.VersionTLS12}))
	assert.True(t, rec.failed)
}
