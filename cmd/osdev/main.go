// Command osdev serves input URLs as live streams for development: each
// -stream name=URL is read into a hub and packaged as HLS, CMAF and DASH, and
// also served as one continuous MPEG-TS response. A URL is any input of the
// ingest package (a bare path is a file, replayed in real time); a name given
// again adds a lower-priority input for failover, and copy://name reads
// another osdev stream. -layout sets the track layout of every stream.
//
// Without -loop a stream ends with its file: its hub closes, the last partial
// segment is packaged and the HLS playlists end with EXT-X-ENDLIST, while
// the server keeps serving. A stream whose source fails is reported on
// stderr; osdev then exits 1 at shutdown, or at once when every stream has
// failed. Every 30 s, and at shutdown, osdev reports on stderr each stream's
// active input, switches, drift breaks and reader counters when they changed,
// the packager's mux errors and fallback anchors while they grow, and the
// rungs an ABR presentation left out of segments (see live.RungStats). A
// file input is named "a file input" there and in every message, never by
// its path; no message quotes a flag's value or an argument beyond a
// stream name and a network input's redacted URL.
//
// To accept an RTMP publisher (OBS, ffmpeg), serve a listen input and point
// the publisher at it, with a stream key of your choice:
//
//	osdev -stream cam=rtmp://:1935/live/<stream-key>?mode=listen
//	ffmpeg -re -i in.mp4 -c copy -f flv rtmp://<host>:1935/live/<stream-key>
//
// In OBS set the server to rtmp://<host>:1935/live and the stream key to
// <stream-key>. Several listen streams on one port share its listener.
//
// Set -layout explicitly to the tracks your publishers send, such as
// -layout audio for an audio-only encoder: the layout (video,audio by
// default) is fixed for the life of the stream, whatever a publisher sends,
// so a publisher's tracks outside it are dropped and layout tracks it lacks
// stay empty. Use a long random stream key: until authentication
// arrives, the key in the path is the only thing that keeps others from
// publishing to the stream.
//
// To serve every stream to RTMP players, give -rtmp-play an address (it may
// be the port of RTMP listen inputs, whose listener it then shares); a
// player plays rtmp://<host>:<port>/<app>/<name>, where app is
// -rtmp-play-app (default live) and name is the stream's -stream name:
//
//	osdev -stream cam=rtmp://:1935/live/<stream-key>?mode=listen -rtmp-play :1935
//	ffplay rtmp://<host>:1935/live/cam
//
// A publish path is never playable, so a stream whose listen path is its
// own play path (<app>/<name>) cannot be played over RTMP; osdev warns about
// it at startup. Publish under a long random key instead.
//
// To serve every stream to RTSP players (ffplay, VLC, ffmpeg), give
// -rtsp-play an address; a player plays rtsp://<host>:<port>/<app>/<name>,
// where app is -rtsp-play-app (default live). Players use TCP interleaved
// RTP; -rtsp-udp also serves UDP, from one RTP/RTCP port pair on the
// -rtsp-play host:
//
//	osdev -stream cam=in.ts -loop -rtsp-play :8554 -rtsp-udp
//	ffplay -rtsp_transport udp rtsp://<host>:8554/live/cam
//
// To serve every stream to SRT receivers (ffplay, VLC, ffmpeg), give
// -srt-play a UDP address, which must not overlap the address of an SRT
// listen input (the same port, on the same host or either one a
// wildcard); the stream ID names the stream, as <app>/<name> or in the
// access-control form #!::r=<app>/<name>, where app is -srt-play-app
// (default live). -srt-latency sets the SRT latency (default 120ms):
//
//	osdev -stream cam=in.ts -loop -srt-play :9000
//	ffplay 'srt://<host>:9000?streamid=live/cam'
//
// To push a stream to an RTMP server (a CDN ingest, a restreaming service),
// give -rtmp-push name=URL, once per target; the URL's query goes to the
// server as is. A target that fails is retried with a backoff of 1 s to
// 30 s. The URL is a secret: osdev shows it only redacted, the stream key
// cut to its first 2 characters:
//
//	osdev -stream cam=in.ts -loop -rtmp-push cam=rtmp://a.example.com/live2/<stream-key>
//
// To transcode a stream into a ladder, give -rung name=label:height:kbps
// once per encoded rendition, or name=label:copy for one that copies the
// source video; -audio name=copy|aac[:kbps], once per stream, sets the
// audio of every rendition of the stream (default aac at 128 kbps). Each
// rendition is served as its own stream, <name>_<label>, on every output.
// Encoding runs in the transcoder child, cmd/ostranscoder, whose path
// -ostranscoder gives (build it with make ostranscoder). A ladder that only
// copies, with -audio name=copy (the default audio is AAC), needs none.
// Renditions are presented 0.5 s behind the source. The ladder is also
// served as one adaptive presentation, <name>_abr, over HLS and DASH only
// (not RTMP, RTSP, SRT, HTTP-TS or copy://), so the label abr is reserved:
//
//	osdev -stream cam=in.ts -loop -ostranscoder dist/ostranscoder-amd64/ostranscoder \
//		-rung cam=720:720:3000 -rung cam=360:360:800 -rung cam=src:copy -audio cam=aac:96
//
// A rung may name its encoder as a fourth field, name=label:height:kbps:nvenc
// (or x264, the default); an NVENC rung falls back to x264 where the host
// has no NVIDIA encoder. -watermark name=KEY=VALUE[,KEY=VALUE...], once per
// stream with a ladder, draws a watermark on every encoded picture, so the
// ladder may not copy video. The keys are pos (tl, tr, bl, br, c), opacity
// (1 to 100), size (percent), tz (an IANA time zone for the clock
// directives %Y %m %d %H %M %S), image (an asset name from the -assets
// directory) and text, which must be last and takes the rest of the value,
// commas included:
//
//	osdev -stream cam=in.ts -loop -ostranscoder $OSTX -rung cam=360:360:800 \
//		-watermark cam=pos=br,opacity=80,tz=UTC,text=%H:%M:%S, live
//
// -thumbnail name=SECONDS[:HEIGHT[:QUALITY]], once per stream, makes a JPEG
// preview of the source every SECONDS seconds (height default 180, quality
// 80), served at /live/<name>/thumbnail.jpg until the stream ends (404
// until the first one). It needs -ostranscoder, also for a stream that
// copies everything: osdev then runs a thumbnailer child for it. The
// 30 s report lists the thumbnail counters of each transcoder and
// thumbnailer.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/httpts"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtmpplay"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtmppush"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtspplay"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/srtout"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/rtmpsrv"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

