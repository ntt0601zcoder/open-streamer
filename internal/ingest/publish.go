package ingest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// errPublishClosed is returned by Read after Close.
var errPublishClosed = errors.New("ingest: publish: closed")

// errResync is what the reader's unit source returns at a Unit{Resync: true}:
// the publisher was handed over and dropped data, so the converter is
// rebuilt and Read reports one ErrDiscontinuity.
var errResync = errors.New("ingest: publish: resync")

// errPublisherEnded tells the reader that its current publisher ended, or
// proved unusable, and was retired.
var errPublisherEnded = errors.New("ingest: publish: publisher ended")

// pubConverter turns the units of one publisher into frames. Only the
// reading goroutine (Open's before it returns) calls start and read; kinds
// and stats are safe concurrently with them once start has returned.
type pubConverter interface {
	// start reads what the converter needs before its first frame: a TS
	// publisher's first PMT, an RTSP one's sender reports (bounded as an RTSP
	// pull's), and with full, as at Open, an RTMP one's tracks
	// (tracksKnown).
	start(full bool) error
	// read returns the next frame or ErrDiscontinuity; any other error ends
	// the converter, after every frame it completed.
	read() (Frame, error)
	kinds() []media.Kind
	stats() map[string]uint64
	// heldAt is Holder's HeldAt for the publisher: an RTMP one's hold, none
	// for the others. It is safe concurrently with read.
	heldAt() (time.Time, bool)
}

// publishReader is a publish:// input (R-TP7): the reader of its stream's
// slot in the server's publish.Registry, whichever protocol the publisher
// came on. It never reads a transport: each publisher's pump does, and the
// reader converts the units Next gives through a converter it builds per
// publisher it takes (flvFrames for RTMP, a tsReader over the units for SRT,
// an rtpSource from the announced SDP for an RTSP record session).
//
// A publisher that ends is closed, and the reader asks the slot for the
// next one until Close; the next one's frames follow one ErrDiscontinuity.
// The reader sets no time limit of its own: Open waits until its ctx ends
// and Read until Close, and the pipeline's start and stall limits decide,
// as for an RTMP listen input. The input's timeout_sec is accepted and
// ignored, exactly as an RTMP listen input's is (only an RTMP pull reads
// Input.Timeout), so a publish:// input waiting in the background behind a
// backup stays attached and takes a publisher as soon as one comes.
//
// RTMP and TS frames carry the arrival the publisher's pump stamped on the
// unit that completed them (Unit.Arrival), RTP frames their packet's: a
// unit queued while no reader read it keeps the time it arrived. A Unit{Resync: true}, the first unit of a TS or RTP
// publisher handed over from an earlier reader (a rebuild), makes Read
// return ErrDiscontinuity once and rebuilds the converter, so TS resyncs on
// its next tables and RTP from the SDP; an RTMP publisher replays its codec
// configuration instead and loses nothing.
//
// Close cancels the reader's context and closes its Slot, never the
// publisher: the slot re-parks it for the next reader of the name, which a
// rebuild attaches.
//
// Only the goroutine calling Read (Open's before it returns) takes
// publishers and drives the converters; Kinds, Stats, HeldAt and Close are
// safe concurrently with it.
type publishReader struct {
	spec   Spec
	now    func() time.Time
	slot   *publish.Slot
	ctx    context.Context
	cancel context.CancelFunc
	cache  media.ConfigCache

	closeOnce sync.Once
	closing   atomic.Bool

	// The reading goroutine's own state.
	opCtx context.Context   // what a unit waits under: Open's ctx, then ctx
	pub   publish.Publisher // the current publisher (a slot handle); nil none
	conv  pubConverter      // its converter; nil while none is started
	end   error             // why pub's units stopped; nil while they flow
	disc  bool              // Read returns ErrDiscontinuity before the next frame

	mu         sync.Mutex // guards the fields below
	active     pubConverter
	activePub  publish.Publisher
	kindsSeen  []media.Kind      // the last converter's tracks
	doneStat   map[string]uint64 // counters of retired converters and publishers
	publishers uint64
}

