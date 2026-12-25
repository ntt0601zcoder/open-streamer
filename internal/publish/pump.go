package publish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/datarhei/gosrt/circular"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// PumpDepth is how many units a publisher's pump queues before it stops
// reading its transport.
const PumpDepth = 256

const (
	tsPacketSize = 188
	tsSync       = 0x47
	// eofLimit is how many io.EOF in a row, with no packet between, end a TS
	// pump: gosrt returns io.EOF once for an out-of-order packet it skipped,
	// and at once, every time, on a closed conn.
	eofLimit = 64
	// scanCap is gosrt's read queue: a TS hand-over holds at most this many
	// packets since the last gap, plus the one after them, which shows
	// whether gosrt dropped behind its full queue.
	scanCap = 1024
	// scanReads bounds a TS hand-over's read-ahead whatever the gaps.
	scanReads = 4 * scanCap
	// defaultScanStall is the read time that tells a TS hand-over gosrt's
	// queue was empty: a read from the queue takes microseconds, and gosrt
	// delivers on a 10 ms tick.
	defaultScanStall = time.Millisecond
)

// Unit is one item a publisher read: exactly one of RTMP, TS, RTP is set, by
// its protocol, or Resync alone: the first unit after a TS or RTP publisher
// was handed over, data having been dropped.
type Unit struct {
	RTMP    *rtmp.Media  // an audio, video or AMF0 data message
	TS      []byte       // whole 188-byte TS packets
	RTP     *rtsp.Packet // one RTP or RTCP packet of a record session
	Resync  bool
	Arrival time.Time

	seq uint32 // TS: the SRT sequence number of the packet that completed the unit (tests)
}

func (u Unit) kind() string {
	switch {
	case u.Resync:
		return "resync"
	case u.RTMP != nil:
		return "rtmp"
	case u.TS != nil:
		return "srt"
	case u.RTP != nil:
		return "rtsp"
	}
	return "empty"
}

// String names the unit's protocol only, never its payload.
func (u Unit) String() string { return "publish.Unit(" + u.kind() + ")" }

// Format prints String for every verb, so %+v and %#v show no payload.
func (u Unit) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, u.String()) }

// LogValue is String.
func (u Unit) LogValue() slog.Value { return slog.StringValue(u.String()) }

// MarshalJSON is String as a JSON string.
func (u Unit) MarshalJSON() ([]byte, error) { return json.Marshal(u.String()) }

// Publisher is one connected publisher whose pump reads its transport. Next
// returns the next unit, the transport's end error once the pump ended
// (io.EOF on a clean end), or ctx.Err() with nothing consumed. Close ends it
// (idempotent, never blocks on the peer); Done closes when the pump ended.
// String/LogValue show "publish.<Protocol>" only.
//
// A publisher taken from a Slot is a handle of the publisher offered: Next
// on it returns ErrClosed once that slot closed (the unit stays the next
// reader's), and the other methods are the offered publisher's.
type Publisher interface {
	Protocol() string // "rtmp", "srt", "rtsp"
	Next(ctx context.Context) (Unit, error)
	Close() error
	Done() <-chan struct{}
	LastUnit() time.Time         // the arrival of the newest unit read (the pump's atomic stamp), or the start
	Counters() map[string]uint64 // TS: seq_gaps; RTP: discarded; RTMP: none. Safe from any goroutine
}

// RecordSource is what NewRTP needs of an RTSP record session
// (*rtsp.ServerSession after Task 5; Task 10's TestDiscarderIsReal asserts
// it).
type RecordSource interface {
	ReadPacket(ctx context.Context) (rtsp.Packet, error)
	DiscardQueued() int
	Close() // as rtsp.ServerSession.Close, which returns nothing; the publisher's Close() error calls it and returns nil
}