const (
	subQueue       = 1024
	abrLabel       = "abr" // the presentation of stream <name> is <name>_abr
	reportInterval = 30 * time.Second
	// maxSRTLatency is the largest SRT latency: the handshake carries it
	// in 16-bit milliseconds.
	maxSRTLatency = 65535 * time.Millisecond
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

const usageText = `usage: osdev -stream name=URL [-stream ...] [-listen addr] [-layout video,audio] [-loop]
             [-rtmp-play addr [-rtmp-play-app live]] [-rtmp-push name=rtmp://host/app/key ...]
             [-rtsp-play addr [-rtsp-play-app live] [-rtsp-udp]]
             [-srt-play addr [-srt-play-app live] [-srt-latency 120ms]]
             [-ostranscoder path] [-rung name=label:height:kbps[:nvenc|x264]|name=label:copy ...] [-audio name=copy|aac[:kbps]]
             [-assets dir] [-watermark name=KEY=VALUE[,KEY=VALUE...] ...] [-thumbnail name=SECONDS[:HEIGHT[:QUALITY]] ...]

Accept an RTMP publisher (OBS or ffmpeg):
  osdev -stream cam=rtmp://:1935/live/<stream-key>?mode=listen
  ffmpeg -re -i in.mp4 -c copy -f flv rtmp://<host>:1935/live/<stream-key>
  OBS: server rtmp://<host>:1935/live, stream key <stream-key>
  Set -layout to the tracks the publisher sends (e.g. -layout audio), and
  use a long random stream key: it is the only gate on who may publish.

Pull from an IP camera or an RTSP server (TCP by default; UDP and auto
with ?transport=udp or ?transport=auto; the port defaults to 554):
  osdev -stream cam=rtsp://user:pass@<host>/<path>

Serve every stream to RTMP players (ffplay, VLC, ffmpeg) with -rtmp-play;
it may share the port of RTMP listen inputs. The play URL is
rtmp://<host>:<port>/<app>/<name>, app from -rtmp-play-app (default live):
  osdev -stream cam=rtmp://:1935/live/<stream-key>?mode=listen -rtmp-play :1935
  ffplay rtmp://<host>:1935/live/<name>
  A publish path is never playable: a stream published at <app>/<name>
  cannot be played (osdev warns), so publish under a long random key.

Serve every stream to RTSP players (ffplay, VLC, ffmpeg) with -rtsp-play,
over TCP interleaved RTP, and also over UDP with -rtsp-udp (one RTP/RTCP
port pair on the -rtsp-play host). The play URL is
rtsp://<host>:<port>/<app>/<name>, app from -rtsp-play-app (default live):
  osdev -stream cam=in.ts -loop -rtsp-play :8554 -rtsp-udp
  ffplay -rtsp_transport udp rtsp://<host>:8554/live/<name>

Serve every stream to SRT receivers (ffplay, VLC, ffmpeg) with -srt-play, a
UDP address whose port is not that of an SRT listen input on the same host
or a wildcard. The stream ID is <app>/<name> or #!::r=<app>/<name>
(taken literally, never percent-decoded: with ffmpeg pass it raw,
?streamid=#!::r=live/<name>, or with -streamid), app from -srt-play-app
(default live);
-srt-latency sets the latency:
  osdev -stream cam=in.ts -loop -srt-play :9000
  ffplay 'srt://<host>:9000?streamid=live/<name>'

Push a stream to an RTMP server (repeat -rtmp-push for more targets; the
URL is shown only redacted, and a failing target is retried):
  osdev -stream cam=in.ts -loop -rtmp-push cam=rtmp://<host>/<app>/<stream-key>

Transcode a stream into renditions, each served as the stream <name>_<label>
(-rung per rendition: label:height:kbps encodes, label:copy copies the
video; the label abr is reserved; -audio sets the audio of every rendition,
default aac at 128 kbps; encoding needs the transcoder, built with make
ostranscoder, so a ladder without it must copy both video and audio,
-audio name=copy). The whole ladder is also served as one adaptive
presentation, <name>_abr, over HLS and DASH only (hls/index.m3u8,
cmaf/master.m3u8, cmaf/index.mpd), not over RTMP, RTSP, SRT, HTTP-TS or
copy://:
  osdev -stream cam=in.ts -loop -ostranscoder dist/ostranscoder-amd64/ostranscoder \
    -rung cam=360:360:800 -rung cam=src:copy -audio cam=aac:96

A rung may end in :nvenc (NVIDIA's encoder, with a fallback to x264 where
there is none) or :x264 (the default): -rung cam=360:360:800:nvenc.

Draw a watermark on every encoded picture of a stream with a ladder, which
then may not copy video: -watermark name=KEY=VALUE[,KEY=VALUE...] with the
keys pos (tl, tr, bl, br, c), opacity (1-100), size (percent), tz (an IANA
zone), image (an asset name in -assets dir) and text, which must be last
and takes the rest of the value, commas included. In text, %Y %m %d %H %M %S
show the clock, in tz (default UTC):
  osdev -stream cam=in.ts -loop -ostranscoder $OSTX -rung cam=360:360:800 \
    -watermark cam=pos=br,opacity=80,tz=Asia/Ho_Chi_Minh,text=%H:%M:%S, live
  osdev ... -assets ./assets -watermark cam=pos=tr,image=logo.png

Make a preview JPEG of a stream every SECONDS seconds with
-thumbnail name=SECONDS[:HEIGHT[:QUALITY]] (height default 180, quality
80), served at http://<host>/live/<name>/thumbnail.jpg (404 until the first
one; the source stream only, not a rendition). It needs -ostranscoder, also
for a stream that copies everything:
  osdev -stream cam=in.ts -loop -ostranscoder $OSTX -thumbnail cam=10:240:70
`

// streamFlags collects repeated -stream name=path values.
type streamFlags []string

func (s *streamFlags) String() string     { return strings.Join(*s, ",") }
func (s *streamFlags) Set(v string) error { *s = append(*s, v); return nil }

type source struct {
	name     string
	inputs   []string // input URLs by priority, first highest
	from     string   // a rendition's stream, which it is transcoded from
	hub      *hub.Hub
	pack     *live.Packager
	pipe     *pipeline.Pipeline
	reported [3]uint64 // Errors, CodecErrors and FallbackAnchors at the last report
	rungLine string    // the last rungs report line
	lastLine string    // the last pipeline report line
}

// reportPipeline writes the stream's input state when it differs from the
// last report: the active input (inputText), switches, unmapped frames,
// drift breaks and the active reader's counters.
func (s *source) reportPipeline(w io.Writer, st pipeline.Stats) {
	active := "none"
	if st.Active >= 0 && st.Active < len(s.inputs) {
		active = fmt.Sprintf("%d %s", st.Active, inputText(s.inputs[st.Active]))
	}
	line := fmt.Sprintf("osdev: stream %s: input %s, switches %d, unmapped %d, drift breaks %d",
		s.name, active, st.Switches, st.Unmapped, st.Clock.DriftBreaks)
	keys := make([]string, 0, len(st.Input))
	for k := range st.Input {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		line += fmt.Sprintf(" %s=%d", k, st.Input[k])
	}
	if line == s.lastLine {
		return
	}
	s.lastLine = line
	_, _ = fmt.Fprintln(w, line)
}

// lockedWriter serialises writes from several goroutines.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

// report writes each stream's pipeline line when it changed, then one line
// per stream whose packager counted mux errors,
// codec string errors or fallback anchors: on every call when final, else
// only when they grew since the last report.
func report(w io.Writer, srcs []*source, final bool) {
	for _, s := range srcs {
		if s.pipe != nil {
			s.reportPipeline(w, s.pipe.Stats())
		}
		s.reportRungs(w, final)
		now := [3]uint64{s.pack.Errors(), s.pack.CodecErrors(), s.pack.FallbackAnchors()}
		if now == ([3]uint64{}) || (!final && now == s.reported) {
			continue
		}
		s.reported = now
		_, _ = fmt.Fprintf(w, "osdev: stream %s: %d packager mux errors (dropped segment outputs), %d tracks without a codec string, %d epochs placed without a hub anchor\n",
			s.name, now[0], now[1], now[2])
	}
}

// reportRungs writes one line for an ABR presentation whose packager left
// rungs out of segments: on every call when final, else only when the
// counts grew since the last report.
func (s *source) reportRungs(w io.Writer, final bool) {
	rungs := s.pack.Rungs()
	var list []string
	for _, track := range slices.Sorted(maps.Keys(rungs)) {
		if r := rungs[track]; r != (live.RungStats{}) {
			list = append(list, fmt.Sprintf("track %d: %d segments without it, %d frames left out", track, r.Gaps, r.LeftOut))
		}
	}
	line := strings.Join(list, "; ")
	if line == "" || (!final && line == s.rungLine) {
		return
	}
	s.rungLine = line
	_, _ = fmt.Fprintf(w, "osdev: stream %s: rungs left out of segments: %s\n", s.name, line)
}

// newServer returns the HTTP server. It sets no ReadTimeout or WriteTimeout:
// either would cut the long-lived HTTP-TS responses, and each handler sets
// its own per-write deadline instead (live and httpts, 10 s). The header,
// idle and header-size limits keep idle or slow clients from holding
// connections.
func newServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
}

// push is one -rtmp-push: a stream and its pusher.
type push struct {
	stream   string
	pusher   *rtmppush.Pusher
	lastLine string // the last report line
}

