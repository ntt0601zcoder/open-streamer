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
	u, err := url.Parse(s.url)
	if err != nil {
		return fmt.Errorf("%w: an invalid URL", errProtocol)
	}
	cfg, q := srt.DefaultConfig(), u.Query()
	cfg.StreamId, cfg.Passphrase = q.Get("streamid"), q.Get("passphrase")
	cfg.ConnectionTimeout = s.t.ReadTimeout
	s.alive()
	c, err := dialSRT(ctx, u.Host, cfg)
	if err != nil {
		return fmt.Errorf("player: srt: %w", err)
	}
	defer func() { _ = c.Close() }()
	defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	s.alive()
	s.connected()
	return s.readTS(c)
}

// dialSRT is srt.Dial, which knows no context: when ctx ends first, the
// connection that it may still make is closed.
func dialSRT(ctx context.Context, addr string, cfg srt.Config) (srt.Conn, error) {
	type result struct {
		c   srt.Conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := srt.Dial("srt", addr, cfg)
		ch <- result{c, err}
	}()
	select {
	case r := <-ch:
		return r.c, r.err
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.err == nil {
				_ = r.c.Close()
			}
		}()
		return nil, ctx.Err()
	}
}
