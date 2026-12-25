package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/rtmpsrv"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/tlstest"
)

// handshakeLine is the message of the one line a failed TLS handshake logs.
const handshakeLine = "server: tls: handshake failed"

// tlsServerYAML is the server section of the TLS tests: every listener and
// every tls_listen on an ephemeral loopback port, with the pair.
func tlsServerYAML(cert, key string) string {
	return "server:\n" +
		"  tls: {cert_file: \"" + cert + "\", key_file: \"" + key + "\"}\n" +
		"  http: {listen: \"127.0.0.1:0\", tls_listen: \"127.0.0.1:0\"}\n" +
		"  api: {listen: \"127.0.0.1:0\", tls_listen: \"127.0.0.1:0\"}\n" +
		"  rtmp: {listen: \"127.0.0.1:0\", tls_listen: \"127.0.0.1:0\"}\n" +
		"  rtsp: {listen: \"127.0.0.1:0\", tls_listen: \"127.0.0.1:0\"}\n" +
		"  srt: {listen: \"127.0.0.1:0\"}\n"
}

// tlsText is a whole config around a server section, with the given stream
// entries.
func tlsText(server string, streams ...string) string {
	text := "version: 1\n" + server + usersYAML()
	if len(streams) == 0 {
		return text + "streams: []\n"
	}
	return text + "streams:\n" + strings.Join(streams, "")
}

// tlsPair makes a CA and writes a pair (the key 0600) for 127.0.0.1 and
// localhost into a new directory.
func tlsPair(t *testing.T) (ca *tlstest.CA, cert, key string) {
	t.Helper()
	ca = tlstest.NewCA(t)
	cert, key = ca.Files(t, t.TempDir(), "127.0.0.1", "localhost")
	return ca, cert, key
}

// tlsConfig writes a config with every listener and every tls_listen on
// 127.0.0.1:0 and a tlstest pair (0600) for 127.0.0.1 and localhost; extra
// are its stream entries.
func tlsConfig(t *testing.T, extra string) (path string, ca *tlstest.CA) {
	t.Helper()
	ca, cert, key := tlsPair(t)
	if extra == "" {
		return writeConfig(t, tlsText(tlsServerYAML(cert, key))), ca
	}
	return writeConfig(t, tlsText(tlsServerYAML(cert, key), extra)), ca
}

// tlsOptions are the options of a TLS test server: the scripted input, and
// the CA as the roots of the streams' clients.
func tlsOptions(t *testing.T, ca *tlstest.CA, logs io.Writer) Options {
	t.Helper()
	return Options{Version: "test", LogOut: logs, RequiredIterations: testIter, Open: newScript(t).Open, RootCAs: ca.Pool()}
}

// tlsStart starts a server from tlsConfig; mutate may change the options.
func tlsStart(t *testing.T, extra string, mutate func(*Options)) (*testServer, *tlstest.CA) {
	t.Helper()
	path, ca := tlsConfig(t, extra)
	return tlsStartPath(t, path, ca, mutate), ca
}

// tlsStartPath starts a server from the config at path.
func tlsStartPath(t *testing.T, path string, ca *tlstest.CA, mutate func(*Options)) *testServer {
	t.Helper()
	logs := &lockedBuffer{}
	opt := tlsOptions(t, ca, logs)
	if mutate != nil {
		mutate(&opt)
	}
	srv, err := New(path, opt)
	require.NoError(t, err)
	return start(t, srv, path, logs)
}

// httpsClient is an HTTP client that trusts only the CA.
func httpsClient(t *testing.T, ca *tlstest.CA) *http.Client {
	t.Helper()
	tr := &http.Transport{TLSClientConfig: ca.Client()}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: waitFor}
}

// answer is what the TLS tests look at in a response.
type answer struct {
	StatusCode int
	ProtoMajor int
	TLS        *tls.ConnectionState
}

// getStatus fetches url with c, as the editor when auth is set, and returns
// the answer, the body read and closed.
func getStatus(t *testing.T, c *http.Client, url string, auth bool) answer {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	require.NoError(t, err)
	if auth {
		req.SetBasicAuth("ops", editorPW)
	}
	res, err := c.Do(req)
	require.NoError(t, err, url)
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	require.NoError(t, res.Body.Close())
	return answer{StatusCode: res.StatusCode, ProtoMajor: res.ProtoMajor, TLS: res.TLS}
}

// leafSerial is the serial of the first certificate of a PEM file.
func leafSerial(t *testing.T, certFile string) *big.Int {
	t.Helper()
	data, err := os.ReadFile(certFile)
	require.NoError(t, err)
	block, _ := pem.Decode(data)
	require.NotNil(t, block)
	cert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	return cert.SerialNumber
}

// certFileOf is the cert_file of the config at path.
func certFileOf(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return testParse(t, string(b)).Doc.Server.TLS.CertFile
}

// dialTCP connects to addr.
func dialTCP(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := (&net.Dialer{Timeout: waitFor}).DialContext(context.Background(), "tcp", addr)
	require.NoError(t, err, addr)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// dialTLS runs a client handshake with addr.
func dialTLS(addr string, cfg *tls.Config) (*tls.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	c, err := (&tls.Dialer{Config: cfg}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	return c.(*tls.Conn), nil //nolint:forcetypeassert // a tls.Dialer's connection
}

// garbage sends bytes that are no ClientHello to addr, waits until the
// server closed the connection and returns the client's address.
func garbage(t *testing.T, addr string) string {
	t.Helper()
	c := dialTCP(t, addr)
	_, err := c.Write([]byte("\x01\x02\x03 this is no TLS record\r\n\r\n"))
	require.NoError(t, err)
	require.True(t, closedByServer(c, waitFor), "%s was not closed", addr)
	return c.LocalAddr().String()
}

// closedByServer reports whether the peer closes c within d: the read ends
// with anything but a timeout.
func closedByServer(c net.Conn, d time.Duration) bool {
	_ = c.SetReadDeadline(time.Now().Add(d))
	_, err := io.Copy(io.Discard, c)
	var ne net.Error
	return err == nil || !errors.As(err, &ne) || !ne.Timeout()
}

// logLines are the JSON lines of text whose msg is, or starts with, msg.
func logLines(t *testing.T, text, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &m), line)
		if s, _ := m["msg"].(string); strings.HasPrefix(s, msg) {
			out = append(out, m)
		}
	}
	return out
}

func TestTLSListeners(t *testing.T) {
	s, ca := tlsStart(t, "", nil)
	a := s.Addrs()
	ports := map[string]bool{}
	for _, addr := range []string{a.HTTP, a.HTTPS, a.API, a.APITLS, a.RTMP, a.RTMPS, a.RTSP, a.RTSPS, a.SRT} {
		p := port(t, addr)
		require.NotEqual(t, "0", p)
		ports[p] = true
	}
	require.Len(t, ports, 9, "%+v", a)
	serial := leafSerial(t, certFileOf(t, s.path))

	c := httpsClient(t, ca)
	res := getStatus(t, c, "https://"+a.HTTPS+"/live/x/hls/index.m3u8", false)
	assert.Equal(t, http.StatusNotFound, res.StatusCode)
	require.NotNil(t, res.TLS)
	assert.NotEmpty(t, res.TLS.VerifiedChains, "the handshake was verified")
	assert.Equal(t, serial, res.TLS.PeerCertificates[0].SerialNumber)
	assert.Equal(t, http.StatusOK, getStatus(t, c, "https://"+a.APITLS+"/healthz", false).StatusCode)
	assert.Equal(t, http.StatusUnauthorized, getStatus(t, c, "https://"+a.APITLS+"/api/v1/streams", false).StatusCode)
	assert.Equal(t, http.StatusOK, getStatus(t, c, "https://"+a.APITLS+"/api/v1/streams", true).StatusCode)
	// The name of the certificate, and not only its address.
	assert.Equal(t, http.StatusOK, getStatus(t, c, "https://localhost:"+port(t, a.APITLS)+"/healthz", false).StatusCode)

	// The plain listeners answer as before.
	assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/healthz", "", "").code)
	assert.Equal(t, http.StatusUnauthorized, s.do(http.MethodGet, "/api/v1/streams", "", "").code)
	assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/api/v1/streams", "ops", "").code)
	assert.Equal(t, http.StatusNotFound, s.mediaGet("/live/x/hls/index.m3u8"))

	for name, addr := range map[string]string{"https": a.HTTPS, "api": a.APITLS, "rtmps": a.RTMPS, "rtsps": a.RTSPS} {
		conn, err := dialTLS(addr, ca.Client())
		require.NoError(t, err, name)
		st := conn.ConnectionState()
		assert.Equal(t, serial, st.PeerCertificates[0].SerialNumber, name)
		assert.NotEmpty(t, st.VerifiedChains, name)
		assert.GreaterOrEqual(t, st.Version, uint16(tls.VersionTLS12), name)
		require.NoError(t, conn.Close(), name)

		// The system's roots do not know the test CA.
		_, err = dialTLS(addr, &tls.Config{MinVersion: tls.VersionTLS12})
		var unknown x509.UnknownAuthorityError
		require.ErrorAs(t, err, &unknown, name)
	}
	_, err := http.DefaultClient.Get("https://" + a.HTTPS + "/live/x/hls/index.m3u8") //nolint:bodyclose,noctx // it fails
	var unknown x509.UnknownAuthorityError
	require.ErrorAs(t, err, &unknown)
	http.DefaultClient.CloseIdleConnections()

	// Every address is free again after the stop.
	s.stop()
	for _, addr := range []string{a.HTTP, a.HTTPS, a.API, a.APITLS, a.RTMP, a.RTMPS, a.RTSP, a.RTSPS} {
		require.NoError(t, listenTCP(t, addr).Close(), addr)
	}
}

