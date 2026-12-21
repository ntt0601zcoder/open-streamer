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

	"github.com/ntt0601zcoder/open-streamer/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
)

// The encoders a Rung can name beside EncoderX265 and EncoderSVTAV1.
const (
	EncoderX264  = codecs.EncX264
	EncoderNVENC = codecs.EncNVENC
)

const (
	// defaultNVENCPreset is the NVENC preset of a rung that names none.
	defaultNVENCPreset = "p4"
	// nvencGOP is the NVENC keyframe interval, long enough that the
	// source's keys force every IDR, like x264Params' keyint.
	nvencGOP = 600
	// probeWidth, probeHeight and probeFPS are the encoder ProbeNVENC
	// opens; probeWidth × probeHeight is also the picture ProbeFont draws.
	probeWidth, probeHeight, probeFPS = 256, 144, 25
	// probeKbps is the probe encoder's bitrate.
	probeKbps = 200
)

// nvencCodec is the libavcodec encoder of NVENC rungs. A variable so that
// tests can name one that is missing.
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

// nvencOptions are the h264_nvenc options of a rung, in a fixed order.
// Keyframes stay where the pipeline puts them: forced IDRs, no scene cuts,
// no lookahead and a strict GOP. delay 0 returns each packet as soon as it
// is encoded, aud 0 writes no access unit delimiters, and B-frames are
// never references, which keeps the reorder depth the SPS announces at 1.
// The profile is the rung's, high when it names none; the level comes
// last, only when the rung names one, so a rung that names neither opens
// with the options of before.
func nvencOptions(r Rung) [][2]string {
	profile := r.Profile
	if profile == "" {
		profile = "high"
	}
	opts := [][2]string{
		{"preset", r.Preset},
		{"tune", "hq"},
		{"rc", "vbr"},
		{"profile", profile},
		{"forced-idr", "1"},
		{"no-scenecut", "1"},
		{"rc-lookahead", "0"},
		{"strict_gop", "1"},
		{"delay", "0"},
		{"aud", "0"},
		{"b_ref_mode", "disabled"},
	}
	if r.Level != "" {
		opts = append(opts, [2]string{"level", r.Level})
	}
	return opts
}

// openEncoders opens every rung or none: on a failure it closes the rungs
// it opened. When the build succeeds, each NVENC rung that fell back to
// its software encoder counts in EncoderFallbacks, and one warning is
// logged for the build. A failed build, a fallback that failed too or a
// NoFallback rung's *RefusedError included, is the build's error and
// counts nothing.
func (v *videoPath) openEncoders(fr *astiav.Frame) error {
	encs := make([]*rungEncoder, 0, len(v.rungs))
	var (
		fellBack []int
		firstErr error
	)
	for i, r := range v.rungs {
		e, nvErr, err := openRung(i, r, fr, v.fps, &v.caches[i])
		if err != nil {
			for _, o := range encs {
				o.release()
			}
			return err
		}
		if nvErr != nil {
			fellBack = append(fellBack, i)
			if firstErr == nil {
				firstErr = nvErr
			}
		}
		encs = append(encs, e)
	}
	v.encs = encs
	if len(fellBack) > 0 {
		v.stats.EncoderFallbacks += uint64(len(fellBack))
		slog.Warn("transcode: nvenc open failed, using libx264", "rungs", fellBack, "err", firstErr)
	}
	return nil
}

// openRung opens the rung's encoder. An NVENC rung that fails to open is
// encoded by its codec's software encoder with the rung's height, rates,
// B-frames and profile and that encoder's default preset; nvErr is then
// the NVENC failure, and err the software one, if that failed too. With
// NoFallback, err is instead a *RefusedError and no software encoder is
// tried.
func openRung(idx int, r Rung, fr *astiav.Frame, fps astiav.Rational, cache *media.ConfigCache) (e *rungEncoder, nvErr, err error) {
	w := evenWidth(fr.Width(), fr.Height(), r.Height)
	sar := fr.SampleAspectRatio()
	r.Level = fitLevel(idx, r, w, fps)
	var cc *astiav.CodecContext
	if r.Encoder == EncoderNVENC {
		if cc, nvErr = openNVENC(idx, r, w, sar, fps); nvErr != nil {
			if r.NoFallback {
				return nil, nvErr, &RefusedError{Rung: idx, Err: nvErr}
			}
			r.Encoder = codecs.Software(r.Codec)
			r.Preset = codecs.DefaultPreset(r.Codec, r.Encoder)
		}
	}
	if cc == nil {
		if cc, err = openSoftware(idx, r, w, sar, fps); err != nil {
			return nil, nvErr, err
		}
	}
	e = &rungEncoder{
		idx: idx, codec: r.Codec, cache: cache, cc: cc, pkt: astiav.AllocPacket(),
		w: w, h: r.Height, pixFmt: cc.PixelFormat(),
	}
	openRungs.Add(1)
	return e, nvErr, nil
}

