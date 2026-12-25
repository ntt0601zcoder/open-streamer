package load

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// ProbeSpan is how much of an output a probe decodes, and so how much of a
// DASH row avdash.Fetch reads beside it.
const ProbeSpan = 20 * time.Second

// DASHSpan is how much of a live DASH output a probe decodes: less than the
// five segments of 2 s that the shortest window of the soak lists. ffmpeg's
// DASH reader plays the window's segments again once it has read the
// manifest a second time, its own muxer's output too, and prints thousands
// of lines for it. It still prints hundreds at times, so what counts of this
// probe is how it ends, and the lines are MeasureDASH's.
const DASHSpan = 8 * time.Second

// FetchLimit is how long that fetch may take. The caller puts it on
// avdash.Fetch's context: past it the measure is an "error".
const FetchLimit = 25 * time.Second

// Probe decodes ProbeSpan of the output at u, DASHSpan of a DASH one, every
// stream and every variant of it, as the container probe-<slot>, slot 0 or
// 1. Its lines on stderr are the output's decode errors. A second output of
// the same run measures the first picture stream against the first sound
// stream, for ReadAV. A DASH manifest (.mpd) has none, for ffmpeg reads a
// live one with holes: its measure and its decode errors are MeasureDASH's.
// A URL in which g finds anything is refused, since a command line shows it.
//
// An RTSP URL is read over TCP, or over UDP with ?transport=udp.
func Probe(p soak.Plan, slot int, u string, g *soak.Guard) (Spec, error) {
	if slot < 0 || slot > 1 {
		return Spec{}, fmt.Errorf("load: probe: no slot %d", slot)
	}
	if err := g.Check([]byte(u)); err != nil {
		return Spec{}, fmt.Errorf("load: probe: the URL: %w", err)
	}
	u, input := rtspInput(u)
	span := ProbeSpan
	if isMPD(u) {
		span = DASHSpan
	}
	input = append(input, "-t", strconv.Itoa(int(span.Seconds())), "-i", u)
	decode := []string{"-map", "0:v", "-map", "0:a?", "-f", "null", "-"}
	if isMPD(u) {
		s := ffmpeg(p, probeName+strconv.Itoa(slot), quiet, input, decode)
		s.CountStderr = true
		return s, nil
	}
	s := ffmpeg(p, probeName+strconv.Itoa(slot), quiet, []string{"-progress", "pipe:1", "-copyts"}, input, decode,
		avsync.Output("0:v:0", "0:a:0?"))
	s.CountStderr, s.KeepStdout = true, true
	return s, nil
}

// isMPD reports whether the path of u names a DASH manifest.
func isMPD(u string) bool {
	path, _, _ := strings.Cut(u, "?")
	return strings.HasSuffix(path, ".mpd")
}

// rtspInput is u without the transport that its query names, which is this
// project's and not ffmpeg's, and ffmpeg's options for it. A URL of another
// scheme is as it was, with none.
func rtspInput(u string) (string, []string) {
	if !strings.HasPrefix(u, "rtsp://") && !strings.HasPrefix(u, "rtsps://") {
		return u, nil
	}
	base, query, _ := strings.Cut(u, "?")
	transport := "tcp"
	var kept []string
	for part := range strings.SplitSeq(query, "&") {
		if v, err := url.ParseQuery(part); err == nil && v.Has("transport") {
			if v.Get("transport") == "udp" {
				transport = "udp"
			}
			continue
		}
		if part != "" {
			kept = append(kept, part)
		}
	}
	if len(kept) > 0 {
		base += "?" + strings.Join(kept, "&")
	}
	return base, []string{"-rtsp_transport", transport}
}
