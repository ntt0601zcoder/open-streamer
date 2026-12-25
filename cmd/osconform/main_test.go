package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/datarhei/gosrt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/clock"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/flv"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	rtpmux "github.com/ntt0601zcoder/open-streamer/v2/internal/mux/rtp"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/srtout"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp/rtmptest"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// serve packages the h264_aac fixture and serves it as stream "s". edit,
// when non-nil, rewrites the file whose path ends in suffix.
func serve(t *testing.T, suffix string, edit func([]byte) []byte) string {
	t.Helper()
	return serveLang(t, suffix, edit, "")
}

// serveLang is serve with the packager's declared audio language.
func serveLang(t *testing.T, suffix string, edit func([]byte) []byte, lang string) string {
	t.Helper()
	b, err := os.ReadFile("../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	h := hub.New(hub.Options{})
	sub := h.Subscribe("pkg", 1<<16)
	now := func() time.Time { return t0 }
	// A failed input would be retried without end: fail at once instead.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, pipeline.New(h, pipeline.Options{
		Inputs: []string{"mem"},
		Open: func(context.Context, string) (ingest.Reader, error) {
			return ingest.NewTSReader(io.NopCloser(bytes.NewReader(b)), now)
		},
		Parse:    ingest.ParseDev,
		EndOnEOF: true,
		Now:      now,
		OnEvent: func(ev pipeline.Event) {
			if ev.Kind == pipeline.EventFailed {
				t.Errorf("pipeline input failed: %v", ev.Err)
				cancel()
			}
		},
	}).Run(ctx))
	h.Close()
	p := live.NewPackager(h, live.Options{Window: 100, Now: func() time.Time { return t0.Add(time.Hour) }, AudioLanguage: lang})
	p.Run(context.Background(), sub)
	next := live.Handler(func(n string) (*live.Packager, bool) { return p, n == "s" })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if edit == nil || !strings.HasSuffix(r.URL.Path, suffix) {
			next.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		w.Header().Set("Content-Type", rec.Header().Get("Content-Type"))
		w.WriteHeader(rec.Code)
		_, _ = w.Write(edit(rec.Body.Bytes()))
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/live/s/"
}

// runConform runs osconform and returns its exit status, stdout and stderr.
func runConform(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr strings.Builder
	code := run(context.Background(), args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestOsconformExitCodes(t *testing.T) {
	base := serve(t, "", nil)
	for _, p := range []string{"hls/index.m3u8", "cmaf/master.m3u8", "cmaf/index.mpd"} {
		code, out, _ := runConform(t, "-url", base+p, "-once")
		assert.Equal(t, 0, code, p)
		assert.Empty(t, out, p)
	}

	bad := serve(t, "cmaf/index.mpd", func(b []byte) []byte {
		m, err := dash.Parse(b)
		require.NoError(t, err)
		m.Periods[0].AdaptationSets[0].Representations[0].Codecs = "avc1.4d401e"
		return m.Encode()
	})
	code, out, _ := runConform(t, "-url", bad+"cmaf/index.mpd", "-once")
	assert.Equal(t, 1, code)
	assert.Equal(t, 1, strings.Count(out, "\n"), out)

	bad = serve(t, "cmaf/master.m3u8", func(b []byte) []byte {
		m, err := hls.ParseMultivariant(b)
		require.NoError(t, err)
		m.Variants[0].Codecs = "avc1.4d401e,mp4a.40.2"
		return m.Encode()
	})
	code, _, _ = runConform(t, "-url", bad+"cmaf/master.m3u8", "-once")
	assert.Equal(t, 1, code)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, "../../testdata/fixtures/h264_aac.ts")
	}))
	defer srv.Close()
	code, _, _ = runConform(t, "-url", srv.URL+"/x.ts")
	assert.Equal(t, 0, code)

	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	for _, ext := range []string{"x.m3u8", "x.mpd", "x.ts"} {
		code, _, _ = runConform(t, "-url", url+"/"+ext, "-once")
		assert.Equal(t, 2, code, ext)
	}
}

