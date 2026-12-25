package dvr

import (
	"math"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
)

// astLead is how far the dynamic MPD's availabilityStartTime is before the recording's AST (R-DV13, before delay).
// The AST is the wall start of the first recorded segment, but a period's presentation begins at its first, the
// earliest part of its first segment, and audio may begin before the keyframe that starts the segment (N10): the
// first period's start would be negative. A second covers any audio lead a packager writes.
const astLead = time.Second

// periodRun is a run of consecutive listed segments of one period: w.Segs[from:to]. part numbers the runs of one
// period that a hole splits (periodRuns), from 0.
type periodRun struct {
	period   uint32
	part     int
	from, to int
}

// id is the run's Period id: "p<period>", and "p<period>.<part>" for a later part of a period a hole splits.
func (pr periodRun) id() string {
	id := "p" + strconv.FormatUint(uint64(pr.period), 10)
	if pr.part > 0 {
		id += "." + strconv.Itoa(pr.part)
	}
	return id
}

// periodRuns splits w's segments into runs of one period, in order. A run of seq lists a period's segments
// together, so each listed period is one run; with holes set, a period is also split where more than 1 s of wall
// lies between a segment's end and the next one's start (R-DV23's rule: a write drop or a stall inside one session
// and epoch), so a static MPD's presentation leaves the hole out as it does between periods.
func periodRuns(w window, holes bool) []periodRun {
	var out []periodRun
	for i, s := range w.Segs {
		if n := len(out); n > 0 && out[n-1].period == s.Period {
			prev := w.Segs[i-1]
			p := w.Periods[s.Period]
			if !holes || wallUS(p, s.Start)-wallUS(p, prev.End) <= gapUS {
				out[n-1].to = i + 1
				continue
			}
			out = append(out, periodRun{period: s.Period, part: out[n-1].part + 1, from: i, to: i + 1})
			continue
		}
		out = append(out, periodRun{period: s.Period, from: i, to: i + 1})
	}
	return out
}

// partSpan returns a part's earliest time and its end on the 90 kHz clock (ticksOf rounds both down).
func partSpan(p partRec, scale uint32) (lo, hi int64) {
	return ticksOf(p.Earliest, scale), ticksOf(p.Earliest+p.Dur, scale)
}

// mediaSpan returns the 90 kHz span of segs: from the smallest earliest time of the first segment's parts (its
// start when it has none) to the largest end of any segment or part.
func mediaSpan(w window, segs []segRec) (lo, hi int64) {
	first := segs[0]
	lo = first.Start
	for i, p := range first.Parts {
		if t, _ := partSpan(p, w.Tracks[mapRef{first.Period, p.Track}].Scale); i == 0 || t < lo {
			lo = t
		}
	}
	for _, s := range segs {
		hi = max(hi, s.End)
		for _, p := range s.Parts {
			_, e := partSpan(p, w.Tracks[mapRef{s.Period, p.Track}].Scale)
			hi = max(hi, e)
		}
	}
	return lo, hi
}

// wallSpan is the wall span w lists: from the earliest wall start of any listed segment or part to the latest
// wall end. It is the dynamic MPD's timeShiftBufferDepth (at least what any representation's timeline lists, as
// osconform's timeshift-depth rule checks) and what a response notes for retention's grace (served).
func wallSpan(w window) time.Duration {
	var lo, hi time.Time
	widen := func(p periodRec, from, to int64) {
		f, t := wallOf(p, from), wallOf(p, to)
		if lo.IsZero() || f.Before(lo) {
			lo = f
		}
		if hi.IsZero() || t.After(hi) {
			hi = t
		}
	}
	for _, s := range w.Segs {
		p := w.Periods[s.Period]
		widen(p, s.Start, s.End)
		for _, pt := range s.Parts {
			from, to := partSpan(pt, w.Tracks[mapRef{s.Period, pt.Track}].Scale)
			widen(p, from, to)
		}
	}
	return hi.Sub(lo)
}

// segmentDurations are the durations of the listed segments, in 90 kHz ticks, in order: live.SuggestedDelay judges
// the last live.DelaySegments of them, as live does its window, so that one long segment hours before the edge of a
// rolling window does not keep the delay long.
func segmentDurations(w window) []int64 {
	out := make([]int64, 0, len(w.Segs))
	for _, s := range w.Segs {
		out = append(out, s.Dur)
	}
	return out
}

