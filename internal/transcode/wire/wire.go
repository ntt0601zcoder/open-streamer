package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// Version is the protocol version a Hello announces.
const Version = 4

// MaxMessage is the largest envelope, in bytes after the 4-byte length.
const MaxMessage = 32 << 20

// MaxRungs is the most rungs a Configure carries.
const MaxRungs = 64

// Errors returned by the Reader and Writer.
var (
	// ErrTooLarge means a message exceeds MaxMessage.
	ErrTooLarge = errors.New("wire: message too large")
	// ErrMalformed means the bytes are not a valid message.
	ErrMalformed = errors.New("wire: malformed message")
	// ErrLimit means the Writer refused a message that the Reader would
	// reject for one of its limits: too many NAL units, parameter sets,
	// rungs or stats entries, an integer outside the field's range, a
	// watermark text, watermark image, watermark font, shot JPEG, or a
	// rung's encoder name, profile or level over its size limit, or more
	// than MaxMessage bytes (then also ErrTooLarge).
	// Nothing was written; the stream is still usable.
	ErrLimit = errors.New("wire: message exceeds a protocol limit")
	// ErrConfigTable means the Writer has sent as many distinct configs as
	// a Reader tracks, and refused a frame with a new one. Nothing was
	// written, but no frame with a new config can follow on this stream:
	// the peer must start over with a fresh Writer and Reader. It does not
	// wrap ErrLimit.
	ErrConfigTable = errors.New("wire: config table full")
)

// Limits that keep a hostile peer from forcing large allocations.
const (
	maxConfigs   = 1 << 16 // distinct configs one Writer or Reader tracks
	maxNALs      = 1 << 16
	maxParamSets = 256
	maxStatsLen  = 64
	maxEncoder   = 16 // bytes of a rung's encoder name, profile or level
	maxInt       = math.MaxInt32
	readChunk    = 1 << 20 // body buffer pre-allocation cap before data arrives
)

// Envelope field numbers, one per message type.
const (
	fHello         = 1
	fConfigure     = 2
	fFrame         = 3
	fDiscontinuity = 4
	fStats         = 5
	fError         = 6
	fStop          = 7
	fSetWatermark  = 8
	fShot          = 9
	fSetAudioGain  = 10
)

// Message is one wire message: Hello, Configure, Frame, Discontinuity, Stats,
// Error, Stop, SetWatermark, Shot or SetAudioGain. Read returns them by value.
type Message interface{ isMessage() }

// Hello is the first message, child to host.
type Hello struct {
	Version uint32
	PID     int
}

// Configure is sent once, host to child. A nil Audio means the child has no
// audio to encode, a nil Watermark no overlay and a nil Thumbnail no shots.
// A Configure with no rungs and no audio but a Thumbnail asks for shots
// only. Deinterlace is the deinterlacer run before every rung and shot, and
// KeyframeTicks the host's keyframe interval in 90 kHz ticks, from which
// the child sets its encoders' own interval; 0 means none: the rungs key
// where Frame.ForceKey asks, and at least every 600 frames. The wire checks
// only its size limits; the host and the child call Validate on the
// watermark and thumbnail, and the child checks the rest.
type Configure struct {
	Rungs         []Rung
	Audio         *AudioEncode
	Watermark     *picture.Watermark // nil: none
	Thumbnail     *picture.Thumbnail // nil: none
	Deinterlace   picture.Deinterlace
	KeyframeTicks int64
}

// Rung is one video rendition to encode. BFrames -1 means none, 0 means the
// encoder default. Encoder is "", a software encoder or "nvenc"; "" means
// the codec's software encoder (internal/codecs). NoFallback makes an NVENC
// rung that cannot be opened fail the build instead of encoding with the
// software encoder (R-E9). Width and Height are the shape, either 0 for
// "follow the source's aspect", and Resize how both are met. FPSNum/FPSDen
// is the rung's framerate, 0 the source's. Codec 0 means H.264, and Profile
// and Level "" the codec's default and the encoder's choice.
type Rung struct {
	Height, BitrateKbps, MaxBitrateKbps, BFrames int
	Preset, Encoder                              string
	NoFallback                                   bool
	Width                                        int
	Resize                                       picture.Resize
	FPSNum, FPSDen                               int
	Codec                                        media.Codec
	Profile, Level                               string
}

// AudioEncode asks for AAC re-encoding. GainTenths is the gain on the
// decoded samples, in tenths of a dB; 0 leaves them alone.
type AudioEncode struct{ BitrateKbps, SampleRate, Channels, GainTenths int }

// Frame carries one access unit. Host to child, Rung is -1. Child to host,
// Rung is the rung index, or -1 for audio. ForceKey, host to child only,
// asks for an IDR at this frame's PTS in every rung.
type Frame struct {
	Rung     int
	F        media.Frame
	ForceKey bool
}

// Discontinuity tells the child to drain and resume at the next key frame,
// host to child.
type Discontinuity struct{}

// SetWatermark replaces the overlay of a running child, host to child. A nil
// W removes it.
type SetWatermark struct{ W *picture.Watermark }

// SetAudioGain replaces the audio gain of a running child, host to child,
// in tenths of a dB.
type SetAudioGain struct{ Tenths int }

// Shot carries one thumbnail, child to host.
type Shot struct{ S picture.Shot }

