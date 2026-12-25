package e2e

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp/rtsptest"
)

// The RTSP input scenarios feed the RTSP pull input from independent peers
// (ffmpeg publishing into MediaMTX, which our client then plays) and from
// the scripted rtsptest server, through a pipeline into a hub, and check the
// frames that a hub subscriber collects.

const spanH264 = 34 * time.Second

// mtxRTSP runs one MediaMTX row: ffmpeg publishes span of the fixture name
// (looped as needed) into MediaMTX over TCP, and our RTSP pull plays it over
// transport once the path is ready. It returns the run, the source's frame
// counts and the bounds on what the join may have missed.
func mtxRTSP(t *testing.T, name, transport string, span time.Duration) (r *pipelineRun, src kindMap, rl *readerLog, b rowBounds, join time.Duration) {
	t.Helper()
	mtx := testpeer.MediaMTXRTSP(t)
	ffmpeg := ffmpegRTSP(t)
	passes := int(span/(6*time.Second)) + 1
	clip := loopClip(t, ffmpeg, name, passes, span)
	data, err := os.ReadFile(clip)
	require.NoError(t, err)
	src = demuxCounts(t, data)
	path := mtxPath(strings.TrimSuffix(name, ".ts"))

	f := rtspPublish(t, ffmpeg, clip, "rtsp://"+mtx+"/"+path)
	started := time.Now()
	// The reader joins after the relay's A/V mapping has settled. MediaMTX
	// builds its sender reports from the arrival of the publisher's packets,
	// and for about a second after the publish starts that mapping moves
	// once, persistently: by 155 to 176 ms with ffmpeg 8 and by about 230 ms
	// with ffmpeg 6.1, which ignores -readrate_initial_burst 0 and sends a
	// 0.5 s burst. A reader that joins inside that window takes its first
	// sender reports from before the move and, correctly, follows the move as
	// one confirmed jump; no publisher flag avoids it. So wait until the path
	// answers DESCRIBE, then one second more.
	settleRTSP(t, "rtsp://"+mtx+"/"+path+"?transport="+transport)
	ended := make(chan struct{})
	rl = &readerLog{}
	r = startRun(t, runOptions{
		inputs: []string{"rtsp://" + mtx + "/" + path + "?transport=" + transport},
		open:   rl.wrap(mtxOpen(ended)),
	})
	mtxEnd(r, f.done, ended)
	r.waitActive(t, 0, rtspReady)
	join = time.Since(started)
	r.checkWith(t, []uint32{1}, mtxRules(t, name))
	f.requireExited(t)
	return r, src, rl, joinBounds(join, 0), join
}

// TestRTSPMediaMTXH264 has ffmpeg publish h264_pyramid.ts (a B-pyramid
// with AAC), looped, into MediaMTX for 34 s, and plays it over TCP
// interleaved: one epoch of clean frames (the tracks' start offset as
// mtxRules bounds it), nothing lost over TCP, no offset jump, drift
// evaluated and no drift epoch. MediaMTX sends sender reports every 10 s,
// so 32 s covers three rounds.
func TestRTSPMediaMTXH264(t *testing.T) {
	t.Parallel()
	r, src, rl, b, join := mtxRTSP(t, "h264_pyramid.ts", "tcp", spanH264)
	st := rl.stats()
	assertRowCounts(t, src, r.col.counts(), r.stats.Clock, b)
	assertCodecs(t, r.col.frames, media.CodecH264, media.CodecAAC)
	assert.Zero(t, r.stats.Switches)
	assert.Zero(t, st["lost_packets"], "lost packets over TCP")
	assert.Zero(t, st["lost_aus"], "lost AUs over TCP")
	assert.Zero(t, st["skipped_tracks"])
	assert.Zero(t, st["sync_jumps"], "offset jumps")
	assert.LessOrEqual(t, st["sync_corrected"], uint64(1), "first-pair corrections")
	assert.Positive(t, r.stats.Clock.DriftEvaluations, "drift evaluated")
	t.Logf("joined %v after the publish; source %s, delivered %s over %v; clock %+v; reader %v; failures %v",
		join.Round(time.Millisecond), src, r.col.counts(), r.col.span().Round(time.Millisecond),
		r.stats.Clock, st, r.failures())
}

// TestRTSPMediaMTXH265UDP has ffmpeg publish h265_aac51.ts (H.265 with an
// open GOP, and 5.1 AAC), looped, into MediaMTX, and plays it over UDP: one
// epoch of clean H.265 and AAC frames: nothing is delivered before the
// first keyframe, and the RASL pictures of the CRAs that follow it are
// (the conformance rules check that none follows a joining keyframe).
func TestRTSPMediaMTXH265UDP(t *testing.T) {
	t.Parallel()
	r, src, rl, b, join := mtxRTSP(t, "h265_aac51.ts", "udp", 15*time.Second)
	st := rl.stats()
	assertRowCounts(t, src, r.col.counts(), r.stats.Clock, b)
	assertCodecs(t, r.col.frames, media.CodecH265, media.CodecAAC)
	assert.Zero(t, r.stats.Switches)
	assert.Zero(t, st["skipped_tracks"])
	assert.Zero(t, st["sync_jumps"], "offset jumps")
	assert.Equal(t, uint64(0), st["fallback_tcp"], "UDP carried the media")
	require.NotEmpty(t, r.col.frames)
	assert.True(t, r.col.frames[0].Key, "first frame is a keyframe")
	rasl := 0
	for _, f := range r.col.frames[1:] {
		if f.RASL {
			rasl++
		}
	}
	// The clip repeats every 6 s, each repeat joining its last GOP to a CRA
	// with leading pictures that reference it: those are delivered, marked.
	assert.Positive(t, rasl, "RASL frames after a mid-stream CRA delivered")
	t.Logf("joined %v after the publish; source %s, delivered %s (%d RASL) over %v; clock %+v; reader %v; failures %v",
		join.Round(time.Millisecond), src, r.col.counts(), rasl, r.col.span().Round(time.Millisecond),
		r.stats.Clock, st, r.failures())
}