// report writes the push's state when it differs from the last report: the
// target (redacted), state, counters and last error.
func (p *push) report(w io.Writer) {
	st := p.pusher.Stats()
	line := fmt.Sprintf("osdev: stream %s: push %s: %s, connects %d, failures %d, republishes %d, resyncs %d, messages %d",
		p.stream, p.pusher, st.State, st.Connects, st.Failures, st.Republishes, st.Resyncs, st.Messages)
	if st.LastError != "" {
		line += ", last error: " + st.LastError
	}
	if line == p.lastLine {
		return
	}
	p.lastLine = line
	_, _ = fmt.Fprintln(w, line)
}

// config is the parsed command line.
type config struct {
	listen  string
	sources []*source // in order of first appearance
	layout  []media.Kind
	// rtmpPlay is the RTMP play address, empty when RTMP play is off;
	// rtmpPlayApp the play app, normalised.
	rtmpPlay, rtmpPlayApp string
	// rtspPlay is the RTSP play address, empty when RTSP play is off;
	// rtspPlayApp the play app, slashes trimmed; rtspUDP enables UDP
	// sessions.
	rtspPlay, rtspPlayApp string
	rtspUDP               bool
	// srtPlay is the SRT play address, empty when SRT play is off;
	// srtPlayApp the play app, slashes trimmed; srtLatency the SRT latency.
	srtPlay, srtPlayApp string
	srtLatency          time.Duration
	pushes              []*push // in flag order
	// renditions are the transcoders' rendition streams, in -rung order;
	// transcoders the transcoders, in order of their stream's first -rung.
	renditions  []*source
	transcoders []*transcoder
	// presentations are the ladders' ABR presentations, <name>_abr, in
	// the order of transcoders. They are served by packLookup only.
	presentations []*source
	// assets is the -assets directory, "" without one. thumbs are the
	// streams' thumbnail sources, in -thumbnail order.
	assets string
	thumbs []*thumbSrc
}

// transcoder is the transcoder of one stream's -rung ladder.
type transcoder struct {
	stream string
	tr     *transcode.Transcoder
	// thumbnail is the thumbnail setting of its child, nil without one.
	thumbnail *picture.Thumbnail
	lastLine  string // the last report line
}

// report writes the transcoder's counters when they differ from the last
// report.
func (x *transcoder) report(w io.Writer) {
	st := x.tr.Stats()
	c := st.Child
	line := fmt.Sprintf("osdev: stream %s: transcoder pid %d, spawns %d, exits %d, losses %d, dropped before key %d, merge dropped %d, "+
		"child dropped tracks %d, reanchors %d, audio samples dropped %d, corrupt audio %d, corrupt video %d",
		x.stream, st.PID, st.Spawns, st.Exits, st.Losses, st.DroppedBeforeKey, st.MergeDropped,
		c.DroppedTracks, c.Reanchors, c.AudioDropped, c.AudioCorrupt, c.VideoCorrupt)
	// The picture counters appear once they are not zero.
	for _, n := range []struct {
		name string
		v    uint64
	}{
		{"encoder fallbacks", c.EncoderFallbacks},
		{"thumbnails", c.Thumbnails},
		{"thumbnails failed", c.ThumbnailsFailed},
		{"shot keys skipped", st.ShotKeysSkipped},
	} {
		if n.v > 0 {
			line += fmt.Sprintf(", %s %d", n.name, n.v)
		}
	}
	if line == x.lastLine {
		return
	}
	x.lastLine = line
	_, _ = fmt.Fprintln(w, line)
}

// parseRung parses a -rung value, name=label:height:kbps[:nvenc|x264] or
// name=label:copy.
func parseRung(v string) (stream, label string, video transcode.Video, err error) {
	const malformed = "malformed -rung, want name=label:height:kbps[:nvenc|x264] or name=label:copy"
	stream, spec, ok := strings.Cut(v, "=")
	if !ok || !validName(stream) {
		return "", "", video, errors.New(malformed)
	}
	// The stream name and the label are quoted once checked (validName: no
	// slash); no other part of the value is, as it may be anything.
	f := strings.Split(spec, ":")
	label = f[0]
	if !validName(label) {
		return "", "", video, fmt.Errorf("-rung for stream %s: invalid label", stream)
	}
	if label == abrLabel {
		return "", "", video, fmt.Errorf("-rung for stream %s: the label %q is reserved for the ABR presentation", stream, label)
	}
	switch {
	case len(f) == 2 && f[1] == "copy":
		return stream, label, transcode.Video{Copy: true}, nil
	case len(f) > 1 && f[1] == "copy":
		return "", "", video, fmt.Errorf("-rung %s_%s: label:copy takes nothing more", stream, label)
	case len(f) == 3 || len(f) == 4:
		height, herr := strconv.Atoi(f[1])
		kbps, kerr := strconv.Atoi(f[2])
		if herr != nil || kerr != nil || height <= 0 || kbps <= 0 {
			return "", "", video, fmt.Errorf("-rung %s_%s: height and kbps must be positive integers", stream, label)
		}
		video = transcode.Video{Height: height, BitrateKbps: kbps}
		if len(f) == 4 {
			if f[3] != transcode.EncoderX264 && f[3] != transcode.EncoderNVENC {
				return "", "", video, fmt.Errorf("-rung %s_%s: the encoder is not nvenc or x264", stream, label)
			}
			video.Encoder = f[3]
		}
		return stream, label, video, nil
	default:
		return "", "", video, fmt.Errorf("-rung %s_%s: %s", stream, label, malformed)
	}
}

// parseAudio parses an -audio value, name=copy, name=aac or name=aac:kbps.
func parseAudio(v string) (stream string, audio transcode.Audio, err error) {
	const malformed = "malformed -audio, want name=copy or name=aac[:kbps]"
	stream, spec, ok := strings.Cut(v, "=")
	if !ok || !validName(stream) {
		return "", audio, errors.New(malformed)
	}
	switch codec, kbps, hasRate := strings.Cut(spec, ":"); {
	case spec == "copy":
		return stream, transcode.Audio{Copy: true}, nil
	case codec == "aac" && !hasRate:
		return stream, transcode.Audio{}, nil
	case codec == "aac":
		n, err := strconv.Atoi(kbps)
		if err != nil || n <= 0 {
			return "", audio, fmt.Errorf("-audio for stream %s: kbps must be a positive integer", stream)
		}
		return stream, transcode.Audio{BitrateKbps: n}, nil
	default:
		return "", audio, fmt.Errorf("-audio for stream %s: %s", stream, malformed)
	}
}

// pictureOpts are the -watermark and -thumbnail settings by stream.
type pictureOpts struct {
	watermarks map[string]picture.Watermark
	thumbnails map[string]picture.Thumbnail
}

