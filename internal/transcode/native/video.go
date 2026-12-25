//go:build libav

package native

import (
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/asticode/go-astiav"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/av1"
)

const (
	// x264Params keeps keyframes where the pipeline puts them: no scene
	// cuts and IDRs allowed at any distance. softwareOptions adds keyint,
	// the encoder's own keyframe interval (Rung.keyint).
	//
	// b-pyramid=none (rulings R-T7b' and R-C11) keeps the reorder depth the
	// SPS announces at 1 (the B-pyramid's is 2, with a DPB of 4 against 2),
	// because of a limit in VLC 3.0.20, not a defect in the stream. At the
	// live edge of HLS TS, VLC resets its clock when a new segment arrives
	// ("ES_OUT_SET_(GROUP_)PCR is called too late"), flushes its decoders
	// and buffers 1000 ms of PCR time again. Our PCR runs 700 ms behind
	// the DTS, so only about the first 300 ms of the new segment reach
	// the decoder: 8 pictures at 25 fps in the resets that logged the
	// line, at least 9 in the others. es_out then waits for the decoder's
	// second picture, which libavcodec's 6 frame threads give after
	// 5 + reorder + 2 packets: 8 with depth 1, 9 with depth 2. When that
	// is more than it was fed, VLC logs "buffer deadlock prevented"; the
	// play goes on.
	// Measured on the tree before this setting: 17 of 46 plays with the
	// pyramid, 0 of 16 without; 0 of 16 with the pyramid and 5 decoder
	// threads, 4 of 16 without it and 7. A larger depth or a longer PCR
	// lead brings the line back, and so does a lower frame rate: 16 of 16
	// plays at 15 fps with this setting. The measurements are in
	// docs/superpowers/notes/2026-11-25-r-t7b-root-cause.md.
	x264Params = "scenecut=0:keyint=%d:min-keyint=1:rc-lookahead=10:b-pyramid=none"
	// fpsDeltas is how many DTS deltas of the source estimate its framerate.
	fpsDeltas = 8
	// defaultFPS is the framerate when the source gives no delta.
	defaultFPS = 25
	// fpsSnap is the relative distance within which an estimate is taken as
	// the nearest common framerate.
	fpsSnap = 0.01
)

// timeBase is the time base of every codec context: 90 kHz, like Frame.
var timeBase = astiav.NewRational(1, media.ClockRate)

// commonFPS are the framerates an estimate snaps to.
var commonFPS = []astiav.Rational{
	astiav.NewRational(10, 1), astiav.NewRational(12, 1), astiav.NewRational(25, 2),
	astiav.NewRational(15, 1), astiav.NewRational(20, 1), astiav.NewRational(24000, 1001),
	astiav.NewRational(24, 1), astiav.NewRational(25, 1), astiav.NewRational(30000, 1001),
	astiav.NewRational(30, 1), astiav.NewRational(48, 1), astiav.NewRational(50, 1),
	astiav.NewRational(60000, 1001), astiav.NewRational(60, 1), astiav.NewRational(100, 1),
	astiav.NewRational(120, 1),
}

// videoPath decodes the encoded video track once and encodes every rung.
//
// A build starts at a key of the track: the decoder is opened for its
// Config, and the rung encoders at the first decoded frame. drain flushes
// and releases a build.
//
// The rungs key where the host forces them, not at the source's keys: a
// build's first picture, which every encoder makes a key, is the only
// other. Every rung keeps a forced picture whatever its rate (its gate), so
// rungs of any rates key at the same PTS.
type videoPath struct {
	stats  *Stats
	rungs  []Rung
	caches []media.ConfigCache // one per rung, kept across builds
	track  int
	// keyTicks is the host's keyframe interval, 0 for none (ownGOP).
	keyTicks int64
	// clamped holds the rungs whose clamp was logged (clampText): once
	// each for the pipeline's life.
	clamped []bool

	// The current build; dec is nil between builds.
	cfg      *media.TrackConfig
	dec      *astiav.CodecContext
	pkt      *inPacket
	frm      *astiav.Frame
	startPTS int64          // PTS of the build's first key; earlier pictures are not encoded
	skipRASL bool           // until the first trailing picture after the start key
	keys     []int64        // forced PTS not yet matched to a decoded picture, ascending
	pending  []keyedFrame   // input held until the framerate is known
	seenDTS  []int64        // DTS of every frame received while the framerate is unknown, skipped ones too
	encs     []*rungEncoder // opened at the build's first decoded picture
	corrupt  corruptRun     // the decoder's consecutive corrupt frames

	// deint deinterlaces every picture before the thumbnail, the watermark
	// and the rungs; nil for none. It outlives builds; its graph does not.
	deint *deinterlacer
	// wm draws the watermark, when one is set, on every picture before the
	// rungs. It outlives builds; its graph does not.
	wm *watermarker
	// thumb shoots the pictures its schedule finds due, before the
	// watermark; nil without a thumbnail. It outlives builds.
	thumb *thumbnailer

	// The framerate, estimated once per source config.
	fpsCfg *media.TrackConfig
	fps    astiav.Rational
}