// openPublish attaches to env.Stream's slot and waits, until ctx ends, for
// a publisher whose tracks are known. The input's timeout is not read.
func openPublish(ctx context.Context, p parsed, env Env) (Reader, error) {
	if env.Publish == nil {
		return nil, errors.New("ingest: publish: no registry")
	}
	if env.Stream == "" {
		return nil, errors.New("ingest: publish: no stream name")
	}
	slot, err := env.Publish.Attach(env.Stream, env.PublishRequired)
	if err != nil {
		return nil, fmt.Errorf("ingest: publish: attach: %w", err)
	}
	rctx, cancel := context.WithCancel(context.Background())
	r := &publishReader{
		spec: p.spec, now: env.now(), slot: slot, ctx: rctx, cancel: cancel,
		doneStat: map[string]uint64{},
	}
	r.opCtx = ctx
	err = r.first(ctx)
	r.opCtx = r.ctx
	if err != nil {
		_ = r.Close()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("ingest: publish: open: %w", ctx.Err())
		}
		return nil, fmt.Errorf("ingest: publish: open: %w", err)
	}
	return r, nil
}

// first takes publishers until one's tracks are known.
func (r *publishReader) first(ctx context.Context) error {
	for {
		h, err := r.slot.Next(ctx)
		if err != nil {
			return err //nolint:wrapcheck // openPublish wraps it.
		}
		if err := r.adopt(h, true); !errors.Is(err, errPublisherEnded) {
			return err
		}
	}
}

// adopt makes h the current publisher and starts its converter.
func (r *publishReader) adopt(h publish.Publisher, full bool) error {
	r.pub, r.end = h, nil
	r.mu.Lock()
	r.activePub = h
	r.publishers++
	r.mu.Unlock()
	return r.startConv(full)
}

// startConv starts a converter for the current publisher, a new one at each
// resync. It returns nil when one is ready; errPublisherEnded when the
// publisher ended or is unusable (it is then retired); or, when the reader
// stops (Close, or Open's ctx), that stop's error.
func (r *publishReader) startConv(full bool) error {
	for {
		c, err := r.newConv()
		if err == nil {
			err = c.start(full)
		}
		if err == nil {
			r.conv = c
			r.mu.Lock()
			r.active = c
			r.mu.Unlock()
			return nil
		}
		switch {
		case errors.Is(r.end, errResync):
			r.end = nil
			r.disc = true
		case r.closing.Load():
			return errPublishClosed
		case r.opCtx.Err() != nil:
			return r.opCtx.Err() //nolint:wrapcheck // openPublish words it.
		default:
			r.retirePub()
			return errPublisherEnded
		}
	}
}

// newConv returns the converter of the current publisher's protocol. An
// RTSP publisher without an announced SDP, or an unknown protocol, is
// unusable.
func (r *publishReader) newConv() (pubConverter, error) {
	switch r.pub.Protocol() {
	case "rtmp":
		c := &publishRTMP{r: r}
		c.flv = newFLVFrames(&r.cache, c.arrival)
		// A unit's arrival may be long past when it is converted; a frame
		// is held when it is converted.
		c.flv.wall = r.now
		return c, nil
	case "srt":
		return &publishTS{r: r}, nil
	case "rtsp":
		desc, ok := publish.Announced(r.pub)
		if !ok {
			return nil, errors.New("no announced description")
		}
		return &publishRTP{r: r, desc: desc}, nil
	}
	return nil, errors.New("unknown protocol")
}

// unit returns the current publisher's next unit under opCtx. Its end, a
// resync (errResync) or the reader's stop is kept in end and returned from
// then on, so a converter that asks again sees it again.
func (r *publishReader) unit(ctx context.Context) (publish.Unit, error) {
	if r.end != nil {
		return publish.Unit{}, r.end
	}
	u, err := r.pub.Next(ctx)
	switch {
	case err != nil:
		r.end = err
	case u.Resync:
		r.end = errResync
	default:
		return u, nil
	}
	return publish.Unit{}, r.end
}

// arrivalOf is u's arrival, as the pump stamped it; Env.Now for a unit
// without one.
func (r *publishReader) arrivalOf(u publish.Unit) time.Time {
	if u.Arrival.IsZero() {
		return r.now()
	}
	return u.Arrival
}

// retireConv drops the current converter and keeps its counters and
// tracks.
func (r *publishReader) retireConv() {
	c := r.conv
	if c == nil {
		return
	}
	r.conv = nil
	r.mu.Lock()
	retireStats(r.doneStat, c.stats())
	if k := c.kinds(); len(k) > 0 {
		r.kindsSeen = k
	}
	r.active = nil
	r.mu.Unlock()
}

