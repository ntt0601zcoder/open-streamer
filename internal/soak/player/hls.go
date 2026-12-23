package player

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/ntt0601zcoder/open-streamer/pkg/hls"
	"github.com/ntt0601zcoder/open-streamer/pkg/mpegts"
)

const (
	// joinSegments is how many of the last segments a player of HLS starts
	// with, as RFC 8216 section 6.3.3 asks: three target durations.
	joinSegments = 3
	// minPoll is the shortest wait between two reads of a playlist.
	minPoll = 50 * time.Millisecond
	// emptyPoll is that wait for a playlist without a target duration.
	emptyPoll = time.Second
)

// hlsList is one media playlist being played: a variant, or a rendition.
type hlsList struct {
	joined bool
	next   uint64 // the media sequence number of the next segment
	broken bool   // a discontinuity since the last segment played
	gap    bool   // a gap entry since the last segment played
	ts     *tsCheck
	fmp4   int // the track of the tfdt; -1: none yet
}

// playHLS plays every variant, and every rendition with a playlist of its
// own, of an HLS master, or one media playlist. The master is read again
// with every poll, so that a variant which appears is played, and one that
// goes is no error. A playlist and an init segment are known by their
// address without the token, which changes in mid-session. Its unit is a
// segment.
func playHLS(ctx context.Context, s *session) error {
	lists := map[string]*hlsList{}
	inits := map[string]initTime{}
	up := false
	for {
		base := s.address()
		body, err := s.get(ctx, base)
		if err != nil {
			return err
		}
		addresses := []string{base}
		var only *hls.MediaPlaylist // the target itself is a media playlist
		if bytes.Contains(body, []byte("#EXT-X-STREAM-INF")) {
			if addresses, err = playlistsOf(base, body); err != nil {
				return err
			}
		} else {
			p, err := hls.ParseMedia(body)
			if err != nil {
				return fmt.Errorf("%w: %w", errProtocol, err)
			}
			only = &p
		}
		if !up {
			up = true
			s.connected()
		}
		maps.DeleteFunc(lists, func(address string, _ *hlsList) bool {
			return !slices.ContainsFunc(addresses, func(a string) bool { return withoutToken(a) == address })
		})
		poll, ended := time.Duration(0), 0
		for _, address := range addresses {
			key := withoutToken(address)
			list := lists[key]
			if list == nil {
				list = &hlsList{ts: newTSCheck(s), fmp4: -1}
				lists[key] = list
			}
			p := only
			if p == nil {
				if p, err = s.mediaPlaylist(ctx, address); err != nil {
					return err
				}
			}
			if err := s.playList(ctx, address, list, *p, inits); err != nil {
				return err
			}
			half := cmp.Or(time.Duration(p.TargetDuration)*time.Second/2, emptyPoll)
			if poll == 0 || half < poll {
				poll = half
			}
			if p.Ended {
				ended++
			}
		}
		if ended == len(addresses) {
			return io.EOF // the stream is over
		}
		sleep(ctx, max(poll, minPoll))
	}
}

// playlistsOf returns the addresses of the media playlists of a master, each
// once, the variants first.
func playlistsOf(base string, body []byte) ([]string, error) {
	m, err := hls.ParseMultivariant(body)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errProtocol, err)
	}
	var out []string
	seen := map[string]bool{}
	add := func(ref string) error {
		address, err := resolve(base, ref)
		if err == nil && !seen[address] {
			seen[address] = true
			out = append(out, address)
		}
		return err
	}
	for _, v := range m.Variants {
		if err := add(v.URI); err != nil {
			return nil, err
		}
	}
	for _, r := range m.Renditions {
		if r.URI == "" {
			continue
		}
		if err := add(r.URI); err != nil {
			return nil, err
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: a master without a playlist", errProtocol)
	}
	return out, nil
}

// mediaPlaylist reads one media playlist.
func (s *session) mediaPlaylist(ctx context.Context, address string) (*hls.MediaPlaylist, error) {
	body, err := s.get(ctx, address)
	if err != nil {
		return nil, err
	}
	p, err := hls.ParseMedia(body)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errProtocol, err)
	}
	return &p, nil
}

// playList plays what a playlist lists and list has not played.
func (s *session) playList(ctx context.Context, base string, list *hlsList, p hls.MediaPlaylist, inits map[string]initTime) error {
	if len(p.Segments) == 0 {
		return nil
	}
	end := p.MediaSequence + uint64(len(p.Segments))
	if !list.joined {
		list.joined = true
		list.next = max(p.MediaSequence, end-min(end, joinSegments))
	}
	if p.MediaSequence > list.next || end < list.next {
		return errMoved
	}
	for _, seg := range p.Segments[list.next-p.MediaSequence:] {
		list.next++
		list.broken = list.broken || seg.Discontinuity
		if seg.Gap {
			list.gap = true
			continue
		}
		if err := s.playSegment(ctx, base, list, seg, inits); err != nil {
			return err
		}
		list.broken, list.gap = false, false
		s.c.units.Add(1)
		s.times()
	}
	return nil
}

// playSegment fetches one segment and checks its time.
func (s *session) playSegment(ctx context.Context, base string, list *hlsList, seg hls.Segment, inits map[string]initTime) error {
	address, err := resolve(base, seg.URI)
	if err != nil {
		return err
	}
	if seg.Map == "" {
		body, err := s.get(ctx, address)
		if err != nil {
			return err
		}
		// A break beats a gap: it is checked against the wrap.
		switch {
		case list.broken:
			list.ts.discontinuity()
		case list.gap:
			list.ts.gap()
		}
		return s.tsSegment(list.ts, body)
	}
	where, err := resolve(base, seg.Map)
	if err != nil {
		return err
	}
	in, err := s.initOf(ctx, where, inits)
	if err != nil {
		return err
	}
	if list.fmp4 < 0 {
		list.fmp4 = s.track()
	}
	return s.fmp4Segment(ctx, address, in, list.fmp4, list.broken || list.gap)
}

// tsSegment runs one TS segment through the check of its playlist.
func (s *session) tsSegment(check *tsCheck, body []byte) error {
	packets, n := mpegts.NewReader(bytes.NewReader(body)), 0
	for {
		p, err := packets.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: %w", errProtocol, err)
		}
		check.packet(p)
		n++
	}
	if n == 0 {
		return fmt.Errorf("%w: a segment without a TS packet", errProtocol)
	}
	return nil
}

// initOf returns the init segment at an address, fetched once in a session.
func (s *session) initOf(ctx context.Context, address string, inits map[string]initTime) (initTime, error) {
	key := withoutToken(address)
	if in, ok := inits[key]; ok {
		return in, nil
	}
	body, err := s.get(ctx, address)
	if err != nil {
		return initTime{}, err
	}
	in, err := readInit(body)
	if err == nil {
		inits[key] = in
	}
	return in, err
}

// fmp4Segment fetches one CMAF segment and checks its tfdt on track.
func (s *session) fmp4Segment(ctx context.Context, address string, in initTime, track int, broken bool) error {
	body, err := s.get(ctx, address)
	if err != nil {
		return err
	}
	start, length, err := segmentTime(body, in)
	if err != nil {
		return err
	}
	s.tc.segment(track, start, length, in.timescale, broken)
	return nil
}
