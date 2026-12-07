package config

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/spec"
)

func TestParseServer(t *testing.T) {
	cases := []struct {
		name, server, want string // want "" means the section passes
	}{
		{"defaults", "server: {}\n", ""},
		{"every key", `server:
  http: {listen: "0.0.0.0:80"}
  api: {listen: "[::1]:9000"}
  rtmp: {listen: ":1935", app: live}
  rtsp: {listen: ":8554", app: cams, udp: true}
  srt: {listen: ":6000", app: live, latency_ms: 65535}
  transcoder: {binary: /nowhere/ostranscoder}
  assets_dir: /nowhere/assets
  log: {level: debug, format: text}
`, ""},
		{"port 0", "server: {rtmp: {listen: \"127.0.0.1:0\"}}\n", ""},
		{"listen without port", "server: {http: {listen: localhost}}\n", `server.http.listen: "localhost" is not host:port`},
		{"listen bad port", "server: {api: {listen: \"127.0.0.1:http\"}}\n", `server.api.listen: "127.0.0.1:http": the port must be a number from 0 to 65535`},
		{"listen port too big", "server: {rtmp: {listen: \":65536\"}}\n", `server.rtmp.listen: ":65536": the port must be a number from 0 to 65535`},
		{"listen negative port", "server: {srt: {listen: \":-1\"}}\n", `server.srt.listen: ":-1": the port must be a number from 0 to 65535`},
		{"rtsp listen", "server: {rtsp: {listen: \"a:b:c\"}}\n", `server.rtsp.listen: "a:b:c" is not host:port`},
		{"app leading slash", "server: {rtmp: {app: /live}}\n", `server.rtmp.app: "/live" must not start or end with /`},
		{"app trailing slash", "server: {rtsp: {app: live/}}\n", `server.rtsp.app: "live/" must not start or end with /`},
		{"srt app", "server: {srt: {app: /}}\n", `server.srt.app: "/" must not start or end with /`},
		{"udp without listen", "server: {rtsp: {udp: true}}\n", "server.rtsp.udp: needs server.rtsp.listen"},
		{"latency negative", "server: {srt: {latency_ms: -1}}\n", "server.srt.latency_ms: -1, want 1 to 65535"},
		{"latency too big", "server: {srt: {latency_ms: 65536}}\n", "server.srt.latency_ms: 65536, want 1 to 65535"},
		{"log level", "server: {log: {level: trace}}\n", `server.log.level: "trace", want debug, info, warn or error`},
		{"log format", "server: {log: {format: xml}}\n", `server.log.format: "xml", want json or text`},
		{"version", "server: {}\nversion: 2\n", "version: 2, want 1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			text := head() + c.server
			if c.name == "version" {
				text = "users:" + head()[len("version: 1\nusers:"):] + c.server
			}
			_, err := Parse([]byte(text), testOpt)
			if c.want == "" {
				require.NoError(t, err)
				return
			}
			var es Errors
			require.ErrorAs(t, err, &es)
			require.Len(t, es, 1, err.Error())
			assert.Equal(t, c.want, es[0].Error())
		})
	}
}

func TestServerResolvedAndDiff(t *testing.T) {
	var s Server
	r := s.Resolved()
	assert.Equal(t, r, r.Resolved())
	assert.Empty(t, s.Diff(Server{}))
	assert.Empty(t, s.Diff(r), "a default written out is no difference")

	o := s
	o.RTMP.Listen = ":1935"
	o.SRT.LatencyMS = 200
	o.Log.Level = "debug"
	o.Transcoder.Binary = "/usr/bin/ostranscoder"
	o.RTSP.UDP = true
	assert.Equal(t, []string{
		"server.log.level",
		"server.rtmp.listen",
		"server.rtsp.udp",
		"server.srt.latency_ms",
		"server.transcoder.binary",
	}, s.Diff(o))
	assert.Equal(t, s.Diff(o), o.Diff(s))

	o = s
	o.AssetsDir = "/srv/assets"
	o.HTTP.Listen = ":80"
	o.API.Listen = ":81"
	o.RTSP.App = "x"
	o.SRT.App = "y"
	o.RTMP.App = "z"
	o.RTSP.Listen = ":554"
	o.SRT.Listen = ":6000"
	o.Log.Format = "text"
	assert.Equal(t, []string{
		"server.api.listen",
		"server.assets_dir",
		"server.http.listen",
		"server.log.format",
		"server.rtmp.app",
		"server.rtsp.app",
		"server.rtsp.listen",
		"server.srt.app",
		"server.srt.listen",
	}, s.Diff(o))
}

