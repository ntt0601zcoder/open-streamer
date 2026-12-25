package load

import (
	"net/url"
	"path"
	"slices"
	"strconv"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// The marks of every source, a flash and a burst that start together. Both
// times are multiples of 80 ms, so a flash starts on a whole picture at 25
// and at 12.5 a second, and none stands on a keyframe, which come at whole
// even seconds.
const (
	MarkEvery = 4 * time.Second
	MarkFirst = 1200 * time.Millisecond
)

// marks are what the filter of the sources puts in and a measure looks for.
var marks = avsync.Marks{Period: MarkEvery, First: MarkFirst}

// The names of the containers, without Prefix.
const (
	mediaMTXName = "mtx"
	vodName      = "vodfile"
	probeName    = "probe-"
	pubName      = "pub-c"
	ladderHeight = 720
)

// source is a row of the Sources table.
type source struct {
	name string
	// row is the input row of the Rows table that its events carry.
	row string
	// feeds are the streams that read it, sorted.
	feeds  []string
	height int // 0: the plan's SourceHeight
	gop    int // pictures from one keyframe to the next; 0: 50, 2 s
	to     func(p soak.Ports, s soak.Secrets) []string
}

// sourceTable is the Sources table, but for the publishers, the probes and
// the VOD files.
var sourceTable = []source{
	{name: "src-rtmp", row: "in-rtmp", feeds: []string{"s-rtmp"}, to: func(p soak.Ports, _ soak.Secrets) []string {
		return []string{"-f", "flv", "rtmp://" + local(p.RTMPListen) + "/ingest/s-rtmp"}
	}},
	{name: "src-rtmps", row: "in-rtmps", feeds: []string{"s-rtmps"}, to: func(p soak.Ports, _ soak.Secrets) []string {
		return []string{"-f", "flv", "rtmps://" + local(p.RTMPS) + "/ingest/s-rtmps"}
	}},
	{name: "src-mtx", row: "in-rtsp", feeds: []string{"s-hls", "s-rtsp"}, gop: 100, to: func(p soak.Ports, _ soak.Secrets) []string {
		return toMediaMTX(p, "soak-rtsp")
	}},
	{name: "src-fo", row: "in-rtsp", feeds: []string{"s-fo"}, to: func(p soak.Ports, _ soak.Secrets) []string {
		return toMediaMTX(p, "soak-fo")
	}},
	{name: "src-srtc", row: "in-srt-listener", feeds: []string{"s-srtl"}, to: func(p soak.Ports, s soak.Secrets) []string {
		return []string{"-f", "mpegts", "srt://" + local(p.SRTListener) + "?mode=caller&passphrase=" + url.QueryEscape(s.SRTInPassphrase)}
	}},
	{name: "src-srtl", row: "in-srt-caller", feeds: []string{"s-srtc"}, to: func(p soak.Ports, _ soak.Secrets) []string {
		return []string{"-f", "mpegts", "srt://" + local(p.SRTCallerTarget) + "?mode=listener"}
	}},
	{name: "src-udp", row: "in-udp", feeds: []string{"s-udp"}, to: func(p soak.Ports, _ soak.Secrets) []string {
		return []string{"-f", "mpegts", "udp://" + local(p.UDP) + "?pkt_size=1316"}
	}},
	{name: "src-rtp", row: "in-rtp", feeds: []string{"s-rtp"}, to: func(p soak.Ports, _ soak.Secrets) []string {
		return []string{"-f", "rtp_mpegts", "rtp://" + local(p.RTP) + "?rtcpport=" + strconv.Itoa(p.RTPRTCP)}
	}},
	{name: "src-ladder", row: "in-srt-listener", feeds: []string{"abr-sw"}, height: ladderHeight, to: func(p soak.Ports, _ soak.Secrets) []string {
		return []string{"-f", "mpegts", "srt://" + local(p.LadderSRT) + "?mode=caller"}
	}},
}

func local(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }

func toMediaMTX(p soak.Ports, name string) []string {
	return []string{"-f", "rtsp", "-rtsp_transport", "tcp", "rtsp://" + local(p.MTXRTSP) + "/" + name}
}

// quiet begins the arguments of every ffmpeg here.
var quiet = []string{"-nostats", "-loglevel", "error"}

// marked is the lavfi input of a source: a test picture of that height and a
// tone, with the marks in both.
func marked(height int) []string {
	return []string{"-f", "lavfi", "-i", "testsrc2=size=" + strconv.Itoa(height*16/9) + "x" + strconv.Itoa(height) + ":rate=25[v];" +
		"sine=frequency=440:sample_rate=48000[a];" + marks.Filter("v", "a", "out0", "out1")}
}

// coded are the codecs of a source. No keyframe comes but those of gop: a
// flash must not make one, since the length of a segment rests on them.
func coded(height, gop int) []string {
	return []string{
		"-vf", "scale=-2:" + strconv.Itoa(height),
		"-c:v", "libx264", "-preset", "superfast", "-pix_fmt", "yuv420p", "-bf", "2", "-g", strconv.Itoa(gop), "-sc_threshold", "0",
		"-c:a", "aac", "-b:a", "64k", "-ar", "48000",
	}
}

// ffmpeg is a spec that runs ffmpeg, past the image's own wrapper.
func ffmpeg(p soak.Plan, name string, args ...[]string) Spec {
	return Spec{Name: name, Image: p.Images.FFmpeg, Entrypoint: "ffmpeg", Args: slices.Concat(args...)}
}

// pictures are the size of the test picture of a source of that height: 360
// lines, which its scale then changes, or the ladder's own 720.
func pictures(height int) int {
	if height > 360 {
		return ladderHeight
	}
	return 360
}

// Sources are the sources of the active streams of p, detached, in the
// table's order.
func Sources(p soak.Plan, s soak.Secrets) []Spec {
	var out []Spec
	for _, src := range sourceTable {
		if !slices.ContainsFunc(src.feeds, func(st string) bool { return slices.Contains(p.Streams, st) }) {
			continue
		}
		height, gop := src.height, src.gop
		if height == 0 {
			height = p.SourceHeight
		}
		if gop == 0 {
			gop = 50
		}
		spec := ffmpeg(p, src.name, quiet, []string{"-re"}, marked(pictures(height)), coded(height, gop), src.to(p.Ports, s))
		spec.Detach = true
		out = append(out, spec)
	}
	return out
}

// Publisher is the publisher n, 0 to 3, of runtime-churn: it makes the
// runtime stream soakrt-c<n>.
func Publisher(p soak.Plan, n int) Spec {
	c := strconv.Itoa(n)
	return ffmpeg(p, pubName+c, quiet, []string{"-re"}, marked(pictures(p.SourceHeight)), coded(p.SourceHeight, 50),
		[]string{"-f", "flv", "rtmp://" + local(p.Ports.RTMP) + "/soakrt/c" + c})
}

// feeds are the row that the events of a container carry, and the streams
// that it feeds.
func feeds(name string) (row string, streams []string) {
	for _, src := range sourceTable {
		if src.name == name {
			return src.row, slices.Clone(src.feeds)
		}
	}
	if name == mediaMTXName {
		return "in-rtsp", []string{"s-fo", "s-hls", "s-rtsp"}
	}
	if ok, _ := path.Match(pubName+"[0-3]", name); ok {
		return "runtime-churn", []string{"soakrt-" + name[len("pub-"):]}
	}
	return "", nil
}