// pub is a publisher of this package: a Slot hands it out through a handle.
type pub interface {
	Publisher
	next(ctx context.Context, l *lease) (Unit, error)
	// attach makes l the reader's lease; handOver: an earlier reader had it.
	// It is called under the registry's lock, after the earlier lease's
	// slot closed.
	attach(l *lease, handOver bool)
	closeWith(cause error)
}

// lease is one reader's hold of a publisher: its Slot's stop channel, and a
// lock each Next holds for reading, so a hand-over waits for the earlier
// reader's last Next to return.
type lease struct {
	stop <-chan struct{}
	mu   sync.RWMutex
}

func (l *lease) stopped() bool {
	if l == nil {
		return false
	}
	select {
	case <-l.stop:
		return true
	default:
		return false
	}
}

// done is l's stop channel; nil (never ready) without a lease.
func (l *lease) done() <-chan struct{} {
	if l == nil {
		return nil
	}
	return l.stop
}

// handle is what Slot.Next returns: the publisher, read under one lease.
type handle struct {
	pub
	l *lease
}

// Next reads under the handle's lease.
func (h *handle) Next(ctx context.Context) (Unit, error) { return h.next(ctx, h.l) }

// String, Format, LogValue and MarshalJSON show "publish.<Protocol>" only.
func (h *handle) String() string { return label(h.Protocol()) }

// Format prints String for every verb.
func (h *handle) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, h.String()) }

// LogValue is String.
func (h *handle) LogValue() slog.Value { return slog.StringValue(h.String()) }

// MarshalJSON is String as a JSON string.
func (h *handle) MarshalJSON() ([]byte, error) { return json.Marshal(h.String()) }

func (h *handle) underlying() Publisher { return h.pub }

// Loss is the offered publisher's packet loss when it measures loss (an SRT
// one: see tsPub.Loss); ok is false for the others.
func (h *handle) Loss() (lost, received uint64, ok bool) {
	if lc, isLC := h.pub.(interface{ Loss() (uint64, uint64, bool) }); isLC {
		return lc.Loss()
	}
	return 0, 0, false
}

func label(proto string) string { return "publish." + proto }

// String, Format, LogValue and MarshalJSON show "publish.<Protocol>" only:
// never an address, a path or a token.
func (b *base) String() string { return label(b.proto) }

// Format prints String for every verb.
func (b *base) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, b.String()) }

// LogValue is String.
func (b *base) LogValue() slog.Value { return slog.StringValue(b.String()) }

// MarshalJSON is String as a JSON string.
func (b *base) MarshalJSON() ([]byte, error) { return json.Marshal(b.String()) }

// Protocol is "rtmp", "srt" or "rtsp".
func (b *base) Protocol() string { return b.proto }

// Done closes when the pump has returned.
func (b *base) Done() <-chan struct{} { return b.ended }

// LastUnit is the arrival of the newest unit read, or the start.
func (b *base) LastUnit() time.Time { return time.Unix(0, b.last.Load()) }

// Close closes done, then the transport; Next returns ErrClosed once the
// queued units are taken. It is idempotent and does not wait for the pump.
func (b *base) Close() error {
	b.closeWith(ErrClosed)
	return b.closeErr
}

func (b *base) stamp() time.Time {
	now := time.Now()
	b.last.Store(now.UnixNano())
	return now
}

// got counts n bytes read off the transport: to the counter of CountBytes,
// or into pending until there is one. Each byte reaches the counter once:
// whichever of got and setCounter swaps pending out hands it over.
func (b *base) got(n int) {
	if f := b.counter.Load(); f != nil {
		(*f)(n)
		return
	}
	b.pending.Add(uint64(n))
	if f := b.counter.Load(); f != nil {
		if m := b.pending.Swap(0); m > 0 {
			(*f)(int(m))
		}
	}
}

// setCounter makes f the counter and hands it what was read before.
func (b *base) setCounter(f func(n int)) {
	b.counter.Store(&f)
	if m := b.pending.Swap(0); m > 0 {
		f(int(m))
	}
}