func TestServerCheckFiles(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "ostranscoder")
	require.NoError(t, os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o700))
	plain := filepath.Join(dir, "plain")
	require.NoError(t, os.WriteFile(plain, []byte("x"), 0o600))

	var s Server
	require.NoError(t, s.CheckFiles(), "nothing given is nothing to check")

	s.Transcoder.Binary = exe
	s.AssetsDir = dir
	require.NoError(t, s.CheckFiles())

	s.Transcoder.Binary = filepath.Join(dir, "missing")
	require.ErrorContains(t, s.CheckFiles(), "server.transcoder.binary: ")

	s.Transcoder.Binary = dir
	require.ErrorContains(t, s.CheckFiles(), "server.transcoder.binary: "+dir+" is not a regular file")

	s.Transcoder.Binary = plain
	if runtime.GOOS == "windows" {
		require.NoError(t, s.CheckFiles())
	} else {
		require.ErrorContains(t, s.CheckFiles(), "server.transcoder.binary: "+plain+" is not executable")
	}

	s.Transcoder.Binary = exe
	s.AssetsDir = exe
	require.ErrorContains(t, s.CheckFiles(), "server.assets_dir: "+exe+" is not a directory")
	s.AssetsDir = filepath.Join(dir, "missing")
	require.ErrorContains(t, s.CheckFiles(), "server.assets_dir: ")

	s.Transcoder.Binary = dir
	var es Errors
	require.ErrorAs(t, s.CheckFiles(), &es)
	assert.Len(t, es, 2)
}

// withTLS sets the certificate pair on s.
func withTLS(s *Server) {
	s.TLS.CertFile, s.TLS.KeyFile = "/etc/os/cert.pem", "/etc/os/key.pem"
}

func TestServerTLSCheck(t *testing.T) {
	cases := []struct {
		name string
		set  func(*Server)
		want []string // nil means the section passes
	}{
		{"no tls and no tls_listen", func(*Server) {}, nil},
		{"tls without tls_listen", withTLS, nil},
		{"tls and http.tls_listen", func(s *Server) { withTLS(s); s.HTTP.TLSListen = ":8443" }, nil},
		{"every tls_listen", func(s *Server) {
			withTLS(s)
			s.HTTP.TLSListen, s.API.TLSListen = ":8443", "127.0.0.1:8444"
			s.RTMP.TLSListen, s.RTSP.TLSListen = ":1936", ":8555"
		}, nil},
		{"rtmps only", func(s *Server) { withTLS(s); s.RTMP.Listen, s.RTMP.TLSListen = "", ":1936" }, nil},
		{"rtsp udp with both listeners", func(s *Server) {
			withTLS(s)
			s.RTSP.Listen, s.RTSP.TLSListen, s.RTSP.UDP = ":8554", ":8555", true
		}, nil},
		{"port 0 on both", func(s *Server) {
			withTLS(s)
			s.HTTP.Listen, s.HTTP.TLSListen = "127.0.0.1:0", "127.0.0.1:0"
			s.RTMP.Listen, s.RTMP.TLSListen = ":0", ":0"
		}, nil},
		{"cert without key", func(s *Server) { s.TLS.CertFile = "c.pem" }, []string{"server.tls.cert_file: needs server.tls.key_file"}},
		{"key without cert", func(s *Server) { s.TLS.KeyFile = "k.pem" }, []string{"server.tls.key_file: needs server.tls.cert_file"}},
		{"http.tls_listen without tls", func(s *Server) { s.HTTP.TLSListen = ":8443" }, []string{"server.http.tls_listen: needs server.tls.cert_file and server.tls.key_file"}},
		{"api.tls_listen without tls", func(s *Server) { s.API.TLSListen = ":8444" }, []string{"server.api.tls_listen: needs server.tls.cert_file and server.tls.key_file"}},
		{"rtmp.tls_listen without tls", func(s *Server) { s.RTMP.TLSListen = ":1936" }, []string{"server.rtmp.tls_listen: needs server.tls.cert_file and server.tls.key_file"}},
		{"rtsp.tls_listen without tls", func(s *Server) { s.RTSP.TLSListen = ":8555" }, []string{"server.rtsp.tls_listen: needs server.tls.cert_file and server.tls.key_file"}},
		{"tls_listen with half a pair", func(s *Server) { s.TLS.KeyFile, s.HTTP.TLSListen = "k.pem", ":8443" }, []string{
			"server.tls.key_file: needs server.tls.cert_file",
			"server.http.tls_listen: needs server.tls.cert_file and server.tls.key_file",
		}},
		{"tls_listen not host:port", func(s *Server) { withTLS(s); s.API.TLSListen = "x" }, []string{`server.api.tls_listen: "x" is not host:port`}},
		{"tls_listen bad port", func(s *Server) { withTLS(s); s.RTSP.TLSListen = ":65536" }, []string{`server.rtsp.tls_listen: ":65536": the port must be a number from 0 to 65535`}},
		{"http.tls_listen is http.listen", func(s *Server) { withTLS(s); s.HTTP.TLSListen = ":8080" }, []string{`server.http.tls_listen: ":8080" is also server.http.listen`}},
		{"api.tls_listen is api.listen", func(s *Server) { withTLS(s); s.API.TLSListen = "127.0.0.1:8081" }, []string{`server.api.tls_listen: "127.0.0.1:8081" is also server.api.listen`}},
		{"rtmp.tls_listen is rtmp.listen", func(s *Server) { withTLS(s); s.RTMP.Listen, s.RTMP.TLSListen = ":1935", ":1935" }, []string{`server.rtmp.tls_listen: ":1935" is also server.rtmp.listen`}},
		{"rtsp.tls_listen is rtsp.listen", func(s *Server) { withTLS(s); s.RTSP.Listen, s.RTSP.TLSListen = ":8554", ":8554" }, []string{`server.rtsp.tls_listen: ":8554" is also server.rtsp.listen`}},
		{"rtsp udp with only tls_listen", func(s *Server) { withTLS(s); s.RTSP.TLSListen, s.RTSP.UDP = ":8555", true }, []string{"server.rtsp.udp: needs server.rtsp.listen"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var s Server
			c.set(&s)
			errs := s.check()
			got := make([]string, 0, len(errs))
			for _, err := range errs {
				got = append(got, err.Error())
			}
			if c.want == nil {
				assert.Empty(t, got)
				return
			}
			assert.Equal(t, c.want, got)
		})
	}
}

