package ingest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// The header values of these tests. hdrSecret is the one no error and no stat may hold.
const (
	hdrBearer = "Bearer T"
	hdrSecret = "WRONGSECRET"
)

func hdrURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	require.NoError(t, err)
	return u
}

// hdrFixture is h264_aac.ts, and the number of frames it demuxes to.
func hdrFixture(t *testing.T) (data []byte, frames int) {
	t.Helper()
	data, err := os.ReadFile(fixturePath("h264_aac.ts"))
	require.NoError(t, err)
	d, err := ts.NewDemuxer(bytes.NewReader(data))
	require.NoError(t, err)
	for {
		_, err := d.Read()
		if errors.Is(err, io.EOF) {
			return data, frames
		}
		require.NoError(t, err)
		frames++
	}
}

// hdrCut cuts data into three packet-aligned parts; only the first starts with the tables.
func hdrCut(data []byte) [3][]byte {
	pkts := len(data) / 188
	var out [3][]byte
	for i := range out {
		out[i] = data[pkts*i/3*188 : pkts*(i+1)/3*188]
	}
	return out
}

// hdrPlaylist lists uris, one second each.
func hdrPlaylist(ended bool, uris ...string) []byte {
	pl := hls.MediaPlaylist{Version: 3, TargetDuration: 1, Ended: ended}
	for _, u := range uris {
		pl.Segments = append(pl.Segments, hls.Segment{URI: u, Duration: time.Second})
	}
	return pl.Encode()
}

// hdrFrames reads r until its first error that is no discontinuity, and returns the number of frames and that error.
func hdrFrames(r Reader) (int, error) {
	n := 0
	for {
		_, err := r.Read()
		switch {
		case errors.Is(err, ErrDiscontinuity):
		case err != nil:
			return n, err
		default:
			n++
		}
	}
}

// hdrSeen is one request a fakeOrigin was given.
type hdrSeen struct {
	url    string
	header http.Header
}

// fakeOrigin is an http.RoundTripper that answers from a table of URLs, without a network, and records the headers
// of each request: the hosts of its URLs need no DNS.
type fakeOrigin struct {
	mu     sync.Mutex
	seen   []hdrSeen
	answer func(u string, nth int) (status int, location string, body []byte) // nth: this URL's request count, from 0
	count  map[string]int
}

func (f *fakeOrigin) RoundTrip(req *http.Request) (*http.Response, error) {
	u := req.URL.String()
	f.mu.Lock()
	f.seen = append(f.seen, hdrSeen{url: u, header: req.Header.Clone()})
	if f.count == nil {
		f.count = map[string]int{}
	}
	nth := f.count[u]
	f.count[u]++
	f.mu.Unlock()
	status, location, body := f.answer(u, nth)
	resp := &http.Response{
		StatusCode: status, Status: http.StatusText(status), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: req,
	}
	if location != "" {
		resp.Header.Set("Location", location)
	}
	return resp, nil
}

// requests returns the requests whose URL starts with prefix.
func (f *fakeOrigin) requests(prefix string) []hdrSeen {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []hdrSeen
	for _, s := range f.seen {
		if strings.HasPrefix(s.url, prefix) {
			out = append(out, s)
		}
	}
	return out
}

// hdrBoth asserts that every request of reqs, at least one, carries the two headers of hdrInput under their canonical
// names.
func hdrBoth(t *testing.T, reqs []hdrSeen) {
	t.Helper()
	require.NotEmpty(t, reqs)
	for _, s := range reqs {
		assert.Equal(t, []string{hdrBearer}, s.header["Authorization"], s.url)
		assert.Equal(t, []string{"1"}, s.header["X-Extra"], s.url)
	}
}

// hdrNone asserts that no request of reqs, at least one, carries either header, under any spelling.
func hdrNone(t *testing.T, reqs []hdrSeen) {
	t.Helper()
	require.NotEmpty(t, reqs)
	for _, s := range reqs {
		for name, values := range s.header {
			assert.False(t, strings.EqualFold(name, "Authorization") || strings.EqualFold(name, "X-Extra"), "%s: %s", s.url, name)
			for _, v := range values {
				assert.NotContains(t, v, hdrBearer, s.url)
			}
		}
	}
}

