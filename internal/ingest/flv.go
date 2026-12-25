package ingest

import (
	"bytes"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/Eyevinn/mp4ff/avc"
	"github.com/Eyevinn/mp4ff/hevc"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/unwrap"
)

// Tracks of an RTMP input.
const (
	flvVideoTrack = 0
	flvAudioTrack = 1
)

const (
	// holdSpan is the source time a session's first video frames are held
	// for at most, to learn the initial DTS shift: one second of video. It
	// is also how long the audio held with them waits at most, on its own
	// time, and how much audio must be out before the video for none to be
	// held.
	holdSpan = media.ClockRate
	// maxHeldFrames and maxHeldBytes bound the hold for a publisher whose
	// timestamps do not advance and that sends no second keyframe. They
	// count every frame the session's hold has taken, the audio held with
	// the video included.
	maxHeldFrames = 512
	maxHeldBytes  = 16 << 20
	// holdWallSpan bounds the hold in wall time, from the session's first
	// held frame: timestamps that do not advance never reach holdSpan, and
	// the frame bound is minutes at a low rate. A hold that stays open keeps
	// an input alive (Holder) while nothing reaches the hub.
	holdWallSpan = 2 * time.Second
)

// FourCC codec ids that onMetaData may carry as a number.
const (
	fourccAVCNum  = 0x61766331 // "avc1"
	fourccHEVCNum = 0x68766331 // "hvc1"
)

// flvFrames turns the FLV tags of one RTMP session into frames in source
// time: video on track 0, AAC audio on track 1. It is used by one goroutine;
// stats and announced are safe concurrently with it.
//
// Timestamps are the 32-bit RTMP milliseconds, unwrapped across audio and
// video together, times 90; only coded frames feed the unwrapper, since
// sequence headers and metadata are often stamped 0 mid-stream.
//
// Video PTS is DTS plus the composition offset; negative offsets are
// absorbed by a DTS shift s that only grows, learned over the session's
// first video frames, which are held until the second keyframe or holdSpan
// of source time (see push). Audio is placed on the AAC sample grid (see
// audioGrid). The audio that arrives while video is held is held with it,
// so that the session's first frames come out in the order the publisher
// sent them, unless it was already flowing (see push).
//
// lastHeld is safe concurrently with push: a reader reports through it that
// the session delivers while its frames are held (Holder).
//
// Configs come from the sequence headers and from in-band parameter sets,
// through the shared ConfigCache, so a repeated identical header keeps the
// config pointer. As in ts.Demuxer, a bad sequence header or parameter set
// invalidates the video config: frames are dropped (dropped_no_config)
// until a valid sequence header arrives or the in-band sets rebuild a valid
// config.
type flvFrames struct {
	cache *media.ConfigCache
	now   func() time.Time
	unw   *unwrap.Unwrapper

	// Video configuration: the codec of the last valid sequence header, its
	// parameter sets by ID (updated in band), the NAL length size of its
	// decoder configuration record and its classifier. vcfg is nil before
	// the first valid header and while the sets are invalid; the others are
	// kept then, so that in-band sets can repair the config.
	vcodec  media.Codec
	vcfg    *media.TrackConfig
	vsets   paramSets
	lenSize int
	cls     *media.NALClassifier

	// The initial hold: video frames keep their unshifted DTS until they
	// are released. held starts with a video frame; the audio that arrives
	// after it is held in arrival order. released is set once the shift is
	// learned: no frame is held after it. learning is set at the session's
	// first video frame, whose unshifted DTS is holdFrom; heldN, heldBytes
	// and heldKeys count what the hold has taken since, frames released
	// before its end included.
	released  bool
	learning  bool
	holdFrom  int64
	holdWall  time.Time // wall of the session's first video frame, which started the hold
	held      []heldFrame
	heldN     int
	heldBytes int
	heldKeys  int
	// audioFrom is the source time of the first audio frame held, when
	// heldAudio is set. audioFree is set when audio is not held, or no
	// longer: a second of it was out before the first video frame, or its
	// wait behind the video reached holdSpan. audioOutFrom and audioOutTo
	// are the source times of the first and the last audio frame returned
	// before the first video frame, when audioOut is set.
	heldAudio, audioFree, audioOut      bool
	audioFrom, audioOutFrom, audioOutTo int64
	// heldAt is when the newest frame still held was taken, by wall; nil
	// while none is held. wall is now unless the reader's now is not the
	// time of the push (publish://, whose now is a unit's arrival).
	heldAt atomic.Pointer[time.Time]
	wall   func() time.Time
	// shift is s in 90 kHz ticks; lastDTS is the shifted DTS of the last
	// video frame out, once videoOut is set; lateDelta is the sum of the
	// late increases of s since a frame last went above lastDTS on its own.
	shift, lastDTS, lateDelta int64
	videoOut                  bool

	acfg *media.TrackConfig
	grid audioGrid

	// firstTS and maxTS are the first and the largest unwrapped coded-frame
	// time, in ticks; haveTS tells whether there was one.
	firstTS, maxTS int64
	haveTS         bool

	metaVideo, metaAudio, seqVideo, seqAudio atomic.Bool
	n                                        flvCounters
}

