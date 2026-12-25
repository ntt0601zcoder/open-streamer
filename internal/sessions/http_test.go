package sessions

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

// The bodies the fake packager serves.
const (
	hlsIndex = "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:5\n" +
		"#EXTINF:2.000,\n5.ts\n#EXTINF:2.000,\n6.ts\n"
	cmafMaster = "#EXTM3U\n#EXT-X-INDEPENDENT-SEGMENTS\n" +
		"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",NAME=\"a1\",DEFAULT=YES,AUTOSELECT=YES,URI=\"a1.m3u8\"\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=1000,CODECS=\"avc1.64001f,mp4a.40.2\",AUDIO=\"aud\"\nv0.m3u8\n"
	cmafTrack = "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:2\n#EXT-X-MAP:URI=\"init-0-1.mp4\"\n" +
		"#EXTINF:2.000,\n0-5.m4s\n#EXTINF:2.000,\n0-6.m4s\n"
	cmafMPD = `<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
		`<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="dynamic" profiles="urn:mpeg:dash:profile:isoff-live:2011" minBufferTime="PT2S">` +
		`<Period id="0" start="PT0S"><AdaptationSet contentType="video" mimeType="video/mp4" segmentAlignment="true">` +
		`<SegmentTemplate timescale="90000" initialization="init-0-1.mp4" media="0-$Number$.m4s" startNumber="5">` +
		`<SegmentTimeline><S t="0" d="180000"></S></SegmentTimeline></SegmentTemplate>` +
		`<Representation id="0" codecs="avc1.64001f" bandwidth="1000" width="1280" height="720"></Representation>` +
		`</AdaptationSet></Period><UTCTiming schemeIdUri="urn:mpeg:dash:utc:direct:2014" value="x"></UTCTiming></MPD>`
)

// files is a fake packager: it serves fixed bodies by path, with the
// packager's CORS headers, HEAD and Range, and records what it was asked.
type files struct {
	mu     sync.Mutex
	bodies map[string]string
	asked  []*http.Request
}

func newFiles() *files {
	f := &files{bodies: map[string]string{}}
	for _, served := range []string{"cam", "cam_720p"} {
		for _, root := range []string{"/live/", "/dvr/"} {
			p := root + served
			f.bodies[p+"/hls/index.m3u8"] = hlsIndex
			f.bodies[p+"/hls/5.ts"] = strings.Repeat("T", 1880)
			f.bodies[p+"/hls/6.ts"] = strings.Repeat("U", 1504)
			f.bodies[p+"/cmaf/master.m3u8"] = cmafMaster
			f.bodies[p+"/cmaf/v0.m3u8"] = cmafTrack
			f.bodies[p+"/cmaf/index.mpd"] = cmafMPD
			f.bodies[p+"/cmaf/init-0-1.mp4"] = strings.Repeat("I", 700)
			f.bodies[p+"/cmaf/0-5.m4s"] = strings.Repeat("M", 3000)
		}
	}
	return f
}

func (f *files) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.asked = append(f.asked, r.Clone(r.Context()))
	f.mu.Unlock()
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Expose-Headers", "Content-Length, Content-Range")
	if r.Method == http.MethodOptions {
		h.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if q := r.URL.Query(); strings.HasPrefix(r.URL.Path, "/dvr/") && q.Has("from") && !q.Has("dur") {
		h.Set("Location", r.URL.Path+"?"+r.URL.RawQuery+"&dur=60") // a range that is not final, as DVR's
		w.WriteHeader(http.StatusFound)
		return
	}
	body, ok := f.bodies[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
	ctype := "video/mp2t"
	switch {
	case strings.HasSuffix(r.URL.Path, ".m3u8"):
		ctype = "application/vnd.apple.mpegurl"
	case strings.HasSuffix(r.URL.Path, ".mpd"):
		ctype = "application/dash+xml"
	case strings.HasSuffix(r.URL.Path, ".m4s"), strings.HasSuffix(r.URL.Path, ".mp4"):
		ctype = "video/mp4"
	}
	h.Set("Content-Type", ctype)
	http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
}

func (f *files) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.asked)
}

func (f *files) last() *http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[len(f.asked)-1]
}

// targetOf is the Target of a /live/ or /dvr/ path, as the server makes it.
func targetOf(path string) Target {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	t := Target{Served: parts[1], Timeshift: parts[0] == "dvr"}
	dir, file := parts[2], parts[3]
	switch {
	case strings.HasSuffix(file, ".m3u8"):
		t.Output, t.Playlist = HLS, true
	case strings.HasSuffix(file, ".mpd"):
		t.Output, t.Playlist = DASH, true
	case dir == "cmaf":
		t.Shared = true
	default:
		t.Output = HLS
	}
	return t
}

// serve sends one request through s.HTTP to f. hdr is name, value pairs.
func serve(t *testing.T, s *Service, f http.Handler, method, target, ua, remote string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), method, target, nil)
	r.RemoteAddr = remote
	if ua != "" {
		r.Header.Set("User-Agent", ua)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	s.HTTP(rec, r, targetOf(r.URL.Path), f)
	return rec
}

func get(t *testing.T, s *Service, f http.Handler, target, ua, remote string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	return serve(t, s, f, http.MethodGet, target, ua, remote, hdr...)
}

// bare sends the request to f alone.
func bare(f http.Handler, method, target, ua, remote string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(context.Background(), method, target, nil)
	r.RemoteAddr = remote
	if ua != "" {
		r.Header.Set("User-Agent", ua)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, r)
	return rec
}

const viewerIP = "192.0.2.1:5000"

func TestHTTPOpenStreamUntouched(t *testing.T) {
	s := newGate(t, false)
	f := newFiles()
	type req struct {
		method, target string
		hdr            []string
	}
	reqs := make([]req, 0, 96)
	for _, p := range []string{
		"/live/cam/hls/index.m3u8", "/live/cam/cmaf/master.m3u8", "/live/cam/cmaf/v0.m3u8", "/live/cam/cmaf/index.mpd",
		"/live/cam/hls/5.ts", "/live/cam/cmaf/init-0-1.mp4", "/live/cam/cmaf/0-5.m4s", "/live/cam/hls/404.ts",
	} {
		for _, q := range []string{"", "?token=anything", "?token=" + sign(t, secretB, token.Play, "cam", "", t0.Add(time.Hour))} {
			reqs = append(reqs,
				req{http.MethodGet, p + q, nil},
				req{http.MethodHead, p + q, nil},
				req{http.MethodGet, p + q, []string{"Range", "bytes=2-9"}},
				req{http.MethodOptions, p + q, nil})
		}
	}
	for _, c := range reqs {
		want := bare(f, c.method, c.target, "ua", viewerIP, c.hdr...)
		got := serve(t, s, f, c.method, c.target, "ua", viewerIP, c.hdr...)
		name := c.method + " " + c.target
		assert.Equal(t, want.Code, got.Code, name)
		assert.Equal(t, want.Header(), got.Header(), name)
		assert.Equal(t, want.Body.Bytes(), got.Body.Bytes(), name)
	}
	assert.Zero(t, refusedTotal(s))
}

func TestHTTPOptionsUntouched(t *testing.T) {
	s := newGate(t, true)
	f := newFiles()
	for _, p := range []string{"/live/cam/hls/index.m3u8", "/live/cam/cmaf/0-5.m4s", "/live/cam/cmaf/index.mpd"} {
		want := bare(f, http.MethodOptions, p, "ua", viewerIP)
		got := serve(t, s, f, http.MethodOptions, p, "ua", viewerIP)
		assert.Equal(t, http.StatusNoContent, got.Code)
		assert.Equal(t, want.Header(), got.Header())
	}
	_, total := s.List(Filter{})
	assert.Zero(t, total)
	assert.Zero(t, refusedTotal(s))
	assert.Zero(t, s.unattributed.Load())
}

func TestHTTPHeadOpensNothing(t *testing.T) {
	s := newGate(t, false)
	f := newFiles()
	rec := serve(t, s, f, http.MethodHead, "/live/cam/hls/index.m3u8", "ua", viewerIP)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Body.Bytes())
	_, total := s.List(Filter{})
	assert.Zero(t, total)

	// A HEAD of a segment adds no bytes and counts nothing.
	get(t, s, f, "/live/cam/hls/index.m3u8", "ua", viewerIP)
	serve(t, s, f, http.MethodHead, "/live/cam/hls/5.ts", "ua", viewerIP)
	serve(t, s, f, http.MethodHead, "/live/cam/cmaf/0-5.m4s", "ua", viewerIP)
	recs, _ := s.List(Filter{})
	require.Len(t, recs, 1)
	assert.Equal(t, uint64(len(hlsIndex)), recs[0].Bytes)
	assert.Zero(t, s.unattributed.Load())

	// Gated as GET is.
	p := newGate(t, true)
	assert.Equal(t, http.StatusForbidden, serve(t, p, f, http.MethodHead, "/live/cam/hls/index.m3u8", "ua", viewerIP).Code)
	tok := sign(t, secretA, token.Play, "cam", "", t0.Add(time.Hour))
	rec = serve(t, p, f, http.MethodHead, "/live/cam/hls/index.m3u8?token="+tok, "ua", viewerIP)
	assert.Equal(t, http.StatusOK, rec.Code)
	_, total = p.List(Filter{})
	assert.Zero(t, total)
}

func TestHTTPInferredSession(t *testing.T) {
	s := newGate(t, false)
	f := newFiles()
	var sum int
	for _, p := range []string{"/live/cam/hls/index.m3u8", "/live/cam/hls/5.ts", "/live/cam/hls/6.ts", "/live/cam/hls/5.ts"} {
		rec := get(t, s, f, p, "player/1", viewerIP)
		require.Equal(t, http.StatusOK, rec.Code)
		sum += rec.Body.Len()
	}
	recs, total := s.List(Filter{})
	require.Equal(t, 1, total)
	r := recs[0]
	assert.Equal(t, HLS, r.Output)
	assert.True(t, r.Inferred)
	assert.Equal(t, "192.0.2.1", r.Remote)
	assert.Equal(t, "cam", r.Stream)
	assert.Equal(t, "cam", r.Served)
	assert.False(t, r.Authorized)
	assert.Equal(t, uint64(sum), r.Bytes)

	get(t, s, f, "/live/cam/hls/index.m3u8", "player/2", viewerIP)
	_, total = s.List(Filter{})
	assert.Equal(t, 2, total, "another User-Agent is another session")

	rec := get(t, s, f, "/live/cam/hls/5.ts", "player/3", "192.0.2.9:1")
	assert.Equal(t, http.StatusOK, rec.Code)
	_, total = s.List(Filter{})
	assert.Equal(t, 2, total, "a segment opens no session")
	assert.Equal(t, uint64(1), s.unattributed.Load())
}

func TestHTTPSharedSegments(t *testing.T) {
	s := newGate(t, false)
	f := newFiles()
	get(t, s, f, "/live/cam/cmaf/master.m3u8", "ua", viewerIP)
	s.Sweep(t0.Add(time.Second))
	get(t, s, f, "/live/cam/cmaf/index.mpd", "ua", viewerIP)
	seg := get(t, s, f, "/live/cam/cmaf/0-5.m4s", "ua", viewerIP)
	require.Equal(t, http.StatusOK, seg.Code)

	recs, total := s.List(Filter{})
	require.Equal(t, 2, total)
	byOut := map[Output]Record{}
	for _, r := range recs {
		byOut[r.Output] = r
	}
	assert.Equal(t, uint64(len(cmafMaster)), byOut[HLS].Bytes)
	assert.Equal(t, uint64(len(cmafMPD)+seg.Body.Len()), byOut[DASH].Bytes, "the dash session was seen last")

	s.Sweep(t0.Add(2 * time.Second))
	get(t, s, f, "/live/cam/cmaf/v0.m3u8", "ua", viewerIP)
	get(t, s, f, "/live/cam/cmaf/init-0-1.mp4", "ua", viewerIP)
	hr, _ := s.Get(byOut[HLS].ID)
	assert.Equal(t, uint64(len(cmafMaster)+len(cmafTrack)+700), hr.Bytes, "now the hls session was seen last")

	// White box: one viewer's two sessions are in one shard.
	sh1, _ := s.shardOfID(byOut[HLS].ID)
	sh2, _ := s.shardOfID(byOut[DASH].ID)
	assert.Same(t, sh1, sh2)
	assert.Zero(t, s.unattributed.Load())
}

// kickOutput kicks the one session of out.
func kickOutput(t *testing.T, s *Service, out Output) {
	t.Helper()
	recs, _ := s.List(Filter{Output: out})
	require.Len(t, recs, 1, out)
	require.True(t, s.Kick(recs[0].ID))
}

func TestHTTPSharedHeld(t *testing.T) {
	const seg = "/live/cam/cmaf/0-5.m4s"
	t.Run("only dash, kicked", func(t *testing.T) {
		s := newGate(t, false)
		f := newFiles()
		get(t, s, f, "/live/cam/cmaf/index.mpd", "ua", viewerIP)
		kickOutput(t, s, DASH)
		n := f.count()
		rec := get(t, s, f, seg, "ua", viewerIP)
		assert.Equal(t, http.StatusForbidden, rec.Code)
		assert.Equal(t, "forbidden\n", rec.Body.String())
		assert.Equal(t, n, f.count(), "next is not asked")
		assert.Equal(t, uint64(1), refusedCount(s, DASH, refuseHeld))
		assert.Equal(t, http.StatusOK, get(t, s, f, seg, "ua", "192.0.2.2:1").Code, "another viewer is never refused")
		get(t, s, f, "/live/cam/cmaf/index.mpd", "ua", "192.0.2.2:1")
		assert.Equal(t, http.StatusOK, get(t, s, f, seg, "ua", "192.0.2.2:1").Code)

		s.Sweep(t0.Add(KickHold - time.Second))
		assert.Equal(t, http.StatusForbidden, get(t, s, f, seg, "ua", viewerIP).Code)
		assert.Equal(t, uint64(2), refusedCount(s, DASH, refuseHeld))
		s.Sweep(t0.Add(KickHold))
		assert.Equal(t, http.StatusOK, get(t, s, f, seg, "ua", viewerIP).Code, "60 s later")
		assert.Zero(t, refusedCount(s, HLS, refuseHeld))
	})
	t.Run("hls and dash, dash kicked", func(t *testing.T) {
		s := newGate(t, false)
		f := newFiles()
		get(t, s, f, "/live/cam/cmaf/master.m3u8", "ua", viewerIP)
		get(t, s, f, "/live/cam/cmaf/index.mpd", "ua", viewerIP)
		kickOutput(t, s, DASH)
		for range 3 {
			assert.Equal(t, http.StatusOK, get(t, s, f, seg, "ua", viewerIP).Code)
		}
		recs, total := s.List(Filter{})
		require.Equal(t, 1, total)
		assert.Equal(t, HLS, recs[0].Output)
		assert.Equal(t, uint64(len(cmafMaster)+3*3000), recs[0].Bytes)
		assert.Zero(t, refusedTotal(s))
		assert.Equal(t, http.StatusForbidden, get(t, s, f, "/live/cam/cmaf/index.mpd", "ua", viewerIP).Code, "the dash playlist is held")
	})
	t.Run("hls and dash, hls kicked", func(t *testing.T) {
		s := newGate(t, false)
		f := newFiles()
		get(t, s, f, "/live/cam/cmaf/master.m3u8", "ua", viewerIP)
		get(t, s, f, "/live/cam/cmaf/index.mpd", "ua", viewerIP)
		kickOutput(t, s, HLS)
		assert.Equal(t, http.StatusOK, get(t, s, f, seg, "ua", viewerIP).Code)
		recs, _ := s.List(Filter{})
		require.Len(t, recs, 1)
		assert.Equal(t, uint64(len(cmafMPD)+3000), recs[0].Bytes)
	})
	t.Run("both kicked", func(t *testing.T) {
		s := newGate(t, false)
		f := newFiles()
		get(t, s, f, "/live/cam/cmaf/master.m3u8", "ua", viewerIP)
		get(t, s, f, "/live/cam/cmaf/index.mpd", "ua", viewerIP)
		kickOutput(t, s, DASH)
		kickOutput(t, s, HLS)
		rec := get(t, s, f, seg, "ua", viewerIP)
		assert.Equal(t, http.StatusForbidden, rec.Code)
		assert.Equal(t, uint64(1), refusedCount(s, HLS, refuseHeld))
		assert.Zero(t, refusedCount(s, DASH, refuseHeld))
		assert.Equal(t, http.StatusOK, get(t, s, f, seg, "other", "192.0.2.3:1").Code)
	})
	t.Run("token refusal counts under hls", func(t *testing.T) {
		s := newGate(t, true)
		f := newFiles()
		assert.Equal(t, http.StatusForbidden, get(t, s, f, seg, "ua", viewerIP).Code)
		assert.Equal(t, uint64(1), refusedCount(s, HLS, refuseMissing))
		assert.Equal(t, uint64(1), refusedTotal(s))
	})
}

func TestHTTPServedNames(t *testing.T) {
	s := newGate(t, false)
	f := newFiles()
	get(t, s, f, "/live/cam/hls/index.m3u8", "ua", viewerIP)
	get(t, s, f, "/live/cam_720p/hls/index.m3u8", "ua", viewerIP)
	recs, total := s.List(Filter{})
	require.Equal(t, 2, total)
	served := map[string]bool{}
	for _, r := range recs {
		served[r.Served] = true
		assert.Equal(t, "cam", r.Stream)
	}
	assert.Equal(t, map[string]bool{"cam": true, "cam_720p": true}, served)
	assert.Equal(t, map[Output]int{HLS: 2}, s.Counts("cam"))
}

func TestHTTPTimeshift(t *testing.T) {
	s := newGate(t, false)
	f := newFiles()
	get(t, s, f, "/live/cam/hls/index.m3u8", "ua", viewerIP)
	get(t, s, f, "/dvr/cam/hls/index.m3u8", "ua", viewerIP)
	get(t, s, f, "/dvr/cam/hls/5.ts", "ua", viewerIP)
	recs, total := s.List(Filter{})
	require.Equal(t, 2, total)
	var live, dvr int
	for _, r := range recs {
		if r.Timeshift {
			dvr++
			assert.Equal(t, uint64(len(hlsIndex)+1880), r.Bytes)
		} else {
			live++
			assert.Equal(t, uint64(len(hlsIndex)), r.Bytes)
		}
	}
	assert.Equal(t, 1, live)
	assert.Equal(t, 1, dvr)
}

// assertForbidden checks R-SE9's answer.
func assertForbidden(t *testing.T, rec *httptest.ResponseRecorder, msg string) {
	t.Helper()
	assert.Equal(t, http.StatusForbidden, rec.Code, msg)
	assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"), msg)
	assert.Equal(t, "Content-Length, Content-Range", rec.Header().Get("Access-Control-Expose-Headers"), msg)
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"), msg)
}

func TestHTTPGateEveryFile(t *testing.T) {
	s := newGate(t, true)
	f := newFiles()
	tok := sign(t, secretA, token.Play, "cam", "v", t0.Add(time.Hour))
	paths := []string{
		"/live/cam/hls/index.m3u8", "/live/cam/cmaf/master.m3u8", "/live/cam/cmaf/v0.m3u8", "/live/cam/cmaf/index.mpd",
		"/live/cam/cmaf/init-0-1.mp4", "/live/cam/cmaf/0-5.m4s", "/live/cam/hls/5.ts",
		"/dvr/cam/hls/index.m3u8", "/dvr/cam/cmaf/0-5.m4s",
	}
	for _, p := range paths {
		for _, m := range []struct {
			method string
			hdr    []string
		}{{http.MethodGet, nil}, {http.MethodHead, nil}, {http.MethodGet, []string{"Range", "bytes=0-9"}}} {
			name := m.method + " " + p + " " + strings.Join(m.hdr, ":")
			n := f.count()
			rec := serve(t, s, f, m.method, p, "ua", viewerIP, m.hdr...)
			assertForbidden(t, rec, name)
			if m.method == http.MethodGet {
				assert.Equal(t, "forbidden\n", rec.Body.String(), name)
			}
			assert.Equal(t, n, f.count(), name+": next is not asked")
			rec = serve(t, s, f, m.method, p+"?token="+tok, "ua", viewerIP, m.hdr...)
			assert.Contains(t, []int{http.StatusOK, http.StatusPartialContent}, rec.Code, name)
		}
	}
	rec := get(t, s, f, "/live/cam/hls/6.ts?token="+tok, "nobody", "198.51.100.1:1")
	assert.Equal(t, http.StatusOK, rec.Code, "a segment with a good token and no session")
	rec = get(t, s, f, "/live/cam_720p/hls/index.m3u8?token="+tok, "ua", viewerIP)
	assert.Equal(t, http.StatusOK, rec.Code, "cam_720p with cam's token")
	rec = get(t, s, f, "/live/cam/hls/5.ts?token="+sign(t, secretA, token.Play, "cam_720p", "", t0.Add(time.Hour)), "ua", viewerIP)
	assertForbidden(t, rec, "a token of the served name is not the stream's")

	// A name the gate no longer finds is 404, counted as nothing.
	before := refusedTotal(s)
	rec = get(t, s, f, "/live/gone/hls/index.m3u8", "ua", viewerIP)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, before, refusedTotal(s))
}

// uris returns every URI of an M3U8: its URI lines and URI attributes.
func uris(t *testing.T, body string) []string {
	t.Helper()
	var out []string
	sc := bufio.NewScanner(strings.NewReader(body))
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
		case strings.HasPrefix(line, "#"):
			for _, part := range strings.Split(line, "URI=\"")[1:] {
				out = append(out, part[:strings.IndexByte(part, '"')])
			}
		default:
			out = append(out, line)
		}
	}
	return out
}

// mpdURIs returns the media and initialization values of an MPD, which
// must parse as XML.
func mpdURIs(t *testing.T, body string) []string {
	t.Helper()
	var out []string
	d := xml.NewDecoder(strings.NewReader(body))
	for {
		tk, err := d.Token()
		if err == io.EOF {
			return out
		}
		require.NoError(t, err)
		if se, ok := tk.(xml.StartElement); ok {
			for _, a := range se.Attr {
				if a.Name.Local == "media" || a.Name.Local == "initialization" {
					out = append(out, a.Value)
				}
			}
		}
	}
}

func TestHTTPRewritten(t *testing.T) {
	s := newGate(t, true)
	f := newFiles()
	tok := sign(t, secretA, token.Play, "cam", "v", t0.Add(time.Hour))
	for _, p := range []string{"/live/cam/hls/index.m3u8", "/live/cam/cmaf/master.m3u8", "/live/cam/cmaf/v0.m3u8"} {
		rec := get(t, s, f, p+"?token="+tok, "ua", viewerIP, "Range", "bytes=0-9", "If-None-Match", `"x"`)
		require.Equal(t, http.StatusOK, rec.Code, p)
		got := uris(t, rec.Body.String())
		require.NotEmpty(t, got)
		for _, u := range got {
			assert.True(t, strings.HasSuffix(u, "?token="+tok), "%s: %s", p, u)
		}
		assert.Equal(t, len(uris(t, f.bodies[p])), len(got), p)
		assert.Equal(t, rec.Body.Len(), atoi(t, rec.Header().Get("Content-Length")), p)
		assert.Empty(t, f.last().Header.Get("Range"), "Range did not reach next")
		assert.Empty(t, f.last().Header.Get("If-None-Match"))
		assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		assert.Equal(t, "no-referrer", rec.Header().Get("Referrer-Policy"))
		assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
		assert.Empty(t, rec.Header().Get("Accept-Ranges"))
		assert.Equal(t, "application/vnd.apple.mpegurl", rec.Header().Get("Content-Type"))

		head := serve(t, s, f, http.MethodHead, p+"?token="+tok, "ua", viewerIP)
		assert.Equal(t, http.StatusOK, head.Code)
		assert.Empty(t, head.Header().Values("Content-Length"), "HEAD answers without Content-Length")
		assert.Equal(t, "no-store", head.Header().Get("Cache-Control"))
	}
	rec := get(t, s, f, "/live/cam/cmaf/index.mpd?token="+tok, "ua", viewerIP)
	require.Equal(t, http.StatusOK, rec.Code)
	got := mpdURIs(t, rec.Body.String())
	assert.Equal(t, []string{"init-0-1.mp4?token=" + tok, "0-$Number$.m4s?token=" + tok}, got)
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "no-referrer", rec.Header().Get("Referrer-Policy"))
	assert.Equal(t, rec.Body.Len(), atoi(t, rec.Header().Get("Content-Length")))

	// A DVR range's 302 keeps the token in its Location: no-store, as a rewritten 200, but no Referrer-Policy,
	// which a browser would apply to the request it follows it with (TestRedirectKeepsReferer).
	rec = get(t, s, f, "/dvr/cam/cmaf/v0.m3u8?from=1764400000&token="+tok, "ua", viewerIP)
	require.Equal(t, http.StatusFound, rec.Code)
	assert.Contains(t, rec.Header().Get("Location"), "token="+tok)
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	assert.Empty(t, rec.Header().Values("Referrer-Policy"))

	// A 404 of a playlist is passed on as it is.
	rec = get(t, s, f, "/live/cam/cmaf/v9.m3u8?token="+tok, "ua", viewerIP)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.NotContains(t, rec.Body.String(), tok)

	// A token that verifies on an open stream is carried on too (F4); one
	// that does not leaves the bytes alone.
	o := newGate(t, false)
	rec = get(t, o, f, "/live/cam/hls/index.m3u8?token="+tok, "ua", viewerIP)
	assert.Contains(t, rec.Body.String(), "5.ts?token="+tok)
	rec = get(t, o, f, "/live/cam/hls/index.m3u8?token=x"+tok, "ua", viewerIP)
	assert.Equal(t, hlsIndex, rec.Body.String())
}

func atoi(t *testing.T, s string) int {
	t.Helper()
	n := 0
	require.NotEmpty(t, s)
	for _, c := range s {
		require.True(t, c >= '0' && c <= '9', s)
		n = n*10 + int(c-'0')
	}
	return n
}

func TestHTTPRewriteRefused(t *testing.T) {
	s := newGate(t, true)
	tok := sign(t, secretA, token.Play, "cam", "v", t0.Add(time.Hour))
	f := newFiles()
	f.bodies["/live/cam/cmaf/index.mpd"] = strings.Replace(cmafMPD, "<Period", "<Location>https://x/</Location><Period", 1)
	rec := get(t, s, f, "/live/cam/cmaf/index.mpd?token="+tok, "ua", viewerIP)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.NotContains(t, rec.Body.String(), "Location")
	assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
	f.bodies["/live/cam/cmaf/index.mpd"] = strings.Replace(cmafMPD, "<Period", `<PatchLocation>p.mpp</PatchLocation><Period`, 1)
	assert.Equal(t, http.StatusInternalServerError, get(t, s, f, "/live/cam/cmaf/index.mpd?token="+tok, "ua", viewerIP).Code)
	f.bodies["/live/cam/cmaf/master.m3u8"] = cmafMaster + "#EXT-X-CONTENT-STEERING:SERVER-URI=\"steer.json\"\n"
	rec = get(t, s, f, "/live/cam/cmaf/master.m3u8?token="+tok, "ua", viewerIP)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, "SERVER-URI")
	assert.NotContains(t, rec.Body.String(), "steer")
	f.bodies["/live/cam/hls/index.m3u8"] = "#EXTM3U\n" + strings.Repeat("a.ts\n", maxRewrite/5+1)
	rec = get(t, s, f, "/live/cam/hls/index.m3u8?token="+tok, "ua", viewerIP)
	assert.Equal(t, http.StatusInternalServerError, rec.Code, "a body over 4 MiB is not served unrewritten")
	_, total := s.List(Filter{})
	assert.Zero(t, total, "a 500 opens no session")
}

// HTTPWith's failed hears each 500 of the rewriter, once, with its reason,
// and nothing of an answer that is not one.
func TestHTTPWithReportsRewriteFailures(t *testing.T) {
	s := newGate(t, true)
	tok := sign(t, secretA, token.Play, "cam", "v", t0.Add(time.Hour))
	var got []string
	failed := func(why string) { got = append(got, why) }
	f := newFiles()
	send := func(w http.ResponseWriter, path string) {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path+"?token="+tok, nil)
		r.RemoteAddr = viewerIP
		s.HTTPWith(w, r, targetOf(path), f, failed)
	}
	send(httptest.NewRecorder(), "/live/cam/hls/index.m3u8")
	assert.Empty(t, got, "a playlist rewritten")
	f.bodies["/live/cam/cmaf/index.mpd"] = strings.Replace(cmafMPD, "<Period", "<Location>https://x/</Location><Period", 1)
	send(httptest.NewRecorder(), "/live/cam/cmaf/index.mpd")
	f.bodies["/live/cam/hls/index.m3u8"] = "#EXTM3U\n" + strings.Repeat("a.ts\n", maxRewrite/5+1)
	send(httptest.NewRecorder(), "/live/cam/hls/index.m3u8")
	f.bodies["/live/cam/hls/index.m3u8"] = hlsIndex
	send(&deadlineWriter{ResponseRecorder: httptest.NewRecorder(), fail: errors.New("conn gone")}, "/live/cam/hls/index.m3u8")
	assert.Equal(t, []string{RewriteContent, RewriteSize, RewriteDeadline}, got)
	send(httptest.NewRecorder(), "/live/cam/hls/5.ts")
	assert.Len(t, got, 3, "a segment is never rewritten")
}

// deadlineWriter records SetWriteDeadline and Flush and when they came.
type deadlineWriter struct {
	*httptest.ResponseRecorder
	deadlines   []time.Time
	beforeWrite bool
	wrote       bool
	flushed     int
	fail        error // SetWriteDeadline's answer
}

func (d *deadlineWriter) SetWriteDeadline(t time.Time) error {
	d.deadlines = append(d.deadlines, t)
	d.beforeWrite = !d.wrote
	return d.fail
}

func (d *deadlineWriter) WriteHeader(code int) {
	d.wrote = true
	d.ResponseRecorder.WriteHeader(code)
}

func (d *deadlineWriter) Write(p []byte) (int, error) {
	d.wrote = true
	return d.ResponseRecorder.Write(p)
}

func (d *deadlineWriter) Flush() { d.flushed++ }

func TestHTTPRewrittenDeadline(t *testing.T) {
	s := newGate(t, true)
	f := newFiles()
	tok := sign(t, secretA, token.Play, "cam", "v", t0.Add(time.Hour))
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live/cam/hls/index.m3u8?token="+tok, nil)
	w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	before := time.Now()
	s.HTTP(w, r, targetOf(r.URL.Path), f)
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, w.deadlines, 1, "the packager's deadline was set on the buffer, not here")
	assert.True(t, w.beforeWrite)
	d := w.deadlines[0]
	assert.False(t, d.Before(before.Add(rewriteWriteTimeout)), d)
	assert.False(t, d.After(time.Now().Add(rewriteWriteTimeout)), d)
}

func TestHTTPRewrittenDeadlineFails(t *testing.T) {
	s := newGate(t, true)
	f := newFiles()
	tok := sign(t, secretA, token.Play, "cam", "v", t0.Add(time.Hour))
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live/cam/hls/index.m3u8?token="+tok, nil)
	w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder(), fail: errors.New("conn gone")}
	s.HTTP(w, r, targetOf(r.URL.Path), f)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error\n", w.Body.String())
	assert.Empty(t, w.Header().Get("Referrer-Policy"), "next's headers were not copied")
	assert.Empty(t, w.Header().Get("Content-Length"))
	_, total := s.List(Filter{})
	assert.Zero(t, total, "a 500 opens no session")
}

func TestRewriteIsPerRequest(t *testing.T) {
	s := newGate(t, true)
	f := newFiles()
	t1 := sign(t, secretA, token.Play, "cam", "one", t0.Add(time.Hour))
	t2 := sign(t, secretA, token.Play, "cam", "two", t0.Add(time.Hour))
	for range 3 {
		for _, p := range []string{"/live/cam/hls/index.m3u8", "/live/cam/cmaf/index.mpd"} {
			b1 := get(t, s, f, p+"?token="+t1, "ua", "192.0.2.1:1").Body.String()
			b2 := get(t, s, f, p+"?token="+t2, "ua", "192.0.2.2:1").Body.String()
			assert.Contains(t, b1, t1)
			assert.NotContains(t, b1, t2)
			assert.Contains(t, b2, t2)
			assert.NotContains(t, b2, t1)
		}
	}
	assert.NotContains(t, f.bodies["/live/cam/hls/index.m3u8"], "token")
}

func TestHTTPKickedIs403(t *testing.T) {
	s := newGate(t, false)
	f := newFiles()
	get(t, s, f, "/live/cam/hls/index.m3u8", "ua", viewerIP)
	recs, _ := s.List(Filter{})
	require.Len(t, recs, 1)
	require.True(t, s.Kick(recs[0].ID))
	assertForbidden(t, get(t, s, f, "/live/cam/hls/index.m3u8", "ua", viewerIP), "playlist")
	assertForbidden(t, get(t, s, f, "/live/cam/hls/5.ts", "ua", viewerIP), "segment")
	assert.Equal(t, uint64(2), refusedCount(s, HLS, refuseHeld))
	_, total := s.List(Filter{})
	assert.Zero(t, total)
	s.Sweep(t0.Add(KickHold))
	assert.Equal(t, http.StatusOK, get(t, s, f, "/live/cam/hls/index.m3u8", "ua", viewerIP).Code)
	again, total := s.List(Filter{})
	require.Equal(t, 1, total)
	assert.NotEqual(t, recs[0].ID, again[0].ID)
}

func TestHTTPStatusNotCounted(t *testing.T) {
	s := newGate(t, false)
	f := newFiles()
	assert.Equal(t, http.StatusNotFound, get(t, s, f, "/live/cam/cmaf/v9.m3u8", "ua", viewerIP).Code)
	_, total := s.List(Filter{})
	assert.Zero(t, total, "a 404 opens no session")
	get(t, s, f, "/live/cam/hls/index.m3u8", "ua", viewerIP)
	s.Sweep(t0.Add(5 * time.Second))
	assert.Equal(t, http.StatusNotFound, get(t, s, f, "/live/cam/hls/404.ts", "ua", viewerIP).Code)
	assert.Equal(t, http.StatusNotFound, get(t, s, f, "/live/cam/cmaf/404.m4s", "ua", viewerIP).Code)
	recs, _ := s.List(Filter{})
	require.Len(t, recs, 1)
	assert.Equal(t, uint64(len(hlsIndex)), recs[0].Bytes)
	assert.True(t, recs[0].LastSeenAt.Equal(t0), "a 404 touches no session")
	assert.Zero(t, s.unattributed.Load())
}

func TestHTTPWriterUnwraps(t *testing.T) {
	s := newGate(t, false)
	var deadlineErr, flushErr error
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rc := http.NewResponseController(w)
		deadlineErr = rc.SetWriteDeadline(time.Now().Add(time.Second))
		_, _ = w.Write([]byte("abc"))
		flushErr = rc.Flush()
		w.(http.Flusher).Flush()
	})
	w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/live/cam/hls/5.ts", nil)
	s.HTTP(w, r, targetOf(r.URL.Path), next)
	require.NoError(t, deadlineErr)
	require.NoError(t, flushErr)
	assert.Len(t, w.deadlines, 1)
	assert.Equal(t, 2, w.flushed)
	assert.Equal(t, "abc", w.Body.String())
}

func TestHTTPNilService(t *testing.T) {
	var s *Service
	f := newFiles()
	rec := get(t, s, f, "/live/cam/hls/index.m3u8?token=x", "ua", viewerIP)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, hlsIndex, rec.Body.String())
	g, err := s.Authorize(request(HLS, "cam", "token=x", viewerIP))
	require.NoError(t, err)
	assert.Equal(t, Grant{Stream: "cam", Served: "cam", Output: HLS, Remote: g.Remote}, g)
	assert.True(t, bytes.Equal([]byte(g.Remote.String()), []byte(viewerIP)))
}

// TestHTTPTimeshiftLookup: a timeshift request and session are judged by
// TimeshiftLookup, a live one by Lookup (M6.2's R-DV15): the recording of a
// stream the live lookup no longer serves still plays, behind its own
// play_auth, and the sweep judges each session of one served name by its
// own lookup (the served state is keyed by name and timeshift).
func TestHTTPTimeshiftLookup(t *testing.T) {
	live, ts := newLookups(), newLookups()
	clk := &fakeClock{t: t0}
	s := New(Options{Lookup: live.lookup, TimeshiftLookup: ts.lookup, Now: clk.Now})
	f := newFiles()
	// sessionOf returns the live (false) or timeshift (true) session of
	// cam, if any.
	sessionOf := func(timeshift bool) (Record, bool) {
		recs, _ := s.List(Filter{Stream: "cam"})
		for _, r := range recs {
			if r.Timeshift == timeshift {
				return r, true
			}
		}
		return Record{}, false
	}

	// A live session of cam, then a timeshift one.
	require.Equal(t, http.StatusOK, get(t, s, f, "/live/cam/hls/index.m3u8", "ua", viewerIP).Code)
	require.Equal(t, http.StatusOK, get(t, s, f, "/dvr/cam/hls/index.m3u8", "ua", viewerIP).Code)
	liveRec, ok := sessionOf(false)
	require.True(t, ok)
	tsRec, ok := sessionOf(true)
	require.True(t, ok)
	assert.Equal(t, 1, ts.asked["cam"])
	s.Sweep(t0.Add(time.Second))
	_, total := s.List(Filter{})
	require.Equal(t, 2, total)

	// The live lookup fails (a stopped stream) and the timeshift lookup
	// says play_auth: the timeshift session is revoked, the live one kept.
	live.setFail("cam", true)
	ts.setPlayAuth("cam", true)
	s.Sweep(t0.Add(2 * time.Second))
	_, ok = s.Get(tsRec.ID)
	assert.False(t, ok, "the timeshift session was not revoked by its own lookup's play_auth")
	_, ok = s.Get(liveRec.ID)
	assert.True(t, ok, "the live session was judged by the timeshift lookup")
	// The requests too: live is unknown, timeshift is refused.
	assert.Equal(t, http.StatusNotFound, get(t, s, f, "/live/cam/hls/index.m3u8", "ua", viewerIP).Code)
	assertForbidden(t, get(t, s, f, "/dvr/cam/hls/index.m3u8", "ua", viewerIP), "timeshift under play_auth")

	// The reverse: a new timeshift session; then the timeshift lookup fails
	// and the live lookup says play_auth: the live session is revoked, the
	// timeshift one kept.
	live.setFail("cam", false)
	ts.setPlayAuth("cam", false)
	require.Equal(t, http.StatusOK, get(t, s, f, "/dvr/cam/hls/index.m3u8", "ua", viewerIP).Code)
	tsRec, ok = sessionOf(true)
	require.True(t, ok)
	s.Sweep(t0.Add(3 * time.Second))
	ts.setFail("cam", true)
	live.setPlayAuth("cam", true)
	s.Sweep(t0.Add(4 * time.Second))
	_, ok = s.Get(liveRec.ID)
	assert.False(t, ok, "the live session was not revoked by its own lookup's play_auth")
	_, ok = s.Get(tsRec.ID)
	assert.True(t, ok, "the timeshift session was judged by the live lookup")
	assert.Equal(t, http.StatusNotFound, get(t, s, f, "/dvr/cam/hls/index.m3u8", "ua", viewerIP).Code)
	assertForbidden(t, get(t, s, f, "/live/cam/hls/index.m3u8", "ua", viewerIP), "live under play_auth")

	// Without a TimeshiftLookup, Lookup judges both.
	live.setFail("cam", true)
	only := New(Options{Lookup: live.lookup, Now: clk.Now})
	assert.Equal(t, http.StatusNotFound, get(t, only, f, "/dvr/cam/hls/index.m3u8", "ua", viewerIP).Code)
}