// hdrInput is an input with the two headers, the first name in lower case.
func hdrInput(rawURL string) Input {
	return Input{URL: rawURL, Headers: NewHeaders(map[string]string{"authorization": hdrBearer, "X-Extra": "1"})}
}

func TestSendsTo(t *testing.T) {
	for _, tc := range []struct {
		origin  string
		yes, no []string
	}{
		{
			origin: "https://Origin.example/live/x.m3u8",
			yes:    []string{"https://origin.example/seg1.ts", "https://ORIGIN.EXAMPLE:443/k"},
			no: []string{
				"https://origin.example:8443/k", "http://origin.example/seg1.ts", "http://origin.example:443/s",
				"https://cdn.origin.example/s", "https://origin.example.evil.test/s", "https://evil.test/origin.example",
				"https://origin.example@evil.test/s", "http://origin.example:80/s", "https://origin.example./s",
				"ftp://origin.example/s", "//origin.example/s", "/s",
			},
		},
		{
			origin: "http://h/x",
			yes:    []string{"http://h:80/y", "https://h/y", "https://h:443/y", "http://H/y"},
			no:     []string{"http://h:81/y", "https://h:8443/y", "http://h:443/y", "https://h:80/y", "https://g/y"},
		},
		{
			origin: "http://h:8080/x",
			yes:    []string{"http://h:8080/y"},
			no:     []string{"https://h/y", "https://h:8080/y", "http://h/y", "https://h:443/y"},
		},
		{
			origin: "https://[::1]:8443/x",
			yes:    []string{"https://[::1]:8443/y"},
			no:     []string{"https://[::1]/y", "http://[::1]:8443/y", "https://[::2]:8443/y"},
		},
		{
			origin: "https://h:443/x",
			yes:    []string{"https://h/y"},
			no:     []string{"http://h/y", "http://h:80/y"},
		},
		{
			// Unicode folds these pairs together; net/http dials them as different hosts (xn--0xaajbq, xn--0xaakcn).
			origin: "https://σοφος.example/x",
			yes:    []string{"https://σοφος.example/y", "https://σοφος.EXAMPLE/y"},
			no:     []string{"https://σοφοσ.example/y", "https://ΣΟΦΟΣ.example/y"},
		},
		{
			origin: "https://k.example/x",
			yes:    []string{"https://K.example/y"},
			no:     []string{"https://\u212A.example/y"}, // the Kelvin sign
		},
	} {
		origin := hdrURL(t, tc.origin)
		for _, u := range tc.yes {
			assert.True(t, sendsTo(origin, hdrURL(t, u)), "%s to %s", tc.origin, u)
		}
		for _, u := range tc.no {
			assert.False(t, sendsTo(origin, hdrURL(t, u)), "%s to %s", tc.origin, u)
		}
	}
	assert.False(t, sendsTo(nil, hdrURL(t, "http://h/x")))
	assert.False(t, sendsTo(hdrURL(t, "http://h/x"), nil))
}