type flvCounters struct {
	frames, unsupported, bad, noConfig, dtsShifts, dtsShiftLate,
	reanchors, droppedAhead, seqEnds atomic.Uint64
}

// heldFrame is a held frame: a video frame with its composition offset in
// ticks, or an audio frame.
type heldFrame struct {
	f     Frame
	cts   int64
	audio bool
}

// paramSets holds video parameter sets by ID, the newest per ID.
type paramSets struct {
	vps, sps, pps map[uint32][]byte
}

func newParamSets() paramSets {
	return paramSets{vps: map[uint32][]byte{}, sps: map[uint32][]byte{}, pps: map[uint32][]byte{}}
}

func (p paramSets) clone() paramSets {
	c := newParamSets()
	for id, b := range p.vps {
		c.vps[id] = b
	}
	for id, b := range p.sps {
		c.sps[id] = b
	}
	for id, b := range p.pps {
		c.pps[id] = b
	}
	return c
}

// of returns the map for a parameter-set role, nil for other NAL units.
func (p paramSets) of(r nalRole) map[uint32][]byte {
	switch r {
	case nalVPS:
		return p.vps
	case nalSPS:
		return p.sps
	case nalPPS:
		return p.pps
	case nalOther, nalAUD:
	}
	return nil
}

// nalRole is what a video NAL unit is to flvFrames.
type nalRole uint8

const (
	nalOther nalRole = iota
	nalVPS
	nalSPS
	nalPPS
	nalAUD
)

func roleOf(codec media.Codec, n []byte) nalRole {
	if len(n) == 0 {
		return nalOther
	}
	if codec == media.CodecH265 {
		switch (n[0] >> 1) & 0x3f {
		case 32:
			return nalVPS
		case 33:
			return nalSPS
		case 34:
			return nalPPS
		case 35:
			return nalAUD
		}
		return nalOther
	}
	switch n[0] & 0x1f {
	case 7:
		return nalSPS
	case 8:
		return nalPPS
	case 9:
		return nalAUD
	}
	return nalOther
}

// newFLVFrames returns the converter of one session. cache is shared by the
// sessions of one input; now stamps arrivals (nil means time.Now).
func newFLVFrames(cache *media.ConfigCache, now func() time.Time) *flvFrames {
	if now == nil {
		now = time.Now
	}
	return &flvFrames{cache: cache, now: now, wall: now, unw: unwrap.New(32), vsets: newParamSets()}
}

// lastHeld returns when the session took the newest of the frames it still
// holds, and false when it holds none. It is safe concurrently with push.
func (f *flvFrames) lastHeld() (time.Time, bool) {
	if at := f.heldAt.Load(); at != nil {
		return *at, true
	}
	return time.Time{}, false
}

