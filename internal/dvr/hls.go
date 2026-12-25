package dvr

import (
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// hlsVersion is the version of every DVR playlist: fMP4 segments with EXT-X-MAP, as live's CMAF playlists.
const hlsVersion = 7

// audioRendition is the one audio rendition (R-DV12).
const audioRendition = "a0"

// renditions returns the HLS renditions with a real part in w, "v…" ascending by rank, then "a0".
func renditions(w window) []string {
	var ranks []uint64
	audio := false
	for _, s := range w.Segs {
		for _, p := range s.Parts {
			switch {
			case p.R == audioRendition:
				audio = true
			case len(p.R) > 1 && p.R[0] == 'v':
				if n, ok := live.ParseUint(p.R[1:], 31); ok && !slices.Contains(ranks, n) {
					ranks = append(ranks, n)
				}
			}
		}
	}
	slices.Sort(ranks)
	out := make([]string, 0, len(ranks)+1)
	for _, n := range ranks {
		out = append(out, "v"+strconv.FormatUint(n, 10))
	}
	if audio {
		out = append(out, audioRendition)
	}
	return out
}

// partOf returns a segment's part of a rendition; ok false when it has none.
func partOf(s segRec, rendition string) (partRec, bool) {
	for _, p := range s.Parts {
		if p.R == rendition {
			return p, true
		}
	}
	return partRec{}, false
}

// hasPart reports whether a rendition has a real part in w.
func hasPart(w window, rendition string) bool {
	for _, s := range w.Segs {
		if _, ok := partOf(s, rendition); ok {
			return true
		}
	}
	return false
}

// independent reports whether w's playlists get EXT-X-INDEPENDENT-SEGMENTS (R-DV12): every listed video part is
// H.264 that starts on an IDR (not Open) or of a track whose keys start closed GOPs (IDR, an encoded rung), there is
// at least one, and no listed segment is forced. It is live's rule (live.independent) on records instead of a
// Snapshot's epochs, so it is not shared. A recording made before IDR or Open existed reads as before: the field is
// absent, so false.
func independent(w window) bool {
	h264 := false
	for _, s := range w.Segs {
		if s.Forced {
			return false
		}
		for _, p := range s.Parts {
			k := w.Tracks[mapRef{s.Period, p.Track}]
			if k.Kind != "video" {
				continue
			}
			if p.Open || (!k.H264 && !k.IDR) {
				return false
			}
			h264 = true
		}
	}
	return h264
}

// vodTarget is a VOD playlist's EXT-X-TARGETDURATION: ceil(target) of the window's periods, raised to every
// segment's and every part's EXTINF as printed, rounded. It depends on the window alone, so a final range reads the
// same while later segments are recorded, and across a restart (R-DV11); the recording-wide value of R-DV12 is
// never below it.
func vodTarget(w window) int {
	td := int(math.Ceil(float64(w.Target) / media.ClockRate))
	extinf := func(d time.Duration) {
		td = max(td, int(math.Round(float64(extinfMS(d))/1000)))
	}
	for _, s := range w.Segs {
		extinf(media.ToDuration(s.Dur))
		for _, p := range s.Parts {
			extinf(partDuration(p.Dur, w.Tracks[mapRef{s.Period, p.Track}].Scale))
		}
	}
	return td
}

// buildRendition renders v{rank}.m3u8 or a0.m3u8; nil when the rendition has no real part in w.
//
// It lists one entry per segment of w (R-DV12), as live's buildTrackPlaylist lists one per segment of its window, so
// every rendition has the same media and discontinuity sequence numbers: EXT-X-MEDIA-SEQUENCE is the first seq and
// EXT-X-DISCONTINUITY-SEQUENCE its dseq, and each entry carries its segment's discontinuity. A segment with the
// rendition's part lists "<track>-<n>.m4s" with that part's duration and the map "init-<track>-<period>.mp4"; one
// without lists a gap entry "gap-<rendition>-<seq>.m4s" (EXT-X-GAP) with gapDuration and the map the segment record
// names, none before the rendition's first part ever. EXT-X-PROGRAM-DATE-TIME is on the first entry
// and on every discontinuity (a session or a period starts there, and media time may go back): on the first entry a
// real entry's is its part's earliest time, as live writes it, and a gap's its segment's start; on a discontinuity
// it is the segment's start, which R-DV10 places at or after the last recorded wall end when a session begins. vod
// writes EXT-X-PLAYLIST-TYPE:VOD and EXT-X-ENDLIST.
//
// Nothing in it depends on the request or on the time it is built: a final range reads the same until retention
// reaches it.
func buildRendition(w window, rendition string, vod bool) []byte {
	if !hasPart(w, rendition) {
		return nil
	}
	pl := hls.MediaPlaylist{
		Version:               hlsVersion,
		TargetDuration:        w.TargetDur,
		MediaSequence:         w.Segs[0].Seq,
		DiscontinuitySequence: w.Segs[0].DSeq,
		Independent:           independent(w),
	}
	if vod {
		pl.Type, pl.Ended, pl.TargetDuration = "VOD", true, vodTarget(w)
	}
	for i, s := range w.Segs {
		e := hls.Segment{Discontinuity: s.Disc}
		start := s.Start
		if p, ok := partOf(s, rendition); ok {
			k := w.Tracks[mapRef{s.Period, p.Track}]
			e.URI = strconv.Itoa(p.Track) + "-" + strconv.FormatUint(p.N, 10) + ".m4s"
			e.Map = live.InitName(p.Track, s.Period)
			e.Duration = partDuration(p.Dur, k.Scale)
			start = ticksOf(p.Earliest, k.Scale)
		} else {
			e.URI = "gap-" + rendition + "-" + strconv.FormatUint(s.Seq, 10) + ".m4s"
			e.Duration = gapDuration(w, s, rendition)
			e.Gap = true
			if m, ok := s.Gaps[rendition]; ok {
				e.Map = live.InitName(m.Track, m.Period)
			}
		}
		switch {
		case s.Disc:
			// The segment's start, not its part's earliest time: R-DV10 places a session's first segment at or
			// after the last recorded wall end by its start, and a part may begin before it (audio ahead of the
			// keyframe), so the part's time could fall before the previous entry's end.
			e.ProgramDateTime = wallOf(w.Periods[s.Period], s.Start)
		case i == 0:
			e.ProgramDateTime = wallOf(w.Periods[s.Period], start)
		}
		pl.Segments = append(pl.Segments, e)
	}
	return pl.Encode()
}

// gapDuration is a gap entry's EXTINF: the duration of the segment's part in another rendition of the gap's kind (a
// video rendition's gap stands for a video part, a0's for audio), so that it matches what the other renditions list
// for that media sequence number even where a segment's video and audio differ (the last segment of a session, which
// the packager flushed with the audio that had reached it); the segment's duration when no other rendition of its
// kind has a part there.
func gapDuration(w window, s segRec, rendition string) time.Duration {
	video := rendition != audioRendition
	for _, p := range s.Parts {
		if p.R == "" || p.R == rendition || (p.R != audioRendition) != video {
			continue
		}
		return partDuration(p.Dur, w.Tracks[mapRef{s.Period, p.Track}].Scale)
	}
	return media.ToDuration(s.Dur)
}

// summarize returns what the master takes from a rendition's listed parts: their distinct codec strings in list
// order, the largest resolution and each segment's rate.
func summarize(w window, rendition string) live.TrackSummary {
	var ts live.TrackSummary
	for _, s := range w.Segs {
		if p, ok := partOf(s, rendition); ok {
			k := w.Tracks[mapRef{s.Period, p.Track}]
			ts.Add(s.Seq, k.Codec, k.Width, k.Height, p.Data.Len, partDuration(p.Dur, k.Scale))
		}
	}
	return ts
}

// buildMaster renders index.m3u8; query is Request.Query() of the final request; nil when w has no rendition.
//
// It lists every rendition of renditions(w) with live's master rules (live.MasterPlaylist, R-DV12): every "v"
// rendition is a variant with a0 as its audio rendition, or a0 alone is the variant. A media playlist's URI is
// "<rendition>.m3u8", with "?" and the query when the query is not empty. lang is the stream's audio language; a tag
// media.ValidLanguage refuses writes none.
func buildMaster(w window, query, lang string) []byte {
	rs := renditions(w)
	if len(rs) == 0 {
		return nil
	}
	suffix := ""
	if query != "" {
		suffix = "?" + query
	}
	var videos []live.MasterEntry
	var audio *live.MasterEntry
	for _, r := range rs {
		e := live.MasterEntry{URI: r + ".m3u8" + suffix, Summary: summarize(w, r)}
		if r == audioRendition {
			audio = &e
			continue
		}
		videos = append(videos, e)
	}
	if !media.ValidLanguage(lang) {
		lang = ""
	}
	return live.MasterPlaylist(videos, audio, lang, independent(w))
}