// parseLadders builds one transcoder per stream with -rung values, and
// adds each rendition to byName as the stream <name>_<label>. A stream's
// watermark and, when its ladder needs a child, its thumbnail go to its
// transcoder.
func parseLadders(cfg *config, byName map[string]*source, binary string, rungs, audios []string, pic pictureOpts, log *slog.Logger) error {
	ladders := map[string][]transcode.Rendition{}
	var order []string
	for _, v := range rungs {
		stream, label, video, err := parseRung(v)
		if err != nil {
			return err
		}
		if !slices.Contains(cfg.sources, byName[stream]) {
			return fmt.Errorf("-rung: unknown stream %s", stream)
		}
		name := stream + "_" + label
		if byName[name] != nil {
			return fmt.Errorf("-rung: rendition %s: the name is already a stream", name)
		}
		if _, ok := ladders[stream]; !ok {
			order = append(order, stream)
		}
		ladders[stream] = append(ladders[stream], transcode.Rendition{Name: name, Video: video})
		byName[name] = &source{name: name, from: stream} // reserved; completed below
	}
	audio := map[string]transcode.Audio{}
	for _, v := range audios {
		stream, a, err := parseAudio(v)
		if err != nil {
			return err
		}
		if _, ok := ladders[stream]; !ok {
			return fmt.Errorf("-audio: stream %s has no -rung", stream)
		}
		if _, ok := audio[stream]; ok {
			return fmt.Errorf("-audio: stream %s given twice", stream)
		}
		audio[stream] = a
	}
	for stream := range pic.watermarks {
		if _, ok := ladders[stream]; !ok {
			return fmt.Errorf("-watermark: stream %s has no -rung", stream)
		}
	}
	for _, stream := range order {
		encodes := !audio[stream].Copy
		for _, r := range ladders[stream] {
			encodes = encodes || !r.Video.Copy
		}
		abrName := stream + "_" + abrLabel
		if byName[abrName] != nil {
			return fmt.Errorf("-rung: stream %s: the name %s is already a stream", stream, abrName)
		}
		if encodes && binary == "" {
			return fmt.Errorf("stream %s: encoding needs -ostranscoder", stream)
		}
		opt := transcode.Options{
			Binary: binary, BinaryName: binaryFlag, Renditions: ladders[stream], Audio: audio[stream], Logger: log,
			Presentation: true,
		}
		if w, ok := pic.watermarks[stream]; ok {
			opt.Watermark = &w
		}
		var thumb *picture.Thumbnail
		if th, ok := pic.thumbnails[stream]; ok && encodes {
			thumb = &th
			opt.Thumbnail = thumb
		}
		// The watermark is validated here, in full, and against the ladder.
		tr, err := transcode.New(byName[stream].hub, opt)
		if err != nil {
			return fmt.Errorf("stream %s: %w", stream, err)
		}
		cfg.transcoders = append(cfg.transcoders, &transcoder{stream: stream, tr: tr, thumbnail: thumb})
		for i, h := range tr.Hubs() {
			s := byName[ladders[stream][i].Name]
			s.hub, s.pack = h, live.NewPackager(h, live.Options{})
			cfg.renditions = append(cfg.renditions, s)
		}
		ph := tr.Presentation()
		cfg.presentations = append(cfg.presentations, &source{
			name: stream + "_" + abrLabel, from: stream, hub: ph,
			pack: live.NewPackager(ph, live.Options{ABR: true, Logger: log}),
		})
	}
	return nil
}

// parsePictures parses the -watermark and -thumbnail values. Their streams
// must be sources, not renditions: byName holds only sources here.
func parsePictures(cfg *config, byName map[string]*source, watermarks, thumbnails []string) (pictureOpts, error) {
	pic := pictureOpts{watermarks: map[string]picture.Watermark{}, thumbnails: map[string]picture.Thumbnail{}}
	for _, v := range watermarks {
		stream, w, err := parseWatermark(v, cfg.assets)
		if err != nil {
			return pic, err
		}
		if byName[stream] == nil {
			return pic, fmt.Errorf("-watermark: unknown stream %s", stream)
		}
		if _, ok := pic.watermarks[stream]; ok {
			return pic, fmt.Errorf("-watermark: stream %s given twice", stream)
		}
		pic.watermarks[stream] = w
	}
	for _, v := range thumbnails {
		stream, th, err := parseThumbnail(v)
		if err != nil {
			return pic, err
		}
		if byName[stream] == nil {
			return pic, fmt.Errorf("-thumbnail: unknown stream %s", stream)
		}
		if _, ok := pic.thumbnails[stream]; ok {
			return pic, fmt.Errorf("-thumbnail: stream %s given twice", stream)
		}
		pic.thumbnails[stream] = th
		cfg.thumbs = append(cfg.thumbs, &thumbSrc{stream: stream})
	}
	return pic, nil
}

// parseThumbnailers connects each -thumbnail stream to its shots: the
// shots of its transcoder's child when the ladder has one, else a
// Thumbnailer of its own on the stream's hub, which needs the transcoder
// binary.
func parseThumbnailers(cfg *config, byName map[string]*source, binary string, pic pictureOpts, log *slog.Logger) error {
	for _, ts := range cfg.thumbs {
		var inChild *transcoder
		for _, x := range cfg.transcoders {
			if x.stream == ts.stream && x.thumbnail != nil {
				inChild = x
			}
		}
		if inChild != nil {
			ts.shot = inChild.tr.Shot
			continue
		}
		if binary == "" {
			return fmt.Errorf("stream %s: thumbnails need -ostranscoder", ts.stream)
		}
		n, err := transcode.NewThumbnailer(byName[ts.stream].hub, transcode.ThumbnailerOptions{
			Binary: binary, BinaryName: binaryFlag, Thumbnail: pic.thumbnails[ts.stream], Logger: log,
		})
		if err != nil {
			return fmt.Errorf("stream %s: %w", ts.stream, err)
		}
		ts.nailer, ts.shot = n, n.Shot
	}
	return nil
}

// parseLayout parses a comma-separated list of video and audio.
func parseLayout(v string) ([]media.Kind, error) {
	var out []media.Kind
	for _, f := range strings.Split(v, ",") {
		switch strings.TrimSpace(f) {
		case "video":
			out = append(out, media.KindVideo)
		case "audio":
			out = append(out, media.KindAudio)
		default:
			return nil, errors.New("want video and audio, comma-separated") // the value is not quoted
		}
	}
	return out, nil
}

// withLoop adds loop=1 to a file input: a bare path becomes a file URL.
func withLoop(input string) (string, error) {
	if !strings.Contains(input, "://") {
		abs, err := filepath.Abs(input)
		if err != nil {
			return "", err
		}
		return (&url.URL{Scheme: "file", Path: abs, RawQuery: "loop=1"}).String(), nil
	}
	u, err := url.Parse(input)
	if err != nil || !strings.EqualFold(u.Scheme, "file") || u.Query().Has("loop") {
		return input, nil //nolint:nilerr // ingest.ParseDev reports a malformed URL
	}
	if u.RawQuery != "" {
		u.RawQuery = "loop=1&" + u.RawQuery
	} else {
		u.RawQuery = "loop=1"
	}
	return u.String(), nil
}

