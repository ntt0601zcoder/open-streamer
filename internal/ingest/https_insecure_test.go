package ingest

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/tlstest"
)

// tlsOrigin is an HTTPS origin of these tests: its bodies by path, its redirects, and what it was asked for.
type tlsOrigin struct {
	*httptest.Server
	mu        sync.Mutex
	bodies    map[string][]byte
	redirects map[string]string
	seen      []string // "path Authorization", in order
	conns     map[net.Conn]http.ConnState
}

// newTLSOrigin starts an origin whose certificate ca issued.
func newTLSOrigin(t *testing.T, ca *tlstest.CA) *tlsOrigin {
	t.Helper()
	o := &tlsOrigin{bodies: map[string][]byte{}, redirects: map[string]string{}, conns: map[net.Conn]http.ConnState{}}
	o.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		o.seen = append(o.seen, r.URL.Path+" "+r.Header.Get("Authorization"))
		body, ok := o.bodies[r.URL.Path]
		to := o.redirects[r.URL.Path]
		o.mu.Unlock()
		switch {
		case to != "":
			http.Redirect(w, r, to, http.StatusFound)
		case !ok:
			http.NotFound(w, r)
		default:
			_, _ = w.Write(body)
		}
	}))
	o.TLS = ca.Server(t)
	o.Config.ErrorLog = log.New(io.Discard, "", 0) // the refused handshakes
	o.Config.ConnState = func(c net.Conn, s http.ConnState) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if s == http.StateClosed {
			delete(o.conns, c)
			return
		}
		o.conns[c] = s
	}
	o.StartTLS()
	t.Cleanup(o.Close)
	return o
}

// insecure is path on o with the scheme https+insecure.
func (o *tlsOrigin) insecure(path string) string {
	return strings.Replace(o.URL, "https://", "https+insecure://", 1) + path
}

func (o *tlsOrigin) requests() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.seen...)
}

func (o *tlsOrigin) open() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.conns)
}

func requireUntrusted(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var ua x509.UnknownAuthorityError
	require.True(t, errors.As(err, &ua), "the x509 reason: %v", err)
}

// https+insecure reads HTTP-TS and HLS from an origin whose certificate cannot be verified, with the input's headers;
// the origin sees plain https requests. The same URL with https is refused, before and after.
func TestHTTPSInsecure(t *testing.T) {
	data, want := hdrFixture(t)
	parts := hdrCut(data)
	o := newTLSOrigin(t, tlstest.NewCA(t))
	o.bodies["/live.ts"] = data
	o.bodies["/index.m3u8"] = []byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nv/index.m3u8\n")
	// Relative, absolute, by path. The reader's own transports close an idle connection after twice the target
	// duration by themselves: here that is long after the 5 s in which Close must have done it.
	o.bodies["/v/index.m3u8"] = bytes.Replace(hdrPlaylist(true, "s0.ts", o.URL+"/s1.ts", "/s2.ts"),
		[]byte("#EXT-X-TARGETDURATION:1\n"), []byte("#EXT-X-TARGETDURATION:15\n"), 1)
	require.Contains(t, string(o.bodies["/v/index.m3u8"]), "#EXT-X-TARGETDURATION:15\n")
	o.bodies["/v/s0.ts"], o.bodies["/s1.ts"], o.bodies["/s2.ts"] = parts[0], parts[1], parts[2]
	auth := NewHeaders(map[string]string{"Authorization": hdrBearer})
	base := NewHTTPClient(tlstest.NewCA(t).Pool())
	baseTransport, ok := base.Transport.(*http.Transport)
	require.True(t, ok)

	for name, env := range map[string]Env{"the default client": {}, "Env.HTTP": {HTTP: base}} {
		for _, c := range []struct {
			path string
			end  error
			reqs []string
		}{
			{"/live.ts", io.ErrUnexpectedEOF, []string{"/live.ts"}},
			{"/index.m3u8", io.EOF, []string{"/index.m3u8", "/v/index.m3u8", "/v/s0.ts", "/s1.ts", "/s2.ts"}},
		} {
			for _, timeout := range []time.Duration{0, 30 * time.Second} { // a longer timeout has a transport of its own
				t.Run(name+c.path+" "+timeout.String(), func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					_, err := Open(ctx, o.URL+c.path, env)
					requireUntrusted(t, err)

					before := len(o.requests())
					r, err := OpenInput(ctx, Input{URL: o.insecure(c.path), Headers: auth, Timeout: timeout}, env)
					require.NoError(t, err)
					got, err := hdrFrames(r)
					require.ErrorIs(t, err, c.end)
					require.NoError(t, r.Close())
					assert.Equal(t, want, got)
					var reqs []string
					for _, p := range c.reqs {
						reqs = append(reqs, p+" "+hdrBearer)
					}
					assert.Equal(t, reqs, o.requests()[before:])
					assert.Eventually(t, func() bool { return o.open() == 0 }, 5*time.Second, 10*time.Millisecond,
						"Close ends the connections")

					_, err = Open(ctx, o.URL+c.path, env)
					requireUntrusted(t, err)
				})
			}
		}
	}
	assert.False(t, baseTransport.TLSClientConfig.InsecureSkipVerify, "Env.HTTP is not modified")
}

