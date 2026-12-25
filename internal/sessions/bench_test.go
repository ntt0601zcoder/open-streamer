package sessions

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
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
			x := s.inferredOf(keys[i%n])
			if x == nil {
				b.Error("no session")
				return
			}
			x.Add(1500)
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

// benchWriter is a ResponseWriter that keeps nothing, so a benchmark
// measures the handler and not a recorder.
type benchWriter struct {
	h    http.Header
	code int
	n    int
}

func (w *benchWriter) Header() http.Header  { return w.h }
func (w *benchWriter) WriteHeader(code int) { w.code = code }
func (w *benchWriter) Write(p []byte) (int, error) {
	w.n += len(p)
	return len(p), nil
}

// segmentBody is what the bench packager answers every request with.
var segmentBody = bytes.Repeat([]byte("M"), 1316)

// segmentHandler is a bare packager: it writes one segment.
var segmentHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	_, _ = w.Write(segmentBody)
})

// segmentBench returns a service with an open hls session of one viewer
// and a segment request of it, with or without play_auth.
func segmentBench(tb testing.TB, playAuth bool) (*Service, *http.Request, *benchWriter) {
	tb.Helper()
	m := streamTable{"cam": {Stream: "cam", PlayAuth: playAuth}}
	s := New(Options{Lookup: m.lookup})
	s.Configure(Settings{Secret: secretA})
	q := ""
	if playAuth {
		text, err := token.Sign(secretA, token.Claims{Action: token.Play, Stream: "cam", Expires: time.Now().Add(time.Hour), ID: "v1"})
		if err != nil {
			tb.Fatal(err)
		}
		q = "?token=" + text
	}
	w := &benchWriter{h: http.Header{}}
	pl := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live/cam/hls/index.m3u8"+q, nil)
	pl.Header.Set("User-Agent", "Lavf/61.7.100")
	s.HTTP(&benchWriter{h: http.Header{}}, pl, Target{Served: "cam", Output: HLS, Playlist: true}, segmentHandler)
	if _, total := s.List(Filter{}); total != 1 {
		tb.Fatalf("%d sessions", total)
	}
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live/cam/hls/5.ts"+q, nil)
	r.Header.Set("User-Agent", "Lavf/61.7.100")
	return s, r, w
}

var segmentTarget = Target{Served: "cam", Output: HLS}

// TestHTTPSegmentAllocs pins R-SE16's zero allocations: a segment request
// of an open session of a stream without play_auth allocates nothing more
// than the bare handler.
func TestHTTPSegmentAllocs(t *testing.T) {
	s, r, w := segmentBench(t, false)
	bareAllocs := testing.AllocsPerRun(1000, func() { segmentHandler.ServeHTTP(w, r) })
	gated := testing.AllocsPerRun(1000, func() { s.HTTP(w, r, segmentTarget, segmentHandler) })
	assert.Zero(t, gated-bareAllocs)
	recs, _ := s.List(Filter{})
	assert.Greater(t, recs[0].Bytes, uint64(1000*len(segmentBody)))
	assert.Zero(t, s.unattributed.Load())
}

func BenchmarkHTTPBare(b *testing.B) {
	_, r, w := segmentBench(b, false)
	b.ReportAllocs()
	for b.Loop() {
		segmentHandler.ServeHTTP(w, r)
	}
}

// BenchmarkHTTPSegmentOpen is R-SE16's budget against BenchmarkHTTPBare:
// at most 1 µs and no allocation more.
func BenchmarkHTTPSegmentOpen(b *testing.B) {
	s, r, w := segmentBench(b, false)
	b.ReportAllocs()
	for b.Loop() {
		s.HTTP(w, r, segmentTarget, segmentHandler)
	}
}

// BenchmarkHTTPSegmentProtected is the same with play_auth: at most 5 µs
// more than BenchmarkHTTPBare.
func BenchmarkHTTPSegmentProtected(b *testing.B) {
	s, r, w := segmentBench(b, true)
	b.ReportAllocs()
	for b.Loop() {
		s.HTTP(w, r, segmentTarget, segmentHandler)
	}
	if w.code != 0 && w.code != http.StatusOK {
		b.Fatalf("status %d", w.code)
	}
}

// BenchmarkRewrite4K is R-SE16's rewrite budget: at most 20 µs for a 4 KiB
// playlist.
func BenchmarkRewrite4K(b *testing.B) {
	var pl bytes.Buffer
	pl.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:2\n#EXT-X-MAP:URI=\"init-0-1.mp4\"\n")
	for i := 0; pl.Len() < 4096-40; i++ {
		fmt.Fprintf(&pl, "#EXTINF:2.000,\n0-%d.m4s\n", 100000+i)
	}
	body := pl.Bytes()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	var dst []byte // reused, as the wrapper's pool reuses it
	for b.Loop() {
		var err error
		if dst, err = rewrite(dst, body, rtok, false); err != nil {
			b.Fatal(err)
		}
	}
}