// parseArgs parses the command line. On failure it reports on stderr and
// returns a nil config and the exit code; -h prints the usage, exit 0.
//
// No message quotes what the operator typed beyond a stream name or a
// label that validName accepted (no slash), a VOD input's mount name and a
// network input's redacted URL: a flag's value, an argument or a file input
// may be a host path.
func parseArgs(args []string, stderr io.Writer) (*config, int) {
	fs := cliflag.NewFlagSet("osdev")
	listen := fs.String("listen", ":8080", "address to listen on")
	loop := fs.Bool("loop", false, "replay each file at its end")
	layoutFlag := fs.String("layout", "video,audio", "track layout of every stream: video and audio, comma-separated")
	rtmpPlay := fs.String("rtmp-play", "", "serve every stream to RTMP players on this address (host:port)")
	rtmpPlayApp := fs.String("rtmp-play-app", "live", "the app of RTMP play URLs: rtmp://host:port/<app>/<name>")
	rtspPlay := fs.String("rtsp-play", "", "serve every stream to RTSP players on this address (host:port)")
	rtspPlayApp := fs.String("rtsp-play-app", "live", "the app of RTSP play URLs: rtsp://host:port/<app>/<name>")
	rtspUDP := fs.Bool("rtsp-udp", false, "also serve RTSP players over UDP, from one RTP/RTCP port pair on the -rtsp-play host")
	srtPlay := fs.String("srt-play", "", "serve every stream to SRT receivers on this UDP address (host:port)")
	srtPlayApp := fs.String("srt-play-app", "live", "the app of SRT stream IDs: <app>/<name> or #!::r=<app>/<name>")
	srtLatency := fs.Duration("srt-latency", 120*time.Millisecond, "the SRT latency of -srt-play")
	var streams, pushes streamFlags
	fs.Var(&streams, "stream", "name=URL (or name=path.ts) to serve; repeat a name to add a lower-priority input")
	fs.Var(&pushes, "rtmp-push", "name=rtmp://host/app/key: push stream name to an RTMP server; repeatable")
	ostx := fs.String("ostranscoder", "", "path of the transcoder, cmd/ostranscoder: needed to encode a -rung or aac -audio")
	var rungs, audios streamFlags
	fs.Var(&rungs, "rung", "name=label:height:kbps (encode) or name=label:copy: a rendition of stream name, served as <name>_<label>; repeatable")
	fs.Var(&audios, "audio", "name=copy or name=aac[:kbps]: the audio of stream name's renditions (default aac, 128 kbps)")
	assets := fs.String("assets", "", "directory of the images that -watermark image=NAME reads")
	var watermarks, thumbnails streamFlags
	fs.Var(&watermarks, "watermark", "name=KEY=VALUE[,KEY=VALUE...]: draw a watermark on every encoded picture of stream name's ladder; keys pos, opacity, size, tz, image, text (last)")
	fs.Var(&thumbnails, "thumbnail", "name=SECONDS[:HEIGHT[:QUALITY]]: a preview JPEG of stream name every SECONDS, at /live/<name>/thumbnail.jpg")
	if err := cliflag.Parse(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stderr, usageText)
			return nil, 0
		}
		_, _ = fmt.Fprintf(stderr, "osdev: %v\n", err)
		return nil, 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "osdev: unexpected argument")
		return nil, 2
	}
	layout, err := parseLayout(*layoutFlag)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "osdev: -layout: %v\n", err)
		return nil, 2
	}
	if len(streams) == 0 {
		_, _ = fmt.Fprintln(stderr, "osdev: at least one -stream name=URL is required")
		_, _ = io.WriteString(stderr, usageText)
		return nil, 2
	}
	app, _ := rtmp.NormalizePath(*rtmpPlayApp, "")
	if *rtmpPlay != "" {
		if _, err := rtmpsrv.AddrKey(*rtmpPlay); err != nil {
			_, _ = fmt.Fprintf(stderr, "osdev: -rtmp-play: %v\n", errHostPort)
			return nil, 2
		}
		if app == "" {
			_, _ = fmt.Fprintln(stderr, "osdev: -rtmp-play-app: empty app")
			return nil, 2
		}
	}
	rtspApp := strings.Trim(*rtspPlayApp, "/")
	if *rtspPlay != "" {
		if err := checkHostPort(*rtspPlay); err != nil {
			_, _ = fmt.Fprintf(stderr, "osdev: -rtsp-play: %v\n", err)
			return nil, 2
		}
		if rtspApp == "" {
			_, _ = fmt.Fprintln(stderr, "osdev: -rtsp-play-app: empty app")
			return nil, 2
		}
	} else if *rtspUDP {
		_, _ = fmt.Fprintln(stderr, "osdev: -rtsp-udp needs -rtsp-play")
		return nil, 2
	}
	srtApp := strings.Trim(*srtPlayApp, "/")
	if *srtPlay != "" {
		if err := checkHostPort(*srtPlay); err != nil {
			_, _ = fmt.Fprintf(stderr, "osdev: -srt-play: %v\n", err)
			return nil, 2
		}
		if srtApp == "" {
			_, _ = fmt.Fprintln(stderr, "osdev: -srt-play-app: empty app")
			return nil, 2
		}
		if *srtLatency <= 0 || *srtLatency > maxSRTLatency {
			_, _ = fmt.Fprintf(stderr, "osdev: -srt-latency: %v out of range (0, %v]\n", *srtLatency, maxSRTLatency)
			return nil, 2
		}
	}
	cfg := &config{
		listen: *listen, layout: layout, rtmpPlay: *rtmpPlay, rtmpPlayApp: app,
		rtspPlay: *rtspPlay, rtspPlayApp: rtspApp, rtspUDP: *rtspUDP,
		srtPlay: *srtPlay, srtPlayApp: srtApp, srtLatency: *srtLatency,
	}
	byName := map[string]*source{}
	for i, s := range streams {
		name, input, ok := strings.Cut(s, "=")
		if !ok || input == "" || !validName(name) {
			_, _ = fmt.Fprintf(stderr, "osdev: malformed -stream (number %d), want name=URL\n", i+1)
			return nil, 2
		}
		if *loop {
			var err error
			if input, err = withLoop(input); err != nil {
				_, _ = fmt.Fprintf(stderr, "osdev: stream %s: %s\n", name, errText(err, []string{s[len(name)+1:]}))
				return nil, 2
			}
		}
		if _, err := ingest.ParseDev(input); err != nil {
			_, _ = fmt.Fprintf(stderr, "osdev: stream %s: %s\n", name, refusedText(err, []string{input, s[len(name)+1:]}))
			return nil, 2
		}
		// osdev has no VOD mount, so a VOD input could never open; what
		// follows its scheme is most often a host path written without its
		// leading slash (fiel://tmp/x.ts). It is named by its scheme, a
		// mount name (no slash), never shown.
		if mount, _, ok := ingest.VODRef(input); ok {
			_, _ = fmt.Fprintf(stderr, "osdev: stream %s: the %s:// input is a VOD input: osdev has no VOD mount\n", name, mount)
			return nil, 2
		}
		src := byName[name]
		if src == nil {
			h := hub.New(hub.Options{})
			src = &source{name: name, hub: h, pack: live.NewPackager(h, live.Options{})}
			byName[name] = src
			cfg.sources = append(cfg.sources, src)
		}
		src.inputs = append(src.inputs, input)
	}
	if err := checkSRTPlayAddr(cfg); err != nil {
		_, _ = fmt.Fprintf(stderr, "osdev: -srt-play: %v\n", err)
		return nil, 2
	}
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	cfg.assets = *assets
	pic, err := parsePictures(cfg, byName, watermarks, thumbnails)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "osdev: %v\n", err)
		return nil, 2
	}
	if err := parseLadders(cfg, byName, *ostx, rungs, audios, pic, log); err != nil {
		_, _ = fmt.Fprintf(stderr, "osdev: %v\n", err)
		return nil, 2
	}
	if err := parseThumbnailers(cfg, byName, *ostx, pic, log); err != nil {
		_, _ = fmt.Fprintf(stderr, "osdev: %v\n", err)
		return nil, 2
	}
	renditionOf := map[string]string{}
	for _, r := range cfg.renditions {
		renditionOf[r.name] = r.from
	}
	if err := checkCopyCycles(cfg.sources, renditionOf); err != nil {
		_, _ = fmt.Fprintf(stderr, "osdev: %v\n", err)
		return nil, 2
	}
	for _, v := range pushes {
		// The value holds a stream key: it is never echoed.
		name, target, ok := strings.Cut(v, "=")
		if !ok || target == "" || !validName(name) {
			_, _ = fmt.Fprintln(stderr, "osdev: malformed -rtmp-push, want name=rtmp://host/app/key")
			return nil, 2
		}
		src := byName[name]
		if src == nil {
			_, _ = fmt.Fprintf(stderr, "osdev: -rtmp-push: unknown stream %s\n", name)
			return nil, 2
		}
		p, err := rtmppush.New(src.hub, target, rtmppush.Options{})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "osdev: -rtmp-push for stream %s: %v\n", name, err)
			return nil, 2
		}
		cfg.pushes = append(cfg.pushes, &push{stream: name, pusher: p})
	}
	return cfg, 0
}

// errHostPort is the refusal of a play address, which it does not quote.
var errHostPort = errors.New("want host:port with a port from 1 to 65535")

// checkHostPort accepts host:port with a port from 1 to 65535.
func checkHostPort(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errHostPort
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return errHostPort
	}
	return nil
}

// srtHostKey normalises an SRT host for comparison: an unspecified host
// (empty, 0.0.0.0 or ::) is "", an IP is in canonical form (an IPv4-mapped
// address unmapped), and a name is lower-cased.
func srtHostKey(host string) string {
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if ip.IsUnspecified() {
			return ""
		}
		return ip.String()
	}
	return strings.ToLower(host)
}