// CountBytes hands add the bytes p reads off its transport: at once what
// it read so far, then each read as the pump makes it (RTMP: a message's
// payload; SRT: a packet's TS bytes; RTSP: an RTP packet as marshalled, or
// an RTCP packet). add runs on the pump's goroutine or the caller's and
// must not block (sessions.Session.Add: two atomics). Call it once per
// publisher; a Slot's handle counts into its publisher; a publisher of
// another package, or a nil add, counts nothing.
func CountBytes(p Publisher, add func(n int)) {
	if add == nil {
		return
	}
	if h, ok := p.(*handle); ok {
		p = h.underlying()
	}
	if c, ok := p.(interface{ setCounter(func(int)) }); ok {
		c.setCounter(add)
	}
}

func (b *base) stopping() bool { return isClosed(b.done) }

func (b *base) countRead() { b.reads.Add(1) }

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// item is a unit in a pump's channel.
type item struct {
	u   Unit
	ep  uint64      // TS, RTP: the hand-over epoch the pump was in when it read u
	cfg *rtmpConfig // RTMP: the codec configuration in force before u
}

// base is the part every pump shares.
type base struct {
	proto string
	ch    chan item     // the pump's queue; the pump closes it when it ends
	done  chan struct{} // closed by Close
	ended chan struct{} // closed when the pump returned

	closeOnce      sync.Once
	closeTransport func() error
	closeErr       error
	cause          error // why Close was called; written before done closes

	err   error // the pump's end; written before ch closes
	last  atomic.Int64
	reads atomic.Uint64 // units read off the transport (tests)

	counter atomic.Pointer[func(n int)] // CountBytes's; nil: the bytes wait in pending
	pending atomic.Uint64               // bytes read before the counter was set

	cur      atomic.Pointer[lease] // the newest reader's lease
	epoch    atomic.Uint64         // TS, RTP: hand-overs asked for
	handover chan struct{}         // TS, RTP: capacity 1, set by a hand-over
}

// init sets b up before its pump starts.
func (b *base) init(proto string, closeTransport func() error) {
	b.proto = proto
	b.ch = make(chan item, PumpDepth)
	b.done = make(chan struct{})
	b.ended = make(chan struct{})
	b.closeTransport = closeTransport
	b.handover = make(chan struct{}, 1)
	b.last.Store(time.Now().UnixNano())
}

// closeWith closes done, then the transport, once. cause is what Next
// returns once the queued units are taken.
func (b *base) closeWith(cause error) {
	b.closeOnce.Do(func() {
		b.cause = cause
		close(b.done)
		b.closeErr = b.closeTransport()
	})
}

// finish ends the pump: err is the transport's end, or Close's cause when
// Close ended the pump.
func (b *base) finish(err error) {
	if b.stopping() {
		err = b.cause
	}
	b.err = err
	close(b.ch)
	close(b.ended)
}

// recv takes the next item for lease l: ctx.Err() first, with nothing
// consumed; ErrClosed once l's slot closed; the pump's end once its queue
// is empty.
func (b *base) recv(ctx context.Context, l *lease) (item, error) {
	if err := ctx.Err(); err != nil {
		return item{}, err
	}
	if l.stopped() {
		return item{}, ErrClosed
	}
	select {
	case it, ok := <-b.ch:
		if !ok {
			return item{}, b.err
		}
		return it, nil
	case <-ctx.Done():
		return item{}, ctx.Err()
	case <-l.done():
		return item{}, ErrClosed
	case <-b.done:
		// Closed: what is queued is still taken, but a pump stuck in a
		// read does not hold Next.
		select {
		case it, ok := <-b.ch:
			if !ok {
				return item{}, b.err
			}
			return it, nil
		default:
			return item{}, b.cause
		}
	}
}