// rescaleDown converts 90 kHz ticks to a timescale, rounded down, so that a presentationTimeOffset taken from the
// smallest earliest time of some parts is never above any of them in their own timescale (ticksOf rounds down too).
// A negative time is 0.
func rescaleDown(ticks int64, scale uint32) uint64 {
	if ticks <= 0 {
		return 0
	}
	hi, lo := bits.Mul64(uint64(ticks), uint64(scale))
	q, _ := bits.Div64(hi, lo, media.ClockRate) // hi < ClockRate: ticks < 2^63 and scale < 2^32
	return q
}

// buildMPD renders index.mpd for a final request (R-DV13); nil when w has no representation.
//
// One Period per listed period, id "p<period>", with live's sets and representations (live/dash.go's buildPeriod,
// per track): a track with a codec string and a listed part has a representation, whose id is its track, whose
// SegmentTimeline lists every listed part by its t and d, and whose $Number$ is n from the first listed part's. In an
// ABR period the video tracks of one codec share a set, each with its own template; otherwise each track has its
// own set, aligned. The set of the audio track labelled a0 carries lang when media.ValidLanguage accepts it. A run of
// parts of one duration, each starting where the one before ended, is one S with r.
//
// A rolling request is dynamic: availabilityStartTime is the recording's AST less astLead plus Delay, a Period's
// start is the wall of its first (R-DV10) less the AST less astLead, so every segment is available at its wall end
// plus Delay, and its presentationTimeOffset is first; timeShiftBufferDepth is the listed span (wallSpan);
// publishTime, minimumUpdatePeriod, suggestedPresentationDelay, minBufferTime and UTCTiming are live's, by the target
// of the last segments. A range is
// static: a period with a hole of more than 1 s inside it is one Period per part, "p<period>.<part>" after the
// first (periodRuns), and Periods are back to back, so no hole is in the presentation; each Period's duration is its
// listed media span (mediaSpan) and its presentationTimeOffset the smallest earliest time of its first listed
// segment's parts, and mediaPresentationDuration is their sum; nothing in it depends on now.
func buildMPD(w window, r Request, now time.Time, lang string) []byte {
	if len(w.Segs) == 0 {
		return nil
	}
	if !media.ValidLanguage(lang) {
		lang = ""
	}
	m := dash.MPD{Profiles: dash.ProfileLive, MinBufferTime: dash.Duration(media.ToDuration(w.Target))}
	if r.Rolling {
		target := media.ToDuration(w.EdgeTarget)
		m.MinBufferTime = dash.Duration(target)
		base := w.AST.Add(-astLead)
		ast, pub := base.Add(r.Delay), now
		m.Type = "dynamic"
		m.AvailabilityStartTime, m.PublishTime = &ast, &pub
		m.MinimumUpdatePeriod = dash.Duration(target)
		m.TimeShiftBufferDepth = dash.Duration(ceilMS(wallSpan(w)))
		m.SuggestedPresentationDelay = dash.Duration(live.SuggestedDelay(w.EdgeTarget, segmentDurations(w)))
		m.UTCTiming = &dash.UTCTiming{SchemeIDURI: dash.UTCTimingDirect, Value: now.UTC().Format(time.RFC3339Nano)}
		for _, pr := range periodRuns(w, false) {
			p := w.Periods[pr.period]
			first, start := p.First, wallOf(p, p.First).Sub(base)
			if start < 0 { // a first more than astLead before the AST: no packager writes one
				first += int64(-start/time.Microsecond) * media.ClockRate / 1_000_000
				start = 0
			}
			if per, ok := buildPeriod(w, pr, first, lang); ok {
				per.Start = dash.Duration(start)
				m.Periods = append(m.Periods, per)
			}
		}
	} else {
		m.Type = "static"
		var at time.Duration
		for _, pr := range periodRuns(w, true) {
			lo, hi := mediaSpan(w, w.Segs[pr.from:pr.to])
			per, ok := buildPeriod(w, pr, lo, lang)
			if !ok {
				continue
			}
			d := media.ToDuration(hi - lo)
			per.Start, per.Duration = dash.Duration(at), dash.Duration(d)
			at += d
			m.Periods = append(m.Periods, per)
		}
		m.MediaPresentationDuration = dash.Duration(at)
	}
	if len(m.Periods) == 0 {
		return nil
	}
	return m.Encode()
}

// ceilMS rounds d up to a whole millisecond.
func ceilMS(d time.Duration) time.Duration {
	if r := d % time.Millisecond; r > 0 {
		d += time.Millisecond - r
	}
	return d
}