// srtAddrsCollide reports whether two SRT listen addresses overlap: the
// same port, and the same host or either host unspecified. The second one
// bound would fail (address already in use); it is refused before anything
// starts instead.
func srtAddrsCollide(hostA, portA, hostB, portB string) bool {
	pa, errA := strconv.Atoi(portA)
	pb, errB := strconv.Atoi(portB)
	if errA != nil || errB != nil || pa != pb {
		return false
	}
	a, b := srtHostKey(hostA), srtHostKey(hostB)
	return a == b || a == "" || b == ""
}

// checkSRTPlayAddr refuses an -srt-play address that overlaps the address
// of an SRT listen input (srtAddrsCollide). Neither the address nor the
// input URL, which may hold a passphrase, is echoed.
func checkSRTPlayAddr(cfg *config) error {
	if cfg.srtPlay == "" {
		return nil
	}
	host, port, _ := net.SplitHostPort(cfg.srtPlay) // checked by checkHostPort
	for _, s := range cfg.sources {
		for _, in := range s.inputs {
			u, err := url.Parse(in)
			if err != nil || !strings.EqualFold(u.Scheme, "srt") {
				continue
			}
			if spec, err := ingest.ParseDev(in); err != nil || !spec.Passive {
				continue
			}
			if srtAddrsCollide(host, port, u.Hostname(), u.Port()) {
				return fmt.Errorf("the address overlaps the address of an SRT listen input of stream %s", s.name)
			}
		}
	}
	return nil
}

// startSRT serves every stream to SRT receivers on cfg.srtPlay. It returns
// once the listener is bound; stop closes the server and waits for it.
// Serve errors after that go to stderr.
func startSRT(cfg *config, lookup func(string) (*hub.Hub, bool), stderr io.Writer) (stop func(), err error) {
	srv := srtout.New(lookup, srtout.Options{App: cfg.srtPlayApp, Latency: cfg.srtLatency})
	if err := srv.Listen(cfg.srtPlay); err != nil {
		return nil, err
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := srv.Serve(); err != nil && !errors.Is(err, srtout.ErrServerClosed) {
			_, _ = fmt.Fprintf(stderr, "osdev: -srt-play: %s\n", netText("serving failed", err))
		}
	})
	return func() {
		_ = srv.Close()
		wg.Wait()
	}, nil
}

// startRTSP serves every stream to RTSP players on cfg.rtspPlay. It returns
// once the listener (and, with -rtsp-udp, the UDP pair) is bound; stop
// closes the server and waits for it. Serve errors after that go to stderr.
func startRTSP(ctx context.Context, cfg *config, lookup func(string) (*hub.Hub, bool), stderr io.Writer) (stop func(), err error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.rtspPlay)
	if err != nil {
		return nil, err
	}
	var opt rtspplay.Options
	opt.App = cfg.rtspPlayApp
	if cfg.rtspUDP {
		host, _, _ := net.SplitHostPort(cfg.rtspPlay)
		if host == "" {
			// Every interface. Go binds the unspecified 0.0.0.0 as a
			// dual-stack [::] socket where the system allows it, so the
			// pair then serves IPv4 and IPv6 players; on a host without
			// IPv6 (or with IPv4-mapped addresses disabled) it binds IPv4
			// only.
			host = "0.0.0.0"
		}
		opt.Server.UDPHost = host
	}
	srv := rtspplay.New(lookup, opt)
	served := make(chan error, 1)
	//nolint:contextcheck // the server lives until stop, not with ctx
	go func() { served <- srv.Serve(ln) }()
	if cfg.rtspUDP {
		// Serve binds the pair before it accepts; wait for it so that a
		// bind failure is a startup error.
		for srv.UDPPorts()[0] == 0 {
			select {
			case err := <-served:
				_ = ln.Close()
				return nil, err
			case <-time.After(time.Millisecond):
			}
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := <-served; err != nil && !errors.Is(err, rtsp.ErrServerClosed) {
			_, _ = fmt.Fprintf(stderr, "osdev: -rtsp-play: %s\n", netText("serving failed", err))
		}
	})
	return func() {
		_ = srv.Close()
		wg.Wait()
	}, nil
}

// fileInputText is how osdev names a file input: never by its path.
const fileInputText = "a file input"

// isFileInput reports whether in reads a local file, or may be a path: a
// bare path, a file: URL (ParseDev's forms), a text whose "://" url.Parse
// finds no scheme before, and one url.Parse refuses whose text before "://"
// is no scheme.
func isFileInput(in string) bool {
	i := strings.Index(in, "://")
	if i < 0 {
		return true
	}
	u, err := url.Parse(in)
	if err != nil {
		return !isScheme(in[:i])
	}
	return u.Scheme == "" || strings.EqualFold(u.Scheme, "file")
}

// isScheme reports whether s has a URL scheme's syntax (RFC 3986): a letter,
// then letters, digits, '+', '-' and '.'.
func isScheme(s string) bool {
	for i, c := range s {
		letter := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
		other := '0' <= c && c <= '9' || c == '+' || c == '-' || c == '.'
		if !letter && (i == 0 || !other) {
			return false
		}
	}
	return s != ""
}

// inputText names an input as osdev prints it: a file input generically,
// any other input by its redacted URL.
func inputText(in string) string {
	if isFileInput(in) {
		return fileInputText
	}
	return ingest.Redact(in)
}

// errText is err's text as osdev prints it: each path an os or exec error
// of its tree carries reads "a file", and each form of a file input of
// inputs (as given, as its file URL's path, absolute, redacted) reads "a
// file input".
func errText(err error, inputs []string) string {
	return fileInputsText(logging.ReplacePaths(err.Error(), logging.PathsOf(err), "a file"), inputs)
}

// fileInputsText is text with each form of a file input of inputs (as
// given, as its file URL's path, absolute, redacted) reading "a file
// input".
func fileInputsText(text string, inputs []string) string {
	var forms []string
	for _, in := range inputs {
		if !isFileInput(in) {
			continue
		}
		forms = append(forms, in, ingest.Redact(in))
		path := in
		if u, err := url.Parse(in); err == nil && u.Scheme != "" {
			path = u.Path
			forms = append(forms, u.EscapedPath())
		}
		forms = append(forms, path)
		if abs, err := filepath.Abs(path); err == nil {
			forms = append(forms, abs)
		}
	}
	return logging.ReplacePaths(text, longestFirst(forms), fileInputText)
}

// stoppedLine is the line osdev prints when stream s stops on err: no
// file input and no path an os error carries is shown.
func stoppedLine(s *source, err error) string {
	return fmt.Sprintf("osdev: stream %s stopped: %s\n", s.name, errText(err, s.inputs))
}

// binaryFlag is the flag that names the transcoder child's binary: osdev's
// messages and logs call the binary by it, never by its path.
const binaryFlag = "-ostranscoder"

// childStoppedLine is the line osdev prints when a stream's transcoder or
// thumbnailer (what) stops on err: the child's binary reads
// "-ostranscoder", the flag that names it, never its path.
func childStoppedLine(stream, what string, err error) string {
	return fmt.Sprintf("osdev: stream %s: %s stopped: %s\n", stream, what, logging.HidePaths(err, binaryFlag))
}

// refusedText is the text of err, ParseDev's refusal of an input whose
// forms are inputs (as -loop rewrote it, as typed): errText's, with each
// value of the input's host and query that err quotes reading "…", and an
// input that is no file input named by its scheme ("the srt:// input") in
// any form. A refused input is never shown, as it may hold a path where a
// URL holds a host or a path (srt:///tmp/x, fiel:///tmp/x).
func refusedText(err error, inputs []string) string {
	var quoted, forms []string
	for _, in := range inputs {
		forms = append(forms, in, ingest.Redact(in))
		u, err := url.Parse(in)
		if err != nil {
			continue
		}
		values := []string{u.Host}
		for _, vs := range u.Query() {
			values = append(values, vs...)
		}
		for _, v := range values {
			if v != "" {
				quoted = append(quoted, strconv.Quote(v))
			}
		}
	}
	text := logging.ReplacePaths(err.Error(), logging.PathsOf(err), "a file")
	text = fileInputsText(logging.ReplacePaths(text, longestFirst(quoted), `"…"`), inputs)
	if isFileInput(inputs[0]) {
		return text // errText named every form "a file input"
	}
	scheme, _, _ := strings.Cut(inputs[0], ":")
	return logging.ReplacePaths(text, longestFirst(forms), "the "+strings.ToLower(scheme)+":// input")
}

