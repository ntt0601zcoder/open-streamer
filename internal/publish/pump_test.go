package publish

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/datarhei/gosrt/circular"
	"github.com/datarhei/gosrt/packet"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

const wait = 5 * time.Second

// --- RTMP ---

// rtmpPair connects an RTMP publisher to an accepted server conn over
// loopback TCP.
func rtmpPair(t *testing.T, path string) (*rtmp.PublishConn, *rtmp.ServerConn) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	return rtmpConnect(t, path, ln.Accept, func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", ln.Addr().String())
	})
}

// rtmpPipePair is rtmpPair over a net.Pipe, for a synctest bubble: the pipe
// holds no byte, so the publisher's write is blocked while the server does
// not read, and synctest.Wait sees it blocked (a socket's write it does not).
func rtmpPipePair(t *testing.T, path string) (*rtmp.PublishConn, *rtmp.ServerConn) {
	t.Helper()
	client, server := net.Pipe()
	q := &queuedConn{Conn: server, q: make(chan []byte, 64), closed: make(chan struct{})}
	go q.run()
	return rtmpConnect(t, path,
		func() (net.Conn, error) { return q, nil },
		func(context.Context) (net.Conn, error) { return client, nil })
}

// queuedConn queues its writes, and run makes them: in the RTMP exchange both
// ends write at once, which on a bare net.Pipe blocks both. Its reads are
// Conn's.
type queuedConn struct {
	net.Conn
	q      chan []byte
	once   sync.Once
	closed chan struct{}
}

func (c *queuedConn) run() {
	for {
		select {
		case b := <-c.q:
			if _, err := c.Conn.Write(b); err != nil {
				return
			}
		case <-c.closed:
			return
		}
	}
}

func (c *queuedConn) Write(b []byte) (int, error) {
	select {
	case c.q <- bytes.Clone(b):
		return len(b), nil
	case <-c.closed:
		return 0, net.ErrClosed
	}
}

