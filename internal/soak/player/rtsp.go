package player

import (
	"context"
	"fmt"
	"net/url"

	"github.com/ntt0601zcoder/open-streamer/pkg/rtsp"
)

// rtspTrack is the state of one media of an RTSP session.
type rtspTrack struct {
	seq  rtsp.SeqTracker
	ssrc uint32
	seen bool
}

// playRTSP plays an RTSP or RTSPS output, over TCP or, with ?transport=udp,
// over UDP. Its unit is an RTP packet.
func playRTSP(ctx context.Context, s *session) error {
	address, transport, err := splitTransport(s.address())
	if err != nil {
		return err
	}
	s.alive()
	c, err := rtsp.Dial(ctx, address, rtsp.Config{
		Timeout: s.t.ReadTimeout, IdleTimeout: s.t.ReadTimeout, Transport: transport, TLS: s.t.TLS,
	})
	if err != nil {
		return fmt.Errorf("player: rtsp: %w", err)
	}
	hangUp := func() { _ = c.Close() } //nolint:contextcheck // Close bounds its TEARDOWN itself.
	defer hangUp()
	defer context.AfterFunc(ctx, hangUp)()
	s.alive()
	s.connected()
	tracks := map[int]*rtspTrack{}
	for _, m := range c.Description().Media {
		tracks[m.Index] = &rtspTrack{}
		s.tc.rate(m.Index, m.ClockRate)
	}
	for {
		p, err := c.ReadPacket()
		if err != nil {
			return fmt.Errorf("player: rtsp: %w", err)
		}
		t := tracks[p.Track]
		if p.RTP == nil || t == nil {
			s.c.bytes.Add(uint64(len(p.RTCP)))
			continue // a report says nothing of the media, so it does not keep the session alive
		}
		s.alive()
		s.c.units.Add(1)
		s.c.bytes.Add(uint64(len(p.RTP.Payload)))
		if t.lost(p.RTP.SequenceNumber, p.RTP.SSRC) {
			s.c.lost.Add(1)
		}
		s.tc.Observe(p.Track, int64(p.RTP.Timestamp), false)
		s.times()
	}
}

// lost reports whether packets are missing before this one: a gap counts
// once, whatever its length. A new SSRC is a new sequence.
func (t *rtspTrack) lost(seq uint16, ssrc uint32) bool {
	same := t.seen && ssrc == t.ssrc
	t.seen, t.ssrc = true, ssrc
	gap, reset, _ := t.seq.Next(seq, ssrc)
	return gap > 0 || reset && same
}

// splitTransport takes the transport out of an RTSP address: "tcp" unless it
// says otherwise. Its errors never quote the address.
func splitTransport(raw string) (address, transport string, err error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("%w: an invalid URL", errProtocol)
	}
	q := u.Query()
	if transport = q.Get("transport"); transport == "" {
		return raw, "tcp", nil
	}
	q.Del("transport")
	u.RawQuery = q.Encode()
	return u.String(), transport, nil
}
