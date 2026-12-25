package conform

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// Container rule names, checked by the readers (ReadHLS, ReadDASH, ReadTS)
// on top of the frame rules.
const (
	// RuleSegmentKey: the first video frame of every segment is a keyframe;
	// a TS segment whose demuxer dropped frames for lack of a config also
	// breaks it.
	RuleSegmentKey = "segment-starts-on-key"
	// RuleExtinf: |EXTINF − media duration| is at most one frame of the
	// playlist's track, in integer ticks.
	RuleExtinf = "extinf-matches"
	// RuleCodecString: DASH @codecs equals the codec string of the period's
	// content, and the HLS master's CODECS holds the codec string of every
	// epoch's content in the capture.
	RuleCodecString = "codec-string"
	// RuleConfigSignalled: every config change falls on a discontinuity or
	// a new period.
	RuleConfigSignalled = "config-change-signalled"
	// RuleASTStable: the MPD's availabilityStartTime is the same on every
	// refresh (polling mode).
	RuleASTStable = "mpd-ast-stable"
	// RulePeriodOrder: each period starts at or after the previous period's
	// start plus its media, with 1 ms tolerance.
	RulePeriodOrder = "period-order"
	// RuleTimeline: each S@t is the segment's earliest presentation time and
	// S@d its summed sample durations.
	RuleTimeline = "timeline-matches-media"
	// RuleSegmentAvailable: every listed segment (and the init it needs)
	// answers 200.
	RuleSegmentAvailable = "segment-available"
	// RuleRenditionDiscontinuity: the media playlists of an HLS master
	// agree on discontinuity sequence numbers (RFC 8216 section 6.2.4).
	RuleRenditionDiscontinuity = "rendition-discontinuity"
	// RuleRenditionSequence: the media playlists of an HLS master have the
	// same MEDIA-SEQUENCE (ReadOptions.AlignedSequences only).
	RuleRenditionSequence = "rendition-sequence"
	// RuleGapDuration: an HLS gap entry's EXTINF matches the same media
	// sequence number's EXTINF in the other renditions, or one of them
	// where they disagree (ReadOptions.AlignedSequences only).
	RuleGapDuration = "gap-duration"
	// RuleVariantAlignment: the variants of an ABR presentation segment
	// alike. HLS (ReadOptions.AlignedSequences only): the first video frame
	// of one media sequence number has the same PTS in every playlist, where
	// all of them start with a keyframe. DASH: no segment of a video
	// representation contains the start of another's strictly inside it,
	// and with segmentAlignment the timelines are equal.
	RuleVariantAlignment = "variant-aligned"
	// RuleVariantBandwidth: an HLS variant's measured peak bitrate, with its
	// default audio rendition, does not exceed 1.1 times its BANDWIDTH
	// (ReadOptions.AlignedSequences only).
	RuleVariantBandwidth = "variant-bandwidth"
	// RuleAudioLanguage: the audio language of an HLS master's TYPE=AUDIO
	// renditions and of an MPD's audio adaptation sets (R-L6). A value must
	// pass media.ValidLanguageSyntax. With ReadOptions.AudioLanguage set, no
	// audio rendition or set carries another value; a master or MPD version
	// that has audio and carries no other value carries it on one of them
	// (a version with another value is reported for that value only); and
	// the URL read is not an HLS media playlist. Values compare
	// case-insensitively, and each violation is reported once per URL and
	// value.
	RuleAudioLanguage = "audio-language"
	// RuleDateOrder: at a time reset, an HLS entry's program date-time is
	// not before what precedes it (R-DV19): the entry that opens the reset
	// epoch carries an EXT-X-PROGRAM-DATE-TIME no earlier than the wall end
	// of the entry before it (its own date-time, else the last one plus the
	// EXTINFs since, plus its EXTINF), with 1 ms tolerance
	// (ReadOptions.TimeResets only).
	RuleDateOrder = "date-order"
	// RuleVODFinal: a VOD playlist or a static MPD is complete and does not
	// change (R-DV19). A media playlist with EXT-X-PLAYLIST-TYPE:VOD has
	// EXT-X-ENDLIST and reads the same twice; an MPD written with
	// type="static" has mediaPresentationDuration, a duration on every
	// Period, and no availabilityStartTime. Judged whatever the options, on
	// those two written forms only: an MPD without a type is not judged.
	RuleVODFinal = "vod-final"
	// RuleTimeshiftDepth: a dynamic MPD's timeShiftBufferDepth covers what
	// its timelines list (R-DV19): it is at least the longest span, on the
	// presentation timeline, from a representation's first listed segment
	// start to its last listed segment end, with 1 ms tolerance; an absent
	// depth is infinite (ReadOptions.TimeshiftDepth only).
	RuleTimeshiftDepth = "timeshift-depth"
)

// frameRules are the rules CheckFrames knows.
var frameRules = []string{
	RuleConfig, RuleDTS, RulePTS, RuleEpochOrder, RuleEpochKey, RuleRASL,
	RuleStartOffset, RuleOverlap, RuleAudioKey, RuleParamSets, RuleConfigChange,
}