func (c *queuedConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// rtmpConnect runs the server's exchange on the conn of accept and the
// publisher's on the conn of dial.
func rtmpConnect(t *testing.T, path string, accept func() (net.Conn, error), dial func(context.Context) (net.Conn, error)) (*rtmp.PublishConn, *rtmp.ServerConn) {
	t.Helper()
	type res struct {
		sc  *rtmp.ServerConn
		err error
	}
	ch := make(chan res, 1)
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	go func() {
		c, err := accept()
		if err != nil {
			ch <- res{nil, err}
			return
		}
		sc, err := rtmp.Accept(ctx, c, rtmp.Config{}, nil)
		ch <- res{sc, err}
	}()
	pc, err := rtmp.Publish(ctx, "rtmp://127.0.0.1/"+path, rtmp.Config{
		WriteTimeout: 30 * time.Second,
		Dial:         func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
	})
	require.NoError(t, err)
	r := <-ch
	require.NoError(t, r.err)
	t.Cleanup(func() { _ = pc.Close(); _ = r.sc.Close() })
	return pc, r.sc
}

func metaMsg() rtmp.Media {
	return rtmp.Media{Type: rtmp.MsgDataAMF0, Payload: []byte{0x02, 0x00, 0x0A, 'o', 'n', 'M', 'e', 't', 'a', 'D', 'a', 't', 'a', 0x05}}
}

func videoSeqMsg(v byte) rtmp.Media {
	return rtmp.Media{Type: rtmp.MsgVideo, Payload: []byte{0x17, 0x00, 0, 0, 0, 0x01, 0x64, 0x00, 0x1F, v}}
}

func audioSeqMsg() rtmp.Media {
	return rtmp.Media{Type: rtmp.MsgAudio, Payload: []byte{0xAF, 0x00, 0x12, 0x10}}
}

// frameMsg is video frame i: its number is in the payload.
func frameMsg(i int) rtmp.Media {
	b := make([]byte, 1024)
	copy(b, []byte{0x27, 0x01, 0, 0, 0})
	binary.BigEndian.PutUint32(b[5:], uint32(i))
	return rtmp.Media{Type: rtmp.MsgVideo, Timestamp: uint32(i * 40), Payload: b}
}

func frameNo(t *testing.T, u Unit) int {
	t.Helper()
	require.NotNil(t, u.RTMP, "unit %v", u)
	require.Equal(t, uint8(rtmp.MsgVideo), u.RTMP.Type)
	require.Len(t, u.RTMP.Payload, 1024)
	require.Equal(t, byte(0x01), u.RTMP.Payload[1])
	return int(binary.BigEndian.Uint32(u.RTMP.Payload[5:]))
}

// writeAll writes ms in a goroutine and reports how many completed.
func writeAll(t *testing.T, pc *rtmp.PublishConn, ms []rtmp.Media) *atomic.Int64 {
	t.Helper()
	var n atomic.Int64
	go func() {
		for _, m := range ms {
			if pc.WriteMedia(m) != nil {
				return
			}
			n.Add(1)
		}
	}()
	return &n
}

// frames is frames 1 to n.
func frames(n int) []rtmp.Media {
	var out []rtmp.Media
	for i := 1; i <= n; i++ {
		out = append(out, frameMsg(i))
	}
	return out
}

func next(t *testing.T, p Publisher) Unit {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	u, err := p.Next(ctx)
	require.NoError(t, err)
	return u
}

func reads(p Publisher) uint64 {
	switch c := underlying(p).(type) {
	case *rtmpPub:
		return c.reads.Load()
	case *tsPub:
		return c.reads.Load()
	case *rtpPub:
		return c.reads.Load()
	}
	panic("not a pump")
}

func underlying(p Publisher) Publisher {
	if h, ok := p.(*handle); ok {
		return h.underlying()
	}
	return p
}

// waitReads waits until the pump read n units, and then that it reads no
// more (its channel is full, or the transport has nothing). n is where the
// pump comes to rest, so the quiet window can miss a read too many on a slow
// host, and never report a false one.
func waitReads(t *testing.T, p Publisher, n uint64) {
	t.Helper()
	require.Eventually(t, func() bool { return reads(p) == n }, wait, time.Millisecond, "reads %d", reads(p))
	require.Never(t, func() bool { return reads(p) != n }, 100*time.Millisecond, 5*time.Millisecond)
}

// TestPumpBackpressure runs in a synctest bubble: synctest.Wait returns once
// every goroutine of the bubble is blocked, so what the test then sees is the
// pump and the writer at rest, however slowly they got there.
func TestPumpBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pc, sc := rtmpPipePair(t, "app/stream")
		const n = 600
		written := writeAll(t, pc, frames(n))
		p := NewRTMP(sc)
		t.Cleanup(func() { _ = p.Close() })

		synctest.Wait()
		require.EqualValues(t, PumpDepth+1, reads(p), "the pump reads what it can queue and one more")
		// The publisher's writes block, short of the end.
		w0 := written.Load()
		require.Less(t, w0, int64(n))
		// At rest, and not asleep: a second of the bubble's clock moves nothing.
		time.Sleep(time.Second)
		synctest.Wait()
		require.EqualValues(t, PumpDepth+1, reads(p))
		require.Equal(t, w0, written.Load())

		for i := 1; i <= n; i++ {
			require.Equal(t, i, frameNo(t, next(t, p)))
		}
		synctest.Wait()
		require.EqualValues(t, n, written.Load())
	})
}

// --- SRT fakes ---

// fakePacket is a gosrt data packet; with reuse, Decommission overwrites
// its payload, as gosrt's pool would reuse it.
type fakePacket struct {
	packet.Packet // nil: unused
	hdr           packet.PacketHeader
	data          []byte
	reuse         bool
}

func (p *fakePacket) Header() *packet.PacketHeader { return &p.hdr }
func (p *fakePacket) Data() []byte                 { return p.data }
func (p *fakePacket) Decommission() {
	if p.reuse {
		for i := range p.data {
			p.data[i] = 0xEE
		}
	}
}

func newPacket(seq uint32, data []byte) *fakePacket {
	p := &fakePacket{data: data}
	p.hdr.PacketSequenceNumber = circular.New(seq, packet.MAX_SEQUENCENUMBER)
	return p
}

// fakeSRT is an srt.Conn read with ReadPacket from a queue: a nil packet
// reads as io.EOF (an out-of-order packet gosrt skipped); a closed conn
// returns io.EOF every time. empty, when set, is called by a read that
// found the queue empty, and its packet returned.
type fakeSRT struct {
	srt.Conn // nil: unused
	q        chan *fakePacket
	closed   chan struct{}
	once     sync.Once
	empty    func() *fakePacket
}

func newFakeSRT() *fakeSRT {
	return &fakeSRT{q: make(chan *fakePacket, 4096), closed: make(chan struct{})}
}

