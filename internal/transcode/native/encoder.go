//go:build libav

package native

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/asticode/go-astiav"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// The encoders a Rung can name beside EncoderX265 and EncoderSVTAV1.
const (
	EncoderX264  = codecs.EncX264
	EncoderNVENC = codecs.EncNVENC
)

const (
	// defaultNVENCPreset is the NVENC preset of a rung that names none.
	defaultNVENCPreset = "p4"
	// defaultGOP is every encoder's own keyframe interval, in pictures,
	// without one from the host: long enough that the source's keys force
	// every IDR.
	defaultGOP = 600
	// minGOP is the least of them. NVENC refuses to open with one shorter
	// than a B-frame run and its reference: a rung of 1 fps keyed every
	// second would fall back to software.
	minGOP = maxBFrames + 1
	// probeWidth, probeHeight and probeFPS are the encoders the NVENC
	// probes open; probeWidth × probeHeight is also the picture ProbeFont draws.
	probeWidth, probeHeight, probeFPS = 256, 144, 25
	// probeKbps is the probe encoders' bitrate.
	probeKbps = 200
)

// nvencCodec is the libavcodec encoder of H.264 NVENC rungs. A variable so
// that tests can name one that is missing.
var nvencCodec = "h264_nvenc"

// x264Codec is the libavcodec encoder of libx264 rungs and of the H.264
// NVENC fallback. A variable so that tests can name one that is missing.
var x264Codec = "libx264"

// nvencGPU is the NVENC gpu option; −1 leaves libavcodec's default (any
// device). Tests set a GPU that does not exist to force a failed open. A
// test that sets it restores it and is never parallel.
var nvencGPU = -1

// openRungs is the number of rung encoders open in the process: opened by
// openRung, released by rungEncoder.release. Tests check that a failed
// build leaves none behind.
var openRungs atomic.Int64

// RefusedError is the build error of a NoFallback rung whose encoder could
// not be opened.
type RefusedError struct {
	Rung int
	Err  error // the NVENC failure
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("rung %d: nvenc could not be opened and no_fallback is set: %v", e.Rung, e.Err)
}

func (e *RefusedError) Unwrap() error { return e.Err }

// nvencOpen opens the NVENC encoder of a rung (openNVENCAt). A variable so
// that tests can stand in for a device; a test that sets it restores it and
// is never parallel.
var nvencOpen = openNVENCAt

// nvencOptions are the NVENC options of a rung, in a fixed order: the same
// for h264_nvenc, hevc_nvenc and av1_nvenc, but for the profile and aud,
// which av1_nvenc does not have. Keyframes stay where the pipeline puts
// them: forced IDRs, no scene cuts, no lookahead and a strict GOP. delay 0
// returns each packet as soon as it is encoded, aud 0 writes no access unit
// delimiters, and B-frames are never references, which keeps the reorder
// depth the SPS announces at 1. The profile is the rung's, the codec's
// default when it names none (high for H.264, main for H.265); the level
// comes last, only when the rung names one, so an H.264 rung that names
// neither opens with the options of before.
func nvencOptions(r Rung) [][2]string {
	hasNAL := r.Codec != media.CodecAV1
	opts := [][2]string{{"preset", r.Preset}, {"tune", "hq"}, {"rc", "vbr"}}
	if hasNAL {
		profile := r.Profile
		if profile == "" {
			profile = codecs.DefaultProfile(r.Codec)
		}
		opts = append(opts, [2]string{"profile", profile})
	}
	opts = append(opts, [][2]string{
		{"forced-idr", "1"},
		{"no-scenecut", "1"},
		{"rc-lookahead", "0"},
		{"strict_gop", "1"},
		{"delay", "0"},
	}...)
	if hasNAL {
		opts = append(opts, [2]string{"aud", "0"})
	}
	opts = append(opts, [2]string{"b_ref_mode", "disabled"})
	if r.Level != "" {
		opts = append(opts, [2]string{"level", r.Level})
	}
	return opts
}