// Stats is sent by the child every second. Every counter is cumulative
// over the child's life. Out has one entry per rung: the video frames
// written. EncodeNanos has one entry per rung: the wall time spent in the
// pipeline's calls, which encode the rungs one after another after a shared
// decode, so every rung reports the same total. The media counters mirror
// the native pipeline's: DroppedTracks (video tracks other than the first),
// Reanchors (forward audio re-anchors), AudioDropped (input audio samples
// dropped for backward drift), AudioCorrupt and VideoCorrupt (frames the
// decoders rejected and skipped). EncoderFallbacks counts rungs that fell
// back from the requested encoder to the software one, Thumbnails the shots
// sent and ThumbnailsFailed the shots that could not be made. BFramesCapped
// counts NVENC rungs whose B-frames were capped at the device's maximum.
type Stats struct {
	In          uint64
	Out         []uint64
	EncodeNanos []int64

	DroppedTracks, Reanchors, AudioDropped uint64
	AudioCorrupt, VideoCorrupt             uint64

	EncoderFallbacks, Thumbnails, ThumbnailsFailed uint64

	BFramesCapped uint64
}

// ErrorCode says what kind of failure an Error reports.
type ErrorCode uint32

// Error codes. A Reader reads a code it does not know as ErrorOther.
const (
	ErrorOther          ErrorCode = iota
	ErrorEncoderRefused           // a no_fallback rung could not open its encoder (R-E9)
	ErrorConfig                   // a Configure field the child does not implement; this version's implements all
)

// Error reports a child failure.
type Error struct {
	Rung    int
	Message string
	Fatal   bool
	Code    ErrorCode
}

// Stop asks the child to flush and exit, host to child.
type Stop struct{}

func (Hello) isMessage()         {}
func (Configure) isMessage()     {}
func (Frame) isMessage()         {}
func (Discontinuity) isMessage() {}
func (Stats) isMessage()         {}
func (Error) isMessage()         {}
func (Stop) isMessage()          {}
func (SetWatermark) isMessage()  {}
func (Shot) isMessage()          {}
func (SetAudioGain) isMessage()  {}

// Writer encodes messages. It is safe for concurrent use; each Write is one
// io.Writer call.
type Writer struct {
	mu        sync.Mutex
	w         io.Writer
	configs   map[*media.TrackConfig]uint32
	configCap int // distinct configs this Writer may send; tests lower it
	buf       []byte
}

// NewWriter returns a Writer on w.
func NewWriter(w io.Writer) *Writer {
	return &Writer{w: w, configs: make(map[*media.TrackConfig]uint32), configCap: maxConfigs}
}

// Write encodes m. A Frame's config is included the first time this Writer
// sees its pointer, and referenced by ID afterwards. A message the Reader
// would reject for one of its limits is refused with an error wrapping
// ErrLimit, before anything is written.
func (w *Writer) Write(m Message) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	body := append(w.buf[:0], 0, 0, 0, 0) // reserve the length prefix
	var (
		newCfg *media.TrackConfig
		newID  uint32
		err    error
	)
	switch v := m.(type) {
	case Hello:
		if err = int32s("hello pid", v.PID); err == nil {
			body = appendEnvelope(body, fHello, appendHello(nil, v))
		}
	case Configure:
		body, err = appendConfigure(body, v)
	case Frame:
		var b []byte
		b, newCfg, newID, err = w.appendFrame(nil, v)
		if err == nil {
			body = appendEnvelope(body, fFrame, b)
		}
	case Discontinuity:
		body = appendEnvelope(body, fDiscontinuity, nil)
	case Stats:
		if len(v.Out) > maxStatsLen || len(v.EncodeNanos) > maxStatsLen {
			err = limit("stats: %d out, %d encode_nanos entries, at most %d", len(v.Out), len(v.EncodeNanos), maxStatsLen)
		} else {
			body = appendEnvelope(body, fStats, appendStats(nil, v))
		}
	case Error:
		if err = int32s("error rung", v.Rung); err == nil {
			body = appendEnvelope(body, fError, appendError(nil, v))
		}
	case Stop:
		body = appendEnvelope(body, fStop, nil)
	case SetWatermark:
		body, err = appendSetWatermark(body, v)
	case Shot:
		var b []byte
		if b, err = appendShot(nil, v.S); err == nil {
			body = appendEnvelope(body, fShot, b)
		}
	case SetAudioGain:
		if err = int32s("audio gain", v.Tenths); err == nil {
			body = appendEnvelope(body, fSetAudioGain, appendNonZero(nil, 1, v.Tenths))
		}
	default:
		err = fmt.Errorf("wire: write: unsupported message %T", m)
	}
	if err != nil {
		return err
	}
	n := len(body) - 4
	if n > MaxMessage {
		return fmt.Errorf("wire: write: %w: %w (%d bytes)", ErrLimit, ErrTooLarge, n)
	}
	binary.BigEndian.PutUint32(body, uint32(n))
	if cap(body) <= readChunk {
		w.buf = body[:0] // keep small buffers; let a huge frame's be collected
	}
	if _, err := w.w.Write(body); err != nil {
		return fmt.Errorf("wire: write: %w", err)
	}
	if newCfg != nil {
		w.configs[newCfg] = newID
	}
	return nil
}

func appendEnvelope(dst []byte, field protowire.Number, body []byte) []byte {
	dst = protowire.AppendTag(dst, field, protowire.BytesType)
	return protowire.AppendBytes(dst, body)
}

func appendUint(dst []byte, field protowire.Number, v uint64) []byte {
	dst = protowire.AppendTag(dst, field, protowire.VarintType)
	return protowire.AppendVarint(dst, v)
}

func appendSint(dst []byte, field protowire.Number, v int64) []byte {
	dst = protowire.AppendTag(dst, field, protowire.VarintType)
	return protowire.AppendVarint(dst, protowire.EncodeZigZag(v))
}

func appendBool(dst []byte, field protowire.Number, v bool) []byte {
	if !v {
		return dst
	}
	return appendUint(dst, field, 1)
}

func appendBytes(dst []byte, field protowire.Number, v []byte) []byte {
	dst = protowire.AppendTag(dst, field, protowire.BytesType)
	return protowire.AppendBytes(dst, v)
}

