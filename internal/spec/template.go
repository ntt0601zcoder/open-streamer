package spec

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// Limits on templates and their prefixes (R-TP5, R-TP8).
const (
	MaxTemplates      = 100
	MaxPrefixes       = 8
	MaxPrefixSegments = 4
	MaxPrefixJoined   = 61 // bytes of the prefix joined by "-"
	PublishURL        = "publish://"
)

// Template is a set of units that the streams naming it inherit (X13): a
// unit a stream leaves out comes from its template (Resolve). Its units
// have Stream's field names, types and tags; Name, Prefixes, PublishAuth
// and MaxStreams are its own. A template names no template: they do not
// chain.
type Template struct {
	Name        string   `json:"name" yaml:"name"`
	Prefixes    []string `json:"prefixes,omitempty" yaml:"prefixes,omitempty"`         // auto-publish paths (R-TP8)
	PublishAuth bool     `json:"publish_auth,omitempty" yaml:"publish_auth,omitempty"` // a prefix publish needs a publish token (R-TP9)
	MaxStreams  int      `json:"max_streams,omitempty" yaml:"max_streams,omitempty"`   // runtime streams of it at once; 0: no cap of its own

	Inputs        []Input    `json:"inputs,omitempty" yaml:"inputs,omitempty"`
	Layout        []string   `json:"layout,omitempty" yaml:"layout,omitempty"`
	AudioLanguage *string    `json:"audio_language,omitempty" yaml:"audio_language,omitempty"`
	Transcode     *Transcode `json:"transcode,omitempty" yaml:"transcode,omitempty"` // renditions, audio, watermark and video: four units
	Thumbnail     *Thumbnail `json:"thumbnail,omitempty" yaml:"thumbnail,omitempty"`
	DVR           *DVR       `json:"dvr,omitempty" yaml:"dvr,omitempty"`
	Live          *Live      `json:"live,omitempty" yaml:"live,omitempty"`
	Outputs       *Outputs   `json:"outputs,omitempty" yaml:"outputs,omitempty"`
	// PlaybackPolicy is as a stream's.
	PlaybackPolicy *string `json:"playback_policy,omitempty" yaml:"playback_policy,omitempty"`
}

// units returns t's units as a Stream named t.Name, sharing t's slices
// and pointers.
func (t Template) units() Stream {
	return Stream{
		Name:           t.Name,
		Inputs:         t.Inputs,
		Layout:         t.Layout,
		AudioLanguage:  t.AudioLanguage,
		Transcode:      t.Transcode,
		Thumbnail:      t.Thumbnail,
		DVR:            t.DVR,
		Live:           t.Live,
		Outputs:        t.Outputs,
		PlaybackPolicy: t.PlaybackPolicy,
	}
}

// withUnits returns t with its units replaced by s's.
func (t Template) withUnits(s Stream) Template {
	t.Inputs = s.Inputs
	t.Layout = s.Layout
	t.AudioLanguage = s.AudioLanguage
	t.Transcode = s.Transcode
	t.Thumbnail = s.Thumbnail
	t.DVR = s.DVR
	t.Live = s.Live
	t.Outputs = s.Outputs
	t.PlaybackPolicy = s.PlaybackPolicy
	return t
}

// AcceptsPublish reports whether the template takes auto-publishes: it
// has prefixes.
func (t Template) AcceptsPublish() bool { return len(t.Prefixes) > 0 }

// Redacted returns a deep copy of t with its secrets hidden as
// Stream.Redacted hides a stream's.
func (t Template) Redacted() Template {
	t.Prefixes = slices.Clone(t.Prefixes)
	return t.withUnits(t.units().Redacted())
}

// Assets returns the asset names the template refers to, as Stream.Assets.
func (t Template) Assets() []string { return t.units().Assets() }

// Validate is ValidateWith(nil).
func (t Template) Validate() error { return t.ValidateWith(nil) }

// ValidateWith checks the template's shape and returns the first failure,
// naming its field as Stream.Validate does ("spec: validate: inputs[1].url:
// ..."). Each unit is checked by its own rules only, the thumbnail's
// ranges (picture.Thumbnail.Validate) included: what holds across
// units (inputs 1 to 8; a watermark, an encoded audio or video options
// needing renditions; a copy rendition beside a keyframe interval; a codec
// an output cannot carry; the audio language needing an audio layout; the
// labels of dvr.renditions) is checked on each resolved stream. A template
// with prefixes also holds exactly one publish:// input, no listen input and no push (R-TP5).
// listen reports whether an input URL is a listen input (ingest.Listens;
// spec cannot import ingest); nil knows none.
func (t Template) ValidateWith(listen func(url string) bool) error {
	if err := t.validate(listen); err != nil {
		return fmt.Errorf("spec: validate: %w", err)
	}
	return nil
}