// longestFirst returns forms longest first (one form may hold another),
// without repeats and without a form of one byte, which names no directory
// and whose replacement would rewrite the text.
func longestFirst(forms []string) []string {
	forms = slices.DeleteFunc(forms, func(f string) bool { return len(f) <= 1 })
	slices.SortFunc(forms, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) })
	return slices.Compact(forms)
}

// netText is what of a listener's failure osdev prints: the system's error
// number when there is one, never the address, which the operator typed
// and may be anything.
func netText(what string, err error) string {
	var errno syscall.Errno
	var dns *net.DNSError
	var addr *net.AddrError
	switch {
	case errors.As(err, &errno):
		return what + " (" + errno.Error() + ")"
	case errors.As(err, &dns):
		return what + " (the host name did not resolve)"
	case errors.As(err, &addr):
		return what + " (the address is not valid)"
	default:
		return what
	}
}

// validName reports whether name can name a stream.
func validName(name string) bool {
	return name != "" && !strings.ContainsAny(name, "/?#% ") && name != "." && name != ".."
}

// copyTarget returns the stream a copy:// input reads.
func copyTarget(input string) (string, bool) {
	u, err := url.Parse(input)
	if err != nil || !strings.EqualFold(u.Scheme, "copy") {
		return "", false
	}
	return u.Host, true
}