// startRules are the frame rules that need the start of an epoch.
var startRules = []string{RuleStartOffset, RuleRASL}

// trackKey identifies a source track: a playlist or representation and a
// track inside it.
type trackKey struct {
	src   string
	local int
}

// cfgState is a track's last config and the epoch it was seen in.
type cfgState struct {
	cfg   *media.TrackConfig
	epoch uint32
}

// builder collects a capture: frames from every segment, container
// violations, and what the frame rules need to know about the start.
type builder struct {
	frames  []media.Frame
	viol    []Violation
	tracks  map[trackKey]int
	last    map[int]cfgState
	seen    map[string]bool // reported violation keys, to report each once
	httpTS  bool
	started bool // the first segment has been seen
	// fromStart: the capture's first segment is its epoch's first, so the
	// start rules apply to the first epoch.
	fromStart  bool
	firstEpoch uint32
	// gapStart holds the sources (HLS playlists) whose first entry in an
	// epoch is a gap, with the summed EXTINF, in ticks, of the gaps before
	// their first real entry in it: their tracks may start that late.
	gapStart map[srcEpoch]int64
	// langs are the distinct audio languages read, in the order first seen.
	langs []string
	// timeResets is ReadOptions.TimeResets: frames merge by epoch, then
	// DTS, and the frame rules excuse the time resets.
	timeResets bool
	// maxOffset is ReadOptions.MaxStartOffset.
	maxOffset int64
}

// srcEpoch names one epoch of one source.
type srcEpoch struct {
	src   string
	epoch uint32
}

func newBuilder() *builder {
	return &builder{
		tracks: map[trackKey]int{}, last: map[int]cfgState{}, seen: map[string]bool{},
		gapStart: map[srcEpoch]int64{},
	}
}

// lateStart reports whether capture track track comes from a source whose
// first entry in epoch is a gap, and how late its leading gaps there
// declare it.
func (b *builder) lateStart(track int, epoch uint32) (int64, bool) {
	for k, n := range b.tracks {
		if n != track {
			continue
		}
		if by, ok := b.gapStart[srcEpoch{k.src, epoch}]; ok {
			return by, true
		}
	}
	return 0, false
}

// track maps a source track to the capture's track number, in order of
// first appearance.
func (b *builder) track(src string, local int) int {
	k := trackKey{src, local}
	n, ok := b.tracks[k]
	if !ok {
		n = len(b.tracks)
		b.tracks[k] = n
	}
	return n
}

// start records the capture's first segment: its epoch and whether it is
// that epoch's first segment.
func (b *builder) start(epoch uint32, first bool) {
	if b.started {
		return
	}
	b.started, b.firstEpoch, b.fromStart = true, epoch, first
}

// intern returns the config to put on a frame: within an epoch, a config
// Equal to the track's previous one reuses its pointer.
func (b *builder) intern(track int, epoch uint32, cfg *media.TrackConfig) *media.TrackConfig {
	if st, ok := b.last[track]; ok && st.epoch == epoch && st.cfg.Equal(cfg) {
		return st.cfg
	}
	b.last[track] = cfgState{cfg, epoch}
	return cfg
}

// add appends a frame on the capture's track, interning its config.
func (b *builder) add(f media.Frame) {
	f.Config = b.intern(f.Track, f.Epoch, f.Config)
	b.frames = append(b.frames, f)
}

// violate records a container violation. Index is -1: it is not tied to a
// frame of the merged capture.
func (b *builder) violate(rule string, track int, format string, args ...any) {
	b.viol = append(b.viol, Violation{Rule: rule, Track: track, Index: -1, Detail: fmt.Sprintf(format, args...)})
}

// once records a violation unless one with the same key was recorded.
func (b *builder) once(key, rule string, track int, format string, args ...any) {
	if b.seen[key] {
		return
	}
	b.seen[key] = true
	b.violate(rule, track, format, args...)
}

// checkAudioLanguages applies RuleAudioLanguage to one version of a master
// or MPD read from u: labels are the languages of its audio renditions or
// sets ("" when unlabelled), of names one ("rendition" or "adaptation
// set"), hasAudio says whether the version has audio, and want is
// ReadOptions.AudioLanguage. Values compare case-insensitively, as BCP 47
// tags do (RFC 5646 section 2.1.1): the languages join b.langs by that
// comparison, keeping the first spelling seen, and the violations are
// keyed by it. A version that carries another value is reported for that
// value only, not also for missing want.
func (b *builder) checkAudioLanguages(u, want, of string, labels []string, hasAudio bool) {
	found, other := false, false
	for _, l := range labels {
		if l == "" {
			continue // an unlabelled extra rendition or set (R-L3)
		}
		if !slices.ContainsFunc(b.langs, func(x string) bool { return strings.EqualFold(x, l) }) {
			b.langs = append(b.langs, l)
		}
		key := u + "|" + strings.ToLower(l)
		if !media.ValidLanguageSyntax(l) {
			b.once("lang-syntax:"+key, RuleAudioLanguage, -1, "%s: audio language %q is not a BCP 47 tag", u, l)
		}
		switch {
		case want == "":
		case strings.EqualFold(l, want):
			found = true
		default:
			other = true
			b.once("lang-other:"+key, RuleAudioLanguage, -1, "%s: audio language %q, expected %q", u, l, want)
		}
	}
	if want != "" && hasAudio && !found && !other {
		b.once("lang-none:"+u, RuleAudioLanguage, -1, "%s: the audio has no %s with language %q", u, of, want)
	}
}

