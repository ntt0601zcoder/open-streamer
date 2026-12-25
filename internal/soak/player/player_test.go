package player

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4/fmp4test"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp/rtmptest"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/tlstest"
)

func TestNewRefuses(t *testing.T) {
	for _, u := range []string{"://k3y", "ftp://127.0.0.1/k3y.ts", "http://127.0.0.1/k3y", "http://127.0.0.1/k3y%zz.ts"} {
		p, err := New(Target{URL: u})
		require.Error(t, err)
		assert.Nil(t, p)
		assert.NotContains(t, err.Error(), "k3y")
	}
}

func TestTargetDefaults(t *testing.T) {
	d := Target{}.withDefaults()
	assert.Equal(t, 10*time.Second, d.Every)
	assert.Equal(t, 15*time.Second, d.ReadTimeout)
	assert.Equal(t, 15*time.Second, Target{ReadTimeout: time.Minute}.withDefaults().ReadTimeout, "at most")
	assert.Equal(t, time.Second, Target{ReadTimeout: time.Second}.withDefaults().ReadTimeout)
}

// A player whose peer goes silent reports on, and after its read timeout
// connects again.
func TestPlayerReportsWhileBlocked(t *testing.T) {
	quiet, _ := srtPeer(t, "live/s", "", nil)
	for name, address := range map[string]string{
		"rtmp": rtmptest.NewPlayServer(t, nil, rtmptest.PlayOptions{Hold: true}).URL("live/s"),
		"rtsp": rtspPeer(t),
		"srt":  quiet + "?streamid=live/s",
		"http": tsServer(t, []byte{0}, 0, nil),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := start(t, Target{URL: address, Every: 100 * time.Millisecond, ReadTimeout: time.Second})
			failed := r.until("the timeout", func(p soak.Progress) bool { return p.Errors == 1 })
			assert.Equal(t, "timeout", failed.Err)
			var blocked []soak.Progress
			for _, p := range r.all() {
				if p.Errors == 0 && p.Connected {
					blocked = append(blocked, p)
				}
			}
			// Ten reports in the second; a loaded host may hold some back.
			assert.GreaterOrEqual(t, len(blocked), 5)
			for _, p := range blocked {
				assert.Zero(t, p.Units)
				assert.Empty(t, p.Err)
			}
			up := r.until("the next connection", func(p soak.Progress) bool { return p.Reconnects == 1 })
			assert.True(t, up.Connected || up.Errors > 1)
		})
	}
}

func TestDropReconnects(t *testing.T) {
	var conns atomic.Int64
	body := newTSOut(t).frames(second, 25, false).buf.Bytes()
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		conns.Add(1)
		_, _ = w.Write(body)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}) + "/s.ts"
	r := start(t, Target{URL: url})
	r.until("the first connection", units(50))
	dropped := time.Now()
	r.p.Drop()
	p := r.until("it plays again", units(100))
	assert.Less(t, p.At.Sub(dropped), 2*time.Second)
	assert.Zero(t, p.Reconnects)
	assert.Zero(t, p.Errors)
	assert.EqualValues(t, 2, conns.Load())
	r.stop()
	r.p.Drop() // after the end it does nothing
}

// A Drop during the wait after an error connects at once; the error keeps
// its reconnect.
func TestDropDuringWait(t *testing.T) {
	l, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	r := start(t, Target{URL: "http://" + addr + "/s.ts"})
	p := r.until("the refusal", func(p soak.Progress) bool { return p.Errors == 1 })
	assert.Equal(t, "refused", p.Err)
	at := time.Now()
	r.p.Drop()
	p = r.until("another try", func(p soak.Progress) bool { return p.Errors == 2 })
	assert.Less(t, p.At.Sub(at), retryAfter)
	assert.Zero(t, p.Reconnects)
}