// openEncoders opens every rung or none: on a failure it closes the rungs
// it opened. When the build succeeds, each NVENC rung that fell back to
// its software encoder counts in EncoderFallbacks, with one warning for the
// build that names those encoders, and each NVENC rung opened with fewer
// B-frames than it asked for counts in BFramesCapped. A failed build, a
// fallback that failed too or a NoFallback rung's *RefusedError included,
// is the build's error and counts nothing.
func (v *videoPath) openEncoders(fr *astiav.Frame) error {
	encs := make([]*rungEncoder, 0, len(v.rungs))
	var (
		fellBack []int
		libs     []string // the software encoders of fellBack
		firstErr error
		capped   uint64
	)
	for i, r := range v.rungs {
		fps := rungRate(r, v.fps)
		r.gop = ownGOP(v.keyTicks, fps)
		e, nvErr, err := openRung(i, r, fr, fps, &v.caches[i])
		if err != nil {
			for _, o := range encs {
				o.release()
			}
			return err
		}
		if nvErr != nil {
			fellBack = append(fellBack, i)
			if lib := softwareLib(r.Codec); !slices.Contains(libs, lib) {
				libs = append(libs, lib)
			}
			if firstErr == nil {
				firstErr = nvErr
			}
		}
		e.gate = picture.NewRateGate(r.FPSNum, r.FPSDen, frameTicks(v.fps))
		if e.capped {
			capped++
		}
		if e.shape.geo.Clamped && !v.clamped[i] {
			v.clamped[i] = true
			slog.Warn("transcode: " + clampText(i, r, fr, e.shape.geo))
		}
		encs = append(encs, e)
	}
	v.encs = encs
	v.stats.BFramesCapped += capped
	if len(fellBack) > 0 {
		v.stats.EncoderFallbacks += uint64(len(fellBack))
		slog.Warn("transcode: nvenc open failed, using "+strings.Join(libs, ", "), "rungs", fellBack, "err", firstErr)
	}
	return nil
}

// rungRate is the framerate rung r is encoded at: its own, or the source's,
// src, when it names none or a higher one, since no picture is repeated.
func rungRate(r Rung, src astiav.Rational) astiav.Rational {
	if r.FPSNum == 0 || int64(r.FPSNum)*int64(src.Den()) >= int64(src.Num())*int64(r.FPSDen) {
		return src
	}
	return astiav.NewRational(r.FPSNum, r.FPSDen)
}

// frameTicks is the duration of a frame at fps, in 90 kHz ticks.
func frameTicks(fps astiav.Rational) int64 {
	return media.ClockRate * int64(fps.Den()) / int64(fps.Num())
}

// ownGOP is the keyframe interval, in pictures, an encoder at fps keeps of
// its own when the host keys every keyTicks: twice as long, so that it
// never adds a key between two forced ones, and at least minGOP. Without a
// host interval it is defaultGOP.
func ownGOP(keyTicks int64, fps astiav.Rational) int {
	if keyTicks <= 0 {
		return defaultGOP
	}
	second := media.ClockRate * int64(fps.Den())
	return max(int(2*((keyTicks*int64(fps.Num())+second-1)/second)), minGOP)
}

// keyint is the encoder's own keyframe interval, in pictures.
func (r Rung) keyint() int {
	if r.gop > 0 {
		return r.gop
	}
	return defaultGOP
}

// openRung opens the rung's encoder at the size its shape gives the
// picture fr (shapeOf), with square pixels when the rung has both sides and
// the source's SAR when it has one. The shape is built at the rung's first
// picture, in the pixel format the encoder opened with. An NVENC rung whose
// B-frames the GPU does not encode is opened with the most it does, marked
// capped and logged once for the codec, and does not fall back. One that
// fails to open is encoded by its codec's software encoder with the rung's
// size, rates, B-frames and profile and that encoder's default preset;
// nvErr is then the NVENC failure, and err the software one, if that failed
// too. With NoFallback, err is instead a *RefusedError and no software
// encoder is tried.
func openRung(idx int, r Rung, fr *astiav.Frame, fps astiav.Rational, cache *media.ConfigCache) (e *rungEncoder, nvErr, err error) {
	shape, err := newShaper(r, fr)
	if err != nil {
		return nil, nil, fmt.Errorf("rung %d: %w", idx, err)
	}
	// From here on r is the output's size.
	r.Width, r.Height = shape.geo.OutW, shape.geo.OutH
	w, sar := r.Width, fr.SampleAspectRatio()
	if shape.geo.Square {
		sar = astiav.NewRational(1, 1)
	}
	r.Level = fitLevel(idx, r, w, fps)
	var (
		cc     *astiav.CodecContext
		capped bool
	)
	if r.Encoder == EncoderNVENC {
		var opened int
		cc, opened, _, nvErr = openNVENC(idx, r, w, sar, fps)
		switch {
		case nvErr == nil:
			if capped = opened < r.BFrames; capped {
				bFrameCaps.warn(idx, r.Codec, opened, r.BFrames)
			}
		case r.NoFallback:
			return nil, nvErr, &RefusedError{Rung: idx, Err: nvErr}
		default:
			r.Encoder = codecs.Software(r.Codec)
			r.Preset = codecs.DefaultPreset(r.Codec, r.Encoder)
		}
	}
	if cc == nil {
		if cc, err = openSoftware(idx, r, w, sar, fps); err != nil {
			return nil, nvErr, err
		}
	}
	shape.pix = cc.PixelFormat()
	e = &rungEncoder{
		idx: idx, codec: r.Codec, cache: cache, cc: cc, pkt: astiav.AllocPacket(),
		shape: shape, capped: capped,
	}
	openRungs.Add(1)
	return e, nvErr, nil
}

