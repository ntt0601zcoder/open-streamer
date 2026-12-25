package dvr

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
)

func allowAll(string, string) bool { return true }

// ledger is what a test fed a recording: every part's and every init's bytes by the name the handler serves them
// under. It numbers parts per track, recording-wide, and periods per (session, epoch), as the writer does.
type ledger struct {
	n      map[int]uint64
	period uint32
	files  map[string][]byte
}

func newLedger() *ledger { return &ledger{n: map[int]uint64{}, files: map[string][]byte{}} }

// session starts a session of one epoch: a new period, whose inits are ep's.
func (lg *ledger) session(ep live.EpochInfo, first bool) {
	if !first {
		lg.period++
	}
	for _, et := range ep.Tracks {
		lg.files[live.InitName(et.Track, lg.period)] = et.Init
	}
}

// feed sends n segments of 2 s as the package's feed does and notes their parts.
func (lg *ledger) feed(clk *fakeClock, f *Feed, s *src, n int) {
	for range n {
		g := s.next(2 * sec)
		for _, p := range g.Parts {
			lg.files[strconv.Itoa(p.Track)+"-"+itoa(lg.n[p.Track])+".m4s"] = p.Data
			lg.n[p.Track]++
		}
		clk.Set(s.end())
		f.Segment(g, s.ep)
		settle(f.rec)
	}
}

// served records a library with two sessions and an ABR session for the handler tests, 5 segments of 2 s each.
type served struct {
	l   *Library
	h   *handler
	clk *fakeClock
	rec *recording
	lg  *ledger
	dir string
}

func newServed(t *testing.T, opt Options) *served {
	t.Helper()
	sv := &served{clk: newClock(t0), lg: newLedger(), dir: t.TempDir()}
	opt.Dir, opt.Now = sv.dir, sv.clk.Now
	sv.l = openLib(t, opt)
	sv.h = newHandler(sv.l, allowAll, 10*time.Second).(*handler)
	r, err := sv.l.Recorder("cam")
	require.NoError(t, err)
	sv.rec = r.rec

	ep := epoch(1, 0, t0, vid(0), aud(1))
	sv.lg.session(ep, true)
	f := r.Begin(twoSec, day)
	s := newSrc(ep)
	sv.lg.feed(sv.clk, f, s, 5)
	f.Close(StopStreamRestarted)

	ep = epoch(2, 0, s.end().Add(30*time.Second), vid(0), aud(1))
	sv.lg.session(ep, false)
	f = r.Begin(twoSec, day)
	s = newSrc(ep)
	sv.lg.feed(sv.clk, f, s, 5)
	f.Close(StopStreamRestarted)

	ep = epoch(3, 0, s.end(), vid(0), vid(1), vid(2), aud(3))
	sv.lg.session(ep, false)
	f = r.Begin(Session{Target: 2 * sec, ABR: true}, day)
	s = newSrc(ep)
	sv.lg.feed(sv.clk, f, s, 5)
	drain(t, sv.rec)
	return sv
}