func (f *fakeSRT) ReadPacket() (packet.Packet, error) {
	if f.empty != nil {
		select {
		case p := <-f.q:
			return f.ret(p)
		case <-f.closed:
			return nil, io.EOF
		default:
			return f.ret(f.empty())
		}
	}
	select {
	case p := <-f.q:
		return f.ret(p)
	case <-f.closed:
		return nil, io.EOF
	}
}

func (f *fakeSRT) ret(p *fakePacket) (packet.Packet, error) {
	if p == nil {
		return nil, io.EOF
	}
	return p, nil
}

func (f *fakeSRT) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

// tsStream is n TS packets: a sync byte, a 4-byte packet number and
// filler without sync bytes.
func tsStream(n int) []byte { return tsPackets(0, n) }

// tsPackets is the n TS packets numbered from first.
func tsPackets(first, n int) []byte {
	b := make([]byte, 0, n*tsPacketSize)
	for i := first; i < first+n; i++ {
		pk := make([]byte, tsPacketSize)
		pk[0] = tsSync
		binary.BigEndian.PutUint32(pk[1:], uint32(i))
		for j := 5; j < tsPacketSize; j++ {
			pk[j] = byte(j % 0x40)
		}
		b = append(b, pk...)
	}
	return b
}

// tsPayload is 7 TS packets numbered from first.
func tsPayload(first int) []byte { return tsPackets(first, 7) }

func tsNumber(t *testing.T, pk []byte) int {
	t.Helper()
	require.Equal(t, byte(tsSync), pk[0])
	return int(binary.BigEndian.Uint32(pk[1:]))
}

// feed queues packets seq from..to, each carrying 7 TS packets numbered
// 7*seq on.
func (f *fakeSRT) feed(from, to int) {
	for s := from; s <= to; s++ {
		f.q <- newPacket(uint32(s), tsPayload(7*s))
	}
}

func TestPumpTSWholePackets(t *testing.T) {
	stream := tsStream(2000)
	piece := func(off int) []byte { return bytes.Clone(stream[off:min(off+100, len(stream))]) }
	f := newFakeSRT()
	seq := uint32(0)
	const before = 15000 // 79 packets and 148 bytes of the 80th
	for off := 0; off < before; off += 100 {
		f.q <- newPacket(seq, piece(off))
		seq++
	}
	// A slow read is one of 20 ms; the publisher sends every 30 ms.
	p := newTS(f, nil, tsOptions{scanStall: 20 * time.Millisecond})
	t.Cleanup(func() { _ = p.Close() })

	var got []byte
	for len(got) < before/tsPacketSize*tsPacketSize {
		u := next(t, p)
		require.NotNil(t, u.TS)
		require.Zero(t, len(u.TS)%tsPacketSize)
		got = append(got, u.TS...)
	}
	require.Equal(t, stream[:len(got)], got)
	waitReads(t, p, uint64(seq))

	h := handOverTo(p)
	var stopFeed atomic.Bool
	t.Cleanup(func() { stopFeed.Store(true) })
	go func() {
		for off := before; off < len(stream) && !stopFeed.Load(); off += 100 {
			time.Sleep(30 * time.Millisecond) // a live publisher: the read-ahead stops at the first wait
			f.q <- newPacket(seq, piece(off))
			seq++
		}
	}()
	require.True(t, next(t, h).Resync)
	u := next(t, h)
	require.NotNil(t, u.TS)
	require.Zero(t, len(u.TS)%tsPacketSize)
	n := tsNumber(t, u.TS)
	require.GreaterOrEqual(t, n, 80, "the carried remainder was dropped")
	require.Equal(t, stream[n*tsPacketSize:n*tsPacketSize+len(u.TS)], u.TS, "starts on a packet boundary")
}

// handOverTo hands p to a new reader as Slot.Next does, after an earlier
// one.
func handOverTo(p pub) Publisher { return leaseTo(p, true) }

// leaseTo gives p to a reader as Slot.Next does.
func leaseTo(p pub, handOver bool) Publisher {
	l := &lease{stop: make(chan struct{})}
	p.attach(l, handOver)
	return &handle{pub: p, l: l}
}

// --- RTP fake ---

// fakeRecord is a RecordSource whose queue the test fills. It records the
// goroutine of every ReadPacket and DiscardQueued call.
type fakeRecord struct {
	q       chan rtsp.Packet
	end     chan error
	closed  chan struct{}
	once    sync.Once
	mu      sync.Mutex
	readers map[uint64]bool
	discGID []uint64
}

func newFakeRecord() *fakeRecord {
	return &fakeRecord{
		q: make(chan rtsp.Packet, 4096), end: make(chan error, 1), closed: make(chan struct{}),
		readers: map[uint64]bool{},
	}
}

