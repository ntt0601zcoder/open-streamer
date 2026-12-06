package publish

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/stretchr/testify/require"
)

// srtPair connects a gosrt caller to an accepted listener conn on
// 127.0.0.1.
func srtPair(t *testing.T) (caller, server srt.Conn) {
	t.Helper()
	cfg := srt.DefaultConfig()
	ln, err := srt.Listen("srt", "127.0.0.1:0", cfg)
	require.NoError(t, err)
	t.Cleanup(ln.Close)
	ch := make(chan srt.Conn, 1)
	go func() {
		req, err := ln.Accept2()
		if err != nil {
			close(ch)
			return
		}
		c, err := req.Accept()
		if err != nil {
			close(ch)
			return
		}
		ch <- c
	}()
	caller, err = srt.Dial("srt", ln.Addr().String(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = caller.Close() })
	select {
	case server = <-ch:
		require.NotNil(t, server)
	case <-time.After(wait):
		t.Fatal("no connection accepted")
	}
	t.Cleanup(func() { _ = server.Close() })
	return caller, server
}

// srtWriter writes 1316-byte TS payloads (7 packets each, numbered on) to
// a caller. gosrt's Write fails at once when its write queue is full; the
// payload is then written again.
type srtWriter struct {
	c   srt.Conn
	mu  sync.Mutex
	pos int // payloads written
}

func (w *srtWriter) write(n int) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := 0; i < n; i++ {
		b := tsPayload(7 * w.pos)
		for {
			_, err := w.c.Write(b)
			if err == nil {
				break
			}
			if !errors.Is(err, io.EOF) {
				return err
			}
			time.Sleep(100 * time.Microsecond) // the write queue drains on gosrt's own goroutine
		}
		w.pos++
	}
	return nil
}

// pace writes one payload every d until the test ends.
func (w *srtWriter) pace(t *testing.T, d time.Duration) {
	t.Helper()
	done := make(chan struct{})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		tk := time.NewTicker(d)
		defer tk.Stop()
		for {
			select {
			case <-done:
				return
			case <-tk.C:
				if w.write(1) != nil {
					return
				}
			}
		}
	}()
	t.Cleanup(func() { close(done); <-ended })
}

type scanReport struct {
	end   scanEnd
	kept  int
	first uint32
}

func scanHook() (func(scanEnd, int, uint32), func() []scanReport) {
	var mu sync.Mutex
	var got []scanReport
	return func(e scanEnd, k int, first uint32) {
			mu.Lock()
			got = append(got, scanReport{e, k, first})
			mu.Unlock()
		}, func() []scanReport {
			mu.Lock()
			defer mu.Unlock()
			return append([]scanReport(nil), got...)
		}
}

// dataUnit returns the next unit that is not Resync, which must be TS.
func dataUnit(t *testing.T, p Publisher) Unit {
	t.Helper()
	u := next(t, p)
	require.False(t, u.Resync)
	require.NotNil(t, u.TS)
	require.Zero(t, len(u.TS)%tsPacketSize)
	require.Equal(t, byte(tsSync), u.TS[0])
	return u
}

func TestTSHandOverAfterDrop(t *testing.T) {
	caller, server := srtPair(t)
	w := &srtWriter{c: caller}
	hook, reports := scanHook()
	// A loaded host must not cut the read-ahead short: only the gap ends it.
	p := newTS(server, nil, tsOptions{scanStall: 500 * time.Millisecond, scanned: hook})
	t.Cleanup(func() { _ = p.Close() })
	r := NewRegistry(nil)
	t.Cleanup(r.Close)
	a, err := r.Attach("cam", false)
	require.NoError(t, err)
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	ha := takeNext(t, a)
	require.NoError(t, w.write(10))
	var lastA uint32
	for range 10 {
		lastA = dataUnit(t, ha).seq
	}
	a.Close()

	// 3 MB at once: the pump fills its channel and stops; gosrt queues 1024
	// payloads and drops the rest.
	require.NoError(t, w.write(3<<20/1316))
	waitReads(t, p, 10+PumpDepth+1)
	time.Sleep(time.Second) // the scenario: a pause, then more
	w.pace(t, 2*time.Millisecond)

	b, err := r.Attach("cam", false)
	require.NoError(t, err)
	hb := takeNext(t, b)
	require.True(t, next(t, hb).Resync)
	u := dataUnit(t, hb)
	got := reports()
	require.Len(t, got, 1)
	require.Equal(t, scanGap, got[0].end, "the read-ahead found gosrt's drop")
	require.Equal(t, got[0].first, u.seq, "the first data unit is the packet after the gap")
	require.Greater(t, u.seq, lastA+PumpDepth+1, "the queue and the unit in hand are gone")
	require.NotZero(t, p.Counters()["seq_gaps"])
	for range 50 {
		dataUnit(t, hb)
	}
}