// do serves one request; target is a path with its query.
func do(h http.Handler, method, target string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(context.Background(), method, target, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// ok serves a GET and requires a 200.
func ok(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	w := do(h, http.MethodGet, target)
	require.Equal(t, http.StatusOK, w.Code, "%s: %s", target, w.Body.String())
	return w
}

// resolveRef resolves a URI of a playlist served at base.
func resolveRef(t *testing.T, base, ref string) string {
	t.Helper()
	b, err := url.Parse(base)
	require.NoError(t, err)
	r, err := url.Parse(ref)
	require.NoError(t, err)
	return b.ResolveReference(r).RequestURI()
}

// fetchMedia requires target to answer 200 with the bytes the ledger holds for its file and the given type.
func (sv *served) fetchMedia(t *testing.T, target, ctype string) {
	t.Helper()
	w := ok(t, sv.h, target)
	u, err := url.Parse(target)
	require.NoError(t, err)
	want, found := sv.lg.files[filepath.Base(u.Path)]
	require.True(t, found, target)
	assert.Equal(t, want, w.Body.Bytes(), target)
	assert.Equal(t, ctype, w.Header().Get("Content-Type"), target)
}

func TestEveryListedURLServes(t *testing.T) {
	sv := newServed(t, Options{})
	newest := sv.clk.Now()
	w := do(sv.h, http.MethodGet, "/dvr/cam/index.m3u8?from="+strconv.FormatInt(t0.Unix(), 10))
	require.Equal(t, http.StatusFound, w.Code)
	rangeQuery := strings.TrimPrefix(w.Header().Get("Location"), "/dvr/cam/index.m3u8?")
	for _, query := range []string{"", "window=600", rangeQuery} {
		media := map[string]string{}
		master := "/dvr/cam/index.m3u8"
		if query != "" {
			master += "?" + query
		}
		mw := ok(t, sv.h, master)
		assert.Equal(t, "application/vnd.apple.mpegurl", mw.Header().Get("Content-Type"))
		m := parseMaster(t, mw.Body.Bytes())
		var playlists []string
		for _, v := range m.Variants {
			playlists = append(playlists, resolveRef(t, master, v.URI))
		}
		for _, r := range m.Renditions {
			playlists = append(playlists, resolveRef(t, master, r.URI))
		}
		require.Len(t, playlists, 4, query)
		for _, p := range playlists {
			pl := parseMedia(t, ok(t, sv.h, p).Body.Bytes())
			assert.Equal(t, query == rangeQuery, pl.Ended, p)
			for _, e := range pl.Segments {
				if e.Map != "" {
					media[resolveRef(t, p, e.Map)] = typeInit
				}
				if !e.Gap {
					media[resolveRef(t, p, e.URI)] = typeM4S
				}
			}
		}
		mpd := "/dvr/cam/index.mpd"
		if query != "" {
			mpd += "?" + query
		}
		dw := ok(t, sv.h, mpd)
		assert.Equal(t, "application/dash+xml", dw.Header().Get("Content-Type"))
		md := parseMPD(t, dw.Body.Bytes())
		assert.Equal(t, map[bool]string{true: "static", false: "dynamic"}[query == rangeQuery], md.Type)
		require.Len(t, md.Periods, 3)
		for _, per := range md.Periods {
			for _, r := range reps(per) {
				media[resolveRef(t, mpd, r.tpl.Initialization)] = typeInit
				for i := range r.tpl.Timeline.Resolve() {
					n := strconv.FormatUint(*r.tpl.StartNumber+uint64(i), 10)
					media[resolveRef(t, mpd, strings.ReplaceAll(r.tpl.Media, "$Number$", n))] = typeM4S
				}
			}
		}
		assert.Len(t, media, 15+15+5+5+2+2+4, query) // the parts of tracks 0 to 3, and the inits of 3 periods
		for target, ctype := range media {
			sv.fetchMedia(t, target, ctype)
		}
	}
	assert.Equal(t, newest, sv.clk.Now())

	// HEAD and a Range request.
	part := sv.lg.files["0-3.m4s"]
	w = do(sv.h, http.MethodHead, "/dvr/cam/0-3.m4s")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, strconv.Itoa(len(part)), w.Header().Get("Content-Length"))
	assert.Empty(t, w.Body.Bytes())
	w = do(sv.h, http.MethodGet, "/dvr/cam/0-3.m4s", "Range", "bytes=10-19")
	assert.Equal(t, http.StatusPartialContent, w.Code)
	assert.Equal(t, part[10:20], w.Body.Bytes())
	assert.Equal(t, "bytes 10-19/"+strconv.Itoa(len(part)), w.Header().Get("Content-Range"))
	w = do(sv.h, http.MethodGet, "/dvr/cam/index.m3u8", "Range", "bytes=0-6")
	assert.Equal(t, http.StatusPartialContent, w.Code)
	assert.Equal(t, "#EXTM3U", w.Body.String())
	w = do(sv.h, http.MethodHead, "/dvr/cam/index.mpd")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, w.Body.Bytes())
}