// keyedFrame is a frame and the host's keyframe decision on it.
type keyedFrame struct {
	media.Frame
	force bool
}

func newVideoPath(rungs []Rung, keyTicks int64, st *Stats, deint *deinterlacer, wm *watermarker, thumb *thumbnailer) *videoPath {
	return &videoPath{
		stats: st, rungs: rungs, keyTicks: keyTicks, caches: make([]media.ConfigCache, len(rungs)),
		clamped: make([]bool, len(rungs)), deint: deint, wm: wm, thumb: thumb,
	}
}

// push feeds one frame of the encoded video track. With force, every rung
// keys at its picture.
func (v *videoPath) push(f media.Frame, force bool, epoch uint32) ([]Output, error) {
	var out []Output
	if v.dec != nil && f.Config != v.cfg {
		o, err := v.drain(epoch)
		out = o
		if err != nil {
			return out, err
		}
	}
	if v.dec == nil {
		if !f.Key {
			return out, nil
		}
		if err := v.build(f); err != nil {
			return out, err
		}
	}
	estimating := v.fpsCfg != v.cfg
	if estimating {
		v.seenDTS = append(v.seenDTS, f.DTS)
	}
	if v.skipRASL && !f.Key {
		if f.RASL {
			return out, nil
		}
		v.skipRASL = false
	}
	v.track = f.Track
	if estimating {
		v.pending = append(v.pending, keyedFrame{f, force})
		if len(v.seenDTS) <= fpsDeltas {
			return out, nil
		}
		o, err := v.feedPending(epoch)
		return append(out, o...), err
	}
	o, err := v.feed(f, force, epoch)
	return append(out, o...), err
}

// build opens a decoder for the key frame f.
func (v *videoPath) build(f media.Frame) error {
	name, err := videoDecoderName(f.Config.Codec)
	if err != nil {
		return fmt.Errorf("video decoder: %w", err)
	}
	codec := astiav.FindDecoderByName(name)
	if codec == nil {
		return fmt.Errorf("video decoder: %s not in libavcodec", name)
	}
	cc := astiav.AllocCodecContext(codec)
	if cc == nil {
		return fmt.Errorf("video decoder: alloc %s context", name)
	}
	cc.SetTimeBase(timeBase)
	setPktTimebase(cc)
	cc.SetThreadCount(0)
	if err := cc.Open(codec, nil); err != nil {
		cc.Free()
		return fmt.Errorf("video decoder: open %s: %w", name, err)
	}
	v.cfg, v.dec = f.Config, cc
	v.pkt, v.frm = newInPacket(), astiav.AllocFrame()
	v.startPTS, v.skipRASL = f.PTS, true
	v.corrupt = corruptRun{}
	return nil
}

// videoDecoderName returns the libavcodec decoder of a video codec.
func videoDecoderName(c media.Codec) (string, error) {
	switch c {
	case media.CodecH264:
		return "h264", nil
	case media.CodecH265:
		return "hevc", nil
	case media.CodecAV1:
		return "libdav1d", nil
	case media.CodecAAC:
		return "", fmt.Errorf("codec %s is not video", c)
	default:
		return "", fmt.Errorf("unknown codec %d", c)
	}
}

