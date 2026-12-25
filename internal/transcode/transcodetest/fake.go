// Package transcodetest provides a pure-Go fake of the transcoder child for
// the tests of internal/transcode, which re-execute their test binary as the
// child.
package transcodetest

import (
	"bufio"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/wire"
)

// Environment variables read by Main.
const (
	// EnvCrashAfter makes the child exit 2 after that many input frames
	// (0: right after Configure).
	EnvCrashAfter = "OS_TRANSCODE_FAKE_CRASH_AFTER"
	// EnvCrashOnce names a file: the child crashes only if it is absent,
	// and creates it when it crashes.
	EnvCrashOnce = "OS_TRANSCODE_FAKE_CRASH_ONCE"
	// EnvDelay is a time.Duration slept per input frame.
	EnvDelay = "OS_TRANSCODE_FAKE_DELAY"
	// EnvVersion overrides the wire version in Hello.
	EnvVersion = "OS_TRANSCODE_FAKE_VERSION"
	// EnvStderr is a line the child writes to stderr as it starts.
	EnvStderr = "OS_TRANSCODE_FAKE_STDERR"
	// EnvStderrLines makes the child write that many numbered lines to
	// stderr as fast as it can as it starts, as libav does on lossy input.
	EnvStderrLines = "OS_TRANSCODE_FAKE_STDERR_LINES"
	// EnvStderrPanic makes the child, after any EnvStderrLines lines, write
	// "panic: boom" to stderr and exit 2 before its Hello, as a Go panic
	// or a crash in libav would.
	EnvStderrPanic = "OS_TRANSCODE_FAKE_STDERR_PANIC"
	// EnvJunk makes the child write bytes that do not decode instead of
	// Hello, then hang. With EnvCrashOnce, only while the file is absent.
	EnvJunk = "OS_TRANSCODE_FAKE_JUNK"
	// EnvNoHello makes the child hang without sending Hello. With
	// EnvCrashOnce, only while the file is absent.
	EnvNoHello = "OS_TRANSCODE_FAKE_NO_HELLO"
	// EnvJunkAfterHello makes the child send a valid Hello, then bytes that
	// do not decode, then hang. With EnvCrashOnce, only while the file is
	// absent.
	EnvJunkAfterHello = "OS_TRANSCODE_FAKE_JUNK_AFTER_HELLO"
	// EnvCloseThenExit makes the child, after Hello and Configure, close
	// fd 3, sleep 50 ms, write "closing child exits" to stderr and exit 2,
	// as the real child does on a pipeline error. With EnvCrashOnce, only
	// while the file is absent.
	EnvCloseThenExit = "OS_TRANSCODE_FAKE_CLOSE_THEN_EXIT"
	// EnvStopReadingAfter makes the child stop reading its input and
	// sending Stats, while it keeps running, after that many input frames,
	// as a child stuck in libav would. With EnvCrashOnce, only while the
	// file is absent.
	EnvStopReadingAfter = "OS_TRANSCODE_FAKE_STOP_READING_AFTER"
	// EnvStatsInterval is how often the child sends Stats with its input
	// count, as a time.Duration; default 1 s, as the real child.
	EnvStatsInterval = "OS_TRANSCODE_FAKE_STATS_INTERVAL"
	// EnvCounters makes every Stats carry the media counters in Counters,
	// and the child send one such Stats right after Configure.
	EnvCounters = "OS_TRANSCODE_FAKE_COUNTERS"
	// EnvVideoLag makes the child hold its video outputs back until that
	// many later input video frames have arrived, as an encoder's delay
	// does, while audio goes out at once. The held video goes out at the
	// end of the input and on Stop.
	EnvVideoLag = "OS_TRANSCODE_FAKE_VIDEO_LAG"
	// EnvShots makes the child send a Shot, a 1×1 JPEG carrying the key's
	// PTS and epoch, for every n-th video keyframe it receives, and report
	// their count as Stats.Thumbnails.
	EnvShots = "OS_TRANSCODE_FAKE_SHOTS"
	// EnvShotFail makes the child send no Shot and count each received
	// video keyframe in Stats.ThumbnailsFailed instead.
	EnvShotFail = "OS_TRANSCODE_FAKE_SHOT_FAIL"
	// EnvWatermarkLog names a file the child appends one line to per
	// Configure and per SetWatermark: "configure text:<the text verbatim>",
	// "configure image:<len>" or "configure none", and "set …" in the same
	// forms. A text line with a font ends in " font=<its length>".
	EnvWatermarkLog = "OS_TRANSCODE_FAKE_WATERMARK_LOG"
	// EnvGainLog names a file the child appends one line to per Configure and
	// per SetAudioGain: "configure <tenths of a dB>", "configure none" without
	// audio, and "set <tenths of a dB>".
	EnvGainLog = "OS_TRANSCODE_FAKE_GAIN_LOG"
	// EnvFrameLog names a file the child appends one line to per received
	// frame, "<video|audio> <track> <pts> <epoch> <key|->", written as the
	// frame arrives. A frame that is not video is logged as audio.
	EnvFrameLog = "OS_TRANSCODE_FAKE_FRAME_LOG"
	// EnvExitAfterHello makes the child exit 2 right after its Hello,
	// before it reads anything. A child that announces a wrong version is
	// never sent Configure, so EnvCrashAfter and EnvCloseThenExit, which
	// fire only after Configure, cannot make it exit.
	EnvExitAfterHello = "OS_TRANSCODE_FAKE_EXIT_AFTER_HELLO"
	// EnvRefuse makes the fake child answer its first video frame with a fatal Error
	// {Rung: <the value n, a rung index>, Code: ErrorEncoderRefused} and exit 1. Its Message mirrors
	// native.RefusedError's text: "rung <n>: nvenc could not be opened and no_fallback is set: fake".
	EnvRefuse = "OS_TRANSCODE_FAKE_REFUSE" // named as the fake's other switches are
)

