package spec

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// imageRE is the shape of a watermark image's asset name (R-C8).
var imageRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}\.(png|jpg|jpeg)$`)

// fontRE is the shape of a watermark font's asset name (R-E8).
var fontRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}\.(ttf|otf)$`)

// Validate checks the document's shape and returns the first failure,
// naming its field as in "inputs[1].url: ...". Ranges the transcoder owns
// are not checked here.
func (s Stream) Validate() error {
	if err := s.validate(); err != nil {
		return fmt.Errorf("spec: validate: %w", err)
	}
	return nil
}

func (s Stream) validate() error {
	if !ValidName(s.Name) {
		return fmt.Errorf("name: %s is not a valid name", Quote(s.Name))
	}
	if err := s.checkMetadata(); err != nil {
		return err
	}
	if s.Template != "" && !ValidName(s.Template) {
		return fmt.Errorf("template: %s is not a valid name", Quote(s.Template))
	}
	if n := len(s.Inputs); n < 1 || n > MaxInputs {
		return fmt.Errorf("inputs: %d inputs, want 1 to %d", n, MaxInputs)
	}
	return s.validateUnits(true)
}

// validateUnits checks s's units, inputs after their count. Each unit is
// checked by its own rules; with whole, the rules across units too (the
// audio language needs an audio layout; a watermark, an encoded audio or
// video options need renditions; a copy rendition has no keyframe interval;
// no enabled output refuses a rendition's codec; the renditions the DVR
// records are the ladder's), which hold of a stream
// but not of a template, whose units a stream may replace one by one.
func (s Stream) validateUnits(whole bool) error {
	for i, in := range s.Inputs {
		if err := checkURL(in.URL); err != nil {
			return fmt.Errorf("inputs[%d].url: %w", i, err)
		}
		if IsPublishURL(in.URL) && slices.ContainsFunc(s.Inputs[:i], func(o Input) bool { return IsPublishURL(o.URL) }) {
			return fmt.Errorf("inputs[%d].url: publish:// is repeated", i)
		}
		if err := in.checkOptions(i); err != nil {
			return err
		}
	}
	for i, l := range s.Layout {
		if l != "video" && l != "audio" {
			return fmt.Errorf("layout[%d]: %s is neither video nor audio", i, Quote(l))
		}
		if slices.Contains(s.Layout[:i], l) {
			return fmt.Errorf("layout[%d]: %s is repeated", i, Quote(l))
		}
	}
	if lang := s.Language(); lang != "" {
		if !media.ValidLanguage(lang) {
			return fmt.Errorf("audio_language: %s is not a language tag (BCP 47), such as vi or en-US", Quote(lang))
		}
		if whole && len(s.Layout) > 0 && !slices.Contains(s.Layout, "audio") {
			return errors.New("audio_language: the layout has no audio")
		}
	}
	if s.Transcode != nil {
		if err := s.Transcode.validate(whole); err != nil {
			return fmt.Errorf("transcode.%w", err)
		}
		if whole {
			if err := checkCarriage(s.Transcode.Renditions, s.Out()); err != nil {
				return fmt.Errorf("transcode.%w", err)
			}
		}
	}
	if s.DVR != nil {
		if err := s.DVR.validate(); err != nil {
			return fmt.Errorf("dvr.%w", err)
		}
		if whole {
			if err := s.DVR.Renditions.checkLadder(s.Ladder()); err != nil {
				return fmt.Errorf("dvr.%w", err)
			}
		}
	}
	if err := s.checkLive(); err != nil {
		return fmt.Errorf("live%w", err)
	}
	if p := s.Policy(); p != "" && !ValidPolicyCode(p) {
		return fmt.Errorf("playback_policy: %s is not a policy code", Quote(p))
	}
	return s.Out().validate()
}

// checkLive checks the live block, the defaults filled in for the rule that
// spans both keys. Its error's text starts with the field after "live":
// ".segment_sec: ...", or ": ..." for the whole block.
func (s Stream) checkLive() error {
	if s.Live == nil {
		return nil
	}
	if n := s.Live.SegmentSec; n < 0 || n > MaxSegmentSec {
		return fmt.Errorf(".segment_sec: %d, want 0 to %d", n, MaxSegmentSec)
	}
	if n := s.Live.WindowSegments; n != 0 && (n < MinWindowSegments || n > MaxWindowSegments) {
		return fmt.Errorf(".window_segments: %d, want 0 or %d to %d", n, MinWindowSegments, MaxWindowSegments)
	}
	if l := s.LiveOf(); l.SegmentSec*l.WindowSegments > MaxLiveSec {
		return fmt.Errorf(": segment_sec %d times window_segments %d is %d s, want at most %d: segments are kept in memory; use dvr to look back further",
			l.SegmentSec, l.WindowSegments, l.SegmentSec*l.WindowSegments, MaxLiveSec)
	}
	return nil
}