// -aligned turns on the rules that need the master's playlists to number
// their segments alike: a media playlist whose MEDIA-SEQUENCE is off by one
// passes without it and fails with it.
func TestOsconformAligned(t *testing.T) {
	base := serve(t, "", nil)
	code, out, _ := runConform(t, "-url", base+"cmaf/master.m3u8", "-once", "-aligned")
	assert.Equal(t, 0, code, out)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"cmaf/master.m3u8", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, resp.Body.Close())
	require.NoError(t, err)
	m, err := hls.ParseMultivariant(body)
	require.NoError(t, err)
	require.NotEmpty(t, m.Variants)
	bad := serve(t, "cmaf/"+m.Variants[0].URI, func(b []byte) []byte {
		pl, err := hls.ParseMedia(b)
		require.NoError(t, err)
		pl.MediaSequence++
		return pl.Encode()
	})
	code, out, _ = runConform(t, "-url", bad+"cmaf/master.m3u8", "-once")
	assert.Equal(t, 0, code, out)
	code, out, _ = runConform(t, "-url", bad+"cmaf/master.m3u8", "-once", "-aligned")
	assert.Equal(t, 1, code)
	assert.Contains(t, out, conform.RuleRenditionSequence)
}

// A server that never answers is a read error after -timeout, not a hang.
func TestOsconformTimeout(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(stop)
	for _, ext := range []string{"x.m3u8", "x.ts"} {
		start := time.Now()
		code, _, _ := runConform(t, "-url", srv.URL+"/"+ext, "-once", "-timeout", "200ms")
		assert.Equal(t, 2, code, ext)
		assert.Less(t, time.Since(start), 5*time.Second, ext)
	}
}

func TestOsconformBadArgs(t *testing.T) {
	for name, args := range map[string][]string{
		"no url":       {},
		"bad flag":     {"-nope"},
		"extra arg":    {"-url", "http://x/a.ts", "y"},
		"bad suffix":   {"-url", "http://x/a.txt"},
		"bad scheme":   {"-url", "rtmps://x/live/s"},
		"bad url":      {"-url", "http://a b/a.ts"},
		"bad duratio":  {"-url", "http://x/a.ts", "-duration", "soon"},
		"bad timeout":  {"-url", "http://x/a.ts", "-timeout", "soon"},
		"lang on ts":   {"-url", "http://x/a.ts", "-audio-language", "vi"},
		"lang on rtmp": {"-url", "rtmp://x/live/s", "-audio-language", "vi"},
		"lang on rtsp": {"-url", "rtsp://x/live/s", "-audio-language", "vi"},
		"lang on srt":  {"-url", "srt://x:9000?streamid=live/s", "-audio-language", "vi"},
	} {
		t.Run(name, func(t *testing.T) {
			code, out, errOut := runConform(t, args...)
			assert.Equal(t, 2, code)
			assert.Empty(t, out)
			if strings.HasPrefix(name, "lang on") {
				assert.Equal(t, "osconform: -audio-language applies to HLS and DASH only\n", errOut)
			}
		})
	}
}

// No message echoes an argument, a flag's value or a -url that is a path:
// each holds a temp directory's path, which appears nowhere in the output.
func TestOsconformArgsHoldNoHostPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x")
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"unknown flag": {[]string{"-" + path + ".m3u8"}, "osconform: flag provided but not defined\n"},
		"bad duration": {[]string{"-url", "http://x/a.ts", "-duration", path}, "osconform: -duration: invalid value\n"},
		"bad bool":     {[]string{"-url", "http://x/a.ts", "-once=" + path}, "osconform: -once: invalid value\n"},
		"no value":     {[]string{"-url"}, "osconform: -url: needs a value\n"},
		"extra arg":    {[]string{"-url", "http://x/a.ts", path}, "osconform: unexpected argument\n"},
		"bad language": {[]string{"-url", "http://x/a.m3u8", "-audio-language", path}, "osconform: -audio-language is not a BCP 47 tag\n"},
		"bare path":    {[]string{"-url", path + ".m3u8", "-once"}, "osconform: -url must be an http, https, rtmp, rtsp or srt URL with a host\n"},
		"bare ts":      {[]string{"-url", path + ".ts"}, "osconform: -url must be an http, https, rtmp, rtsp or srt URL with a host\n"},
		"file url":     {[]string{"-url", "file://" + path + ".mpd", "-once"}, "osconform: -url must be an http, https, rtmp, rtsp or srt URL with a host\n"},
		"no host":      {[]string{"-url", "http://" + path + ".m3u8", "-once"}, "osconform: -url must be an http, https, rtmp, rtsp or srt URL with a host\n"},
		"rtmp no host": {[]string{"-url", "rtmp:" + path}, "osconform: -url must be an http, https, rtmp, rtsp or srt URL with a host\n"},
		"srt latency":  {[]string{"-url", "srt://127.0.0.1:9?latency=" + path}, "osconform: conform: read: srt: the latency query is not a non-negative number of milliseconds\n"},
	} {
		t.Run(name, func(t *testing.T) {
			code, out, errOut := runConform(t, tc.args...)
			assert.Equal(t, 2, code)
			assert.Empty(t, out)
			assert.Equal(t, tc.want, errOut)
			assert.NotContains(t, errOut, dir)
		})
	}
	code, _, errOut := runConform(t, "-h")
	assert.Equal(t, 0, code)
	assert.Contains(t, errOut, "usage: osconform")
}

