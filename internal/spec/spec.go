package spec

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// Limits on one document and on one config.
const (
	MaxInputs     = 8
	MaxRenditions = 8
	MaxPushes     = 8
	MaxPushName   = 64 // characters
	MaxURLBytes   = 2048
	MaxSpecBytes  = 1 << 20
	MaxStreams    = 1000 // streams in one config
)

// Limits on one input's options.
const (
	MaxPIDs             = 32
	MaxHeaders          = 16
	MaxHeaderNameBytes  = 64
	MaxHeaderValueBytes = 2048
	MaxTimeoutSec       = 300
)

// Limits on a stream's DVR settings.
const (
	MaxRetentionHours = 8760 // 365 days
	MinDVRSizeMB      = 100
	MaxDVRSizeMB      = 104857600 // 100 TiB
)

// A stream's live segments: the defaults and the limits of its live block.
// The segments of the window are kept in memory, so MaxLiveSec bounds
// segment_sec × window_segments.
const (
	DefaultSegmentSec     = 2
	MaxSegmentSec         = 10
	DefaultWindowSegments = 6
	MinWindowSegments     = 3
	MaxWindowSegments     = 60
	MaxLiveSec            = 300
)

// Stream is one stream's document. A pointer or a nil slice is a unit the
// document leaves out; a written off value (renditions [], audio_language
// "", watermark {}, outputs {}, dvr {}, live {}, layout [video, audio]) is kept
// apart from it, so that what is written is what is encoded back, and so
// that it turns its template's unit off (Resolve). Name, Title,
// Description, Tags, Disabled and Template are the stream's own; every
// other field is a unit (X13).
type Stream struct {
	Name string `json:"name" yaml:"name"`
	// Title, Description and Tags are for people: nothing that runs reads
	// them, and they are kept as written. Name stays the identifier.
	Title       string   `json:"title,omitempty" yaml:"title,omitempty"`
	Description string   `json:"description,omitempty" yaml:"description,omitempty"` // may hold line breaks
	Tags        []string `json:"tags,omitempty" yaml:"tags,omitempty"`               // in the order written

	Disabled      bool       `json:"disabled,omitempty" yaml:"disabled,omitempty"`
	Template      string     `json:"template,omitempty" yaml:"template,omitempty"`             // the template every unit left out comes from (Resolve); "": none
	Inputs        []Input    `json:"inputs,omitempty" yaml:"inputs,omitempty"`                 // by priority, first highest
	Layout        []string   `json:"layout,omitempty" yaml:"layout,omitempty"`                 // "video", "audio"; empty means both
	AudioLanguage *string    `json:"audio_language,omitempty" yaml:"audio_language,omitempty"` // BCP 47 tag of the audio, as given; nil or "": not declared
	Transcode     *Transcode `json:"transcode,omitempty" yaml:"transcode,omitempty"`
	Thumbnail     *Thumbnail `json:"thumbnail,omitempty" yaml:"thumbnail,omitempty"` // on only with interval_sec above 0 (Thumbnails)
	DVR           *DVR       `json:"dvr,omitempty" yaml:"dvr,omitempty"`
	Live          *Live      `json:"live,omitempty" yaml:"live,omitempty"`       // the segments of HLS and DASH; nil or {}: the defaults (LiveOf)
	Outputs       *Outputs   `json:"outputs,omitempty" yaml:"outputs,omitempty"` // nil: none written, which is every output off
	// PlaybackPolicy is the code of the policy (config's policies) that
	// admits the stream's viewers; nil or "": none, and "" turns the
	// template's off.
	PlaybackPolicy *string `json:"playback_policy,omitempty" yaml:"playback_policy,omitempty"`
}