func TestRangeRedirects(t *testing.T) {
	sv := newServed(t, Options{})
	from := strconv.FormatInt(t0.Unix(), 10)
	newest := sv.clk.Now()
	d := int64(newest.Sub(time.Unix(t0.Unix(), 0)) / time.Second)
	dur := strconv.FormatInt(d, 10)
	firsts := map[string][]byte{}
	for _, file := range []string{"index.m3u8", "v0.m3u8", "index.mpd"} {
		for _, q := range []string{"from=" + from, "from=" + from + "&dur=" + strconv.FormatInt(d+60, 10)} {
			w := do(sv.h, http.MethodGet, "/dvr/cam/"+file+"?"+q)
			require.Equal(t, http.StatusFound, w.Code, q)
			loc := w.Header().Get("Location")
			assert.Equal(t, "/dvr/cam/"+file+"?from="+from+"&dur="+dur, loc)
			assert.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
			firsts[loc] = ok(t, sv.h, loc).Body.Bytes()
		}
	}
	assert.Len(t, firsts, 3)

	// More is recorded: the same request redirects to a larger dur; the first Location reads the same.
	f := sv.rec.begin(twoSec, day)
	sv.lg.feed(sv.clk, f, newSrc(epoch(4, 0, sv.clk.Now(), vid(0), aud(1))), 5)
	drain(t, sv.rec)
	for _, file := range []string{"index.m3u8", "v0.m3u8", "index.mpd"} {
		w := do(sv.h, http.MethodGet, "/dvr/cam/"+file+"?from="+from)
		require.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/dvr/cam/"+file+"?from="+from+"&dur="+strconv.FormatInt(d+10, 10), w.Header().Get("Location"))
	}
	for loc, body := range firsts {
		assert.Equal(t, string(body), ok(t, sv.h, loc).Body.String(), loc)
	}

	// Every other key is kept, in order, as it was written.
	d += 10
	dur = strconv.FormatInt(d, 10)
	for _, c := range []struct{ in, out string }{
		{"token=abc&from=" + from + "&x=1", "token=abc&from=" + from + "&x=1&dur=" + dur},
		{"from=" + from + "&dur=21600&token=abc", "from=" + from + "&dur=" + dur + "&token=abc"},
		{"token=a%2Bb%20c+d&from=" + from + "&e=%E2%9C%93", "token=a%2Bb%20c+d&from=" + from + "&e=%E2%9C%93&dur=" + dur},
		{"fr%6Fm=" + from + "&t=1", "from=" + from + "&t=1&dur=" + dur},
	} {
		w := do(sv.h, http.MethodGet, "/dvr/cam/index.m3u8?"+c.in)
		require.Equal(t, http.StatusFound, w.Code, c.in)
		assert.Equal(t, "/dvr/cam/index.m3u8?"+c.out, w.Header().Get("Location"), c.in)
	}
	// A range of under 1 s, or before anything recorded ends in it: 404.
	w := do(sv.h, http.MethodGet, "/dvr/cam/index.m3u8?from="+strconv.FormatInt(sv.clk.Now().Unix(), 10))
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestRedirectURL(t *testing.T) {
	r := Request{From: time.Unix(100, 0), Dur: 30 * time.Second}
	for _, c := range []struct{ in, out string }{
		{"/dvr/s/index.m3u8", "/dvr/s/index.m3u8?from=100&dur=30"},
		{"/dvr/s/index.m3u8?&&a=1", "/dvr/s/index.m3u8?a=1&from=100&dur=30"},
		{"/dvr/s/index.m3u8?dur=5&from=1", "/dvr/s/index.m3u8?dur=30&from=100"},
		{"/dvr/s/index.m3u8?%zz=1&from=1", "/dvr/s/index.m3u8?%zz=1&from=100&dur=30"},
	} {
		u, err := url.Parse(c.in)
		require.NoError(t, err)
		assert.Equal(t, c.out, redirectURL(u, r), c.in)
	}
}

func TestHandlerStatuses(t *testing.T) {
	sv := newServed(t, Options{})
	for _, c := range []struct {
		target string
		code   int
	}{
		{"/dvr/cam/index.m3u8?delay=abc", http.StatusBadRequest},
		{"/dvr/cam/index.mpd?from=1&window=60", http.StatusBadRequest},
		{"/dvr/cam/v0.m3u8?dur=60", http.StatusBadRequest},
		{"/dvr/other/index.m3u8", http.StatusNotFound},
		{"/dvr/cam/index.m3u8?delay=31536000", http.StatusNotFound}, // nothing listed
		{"/dvr/cam/v9.m3u8", http.StatusNotFound},                   // a rendition with no part
		{"/dvr/cam/index.m3u8?from=1&dur=60", http.StatusNotFound},  // a range before the recording
		{"/dvr/cam/foo.txt", http.StatusNotFound},
		{"/dvr/cam/v01.m3u8", http.StatusNotFound},
		{"/dvr/cam/a1.m3u8", http.StatusNotFound},
		{"/dvr/cam/gap-v1-0.m4s", http.StatusNotFound},
		{"/dvr/cam/0-999.m4s", http.StatusNotFound},
		{"/dvr/cam/init-0-99.mp4", http.StatusNotFound},
		{"/dvr/cam/index.m3u8", http.StatusOK},
	} {
		w := do(sv.h, http.MethodGet, c.target)
		assert.Equal(t, c.code, w.Code, c.target)
		assert.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"), c.target)
		assert.Equal(t, "Content-Length, Content-Range", w.Header().Get("Access-Control-Expose-Headers"), c.target)
		if c.code == http.StatusBadRequest {
			body := w.Body.String()
			assert.True(t, strings.HasPrefix(body, "dvr: query: "), body)
			assert.Equal(t, 1, strings.Count(body, "\n"), "one line: %q", body)
			assert.True(t, strings.HasSuffix(body, "\n"))
		}
	}

	w := do(sv.h, http.MethodOptions, "/dvr/cam/index.m3u8")
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "GET, HEAD, OPTIONS", w.Header().Get("Access-Control-Allow-Methods"))
	assert.Equal(t, "Range", w.Header().Get("Access-Control-Allow-Headers"))
	assert.Equal(t, "86400", w.Header().Get("Access-Control-Max-Age"))
	w = do(sv.h, http.MethodPost, "/dvr/cam/index.m3u8")
	assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
	assert.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))

	// allow is asked with the stream and the file before the library is read: a recording Open only listed is not
	// started.
	require.NoError(t, sv.l.Close())
	l := openLib(t, Options{Dir: sv.dir, Now: sv.clk.Now})
	var asked []string
	h := newHandler(l, func(stream, file string) bool {
		asked = append(asked, stream+"/"+file)
		return false
	}, time.Second)
	for _, target := range []string{"/dvr/cam/index.m3u8", "/dvr/cam/0-0.m4s", "/dvr/cam/index.mpd?delay=x"} {
		assert.Equal(t, http.StatusNotFound, do(h, http.MethodGet, target).Code, target)
	}
	assert.Equal(t, []string{"cam/index.m3u8", "cam/0-0.m4s", "cam/index.mpd"}, asked)
	l.mu.Lock()
	assert.Nil(t, l.entries["cam"].rec, "the recording was not started")
	l.mu.Unlock()
	// With allow true, the request starts the open and waits for it.
	h = newHandler(l, allowAll, time.Second)
	ok(t, h, "/dvr/cam/0-0.m4s")
}