// rtmpTags returns the h264_aac fixture as our RTMP muxer sends it. When
// dropKey is set, the first video keyframe is left out.
func rtmpTags(t *testing.T, dropKey bool) []rtmp.FLVTag {
	t.Helper()
	b, err := os.ReadFile("../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	d, err := ts.NewDemuxer(bytes.NewReader(b))
	require.NoError(t, err)
	c := clock.New(clock.Options{Kinds: d.TrackKinds()})
	m := flv.NewMuxer()
	var tags []rtmp.FLVTag
	dropped := false
	add := func(frames []media.Frame) {
		for _, f := range frames {
			msgs, err := m.Frame(f)
			require.NoError(t, err)
			for _, msg := range msgs {
				if dropKey && !dropped && msg.Type == rtmp.MsgVideo {
					v, err := rtmp.ParseVideoTag(msg.Payload)
					require.NoError(t, err)
					if v.Kind == rtmp.VideoCodedFrames && v.Key {
						dropped = true
						continue
					}
				}
				tags = append(tags, rtmp.FLVTag{Type: msg.Type, Timestamp: msg.Timestamp, Data: msg.Payload})
			}
		}
	}
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		add(c.Push(f))
	}
	add(c.Flush())
	return tags
}

func TestOsconformRTMP(t *testing.T) {
	s := rtmptest.NewPlayServer(t, rtmpTags(t, false), rtmptest.PlayOptions{})
	code, out, _ := runConform(t, "-url", s.URL("live/s"))
	assert.Equal(t, 0, code)
	assert.Empty(t, out)

	s = rtmptest.NewPlayServer(t, rtmpTags(t, true), rtmptest.PlayOptions{})
	code, out, _ = runConform(t, "-url", s.URL("live/s"))
	assert.Equal(t, 1, code)
	assert.Contains(t, out, "epoch-starts-on-key")

	s = rtmptest.NewPlayServer(t, nil, rtmptest.PlayOptions{NotFound: true})
	code, _, _ = runConform(t, "-url", s.URL("live/s"))
	assert.Equal(t, 2, code)

	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	code, _, _ = runConform(t, "-url", "rtmp://"+addr+"/live/s")
	assert.Equal(t, 2, code)
}

// rtspClip plays the h264_aac fixture through our RTP muxer; noSR withholds
// the sender reports.
type rtspClip struct {
	frames []media.Frame
	descs  []rtsp.TrackDesc
	noSR   bool
}

func newRTSPClip(t *testing.T, noSR bool) *rtspClip {
	t.Helper()
	b, err := os.ReadFile("../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	d, err := ts.NewDemuxer(bytes.NewReader(b))
	require.NoError(t, err)
	c := clock.New(clock.Options{Kinds: d.TrackKinds()})
	var all []media.Frame
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		all = append(all, c.Push(f)...)
	}
	all = append(all, c.Flush()...)
	clip := &rtspClip{noSR: noSR}
	var cfgs []hub.TrackConfig
	for _, f := range all {
		if len(clip.frames) == 0 && (f.Kind() != media.KindVideo || !f.Key) {
			continue
		}
		clip.frames = append(clip.frames, f)
		seen := false
		for _, c := range cfgs {
			seen = seen || c.Track == f.Track
		}
		if !seen {
			cfgs = append(cfgs, hub.TrackConfig{Track: f.Track, Kind: f.Kind(), Config: f.Config})
		}
	}
	clip.descs, err = rtpmux.Tracks(cfgs)
	require.NoError(t, err)
	return clip
}

func (c *rtspClip) Describe(path string) ([]rtsp.TrackDesc, bool) { return c.descs, path == "live/s" }