func TestHeaderHosts(t *testing.T) {
	data, want := hdrFixture(t)
	parts := hdrCut(data)
	const (
		playlist = "http://origin.test/live/x.m3u8"
		segA     = "http://origin.test/a.ts"
		segB     = "http://origin.test:81/b.ts"
		segC     = "http://other.example/c.ts"
	)
	fake := &fakeOrigin{answer: func(u string, nth int) (int, string, []byte) {
		switch u {
		case playlist:
			// Live at first, so that the reader reloads it; ended from the first reload.
			return http.StatusOK, "", hdrPlaylist(nth > 0, segA, segB, segC)
		case segA:
			return http.StatusOK, "", parts[0]
		case segB:
			return http.StatusOK, "", parts[1]
		case segC:
			return http.StatusOK, "", parts[2]
		}
		return http.StatusNotFound, "", nil
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := OpenInput(ctx, hdrInput(playlist), Env{HTTP: &http.Client{Transport: fake}})
	require.NoError(t, err)
	got, err := hdrFrames(r)
	require.ErrorIs(t, err, io.EOF)
	require.NoError(t, r.Close())
	assert.Equal(t, want, got, "the segments of the other port and host are read, without the headers")

	// The playlist, its reload and a.ts are on the input's host and port.
	assert.GreaterOrEqual(t, len(fake.requests(playlist)), 2, "the playlist is reloaded")
	hdrBoth(t, fake.requests("http://origin.test/"))
	hdrNone(t, fake.requests("http://origin.test:81/"))
	hdrNone(t, fake.requests("http://other.example/"))

	// The request the transport is given is not changed: a clone carries the headers.
	in := hdrInput(playlist)
	rt := withHeaders(fake, in, hdrURL(t, playlist))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, segA, nil)
	require.NoError(t, err)
	req.Header.Set("Range", "bytes=0-1")
	before := len(fake.requests(segA))
	resp, err := rt.RoundTrip(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.Header{"Range": {"bytes=0-1"}}, req.Header)
	reqs := fake.requests(segA)
	require.Len(t, reqs, before+1)
	last := reqs[len(reqs)-1]
	hdrBoth(t, []hdrSeen{last})
	assert.Equal(t, []string{"bytes=0-1"}, last.header["Range"])
}

func TestHeadersRedirect(t *testing.T) {
	data, _ := hdrFixture(t)
	for _, tc := range []struct {
		name, input, target string
		arrives             bool
	}{
		{name: "another host", input: "http://origin.test/x.ts", target: "http://other.example/x.ts"},
		{name: "the same host", input: "http://origin.test/x.ts", target: "http://origin.test/y.ts", arrives: true},
		{name: "the default-port upgrade", input: "http://origin.test/x", target: "https://origin.test/x", arrives: true},
		{name: "another port", input: "http://origin.test/x.ts", target: "http://origin.test:8080/x.ts"},
		{name: "a downgrade", input: "https://origin.test/x.ts", target: "http://origin.test/x.ts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeOrigin{answer: func(u string, _ int) (int, string, []byte) {
				switch u {
				case tc.input:
					return http.StatusFound, tc.target, nil
				case tc.target:
					return http.StatusOK, "", data
				}
				return http.StatusNotFound, "", nil
			}}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			r, err := OpenInput(ctx, hdrInput(tc.input), Env{HTTP: &http.Client{Transport: fake}})
			require.NoError(t, err)
			require.NoError(t, r.Close())
			hdrBoth(t, fake.requests(tc.input))
			if tc.arrives {
				hdrBoth(t, fake.requests(tc.target))
			} else {
				hdrNone(t, fake.requests(tc.target))
			}
		})
	}
}

// hdrGuarded serves the fixture as HTTP-TS at /live.ts and as an HLS playlist of three segments at /index.m3u8, each
// route only to a request whose Authorization is want; 401 otherwise. It returns the server and, per path, the count
// of requests it let through.
func hdrGuarded(t *testing.T, want string) (*httptest.Server, func() map[string]int) {
	t.Helper()
	data, _ := hdrFixture(t)
	parts := hdrCut(data)
	bodies := map[string][]byte{
		"/live.ts":    data,
		"/index.m3u8": hdrPlaylist(true, "s0.ts", "s1.ts", "s2.ts"),
		"/s0.ts":      parts[0],
		"/s1.ts":      parts[1],
		"/s2.ts":      parts[2],
	}
	var mu sync.Mutex
	passed := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, ok := bodies[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		passed[r.URL.Path]++
		mu.Unlock()
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]int{}
		for k, v := range passed {
			out[k] = v
		}
		return out
	}
}