// validate returns an error whose text starts with the field after "dvr.".
func (d *DVR) validate() error {
	if d.RetentionHours < 0 || d.RetentionHours > MaxRetentionHours {
		return fmt.Errorf("retention_hours: %d, want 0 to %d", d.RetentionHours, MaxRetentionHours)
	}
	if d.MaxSizeMB != 0 && (d.MaxSizeMB < MinDVRSizeMB || d.MaxSizeMB > MaxDVRSizeMB) {
		return fmt.Errorf("max_size_mb: %d, want 0 or %d to %d", d.MaxSizeMB, MinDVRSizeMB, MaxDVRSizeMB)
	}
	if d.MaxSizeMB != 0 && d.RetentionHours == 0 {
		return errors.New("max_size_mb: needs dvr.retention_hours")
	}
	if d.Renditions != nil {
		if err := d.Renditions.validate(); err != nil {
			return err
		}
		if d.RetentionHours == 0 {
			return errors.New("renditions: needs dvr.retention_hours")
		}
	}
	return nil
}

// validate returns an error whose text starts with the field after
// "transcode.". With whole, a transcode without renditions, absent or [],
// is no ladder: its audio may only be copied, and its watermark and video
// options only off; and a keyframe interval takes no copy rendition.
// Without, each of its four units is checked alone.
func (t *Transcode) validate(whole bool) error {
	if n := len(t.Renditions); n > MaxRenditions {
		return fmt.Errorf("renditions: %d renditions, want 1 to %d", n, MaxRenditions)
	}
	for i, r := range t.Renditions {
		if err := r.validate(); err != nil {
			return fmt.Errorf("renditions[%d]%w", i, err)
		}
		if slices.ContainsFunc(t.Renditions[:i], func(o Rendition) bool { return o.Label == r.Label }) {
			return fmt.Errorf("renditions[%d].label: %s is repeated", i, Quote(r.Label))
		}
	}
	ladder := !whole || len(t.Renditions) > 0
	if !ladder && t.Audio != nil && !t.Audio.Copy {
		return errors.New("audio: encoding audio needs transcode.renditions; add a copy rendition to keep the source video")
	}
	if t.Audio != nil {
		if g := t.Audio.GainDB; !validGain(g) {
			return fmt.Errorf("audio.gain_db: %v, want -%d to %d in steps of 0.1", g, maxGainDB, maxGainDB)
		}
	}
	if t.Watermark != nil {
		if err := t.Watermark.validate(); err != nil {
			return fmt.Errorf("watermark%w", err)
		}
		if !ladder && *t.Watermark != (Watermark{}) {
			return errors.New("watermark: needs transcode.renditions")
		}
	}
	if t.Video != nil {
		if err := t.Video.validate(); err != nil {
			return fmt.Errorf("video%w", err)
		}
		if !ladder && !t.Video.off() {
			return errors.New("video: needs transcode.renditions")
		}
		if whole && t.Video.KeyframeIntervalSec > 0 && slices.ContainsFunc(t.Renditions, func(r Rendition) bool { return r.Copy }) {
			return errors.New("video.keyframe_interval_sec: a copy rendition keeps the source's keyframes; remove the copy rendition or the interval")
		}
	}
	return nil
}

// maxGainDB bounds an audio gain, up and down.
const maxGainDB = codecs.MaxGainTenths / 10

// validGain reports whether g is a gain a document may write: -30 to 30 dB
// in whole tenths, as near as a float64 holds one.
func validGain(g float64) bool {
	return g >= -maxGainDB && g <= maxGainDB && math.Abs(g*10-math.Round(g*10)) < 1e-9
}