// push converts one message and returns the frames it completes: none, one,
// or the held frames at the end of the hold. Unsupported codecs are
// counted (unsupported_tags) and skipped, as are frames before their kind's
// first sequence header or while the video config is invalid
// (dropped_no_config), and sequence ends. A tag that does not parse, or
// whose configuration or NAL units are invalid, is counted in bad_tags and
// skipped; push then returns an error describing it. A bad sequence header
// or parameter set also invalidates the video config (see flvFrames);
// otherwise the state is left as it was. The error is not terminal: later
// tags are converted as usual.
//
// The session's first video frames are held until the second keyframe, or
// until a frame 1 s of source time after the first, and released together
// with the shift s = max(0, −min composition offset) over them, so that B
// frames keep PTS ≥ DTS without dropping. Held frames keep the arrival of
// the push that received them.
//
// Audio is not shifted, but a frame that arrives while video is held is held
// behind it and released with it, in arrival order: passed through, a second
// of audio would reach the hub ahead of a second of video in a row, and a
// player that joined inside that second would start without audio. Audio
// before the session's first video frame, and all of it once the hold is
// over, is returned at once.
//
// The audio never waits without limit, and audio that already flows is not
// stopped:
//   - An audio frame 1 s of source time after the first one held releases
//     what is held, video included (a publisher whose video stops after one
//     frame), and audio is returned at once from then on. The shift is still
//     being learned: the video frames that follow are held, alone, until the
//     second keyframe or 1 s of source time after the session's first, as
//     they would have been, and released with the shift raised over them, so
//     a B frame is not dropped for the audio's sake.
//   - When 1 s of audio was returned before the session's first video frame
//     (a publisher whose video starts late), the audio is already on its way
//     to the hub and is not held at all.
//   - The frame and byte counts include the audio held, and end the hold for
//     good, as does 2 s of wall time since the session's first video frame
//     (a publisher whose timestamps do not advance), checked at each push.
func (f *flvFrames) push(m rtmp.Media) ([]Frame, error) {
	var (
		out []Frame
		err error
	)
	switch m.Type {
	case rtmp.MsgVideo:
		out, err = f.video(m)
	case rtmp.MsgAudio:
		out, err = f.audio(m)
	case rtmp.MsgDataAMF0:
		err = f.metadata(m.Payload)
	}
	if err != nil {
		f.n.bad.Add(1)
		return nil, err
	}
	f.n.frames.Add(uint64(len(out)))
	return out, nil
}

// flush releases the held frames, video and audio, in order, at the end of a
// session.
func (f *flvFrames) flush() []Frame {
	if f.released || len(f.held) == 0 {
		return nil
	}
	out := f.release(true)
	f.n.frames.Add(uint64(len(out)))
	return out
}

// sourceTime unwraps the RTMP time of a coded frame into ticks and records
// the span of source time seen.
func (f *flvFrames) sourceTime(ms uint32) int64 {
	ts := f.unw.Unwrap(uint64(ms)) * 90
	if !f.haveTS {
		f.firstTS, f.maxTS, f.haveTS = ts, ts, true
	}
	f.maxTS = max(f.maxTS, ts)
	return ts
}

// spanned is the source time covered by the coded frames pushed so far,
// sequence headers and metadata aside: the largest frame time minus the
// first.
func (f *flvFrames) spanned() int64 {
	return f.maxTS - f.firstTS
}

// announced reports the kinds the session announced: by onMetaData with a
// supported codec id (video 7, 12, or the FourCC avc1 or hvc1 as a number or
// a string; audio 10), or by a valid sequence header.
func (f *flvFrames) announced() (video, audio bool) {
	return f.metaVideo.Load() || f.seqVideo.Load(), f.metaAudio.Load() || f.seqAudio.Load()
}

