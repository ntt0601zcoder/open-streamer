package spec

import (
	"reflect"
	"slices"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// Change is how an edit to a stream is applied (R-D6). The classes are
// ordered by how much of the stream an edit touches.
type Change uint8

// The ways an edit is applied.
const (
	ChangeNone    Change = iota // nothing that runs differs
	ChangeOutputs               // they differ only in outputs and playback_policy: applied in place
	ChangeLive                  // they differ in inputs, transcode.watermark, transcode.audio.gain_db, audio_language, dvr or live, maybe in outputs, and nowhere else: applied to the running pipeline
	ChangeRebuild               // they differ elsewhere: the stream is rebuilt
)

// Diff returns how the edit from old to new is applied: ChangeNone when
// they run the same; ChangeOutputs when they differ only in outputs
// (a reordering of pushes included) and in the playback policy, which the
// play gate reads at each request; ChangeLive when they differ in the
// inputs (their order included), in the audio language (set and cleared
// included), in the DVR (turned on and off included), in the live segments
// or, when both have a ladder, in its watermark (added and removed
// included) or its audio's gain, and maybe in outputs, but nowhere else;
// and ChangeRebuild otherwise. Nil and empty
// slices are equal, an empty layout and video then audio are equal, and so
// are no DVR and a DVR that sets nothing, and a live block and one that
// writes its defaults. A unit written off equals the
// unit left out: no outputs and outputs {}, no thumbnail and one that is
// off, no watermark and watermark {}, no audio and audio {}, no video
// options and ones that are off, no audio language and "", no playback
// policy and "", and no transcode and one without renditions, whose other
// units do nothing. A rendition that writes a default of its codec's equals
// one that leaves it out (Rendition.effective). Title, Description and Tags
// are not compared: nothing that runs reads them (SameMetadata tells such an
// edit). Neither is Template: Diff is meant for resolved documents (Resolve),
// whose units already hold what the template gives.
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
	o.Live, n.Live = nil, nil
	if o.Transcode != nil && n.Transcode != nil {
		o.Transcode.Watermark, n.Transcode.Watermark = nil, nil
		o.Transcode.Audio, n.Transcode.Audio = withoutGain(o.Transcode.Audio), withoutGain(n.Transcode.Audio)
	}
	if reflect.DeepEqual(o, n) {
		return ChangeLive
	}
	return ChangeRebuild
}

// withoutGain returns a without its gain; nil when it then sets nothing, as
// effective has it.
func withoutGain(a *Audio) *Audio {
	if a == nil {
		return nil
	}
	b := *a
	if b.GainDB = 0; b == (Audio{}) {
		return nil
	}
	return &b
}

// effective returns s, a copy of its own (normal's), as Diff compares it:
// Title, Description, Tags and Template cleared, and every unit that is
// written off, or written as its default, made the unit left out: outputs
// {} nil, a thumbnail that is off nil, a transcode without renditions nil,
// and in a ladder audio {}, watermark {} and video options that are off
// nil, the deinterlace mode progressive empty and each rendition its
// effective one; audio_language "" nil; playback_policy "" nil; a dvr's
// renditions all nil, and dvr {} nil; live of the defaults nil and any
// other with them filled in; layout [video, audio] nil.
func (s Stream) effective() Stream {
	s.Title, s.Description, s.Tags = "", "", nil
	s.Template = ""
	if s.DVR != nil && s.DVR.Renditions != nil && s.DVR.Renditions.Mode == RecordAll {
		s.DVR.Renditions = nil
	}
	if s.DVR != nil && *s.DVR == (DVR{}) {
		s.DVR = nil
	}
	if l := s.LiveOf(); l == (Live{DefaultSegmentSec, DefaultWindowSegments}) {
		s.Live = nil
	} else {
		s.Live = &l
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
		if v := s.Transcode.Video; v != nil {
			switch {
			case v.off():
				s.Transcode.Video = nil
			case v.Deinterlace == progressive:
				v.Deinterlace = ""
			}
		}
		for i, r := range s.Transcode.Renditions {
			s.Transcode.Renditions[i] = r.effective()
		}
	}
	return s
}

// effective returns r with every field that writes what leaving it out
// means made empty, in this order: the codec h264, the codec's software
// encoder, the codec's default profile, the encoder's default preset, the
// default number of B-frames, and the resize mode pad beside both sides.
// b_frames -1 is 0, and either is empty where the codec and profile have no
// B-frames. The defaults are internal/codecs', which the transcoder reads
// too.
func (r Rendition) effective() Rendition {
	c, ok := codecs.Of(r.Codec)
	if !ok || r.Copy {
		return r // no document Validate accepts, or nothing to fold
	}
	if r.Codec == codecs.H264 {
		r.Codec = ""
	}
	if r.Encoder == codecs.Software(c) {
		r.Encoder = ""
	}
	if r.Profile == codecs.DefaultProfile(c) {
		r.Profile = ""
	}
	if r.Preset == codecs.DefaultPreset(c, r.Encoder) {
		r.Preset = ""
	}
	if r.BFrames != nil {
		n := max(*r.BFrames, 0)
		r.BFrames = &n
		if def := codecs.BFrames(c, r.Profile); (def && n == codecs.DefaultBFrames) || (!def && n == 0) {
			r.BFrames = nil
		}
	}
	if m, ok := picture.ParseResize(r.ResizeMode); ok && m == picture.ResizePad && r.Width != 0 && r.Height != 0 {
		r.ResizeMode = ""
	}
	return r
}