// retirePub retires the current publisher, which ended or is unusable, and
// closes it: its transport is released, and the slot forgets it.
func (r *publishReader) retirePub() {
	r.retireConv()
	h := r.pub
	r.pub, r.end = nil, nil
	r.mu.Lock()
	for k, v := range h.Counters() {
		r.doneStat[k] += v
	}
	r.activePub = nil
	r.mu.Unlock()
	_ = h.Close()
}

// await waits, until Close, for the next publisher and starts its
// converter, with a discontinuity before its first frame.
func (r *publishReader) await() error {
	for {
		h, err := r.slot.Next(r.ctx)
		switch {
		case r.closing.Load():
			return errPublishClosed
		case err != nil:
			return fmt.Errorf("ingest: publish: %w", err)
		}
		r.disc = true
		if err := r.adopt(h, false); !errors.Is(err, errPublisherEnded) {
			return err
		}
	}
}

// Read implements Reader.
func (r *publishReader) Read() (Frame, error) {
	for {
		if r.closing.Load() {
			return Frame{}, errPublishClosed
		}
		if r.conv == nil {
			if err := r.await(); err != nil {
				return Frame{}, err
			}
		}
		if r.disc {
			r.disc = false
			return Frame{}, ErrDiscontinuity
		}
		f, err := r.conv.read()
		if err == nil || errors.Is(err, ErrDiscontinuity) {
			return f, err
		}
		switch {
		case errors.Is(r.end, errResync):
			r.retireConv()
			r.end = nil
			r.disc = true
			if err := r.startConv(false); err != nil && !errors.Is(err, errPublisherEnded) {
				return Frame{}, err
			}
		case r.closing.Load():
			return Frame{}, errPublishClosed
		default:
			r.retirePub()
		}
	}
}

// Kinds implements Reader: the current publisher's tracks, or the last
// one's while the reader waits for the next.
func (r *publishReader) Kinds() []media.Kind {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != nil {
		if k := r.active.kinds(); len(k) > 0 {
			return k
		}
	}
	return slices.Clone(r.kindsSeen)
}

// Spec implements Reader.
func (r *publishReader) Spec() Spec { return r.spec }

// HeldAt implements Holder: the hold of the current publisher's converter,
// none while the reader waits for a publisher.
func (r *publishReader) HeldAt() (time.Time, bool) {
	r.mu.Lock()
	c := r.active
	r.mu.Unlock()
	if c == nil {
		return time.Time{}, false
	}
	return c.heldAt()
}

// Stats implements Reader: the converters' counters (an RTMP publisher's
// flvFrames, a TS one's demuxer, an RTSP one's rtpSource), the publishers'
// own (seq_gaps of SRT, discarded of RTSP record), and publishers, how many
// were taken. Every counter is summed over the publishers taken, the
// current one's included, so a per-session value (an RTSP publisher's
// skipped_tracks and skipped_track_<index>_<reason>) is the sum over the
// sessions after more than one. pids_absent is never there: publish://
// lists no pids.
func (r *publishReader) Stats() map[string]uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]uint64, len(r.doneStat)+16)
	for k, v := range r.doneStat {
		out[k] = v
	}
	if r.active != nil {
		for k, v := range r.active.stats() {
			out[k] += v
		}
	}
	if r.activePub != nil {
		for k, v := range r.activePub.Counters() {
			out[k] += v
		}
	}
	out["publishers"] = r.publishers
	return out
}

// Loss implements LossCounter: the current publisher's counts when it came
// over SRT (publish.Publisher handles forward an SRT publisher's); ok is
// false for an RTMP or RTSP publisher, or none. The publisher is asked
// outside r.mu.
func (r *publishReader) Loss() (lost, received uint64, ok bool) {
	r.mu.Lock()
	pub := r.activePub
	r.mu.Unlock()
	if lc, isLC := pub.(interface{ Loss() (uint64, uint64, bool) }); isLC {
		return lc.Loss()
	}
	return 0, 0, false
}

// Close implements Reader. It cancels a pending Read and closes the slot,
// which re-parks the current publisher for the next reader of the name.
func (r *publishReader) Close() error {
	r.closeOnce.Do(func() {
		r.closing.Store(true)
		r.cancel()
		r.slot.Close()
	})
	return nil
}

// publishRTMP converts an RTMP publisher's messages with flvFrames.
type publishRTMP struct {
	r   *publishReader
	flv *flvFrames
	q   frameQueue
	err error     // the end, once the held frames are queued
	at  time.Time // the arrival of the unit being converted
}