// stats returns the session's counters.
func (f *flvFrames) stats() map[string]uint64 {
	return map[string]uint64{
		"frames":              f.n.frames.Load(),
		"unsupported_tags":    f.n.unsupported.Load(),
		"bad_tags":            f.n.bad.Load(),
		"dropped_no_config":   f.n.noConfig.Load(),
		"dts_shifts":          f.n.dtsShifts.Load(),
		"dts_shift_late":      f.n.dtsShiftLate.Load(),
		"audio_reanchors":     f.n.reanchors.Load(),
		"audio_dropped_ahead": f.n.droppedAhead.Load(),
		"sequence_ends":       f.n.seqEnds.Load(),
	}
}

func (f *flvFrames) video(m rtmp.Media) ([]Frame, error) {
	tag, err := rtmp.ParseVideoTag(m.Payload)
	if errors.Is(err, rtmp.ErrUnsupportedCodec) {
		f.n.unsupported.Add(1)
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("ingest: flv: video tag: %w", err)
	}
	codec := media.CodecH264
	switch tag.Codec {
	case rtmp.VideoHEVC:
		codec = media.CodecH265
	case rtmp.VideoAV1:
		// AV1 is not an input codec: skipped and counted, as an
		// unsupported codec is.
		f.n.unsupported.Add(1)
		return nil, nil
	case rtmp.VideoAVC:
	}
	switch tag.Kind {
	case rtmp.VideoSequenceStart:
		return nil, f.videoConfig(codec, tag.Data)
	case rtmp.VideoCodedFrames:
		return f.videoFrame(codec, m.Timestamp, tag)
	case rtmp.VideoSequenceEnd:
		f.n.seqEnds.Add(1)
	case rtmp.VideoMetadata, rtmp.VideoCommand:
	}
	return nil, nil
}

// videoConfig applies a sequence header. The record is authoritative: its
// parameter sets replace the stored ones, in-band sets included. An empty
// header is ignored. A bad one invalidates the config and keeps the rest.
func (f *flvFrames) videoConfig(codec media.Codec, rec []byte) error {
	if len(rec) == 0 {
		return nil
	}
	sets, lenSize, err := decodeRecord(codec, rec)
	if err != nil {
		f.vcfg = nil
		return fmt.Errorf("ingest: flv: %v decoder configuration record: %w", codec, err)
	}
	cfg, err := f.buildVideoConfig(codec, sets)
	if err != nil {
		f.vcfg = nil
		return err
	}
	if codec != f.vcodec || f.cls == nil {
		f.cls = media.NewNALClassifier(codec)
	}
	f.vcodec, f.vcfg, f.vsets, f.lenSize = codec, cfg, sets, lenSize
	f.seqVideo.Store(true)
	return nil
}

// buildVideoConfig builds the config of sets and returns the cached pointer
// when it equals the previous one.
func (f *flvFrames) buildVideoConfig(codec media.Codec, sets paramSets) (*media.TrackConfig, error) {
	var (
		cfg *media.TrackConfig
		err error
	)
	if codec == media.CodecH265 {
		cfg, err = media.NewH265Config(values(sets.vps), values(sets.sps), values(sets.pps))
	} else {
		cfg, err = media.NewH264Config(values(sets.sps), values(sets.pps))
	}
	if err != nil {
		return nil, fmt.Errorf("ingest: flv: %w", err)
	}
	return f.cache.Stable(flvVideoTrack, cfg), nil
}

func values(m map[uint32][]byte) [][]byte {
	out := make([][]byte, 0, len(m))
	for _, b := range m {
		out = append(out, b)
	}
	return out
}