// R-S4: the TLS listeners speak HTTP/1.1 to a client that offers h2.
func TestHTTPSIsHTTP1(t *testing.T) {
	s, ca := tlsStart(t, "", nil)
	for name, addr := range map[string]string{"https": s.Addrs().HTTPS, "api": s.Addrs().APITLS} {
		cfg := ca.Client()
		cfg.NextProtos = []string{"h2", "http/1.1"}
		conn, err := dialTLS(addr, cfg)
		require.NoError(t, err, name)
		assert.Equal(t, "http/1.1", conn.ConnectionState().NegotiatedProtocol, name)
		require.NoError(t, conn.Close())

		tr := &http.Transport{TLSClientConfig: ca.Client(), ForceAttemptHTTP2: true}
		res := getStatus(t, &http.Client{Transport: tr, Timeout: waitFor}, "https://"+addr+"/healthz", false)
		assert.Equal(t, 1, res.ProtoMajor, name)
		assert.Equal(t, "http/1.1", res.TLS.NegotiatedProtocol, name)
		tr.CloseIdleConnections()
	}
}

func TestTLSOff(t *testing.T) {
	s := testConfig(t, nil)
	a := s.Addrs()
	assert.Empty(t, a.HTTPS)
	assert.Empty(t, a.APITLS)
	assert.Empty(t, a.RTMPS)
	assert.Empty(t, a.RTSPS)
	// The listeners bound are exactly the five of before.
	for _, addr := range []string{a.HTTP, a.API, a.RTMP, a.RTSP, a.SRT} {
		assert.NotEqual(t, "0", port(t, addr))
	}
	assert.Nil(t, s.store)
	assert.Nil(t, s.httpsTrack())
	assert.Nil(t, s.apiTLS)
	assert.Zero(t, s.rtspSrv().Stats().Server.TLSHandshakeFailures)
	assert.NotContains(t, s.logs.String(), "tls")
}

func TestTLSStartErrors(t *testing.T) {
	opt := func() Options { return Options{LogOut: io.Discard, RequiredIterations: testIter} }
	ca, cert, key := tlsPair(t)
	_, _, otherKey := tlsPair(t)

	t.Run("a key of another certificate", func(t *testing.T) {
		// Every port is named, so that the test can see them free again.
		text := tlsText(tlsServerYAML(cert, otherKey))
		addrs := make([]string, 0, 8)
		for range 8 {
			ln := listenTCP(t, "127.0.0.1:0")
			addrs = append(addrs, ln.Addr().String())
			require.NoError(t, ln.Close())
		}
		for _, addr := range addrs {
			text = strings.Replace(text, "\"127.0.0.1:0\"", "\""+addr+"\"", 1)
		}
		_, err := New(writeConfig(t, text), opt())
		require.Error(t, err)
		assert.True(t, strings.HasPrefix(err.Error(), "server: tls: "), err.Error())
		// Neither the key nor its content is in the text.
		keyPEM, rerr := os.ReadFile(otherKey)
		require.NoError(t, rerr)
		block, _ := pem.Decode(keyPEM)
		assert.NotContains(t, err.Error(), string(pem.EncodeToMemory(block))[28:60])
		for _, addr := range addrs {
			require.NoError(t, listenTCP(t, addr).Close(), "%s is still bound", addr)
		}
	})

	t.Run("a missing file", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "cert.pem")
		_, err := New(writeConfig(t, tlsText(tlsServerYAML(missing, key))), opt())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "server.tls.cert_file: ")
		assert.Contains(t, err.Error(), missing)
	})

	t.Run("a certificate without any tls_listen", func(t *testing.T) {
		text := strings.ReplaceAll(tlsText(tlsServerYAML(cert, key)), `, tls_listen: "127.0.0.1:0"`, "")
		s := tlsStartPath(t, writeConfig(t, text), ca, nil)
		a := s.Addrs()
		assert.Equal(t, Addrs{HTTP: a.HTTP, API: a.API, RTMP: a.RTMP, RTSP: a.RTSP, SRT: a.SRT}, a)
		assert.NotNil(t, s.store, "the pair is loaded all the same")
		// Exactly one warning says so. Other lines share the prefix: Run
		// logs the loaded certificate at INFO under it, at its own time.
		var warns []map[string]any
		for _, line := range logLines(t, s.logs.String(), "server: tls: ") {
			if line["level"] == "WARN" {
				warns = append(warns, line)
			}
		}
		require.Len(t, warns, 1)
		assert.Contains(t, warns[0]["msg"], "no tls_listen")
	})
}

func TestKeyFileMode(t *testing.T) {
	if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		t.Skip("no Unix permission bits")
	}
	for _, c := range []struct {
		mode os.FileMode
		warn bool
	}{{0o644, true}, {0o640, true}, {0o600, false}, {0o400, false}} {
		ca, cert, key := tlsPair(t)
		require.NoError(t, os.Chmod(key, c.mode))
		s := tlsStartPath(t, writeConfig(t, tlsText(tlsServerYAML(cert, key))), ca, nil)
		name := fmt.Sprintf("%04o", c.mode)
		lines := logLines(t, s.logs.String(), "server: tls: key_file can be read")
		if c.warn {
			require.Len(t, lines, 1, name)
			assert.Equal(t, "WARN", lines[0]["level"], name)
			assert.Equal(t, key, lines[0]["path"], name)
			assert.Equal(t, name, lines[0]["mode"], name)
		} else {
			assert.Empty(t, lines, name)
		}
		// The server starts and serves TLS whatever the mode.
		res := getStatus(t, httpsClient(t, ca), "https://"+s.Addrs().APITLS+"/healthz", false)
		assert.Equal(t, http.StatusOK, res.StatusCode, name)
		s.stop()
	}
}

func TestHTTPSWrongProtocol(t *testing.T) {
	const header = time.Second
	s, ca := tlsStart(t, "", func(o *Options) { o.HeaderTimeout = header })
	a := s.Addrs()

	// HTTP in clear on the HTTPS port.
	c := dialTCP(t, a.HTTPS)
	_, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: "+a.HTTPS+"\r\n\r\n")
	require.NoError(t, err)
	_ = c.SetReadDeadline(time.Now().Add(waitFor))
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	require.NoError(t, err)
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	assert.Equal(t, http.StatusBadRequest, res.StatusCode)
	assert.Contains(t, strings.ToLower(string(body)), "client sent an http request to an https server")

	// A ClientHello on the plain port: closed, and the next request is
	// served.
	for _, addr := range []string{a.HTTP, a.API} {
		raw := dialTCP(t, addr)
		tc := tls.Client(raw, ca.Client())
		_ = raw.SetDeadline(time.Now().Add(waitFor))
		require.Error(t, tc.HandshakeContext(context.Background()), addr)
		require.True(t, closedByServer(raw, waitFor), addr)
	}
	assert.Equal(t, http.StatusNotFound, s.mediaGet("/live/x/hls/index.m3u8"))
	assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/healthz", "", "").code)

	// Clients that connect and say nothing hold no one up, and are closed
	// by the handshake timeout.
	silent := make([]net.Conn, 20)
	for i := range silent {
		silent[i] = dialTCP(t, a.HTTPS)
	}
	require.Eventually(t, func() bool { return s.httpsTrack().open() >= len(silent) }, waitFor, time.Millisecond)
	connected := time.Now()
	hc := httpsClient(t, ca)
	assert.Equal(t, http.StatusNotFound, getStatus(t, hc, "https://"+a.HTTPS+"/live/x/hls/index.m3u8", false).StatusCode)
	assert.Less(t, time.Since(connected), time.Second, "a good request waits for no silent client")
	var wg sync.WaitGroup
	var open atomic.Int64
	for _, sc := range silent {
		wg.Go(func() {
			if !closedByServer(sc, time.Until(connected.Add(header+2*time.Second))) {
				open.Add(1)
			}
		})
	}
	wg.Wait()
	assert.Zero(t, open.Load(), "silent clients still open after the header timeout plus 2 s")
	assert.GreaterOrEqual(t, time.Since(connected), header-100*time.Millisecond, "they were given the header timeout")
	hc.CloseIdleConnections()
	require.Eventually(t, func() bool { return s.httpsTrack().open() == 0 }, waitFor, 5*time.Millisecond)
}