// TestClosedLibraryAnswers: after Close (M-6), the handler answers from what the library knew, without a panic.
func TestClosedLibraryAnswers(t *testing.T) {
	sv := newServed(t, Options{})
	require.NoError(t, sv.l.Close())
	ok(t, sv.h, "/dvr/cam/index.m3u8")
	ok(t, sv.h, "/dvr/cam/index.mpd?window=60")
	ok(t, sv.h, "/dvr/cam/0-0.m4s")
	assert.Equal(t, http.StatusNotFound, do(sv.h, http.MethodGet, "/dvr/other/index.m3u8").Code)

	// A closed library that never started a recording answers 404 for it.
	l := openLib(t, Options{Dir: sv.dir, Now: sv.clk.Now})
	require.NoError(t, l.Close())
	assert.Equal(t, http.StatusNotFound, do(l.Handler(allowAll), http.MethodGet, "/dvr/cam/index.m3u8").Code)
}

// TestHandlerWaitsForOpen: a request waits for the recording's open under its own context.
func TestHandlerWaitsForOpen(t *testing.T) {
	sv := newServed(t, Options{})
	require.NoError(t, sv.l.Close())
	gate := newGate()
	l := openLib(t, Options{Dir: sv.dir, Now: sv.clk.Now, files: gate})
	gate.shut()
	defer gate.release()
	h := newHandler(l, allowAll, time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/dvr/cam/index.m3u8", nil))
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.NotContains(t, w.Body.String(), sv.dir)
	gate.release()
	ok(t, h, "/dvr/cam/index.m3u8")
}

func TestHandlerRefusesPaths(t *testing.T) {
	spy := newSpy(nil)
	sv := newServed(t, Options{files: spy})
	mux := http.NewServeMux()
	mux.Handle("/dvr/", sv.h)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string) int {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+path, nil)
		require.NoError(t, err)
		res, err := client.Do(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		return res.StatusCode
	}
	require.Equal(t, http.StatusOK, get("/dvr/cam/index.m3u8"))
	for _, p := range []string{"/dvr/a/../b/index.m3u8", "/dvr/%2e%2e/x", "/dvr/cam/../../etc/passwd", "/dvr/%2e%2e/%2e%2e/etc/passwd"} {
		code := get(p) // ServeMux cleans the path with a redirect (301, or 307 since Go 1.22's patterns)
		assert.Contains(t, []int{http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusNotFound}, code, p)
	}
	for _, p := range []string{
		"/dvr/Bad/index.m3u8",
		"/dvr/cam/" + strings.Repeat("1", 4096),
		"/dvr/cam/" + strings.Repeat("1", 4091) + ".m4s",
		"/dvr/cam/0-18446744073709551616.m4s",
		"/dvr/cam/init-0-x.mp4",
		"/dvr/cam/init-0-4294967296.mp4",
		"/dvr/cam/01-2.m4s",
		"/dvr/cam/0-02.m4s",
		"/dvr/cam/-1-2.m4s",
		"/dvr/cam/..%2f..%2fetc%2fpasswd",
		"/dvr/cam/..%2fcam%2f0-0.m4s",
		"/dvr/cam%2f..%2fcam/0-0.m4s",
		"/dvr/cam/0-0.dat",
		"/dvr/cam/limits.json",
		"/dvr/cam/0-0.m4s%00",
	} {
		assert.Equal(t, http.StatusNotFound, get(p), p)
	}
	camDir := filepath.Join(sv.dir, "cam") + string(filepath.Separator)
	for _, p := range spy.paths() {
		if p == sv.dir || filepath.Dir(p) == sv.dir && strings.HasSuffix(p, checkFile) {
			continue
		}
		assert.True(t, strings.HasPrefix(p, camDir) || p == filepath.Join(sv.dir, "cam"), "opened %s", p)
	}
}

// hookFiles is the real file system calling onRead after every read-only open of a chunk's .dat.
type hookFiles struct {
	fileOps
	onRead func(name string)
}

func (h hookFiles) OpenFile(name string, flag int, perm os.FileMode) (file, error) {
	f, err := h.fileOps.OpenFile(name, flag, perm)
	if err == nil && flag&(os.O_WRONLY|os.O_RDWR) == 0 && strings.HasSuffix(name, ".dat") && h.onRead != nil {
		h.onRead(name)
	}
	return f, err
}

