package player

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// churnGrace is how long after its Duration a window may still read. With
// the end of its connection it stays within 5 s, which the slots of the
// timetable count on.
const churnGrace = 4 * time.Second

// ChurnOptions say how long a window reads and what it is told to expect.
type ChurnOptions struct {
	Duration      time.Duration
	Policy        soak.ChurnPolicy
	AudioLanguage string
}

// Churn reads one window of an output under the conform rules, with a
// connection and a session of its own, and closes both. It returns within
// Duration and 5 s, whatever the output does. The window holds the number of
// frames and of violations, by rule, and never a frame or a detail, which
// may quote a URL. The caller sets its Mono, Long and Wrap.
func Churn(ctx context.Context, t Target, o ChurnOptions) soak.Window {
	t = t.withDefaults()
	if t.UserAgent == "" || t.UserAgent == PlayerAgent(t.Row) {
		t.UserAgent = ChurnAgent()
	}
	start := time.Now()
	w := soak.Window{At: start, Row: t.Row}
	c, err := capture(ctx, t, o)
	w.Dur = time.Since(start)
	if err != nil {
		w.Err = Category(err)
		return w
	}
	w.Frames, w.Resets = len(c.Frames), c.TimeResets
	for _, v := range c.Violations {
		if w.Rules == nil {
			w.Rules = map[string]int{}
		}
		w.Rules[v.Rule]++
	}
	return w
}

// capture runs the conform reader of the target's protocol.
func capture(ctx context.Context, t Target, o ChurnOptions) (conform.Capture, error) {
	ctx, cancel := context.WithTimeout(ctx, o.Duration+churnGrace)
	defer cancel()
	address, tok := t.URL, token{}
	if t.Token != nil {
		var err error
		if tok, err = t.mint(ctx); err != nil {
			return conform.Capture{}, err
		}
		if address, err = withToken(t.URL, tok.value); err != nil {
			return conform.Capture{}, err
		}
	}
	read, err := readerOf(address)
	if err != nil {
		return conform.Capture{}, err
	}
	client := newHTTPClient(t)
	defer client.CloseIdleConnections()
	c, err := read(ctx, address, conform.ReadOptions{
		Duration: o.Duration, Timeout: t.ReadTimeout, Client: client, TLS: t.TLS,
		AlignedSequences: o.Policy.Aligned, TimeResets: o.Policy.TimeResets,
		MaxStartOffset: o.Policy.MaxStartOffset, AudioLanguage: o.AudioLanguage,
	})
	return c, tok.refused(err)
}

// readerOf returns the conform reader of an address.
func readerOf(address string) (func(context.Context, string, conform.ReadOptions) (conform.Capture, error), error) {
	if _, err := kindOf(address); err != nil {
		return nil, err
	}
	u, err := url.Parse(address)
	if err != nil {
		return nil, errProtocol
	}
	switch {
	case strings.HasPrefix(u.Scheme, "rtmp"):
		return conform.ReadRTMP, nil
	case strings.HasPrefix(u.Scheme, "rtsp"):
		return conform.ReadRTSP, nil
	case strings.HasSuffix(u.Path, ".m3u8"):
		return conform.ReadHLS, nil
	case strings.HasSuffix(u.Path, ".mpd"):
		return conform.ReadDASH, nil
	}
	return conform.ReadTS, nil
}
