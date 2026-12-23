package player

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/pkg/dash"
)

// defaultUpdate is the wait between two reads of a manifest that names no
// update period.
const defaultUpdate = 2 * time.Second

// dashRep is one representation being played.
type dashRep struct {
	joined   bool
	period   string // of the last segment played
	last     uint64 // its S@t
	line, tf int    // the tracks of the S@t and of the tfdt
}

// dashPart is what one Period lists of one representation.
type dashPart struct {
	period string
	start  time.Duration
	rep    dash.Representation
	tpl    dash.SegmentTemplate
	segs   []dash.Seg
}

// playDASH plays every representation of a DASH manifest. It joins as a real
// player does, at the segment that covers now less the manifest's
// suggestedPresentationDelay, and until a listed segment covers that time it
// plays nothing: a manifest that sends a player past its last segment shows
// as a stall. Its unit is a segment.
func playDASH(ctx context.Context, s *session) error {
	reps := map[string]*dashRep{}
	inits := map[string]initTime{}
	up := false
	for {
		base := s.address()
		body, err := s.get(ctx, base)
		if err != nil {
			return err
		}
		m, err := dash.Parse(body)
		if err != nil {
			return fmt.Errorf("%w: %w", errProtocol, err)
		}
		if !up {
			up = true
			s.connected()
		}
		order, parts, err := partsOf(m)
		if err != nil {
			return err
		}
		for _, id := range order {
			r := reps[id]
			if r == nil {
				r = &dashRep{line: s.track(), tf: s.track()}
				reps[id] = r
			}
			if err := s.playRep(ctx, base, r, parts[id], joinTime(m), inits); err != nil {
				return err
			}
		}
		if m.Type != "dynamic" {
			return io.EOF // the stream is over
		}
		poll := time.Duration(m.MinimumUpdatePeriod) / 2
		if poll <= 0 {
			poll = defaultUpdate / 2
		}
		sleep(ctx, max(poll, minPoll))
	}
}

// joinTime is where a player that connects now starts to play, on the
// presentation timeline.
func joinTime(m dash.MPD) time.Duration {
	if m.AvailabilityStartTime == nil {
		return 0 // a manifest that is not live plays from its start
	}
	return time.Since(*m.AvailabilityStartTime) - time.Duration(m.SuggestedPresentationDelay)
}

// partsOf returns what a manifest lists of each representation, period by
// period, and the representations' IDs in the order they first appear.
func partsOf(m dash.MPD) (order []string, parts map[string][]dashPart, err error) {
	parts = map[string][]dashPart{}
	for _, per := range m.Periods {
		key := per.ID
		if key == "" {
			key = "@" + time.Duration(per.Start).String()
		}
		for _, set := range per.AdaptationSets {
			for _, rep := range set.Representations {
				tpl := set.SegmentTemplate
				if rep.SegmentTemplate != nil {
					tpl = rep.SegmentTemplate
				}
				if tpl == nil || tpl.Timeline == nil {
					return nil, nil, fmt.Errorf("%w: a representation without a timeline", errProtocol)
				}
				part := dashPart{period: key, start: time.Duration(per.Start), rep: rep, tpl: *tpl, segs: tpl.Timeline.Resolve()}
				part.tpl.Timescale = max(part.tpl.Timescale, 1)
				if parts[rep.ID] == nil {
					order = append(order, rep.ID)
				}
				parts[rep.ID] = append(parts[rep.ID], part)
			}
		}
	}
	return order, parts, nil
}

// at is where time t of a part's timeline is on the presentation timeline.
func (p dashPart) at(t uint64) time.Duration {
	d := int64(t - p.tpl.PresentationTimeOffset)
	scale := int64(p.tpl.Timescale)
	return p.start + time.Duration(d/scale)*time.Second + time.Duration(d%scale*int64(time.Second)/scale)
}

// playRep plays what the manifest lists of one representation and r has not
// played.
func (s *session) playRep(ctx context.Context, base string, r *dashRep, parts []dashPart, join time.Duration, inits map[string]initTime) error {
	first, from, err := r.position(parts, join)
	if err != nil {
		return err
	}
	for i := first; i < len(parts); i++ {
		part := parts[i]
		for j := from; j < len(part.segs); j++ {
			if err := s.playPart(ctx, base, r, part, j, inits); err != nil {
				return err
			}
			s.c.units.Add(1)
			s.times()
		}
		from = 0
	}
	return nil
}

// position returns the next segment of r: the index of its part, and its
// index in it. Both are past the end when there is nothing to play yet.
func (r *dashRep) position(parts []dashPart, join time.Duration) (part, seg int, err error) {
	if !r.joined {
		for i, p := range parts {
			for j, sg := range p.segs {
				if p.at(sg.T) <= join && join < p.at(sg.T+sg.D) {
					return i, j, nil
				}
			}
		}
		return len(parts), 0, nil
	}
	i := slices.IndexFunc(parts, func(p dashPart) bool { return p.period == r.period })
	if i < 0 {
		return 0, 0, nil // its period left the window: the next one is a signalled break anyway
	}
	j := slices.IndexFunc(parts[i].segs, func(sg dash.Seg) bool { return sg.T == r.last })
	if j < 0 {
		return 0, 0, errMoved
	}
	return i, j + 1, nil
}

// playPart plays segment j of a part and checks its time, that of the
// timeline and that of the media.
func (s *session) playPart(ctx context.Context, base string, r *dashRep, part dashPart, j int, inits map[string]initTime) error {
	sg, number := part.segs[j], uint64(1)
	if part.tpl.StartNumber != nil {
		number = *part.tpl.StartNumber
	}
	address := func(tpl string) (string, error) {
		ref, err := conform.ExpandTemplate(tpl, part.rep, number+uint64(j), sg.T)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errProtocol, err)
		}
		return resolve(base, ref)
	}
	where, err := address(part.tpl.Initialization)
	if err != nil {
		return err
	}
	in, err := s.initOf(ctx, where, inits)
	if err != nil {
		return err
	}
	if where, err = address(part.tpl.Media); err != nil {
		return err
	}
	broken := r.joined && r.period != part.period
	if err := s.fmp4Segment(ctx, where, in, r.tf, broken); err != nil {
		return err
	}
	s.tc.segment(r.line, sg.T, sg.D, part.tpl.Timescale, broken)
	r.joined, r.period, r.last = true, part.period, sg.T
	return nil
}
