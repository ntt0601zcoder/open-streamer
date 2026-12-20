package spec

import (
	"reflect"
	"slices"
)

// Change is how an edit to a stream is applied (R-D6). The classes are
// ordered by how much of the stream an edit touches.
type Change uint8

// The ways an edit is applied.
const (
	ChangeNone    Change = iota // the documents are equal
	ChangeOutputs               // they differ only in outputs and playback_policy: applied in place
	ChangeLive                  // they differ in inputs, transcode.watermark, audio_language or dvr, maybe in outputs, and nowhere else: applied to the running pipeline
	ChangeRebuild               // they differ elsewhere: the stream is rebuilt
)

// Diff returns how the edit from old to new is applied: ChangeNone when
// the documents are equal; ChangeOutputs when they differ only in outputs
// (a reordering of pushes included) and in the playback policy, which the
// play gate reads at each request; ChangeLive when they differ in the
// inputs (their order included), in the audio language (set and cleared
// included), in the DVR (turned on and off included) or, when both have a
// ladder, in its watermark (added and removed included), and maybe in
// outputs, but nowhere else; and ChangeRebuild otherwise. Nil and empty
// slices are equal, an empty layout and video then audio are equal, and so
// are no DVR and a DVR that sets nothing. A unit written off equals the
// unit left out: no outputs and outputs {}, no thumbnail and one that is
// off, no watermark and watermark {}, no audio and audio {}, no audio
// language and "", no playback policy and "", and no transcode and one without renditions, whose
// audio and watermark do nothing. Template is not compared: Diff is meant
// for resolved documents (Resolve), whose units already hold what the
// template gives.
func Diff(old, new Stream) Change {
	o, n := old.normal().effective(), new.normal().effective()
	if reflect.DeepEqual(o, n) {
		return ChangeNone
	}
	o.Outputs, n.Outputs = nil, nil
	o.PlaybackPolicy, n.PlaybackPolicy = nil, nil
	if reflect.DeepEqual(o, n) {
		return ChangeOutputs
	}
	// o and n are deep copies: clearing their fields leaves old and new as
	// they were.
	o.Inputs, n.Inputs = nil, nil
	o.AudioLanguage, n.AudioLanguage = nil, nil
	o.DVR, n.DVR = nil, nil
	if o.Transcode != nil && n.Transcode != nil {
		o.Transcode.Watermark, n.Transcode.Watermark = nil, nil
	}
	if reflect.DeepEqual(o, n) {
		return ChangeLive
	}
	return ChangeRebuild
}

// effective returns s, a copy of its own (normal's), as Diff compares it:
// Template cleared, and every unit that is written off, or written as its
// default, made the unit left out: outputs {} nil, a thumbnail that is off
// nil, a transcode without renditions nil, and in a ladder audio {} and
// watermark {} nil; audio_language "" nil; playback_policy "" nil; dvr {}
// nil; layout [video, audio] nil.
func (s Stream) effective() Stream {
	s.Template = ""
	if s.DVR != nil && *s.DVR == (DVR{}) {
		s.DVR = nil
	}
	if slices.Equal(s.Layout, []string{"video", "audio"}) {
		s.Layout = nil
	}
	if s.Outputs != nil && reflect.DeepEqual(*s.Outputs, Outputs{}) {
		s.Outputs = nil
	}
	if !s.Thumbnails() {
		s.Thumbnail = nil
	}
	if s.Language() == "" {
		s.AudioLanguage = nil
	}
	if s.Policy() == "" {
		s.PlaybackPolicy = nil
	}
	switch {
	case s.Ladder() == nil:
		s.Transcode = nil
	default:
		if s.Transcode.Audio != nil && *s.Transcode.Audio == (Audio{}) {
			s.Transcode.Audio = nil
		}
		if s.Transcode.Watermark != nil && *s.Transcode.Watermark == (Watermark{}) {
			s.Transcode.Watermark = nil
		}
	}
	return s
}