func TestServerTLSDiff(t *testing.T) {
	var s Server
	for key, set := range map[string]func(*Server){
		"server.tls.cert_file":   func(o *Server) { o.TLS.CertFile = "c.pem" },
		"server.tls.key_file":    func(o *Server) { o.TLS.KeyFile = "k.pem" },
		"server.http.tls_listen": func(o *Server) { o.HTTP.TLSListen = ":8443" },
		"server.api.tls_listen":  func(o *Server) { o.API.TLSListen = ":8444" },
		"server.rtmp.tls_listen": func(o *Server) { o.RTMP.TLSListen = ":1936" },
		"server.rtsp.tls_listen": func(o *Server) { o.RTSP.TLSListen = ":8555" },
	} {
		o := s
		set(&o)
		assert.Equal(t, []string{key}, s.Diff(o), key)
		assert.Equal(t, []string{key}, o.Diff(s), key)
	}
	// None has a default: Resolved leaves them as given.
	r := s.Resolved()
	assert.Empty(t, r.TLS.CertFile+r.TLS.KeyFile+r.HTTP.TLSListen+r.API.TLSListen+r.RTMP.TLSListen+r.RTSP.TLSListen)
	var o Server
	withTLS(&o)
	o.HTTP.TLSListen, o.API.TLSListen, o.RTMP.TLSListen, o.RTSP.TLSListen = "a:1", "b:2", "c:3", "d:4"
	r = o.Resolved()
	assert.Equal(t, o.TLS, r.TLS)
	assert.Equal(t, []string{"a:1", "b:2", "c:3", "d:4"}, []string{r.HTTP.TLSListen, r.API.TLSListen, r.RTMP.TLSListen, r.RTSP.TLSListen})
}

func TestServerTLSCheckFiles(t *testing.T) {
	dir := t.TempDir()
	cert := filepath.Join(dir, "cert.pem")
	key := filepath.Join(dir, "key.pem")
	require.NoError(t, os.WriteFile(cert, []byte("not a certificate"), 0o600))
	require.NoError(t, os.WriteFile(key, []byte("not a key"), 0o600))

	var s Server
	s.TLS.CertFile, s.TLS.KeyFile = cert, key
	require.NoError(t, s.CheckFiles(), "the pair itself is server.New's check")

	s.TLS.CertFile = filepath.Join(dir, "missing")
	require.ErrorContains(t, s.CheckFiles(), "server.tls.cert_file: ")
	s.TLS.CertFile = dir
	require.EqualError(t, s.CheckFiles(), "server.tls.cert_file: "+dir+" is not a regular file")

	s.TLS.CertFile = cert
	s.TLS.KeyFile = filepath.Join(dir, "missing")
	require.ErrorContains(t, s.CheckFiles(), "server.tls.key_file: ")
	s.TLS.KeyFile = dir
	require.EqualError(t, s.CheckFiles(), "server.tls.key_file: "+dir+" is not a regular file")

	s.TLS.CertFile = filepath.Join(dir, "missing")
	var es Errors
	require.ErrorAs(t, s.CheckFiles(), &es)
	assert.Len(t, es, 2)
}