func TestHeadersHLSAndHTTPTS(t *testing.T) {
	_, want := hdrFixture(t)
	srv, passed := hdrGuarded(t, hdrBearer)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	auth := NewHeaders(map[string]string{"Authorization": hdrBearer})

	r, err := OpenInput(ctx, Input{URL: srv.URL + "/live.ts", Headers: auth}, Env{})
	require.NoError(t, err)
	got, err := hdrFrames(r)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.NoError(t, r.Close())
	assert.Equal(t, want, got)

	r, err = OpenInput(ctx, Input{URL: srv.URL + "/index.m3u8", Headers: auth}, Env{})
	require.NoError(t, err)
	got, err = hdrFrames(r)
	require.ErrorIs(t, err, io.EOF)
	require.NoError(t, r.Close())
	assert.Equal(t, want, got)
	assert.Equal(t, map[string]int{"/live.ts": 1, "/index.m3u8": 1, "/s0.ts": 1, "/s1.ts": 1, "/s2.ts": 1}, passed(),
		"the playlist and each segment required the header")

	for _, path := range []string{"/live.ts", "/index.m3u8"} {
		_, err := Open(ctx, srv.URL+path, Env{})
		require.Error(t, err, path)
		assert.Contains(t, err.Error(), "status 401 Unauthorized", path)
	}
}

func TestHeaderErrorsQuoteNothing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	quiet := func(t *testing.T, err error, value string) {
		t.Helper()
		require.Error(t, err)
		assert.NotContains(t, err.Error(), hdrSecret)
		assert.NotContains(t, err.Error(), value)
	}
	wrong := "Bearer " + hdrSecret
	withAuth := func(u, value string) Input {
		return Input{URL: u, Headers: NewHeaders(map[string]string{"Authorization": value})}
	}

	t.Run("401", func(t *testing.T) {
		srv, _ := hdrGuarded(t, hdrBearer)
		for _, path := range []string{"/live.ts", "/index.m3u8"} {
			_, err := OpenInput(ctx, withAuth(srv.URL+path, wrong), Env{})
			quiet(t, err, wrong)
			assert.Contains(t, err.Error(), "status 401 Unauthorized")
		}
	})

	t.Run("a segment refused", func(t *testing.T) {
		// The playlist is served to anyone, the segments to no one: the error is the reader's, of a segment.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/index.m3u8" {
				_, _ = w.Write(hdrPlaylist(true, "s0.ts"))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		_, err := OpenInput(ctx, withAuth(srv.URL+"/index.m3u8", wrong), Env{})
		quiet(t, err, wrong)
	})

	t.Run("the connection closed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}))
		defer srv.Close()
		_, err := OpenInput(ctx, withAuth(srv.URL+"/live.ts", wrong), Env{})
		quiet(t, err, wrong)
	})

	t.Run("a value HTTP cannot carry", func(t *testing.T) {
		// Past Validate: OpenInput does not check the grammar, the spec does. Neither the default client nor a
		// transport that would send anything gets to quote it.
		srv, passed := hdrGuarded(t, hdrBearer)
		value := hdrSecret + "\r\nX-Injected: 1"
		fake := &fakeOrigin{answer: func(string, int) (int, string, []byte) { return http.StatusOK, "", nil }}
		for _, env := range []Env{{}, {HTTP: &http.Client{Transport: fake}}} {
			_, err := OpenInput(ctx, withAuth(srv.URL+"/live.ts", value), env)
			quiet(t, err, value)
			assert.Contains(t, err.Error(), `the value of header "Authorization" is not valid`)
			assert.True(t, strings.HasPrefix(err.Error(), "ingest: http: get "), "the call site adds the module prefix")
		}
		assert.Empty(t, passed())
		assert.Empty(t, fake.requests(""), "the request is not sent")
	})

	t.Run("a name that is a value", func(t *testing.T) {
		srv, _ := hdrGuarded(t, hdrBearer)
		name := "Bearer " + hdrSecret
		in := Input{URL: srv.URL + "/live.ts", Headers: NewHeaders(map[string]string{name: "x"})}
		_, err := OpenInput(ctx, in, Env{})
		quiet(t, err, name)
		assert.Contains(t, err.Error(), "a header name is not a token")
		assert.True(t, strings.HasPrefix(err.Error(), "ingest: http: get "), "the call site adds the module prefix")
	})

	t.Run("stats", func(t *testing.T) {
		srv, _ := hdrGuarded(t, wrong) // here the secret is the right value: the pull plays
		for _, path := range []string{"/live.ts", "/index.m3u8"} {
			r, err := OpenInput(ctx, withAuth(srv.URL+path, wrong), Env{})
			require.NoError(t, err)
			_, _ = hdrFrames(r)
			stats := r.Stats()
			require.NotEmpty(t, stats)
			for k := range stats {
				assert.NotContains(t, k, hdrSecret)
				assert.NotContains(t, strings.ToLower(k), "bearer")
			}
			require.NoError(t, r.Close())
		}
	})
}

