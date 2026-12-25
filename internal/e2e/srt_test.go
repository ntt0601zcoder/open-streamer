package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/srtout"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
)

// The SRT output: read by ffmpeg with libsrt and, with a passphrase, played
// by ffmpeg and the VLC-class clients.
//
// TestSRTOutputFFmpeg has libsrt's ffmpeg decode our SRT output, with the
// plain stream ID, for 10 s with -xerror and to the end of the stream.
//
// The passphrase scenarios prove the SRT half of M5c2a's exit criterion over
// the whole server (the server harness): ffmpeg 6.1 and 8 and our own client
// play an SRT output that requires a passphrase, and a caller without it or
// with a wrong one is refused; a new passphrase ends the player admitted under
// the old one; no passphrase reaches the log; GStreamer and VLC play it with
// the passphrase. The scenarios are passthrough.

// srtEOFLine is the line ffmpeg with libsrt writes, with -v error, when the
// SRT sender ends the stream: libsrt reports the sender's shutdown as an I/O
// error, for any sender (ffmpeg's own libsrt listener included). ffmpeg 6.1
// follows it with srtEOFLine61, again for any sender; ffmpeg 8 writes
// srtEOFLine alone.
const (
	srtEOFLine   = "Error during demuxing: Input/output error"
	srtEOFLine61 = "Error retrieving a packet from demuxer: Input/output error"
)

// TestSRTOutputFFmpeg has ffmpeg with libsrt, an SRT receiver independent of
// gosrt, read our SRT output of h264_aac.ts looped twice (12 s) with the
// plain stream ID, twice at once: with -xerror -v error for 10 s of stream,
// it exits 0 and writes nothing to stderr; with -v error until the stream
// ends, it exits 0 and its stderr is the end-of-stream line alone
// (srtEOFLine, followed by srtEOFLine61 on ffmpeg 6.1), which -xerror would
// make fatal.
func TestSRTOutputFFmpeg(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.FFmpegSRT(t)
	clip := loopClip(t, ffmpeg, "h264_aac.ts", 2, 0)
	r := startRun(t, runOptions{inputs: []string{fileURL(clip, "")}})
	o := serveSRT(t, "", srtout.Options{}, map[string]*hub.Hub{"s": r.h})
	waitAV(t, r.h)
	strict := startFFmpeg(t, ffmpeg, "-xerror", "-t", "10", "-i", o.url(), "-f", "null", "-")
	toEnd := startFFmpeg(t, ffmpeg, "-i", o.url(), "-f", "null", "-")
	r.check(t, []uint32{1})
	strict.requireExited(t)
	toEnd.requireExited(t)
	assert.Empty(t, strict.stderr.String(), "ffmpeg -xerror stderr")
	var lines []string
	for l := range strings.SplitSeq(strings.TrimSpace(toEnd.stderr.String()), "\n") {
		lines = append(lines, l)
	}
	require.True(t, len(lines) == 1 || len(lines) == 2, "ffmpeg stderr %q", e2eShow(toEnd.stderr.String()))
	assert.Contains(t, lines[0], srtEOFLine)
	if len(lines) == 2 {
		assert.Contains(t, lines[1], srtEOFLine61)
	}
	require.Eventually(t, func() bool { return o.srv.Stats().Conns == 0 }, tsOutRead, 10*time.Millisecond)
	st := o.srv.Stats()
	assert.Equal(t, uint64(1), st.EndedHubClosed, "the second receiver read to the end")
	assert.Zero(t, st.Resyncs)
	t.Logf("hub %s; srt %+v; stderr to the end %q", kindCounts(r.col.frames), st, e2eShow(toEnd.stderr.String()))
}

const (
	// newPass is the passphrase TestSRTOutputPassphraseFFmpeg changes
	// srtPassphrase to.
	newPass = "outpass-9876543210"
	// srtSpan is the media an ffmpeg player of TestSRTOutputPassphraseFFmpeg
	// decodes.
	srtSpan = 5 * time.Second
)