// buildPeriod returns a period's Period, without its start and duration; ok false when no track has a
// representation in it. pto is the presentationTimeOffset on the 90 kHz clock. Sets are in the order of their lowest
// track, as live's.
func buildPeriod(w window, pr periodRun, pto int64, lang string) (dash.Period, bool) {
	p := w.Periods[pr.period]
	per := dash.Period{ID: pr.id()}
	segs := w.Segs[pr.from:pr.to]
	var tracks []int
	for _, s := range segs {
		for _, pt := range s.Parts {
			if !slices.Contains(tracks, pt.Track) {
				tracks = append(tracks, pt.Track)
			}
		}
	}
	slices.Sort(tracks)
	videoSet := map[string]int{} // ABR: codec family -> index of its set in per.AdaptationSets
	for _, track := range tracks {
		k := w.Tracks[mapRef{pr.period, track}]
		rep, tpl, label, ok := buildRep(segs, k, pto)
		if !ok {
			continue
		}
		if !p.ABR || k.Kind != kindVideo {
			as := dash.AdaptationSet{SegmentAlignment: true, SegmentTemplate: tpl, Representations: []dash.Representation{rep}}
			as.ContentType, as.MimeType = "video", "video/mp4"
			if k.Kind == kindAudio {
				as.ContentType, as.MimeType = "audio", "audio/mp4"
				if label == audioRendition {
					as.Lang = lang
				}
			}
			per.AdaptationSets = append(per.AdaptationSets, as)
			continue
		}
		rep.SegmentTemplate = tpl
		family, _, _ := strings.Cut(k.Codec, ".")
		if i, found := videoSet[family]; found {
			per.AdaptationSets[i].Representations = append(per.AdaptationSets[i].Representations, rep)
			continue
		}
		videoSet[family] = len(per.AdaptationSets)
		per.AdaptationSets = append(per.AdaptationSets, dash.AdaptationSet{
			ContentType:     "video",
			MimeType:        "video/mp4",
			Representations: []dash.Representation{rep},
		})
	}
	return per, len(per.AdaptationSets) > 0
}

// The track kinds a track record names.
const (
	kindVideo = "video"
	kindAudio = "audio"
)

// buildRep returns a track's Representation, without a template, its SegmentTemplate and the rendition label of its
// parts, when it has a codec string and a listed part in segs. n is consecutive within a period's track: the writer
// numbers only the parts it writes.
func buildRep(segs []segRec, k trackRec, pto int64) (dash.Representation, *dash.SegmentTemplate, string, bool) {
	if k.Codec == "" || k.Scale == 0 {
		return dash.Representation{}, nil, "", false
	}
	var tl dash.SegmentTimeline
	var next uint64 // the end of the last part listed
	var first uint64
	var label string
	peak := 1.0
	for _, s := range segs {
		for _, pt := range s.Parts {
			if pt.Track != k.Track {
				continue
			}
			if len(tl.S) == 0 {
				first, label = pt.N, pt.R
			}
			// A part that starts where the previous ended with its duration repeats the last S (S@r): a 6 h range
			// of a full ladder is then well under M6.4's rewrite cap, as one S per part is not.
			if n := len(tl.S); n > 0 && tl.S[n-1].D == pt.Dur && pt.Earliest == next {
				tl.S[n-1].R++
			} else {
				t := pt.Earliest
				tl.S = append(tl.S, dash.S{T: &t, D: pt.Dur})
			}
			next = pt.Earliest + pt.Dur
			if pt.Dur > 0 {
				peak = max(peak, float64(pt.Data.Len)*8*float64(k.Scale)/float64(pt.Dur))
			}
		}
	}
	if len(tl.S) == 0 {
		return dash.Representation{}, nil, "", false
	}
	track := strconv.Itoa(k.Track)
	rep := dash.Representation{ID: track, Codecs: k.Codec, Bandwidth: int(math.Ceil(peak))}
	tpl := &dash.SegmentTemplate{
		Timescale:              k.Scale,
		PresentationTimeOffset: rescaleDown(pto, k.Scale),
		Initialization:         live.InitName(k.Track, k.Period),
		Media:                  track + "-$Number$.m4s",
		StartNumber:            &first,
		Timeline:               &tl,
	}
	if k.Kind == kindAudio {
		rep.AudioSamplingRate = k.Rate
		rep.AudioChannelConfiguration = &dash.AudioChannelConfiguration{
			SchemeIDURI: dash.AudioChannelScheme,
			Value:       strconv.Itoa(k.Chans),
		}
	} else {
		rep.Width, rep.Height = k.Width, k.Height
	}
	return rep, tpl, label, true
}