func gid() uint64 {
	b := make([]byte, 64)
	b = b[:runtime.Stack(b, false)]
	f := strings.Fields(string(b))
	n, _ := strconv.ParseUint(f[1], 10, 64)
	return n
}

func (f *fakeRecord) ReadPacket(ctx context.Context) (rtsp.Packet, error) {
	f.mu.Lock()
	f.readers[gid()] = true
	f.mu.Unlock()
	select {
	case p := <-f.q:
		return p, nil
	default:
	}
	select {
	case p := <-f.q:
		return p, nil
	case err := <-f.end:
		return rtsp.Packet{}, err
	case <-ctx.Done():
		return rtsp.Packet{}, ctx.Err()
	case <-f.closed:
		return rtsp.Packet{}, errors.New("fake: closed")
	}
}

func (f *fakeRecord) DiscardQueued() int {
	f.mu.Lock()
	f.discGID = append(f.discGID, gid())
	f.mu.Unlock()
	n := 0
	for {
		select {
		case <-f.q:
			n++
		default:
			return n
		}
	}
}

func (f *fakeRecord) Close() { f.once.Do(func() { close(f.closed) }) }

func (f *fakeRecord) feed(from, to int) {
	for s := from; s <= to; s++ {
		f.q <- rtsp.Packet{RTP: &rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(s)}}}
	}
}

func rtpSeq(t *testing.T, u Unit) int {
	t.Helper()
	require.NotNil(t, u.RTP, "unit %v", u)
	return int(u.RTP.RTP.SequenceNumber)
}

func TestPumpEnd(t *testing.T) {
	t.Run("rtmp peer closes", func(t *testing.T) {
		pc, sc := rtmpPair(t, "app/stream")
		p := NewRTMP(sc)
		t.Cleanup(func() { _ = p.Close() })
		for _, m := range frames(5) {
			require.NoError(t, pc.WriteMedia(m))
		}
		require.NoError(t, pc.Close())
		<-p.Done()
		for i := 1; i <= 5; i++ {
			require.Equal(t, i, frameNo(t, next(t, p)))
		}
		_, err := p.Next(context.Background())
		require.ErrorIs(t, err, io.EOF)
		_, err = p.Next(context.Background())
		require.ErrorIs(t, err, io.EOF)
		require.Empty(t, p.Counters())
	})
	t.Run("read error as is", func(t *testing.T) {
		f := newFakeRecord()
		f.feed(1, 3)
		boom := errors.New("boom")
		f.end <- boom
		p := NewRTP(f)
		t.Cleanup(func() { _ = p.Close() })
		<-p.Done()
		for i := 1; i <= 3; i++ {
			require.Equal(t, i, rtpSeq(t, next(t, p)))
		}
		_, err := p.Next(context.Background())
		require.Equal(t, boom, err)
	})
	t.Run("srt skipped packet", func(t *testing.T) {
		f := newFakeSRT()
		f.q <- newPacket(0, tsPayload(0))
		f.q <- nil
		f.q <- newPacket(1, tsPayload(7))
		p := newTS(f, nil, tsOptions{})
		t.Cleanup(func() { _ = p.Close() })
		require.Equal(t, 0, tsNumber(t, next(t, p).TS))
		require.Equal(t, 7, tsNumber(t, next(t, p).TS))
		require.Zero(t, p.Counters()["seq_gaps"])
		select {
		case <-p.Done():
			t.Fatal("one io.EOF ended the pump")
		default:
		}
		for range eofLimit {
			f.q <- nil
		}
		<-p.Done()
		_, err := p.Next(context.Background())
		require.ErrorIs(t, err, io.EOF)
	})
	t.Run("srt payload copied", func(t *testing.T) {
		f := newFakeSRT()
		want := tsPayload(0)
		pk := newPacket(0, bytes.Clone(want))
		pk.reuse = true
		f.q <- pk
		p := newTS(f, nil, tsOptions{})
		t.Cleanup(func() { _ = p.Close() })
		require.Equal(t, want, next(t, p).TS)
	})
}