// srtRun is one ffmpeg or ffprobe run that has ended.
type srtRun struct {
	stdout, stderr string
	err            error
	took           time.Duration
}

// srtExec runs bin with args in the background until it exits or ctx
// ends.
func srtExec(ctx context.Context, bin string, args ...string) <-chan srtRun {
	ch := make(chan srtRun, 1)
	go func() {
		start := time.Now()
		cmd := exec.CommandContext(ctx, bin, args...)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		ch <- srtRun{out.String(), errb.String(), err, time.Since(start)}
	}()
	return ch
}

// srtWait waits for a run, for at most d.
func srtWait(t *testing.T, what string, ch <-chan srtRun, d time.Duration) srtRun {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(d):
		require.Failf(t, "a peer did not exit", "%s within %v", what, d)
		return srtRun{}
	}
}

// srtFFmpeg is ffmpeg's argument list that reads in, with the input
// options before it, writes -progress to stdout and logs at info, so that
// its closing line counts what each kind of output received.
func srtFFmpeg(in string, inOpts []string, out ...string) []string {
	args := []string{"-hide_banner", "-nostdin", "-v", "info", "-progress", "pipe:1"}
	args = append(args, inOpts...)
	return append(append(args, "-i", in), out...)
}

// srtSizes matches ffmpeg's closing line of an output, which says how
// much video and audio it received ("video:123KiB audio:45KiB", or kB in
// ffmpeg 6.1).
var srtSizes = regexp.MustCompile(`video:\s*(\d+)\S*\s+audio:\s*(\d+)`)

// srtDecoded requires a run of ffmpeg ... -t <srtSpan> -f null - that
// decoded srtSpan of video and audio: it exited cleanly, its progress
// reports that much output and at least 80 % of its video frames (the
// fixture is 25 fps), its closing line counts video and audio, and its log
// has no "corrupt".
func srtDecoded(t *testing.T, what string, r srtRun) {
	t.Helper()
	const span = srtSpan
	require.NoError(t, r.err, "%s: stderr %s", what, e2eShow(r.stderr))
	frames, ok := srvProgress(r.stdout, "frame")
	require.True(t, ok, "%s: progress %q", what, e2eShow(r.stdout))
	assert.GreaterOrEqual(t, float64(frames), 0.8*25*span.Seconds(), "%s: video frames decoded", what)
	us, _ := srvProgress(r.stdout, "out_time_us")
	assert.GreaterOrEqual(t, time.Duration(us)*time.Microsecond, span-500*time.Millisecond, "%s: output time", what)
	m := srtSizes.FindStringSubmatch(r.stderr)
	if assert.NotNil(t, m, "%s: the closing line; stderr %s", what, e2eShow(r.stderr)) {
		assert.NotEqual(t, "0", m[1], "%s: video received", what)
		assert.NotEqual(t, "0", m[2], "%s: audio received", what)
	}
	assert.NotContains(t, strings.ToLower(r.stderr), "corrupt", what)
	t.Logf("%s: %d frames, %v of output, %s, in %v", what, frames, time.Duration(us)*time.Microsecond, e2eShow(m), r.took.Round(time.Millisecond))
}

// refusedRun requires a run of ffmpeg that was refused before it read
// a frame: it failed, its log holds one of marks, its progress counts no
// frame, and the output file it was given does not exist or is empty.
func refusedRun(t *testing.T, what string, r srtRun, file string, marks ...string) {
	t.Helper()
	require.Error(t, r.err, "%s: ffmpeg is refused", what)
	assert.True(t, slices.ContainsFunc(marks, func(m string) bool { return strings.Contains(r.stderr, m) }),
		"%s: the log names the refusal (%q); stderr %s", what, marks, e2eShow(r.stderr))
	frames, _ := srvProgress(r.stdout, "frame")
	assert.Zero(t, frames, "%s: frames decoded", what)
	if fi, err := os.Stat(file); err == nil {
		assert.Zero(t, fi.Size(), "%s: ffmpeg wrote output", what)
	} else {
		assert.ErrorIs(t, err, os.ErrNotExist, what)
	}
	t.Logf("%s: refused in %v: %v; %s", what, r.took.Round(time.Millisecond), r.err, srvLine(r.stderr, marks...))
}