func (c *rtspClip) Play(ctx context.Context, s *rtsp.ServerSession) {
	trs := make([]rtpmux.Track, 0, len(c.descs))
	for i, d := range c.descs {
		ssrc, _, base := s.Origin(i)
		trs = append(trs, rtpmux.Track{SDPIndex: i, HubTrack: d.ID, Desc: d, Setup: true, SSRC: ssrc, TSBase: base})
	}
	var now time.Time
	m := rtpmux.NewMuxer(trs, 0, func() time.Time { return now })
	for _, f := range c.frames {
		if ctx.Err() != nil {
			return
		}
		now = t0.Add(time.Duration(f.DTS-c.frames[0].DTS) * time.Second / media.ClockRate)
		p, reps, err := m.Frame(f)
		if err != nil || (p != nil && s.WritePackets(p.SDPIndex, p.RTP) != nil) {
			return
		}
		for _, r := range reps {
			if !c.noSR && s.WriteRTCP(r.SDPIndex, r.RTCP) != nil {
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	s.Close()
}

func serveRTSP(t *testing.T, h rtsp.Handler) string {
	t.Helper()
	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := rtsp.NewServer(h, rtsp.ServerConfig{})
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); <-done })
	return "rtsp://" + ln.Addr().String() + "/live/s"
}

func TestOsconformRTSP(t *testing.T) {
	code, out, _ := runConform(t, "-url", serveRTSP(t, newRTSPClip(t, false)), "-timeout", "10s")
	assert.Equal(t, 0, code, out)
	assert.Empty(t, out)

	code, out, _ = runConform(t, "-url", serveRTSP(t, newRTSPClip(t, true)), "-timeout", "10s")
	assert.Equal(t, 1, code)
	assert.Contains(t, out, "rtsp-sr-timely")

	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	code, _, _ = runConform(t, "-url", "rtsp://"+addr+"/live/s", "-timeout", "2s")
	assert.Equal(t, 2, code)
}

// srtPlay serves the h264_aac fixture's first GOP on an SRT output as
// stream "s", and the rest paced once a viewer is subscribed. It returns the
// listener address.
func srtPlay(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	d, err := ts.NewDemuxer(bytes.NewReader(b))
	require.NoError(t, err)
	c := clock.New(clock.Options{Kinds: d.TrackKinds()})
	var frames []media.Frame
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		frames = append(frames, c.Push(f)...)
	}
	frames = append(frames, c.Flush()...)
	split, keys := len(frames), 0
	for i, f := range frames {
		if f.Kind() == media.KindVideo && f.Key {
			if keys++; keys == 2 {
				split = i
				break
			}
		}
	}
	h := hub.New(hub.Options{})
	srv := srtout.New(func(name string) (*hub.Hub, bool) { return h, name == "s" }, srtout.Options{})
	require.NoError(t, srv.Listen("127.0.0.1:0"))
	go func() { _ = srv.Serve() }()
	for _, f := range frames[:split] {
		h.Write(f)
	}
	go func() {
		// Feed once the viewer is subscribed, paced by DTS at 4x.
		for len(h.Stats()) == 0 {
			time.Sleep(time.Millisecond)
		}
		start, base := time.Now(), frames[split].DTS
		for _, f := range frames[split:] {
			time.Sleep(time.Until(start.Add(time.Duration(float64(f.DTS-base) / media.ClockRate / 4 * float64(time.Second)))))
			h.Write(f)
		}
		h.Close()
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		h.Close()
	})
	return srv.Addr().String()
}

func TestOsconformSRT(t *testing.T) {
	addr := srtPlay(t)
	code, out, _ := runConform(t, "-url", "srt://"+addr+"?streamid=live/s&latency=500", "-timeout", "10s")
	assert.Equal(t, 0, code)
	assert.Empty(t, out)

	// A refused stream ID.
	code, _, _ = runConform(t, "-url", "srt://"+addr+"?streamid=live/nope", "-timeout", "10s")
	assert.Equal(t, 2, code)

	// A stream with packets missing: continuity gaps.
	b, err := os.ReadFile("../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	const pkt = 188
	require.Greater(t, len(b), 110*pkt)
	b = append(b[:100*pkt:100*pkt], b[103*pkt:]...)
	cfg := srt.DefaultConfig()
	ln, err := srt.Listen("srt", "127.0.0.1:0", cfg)
	require.NoError(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		req, err := ln.Accept2()
		if err != nil {
			return
		}
		conn, err := req.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for data := b; len(data) > 0; data = data[min(len(data), 1316):] {
			if _, err := conn.Write(data[:min(len(data), 1316)]); err != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
		time.Sleep(500 * time.Millisecond)
	}()
	code, out, _ = runConform(t, "-url", "srt://"+ln.Addr().String()+"?streamid=x", "-timeout", "10s")
	ln.Close()
	<-done
	assert.Equal(t, 1, code)
	assert.Contains(t, out, "ts-cc-continuous")

	// Nothing listens.
	l2, err := srt.Listen("srt", "127.0.0.1:0", srt.DefaultConfig())
	require.NoError(t, err)
	dead := l2.Addr().String()
	l2.Close()
	code, _, _ = runConform(t, "-url", "srt://"+dead+"?streamid=x", "-timeout", "1s")
	assert.Equal(t, 2, code)
}

// A .ts stream that ends before its first byte is a read error.
func TestOsconformEmptyTS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()
	code, out, _ := runConform(t, "-url", srv.URL+"/x.ts", "-timeout", "5s")
	assert.Equal(t, 2, code)
	assert.NotContains(t, out, "ts-psi-present")
}

// A .ts stream without a PAT is a violation, not a read error.
func TestOsconformNoPSI(t *testing.T) {
	b, err := os.ReadFile("../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	var data []byte
	for i := 0; i+188 <= len(b); i += 188 {
		if pid := uint16(b[i+1]&0x1f)<<8 | uint16(b[i+2]); pid != 0 {
			data = append(data, b[i:i+188]...)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) }))
	defer srv.Close()
	code, out, _ := runConform(t, "-url", srv.URL+"/x.ts", "-timeout", "5s")
	assert.Equal(t, 1, code)
	assert.Contains(t, out, "ts-psi-present")
}

