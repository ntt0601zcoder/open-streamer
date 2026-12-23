package player

import (
	"context"
	"fmt"

	"github.com/ntt0601zcoder/open-streamer/pkg/rtmp"
)

const (
	// rtmpHz is the clock of an RTMP timestamp: milliseconds.
	rtmpHz = 1000
	// max24 is the largest RTMP time of 24 bits; a later one takes the
	// extended timestamp.
	max24 = 0xffffff
)

// playRTMP plays an RTMP or RTMPS output. Its unit is a message of coded
// audio or video. RTMP's time is checked for jumps only: it wraps after 49.7 days.
func playRTMP(ctx context.Context, s *session) error {
	s.alive()
	c, err := rtmp.PlayWith(ctx, s.address(), rtmp.Config{
		HandshakeTimeout: s.t.ReadTimeout, CommandTimeout: s.t.ReadTimeout, IdleTimeout: s.t.ReadTimeout, TLS: s.t.TLS,
	})
	if err != nil {
		return fmt.Errorf("player: rtmp: %w", err)
	}
	defer func() { _ = c.Close() }()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	s.alive()
	s.connected()
	video, audio := s.track(), s.track()
	s.tc.rate(video, rtmpHz)
	s.tc.rate(audio, rtmpHz)
	for {
		m, err := c.ReadMedia()
		if err != nil {
			return fmt.Errorf("player: rtmp: %w", err)
		}
		s.c.bytes.Add(uint64(len(m.Payload)))
		track := video
		switch m.Type {
		case rtmp.MsgAudio:
			track = audio
		case rtmp.MsgVideo:
		default:
			continue // a data message is no media
		}
		s.alive()
		if rtmpHeader(m) {
			continue // no media, and some servers stamp one 0 in mid-stream
		}
		s.c.units.Add(1)
		s.tc.Observe(track, int64(m.Timestamp), false)
		s.c.jumps.Store(s.tc.Jumps())
		if m.Timestamp > max24 {
			s.c.beyond24.Store(true)
		}
	}
}

// rtmpHeader reports whether a message is a sequence header, not coded media.
func rtmpHeader(m rtmp.Media) bool {
	if m.Type == rtmp.MsgAudio {
		tag, err := rtmp.ParseAudioTag(m.Payload)
		return err == nil && tag.SequenceHeader
	}
	tag, err := rtmp.ParseVideoTag(m.Payload)
	return err == nil && tag.Kind != rtmp.VideoCodedFrames
}