// next is the TS and RTP Next: items the pump read before the newest
// hand-over are skipped (the pump drops them too).
func (b *base) next(ctx context.Context, l *lease) (Unit, error) {
	if l != nil {
		l.mu.RLock()
		defer l.mu.RUnlock()
	}
	for {
		it, err := b.recv(ctx, l)
		if err != nil {
			return Unit{}, err
		}
		if it.ep < b.epoch.Load() {
			continue
		}
		if l.stopped() {
			return Unit{}, ErrClosed // read across the slot's close: dropped as the hand-over would
		}
		return it.u, nil
	}
}

// swapLease makes l current and waits for the earlier lease's Next calls,
// whose slot has closed, to return.
func (b *base) swapLease(l *lease) {
	if old := b.cur.Swap(l); old != nil && old.stopped() {
		old.mu.Lock()
		old.mu.Unlock() //nolint:staticcheck // an empty critical section: waits for the readers
	}
}

// attach is the TS and RTP hand-over: it only signals the pump.
func (b *base) attach(l *lease, handOver bool) {
	b.swapLease(l)
	if handOver {
		b.epoch.Add(1)
		select {
		case b.handover <- struct{}{}:
		default:
		}
	}
}

// What a TS or RTP pump's send ended with.
const (
	sent = iota
	stopped
	handedOver
)

// send queues it, unless Close or a hand-over comes first.
func (b *base) send(it item) int {
	select {
	case b.ch <- it:
		return sent
	case <-b.done:
		return stopped
	case <-b.handover:
		return handedOver
	}
}

// drain empties the pump's own channel (the pump calls it at a hand-over).
func (b *base) drain() {
	for {
		select {
		case <-b.ch:
		default:
			return
		}
	}
}

// handOverPending reports and consumes a hand-over signal.
func (b *base) handOverPending() bool {
	select {
	case <-b.handover:
		return true
	default:
		return false
	}
}

// --- RTMP ---

// rtmpConfig is the codec configuration an RTMP publisher sent last; it is
// never changed once built.
type rtmpConfig struct {
	meta, video, audio *rtmp.Media
}

type rtmpPub struct {
	base
	conn *rtmp.ServerConn
	cfg  *rtmpConfig // the pump's

	mu    sync.Mutex
	front []item // served before the channel: a replay, then units a closed reader read
	armed *lease // a hand-over to armed builds front from its first unit
}

// NewRTMP starts the pump of an accepted RTMP publisher, reading
// conn.ReadMedia.
func NewRTMP(conn *rtmp.ServerConn) Publisher {
	p := &rtmpPub{conn: conn}
	p.init("rtmp", func() error {
		if err := conn.Close(); err != nil {
			return fmt.Errorf("publish: rtmp: close: %w", err)
		}
		return nil
	})
	go p.run()
	return p
}

// Next reads the publisher directly, as no Slot handed it out.
func (p *rtmpPub) Next(ctx context.Context) (Unit, error) { return p.next(ctx, nil) }

// Counters is empty: RTMP loses nothing.
func (p *rtmpPub) Counters() map[string]uint64 { return map[string]uint64{} }

func (p *rtmpPub) run() {
	var err error
	defer func() { p.finish(err) }()
	for {
		var m rtmp.Media
		m, err = p.conn.ReadMedia()
		if err != nil {
			return
		}
		now := p.stamp()
		p.countRead()
		p.got(len(m.Payload))
		it := item{u: Unit{RTMP: &m, Arrival: now}, cfg: p.cfg}
		p.note(&m)
		select {
		case p.ch <- it:
		case <-p.done:
			return
		}
	}
}

// note keeps a copy of m when it is codec configuration: the onMetaData
// message, or a video or audio sequence header. Nothing else is copied.
func (p *rtmpPub) note(m *rtmp.Media) {
	var c rtmpConfig
	if p.cfg != nil {
		c = *p.cfg
	}
	switch {
	case m.Type == rtmp.MsgDataAMF0 && bytes.HasPrefix(m.Payload, onMetaData):
		c.meta = copyMedia(m)
	case m.Type == rtmp.MsgVideo && videoSequenceStart(m.Payload):
		c.video = copyMedia(m)
	case m.Type == rtmp.MsgAudio && audioSequenceStart(m.Payload):
		c.audio = copyMedia(m)
	default:
		return
	}
	p.cfg = &c
}