func TestParseTLSKeys(t *testing.T) {
	p, err := Parse([]byte(head()+`server:
  tls: {cert_file: /etc/os/cert.pem, key_file: /etc/os/key.pem}
  http: {listen: ":80", tls_listen: ":443"}
  api: {listen: "127.0.0.1:8081", tls_listen: ":8444"}
  rtmp: {listen: ":1935", tls_listen: ":1936"}
  rtsp: {listen: ":8554", tls_listen: ":8555", udp: true}
`), testOpt)
	require.NoError(t, err)
	assert.Equal(t, "/etc/os/cert.pem", p.Doc.Server.TLS.CertFile)
	assert.Equal(t, "/etc/os/key.pem", p.Doc.Server.TLS.KeyFile)
	assert.Equal(t, ":443", p.Doc.Server.HTTP.TLSListen)
	assert.Equal(t, ":8444", p.Doc.Server.API.TLSListen)
	assert.Equal(t, ":1936", p.Doc.Server.RTMP.TLSListen)
	assert.Equal(t, ":8555", p.Doc.Server.RTSP.TLSListen)

	_, err = Parse([]byte(head()+"server: {tls: {cert: x}}\n"), testOpt)
	var se *SyntaxError
	require.ErrorAs(t, err, &se)
	assert.Contains(t, err.Error(), "cert")
}

func TestRTSPSRTPConfig(t *testing.T) {
	const sameHost = "server.rtsp.srtp: with udp, listen and tls_listen must name the same host"
	rtsp := func(listen, tlsListen string, udp, srtp bool) func(*Server) {
		return func(s *Server) {
			withTLS(s)
			s.RTSP.Listen, s.RTSP.TLSListen, s.RTSP.UDP, s.RTSP.SRTP = listen, tlsListen, udp, srtp
		}
	}
	cases := []struct {
		name string
		set  func(*Server)
		want []string // nil means the section passes
	}{
		{"srtp with tls_listen", rtsp("", ":5555", false, true), nil},
		{"srtp without tls_listen", rtsp(":5554", "", false, true), []string{"server.rtsp.srtp: needs server.rtsp.tls_listen"}},
		{"udp with tls_listen and srtp, no listen", rtsp("", ":5555", true, true), nil},
		{"udp with tls_listen, no srtp, no listen", rtsp("", ":5555", true, false), []string{"server.rtsp.udp: needs server.rtsp.listen"}},
		{"udp, srtp, a host and none", rtsp("127.0.0.1:5554", ":5555", true, true), []string{sameHost}},
		{"udp, srtp, no host on either", rtsp(":5554", ":5555", true, true), nil},
		{"udp, srtp, no host and 0.0.0.0", rtsp(":5554", "0.0.0.0:5555", true, true), nil},
		{"udp, srtp, 0.0.0.0 and ::1", rtsp("0.0.0.0:5554", "[::1]:5555", true, true), []string{sameHost}},
		// One host in two spellings is one host.
		{"udp, srtp, no host and ::", rtsp(":5554", "[::]:5555", true, true), nil},
		{"udp, srtp, 0.0.0.0 and ::", rtsp("0.0.0.0:5554", "[::]:5555", true, true), nil},
		{"udp, srtp, ::1 and 0:0::1", rtsp("[::1]:5554", "[0:0::1]:5555", true, true), nil},
		{"udp, srtp, ::1 twice", rtsp("[::1]:5554", "[::1]:5555", true, true), nil},
		{"udp, srtp, 127.0.0.1 and its mapped form", rtsp("127.0.0.1:5554", "[::ffff:127.0.0.1]:5555", true, true), nil},
		{"udp, srtp, one zone in two spellings", rtsp("[fe80::1%eth0]:5554", "[fe80:0::1%eth0]:5555", true, true), nil},
		{"udp, srtp, two zones", rtsp("[fe80::1%eth0]:5554", "[fe80::1%eth1]:5555", true, true), []string{sameHost}},
		{"udp, srtp, ::1 and ::2", rtsp("[::1]:5554", "[::2]:5555", true, true), []string{sameHost}},
		// A host name is compared as written.
		{"udp, srtp, one name", rtsp("media.example:5554", "media.example:5555", true, true), nil},
		{"udp, srtp, two names", rtsp("media.example:5554", "MEDIA.example:5555", true, true), []string{sameHost}},
		// Without udp there is no pair, and the hosts are free.
		{"srtp, two hosts, no udp", rtsp("127.0.0.1:5554", ":5555", false, true), nil},
		// Without srtp the pair is the plain listener's alone, as before.
		{"udp, two hosts, no srtp", rtsp("127.0.0.1:5554", ":5555", true, false), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var s Server
			c.set(&s)
			errs := s.check()
			got := make([]string, 0, len(errs))
			for _, err := range errs {
				got = append(got, err.Error())
			}
			if c.want == nil {
				assert.Empty(t, got)
				return
			}
			assert.Equal(t, c.want, got)
		})
	}

	// The key is parsed under server.rtsp, and is off by default.
	p, err := Parse([]byte(head()+"server:\n  tls: {cert_file: /c.pem, key_file: /k.pem}\n  rtsp: {tls_listen: \":5555\", srtp: true}\n"), testOpt)
	require.NoError(t, err)
	assert.True(t, p.Doc.Server.RTSP.SRTP)
	var off Server
	assert.False(t, off.Resolved().RTSP.SRTP)

	// A change of the key is a change of the server section, which needs a
	// restart as every other key of it does.
	var s Server
	rtsp("", ":5555", false, false)(&s)
	o := s
	o.RTSP.SRTP = true
	assert.Equal(t, []string{"server.rtsp.srtp"}, s.Diff(o))
	assert.Equal(t, []string{"server.rtsp.srtp"}, o.Diff(s))
}