// appendBytesHead writes the tag and length of a bytes field of n bytes,
// whose value the caller appends next.
func appendBytesHead(dst []byte, field protowire.Number, n int) []byte {
	dst = protowire.AppendTag(dst, field, protowire.BytesType)
	return protowire.AppendVarint(dst, uint64(n))
}

// bytesLen is the encoded length of a bytes field of n bytes.
func bytesLen(field protowire.Number, n int) int {
	return protowire.SizeTag(field) + protowire.SizeBytes(n)
}

// appendEnvelopeHead writes the tag and length of an envelope whose body is
// n bytes, and grows dst so that the body fits without another copy.
func appendEnvelopeHead(dst []byte, field protowire.Number, n int) []byte {
	dst = appendBytesHead(dst, field, n)
	if cap(dst)-len(dst) >= n {
		return dst
	}
	// Not slices.Grow: its append of make([]byte, n) allocates a second n
	// bytes when the race detector is on.
	grown := make([]byte, len(dst), len(dst)+n)
	copy(grown, dst)
	return grown
}

// Hello: 1 version (varint), 2 pid (sint64).
func appendHello(dst []byte, h Hello) []byte {
	dst = appendUint(dst, 1, uint64(h.Version))
	return appendSint(dst, 2, int64(h.PID))
}

// limit returns an error wrapping ErrLimit.
func limit(format string, args ...any) error {
	return fmt.Errorf("wire: write: %w: "+format, append([]any{ErrLimit}, args...)...)
}

// nonNeg checks values the Reader reads as non-negative int32s.
func nonNeg(name string, vs ...int) error {
	for _, v := range vs {
		if v < 0 || v > maxInt {
			return limit("%s %d out of range", name, v)
		}
	}
	return nil
}

// int32s checks values the Reader reads as int32s.
func int32s(name string, vs ...int) error {
	for _, v := range vs {
		if v < math.MinInt32 || v > maxInt {
			return limit("%s %d out of range", name, v)
		}
	}
	return nil
}

// Configure: 1 rung (repeated bytes), 2 audio (bytes, absent = no audio),
// 3 watermark (bytes, absent = none), 4 thumbnail (bytes, absent = none),
// 5 deinterlace (varint, picture.Deinterlace), 6 keyframe_ticks (varint),
// each absent when zero.
// Rung: 1 height, 2 bitrate_kbps, 3 max_bitrate_kbps (varint),
// 4 bframes (sint64), 5 preset (string), 6 encoder (string, absent when
// empty), 7 no_fallback (bool, absent when false), then, each absent when
// zero or empty: 8 width (varint), 9 resize (varint, picture.Resize),
// 10 fps_num, 11 fps_den (varint), 12 codec (varint, media.Codec; absent
// means H.264), 13 profile, 14 level (string).
// AudioEncode: 1 bitrate_kbps, 2 sample_rate, 3 channels (varint),
// 4 gain_tenths (sint64, absent when zero).
// Absent means absent: a Configure without an encoder, watermark or
// thumbnail has the bytes of wire version 1, and one without the version 4
// fields those of version 3.
//
// appendConfigure appends the whole envelope to dst. The small fields are
// encoded first, so that the lengths are known and a watermark's image and
// font are copied once, straight into dst.
func appendConfigure(dst []byte, c Configure) ([]byte, error) {
	head, err := appendConfigureHead(nil, c)
	if err != nil {
		return nil, err
	}
	var wm watermarkEnc
	n := len(head)
	if c.Watermark != nil {
		if wm, err = newWatermarkEnc(c.Watermark); err != nil {
			return nil, err
		}
		n += bytesLen(3, wm.len())
	}
	var tail []byte
	if t := c.Thumbnail; t != nil {
		if err := int32s("thumbnail", t.IntervalSec, t.Height, t.Quality); err != nil {
			return nil, err
		}
		tail = appendBytes(nil, 4, appendThumbnail(nil, *t))
	}
	if c.KeyframeTicks < 0 || c.KeyframeTicks > maxInt {
		return nil, limit("keyframe_ticks %d out of range", c.KeyframeTicks)
	}
	if c.Deinterlace != picture.DeinterlaceOff {
		tail = appendUint(tail, 5, uint64(c.Deinterlace))
	}
	if c.KeyframeTicks != 0 {
		tail = appendUint(tail, 6, uint64(c.KeyframeTicks))
	}
	n += len(tail)
	dst = appendEnvelopeHead(dst, fConfigure, n)
	dst = append(dst, head...)
	if c.Watermark != nil {
		dst = appendBytesHead(dst, 3, wm.len())
		dst = wm.append(dst)
	}
	return append(dst, tail...), nil
}

// appendConfigureHead appends the rungs and the audio of c.
func appendConfigureHead(dst []byte, c Configure) ([]byte, error) {
	if len(c.Rungs) > MaxRungs {
		return nil, limit("%d rungs, at most %d", len(c.Rungs), MaxRungs)
	}
	for _, r := range c.Rungs {
		b, err := appendRung(nil, r)
		if err != nil {
			return nil, err
		}
		dst = appendBytes(dst, 1, b)
	}
	if a := c.Audio; a != nil {
		if err := nonNeg("audio", a.BitrateKbps, a.SampleRate, a.Channels); err != nil {
			return nil, err
		}
		var b []byte
		b = appendUint(b, 1, uint64(a.BitrateKbps))
		b = appendUint(b, 2, uint64(a.SampleRate))
		b = appendUint(b, 3, uint64(a.Channels))
		if err := int32s("audio gain", a.GainTenths); err != nil {
			return nil, err
		}
		b = appendNonZero(b, 4, a.GainTenths)
		dst = appendBytes(dst, 2, b)
	}
	return dst, nil
}