func TestPumpCloseUnblocks(t *testing.T) {
	f := newFakeRecord()
	p := NewRTP(f)
	errc := make(chan error, 1)
	go func() {
		_, err := p.Next(context.Background())
		errc <- err
	}()
	time.Sleep(10 * time.Millisecond) // let Next block; the result does not depend on it
	t0 := time.Now()
	require.NoError(t, p.Close())
	require.Less(t, time.Since(t0), 100*time.Millisecond)
	select {
	case err := <-errc:
		require.ErrorIs(t, err, ErrClosed)
	case <-time.After(wait):
		t.Fatal("Next did not return at Close")
	}
	require.NoError(t, p.Close(), "idempotent")

	// A TS pump whose transport's read never returns: Close still ends Next.
	s := newFakeSRT()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	s.empty = func() *fakePacket { <-release; return nil }
	ts := newTS(s, nil, tsOptions{})
	go func() {
		_, err := ts.Next(context.Background())
		errc <- err
	}()
	time.Sleep(10 * time.Millisecond)
	t0 = time.Now()
	require.NoError(t, ts.Close())
	require.Less(t, time.Since(t0), 100*time.Millisecond)
	select {
	case err := <-errc:
		require.ErrorIs(t, err, ErrClosed)
	case <-time.After(wait):
		t.Fatal("Next did not return at Close")
	}
}