// fitLevel returns the level rung idx is encoded at, at w × r.Height and
// fps: r.Level, raised to the lowest level that holds the picture, its
// rate, its peak and its VBV buffer (codecs.FitLevel), or "" for the
// encoder's choice when none does. A change is logged, once per open: the
// size and rate are known only here, so a level is never refused, and
// libx265 and h264_nvenc, which refuse to open at a level too low for the
// picture, always open.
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
// and no path. idx is the rung named in the error, none when negative.
func openCodec(cc *astiav.CodecContext, codec *astiav.Codec, opts [][2]string, idx int, name string, w, h int) error {
	if editOptions != nil {
		opts = editOptions(name, opts)
	}
	d := astiav.NewDictionary()
	defer d.Free()
	for _, kv := range opts {
		if err := d.Set(kv[0], kv[1], 0); err != nil {
			cc.Free()
			return fmt.Errorf("video encoder: option %s: %w", kv[0], err)
		}
	}
	rung := ""
	if idx >= 0 {
		rung = fmt.Sprintf("rung %d: ", idx)
	}
	lines, err := captureOpen(cc, func() error { return cc.Open(codec, d) })
	refused := ""
	if i := slices.IndexFunc(lines, optionRefused); i >= 0 {
		refused = strings.TrimSpace(lines[i])
	}
	if err != nil {
		cc.Free()
		if refused != "" {
			return fmt.Errorf("video encoder: %s%s: option refused: %s: %w", rung, name, refused, err)
		}
		return fmt.Errorf("video encoder: %sopen %s %dx%d: %w", rung, name, w, h, err)
	}
	if e := d.Get("", nil, astiav.NewDictionaryFlags(astiav.DictionaryFlagIgnoreSuffix)); e != nil {
		cc.Free()
		return fmt.Errorf("video encoder: %s%s: option %s not used", rung, name, e.Key())
	}
	if refused != "" {
		cc.Free()
		return fmt.Errorf("video encoder: %s%s: option refused: %s", rung, name, refused)
	}
	return nil
}

// openNVENC opens h264_nvenc for rung idx (none when negative). Its
// packets go through the same frame path as libx264's: NVENC repeats SPS
// and PPS in band on every IDR.
func openNVENC(idx int, r Rung, w int, sar, fps astiav.Rational) (*astiav.CodecContext, error) {
	codec := astiav.FindEncoderByName(nvencCodec)
	if codec == nil {
		return nil, fmt.Errorf("video encoder: %s not in libavcodec", nvencCodec)
	}
	cc, err := newVideoContext(codec, nvencCodec, r, w, sar, fps, astiav.PixelFormatYuv420P)
	if err != nil {
		return nil, err
	}
	cc.SetGopSize(nvencGOP)
	opts := nvencOptions(r)
	if nvencGPU != -1 {
		opts = append(opts, [2]string{"gpu", strconv.Itoa(nvencGPU)})
	}
	if err := openCodec(cc, codec, opts, idx, nvencCodec, w, r.Height); err != nil {
		return nil, err
	}
	return cc, nil
}

// ProbeNVENC opens and closes an h264_nvenc encoder at 256×144, 25 fps,
// preset p4. It returns an error when libavcodec has no h264_nvenc or no
// NVENC device opens.
func ProbeNVENC() error {
	r := Rung{
		Height: probeHeight, BitrateKbps: probeKbps, MaxBitrateKbps: probeKbps,
		Preset: defaultNVENCPreset, Encoder: EncoderNVENC,
	}
	cc, err := openNVENC(-1, r, probeWidth, astiav.Rational{}, astiav.NewRational(probeFPS, 1))
	if err != nil {
		return fmt.Errorf("transcode: probe nvenc: %w", err)
	}
	cc.Free()
	return nil
}
