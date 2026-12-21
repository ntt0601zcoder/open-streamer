//go:build libav

package native

import (
	"errors"
	"fmt"

	"github.com/asticode/go-astiav"

	"github.com/ntt0601zcoder/open-streamer/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/pkg/av1"
)

// The software encoders a Rung can name beside EncoderX264.
const (
	EncoderX265   = codecs.EncX265
	EncoderSVTAV1 = codecs.EncSVTAV1
)

const (
	// x265Params are libx265's settings, as x264Params are libx264's:
	// keyframes only where the pipeline forces them (no scene cuts, a long
	// interval, IDRs at any distance), closed GOPs, a reorder depth of 1
	// (no B-pyramid), the VPS, SPS and PPS repeated on every key so that
	// the first key carries them, no access unit delimiters, no SEI naming
	// the encoder's settings, and only errors on stderr.
	x265Params = "scenecut=0:keyint=600:min-keyint=1:open-gop=0:rc-lookahead=10:b-pyramid=0:" +
		"repeat-headers=1:aud=0:info=0:log-level=error"
	// svtav1Params are libsvtav1's settings: no scene-change keys, every key
	// a closed one (irefresh-type 2, a key frame rather than an open
	// intra-only refresh), and the low-delay prediction structure
	// (pred-struct 1: no frame waits for a later one, so a temporal unit
	// comes out about 12 pictures after its picture went in, 0.48 s at
	// 25 fps), whose rate control is CBR (rc 2) at the target, with
	// mini-GOPs of 4 (3 hierarchical levels, the most it takes). The
	// random-access structure trailed the source by 1.2 s fed at 25 fps
	// and 1.9 s fed at once, too close to the presentation merger's 2 s
	// hold (TestAV1LagWithinHold).
	svtav1Params = "scd=0:irefresh-type=2:pred-struct=1:hierarchical-levels=2:rc=2"
	// svtav1GOP is libsvtav1's keyframe interval, long enough that the
	// source's keys force every key, like x264Params' keyint.
	svtav1GOP = 600
)

// softwareOptions are the options of the software encoder of r's codec, in
// a fixed order. Every value comes from a fixed list: the preset, profile
// and level were checked by resolveRung against internal/codecs. libx264
// takes a profile and a level only when the rung names them, so a rung
// that names neither opens with the options of before.
func softwareOptions(r Rung) [][2]string {
	switch r.Codec {
	case media.CodecH265:
		params := x265Params
		if r.Level != "" {
			params += ":level-idc=" + r.Level
		}
		profile := r.Profile
		if profile == "" {
			profile = codecs.DefaultProfile(r.Codec)
		}
		return [][2]string{{"preset", r.Preset}, {"forced-idr", "1"}, {"profile", profile}, {"x265-params", params}}
	case media.CodecAV1:
		// err_detect explode makes a bad svtav1-params entry fail the
		// open, where libsvtav1 would otherwise only warn.
		return [][2]string{{"preset", r.Preset}, {"svtav1-params", svtav1Params}, {"err_detect", "explode"}}
	case media.CodecH264, media.CodecAAC:
	}
	opts := [][2]string{{"preset", r.Preset}, {"x264-params", x264Params}, {"forced-idr", "1"}}
	if r.Profile != "" {
		opts = append(opts, [2]string{"profile", r.Profile})
	}
	if r.Level != "" {
		opts = append(opts, [2]string{"level", r.Level})
	}
	return opts
}

// pixelFormat is the picture format the encoder enc of codec c opens with
// for profile: 10-bit 4:2:0 for H.265 main10 (planar for libx265, p010le
// for NVENC), 8-bit 4:2:0 otherwise.
func pixelFormat(c media.Codec, enc, profile string) astiav.PixelFormat {
	switch {
	case !codecs.TenBit(c, profile):
		return astiav.PixelFormatYuv420P
	case enc == EncoderNVENC:
		return astiav.PixelFormatP010Le
	default:
		return astiav.PixelFormatYuv420P10Le
	}
}

// softwareLib is the libavcodec name of r's software encoder. libx264's is
// x264Codec, which tests may change.
func softwareLib(c media.Codec) string {
	if c == media.CodecH264 {
		return x264Codec
	}
	return codecs.LibName(c, codecs.Software(c))
}

// openSoftware opens the software encoder of r's codec for rung idx.
func openSoftware(idx int, r Rung, w int, sar, fps astiav.Rational) (*astiav.CodecContext, error) {
	name := softwareLib(r.Codec)
	codec := astiav.FindEncoderByName(name)
	if codec == nil {
		return nil, fmt.Errorf("video encoder: %s not in libavcodec", name)
	}
	cc, err := newVideoContext(codec, name, r, w, sar, fps, pixelFormat(r.Codec, r.Encoder, r.Profile))
	if err != nil {
		return nil, err
	}
	// 0: the encoder picks its threads (libsvtav1's level of parallelism).
	cc.SetThreadCount(0)
	if r.Codec == media.CodecAV1 {
		cc.SetGopSize(svtav1GOP)
		// CBR at the target (svtav1Params): SVT-AV1 takes a peak only
		// in CRF mode. The buffer is twice the target, 2000 ms:
		// libsvtav1 turns it into a duration at the target, which
		// SVT-AV1 refuses outside [20, 10000] ms, so one taken from the
		// peak would fail the open for a peak far from the target.
		cc.SetRateControlMaxRate(0)
		cc.SetRateControlBufferSize(2 * r.BitrateKbps * 1000)
	}
	if _, err := openCodec(cc, codec, softwareOptions(r), idx, name, w, r.Height); err != nil {
		return nil, err
	}
	return cc, nil
}

// av1Config builds an AV1 Config from the sequence header OBU among a
// key's OBUs. The Config comes from the stream, not from the encoder's
// extradata: libsvtav1's extradata header differs from the one it writes
// in band (its sequence feature flags), and a decoder needs the latter.
func av1Config(obus []av1.OBU) (*media.TrackConfig, error) {
	for _, o := range obus {
		if o.Type == av1.OBUSequenceHeader {
			return media.NewAV1Config(o.Data)
		}
	}
	return nil, errors.New("av1 key has no sequence header")
}

// Encoders returns the libavcodec names of the rendition encoders this
// build has, among the six of internal/codecs, in its order: the software
// encoders of H.264, H.265 and AV1, then their NVENC encoders. It opens
// nothing.
func Encoders() []string {
	all := []media.Codec{media.CodecH264, media.CodecH265, media.CodecAV1}
	var out []string
	for _, enc := range []string{"", codecs.EncNVENC} {
		for _, c := range all {
			if name := codecs.LibName(c, enc); astiav.FindEncoderByName(name) != nil {
				out = append(out, name)
			}
		}
	}
	return out
}