func TestDeleteWhileServing(t *testing.T) {
	var removeOnRead atomic.Bool
	sv := newServed(t, Options{files: hookFiles{fileOps: osFiles, onRead: func(name string) {
		if removeOnRead.Load() {
			_ = os.Remove(name)
		}
	}}})
	pl := parseMedia(t, ok(t, sv.h, "/dvr/cam/v0.m3u8").Body.Bytes())
	require.NotEmpty(t, pl.Segments)

	// A .dat replaced by a link is not followed (O_NOFOLLOW, Task 5's review).
	if runtime.GOOS != "windows" {
		dat := filepath.Join(sv.dir, "cam", chunkName(0, "dat"))
		require.NoError(t, os.Rename(dat, dat+".moved"))
		require.NoError(t, os.Symlink(dat+".moved", dat))
		assert.Equal(t, http.StatusNotFound, do(sv.h, http.MethodGet, "/dvr/cam/0-1.m4s").Code)
		require.NoError(t, os.Remove(dat))
		require.NoError(t, os.Rename(dat+".moved", dat))
		ok(t, sv.h, "/dvr/cam/0-1.m4s")
	}

	// Deleted after the file was opened: the response completes (or is cut), and nothing panics.
	removeOnRead.Store(true)
	w := do(sv.h, http.MethodGet, "/dvr/cam/0-1.m4s")
	removeOnRead.Store(false)
	assert.Equal(t, http.StatusOK, w.Code)
	want := sv.lg.files["0-1.m4s"]
	assert.LessOrEqual(t, w.Body.Len(), len(want))
	assert.Equal(t, want[:w.Body.Len()], w.Body.Bytes())

	// Deleted between the playlist and the segment request: 404, and the body names no path.
	for _, name := range []string{"0-2.m4s", "init-0-0.mp4"} {
		w = do(sv.h, http.MethodGet, "/dvr/cam/"+name)
		assert.Equal(t, http.StatusNotFound, w.Code, name)
		assert.NotContains(t, w.Body.String(), sv.dir)
	}
}

func TestServedNotesGrace(t *testing.T) {
	sv := newServed(t, Options{})
	marks := func() (time.Duration, time.Duration) {
		sv.rec.mu.Lock()
		defer sv.rec.mu.Unlock()
		return sv.rec.rollMax, sv.rec.rangeMax
	}
	reset := func() {
		sv.rec.mu.Lock()
		defer sv.rec.mu.Unlock()
		sv.rec.rollMax, sv.rec.rangeMax = 0, 0
	}
	span := func(r Request) time.Duration {
		first, last, ok := selectRun(sv.rec, r, sv.clk.Now())
		require.True(t, ok)
		return wallSpan(runOf(t, sv.rec, first, last))
	}

	roll := Request{Rolling: true, Window: 600 * time.Second}
	ok(t, sv.h, "/dvr/cam/index.m3u8?window=600")
	rm, gm := marks()
	assert.Equal(t, span(roll), rm)
	assert.Positive(t, rm)
	assert.Zero(t, gm)
	// A body served from the cache notes it too.
	reset()
	builds := sv.h.builds.Load()
	ok(t, sv.h, "/dvr/cam/index.m3u8?window=600")
	assert.Equal(t, builds, sv.h.builds.Load(), "served from the cache")
	rm, _ = marks()
	assert.Equal(t, span(roll), rm)

	reset()
	rg := Request{From: time.Unix(t0.Unix()+2, 0), Dur: 6 * time.Second}
	ok(t, sv.h, "/dvr/cam/index.mpd?from="+strconv.FormatInt(rg.From.Unix(), 10)+"&dur=6")
	rm, gm = marks()
	assert.Zero(t, rm)
	assert.Equal(t, span(rg), gm)
	reset()
	ok(t, sv.h, "/dvr/cam/index.mpd?from="+strconv.FormatInt(rg.From.Unix(), 10)+"&dur=6")
	_, gm = marks()
	assert.Equal(t, span(rg), gm, "a final body from the cache")

	reset()
	ok(t, sv.h, "/dvr/cam/0-0.m4s")
	ok(t, sv.h, "/dvr/cam/init-0-0.mp4")
	rm, gm = marks()
	assert.Zero(t, rm)
	assert.Zero(t, gm)
}