// fitLevel returns the level rung idx is encoded at, at w × r.Height and
// fps: r.Level, raised to the lowest level that holds the picture, its
// rate, its peak and its VBV buffer (codecs.FitLevel), or "" for the
// encoder's choice when none does. A change is logged, once per open: the
// size and rate are known only here, so a level is never refused, and
// libx265 and NVENC, which refuse to open at a level too low for the
// picture, are not refused for it.
func fitLevel(idx int, r Rung, w int, fps astiav.Rational) string {
	l := codecs.Load{
		Width: w, Height: r.Height, FPSNum: fps.Num(), FPSDen: fps.Den(),
		PeakKbps: max(r.BitrateKbps, r.MaxBitrateKbps), BufferKbits: 2 * r.MaxBitrateKbps,
	}
	level := codecs.FitLevel(r.Codec, r.Level, l)
	if level == r.Level {
		return level
	}
	load := fmt.Sprintf("%dx%d at %d/%d fps, a %d kbps peak and a %d kbit buffer",
		l.Width, l.Height, l.FPSNum, l.FPSDen, l.PeakKbps, l.BufferKbits)
	name := codecs.Name(r.Codec)
	if level == "" {
		slog.Warn(fmt.Sprintf("transcode: rung %d: %s level %s dropped, the encoder picks it: no level holds %s", idx, name, r.Level, load))
	} else {
		slog.Warn(fmt.Sprintf("transcode: rung %d: %s level %s raised to %s for %s", idx, name, r.Level, level, load))
	}
	return level
}

// newVideoContext allocates an encoder context for the rung at w × height
// in the pixel format pf, with the settings every encoder shares.
func newVideoContext(codec *astiav.Codec, name string, r Rung, w int, sar, fps astiav.Rational, pf astiav.PixelFormat) (*astiav.CodecContext, error) {
	cc := astiav.AllocCodecContext(codec)
	if cc == nil {
		return nil, fmt.Errorf("video encoder: alloc %s context", name)
	}
	cc.SetWidth(w)
	cc.SetHeight(r.Height)
	cc.SetPixelFormat(pf)
	cc.SetTimeBase(timeBase)
	cc.SetFramerate(fps)
	if sar.Num() > 0 && sar.Den() > 0 {
		cc.SetSampleAspectRatio(sar)
	}
	cc.SetBitRate(int64(r.BitrateKbps) * 1000)
	cc.SetRateControlMaxRate(int64(r.MaxBitrateKbps) * 1000)
	cc.SetRateControlBufferSize(2 * r.MaxBitrateKbps * 1000)
	cc.SetMaxBFrames(r.BFrames)
	return cc, nil
}

// editOptions, when set, replaces the options of every encoder open: the
// encoder's libavcodec name and the options built for it in, the options
// to open with out. A test seam that adds a bad entry; nil otherwise.
var editOptions func(name string, opts [][2]string) [][2]string

