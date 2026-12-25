package ingest

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// rtmpPull is an RTMP or RTMPS pull input: it plays one stream from a server, one
// session for the reader's life. A live pull never ends cleanly: when the
// server ends the stream (Play.Stop, UnpublishNotify, StreamEOF or a
// disconnect), Read returns the held frames (flvFrames.flush), then
// io.ErrUnexpectedEOF, and the pipeline retries or fails over.
//
// Only the goroutine calling Read (Open's before it returns) reads the
// connection and pushes into flvFrames; Kinds, Stats, HeldAt and Close are
// safe concurrently with it.
type rtmpPull struct {
	rawURL string
	spec   Spec
	conn   *rtmp.ClientConn
	flv    *flvFrames

	// The reading goroutine's own state.
	queue frameQueue // ready for Read
	err   error      // the end of the stream, returned once the queue is empty

	closed atomic.Bool
}

// rtmpPullConfig is the client config of an RTMP pull. Its handshake and
// command timeouts are the library's defaults unless the input's timeout is
// longer (R-D12).
func rtmpPullConfig(p parsed, tlsConfig *tls.Config) rtmp.Config {
	cfg := rtmp.Config{TLS: tlsConfig}
	if p.in.Timeout > rtmp.DefaultHandshakeTimeout {
		cfg.HandshakeTimeout = p.in.Timeout
	}
	if p.in.Timeout > rtmpCommandTimeout {
		cfg.CommandTimeout = p.in.Timeout
	}
	return cfg
}

func openRTMPPull(ctx context.Context, rawURL string, p parsed, env Env) (Reader, error) {
	// The client strips our mode parameter from the query it sends. An
	// rtmps:// server is verified with env.TLS, unless the URL says +insecure.
	dialURL, tlsConfig := p.tlsDial(rawURL, env.TLS)
	conn, err := rtmp.PlayWith(ctx, dialURL, rtmpPullConfig(p, tlsConfig))
	if err != nil {
		return nil, fmt.Errorf("ingest: rtmp: open %s: %w", Redact(rawURL), err)
	}
	r := &rtmpPull{rawURL: rawURL, spec: p.spec, conn: conn, flv: newFLVFrames(&media.ConfigCache{}, env.now())}

	// The tracks, bounded by ctx; the frames read meanwhile stay queued.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	for r.err == nil && !tracksKnown(r.flv, &r.queue) {
		r.step()
	}
	err = r.err
	if err != nil {
		err = fmt.Errorf("the stream ended before its tracks were known: %w", err)
	}
	if !stop() {
		err = ctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ingest: rtmp: open %s: %w", Redact(rawURL), err)
	}
	return r, nil
}

// step reads one message and queues the frames it completes. At the end of
// the stream it queues the held frames and records the end: a clean end
// becomes io.ErrUnexpectedEOF.
func (r *rtmpPull) step() {
	m, err := r.conn.ReadMedia()
	if err != nil {
		r.queue.push(r.flv.flush())
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		r.err = err
		return
	}
	// A bad tag is counted by flvFrames and skipped; the session goes on.
	frames, _ := r.flv.push(m)
	r.queue.push(frames)
}

// Read implements Reader.
func (r *rtmpPull) Read() (Frame, error) {
	for {
		if r.closed.Load() {
			return Frame{}, errRTMPClosed
		}
		if f, ok := r.queue.pop(); ok {
			return f, nil
		}
		if r.err != nil {
			return Frame{}, fmt.Errorf("ingest: rtmp: read %s: %w", Redact(r.rawURL), r.err)
		}
		r.step()
	}
}

// Kinds implements Reader: video on track 0, audio on track 1, for the
// kinds the stream announced (audio only is [0, audio]). It grows when a
// kind is announced after Open, but the pipeline fixes its track layout
// from Kinds when the input opens: frames of such a kind are dropped there.
func (r *rtmpPull) Kinds() []media.Kind {
	return rtmpKinds(r.flv.announced())
}

// Spec implements Reader.
func (r *rtmpPull) Spec() Spec { return r.spec }

// HeldAt implements Holder: the session's hold of its first frames.
func (r *rtmpPull) HeldAt() (time.Time, bool) { return r.flv.lastHeld() }

// Stats implements Reader: the flvFrames counters and the server commands
// that did not decode (bad_commands).
func (r *rtmpPull) Stats() map[string]uint64 {
	out := r.flv.stats()
	out["bad_commands"] = r.conn.BadCommands()
	return out
}

// Close implements Reader. It closes the connection, unblocking a pending
// Read.
func (r *rtmpPull) Close() error {
	if r.closed.Swap(true) {
		return nil
	}
	_ = r.conn.Close()
	return nil
}