// Input is one source of a stream; the ingest URL forms apply. The options
// beside the URL are all optional; with none set the input is read as its
// URL alone.
type Input struct {
	URL        string            `json:"url" yaml:"url"`
	Program    int               `json:"program,omitempty" yaml:"program,omitempty"`         // of a multi-program TS; 0: the first
	PIDs       []int             `json:"pids,omitempty" yaml:"pids,omitempty"`               // the program's elementary streams to keep; empty: all
	Headers    map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`         // of an http(s) input; values are write-only (R-D10)
	TimeoutSec int               `json:"timeout_sec,omitempty" yaml:"timeout_sec,omitempty"` // the start budget; 0: 10 s
}

// Transcode is a stream's ladder. Renditions nil is no renditions key, and
// an empty non-nil Renditions is a written renditions: [], which is no
// ladder; the two are encoded apart (MarshalJSON, MarshalYAML). Audio nil
// is no audio key: a ladder then encodes its audio with the defaults
// (Stream.AudioOf). A Watermark that sets nothing is off, and so is a Video
// that sets nothing. Its four fields are four units (X13).
type Transcode struct {
	Renditions []Rendition   `json:"renditions" yaml:"renditions"`
	Audio      *Audio        `json:"audio,omitempty" yaml:"audio,omitempty"`
	Watermark  *Watermark    `json:"watermark,omitempty" yaml:"watermark,omitempty"`
	Video      *VideoOptions `json:"video,omitempty" yaml:"video,omitempty"`
}

// transcodeShape is how a Transcode is encoded: renditions are left out
// when nil and written, as [] when empty, when not. Both encoders leave an
// empty slice out under omitempty, but never a non-nil pointer.
type transcodeShape struct {
	Renditions *[]Rendition  `json:"renditions,omitempty" yaml:"renditions,omitempty"`
	Audio      *Audio        `json:"audio,omitempty" yaml:"audio,omitempty"`
	Watermark  *Watermark    `json:"watermark,omitempty" yaml:"watermark,omitempty"`
	Video      *VideoOptions `json:"video,omitempty" yaml:"video,omitempty"`
}

func (t Transcode) shape() transcodeShape {
	sh := transcodeShape{Audio: t.Audio, Watermark: t.Watermark, Video: t.Video}
	if t.Renditions != nil {
		sh.Renditions = &t.Renditions
	}
	return sh
}

// MarshalJSON encodes t with a nil Renditions left out and an empty one
// written as [].
func (t Transcode) MarshalJSON() ([]byte, error) {
	b, err := json.Marshal(t.shape())
	if err != nil {
		return nil, fmt.Errorf("spec: encode transcode: %w", err)
	}
	return b, nil
}

// MarshalYAML encodes t as MarshalJSON does.
func (t Transcode) MarshalYAML() (any, error) {
	return t.shape(), nil
}

// Rendition is one rung of a ladder: a copy of the source, or an encode.
// An encode sets Height, Width or both. The values its codec takes are
// internal/codecs' table.
type Rendition struct {
	Label          string `json:"label" yaml:"label"`
	Copy           bool   `json:"copy,omitempty" yaml:"copy,omitempty"`
	Codec          string `json:"codec,omitempty" yaml:"codec,omitempty"` // "" (h264), "h264", "h265", "av1"
	Width          int    `json:"width,omitempty" yaml:"width,omitempty"` // 0: the height's, by the source's aspect
	Height         int    `json:"height,omitempty" yaml:"height,omitempty"`
	ResizeMode     string `json:"resize_mode,omitempty" yaml:"resize_mode,omitempty"` // with both sides: "" (pad), "pad", "crop", "stretch", "fit"
	Framerate      string `json:"framerate,omitempty" yaml:"framerate,omitempty"`     // "" (the source's), "25", "30000/1001", "29.97" (ParseFramerate)
	BitrateKbps    int    `json:"bitrate_kbps,omitempty" yaml:"bitrate_kbps,omitempty"`
	MaxBitrateKbps int    `json:"max_bitrate_kbps,omitempty" yaml:"max_bitrate_kbps,omitempty"`
	BFrames        *int   `json:"b_frames,omitempty" yaml:"b_frames,omitempty"` // nil: the default; 0 or -1: none
	Preset         string `json:"preset,omitempty" yaml:"preset,omitempty"`
	Encoder        string `json:"encoder,omitempty" yaml:"encoder,omitempty"` // "" (the codec's software encoder), "x264", "x265", "svtav1", "nvenc"
	Profile        string `json:"profile,omitempty" yaml:"profile,omitempty"` // "": the codec's default
	Level          string `json:"level,omitempty" yaml:"level,omitempty"`     // "": the encoder's choice
	// NoFallback makes an nvenc rung fail when NVENC cannot be opened,
	// instead of encoding with the codec's software encoder (R-E9).
	NoFallback bool `json:"no_fallback,omitempty" yaml:"no_fallback,omitempty"`
}

// VideoOptions are the settings of the video of every rung of a ladder.
// One that sets nothing, or only the deinterlace mode "progressive", is
// off.
type VideoOptions struct {
	Deinterlace string `json:"deinterlace,omitempty" yaml:"deinterlace,omitempty"` // "" (off), "auto", "tff", "bff", "progressive" (off)
	// KeyframeIntervalSec is the seconds between the keyframes of every
	// encoded rung; 0: at the source's keyframes.
	KeyframeIntervalSec int `json:"keyframe_interval_sec,omitempty" yaml:"keyframe_interval_sec,omitempty"`
}

// off reports whether v changes nothing of the ladder.
func (v VideoOptions) off() bool {
	return v.KeyframeIntervalSec == 0 && (v.Deinterlace == "" || v.Deinterlace == progressive)
}

// progressive is the deinterlace mode that is off, as "" is.
const progressive = "progressive"

// Audio is the audio of every rung of a ladder.
type Audio struct {
	Copy        bool `json:"copy,omitempty" yaml:"copy,omitempty"`
	BitrateKbps int  `json:"bitrate_kbps,omitempty" yaml:"bitrate_kbps,omitempty"`
	SampleRate  int  `json:"sample_rate,omitempty" yaml:"sample_rate,omitempty"`
	Channels    int  `json:"channels,omitempty" yaml:"channels,omitempty"`
	// GainDB is the gain on the decoded audio before it is encoded, -30 to
	// 30 dB in steps of 0.1; 0: none.
	GainDB float64 `json:"gain_db,omitempty" yaml:"gain_db,omitempty"`
}

// GainTenths returns a's gain in tenths of a dB, as the transcoder takes it.
func (a Audio) GainTenths() int { return int(math.Round(a.GainDB * 10)) }

// Watermark is a text or an image drawn on every encoded rung.
type Watermark struct {
	Text       string `json:"text,omitempty" yaml:"text,omitempty"`
	Image      string `json:"image,omitempty" yaml:"image,omitempty"`       // an asset name (R-C8)
	Position   string `json:"position,omitempty" yaml:"position,omitempty"` // "tl" (default), "tr", "bl", "br", "c"
	OpacityPct int    `json:"opacity_pct,omitempty" yaml:"opacity_pct,omitempty"`
	SizePct    int    `json:"size_pct,omitempty" yaml:"size_pct,omitempty"`
	TimeZone   string `json:"time_zone,omitempty" yaml:"time_zone,omitempty"`
	// MarginXPct and MarginYPct are the distances from the corner, 0 to 100
	// percent of the picture's width and height; nil: the default margin, 2 %
	// of the height. The centre takes none.
	MarginXPct *float64 `json:"margin_x_pct,omitempty" yaml:"margin_x_pct,omitempty"`
	MarginYPct *float64 `json:"margin_y_pct,omitempty" yaml:"margin_y_pct,omitempty"`
	// Font is a font asset's name (R-E8); text only; "" means the embedded
	// font.
	Font string `json:"font,omitempty" yaml:"font,omitempty"`
}

// Thumbnail is the operator preview of the source.
type Thumbnail struct {
	IntervalSec int `json:"interval_sec,omitempty" yaml:"interval_sec,omitempty"`
	Height      int `json:"height,omitempty" yaml:"height,omitempty"`
	Quality     int `json:"quality,omitempty" yaml:"quality,omitempty"`
}

// DVR is a stream's recording (R-DV4). RetentionHours 0 means no DVR.
// Turning DVR off keeps the recording until it ages out.
type DVR struct {
	RetentionHours int `json:"retention_hours,omitempty" yaml:"retention_hours,omitempty"`
	MaxSizeMB      int `json:"max_size_mb,omitempty" yaml:"max_size_mb,omitempty"` // 0: no cap
	// Renditions says which renditions of the stream's ladder are recorded;
	// nil: all. Audio is always recorded. Without a ladder it does nothing.
	Renditions *DVRRenditions `json:"renditions,omitempty" yaml:"renditions,omitempty"`
}

// Live is how a stream's HLS and DASH outputs are cut and listed. A field of
// 0 is its default (Stream.LiveOf).
type Live struct {
	// SegmentSec is the least length of a segment in seconds: a segment
	// ends at the first keyframe at or past it.
	SegmentSec int `json:"segment_sec,omitempty" yaml:"segment_sec,omitempty"`
	// WindowSegments is how many segments a playlist or a manifest lists.
	WindowSegments int `json:"window_segments,omitempty" yaml:"window_segments,omitempty"`
}

// Outputs are the outputs a stream is served on, and where it is pushed.
type Outputs struct {
	HLS           bool   `json:"hls,omitempty" yaml:"hls,omitempty"`   // hls/* and cmaf/*.m3u8
	DASH          bool   `json:"dash,omitempty" yaml:"dash,omitempty"` // cmaf/*.mpd
	HTTPTS        bool   `json:"httpts,omitempty" yaml:"httpts,omitempty"`
	RTMP          bool   `json:"rtmp,omitempty" yaml:"rtmp,omitempty"`
	RTSP          bool   `json:"rtsp,omitempty" yaml:"rtsp,omitempty"`
	SRT           bool   `json:"srt,omitempty" yaml:"srt,omitempty"`
	SRTPassphrase string `json:"srt_passphrase,omitempty" yaml:"srt_passphrase,omitempty"` // required of SRT players; write-only (R-T5)
	PlayAuth      bool   `json:"play_auth,omitempty" yaml:"play_auth,omitempty"`           // every output needs a play token (R-SE4)
	Push          []Push `json:"push,omitempty" yaml:"push,omitempty"`
}

// Push is one target the stream is pushed to. A disabled one is kept in the
// document, its key included, and is not connected to.
type Push struct {
	URL      string `json:"url" yaml:"url"`
	Name     string `json:"name,omitempty" yaml:"name,omitempty"` // for people: at most MaxPushName characters
	Disabled bool   `json:"disabled,omitempty" yaml:"disabled,omitempty"`
}

// nameRE is the shape of a stream name and a rendition label (R-D3).
var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// deviceNames are the Windows device names, which are not safe file names.
var deviceNames = []string{
	"con", "prn", "aux", "nul",
	"com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9",
	"lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9",
}

// ValidName reports whether s may name a stream or label a rendition: it
// matches ^[a-z0-9][a-z0-9-]{0,62}$ and is not a Windows device name.
func ValidName(s string) bool {
	return nameRE.MatchString(s) && !slices.Contains(deviceNames, s)
}

// Decode reads one JSON document of at most MaxSpecBytes. Unknown fields
// and data after the document are errors. It does not validate. Its errors
// are encoding/json's, which name fields and types and never quote a string
// value, but for a type error under an input's headers, whose text is fixed
// and names no header.
func Decode(r io.Reader) (Stream, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxSpecBytes+1))
	if err != nil {
		return Stream{}, fmt.Errorf("spec: decode: %w", err)
	}
	if len(body) > MaxSpecBytes {
		return Stream{}, fmt.Errorf("spec: decode: the document is larger than %d bytes", MaxSpecBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var s Stream
	if err := dec.Decode(&s); err != nil {
		if inHeaders(err) {
			return Stream{}, errors.New("spec: decode: inputs: headers must map names to strings")
		}
		return Stream{}, fmt.Errorf("spec: decode: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Stream{}, errors.New("spec: decode: data after the document")
	}
	return s, nil
}

// inHeaders reports whether err is a type error of an input's headers or
// of one of their values. Its text is not shown: from Go 1.27 the field
// path of a map value holds the map key, a header name that may be a
// secret pasted in a name's place (R-D9).
func inHeaders(err error) bool {
	var te *json.UnmarshalTypeError
	return errors.As(err, &te) && slices.Contains(strings.Split(te.Field, "."), "headers")
}

// Redacted returns a deep copy of s with every input and push URL passed
// through redact.URL, for responses. A URL in which redact.URL hides
// nothing is shown as it is stored, not as redact.URL rewrites it (the
// scheme in lower case, a space escaped), so that what a response shows,
// written back, is the stored document. It also replaces a non-empty
// SRTPassphrase by the mask, and shows a URL that redact.URL cannot parse
// (its "<invalid url>") as the bare mask: the same view config.Mask gives
// of it (R-T8), and one that says a value is stored. Every input header's
// value is the mask too; the names are shown (R-D10). The title, the
// description and the tags are as they are, but for the secret of a URL
// written in one, and a URL that cannot be read (redact.Text).
func (s Stream) Redacted() Stream {
	c := s.clone()
	c.Title, c.Tags = s.Labels()
	c.Description = redact.Text(s.Description)
	for i := range c.Inputs {
		c.Inputs[i].URL = redactedURL(c.Inputs[i].URL)
		for name := range c.Inputs[i].Headers {
			c.Inputs[i].Headers[name] = redact.Mask
		}
	}
	if c.Outputs == nil {
		return c
	}
	for i := range c.Outputs.Push {
		c.Outputs.Push[i].URL = redactedURL(c.Outputs.Push[i].URL)
	}
	if c.Outputs.SRTPassphrase != "" {
		c.Outputs.SRTPassphrase = redact.Mask
	}
	return c
}

// RedactURL is an input or push URL as Redacted shows it in the stream's
// status (redactedURL). Whatever else shows such a URL (an event, R-W6)
// calls it, so the two texts are the same.
func RedactURL(u string) string { return redactedURL(u) }

// redactedURL is redact.URLWhole of u, which is the whole field (so a
// literal VOD input is shown as written, R-V15); the bare mask when
// redact.URLWhole could not parse u; and u itself when it hid nothing in
// it. Hiding always writes the mask, so a redacted form without the mask's
// text hides nothing; a URL that holds that text of its own is shown as
// redact.URL wrote it.
//
// A value that is more than one URL from its start, a second URL after
// white space of any kind or a URL after other text, is shown by
// redact.Value, the rule config.Mask shows a url key by: each URL-shaped
// token is judged, then the whole. So the stream API and the config view
// of such a value are the same text. Whatever either view shows with
// something hidden is a mask to isMask.
func redactedURL(u string) string {
	if glued(u) {
		return redact.Value(u, true)
	}
	r := redact.URLWhole(u)
	switch {
	case r == redact.Invalid && u != redact.Invalid:
		return redact.Mask
	case !strings.Contains(r, redact.Mask):
		return u
	}
	return r
}

// glued reports whether u holds a URL-shaped token that it does not start
// with: one after other text, or a second one after white space of any
// kind.
func glued(u string) bool {
	first, ok := redact.NextToken(u, 0, true)
	if !ok {
		return false
	}
	if first.At != 0 {
		return true
	}
	_, ok = redact.NextToken(u, first.End, true)
	return ok
}

// ETag is the document's entity tag: `"` + the first 16 hex digits of
// redact.Tag of its JSON + `"`. Nil and empty slices are encoded alike,
// but for renditions, where [] is a written off value: a unit left out and
// the same unit written off (dvr {}, layout [video, audio] included) have
// different ETags, though Diff finds them equal (an edit between them
// changes nothing that runs); the tag is equal exactly when Same is. The
// tag is keyed with
// a key that is random per process, because a viewer gets it beside the
// redacted document and must not be able to test guesses of the secrets
// against it; so it is the same for the same document within one process,
// and changes when the server restarts.
func (s Stream) ETag() string {
	b, err := json.Marshal(s.normal())
	if err != nil {
		// A Stream holds only strings, numbers, booleans, slices, maps of
		// strings to strings and pointers to structs of those, which always
		// encode.
		panic(fmt.Sprintf("spec: etag: %v", err))
	}
	return `"` + hex.EncodeToString(redact.Tag(b)[:8]) + `"`
}

// Served returns the names the stream is served under (R-D3): its name,
// then for a ladder <name>_<label> for each rendition in order.
func (s Stream) Served() []string {
	ladder := s.Ladder()
	names := make([]string, 0, 1+len(ladder))
	names = append(names, s.Name)
	for _, r := range ladder {
		names = append(names, s.Name+"_"+r.Label)
	}
	return names
}

// Recorded reports whether the document asks for a recording: DVR is set
// and its RetentionHours is above 0.
func (s Stream) Recorded() bool {
	return s.DVR != nil && s.DVR.RetentionHours > 0
}

// Assets returns the asset names the document refers to (the watermark's
// image and font), sorted, without repeats.
func (s Stream) Assets() []string {
	w := s.watermark()
	if w == nil {
		return nil
	}
	var names []string
	for _, n := range []string{w.Image, w.Font} {
		if n != "" {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// Clone returns a deep copy of s. Nil and empty slices and maps, nil and
// non-nil pointers, are kept as they are: renditions [] stays apart from
// no renditions, an off value apart from an absent unit.
func (s Stream) Clone() Stream { return s.clone() }

// clone is Clone.
func (s Stream) clone() Stream {
	s.Tags = slices.Clone(s.Tags)
	s.Inputs = cloneInputs(s.Inputs)
	s.Layout = slices.Clone(s.Layout)
	s.AudioLanguage = clonePtr(s.AudioLanguage)
	if s.Transcode != nil {
		t := *s.Transcode
		t.Renditions = slices.Clone(t.Renditions)
		for i := range t.Renditions {
			t.Renditions[i].BFrames = clonePtr(t.Renditions[i].BFrames)
		}
		t.Audio = clonePtr(t.Audio)
		if t.Watermark = clonePtr(t.Watermark); t.Watermark != nil {
			t.Watermark.MarginXPct = clonePtr(t.Watermark.MarginXPct)
			t.Watermark.MarginYPct = clonePtr(t.Watermark.MarginYPct)
		}
		t.Video = clonePtr(t.Video)
		s.Transcode = &t
	}
	s.Thumbnail = clonePtr(s.Thumbnail)
	s.DVR = clonePtr(s.DVR)
	if s.DVR != nil {
		s.DVR.Renditions = s.DVR.Renditions.clone()
	}
	s.Live = clonePtr(s.Live)
	if s.Outputs != nil {
		o := *s.Outputs
		o.Push = slices.Clone(o.Push)
		s.Outputs = &o
	}
	s.PlaybackPolicy = clonePtr(s.PlaybackPolicy)
	return s
}

// clonePtr returns a pointer to a copy of *p; nil stays nil.
func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// cloneInputs returns a deep copy of in: each input's PIDs and Headers are
// copied; nil stays nil and empty stays empty.
func cloneInputs(in []Input) []Input {
	out := slices.Clone(in)
	for i := range out {
		out[i].PIDs = slices.Clone(out[i].PIDs)
		out[i].Headers = maps.Clone(out[i].Headers)
	}
	return out
}

// normal returns a deep copy of s with every empty slice and map nil but
// renditions, whose [] is a written off value. It keeps the presence of
// every unit: dvr {} and layout [video, audio] are written off values,
// which turn a template's unit off, and stay apart from the unit left out
// (R-TP4). Diff folds them (effective).
func (s Stream) normal() Stream {
	c := s.clone()
	c.Tags = nilIfEmpty(c.Tags)
	c.Inputs = nilIfEmpty(c.Inputs)
	for i := range c.Inputs {
		c.Inputs[i].PIDs = nilIfEmpty(c.Inputs[i].PIDs)
		if len(c.Inputs[i].Headers) == 0 {
			c.Inputs[i].Headers = nil
		}
	}
	c.Layout = nilIfEmpty(c.Layout)
	if c.Outputs != nil {
		c.Outputs.Push = nilIfEmpty(c.Outputs.Push)
	}
	return c
}

// Same reports whether s and o are the same document: equal but for nil
// and empty slices and maps (renditions excepted). A unit left out and the
// same unit written off differ, and so do two Template values, though Diff
// may find either edit changes nothing that runs. It is what ETag
// compares.
func (s Stream) Same(o Stream) bool {
	return reflect.DeepEqual(s.normal(), o.normal())
}

// Publishes reports whether the stream reads a publisher: one of its
// inputs is exactly PublishURL.
func (s Stream) Publishes() bool {
	return slices.ContainsFunc(s.Inputs, func(in Input) bool { return IsPublishURL(in.URL) })
}

// IsPublishURL reports whether u is the publish input URL: exactly
// PublishURL, with nothing after it and the scheme in lower case.
func IsPublishURL(u string) bool { return u == PublishURL }

func nilIfEmpty[T any](s []T) []T {
	if len(s) == 0 {
		return nil
	}
	return s
}

// Lang returns a pointer to tag, for an AudioLanguage literal.
func Lang(tag string) *string { return &tag }

// Ladder returns the stream's renditions; nil without a ladder: no
// transcode, or one whose renditions are absent or [].
func (s Stream) Ladder() []Rendition {
	if s.Transcode == nil || len(s.Transcode.Renditions) == 0 {
		return nil
	}
	return s.Transcode.Renditions
}

// AudioOf returns the audio of the stream's ladder: the written one, or
// the zero Audio, which encodes with the transcoder's defaults, when the
// document has none.
func (s Stream) AudioOf() Audio {
	if s.Transcode == nil || s.Transcode.Audio == nil {
		return Audio{}
	}
	return *s.Transcode.Audio
}

// VideoOf returns the settings of the video of the stream's ladder; the
// zero VideoOptions, which is off, when the document has none.
func (s Stream) VideoOf() VideoOptions {
	if s.Transcode == nil || s.Transcode.Video == nil {
		return VideoOptions{}
	}
	return *s.Transcode.Video
}

// LiveOf returns the stream's live segments, the defaults filled in.
func (s Stream) LiveOf() Live {
	l := Live{}
	if s.Live != nil {
		l = *s.Live
	}
	if l.SegmentSec == 0 {
		l.SegmentSec = DefaultSegmentSec
	}
	if l.WindowSegments == 0 {
		l.WindowSegments = DefaultWindowSegments
	}
	return l
}

// Language returns the stream's audio language; "" when none is declared.
func (s Stream) Language() string {
	if s.AudioLanguage == nil {
		return ""
	}
	return *s.AudioLanguage
}

// Policy returns the code of the stream's playback policy; "" when none
// is named (nil or "").
func (s Stream) Policy() string {
	if s.PlaybackPolicy == nil {
		return ""
	}
	return *s.PlaybackPolicy
}

// Out returns the stream's outputs; the zero Outputs, every output off,
// when the document has none.
func (s Stream) Out() Outputs {
	if s.Outputs == nil {
		return Outputs{}
	}
	return *s.Outputs
}

// Thumbnails reports whether the stream takes thumbnails: its thumbnail
// is written with an interval_sec above 0. Any other thumbnail is off.
func (s Stream) Thumbnails() bool {
	return s.Thumbnail != nil && s.Thumbnail.IntervalSec > 0
}

// Watermarked reports whether the stream's watermark draws something: it
// sets a text or an image. A watermark that sets neither is off.
func (s Stream) Watermarked() bool {
	w := s.watermark()
	return w != nil && (w.Text != "" || w.Image != "")
}

// watermark returns the written watermark; nil without one.
func (s Stream) watermark() *Watermark {
	if s.Transcode == nil {
		return nil
	}
	return s.Transcode.Watermark
}