// appendRung appends the fields of one rung, or refuses it for a limit.
func appendRung(dst []byte, r Rung) ([]byte, error) {
	if err := nonNeg("rung", r.Height, r.BitrateKbps, r.MaxBitrateKbps, r.Width, r.FPSNum, r.FPSDen); err != nil {
		return nil, err
	}
	if err := int32s("rung bframes", r.BFrames); err != nil {
		return nil, err
	}
	for _, s := range []struct{ name, v string }{{"encoder name", r.Encoder}, {"profile", r.Profile}, {"level", r.Level}} {
		if len(s.v) > maxEncoder {
			return nil, limit("rung %s of %d bytes, at most %d", s.name, len(s.v), maxEncoder)
		}
	}
	dst = appendUint(dst, 1, uint64(r.Height))
	dst = appendUint(dst, 2, uint64(r.BitrateKbps))
	dst = appendUint(dst, 3, uint64(r.MaxBitrateKbps))
	dst = appendSint(dst, 4, int64(r.BFrames))
	dst = appendBytes(dst, 5, []byte(r.Preset))
	dst = appendString(dst, 6, r.Encoder)
	dst = appendBool(dst, 7, r.NoFallback)
	for i, v := range []uint64{uint64(r.Width), uint64(r.Resize), uint64(r.FPSNum), uint64(r.FPSDen), uint64(r.Codec)} {
		if v != 0 {
			dst = appendUint(dst, protowire.Number(8+i), v)
		}
	}
	dst = appendString(dst, 13, r.Profile)
	return appendString(dst, 14, r.Level), nil
}

// SetWatermark: 1 watermark (bytes, absent = remove).
//
// appendSetWatermark appends the whole envelope to dst, copying a
// watermark's image and font once, as appendConfigure does.
func appendSetWatermark(dst []byte, s SetWatermark) ([]byte, error) {
	if s.W == nil {
		return appendEnvelope(dst, fSetWatermark, nil), nil
	}
	wm, err := newWatermarkEnc(s.W)
	if err != nil {
		return nil, err
	}
	dst = appendEnvelopeHead(dst, fSetWatermark, bytesLen(1, wm.len()))
	dst = appendBytesHead(dst, 1, wm.len())
	return wm.append(dst), nil
}

// appendString writes a bytes field only when s is not empty.
func appendString(dst []byte, field protowire.Number, s string) []byte {
	if s == "" {
		return dst
	}
	return appendBytes(dst, field, []byte(s))
}

// appendNonZero writes a sint64 field only when v is not zero.
func appendNonZero(dst []byte, field protowire.Number, v int) []byte {
	if v == 0 {
		return dst
	}
	return appendSint(dst, field, int64(v))
}

// appendDouble writes *v as the varint of its bits; nil writes nothing.
func appendDouble(dst []byte, field protowire.Number, v *float64) []byte {
	if v == nil {
		return dst
	}
	return appendUint(dst, field, math.Float64bits(*v))
}

// Watermark: 1 text (string), 2 image (bytes), 3 position (varint, at most
// 255), 4 opacity_pct, 5 size_pct (sint64), 6 time_zone (string), 7 font
// (bytes), 8 margin_x_pct, 9 margin_y_pct (varint: the bits of an IEEE 754
// double). Each field is written only when it is not empty or zero, a margin
// whenever it is set, 0 included. Integers are signed so that an out-of-range value reaches Validate rather
// than the wire's limits.
//
// watermarkEnc is a watermark with its small fields encoded: pre (field 1)
// goes before the image and mid (fields 3 to 6, 8 and 9) between the image and the
// font, so that the length is known before the large fields are copied.
type watermarkEnc struct {
	w        *picture.Watermark
	pre, mid []byte
}

func newWatermarkEnc(w *picture.Watermark) (watermarkEnc, error) {
	if len(w.Text) > picture.MaxTextBytes {
		return watermarkEnc{}, limit("watermark text of %d bytes, at most %d", len(w.Text), picture.MaxTextBytes)
	}
	if len(w.Image) > picture.MaxImageBytes {
		return watermarkEnc{}, limit("watermark image of %d bytes, at most %d", len(w.Image), picture.MaxImageBytes)
	}
	if len(w.Font) > picture.MaxFontBytes {
		return watermarkEnc{}, limit("watermark font of %d bytes, at most %d", len(w.Font), picture.MaxFontBytes)
	}
	if err := int32s("watermark", w.OpacityPct, w.SizePct); err != nil {
		return watermarkEnc{}, err
	}
	e := watermarkEnc{w: w, pre: appendString(nil, 1, w.Text)}
	if w.Position != 0 {
		e.mid = appendUint(e.mid, 3, uint64(w.Position))
	}
	e.mid = appendNonZero(e.mid, 4, w.OpacityPct)
	e.mid = appendNonZero(e.mid, 5, w.SizePct)
	e.mid = appendString(e.mid, 6, w.TimeZone)
	e.mid = appendDouble(e.mid, 8, w.MarginXPct)
	e.mid = appendDouble(e.mid, 9, w.MarginYPct)
	return e, nil
}

// len is the encoded length of the watermark.
func (e watermarkEnc) len() int {
	n := len(e.pre) + len(e.mid)
	if len(e.w.Image) > 0 {
		n += bytesLen(2, len(e.w.Image))
	}
	if len(e.w.Font) > 0 {
		n += bytesLen(7, len(e.w.Font))
	}
	return n
}

// append appends the watermark's fields, e.len() bytes, to dst.
func (e watermarkEnc) append(dst []byte) []byte {
	dst = append(dst, e.pre...)
	if len(e.w.Image) > 0 {
		dst = appendBytes(dst, 2, e.w.Image)
	}
	dst = append(dst, e.mid...)
	if len(e.w.Font) > 0 {
		dst = appendBytes(dst, 7, e.w.Font)
	}
	return dst
}