// The check is off for the input's host and port alone: a segment, a playlist or a redirect on another port is
// verified as for https, and read when the roots hold its CA.
func TestHTTPSInsecureOtherHost(t *testing.T) {
	data, want := hdrFixture(t)
	parts := hdrCut(data)
	otherCA := tlstest.NewCA(t)
	o, other := newTLSOrigin(t, tlstest.NewCA(t)), newTLSOrigin(t, otherCA)
	o.bodies["/seg.m3u8"] = hdrPlaylist(true, "s0.ts", other.URL+"/s1.ts", other.URL+"/s2.ts")
	o.bodies["/variant.m3u8"] = []byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\n" + other.URL + "/v.m3u8\n")
	o.bodies["/s0.ts"] = parts[0]
	o.redirects["/r.ts"], o.redirects["/r.m3u8"] = other.URL+"/live.ts", other.URL+"/v.m3u8"
	o.redirects["/same.ts"] = "/live.ts"
	o.bodies["/live.ts"], other.bodies["/live.ts"] = data, data
	other.bodies["/v.m3u8"] = hdrPlaylist(true, "s0.ts", "s1.ts", "s2.ts")
	other.bodies["/s0.ts"], other.bodies["/s1.ts"], other.bodies["/s2.ts"] = parts[0], parts[1], parts[2]
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	read := func(path string, env Env) (frames int, skipped uint64, err error) {
		r, err := Open(ctx, o.insecure(path), env)
		if err != nil {
			return 0, 0, err
		}
		defer func() { require.NoError(t, r.Close()) }()
		n, err := hdrFrames(r)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			err = nil
		}
		return n, r.Stats()["skipped_segments"], err
	}
	paths := []string{"/seg.m3u8", "/variant.m3u8", "/r.ts", "/r.m3u8"}
	for _, path := range paths {
		for name, env := range map[string]Env{"the default client": {}, "Env.HTTP": {HTTP: NewHTTPClient(tlstest.NewCA(t).Pool())}} {
			got, skipped, err := read(path, env)
			if path == "/seg.m3u8" { // the reader goes on without a segment it cannot fetch
				require.NoError(t, err, name)
				assert.Equal(t, uint64(2), skipped, name)
				assert.Less(t, got, want, name)
				continue
			}
			requireUntrusted(t, err)
			assert.Contains(t, err.Error(), "https+insecure://", "%s, %s", path, name)
		}
	}
	assert.Empty(t, other.requests(), "no request reached the other origin unverified")
	for _, path := range append(paths, "/same.ts") {
		got, skipped, err := read(path, Env{HTTP: NewHTTPClient(otherCA.Pool())})
		require.NoError(t, err, path)
		assert.Zero(t, skipped, path)
		assert.Equal(t, want, got, path)
	}
}

