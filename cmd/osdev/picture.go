package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// parseWatermark parses a -watermark value, name=KEY=VALUE[,KEY=VALUE...],
// with the keys pos, opacity, size, tz, image and text. text must be the
// last key and takes the rest of the value verbatim, commas included. An
// image is an asset name, read from the assets directory.
//
// The errors quote the stream name, a known key and an asset name only once
// checked: no other part of the value, which may be anything (a host path).
func parseWatermark(v, assets string) (stream string, w picture.Watermark, err error) {
	const want = "want name=KEY=VALUE[,KEY=VALUE...] with keys pos, opacity, size, tz, image, text"
	stream, rest, ok := strings.Cut(v, "=")
	if !ok || !validName(stream) || rest == "" {
		return "", w, fmt.Errorf("malformed -watermark, %s", want)
	}
	pre := "-watermark for stream " + stream
	seen := map[string]bool{}
	var asset string
	for rest != "" {
		var kv string
		if strings.HasPrefix(rest, "text=") {
			kv, rest = rest, "" // the rest of the value, commas included
		} else {
			kv, rest, _ = strings.Cut(rest, ",")
		}
		key, val, ok := strings.Cut(kv, "=")
		if !ok {
			return "", w, fmt.Errorf("%s: a setting is not KEY=VALUE", pre)
		}
		if seen[key] {
			return "", w, fmt.Errorf("%s: key %s given twice", pre, key) // a known key: an unknown one fails first
		}
		seen[key] = true
		switch key {
		case "pos":
			if w.Position, ok = positions[val]; !ok {
				return "", w, fmt.Errorf("%s: pos is not tl, tr, bl, br or c", pre)
			}
		case "opacity":
			w.OpacityPct, err = strconv.Atoi(val)
		case "size":
			w.SizePct, err = strconv.Atoi(val)
		case "tz":
			// Checked here, as Validate's message would quote the zone.
			if _, lerr := time.LoadLocation(val); lerr != nil {
				return "", w, fmt.Errorf("%s: tz is not an IANA time zone", pre)
			}
			w.TimeZone = val
		case "image":
			if !picture.ImageName(val) {
				return "", w, fmt.Errorf("%s: image is not an asset name (.png, .jpg or .jpeg, in the -assets directory)", pre)
			}
			asset = val
		case "text":
			w.Text = val
		default:
			return "", w, fmt.Errorf("%s: unknown key (the keys are pos, opacity, size, tz, image, text)", pre)
		}
		if err != nil {
			return "", w, fmt.Errorf("%s: %s must be an integer", pre, key)
		}
	}
	if asset != "" {
		if w.Text != "" {
			return "", w, fmt.Errorf("%s: text and image are exclusive", pre)
		}
		if assets == "" {
			return "", w, fmt.Errorf("%s: image needs -assets", pre)
		}
		// LoadAsset's errors name the asset, never the directory.
		if w.Image, err = picture.LoadAsset(assets, asset); err != nil {
			return "", w, fmt.Errorf("%s: %w", pre, err)
		}
	}
	// Validate's errors quote numbers and a directive's letter, and the
	// zone, which was checked above.
	if err := w.Validate(); err != nil {
		return "", w, fmt.Errorf("%s: %w", pre, err)
	}
	return stream, w, nil
}

var positions = map[string]picture.Position{
	"tl": picture.TopLeft, "tr": picture.TopRight, "bl": picture.BottomLeft, "br": picture.BottomRight, "c": picture.Center,
}

// parseThumbnail parses a -thumbnail value, name=SECONDS[:HEIGHT[:QUALITY]].
// The interval must be at least 1: osdev has no default interval.
func parseThumbnail(v string) (stream string, th picture.Thumbnail, err error) {
	const want = "want name=SECONDS[:HEIGHT[:QUALITY]]"
	stream, spec, ok := strings.Cut(v, "=")
	if !ok || !validName(stream) {
		return "", th, fmt.Errorf("malformed -thumbnail, %s", want)
	}
	pre := "-thumbnail for stream " + stream
	f := strings.Split(spec, ":")
	if len(f) > 3 {
		return "", th, fmt.Errorf("%s: malformed, %s", pre, want)
	}
	n := make([]int, 3)
	for i, s := range f {
		if n[i], err = strconv.Atoi(s); err != nil {
			return "", th, fmt.Errorf("%s: SECONDS, HEIGHT and QUALITY must be integers", pre)
		}
	}
	th = picture.Thumbnail{IntervalSec: n[0], Height: n[1], Quality: n[2]}
	if th.IntervalSec < 1 {
		return "", th, fmt.Errorf("%s: the interval must be at least 1 second", pre)
	}
	if err := th.Validate(); err != nil {
		return "", th, fmt.Errorf("%s: %w", pre, err)
	}
	return stream, th, nil
}

// thumbSrc is the thumbnail source of one stream: its transcoder's child,
// or a Thumbnailer of its own.
type thumbSrc struct {
	stream   string
	shot     func() (picture.Shot, time.Time, bool)
	nailer   *transcode.Thumbnailer // nil when the transcoder's child makes them
	lastLine string                 // the last report line
}

// report writes a Thumbnailer's counters when they differ from the last
// report. A transcoder's are in its own line.
func (t *thumbSrc) report(w io.Writer) {
	if t.nailer == nil {
		return
	}
	st := t.nailer.Stats()
	line := fmt.Sprintf("osdev: stream %s: thumbnailer spawns %d, exits %d, keys sent %d, keys skipped %d, shots %d, failed %d",
		t.stream, st.Spawns, st.Exits, st.KeysSent, st.KeysSkipped, st.Shots, st.Failed)
	if line == t.lastLine {
		return
	}
	t.lastLine = line
	_, _ = fmt.Fprintln(w, line)
}

// thumbHandler serves GET /live/{stream}/thumbnail.jpg for the streams in
// srcs: the latest shot, with its arrival time as Last-Modified and
// "<epoch>-<pts>" as ETag. Any other stream, and a stream before its first
// shot, is a 404.
func thumbHandler(srcs map[string]*thumbSrc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		src := srcs[r.PathValue("stream")]
		if src == nil {
			http.NotFound(w, r)
			return
		}
		shot, at, ok := src.shot()
		if !ok {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "image/jpeg")
		h.Set("Cache-Control", "no-cache")
		h.Set("ETag", fmt.Sprintf(`"%d-%d"`, shot.Epoch, shot.PTS))
		// ServeContent adds Last-Modified and answers If-None-Match with a
		// 304.
		http.ServeContent(w, r, "", at, bytes.NewReader(shot.JPEG))
	})
}