// checkCopyCycles rejects a copy:// input that reads its own stream, directly
// or through other streams or renditions: such a stream would re-ingest its
// own output. renditionOf maps each rendition stream to the stream it is
// transcoded from, which it reads.
func checkCopyCycles(srcs []*source, renditionOf map[string]string) error {
	reads := map[string][]string{} // stream → the streams it reads
	names := make([]string, 0, len(srcs)+len(renditionOf))
	for _, s := range srcs {
		names = append(names, s.name)
		for _, in := range s.inputs {
			if t, ok := copyTarget(in); ok {
				reads[s.name] = append(reads[s.name], t)
			}
		}
	}
	for r, from := range renditionOf {
		names = append(names, r)
		reads[r] = []string{from}
	}
	slices.Sort(names[len(srcs):]) // renditions in a stable order
	known := map[string]bool{}
	for _, n := range names {
		known[n] = true
	}
	const (
		visiting = 1
		done     = 2
	)
	state := map[string]int{}
	var visit func(name string, path []string) error
	visit = func(name string, path []string) error {
		state[name] = visiting
		path = append(path, name)
		for _, t := range reads[name] {
			if !known[t] {
				continue
			}
			switch state[t] {
			case visiting:
				if t == name {
					return fmt.Errorf("stream %s: copy://%s reads its own stream", name, t)
				}
				return fmt.Errorf("copy:// cycle between streams: %s -> %s", strings.Join(path, " -> "), t)
			case 0:
				if err := visit(t, path); err != nil {
					return err
				}
			}
		}
		state[name] = done
		return nil
	}
	for _, n := range names {
		if state[n] == 0 {
			if err := visit(n, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// rtmpListenKey returns the listener key and the publish path of an RTMP
// listen input; ok is false for any other input.
func rtmpListenKey(input string) (addr, path string, ok bool) {
	u, err := url.Parse(input)
	if err != nil || !strings.EqualFold(u.Scheme, "rtmp") {
		return "", "", false
	}
	if mode := u.Query().Get("mode"); mode != "listen" && mode != "listener" {
		return "", "", false
	}
	port := u.Port()
	if port == "" {
		port = "1935"
	}
	addr, err = rtmpsrv.AddrKey(net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return "", "", false
	}
	path, _ = rtmp.NormalizePath(u.Path, "")
	return addr, path, true
}

// warnPublishPaths reports each stream whose RTMP play path is a publish
// path of an RTMP listen input on the play listener: the registry never
// plays a publish path, so that stream cannot be played over RTMP. The
// warning prints the play path, which in this case equals that publish
// path: it is <app>/<stream name>, built from the public stream name, so the
// operator already chose to make it public. No other publish path is
// printed.
func warnPublishPaths(w io.Writer, cfg *config) {
	if cfg.rtmpPlay == "" {
		return
	}
	playAddr, err := rtmpsrv.AddrKey(cfg.rtmpPlay)
	if err != nil {
		return
	}
	publish := map[string]bool{}
	for _, s := range cfg.sources {
		for _, in := range s.inputs {
			if addr, path, ok := rtmpListenKey(in); ok && addr == playAddr {
				publish[path] = true
			}
		}
	}
	for _, s := range cfg.sources {
		if path, _ := rtmp.NormalizePath(cfg.rtmpPlayApp, s.name); publish[path] {
			_, _ = fmt.Fprintf(w, "osdev: warning: stream %s cannot be played over RTMP: its play path %s is a publish path on the -rtmp-play listener; publish under another key\n",
				s.name, path)
		}
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	stderr = &lockedWriter{w: stderr}
	cfg, code := parseArgs(args, stderr)
	if cfg == nil {
		return code
	}
	warnPublishPaths(stderr, cfg)
	order := cfg.sources
	// every stream: the inputs' then the renditions'
	all := slices.Concat(order, cfg.renditions)
	srcs := map[string]*source{}
	for _, s := range all {
		srcs[s.name] = s
	}
	// The presentations are served over HLS and DASH only: packLookup finds
	// them, no other lookup does.
	pres := map[string]*source{}
	for _, s := range cfg.presentations {
		pres[s.name] = s
	}
	hubLookup := func(n string) (*hub.Hub, bool) {
		if s := srcs[n]; s != nil {
			return s.hub, true
		}
		return nil, false
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.listen)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "osdev: -listen: %s\n", netText("cannot listen", err))
		return 2
	}
	unregisterPlay := func() {}
	if cfg.rtmpPlay != "" {
		players := rtmpplay.New(hubLookup, rtmpplay.Options{})
		//nolint:contextcheck // the shared listener lives until unregisterPlay, not with ctx
		unregisterPlay, err = rtmpsrv.Default.RegisterPlay(cfg.rtmpPlay, cfg.rtmpPlayApp, players, rtmp.Config{}, rtmpsrv.Policy{})
		if err != nil {
			_ = ln.Close()
			_, _ = fmt.Fprintf(stderr, "osdev: -rtmp-play: %s\n", netText("cannot listen", err))
			return 2
		}
	}
	defer unregisterPlay() // idempotent; shutdown calls it first
	stopRTSP := func() {}
	if cfg.rtspPlay != "" {
		stopRTSP, err = startRTSP(ctx, cfg, hubLookup, stderr)
		if err != nil {
			unregisterPlay()
			_ = ln.Close()
			_, _ = fmt.Fprintf(stderr, "osdev: -rtsp-play: %s\n", netText("cannot listen", err))
			return 2
		}
	}
	defer func() { stopRTSP() }() // idempotent; shutdown calls it first
	stopSRT := func() {}
	if cfg.srtPlay != "" {
		//nolint:contextcheck // the server lives until stopSRT, not with ctx
		stopSRT, err = startSRT(cfg, hubLookup, stderr)
		if err != nil {
			stopRTSP()
			unregisterPlay()
			_ = ln.Close()
			_, _ = fmt.Fprintf(stderr, "osdev: -srt-play: %s\n", netText("cannot listen", err))
			return 2
		}
	}
	defer func() { stopSRT() }() // idempotent; shutdown calls it first
	addr := ln.Addr().String()
	_, _ = fmt.Fprintf(stdout, "listening on %s\n", addr)
	base := "http://" + addr
	if tcp, ok := ln.Addr().(*net.TCPAddr); ok && tcp.IP.IsUnspecified() {
		base = fmt.Sprintf("http://127.0.0.1:%d", tcp.Port)
	}
	for _, s := range all {
		for _, p := range []string{"hls/index.m3u8", "cmaf/master.m3u8", "cmaf/index.mpd", "stream.ts"} {
			_, _ = fmt.Fprintf(stdout, "%s/live/%s/%s\n", base, s.name, p)
		}
	}
	for _, s := range cfg.presentations {
		for _, p := range []string{"hls/index.m3u8", "cmaf/master.m3u8", "cmaf/index.mpd"} {
			_, _ = fmt.Fprintf(stdout, "%s/live/%s/%s\n", base, s.name, p)
		}
	}
	thumbs := map[string]*thumbSrc{}
	for _, ts := range cfg.thumbs {
		thumbs[ts.stream] = ts
		_, _ = fmt.Fprintf(stdout, "%s/live/%s/thumbnail.jpg\n", base, ts.stream)
	}
	if cfg.rtmpPlay != "" {
		host, port, _ := net.SplitHostPort(cfg.rtmpPlay)
		if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
			host = "127.0.0.1"
		}
		for _, s := range all {
			_, _ = fmt.Fprintf(stdout, "rtmp://%s/%s/%s\n", net.JoinHostPort(host, port), cfg.rtmpPlayApp, s.name)
		}
	}
	if cfg.rtspPlay != "" {
		host, port, _ := net.SplitHostPort(cfg.rtspPlay)
		if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
			host = "127.0.0.1"
		}
		for _, s := range all {
			_, _ = fmt.Fprintf(stdout, "rtsp://%s/%s/%s\n", net.JoinHostPort(host, port), cfg.rtspPlayApp, s.name)
		}
	}
	if cfg.srtPlay != "" {
		host, port, _ := net.SplitHostPort(cfg.srtPlay)
		if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
			host = "127.0.0.1"
		}
		for _, s := range all {
			_, _ = fmt.Fprintf(stdout, "srt://%s?streamid=%s/%s\n", net.JoinHostPort(host, port), cfg.srtPlayApp, s.name)
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg     sync.WaitGroup
		failed atomic.Int32
	)
	for _, s := range order {
		sub := s.hub.Subscribe(s.name, subQueue)
		// A stream of one file input stops at its failure; any other input
		// is retried, and its failures are reported.
		spec, _ := ingest.ParseDev(s.inputs[0])
		stopOnFail := len(s.inputs) == 1 && !spec.Live && !spec.Passive
		sctx, scancel := context.WithCancel(ctx)
		var failure error // set from the Run goroutine, read after Run
		env := ingest.Env{Lookup: hubLookup}
		s.pipe = pipeline.New(s.hub, pipeline.Options{
			Inputs: s.inputs,
			Env:    env,
			Parse:  ingest.ParseDev,
			OpenInput: func(ctx context.Context, in ingest.Input) (ingest.Reader, error) {
				return ingest.OpenDev(ctx, in, env)
			},
			Layout:   cfg.layout,
			EndOnEOF: true,
			OnEvent: func(ev pipeline.Event) {
				if ev.Kind != pipeline.EventFailed {
					return
				}
				if stopOnFail {
					if failure == nil {
						failure = ev.Err
						scancel()
					}
					return
				}
				_, _ = fmt.Fprintf(stderr, "osdev: stream %s: input %d %s failed: %s\n",
					s.name, ev.Input, inputText(s.inputs[ev.Input]), errText(ev.Err, s.inputs))
			},
		})
		wg.Add(2)
		go func() {
			defer wg.Done()
			s.pack.Run(ctx, sub)
		}()
		go func() {
			defer wg.Done()
			defer scancel()
			err := s.pipe.Run(sctx)
			if ctx.Err() != nil {
				return // shutting down: run closes the hubs
			}
			if failure != nil {
				err = failure
			}
			// The stream is over: closing the hub ends it in the packager.
			s.hub.Close()
			if err == nil {
				_, _ = fmt.Fprintf(stderr, "osdev: stream %s: source ended\n", s.name)
				return
			}
			_, _ = io.WriteString(stderr, stoppedLine(s, err))
			if int(failed.Add(1)) == len(order) {
				_, _ = fmt.Fprintln(stderr, "osdev: every stream failed")
				cancel()
			}
		}()
	}

	// The transcoders start after their sources, and close their rendition
	// hubs when they return.
	var twg sync.WaitGroup
	var transcodeFailed atomic.Bool
	for _, s := range cfg.renditions {
		sub := s.hub.Subscribe(s.name, subQueue)
		wg.Go(func() { s.pack.Run(ctx, sub) })
	}
	// A presentation's subscription holds a frame queue per rendition and
	// its own.
	for i, s := range cfg.presentations {
		sub := s.hub.Subscribe(s.name, subQueue*(len(cfg.transcoders[i].tr.Hubs())+1))
		wg.Go(func() { s.pack.Run(ctx, sub) })
	}
	for _, x := range cfg.transcoders {
		twg.Go(func() {
			err := x.tr.Run(ctx)
			switch {
			case ctx.Err() != nil:
			case err == nil:
				_, _ = fmt.Fprintf(stderr, "osdev: stream %s: renditions ended with the stream\n", x.stream)
			default:
				transcodeFailed.Store(true)
				_, _ = io.WriteString(stderr, childStoppedLine(x.stream, "transcoder", err))
			}
		})
	}

	for _, ts := range cfg.thumbs {
		if ts.nailer == nil {
			continue
		}
		twg.Go(func() {
			// Run returns ctx.Err() when ctx ends (Ctrl-C), as the
			// transcoder's does: a normal end, like the hub closing.
			err := ts.nailer.Run(ctx)
			if err != nil && ctx.Err() == nil {
				transcodeFailed.Store(true)
				_, _ = io.WriteString(stderr, childStoppedLine(ts.stream, "thumbnailer", err))
			}
		})
	}

	for _, p := range cfg.pushes {
		_, _ = fmt.Fprintf(stderr, "osdev: stream %s: pushing to %s\n", p.stream, p.pusher)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if p.pusher.Run(ctx) == nil {
				_, _ = fmt.Fprintf(stderr, "osdev: stream %s: push to %s ended with the stream\n", p.stream, p.pusher)
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(reportInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				report(stderr, slices.Concat(all, cfg.presentations), false)
				for _, x := range cfg.transcoders {
					x.report(stderr)
				}
				for _, ts := range cfg.thumbs {
					ts.report(stderr)
				}
				for _, p := range cfg.pushes {
					p.report(stderr)
				}
			}
		}
	}()
	packLookup := func(n string) (*live.Packager, bool) {
		if s := srcs[n]; s != nil {
			return s.pack, true
		}
		if s := pres[n]; s != nil {
			return s.pack, true
		}
		return nil, false
	}
	mux := http.NewServeMux()
	mux.Handle("GET /live/{stream}/stream.ts", httpts.Handler(hubLookup, 0))
	mux.Handle("GET /live/{stream}/thumbnail.jpg", thumbHandler(thumbs))
	mux.Handle("/live/", live.Handler(packLookup))
	srv := newServer(mux)

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	code = 0
	select {
	case <-ctx.Done():
	case err := <-errc:
		_, _ = fmt.Fprintf(stderr, "osdev: -listen: %s\n", netText("serving failed", err))
		code = 2
	}
	cancel()
	for _, s := range order {
		s.hub.Close()
	}
	twg.Wait()       // the transcoders closed their rendition hubs
	unregisterPlay() // the players got end of stream; this waits for them
	stopRTSP()       // the RTSP players got their BYEs; this waits for them
	stopSRT()        // ends the SRT receivers and waits for them
	sd, done := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer done()
	if err := srv.Shutdown(sd); err != nil {
		_ = srv.Close()
	}
	wg.Wait()
	report(stderr, slices.Concat(all, cfg.presentations), true)
	for _, x := range cfg.transcoders {
		x.report(stderr)
	}
	for _, ts := range cfg.thumbs {
		ts.report(stderr)
	}
	for _, p := range cfg.pushes {
		p.report(stderr)
	}
	if code == 0 && (failed.Load() > 0 || transcodeFailed.Load()) {
		code = 1
	}
	return code
}
