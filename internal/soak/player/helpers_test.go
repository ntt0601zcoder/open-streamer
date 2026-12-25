package player

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

// wait bounds what a test waits for on a loaded host.
const wait = 30 * time.Second

const (
	videoPID = 256
	audioPID = 257
	frame    = 3600 // 25 fps, in 90 kHz ticks
)

// tsOut writes a transport stream with a video PID, which carries the PCR,
// and an audio PID.
type tsOut struct {
	t   *testing.T
	buf bytes.Buffer
	w   *mpegts.Writer
}

func newTSOut(t *testing.T) *tsOut {
	t.Helper()
	o := &tsOut{t: t}
	o.w = mpegts.NewWriter(&o.buf)
	require.NoError(t, o.w.SetProgram(mpegts.PMT{PCRPID: videoPID, Streams: []mpegts.Stream{{PID: videoPID, Type: 0x1b}, {PID: audioPID, Type: 0x0f}}}))
	require.NoError(t, o.w.WriteTables())
	return o
}

// frames writes n pictures from start on, each with a packet of sound, the
// first with a discontinuity_indicator when disc is set.
func (o *tsOut) frames(start int64, n int, disc bool) *tsOut {
	o.t.Helper()
	for i := range int64(n) {
		at := start + i*frame
		require.NoError(o.t, o.w.WritePES(videoPID, make([]byte, 400), mpegts.PESOptions{
			PTS: at, PCR: at - 9000, Video: true, Discontinuity: disc && i == 0,
		}))
		require.NoError(o.t, o.w.WritePES(audioPID, make([]byte, 100), mpegts.PESOptions{PTS: at, PCR: -1, Discontinuity: disc && i == 0}))
	}
	return o
}

// drop removes the k-th payload packet of a PID, counted from the start.
func drop(t *testing.T, body []byte, pid uint16, k int) []byte {
	t.Helper()
	for off := 0; off < len(body); off += mpegts.PacketSize {
		p := body[off : off+mpegts.PacketSize]
		if uint16(p[1]&0x1f)<<8|uint16(p[2]) != pid || p[3]&0x10 == 0 {
			continue
		}
		if k--; k < 0 {
			return slices.Delete(slices.Clone(body), off, off+mpegts.PacketSize)
		}
	}
	t.Fatalf("PID %d has no such packet", pid)
	return nil
}

// running is a player at work, with every Progress it reported.
type running struct {
	t *testing.T
	p Player

	mu   sync.Mutex
	seen []soak.Progress
	stop func()
}

// start runs the player of a target until the test ends, with a report every
// 20 ms unless the target says otherwise.
func start(t *testing.T, target Target) *running {
	t.Helper()
	if target.Row == "" {
		target.Row = "out-test"
	}
	if target.Every == 0 {
		target.Every = 20 * time.Millisecond
	}
	p, err := New(target)
	require.NoError(t, err)
	r := &running{t: t, p: p}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- p.Run(ctx, func(p soak.Progress) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.seen = append(r.seen, p)
		})
	}()
	var once sync.Once
	r.stop = func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(wait):
				t.Error("Run did not return after its context")
			}
		})
	}
	t.Cleanup(r.stop)
	return r
}

func (r *running) all() []soak.Progress {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seen)
}

// until waits for the first Progress that ok accepts.
func (r *running) until(what string, ok func(soak.Progress) bool) soak.Progress {
	r.t.Helper()
	var out soak.Progress
	require.Eventually(r.t, func() bool {
		all := r.all()
		i := slices.IndexFunc(all, ok)
		if i >= 0 {
			out = all[i]
		}
		return i >= 0
	}, wait, 5*time.Millisecond, what)
	return out
}

func units(n uint64) func(soak.Progress) bool {
	return func(p soak.Progress) bool { return p.Units >= n }
}

// tsServer serves body once: its first head bytes, and the rest once rest is
// closed. It then keeps the connection open, and later ones silent.
func tsServer(t *testing.T, body []byte, head int, rest <-chan struct{}) string {
	t.Helper()
	var mu sync.Mutex
	served := false
	return serve(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		first := !served
		served = true
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		if first {
			_, _ = w.Write(body[:head])
			w.(http.Flusher).Flush()
			select {
			case <-rest:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write(body[head:])
		}
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}) + "/live/s/stream.ts"
}

// playTS plays a body over HTTP-TS and returns the Progress after its first
// picture and the one after all of it.
func playTS(t *testing.T, body []byte) (first, last soak.Progress) {
	t.Helper()
	rest := make(chan struct{})
	r := start(t, Target{URL: tsServer(t, body, 5*mpegts.PacketSize, rest)})
	first = r.until("the first picture", units(1))
	close(rest)
	last = r.until("all of the body", func(p soak.Progress) bool { return p.Bytes >= uint64(len(body)) })
	last = r.until("a report after it", func(p soak.Progress) bool { return p.At.After(last.At) })
	require.Zero(t, last.Errors, last.Err)
	return first, last
}

// serve starts a server that ends with the test, cutting its connections.
func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	return srv.URL
}

// files is a server of bodies by path, which a test may change; a path it
// lacks is 404.
type files struct {
	mu   sync.Mutex
	body map[string][]byte
	seen []string // "path user-agent"
}

func newFiles() *files { return &files{body: map[string][]byte{}} }

func (f *files) set(path string, b []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.body[path] = b
}

func (f *files) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	b, ok := f.body[r.URL.Path]
	f.seen = append(f.seen, r.URL.Path+" "+r.UserAgent())
	f.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(b)
}

// forget drops the requests seen so far.
func (f *files) forget() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = nil
}

// agents returns the User-Agents that asked, sorted, each once.
func (f *files) agents() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.seen))
	for _, s := range f.seen {
		_, agent, _ := strings.Cut(s, " ")
		out = append(out, agent)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// assertPoll plays path and holds the wait between its polls to want. The
// host may stretch any of them, so the shortest of several counts.
func assertPoll(t *testing.T, f *files, path string, want time.Duration) {
	t.Helper()
	const polls = 6
	asked := make(chan time.Time, polls)
	r := start(t, Target{URL: serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == path {
			select {
			case asked <- time.Now():
			default:
			}
		}
		f.ServeHTTP(w, r)
	}) + path})
	next := func() (at time.Time) {
		t.Helper()
		select {
		case at = <-asked:
		case <-time.After(wait):
			t.Fatal("the player polls no more")
		}
		return at
	}
	last, shortest := next(), wait
	for range polls - 1 {
		at := next()
		last, shortest = at, min(shortest, at.Sub(last))
	}
	assert.Greater(t, shortest, want/2)
	assert.Less(t, shortest, want*9/5)
	r.stop()
	all := r.all()
	assert.Zero(t, all[len(all)-1].Errors)
}
