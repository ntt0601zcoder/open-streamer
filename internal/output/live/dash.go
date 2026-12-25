package live

import (
	"math"
	"strconv"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
)

const typeMPD = "application/dash+xml"

func init() {
	playlistRoutes = append(playlistRoutes, playlistRoute{
		dir:   dirCMAF,
		match: func(name string) bool { return name == "index.mpd" },
		build: func(_ *Packager, s Snapshot, _ string) ([]byte, string, bool) {
			body := buildMPD(s)
			return body, typeMPD, body != nil
		},
	})
}

// buildMPD renders cmaf/index.mpd from the listed prefix of the window: one
// Period per epoch that has a listed part, one AdaptationSet per track that
// has an init segment, a codec string and a listed part in it (a track
// without a codec string was counted once in Packager.CodecErrors). With
// Snapshot.ABR, video tracks of one codec share an AdaptationSet instead
// (see buildPeriod). With a declared audio language, the sets of the lowest
// known audio track carry it as lang (R-L3, R-L4). timeShiftBufferDepth is
// Window segments of the longest listed duration (longestListed), or what
// is listed when that is longer, and suggestedPresentationDelay is
// SuggestedDelay of the listed segments: at a keyframe interval of 10 s, a
// delay of three 2 s targets would point a player past the last listed
// segment, where it stalls. It returns nil when nothing is listed.
func buildMPD(s Snapshot) []byte {
	if s.Listed == 0 || s.AST.IsZero() {
		return nil
	}
	target := media.ToDuration(s.Target)
	longest := media.ToDuration(longestListed(s))
	var listed int64
	for _, d := range listedDurations(s) {
		listed += d
	}
	depth := max(longest*time.Duration(s.Window), media.ToDuration(listed))
	now := s.Now
	m := dash.MPD{
		Type:                       "dynamic",
		Profiles:                   dash.ProfileLive,
		AvailabilityStartTime:      &s.AST,
		PublishTime:                &now,
		MinimumUpdatePeriod:        dash.Duration(target),
		TimeShiftBufferDepth:       dash.Duration(depth),
		SuggestedPresentationDelay: dash.Duration(SuggestedDelay(s.Target, listedDurations(s))),
		MinBufferTime:              dash.Duration(target),
		UTCTiming: &dash.UTCTiming{
			SchemeIDURI: dash.UTCTimingDirect,
			Value:       now.UTC().Format(time.RFC3339Nano),
		},
	}
	var label audioLabel
	if _, aTrack, _, haveA := lowestTracks(s); haveA {
		label = audioLabel{track: aTrack, lang: s.audioLanguage()}
	}
	for _, e := range s.Epochs {
		if per, ok := buildPeriod(s, e, label); ok {
			m.Periods = append(m.Periods, per)
		}
	}
	if len(m.Periods) == 0 {
		return nil
	}
	return m.Encode()
}

// longestListed returns the duration of the longest listed segment, at least
// the target, in 90 kHz ticks.
func longestListed(s Snapshot) int64 {
	d := s.Target
	for _, seg := range s.Segments[:s.Listed] {
		d = max(d, seg.Duration)
	}
	return d
}

// listedDurations are the durations of the listed segments, in 90 kHz ticks.
func listedDurations(s Snapshot) []int64 {
	out := make([]int64, 0, s.Listed)
	for _, seg := range s.Segments[:s.Listed] {
		out = append(out, seg.Duration)
	}
	return out
}

// DelaySegments is how many of the last segments SuggestedDelay judges in a
// manifest that lists more, as a DVR's rolling one does: the live window's
// default length.
const DelaySegments = defaultWindow

// SuggestedDelay is the suggestedPresentationDelay of a DASH manifest at the
// target whose last segments last durs, in 90 kHz ticks: three of the
// longest of them, but no more than they last together, so that a player
// that keeps it joins at a listed segment; and never less than three
// targets, which a manifest of segments at or below the target keeps.
func SuggestedDelay(target int64, durs []int64) time.Duration {
	durs = durs[max(0, len(durs)-DelaySegments):]
	var longest, sum int64
	for _, d := range durs {
		longest = max(longest, d)
		sum += d
	}
	return media.ToDuration(max(3*target, min(3*longest, sum)))
}

// audioLabel is the declared audio language and the track that carries it,
// the lowest known audio track (R-L3). An empty lang labels no set.
type audioLabel struct {
	track int
	lang  string
}