// Thumbnail: 1 interval_sec, 2 height, 3 quality (sint64), each written only
// when not zero.
func appendThumbnail(dst []byte, t picture.Thumbnail) []byte {
	dst = appendNonZero(dst, 1, t.IntervalSec)
	dst = appendNonZero(dst, 2, t.Height)
	return appendNonZero(dst, 3, t.Quality)
}

// Shot: 1 pts (sint64), 2 epoch, 3 width, 4 height (varint), 5 jpeg (bytes,
// absent when empty).
func appendShot(dst []byte, s picture.Shot) ([]byte, error) {
	if len(s.JPEG) > picture.MaxShotBytes {
		return nil, limit("shot of %d bytes, at most %d", len(s.JPEG), picture.MaxShotBytes)
	}
	if err := nonNeg("shot size", s.Width, s.Height); err != nil {
		return nil, err
	}
	dst = appendSint(dst, 1, s.PTS)
	dst = appendUint(dst, 2, uint64(s.Epoch))
	dst = appendUint(dst, 3, uint64(s.Width))
	dst = appendUint(dst, 4, uint64(s.Height))
	if len(s.JPEG) > 0 {
		dst = appendBytes(dst, 5, s.JPEG)
	}
	return dst, nil
}

// Frame: 1 rung (sint64), 2 track (varint), 3 epoch (varint), 4 pts (sint64),
// 5 dts (sint64), 6 key (bool), 7 rasl (bool), 8 data (repeated bytes),
// 9 config_id (varint, 0 = no config), 10 config (bytes, first use of an ID),
// 11 force_key (bool, absent when false).
// Config: 1 codec (varint), 2 vps, 3 sps, 4 pps (repeated bytes), 5 asc
// (bytes), 6 seq_header (bytes, AV1's sequence header OBU).
func (w *Writer) appendFrame(dst []byte, v Frame) (b []byte, newCfg *media.TrackConfig, newID uint32, err error) {
	if err = nonNeg("track", v.F.Track); err != nil {
		return nil, nil, 0, err
	}
	if err = int32s("frame rung", v.Rung); err != nil {
		return nil, nil, 0, err
	}
	if len(v.F.Data) > maxNALs {
		return nil, nil, 0, limit("%d NAL units, at most %d", len(v.F.Data), maxNALs)
	}
	dst = appendSint(dst, 1, int64(v.Rung))
	dst = appendUint(dst, 2, uint64(v.F.Track))
	dst = appendUint(dst, 3, uint64(v.F.Epoch))
	dst = appendSint(dst, 4, v.F.PTS)
	dst = appendSint(dst, 5, v.F.DTS)
	dst = appendBool(dst, 6, v.F.Key)
	dst = appendBool(dst, 7, v.F.RASL)
	for _, d := range v.F.Data {
		dst = appendBytes(dst, 8, d)
	}
	if c := v.F.Config; c != nil {
		id, seen := w.configs[c]
		if !seen {
			if len(w.configs) >= w.configCap {
				return nil, nil, 0, fmt.Errorf("wire: write: %w: %d distinct configs sent", ErrConfigTable, len(w.configs))
			}
			if c.Codec.Kind() == 0 {
				return nil, nil, 0, fmt.Errorf("wire: write: config has unknown codec %d", c.Codec)
			}
			if n := max(len(c.VPS), len(c.SPS), len(c.PPS)); n > maxParamSets {
				return nil, nil, 0, limit("config: %d parameter sets of one kind, at most %d", n, maxParamSets)
			}
			id = uint32(len(w.configs)) + 1
			newCfg, newID = c, id
		}
		dst = appendUint(dst, 9, uint64(id))
		if !seen {
			dst = appendBytes(dst, 10, appendConfig(nil, c))
		}
	}
	return appendBool(dst, 11, v.ForceKey), newCfg, newID, nil
}

func appendConfig(dst []byte, c *media.TrackConfig) []byte {
	dst = appendUint(dst, 1, uint64(c.Codec))
	for _, s := range c.VPS {
		dst = appendBytes(dst, 2, s)
	}
	for _, s := range c.SPS {
		dst = appendBytes(dst, 3, s)
	}
	for _, s := range c.PPS {
		dst = appendBytes(dst, 4, s)
	}
	if len(c.ASC) > 0 {
		dst = appendBytes(dst, 5, c.ASC)
	}
	if len(c.SeqHeader) > 0 {
		dst = appendBytes(dst, 6, c.SeqHeader)
	}
	return dst
}

// Stats: 1 in (varint), 2 out (repeated varint, one per rung),
// 3 encode_nanos (repeated sint64, one per rung), then the media counters,
// each a varint written only when non-zero: 4 dropped_tracks, 5 reanchors,
// 6 audio_dropped, 7 audio_corrupt, 8 video_corrupt, 9 encoder_fallbacks,
// 10 thumbnails, 11 thumbnails_failed, 12 bframes_capped.
func appendStats(dst []byte, s Stats) []byte {
	dst = appendUint(dst, 1, s.In)
	for _, o := range s.Out {
		dst = appendUint(dst, 2, o)
	}
	for _, n := range s.EncodeNanos {
		dst = appendSint(dst, 3, n)
	}
	for i, v := range []uint64{
		s.DroppedTracks, s.Reanchors, s.AudioDropped, s.AudioCorrupt, s.VideoCorrupt,
		s.EncoderFallbacks, s.Thumbnails, s.ThumbnailsFailed, s.BFramesCapped,
	} {
		if v != 0 {
			dst = appendUint(dst, protowire.Number(4+i), v)
		}
	}
	return dst
}

// Error: 1 rung (sint64), 2 message (string), 3 fatal (bool), 4 code
// (varint, absent when zero; a code the Reader does not know reads as
// ErrorOther).
func appendError(dst []byte, e Error) []byte {
	dst = appendSint(dst, 1, int64(e.Rung))
	dst = appendBytes(dst, 2, []byte(e.Message))
	dst = appendBool(dst, 3, e.Fatal)
	if e.Code != ErrorOther {
		dst = appendUint(dst, 4, uint64(e.Code))
	}
	return dst
}