// -audio-language checks the declared language of the masters and the MPD,
// and the languages read are listed on stderr.
func TestOsconformAudioLanguage(t *testing.T) {
	vi := serveLang(t, "", nil, "vi")
	en := serveLang(t, "", nil, "en")
	for _, p := range []string{"cmaf/master.m3u8", "cmaf/index.mpd"} {
		code, out, errOut := runConform(t, "-url", vi+p, "-once", "-audio-language", "vi")
		assert.Equal(t, 0, code, p)
		assert.Empty(t, out, p)
		assert.Contains(t, errOut, "osconform: audio languages: vi\n", p)

		code, out, errOut = runConform(t, "-url", en+p, "-once", "-audio-language", "vi")
		assert.Equal(t, 1, code, p)
		assert.Contains(t, out, conform.RuleAudioLanguage, p)
		assert.Contains(t, errOut, "osconform: audio languages: en\n", p)

		// Without the flag the languages are still listed.
		code, out, errOut = runConform(t, "-url", en+p, "-once")
		assert.Equal(t, 0, code, p)
		assert.Empty(t, out, p)
		assert.Contains(t, errOut, "osconform: audio languages: en\n", p)

		// A private-use tag is accepted (exit 1 for the mismatch, not 2).
		code, out, _ = runConform(t, "-url", vi+p, "-once", "-audio-language", "x-klingon")
		assert.Equal(t, 1, code, p)
		assert.Contains(t, out, conform.RuleAudioLanguage, p)
	}

	// Several languages are joined with ", ".
	both := serveLang(t, "cmaf/master.m3u8", func(b []byte) []byte {
		m, err := hls.ParseMultivariant(b)
		require.NoError(t, err)
		r := m.Renditions[0]
		r.URI, r.Default, r.Language, r.Name = "", false, "en", "audio2"
		m.Renditions = append(m.Renditions, r)
		return m.Encode()
	}, "vi")
	code, _, errOut := runConform(t, "-url", both+"cmaf/master.m3u8", "-once")
	assert.Equal(t, 0, code)
	assert.Contains(t, errOut, "osconform: audio languages: vi, en\n")

	// No language read: no line.
	_, _, errOut = runConform(t, "-url", serve(t, "", nil)+"cmaf/master.m3u8", "-once")
	assert.NotContains(t, errOut, "audio languages")

	// HLS-TS without ABR is a media playlist: no master carries a language.
	code, out, _ := runConform(t, "-url", vi+"hls/index.m3u8", "-once", "-audio-language", "vi")
	assert.Equal(t, 1, code)
	assert.Contains(t, out, conform.RuleAudioLanguage)

	for _, bad := range []string{"bad tag", "e", "vi-"} {
		code, out, errOut = runConform(t, "-url", vi+"cmaf/master.m3u8", "-once", "-audio-language", bad)
		assert.Equal(t, 2, code, bad)
		assert.Empty(t, out, bad)
		assert.Contains(t, errOut, "-audio-language", bad)
	}
}