// validate returns an error whose text starts with the field after
// "video".
func (v *VideoOptions) validate() error {
	if _, ok := picture.ParseDeinterlace(v.Deinterlace); !ok {
		return fmt.Errorf(".deinterlace: %s, want auto, tff, bff or progressive", Quote(v.Deinterlace))
	}
	if n := v.KeyframeIntervalSec; n < 0 || n > codecs.MaxKeyframeSec {
		return fmt.Errorf(".keyframe_interval_sec: %d, want 0 to %d", n, codecs.MaxKeyframeSec)
	}
	return nil
}

// checkCarriage checks that every enabled output of o carries the codec of
// each of rs (D7): the first that does not, in the order of
// RefusingOutputs, is named. Its error's text starts with the field after
// "transcode.".
func checkCarriage(rs []Rendition, o Outputs) error {
	for i, r := range rs {
		refusing := RefusingOutputs(r.Codec, o)
		if len(refusing) == 0 {
			continue
		}
		out, why := refusing[0], "is MPEG-TS"
		if out == outRTSP {
			why = "has no AV1 payload here"
		}
		return fmt.Errorf("renditions[%d].codec: %s cannot go out on outputs.%s, which %s; turn outputs.%s off, or encode h264 or h265",
			i, r.Codec, out, why, out)
	}
	return nil
}

// The outputs that refuse a codec, by their keys.
const (
	outHTTPTS = "httpts"
	outSRT    = "srt"
	outRTSP   = "rtsp"
)

// RefusingOutputs returns the outputs that o enables and that cannot carry
// codec, a rendition's codec, in any of their forms (D7), by their keys, in
// the order Validate names them: "httpts", "srt", "rtsp" for "av1", none
// for any other codec. The HLS output is not one of them: its TS form
// leaves an AV1 rendition out, and its CMAF form carries it.
func RefusingOutputs(codec string, o Outputs) []string {
	if c, ok := codecs.Of(codec); !ok || c != media.CodecAV1 {
		return nil
	}
	var names []string
	for _, out := range []struct {
		name string
		on   bool
	}{{outHTTPTS, o.HTTPTS}, {outSRT, o.SRT}, {outRTSP, o.RTSP}} {
		if out.on {
			names = append(names, out.name)
		}
	}
	return names
}

// maxWidth and maxHeight are the largest sides of a rendition, in pixels.
const (
	maxWidth  = 7680
	maxHeight = 4320
)

// validate returns an error whose text starts with the field after the
// rendition's own path: ".label: ...", or ": ..." for the whole rendition.
func (r Rendition) validate() error {
	if !ValidName(r.Label) {
		return fmt.Errorf(".label: %s is not a valid label", Quote(r.Label))
	}
	if r.Copy {
		if r != (Rendition{Label: r.Label, Copy: true}) {
			return fmt.Errorf(": a copy rendition sets nothing but its label")
		}
		return nil
	}
	c, ok := codecs.Of(r.Codec)
	if !ok {
		return fmt.Errorf(".codec: %s, want h264, h265 or av1", Quote(r.Codec))
	}
	if err := r.checkShape(c); err != nil {
		return err
	}
	if _, _, ok := ParseFramerate(r.Framerate); !ok {
		return fmt.Errorf(".framerate: %s, want a rate such as 25, 30000/1001 or 29.97, from 1 to %d", Quote(r.Framerate), codecs.MaxFPS)
	}
	if r.BitrateKbps <= 0 {
		return fmt.Errorf(".bitrate_kbps: %d, want more than 0", r.BitrateKbps)
	}
	if most := codecs.MaxBitrateKbps(c); most > 0 && r.BitrateKbps > most {
		return fmt.Errorf(".bitrate_kbps: %d, want at most %d for %s", r.BitrateKbps, most, codecs.Name(c))
	}
	if r.MaxBitrateKbps < 0 {
		return fmt.Errorf(".max_bitrate_kbps: %d, want 0 or more", r.MaxBitrateKbps)
	}
	return r.checkEncoder(c)
}

// checkShape checks the sides and the resize mode of an encode to c. Its
// error's text starts as validate's.
func (r Rendition) checkShape(c media.Codec) error {
	if r.Width == 0 && r.Height == 0 {
		return errors.New(": set height, width or both")
	}
	for _, side := range []struct {
		name    string
		n, most int
	}{{"width", r.Width, maxWidth}, {"height", r.Height, maxHeight}} {
		if side.n != 0 && (side.n < codecs.MinSide(c) || side.n > side.most || side.n%2 != 0) {
			return fmt.Errorf(".%s: %d, want 0 or an even %s from %d to %d", side.name, side.n, side.name, codecs.MinSide(c), side.most)
		}
	}
	if _, ok := picture.ParseResize(r.ResizeMode); !ok {
		return fmt.Errorf(".resize_mode: %s, want pad, crop, stretch or fit", Quote(r.ResizeMode))
	}
	if r.ResizeMode != "" && (r.Width == 0 || r.Height == 0) {
		return errors.New(".resize_mode: needs width and height")
	}
	return nil
}