// decodeRecord returns the parameter sets and the NAL length size of an
// AVC or HEVC decoder configuration record. mp4ff decodes only 4-byte
// lengths, so the length field is read here and set to 4 on a copy before
// decoding. NAL units of other types in the record are ignored. Both
// records allow lengthSizeMinusOne 0, 1 and 3; 2 (3-byte lengths) is
// accepted as deliberate leniency, since splitNALUs handles any size.
func decodeRecord(codec media.Codec, rec []byte) (paramSets, int, error) {
	b := bytes.Clone(rec)
	var nalus [][]byte
	var lenSize int
	if codec == media.CodecH265 {
		const lenByte = 21
		if len(b) <= lenByte+1 {
			return paramSets{}, 0, errors.New("record too short")
		}
		lenSize = int(b[lenByte]&3) + 1
		b[lenByte] |= 3
		dcr, err := hevc.DecodeHEVCDecConfRec(b)
		if err != nil {
			return paramSets{}, 0, err
		}
		for _, a := range dcr.NaluArrays {
			nalus = append(nalus, a.Nalus...)
		}
	} else {
		const lenByte = 4
		if len(b) <= lenByte {
			return paramSets{}, 0, errors.New("record too short")
		}
		lenSize = int(b[lenByte]&3) + 1
		b[lenByte] |= 3
		dcr, err := avc.DecodeAVCDecConfRec(b)
		// SPS extensions (high profiles) are not needed: the sets are read.
		if err != nil && !errors.Is(err, avc.ErrCannotParseAVCExtension) {
			return paramSets{}, 0, err
		}
		nalus = append(append(nalus, dcr.SPSnalus...), dcr.PPSnalus...)
	}
	sets := newParamSets()
	for _, n := range nalus {
		m := sets.of(roleOf(codec, n))
		if m == nil {
			continue
		}
		id, err := media.ParamSetID(codec, n)
		if err != nil {
			return paramSets{}, 0, err
		}
		m[id] = n
	}
	return sets, lenSize, nil
}

// splitNALUs splits length-prefixed NAL units with size-byte lengths.
func splitNALUs(b []byte, size int) ([][]byte, error) {
	var out [][]byte
	for len(b) > 0 {
		if len(b) < size {
			return nil, errors.New("ingest: flv: truncated NAL unit length")
		}
		var n uint64
		for _, c := range b[:size] {
			n = n<<8 | uint64(c)
		}
		b = b[size:]
		if n > uint64(len(b)) {
			return nil, fmt.Errorf("ingest: flv: NAL unit of %d bytes exceeds the %d left", n, len(b))
		}
		if n > 0 {
			out = append(out, b[:n])
		}
		b = b[n:]
	}
	return out, nil
}

// videoFrame converts coded frames: parameter sets move into the config,
// AUDs are dropped and the rest is timed. In-band sets are read even while
// the config is invalid, and any set arriving then retries the build.
func (f *flvFrames) videoFrame(codec media.Codec, ms uint32, tag rtmp.VideoTag) ([]Frame, error) {
	dts := f.sourceTime(ms)
	if f.lenSize == 0 || codec != f.vcodec {
		f.n.noConfig.Add(1)
		return nil, nil
	}
	nalus, err := splitNALUs(tag.Data, f.lenSize)
	if err != nil {
		return nil, err
	}
	data := make([][]byte, 0, len(nalus))
	sets, changed, retry := f.vsets, false, false
	var badSet error
	for _, n := range nalus {
		role := roleOf(codec, n)
		m := sets.of(role)
		switch {
		case role == nalAUD:
			continue
		case m == nil:
			data = append(data, n)
			continue
		}
		id, err := media.ParamSetID(codec, n)
		if err != nil {
			badSet = err
			continue
		}
		retry = true
		if bytes.Equal(m[id], n) {
			continue
		}
		if !changed {
			sets, changed = sets.clone(), true
			m = sets.of(role)
		}
		m[id] = n
	}
	f.vsets = sets
	switch {
	case badSet != nil:
		// The slices may depend on the set that was lost.
		f.vcfg = nil
		return nil, fmt.Errorf("ingest: flv: in-band parameter set: %w", badSet)
	case changed || retry && f.vcfg == nil:
		cfg, err := f.buildVideoConfig(codec, sets)
		if err != nil {
			f.vcfg = nil
			return nil, err
		}
		f.vcfg = cfg
	}
	if f.vcfg == nil {
		f.n.noConfig.Add(1)
		return nil, nil
	}
	if len(data) == 0 {
		return nil, nil
	}
	cts := int64(tag.CompTime) * 90
	pts := dts + cts
	key, rasl := f.cls.Classify(data, pts)
	fr := Frame{
		Frame:   media.Frame{Track: flvVideoTrack, Config: f.vcfg, PTS: pts, DTS: dts, Key: key, RASL: rasl, Data: data},
		Arrival: f.now(),
	}
	return f.timeVideo(fr, cts), nil
}