func TestPlaylistCache(t *testing.T) {
	sv := newServed(t, Options{Tuning: Tuning{ChunkSpan: 10 * time.Second}})
	builds := func() uint64 { return sv.h.builds.Load() }

	b0 := builds()
	first := ok(t, sv.h, "/dvr/cam/v0.m3u8").Body.String()
	sv.clk.Add(999 * time.Millisecond)
	assert.Equal(t, first, ok(t, sv.h, "/dvr/cam/v0.m3u8").Body.String())
	assert.Equal(t, b0+1, builds(), "two rolling requests within 1 s build once")
	sv.clk.Add(time.Millisecond)
	ok(t, sv.h, "/dvr/cam/v0.m3u8")
	assert.Equal(t, b0+2, builds(), "and a third after 1 s builds again")

	// A query that differs only in a key DVR ignores shares the body; another stream or file does not.
	b0 = builds()
	tok := ok(t, sv.h, "/dvr/cam/index.m3u8?window=600&token=abc").Body.String()
	assert.Equal(t, tok, ok(t, sv.h, "/dvr/cam/index.m3u8?token=xyz&window=600").Body.String())
	assert.Equal(t, b0+1, builds())
	ok(t, sv.h, "/dvr/cam/a0.m3u8?window=600")
	assert.Equal(t, b0+2, builds(), "another file")
	r2, err := sv.l.Recorder("cam2")
	require.NoError(t, err)
	f := r2.Begin(twoSec, day)
	clk2 := newClock(t0)
	feed(clk2, f, newSrc(epoch(9, 0, sv.clk.Now().Add(-20*time.Second), aud(0))), 3, 2*sec)
	drain(t, r2.rec)
	other := ok(t, sv.h, "/dvr/cam2/index.m3u8?window=600").Body.String()
	assert.NotEqual(t, tok, other)
	assert.Equal(t, b0+3, builds(), "another stream")

	// A final range builds once while more is recorded, and again only after the floor passes its first segment
	// or one of its chunks leaves the index.
	rec := sv.rec
	from := strconv.FormatInt(t0.Unix()+52, 10) // seq 10 to 14: the ABR session, from t0+50 s
	target := "/dvr/cam/v0.m3u8?from=" + from + "&dur=8"
	b0 = builds()
	body := ok(t, sv.h, target).Body.String()
	g := rec.begin(twoSec, Limits{RetentionHours: 1})
	sv.lg.feed(sv.clk, g, newSrc(epoch(4, 0, sv.clk.Now(), vid(0), aud(1))), 20)
	drain(t, rec)
	assert.Equal(t, body, ok(t, sv.h, target).Body.String())
	assert.Equal(t, b0+1, builds(), "20 more segments recorded")

	cut := rec.cutCount()
	rec.sweep(t0.Add(time.Hour + 7*time.Second)) // the floor moves past seq 0–2, below the range
	floor, _, _ := rec.bounds()
	require.Equal(t, uint64(3), floor)
	require.NotEqual(t, cut, rec.cutCount())
	assert.Equal(t, body, ok(t, sv.h, target).Body.String())
	assert.Equal(t, b0+1, builds(), "the floor moved, not past the range's first segment")
	ok(t, sv.h, target)
	assert.Equal(t, b0+1, builds())

	rec.sweep(t0.Add(time.Hour + 52*time.Second + 500*time.Millisecond)) // past seq 10, which ends at t0+52 s
	floor, _, _ = rec.bounds()
	require.Greater(t, floor, uint64(10))
	w := do(sv.h, http.MethodGet, target)
	assert.Equal(t, b0+2, builds(), "the floor passed its first segment")
	assert.NotEqual(t, body, w.Body.String())

	// 300 distinct queries keep 256 bodies.
	for i := range 300 {
		ok(t, sv.h, "/dvr/cam/index.m3u8?window="+strconv.Itoa(3000+i))
	}
	assert.Equal(t, 256, sv.l.bodies.size())
	b0 = builds()
	ok(t, sv.h, "/dvr/cam/index.m3u8?window=3299")
	ok(t, sv.h, "/dvr/cam/index.m3u8?window=3044")
	assert.Equal(t, b0, builds(), "the newest are kept")
	ok(t, sv.h, "/dvr/cam/index.m3u8?window=3043")
	assert.Equal(t, b0+1, builds(), "the oldest went")

	// A chunk the range lists leaves the index.
	rg := Request{From: time.Unix(t0.Unix()+62, 0), Dur: 30 * time.Second}
	target = "/dvr/cam/v0.m3u8?from=" + strconv.FormatInt(rg.From.Unix(), 10) + "&dur=30"
	b0 = builds()
	ok(t, sv.h, target)
	ok(t, sv.h, target)
	require.Equal(t, b0+1, builds())
	lo, hi, found := selectRun(rec, rg, sv.clk.Now())
	require.True(t, found)
	rec.mu.Lock()
	ids := rec.chunkIDsLocked(lo, hi)
	require.GreaterOrEqual(t, len(ids), 3)
	var keep []chunkEntry
	for _, e := range rec.chunks {
		if e.id != ids[1] {
			keep = append(keep, e)
		}
	}
	first0 := rec.chunks[0].id
	rec.setChunksLocked(keep)
	require.Equal(t, first0, rec.chunks[0].id)
	rec.mu.Unlock()
	do(sv.h, http.MethodGet, target)
	assert.Equal(t, b0+2, builds(), "a chunk it lists left the index")
}

func TestBodyCache(t *testing.T) {
	c := newBodyCache()
	valid := true
	c.put("k", t0, 0, func() bool { return valid }, []byte("a"), time.Second)
	b, span, ok := c.get("k", t0.Add(time.Hour))
	assert.True(t, ok)
	assert.Equal(t, "a", string(b))
	assert.Equal(t, time.Second, span)
	valid = false
	_, _, ok = c.get("k", t0)
	assert.False(t, ok)
	assert.Zero(t, c.size(), "an invalid body is dropped")
	c.put("k", t0, time.Second, nil, []byte("b"), 0)
	c.put("k", t0, time.Second, nil, []byte("c"), 0)
	assert.Equal(t, 1, c.size())
	b, _, _ = c.get("k", t0)
	assert.Equal(t, "c", string(b))
	_, _, ok = c.get("k", t0.Add(time.Second))
	assert.False(t, ok)
	_, _, ok = c.get("none", t0)
	assert.False(t, ok)
}

