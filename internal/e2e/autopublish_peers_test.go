package e2e

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
)

// apPeerRow is one publisher command of Task 0's Peers table: its runtime
// stream's name (cams-<seg>) and the program's arguments, given the
// server and the stream's publish token.
type apPeerRow struct {
	seg  string
	args func(a *ap, tok string) []string
}

// TestAutopublishPeers publishes to a publish_auth template with each
// command form Task 0 measured (P1 to P3), with a token, and has ffprobe
// play each runtime stream's HLS within apPeer of the publisher's start:
//   - ffmpeg (the host's 8, or 6.1.1 in make test-ci-peers): RTMP with the
//     token on the stream key, on the app in the URL, and in -rtmp_app with
//     -rtmp_playpath; RTMPS; SRT in the access-control form (# written
//     literally: P3) and in the publish: form; RTSP over TCP and over UDP
//     and RTSPS over TCP, each with -rtsp_transport named (ffmpeg 6.1's
//     default is UDP) and from h264_aac.mp4 (P1);
//   - GStreamer 1.24 (the peer image; skipped without it unless
//     OS_REQUIRE_PEERS=1): rtmp2sink with the token on the stream key and
//     timeout=30, above publish.ReparkTimeout, so that a rebuild's park
//     does not drop it (P7: its default of 5 s gives up at camera
//     bitrates); srtsink with the publish: form in its uri, and with the
//     access-control form in its streamid property (a # in the uri is a
//     fragment: P3).
//
// Dropped by Task 0, so absent: GStreamer RTSP (no rtspclientsink in
// either image) and VLC RTSP (it cannot record: its RTSP output is a
// server). VLC's RTMP and SRT publish (P6) are not rows: the brief names
// ffmpeg and GStreamer.
func TestAutopublishPeers(t *testing.T) {
	t.Parallel()
	a := apStart(t, apOpt{tls: true, udp: true, tokens: true, templates: apAuthed("cams")})
	ts, mp4 := fxFixture("h264_aac.ts"), fxFixture("h264_aac.mp4")
	loopTS := []string{"-re", "-stream_loop", "-1", "-i", ts, "-c", "copy"}
	loopMP4 := []string{"-re", "-stream_loop", "-1", "-i", mp4, "-c", "copy", "-f", "rtsp"}

	t.Run("ffmpeg", func(t *testing.T) {
		t.Parallel()
		ffmpeg := apFFmpegPeer(t)
		major, _ := testpeer.FFmpegMajor(t, ffmpeg)
		t.Logf("ffmpeg %d", major)
		rows := []apPeerRow{
			{"rtmp-key", func(a *ap, tok string) []string {
				return slices.Concat(loopTS, []string{"-f", "flv", "rtmp://" + a.addrs.RTMP + "/cams/rtmp-key?token=" + tok})
			}},
			{"rtmp-app", func(a *ap, tok string) []string {
				return slices.Concat(loopTS, []string{"-f", "flv", "rtmp://" + a.addrs.RTMP + "/cams?token=" + tok + "/rtmp-app"})
			}},
			{"rtmp-playpath", func(a *ap, tok string) []string {
				return slices.Concat(loopTS, []string{
					"-f", "flv", "-rtmp_app", "cams?token=" + tok, "-rtmp_playpath", "rtmp-playpath", "rtmp://" + a.addrs.RTMP + "/cams",
				})
			}},
			{"rtmps", func(a *ap, tok string) []string {
				return slices.Concat(loopTS, []string{"-f", "flv", "rtmps://" + a.addrs.RTMPS + "/cams/rtmps?token=" + tok})
			}},
			{"srt-access", func(a *ap, tok string) []string {
				return slices.Concat(loopTS, []string{"-f", "mpegts", "srt://" + a.addrs.SRT + "?streamid=#!::r=cams/srt-access?token=" + tok + ",m=publish"})
			}},
			{"srt-publish", func(a *ap, tok string) []string {
				return slices.Concat(loopTS, []string{"-f", "mpegts", "srt://" + a.addrs.SRT + "?streamid=publish:cams/srt-publish?token=" + tok})
			}},
			{"rtsp-tcp", func(a *ap, tok string) []string {
				return slices.Concat(loopMP4, []string{"-rtsp_transport", "tcp", "rtsp://" + a.addrs.RTSP + "/cams/rtsp-tcp?token=" + tok})
			}},
			{"rtsp-udp", func(a *ap, tok string) []string {
				return slices.Concat(loopMP4, []string{"-rtsp_transport", "udp", "rtsp://" + a.addrs.RTSP + "/cams/rtsp-udp?token=" + tok})
			}},
			{"rtsps-tcp", func(a *ap, tok string) []string {
				return slices.Concat(loopMP4, []string{"-rtsp_transport", "tcp", "rtsps://" + a.addrs.RTSPS + "/cams/rtsps-tcp?token=" + tok})
			}},
		}
		for _, r := range rows {
			t.Run(r.seg, func(t *testing.T) {
				t.Parallel()
				ffprobe := testpeer.Require(t, "ffprobe")
				name := "cams-" + r.seg
				start := time.Now()
				p := apFFmpeg(t, ffmpeg, r.seg, r.args(a, apHour(t, name))...)
				a.apPlayed(t, ffprobe, name, p, start)
			})
		}
	})

	t.Run("gstreamer", func(t *testing.T) {
		t.Parallel()
		// A 30 s clip of the fixture, read in real time by the sink's
		// clock: longer than any row.
		dir := t.TempDir()
		clip := filepath.Join(dir, "clip.ts")
		ffmpeg := testpeer.Require(t, "ffmpeg")
		fxCopy(t, loopClip(t, ffmpeg, "h264_aac.ts", 5, 0), clip)
		rows := []struct {
			seg      string
			elements []string
			pipeline func(a *ap, tok string) []string
		}{
			{"gst-rtmp", []string{"filesrc", "tsdemux", "h264parse", "flvmux", "rtmp2sink", "queue", "aacparse"}, func(a *ap, tok string) []string {
				return []string{
					"filesrc", "location=" + clip, "!", "tsdemux", "name=d",
					"d.", "!", "queue", "!", "h264parse", "!", "flvmux", "name=m", "streamable=true", "!",
					"rtmp2sink", "location=rtmp://" + a.addrs.RTMP + "/cams/gst-rtmp?token=" + tok, "timeout=30",
					"d.", "!", "queue", "!", "aacparse", "!", "m.",
				}
			}},
			{"gst-srt-publish", []string{"filesrc", "tsparse", "srtsink"}, func(a *ap, tok string) []string {
				return []string{
					"filesrc", "location=" + clip, "!", "tsparse", "set-timestamps=true", "!",
					"srtsink", "uri=srt://" + a.addrs.SRT + "?streamid=publish:cams/gst-srt-publish?token=" + tok,
				}
			}},
			{"gst-srt-access", []string{"filesrc", "tsparse", "srtsink"}, func(a *ap, tok string) []string {
				return []string{
					"filesrc", "location=" + clip, "!", "tsparse", "set-timestamps=true", "!",
					"srtsink", "uri=srt://" + a.addrs.SRT, "streamid=#!::r=cams/gst-srt-access?token=" + tok + ",m=publish",
				}
			}},
		}
		for _, r := range rows {
			t.Run(r.seg, func(t *testing.T) {
				t.Parallel()
				gst := testpeer.GStreamer(t, r.elements...)
				ffprobe := testpeer.Require(t, "ffprobe")
				name := "cams-" + r.seg
				start := time.Now()
				p := apPeerRun(t, gst, r.seg, testpeer.Run{Dirs: []string{dir}}, r.pipeline(a, apHour(t, name))...)
				a.apPlayed(t, ffprobe, name, p, start)
			})
		}
	})
}

