package sessions

import (
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

// BenchmarkSessionAdd is a connection output's per-write path: one
// session per goroutine, as one writer per session is the real case
// (R-SE16: at most 10 ns/op at -cpu 8, no allocation).
func BenchmarkSessionAdd(b *testing.B) {
	s := New(Options{})
	var n atomic.Int64
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		g := grant(RTMP)
		g.Remote = netip.AddrPortFrom(g.Remote.Addr(), uint16(n.Add(1)))
		x := s.Open(g, Detail{}, nil)
		for pb.Next() {
			x.Add(1316)
		}
	})
}

// BenchmarkTouch is an HLS or DASH request of an open session, over
// 10 000 inferred sessions (R-SE16: no allocation).
func BenchmarkTouch(b *testing.B) {
	s := New(Options{})
	const n = 10_000
	keys := make([]httpKey, n)
	g := grant(HLS)
	g.Remote = netip.AddrPortFrom(g.Remote.Addr(), 0)
	for i := range keys {
		keys[i] = httpKey{v: s.viewerOf("cam", false, g.Remote.Addr(), ua(i), tag{}), out: HLS}
		s.openInferred(keys[i], g)
	}
	var next atomic.Int64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := int(next.Add(7919))
		for pb.Next() {
			if !s.touch(keys[i%n], 1500) {
				b.Error("no session")
				return
			}
			i++
		}
	})
}

// BenchmarkSweep is one sweep of 100 000 sessions that ends none
// (R-SE16: at most 20 ms/op).
func BenchmarkSweep(b *testing.B) {
	s := New(Options{})
	for i := range MaxSessions {
		g := ipGrant(Outputs[i%numOutputs], i)
		if i%2 == 0 {
			g.Remote = netip.AddrPortFrom(g.Remote.Addr(), 0)
			s.openInferred(httpKey{v: viewer{uint64(i), uint64(i)}, out: HLS}, g)
			continue
		}
		s.Open(g, Detail{}, nil)
	}
	now := time.Now()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		s.Sweep(now)
	}
	b.StopTimer()
	if _, total := s.List(Filter{Limit: 1}); total != MaxSessions {
		b.Fatalf("the sweep ended sessions: %d left", total)
	}
}