// onMetaData is the AMF0 string "onMetaData" that starts the metadata
// message; other data messages (onCuePoint, onTextData) are not
// configuration.
var onMetaData = []byte{0x02, 0x00, 0x0A, 'o', 'n', 'M', 'e', 't', 'a', 'D', 'a', 't', 'a'}

func copyMedia(m *rtmp.Media) *rtmp.Media {
	return &rtmp.Media{Type: m.Type, Timestamp: m.Timestamp, Payload: bytes.Clone(m.Payload)}
}

// videoSequenceStart reports a video sequence header, legacy or enhanced.
// An av01 one is not: AV1 is not an input codec, so it is no configuration
// a new reader needs.
func videoSequenceStart(b []byte) bool {
	if len(b) < 2 {
		return false
	}
	if b[0]&0x80 == 0 {
		codec := b[0] & 0x0F
		return (codec == 7 || codec == 12) && b[0]>>4 != 5 && b[1] == 0
	}
	if pt := b[0] & 0x0F; pt != 0 && pt != 7 { // SequenceStart, or ModEx before the type
		return false
	}
	t, err := rtmp.ParseVideoTag(b)
	return err == nil && t.Kind == rtmp.VideoSequenceStart && t.Codec != rtmp.VideoAV1
}

// audioSequenceStart reports an AAC sequence header.
func audioSequenceStart(b []byte) bool {
	return len(b) >= 2 && b[0]>>4 == 10 && b[1] == 0
}

// replayOf is the configuration a unit read under cfg decodes against, as
// fresh units stamped at.
func replayOf(cfg *rtmpConfig, at time.Time) []item {
	if cfg == nil {
		return nil
	}
	var out []item
	for _, m := range []*rtmp.Media{cfg.meta, cfg.video, cfg.audio} {
		if m != nil {
			out = append(out, item{u: Unit{RTMP: copyMedia(m), Arrival: at}, cfg: replayMark})
		}
	}
	return out
}

// replayMark tags a replayed unit in front, so a later hand-over keeps only
// the units read off the transport.
var replayMark = &rtmpConfig{}

// attach is the RTMP hand-over: nothing is dropped. The new reader gets the
// codec configuration in force before the oldest unit it will read, then
// that unit and the rest, in order.
func (p *rtmpPub) attach(l *lease, handOver bool) {
	p.swapLease(l)
	p.mu.Lock()
	defer p.mu.Unlock()
	if !handOver {
		return
	}
	var data []item
	for _, it := range p.front {
		if it.cfg != replayMark {
			data = append(data, it)
		}
	}
	p.armed = nil
	if len(data) == 0 {
		p.front = nil
		p.armed = l
		return
	}
	p.front = append(replayOf(data[0].cfg, data[0].u.Arrival), data...)
}