// errorLogServer is an httptest TLS server (its built-in certificate: trust
// is not under test) whose ErrorLog is a Server's httpErrorLog("https").
type errorLogServer struct {
	s    *Server
	srv  *httptest.Server
	logs *lockedBuffer
	n    atomic.Uint64
}

func newErrorLogServer(t *testing.T, level, listen string) *errorLogServer {
	t.Helper()
	e := &errorLogServer{logs: &lockedBuffer{}}
	log, err := logging.New(e.logs, level, "json")
	require.NoError(t, err)
	e.s = &Server{log: log}
	e.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/panic" {
			panic("boom in the handler")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	if listen != "" {
		ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", listen)
		if err != nil {
			t.Skipf("cannot listen on %s: %v", listen, err)
		}
		require.NoError(t, e.srv.Listener.Close())
		e.srv.Listener = ln
	}
	e.srv.Config.ErrorLog = e.s.httpErrorLog("https", &e.n, func() bool { return false })
	e.srv.StartTLS()
	t.Cleanup(e.srv.Close)
	return e
}

func TestHTTPErrorLog(t *testing.T) {
	t.Run("info", func(t *testing.T) {
		e := newErrorLogServer(t, "info", "")
		garbage(t, e.srv.Listener.Addr().String())
		assert.EqualValues(t, 1, e.n.Load())
		assert.Empty(t, e.logs.String(), "the debug line is filtered, and net/http's text is not logged")
	})

	t.Run("debug", func(t *testing.T) {
		e := newErrorLogServer(t, "debug", "")
		remote := garbage(t, e.srv.Listener.Addr().String())
		assert.EqualValues(t, 1, e.n.Load())
		assert.Equal(t, 1, strings.Count(e.logs.String(), "\n"))
		lines := logLines(t, e.logs.String(), handshakeLine)
		require.Len(t, lines, 1)
		assert.Equal(t, handshakeLine, lines[0]["msg"])
		assert.Equal(t, "DEBUG", lines[0]["level"])
		assert.Equal(t, "https", lines[0]["listener"])
		assert.Equal(t, remote, lines[0]["remote"])
		assert.NotEmpty(t, lines[0]["error"])
		assert.NotContains(t, e.logs.String(), "http: TLS")
		assert.NotContains(t, lines[0]["error"], remote)

		// HTTP in clear is a failed handshake too, with net/http's reason.
		c := dialTCP(t, e.srv.Listener.Addr().String())
		_, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
		require.NoError(t, err)
		require.True(t, closedByServer(c, waitFor))
		// net/http answers and closes before it reports.
		require.Eventually(t, func() bool { return len(logLines(t, e.logs.String(), handshakeLine)) == 2 }, waitFor, time.Millisecond)
		assert.EqualValues(t, 2, e.n.Load())
		lines = logLines(t, e.logs.String(), handshakeLine)
		require.Len(t, lines, 2)
		assert.Equal(t, "client sent an HTTP request to an HTTPS server", lines[1]["error"])
		assert.Equal(t, c.LocalAddr().String(), lines[1]["remote"])
	})

	t.Run("an IPv6 client", func(t *testing.T) {
		e := newErrorLogServer(t, "debug", "[::1]:0")
		remote := garbage(t, e.srv.Listener.Addr().String())
		require.True(t, strings.HasPrefix(remote, "[::1]:"), remote)
		lines := logLines(t, e.logs.String(), handshakeLine)
		require.Len(t, lines, 1)
		assert.Equal(t, remote, lines[0]["remote"], "the whole address")
		assert.NotEmpty(t, lines[0]["error"])
		assert.EqualValues(t, 1, e.n.Load())
	})

	t.Run("a handler that panics", func(t *testing.T) {
		e := newErrorLogServer(t, "info", "")
		res, err := e.srv.Client().Get(e.srv.URL + "/ok") //nolint:noctx // a test server
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
		assert.Equal(t, http.StatusNoContent, res.StatusCode)
		assert.Empty(t, e.logs.String())
		// A POST: the client does not send it a second time.
		_, err = e.srv.Client().Post(e.srv.URL+"/panic", "text/plain", strings.NewReader("x")) //nolint:bodyclose,noctx // it fails
		require.Error(t, err)
		require.Eventually(t, func() bool { return e.logs.String() != "" }, waitFor, time.Millisecond)
		assert.Equal(t, 1, strings.Count(e.logs.String(), "\n"))
		// Under the server's name: it serves the plain listener too.
		lines := logLines(t, e.logs.String(), "server: media: http: panic serving")
		require.Len(t, lines, 1)
		assert.Equal(t, "ERROR", lines[0]["level"])
		assert.Contains(t, lines[0]["msg"], "boom in the handler")
		assert.Contains(t, lines[0]["msg"], "goroutine ", "the stack is kept")
		assert.Zero(t, e.n.Load())
	})

	t.Run("after the stop began", func(t *testing.T) {
		e := newErrorLogServer(t, "debug", "")
		garbage(t, e.srv.Listener.Addr().String())
		require.EqualValues(t, 1, e.n.Load())
		before := e.logs.String()
		e.s.stopping.Store(true)
		garbage(t, e.srv.Listener.Addr().String())
		assert.EqualValues(t, 1, e.n.Load())
		assert.Equal(t, before, e.logs.String())
	})
}

func TestTLSHandshakeFailedReported(t *testing.T) {
	debug := func(t *testing.T) (*testServer, *tlstest.CA) {
		t.Helper()
		ca, cert, key := tlsPair(t)
		text := tlsText(tlsServerYAML(cert, key) + "  log: {level: debug}\n")
		return tlsStartPath(t, writeConfig(t, text), ca, nil), ca
	}
	failures := func(s *testServer) map[string]uint64 {
		return map[string]uint64{
			"https": s.httpsFailures.Load(),
			"api":   s.apiFailures.Load(),
			"rtmps": rtmpsrv.Default.Stats(s.Addrs().RTMPS).TLSHandshakeFailures,
			"rtsps": s.rtspSrv().Stats().Server.TLSHandshakeFailures,
		}
	}
	s, ca := debug(t)
	other, _ := debug(t)
	a := s.Addrs()
	addrs := map[string]string{"https": a.HTTPS, "api": a.APITLS, "rtmps": a.RTMPS, "rtsps": a.RTSPS}
	remotes := map[string]string{}
	for name, addr := range addrs {
		remotes[name] = garbage(t, addr)
	}
	one := map[string]uint64{"https": 1, "api": 1, "rtmps": 1, "rtsps": 1}
	require.Eventually(t, func() bool { return len(logLines(t, s.logs.String(), handshakeLine)) >= 4 }, waitFor, 5*time.Millisecond)
	check := func() {
		t.Helper()
		lines := logLines(t, s.logs.String(), handshakeLine)
		require.Len(t, lines, 4)
		seen := map[string]bool{}
		for _, l := range lines {
			name, _ := l["listener"].(string)
			require.Contains(t, addrs, name)
			assert.False(t, seen[name], "one line for %s", name)
			seen[name] = true
			assert.Equal(t, "DEBUG", l["level"], name)
			assert.Equal(t, remotes[name], l["remote"], name)
			assert.NotEmpty(t, l["error"], name)
		}
		assert.Equal(t, one, failures(s))
		assert.NotContains(t, s.logs.String(), "http: TLS")
	}
	check()

	// A good handshake adds nothing.
	for name, addr := range addrs {
		conn, err := dialTLS(addr, ca.Client())
		require.NoError(t, err, name)
		require.NoError(t, conn.Close(), name)
	}
	// And neither does a plain request on a plain port.
	assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/healthz", "", "").code)
	time.Sleep(100 * time.Millisecond)
	check()

	// Nothing is process-wide: another server saw none of it.
	assert.Empty(t, logLines(t, other.logs.String(), handshakeLine))
	assert.Equal(t, map[string]uint64{"https": 0, "api": 0, "rtmps": 0, "rtsps": 0}, failures(other))

	// At info nothing is logged, and the failures are still counted.
	quiet, _ := tlsStart(t, "", nil)
	garbage(t, quiet.Addrs().HTTPS)
	garbage(t, quiet.Addrs().RTMPS)
	require.Eventually(t, func() bool {
		f := failures(quiet)
		return f["https"] == 1 && f["rtmps"] == 1
	}, waitFor, 5*time.Millisecond)
	assert.NotContains(t, quiet.logs.String(), "handshake")
}