// Reader decodes messages. It is not safe for concurrent use. A Frame's
// Data, a watermark's Image and Font and a Shot's JPEG alias one buffer per
// message that the Reader never reuses, so the caller may keep them.
type Reader struct {
	r       io.Reader
	configs map[uint32]*media.TrackConfig
}

// NewReader returns a Reader on r.
func NewReader(r io.Reader) *Reader {
	return &Reader{r: r, configs: make(map[uint32]*media.TrackConfig)}
}

// Read returns the next message, or io.EOF at a clean end. A stream cut inside
// a record returns an error wrapping io.ErrUnexpectedEOF.
func (r *Reader) Read() (Message, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r.r, hdr[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		return nil, fmt.Errorf("wire: read: %w", err)
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > MaxMessage {
		return nil, fmt.Errorf("wire: read: %w (%d bytes)", ErrTooLarge, n)
	}
	if n == 0 {
		return nil, fmt.Errorf("wire: read: %w: empty envelope", ErrMalformed)
	}
	// Grow with the data that actually arrives instead of trusting the length.
	var buf bytes.Buffer
	buf.Grow(int(min(n, readChunk)))
	if _, err := io.CopyN(&buf, r.r, int64(n)); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("wire: read: %w", err)
	}
	m, err := r.decode(buf.Bytes())
	if err != nil {
		return nil, fmt.Errorf("wire: read: %w", err)
	}
	return m, nil
}

func bad(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrMalformed}, args...)...)
}

func (r *Reader) decode(b []byte) (Message, error) {
	num, typ, n := protowire.ConsumeTag(b)
	if n < 0 {
		return nil, bad("envelope tag")
	}
	if typ != protowire.BytesType {
		return nil, bad("envelope wire type %d", typ)
	}
	body, m := protowire.ConsumeBytes(b[n:])
	if m < 0 {
		return nil, bad("envelope body")
	}
	if n+m != len(b) {
		return nil, bad("trailing bytes after envelope")
	}
	switch int32(num) {
	case fHello:
		return decodeHello(body)
	case fConfigure:
		return decodeConfigure(body)
	case fFrame:
		return r.decodeFrame(body)
	case fDiscontinuity:
		return Discontinuity{}, nil
	case fStats:
		return decodeStats(body)
	case fError:
		return decodeError(body)
	case fStop:
		return Stop{}, nil
	case fSetWatermark:
		return decodeSetWatermark(body)
	case fShot:
		return decodeShot(body)
	case fSetAudioGain:
		return decodeSetAudioGain(body)
	default:
		return nil, bad("unknown message type %d", num)
	}
}

// field is one decoded field: its number and either a varint or bytes value.
type field struct {
	num int32
	v   uint64
	b   []byte
	isB bool
}

// fields calls fn for every varint or bytes field of b. Fixed-width and group
// fields are malformed.
func fields(b []byte, fn func(field) error) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return bad("field tag")
		}
		b = b[n:]
		switch int8(typ) {
		case int8(protowire.VarintType):
			v, n := protowire.ConsumeVarint(b)
			if n < 0 {
				return bad("varint")
			}
			b = b[n:]
			if err := fn(field{num: int32(num), v: v}); err != nil {
				return err
			}
		case int8(protowire.BytesType):
			v, n := protowire.ConsumeBytes(b)
			if n < 0 {
				return bad("bytes")
			}
			b = b[n:]
			if err := fn(field{num: int32(num), b: v, isB: true}); err != nil {
				return err
			}
		default:
			return bad("field %d wire type %d", num, typ)
		}
	}
	return nil
}

func (f field) uint() (uint64, error) {
	if f.isB {
		return 0, bad("field %d: want varint", f.num)
	}
	return f.v, nil
}

func (f field) sint() (int64, error) {
	v, err := f.uint()
	return protowire.DecodeZigZag(v), err
}

// double is a varint that holds the bits of a float64, any of them: the
// message's user checks the value.
func (f field) double() (*float64, error) {
	v, err := f.uint()
	d := math.Float64frombits(v)
	return &d, err
}

func (f field) bytes() ([]byte, error) {
	if !f.isB {
		return nil, bad("field %d: want bytes", f.num)
	}
	return f.b, nil
}

func (f field) boolean() (bool, error) {
	v, err := f.uint()
	if err == nil && v > 1 {
		err = bad("field %d: bool %d", f.num, v)
	}
	return v == 1, err
}

// small reads a varint that must fit a non-negative int32.
func (f field) small() (int, error) {
	v, err := f.uint()
	if err == nil && v > maxInt {
		err = bad("field %d: %d out of range", f.num, v)
	}
	return int(v), err
}

// byteSized reads a varint that must fit a uint8, the enum named what.
func (f field) byteSized(what string) (uint8, error) {
	v, err := f.uint()
	if err == nil && v > math.MaxUint8 {
		err = bad("%s %d", what, v)
	}
	return uint8(v), err
}

// short reads a string of at most maxEncoder bytes, the field named what.
func (f field) short(what string) (string, error) {
	p, err := f.bytes()
	if err == nil && len(p) > maxEncoder {
		err = bad("rung %s of %d bytes", what, len(p))
	}
	return string(p), err
}

// smallSint reads a sint64 that must fit an int32.
func (f field) smallSint() (int, error) {
	v, err := f.sint()
	if err == nil && (v < math.MinInt32 || v > maxInt) {
		err = bad("field %d: %d out of range", f.num, v)
	}
	return int(v), err
}