func TestKeepsAfterCutDuringBuild(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 3, 2*sec)
	drain(t, rec)
	cuts := rec.cutCount()
	rec.mu.Lock()
	rec.cuts++
	rec.mu.Unlock()
	assert.Nil(t, rec.keeps(0, 2, cuts), "the count moved while the body was built")
	assert.True(t, rec.keeps(0, 2, rec.cutCount())())
}

func TestWriteDeadline(t *testing.T) {
	clk := newClock(t0)
	l := openLib(t, Options{Dir: t.TempDir(), Now: clk.Now})
	r, err := l.Recorder("cam")
	require.NoError(t, err)
	f := r.Begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0)))
	g := s.next(2 * sec)
	big := make([]byte, 32<<20)
	for i := range big {
		big[i] = byte(i)
	}
	g.Parts[0].Data = big
	clk.Set(s.end())
	f.Segment(g, s.ep)
	drain(t, r.rec)

	done := make(chan struct{})
	var once sync.Once
	h := newHandler(l, allowAll, 200*time.Millisecond)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer once.Do(func() { close(done) })
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", srv.Listener.Addr().String())
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.Write([]byte("GET /dvr/cam/0-0.m4s HTTP/1.1\r\nHost: x\r\n\r\n"))
	require.NoError(t, err)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the handler was not cut by its write deadline")
	}
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	defer res.Body.Close()
	assert.Equal(t, http.StatusOK, res.StatusCode)
	n, _ := io.Copy(io.Discard, res.Body)
	assert.Less(t, n, int64(len(big)), "the response was cut")
}

// manyChunks records n segments of 2 s in chunks of span, through a library whose index opens are counted.
func manyChunks(tb testing.TB, span time.Duration, n int) (*Library, *handler, *fakeClock, *idxOpens) {
	tb.Helper()
	clk := newClock(t0)
	opens := &idxOpens{fileOps: osFiles}
	l := openLib(tb, Options{Dir: tb.TempDir(), Now: clk.Now, files: opens, Tuning: Tuning{ChunkSpan: span}})
	r, err := l.Recorder("cam")
	require.NoError(tb, err)
	f := r.Begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), n, 2*sec)
	drain(tb, r.rec)
	return l, newHandler(l, allowAll, 10*time.Second).(*handler), clk, opens
}

// BenchmarkRolling2hManyChunks measures a rolling 2 h playlist over 13 chunks of 10 minutes (more than the 8 indexes
// a recording keeps) built again every second, and what a part of an old sealed chunk costs between two builds
// (Task 9's review).
func BenchmarkRolling2hManyChunks(b *testing.B) {
	l, h, clk, opens := manyChunks(b, 10*time.Minute, 3900)
	rec := libRec(b, l, "cam")
	var builds, partLoads int64
	b.ResetTimer()
	for b.Loop() {
		clk.Add(time.Second) // past the rolling body's 1 s
		n := opens.n.Load()
		if w := do(h, http.MethodGet, "/dvr/cam/v0.m3u8?window=7200"); w.Code != http.StatusOK {
			b.Fatal(w.Code)
		}
		builds += opens.n.Load() - n
		n = opens.n.Load()
		if w := do(h, http.MethodGet, "/dvr/cam/0-400.m4s"); w.Code != http.StatusOK { // in the second chunk
			b.Fatal(w.Code)
		}
		partLoads += opens.n.Load() - n
	}
	b.ReportMetric(float64(builds)/float64(b.N), "idx-loads/build")
	b.ReportMetric(float64(partLoads)/float64(b.N), "idx-loads/part")
	b.ReportMetric(float64(rec.loads.size()), "kept")
}

// TestRebuildKeepsPartIndexes: building a playlist over more sealed chunks than the cache keeps leaves the kept
// indexes as they were, so a part of an old chunk is not loaded again after every build.
func TestRebuildKeepsPartIndexes(t *testing.T) {
	l, h, clk, opens := manyChunks(t, time.Minute, 660) // 22 chunks
	rec := libRec(t, l, "cam")
	n := opens.n.Load()
	ok(t, h, "/dvr/cam/0-40.m4s") // the second chunk
	require.Equal(t, n+1, opens.n.Load())
	for range 3 {
		clk.Add(time.Second)
		ok(t, h, "/dvr/cam/v0.m3u8?window=1260")
		n = opens.n.Load()
		ok(t, h, "/dvr/cam/0-40.m4s")
		assert.Equal(t, n, opens.n.Load(), "the part's index is still kept")
	}
	assert.Equal(t, maxLoaded, rec.loads.size())
}