func (t Template) validate(listen func(url string) bool) error {
	if !ValidName(t.Name) {
		return fmt.Errorf("name: %s is not a valid name", Quote(t.Name))
	}
	if t.MaxStreams < 0 || t.MaxStreams > MaxStreams {
		return fmt.Errorf("max_streams: %d, want 0 to %d", t.MaxStreams, MaxStreams)
	}
	if n := len(t.Prefixes); n > MaxPrefixes {
		return fmt.Errorf("prefixes: %d prefixes, want at most %d", n, MaxPrefixes)
	}
	for i, p := range t.Prefixes {
		if err := ValidPrefix(p); err != nil {
			return fmt.Errorf("prefixes[%d]: %w", i, err)
		}
		for j, q := range t.Prefixes[:i] {
			if PrefixesOverlap(p, q) {
				return fmt.Errorf("prefixes[%d]: overlaps prefixes[%d]", i, j)
			}
		}
	}
	s := t.units()
	if n := len(s.Inputs); n > MaxInputs {
		return fmt.Errorf("inputs: %d inputs, want at most %d", n, MaxInputs)
	}
	if err := s.validateUnits(false); err != nil {
		return err
	}
	if t.Thumbnail != nil {
		// A stream's thumbnail is judged when it runs (stream.Check); a
		// template's is judged here, where its error names the template.
		th := picture.Thumbnail{IntervalSec: t.Thumbnail.IntervalSec, Height: t.Thumbnail.Height, Quality: t.Thumbnail.Quality}
		if err := th.Validate(); err != nil {
			return err // its text starts with "thumbnail: "
		}
	}
	if !t.AcceptsPublish() {
		return nil
	}
	if !s.Publishes() {
		return errors.New("inputs: a template with prefixes needs one publish:// input")
	}
	if listen != nil {
		for i, in := range s.Inputs {
			if listen(in.URL) {
				return fmt.Errorf("inputs[%d]: a template with prefixes cannot hold a listen input: every runtime stream would claim it", i)
			}
		}
	}
	if len(s.Out().Push) > 0 {
		return errors.New("outputs.push: a template with prefixes cannot push: every runtime stream would push to the same target")
	}
	return nil
}

// prefixSegRE is the shape of one segment of a prefix: letters and digits,
// no "-", so that a name joined from a prefix and a segment tells which
// prefix it came from (R-TP8).
var prefixSegRE = regexp.MustCompile(`^[a-z0-9]{1,61}$`)

// ValidPrefix checks an auto-publish prefix (R-TP8): 1 to
// MaxPrefixSegments segments joined by "/", each of 1 to 61 lower-case
// letters and digits, and at most MaxPrefixJoined bytes once joined by
// "-", which leaves room for "-" and one byte of a name within a stream
// name. Whether it overlaps a protocol's app is config's check.
func ValidPrefix(p string) error {
	if p == "" {
		return errors.New("empty")
	}
	segs := strings.Split(p, "/")
	if len(segs) > MaxPrefixSegments {
		return fmt.Errorf("%s has %d segments, want 1 to %d", Quote(p), len(segs), MaxPrefixSegments)
	}
	for _, seg := range segs {
		if !prefixSegRE.MatchString(seg) {
			return fmt.Errorf("%s is not segments of a-z and 0-9 joined by /", Quote(p))
		}
	}
	if len(p) > MaxPrefixJoined {
		return fmt.Errorf("%s is %d bytes, want at most %d", Quote(p), len(p), MaxPrefixJoined)
	}
	return nil
}

// PrefixesOverlap reports whether the paths a and b overlap: they are
// equal, or one is a segment-prefix of the other ("cams" and "cams/hd"; not
// "cams" and "camsx"). It compares whole segments, so either may be a
// protocol's app holding an inner "/".
func PrefixesOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// JoinName returns the name of the runtime stream a publish to
// <prefix>/<seg> creates (R-TP8): the whole path joined by "-". The caller
// checks that it is ValidName.
func JoinName(prefix, seg string) string {
	return strings.ReplaceAll(prefix, "/", "-") + "-" + seg
}