func TestBudget(t *testing.T) {
	assert.Equal(t, 10*time.Second, budget(10*time.Second, 0))
	assert.Equal(t, 10*time.Second, budget(10*time.Second, 3*time.Second))
	assert.Equal(t, 30*time.Second, budget(10*time.Second, 30*time.Second))
	assert.Equal(t, 5*time.Second, budget(3*time.Second, 5*time.Second))

	for timeout, want := range map[time.Duration]time.Duration{
		0: 10 * time.Second, 3 * time.Second: 10 * time.Second, 30 * time.Second: 30 * time.Second,
	} {
		tr := newTransport(timeout)
		assert.Equal(t, want, tr.TLSHandshakeTimeout, timeout)
		assert.Equal(t, want, tr.ResponseHeaderTimeout, timeout)
		assert.NotNil(t, tr.DialContext, timeout)
		assert.NotNil(t, tr.Proxy, timeout)
		assert.Equal(t, want, dialer(budget(httpTimeout, timeout)).Timeout, timeout)
	}
}

func TestInputClient(t *testing.T) {
	origin := hdrURL(t, "http://origin.test/x.ts")
	auth := NewHeaders(map[string]string{"Authorization": hdrBearer})

	t.Run("nothing to change", func(t *testing.T) {
		base := NewHTTPClient(nil)
		for _, timeout := range []time.Duration{0, 3 * time.Second, httpTimeout} {
			c, closeIdle := inputClient(base, Input{Timeout: timeout}, origin, false)
			assert.Same(t, base, c, timeout)
			closeIdle()
			closeIdle()
		}
		// The HLS reader then builds its own transport, as before: bare, with keep-alives, 10 s budgets.
		srv, _ := hdrGuarded(t, "")
		r, err := OpenInput(context.Background(), Input{URL: srv.URL + "/index.m3u8", Timeout: 3 * time.Second}, Env{})
		require.NoError(t, err)
		defer func() { require.NoError(t, r.Close()) }()
		h, ok := r.(*hlsReader)
		require.True(t, ok)
		require.NotNil(t, h.transport)
		assert.Same(t, h.transport, h.client.Transport)
		assert.Equal(t, httpTimeout, h.transport.TLSHandshakeTimeout)
		assert.Equal(t, httpTimeout, h.transport.ResponseHeaderTimeout)
		assert.Equal(t, 2, h.transport.MaxIdleConnsPerHost)
		assert.False(t, h.transport.DisableKeepAlives)
	})

	t.Run("a longer timeout", func(t *testing.T) {
		base := NewHTTPClient(nil)
		baseTransport, ok := base.Transport.(*http.Transport)
		require.True(t, ok)
		c, closeIdle := inputClient(base, Input{Timeout: 30 * time.Second}, origin, false)
		require.NotSame(t, base, c)
		clone, ok := c.Transport.(*http.Transport)
		require.True(t, ok, "no header: the clone is not wrapped")
		require.NotSame(t, baseTransport, clone)
		assert.Equal(t, 30*time.Second, clone.TLSHandshakeTimeout)
		assert.Equal(t, 30*time.Second, clone.ResponseHeaderTimeout)
		assert.True(t, clone.DisableKeepAlives, "the rest is base's")
		assert.Same(t, base.Transport, baseTransport)
		assert.Equal(t, httpTimeout, baseTransport.TLSHandshakeTimeout)
		assert.Equal(t, httpTimeout, baseTransport.ResponseHeaderTimeout)
		assert.Equal(t, 30*time.Second, dialer(30*time.Second).Timeout)

		// The clone's dial is its own and still ends with its context, long before its 30 s: net reports the context's
		// deadline as its own timeout error. 192.0.2.1 is TEST-NET-1: nothing answers.
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		conn, err := clone.DialContext(ctx, "tcp", "192.0.2.1:81")
		if conn != nil {
			_ = conn.Close()
		}
		require.Error(t, err)
		if errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) {
			t.Logf("no route to TEST-NET-1 on this host: %v", err)
		} else {
			var ne net.Error
			require.ErrorAs(t, err, &ne)
			assert.True(t, ne.Timeout() || errors.Is(err, context.DeadlineExceeded), err)
			assert.Less(t, time.Since(start), 5*time.Second)
		}
		closeIdle()
		closeIdle()
	})

	t.Run("headers only", func(t *testing.T) {
		base := NewHTTPClient(nil)
		base.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		c, closeIdle := inputClient(base, Input{Headers: auth, Timeout: 3 * time.Second}, origin, false)
		require.NotSame(t, base, c)
		ht, ok := c.Transport.(*headerTransport)
		require.True(t, ok)
		assert.Same(t, base.Transport, ht.base, "base's transport, wrapped, not cloned")
		assert.Same(t, origin, ht.origin)
		assert.NotNil(t, c.CheckRedirect, "the rest of the client is base's")
		_, ok = base.Transport.(*http.Transport)
		assert.True(t, ok, "base is not changed")
		closeIdle()
		closeIdle()
	})

	t.Run("headers and a longer timeout", func(t *testing.T) {
		base := NewHTTPClient(nil)
		c, closeIdle := inputClient(base, Input{Headers: auth, Timeout: 30 * time.Second}, origin, false)
		ht, ok := c.Transport.(*headerTransport)
		require.True(t, ok)
		clone, ok := ht.base.(*http.Transport)
		require.True(t, ok)
		assert.NotSame(t, base.Transport, clone)
		assert.Equal(t, 30*time.Second, clone.ResponseHeaderTimeout)
		closeIdle()
	})

	t.Run("no http.Transport", func(t *testing.T) {
		fake := &fakeOrigin{}
		base := &http.Client{Transport: fake}
		c, closeIdle := inputClient(base, Input{Timeout: 30 * time.Second}, origin, false)
		assert.Same(t, fake, c.Transport, "never cloned")
		closeIdle()
		c, closeIdle = inputClient(base, Input{Headers: auth, Timeout: 30 * time.Second}, origin, false)
		ht, ok := c.Transport.(*headerTransport)
		require.True(t, ok)
		assert.Same(t, fake, ht.base, "wrapped, never cloned")
		closeIdle()
		closeIdle()
	})

	t.Run("no transport", func(t *testing.T) {
		// A client without a transport uses http.DefaultTransport, which is everyone's. With headers only it is
		// wrapped; a longer timeout lengthens a clone of it, and it stays as it was.
		def, ok := http.DefaultTransport.(*http.Transport)
		require.True(t, ok)
		handshake, respHeader := def.TLSHandshakeTimeout, def.ResponseHeaderTimeout
		require.Less(t, handshake, 30*time.Second)
		require.Zero(t, respHeader)

		c, closeIdle := inputClient(&http.Client{}, Input{Headers: auth}, origin, false)
		ht, ok := c.Transport.(*headerTransport)
		require.True(t, ok)
		assert.Same(t, http.DefaultTransport, ht.base)
		closeIdle()

		c, closeIdle = inputClient(&http.Client{}, Input{Headers: auth, Timeout: 30 * time.Second}, origin, false)
		ht, ok = c.Transport.(*headerTransport)
		require.True(t, ok)
		clone, ok := ht.base.(*http.Transport)
		require.True(t, ok)
		assert.NotSame(t, def, clone)
		assert.Equal(t, 30*time.Second, clone.TLSHandshakeTimeout)
		assert.Zero(t, clone.ResponseHeaderTimeout, "no limit is not shortened to one")
		assert.Equal(t, handshake, def.TLSHandshakeTimeout)
		assert.Equal(t, respHeader, def.ResponseHeaderTimeout)
		closeIdle()
		closeIdle()
	})

	t.Run("a transport of the caller's", func(t *testing.T) {
		// Never shorter than the transport's own budgets, and its dialer is kept: only NewHTTPClient's is replaced.
		errDial := errors.New("the caller's dialer")
		tr := &http.Transport{
			DialContext:           func(context.Context, string, string) (net.Conn, error) { return nil, errDial },
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: time.Minute,
		}
		c, closeIdle := inputClient(&http.Client{Transport: tr}, Input{Timeout: 30 * time.Second}, origin, false)
		clone, ok := c.Transport.(*http.Transport)
		require.True(t, ok)
		require.NotSame(t, tr, clone)
		assert.Equal(t, 30*time.Second, clone.TLSHandshakeTimeout)
		assert.Equal(t, time.Minute, clone.ResponseHeaderTimeout)
		_, err := clone.DialContext(context.Background(), "tcp", "127.0.0.1:1")
		require.ErrorIs(t, err, errDial)
		assert.Equal(t, 5*time.Second, tr.TLSHandshakeTimeout)
		closeIdle()

		ours, ok := NewHTTPClient(nil).Transport.(*http.Transport)
		require.True(t, ok)
		assert.True(t, isOurs(ours))
		assert.False(t, isOurs(tr))
		assert.False(t, isOurs(clone))
		assert.False(t, isOurs(ours.Clone()))
	})
}