// TestBodyCacheBytes: the bodies kept stay within 64 MiB, the oldest dropped; a larger body is not kept and drops
// nothing.
func TestBodyCacheBytes(t *testing.T) {
	c := newBodyCache()
	big := make([]byte, 20<<20)
	for i := range 4 {
		c.put("k"+strconv.Itoa(i), t0, time.Minute, nil, big, 0)
	}
	assert.Equal(t, 3, c.size())
	assert.Equal(t, 60<<20, c.bytes)
	_, _, ok := c.get("k0", t0)
	assert.False(t, ok, "the oldest went")
	c.put("huge", t0, time.Minute, nil, make([]byte, maxBodyBytes+1), 0)
	assert.Equal(t, 3, c.size(), "too large to keep, and nothing dropped for it")
	_, _, ok = c.get("huge", t0)
	assert.False(t, ok)
	c.put("k1", t0, time.Minute, nil, []byte("x"), 0) // a replacement gives its old bytes back
	assert.Equal(t, 40<<20+1, c.bytes)
	_, _, ok = c.get("k1", t0.Add(time.Hour)) // expired: dropped with its bytes
	assert.False(t, ok)
	assert.Equal(t, 40<<20, c.bytes)
}

// TestCachedBodyLanguage: the audio language is part of a final body's key, so changing it changes the body of the
// same range at the next request.
func TestCachedBodyLanguage(t *testing.T) {
	sv := newServed(t, Options{})
	target := "/dvr/cam/index.m3u8?from=" + strconv.FormatInt(t0.Unix()+2, 10) + "&dur=6"
	mpd := "/dvr/cam/index.mpd?from=" + strconv.FormatInt(t0.Unix()+2, 10) + "&dur=6"
	sv.l.Configure(map[string]Stream{"cam": {Limits: day, AudioLanguage: "vi"}})
	vi, viMPD := ok(t, sv.h, target).Body.String(), ok(t, sv.h, mpd).Body.String()
	assert.Contains(t, vi, `LANGUAGE="vi"`)
	assert.Contains(t, viMPD, `lang="vi"`)
	sv.l.Configure(map[string]Stream{"cam": {Limits: day, AudioLanguage: "en"}})
	en, enMPD := ok(t, sv.h, target).Body.String(), ok(t, sv.h, mpd).Body.String()
	assert.Contains(t, en, `LANGUAGE="en"`)
	assert.Contains(t, enMPD, `lang="en"`)
	sv.l.Configure(map[string]Stream{"cam": {Limits: day, AudioLanguage: "vi"}})
	assert.Equal(t, vi, ok(t, sv.h, target).Body.String(), "each language's body is stable")
}

// TestRollingMPDStampedPerResponse: a rolling MPD served from the cache carries the response's time as its
// publishTime and UTCTiming, not the time it was built.
func TestRollingMPDStampedPerResponse(t *testing.T) {
	sv := newServed(t, Options{})
	b0 := sv.h.builds.Load()
	for i := range 3 {
		now := sv.clk.Now()
		body := ok(t, sv.h, "/dvr/cam/index.mpd?window=600").Body.Bytes()
		assert.NotContains(t, string(body), string(mpdStampText))
		m := parseMPD(t, body)
		require.NotNil(t, m.PublishTime)
		assert.True(t, m.PublishTime.Equal(now), "response %d: %v, now %v", i, m.PublishTime, now)
		assert.Equal(t, now.UTC().Format(time.RFC3339Nano), m.UTCTiming.Value)
		assert.True(t, m.AvailabilityStartTime.Equal(micro(t0).Add(-astLead)))
		sv.clk.Add(300 * time.Millisecond)
	}
	assert.Equal(t, b0+1, sv.h.builds.Load(), "built once, stamped three times")
}

// TestBuildsBounded: distinct uncached builds run at most maxBuilds at once (the final review's I-2); a request that
// waits for a slot is a 503 when its context ends, while a kept body is still served without a slot.
func TestBuildsBounded(t *testing.T) {
	sv := newServed(t, Options{})
	var cur, peak atomic.Int32
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock) // a failed wait leaves no build blocked
	sv.h.onBuild = func() {
		n := cur.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		<-release
		cur.Add(-1)
	}
	targets := make([]string, 0, 16)
	for _, file := range []string{"index.m3u8", "v0.m3u8", "a0.m3u8", "index.mpd"} {
		for k := range 4 {
			targets = append(targets, "/dvr/cam/"+file+"?from="+strconv.FormatInt(t0.Unix()+1+int64(k), 10)+"&dur=2")
		}
	}
	codes := make([]int, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Go(func() { codes[i] = do(sv.h, http.MethodGet, target).Code })
	}
	require.Eventually(t, func() bool { return cur.Load() == maxBuilds }, 10*time.Second, time.Millisecond)
	unblock()
	wg.Wait()
	assert.Equal(t, int32(maxBuilds), peak.Load(), "never more than maxBuilds at once")
	for i, c := range codes {
		assert.Equal(t, http.StatusOK, c, targets[i])
	}
	assert.Equal(t, uint64(len(targets)), sv.h.builds.Load(), "each distinct query built once")

	// Every slot taken: a waiting request gives up with its context; a kept body needs no slot.
	sv.h.onBuild = nil
	for range maxBuilds {
		sv.l.buildSlots <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	w := httptest.NewRecorder()
	sv.h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/dvr/cam/v0.m3u8?from="+strconv.FormatInt(t0.Unix()+6, 10)+"&dur=2", nil))
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "1", w.Header().Get("Retry-After"))
	ok(t, sv.h, targets[1])
	for range maxBuilds {
		<-sv.l.buildSlots
	}
}