// checkEncoder checks the encoder of an encode to c, and the preset, the
// profile, the level and the B-frames against it. Its error's text starts
// as validate's.
func (r Rendition) checkEncoder(c media.Codec) error {
	name, enc := codecs.Name(c), r.Encoder
	if enc == "" {
		enc = codecs.Software(c)
	}
	if all := codecs.Encoders(c); !slices.Contains(all, enc) {
		return fmt.Errorf(".encoder: %s, want %s for %s", Quote(enc), orList(all), name)
	}
	if r.NoFallback && enc != codecs.EncNVENC {
		return errors.New(".no_fallback: needs encoder nvenc")
	}
	if all := codecs.Presets(c, enc); r.Preset != "" && !slices.Contains(all, r.Preset) {
		want := all[0] + " to " + all[len(all)-1] // numbered presets
		if enc == codecs.EncX264 || enc == codecs.EncX265 {
			want = "one of " + strings.Join(all, ", ")
		}
		return fmt.Errorf(".preset: %s, want %s for %s", Quote(r.Preset), want, enc)
	}
	if all := codecs.Profiles(c); r.Profile != "" && !slices.Contains(all, r.Profile) {
		return fmt.Errorf(".profile: %s, want %s for %s", Quote(r.Profile), orList(all), name)
	}
	if r.Level != "" {
		switch all := codecs.Levels(c); {
		case len(all) == 0:
			return fmt.Errorf(".level: %s takes no level", name)
		case !slices.Contains(all, r.Level):
			return fmt.Errorf(".level: %s, want one of %s for %s", Quote(r.Level), strings.Join(all, ", "), name)
		}
	}
	if r.BFrames == nil {
		return nil
	}
	switch n := *r.BFrames; {
	case n < -1 || n > codecs.MaxBFrames:
		return fmt.Errorf(".b_frames: %d, want -1 to %d", n, codecs.MaxBFrames)
	case n <= 0 || codecs.BFrames(c, r.Profile): // none, or as many as asked
		return nil
	case codecs.BFrames(c, ""): // the codec has them, in another profile
		name = r.Profile
	}
	return fmt.Errorf(".b_frames: %s has no B-frames; leave b_frames out or write 0", name)
}

// orList joins names as "a", "a or b" or "a, b or c".
func orList(names []string) string {
	n := len(names) - 1
	if n == 0 {
		return names[0]
	}
	return strings.Join(names[:n], ", ") + " or " + names[n]
}

// ParseFramerate parses a rendition's framerate: a whole number of frames
// per second ("25"), a fraction ("30000/1001"), each number of 1 to 6
// digits with no sign and no leading zero, or one of the decimals "23.976",
// "29.97" and "59.94", which are the NTSC rates 24000/1001, 30000/1001 and
// 60000/1001. The rate is from 1 to codecs.MaxFPS. "" is 0/0, the source's
// rate. Any other text is not ok, and gives 0/0.
func ParseFramerate(s string) (num, den int, ok bool) {
	switch s {
	case "":
		return 0, 0, true
	case "23.976":
		return 24000, 1001, true
	case "29.97":
		return 30000, 1001, true
	case "59.94":
		return 60000, 1001, true
	}
	n, d, fraction := strings.Cut(s, "/")
	num, den = framerateInt(n), 1
	if fraction {
		den = framerateInt(d)
	}
	if num == 0 || den == 0 || num < den || num > codecs.MaxFPS*den {
		return 0, 0, false
	}
	return num, den, true
}

// framerateRE is the shape of one number of a framerate.
var framerateRE = regexp.MustCompile(`^[1-9][0-9]{0,5}$`)