func TestReaderBudgets(t *testing.T) {
	parsedOf := func(rawURL string, timeout time.Duration) parsed {
		p, err := parseInput(Input{URL: rawURL, Timeout: timeout}, false)
		require.NoError(t, err)
		return p
	}
	type budgets struct{ rtsp, rtmpHandshake, rtmpCommand, srt, srtListener time.Duration }
	const srtDefault = 3 * time.Second // gosrt's
	for timeout, want := range map[time.Duration]budgets{
		0:                {srt: srtDefault, srtListener: srtDefault},
		2 * time.Second:  {srt: srtDefault, srtListener: srtDefault},
		7 * time.Second:  {rtmpHandshake: 7 * time.Second, srt: 7 * time.Second, srtListener: srtDefault},
		10 * time.Second: {rtmpHandshake: 10 * time.Second, srt: 10 * time.Second, srtListener: srtDefault},
		30 * time.Second: {
			rtsp: 30 * time.Second, rtmpHandshake: 30 * time.Second, rtmpCommand: 30 * time.Second,
			srt: 30 * time.Second, srtListener: srtDefault,
		},
	} {
		var got budgets
		rc := rtspConfig(parsedOf("rtsp://127.0.0.1:1/s", timeout), "tcp", nil, Env{})
		got.rtsp = rc.Timeout
		assert.Equal(t, "tcp", rc.Transport)
		assert.Equal(t, rtspIdleTimeout, rc.IdleTimeout)
		mc := rtmpPullConfig(parsedOf("rtmp://127.0.0.1:1/live/s", timeout), nil)
		got.rtmpHandshake, got.rtmpCommand = mc.HandshakeTimeout, mc.CommandTimeout
		sc, err := srtConfig(parsedOf("srt://127.0.0.1:1?mode=caller", timeout))
		require.NoError(t, err)
		got.srt = sc.ConnectionTimeout
		sl, err := srtConfig(parsedOf("srt://127.0.0.1:1?mode=listener", timeout))
		require.NoError(t, err)
		got.srtListener = sl.ConnectionTimeout
		assert.Equal(t, want, got, timeout)
	}
}

func TestShortTimeoutIsThePipelines(t *testing.T) {
	// A listener that accepts and never answers.
	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	in := Input{URL: "http://" + ln.Addr().String() + "/live.ts", Timeout: 300 * time.Millisecond}

	// The reader does not end the open at the input's timeout: only the context does.
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	_, err = OpenInput(ctx, in, Env{})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.GreaterOrEqual(t, time.Since(start), 400*time.Millisecond)

	// Under a longer context it is still pending well after the input's timeout.
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		r, err := OpenInput(ctx, in, Env{})
		if r != nil {
			_ = r.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the open ended before its context: %v", err)
	case <-time.After(time.Second):
	}
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(10 * time.Second):
		t.Fatal("the open did not end with its context")
	}
}