// The caller's transport may keep its connections alive, and so does the clone of it that verifies nothing: closeIdle
// ends that one's.
func TestInputClientInsecureClosesIdle(t *testing.T) {
	o := newTLSOrigin(t, tlstest.NewCA(t))
	o.bodies["/x.ts"] = []byte("x")
	c, closeIdle := inputClient(&http.Client{Transport: &http.Transport{}}, Input{}, hdrURL(t, o.URL), true)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, o.URL+"/x.ts", nil)
	require.NoError(t, err)
	resp, err := c.Do(req)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Never(t, func() bool { return o.open() != 1 }, 100*time.Millisecond, 10*time.Millisecond, "kept alive")
	closeIdle()
	assert.Eventually(t, func() bool { return o.open() == 0 }, 5*time.Second, 10*time.Millisecond)
}

// Transports that inputClient cannot turn the check off on, and a proxy that would be reached unverified.
func TestInputClientInsecure(t *testing.T) {
	origin := hdrURL(t, "https://origin.test/x.ts")
	transports := func(t *testing.T, c *http.Client) (verified, open *http.Transport) {
		t.Helper()
		rt, ok := c.Transport.(*insecureTransport)
		require.True(t, ok, "%T", c.Transport)
		verified, ok = rt.verified.(*http.Transport)
		require.True(t, ok)
		return verified, rt.open
	}

	// The client's own transport goes on verifying; its twin has its settings and roots.
	base := NewHTTPClient(tlstest.NewCA(t).Pool())
	c, closeIdle := inputClient(base, Input{}, origin, true)
	defer closeIdle()
	verified, open := transports(t, c)
	assert.Same(t, base.Transport, verified)
	assert.False(t, verified.TLSClientConfig.InsecureSkipVerify)
	assert.True(t, open.TLSClientConfig.InsecureSkipVerify)
	assert.EqualValues(t, tls.VersionTLS12, open.TLSClientConfig.MinVersion)
	assert.Same(t, verified.TLSClientConfig.RootCAs, open.TLSClientConfig.RootCAs)
	assert.True(t, open.DisableKeepAlives)

	// Without a TLS config, and with a longer timeout.
	c, closeIdle = inputClient(NewHTTPClient(nil), Input{Timeout: 30 * time.Second}, origin, true)
	defer closeIdle()
	verified, open = transports(t, c)
	assert.Equal(t, 30*time.Second, verified.TLSHandshakeTimeout)
	assert.Equal(t, 30*time.Second, open.TLSHandshakeTimeout)
	assert.True(t, open.TLSClientConfig.InsecureSkipVerify)
	assert.EqualValues(t, tls.VersionTLS12, open.TLSClientConfig.MinVersion)

	// A transport of the caller's that is no *http.Transport decides by itself.
	fake := &fakeOrigin{}
	c, closeIdle = inputClient(&http.Client{Transport: fake}, Input{}, origin, true)
	closeIdle()
	assert.Same(t, fake, c.Transport)

	// The proxy: an http one carries the input in a tunnel; an https one would itself go unverified.
	for proxy, want := range map[string]error{"": nil, "http://proxy.test:3128": nil, "https://proxy.test:3128": errInsecureProxy} {
		var u *url.URL
		if proxy != "" {
			u = hdrURL(t, proxy)
		}
		tr := &http.Transport{Proxy: func(*http.Request) (*url.URL, error) { return u, nil }}
		c, closeIdle := inputClient(&http.Client{Transport: tr}, Input{}, origin, true)
		_, open := transports(t, c)
		got, err := open.Proxy(httptest.NewRequestWithContext(t.Context(), http.MethodGet, origin.String(), nil))
		closeIdle()
		require.ErrorIs(t, err, want, proxy)
		if want == nil {
			assert.Equal(t, u, got, proxy)
		}
	}
	broken := errors.New("no proxy")
	tr := &http.Transport{Proxy: func(*http.Request) (*url.URL, error) { return nil, broken }}
	c, closeIdle = inputClient(&http.Client{Transport: tr}, Input{}, origin, true)
	defer closeIdle()
	_, open = transports(t, c)
	_, err := open.Proxy(httptest.NewRequestWithContext(t.Context(), http.MethodGet, origin.String(), nil))
	require.ErrorIs(t, err, broken)
}