// A Drop while a session that failed is on its way out ends the wait that
// follows, and not the session after it.
func TestDropBetweenSessions(t *testing.T) {
	p, err := newPlayer(Target{URL: tsServer(t, []byte{0}, 0, nil), ReadTimeout: 200 * time.Millisecond})
	require.NoError(t, err)
	require.ErrorIs(t, p.session(t.Context(), func() {}), errStalled)
	p.Drop()
	began := time.Now()
	p.pause(t.Context(), wait)
	assert.Less(t, time.Since(began), wait/2)
	require.ErrorIs(t, p.session(t.Context(), func() {}), errStalled)
}

// An error shows until there is a connection again, or once when that came
// before the next report, and not in the pause of a later planned reconnect.
func TestProgressErr(t *testing.T) {
	p, err := newPlayer(Target{URL: "http://h/s.ts"})
	require.NoError(t, err)
	var reported uint64
	at := time.Now()
	assert.Empty(t, p.progress(at, &reported).Err)
	p.c.err.Store("eof")
	p.c.errors.Add(1)
	p.c.failing.Store(true)
	assert.Equal(t, "eof", p.progress(at, &reported).Err)
	assert.Equal(t, "eof", p.progress(at, &reported).Err)
	p.c.failing.Store(false)
	assert.Empty(t, p.progress(at, &reported).Err, "connected, or dropped")
	p.c.errors.Add(1)
	assert.Equal(t, "eof", p.progress(at, &reported).Err, "over before the report")
	assert.Empty(t, p.progress(at, &reported).Err)
}

func TestTokenRemintAt75Percent(t *testing.T) {
	at := time.Unix(1000, 0)
	assert.Equal(t, at.Add(30*time.Second), renewAt(at, at.Add(40*time.Second)))

	// The same with a life of 2 s, played: the second mint fails once.
	var mu sync.Mutex
	var minted []time.Time
	refused := false
	var asked []string
	body := newTSOut(t).frames(second, 25, false).buf.Bytes()
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.RawQuery)
		mu.Unlock()
		_, _ = w.Write(body)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}) + "/s.ts?x=1"
	r := start(t, Target{URL: url, Token: func(context.Context) (string, time.Time, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(minted) == 1 && !refused {
			refused = true
			return "", time.Time{}, errors.New("not now")
		}
		minted = append(minted, time.Now())
		life := 2 * time.Second
		if len(minted) > 1 {
			life = time.Hour
		}
		return "tok+" + string(rune('a'+len(minted)-1)), time.Now().Add(life), nil
	}})
	p := r.until("the second connection", units(100))
	assert.Zero(t, p.Reconnects)
	assert.Zero(t, p.Errors)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, minted, 2)
	assert.True(t, refused)
	// Not before that; a loaded host may take any time longer.
	assert.Greater(t, minted[1].Sub(minted[0]), 1600*time.Millisecond, "1.5 s, and a tenth of its life for the second try")
	assert.Equal(t, []string{"x=1&token=tok%2Ba", "x=1&token=tok%2Bb"}, asked)
}