// apPeerRun starts a peer (gst-launch-1.0 with -e) with args in the
// background, bounded by apPeer and killed with its process group (or its
// container) at the end.
func apPeerRun(t *testing.T, peer testpeer.Peer, what string, run testpeer.Run, args ...string) *peerProc {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), apPeer)
	p := &peerProc{what: what, cancel: cancel, done: make(chan struct{}), log: &peerLog{}}
	p.cmd = peer.Command(ctx, t, run, append([]string{"-e"}, args...)...)
	p.cmd.Stdout, p.cmd.Stderr = p.log, p.log
	if err := p.cmd.Start(); err != nil {
		cancel()
		require.NoError(t, err, what)
	}
	go func() {
		err := p.cmd.Wait()
		p.err, p.at = err, time.Now()
		cancel()
		close(p.done)
	}()
	t.Cleanup(p.kill)
	return p
}

// apPlayed requires that the publisher p makes the runtime stream name,
// which ffprobe plays over HLS within apPeer of start, and that its
// publish session is authorized; it then ends p.
func (a *ap) apPlayed(t *testing.T, ffprobe, name string, p *peerProc, start time.Time) {
	t.Helper()
	defer p.kill()
	took := a.up(t, name, p, start, apPeer)
	sessListed(t, a.harness, name)
	apPlays(t, ffprobe, name+" over HLS", a.url(stream.OutHLS, name))
	played := time.Since(start)
	t.Logf("%s: running %v and played %v after the publisher started", name, took.Round(time.Millisecond), played.Round(time.Millisecond))
	assert.LessOrEqual(t, played, apPeer, "played within %v", apPeer)
	recs := sessList(t, a.harness, "?direction=publish&stream="+name)
	if assert.Len(t, recs, 1, "%s's publish session", name) {
		assert.True(t, recs[0].Authorized, "%s's publish session holds the token", name)
	}
	assert.True(t, apAlive(p), "%s: the publisher still runs: %s", name, strings.TrimSpace(p.tail()))
}