func (p *rtmpPub) next(ctx context.Context, l *lease) (Unit, error) {
	if l != nil {
		l.mu.RLock()
		defer l.mu.RUnlock()
	}
	if err := ctx.Err(); err != nil {
		return Unit{}, err
	}
	if l.stopped() {
		return Unit{}, ErrClosed
	}
	p.mu.Lock()
	if len(p.front) > 0 && p.armed == nil {
		u := p.front[0].u
		p.front = p.front[1:]
		p.mu.Unlock()
		return u, nil
	}
	p.mu.Unlock()
	it, err := p.recv(ctx, l)
	if err != nil {
		return Unit{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if l.stopped() {
		// The slot closed while this unit was taken: it is the next reader's.
		p.front = append(p.front, it)
		return Unit{}, ErrClosed
	}
	if l != nil && p.armed == l {
		p.armed = nil
		p.front = append(replayOf(it.cfg, it.u.Arrival), it)
		u := p.front[0].u
		p.front = p.front[1:]
		return u, nil
	}
	return it.u, nil
}

// --- SRT (TS) ---

// scanEnd is why a TS hand-over's read-ahead stopped.
type scanEnd int

const (
	scanStall  scanEnd = iota // a read that waited: the queue was empty, what is held kept
	scanCapped                // gosrt's queue size since the last gap, or scanReads: what is held kept
	scanFailed                // the transport ended
)

// scanResult is what a TS hand-over's read-ahead did (the test hook's).
type scanResult struct {
	end   scanEnd
	kept  int    // packets kept
	first uint32 // the first kept packet's sequence number
	gaps  int    // sequence gaps seen, each dropping what was held before it
}

type tsOptions struct {
	scanStall time.Duration
	scanned   func(scanResult) // test hook, on the pump's goroutine
}

type tsPub struct {
	base
	conn    srt.Conn
	remote  net.Addr
	opt     tsOptions
	seqGaps atomic.Uint64

	// The pump's own state.
	rem     []byte // bytes carried to the next payload: a partial packet, or bytes not yet aligned
	align   bool   // look for a packet boundary before cutting
	expect  circular.Number
	haveSeq bool
	ep      uint64
}

// NewTS starts the pump of an accepted SRT publisher. It reads with
// ReadPacket only (never Read), to see gosrt's sequence numbers. remote is
// the publisher's address (Remote).
func NewTS(conn srt.Conn, remote net.Addr) Publisher {
	return newTS(conn, remote, tsOptions{})
}

func newTS(conn srt.Conn, remote net.Addr, opt tsOptions) *tsPub {
	if opt.scanStall <= 0 {
		opt.scanStall = defaultScanStall
	}
	p := &tsPub{conn: conn, remote: remote, opt: opt, align: true}
	p.init("srt", func() error {
		if err := conn.Close(); err != nil {
			return fmt.Errorf("publish: srt: close: %w", err)
		}
		return nil
	})
	go p.run()
	return p
}

// Remote is the publisher's address, as NewTS was given it.
func (p *tsPub) Remote() net.Addr { return p.remote }

// Next reads the publisher directly, as no Slot handed it out.
func (p *tsPub) Next(ctx context.Context) (Unit, error) { return p.next(ctx, nil) }

// Loss is its conn's loss counts since the conn opened: lost is the
// packets gosrt dropped because they never arrived in time, retransmission
// having failed to recover them (PktRecvDrop), received the unique packets
// delivered (PktRecvUnique). ok is always true. It is safe from any
// goroutine, also after Close: the conn keeps its last counts.
func (p *tsPub) Loss() (lost, received uint64, ok bool) {
	var s srt.Statistics
	p.conn.Stats(&s)
	return s.Accumulated.PktRecvDrop, s.Accumulated.PktRecvUnique, true
}

// Counters has seq_gaps: the sequence gaps passed on (gosrt dropped there).
func (p *tsPub) Counters() map[string]uint64 {
	return map[string]uint64{"seq_gaps": p.seqGaps.Load()}
}

// errStopped ends a pump that Close stopped; finish replaces it by Close's
// cause.
var errStopped = errors.New("publish: stopped")

func (p *tsPub) run() {
	var err error
	defer func() { p.finish(err) }()
	for {
		if p.handOverPending() {
			if err = p.handOver(); err != nil {
				return
			}
		}
		var data []byte
		var seq circular.Number
		data, seq, err = p.read()
		if err != nil {
			return
		}
		p.stamp()
		p.got(len(data))
		p.track(seq)
		if err = p.emit(data, seq); err != nil {
			return
		}
	}
}

// read returns a copy of the next packet's payload, made before the packet
// is decommissioned (gosrt pools payloads), and its sequence number. An
// io.EOF is an out-of-order packet gosrt skipped, unless eofLimit come in a
// row.
func (p *tsPub) read() ([]byte, circular.Number, error) {
	for eofs := 0; ; {
		pk, err := p.conn.ReadPacket()
		if err == nil {
			seq := pk.Header().PacketSequenceNumber
			data := bytes.Clone(pk.Data())
			pk.Decommission()
			p.countRead()
			return data, seq, nil
		}
		if !errors.Is(err, io.EOF) || p.stopping() {
			return nil, circular.Number{}, err
		}
		if eofs++; eofs >= eofLimit {
			return nil, circular.Number{}, io.EOF
		}
	}
}

// track counts a sequence gap and moves the expected number on.
func (p *tsPub) track(seq circular.Number) {
	if p.haveSeq && !seq.Equals(p.expect) {
		p.seqGaps.Add(1)
	}
	p.expect = seq.Inc()
	p.haveSeq = true
}

// emit cuts the whole packets out of the carried bytes and data and sends
// them as one unit. A hand-over while sending drops the unit and runs.
func (p *tsPub) emit(data []byte, seq circular.Number) error {
	ts := p.cut(data)
	if ts == nil {
		return nil
	}
	switch p.send(item{u: Unit{TS: ts, Arrival: time.Unix(0, p.last.Load()), seq: seq.Val()}, ep: p.ep}) {
	case stopped:
		return errStopped
	case handedOver:
		return p.handOver()
	}
	return nil
}

// cut returns the whole TS packets of the carried bytes followed by data,
// in a fresh slice, and carries the rest.
func (p *tsPub) cut(data []byte) []byte {
	b := make([]byte, 0, len(p.rem)+len(data))
	b = append(append(b, p.rem...), data...)
	if p.align {
		i, ok := syncAt(b)
		if !ok {
			p.rem = bytes.Clone(b[i:])
			return nil
		}
		b = b[i:]
		p.align = false
	}
	n := len(b) / tsPacketSize * tsPacketSize
	p.rem = nil
	if n < len(b) {
		p.rem = bytes.Clone(b[n:])
	}
	if n == 0 {
		return nil
	}
	return b[:n:n]
}

// syncAt finds the first packet boundary of b: a sync byte with another one
// a packet later. ok is false when b holds none yet; b[i:] is then worth
// keeping (a sync byte whose follower has not arrived), or i is len(b).
func syncAt(b []byte) (i int, ok bool) {
	for i = 0; i < len(b); i++ {
		if b[i] != tsSync {
			continue
		}
		if i+tsPacketSize >= len(b) {
			return i, false
		}
		if b[i+tsPacketSize] == tsSync {
			return i, true
		}
	}
	return len(b), false
}

// heldPacket is a packet a TS hand-over read ahead.
type heldPacket struct {
	data []byte
	seq  circular.Number
}

// handOver drops the unit in hand (the caller's), the queue and the carried
// bytes, reads ahead past what gosrt queued while the pump waited, and
// queues Resync before what it kept. It runs on the pump's goroutine.
func (p *tsPub) handOver() error {
	for {
		p.ep = p.epoch.Load()
		p.drain()
		p.rem = nil
		p.align = true
		held, readErr := p.scan()
		switch p.send(item{u: Unit{Resync: true, Arrival: time.Now()}, ep: p.ep}) {
		case stopped:
			return errStopped
		case handedOver:
			continue
		}
		again := false
		for _, h := range held {
			ts := p.cut(h.data)
			if ts == nil {
				continue
			}
			r := p.send(item{u: Unit{TS: ts, Arrival: time.Unix(0, p.last.Load()), seq: h.seq.Val()}, ep: p.ep})
			if r == stopped {
				return errStopped
			}
			if r == handedOver {
				again = true
				break
			}
		}
		if !again {
			return readErr
		}
	}
}

// scan reads ahead until the first read that took over scanStall (gosrt's
// queue was empty), or scanCap packets and one more since the last gap
// (gosrt's queue size), or scanReads reads. A sequence gap (gosrt dropped
// there, behind its full queue or for a loss) drops everything held before
// it, and the read-ahead goes on: the last gap wins, so what is kept is the
// newest contiguous run.
func (p *tsPub) scan() ([]heldPacket, error) {
	var held []heldPacket
	res := scanResult{end: scanCapped}
	for n := 0; len(held) <= scanCap && n < scanReads; n++ {
		t0 := time.Now()
		data, seq, err := p.read()
		took := time.Since(t0)
		if err != nil {
			res.end = scanFailed
			p.report(res, held)
			return held, err
		}
		p.stamp()
		p.got(len(data))
		if p.haveSeq && !seq.Equals(p.expect) {
			p.seqGaps.Add(1)
			res.gaps++
			held = held[:0]
		}
		p.expect = seq.Inc()
		p.haveSeq = true
		held = append(held, heldPacket{data, seq})
		if took > p.opt.scanStall {
			res.end = scanStall
			break
		}
	}
	p.report(res, held)
	return held, nil
}

func (p *tsPub) report(res scanResult, held []heldPacket) {
	if p.opt.scanned != nil {
		res.kept = len(held)
		if len(held) > 0 {
			res.first = held[0].seq.Val()
		}
		p.opt.scanned(res)
	}
}

// --- RTSP record (RTP) ---

type rtpPub struct {
	base
	sess      RecordSource
	discarded atomic.Uint64
	ep        uint64
}

// NewRTP starts the pump of an RTSP record session, reading
// sess.ReadPacket.
func NewRTP(sess RecordSource) Publisher {
	ctx, cancel := context.WithCancel(context.Background())
	p := &rtpPub{sess: sess}
	p.init("rtsp", func() error {
		cancel()
		sess.Close()
		return nil
	})
	go p.run(ctx)
	return p
}

// Next reads the publisher directly, as no Slot handed it out.
func (p *rtpPub) Next(ctx context.Context) (Unit, error) { return p.next(ctx, nil) }

// Counters has discarded: the packets the session's queue dropped at
// hand-overs.
func (p *rtpPub) Counters() map[string]uint64 {
	return map[string]uint64{"discarded": p.discarded.Load()}
}

// run is the pump; ctx ends at Close.
func (p *rtpPub) run(ctx context.Context) {
	var err error
	defer func() { p.finish(err) }()
	for {
		if p.handOverPending() {
			if err = p.handOver(); err != nil {
				return
			}
		}
		var pk rtsp.Packet
		pk, err = p.sess.ReadPacket(ctx)
		if err != nil {
			return
		}
		now := p.stamp()
		p.countRead()
		p.got(packetSize(pk))
		if pk.Arrival.IsZero() {
			pk.Arrival = now
		}
		switch p.send(item{u: Unit{RTP: &pk, Arrival: pk.Arrival}, ep: p.ep}) {
		case stopped:
			err = errStopped
			return
		case handedOver:
			if err = p.handOver(); err != nil {
				return
			}
		}
	}
}

// handOver drops the unit in hand (the caller's) and the queue, discards
// the session's queue and queues Resync. It runs on the pump's goroutine.
func (p *rtpPub) handOver() error {
	for {
		p.ep = p.epoch.Load()
		p.drain()
		if n := p.sess.DiscardQueued(); n > 0 {
			p.discarded.Add(uint64(n))
		}
		switch p.send(item{u: Unit{Resync: true, Arrival: time.Now()}, ep: p.ep}) {
		case stopped:
			return errStopped
		case handedOver:
			continue
		}
		return nil
	}
}

// packetSize is pk's size as received: the RTP packet marshalled, or the
// RTCP bytes.
func packetSize(pk rtsp.Packet) int {
	if pk.RTP != nil {
		return pk.RTP.MarshalSize()
	}
	return len(pk.RTCP)
}