// checkSegmentKey applies RuleSegmentKey to one segment's frames.
func (b *builder) checkSegmentKey(url string, frames []media.Frame, droppedNoConfig uint64) {
	if droppedNoConfig > 0 {
		b.violate(RuleSegmentKey, -1, "%s: %d video frames dropped before a config", url, droppedNoConfig)
	}
	done := map[int]bool{}
	for _, f := range frames {
		if f.Kind() != media.KindVideo || done[f.Track] {
			continue
		}
		done[f.Track] = true
		if !f.Key {
			b.violate(RuleSegmentKey, f.Track, "%s: first video frame (PTS %d) is not a keyframe", url, f.PTS)
		}
	}
}

// checkExtinf applies RuleExtinf: extinf and media in ticks, frame the
// tolerance in ticks.
func (b *builder) checkExtinf(url string, track int, extinf, mediaDur, frame int64) {
	if d := extinf - mediaDur; d > frame || -d > frame {
		b.violate(RuleExtinf, track, "%s: EXTINF %d ticks, media %d ticks (tolerance %d)", url, extinf, mediaDur, frame)
	}
}

// checkMasterCodecs applies RuleCodecString to an HLS master: every config
// in the capture has its codec string in codecs.
func (b *builder) checkMasterCodecs(codecs []string) {
	done := map[*media.TrackConfig]bool{}
	for _, f := range b.frames {
		if f.Config == nil || done[f.Config] {
			continue
		}
		done[f.Config] = true
		c, err := media.CodecString(f.Config)
		switch {
		case err != nil:
			b.once("codecs-err:"+err.Error(), RuleCodecString, f.Track, "epoch %d: %v", f.Epoch, err)
		case !slices.Contains(codecs, c):
			b.once("codecs:"+c, RuleCodecString, f.Track, "epoch %d: %s is not in master CODECS %q",
				f.Epoch, c, strings.Join(codecs, ","))
		}
	}
}

// finish merges the frames by DTS (with timeResets, by epoch and then DTS:
// media time may start again at an epoch), checks config signalling and runs
// the frame rules. With timeResets, Capture.TimeResets counts the resets.
func (b *builder) finish() Capture {
	frames := b.frames
	if b.timeResets {
		sort.SliceStable(frames, func(i, j int) bool {
			if frames[i].Epoch != frames[j].Epoch {
				return frames[i].Epoch < frames[j].Epoch
			}
			return frames[i].DTS < frames[j].DTS
		})
	} else {
		sort.SliceStable(frames, func(i, j int) bool { return frames[i].DTS < frames[j].DTS })
	}
	out := slices.Clone(b.viol)

	if !b.httpTS {
		prev := map[int]media.Frame{}
		for i, f := range frames {
			if p, ok := prev[f.Track]; ok && p.Epoch == f.Epoch && !p.Config.Equal(f.Config) {
				out = append(out, Violation{
					Rule: RuleConfigSignalled, Track: f.Track, Index: i,
					Detail: fmt.Sprintf("config changed within epoch %d without a discontinuity or period", f.Epoch),
				})
			}
			prev[f.Track] = f
		}
	}

	var skip []string
	if b.httpTS {
		// One epoch with no signalled start: neither config rule applies
		// and the stream is joined mid-epoch.
		skip = append(skip, RuleConfigChange)
		skip = append(skip, startRules...)
	}
	switch {
	case b.httpTS || b.fromStart:
		out = append(out, CheckFrames(frames, FrameOptions{MaxStartOffset: b.maxOffset, Skip: skip, LateStart: b.lateStart, TimeResets: b.timeResets})...)
	default:
		// The first epoch was joined mid-way: the start rules apply only to
		// the later epochs.
		out = append(out, CheckFrames(frames, FrameOptions{Skip: startRules, TimeResets: b.timeResets})...)
		var later []media.Frame
		var index []int
		for i, f := range frames {
			if f.Epoch != b.firstEpoch {
				later = append(later, f)
				index = append(index, i)
			}
		}
		only := slices.DeleteFunc(slices.Clone(frameRules), func(r string) bool { return slices.Contains(startRules, r) })
		for _, v := range CheckFrames(later, FrameOptions{MaxStartOffset: b.maxOffset, Skip: only, LateStart: b.lateStart}) {
			v.Index = index[v.Index]
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		out = nil
	}
	c := Capture{Frames: frames, Violations: out, AudioLanguages: b.langs}
	if b.timeResets {
		c.TimeResets = Resets(frames)
	}
	return c
}