// timeVideo applies the DTS shift to a frame whose DTS is unshifted, holding
// it while the initial shift is being learned.
func (f *flvFrames) timeVideo(fr Frame, cts int64) []Frame {
	if !f.released {
		if !f.learning {
			// The session's first video frame. Audio that has been out for
			// holdSpan is flowing already: holding it now would stop it.
			f.learning, f.holdFrom, f.holdWall = true, fr.DTS, f.wall()
			f.audioFree = f.audioOut && f.audioOutTo-f.audioOutFrom >= holdSpan
		}
		f.hold(heldFrame{f: fr, cts: cts})
		if fr.Key {
			f.heldKeys++
		}
		// held starts with a video frame: audio is held only behind one.
		if f.heldKeys >= 2 || fr.DTS-f.holdFrom >= holdSpan || f.holdOver() {
			return f.release(true)
		}
		return nil
	}
	if cts < -f.shift {
		f.raiseShift(-cts)
	}
	if fr, ok := f.place(fr); ok {
		return []Frame{fr}
	}
	return nil
}

// raiseShift raises s to shift. Once a video frame is out it is a late
// increase: frames from here on map lower by the increase, so those still
// below the last DTS out are raised past it (place). The increases add up
// until a frame goes above lastDTS on its own.
func (f *flvFrames) raiseShift(shift int64) {
	if f.videoOut {
		f.lateDelta += shift - f.shift
	}
	f.shift = shift
	f.n.dtsShifts.Add(1)
}

// place gives fr, a video frame whose DTS is unshifted, its DTS out; false
// when a late increase of s left it no DTS between the last one out and its
// PTS (dts_shift_late).
func (f *flvFrames) place(fr Frame) (Frame, bool) {
	dts := fr.DTS - f.shift
	switch {
	case dts > f.lastDTS:
		f.lateDelta = 0
	case f.lastDTS-dts < f.lateDelta:
		dts = f.lastDTS + 1
		if dts > fr.PTS {
			f.n.dtsShiftLate.Add(1)
			return Frame{}, false
		}
	}
	fr.DTS = dts
	f.lastDTS, f.videoOut = dts, true
	return fr, true
}

// hold takes h into the hold.
func (f *flvFrames) hold(h heldFrame) {
	f.held = append(f.held, h)
	f.heldN++
	for _, b := range h.f.Data {
		f.heldBytes += len(b)
	}
	at := f.wall()
	f.heldAt.Store(&at)
}

// holdAudio holds fr, an audio frame of source time ts that arrived while
// video is held. When the audio held has spanned holdSpan, what is held is
// released and audio is held no more, while the shift is still learned (see
// push); a full hold ends for good.
func (f *flvFrames) holdAudio(fr Frame, ts int64) []Frame {
	if !f.heldAudio {
		f.heldAudio, f.audioFrom = true, ts
	}
	f.hold(heldFrame{f: fr, audio: true})
	switch {
	case f.holdOver():
		return f.release(true)
	case ts-f.audioFrom >= holdSpan:
		f.audioFree = true
		return f.release(false)
	}
	return nil
}

// holdOver reports whether the hold has reached its frame or byte bound, or
// holdWallSpan of wall time since the session's first video frame.
func (f *flvFrames) holdOver() bool {
	return f.heldN >= maxHeldFrames || f.heldBytes >= maxHeldBytes || f.wall().Sub(f.holdWall) >= holdWallSpan
}