// framerateInt returns the number s of a framerate, or 0 when it is none.
func framerateInt(s string) int {
	if !framerateRE.MatchString(s) {
		return 0
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

// validate returns an error whose text starts with the field after
// "watermark": ".image: ...", or ": ..." for the whole watermark. A
// watermark that sets nothing is off, and valid.
func (w *Watermark) validate() error {
	if *w == (Watermark{}) {
		return nil
	}
	if (w.Text == "") == (w.Image == "") {
		return fmt.Errorf(": set exactly one of text and image, or nothing")
	}
	if w.Image != "" && !imageRE.MatchString(w.Image) {
		return fmt.Errorf(".image: %s is not a png or jpeg asset name", Quote(w.Image))
	}
	if w.Font != "" {
		if w.Text == "" {
			return fmt.Errorf(".font: needs text")
		}
		if !fontRE.MatchString(w.Font) {
			return fmt.Errorf(".font: %s is not a ttf or otf asset name", Quote(w.Font))
		}
	}
	switch w.Position {
	case "", "tl", "tr", "bl", "br", "c":
	default:
		return fmt.Errorf(".position: %s, want tl, tr, bl, br or c", Quote(w.Position))
	}
	for _, m := range []struct {
		name string
		pct  *float64
	}{{"margin_x_pct", w.MarginXPct}, {"margin_y_pct", w.MarginYPct}} {
		switch {
		case m.pct == nil:
		case w.Position == "c":
			return fmt.Errorf(".%s: the centre takes no margin", m.name)
		case !(*m.pct >= 0 && *m.pct <= 100): // NaN too
			return fmt.Errorf(".%s: %v, want 0 to 100", m.name, *m.pct)
		}
	}
	return nil
}

func (o Outputs) validate() error {
	if err := o.checkPassphrase(); err != nil {
		return fmt.Errorf("outputs.srt_passphrase: %w", err)
	}
	if n := len(o.Push); n > MaxPushes {
		return fmt.Errorf("outputs.push: %d pushes, want at most %d", n, MaxPushes)
	}
	for i, p := range o.Push {
		if err := checkURL(p.URL); err != nil {
			return fmt.Errorf("outputs.push[%d].url: %w", i, err)
		}
		if slices.ContainsFunc(o.Push[:i], func(q Push) bool { return q.URL == p.URL }) {
			return fmt.Errorf("outputs.push[%d].url: repeated", i)
		}
		if err := checkPushName(p.Name); err != nil {
			return fmt.Errorf("outputs.push[%d].name: %w", i, err)
		}
	}
	return nil
}

// checkPushName checks the name of a push target: at most MaxPushName
// characters of UTF-8 without a control character, and not blank, which
// would show as a target without a name. A URL is refused, and so
// is the mask: the name is shown to everyone who sees the status, and
// config.Mask hides a URL's key wherever it stands, which Unmask would then
// refuse in every later edit of the shown text. No error quotes the name.
func checkPushName(s string) error {
	if utf8.ValidString(s) {
		if n := utf8.RuneCountInString(s); n > MaxPushName {
			return fmt.Errorf("%d characters, want at most %d", n, MaxPushName)
		}
	}
	switch {
	case s != "" && strings.TrimSpace(s) == "":
		return errors.New("is blank; leave it out for none")
	case s == redact.Mask:
		return errors.New("holds the redaction mask, not a name")
	case strings.Contains(s, "://"):
		return errors.New("holds a URL; the target's address goes in url")
	}
	return checkLabel(s, MaxPushName*utf8.UTFMax)
}

// The lengths of an SRT passphrase, in bytes (R-T5): gosrt takes 10 to 80,
// and libsrt before 1.5 stops at 79.
const (
	minPassphraseBytes = 10
	maxPassphraseBytes = 79
)

// checkPassphrase checks the SRT passphrase (R-T5). Its errors never quote
// the value.
func (o Outputs) checkPassphrase() error {
	p := o.SRTPassphrase
	switch {
	case p == "":
		return nil
	case !o.SRT:
		return errors.New("needs outputs.srt")
	case p == redact.Mask:
		return errors.New(maskNotSecret)
	case len(p) < minPassphraseBytes || len(p) > maxPassphraseBytes:
		return fmt.Errorf("%d bytes, want %d to %d", len(p), minPassphraseBytes, maxPassphraseBytes)
	}
	for i := range len(p) {
		if !passphraseByte(p[i]) {
			return errors.New("holds a character outside A-Z, a-z, 0-9, '.', '_', '~' and '-'")
		}
	}
	return nil
}

// passphraseByte reports whether c may be in an SRT passphrase: the
// characters a URL carries unescaped.
func passphraseByte(c byte) bool {
	switch {
	case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		return true
	case c == '.', c == '_', c == '~', c == '-':
		return true
	}
	return false
}

// maxQuoted is how many bytes of a value an error message quotes.
const maxQuoted = 64

// Quote returns v quoted for an error message, cut to its first 64 bytes
// and marked with … when it is longer: a message never grows with what a
// client sent.
func Quote(v string) string {
	if len(v) <= maxQuoted {
		return strconv.Quote(v)
	}
	n := maxQuoted
	for n > 0 && !utf8.RuneStart(v[n]) {
		n--
	}
	return strconv.Quote(v[:n]) + "…"
}

// Ranges of an input's options.
const (
	maxProgram = 65535 // a program_number is 16 bits
	maxPID     = 8191  // a PID is 13 bits
)

// checkOptions checks the options of input i (R-D3, R-D7, R-D9, R-D12):
// program, pids, headers, then timeout_sec, and returns the first failure
// with its whole field ("inputs[1].pids[0]: ..."). Which scheme takes which
// option is ingest.ParseInput's rule, not this one.
func (in Input) checkOptions(i int) error {
	if in.Program < 0 || in.Program > maxProgram {
		return fmt.Errorf("inputs[%d].program: %d, want 0 to %d", i, in.Program, maxProgram)
	}
	if n := len(in.PIDs); n > MaxPIDs {
		return fmt.Errorf("inputs[%d].pids: %d pids, want at most %d", i, n, MaxPIDs)
	}
	for j, pid := range in.PIDs {
		if pid < 0 || pid > maxPID {
			return fmt.Errorf("inputs[%d].pids[%d]: %d, want 0 to %d", i, j, pid, maxPID)
		}
		if slices.Contains(in.PIDs[:j], pid) {
			return fmt.Errorf("inputs[%d].pids[%d]: %d is repeated", i, j, pid)
		}
	}
	if err := checkHeaders(i, in.Headers); err != nil {
		return err
	}
	if in.TimeoutSec < 0 || in.TimeoutSec > MaxTimeoutSec {
		return fmt.Errorf("inputs[%d].timeout_sec: %d, want 0 to %d", i, in.TimeoutSec, MaxTimeoutSec)
	}
	return nil
}

// forbiddenText is what Validate says of a header an input may not set.
const forbiddenText = "may not be set: a framing or hop-by-hop header, or one the reader sets itself"

// checkHeaders checks the headers of input i by R-D9.
func checkHeaders(i int, h map[string]string) error {
	return CheckHeaderMap(fmt.Sprintf("inputs[%d].headers", i), h, nil)
}

// CheckHeaderMap checks the header map h by R-D9 under the field prefix
// field ("inputs[0].headers", "webhooks.targets[1] (ops).headers"), names
// in byte order so that the first failure is the same every time. reserved
// are further names refused, in lower case; an entry ending in "-" refuses
// every name it starts, as "if-" does. No error quotes a value, and a name
// is quoted only when it is a token: a value pasted in a name's place must
// not come back.
func CheckHeaderMap(field string, h map[string]string, reserved []string) error {
	if len(h) > MaxHeaders {
		return fmt.Errorf("%s: %d headers, want at most %d", field, len(h), MaxHeaders)
	}
	names := slices.Sorted(maps.Keys(h))
	seen := make(map[string]bool, len(names)) // the names in lower case
	for _, name := range names {
		if !headerName(name) {
			return fmt.Errorf("%s: a header name is not a token", field)
		}
		if len(name) > MaxHeaderNameBytes {
			return fmt.Errorf("%s: a header name is %d bytes, want at most %d", field, len(name), MaxHeaderNameBytes)
		}
		at := HeaderFieldIn(field, name)
		lower := asciiLower(name)
		if forbiddenHeader(name) || reservedHeader(lower, reserved) {
			return fmt.Errorf("%s: %s", at, forbiddenText)
		}
		if seen[lower] {
			return fmt.Errorf("%s: is repeated (names are compared without case)", at)
		}
		seen[lower] = true
		if err := checkHeaderValue(h[name]); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
	}
	return nil
}

// reservedHeader reports whether the lower-case name lower is one of
// reserved, or starts an entry of it that ends in "-".
func reservedHeader(lower string, reserved []string) bool {
	for _, r := range reserved {
		if lower == r || (strings.HasSuffix(r, "-") && strings.HasPrefix(lower, r)) {
			return true
		}
	}
	return false
}

// tooManyHeaders is the error of input i holding n headers, more than
// MaxHeaders.
func tooManyHeaders(i, n int) error {
	return fmt.Errorf("inputs[%d].headers: %d headers, want at most %d", i, n, MaxHeaders)
}

// checkHeaderValue checks one header value. Its errors never quote it.
func checkHeaderValue(v string) error {
	switch {
	case v == "":
		return errors.New("the value is empty")
	case len(v) > MaxHeaderValueBytes:
		return fmt.Errorf("the value is %d bytes, want at most %d", len(v), MaxHeaderValueBytes)
	case v == redact.Mask:
		return errors.New(maskNotSecret)
	case slices.Contains(strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == '\t' }), redact.Mask):
		// Bearer xxxxx: the mask typed beside the rest of the value would
		// be stored literally, and the origin would refuse it with no hint.
		return errors.New(maskWordNotSecret)
	case !headerValue(v):
		if blank(v[0]) || blank(v[len(v)-1]) {
			return errors.New("the value starts or ends with a space or a tab")
		}
		return errors.New("the value holds a byte other than visible ASCII, a space or a tab")
	}
	return nil
}