// corsErrs parses a config whose server.api.cors block is block (flow
// YAML), and returns the parse's error texts, nil when it passes, and the
// parsed block.
func corsErrs(t *testing.T, block string) ([]string, CORS) {
	t.Helper()
	p, err := Parse([]byte(head()+"server: {api: {cors: "+block+"}}\n"), testOpt)
	if err == nil {
		return nil, p.Doc.Server.API.CORS
	}
	var es Errors
	require.ErrorAs(t, err, &es, err.Error())
	got := make([]string, 0, len(es))
	for _, e := range es {
		got = append(got, e.Error())
	}
	return got, CORS{}
}

// flowList is vs as a flow sequence of double-quoted YAML strings.
func flowList(vs ...string) string {
	q := make([]string, 0, len(vs))
	for _, v := range vs {
		q = append(q, strconv.Quote(v))
	}
	return "[" + strings.Join(q, ", ") + "]"
}

const notOrigin = " is not an origin: write * or scheme://host[:port], with http or https and no path, query or credentials"

func TestCORSOrigins(t *testing.T) {
	for _, v := range []string{"*", "http://127.0.0.1:8090", "https://console.example", "http://[::1]:8090", "https://c.example:8443", "http://h_x.example"} {
		got, c := corsErrs(t, "{origins: "+flowList(v)+"}")
		assert.Nil(t, got, v)
		assert.Equal(t, []string{v}, c.Origins, v)
	}
	got, c := corsErrs(t, "{origins: "+flowList("http://127.0.0.1:8090", "https://console.example", "http://[::1]:8090")+"}")
	assert.Nil(t, got)
	assert.Len(t, c.Origins, 3)

	for _, c := range []struct{ v, want string }{
		{"null", `"null"` + notOrigin},
		{"http://h/", `"http://h/"` + notOrigin},
		{"http://h/x", `"http://h/x"` + notOrigin},
		{"HTTP://h", `write "http://h"`},
		{"http://H.example", `write "http://h.example"`},
		{"https://h:443", `write "https://h"`},
		{"http://h:80", `write "http://h"`},
		{"http://h:080", `write "http://h"`},
		{"http://h:08090", `write "http://h:8090"`},
		{"http://h:", `write "http://h"`},
		{"http://[::0001]:8090", `write "http://[::1]:8090"`},
		{"http://[0:0:0:0:0:0:0:1]", `write "http://[::1]"`},
		{"http://u@h", `"http://u@h"` + notOrigin},
		{"http://u:p@h", `"http://u:p@h"` + notOrigin},
		{"http://h?x", `"http://h?x"` + notOrigin},
		{"http://h?", `"http://h?"` + notOrigin},
		{"http://h#f", `"http://h#f"` + notOrigin},
		{"ftp://h", `"ftp://h"` + notOrigin},
		{"http://h:0", `"http://h:0"` + notOrigin},
		{"http://h:65536", `"http://h:65536"` + notOrigin},
		{"http://", `"http://"` + notOrigin},
		{"http:h", `"http:h"` + notOrigin},
		{"//h", `"//h"` + notOrigin},
		{"h", `"h"` + notOrigin},
		{"", `""` + notOrigin},
		{"http://[fe80::1%25eth0]", `"http://[fe80::1%25eth0]"` + notOrigin},
		{"http://[::ffff:127.0.0.1]", `"http://[::ffff:127.0.0.1]"` + notOrigin},
		{"http://[127.0.0.1]", `"http://[127.0.0.1]"` + notOrigin},
		{"http://é.example", `"http://é.example"` + notOrigin},
		{"http://h%41", `"http://h%41"` + notOrigin},
		{"http://h x", `"http://h x"` + notOrigin},
	} {
		got, _ := corsErrs(t, "{origins: "+flowList(c.v)+"}")
		assert.Equal(t, []string{"server.api.cors.origins[0]: " + c.want}, got, c.v)
	}

	// Only the value is quoted, cut as every quoted value is.
	long := "http://" + strings.Repeat("a", 100) + "/"
	got, _ = corsErrs(t, "{origins: "+flowList(long)+"}")
	require.Len(t, got, 1)
	assert.Equal(t, "server.api.cors.origins[0]: "+spec.Quote(long)+notOrigin, got[0])

	got, _ = corsErrs(t, "{origins: "+flowList("http://h", "https://h", "http://h")+"}")
	assert.Equal(t, []string{`server.api.cors.origins[2]: "http://h" is repeated`}, got)

	many := make([]string, 0, 17)
	for i := range 17 {
		many = append(many, "http://h:"+strconv.Itoa(8000+i))
	}
	got, _ = corsErrs(t, "{origins: "+flowList(many...)+"}")
	assert.Equal(t, []string{"server.api.cors.origins: at most 16 origins"}, got)
	got, _ = corsErrs(t, "{origins: "+flowList(many[:16]...)+"}")
	assert.Nil(t, got)

	got, _ = corsErrs(t, "{origins: "+flowList("http://h", "*")+"}")
	assert.Equal(t, []string{`server.api.cors.origins: "*" must be the only origin`}, got)

	// Empty and absent are CORS off.
	got, c = corsErrs(t, "{origins: []}")
	assert.Nil(t, got)
	assert.Empty(t, c.Origins)
}