// srtPassURL is the SRT URL of a served name with a passphrase, "" for
// none.
func (m *harness) srtPassURL(served, pass string) string {
	u := m.url(stream.OutSRT, served)
	if pass != "" {
		u += "&passphrase=" + pass
	}
	return u
}

// TestSRTOutputPassphraseFFmpeg is the exit criterion's SRT half with ffmpeg
// alone (it runs in the arm64 job too). cam is a passthrough stream with SRT
// and HTTP-TS on and srt_passphrase srtPassphrase; open has SRT on and none.
//   - ffprobe with the passphrase lists h264 and aac; ffmpeg -f null
//     decodes 5 s of both without "corrupt" in its log, and so it does with
//     -pbkeylen 32; conform.ReadTS (our own client) reads it without a
//     violation; open plays without a passphrase, and ffmpeg with one is
//     refused, as at HEAD.
//   - Without the passphrase ffmpeg fails with UNSECURE ("Password
//     required"), with a wrong one with BADSECRET ("Incorrect passphrase");
//     neither decodes a frame or writes output, and the secret refusals
//     move by at least 2 (a caller that retransmits its request is counted
//     again). The sessions gauge is not asserted: other rows hold
//     sessions.
//   - While ffmpeg plays cam, a PUT changes the passphrase: that ffmpeg
//     ends within 5 s and a new one with the new passphrase plays; cam's
//     rebuilds did not move and its HTTP-TS reader was not interrupted.
//
// Budget 90 s.
func TestSRTOutputPassphraseFFmpeg(t *testing.T) {
	t.Parallel()
	start := time.Now()
	defer testBudget(t, start, 90*time.Second)
	ffmpeg := testpeer.Require(t, "ffmpeg", "srt")
	ffprobe := testpeer.Require(t, "ffprobe", "srt")
	if major, ok := testpeer.FFmpegMajor(t, ffmpeg); ok {
		t.Logf("ffmpeg %d", major)
	}
	m := serverWithStreams(t, "")
	src := fixtureSource(t)
	cam := spec.Stream{
		Name:    "cam",
		Inputs:  []spec.Input{{URL: src}},
		Outputs: &spec.Outputs{HTTPTS: true, SRT: true, SRTPassphrase: srtPassphrase},
	}
	m.createStream(t, cam)
	m.createStream(t, spec.Stream{Name: "open", Inputs: []spec.Input{{URL: src}}, Outputs: &spec.Outputs{SRT: true}})
	m.running(t, "cam")
	m.running(t, "open")
	dir := t.TempDir()
	// Every peer of the test runs under ctx, which outlives the budget, so
	// that a slow run fails on its budget and not on a killed peer.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	locked := m.srtPassURL("cam", srtPassphrase)

	// What plays, side by side.
	probe := func(u string) <-chan srtRun {
		return srtExec(ctx, ffprobe, "-v", "error", "-show_entries", "stream=codec_type,codec_name", "-of", "json", u)
	}
	decode := func(u string, inOpts ...string) <-chan srtRun {
		return srtExec(ctx, ffmpeg, srtFFmpeg(u, inOpts, "-t", strconv.Itoa(int(srtSpan.Seconds())), "-f", "null", "-")...)
	}
	refusedAt := func(u, file string) <-chan srtRun {
		return srtExec(ctx, ffmpeg, srtFFmpeg(u, nil, "-t", "5", "-c", "copy", "-f", "mpegts", file)...)
	}
	probeCam, probeOpen := probe(locked), probe(m.srtPassURL("open", ""))
	decCam, decCam32 := decode(locked), decode(locked, "-pbkeylen", "32")
	decOpen := decode(m.srtPassURL("open", ""))
	modeBefore := m.srvRejected(t, "mode")
	openLocked := refusedAt(m.srtPassURL("open", srtPassphrase), filepath.Join(dir, "open-pass.ts"))
	own := make(chan capResult, 1)
	go func() {
		c, err := conform.ReadTS(ctx, locked, conform.ReadOptions{Duration: 3 * time.Second, Timeout: readLimit})
		own <- capResult{c, err}
	}()
	for _, p := range []struct {
		what string
		ch   <-chan srtRun
	}{{"ffprobe cam with the passphrase", probeCam}, {"ffprobe open", probeOpen}} {
		r := srtWait(t, p.what, p.ch, time.Minute)
		require.NoError(t, r.err, "%s: %s", p.what, e2eShow(r.stderr))
		var v struct {
			Streams []struct {
				Type  string `json:"codec_type"`
				Codec string `json:"codec_name"`
			} `json:"streams"`
		}
		require.NoError(t, json.Unmarshal([]byte(r.stdout), &v), p.what)
		got := make([]string, 0, len(v.Streams))
		for _, s := range v.Streams {
			got = append(got, s.Type+":"+s.Codec)
		}
		assert.ElementsMatch(t, []string{"video:h264", "audio:aac"}, got, p.what)
	}
	srtDecoded(t, "ffmpeg cam with the passphrase", srtWait(t, "ffmpeg cam", decCam, time.Minute))
	srtDecoded(t, "ffmpeg cam with -pbkeylen 32", srtWait(t, "ffmpeg cam -pbkeylen 32", decCam32, time.Minute))
	srtDecoded(t, "ffmpeg open without a passphrase", srtWait(t, "ffmpeg open", decOpen, time.Minute))
	r := srtWait(t, "ffmpeg open with a passphrase", openLocked, time.Minute)
	require.Error(t, r.err, "ffmpeg with a passphrase is refused by open")
	assert.NoFileExists(t, filepath.Join(dir, "open-pass.ts"))
	assert.GreaterOrEqual(t, m.srvRejected(t, "mode")-modeBefore, 1.0, "an encrypted request to open is refused by mode, as at HEAD")
	t.Logf("open with a passphrase: %v; %s", r.err, srvLast(r.stderr, 3))
	c := waitCap(t, "conform.ReadTS of cam", own)
	avEpochs(t, "conform.ReadTS of cam with the passphrase", c.c, c.err)

	// The refusals.
	before := m.srvRejected(t, "secret")
	noPass, wrong := filepath.Join(dir, "no-pass.ts"), filepath.Join(dir, "wrong.ts")
	noPassRun := refusedAt(m.srtPassURL("cam", ""), noPass)
	wrongRun := refusedAt(m.srtPassURL("cam", wrongPassphrase), wrong)
	refusedRun(t, "no passphrase", srtWait(t, "ffmpeg without a passphrase", noPassRun, time.Minute), noPass,
		"UNSECURE", "Password required")
	refusedRun(t, "a wrong passphrase", srtWait(t, "ffmpeg with a wrong passphrase", wrongRun, time.Minute), wrong,
		"BADSECRET", "Incorrect passphrase")
	after := m.srvRejected(t, "secret")
	assert.GreaterOrEqual(t, after-before, 2.0, "the secret refusals")
	t.Logf("secret refusals %v -> %v, limited %v", before, after, m.srvRejected(t, "limited"))

	// The passphrase changed under a player.
	row := openRow(t, m, "cam", outputRowOpt{sessions: []stream.Output{stream.OutHTTPTS}, segmented: []string{}})
	playing := srtExec(ctx, ffmpeg, srtFFmpeg(locked, nil, "-f", "null", "-")...)
	pollUntil(t, serverWait, func() bool { return m.metric(t, "openstreamer_output_sessions", "output", "srt") == 1 },
		"ffmpeg plays cam")
	time.Sleep(time.Second)
	edited := cam.Clone()
	edited.Outputs.SRTPassphrase = newPass
	answer := m.putStream(t, edited)
	row.edited()
	require.Equal(t, http.StatusOK, answer.code, "%s", e2eShow(answer.body))
	var outcome stream.Outcome
	require.NoError(t, json.Unmarshal(answer.body, &outcome), "%s", e2eShow(answer.body))
	assert.Equal(t, "outputs", outcome.Applied)
	// The answer to the write that set it does not show it.
	assert.NotContains(t, string(answer.body), newPass)
	assert.NotContains(t, string(answer.body), srtPassphrase)
	r = srtWait(t, "the player admitted under the old passphrase", playing, 5*time.Second)
	t.Logf("the old player ended %v after the edit: %v; %s", time.Since(row.edits[0]).Round(time.Millisecond), r.err,
		srvLast(r.stderr, 2))
	frames, _ := srvProgress(r.stdout, "frame")
	assert.Positive(t, frames, "the old player decoded before the edit")
	srtDecoded(t, "ffmpeg cam with the new passphrase",
		srtWait(t, "ffmpeg with the new passphrase", decode(m.srtPassURL("cam", newPass)), time.Minute))
	row.settled(t)
	row.end(t)
	assertUninterrupted(t, row)
	assert.Zero(t, row.last["rebuilds"], "cam's rebuilds")

	// No passphrase of this scenario is in a log line: the two the stream
	// had, and the wrong one a player sent.
	logs := m.logs.String()
	require.NotEmpty(t, logs)
	for _, p := range []string{srtPassphrase, newPass, wrongPassphrase} {
		assert.NotContains(t, logs, p, "the log")
	}
}