func decodeHello(b []byte) (Message, error) {
	var h Hello
	err := fields(b, func(f field) error {
		var err error
		switch f.num {
		case 1:
			var v uint64
			if v, err = f.uint(); err == nil && v > math.MaxUint32 {
				err = bad("hello version %d", v)
			}
			h.Version = uint32(v)
		case 2:
			h.PID, err = f.smallSint()
		}
		return err
	})
	return h, err
}

func decodeConfigure(b []byte) (Message, error) {
	var c Configure
	err := fields(b, func(f field) error {
		switch f.num {
		case 1:
			if len(c.Rungs) >= MaxRungs {
				return bad("more than %d rungs", MaxRungs)
			}
			raw, err := f.bytes()
			if err != nil {
				return err
			}
			r, err := decodeRung(raw)
			c.Rungs = append(c.Rungs, r)
			return err
		case 2:
			raw, err := f.bytes()
			if err != nil {
				return err
			}
			a, err := decodeAudio(raw)
			c.Audio = &a
			return err
		case 3:
			raw, err := f.bytes()
			if err != nil {
				return err
			}
			w, err := decodeWatermark(raw)
			c.Watermark = &w
			return err
		case 4:
			raw, err := f.bytes()
			if err != nil {
				return err
			}
			t, err := decodeThumbnail(raw)
			c.Thumbnail = &t
			return err
		case 5:
			v, err := f.byteSized("deinterlace")
			c.Deinterlace = picture.Deinterlace(v)
			return err
		case 6:
			v, err := f.small()
			c.KeyframeTicks = int64(v)
			return err
		}
		return nil
	})
	return c, err
}

func decodeWatermark(b []byte) (picture.Watermark, error) {
	var w picture.Watermark
	err := fields(b, func(f field) error {
		var err error
		switch f.num {
		case 1:
			var p []byte
			if p, err = f.bytes(); err == nil && len(p) > picture.MaxTextBytes {
				err = bad("watermark text of %d bytes", len(p))
			}
			w.Text = string(p)
		case 2:
			if w.Image, err = f.bytes(); err == nil && len(w.Image) > picture.MaxImageBytes {
				err = bad("watermark image of %d bytes", len(w.Image))
			}
		case 3:
			var v uint64
			if v, err = f.uint(); err == nil && v > math.MaxUint8 {
				err = bad("watermark position %d", v)
			}
			w.Position = picture.Position(v)
		case 4:
			w.OpacityPct, err = f.smallSint()
		case 5:
			w.SizePct, err = f.smallSint()
		case 6:
			var p []byte
			p, err = f.bytes()
			w.TimeZone = string(p)
		case 7:
			if w.Font, err = f.bytes(); err == nil && len(w.Font) > picture.MaxFontBytes {
				err = bad("watermark font of %d bytes", len(w.Font))
			}
		case 8:
			w.MarginXPct, err = f.double()
		case 9:
			w.MarginYPct, err = f.double()
		}
		return err
	})
	return w, err
}

func decodeThumbnail(b []byte) (picture.Thumbnail, error) {
	var t picture.Thumbnail
	err := fields(b, func(f field) error {
		var err error
		switch f.num {
		case 1:
			t.IntervalSec, err = f.smallSint()
		case 2:
			t.Height, err = f.smallSint()
		case 3:
			t.Quality, err = f.smallSint()
		}
		return err
	})
	return t, err
}

func decodeSetWatermark(b []byte) (Message, error) {
	var s SetWatermark
	err := fields(b, func(f field) error {
		if f.num != 1 {
			return nil
		}
		raw, err := f.bytes()
		if err != nil {
			return err
		}
		w, err := decodeWatermark(raw)
		s.W = &w
		return err
	})
	return s, err
}

func decodeSetAudioGain(b []byte) (Message, error) {
	var s SetAudioGain
	err := fields(b, func(f field) error {
		var err error
		if f.num == 1 {
			s.Tenths, err = f.smallSint()
		}
		return err
	})
	return s, err
}

func decodeShot(b []byte) (Message, error) {
	var s Shot
	err := fields(b, func(f field) error {
		var err error
		switch f.num {
		case 1:
			s.S.PTS, err = f.sint()
		case 2:
			var v uint64
			if v, err = f.uint(); err == nil && v > math.MaxUint32 {
				err = bad("shot epoch %d", v)
			}
			s.S.Epoch = uint32(v)
		case 3:
			s.S.Width, err = f.small()
		case 4:
			s.S.Height, err = f.small()
		case 5:
			if s.S.JPEG, err = f.bytes(); err == nil && len(s.S.JPEG) > picture.MaxShotBytes {
				err = bad("shot of %d bytes", len(s.S.JPEG))
			}
		}
		return err
	})
	return s, err
}

func decodeRung(b []byte) (Rung, error) {
	var r Rung
	err := fields(b, func(f field) error {
		var err error
		switch f.num {
		case 1:
			r.Height, err = f.small()
		case 2:
			r.BitrateKbps, err = f.small()
		case 3:
			r.MaxBitrateKbps, err = f.small()
		case 4:
			r.BFrames, err = f.smallSint()
		case 5:
			var p []byte
			p, err = f.bytes()
			r.Preset = string(p)
		case 6:
			r.Encoder, err = f.short("encoder name")
		case 7:
			r.NoFallback, err = f.boolean()
		case 8:
			r.Width, err = f.small()
		case 9:
			var v uint8
			v, err = f.byteSized("resize")
			r.Resize = picture.Resize(v)
		case 10:
			r.FPSNum, err = f.small()
		case 11:
			r.FPSDen, err = f.small()
		case 12:
			var v uint8
			v, err = f.byteSized("codec")
			r.Codec = media.Codec(v)
		case 13:
			r.Profile, err = f.short("profile")
		case 14:
			r.Level, err = f.short("level")
		}
		return err
	})
	return r, err
}