// Counters are the media counters a child run with EnvCounters reports.
var Counters = wire.Stats{DroppedTracks: 1, Reanchors: 2, AudioDropped: 3, AudioCorrupt: 4, VideoCorrupt: 5, BFramesCapped: 2}

// Main runs the fake child on fd 3 and exits. It sends Hello, reads
// Configure, then echoes every input video frame to every rung, keyed
// where the host's ForceKey asks and unchanged otherwise, and every input
// audio frame as rung -1. A Configure with no rungs and no
// audio, as a thumbnail-only one is, is accepted: video then goes nowhere.
// It exits 0 on Stop or at the end of its input. Run as a probe, `-probe …`,
// it exits 2 at once, as a child that does not know the probe does.
func Main() {
	if len(os.Args) > 1 && os.Args[1] == "-probe" {
		os.Exit(2)
	}
	conn := os.NewFile(3, "transcode")
	if conn == nil {
		os.Exit(3)
	}
	w := wire.NewWriter(conn)
	r := wire.NewReader(bufio.NewReader(conn))

	version := uint32(wire.Version)
	if v, err := strconv.ParseUint(os.Getenv(EnvVersion), 10, 32); err == nil {
		version = uint32(v)
	}
	crashAfter := -1
	if n, err := strconv.Atoi(os.Getenv(EnvCrashAfter)); err == nil {
		crashAfter = n
	}
	once := os.Getenv(EnvCrashOnce)
	misbehave := true
	if once != "" {
		if _, err := os.Stat(once); err == nil {
			crashAfter, misbehave = -1, false
		}
	}
	delay, _ := time.ParseDuration(os.Getenv(EnvDelay))
	stopReading := -1
	if n, err := strconv.Atoi(os.Getenv(EnvStopReadingAfter)); err == nil && misbehave {
		stopReading = n
	}
	markOnce := func() {
		if once != "" {
			_ = os.WriteFile(once, nil, 0o600)
		}
	}
	crash := func() {
		markOnce()
		os.Exit(2)
	}

	if line := os.Getenv(EnvStderr); line != "" {
		_, _ = os.Stderr.WriteString(line + "\n")
	}
	if n, err := strconv.Atoi(os.Getenv(EnvStderrLines)); err == nil {
		for i := range n {
			_, _ = os.Stderr.WriteString("stderr line " + strconv.Itoa(i) + "\n")
		}
	}
	if os.Getenv(EnvStderrPanic) != "" {
		_, _ = os.Stderr.WriteString("panic: boom\n")
		os.Exit(2)
	}
	if misbehave && (os.Getenv(EnvJunk) != "" || os.Getenv(EnvNoHello) != "") {
		markOnce()
		if os.Getenv(EnvJunk) != "" {
			// A zero length is malformed.
			_, _ = conn.Write([]byte{0, 0, 0, 0, 0xff, 0xff})
		}
		for { // hang until killed
			time.Sleep(time.Hour)
		}
	}

	if err := w.Write(wire.Hello{Version: version, PID: os.Getpid()}); err != nil {
		os.Exit(1)
	}
	if os.Getenv(EnvExitAfterHello) != "" {
		os.Exit(2)
	}
	if misbehave && os.Getenv(EnvJunkAfterHello) != "" {
		markOnce()
		_, _ = conn.Write([]byte{0, 0, 0, 0, 0xff, 0xff})
		for { // hang until killed
			time.Sleep(time.Hour)
		}
	}
	statsEvery := time.Second
	if d, err := time.ParseDuration(os.Getenv(EnvStatsInterval)); err == nil && d > 0 {
		statsEvery = d
	}
	var in, thumbs, thumbsFailed atomic.Uint64
	var stuck atomic.Bool
	counters := os.Getenv(EnvCounters) != ""
	stats := func() wire.Stats {
		s := wire.Stats{In: in.Load(), Thumbnails: thumbs.Load(), ThumbnailsFailed: thumbsFailed.Load()}
		if counters {
			s.DroppedTracks, s.Reanchors, s.AudioDropped = Counters.DroppedTracks, Counters.Reanchors, Counters.AudioDropped
			s.AudioCorrupt, s.VideoCorrupt = Counters.AudioCorrupt, Counters.VideoCorrupt
			s.BFramesCapped = Counters.BFramesCapped
		}
		return s
	}
	go func() {
		for {
			time.Sleep(statsEvery)
			if stuck.Load() {
				return
			}
			if w.Write(stats()) != nil {
				return
			}
		}
	}()

	shotEvery, _ := strconv.Atoi(os.Getenv(EnvShots))
	shotFail := os.Getenv(EnvShotFail) != ""
	var shotJPEG []byte
	if shotEvery > 0 && !shotFail {
		var err error
		if shotJPEG, err = picture.EncodeJPEG(image.NewGray(image.Rect(0, 0, 1, 1)), 80); err != nil {
			os.Exit(1)
		}
	}
	keys := 0 // video keyframes received
	shoot := func(f media.Frame) {
		keys++
		switch {
		case shotFail:
			thumbsFailed.Add(1)
		case shotEvery > 0 && keys%shotEvery == 0:
			s := picture.Shot{PTS: f.PTS, Epoch: f.Epoch, Width: 1, Height: 1, JPEG: shotJPEG}
			if w.Write(wire.Shot{S: s}) != nil {
				os.Exit(1)
			}
			thumbs.Add(1)
		}
	}
	wmLog := openLog(os.Getenv(EnvWatermarkLog))
	gainLog := openLog(os.Getenv(EnvGainLog))
	frameLog := openLog(os.Getenv(EnvFrameLog))

	lag, _ := strconv.Atoi(os.Getenv(EnvVideoLag))
	var lagged []media.Frame
	sendVideo := func(f media.Frame, rungs int) {
		for i := range rungs {
			if w.Write(wire.Frame{Rung: i, F: f}) != nil {
				os.Exit(1)
			}
		}
	}
	refuse := -1
	if n, err := strconv.Atoi(os.Getenv(EnvRefuse)); err == nil {
		refuse = n
	}
	var cfg wire.Configure
	flushVideo := func() {
		for _, f := range lagged {
			sendVideo(f, len(cfg.Rungs))
		}
		lagged = nil
	}
	n := 0
	for {
		m, err := r.Read()
		if errors.Is(err, io.EOF) {
			flushVideo()
			os.Exit(0)
		}
		if err != nil {
			os.Exit(1)
		}
		switch v := m.(type) {
		case wire.Configure:
			cfg = v
			wmLog.line("configure " + describeWatermark(v.Watermark))
			if v.Audio != nil {
				gainLog.line("configure " + strconv.Itoa(v.Audio.GainTenths))
			} else {
				gainLog.line("configure none")
			}
			if misbehave && os.Getenv(EnvCloseThenExit) != "" {
				markOnce()
				_ = conn.Close()
				time.Sleep(50 * time.Millisecond)
				_, _ = os.Stderr.WriteString("closing child exits\n")
				os.Exit(2)
			}
			if counters && w.Write(stats()) != nil {
				os.Exit(1)
			}
			if crashAfter == 0 {
				crash()
			}
		case wire.SetWatermark:
			wmLog.line("set " + describeWatermark(v.W))
		case wire.SetAudioGain:
			gainLog.line("set " + strconv.Itoa(v.Tenths))
		case wire.Frame:
			in.Add(1)
			isVideo := v.F.Kind() == media.KindVideo
			frameLog.line(describeFrame(v.F, isVideo))
			if isVideo && refuse >= 0 {
				_ = w.Write(wire.Error{
					Rung: refuse, Fatal: true, Code: wire.ErrorEncoderRefused,
					Message: fmt.Sprintf("rung %d: nvenc could not be opened and no_fallback is set: fake", refuse),
				})
				os.Exit(1)
			}
			if delay > 0 {
				time.Sleep(delay)
			}
			if isVideo && v.F.Key {
				shoot(v.F)
			}
			if isVideo {
				// The rungs key where the host forces a key (ForceKey),
				// as the real child's encoders do; the shot above keys
				// on the source's keyframe.
				out := v.F
				out.Key = v.ForceKey
				lagged = append(lagged, out)
				for len(lagged) > lag {
					sendVideo(lagged[0], len(cfg.Rungs))
					lagged = lagged[1:]
				}
			} else if w.Write(wire.Frame{Rung: -1, F: v.F}) != nil {
				os.Exit(1)
			}
			n++
			if crashAfter > 0 && n >= crashAfter {
				crash()
			}
			if n == stopReading {
				stuck.Store(true)
				markOnce()
				for { // alive, never reading again
					time.Sleep(time.Hour)
				}
			}
		case wire.Stop:
			flushVideo()
			os.Exit(0)
		default:
		}
	}
}