// stalledReader asks for an HTTP-TS stream over https and never reads the
// answer. It returns once the server's writes to it have stalled: the hub
// drops frames for the handler's subscriber.
func stalledReader(t *testing.T, s *testServer, ca *tlstest.CA, name string) {
	t.Helper()
	raw := dialTCP(t, s.Addrs().HTTPS)
	// A small window on this side, a small buffer on the server's. The
	// server's end is found by address, not by a count: an earlier
	// reader's connection may close in the same instant this one is
	// tracked.
	require.NoError(t, raw.(*net.TCPConn).SetReadBuffer(4096)) //nolint:forcetypeassert // a TCP connection
	var server *net.TCPConn
	require.Eventually(t, func() bool {
		s.httpsTrack().mu.Lock()
		defer s.httpsTrack().mu.Unlock()
		for c := range s.httpsTrack().conns {
			if c.RemoteAddr().String() == raw.LocalAddr().String() {
				server = c.Conn.(*net.TCPConn) //nolint:forcetypeassert // a TCP connection
				return true
			}
		}
		return false
	}, waitFor, time.Millisecond, "the server never tracked the connection")
	require.NoError(t, server.SetWriteBuffer(4096))
	cfg := ca.Client()
	cfg.ServerName = "127.0.0.1"
	tc := tls.Client(raw, cfg)
	require.NoError(t, tc.HandshakeContext(context.Background()))
	_, err := io.WriteString(tc, "GET /live/"+name+"/stream.ts HTTP/1.1\r\nHost: "+s.Addrs().HTTPS+"\r\n\r\n")
	require.NoError(t, err)
	h, ok := s.Manager().Hub(stream.OutHTTPTS, name)
	require.True(t, ok)
	require.Eventually(t, func() bool {
		for _, st := range h.Stats() {
			if st.Dropped > 0 {
				return true
			}
		}
		return false
	}, 2*waitFor, 10*time.Millisecond, "the reader of %s never stalled", name)
}

func TestHTTPTSOverTLS(t *testing.T) {
	outs := "{httpts: true}"
	s, ca := tlsStart(t, streamYAML("cam", outs)+streamYAML("gone", outs)+streamYAML("held", outs), nil)
	for _, name := range []string{"cam", "gone", "held"} {
		s.generation(name)
	}
	a := s.Addrs()

	// The stream reads over https as it does in clear.
	var capture conform.Capture
	require.Eventually(t, func() bool {
		var err error
		capture, err = conform.ReadTS(context.Background(), "https://"+a.HTTPS+"/live/cam/stream.ts",
			conform.ReadOptions{Duration: 3 * time.Second, Timeout: 5 * time.Second, Client: httpsClient(t, ca)})
		return err == nil && len(capture.Frames) > 0
	}, waitFor, 100*time.Millisecond)
	kinds := map[media.Kind]int{}
	for _, f := range capture.Frames {
		kinds[f.Kind()]++
	}
	assert.Positive(t, kinds[media.KindVideo])
	assert.Positive(t, kinds[media.KindAudio])

	// Deleting a stream waits for no reader, stalled or not, TLS or not.
	stalledReader(t, s, ca, "gone")
	began := time.Now()
	res := s.do(http.MethodDelete, "/api/v1/streams/gone", "ops", "")
	require.Equal(t, http.StatusNoContent, res.code, res.body)
	assert.Less(t, time.Since(began), time.Second, "the delete waited for the stalled reader")

	// Neither does the stop, beyond shutdownWait: net/http's own close of
	// the stalled connections would take its close_notify's 5 s each.
	stalledReader(t, s, ca, "held")
	began = time.Now()
	s.stop()
	assert.Less(t, time.Since(began), shutdownWait+time.Second, "the stop waited for a stalled reader")
	assert.Zero(t, s.httpsTrack().open(), "every raw connection is closed")
	require.NoError(t, listenTCP(t, a.HTTPS).Close())
}

// stallListener is a listener whose connections can be made to act as a
// peer with full buffers does: see stallConn.
type stallListener struct {
	net.Listener
	conns chan *stallConn
}

func (l *stallListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	sc := &stallConn{Conn: c, closed: make(chan struct{})}
	l.conns <- sc
	return sc, nil
}

// stallConn is a connection whose writes, once stall is set, take nothing
// and wait for the write deadline or for Close, as a write to a peer that
// reads nothing does once the buffers are full. A real socket would do,
// were it not for how much a kernel still takes after it refused a write.
type stallConn struct {
	net.Conn
	stall  atomic.Bool
	closed chan struct{}
	once   sync.Once

	mu       sync.Mutex
	deadline time.Time
}

func (c *stallConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return c.Conn.SetWriteDeadline(t)
}

func (c *stallConn) Write(p []byte) (int, error) {
	if !c.stall.Load() {
		return c.Conn.Write(p)
	}
	c.mu.Lock()
	deadline := c.deadline
	c.mu.Unlock()
	var expired <-chan time.Time
	if !deadline.IsZero() {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	case <-expired:
		return 0, os.ErrDeadlineExceeded
	}
}

func (c *stallConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// R-S8's exemption has a bound: net/http closes a TLS connection with a
// close_notify, which waits up to 5 s on a peer whose buffers are full when
// no write is in flight. shutdown closes the raw connections at
// shutdownWait, so the stop takes no longer, for a request in flight and
// for an idle connection alike.
func TestShutdownClosesRawConns(t *testing.T) {
	for _, idle := range []bool{false, true} {
		ca := tlstest.NewCA(t)
		under := &stallListener{Listener: listenTCP(t, "127.0.0.1:0"), conns: make(chan *stallConn, 1)}
		ln := newTrackListener(under)
		entered := make(chan struct{}, 1)
		isIdle := make(chan struct{}, 1)
		srv := &http.Server{
			ReadHeaderTimeout: headerTimeout,
			TLSConfig:         ca.Server(t),
			ConnState: func(_ net.Conn, st http.ConnState) {
				if st == http.StateIdle {
					isIdle <- struct{}{}
				}
			},
			ErrorLog: (&Server{log: slog.New(slog.DiscardHandler)}).httpErrorLog("https", new(atomic.Uint64), func() bool { return false }),
			Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				entered <- struct{}{}
				if !idle {
					<-r.Context().Done() // a request in flight that writes nothing
				}
			}),
		}
		served := make(chan error, 1)
		go func() { served <- srv.ServeTLS(ln, "", "") }()

		tc, err := dialTLS(ln.Addr().String(), ca.Client())
		require.NoError(t, err)
		t.Cleanup(func() { _ = tc.Close() })
		_, err = io.WriteString(tc, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
		require.NoError(t, err)
		select {
		case <-entered:
		case <-time.After(waitFor):
			require.Fail(t, "the request never reached the handler")
		}
		if idle {
			// The answer is read: the connection is kept alive, idle.
			res, err := http.ReadResponse(bufio.NewReader(tc), nil)
			require.NoError(t, err)
			require.NoError(t, res.Body.Close())
			// And the server has it down as idle: only then is it
			// Shutdown's to close, and not still its own goroutine's.
			select {
			case <-isIdle:
			case <-time.After(waitFor):
				require.Fail(t, "the connection never became idle")
			}
		}
		require.Equal(t, 1, ln.open())
		(<-under.conns).stall.Store(true)

		began := time.Now()
		shutdown(context.Background(), srv, ln)
		took := time.Since(began)
		assert.GreaterOrEqual(t, took, shutdownWait, "idle %v: the stalled connection was given shutdownWait", idle)
		assert.Less(t, took, shutdownWait+time.Second, "idle %v: the stop waited for a close_notify", idle)
		assert.Zero(t, ln.open(), "idle %v", idle)
		require.ErrorIs(t, <-served, http.ErrServerClosed)
		// Nothing is accepted after it.
		_, err = ln.Accept()
		require.Error(t, err)
	}
}