// feedPending estimates the framerate from the DTS received so far and
// feeds the held frames.
func (v *videoPath) feedPending(epoch uint32) ([]Output, error) {
	v.fps, v.fpsCfg = estimateFPS(v.seenDTS), v.cfg
	held := v.pending
	v.pending, v.seenDTS = nil, nil
	var out []Output
	for _, f := range held {
		o, err := v.feed(f.Frame, f.force, epoch)
		out = append(out, o...)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// estimateFPS returns the framerate of up to fpsDeltas+1 DTS in decode
// order: the median of their deltas, snapped to a common rate within 1 %.
// The median ignores a delta that spans frames not received.
func estimateFPS(dts []int64) astiav.Rational {
	deltas := make([]int64, 0, len(dts))
	for i := 1; i < len(dts); i++ {
		if d := dts[i] - dts[i-1]; d > 0 {
			deltas = append(deltas, d)
		}
	}
	if len(deltas) == 0 {
		return astiav.NewRational(defaultFPS, 1)
	}
	slices.Sort(deltas)
	n := len(deltas)
	med := float64(deltas[n/2])
	if n%2 == 0 {
		med = float64(deltas[n/2-1]+deltas[n/2]) / 2
	}
	r := media.ClockRate / med
	best, bestDist := astiav.Rational{}, math.Inf(1)
	for _, c := range commonFPS {
		if d := math.Abs(r-c.Float64()) / c.Float64(); d < bestDist {
			best, bestDist = c, d
		}
	}
	if bestDist <= fpsSnap {
		return best
	}
	r = min(max(r, 1), 240)
	num, den := int(math.Round(r*1000)), 1000
	g := gcd(num, den)
	return astiav.NewRational(num/g, den/g)
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// feed sends one frame, forced or not, to the decoder and encodes every
// picture it returns.
func (v *videoPath) feed(f media.Frame, force bool, epoch uint32) ([]Output, error) {
	if err := v.pkt.fill(decoderInput(f), f.PTS, f.DTS); err != nil {
		return nil, fmt.Errorf("video decoder: %w", err)
	}
	if force {
		v.keys = append(v.keys, f.PTS)
	}
	// A corrupt access unit is skipped and counted. Damage the decoder can
	// conceal is not an error.
	switch err := v.pkt.send(v.dec); {
	case isCorruptData(err):
		if err := v.corrupt.add(&v.stats.VideoCorrupt, err); err != nil {
			return nil, fmt.Errorf("video decoder: %w", err)
		}
	case err != nil:
		return nil, fmt.Errorf("video decoder: send: %w", err)
	}
	return v.receive(epoch)
}

// receive encodes every picture the decoder has ready.
func (v *videoPath) receive(epoch uint32) ([]Output, error) {
	var out []Output
	for {
		err := v.dec.ReceiveFrame(v.frm)
		switch {
		case errors.Is(err, astiav.ErrEagain), errors.Is(err, astiav.ErrEof):
			return out, nil
		case isCorruptData(err):
			// A picture that failed to decode is skipped.
			if err := v.corrupt.add(&v.stats.VideoCorrupt, err); err != nil {
				return out, fmt.Errorf("video decoder: %w", err)
			}
			continue
		case err != nil:
			return out, fmt.Errorf("video decoder: receive: %w", err)
		}
		v.corrupt.ok()
		o, err := v.decoded(v.frm, epoch)
		v.frm.Unref()
		out = append(out, o...)
		if err != nil {
			return out, err
		}
	}
}

// decoded encodes one decoded picture, through the deinterlacer when there
// is one, which gives it back with the next. A picture before the build's
// start key is dropped.
func (v *videoPath) decoded(fr *astiav.Frame, epoch uint32) ([]Output, error) {
	if pts := fr.Pts(); pts == astiav.NoPtsValue || pts < v.startPTS {
		return nil, nil
	}
	if v.deint == nil {
		return v.encode(fr, epoch)
	}
	pics, err := v.deint.push(fr)
	return v.encodeAll(pics, err, epoch)
}

// encodeAll encodes the pictures the deinterlacer returned with err, and
// frees them.
func (v *videoPath) encodeAll(pics []*astiav.Frame, err error, epoch uint32) ([]Output, error) {
	var out []Output
	for _, fr := range pics {
		if err == nil {
			var o []Output
			o, err = v.encode(fr, epoch)
			out = append(out, o...)
		}
		fr.Free()
	}
	return out, err
}

// encode sends one picture to every rung, through the watermark when one is
// set. A picture at the PTS of a forced frame is forced to an IDR in every
// rung. A thumbnail due is shot from the picture before the watermark, and
// comes out before the rungs' frames.
func (v *videoPath) encode(fr *astiav.Frame, epoch uint32) ([]Output, error) {
	pts := fr.Pts()
	if v.encs == nil {
		if err := v.openEncoders(fr); err != nil {
			return nil, err
		}
	}
	force := false
	for len(v.keys) > 0 && v.keys[0] <= pts {
		force = force || v.keys[0] == pts
		v.keys = v.keys[1:]
	}
	var out []Output
	if v.thumb != nil && v.thumb.due(epoch, pts) {
		if o, ok := v.thumb.shoot(fr, pts, epoch); ok {
			out = append(out, o)
		}
	}
	pic := fr
	if v.wm.active() {
		marked, err := v.wm.apply(fr)
		if err != nil {
			return out, err
		}
		pic = marked
	}
	for _, e := range v.encs {
		o, err := e.encode(pic, pts, force, epoch, v.track)
		out = append(out, o...)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// drain flushes the build's held input, decoder, deinterlacer and encoders,
// then releases it, and gives the memory it held back to the system
// (trimHeap): a drain ends an epoch, follows a gap or ends the input, so
// the next build is a keyframe away, or never comes.
func (v *videoPath) drain(epoch uint32) ([]Output, error) {
	if v.dec == nil {
		return nil, nil
	}
	defer func() {
		v.release()
		trimHeap()
	}()
	var out []Output
	if len(v.pending) > 0 {
		o, err := v.feedPending(epoch)
		out = append(out, o...)
		if err != nil {
			return out, err
		}
	}
	if err := v.dec.SendPacket(nil); err != nil {
		return out, fmt.Errorf("video decoder: flush: %w", err)
	}
	o, err := v.receive(epoch)
	out = append(out, o...)
	if err != nil {
		return out, err
	}
	if v.deint != nil {
		pics, err := v.deint.drain()
		o, err := v.encodeAll(pics, err, epoch)
		out = append(out, o...)
		if err != nil {
			return out, err
		}
	}
	for _, e := range v.encs {
		o, err := e.flush(epoch, v.track)
		out = append(out, o...)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// release frees the build without draining it.
func (v *videoPath) release() {
	for _, e := range v.encs {
		e.release()
	}
	if v.dec != nil {
		v.dec.Free()
	}
	if v.pkt != nil {
		v.pkt.free()
	}
	if v.frm != nil {
		v.frm.Free()
	}
	v.cfg, v.dec, v.pkt, v.frm = nil, nil, nil, nil
	v.keys, v.pending, v.seenDTS, v.encs = nil, nil, nil, nil
	// The next build's timestamps may start over: the graphs start over
	// with them.
	if v.deint != nil {
		v.deint.free()
	}
	v.wm.freeGraph()
}

// rungEncoder shapes decoded pictures for one rung and encodes them with
// the rung's encoder, in its codec.
type rungEncoder struct {
	idx    int
	codec  media.Codec
	cache  *media.ConfigCache
	cc     *astiav.CodecContext
	pkt    *astiav.Packet
	shape  shaper // to the encoder's size and picture format
	gate   picture.RateGate
	capped bool // an NVENC rung opened with fewer B-frames than it asked for

	// cfg comes from the build's first keyframe.
	cfg *media.TrackConfig
}

// encode shapes one picture and sends it to the encoder, as an IDR when
// force is set and with no picture type otherwise. A picture the rung's
// framerate leaves out is not shaped; the packets the encoder finished
// since the last one still come out.
func (e *rungEncoder) encode(fr *astiav.Frame, pts int64, force bool, epoch uint32, track int) ([]Output, error) {
	if !e.gate.Keep(pts, force) {
		return e.receive(epoch, track)
	}
	dst, err := e.shape.apply(fr)
	if err != nil {
		return nil, fmt.Errorf("rung %d: %w", e.idx, err)
	}
	defer dst.Free()
	dst.SetPts(pts)
	if force {
		dst.SetPictureType(astiav.PictureTypeI)
		dst.SetFlags(dst.Flags().Add(astiav.FrameFlagKey))
	} else {
		dst.SetPictureType(astiav.PictureTypeNone)
		dst.SetFlags(dst.Flags().Del(astiav.FrameFlagKey))
	}
	if err := e.cc.SendFrame(dst); err != nil {
		return nil, fmt.Errorf("video encoder: rung %d: send: %w", e.idx, err)
	}
	return e.receive(epoch, track)
}

// flush drains the encoder.
func (e *rungEncoder) flush(epoch uint32, track int) ([]Output, error) {
	if err := e.cc.SendFrame(nil); err != nil {
		return nil, fmt.Errorf("video encoder: rung %d: flush: %w", e.idx, err)
	}
	return e.receive(epoch, track)
}

// receive returns every packet the encoder has ready.
func (e *rungEncoder) receive(epoch uint32, track int) ([]Output, error) {
	var out []Output
	for {
		err := e.cc.ReceivePacket(e.pkt)
		switch {
		case errors.Is(err, astiav.ErrEagain), errors.Is(err, astiav.ErrEof):
			return out, nil
		case err != nil:
			return out, fmt.Errorf("video encoder: rung %d: receive: %w", e.idx, err)
		}
		f, err := e.frame(epoch, track)
		e.pkt.Unref()
		if err != nil {
			return out, err
		}
		out = append(out, Output{Rung: e.idx, F: f})
	}
}

// frame turns the current packet into a Frame of the rung's codec, with
// the Config of the build's first keyframe: its NAL units without
// parameter sets and AUD (H.264: SPS, PPS; H.265: VPS, SPS, PPS), or its
// OBUs without temporal delimiter and sequence header, with DTS set to PTS
// (AV1: every temporal unit shows one frame, in order).
func (e *rungEncoder) frame(epoch uint32, track int) (media.Frame, error) {
	var (
		data [][]byte
		key  bool
		err  error
	)
	dts := e.pkt.Dts()
	switch e.codec {
	case media.CodecAV1:
		data, key, err = e.av1Units()
		dts = e.pkt.Pts()
	case media.CodecH264, media.CodecH265, media.CodecAAC:
		data, key, err = e.nalUnits()
	}
	if err != nil {
		return media.Frame{}, err
	}
	return media.Frame{
		Track:  track,
		Config: e.cfg,
		PTS:    e.pkt.Pts(),
		DTS:    dts,
		Key:    key,
		Data:   data,
		Epoch:  epoch,
	}, nil
}

// nalUnits returns the current packet's H.264 or H.265 NAL units without
// parameter sets and AUD, and whether it is a key; the build's first key
// makes the Config from its parameter sets.
func (e *rungEncoder) nalUnits() (data [][]byte, key bool, err error) {
	nals := splitAnnexB(e.pkt.Data())
	key = e.pkt.Flags().Has(astiav.PacketFlagKey)
	if e.cfg == nil {
		if !key {
			return nil, false, fmt.Errorf("video encoder: rung %d: first packet is not a keyframe", e.idx)
		}
		cfg, err := e.paramConfig(nals)
		if err != nil {
			return nil, false, fmt.Errorf("video encoder: rung %d: %w", e.idx, err)
		}
		e.cfg = e.cache.Stable(0, cfg)
	}
	data = make([][]byte, 0, len(nals))
	for _, n := range nals {
		if !e.isParamSet(n) {
			data = append(data, n)
		}
	}
	return data, key, nil
}

// isParamSet reports whether n is a parameter set or an AUD of the rung's
// codec, which live only in the Config.
func (e *rungEncoder) isParamSet(n []byte) bool {
	if e.codec == media.CodecH265 {
		switch h265Type(n) {
		case nalHEVCVPS, nalHEVCSPS, nalHEVCPPS, nalHEVCAUD:
			return true
		}
		return false
	}
	switch h264Type(n) {
	case nalSPS, nalPPS, nalAUD:
		return true
	}
	return false
}

// paramConfig makes the Config of a key's parameter sets.
func (e *rungEncoder) paramConfig(nals [][]byte) (*media.TrackConfig, error) {
	var vps, sps, pps [][]byte
	for _, n := range nals {
		if e.codec == media.CodecH265 {
			switch h265Type(n) {
			case nalHEVCVPS:
				vps = append(vps, n)
			case nalHEVCSPS:
				sps = append(sps, n)
			case nalHEVCPPS:
				pps = append(pps, n)
			}
			continue
		}
		switch h264Type(n) {
		case nalSPS:
			sps = append(sps, n)
		case nalPPS:
			pps = append(pps, n)
		}
	}
	if e.codec == media.CodecH265 {
		return media.NewH265Config(vps, sps, pps)
	}
	return media.NewH264Config(sps, pps)
}

// av1Units returns the current packet's OBUs without temporal delimiter and
// sequence header, one per element, and whether it starts a shown key
// frame; the build's first key makes the Config from its sequence header.
func (e *rungEncoder) av1Units() (data [][]byte, key bool, err error) {
	obus, err := av1.Split(e.pkt.Data())
	if err != nil {
		return nil, false, fmt.Errorf("video encoder: rung %d: %w", e.idx, err)
	}
	if e.cfg == nil {
		cfg, err := av1Config(obus)
		if err != nil {
			return nil, false, fmt.Errorf("video encoder: rung %d: first packet: %w", e.idx, err)
		}
		if !av1.KeyFrame(cfg.SeqHeader, obus) {
			return nil, false, fmt.Errorf("video encoder: rung %d: first packet is not a keyframe", e.idx)
		}
		e.cfg = e.cache.Stable(0, cfg)
	}
	key = av1.KeyFrame(e.cfg.SeqHeader, obus)
	data = make([][]byte, 0, len(obus))
	for _, o := range obus {
		switch o.Type {
		case av1.OBUTemporalDelimiter, av1.OBUSequenceHeader:
		default:
			data = append(data, o.Data)
		}
	}
	return data, key, nil
}

func (e *rungEncoder) release() {
	e.shape.free()
	if e.pkt != nil {
		e.pkt.Free()
	}
	if e.cc != nil {
		e.cc.Free()
		openRungs.Add(-1)
	}
	e.pkt, e.cc = nil, nil
}