func TestCORSStarWithCredentials(t *testing.T) {
	got, _ := corsErrs(t, `{origins: ["*"], credentials: true}`)
	assert.Equal(t, []string{`server.api.cors.credentials: cannot be true while origins holds "*"`}, got)
	got, c := corsErrs(t, `{origins: ["http://h"], credentials: true}`)
	assert.Nil(t, got)
	assert.True(t, c.Credentials)
	got, _ = corsErrs(t, `{origins: ["*"], credentials: false}`)
	assert.Nil(t, got)
}

func TestCORSMethods(t *testing.T) {
	got, c := corsErrs(t, "{methods: [GET, HEAD, PUT, DELETE, POST]}")
	assert.Nil(t, got)
	assert.Equal(t, []string{"GET", "HEAD", "PUT", "DELETE", "POST"}, c.Methods)
	got, c = corsErrs(t, "{methods: [POST]}")
	assert.Nil(t, got)
	assert.Equal(t, []string{"POST"}, c.Methods)

	const of = " is not a method of the API (GET, HEAD, PUT, DELETE, POST)"
	for _, m := range []string{"PATCH", "get", "TRACE", "OPTIONS", ""} {
		got, _ := corsErrs(t, "{methods: "+flowList("GET", m)+"}")
		assert.Equal(t, []string{"server.api.cors.methods[1]: " + strconv.Quote(m) + of}, got, m)
	}
	got, _ = corsErrs(t, "{methods: [GET, PUT, GET]}")
	assert.Equal(t, []string{`server.api.cors.methods[2]: "GET" is repeated`}, got)
}