func TestTLSRestartRequired(t *testing.T) {
	path, ca := tlsConfig(t, "")
	s := tlsStartPath(t, path, ca, nil)
	addrs := s.Addrs()
	text := s.fileText()
	// The same certificate under another name: the pair still loads.
	cert := certFileOf(t, path)
	data, err := os.ReadFile(cert)
	require.NoError(t, err)
	moved := filepath.Join(t.TempDir(), "moved.pem")
	require.NoError(t, os.WriteFile(moved, data, 0o600))

	// Two ports that are free now, and still are after the reload.
	// Both are held until both are taken, so that they differ.
	free := make([]string, 2)
	held := make([]net.Listener, len(free))
	for i := range free {
		held[i] = listenTCP(t, "127.0.0.1:0")
		free[i] = held[i].Addr().String()
	}
	for _, ln := range held {
		require.NoError(t, ln.Close())
	}
	edited := strings.Replace(text, cert, moved, 1)
	edited = strings.Replace(edited, `http: {listen: "127.0.0.1:0", tls_listen: "127.0.0.1:0"}`, `http: {listen: "127.0.0.1:0", tls_listen: "`+free[0]+`"}`, 1)
	edited = strings.Replace(edited, `rtmp: {listen: "127.0.0.1:0", tls_listen: "127.0.0.1:0"}`, `rtmp: {listen: "127.0.0.1:0", tls_listen: "`+free[1]+`"}`, 1)
	require.NotEqual(t, text, edited)
	s.handEdit(edited)
	res, err := s.Reload(bg)
	require.NoError(t, err)
	// The certificate's files are read at the start only; the TLS
	// listeners move at once, the process having a certificate.
	want := []string{"server.tls.cert_file"}
	assert.Equal(t, want, res.RestartRequired)
	assert.Equal(t, want, s.status().RestartRequired)
	moved2 := addrs
	moved2.HTTPS, moved2.RTMPS = free[0], free[1]
	assert.Equal(t, moved2, s.Addrs())
	for name, addr := range map[string]string{"https": free[0], "rtmps": free[1]} {
		conn, err := dialTLS(addr, ca.Client())
		require.NoError(t, err, name)
		require.NoError(t, conn.Close())
	}
	for _, addr := range []string{addrs.HTTPS, addrs.RTMPS} {
		assert.True(t, refused(addr), "%s is still bound", addr)
	}

	s.handEdit(text)
	res, err = s.Reload(bg)
	require.NoError(t, err)
	assert.Empty(t, res.RestartRequired)
}

// playRTMPS plays url over RTMPS and returns once n media messages came.
func playRTMPS(t *testing.T, ca *tlstest.CA, url string, n int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	var c *rtmp.ClientConn
	require.Eventually(t, func() bool {
		var err error
		c, err = rtmp.PlayWith(ctx, url, rtmp.Config{TLS: ca.Client()})
		return err == nil
	}, waitFor, 50*time.Millisecond, "no play of %s", url)
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	for range n {
		_, err := c.ReadMedia()
		require.NoError(t, err)
	}
}

// frameData is the payload of every frame of kind, each as one string.
func frameData(frames []media.Frame, kind media.Kind) []string {
	var out []string
	for _, f := range frames {
		if f.Kind() == kind {
			out = append(out, string(bytes.Join(f.Data, nil)))
		}
	}
	return out
}

// overlap is the number of frames two captures of one live stream share:
// the longest run on which one, laid over the other from some frame on,
// agrees with it frame for frame to the end of the shorter. Every
// alignment is tried and the best kept, since a payload may repeat (the
// fixture's audio does); 0 when none agrees.
func overlap(a, b []string) int {
	best := 0
	for range 2 {
		for i := range a {
			n := min(len(a)-i, len(b))
			if n <= best {
				break // no later alignment is longer
			}
			same := true
			for j := 0; j < n && same; j++ {
				same = a[i+j] == b[j]
			}
			if same {
				best = n
			}
		}
		a, b = b, a
	}
	return best
}

func TestTLSOutputs(t *testing.T) {
	const off = "the server's rtmp listener is off: set server.rtmp.listen or server.rtmp.tls_listen"
	real := func(o *Options) { o.Open = nil }

	t.Run("RTMPS alone", func(t *testing.T) {
		ca, cert, key := tlsPair(t)
		server := strings.Replace(tlsServerYAML(cert, key), `rtmp: {listen: "127.0.0.1:0", tls_listen: "127.0.0.1:0"}`, `rtmp: {tls_listen: "127.0.0.1:0"}`, 1)
		s := tlsStartPath(t, writeConfig(t, withFixtures(t, tlsText(server, fileStream(t, "cam", "{rtmp: true}")))), ca, real)
		a := s.Addrs()
		require.Empty(t, a.RTMP)
		require.NotEmpty(t, a.RTMPS)
		assert.Empty(t, s.ConfigStatus().LoadErrors)
		s.generation("cam")
		playRTMPS(t, ca, "rtmps://"+a.RTMPS+"/live/cam", 20)
		assert.InDelta(t, 1, s.metric("openstreamer_output_sessions_started_total", "output", "rtmp"), 0)

		// Env.RTMPApp is set with the RTMPS listener alone: an rtmps listen
		// input stays out of the play app.
		put := func(name, path string) response {
			return s.do(http.MethodPut, "/api/v1/streams/"+name, "ops",
				streamJSON(name, "rtmps://"+a.RTMPS+"/"+path+"?mode=listen", `{"hls":true}`))
		}
		res := put("shadow", "live/anything")
		assert.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
		assert.Contains(t, res.body, "may not publish under the play app")
		res = put("pub", "in/key-0123456789")
		assert.Equal(t, http.StatusCreated, res.code, res.body)
		// A plain listen input cannot share the RTMPS listener.
		res = s.do(http.MethodPut, "/api/v1/streams/plain", "ops",
			streamJSON("plain", "rtmp://"+a.RTMPS+"/in/other?mode=listen", `{"hls":true}`))
		assert.NotEqual(t, http.StatusCreated, res.code, res.body)
	})

	t.Run("both RTMP listeners off", func(t *testing.T) {
		ca, cert, key := tlsPair(t)
		server := strings.Replace(tlsServerYAML(cert, key), "  rtmp: {listen: \"127.0.0.1:0\", tls_listen: \"127.0.0.1:0\"}\n", "", 1)
		s := tlsStartPath(t, writeConfig(t, withFixtures(t, tlsText(server, fileStream(t, "cam", "{rtmp: true}")))), ca, real)
		assert.Empty(t, s.Addrs().RTMP)
		assert.Empty(t, s.Addrs().RTMPS)
		assert.Nil(t, s.live.Load().units[kindRTMP])
		assert.Nil(t, s.live.Load().units[kindRTMPS])
		errs := s.ConfigStatus().LoadErrors
		require.Len(t, errs, 1)
		assert.Contains(t, errs[0], off)
		st, ok := s.Status("cam")
		require.True(t, ok)
		assert.Equal(t, "stopped", st.State)
	})

	t.Run("publish over RTMPS, play over RTSPS", func(t *testing.T) {
		s, ca := tlsStart(t, "", real)
		a := s.Addrs()
		const key = "key-0123456789abcdef"
		res := s.do(http.MethodPut, "/api/v1/streams/pub", "ops",
			streamJSON("pub", "rtmps://"+a.RTMPS+"/in/"+key+"?mode=listen", `{"rtmp":true,"rtsp":true}`))
		require.Equal(t, http.StatusCreated, res.code, res.body)

		raw, err := os.ReadFile("../../testdata/fixtures/h264_aac.flv")
		require.NoError(t, err)
		tags, err := rtmp.ReadFLV(bytes.NewReader(raw))
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var p *rtmp.PublishConn
		// The route appears when the stream has opened its input.
		require.Eventually(t, func() bool {
			p, err = rtmp.Publish(ctx, "rtmps://"+a.RTMPS+"/in/"+key, rtmp.Config{TLS: ca.Client()})
			return err == nil
		}, waitFor, 20*time.Millisecond, "no publish was accepted")
		var pwg sync.WaitGroup
		defer pwg.Wait()
		defer cancel()
		defer func() { _ = p.Close() }()
		pwg.Go(func() {
			// The fixture in a loop, paced by its timestamps.
			span := tags[len(tags)-1].Timestamp + 40
			began := time.Now()
			for round := uint32(0); ; round++ {
				for _, tg := range tags {
					ts := round*span + tg.Timestamp
					if round > 0 && tg.Timestamp == 0 {
						continue // the headers go once
					}
					select {
					case <-ctx.Done():
						return
					case <-time.After(time.Until(began.Add(time.Duration(ts) * time.Millisecond))):
					}
					if p.WriteMedia(rtmp.Media{Type: tg.Type, Timestamp: ts, Payload: tg.Data}) != nil {
						return
					}
				}
			}
		})
		s.generation("pub")
		started := func(out string) float64 {
			return s.metric("openstreamer_output_sessions_started_total", "output", out)
		}
		rtmpBefore, rtspBefore := started("rtmp"), started("rtsp")

		// An rtsps:// URL, verified against the CA.
		rctx, rcancel := context.WithTimeout(ctx, waitFor)
		defer rcancel()
		var c *rtsp.Client
		require.Eventually(t, func() bool {
			c, err = rtsp.Dial(rctx, "rtsps://"+a.RTSPS+"/live/pub", rtsp.Config{TLS: ca.Client()})
			return err == nil
		}, waitFor, 100*time.Millisecond, "no rtsps play")
		require.Len(t, c.Description().Media, 2)
		for range 50 {
			_, err := c.ReadPacket()
			require.NoError(t, err)
		}
		require.NoError(t, c.Close())
		// The system's roots refuse it.
		_, err = rtsp.Dial(rctx, "rtsps://"+a.RTSPS+"/live/pub", rtsp.Config{})
		var unknown x509.UnknownAuthorityError
		require.ErrorAs(t, err, &unknown)
		playRTMPS(t, ca, "rtmps://"+a.RTMPS+"/live/pub", 20)
		// The TLS players are players of the same outputs.
		assert.InDelta(t, rtmpBefore+1, started("rtmp"), 0)
		assert.InDelta(t, rtspBefore+1, started("rtsp"), 0)

		// Frame for frame as the plain path: two readers of the one hub, one
		// through each listener, at the same time.
		tlsDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&tls.Dialer{Config: ca.Client()}).DialContext(ctx, network, addr)
		}
		var (
			plain, secure conform.Capture
			perr, serr    error
			wg            sync.WaitGroup
		)
		opt := conform.ReadOptions{Duration: 2 * time.Second, Timeout: 5 * time.Second}
		wg.Go(func() { plain, perr = conform.ReadRTSP(ctx, "rtsp://"+a.RTSP+"/live/pub", opt) })
		wg.Go(func() {
			o := opt
			o.Dial = tlsDial
			secure, serr = conform.ReadRTSP(ctx, "rtsp://"+a.RTSPS+"/live/pub", o)
		})
		wg.Wait()
		require.NoError(t, perr)
		require.NoError(t, serr)
		assert.Empty(t, secure.Violations)
		assert.Zero(t, secure.RTPLost)
		for _, kind := range []media.Kind{media.KindVideo, media.KindAudio} {
			pf, sf := frameData(plain.Frames, kind), frameData(secure.Frames, kind)
			require.NotEmpty(t, sf, "kind %d over rtsps", kind)
			assert.Greater(t, overlap(pf, sf), 10, "kind %d: %d plain frames, %d over rtsps", kind, len(pf), len(sf))
		}
	})
}