// openCodec sets opts on cc and opens it; on a failure it frees cc. Three
// checks catch an option the encoder would otherwise ignore, because each
// encoder reports one differently: an entry left unused in the dictionary
// (libx264's and NVENC's options); the encoder's own error (libsvtav1,
// opened with err_detect explode, fails on a bad svtav1-params entry); and
// a libav log line of cc's at warning level or above, captured during the
// open, that names an unknown or invalid option (libx265 only warns about
// a bad x265-params entry). Every captured line is also in the child's
// log; the error holds the refusing line, which names an option of ours
// and no path. idx is the rung named in the error, none when negative. The
// captured lines are returned, with a failure too.
func openCodec(cc *astiav.CodecContext, codec *astiav.Codec, opts [][2]string, idx int, name string, w, h int) (lines []string, err error) {
	if editOptions != nil {
		opts = editOptions(name, opts)
	}
	d := astiav.NewDictionary()
	defer d.Free()
	for _, kv := range opts {
		if err := d.Set(kv[0], kv[1], 0); err != nil {
			cc.Free()
			return nil, fmt.Errorf("video encoder: option %s: %w", kv[0], err)
		}
	}
	rung := ""
	if idx >= 0 {
		rung = fmt.Sprintf("rung %d: ", idx)
	}
	lines, err = captureOpen(cc, func() error { return cc.Open(codec, d) })
	refused := ""
	if i := slices.IndexFunc(lines, optionRefused); i >= 0 {
		refused = strings.TrimSpace(lines[i])
	}
	if err != nil {
		cc.Free()
		if refused != "" {
			return lines, fmt.Errorf("video encoder: %s%s: option refused: %s: %w", rung, name, refused, err)
		}
		return lines, fmt.Errorf("video encoder: %sopen %s %dx%d: %w", rung, name, w, h, err)
	}
	if e := d.Get("", nil, astiav.NewDictionaryFlags(astiav.DictionaryFlagIgnoreSuffix)); e != nil {
		cc.Free()
		return lines, fmt.Errorf("video encoder: %s%s: option %s not used", rung, name, e.Key())
	}
	if refused != "" {
		cc.Free()
		return lines, fmt.Errorf("video encoder: %s%s: option refused: %s", rung, name, refused)
	}
	return lines, nil
}

// nvencLib is the libavcodec name of c's NVENC encoder. h264_nvenc's is
// nvencCodec, which tests may change.
func nvencLib(c media.Codec) string {
	if c == media.CodecH264 {
		return nvencCodec
	}
	return codecs.LibName(c, codecs.EncNVENC)
}

// openNVENC opens the NVENC encoder of r's codec for rung idx (none when
// negative), with r's B-frames or, when the GPU encodes fewer, its maximum
// (capBFrames). opened is how many the encoder has, and lines what libav
// logged of it in the last open tried.
func openNVENC(idx int, r Rung, w int, sar, fps astiav.Rational) (cc *astiav.CodecContext, opened int, lines []string, err error) {
	opened, err = capBFrames(r.Codec, r.BFrames, func(b int) ([]string, error) {
		at := r
		at.BFrames = b
		var err error
		cc, lines, err = nvencOpen(idx, at, w, sar, fps)
		return lines, err
	})
	if err != nil {
		return nil, 0, lines, err
	}
	return cc, opened, lines, nil
}

// openNVENCAt opens the NVENC encoder of r's codec with r's B-frames, and
// returns the lines openCodec captured. Its packets go through the same
// frame path as the software encoder's: NVENC repeats the parameter sets,
// or AV1's sequence header, in band on every key.
func openNVENCAt(idx int, r Rung, w int, sar, fps astiav.Rational) (*astiav.CodecContext, []string, error) {
	name := nvencLib(r.Codec)
	codec := astiav.FindEncoderByName(name)
	if codec == nil {
		return nil, nil, fmt.Errorf("video encoder: %s not in libavcodec", name)
	}
	cc, err := newVideoContext(codec, name, r, w, sar, fps, pixelFormat(r.Codec, r.Encoder, r.Profile))
	if err != nil {
		return nil, nil, err
	}
	cc.SetGopSize(r.keyint())
	opts := nvencOptions(r)
	if nvencGPU != -1 {
		opts = append(opts, [2]string{"gpu", strconv.Itoa(nvencGPU)})
	}
	lines, err := openCodec(cc, codec, opts, idx, name, w, r.Height)
	if err != nil {
		return nil, lines, err
	}
	return cc, lines, nil
}