// buildPeriod returns an epoch's Period, if any track has a set in it. Sets
// are in order of their lowest track. label goes to buildSet.
//
// With Snapshot.ABR (ruling R-B6) the video tracks with the same codec share
// one AdaptationSet, each Representation with its own SegmentTemplate, and
// the set has no segmentAlignment attribute: part numbers stay per track, so
// after a gap the Representations' numbers differ. Audio tracks keep one set
// each.
func buildPeriod(s Snapshot, e EpochInfo, label audioLabel) (dash.Period, bool) {
	per := dash.Period{ID: "e" + strconv.FormatUint(uint64(e.Epoch), 10), Start: dash.Duration(e.Start)}
	videoSet := map[media.Codec]int{} // ABR: codec -> index of its set in per.AdaptationSets
	for _, et := range e.Tracks {
		if et.Init == nil || et.Config == nil || et.Codec == "" {
			continue
		}
		if !s.ABR || et.Config.Codec.Kind() != media.KindVideo {
			if as, ok := buildSet(s, e, et, label); ok {
				per.AdaptationSets = append(per.AdaptationSets, as)
			}
			continue
		}
		rep, tpl, ok := buildRep(s, e, et)
		if !ok {
			continue
		}
		rep.SegmentTemplate = tpl
		if i, found := videoSet[et.Config.Codec]; found {
			per.AdaptationSets[i].Representations = append(per.AdaptationSets[i].Representations, rep)
			continue
		}
		videoSet[et.Config.Codec] = len(per.AdaptationSets)
		per.AdaptationSets = append(per.AdaptationSets, dash.AdaptationSet{
			ContentType:     "video",
			MimeType:        "video/mp4",
			Representations: []dash.Representation{rep},
		})
	}
	return per, len(per.AdaptationSets) > 0
}

// buildSet returns the track's set, with the SegmentTemplate at set level,
// if it has a listed part. The set of label.track, the lowest known audio
// track (the one cmaf/master.m3u8 lists, ruling R-B5), carries label.lang
// as lang (R-L3); every other set carries none.
func buildSet(s Snapshot, e EpochInfo, et EpochTrack, label audioLabel) (dash.AdaptationSet, bool) {
	rep, tpl, ok := buildRep(s, e, et)
	if !ok {
		return dash.AdaptationSet{}, false
	}
	as := dash.AdaptationSet{SegmentAlignment: true, SegmentTemplate: tpl}
	if et.Config.Codec.Kind() == media.KindAudio {
		as.ContentType, as.MimeType = "audio", "audio/mp4"
		if et.Track == label.track {
			as.Lang = label.lang
		}
	} else {
		as.ContentType, as.MimeType = "video", "video/mp4"
	}
	as.Representations = []dash.Representation{rep}
	return as, true
}

// buildRep returns the track's Representation, without a template, and its
// SegmentTemplate, if it has a listed part in the epoch.
func buildRep(s Snapshot, e EpochInfo, et EpochTrack) (dash.Representation, *dash.SegmentTemplate, bool) {
	ts := fmp4.Timescale(et.Config)
	if ts == 0 {
		return dash.Representation{}, nil, false
	}
	var tl dash.SegmentTimeline
	var first uint64
	peak := 1.0
	for _, seg := range s.Segments[:s.Listed] {
		if seg.Epoch != e.Epoch {
			continue
		}
		for _, part := range seg.Parts {
			if part.Track != et.Track { // part.N is consecutive within an epoch: the packager never leaves a hole
				continue
			}
			if len(tl.S) == 0 {
				first = part.N
			}
			t, d := part.Timing.Earliest, part.Timing.Duration
			tl.S = append(tl.S, dash.S{T: &t, D: d})
			if d > 0 {
				peak = max(peak, float64(len(part.Data))*8*float64(ts)/float64(d))
			}
		}
	}
	if len(tl.S) == 0 {
		return dash.Representation{}, nil, false
	}
	pto := max(media.Rescale(e.Anchor.Start, int(ts)), 0)
	track := strconv.Itoa(et.Track)
	rep := dash.Representation{ID: track, Codecs: et.Codec, Bandwidth: int(math.Ceil(peak))}
	tpl := &dash.SegmentTemplate{
		Timescale:              ts,
		PresentationTimeOffset: uint64(pto),
		Initialization:         "init-" + track + "-" + strconv.FormatUint(uint64(e.Epoch), 10) + ".mp4",
		Media:                  track + "-$Number$.m4s",
		StartNumber:            &first,
		Timeline:               &tl,
	}
	if et.Config.Codec.Kind() == media.KindAudio {
		rep.AudioSamplingRate = et.Config.SampleRate
		rep.AudioChannelConfiguration = &dash.AudioChannelConfiguration{
			SchemeIDURI: dash.AudioChannelScheme,
			Value:       strconv.Itoa(et.Config.Channels),
		}
	} else {
		rep.Width, rep.Height = et.Config.Width, et.Config.Height
	}
	return rep, tpl, true
}
