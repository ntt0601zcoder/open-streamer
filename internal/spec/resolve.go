package spec

// Resolve returns the stream s as it runs under its template t (X13): a
// deep copy of s in which every unit s leaves out is a copy of t's. A unit
// s writes, off values included, is kept whole: a list is never merged
// with t's by index. The units are inputs, layout, audio_language,
// transcode.renditions, transcode.audio, transcode.watermark,
// transcode.video, thumbnail, dvr, live, outputs and playback_policy; inputs and
// layout are left out when empty, renditions when nil, every other unit
// when nil. The transcode block is four units: when either side has one,
// the result's is a new Transcode merged field by field. Name, Title,
// Description, Tags, Disabled and Template are s's. With t nil it is a copy
// of s. Outputs is never nil in the result. Neither s nor t is changed, and
// the result shares no slice, map or pointer with them.
func Resolve(s Stream, t *Template) Stream {
	r := s.clone()
	if t != nil {
		u := t.units().clone()
		if len(r.Inputs) == 0 && len(u.Inputs) > 0 {
			r.Inputs = u.Inputs
		}
		if len(r.Layout) == 0 && len(u.Layout) > 0 {
			r.Layout = u.Layout
		}
		if r.AudioLanguage == nil {
			r.AudioLanguage = u.AudioLanguage
		}
		r.Transcode = mergeTranscode(r.Transcode, u.Transcode)
		if r.Thumbnail == nil {
			r.Thumbnail = u.Thumbnail
		}
		if r.DVR == nil {
			r.DVR = u.DVR
		}
		if r.Live == nil {
			r.Live = u.Live
		}
		if r.Outputs == nil {
			r.Outputs = u.Outputs
		}
		if r.PlaybackPolicy == nil {
			r.PlaybackPolicy = u.PlaybackPolicy
		}
	}
	if r.Outputs == nil {
		r.Outputs = &Outputs{}
	}
	return r
}

// mergeTranscode returns the transcode of a stream whose own is s under a
// template whose own is t, both copies of their own: nil when both are,
// and otherwise a new Transcode holding each of the four units from s
// when s writes it, else from t.
func mergeTranscode(s, t *Transcode) *Transcode {
	if s == nil && t == nil {
		return nil
	}
	var r Transcode
	if s != nil {
		r = *s
	}
	if t == nil {
		return &r
	}
	if r.Renditions == nil {
		r.Renditions = t.Renditions
	}
	if r.Audio == nil {
		r.Audio = t.Audio
	}
	if r.Watermark == nil {
		r.Watermark = t.Watermark
	}
	if r.Video == nil {
		r.Video = t.Video
	}
	return &r
}