func TestTSHandOverNoDrop(t *testing.T) {
	f := newFakeSRT()
	f.feed(0, 4+PumpDepth+1+50-1)
	hook, reports := scanHook()
	// A slow read is one of 20 ms; the publisher sends every 100 ms.
	p := newTS(f, nil, tsOptions{scanStall: 20 * time.Millisecond, scanned: hook})
	t.Cleanup(func() { _ = p.Close() })
	h := leaseTo(p, false)
	for i := range 4 {
		require.Equal(t, uint32(i), dataUnit(t, h).seq)
	}
	waitReads(t, p, 4+PumpDepth+1)
	require.Len(t, f.q, 50)

	var stopFeed atomic.Bool
	go func() {
		for s := 4 + PumpDepth + 1 + 50; !stopFeed.Load(); s++ {
			time.Sleep(100 * time.Millisecond)
			f.q <- newPacket(uint32(s), tsPayload(7*s))
		}
	}()
	t.Cleanup(func() { stopFeed.Store(true) })
	h2 := handOverTo(p)
	require.True(t, next(t, h2).Resync)
	first := uint32(4 + PumpDepth + 1) // the first packet gosrt queued while the pump waited
	for i := range 55 {
		u := dataUnit(t, h2)
		require.Equal(t, first+uint32(i), u.seq, "nothing lost after the first queued packet")
		require.Equal(t, 7*int(u.seq), tsNumber(t, u.TS))
		require.Len(t, u.TS, 7*tsPacketSize)
	}
	got := reports()
	require.Len(t, got, 1)
	require.Equal(t, scanStall, got[0].end)
	require.Equal(t, 51, got[0].kept)
	require.Zero(t, p.Counters()["seq_gaps"])
}

func TestTSHandOverScanStops(t *testing.T) {
	f := newFakeSRT()
	var gen atomic.Uint32
	f.empty = func() *fakePacket {
		time.Sleep(5 * time.Millisecond)
		s := gen.Add(1)
		return newPacket(s, tsPayload(7*int(s)))
	}
	const before = PumpDepth + 1
	gen.Store(before + 10 - 1)
	f.feed(0, before+10-1)
	hook, reports := scanHook()
	p := newTS(f, nil, tsOptions{scanned: hook})
	t.Cleanup(func() { _ = p.Close() })
	// The pump reads the first before packets at once, then the generator's.
	require.Eventually(t, func() bool { return reads(p) >= before }, wait, time.Millisecond)
	require.Eventually(t, func() bool { return len(f.q) == 10 }, wait, time.Millisecond)

	t0 := time.Now()
	h := handOverTo(p)
	require.True(t, next(t, h).Resync)
	for i := range 10 {
		require.Equal(t, uint32(before+i), dataUnit(t, h).seq)
	}
	require.Less(t, time.Since(t0), 20*time.Millisecond, "the 10 were not withheld")
	got := reports()
	require.Len(t, got, 1)
	require.Equal(t, scanStall, got[0].end, "the read that waited ended the read-ahead")
	require.Equal(t, 11, got[0].kept, "the 10, and the packet the slow read returned")
}

func TestTSHandOverNoDropLive(t *testing.T) {
	caller, server := srtPair(t)
	w := &srtWriter{c: caller}
	w.pace(t, 5*time.Millisecond) // about 2 Mb/s
	hook, reports := scanHook()
	p := newTS(server, nil, tsOptions{scanned: hook})
	t.Cleanup(func() { _ = p.Close() })
	r := NewRegistry(nil)
	t.Cleanup(r.Close)
	a, err := r.Attach("cam", false)
	require.NoError(t, err)
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	ha := takeNext(t, a)
	for range 20 {
		dataUnit(t, ha)
	}
	a.Close()
	time.Sleep(time.Second) // the scenario: parked 1 s, nothing dropped

	b, err := r.Attach("cam", false)
	require.NoError(t, err)
	t0 := time.Now()
	hb := takeNext(t, b)
	require.True(t, next(t, hb).Resync)
	u := dataUnit(t, hb)
	require.Less(t, time.Since(t0), 100*time.Millisecond, "not withheld until 1024 packets")
	prev := u.seq
	for range 100 {
		s := dataUnit(t, hb).seq
		require.Equal(t, prev+1, s, "no packet lost")
		prev = s
	}
	got := reports()
	require.Len(t, got, 1)
	require.Equal(t, scanStall, got[0].end)
	require.Zero(t, p.Counters()["seq_gaps"])
}

func TestTSGapNoResync(t *testing.T) {
	f := newFakeSRT()
	f.feed(0, 9)
	f.feed(11, 20)
	p := newTS(f, nil, tsOptions{})
	t.Cleanup(func() { _ = p.Close() })
	for _, want := range []uint32{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20} {
		u := next(t, p)
		require.False(t, u.Resync)
		require.Equal(t, want, u.seq)
	}
	require.Equal(t, map[string]uint64{"seq_gaps": 1}, p.Counters())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := p.Next(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}