func TestCORSHeaders(t *testing.T) {
	for _, key := range []string{"headers", "expose_headers"} {
		pick := func(c CORS) []string {
			if key == "headers" {
				return c.Headers
			}
			return c.ExposeHeaders
		}
		got, c := corsErrs(t, "{"+key+": [X-Requested-By, If-Match, \"!#$%&'*+.^_`|~09Az-\"]}")
		assert.Nil(t, got, key)
		assert.Equal(t, []string{"X-Requested-By", "If-Match", "!#$%&'*+.^_`|~09Az-"}, pick(c), key)

		const tok = " is not a header name (an RFC 7230 token)"
		for _, h := range []string{"X Bad", "a:b", "", "é", "a\tb", "(x)", "a/b", `a"b`} {
			got, _ := corsErrs(t, "{"+key+": "+flowList(h)+"}")
			assert.Equal(t, []string{"server.api.cors." + key + "[0]: " + strconv.Quote(h) + tok}, got, key+" "+h)
		}
		got, _ = corsErrs(t, "{"+key+": [If-Match, ETag, if-match]}")
		assert.Equal(t, []string{"server.api.cors." + key + `[2]: "if-match" is repeated`}, got, key)
	}
}

func TestCORSMaxAge(t *testing.T) {
	var s Server
	require.NotNil(t, s.Resolved().API.CORS.MaxAgeSec)
	assert.Equal(t, 600, *s.Resolved().API.CORS.MaxAgeSec)
	for _, v := range []int{0, 1, 600, 86400} {
		got, c := corsErrs(t, "{max_age_sec: "+strconv.Itoa(v)+"}")
		assert.Nil(t, got, v)
		require.NotNil(t, c.MaxAgeSec, v)
		assert.Equal(t, v, *c.MaxAgeSec, v)
		var o Server
		o.API.CORS = c
		assert.Equal(t, v, *o.Resolved().API.CORS.MaxAgeSec, "0 is kept, not the default")
	}
	for _, v := range []int{-1, 86401} {
		got, _ := corsErrs(t, "{max_age_sec: "+strconv.Itoa(v)+"}")
		assert.Equal(t, []string{"server.api.cors.max_age_sec: 0 to 86400"}, got, v)
	}
}

func TestCORSDefaults(t *testing.T) {
	want := func(t *testing.T, c CORS) {
		t.Helper()
		assert.Empty(t, c.Origins)
		assert.Equal(t, []string{"GET", "HEAD", "PUT", "DELETE", "POST"}, c.Methods)
		assert.Equal(t, []string{"Authorization", "If-Match", "If-None-Match", "Content-Type"}, c.Headers)
		assert.Equal(t, []string{"ETag"}, c.ExposeHeaders)
		assert.False(t, c.Credentials)
		require.NotNil(t, c.MaxAgeSec)
		assert.Equal(t, 600, *c.MaxAgeSec)
	}
	var s Server
	r := s.Resolved().API.CORS
	assert.Nil(t, r.Origins)
	want(t, r)

	// Empty lists take their defaults too.
	got, c := corsErrs(t, "{origins: [], methods: [], headers: [], expose_headers: []}")
	require.Nil(t, got)
	s.API.CORS = c
	want(t, s.Resolved().API.CORS)

	// Resolved hands out its own lists: changing one changes no default.
	r.Methods[0], r.Headers[0], r.ExposeHeaders[0] = "x", "x", "x"
	*r.MaxAgeSec = 1
	want(t, Server{}.Resolved().API.CORS)

	// A list as written is kept, and never shared with the result.
	var o Server
	o.API.CORS.Headers = []string{"X-A"}
	o.API.CORS.Origins = []string{"http://h"}
	ro := o.Resolved().API.CORS
	assert.Equal(t, []string{"X-A"}, ro.Headers)
	assert.Equal(t, []string{"http://h"}, ro.Origins)
	assert.Equal(t, ro, o.Resolved().Resolved().API.CORS)
}