// logFile appends lines to a file, one write per line. A nil logFile drops
// them.
type logFile struct{ f *os.File }

// openLog opens path for appending, or returns nil for an empty path.
func openLog(path string) *logFile {
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		os.Exit(1)
	}
	return &logFile{f: f}
}

func (l *logFile) line(s string) {
	if l == nil {
		return
	}
	if _, err := l.f.WriteString(s + "\n"); err != nil {
		os.Exit(1)
	}
}

// describeWatermark is "text:<text>", "text:<text> font=<len>",
// "image:<len>" or "none".
func describeWatermark(w *picture.Watermark) string {
	switch {
	case w == nil:
		return "none"
	case len(w.Image) > 0:
		return "image:" + strconv.Itoa(len(w.Image))
	case len(w.Font) > 0:
		return "text:" + w.Text + " font=" + strconv.Itoa(len(w.Font))
	default:
		return "text:" + w.Text
	}
}

// describeFrame is "<video|audio> <track> <pts> <epoch> <key|->".
func describeFrame(f media.Frame, video bool) string {
	kind, key := "audio", "-"
	if video {
		kind = "video"
	}
	if f.Key {
		key = "key"
	}
	return fmt.Sprintf("%s %d %d %d %s", kind, f.Track, f.PTS, f.Epoch, key)
}