// release returns the held frames in order, the video with the shift learned
// over them; done ends the hold for good. Audio takes no part in the shift:
// its composition offset is none, its DTS stays, and the last video DTS out
// is a video frame's. After a release that did not end the hold, the shift
// may be raised over video frames that follow ones already out: those go
// through place like any frame after a late increase.
func (f *flvFrames) release(done bool) []Frame {
	minCTS := int64(0)
	for _, h := range f.held {
		if !h.audio {
			minCTS = min(minCTS, h.cts)
		}
	}
	if -minCTS > f.shift {
		f.raiseShift(-minCTS)
	}
	out := make([]Frame, 0, len(f.held))
	for _, h := range f.held {
		if h.audio {
			out = append(out, h.f)
			continue
		}
		if fr, ok := f.place(h.f); ok {
			out = append(out, fr)
		}
	}
	f.held, f.released = nil, done
	f.heldAudio, f.audioFrom = false, 0
	f.heldAt.Store(nil)
	return out
}

func (f *flvFrames) audio(m rtmp.Media) ([]Frame, error) {
	tag, err := rtmp.ParseAudioTag(m.Payload)
	if errors.Is(err, rtmp.ErrUnsupportedCodec) {
		f.n.unsupported.Add(1)
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("ingest: flv: audio tag: %w", err)
	}
	if tag.SequenceHeader {
		// Encoders may send an empty header before they know the ASC.
		if len(tag.Data) == 0 {
			return nil, nil
		}
		cfg, err := media.NewAACConfig(tag.Data)
		if err != nil {
			return nil, fmt.Errorf("ingest: flv: %w", err)
		}
		f.acfg = f.cache.Stable(flvAudioTrack, cfg)
		f.seqAudio.Store(true)
		return nil, nil
	}
	rtmpPTS := f.sourceTime(m.Timestamp)
	if f.acfg == nil {
		f.n.noConfig.Add(1)
		return nil, nil
	}
	if len(tag.Data) == 0 {
		return nil, errors.New("ingest: flv: empty AAC frame")
	}
	pts, keep, reanchored := f.grid.place(rtmpPTS, f.acfg.SampleRate)
	if reanchored {
		f.n.reanchors.Add(1)
	}
	if !keep {
		f.n.droppedAhead.Add(1)
		return nil, nil
	}
	fr := Frame{
		Frame:   media.Frame{Track: flvAudioTrack, Config: f.acfg, PTS: pts, DTS: pts, Key: true, Data: [][]byte{tag.Data}},
		Arrival: f.now(),
	}
	if !f.released && !f.audioFree && len(f.held) > 0 {
		return f.holdAudio(fr, rtmpPTS), nil
	}
	if !f.learning {
		if !f.audioOut {
			f.audioOut, f.audioOutFrom = true, rtmpPTS
		}
		f.audioOutTo = max(f.audioOutTo, rtmpPTS)
	}
	return []Frame{fr}, nil
}

// metadata reads the codec ids of onMetaData for announced. Other data
// messages are ignored.
func (f *flvFrames) metadata(b []byte) error {
	vals, err := rtmp.DecodeAMF0(b)
	if err != nil {
		return fmt.Errorf("ingest: flv: metadata: %w", err)
	}
	if len(vals) > 0 && vals[0] == "@setDataFrame" {
		vals = vals[1:]
	}
	if len(vals) < 2 || vals[0] != "onMetaData" {
		return nil
	}
	var props rtmp.Object
	switch v := vals[1].(type) {
	case rtmp.Object:
		props = v
	case rtmp.ECMAArray:
		props = rtmp.Object(v)
	default:
		return nil
	}
	if v, ok := props.Get("videocodecid"); ok && supportedVideoID(v) {
		f.metaVideo.Store(true)
	}
	if v, ok := props.Get("audiocodecid"); ok && v == any(float64(10)) {
		f.metaAudio.Store(true)
	}
	return nil
}

// supportedVideoID reports an onMetaData videocodecid of H.264 or H.265: the
// legacy ids 7 and 12, or the FourCC as a number or a string.
func supportedVideoID(v any) bool {
	switch x := v.(type) {
	case float64:
		return x == 7 || x == 12 || x == fourccAVCNum || x == fourccHEVCNum
	case string:
		return x == "avc1" || x == "hvc1"
	}
	return false
}
