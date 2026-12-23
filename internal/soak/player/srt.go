package player

import (
	"context"
	"fmt"
	"net/url"

	"github.com/datarhei/gosrt"
)

// playSRT plays an SRT output as a caller: the streamid and the passphrase
// are the address's queries.
func playSRT(ctx context.Context, s *session) error {
	u, err := url.Parse(s.address())
	if err != nil {
		return fmt.Errorf("%w: an invalid URL", errProtocol)
	}
	cfg, q := srt.DefaultConfig(), u.Query()
	cfg.StreamId, cfg.Passphrase = q.Get("streamid"), q.Get("passphrase")
	cfg.ConnectionTimeout = s.t.ReadTimeout
	s.alive()
	c, err := srt.DialWithContext(ctx, "srt", u.Host, cfg)
	if err != nil {
		return fmt.Errorf("player: srt: %w", err)
	}
	defer func() { _ = c.Close() }()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	s.alive()
	s.connectedWith(func() uint64 {
		var st srt.Statistics
		c.Stats(&st)
		return st.Accumulated.PktRecv // those sent again included, as the sender counts a key's
	})
	return s.readTS(c)
}