// Over HLS and DASH a new token needs no new session: the next playlist
// request carries it, no segment is fetched twice, and the time check goes on,
// so that a jump across it is seen.
func TestTokenRemintInPlace(t *testing.T) {
	const length = 50 * 1920
	hlsList := func(n int) []byte {
		segs := make([]hls.Segment, 0, n)
		for i := range n {
			segs = append(segs, hls.Segment{URI: fmt.Sprintf("a-%03d.m4s?token=TOK", i+1), Map: "i.mp4?token=TOK"})
		}
		return list(0, segs...)
	}
	mpd := func(n int) []byte {
		r := rep("a", 1, []dash.S{seg(0), seg(ten), seg(2*ten + 20*48000)}[:n]...)
		r.SegmentTemplate.Initialization += "?token=TOK"
		r.SegmentTemplate.Media += "?token=TOK"
		return manifest(12*time.Second, 7*time.Second, period("e1", 0, r))
	}
	for name, tc := range map[string]struct {
		path, live string // what is asked for, and what then lists a third segment
		body       func(n int) []byte
		length     int64
		frames     int
	}{
		"hls":  {"/x.m3u8", "/v.m3u8", hlsList, length, 50},
		"dash": {"/x.mpd", "/x.mpd", mpd, ten * 90 / 48, ten / 1024},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFiles()
			f.set("/x.m3u8", master("v.m3u8?token=TOK"))
			f.set("/i.mp4", initOf(t, aacConfig(t)))
			for i, at := range []int64{0, tc.length, 2*tc.length + 20*second} {
				f.set(fmt.Sprintf("/a-%03d.m4s", i+1), aacSegment(t, at, tc.frames))
			}
			f.set(tc.live, tc.body(2))
			var mu sync.Mutex
			var asked []string // "path token"
			tokens := 0
			url := serve(t, func(w http.ResponseWriter, r *http.Request) {
				tok := r.URL.Query().Get("token")
				mu.Lock()
				asked = append(asked, r.URL.Path+" "+tok)
				mu.Unlock()
				w = tokenWriter{w, tok}
				f.ServeHTTP(w, r)
			}) + tc.path
			r := start(t, Target{URL: url, Token: func(context.Context) (string, time.Time, error) {
				mu.Lock()
				defer mu.Unlock()
				tokens++
				life := time.Second
				if tokens > 2 {
					life = time.Hour
				}
				return "t" + strconv.Itoa(tokens), time.Now().Add(life), nil
			}})
			saw := func(what string) func() bool {
				return func() bool {
					mu.Lock()
					defer mu.Unlock()
					return slices.Contains(asked, what)
				}
			}
			require.Eventually(t, saw(tc.live+" t3"), wait, 5*time.Millisecond, "the third token")
			f.set(tc.live, tc.body(3))
			p := r.until("the third segment", units(3))
			assert.EqualValues(t, 3, p.Units)
			assert.EqualValues(t, 1, p.Jumps)
			assert.Zero(t, p.Errors, p.Err)
			assert.Greater(t, p.SessionAge, 1.4, "one session")

			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, 3, tokens)
			var media []string
			for _, a := range asked {
				if !strings.HasPrefix(a, tc.path) && !strings.HasPrefix(a, tc.live) {
					media = append(media, a)
				}
			}
			assert.Equal(t, []string{"/i.mp4 t1", "/a-001.m4s t1", "/a-002.m4s t1", "/a-003.m4s t3"}, media)
		})
	}
}

// tokenWriter writes a token where a body says TOK, as the server does in
// the playlists and the manifests that it sends.
type tokenWriter struct {
	http.ResponseWriter
	token string
}

func (w tokenWriter) Write(b []byte) (int, error) {
	_, err := w.ResponseWriter.Write(bytes.ReplaceAll(b, []byte("TOK"), []byte(w.token)))
	return len(b), err
}

// A refusal once the token has expired is the token's doing.
func TestTokenExpired(t *testing.T) {
	f := newFiles()
	base := serve(t, f.ServeHTTP)
	for ago, want := range map[time.Duration]string{time.Second: "token-expired", -time.Hour: "http-4xx"} {
		mint := func(context.Context) (string, time.Time, error) { return "t", time.Now().Add(-ago), nil }
		p := start(t, Target{URL: base + "/x.m3u8", Token: mint}).
			until("the refusal", func(p soak.Progress) bool { return p.Errors > 0 })
		assert.Equal(t, want, p.Err)
		w := Churn(context.Background(), Target{URL: base + "/x.m3u8", Token: mint}, ChurnOptions{Duration: time.Second})
		assert.Equal(t, want, w.Err)
	}
	// It is the token that the request carried, not one minted since.
	p, err := newPlayer(Target{URL: base + "/x.m3u8", Token: func(context.Context) (string, time.Time, error) {
		return "old", time.Now().Add(-time.Second), nil
	}})
	require.NoError(t, err)
	p.kind.play = func(_ context.Context, s *session) error {
		assert.Contains(t, s.address(), "token=old")
		s.grant.Store(&grant{address: base, tok: token{value: "new", expiry: time.Now().Add(time.Hour)}})
		return &statusError{code: http.StatusForbidden}
	}
	assert.Equal(t, "token-expired", Category(p.session(context.Background(), func() {})))

	assert.Equal(t, errStalled, token{value: "t", expiry: time.Unix(1, 0)}.refused(errStalled), "a stall is not the token's")

	// A token that cannot be had is an error of its own, without its text.
	r := start(t, Target{URL: base + "/x.m3u8", Token: func(context.Context) (string, time.Time, error) {
		return "", time.Time{}, errors.New("status 503")
	}})
	none := r.until("no token", func(p soak.Progress) bool { return p.Errors > 0 })
	assert.Equal(t, "http-5xx", none.Err)
}