// certLoaded and certFailed are the messages of the certificate's log lines.
const (
	certLoaded = "server: tls: certificate loaded"
	certFailed = "server: tls: reload failed"
)

// A reload before Run (a SIGHUP between New and Run) that took a new pair
// logs it, and Run's start line does not log the same pair again.
func TestCertLoadedOnceAfterEarlyReload(t *testing.T) {
	ca, cert, key := tlsPair(t)
	path := writeConfig(t, tlsText(tlsServerYAML(cert, key)))
	logs := &lockedBuffer{}
	srv, err := New(path, tlsOptions(t, ca, logs))
	require.NoError(t, err)
	newPair(t, ca, cert)
	srv.certReload()
	s := start(t, srv, path, logs)
	assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/healthz", "", "").code)
	s.stop()
	lines := logLines(t, logs.String(), certLoaded)
	require.Len(t, lines, 1, "one line for the one pair")
	assert.Equal(t, leafOf(t, cert).NotAfter.UTC().Format(time.RFC3339), lines[0]["not_after"], "the new pair's")
}

// replaceFile writes data to a temporary name beside path and renames it
// over path, as a rotation tool does: no reader sees half a file.
func replaceFile(t *testing.T, path string, data []byte) {
	t.Helper()
	tmp := path + ".tmp"
	require.NoError(t, os.WriteFile(tmp, data, 0o600))
	require.NoError(t, os.Rename(tmp, path))
}

// newPair writes a new leaf of the CA for 127.0.0.1 and localhost over
// cert and the key.pem beside it, the certificate first, and returns its
// serial.
func newPair(t *testing.T, ca *tlstest.CA, cert string) *big.Int {
	t.Helper()
	certPEM, keyPEM := ca.Issue(t, 24*time.Hour, "127.0.0.1", "localhost")
	replaceFile(t, cert, certPEM)
	replaceFile(t, filepath.Join(filepath.Dir(cert), "key.pem"), keyPEM)
	return leafSerial(t, cert)
}

// leafOf is the first certificate of a PEM file.
func leafOf(t *testing.T, certFile string) *x509.Certificate {
	t.Helper()
	data, err := os.ReadFile(certFile)
	require.NoError(t, err)
	block, _ := pem.Decode(data)
	require.NotNil(t, block)
	cert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	return cert
}

// servedSerials is the serial each TLS listener presents to a new
// handshake.
func servedSerials(t *testing.T, s *testServer, ca *tlstest.CA) map[string]*big.Int {
	t.Helper()
	a := s.Addrs()
	out := map[string]*big.Int{}
	for name, addr := range map[string]string{"https": a.HTTPS, "api": a.APITLS, "rtmps": a.RTMPS, "rtsps": a.RTSPS} {
		conn, err := dialTLS(addr, ca.Client())
		require.NoError(t, err, name)
		out[name] = conn.ConnectionState().PeerCertificates[0].SerialNumber
		require.NoError(t, conn.Close(), name)
	}
	return out
}

// allServe reports whether every TLS listener presents serial.
func allServe(t *testing.T, s *testServer, ca *tlstest.CA, serial *big.Int) bool {
	t.Helper()
	for _, got := range servedSerials(t, s, ca) {
		if got.Cmp(serial) != 0 {
			return false
		}
	}
	return true
}

// scrape is one scrape of /metrics.
func (s *testServer) scrape() []metricstest.Sample {
	s.t.Helper()
	res := s.do(http.MethodGet, "/metrics", "ops", "")
	require.Equal(s.t, http.StatusOK, res.code, res.body)
	samples, err := metricstest.Parse(strings.NewReader(res.body))
	require.NoError(s.t, err)
	return samples
}

// certReloads is the certificate's reload counters of a scrape, by result.
func certReloads(t *testing.T, samples []metricstest.Sample) map[string]float64 {
	t.Helper()
	out := map[string]float64{}
	for _, result := range []string{"ok", "unchanged", "error"} {
		v, ok := metricstest.Find(samples, "openstreamer_tls_certificate_reloads_total", "result", result)
		require.True(t, ok, "no series for result %q", result)
		out[result] = v
	}
	return out
}

// moved is after minus before, result by result.
func moved(before, after map[string]float64) map[string]float64 {
	out := map[string]float64{}
	for k, v := range after {
		out[k] = v - before[k]
	}
	return out
}

// reader counts what a long-lived session has read so far; done is closed
// with err set when it stopped.
type reader struct {
	n    atomic.Int64
	mu   sync.Mutex
	err  error
	done chan struct{}
}

func (r *reader) stop(err error) {
	r.mu.Lock()
	r.err = err
	r.mu.Unlock()
	close(r.done)
}

func (r *reader) stopped() error {
	select {
	case <-r.done:
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.err
	default:
		return nil
	}
}

// grows requires the reader to read more within waitFor, still running.
func (r *reader) grows(t *testing.T, what string) {
	t.Helper()
	from := r.n.Load()
	require.Eventually(t, func() bool { return r.n.Load() > from+10 }, waitFor, 5*time.Millisecond, "%s stopped reading: %v", what, r.stopped())
	select {
	case <-r.done:
		require.Fail(t, what+" ended", "%v", r.stopped())
	default:
	}
}