// HeaderField is the field name of a header in an error:
// inputs[1].headers["X-Key"]. A name that is not a token (headerName), or
// is longer than MaxHeaderNameBytes, is not quoted at all, and the field is
// inputs[1].headers: a value pasted in a name's place must not come back in
// an error (R-D9), Unmask's included, which runs before Validate.
func HeaderField(input int, name string) string {
	return HeaderFieldIn("inputs["+strconv.Itoa(input)+"].headers", name)
}

// HeaderFieldIn is HeaderField under any prefix: prefix + `["Name"]`, or
// prefix alone when the name is not a token or is longer than
// MaxHeaderNameBytes.
func HeaderFieldIn(prefix, name string) string {
	if !headerName(name) || len(name) > MaxHeaderNameBytes {
		return prefix
	}
	return prefix + "[" + strconv.Quote(name) + "]"
}

// headerName reports whether s is a token of RFC 9110: one or more tchar,
// which are the letters, the digits and !#$%&'*+-.^_`|~. Its length is not
// judged here.
func headerName(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// forbiddenHeaders are the names an input may not set, in lower case
// (R-D9): framing and hop-by-hop headers, and ones the reader sets itself
// (Range) or relies on (Accept-Encoding, for Go's transparent gzip). Every
// name that starts with "If-" is forbidden too: a conditional request may be
// answered 304.
var forbiddenHeaders = []string{
	"host", "content-length", "transfer-encoding", "connection", "keep-alive", "proxy-connection",
	"proxy-authorization", "upgrade", "te", "trailer", "expect", "range", "accept-encoding",
}

// forbiddenHeader reports whether an input may not set the header s, its
// ASCII case ignored.
func forbiddenHeader(s string) bool {
	lower := asciiLower(s)
	return slices.Contains(forbiddenHeaders, lower) || strings.HasPrefix(lower, "if-")
}

// headerValue reports whether s may be a header's value (R-D9): one or more
// bytes, each visible ASCII (0x21 to 0x7E), a space or a tab, neither first
// nor last a space or a tab. Its length is not judged here.
func headerValue(s string) bool {
	if s == "" || blank(s[0]) || blank(s[len(s)-1]) {
		return false
	}
	for i := range len(s) {
		if c := s[i]; !blank(c) && (c < 0x21 || c > 0x7e) {
			return false
		}
	}
	return true
}

// blank reports whether c is a space or a tab.
func blank(c byte) bool {
	return c == ' ' || c == '\t'
}

// asciiLower returns s with A to Z in lower case and every other byte as it
// is. Unlike strings.ToLower it never changes a byte outside ASCII, so a
// name is compared byte for byte with only the ASCII case folded.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// checkURL checks an input or push URL. Its errors never quote the URL,
// which may hold a secret. Every mask is refused (isMask): the bare mask
// beside what redact.Masked reports, which is no string without "://", and
// a value that holds a masked token.
func checkURL(u string) error {
	switch {
	case u == "":
		return fmt.Errorf("empty")
	case len(u) > MaxURLBytes:
		return fmt.Errorf("%d bytes, want at most %d", len(u), MaxURLBytes)
	case isMask(u):
		return errors.New(maskNotSecret)
	}
	return nil
}