func TestWithToken(t *testing.T) {
	for in, want := range map[string]string{
		"http://h/live/s/hls/index.m3u8":      "http://h/live/s/hls/index.m3u8?token=a%2Fb",
		"rtsp://h/live/s?transport=udp":       "rtsp://h/live/s?transport=udp&token=a%2Fb",
		"rtmp://h/live/s":                     "rtmp://h/live/s?token=a%2Fb",
		"srt://h:1?streamid=live/s":           "srt://h:1?streamid=live%2Fs%3Ftoken%3Da%252Fb",
		"srt://h:1?streamid=live/s?x=1&z=pas": "srt://h:1?streamid=live%2Fs%3Fx%3D1%26token%3Da%252Fb&z=pas",
	} {
		got, err := withToken(in, "a/b")
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	_, err := withToken("://k3y", "t")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "k3y")
}

// churnSite serves an HLS stream of sound whose EXTINFs are right, or 200 ms
// off, and counts its connections.
type churnSite struct {
	*files
	url  string
	open atomic.Int64
}

func newChurnSite(t *testing.T, off time.Duration) *churnSite {
	t.Helper()
	s := &churnSite{files: newFiles()}
	p := hls.MediaPlaylist{Version: 7, TargetDuration: 1}
	const frames, length = 45, 45 * 1920
	for i := range 4 {
		name := string(rune('0'+i)) + ".m4s"
		s.set("/"+name, aacSegment(t, int64(i)*length, frames))
		p.Segments = append(p.Segments, hls.Segment{URI: name, Map: "i.mp4", Duration: 960*time.Millisecond + off})
	}
	s.set("/i.mp4", initOf(t, aacConfig(t)))
	s.set("/x.m3u8", p.Encode())
	srv := httptest.NewUnstartedServer(s.files)
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		switch st {
		case http.StateNew:
			s.open.Add(1)
		case http.StateClosed, http.StateHijacked:
			s.open.Add(-1)
		case http.StateActive, http.StateIdle:
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	s.url = srv.URL + "/x.m3u8"
	return s
}

func TestUserAgents(t *testing.T) {
	s := newChurnSite(t, 0)
	r := start(t, Target{Row: "out-hls-ts", URL: s.url})
	r.until("segments", units(3))
	assert.Equal(t, []string{"ossoak-player/out-hls-ts"}, s.agents())
	other := start(t, Target{Row: "out-hls-cmaf", URL: s.url})
	other.until("segments", units(3))
	assert.Equal(t, []string{PlayerAgent("out-hls-cmaf"), PlayerAgent("out-hls-ts")}, s.agents())
	r.stop()
	other.stop()
	require.Eventually(t, func() bool { return s.open.Load() == 0 }, wait, time.Millisecond, "a player closes its connections")

	churned := func() []string {
		s.forget()
		w := Churn(context.Background(), Target{Row: "out-hls-ts", URL: s.url}, ChurnOptions{Duration: 2 * time.Second})
		require.Empty(t, w.Err)
		require.Eventually(t, func() bool { return s.open.Load() == 0 }, time.Second, time.Millisecond, "a window leaves no connection")
		return s.agents()
	}
	one, two := churned(), churned()
	require.Len(t, one, 1, "playlists and segments alike")
	require.Len(t, two, 1)
	assert.True(t, strings.HasPrefix(one[0], "ossoak-churn/"))
	assert.NotEqual(t, one, two)

	// An agent of the caller's stays, and so does a client of its own.
	s.forget()
	hc := &http.Client{Transport: http.DefaultTransport, Timeout: time.Nanosecond}
	w := Churn(context.Background(), Target{URL: s.url, UserAgent: "mine", HTTP: hc}, ChurnOptions{Duration: time.Second})
	assert.Empty(t, w.Err)
	assert.Equal(t, []string{"mine"}, s.agents())
}

func TestPlayerHTTPS(t *testing.T) {
	ca := tlstest.NewCA(t)
	srv := httptest.NewUnstartedServer(newChurnSite(t, 0).files)
	srv.TLS = ca.Server(t)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	p := start(t, Target{URL: srv.URL + "/x.m3u8", TLS: ca.Client()}).until("segments", units(3))
	assert.Zero(t, p.Errors, p.Err)
	p = start(t, Target{URL: srv.URL + "/x.m3u8"}).until("no CA", func(p soak.Progress) bool { return p.Errors > 0 })
	assert.Equal(t, "tls", p.Err)
}

func TestChurnBounded(t *testing.T) {
	// 3.84 s of media, and the playlist never grows nor ends.
	s := newChurnSite(t, 200*time.Millisecond)
	w := Churn(context.Background(), Target{Row: "play-s-hls", URL: s.url}, ChurnOptions{Duration: 3 * time.Second})
	assert.Equal(t, "play-s-hls", w.Row)
	assert.Equal(t, map[string]int{"extinf-matches": 4}, w.Rules)
	assert.Equal(t, 180, w.Frames)
	assert.Empty(t, w.Err)
	assert.WithinDuration(t, time.Now(), w.At.Add(w.Dur), 5*time.Second)

	began := time.Now()
	w = Churn(context.Background(), Target{URL: s.url}, ChurnOptions{Duration: 5 * time.Second})
	assert.Less(t, time.Since(began), 10*time.Second)
	assert.Equal(t, "timeout", w.Err)
	assert.Nil(t, w.Rules)

	l, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	for _, u := range []string{
		"http://" + addr + "/s.ts", "http://" + addr + "/s.mpd", "http://" + addr + "/s.m3u8",
		"rtmp://" + addr + "/live/s", "rtsp://" + addr + "/live/s?transport=udp",
	} {
		began = time.Now()
		w = Churn(context.Background(), Target{URL: u}, ChurnOptions{Duration: 10 * time.Second})
		assert.Equal(t, "refused", w.Err, u)
		assert.Less(t, time.Since(began), 5*time.Second, u)
	}
	assert.Equal(t, "other", Churn(context.Background(), Target{URL: "ftp://h/s"}, ChurnOptions{}).Err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Equal(t, "canceled", Churn(ctx, Target{URL: s.url}, ChurnOptions{Duration: time.Second}).Err)
}

// The options of a row's policy reach the reader.
func TestChurnPolicy(t *testing.T) {
	f := newFiles()
	f.set("/i.mp4", initOf(t, aacConfig(t)))
	f.set("/0.m4s", aacSegment(t, 100*second, 45))
	f.set("/1.m4s", aacSegment(t, 0, 45))
	at := time.Unix(1000, 0)
	p := hls.MediaPlaylist{Version: 7, TargetDuration: 1, Ended: true, Segments: []hls.Segment{
		{URI: "0.m4s", Map: "i.mp4", Duration: 960 * time.Millisecond, ProgramDateTime: at},
		{URI: "1.m4s", Map: "i.mp4", Duration: 960 * time.Millisecond, ProgramDateTime: at.Add(time.Second), Discontinuity: true},
	}}
	f.set("/x.m3u8", p.Encode())
	u := serve(t, f.ServeHTTP) + "/x.m3u8"
	w := Churn(context.Background(), Target{URL: u}, ChurnOptions{Duration: time.Second, Policy: soak.ChurnPolicy{TimeResets: true}})
	assert.Empty(t, w.Err)
	assert.Nil(t, w.Rules)
	assert.Equal(t, 1, w.Resets)
	w = Churn(context.Background(), Target{URL: u}, ChurnOptions{Duration: time.Second, AudioLanguage: "vi"})
	assert.Contains(t, w.Rules, "audio-language")
	assert.Contains(t, w.Rules, "epoch-monotonic")

	window := func(path string, policy soak.ChurnPolicy) soak.Window {
		w := Churn(context.Background(), Target{URL: strings.TrimSuffix(u, "/x.m3u8") + path}, ChurnOptions{Duration: time.Second, Policy: policy})
		assert.Empty(t, w.Err, path)
		return w
	}
	ended := func(first uint64, segs ...hls.Segment) []byte {
		return hls.MediaPlaylist{Version: 7, TargetDuration: 1, MediaSequence: first, Ended: true, Segments: segs}.Encode()
	}

	// Sound that starts 400 ms after the pictures.
	av1 := fmp4test.AV1Frames(t, "../../../testdata/fixtures/av1_320.obu", 0, 0)[:25]
	pictures, _, err := fmp4.Segment(av1, av1[0].Config, 1)
	require.NoError(t, err)
	video, err := media.CodecString(av1[0].Config)
	require.NoError(t, err)
	audio, err := media.CodecString(aacConfig(t))
	require.NoError(t, err)
	f.set("/av1.mp4", initOf(t, av1[0].Config))
	f.set("/v.m4s", pictures)
	f.set("/late.m4s", aacSegment(t, av1[0].PTS+36000, 45))
	f.set("/v.m3u8", ended(0, hls.Segment{URI: "v.m4s", Map: "av1.mp4", Duration: time.Second}))
	f.set("/late.m3u8", ended(0, hls.Segment{URI: "late.m4s", Map: "i.mp4", Duration: 960 * time.Millisecond}))
	f.set("/av.m3u8", hls.MultivariantPlaylist{
		Version:    7,
		Renditions: []hls.Rendition{{Type: "AUDIO", GroupID: "a", Name: "a", URI: "late.m3u8"}},
		Variants: []hls.Variant{{
			URI: "v.m3u8", Audio: "a", Bandwidth: 1e9, Codecs: video + "," + audio,
		}},
	}.Encode())
	assert.Equal(t, map[string]int{"track-start-offset": 1}, window("/av.m3u8", soak.ChurnPolicy{}).Rules)
	assert.Nil(t, window("/av.m3u8", soak.ChurnPolicy{MaxStartOffset: 36000}).Rules)

	// Two variants that number one segment differently.
	one := hls.Segment{URI: "0.m4s", Map: "i.mp4", Duration: 960 * time.Millisecond}
	f.set("/v4.m3u8", ended(4, one))
	f.set("/v5.m3u8", ended(5, one))
	f.set("/two.m3u8", master("v4.m3u8", "v5.m3u8"))
	assert.NotContains(t, window("/two.m3u8", soak.ChurnPolicy{}).Rules, "rendition-sequence")
	assert.Contains(t, window("/two.m3u8", soak.ChurnPolicy{Aligned: true}).Rules, "rendition-sequence")
}

// A window trusts the target's CA, outside HTTP too, and gives up on a
// server that hangs after the target's read timeout, not after its own end.
func TestChurnTarget(t *testing.T) {
	tags := make([]rtmp.FLVTag, 0, 51)
	tags = append(tags, rtmp.FLVTag{Type: rtmp.FLVAudio, Data: []byte{0xaf, 0, 0x11, 0x90}})
	for i := range uint32(50) {
		tags = append(tags, aac(i*1024/48))
	}
	ca := tlstest.NewCA(t)
	s := rtmptest.NewPlayServer(t, tags, rtmptest.PlayOptions{TLS: ca.Server(t)})
	w := Churn(context.Background(), Target{URL: s.URL("live/s"), TLS: ca.Client()}, ChurnOptions{Duration: time.Second})
	assert.Empty(t, w.Err)
	assert.Positive(t, w.Frames)
	w = Churn(context.Background(), Target{URL: s.URL("live/s")}, ChurnOptions{Duration: time.Second})
	assert.Equal(t, "tls", w.Err)

	hangs := serve(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	w = Churn(context.Background(), Target{URL: hangs + "/x.m3u8", ReadTimeout: 300 * time.Millisecond}, ChurnOptions{Duration: wait})
	assert.Equal(t, "timeout", w.Err)
	assert.Less(t, w.Dur, wait/2)
}

func TestBurst(t *testing.T) {
	spread := burstSpread
	burstSpread = time.Second
	t.Cleanup(func() { burstSpread = spread })
	assert.LessOrEqual(t, spread+2*time.Second+maxReadTimeout, time.Minute)

	s := newChurnSite(t, 0)
	began := time.Now()
	ok, failed := Burst(context.Background(), Target{Row: "out-hls-ts", URL: s.url, UserAgent: "mine"}, 30, 2*time.Second)
	assert.Equal(t, 30, ok)
	assert.Zero(t, failed)
	assert.Less(t, time.Since(began), time.Minute)
	assert.GreaterOrEqual(t, time.Since(began), 2*time.Second)
	agents := s.agents()
	assert.Len(t, agents, 30)
	assert.False(t, slices.ContainsFunc(agents, func(a string) bool { return !strings.HasPrefix(a, "ossoak-churn/") }))
	require.Eventually(t, func() bool { return s.open.Load() == 0 }, time.Second, time.Millisecond, "a burst leaves no connection")

	// No session: a refusal, no media, headers alone, no address, no time left.
	silent := tsServer(t, []byte{0}, 0, nil)
	header := rtmptest.NewPlayServer(t, []rtmp.FLVTag{{Type: rtmp.FLVAudio, Data: []byte{0xaf, 0, 0x11, 0x90}}}, rtmptest.PlayOptions{Hold: true})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, tc := range map[string]struct {
		ctx context.Context
		url string
	}{
		"refused": {context.Background(), s.url + "x.m3u8"},
		"silent":  {context.Background(), silent},
		"headers": {context.Background(), header.URL("live/s")},
		"no URL":  {context.Background(), "ftp://h/s"},
		"over":    {ctx, s.url},
	} {
		ok, failed = Burst(tc.ctx, Target{URL: tc.url, ReadTimeout: time.Second}, 2, 100*time.Millisecond)
		assert.Zero(t, ok, name)
		assert.Equal(t, 2, failed, name)
	}
}

// What a window writes into the ledger never holds the URL it read.
func TestChurnNeverQuotes(t *testing.T) {
	f := newFiles()
	base := serve(t, f.ServeHTTP)
	f.set("/k3y/bad.m3u8", []byte("k3y"))
	for _, path := range []string{"/k3y/none.m3u8", "/k3y/bad.m3u8", "/k3y/none.ts", "/k3y/none.mpd"} {
		w := Churn(context.Background(), Target{Row: "out-srt-pass", URL: base + path + "?token=k3y"}, ChurnOptions{Duration: time.Second})
		b, err := json.Marshal(w)
		require.NoError(t, err)
		assert.NotContains(t, string(b), "k3y")
		assert.NotContains(t, string(b), "127.0.0.1")
		assert.NotEmpty(t, w.Err)
	}
}