// readHTTPTS reads url over https with the CA's client until ctx ends; it
// returns the reader and the serial its connection was given.
func readHTTPTS(ctx context.Context, t *testing.T, ca *tlstest.CA, url string) (*reader, *big.Int) {
	t.Helper()
	tr := &http.Transport{TLSClientConfig: ca.Client()}
	t.Cleanup(tr.CloseIdleConnections)
	var res *http.Response
	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return false
		}
		res, err = (&http.Client{Transport: tr}).Do(req) //nolint:bodyclose // closed by the reader's goroutine
		if err == nil && res.StatusCode != http.StatusOK {
			_ = res.Body.Close()
			return false
		}
		return err == nil
	}, waitFor, 50*time.Millisecond, "no HTTP-TS response from %s", url)
	r := &reader{done: make(chan struct{})}
	go func() {
		defer res.Body.Close()
		buf := make([]byte, 32<<10)
		for {
			n, err := res.Body.Read(buf)
			r.n.Add(int64(n))
			if err != nil {
				r.stop(err)
				return
			}
		}
	}()
	return r, res.TLS.PeerCertificates[0].SerialNumber
}

// readRTMPS plays url over RTMPS until ctx ends, counting media messages.
func readRTMPS(ctx context.Context, t *testing.T, ca *tlstest.CA, url string) *reader {
	t.Helper()
	var c *rtmp.ClientConn
	require.Eventually(t, func() bool {
		var err error
		c, err = rtmp.PlayWith(ctx, url, rtmp.Config{TLS: ca.Client()})
		return err == nil
	}, waitFor, 50*time.Millisecond, "no play of %s", url)
	r := &reader{done: make(chan struct{})}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	go func() {
		defer stop()
		defer func() { _ = c.Close() }()
		for {
			if _, err := c.ReadMedia(); err != nil {
				r.stop(err)
				return
			}
			r.n.Add(1)
		}
	}()
	return r
}

// R-S3 and Review Focus 1: the poll reads the pair again, a rotation half
// done keeps the pair in force, and no session is touched.
func TestCertificateRotates(t *testing.T) {
	const poll = 50 * time.Millisecond
	ca, cert, key := tlsPair(t)
	path := writeConfig(t, withFixtures(t, tlsText(tlsServerYAML(cert, key), fileStream(t, "cam", "{httpts: true, rtmp: true}"))))
	s := tlsStartPath(t, path, ca, func(o *Options) {
		o.Open = nil
		o.CertPoll = poll
	})
	s.generation("cam")
	a := s.Addrs()
	first := leafSerial(t, cert)
	require.True(t, allServe(t, s, ca, first))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ts, tsSerial := readHTTPTS(ctx, t, ca, "https://"+a.HTTPS+"/live/cam/stream.ts")
	assert.Equal(t, first, tsSerial)
	player := readRTMPS(ctx, t, ca, "rtmps://"+a.RTMPS+"/live/cam")
	ts.grows(t, "the HTTP-TS reader")
	player.grows(t, "the RTMPS player")
	lines := func(msg string) int { return len(logLines(t, s.logs.String(), msg)) }
	require.Equal(t, 1, lines(certLoaded), "the start's line")

	// A new pair: the poll takes it. Nothing is asserted about a failure a
	// tick between the two renames may see.
	before, loaded := certReloads(t, s.scrape()), lines(certLoaded)
	second := newPair(t, ca, cert)
	require.NotEqual(t, first, second)
	began := time.Now()
	require.Eventually(t, func() bool { return allServe(t, s, ca, second) }, 2*time.Second, 10*time.Millisecond)
	t.Logf("the new serial was served after %s", time.Since(began))
	ts.grows(t, "the HTTP-TS reader")
	player.grows(t, "the RTMPS player")
	st := s.ConfigStatus()
	require.NotNil(t, st.Certificate)
	assert.True(t, leafOf(t, cert).NotAfter.Equal(st.Certificate.NotAfter))
	assert.Empty(t, st.RestartRequired)
	time.Sleep(3 * poll) // however many polls run
	assert.InDelta(t, 1, moved(before, certReloads(t, s.scrape()))["ok"], 0)
	require.Equal(t, loaded+1, lines(certLoaded))
	line := logLines(t, s.logs.String(), certLoaded)[loaded]
	assert.Equal(t, "INFO", line["level"])
	assert.Equal(t, st.Certificate.NotAfter.Format(time.RFC3339), line["not_after"])
	assert.ElementsMatch(t, []any{"localhost", "127.0.0.1"}, line["names"])

	// Only a new certificate: the pair in force stays, every tick tries
	// again, and the failure is logged once, without the key.
	before, failed := certReloads(t, s.scrape()), lines(certFailed)
	certPEM, keyPEM := ca.Issue(t, 24*time.Hour, "127.0.0.1", "localhost")
	replaceFile(t, cert, certPEM)
	third := leafSerial(t, cert)
	var errs float64
	require.Eventually(t, func() bool {
		errs = moved(before, certReloads(t, s.scrape()))["error"]
		return errs >= 1
	}, 2*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool { return moved(before, certReloads(t, s.scrape()))["error"] > errs }, 2*time.Second, 10*time.Millisecond,
		"a failed read is tried again on a later tick")
	assert.True(t, allServe(t, s, ca, second), "the pair in force stays")
	st = s.ConfigStatus()
	assert.NotEmpty(t, st.Certificate.LastError)
	require.Equal(t, failed+1, lines(certFailed))
	fail := logLines(t, s.logs.String(), certFailed)[failed]
	assert.Equal(t, "ERROR", fail["level"])
	assert.Equal(t, st.Certificate.LastError, fail["error"])
	body := strings.Split(strings.TrimSpace(string(keyPEM)), "\n")
	for _, b := range body[1 : len(body)-1] {
		assert.NotContains(t, s.logs.String(), b, "key material in the log")
		assert.NotContains(t, st.Certificate.LastError, b)
	}
	// Then the matching key.
	before = certReloads(t, s.scrape())
	replaceFile(t, key, keyPEM)
	require.Eventually(t, func() bool { return allServe(t, s, ca, third) }, 2*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool { return s.ConfigStatus().Certificate.LastError == "" }, 2*time.Second, 5*time.Millisecond)
	time.Sleep(3 * poll)
	assert.InDelta(t, 1, moved(before, certReloads(t, s.scrape()))["ok"], 0)
	assert.Equal(t, failed+1, lines(certFailed), "no further failure line")
	ts.grows(t, "the HTTP-TS reader")
	player.grows(t, "the RTMPS player")

	// Nothing written: only unchanged may move, and nothing is logged.
	before, text := certReloads(t, s.scrape()), s.logs.String()
	time.Sleep(3 * poll)
	d := moved(before, certReloads(t, s.scrape()))
	assert.Zero(t, d["ok"])
	assert.Zero(t, d["error"])
	assert.Len(t, logLines(t, s.logs.String(), "server: tls:"), len(logLines(t, text, "server: tls:")))
}