// rtspFixtureSources turns a TS fixture into the H.264 and AAC tracks of a
// scripted RTSP server, both starting at RTP time 0.
func rtspFixtureSources(t *testing.T, name string) []rtsptest.TrackSource {
	t.Helper()
	d := mpegts.NewDemux(bytes.NewReader(fixtureBytes(t, name)))
	var videoPID, audioPID uint16
	video := rtsptest.TrackSource{Codec: rtsp.CodecH264, ClockRate: 90000}
	audio := rtsptest.TrackSource{Codec: rtsp.CodecAAC}
	var v0, a0 int64
	haveV, haveA := false, false
	for {
		ev, err := d.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if ev.PMT != nil {
			for _, s := range ev.PMT.Streams {
				switch s.Type {
				case 0x1b:
					videoPID = s.PID
				case 0x0f:
					audioPID = s.PID
				}
			}
			continue
		}
		p := ev.PES
		switch {
		case p == nil:
		case p.PID == videoPID:
			if !haveV {
				v0, haveV = p.PTS, true
			}
			parts := splitAnnexB(p.Data)
			nalus := make([][]byte, 0, len(parts))
			for _, n := range parts {
				switch n[0] & 0x1f {
				case 9:
					continue
				case 7, 8:
					if len(video.ParamSets) < 2 {
						video.ParamSets = append(video.ParamSets, n)
					}
				}
				nalus = append(nalus, n)
			}
			video.AUs = append(video.AUs, rtsptest.TestAU{TS: uint32(p.PTS - v0), NALUs: nalus})
		case p.PID == audioPID:
			frames, err := mpegts.ParseADTS(p.Data)
			require.NoError(t, err)
			if len(frames) == 0 {
				continue
			}
			if !haveA {
				a0, haveA = p.PTS, true
				audio.ClockRate = uint32(frames[0].SampleRate)
				audio.AAC = &rtsp.AACFormat{
					Config: frames[0].AudioSpecificConfig(), SizeLength: 13, IndexLength: 3, IndexDeltaLength: 3,
				}
			}
			au := rtsptest.TestAU{TS: uint32((p.PTS - a0) * int64(audio.ClockRate) / 90000)}
			for _, fr := range frames {
				au.Frames = append(au.Frames, fr.Payload)
			}
			audio.AUs = append(audio.AUs, au)
		}
	}
	require.NotEmpty(t, video.AUs)
	require.NotEmpty(t, audio.AUs)
	require.Len(t, video.ParamSets, 2)
	return []rtsptest.TrackSource{video, audio}
}

// splitAnnexB splits an Annex B byte stream into NAL units.
func splitAnnexB(b []byte) [][]byte {
	var out [][]byte
	start := -1
	for i := 0; i+2 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			if start >= 0 {
				out = append(out, bytes.TrimRight(b[start:i], "\x00"))
			}
			start = i + 3
			i += 2
		}
	}
	if start >= 0 && start < len(b) {
		out = append(out, b[start:])
	}
	return out
}

// TestRTSPLossyUDP plays a scripted server that drops 1 % of its UDP RTP
// packets (and nothing else) for 10 s: one epoch of clean frames, every
// lost packet counted by the reader, the access units they hit dropped, and
// the frames after them delivered.
func TestRTSPLossyUDP(t *testing.T) {
	t.Parallel()
	srv := rtsptest.NewServer(t, rtsptest.ServerOptions{
		Media: rtspFixtureSources(t, "h264_aac.ts"), UDPLoss: 0.01, SRAfter: 200 * time.Millisecond, Seed: 11,
	})
	var rl readerLog
	r := startRun(t, runOptions{inputs: []string{srv.URL("/cam?transport=udp")}, open: rl.wrap(nil)})
	r.waitActive(t, 0, 10*time.Second)
	time.Sleep(10 * time.Second)
	r.cancel()
	r.check(t, []uint32{1})

	injected := 0
	for _, in := range srv.Injected() {
		if in.Kind == rtsptest.InjectLoss {
			injected++
		}
	}
	st := rl.stats()
	require.Positive(t, injected, "packets the server dropped")
	assert.Positive(t, st["lost_packets"], "losses counted")
	assert.LessOrEqual(t, st["lost_packets"], uint64(injected))
	assert.Positive(t, st["lost_aus"], "AUs dropped for a missing packet")
	assert.Zero(t, st["resets"])
	got := r.col.counts()
	assert.Greater(t, got[epochKind{1, media.KindVideo}], 150, "video frames delivered")
	assert.Greater(t, got[epochKind{1, media.KindAudio}], 300, "audio frames delivered")
	assert.Zero(t, r.stats.Switches)
	t.Logf("server dropped %d packets; delivered %s over %v; clock %+v; reader %v; failures %v",
		injected, got, r.col.span().Round(time.Millisecond), r.stats.Clock, st, r.failures())
}