func TestCORSRestartRequired(t *testing.T) {
	var s Server
	s.API.CORS.Origins = []string{"http://a", "http://b"}
	n := func(v int) *int { return &v }
	for key, set := range map[string]func(*Server){
		"server.api.cors.origins":        func(o *Server) { o.API.CORS.Origins = []string{"http://a", "http://b", "http://c"} },
		"server.api.cors.methods":        func(o *Server) { o.API.CORS.Methods = []string{"GET"} },
		"server.api.cors.headers":        func(o *Server) { o.API.CORS.Headers = []string{"X-A"} },
		"server.api.cors.expose_headers": func(o *Server) { o.API.CORS.ExposeHeaders = []string{"ETag", "Retry-After"} },
		"server.api.cors.credentials":    func(o *Server) { o.API.CORS.Credentials = true },
		"server.api.cors.max_age_sec":    func(o *Server) { o.API.CORS.MaxAgeSec = n(0) },
	} {
		o := s
		set(&o)
		assert.Equal(t, []string{key}, s.Diff(o), key)
		assert.Equal(t, []string{key}, o.Diff(s), key)
	}
	for name, origins := range map[string][]string{
		"removed":   {"http://a"},
		"reordered": {"http://b", "http://a"},
		"none":      nil,
	} {
		o := s
		o.API.CORS.Origins = origins
		assert.Equal(t, []string{"server.api.cors.origins"}, s.Diff(o), name)
	}
	// A value with a space is not two values.
	o := s
	o.API.CORS.Origins = []string{"http://a http://b"}
	assert.Equal(t, []string{"server.api.cors.origins"}, s.Diff(o))

	// Equal blocks, and the defaults absent against written out: none.
	o = s
	o.API.CORS.Origins = []string{"http://a", "http://b"}
	assert.Empty(t, s.Diff(o))
	var a Server
	w := a
	w.API.CORS.Methods = []string{"GET", "HEAD", "PUT", "DELETE", "POST"}
	w.API.CORS.Headers = []string{"Authorization", "If-Match", "If-None-Match", "Content-Type"}
	w.API.CORS.ExposeHeaders = []string{"ETag"}
	w.API.CORS.MaxAgeSec = n(600)
	w.API.CORS.Origins = []string{}
	assert.Empty(t, a.Diff(w))
	assert.Empty(t, w.Diff(a))
	assert.Empty(t, a.Diff(a.Resolved()))
}

func TestFlattenDereferences(t *testing.T) {
	x, y := 30, 30
	var s, o Server
	s.API.CORS.MaxAgeSec, o.API.CORS.MaxAgeSec = &x, &y
	require.NotSame(t, s.API.CORS.MaxAgeSec, o.API.CORS.MaxAgeSec)
	assert.Empty(t, s.Diff(o))

	m := map[string]string{}
	flatten("server", reflect.ValueOf(s), m)
	assert.Equal(t, "30", m["server.api.cors.max_age_sec"])
	flatten("server", reflect.ValueOf(Server{}), m)
	assert.Equal(t, "<nil>", m["server.api.cors.max_age_sec"])
	for k, v := range m {
		assert.NotContains(t, v, "0x", k)
	}
}

// TestMaskCORSHeaderNames checks that the config editor's view shows
// server.api.cors.headers, a list of names, as written, so that a write of
// that view keeps it, while every other headers key, and anything secret
// in or beside the list, is hidden as before.
func TestMaskCORSHeaderNames(t *testing.T) {
	const block = "server:\n  api:\n    cors:\n      origins: [\"http://h\"]\n      headers: [Authorization, X-A]\n      expose_headers: [ETag]\n"
	text := []byte(head() + block)
	out, err := Mask(text)
	require.NoError(t, err)
	assert.Equal(t, string(text), string(out), "nothing to hide")

	// A write of the view, changed elsewhere, keeps the list.
	sent := bytes.Replace(out, []byte(`"http://h"`), []byte(`"http://g"`), 1)
	got, err := Unmask(sent, text)
	require.NoError(t, err)
	assert.Contains(t, string(got), "headers: [Authorization, X-A]")

	for name, c := range map[string]struct{ block, secret string }{
		"a URL's password in the list": {
			"server:\n  api:\n    cors:\n      headers: [\"http://u:pw-1@h.example/\"]\n", "pw-1",
		},
		"a comment beside the list": {
			"server:\n  api:\n    cors:\n      headers: [X-A] # Authorization: Bearer tok-1\n", "tok-1",
		},
		"a mapping": {
			"server:\n  api:\n    cors:\n      headers: {Authorization: tok-2}\n", "tok-2",
		},
		"another case": {
			"server:\n  api:\n    cors:\n      Headers: [tok-3]\n", "tok-3",
		},
		"outside cors": {
			"server:\n  api:\n    headers: [tok-4]\n", "tok-4",
		},
		"a list with a mapping": {
			"server:\n  api:\n    cors:\n      headers: [X-A, {a: tok-5}]\n", "tok-5",
		},
	} {
		out, err := Mask([]byte(head() + c.block))
		require.NoError(t, err, name)
		assert.NotContains(t, string(out), c.secret, name)
	}
}