// resetPlaylist serves an HLS-fMP4 VOD playlist v.m3u8 of the h264_aac
// fixture's video played twice: the second run starts at stream time 0 again
// after a discontinuity, with a program date-time after the first run's end.
func resetPlaylist(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	d, err := ts.NewDemuxer(bytes.NewReader(b))
	require.NoError(t, err)
	c := clock.New(clock.Options{Kinds: d.TrackKinds()})
	var video []media.Frame
	keep := func(fs []media.Frame) {
		for _, f := range fs {
			if f.Kind() == media.KindVideo {
				video = append(video, f)
			}
		}
	}
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		keep(c.Push(f))
	}
	keep(c.Flush())
	var cuts []int
	for i, f := range video {
		if f.Key {
			cuts = append(cuts, i)
		}
	}
	require.GreaterOrEqual(t, len(cuts), 3)
	cfg := video[0].Config
	init, err := fmp4.Init(cfg)
	require.NoError(t, err)
	files := map[string][]byte{"/init.mp4": init}
	pl := hls.MediaPlaylist{Version: 7, TargetDuration: 2, Type: "VOD", Ended: true}
	var end time.Duration
	for run := range 2 {
		for i := 0; i+1 < 3; i++ {
			n := len(pl.Segments)
			data, tm, err := fmp4.Segment(video[cuts[i]:cuts[i+1]], cfg, uint32(n+1))
			require.NoError(t, err)
			name := strconv.Itoa(n) + ".m4s"
			files["/"+name] = data
			s := hls.Segment{URI: name, Map: "init.mp4", Duration: media.ToDuration(media.SampleTime(int64(tm.Duration), int(fmp4.Timescale(cfg))))}
			if i == 0 {
				s.Discontinuity, s.ProgramDateTime = run > 0, t0.Add(end+time.Second)
			}
			end += s.Duration
			pl.Segments = append(pl.Segments, s)
		}
	}
	files["/v.m3u8"] = pl.Encode()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v.m3u8"
}

// -time-resets accepts media time starting again at a discontinuity and
// prints the resets counted; it applies to HLS and DASH only.
func TestTimeResetsFlag(t *testing.T) {
	u := resetPlaylist(t)
	code, out, errOut := runConform(t, "-url", u, "-time-resets")
	assert.Equal(t, 0, code, out)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "osconform: 1 time reset\n")

	code, out, errOut = runConform(t, "-url", u)
	assert.Equal(t, 1, code)
	assert.Contains(t, out, conform.RuleDTS)
	assert.NotContains(t, errOut, "time reset")

	code, _, errOut = runConform(t, "-url", serve(t, "", nil)+"cmaf/index.mpd", "-once", "-time-resets")
	assert.Equal(t, 0, code)
	assert.Contains(t, errOut, "osconform: 0 time resets\n")

	for _, bad := range []string{"http://x/a.ts", "rtmp://x/live/s", "rtsp://x/live/s", "srt://x:9000?streamid=live/s"} {
		code, out, errOut := runConform(t, "-url", bad, "-time-resets")
		assert.Equal(t, 2, code, bad)
		assert.Empty(t, out, bad)
		assert.Equal(t, "osconform: -time-resets applies to HLS and DASH only\n", errOut, bad)
	}
}

// -timeshift-depth judges a dynamic MPD's timeShiftBufferDepth; it applies to
// DASH only.
func TestTimeshiftDepthFlag(t *testing.T) {
	base := serve(t, "", nil)
	code, out, _ := runConform(t, "-url", base+"cmaf/index.mpd", "-once", "-timeshift-depth")
	assert.Equal(t, 0, code, out)

	shallow := serve(t, "cmaf/index.mpd", func(b []byte) []byte {
		m, err := dash.Parse(b)
		require.NoError(t, err)
		m.TimeShiftBufferDepth = dash.Duration(time.Second)
		return m.Encode()
	})
	code, out, _ = runConform(t, "-url", shallow+"cmaf/index.mpd", "-once", "-timeshift-depth")
	assert.Equal(t, 1, code)
	assert.Contains(t, out, conform.RuleTimeshiftDepth)
	code, _, _ = runConform(t, "-url", shallow+"cmaf/index.mpd", "-once")
	assert.Equal(t, 0, code)

	for _, bad := range []string{"http://x/a.m3u8", "http://x/a.ts", "rtmp://x/live/s"} {
		code, out, errOut := runConform(t, "-url", bad, "-timeshift-depth")
		assert.Equal(t, 2, code, bad)
		assert.Empty(t, out, bad)
		assert.Equal(t, "osconform: -timeshift-depth applies to DASH only\n", errOut, bad)
	}
}