// R-S3: SIGHUP and POST /api/v1/reload read the pair first, before the
// config's lock, whatever the config's reload then does.
func TestCertificateReloadOnSIGHUPPath(t *testing.T) {
	sc := newScript(t)
	path, ca := tlsConfig(t, streamYAML("cam", "{hls: true}"))
	s := tlsStartPath(t, path, ca, func(o *Options) {
		o.Open = sc.Open
		o.CertPoll = time.Hour
	})
	s.generation("cam")
	text := s.fileText()
	cert := certFileOf(t, path)

	before := certReloads(t, s.scrape())
	serial := newPair(t, ca, cert)
	_, err := s.Reload(bg)
	require.NoError(t, err)
	assert.True(t, allServe(t, s, ca, serial), "taken at once")
	assert.InDelta(t, 1, moved(before, certReloads(t, s.scrape()))["ok"], 0)
	// The same pair again: counted as unchanged, and not logged.
	before, logged := certReloads(t, s.scrape()), len(logLines(t, s.logs.String(), "server: tls:"))
	_, err = s.Reload(bg)
	require.NoError(t, err)
	assert.Equal(t, map[string]float64{"ok": 0, "unchanged": 1, "error": 0}, moved(before, certReloads(t, s.scrape())))
	assert.Len(t, logLines(t, s.logs.String(), "server: tls:"), logged)

	// A failure is logged once per distinct text, and again after a read
	// that succeeded.
	failedLines := func() int { return len(logLines(t, s.logs.String(), certFailed)) }
	halfDone := func() []byte {
		certPEM, keyPEM := ca.Issue(t, 24*time.Hour, "127.0.0.1", "localhost")
		replaceFile(t, cert, certPEM)
		return keyPEM
	}
	before, logged = certReloads(t, s.scrape()), failedLines()
	keyPEM := halfDone()
	for range 2 {
		_, err = s.Reload(bg)
		require.NoError(t, err, "the config's reload is not the certificate's")
	}
	assert.InDelta(t, 2, moved(before, certReloads(t, s.scrape()))["error"], 0)
	assert.Equal(t, logged+1, failedLines())
	replaceFile(t, filepath.Join(filepath.Dir(cert), "key.pem"), keyPEM)
	_, err = s.Reload(bg)
	require.NoError(t, err)
	assert.True(t, allServe(t, s, ca, leafSerial(t, cert)))
	keyPEM = halfDone()
	_, err = s.Reload(bg)
	require.NoError(t, err)
	assert.Equal(t, logged+2, failedLines(), "the same text again, after a success")
	replaceFile(t, filepath.Join(filepath.Dir(cert), "key.pem"), keyPEM)
	_, err = s.Reload(bg)
	require.NoError(t, err)
	assert.Empty(t, s.ConfigStatus().Certificate.LastError)

	// A config text that does not parse: the certificate is still taken.
	s.handEdit("version: 1\n\t{{{\n")
	serial = newPair(t, ca, cert)
	_, err = s.Reload(bg)
	require.Error(t, err)
	assert.True(t, allServe(t, s, ca, serial), "taken although the config's reload failed")
	assert.Empty(t, s.ConfigStatus().Certificate.LastError)
	s.handEdit(text)
	_, err = s.Reload(bg)
	require.NoError(t, err)

	// An apply in flight holds s.cfg: the certificate does not wait for it.
	release := sc.hold()
	t.Cleanup(release)
	edit := specOf("cam", spec.Outputs{HLS: true})
	edit.Layout = heldLayout
	put := make(chan error, 1)
	go func() {
		_, _, err := s.PutStream(bg, edit, "")
		put <- err
	}()
	require.Eventually(t, func() bool { return strings.Contains(s.fileText(), "layout") }, waitFor, time.Millisecond)
	serial = newPair(t, ca, cert)
	reload := make(chan error, 1)
	go func() {
		_, err := s.Reload(bg)
		reload <- err
	}()
	require.Eventually(t, func() bool { return allServe(t, s, ca, serial) }, waitFor, 5*time.Millisecond)
	select {
	case err := <-reload:
		require.Fail(t, "the reload did not wait for the apply", "%v", err)
	case err := <-put:
		require.Fail(t, "the apply was not held", "%v", err)
	default:
	}
	release()
	for name, ch := range map[string]chan error{"put": put, "reload": reload} {
		select {
		case err := <-ch:
			require.NoError(t, err, name)
		case <-time.After(waitFor):
			require.Fail(t, name+" did not return")
		}
	}
}

func TestCertificateStatusAndMetrics(t *testing.T) {
	// startLines waits for the start's certificate line, which Run writes,
	// and returns the certificate lines.
	startLines := func(t *testing.T, s *testServer) []map[string]any {
		t.Helper()
		require.Eventually(t, func() bool { return len(logLines(t, s.logs.String(), certLoaded)) > 0 }, waitFor, time.Millisecond)
		return logLines(t, s.logs.String(), certLoaded)
	}
	failures := func(samples []metricstest.Sample) map[string]float64 {
		out := map[string]float64{}
		for _, x := range samples {
			if x.Name == "openstreamer_tls_handshake_failures_total" {
				out[x.Labels["listener"]] = x.Value
			}
		}
		return out
	}

	t.Run("without server.tls", func(t *testing.T) {
		s := testConfig(t, nil)
		assert.Nil(t, s.ConfigStatus().Certificate)
		assert.Nil(t, s.status().Certificate)
		res := s.do(http.MethodGet, "/metrics", "ops", "")
		require.Equal(t, http.StatusOK, res.code)
		assert.NotContains(t, res.body, "openstreamer_tls_")
		assert.NotContains(t, s.logs.String(), "server: tls:")
	})

	t.Run("with server.tls", func(t *testing.T) {
		path, ca := tlsConfig(t, "")
		s := tlsStartPath(t, path, ca, nil)
		leaf := leafOf(t, certFileOf(t, path))
		for _, c := range []*api.CertStatus{s.ConfigStatus().Certificate, s.status().Certificate} {
			require.NotNil(t, c)
			assert.True(t, leaf.NotAfter.Equal(c.NotAfter))
			assert.ElementsMatch(t, []string{"localhost", "127.0.0.1"}, c.Names)
			assert.False(t, c.LoadedAt.IsZero())
			assert.Empty(t, c.LastError)
		}
		res := s.do(http.MethodGet, "/api/v1/config/status", "eye", "")
		require.Equal(t, http.StatusOK, res.code)
		assert.Contains(t, res.body, `"certificate":{"not_after":"`)
		assert.NotContains(t, res.body, "last_error")

		samples := s.scrape()
		v, ok := metricstest.Find(samples, "openstreamer_tls_certificate_not_after_seconds")
		require.True(t, ok)
		assert.InDelta(t, float64(leaf.NotAfter.Unix()), v, 0)
		assert.Equal(t, map[string]float64{"ok": 1, "unchanged": 0, "error": 0}, certReloads(t, samples))
		assert.Equal(t, map[string]float64{"https": 0, "api": 0, "rtmps": 0, "rtsps": 0}, failures(samples))
		garbage(t, s.Addrs().RTMPS)
		require.Eventually(t, func() bool { return failures(s.scrape())["rtmps"] == 1 }, waitFor, 5*time.Millisecond)
		assert.Equal(t, map[string]float64{"https": 0, "api": 0, "rtmps": 1, "rtsps": 0}, failures(s.scrape()))

		lines := startLines(t, s)
		require.Len(t, lines, 1)
		assert.Equal(t, "INFO", lines[0]["level"])
		assert.Equal(t, leaf.NotAfter.UTC().Format(time.RFC3339), lines[0]["not_after"])
		assert.ElementsMatch(t, []any{"localhost", "127.0.0.1"}, lines[0]["names"])
		assert.NotContains(t, lines[0], "expired")
	})

	t.Run("one TLS listener", func(t *testing.T) {
		ca, cert, key := tlsPair(t)
		server := "server:\n" +
			"  tls: {cert_file: \"" + cert + "\", key_file: \"" + key + "\"}\n" +
			"  http: {listen: \"127.0.0.1:0\"}\n" +
			"  api: {listen: \"127.0.0.1:0\"}\n" +
			"  rtmp: {listen: \"127.0.0.1:0\", tls_listen: \"127.0.0.1:0\"}\n"
		s := tlsStartPath(t, writeConfig(t, tlsText(server)), ca, nil)
		samples := s.scrape()
		assert.Equal(t, map[string]float64{"rtmps": 0}, failures(samples), "a series for each listener that is on")
		_, ok := metricstest.Find(samples, "openstreamer_tls_certificate_not_after_seconds")
		assert.True(t, ok)
	})

	t.Run("a leaf without names", func(t *testing.T) {
		ca := tlstest.NewCA(t)
		certPEM, keyPEM := ca.Issue(t, 24*time.Hour)
		dir := t.TempDir()
		cert, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
		require.NoError(t, os.WriteFile(cert, certPEM, 0o600))
		require.NoError(t, os.WriteFile(key, keyPEM, 0o600))
		s := tlsStartPath(t, writeConfig(t, tlsText(tlsServerYAML(cert, key))), ca, nil)
		lines := startLines(t, s)
		require.Len(t, lines, 1)
		assert.Equal(t, []any{}, lines[0]["names"], "[], not null")
		res := s.do(http.MethodGet, "/api/v1/config/status", "eye", "")
		require.Equal(t, http.StatusOK, res.code)
		assert.Contains(t, res.body, `"names":[]`)
	})

	t.Run("an expired leaf", func(t *testing.T) {
		ca := tlstest.NewCA(t)
		certPEM, keyPEM := ca.Issue(t, -time.Hour, "127.0.0.1", "localhost")
		dir := t.TempDir()
		cert, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
		require.NoError(t, os.WriteFile(cert, certPEM, 0o600))
		require.NoError(t, os.WriteFile(key, keyPEM, 0o600))
		s := tlsStartPath(t, writeConfig(t, tlsText(tlsServerYAML(cert, key))), ca, nil)
		lines := startLines(t, s)
		require.Len(t, lines, 1)
		assert.Equal(t, "WARN", lines[0]["level"], "taken, and logged as a warning")
		assert.Equal(t, true, lines[0]["expired"])
		assert.True(t, s.ConfigStatus().Certificate.NotAfter.Before(time.Now()))
	})
}