func decodeAudio(b []byte) (AudioEncode, error) {
	var a AudioEncode
	err := fields(b, func(f field) error {
		var err error
		switch f.num {
		case 1:
			a.BitrateKbps, err = f.small()
		case 2:
			a.SampleRate, err = f.small()
		case 3:
			a.Channels, err = f.small()
		case 4:
			a.GainTenths, err = f.smallSint()
		}
		return err
	})
	return a, err
}

func (r *Reader) decodeFrame(b []byte) (Message, error) {
	var (
		fr     Frame
		id     uint64
		cfgRaw []byte
		hasCfg bool
	)
	err := fields(b, func(f field) error {
		var err error
		switch f.num {
		case 1:
			fr.Rung, err = f.smallSint()
		case 2:
			fr.F.Track, err = f.small()
		case 3:
			var v uint64
			if v, err = f.uint(); err == nil && v > math.MaxUint32 {
				err = bad("epoch %d", v)
			}
			fr.F.Epoch = uint32(v)
		case 4:
			fr.F.PTS, err = f.sint()
		case 5:
			fr.F.DTS, err = f.sint()
		case 6:
			fr.F.Key, err = f.boolean()
		case 7:
			fr.F.RASL, err = f.boolean()
		case 8:
			if len(fr.F.Data) >= maxNALs {
				return bad("more than %d NAL units", maxNALs)
			}
			var d []byte
			if d, err = f.bytes(); err == nil {
				fr.F.Data = append(fr.F.Data, d)
			}
		case 9:
			id, err = f.uint()
		case 10:
			cfgRaw, err = f.bytes()
			hasCfg = err == nil
		case 11:
			fr.ForceKey, err = f.boolean()
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	switch {
	case id == 0 && hasCfg:
		return nil, bad("config without id")
	case id == 0:
	case hasCfg:
		if id > maxConfigs || len(r.configs) >= maxConfigs {
			return nil, bad("config id %d", id)
		}
		if _, dup := r.configs[uint32(id)]; dup {
			return nil, bad("config id %d defined twice", id)
		}
		cfg, err := decodeConfig(cfgRaw)
		if err != nil {
			return nil, err
		}
		r.configs[uint32(id)] = cfg
		fr.F.Config = cfg
	default:
		cfg, ok := r.configs[uint32(id)]
		if !ok || id > maxConfigs {
			return nil, bad("unknown config id %d", id)
		}
		fr.F.Config = cfg
	}
	return fr, nil
}

func decodeConfig(b []byte) (*media.TrackConfig, error) {
	var (
		codec         uint64
		vps, sps, pps [][]byte
		asc, seqHdr   []byte
	)
	add := func(dst *[][]byte, f field) error {
		if len(*dst) >= maxParamSets {
			return bad("more than %d parameter sets", maxParamSets)
		}
		v, err := f.bytes()
		*dst = append(*dst, v)
		return err
	}
	err := fields(b, func(f field) error {
		var err error
		switch f.num {
		case 1:
			codec, err = f.uint()
		case 2:
			err = add(&vps, f)
		case 3:
			err = add(&sps, f)
		case 4:
			err = add(&pps, f)
		case 5:
			asc, err = f.bytes()
		case 6:
			seqHdr, err = f.bytes()
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	var cfg *media.TrackConfig
	switch {
	case codec > math.MaxUint8:
		err = errors.New("unknown codec")
	case media.Codec(codec) == media.CodecH264:
		cfg, err = media.NewH264Config(sps, pps)
	case media.Codec(codec) == media.CodecH265:
		cfg, err = media.NewH265Config(vps, sps, pps)
	case media.Codec(codec) == media.CodecAAC:
		cfg, err = media.NewAACConfig(asc)
	case media.Codec(codec) == media.CodecAV1:
		cfg, err = media.NewAV1Config(seqHdr)
	default:
		err = errors.New("unknown codec")
	}
	if err != nil {
		return nil, bad("config: %v", err)
	}
	return cfg, nil
}

func decodeStats(b []byte) (Message, error) {
	var s Stats
	err := fields(b, func(f field) error {
		var err error
		switch f.num {
		case 1:
			s.In, err = f.uint()
		case 2:
			if len(s.Out) >= maxStatsLen {
				return bad("more than %d stats", maxStatsLen)
			}
			var v uint64
			v, err = f.uint()
			s.Out = append(s.Out, v)
		case 3:
			if len(s.EncodeNanos) >= maxStatsLen {
				return bad("more than %d stats", maxStatsLen)
			}
			var v int64
			v, err = f.sint()
			s.EncodeNanos = append(s.EncodeNanos, v)
		case 4:
			s.DroppedTracks, err = f.uint()
		case 5:
			s.Reanchors, err = f.uint()
		case 6:
			s.AudioDropped, err = f.uint()
		case 7:
			s.AudioCorrupt, err = f.uint()
		case 8:
			s.VideoCorrupt, err = f.uint()
		case 9:
			s.EncoderFallbacks, err = f.uint()
		case 10:
			s.Thumbnails, err = f.uint()
		case 11:
			s.ThumbnailsFailed, err = f.uint()
		case 12:
			s.BFramesCapped, err = f.uint()
		}
		return err
	})
	return s, err
}

func decodeError(b []byte) (Message, error) {
	var e Error
	err := fields(b, func(f field) error {
		var err error
		switch f.num {
		case 1:
			e.Rung, err = f.smallSint()
		case 2:
			var p []byte
			p, err = f.bytes()
			e.Message = string(p)
		case 3:
			e.Fatal, err = f.boolean()
		case 4:
			var v uint64
			if v, err = f.uint(); err == nil && (v == uint64(ErrorEncoderRefused) || v == uint64(ErrorConfig)) {
				e.Code = ErrorCode(v)
			}
		}
		return err
	})
	return e, err
}