// TestSRTOutputPassphrasePlayers plays cam's SRT output, which requires
// srtPassphrase, with the VLC-class clients (the amd64 test-shard jobs only: VLC
// and GStreamer). Both rows are † (R-T11): a peer that provably cannot do
// one is dropped and recorded as a known limit.
//   - GStreamer: srtsrc uri=<the URL without the passphrase>
//     passphrase=srtPassphrase ! tsdemux, by gstPlays' rule.
//   - VLC: the passphrase as an option and the stream ID in the URL, as
//     TestVLCClass's srt row passes it, by vlcPlays' rule. VLC 3.0.20's
//     access_srt names its options --passphrase and --streamid
//     ("vlc -p access_srt"); it refuses --srt-passphrase as an unknown
//     option and exits. Playing at all proves the passphrase was used: the
//     output refuses an unencrypted request.
func TestSRTOutputPassphrasePlayers(t *testing.T) {
	t.Parallel()
	m := serverWithStreams(t, "")
	m.createStream(t, spec.Stream{
		Name: "cam", Inputs: []spec.Input{{URL: fixtureSource(t)}},
		Outputs: &spec.Outputs{SRT: true, SRTPassphrase: srtPassphrase},
	})
	m.running(t, "cam")
	u := m.srtPassURL("cam", "")
	t.Run("gstreamer", func(t *testing.T) {
		t.Parallel()
		gst := testpeer.GStreamer(t, "srtsrc", "tsdemux", "h264parse", "aacparse", "avdec_h264", "avdec_aac", "queue", "fakesink")
		gstPlays(t, gst, []string{
			"srtsrc", "uri=" + u, "passphrase=" + srtPassphrase,
			"!", "tsdemux", "name=d",
			"d.", "!", "video/x-h264", "!", "h264parse", "!", "avdec_h264", "!", "queue", "!", "fakesink", "name=v", "silent=false",
			"d.", "!", "audio/mpeg", "!", "aacparse", "!", "avdec_aac", "!", "queue", "!", "fakesink", "name=a", "silent=false",
		})
	})
	t.Run("vlc", func(t *testing.T) {
		t.Parallel()
		vlc := testpeer.VLC(t, "access_srt", "ts", "avcodec")
		ffprobe := testpeer.Require(t, "ffprobe")
		vlcPlaysWith(t, vlc, ffprobe, nil, []string{"--passphrase=" + srtPassphrase}, u, false)
	})
}