// arrival is flvFrames' clock: the arrival of the unit being converted.
func (c *publishRTMP) arrival() time.Time { return c.at }

// pull converts one message; at the publisher's end it queues the held
// frames and keeps the end.
func (c *publishRTMP) pull() {
	u, err := c.r.unit(c.r.opCtx)
	if err != nil {
		c.q.push(c.flv.flush())
		c.err = err
		return
	}
	if u.RTMP == nil {
		return
	}
	c.at = c.r.arrivalOf(u)
	// A bad tag is counted by flvFrames and skipped; the publisher goes on.
	frames, _ := c.flv.push(*u.RTMP)
	c.q.push(frames)
}

func (c *publishRTMP) start(full bool) error {
	for full && !tracksKnown(c.flv, &c.q) {
		if c.pull(); c.err != nil {
			return c.err
		}
	}
	return nil
}

func (c *publishRTMP) read() (Frame, error) {
	for {
		if f, ok := c.q.pop(); ok {
			return f, nil
		}
		if c.err != nil {
			return Frame{}, c.err
		}
		c.pull()
	}
}

func (c *publishRTMP) kinds() []media.Kind       { return rtmpKinds(c.flv.announced()) }
func (c *publishRTMP) stats() map[string]uint64  { return c.flv.stats() }
func (c *publishRTMP) heldAt() (time.Time, bool) { return c.flv.lastHeld() }

// publishTS converts an SRT publisher's TS packets with a tsReader, which
// reads them through the converter's io.Reader.
type publishTS struct {
	r   *publishReader
	ts  *tsReader
	buf []byte    // the rest of the unit being read
	at  time.Time // its arrival
}

// arrival is the tsReader's clock: the arrival of the unit its last read
// took bytes from.
func (c *publishTS) arrival() time.Time { return c.at }

// Read implements io.Reader over the publisher's units.
func (c *publishTS) Read(p []byte) (int, error) {
	for len(c.buf) == 0 {
		u, err := c.r.unit(c.r.opCtx)
		if err != nil {
			return 0, err
		}
		c.buf, c.at = u.TS, c.r.arrivalOf(u)
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

// Close implements io.Closer: the publisher is the reader's to close.
func (c *publishTS) Close() error { return nil }

func (c *publishTS) start(bool) error {
	ts, err := newTSReader(c, c.arrival, c.r.spec, &c.r.cache, nil, selection{})
	if err != nil {
		return err
	}
	c.ts = ts
	return nil
}

func (c *publishTS) read() (Frame, error)     { return c.ts.Read() }
func (c *publishTS) kinds() []media.Kind      { return c.ts.Kinds() }
func (c *publishTS) stats() map[string]uint64 { return c.ts.Stats() }
func (*publishTS) heldAt() (time.Time, bool)  { return time.Time{}, false }

// publishRTP converts an RTSP record session's packets with an rtpSource
// built from the SDP it announced.
type publishRTP struct {
	r    *publishReader
	desc rtsp.Description
	src  *rtpSource
}

func (c *publishRTP) start(bool) error {
	src := newRTPSource(c.desc, c.packet, c.r.now)
	if err := src.setup(nil, &c.r.cache); err != nil {
		return err
	}
	if err := src.awaitSync(c.r.opCtx, c.r.now().Add(rtspSyncWait)); err != nil {
		return err
	}
	c.src = src
	return nil
}

func (c *publishRTP) read() (Frame, error) {
	for {
		if e, ok := c.src.pop(); ok {
			if e.disc {
				return Frame{}, ErrDiscontinuity
			}
			return e.frame, nil
		}
		if c.src.err != nil {
			return Frame{}, c.src.err
		}
		c.src.step(c.r.opCtx)
	}
}

func (c *publishRTP) kinds() []media.Kind      { return slices.Clone(c.src.kinds) }
func (c *publishRTP) stats() map[string]uint64 { return c.src.stats() }
func (*publishRTP) heldAt() (time.Time, bool)  { return time.Time{}, false }

// packet is the rtpSource's packet func: the next RTP or RTCP packet of the
// publisher.
func (c *publishRTP) packet(ctx context.Context) (rtsp.Packet, error) {
	for {
		u, err := c.r.unit(ctx)
		if err != nil {
			return rtsp.Packet{}, err
		}
		if u.RTP != nil {
			return *u.RTP, nil
		}
	}
}