func TestPumpCloseWhileFull(t *testing.T) {
	base := runtime.NumGoroutine()
	t.Run("rtmp", func(t *testing.T) {
		pc, sc := rtmpPair(t, "app/stream")
		writeAll(t, pc, frames(PumpDepth+50))
		p := NewRTMP(sc)
		waitReads(t, p, PumpDepth+1)
		require.NoError(t, p.Close())
		requireDone(t, p)
		_ = pc.Close()
	})
	t.Run("srt", func(t *testing.T) {
		f := newFakeSRT()
		f.feed(0, PumpDepth+50)
		p := newTS(f, nil, tsOptions{})
		waitReads(t, p, PumpDepth+1)
		require.NoError(t, p.Close())
		requireDone(t, p)
	})
	t.Run("rtsp", func(t *testing.T) {
		f := newFakeRecord()
		f.feed(0, PumpDepth+50)
		p := NewRTP(f)
		waitReads(t, p, PumpDepth+1)
		require.NoError(t, p.Close())
		requireDone(t, p)
	})
	// Polled here: require.Eventually runs its condition on goroutines of
	// its own.
	for deadline := time.Now().Add(wait); runtime.NumGoroutine() > base; {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<20)
			t.Fatalf("goroutines %d, baseline %d:\n%s", runtime.NumGoroutine(), base, buf[:runtime.Stack(buf, true)])
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func requireDone(t *testing.T, p Publisher) {
	t.Helper()
	select {
	case <-p.Done():
	case <-time.After(time.Second):
		t.Fatal("Done did not close within 1 s")
	}
}

func TestRTPHandOverResync(t *testing.T) {
	r := NewRegistry(nil)
	t.Cleanup(r.Close)
	f := newFakeRecord()
	f.feed(1, 10+PumpDepth+1+300)
	p := NewRTP(f)
	t.Cleanup(func() { _ = p.Close() })
	a, err := r.Attach("cam", false)
	require.NoError(t, err)
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	ha := takeNext(t, a)
	for i := 1; i <= 10; i++ {
		require.Equal(t, i, rtpSeq(t, next(t, ha)))
	}
	waitReads(t, p, 10+PumpDepth+1)
	require.Len(t, f.q, 300)
	a.Close()

	b, err := r.Attach("cam", false)
	require.NoError(t, err)
	hb := takeNext(t, b)
	require.True(t, next(t, hb).Resync)
	f.feed(5000, 5100)
	for i := 5000; i <= 5100; i++ {
		require.Equal(t, i, rtpSeq(t, next(t, hb)), "nothing read before the hand-over follows Resync")
	}
	require.Equal(t, uint64(300), hb.Counters()["discarded"])
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Len(t, f.discGID, 1)
	require.Len(t, f.readers, 1, "one pump goroutine reads")
	require.True(t, f.readers[f.discGID[0]], "DiscardQueued ran on the pump's goroutine")
}

func takeNext(t *testing.T, s *Slot) Publisher {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	p, err := s.Next(ctx)
	require.NoError(t, err)
	return p
}

func TestRTMPReplaysConfig(t *testing.T) {
	r := NewRegistry(nil)
	t.Cleanup(r.Close)
	pc, sc := rtmpPair(t, "app/stream")
	cfg := []rtmp.Media{metaMsg(), videoSeqMsg(1), audioSeqMsg()}
	writeAll(t, pc, append(append([]rtmp.Media{}, cfg...), frames(10+300)...))
	p := NewRTMP(sc)
	t.Cleanup(func() { _ = p.Close() })
	a, err := r.Attach("cam", false)
	require.NoError(t, err)
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	ha := takeNext(t, a)
	for range cfg {
		require.NotNil(t, next(t, ha).RTMP)
	}
	for i := 1; i <= 10; i++ {
		require.Equal(t, i, frameNo(t, next(t, ha)))
	}
	waitReads(t, p, 13+PumpDepth+1)
	a.Close()

	b, err := r.Attach("cam", false)
	require.NoError(t, err)
	hb := takeNext(t, b)
	for _, want := range cfg {
		u := next(t, hb)
		require.NotNil(t, u.RTMP)
		require.Equal(t, want.Type, u.RTMP.Type)
		require.Equal(t, want.Payload, u.RTMP.Payload)
	}
	for i := 11; i <= 310; i++ {
		require.Equal(t, i, frameNo(t, next(t, hb)))
	}
}

// TestRTMPReplayOldestConfig: a codec change queued during a park; the new
// reader gets the configuration of the oldest queued frame.
func TestRTMPReplayOldestConfig(t *testing.T) {
	r := NewRegistry(nil)
	t.Cleanup(r.Close)
	pc, sc := rtmpPair(t, "app/stream")
	ms := []rtmp.Media{videoSeqMsg(1), audioSeqMsg(), frameMsg(1), frameMsg(2), videoSeqMsg(2), frameMsg(3)}
	writeAll(t, pc, ms)
	p := NewRTMP(sc)
	t.Cleanup(func() { _ = p.Close() })
	a, err := r.Attach("cam", false)
	require.NoError(t, err)
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	ha := takeNext(t, a)
	for range 3 {
		next(t, ha)
	}
	waitReads(t, p, 6)
	a.Close()
	b, err := r.Attach("cam", false)
	require.NoError(t, err)
	hb := takeNext(t, b)
	want := []rtmp.Media{videoSeqMsg(1), audioSeqMsg(), frameMsg(2), videoSeqMsg(2), frameMsg(3)}
	for _, w := range want {
		u := next(t, hb)
		require.Equal(t, w.Payload, u.RTMP.Payload)
	}

	// A third reader, before B took anything more: the replay starts again
	// from the same configuration; nothing is lost.
	pc2, sc2 := rtmpPair(t, "app/stream2")
	writeAll(t, pc2, []rtmp.Media{videoSeqMsg(7), frameMsg(1), frameMsg(2)})
	p2 := NewRTMP(sc2)
	t.Cleanup(func() { _ = p2.Close() })
	c, err := r.Attach("cam2", false)
	require.NoError(t, err)
	require.NoError(t, r.Offer("cam2", p2, OfferInfo{}))
	hc := takeNext(t, c)
	next(t, hc)
	waitReads(t, p2, 3)
	c.Close()
	d, err := r.Attach("cam2", false)
	require.NoError(t, err)
	hd := takeNext(t, d)
	require.Equal(t, videoSeqMsg(7).Payload, next(t, hd).RTMP.Payload) // the replay's first unit
	d.Close()
	e, err := r.Attach("cam2", false)
	require.NoError(t, err)
	he := takeNext(t, e)
	require.Equal(t, videoSeqMsg(7).Payload, next(t, he).RTMP.Payload)
	require.Equal(t, 1, frameNo(t, next(t, he)))
	require.Equal(t, 2, frameNo(t, next(t, he)))
}

func TestNextCtx(t *testing.T) {
	f := newFakeRecord()
	f.feed(1, 1)
	p := NewRTP(f)
	t.Cleanup(func() { _ = p.Close() })
	waitReads(t, p, 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := p.Next(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, rtpSeq(t, next(t, p)), "nothing consumed")

	pc, sc := rtmpPair(t, "app/stream")
	writeAll(t, pc, frames(1))
	rp := NewRTMP(sc)
	t.Cleanup(func() { _ = rp.Close() })
	waitReads(t, rp, 1)
	_, err = rp.Next(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, frameNo(t, next(t, rp)))
}

func TestPublisherHidden(t *testing.T) {
	r := NewRegistry(nil)
	t.Cleanup(r.Close)
	_, sc := rtmpPair(t, "live/secret-key?token=sekrit")
	rp := NewRTMP(sc)
	f := newFakeSRT()
	tp := NewTS(f, &net.UDPAddr{IP: net.IPv4(10, 9, 8, 7), Port: 4321})
	require.Equal(t, "10.9.8.7:4321", tp.(*tsPub).Remote().String())
	xp := NewRTP(newFakeRecord())
	pubs := make([]Publisher, 0, 4)
	pubs = append(pubs, rp, tp, xp)
	for _, p := range pubs {
		t.Cleanup(func() { _ = p.Close() })
	}
	a, err := r.Attach("secret-key", false)
	require.NoError(t, err)
	require.NoError(t, r.Offer("secret-key", rp, OfferInfo{}))
	pubs = append(pubs, takeNext(t, a))

	units := []Unit{
		{RTMP: &rtmp.Media{Type: rtmp.MsgDataAMF0, Payload: []byte("secret-key")}},
		{TS: []byte("secret-key")},
		{RTP: &rtsp.Packet{RTCP: []byte("secret-key")}},
		{Resync: true},
		{},
	}
	show := func(v any) []string {
		var buf bytes.Buffer
		slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "v", v)
		j, err := json.Marshal(v)
		require.NoError(t, err)
		return []string{fmt.Sprintf("%v", v), fmt.Sprintf("%+v", v), fmt.Sprintf("%#v", v), fmt.Sprintf("%s", v), buf.String(), string(j)}
	}
	for _, p := range pubs {
		for _, s := range show(p) {
			require.Contains(t, s, "publish."+p.Protocol())
			for _, bad := range []string{"secret", "sekrit", "10.9.8.7", "4321"} {
				require.NotContains(t, s, bad)
			}
		}
	}
	for _, u := range units {
		for _, s := range show(u) {
			require.Contains(t, s, "publish.Unit(")
			require.NotContains(t, s, "secret")
		}
	}
	require.Contains(t, units[1].String(), "srt")
	require.Contains(t, units[2].String(), "rtsp")
	require.Contains(t, units[3].String(), "resync")
}

func TestSequenceHeaders(t *testing.T) {
	require.True(t, videoSequenceStart(videoSeqMsg(1).Payload))
	require.False(t, videoSequenceStart(frameMsg(1).Payload))
	require.False(t, videoSequenceStart([]byte{0x17}))
	require.False(t, videoSequenceStart([]byte{0x57, 0x00})) // a command frame
	// Enhanced RTMP: SequenceStart and CodedFrames of hvc1.
	require.True(t, videoSequenceStart([]byte{0x90, 'h', 'v', 'c', '1', 1, 2}))
	require.False(t, videoSequenceStart([]byte{0x91, 'h', 'v', 'c', '1', 0, 0, 0, 1}))
	// AV1 is not an input codec: an av01 SequenceStart is no configuration
	// to replay, as before av01 was parsed.
	require.False(t, videoSequenceStart([]byte{0x90, 'a', 'v', '0', '1', 0x81, 0, 0x0C, 0}))
	require.True(t, audioSequenceStart(audioSeqMsg().Payload))
	require.False(t, audioSequenceStart([]byte{0xAF, 0x01, 0}))
	require.False(t, audioSequenceStart([]byte{0x2F, 0x00}))
}

// TestRTMPMetadataOnly: only onMetaData is configuration; an onCuePoint
// read later is not replayed in its place.
func TestRTMPMetadataOnly(t *testing.T) {
	r := NewRegistry(nil)
	t.Cleanup(r.Close)
	pc, sc := rtmpPair(t, "app/stream")
	cue := rtmp.Media{Type: rtmp.MsgDataAMF0, Payload: []byte{0x02, 0x00, 0x0A, 'o', 'n', 'C', 'u', 'e', 'P', 'o', 'i', 'n', 't', 0x05}}
	writeAll(t, pc, []rtmp.Media{metaMsg(), videoSeqMsg(1), audioSeqMsg(), cue, frameMsg(1), frameMsg(2)})
	p := NewRTMP(sc)
	t.Cleanup(func() { _ = p.Close() })
	a, err := r.Attach("cam", false)
	require.NoError(t, err)
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	ha := takeNext(t, a)
	for range 5 {
		next(t, ha)
	}
	waitReads(t, p, 6)
	a.Close()
	b, err := r.Attach("cam", false)
	require.NoError(t, err)
	hb := takeNext(t, b)
	for _, w := range []rtmp.Media{metaMsg(), videoSeqMsg(1), audioSeqMsg(), frameMsg(2)} {
		require.Equal(t, w.Payload, next(t, hb).RTMP.Payload)
	}
}

// TestRTMPOverlappingReaders pins "RTMP loses nothing": readers re-park the
// publisher in a loop, each closed at a random moment without waiting for
// its goroutine, which may be inside Next. Every frame is delivered exactly
// once, and in order within each reader.
func TestRTMPOverlappingReaders(t *testing.T) {
	r := NewRegistry(nil)
	t.Cleanup(r.Close)
	pc, sc := rtmpPair(t, "app/stream")
	const n = 3000
	writeAll(t, pc, append([]rtmp.Media{videoSeqMsg(1)}, frames(n)...))
	p := NewRTMP(sc)
	t.Cleanup(func() { _ = p.Close() })
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	var mu sync.Mutex
	seen := map[int]int{}
	count := 0
	var wg sync.WaitGroup
	readers := 0
	for deadline := time.Now().Add(60 * time.Second); ; readers++ {
		mu.Lock()
		c := count
		mu.Unlock()
		// A lost frame stops the count short of n: the deadline then ends the
		// loop, and the check below names the frame. A pause without progress
		// proves no loss: a loaded host makes one too.
		if c >= n || time.Now().After(deadline) {
			break
		}
		s, err := r.Attach("cam", false)
		require.NoError(t, err)
		h := takeNext(t, s)
		wg.Add(1)
		go func() {
			defer wg.Done()
			last := 0
			for {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				u, err := h.Next(ctx)
				cancel()
				if err != nil {
					return
				}
				if u.RTMP.Type != rtmp.MsgVideo || len(u.RTMP.Payload) != 1024 {
					continue // the replayed configuration
				}
				f := int(binary.BigEndian.Uint32(u.RTMP.Payload[5:]))
				mu.Lock()
				seen[f]++
				count++
				mu.Unlock()
				if f <= last {
					t.Errorf("reader order: %d after %d", f, last)
				}
				last = f
			}
		}()
		time.Sleep(time.Duration(rand.IntN(1500)) * time.Microsecond)
		s.Close() // no wait for the reader goroutine
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	for i := 1; i <= n; i++ {
		require.Equal(t, 1, seen[i], "frame %d delivered %d times", i, seen[i])
	}
	t.Logf("%d readers", readers)
}

// CountBytes hands the counter what a publisher read before it was set,
// then every read, on each protocol (final wave I2).
func TestCountBytes(t *testing.T) {
	counter := func() (func(int), *atomic.Int64) {
		var n atomic.Int64
		return func(k int) { n.Add(int64(k)) }, &n
	}
	t.Run("rtmp", func(t *testing.T) {
		pc, sc := rtmpPair(t, "app/stream")
		p := NewRTMP(sc)
		t.Cleanup(func() { _ = p.Close() })
		require.NoError(t, pc.WriteMedia(frameMsg(1)))
		waitReads(t, p, 1)
		add, n := counter()
		CountBytes(p, add)
		require.EqualValues(t, 1024, n.Load(), "what it read before")
		require.NoError(t, pc.WriteMedia(frameMsg(2)))
		require.Eventually(t, func() bool { return n.Load() == 2048 }, wait, time.Millisecond)
	})
	t.Run("srt", func(t *testing.T) {
		f := newFakeSRT()
		f.feed(0, 2)
		p := newTS(f, nil, tsOptions{})
		t.Cleanup(func() { _ = p.Close() })
		for range 3 {
			next(t, p)
		}
		add, n := counter()
		CountBytes(handOverTo(p), add) // through a reader's handle
		require.EqualValues(t, 3*7*tsPacketSize, n.Load())
		f.feed(3, 3)
		require.Eventually(t, func() bool { return n.Load() == 4*7*tsPacketSize }, wait, time.Millisecond)
	})
	t.Run("rtsp", func(t *testing.T) {
		f := newFakeRecord()
		f.feed(1, 3)
		p := NewRTP(f)
		t.Cleanup(func() { _ = p.Close() })
		waitReads(t, p, 3)
		add, n := counter()
		CountBytes(p, add)
		require.EqualValues(t, 3*12, n.Load(), "an RTP header each")
		f.q <- rtsp.Packet{RTCP: make([]byte, 28)}
		require.Eventually(t, func() bool { return n.Load() == 3*12+28 }, wait, time.Millisecond)
	})
	t.Run("not this package's", func(t *testing.T) {
		CountBytes(nil, func(int) { t.Error("counted") })
		f := newFakeRecord()
		p := NewRTP(f)
		t.Cleanup(func() { _ = p.Close() })
		CountBytes(p, nil) // counts nothing, panics nowhere
		f.feed(1, 1)
		waitReads(t, p, 1)
	})
}
