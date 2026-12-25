//go:build libav

package native

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/asticode/go-astiav"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// What libavcodec's NVENC wrapper logs in a refused open: codecNotSupported
// for each device without an encoder of the codec, and noCapableDevice, at
// the end, when it took none of the devices.
const (
	codecNotSupported = "Codec not supported"
	noCapableDevice   = "No capable devices found"
)

// deviceCaps is what the process has learned of the GPU: per codec, the
// most B-frames NVENC encodes, known once an open was refused for asking
// more, and whether the cap was logged.
type deviceCaps struct {
	mu     sync.Mutex
	maxB   map[media.Codec]int
	logged map[media.Codec]bool
}

// bFrameCaps are the B-frame maxima of the process's GPU.
var bFrameCaps deviceCaps

// limit returns asked, or codec's maximum when it is known and lower.
func (d *deviceCaps) limit(codec media.Codec, asked int) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if m, ok := d.maxB[codec]; ok {
		return min(asked, m)
	}
	return asked
}

// learn records that the GPU encodes at most m B-frames for codec.
func (d *deviceCaps) learn(codec media.Codec, m int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.maxB == nil {
		d.maxB = map[media.Codec]int{}
	}
	d.maxB[codec] = m
}

// warn logs, once per codec, that rung idx got opened B-frames, the GPU's
// maximum, where it asked for more.
func (d *deviceCaps) warn(idx int, codec media.Codec, opened, asked int) {
	d.mu.Lock()
	logged := d.logged[codec]
	if d.logged == nil {
		d.logged = map[media.Codec]bool{}
	}
	d.logged[codec] = true
	d.mu.Unlock()
	if !logged {
		slog.Warn(fmt.Sprintf("nvenc: %s: this GPU encodes at most %d B-frames; rung %d asked for %d",
			codecs.Name(codec), opened, idx, asked))
	}
}

// reset forgets everything. A test seam.
func (d *deviceCaps) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.maxB, d.logged = nil, nil
}

// capBFrames opens an NVENC encoder of codec with open, at asked B-frames
// or at the GPU's maximum for the codec when an earlier open found it to be
// lower, and returns how many it opened with. open returns its error with
// the libav lines the encoder logged. When it fails because the GPU encodes
// fewer B-frames, its log names the maximum, at warning level (so libav's
// log level must allow it, as the child's main does): open is then called
// once more at that maximum, which later calls start at if the encoder
// opens. Any other failure, the second call's included, is returned as it
// is and teaches nothing.
func capBFrames(codec media.Codec, asked int, open func(b int) (lines []string, err error)) (opened int, err error) {
	b := bFrameCaps.limit(codec, asked)
	lines, err := open(b)
	if err == nil {
		return b, nil
	}
	m, ok := maxBFramesIn(lines, b)
	if !ok {
		return 0, err
	}
	if _, err := open(m); err != nil {
		return 0, err
	}
	bFrameCaps.learn(codec, m)
	return m, nil
}

// maxBFramesIn returns the B-frame maximum below asked that the lines of a
// refused open name ("Max B-frames <asked> exceed <max>", one line per
// device tried): the highest, since libavcodec takes any device that fits.
func maxBFramesIn(lines []string, asked int) (m int, ok bool) {
	for _, l := range lines {
		var b, most int
		if n, _ := fmt.Sscanf(strings.TrimSpace(l), "Max B-frames %d exceed %d", &b, &most); n != 2 {
			continue
		}
		if b == asked && most >= 0 && most < asked && (!ok || most > m) {
			m, ok = most, true
		}
	}
	return m, ok
}

// lacksCodec reports whether the lines of a refused open say that the
// devices have no encoder of the codec, and nothing else: with several GPUs,
// one that has none must not hide why another, which may have one, failed.
func lacksCodec(lines []string) bool {
	lacks := false
	for _, l := range lines {
		switch {
		case strings.Contains(l, codecNotSupported):
			lacks = true
		case !strings.Contains(l, noCapableDevice):
			return false
		}
	}
	return lacks
}

// probeRung is the rung the NVENC probes open for codec c, probeHeight
// high, without B-frames.
func probeRung(c media.Codec) Rung {
	return Rung{
		Height: probeHeight, BitrateKbps: probeKbps, MaxBitrateKbps: probeKbps,
		Preset: defaultNVENCPreset, Encoder: EncoderNVENC, Codec: c,
	}
}

// ProbeNVENC opens and closes an h264_nvenc encoder at 256×144, 25 fps,
// preset p4. It returns an error when libavcodec has no h264_nvenc or no
// NVENC device opens.
func ProbeNVENC() error {
	cc, _, _, err := openNVENC(-1, probeRung(media.CodecH264), probeWidth, astiav.Rational{}, astiav.NewRational(probeFPS, 1))
	if err != nil {
		return fmt.Errorf("transcode: probe nvenc: %w", err)
	}
	cc.Free()
	return nil
}

// ProbeNVENCCodec probes NVENC as ProbeNVENC does, then opens and closes
// c's NVENC encoder at the same size, with 3 B-frames, the most a rung asks
// for (AV1, which has none: 0), lowered as a rung's are. maxB is how many it
// opened with, so 3 means at least 3. unsupported is true when the GPU has
// no encoder of c: h264_nvenc opened, and c's open logged so, for every
// device it tried (lacksCodec). Any other failure says nothing about the
// codec.
func ProbeNVENCCodec(c media.Codec) (maxB int, unsupported bool, err error) {
	if err := ProbeNVENC(); err != nil {
		return 0, false, err
	}
	r := probeRung(c)
	if codecs.BFrames(c, "") {
		r.BFrames = maxBFrames
	}
	cc, opened, lines, err := openNVENC(-1, r, probeWidth, astiav.Rational{}, astiav.NewRational(probeFPS, 1))
	if err == nil {
		cc.Free()
		return opened, false, nil
	}
	if lacksCodec(lines) {
		return 0, true, fmt.Errorf("transcode: probe nvenc %s: %s: %w", codecs.Name(c), codecNotSupported, err)
	}
	return 0, false, fmt.Errorf("transcode: probe nvenc %s: %w", codecs.Name(c), err)
}
