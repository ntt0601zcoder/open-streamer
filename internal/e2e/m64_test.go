package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/events"
	"github.com/ntt0601zcoder/open-streamer/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/internal/token"
	"github.com/ntt0601zcoder/open-streamer/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/pkg/rtsp"
)

// The M6.4 scenarios prove R-SE1's exit criterion against the whole server
// (the M5a harness): every viewer of every output is a session record that
// the API lists and kicks; a stream with play_auth refuses every bad token
// on every output and plays a good one; a token's expiry ends its viewers;
// a live edit ends exactly the viewers it should; no token or secret leaves
// the server; the counts agree; the session events reach only the targets
// that ask for them; and a trusted proxy's X-Forwarded-For names the
// viewer.
//
// Each test starts its own server with cam (the looped fixture, every
// output on) and makes its own plays: the suite is shuffled and no test
// reads another's log or counters. ffmpeg plays where a scenario names a
// player; elsewhere the players are the test's own clients (m64Client),
// whose requests the test controls exactly. A refusal is judged by the
// server (its record, its counters, its answer), never by a peer's exit
// code or exit time: VLC exits 0 on a refusal, VLC and GStreamer reconnect
// after an SRT rejection, and ffmpeg retries a mid-play DASH 403 at once
// (Task 0, P5). Every peer run is bounded by m64Peer and killed with its
// process group. Tokens are signed with token.Sign: openstreamer
// sign-token is package main's, proved by its own tests (F14).

const (
	// m64Secret is the token secret of the scenarios' servers, m64Secret2
	// the one TestM64LiveEdit replaces it with, and m64Foreign one no
	// server has: a token signed with it is invalid.
	m64Secret  = "m64-play-secret-0123456789"
	m64Secret2 = "m64-play-secret-9876543210"
	m64Foreign = "m64-foreign-secret-0123456789"
	// m64Minter is the config user of the token role, and m64MinterPW its
	// password.
	m64Minter   = "mint"
	m64MinterPW = "mint-password-for-e2e"
	// m64Peer is the deadline of every ffmpeg run.
	m64Peer = 30 * time.Second
	// m64Refusal is the deadline of an ffmpeg run that is to be refused:
	// the server's counters judge it, and the run is killed by then.
	m64Refusal = 10 * time.Second
	// m64Idle is the idle_timeout_sec of the scenarios with inferred
	// sessions, and m64IdleSec its text.
	m64Idle    = 5 * time.Second
	m64IdleSec = "5"
	// m64Leave bounds the end of a connection's record after its player
	// left, and of a revoked session's record after the revoke's cause
	// (R-SE1.1, .5; Review Focus 3).
	m64Leave = 2 * time.Second
	// m64Exit bounds the exit of a kicked connection player (R-SE1.2).
	m64Exit = 5 * time.Second
)

// m64Opt is what a scenario's server has beside the M5a config.
type m64Opt struct {
	// sessions are the lines of the sessions section ("token_secret: …");
	// nil leaves the section out.
	sessions []string
	debug    bool   // log at the debug level
	udp      bool   // RTSP over UDP on the plain listener
	users    string // more entries of the users list
	hooks    string // a webhooks section (m63Hooks)
}

// m64Section is a sessions section of the given lines.
func m64Section(lines []string) string {
	if lines == nil {
		return ""
	}
	s := "\n# The play sessions.\nsessions:\n"
	for _, l := range lines {
		s += "  " + l + "\n"
	}
	return s
}

// m64Secrets is the sessions lines of m64Secret with idle_timeout_sec 5
// and extra lines.
func m64Secrets(extra ...string) []string {
	return append([]string{`token_secret: "` + m64Secret + `"`, "idle_timeout_sec: " + m64IdleSec}, extra...)
}

// m64Config is the M5a config with o applied.
func m64Config(t *testing.T, o m64Opt) string {
	t.Helper()
	text := m5aConfig("", "")
	if o.udp {
		text = m5aOnce(t, text, "  rtsp: {listen: \"127.0.0.1:0\"}\n", "  rtsp: {listen: \"127.0.0.1:0\", udp: true}\n")
	}
	if o.debug {
		text = m5aOnce(t, text, "log: {level: info,", "log: {level: debug,")
	}
	if o.users != "" {
		text = m5aOnce(t, text, "\n\n# The VOD mounts", "\n"+o.users+"\n# The VOD mounts")
	}
	return text + m64Section(o.sessions) + o.hooks
}

// m64Server starts a server from m64Config(o), stopped when the test ends.
func m64Server(t *testing.T, o m64Opt) *m5a {
	t.Helper()
	path := filepath.Join(t.TempDir(), "openstreamer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(m64Config(t, o)), 0o600))
	return m5aStart(t, path)
}

// m64User is a users entry of the token role with the stream allowlist.
func m64User(streams string) string {
	return "  - name: " + m64Minter + "\n    role: token\n    password: \"" + m5aHash(m64MinterPW) + "\"\n    streams: " + streams + "\n"
}

// m64Cam is a stream of the fixture with every output on, play_auth as
// given.
func m64Cam(t *testing.T, name string, playAuth bool) spec.Stream {
	t.Helper()
	sp := m5aSpec(name, m5aSource(t))
	sp.Outputs.PlayAuth = playAuth
	return sp
}

// m64Ready creates sp and waits until it runs and its packager lists two
// segments. It asks the packager, not the media listener: a playlist
// request would open a session (and be refused under play_auth).
func m64Ready(t *testing.T, m *m5a, sp spec.Stream) {
	t.Helper()
	m63Create(t, m, sp)
	m.running(t, sp.Name)
	m64Listed(t, m, sp.Name)
}

// m64Listed waits until the HLS packager of served lists two segments.
func m64Listed(t *testing.T, m *m5a, served string) {
	t.Helper()
	m64ListedN(t, m, served, 2)
}

// m64ListedN waits until the HLS packager of served lists n segments.
func m64ListedN(t *testing.T, m *m5a, served string, n int) {
	t.Helper()
	m5aUntil(t, m5aWait, func() bool {
		p, ok := m.srv.Manager().Packager(stream.OutHLS, served)
		return ok && p.Snapshot().Listed >= n
	}, "%s's packager lists %d segments", served, n)
}

// m64Sign signs a token.
func m64Sign(t *testing.T, secret string, a token.Action, name string, exp time.Time, id string) string {
	t.Helper()
	tok, err := token.Sign([]byte(secret), token.Claims{Action: a, Stream: name, Expires: exp, ID: id})
	require.NoError(t, err)
	return tok
}

// m64Good is a play token of cam under m64Secret, valid for an hour.
func m64Good(t *testing.T) string {
	t.Helper()
	return m64Sign(t, m64Secret, token.Play, "cam", time.Now().Add(time.Hour), "")
}

// m64Sig is a token's signature, its last part.
func m64Sig(tok string) string { return tok[strings.LastIndexByte(tok, '.')+1:] }

// m64With is u with the token query; an SRT URL's stream ID gets it in its
// resource (live/cam?token=T, R-SE5).
func m64With(u, tok string) string {
	if tok == "" {
		return u
	}
	return u + "?token=" + tok
}

// m64Mint mints a token of name over the API as m's user, with the body
// given ("" for none), and returns the answer.
func m64Mint(t *testing.T, m *m5a, name, body string) m5aResp {
	t.Helper()
	return m.do(t, http.MethodPost, "/api/v1/streams/"+name+"/token", []byte(body), "Content-Type", "application/json")
}

// m64Minted is a token of cam that m64Mint answered 200 with, and its
// expiry.
func m64Minted(t *testing.T, m *m5a, body string) (string, time.Time) {
	t.Helper()
	r := m64Mint(t, m, "cam", body)
	require.Equal(t, http.StatusOK, r.code, "the mint: %s", e2eShow(r.body))
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	require.NoError(t, json.Unmarshal(r.body, &out), "%s", e2eShow(r.body))
	require.NotEmpty(t, out.Token)
	return out.Token, out.ExpiresAt
}

// m64List is GET /api/v1/sessions with query q, as the viewer.
func m64List(t *testing.T, m *m5a, q string) []sessions.Record {
	t.Helper()
	code, body := m.as(m5aViewer, m5aViewerPW).get(t, "/api/v1/sessions"+q)
	require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
	var out struct {
		Sessions []sessions.Record `json:"sessions"`
		Total    int               `json:"total"`
	}
	require.NoError(t, json.Unmarshal(body, &out), "%s", e2eShow(body))
	require.Len(t, out.Sessions, out.Total, "total counts the records (no limit is reached)")
	return out.Sessions
}

// m64Get is GET /api/v1/sessions/{id}: the record and whether it is there.
func m64Get(t *testing.T, m *m5a, id string) (sessions.Record, bool) {
	t.Helper()
	code, body := m.as(m5aViewer, m5aViewerPW).get(t, "/api/v1/sessions/"+id)
	if code == http.StatusNotFound {
		return sessions.Record{}, false
	}
	require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
	var rec sessions.Record
	require.NoError(t, json.Unmarshal(body, &rec), "%s", e2eShow(body))
	return rec, true
}

// m64Kick is DELETE /api/v1/sessions/{id} as the editor, which must be
// answered 204.
func m64Kick(t *testing.T, m *m5a, id string) {
	t.Helper()
	r := m.do(t, http.MethodDelete, "/api/v1/sessions/"+id, nil)
	require.Equal(t, http.StatusNoContent, r.code, "DELETE session: %s", e2eShow(r.body))
}

// m64Of returns the records of output out (and of the transport, when not
// "") among recs.
func m64Of(recs []sessions.Record, out sessions.Output, transport string) []sessions.Record {
	var got []sessions.Record
	for _, r := range recs {
		if r.Output == out && (transport == "" || r.Transport == transport) {
			got = append(got, r)
		}
	}
	return got
}

// m64Wait waits until the records of query q number n and returns them.
func m64Wait(t *testing.T, m *m5a, q string, n int, d time.Duration) []sessions.Record {
	t.Helper()
	var recs []sessions.Record
	m5aUntil(t, d, func() bool {
		recs = m64List(t, m, q)
		return len(recs) == n
	}, "%d sessions of %q (%d now)", n, q, &recs)
	return recs
}

// m64IDs are the records' IDs, sorted.
func m64IDs(recs []sessions.Record) []string {
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.ID)
	}
	slices.Sort(out)
	return out
}

// m64Refused is openstreamer_play_refused_total of an output and reason.
func m64Refused(t *testing.T, m *m5a, out sessions.Output, reason string) float64 {
	t.Helper()
	return m.metric(t, "openstreamer_play_refused_total", "output", string(out), "reason", reason)
}

// m64Reasons are the refusal reasons of R-SE9.
var m64Reasons = []string{"missing", "invalid", "expired", "held"}

// m64RefusedAll is every series of openstreamer_play_refused_total, keyed
// "output/reason", in one scrape.
func m64RefusedAll(t *testing.T, m *m5a) map[string]float64 {
	t.Helper()
	samples := m.scrape(t)
	out := map[string]float64{}
	for _, o := range sessions.Outputs {
		for _, r := range m64Reasons {
			out[string(o)+"/"+r] = m5aFind(t, samples, "openstreamer_play_refused_total", "output", string(o), "reason", r)
		}
	}
	return out
}

// m64Started is the sessions an output started: its
// openstreamer_output_sessions_started_total, or, for SRT, which has no
// such series, its sessions that ended (every reason of
// openstreamer_output_sessions_ended_total) and its live ones
// (openstreamer_output_sessions).
func m64Started(t *testing.T, m *m5a, out sessions.Output) float64 {
	t.Helper()
	samples := m.scrape(t)
	if v, ok := metricstest.Find(samples, "openstreamer_output_sessions_started_total", "output", string(out)); ok {
		return v
	}
	n := m5aFind(t, samples, "openstreamer_output_sessions", "output", string(out))
	ended := 0
	for _, x := range samples {
		if x.Name == "openstreamer_output_sessions_ended_total" && x.Labels["output"] == string(out) {
			n += x.Value
			ended++
		}
	}
	require.Positive(t, ended, "openstreamer_output_sessions_ended_total of %s", out)
	return n
}

// m64Revoked is openstreamer_sessions_revoked_total of an output and
// reason.
func m64Revoked(t *testing.T, m *m5a, out sessions.Output, reason string) float64 {
	t.Helper()
	return m.metric(t, "openstreamer_sessions_revoked_total", "output", string(out), "reason", reason)
}

// m64Row is one way to play: an output, and for RTSP its transport.
type m64Row struct {
	name      string
	out       sessions.Output
	transport string // rtsp: "tcp" or "udp"
}

// The rows: m64Every is every output (RTSP over TCP), m64Conns the
// connection outputs, m64Inferred HLS and DASH.
var (
	m64HLS      = m64Row{"hls", sessions.HLS, ""}
	m64DASH     = m64Row{"dash", sessions.DASH, ""}
	m64HTTPTS   = m64Row{"httpts", sessions.HTTPTS, ""}
	m64RTMP     = m64Row{"rtmp", sessions.RTMP, ""}
	m64RTSP     = m64Row{"rtsp", sessions.RTSP, "tcp"}
	m64RTSPUDP  = m64Row{"rtsp-udp", sessions.RTSP, "udp"}
	m64SRT      = m64Row{"srt", sessions.SRT, ""}
	m64Every    = []m64Row{m64HLS, m64DASH, m64HTTPTS, m64RTMP, m64RTSP, m64SRT}
	m64Conns    = []m64Row{m64HTTPTS, m64RTMP, m64RTSP, m64SRT}
	m64Inferred = []m64Row{m64HLS, m64DASH}
)

// inferred reports whether the row's sessions are inferred (HLS, DASH).
func (r m64Row) inferred() bool { return r.out == sessions.HLS || r.out == sessions.DASH }

// m64Output is the stream.Output of a session output.
func m64Output(o sessions.Output) stream.Output {
	switch o {
	case sessions.HLS:
		return stream.OutHLS
	case sessions.DASH:
		return stream.OutDASH
	case sessions.HTTPTS:
		return stream.OutHTTPTS
	case sessions.RTMP:
		return stream.OutRTMP
	case sessions.RTSP:
		return stream.OutRTSP
	case sessions.SRT:
		return stream.OutSRT
	}
	return ""
}

// url is the row's play URL of served with the token tok ("" for none).
func (r m64Row) url(m *m5a, served, tok string) string {
	return m64With(m.url(m64Output(r.out), served), tok)
}

// m64UA is the User-Agent of a row's HTTP player: the inferred session's
// key holds it, so each player of one address is a session of its own.
func m64UA(r m64Row, who string) string { return "m64-" + r.name + "-" + who }

// m64Proc is one ffmpeg run in the background, killed with its process
// group at m64Peer or the test's end.
type m64Proc struct {
	what   string
	cmd    *exec.Cmd
	cancel context.CancelFunc
	done   chan struct{}
	log    *m64Log
	err    error     // set before done is closed
	at     time.Time // when it exited; set before done is closed
}

// m64Log is a peer's output, with the time its first line holding mark
// was written.
type m64Log struct {
	mu   sync.Mutex
	b    bytes.Buffer
	mark string
	at   time.Time
}

func (l *m64Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Write(p)
	if l.at.IsZero() && l.mark != "" && bytes.Contains(l.b.Bytes(), []byte(l.mark)) {
		l.at = time.Now()
	}
	return len(p), nil
}

func (l *m64Log) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// marked is when the mark was written, zero before.
func (l *m64Log) marked() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at
}

// m64FFArgs are ffmpeg's input arguments that play the row's URL of cam
// with tok, as the User-Agent ua on HLS and DASH.
func m64FFArgs(m *m5a, r m64Row, tok, ua string) []string {
	in := make([]string, 0, 4)
	switch r.out {
	case sessions.HLS, sessions.DASH:
		in = []string{"-user_agent", ua}
	case sessions.RTSP:
		in = []string{"-rtsp_transport", r.transport}
	case sessions.HTTPTS, sessions.RTMP, sessions.SRT:
	}
	return append(in, "-i", r.url(m, "cam", tok))
}

// m64FFmpeg starts ffmpeg with the input arguments in, copying every
// stream to the null muxer; its log marks "Input #0", which ffmpeg writes
// once it has read and probed the input.
func m64FFmpeg(t *testing.T, ffmpeg, what string, d time.Duration, in ...string) *m64Proc {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	args := slices.Concat([]string{"-hide_banner", "-nostdin", "-loglevel", "info"}, in, []string{"-c", "copy", "-f", "null", "-"})
	p := &m64Proc{what: what, cancel: cancel, done: make(chan struct{}), log: &m64Log{mark: "Input #0"}}
	p.cmd = testpeer.Host(ffmpeg).Command(ctx, t, testpeer.Run{}, args...)
	p.cmd.Stdout, p.cmd.Stderr = p.log, p.log
	if err := p.cmd.Start(); err != nil {
		cancel()
		require.NoError(t, err, what)
	}
	go func() {
		err := p.cmd.Wait()
		p.err, p.at = err, time.Now()
		cancel()
		close(p.done)
	}()
	t.Cleanup(p.kill)
	return p
}

// stop interrupts ffmpeg, which closes its input as a player leaving
// does, and kills it if it has not exited 5 s later.
func (p *m64Proc) stop() {
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		p.kill()
	}
}

// kill kills ffmpeg's process group and waits for it; it is idempotent.
func (p *m64Proc) kill() {
	p.cancel()
	<-p.done
}

// exited waits at most d for ffmpeg to exit, and reports whether it did.
func (p *m64Proc) exited(d time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(d):
		return false
	}
}

// tail is the last lines of ffmpeg's log.
func (p *m64Proc) tail() string { return m5c2aLast(p.log.String(), 6) }

// m64Client is one of the test's own players: an HTTP-TS, RTMP, RTSP or
// SRT connection that reads until it ends or end is called, or an HLS or
// DASH poller that asks for its playlist or manifest and a file of it
// every 300 ms until it is answered 403 or end is called.
type m64Client struct {
	what   string
	cancel context.CancelFunc
	done   chan struct{}
	first  chan struct{} // closed at the first media byte, or at the end
	once   sync.Once
	n      atomic.Int64 // media bytes read

	mu    sync.Mutex
	err   error
	ended time.Time
	codes map[int]int // a poller's answers, by status
}

// m64Long is the client of a connection player: an HTTP-TS response lasts
// until its context ends.
var m64Long = &http.Client{}

// m64Open starts a client of the row on cam with tok and, for HLS and
// DASH, the User-Agent ua.
func m64Open(t *testing.T, m *m5a, r m64Row, tok, ua string) *m64Client {
	t.Helper()
	return m64OpenURL(t, m, r, r.url(m, "cam", tok), ua)
}

// m64OpenURL is m64Open of the URL u of the row (one through a proxy, say).
func m64OpenURL(t *testing.T, m *m5a, r m64Row, u, ua string) *m64Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runLimit)
	c := &m64Client{what: r.name + " " + ua, cancel: cancel, done: make(chan struct{}), first: make(chan struct{}), codes: map[int]int{}}
	go func() {
		defer close(c.done)
		defer c.got()
		err := c.run(ctx, m, r, u, ua)
		c.mu.Lock()
		// An HTTP client's error quotes the URL, with its token.
		c.err, c.ended = e2eScrubErr(err), time.Now()
		c.mu.Unlock()
	}()
	t.Cleanup(c.end)
	return c
}

// got marks the first media byte.
func (c *m64Client) got() { c.once.Do(func() { close(c.first) }) }

// add counts n media bytes.
func (c *m64Client) add(n int) {
	if n > 0 {
		c.n.Add(int64(n))
		c.got()
	}
}

func (c *m64Client) run(ctx context.Context, m *m5a, r m64Row, u, ua string) error {
	switch r.out {
	case sessions.HTTPTS:
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		res, err := m64Long.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("e2e: status %d", res.StatusCode)
		}
		return c.copy(res.Body)
	case sessions.RTMP:
		pc, err := rtmp.Play(ctx, u)
		if err != nil {
			return err
		}
		stop := context.AfterFunc(ctx, func() { _ = pc.Close() })
		defer stop()
		defer func() { _ = pc.Close() }()
		for {
			med, err := pc.ReadMedia()
			if err != nil {
				return err
			}
			c.add(len(med.Payload))
		}
	case sessions.RTSP:
		rc, err := rtsp.Dial(ctx, u, rtsp.Config{Transport: r.transport})
		if err != nil {
			return err
		}
		stop := context.AfterFunc(ctx, func() { _ = rc.Close() }) //nolint:contextcheck // Close ends the session; ctx is what ended
		defer stop()
		defer func() { _ = rc.Close() }() //nolint:contextcheck // the session ends with the player
		for {
			p, err := rc.ReadPacket()
			if err != nil {
				return err
			}
			if p.RTP != nil {
				c.add(len(p.RTP.Payload))
			}
		}
	case sessions.SRT:
		cfg := srt.DefaultConfig()
		cfg.StreamId = strings.SplitN(u, "streamid=", 2)[1]
		cfg.ConnectionTimeout = m5aRead
		sc, err := srt.Dial("srt", m.addrs.SRT, cfg)
		if err != nil {
			return err
		}
		stop := context.AfterFunc(ctx, func() { _ = sc.Close() })
		defer stop()
		defer func() { _ = sc.Close() }()
		return c.copy(sc)
	case sessions.HLS, sessions.DASH:
		return c.poll(ctx, r, u, ua)
	}
	return fmt.Errorf("e2e: no client of %s", r.name)
}

// copy reads rd until it fails, counting the bytes.
func (c *m64Client) copy(rd io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := rd.Read(buf)
		c.add(n)
		if err != nil {
			return err
		}
	}
}

// poll is the HLS or DASH poller: every 300 ms the playlist (an HLS
// variant's, when it is a master) or the MPD, then the newest segment of
// the playlist or the MPD's first initialization, each with ua. A 403 ends
// it; any other failure is counted and polled past (a rebuild answers
// 404 for a moment).
func (c *m64Client) poll(ctx context.Context, r m64Row, u, ua string) error {
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		body, code := c.fetch(ctx, u, ua, false)
		if code == http.StatusOK {
			next := m64Next(body, r.out == sessions.DASH)
			if r.out == sessions.HLS && bytes.Contains(body, []byte("#EXT-X-STREAM-INF")) {
				// A master: its first variant's playlist, then its newest segment.
				vu := m64Resolve(u, next)
				body, code = c.fetch(ctx, vu, ua, false)
				next, u = m64Next(body, false), vu
			}
			if code == http.StatusOK && next != "" {
				_, code = c.fetch(ctx, m64Resolve(u, next), ua, true)
			}
		}
		if code == http.StatusForbidden {
			return errors.New("e2e: 403")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// fetch GETs u with ua and returns its body and status (0 when the request
// failed); media counts the body as media bytes.
func (c *m64Client) fetch(ctx context.Context, u, ua string, media bool) ([]byte, int) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0
	}
	req.Header.Set("User-Agent", ua)
	res, err := m5aClient.Do(req)
	if err != nil {
		return nil, 0
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	c.mu.Lock()
	c.codes[res.StatusCode]++
	c.mu.Unlock()
	if err != nil {
		return nil, 0
	}
	if media && res.StatusCode == http.StatusOK {
		c.add(len(b))
	}
	return b, res.StatusCode
}

// m64Attr matches an MPD's initialization attribute.
var m64Attr = regexp.MustCompile(`initialization="([^"]+)"`)

// m64Next is the newest segment URI of a playlist, or the first
// initialization of an MPD (its entities unescaped).
func m64Next(body []byte, mpd bool) string {
	if mpd {
		if m := m64Attr.FindSubmatch(body); m != nil {
			return html.UnescapeString(string(m[1]))
		}
		return ""
	}
	last := ""
	for line := range strings.SplitSeq(string(body), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			last = line
		}
	}
	return last
}

// m64Resolve resolves ref against base.
func m64Resolve(base, ref string) string {
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return b.ResolveReference(r).String()
}

// end stops the client and waits for it; it is idempotent.
func (c *m64Client) end() {
	c.cancel()
	<-c.done
}

// started waits at most m5aRead for the client's first media byte, and
// requires that it came.
func (c *m64Client) started(t *testing.T) {
	t.Helper()
	const d = m5aRead
	select {
	case <-c.first:
	case <-time.After(d):
	}
	require.Positive(t, c.n.Load(), "%s: no media within %v (ended: %v)", c.what, d, c.result())
}

// result is how the client ended, nil while it runs.
func (c *m64Client) result() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// endedBy waits at most d for the client to end on its own, and reports
// whether it did.
func (c *m64Client) endedBy(d time.Duration) bool {
	select {
	case <-c.done:
		return true
	case <-time.After(d):
		return false
	}
}

// m64Seen polls the session list every 100 ms in the background and
// remembers when each record ID was first and last seen, and the record
// as last seen.
type m64Seen struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu    sync.Mutex
	first map[string]time.Time
	last  map[string]time.Time
	recs  map[string]sessions.Record
}

// m64Watch starts an m64Seen on m's session list of query q.
func m64Watch(t *testing.T, m *m5a, q string) *m64Seen {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	w := &m64Seen{cancel: cancel, done: make(chan struct{}), first: map[string]time.Time{}, last: map[string]time.Time{}, recs: map[string]sessions.Record{}}
	eye := m.as(m5aViewer, m5aViewerPW)
	go func() {
		defer close(w.done)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			if recs, ok := m64TryList(ctx, eye, q); ok {
				now := time.Now()
				w.mu.Lock()
				for _, r := range recs {
					if _, ok := w.first[r.ID]; !ok {
						w.first[r.ID] = now
					}
					w.last[r.ID], w.recs[r.ID] = now, r
				}
				w.mu.Unlock()
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	t.Cleanup(w.end)
	return w
}

// m64TryList is m64List without a test: ok is false when the request
// failed.
func m64TryList(ctx context.Context, m *m5a, q string) ([]sessions.Record, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+m.addrs.API+"/api/v1/sessions"+q, nil)
	if err != nil {
		return nil, false
	}
	req.SetBasicAuth(m.user, m.password)
	res, err := m5aClient.Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = res.Body.Close() }()
	var out struct {
		Sessions []sessions.Record `json:"sessions"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&out) != nil {
		return nil, false
	}
	return out.Sessions, true
}

// end stops the polling; it is idempotent.
func (w *m64Seen) end() {
	w.cancel()
	<-w.done
}

// when returns when the record id was first and last seen.
func (w *m64Seen) when(id string) (first, last time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.first[id], w.last[id]
}

// TestM64Sessions is R-SE1.1 and .3: ffmpeg plays HLS, DASH, HTTP-TS, RTMP,
// RTSP over TCP and over UDP, and SRT at once, and our RTSP client plays
// RTSPS with SRTP; each record is listed within 2 s of its player's first
// byte (ffmpeg's "Input #0", written once it has read and probed the
// input, with -probesize 32 -analyzeduration 0 so that the probe is the
// first bytes; our client's first packet), with the fields of R-SE12; between two
// reads every record's bytes grow and its last_seen_at advances; the
// status and openstreamer_stream_sessions agree with the list; each player
// is stopped and its record goes, within 2 s for a connection and within
// idle_timeout_sec (5) + 2 s for HLS and DASH.
func TestM64Sessions(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m := m5c1ServerEdit(t, "", func(text string) string {
		return m5aOnce(t, text, "  rtsp: {listen: \"127.0.0.1:0\", tls_listen: \"127.0.0.1:0\"}\n", m5c2bSRTPLine) +
			m64Section([]string{"idle_timeout_sec: " + m64IdleSec})
	})
	m.create(t, m64Cam(t, "cam", false))
	m.running(t, "cam")
	m64Listed(t, m.m5a, "cam")
	seen := m64Watch(t, m.m5a, "?stream=cam")
	begin := time.Now()

	rows := []m64Row{m64HLS, m64DASH, m64HTTPTS, m64RTMP, m64RTSP, m64RTSPUDP, m64SRT}
	players := map[string]*m64Proc{}
	for _, r := range rows {
		// The least probing, so that "Input #0" follows the first byte
		// closely: it is the first-byte time the listing is measured from.
		in := append([]string{"-probesize", "32", "-analyzeduration", "0"}, m64FFArgs(m.m5a, r, "", m64UA(r, "ffmpeg"))...)
		players[r.name] = m64FFmpeg(t, ffmpeg, r.name, m64Peer, in...)
	}
	// Our own RTSPS client, with the SRTP keys of the SDP.
	ctx, cancel := context.WithTimeout(context.Background(), m64Peer)
	defer cancel()
	rc, err := rtsp.Dial(ctx, m.tlsURL(stream.OutRTSP, "cam"), rtsp.Config{TLS: m.ca.Client(), Transport: "tcp"})
	require.NoError(t, err, "our RTSPS client")
	var rtspsFirst atomic.Int64 // unix nanoseconds of the first packet
	rtspsDone := make(chan struct{})
	var rtspsBytes atomic.Int64
	go func() {
		defer close(rtspsDone)
		for {
			p, err := rc.ReadPacket()
			if err != nil {
				return
			}
			if p.RTP != nil {
				rtspsFirst.CompareAndSwap(0, time.Now().UnixNano())
				rtspsBytes.Add(int64(len(p.RTP.Payload)))
			}
		}
	}()
	rtspsOpen := true
	closeRTSPS := func() {
		if rtspsOpen {
			rtspsOpen = false
			_ = rc.Close()
			<-rtspsDone
		}
	}
	defer closeRTSPS()

	// Every player has read media, and every record is listed.
	for name, p := range players {
		m5aUntil(t, m64Peer, func() bool { return !p.log.marked().IsZero() }, "%s probed its input: %s", name, p.tail())
	}
	m5aUntil(t, 10*time.Second, func() bool { return rtspsBytes.Load() > 0 }, "our RTSPS client got a packet")
	byRow := map[string]sessions.Record{}
	var recs []sessions.Record
	m5aUntil(t, 10*time.Second, func() bool {
		recs = m64List(t, m.m5a, "?stream=cam")
		for _, r := range rows {
			if got := m64Of(recs, r.out, r.transport); len(got) > 0 {
				byRow[r.name] = got[0]
			}
		}
		for _, rec := range m64Of(recs, sessions.RTSP, "tcp") {
			if rec.Secure {
				byRow["rtsps"] = rec
			} else {
				byRow[m64RTSP.name] = rec
			}
		}
		return len(recs) == len(rows)+1 && len(byRow) == len(rows)+1
	}, "a record for each of the 8 players: %+v", &recs)

	firstBytes := map[string]time.Time{"rtsps": time.Unix(0, rtspsFirst.Load())}
	for name, p := range players {
		firstBytes[name] = p.log.marked()
	}
	for name, rec := range byRow {
		first, _ := seen.when(rec.ID)
		require.False(t, first.IsZero(), "%s's record was seen by the poller", name)
		assert.LessOrEqual(t, first.Sub(firstBytes[name]), 2*time.Second, "%s's record is listed within 2 s of its first byte", name)
		t.Logf("%s: listed %v after its first byte (negative: before it)", name, first.Sub(firstBytes[name]).Round(time.Millisecond))

		assert.Equal(t, "cam", rec.Stream, name)
		assert.Equal(t, "cam", rec.Served, name)
		assert.Regexp(t, `^[0-9a-f]{32}$`, rec.ID, name)
		inferred := name == "hls" || name == "dash"
		assert.Equal(t, inferred, rec.Inferred, "%s's inferred", name)
		if inferred {
			assert.Equal(t, "127.0.0.1", rec.Remote, "%s's remote is the IP alone", name)
		} else {
			host, port, err := net.SplitHostPort(rec.Remote)
			require.NoError(t, err, "%s's remote %q", name, rec.Remote)
			assert.Equal(t, "127.0.0.1", host, name)
			assert.NotEqual(t, "0", port, name)
		}
		assert.Equal(t, name == "rtsps", rec.Secure, "%s's secure", name)
		assert.Equal(t, name == "rtsps", rec.SRTP, "%s's srtp", name)
		switch name {
		case "rtsp", "rtsps":
			assert.Equal(t, "tcp", rec.Transport, name)
		case "rtsp-udp":
			assert.Equal(t, "udp", rec.Transport, name)
		default:
			assert.Empty(t, rec.Transport, name)
		}
		assert.False(t, rec.Timeshift, name)
		assert.False(t, rec.Authorized, name)
		assert.Empty(t, rec.TokenID, name)
		assert.Nil(t, rec.TokenExpiresAt, name)
		assert.False(t, rec.StartedAt.Before(begin.Truncate(time.Second)), "%s's started_at %v", name, rec.StartedAt)
		// last_seen_at is the coarse clock's (published every second, so up
		// to a tick behind started_at, more on a loaded host).
		assert.False(t, rec.LastSeenAt.Before(rec.StartedAt.Add(-2*time.Second)), "%s's last_seen_at %v, started_at %v", name, rec.LastSeenAt, rec.StartedAt)
	}

	// Two reads: every record's bytes grow and its last_seen_at advances.
	before := map[string]sessions.Record{}
	for _, rec := range m64List(t, m.m5a, "?stream=cam") {
		before[rec.ID] = rec
	}
	m5aUntil(t, 5*time.Second, func() bool {
		now := m64List(t, m.m5a, "?stream=cam")
		if len(now) != len(before) {
			return false
		}
		for _, rec := range now {
			b, ok := before[rec.ID]
			if !ok || rec.Bytes <= b.Bytes || !rec.LastSeenAt.After(b.LastSeenAt) {
				return false
			}
		}
		return true
	}, "every record's bytes grow and its last_seen_at advances")

	// The status and /metrics agree with the list.
	want := map[string]int{"hls": 1, "dash": 1, "httpts": 1, "rtmp": 1, "rtsp": 3, "srt": 1}
	listed := map[string]int{}
	for _, rec := range m64List(t, m.m5a, "?stream=cam") {
		listed[string(rec.Output)]++
	}
	assert.Equal(t, want, listed, "the list by output")
	assert.Equal(t, want, m.status(t, "cam").Sessions, "the status's sessions")
	samples := m.scrape(t)
	for out, n := range want {
		assert.InDelta(t, float64(n), m5aFind(t, samples, "openstreamer_stream_sessions", "stream", "cam", "output", out), 0, "openstreamer_stream_sessions of %s", out)
	}

	// Each player leaves; its record goes.
	gone := func(name, id string, left time.Time, within time.Duration) {
		t.Helper()
		m5aUntil(t, within+3*time.Second, func() bool { _, ok := m64Get(t, m.m5a, id); return !ok }, "%s's record goes", name)
		_, last := seen.when(id)
		assert.LessOrEqual(t, last.Sub(left), within, "%s's record went within %v of its player leaving", name, within)
		t.Logf("%s: last listed %v after its player left", name, last.Sub(left).Round(time.Millisecond))
	}
	for _, r := range rows {
		p := players[r.name]
		p.stop()
		within := m64Leave
		if r.inferred() {
			within = m64Idle + m64Leave
		}
		gone(r.name, byRow[r.name].ID, p.at, within)
	}
	closeRTSPS()
	gone("rtsps", byRow["rtsps"].ID, time.Now(), m64Leave)
	m64Wait(t, m.m5a, "?stream=cam", 0, m5aWait)
}

// m64RTSPConn is a raw RTSP client connection: the test writes each
// request and reads each answer itself.
type m64RTSPConn struct {
	c    net.Conn
	br   *bufio.Reader
	cseq int
}

// m64RTSPAnswer is one RTSP answer.
type m64RTSPAnswer struct {
	code   int
	header map[string]string // by lower-case name
	body   []byte
}

// m64DialRTSP connects to the RTSP listener at addr; the connection is
// closed when the test ends.
func m64DialRTSP(t *testing.T, addr string) *m64RTSPConn {
	t.Helper()
	rc, err := m64DialRTSPConn(addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = rc.c.Close() })
	return rc
}

// m64DialRTSPConn connects to the RTSP listener at addr; the caller closes
// the connection.
func m64DialRTSPConn(addr string) (*m64RTSPConn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := new(net.Dialer).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("e2e: dial: %w", err)
	}
	return &m64RTSPConn{c: c, br: bufio.NewReader(c)}, nil
}

// do sends one request with the header pairs hdr and reads its answer,
// each within 10 s.
func (r *m64RTSPConn) do(method, u string, hdr ...string) (m64RTSPAnswer, error) {
	r.cseq++
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s RTSP/1.0\r\nCSeq: %d\r\nUser-Agent: m64-raw\r\n", method, u, r.cseq)
	for i := 0; i+1 < len(hdr); i += 2 {
		fmt.Fprintf(&b, "%s: %s\r\n", hdr[i], hdr[i+1])
	}
	b.WriteString("\r\n")
	_ = r.c.SetDeadline(time.Now().Add(10 * time.Second))
	defer func() { _ = r.c.SetDeadline(time.Time{}) }()
	if _, err := io.WriteString(r.c, b.String()); err != nil {
		return m64RTSPAnswer{}, err
	}
	line, err := r.br.ReadString('\n')
	if err != nil {
		return m64RTSPAnswer{}, err
	}
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != "RTSP/1.0" {
		return m64RTSPAnswer{}, fmt.Errorf("e2e: an RTSP status line %q", line)
	}
	a := m64RTSPAnswer{header: map[string]string{}}
	if a.code, err = strconv.Atoi(f[1]); err != nil {
		return a, err
	}
	for {
		line, err := r.br.ReadString('\n')
		if err != nil {
			return a, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			a.header[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	if n, err := strconv.Atoi(a.header["content-length"]); err == nil && n > 0 {
		a.body = make([]byte, n)
		if _, err := io.ReadFull(r.br, a.body); err != nil {
			return a, err
		}
	}
	return a, nil
}

// m64Describe sends one raw DESCRIBE of u, which must be refused with 403
// and no SDP.
func m64Describe(t *testing.T, m *m5a, u string) {
	t.Helper()
	// Closed at once: the listener holds at most 4 connections of one
	// address that are not playing (pkg/rtsp's MaxPendingPerIP).
	rc := m64DialRTSP(t, m.addrs.RTSP)
	a, err := rc.do("DESCRIBE", u, "Accept", "application/sdp")
	_ = rc.c.Close()
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, a.code, "DESCRIBE")
	assert.Empty(t, a.body, "no SDP")
	assert.NotContains(t, a.header["content-type"], "sdp")
}

// m64ForbiddenHTTP requires a 403 with R-SE9's body and headers.
func m64ForbiddenHTTP(t *testing.T, r m5aResp, what string) {
	t.Helper()
	require.Equal(t, http.StatusForbidden, r.code, "%s: %s", what, e2eShow(r.body))
	assert.Equal(t, "forbidden\n", string(r.body), what)
	assert.Equal(t, "no-store", r.header.Get("Cache-Control"), what)
	assert.Equal(t, "*", r.header.Get("Access-Control-Allow-Origin"), what)
}

// m64SRTUnauthorized is gosrt's error for a REJX_UNAUTHORIZED (1401)
// rejection: it prints the code in base 32.
var m64SRTUnauthorized = "REJECT (" + strconv.FormatUint(1401, 32) + ")"

// m64RefuseOnce makes one request of the row on served with tok, by the
// test's own client, and requires the output's refusal (R-SE9): HTTP 403
// "forbidden", RTMP NetStream.Play.StreamNotFound, an RTSP DESCRIBE 403
// without an SDP, SRT REJX_UNAUTHORIZED.
func m64RefuseOnce(t *testing.T, m *m5a, r m64Row, served, tok, ua string) {
	t.Helper()
	u := r.url(m, served, tok)
	switch r.out {
	case sessions.HLS, sessions.DASH, sessions.HTTPTS:
		m64ForbiddenHTTP(t, m5aDo(t, http.MethodGet, u, "", "", nil, "User-Agent", ua), r.name)
	case sessions.RTMP:
		ctx, cancel := context.WithTimeout(context.Background(), m5aRead)
		defer cancel()
		pc, err := rtmp.Play(ctx, u)
		if err == nil {
			_ = pc.Close()
		}
		require.Error(t, err, "an RTMP play is refused")
		assert.Contains(t, err.Error(), "NetStream.Play.StreamNotFound")
	case sessions.RTSP:
		m64Describe(t, m, u)
	case sessions.SRT:
		cfg := srt.DefaultConfig()
		cfg.StreamId = strings.SplitN(u, "streamid=", 2)[1]
		cfg.ConnectionTimeout = 5 * time.Second
		sc, err := srt.Dial("srt", m.addrs.SRT, cfg)
		if err == nil {
			_ = sc.Close()
		}
		require.Error(t, err, "an SRT caller is rejected")
		assert.Contains(t, err.Error(), m64SRTUnauthorized)
	}
}

// m64DASHSegment is the first media segment of an MPD's first
// SegmentTemplate: its media template with startNumber filled in.
func m64DASHSegment(t *testing.T, mpd []byte) string {
	t.Helper()
	m := regexp.MustCompile(`media="([^"]+)"[^>]*startNumber="(\d+)"`).FindSubmatch(mpd)
	require.NotNil(t, m, "a SegmentTemplate in %s", e2eShow(mpd))
	return strings.ReplaceAll(html.UnescapeString(string(m[1])), "$Number$", string(m[2]))
}

// TestM64Kick is R-SE1.2. HTTP-TS, RTMP, RTSP and SRT: DELETE the ffmpeg
// player's session; its record is gone at once and ffmpeg exits within
// 5 s; the same player started again is refused (held, and no record).
// HLS and DASH: DELETE the session; the record is gone at once, and a
// request of the test's own client with the player's address and
// User-Agent for the playlist (the MPD) and for a segment is 403; the
// player is then killed. (What a mid-play 403 does to ffmpeg's reload
// loop is not a peer fact this plan measured; Task 0's P5 saw ffmpeg's
// DASH demuxer retry it without a pause.)
func TestM64Kick(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m := m64Server(t, m64Opt{sessions: m64Secrets()})
	m64Ready(t, m, m64Cam(t, "cam", false))
	q := func(r m64Row) string { return "?stream=cam&output=" + string(r.out) }

	for _, r := range m64Conns {
		t.Run(r.name, func(t *testing.T) {
			p := m64FFmpeg(t, ffmpeg, r.name, m64Peer, m64FFArgs(m, r, "", "")...)
			rec := m64Wait(t, m, q(r), 1, 15*time.Second)[0]
			held, kicked := m64Refused(t, m, r.out, "held"), m64Revoked(t, m, r.out, sessions.Kicked)
			at := time.Now()
			m64Kick(t, m, rec.ID)
			_, ok := m64Get(t, m, rec.ID)
			require.False(t, ok, "the record is gone at once")
			require.True(t, p.exited(m64Exit), "ffmpeg exits within %v of the kick: %s", m64Exit, p.tail())
			t.Logf("ffmpeg exited %v after the kick: %v", p.at.Sub(at).Round(time.Millisecond), p.err)
			assert.InDelta(t, kicked+1, m64Revoked(t, m, r.out, sessions.Kicked), 0, "revoked, kicked")

			// The same player again: refused by the hold, with no record
			// and no session started.
			started := m64Started(t, m, r.out)
			w := m64Watch(t, m, q(r))
			again := m64FFmpeg(t, ffmpeg, r.name+" again", m64Refusal, m64FFArgs(m, r, "", "")...)
			m5aUntil(t, m64Refusal, func() bool { return m64Refused(t, m, r.out, "held") > held }, "the player is refused as held")
			again.kill()
			w.end()
			assert.Empty(t, w.first, "no record of the refused player")
			assert.Empty(t, m64List(t, m, q(r)), "no record of the refused player")
			assert.InDelta(t, started, m64Started(t, m, r.out), 0, "no session started for the refused player")
		})
	}
	for _, r := range m64Inferred {
		t.Run(r.name, func(t *testing.T) {
			ua := m64UA(r, "ffmpeg")
			p := m64FFmpeg(t, ffmpeg, r.name, m64Peer, m64FFArgs(m, r, "", ua)...)
			rec := m64Wait(t, m, q(r), 1, 15*time.Second)[0]
			// A segment of the player's, asked for as the player (the same
			// session: its key is the address and the User-Agent).
			u := r.url(m, "cam", "")
			got := m5aDo(t, http.MethodGet, u, "", "", nil, "User-Agent", ua)
			require.Equal(t, http.StatusOK, got.code)
			seg := m64Resolve(u, m64Next(got.body, false))
			if r.out == sessions.DASH {
				seg = m64Resolve(u, m64DASHSegment(t, got.body))
			}
			require.Equal(t, http.StatusOK, m5aDo(t, http.MethodGet, seg, "", "", nil, "User-Agent", ua).code, "the segment before the kick")
			assert.Len(t, m64List(t, m, q(r)), 1, "the test's requests are the player's session")

			m64Kick(t, m, rec.ID)
			_, ok := m64Get(t, m, rec.ID)
			require.False(t, ok, "the record is gone at once")
			m64ForbiddenHTTP(t, m5aDo(t, http.MethodGet, u, "", "", nil, "User-Agent", ua), "the playlist after the kick")
			m64ForbiddenHTTP(t, m5aDo(t, http.MethodGet, seg, "", "", nil, "User-Agent", ua), "the segment after the kick")
			p.kill()
		})
	}
}

// m64Bad are the five requests R-SE1.4 refuses, for a stream of name: no
// token, a token of another stream, a publish token, an expired token and
// a token of another secret, with the reason each is counted under.
func m64Bad(t *testing.T, name string) []struct{ what, tok, reason string } {
	t.Helper()
	exp := time.Now().Add(time.Hour)
	return []struct{ what, tok, reason string }{
		{"no token", "", "missing"},
		{"another stream's token", m64Sign(t, m64Secret, token.Play, name+"x", exp, ""), "invalid"},
		{"a publish token", m64Sign(t, m64Secret, token.Publish, name, exp, ""), "invalid"},
		{"an expired token", m64Sign(t, m64Secret, token.Play, name, time.Now().Add(-time.Minute), ""), "expired"},
		{"another secret's token", m64Sign(t, m64Foreign, token.Play, name, exp, ""), "invalid"},
	}
}

// TestM64Gate is R-SE1.4: cam has play_auth.
//   - ffmpeg, per output (RTSP over TCP): each of the five bad requests is
//     refused: the counter of its reason moves, and no record is made.
//     ffmpeg's exit is not judged (Task 0, P5); each run is killed at its
//     deadline.
//   - The test's own client, which asks exactly once: each of the five is
//     refused as the output refuses (m64RefuseOnce: for RTSP a raw DESCRIBE
//     gets 403 and no SDP), and openstreamer_play_refused_total moved by
//     exactly the refusals: missing 1, invalid 3, expired 1, held 0 per
//     output.
//   - A token of token.Sign (as openstreamer sign-token makes one, F14) and
//     one of the mint route play on every output with ffmpeg: a record with
//     authorized and the token's expiry, and bytes; no refusal is counted
//     meanwhile.
func TestM64Gate(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m := m64Server(t, m64Opt{sessions: m64Secrets()})
	m64Ready(t, m, m64Cam(t, "cam", true))
	bad := m64Bad(t, "cam")
	watch := m64Watch(t, m, "?stream=cam")

	t.Run("ffmpeg refused", func(t *testing.T) {
		for _, r := range m64Every {
			t.Run(r.name, func(t *testing.T) {
				t.Parallel()
				started := m64Started(t, m, r.out)
				defer func() {
					assert.InDelta(t, started, m64Started(t, m, r.out), 0, "no %s session started for a refused player", r.out)
				}()
				for _, b := range bad {
					before := m64Refused(t, m, r.out, b.reason)
					p := m64FFmpeg(t, ffmpeg, r.name+" "+b.what, m64Refusal, m64FFArgs(m, r, b.tok, m64UA(r, "bad"))...)
					m5aUntil(t, m64Refusal, func() bool { return m64Refused(t, m, r.out, b.reason) > before },
						"%s with %s is refused as %s", r.name, b.what, b.reason)
					exited := p.exited(5 * time.Second)
					p.kill()
					t.Logf("%s: refused as %s; ffmpeg exited by itself %v (%v)", b.what, b.reason, exited, p.err)
				}
			})
		}
	})
	watch.end()
	assert.Empty(t, watch.first, "no refused player has a record")

	t.Run("own client refused", func(t *testing.T) {
		before := m64RefusedAll(t, m)
		for _, r := range m64Every {
			for _, b := range bad {
				m64RefuseOnce(t, m, r, "cam", b.tok, m64UA(r, "own"))
			}
		}
		after := m64RefusedAll(t, m)
		for _, o := range sessions.Outputs {
			want := map[string]float64{"missing": 1, "invalid": 3, "expired": 1, "held": 0}
			for reason, n := range want {
				k := string(o) + "/" + reason
				assert.InDelta(t, n, after[k]-before[k], 0, "openstreamer_play_refused_total{output=%s,reason=%s} moved by the refusals", o, reason)
			}
		}
		assert.Empty(t, m64List(t, m, "?stream=cam"), "no record")
	})

	signed := m64Sign(t, m64Secret, token.Play, "cam", time.Now().Add(time.Hour), "")
	minted, mintedExp := m64Minted(t, m, `{"ttl_sec": 600}`)
	signedExp := time.Now().Add(time.Hour).Truncate(time.Second)
	t.Run("good tokens play", func(t *testing.T) {
		before := m64RefusedAll(t, m)
		for _, r := range m64Every {
			t.Run(r.name, func(t *testing.T) {
				t.Parallel()
				for _, g := range []struct {
					what, tok string
					exp       time.Time
				}{{"token.Sign's", signed, signedExp}, {"the mint route's", minted, mintedExp}} {
					p := m64FFmpeg(t, ffmpeg, r.name+" "+g.what, m64Peer, m64FFArgs(m, r, g.tok, m64UA(r, g.what))...)
					var rec sessions.Record
					m5aUntil(t, 15*time.Second, func() bool {
						for _, x := range m64Of(m64List(t, m, "?stream=cam&output="+string(r.out)), r.out, "") {
							if x.TokenExpiresAt != nil && x.TokenExpiresAt.Sub(g.exp).Abs() <= time.Second && x.Bytes > 0 {
								rec = x
								return true
							}
						}
						return false
					}, "%s plays %s with %s token: %s", "ffmpeg", r.name, g.what, p.tail())
					assert.True(t, rec.Authorized, "authorized")
					p.stop()
				}
			})
		}
		after := m64RefusedAll(t, m)
		assert.Equal(t, before, after, "no refusal while the good tokens play")
	})
}

// TestM64Expiry is R-SE1.5: cam has play_auth; ffmpeg plays every output
// (RTSP over TCP) with one token whose exp is 6 to 7 s away. Every record
// is still listed 0.5 s before exp and is gone by exp + 2 s;
// openstreamer_sessions_revoked_total{reason=token_expired} moved by one
// per output; each connection player exits within 5 s of exp (the
// inferred ones are killed once their record is gone: ffmpeg's DASH
// demuxer retries a 403 without a pause, Task 0's P5).
func TestM64Expiry(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m := m64Server(t, m64Opt{sessions: m64Secrets()})
	m64Ready(t, m, m64Cam(t, "cam", true))
	exp := time.Now().Truncate(time.Second).Add(7 * time.Second)
	tok := m64Sign(t, m64Secret, token.Play, "cam", exp, "")
	before := map[sessions.Output]float64{}
	for _, r := range m64Every {
		before[r.out] = m64Revoked(t, m, r.out, sessions.TokenExpired)
	}
	watch := m64Watch(t, m, "?stream=cam")
	players := map[string]*m64Proc{}
	for _, r := range m64Every {
		players[r.name] = m64FFmpeg(t, ffmpeg, r.name, m64Peer, m64FFArgs(m, r, tok, m64UA(r, "ffmpeg"))...)
	}
	recs := m64Wait(t, m, "?stream=cam", len(m64Every), time.Until(exp.Add(-time.Second)))
	byOut := map[sessions.Output]sessions.Record{}
	for _, rec := range recs {
		byOut[rec.Output] = rec
		require.NotNil(t, rec.TokenExpiresAt, "%s's token_expires_at", rec.Output)
		assert.True(t, rec.TokenExpiresAt.Equal(exp), "%s's token_expires_at %v", rec.Output, rec.TokenExpiresAt)
	}
	require.Len(t, byOut, len(m64Every), "one record per output: %+v", recs)
	m5aUntil(t, time.Until(exp.Add(m64Leave+time.Second)), func() bool {
		for _, r := range m64Every {
			if r.inferred() {
				if _, ok := m64Get(t, m, byOut[r.out].ID); !ok {
					players[r.name].kill()
				}
			}
		}
		return len(m64List(t, m, "?stream=cam")) == 0
	}, "every record goes")
	watch.end()
	for _, r := range m64Every {
		_, last := watch.when(byOut[r.out].ID)
		assert.True(t, last.After(exp.Add(-500*time.Millisecond)), "%s's record was listed until 0.5 s before exp (last %v before it)", r.name, exp.Sub(last))
		assert.True(t, last.Before(exp.Add(m64Leave)), "%s's record went by exp + 2 s (last listed %v after it)", r.name, last.Sub(exp))
		t.Logf("%s: last listed %v after exp", r.name, last.Sub(exp).Round(time.Millisecond))
		assert.InDelta(t, before[r.out]+1, m64Revoked(t, m, r.out, sessions.TokenExpired), 0, "%s: revoked, token_expired", r.name)
	}
	for _, r := range m64Conns {
		p := players[r.name]
		assert.True(t, p.exited(time.Until(exp.Add(m64Exit))), "%s: ffmpeg exits within %v of exp: %s", r.name, m64Exit, p.tail())
	}
}

// m64Stall is a raw player of TestM64MassExpiry: it plays, reads for its
// first second and then stops reading, holding its connection open until
// close.
type m64Stall struct {
	close func()
}

// m64StallRTSP plays u over RTSP interleaved on a raw connection
// (m64RTSPConn.play), then reads for 1 s and stops.
func m64StallRTSP(addr, u string) (*m64Stall, error) {
	rc, err := m64DialRTSPConn(addr)
	if err != nil {
		return nil, err
	}
	if err := rc.play(u); err != nil {
		_ = rc.c.Close()
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = rc.c.SetReadDeadline(time.Now().Add(time.Second))
		_, _ = io.Copy(io.Discard, rc.br)
	}()
	return &m64Stall{close: func() { _ = rc.c.Close(); <-done }}, nil
}

// play sends DESCRIBE of u (with its token), a SETUP of each track of the
// SDP, interleaved (which inherits the DESCRIBE's token, R-SE8), and PLAY.
func (r *m64RTSPConn) play(u string) error {
	answered := func(what string, a m64RTSPAnswer, err error) error {
		switch {
		case err != nil:
			return fmt.Errorf("e2e: %s: %w", what, err)
		case a.code != http.StatusOK:
			return fmt.Errorf("e2e: %s: %d", what, a.code)
		}
		return nil
	}
	a, err := r.do("DESCRIBE", u, "Accept", "application/sdp")
	if err := answered("DESCRIBE", a, err); err != nil {
		return err
	}
	base := a.header["content-base"]
	var session string
	ch := 0
	for line := range strings.SplitSeq(string(a.body), "\n") {
		ctl, ok := strings.CutPrefix(strings.TrimSpace(line), "a=control:")
		if !ok || ctl == "*" {
			continue
		}
		hdr := []string{"Transport", fmt.Sprintf("RTP/AVP/TCP;unicast;interleaved=%d-%d", ch, ch+1)}
		if session != "" {
			hdr = append(hdr, "Session", session)
		}
		a, err := r.do("SETUP", m64Resolve(base, ctl), hdr...)
		if err := answered("SETUP "+ctl, a, err); err != nil {
			return err
		}
		session, _, _ = strings.Cut(a.header["session"], ";")
		ch += 2
	}
	a, err = r.do("PLAY", base, "Session", session)
	return answered("PLAY", a, err)
}

// m64StallRTMP plays u over RTMP, reads for 1 s and stops.
func m64StallRTMP(u string) (*m64Stall, error) {
	ctx, cancel := context.WithTimeout(context.Background(), m5aRead)
	defer cancel()
	pc, err := rtmp.Play(ctx, u)
	if err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for end := time.Now().Add(time.Second); time.Now().Before(end); {
			if _, err := pc.ReadMedia(); err != nil {
				return
			}
		}
	}()
	return &m64Stall{close: func() { _ = pc.Close(); <-done }}, nil
}

// TestM64MassExpiry is Critical 1 of review round 1: 40 RTSP-over-TCP and
// 40 RTMP raw players of the test's own, which stop reading after their
// first second, play cam (play_auth) on one token whose exp is 7 to 8 s
// away (their set-up takes a few seconds). Every one of their records is
// gone by exp + 2 s. Meanwhile two HTTP-TS readers with a token of an hour
// play on: the last_seen_at of one advances across exp, and a DELETE of
// the other, sent just after exp, answers within 1 s.
func TestM64MassExpiry(t *testing.T) {
	t.Parallel()
	const n = 40
	m := m64Server(t, m64Opt{sessions: m64Secrets()})
	m64Ready(t, m, m64Cam(t, "cam", true))
	exp := time.Now().Truncate(time.Second).Add(8 * time.Second)
	tok := m64Sign(t, m64Secret, token.Play, "cam", exp, "")
	long := m64Good(t)
	watched := m64Open(t, m, m64HTTPTS, long, "")
	watched.started(t)
	kicked := m64Open(t, m, m64HTTPTS, long, "")
	kicked.started(t)
	httpts := m64Wait(t, m, "?stream=cam&output=httpts", 2, m5aWait)

	// The raw players, at most 3 setting up at once: the listeners hold
	// at most 4 connections of one address that are not playing yet.
	var (
		mu     sync.Mutex
		stalls []*m64Stall
		errs   []error
		wg     sync.WaitGroup
	)
	sem := make(chan struct{}, 3)
	for i := range 2 * n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var (
				s   *m64Stall
				err error
			)
			if i%2 == 0 {
				s, err = m64StallRTSP(m.addrs.RTSP, m64RTSP.url(m, "cam", tok))
			} else {
				s, err = m64StallRTMP(m64RTMP.url(m, "cam", tok))
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			stalls = append(stalls, s)
		}()
	}
	wg.Wait()
	t.Cleanup(func() {
		for _, s := range stalls {
			s.close()
		}
	})
	require.Empty(t, errs, "every raw player plays")
	t.Logf("the %d raw players play %v before exp", 2*n, time.Until(exp).Round(time.Millisecond))
	// A player's record is opened by its play handler, which the server
	// starts once the PLAY (or the play command) is answered: the last
	// players' records may be a moment behind their answers. The wait
	// ends where the next step starts, 1.5 s before exp.
	listed := exp.Add(-1500 * time.Millisecond)
	m64Wait(t, m, "?stream=cam&output=rtsp", n, time.Until(listed))
	m64Wait(t, m, "?stream=cam&output=rtmp", n, time.Until(listed))

	// Across exp: watched's last_seen_at, sampled from 1.5 s before exp
	// to exp + 2 s, and the DELETE of kicked just after exp.
	m5aSleepUntil(listed)
	var seen []time.Time
	deleted := false
	for time.Now().Before(exp.Add(m64Leave)) {
		rec, ok := m64Get(t, m, httpts[0].ID)
		require.True(t, ok, "the watched HTTP-TS reader plays on")
		if len(seen) == 0 || !rec.LastSeenAt.Equal(seen[len(seen)-1]) {
			seen = append(seen, rec.LastSeenAt)
		}
		if !deleted && time.Now().After(exp.Add(100*time.Millisecond)) {
			at := time.Now()
			m64Kick(t, m, httpts[1].ID)
			took := time.Since(at)
			assert.Less(t, took, time.Second, "the DELETE during the mass expiry answers within 1 s")
			t.Logf("the DELETE took %v", took.Round(time.Millisecond))
			deleted = true
		}
		time.Sleep(200 * time.Millisecond)
	}
	assert.GreaterOrEqual(t, len(seen), 3, "the watched reader's last_seen_at advanced across exp: %v", seen)
	recs := m64List(t, m, "?stream=cam")
	assert.Len(t, recs, 1, "by exp + 2 s only the watched reader is left: %+v", recs)
	assert.True(t, kicked.endedBy(m64Exit), "the kicked reader ends")
	assert.Positive(t, watched.n.Load())
	assert.Nil(t, watched.result(), "the watched reader plays on")
}

// m64SecretLine matches the sessions secret as GET /api/v1/config shows it.
var m64SecretLine = regexp.MustCompile(`token_secret: "?xxxxx"?`)

// m64URIAttr matches the URI attribute of an HLS tag, and m64MPDAttr the
// media and initialization attributes of an MPD.
var (
	m64URIAttr = regexp.MustCompile(`URI="([^"]*)"`)
	m64MPDAttr = regexp.MustCompile(`(?:media|initialization)="([^"]*)"`)
)

// m64Tokened requires that every URI of a playlist (each URI line and URI
// attribute), or every media and initialization template of an MPD,
// carries the token query (R-SE6).
func m64Tokened(t *testing.T, body []byte, mpd bool) {
	t.Helper()
	var uris []string
	if mpd {
		for _, m := range m64MPDAttr.FindAllSubmatch(body, -1) {
			uris = append(uris, html.UnescapeString(string(m[1])))
		}
	} else {
		for line := range strings.SplitSeq(string(body), "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				uris = append(uris, line)
			}
		}
		for _, m := range m64URIAttr.FindAllSubmatch(body, -1) {
			uris = append(uris, string(m[1]))
		}
	}
	require.NotEmpty(t, uris, "URIs in %s", e2eShow(body))
	for _, u := range uris {
		assert.Regexp(t, `[?&]token=`, u, "a URI of the rewritten text")
	}
}

// m64Players opens one client of each row on cam with tok, as who, and
// waits for each one's first media byte.
func m64Players(t *testing.T, m *m5a, tok, who string) map[string]*m64Client {
	t.Helper()
	cs := map[string]*m64Client{}
	for _, r := range m64Every {
		cs[r.name] = m64Open(t, m, r, tok, m64UA(r, who))
	}
	for _, c := range cs {
		c.started(t)
	}
	return cs
}

// m64Ended requires that every client of cs ends within d.
func m64Ended(t *testing.T, cs map[string]*m64Client, d time.Duration, what string) {
	t.Helper()
	for name, c := range cs {
		assert.True(t, c.endedBy(d), "%s: the %s player ends within %v", what, name, d)
	}
}

// TestM64LiveEdit is Review Focus 3, with the test's own players. cam has
// no play_auth; a player of each output without a token and one with a
// good token play it (12 records). The token holders' HLS playlist and
// MPD are rewritten already (F4): every URI and template carries the
// token, and a segment and an init taken from those texts before the PUT
// are answered 200 after it.
//   - PUT play_auth: true (applied "outputs"): the tokenless records end
//     within 2 s, each counted revoked with "auth", and their players end;
//     the token holders play on with the same session IDs, their bytes
//     grow; the generation is unchanged.
//   - PUT the config with a new secret: the token holders end with "auth".
//   - PUT a config without the secret while cam needs it: 422, and the
//     config, its ETag and the file are what they were.
//   - An HLS player with a token of the new secret; an edit that rebuilds
//     cam (its layout reordered): the generation moves, and the HLS
//     session's ID and started_at survive and its bytes grow.
func TestM64LiveEdit(t *testing.T) {
	t.Parallel()
	m := m64Server(t, m64Opt{sessions: m64Secrets()})
	cam := m64Cam(t, "cam", false)
	m64Ready(t, m, cam)
	tok := m64Good(t)
	plain := m64Players(t, m, "", "plain")
	held := m64Players(t, m, tok, "token")
	recs := m64Wait(t, m, "?stream=cam", 12, m5aWait)
	var tokenIDs []string
	for _, r := range recs {
		if r.Authorized {
			tokenIDs = append(tokenIDs, r.ID)
		}
	}
	slices.Sort(tokenIDs)
	require.Len(t, tokenIDs, 6, "six records hold the token")
	gen := m.status(t, "cam").Generation
	auth := map[sessions.Output]float64{}
	for _, o := range sessions.Outputs {
		auth[o] = m64Revoked(t, m, o, sessions.Auth)
	}

	// F4: on the open stream, the token holders' playlist and MPD are
	// rewritten, every URI carrying the token; a segment and an init of
	// those pre-PUT texts are kept and asked for again once play_auth is on.
	hlsU, hlsUA := m64HLS.url(m, "cam", tok), m64UA(m64HLS, "token")
	pl := m5aDo(t, http.MethodGet, hlsU, "", "", nil, "User-Agent", hlsUA)
	require.Equal(t, http.StatusOK, pl.code)
	m64Tokened(t, pl.body, false)
	keptSeg := m64Resolve(hlsU, m64Next(pl.body, false))
	dashU, dashUA := m64DASH.url(m, "cam", tok), m64UA(m64DASH, "token")
	mpd := m5aDo(t, http.MethodGet, dashU, "", "", nil, "User-Agent", dashUA)
	require.Equal(t, http.StatusOK, mpd.code)
	m64Tokened(t, mpd.body, true)
	keptInit := m64Resolve(dashU, m64Next(mpd.body, true))

	cam.Outputs.PlayAuth = true
	code, applied := m.put(t, cam)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "outputs", applied)
	at := time.Now()
	assert.Equal(t, http.StatusOK, m5aDo(t, http.MethodGet, keptSeg, "", "", nil, "User-Agent", hlsUA).code,
		"the segment of the pre-PUT playlist plays under play_auth")
	assert.Equal(t, http.StatusOK, m5aDo(t, http.MethodGet, keptInit, "", "", nil, "User-Agent", dashUA).code,
		"the init of the pre-PUT MPD plays under play_auth")
	m64Wait(t, m, "?stream=cam", 6, m64Leave+time.Second)
	assert.LessOrEqual(t, time.Since(at), m64Leave+200*time.Millisecond, "the tokenless records end within 2 s")
	assert.Equal(t, tokenIDs, m64IDs(m64List(t, m, "?stream=cam")), "the token holders keep their sessions")
	for _, o := range sessions.Outputs {
		assert.InDelta(t, auth[o]+1, m64Revoked(t, m, o, sessions.Auth), 0, "%s: one revoked with auth", o)
	}
	m64Ended(t, plain, m64Exit, "play_auth on")
	for name, c := range held {
		n := c.n.Load()
		m5aUntil(t, 5*time.Second, func() bool { return c.n.Load() > n }, "the %s token holder plays on", name)
		assert.Nil(t, c.result(), "the %s token holder plays on", name)
	}
	assert.Equal(t, tokenIDs, m64IDs(m64List(t, m, "?stream=cam")), "the token holders keep their sessions")
	assert.Equal(t, gen, m.status(t, "cam").Generation, "the generation is unchanged")

	// A new secret: the token holders end.
	text, etag := m.configText(t)
	code, _ = m.putConfig(t, m63Once(t, text, m64SecretLine, `token_secret: "`+m64Secret2+`"`), etag)
	require.Equal(t, http.StatusOK, code)
	m64Wait(t, m, "?stream=cam", 0, m64Leave+time.Second)
	for _, o := range sessions.Outputs {
		assert.InDelta(t, auth[o]+2, m64Revoked(t, m, o, sessions.Auth), 0, "%s: the token holder revoked with auth", o)
	}
	m64Ended(t, held, m64Exit, "a new secret")

	// The secret removed while cam needs it: refused, nothing changed.
	text, etag = m.configText(t)
	file := m.fileText(t)
	r := m.putConfigRaw(t, m63Once(t, text, regexp.MustCompile(`(?m)^  token_secret: .*\n`), ""), etag)
	assert.Equal(t, http.StatusUnprocessableEntity, r.code, "%s", e2eShow(r.body))
	assert.Contains(t, string(r.body), "outputs.play_auth: needs sessions.token_secret")
	after, etag2 := m.configText(t)
	assert.Equal(t, text, after, "the config is unchanged")
	assert.Equal(t, etag, etag2, "its ETag is unchanged")
	assert.Equal(t, file, m.fileText(t), "the file is unchanged")

	// A rebuild under an HLS session.
	tok2 := m64Sign(t, m64Secret2, token.Play, "cam", time.Now().Add(time.Hour), "")
	hls := m64Open(t, m, m64HLS, tok2, m64UA(m64HLS, "rebuild"))
	hls.started(t)
	rec := m64Wait(t, m, "?stream=cam&output=hls", 1, m5aWait)[0]
	cam.Layout = []string{"audio", "video"}
	code, applied = m.put(t, cam)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "rebuild", applied)
	m5aUntil(t, m5aWait, func() bool {
		st := m.status(t, "cam")
		return st.Generation > gen && st.State == "running"
	}, "cam is rebuilt")
	m64Listed(t, m, "cam")
	m5aUntil(t, m5aWait, func() bool {
		got, ok := m64Get(t, m, rec.ID)
		require.True(t, ok, "the HLS session survives the rebuild")
		return got.Bytes > rec.Bytes && got.LastSeenAt.After(rec.LastSeenAt)
	}, "the HLS session's bytes grow after the rebuild")
	got, _ := m64Get(t, m, rec.ID)
	assert.True(t, got.StartedAt.Equal(rec.StartedAt), "its started_at survives")
	assert.Nil(t, hls.result(), "the HLS player plays on")
	assert.Len(t, m64List(t, m, "?stream=cam"), 1, "one session")
}

// m64SRTForm plays SRT with the stream ID sid (the access-control form,
// say) until the first media byte, and returns the error of the dial or
// the read.
func m64SRTForm(m *m5a, sid string) error {
	cfg := srt.DefaultConfig()
	cfg.StreamId = sid
	cfg.ConnectionTimeout = 5 * time.Second
	sc, err := srt.Dial("srt", m.addrs.SRT, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = sc.Close() }()
	_ = sc.SetReadDeadline(time.Now().Add(m5aRead))
	_, err = sc.Read(make([]byte, 1500))
	return err
}

// m64Bodies are the API reads a scan looks at, as the editor (who also
// reads the config) and the viewer.
var m64Bodies = []string{
	"/api/v1/streams", "/api/v1/streams/cam", "/api/v1/streams/cam/status", "/api/v1/sessions",
	"/api/v1/config/status", "/metrics",
}

// TestM64NoTokenLeak is R-SE1.6, on a server logging at the debug level:
// a token whose id is LEAKID plays all six outputs (and SRT in the
// access-control form too); its expired twin and a twin of another stream
// are refused on all six (and in that form); one session is kicked and a
// token is minted over the API. Then no token's text or signature is in
// any log line, in any API answer but the mint's own body (streams, the
// stream, its status, sessions, the config, the config status) or in
// /metrics, as the editor and as the viewer; and LEAKID is in the session
// records' token_id alone.
func TestM64NoTokenLeak(t *testing.T) {
	t.Parallel()
	const id = "LEAKID"
	m := m64Server(t, m64Opt{sessions: m64Secrets(), debug: true})
	m64Ready(t, m, m64Cam(t, "cam", true))
	hour := time.Now().Add(time.Hour)
	played := m64Sign(t, m64Secret, token.Play, "cam", hour, id)
	expired := m64Sign(t, m64Secret, token.Play, "cam", time.Now().Add(-time.Minute), id)
	other := m64Sign(t, m64Secret, token.Play, "cam2", hour, id)
	minted, _ := m64Minted(t, m, `{"id": "MINTID"}`)

	cs := m64Players(t, m, played, "leak")
	require.NoError(t, m64SRTForm(m, "#!::r=live/cam?token="+played+",m=request"), "the access-control form plays")
	for _, r := range m64Every {
		for _, tok := range []string{expired, other} {
			m64RefuseOnce(t, m, r, "cam", tok, m64UA(r, "twin"))
		}
	}
	for _, tok := range []string{expired, other} {
		err := m64SRTForm(m, "#!::r=live/cam?token="+tok+",m=request")
		require.Error(t, err, "a twin in the access-control form is refused")
		assert.Contains(t, err.Error(), m64SRTUnauthorized)
	}
	recs := m64Wait(t, m, "?stream=cam", len(m64Every), m5aWait)
	for _, r := range recs {
		assert.Equal(t, id, r.TokenID, "%s's token_id", r.Output)
	}
	m64Kick(t, m, m64Of(recs, sessions.RTMP, "")[0].ID)
	require.True(t, cs["rtmp"].endedBy(m64Exit), "the kicked player ends")

	tokens := []string{played, expired, other, minted}
	leak := func(what, text string) {
		t.Helper()
		for _, tok := range tokens {
			assert.NotContains(t, text, tok, "%s holds a token", what)
			assert.NotContains(t, text, m64Sig(tok), "%s holds a token's signature", what)
		}
	}
	eye := m.as(m5aViewer, m5aViewerPW)
	for _, who := range []*m5a{m, eye} {
		paths := m64Bodies
		if who == m {
			paths = append(slices.Clone(paths), "/api/v1/config")
		}
		for _, path := range paths {
			code, body := who.get(t, path)
			require.Equal(t, http.StatusOK, code, "%s as %s: %s", path, who.user, e2eShow(body))
			leak(path+" as "+who.user, string(body))
			text := string(body)
			if path == "/api/v1/sessions" {
				require.Contains(t, text, `"token_id":"`+id+`"`)
				text = strings.ReplaceAll(text, `"token_id":"`+id+`"`, "")
			}
			assert.NotContains(t, text, id, "%s as %s: %s outside a record's token_id", path, who.user, id)
		}
	}
	for _, c := range cs {
		c.end()
	}
	m.stop()
	logs := m.logs.String()
	require.NotEmpty(t, logs)
	require.Contains(t, m.fileText(t), "log: {level: debug,", "the scan read the debug level's lines")
	leak("the log", logs)
	assert.NotContains(t, logs, id, "the log")
	assert.NotContains(t, logs, "MINTID", "the log")
}

// TestM64SecretMasked is R-SE1.7: GET /api/v1/config shows the editor
// token_secret: xxxxx and not the secret, and is 403 to the viewer; no
// answer the viewer can read (streams, the status, sessions, the config
// status, the OpenAPI document, /metrics) holds the secret; the editor
// PUTs the masked text back unchanged: the file keeps the secret, and a
// token signed with it still plays. The log holds no secret either.
func TestM64SecretMasked(t *testing.T) {
	t.Parallel()
	m := m64Server(t, m64Opt{sessions: m64Secrets(), debug: true})
	m64Ready(t, m, m64Cam(t, "cam", true))
	text, etag := m.configText(t)
	assert.Regexp(t, m64SecretLine, text, "the editor sees the mask")
	assert.NotContains(t, text, m64Secret)
	eye := m.as(m5aViewer, m5aViewerPW)
	code, _ := eye.get(t, "/api/v1/config")
	assert.Equal(t, http.StatusForbidden, code, "the viewer may not read the config")
	for _, path := range append(slices.Clone(m64Bodies), "/api/v1/openapi.json") {
		code, body := eye.get(t, path)
		require.Equal(t, http.StatusOK, code, "%s: %s", path, e2eShow(body))
		assert.NotContains(t, string(body), m64Secret, "%s as the viewer", path)
	}
	code, res := m.putConfig(t, text, etag)
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, res.RestartRequired)
	assert.Contains(t, m.fileText(t), m64Secret, "the file keeps the secret")
	c := m64Open(t, m, m64HTTPTS, m64Good(t), "")
	c.started(t)
	assert.True(t, m64Wait(t, m, "?stream=cam", 1, m5aWait)[0].Authorized, "a token of the secret still verifies")
	c.end()
	m.stop()
	assert.NotContains(t, m.logs.String(), m64Secret, "the log")
}

// TestM64CountsAgree is Review Focus 5: 20 of the test's own players, of
// every output, start and stop at random for 10 s (some are refused by the
// listeners' per-address limits on connections that are not playing yet,
// which is a case of its own). At rest the list is empty, and the
// status's sessions, openstreamer_stream_sessions and
// openstreamer_output_sessions are 0 for every output.
func TestM64CountsAgree(t *testing.T) {
	t.Parallel()
	m := m64Server(t, m64Opt{sessions: m64Secrets()})
	m64Ready(t, m, m64Cam(t, "cam", false))
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	var (
		wg     sync.WaitGroup
		opened atomic.Int64
	)
	end := time.Now().Add(10 * time.Second)
	for w := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(seed, uint64(w)))
			for i := 0; time.Now().Before(end); i++ {
				r := m64Every[rng.IntN(len(m64Every))]
				c := m64Open(t, m, r, "", fmt.Sprintf("m64-counts-%d-%d", w, i))
				opened.Add(1)
				time.Sleep(time.Duration(200+rng.IntN(1300)) * time.Millisecond)
				c.end()
				time.Sleep(time.Duration(rng.IntN(500)) * time.Millisecond)
			}
		}()
	}
	wg.Wait()
	t.Logf("%d players", opened.Load())
	m64Wait(t, m, "?stream=cam", 0, m64Idle+m64Leave+5*time.Second)
	samples := m.scrape(t)
	st := m.status(t, "cam")
	for _, o := range sessions.Outputs {
		assert.Zero(t, st.Sessions[string(o)], "the status's %s sessions", o)
		assert.Zero(t, m5aFind(t, samples, "openstreamer_stream_sessions", "stream", "cam", "output", string(o)), "openstreamer_stream_sessions of %s", o)
		assert.Zero(t, m5aFind(t, samples, "openstreamer_output_sessions", "output", string(o)), "openstreamer_output_sessions of %s", o)
	}
	assert.Len(t, st.Sessions, len(sessions.Outputs), "the status counts every output that is on")
}

// TestM64Unprotected is R-SE1.10: with no sessions section, an HLS
// playlist, the fMP4 master, the MPD and a segment are byte for byte what
// the packager's own handler (live.Handler) answers.
func TestM64Unprotected(t *testing.T) {
	t.Parallel()
	m := m64Server(t, m64Opt{})
	m64Ready(t, m, m64Cam(t, "cam", false))
	own := live.Handler(func(n string) (*live.Packager, bool) { return m.srv.Manager().Packager(stream.OutHLS, n) })
	direct := func(path string) m5aResp {
		rec := httptest.NewRecorder()
		own.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		return m5aResp{code: rec.Code, body: rec.Body.Bytes(), header: rec.Header()}
	}
	same := func(path string, clock bool) []byte {
		t.Helper()
		var a, b m5aResp
		// The MPD tells the time of its request (publishTime and the
		// UTCTiming value): those two are masked in all three reads.
		norm := func(b []byte) []byte {
			if !clock {
				return b
			}
			return m64Clock.ReplaceAll(b, []byte("${1}=\"\""))
		}
		// A window may slide between two reads: three reads in a row that
		// agree, the packager's between the server's two.
		m5aUntil(t, m5aWait, func() bool {
			a = m.mediaGet(t, "http://"+m.addrs.HTTP+path)
			b = direct(path)
			c := m.mediaGet(t, "http://"+m.addrs.HTTP+path)
			return a.code == http.StatusOK && bytes.Equal(norm(a.body), norm(c.body)) && bytes.Equal(norm(a.body), norm(b.body))
		}, "%s is the packager's own answer", path)
		assert.Equal(t, b.code, a.code, path)
		assert.Equal(t, b.header.Get("Content-Type"), a.header.Get("Content-Type"), path)
		return a.body
	}
	pl := same("/live/cam/hls/index.m3u8", false)
	same("/live/cam/cmaf/master.m3u8", false)
	mpd := same("/live/cam/cmaf/index.mpd", true)
	require.Len(t, m64Clock.FindAll(mpd, -1), 2, "the MPD's two clock attributes: %s", e2eShow(mpd))
	same("/live/cam/hls/"+m64Next(pl, false), false)
}

// m64Clock matches the two attributes of an MPD that tell the time of the
// request: publishTime, and the value of the UTCTiming element.
var m64Clock = regexp.MustCompile(`(publishTime|<UTCTiming [^>]*value)="[^"]*"`)

// TestM64TokenRole is R-SE21: the config user mint has the token role and
// streams [cam]; sessions.max_token_ttl_sec is 60. It mints for cam (a
// default mint expires within 60 s) and the token plays HLS and RTMP; it
// gets 403 for cam2's token, for GET /api/v1/streams, /api/v1/sessions and
// /metrics; a ttl_sec of 61 is 400.
func TestM64TokenRole(t *testing.T) {
	t.Parallel()
	m := m64Server(t, m64Opt{sessions: m64Secrets("max_token_ttl_sec: 60"), users: m64User("[cam]")})
	m64Ready(t, m, m64Cam(t, "cam", true))
	m63Create(t, m, m64Cam(t, "cam2", true))
	mint := m.as(m64Minter, m64MinterPW)
	before := time.Now()
	tok, exp := m64Minted(t, mint, "")
	assert.False(t, exp.After(before.Add(60*time.Second+time.Second)), "the default mint expires within 60 s: %v", exp.Sub(before))
	assert.True(t, exp.After(before), "it expires in the future")
	for _, r := range []m64Row{m64HLS, m64RTMP} {
		c := m64Open(t, m, r, tok, m64UA(r, "minter"))
		c.started(t)
		c.end()
	}
	assert.Equal(t, http.StatusForbidden, m64Mint(t, mint, "cam2", "").code, "cam2 is outside the allowlist")
	for _, path := range []string{"/api/v1/streams", "/api/v1/sessions", "/metrics"} {
		code, _ := mint.get(t, path)
		assert.Equal(t, http.StatusForbidden, code, "%s as the token user", path)
	}
	assert.Equal(t, http.StatusBadRequest, m64Mint(t, mint, "cam", `{"ttl_sec": 61}`).code, "a ttl_sec over the maximum")
	_, exp = m64Minted(t, mint, `{"ttl_sec": 60}`)
	assert.False(t, exp.After(time.Now().Add(61*time.Second)), "ttl_sec 60")
}

// m64FileTarget is a file target entry with an events filter ("" for
// none).
func m64FileTarget(name, file, filter string) string {
	s := "    - name: " + name + "\n      file: " + strconv.Quote(file) + "\n"
	if filter != "" {
		s += "      events: " + filter + "\n"
	}
	return s
}

// m64EndOf decodes a session.ended event's data.
func m64EndOf(t *testing.T, ev events.Event) events.SessionEnd {
	t.Helper()
	b, err := json.Marshal(ev.Data)
	require.NoError(t, err)
	var d events.SessionEnd
	require.NoError(t, json.Unmarshal(b, &d), "%s", b)
	return d
}

// m64Family returns the events of evs whose type is in the session
// family.
func m64Family(evs []events.Event) []events.Event {
	var out []events.Event
	for _, ev := range evs {
		if strings.HasPrefix(string(ev.Type), "session.") {
			out = append(out, ev)
		}
	}
	return out
}

// TestM64Events is R-SE18, the proof TestM63/EveryKindPublished's list of
// kinds proved elsewhere names for session.started and session.ended.
// Three file targets: ses with events ["session.*"], none with no events
// list, all with ["*"]. On cam (play_auth), with a token whose id is
// EVID, an RTMP player and an HLS player start and are stopped, and an
// HTTP-TS player is kicked. ses has a session.started and a session.ended
// for each, of stream cam, with the reasons left (RTMP), idle (HLS) and
// kicked (HTTP-TS), the token's ID, and the started data's ID in the
// ended; no line of any file holds the token's text; none and all have
// cam's stream.started and no session event.
func TestM64Events(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ses, none, all := filepath.Join(root, "ses.jsonl"), filepath.Join(root, "none.jsonl"), filepath.Join(root, "all.jsonl")
	m := m64Server(t, m64Opt{sessions: m64Secrets(), hooks: m63Hooks(root,
		m64FileTarget("ses", ses, `["session.*"]`), m64FileTarget("none", none, ""), m64FileTarget("all", all, `["*"]`))})
	m64Ready(t, m, m64Cam(t, "cam", true))
	tok := m64Sign(t, m64Secret, token.Play, "cam", time.Now().Add(time.Hour), "EVID")
	cs := map[sessions.Output]*m64Client{}
	for _, r := range []m64Row{m64RTMP, m64HLS, m64HTTPTS} {
		cs[r.out] = m64Open(t, m, r, tok, m64UA(r, "events"))
		cs[r.out].started(t)
	}
	recs := m64Wait(t, m, "?stream=cam", 3, m5aWait)
	cs[sessions.RTMP].end()
	cs[sessions.HLS].end()
	m64Kick(t, m, m64Of(recs, sessions.HTTPTS, "")[0].ID)

	want := map[sessions.Output]string{sessions.RTMP: "left", sessions.HLS: sessions.Idle, sessions.HTTPTS: sessions.Kicked}
	var evs []events.Event
	m5aUntil(t, m5aWait+m64Idle, func() bool {
		evs, _ = m63FileEvents(ses)
		return len(evs) >= 2*len(want)
	}, "ses holds the six session events: %d", &evs)
	require.Len(t, evs, 2*len(want), "ses holds the session events alone")
	started := map[string]events.Event{}
	for _, ev := range evs {
		assert.Equal(t, "cam", ev.Stream, "%s's stream", ev.Type)
		switch ev.Type {
		case events.SessionStarted.Type():
			d := m64EndOf(t, ev).Session
			started[d.ID] = ev
		case events.SessionEnded.Type():
		default:
			assert.Fail(t, "ses holds "+string(ev.Type))
		}
	}
	require.Len(t, started, len(want), "one session.started per session")
	got := map[sessions.Output]string{}
	for _, ev := range evs {
		if ev.Type != events.SessionEnded.Type() {
			continue
		}
		d := m64EndOf(t, ev)
		_, ok := started[d.ID]
		assert.True(t, ok, "the ended session %s had its session.started", d.ID)
		assert.Equal(t, "EVID", d.TokenID, "the token's ID")
		assert.True(t, d.Authorized)
		got[sessions.Output(d.Output)] = d.Reason
	}
	assert.Equal(t, want, got, "the reasons of the ends")
	for _, f := range []string{none, all} {
		var fe []events.Event
		m5aUntil(t, m5aWait, func() bool {
			fe, _ = m63FileEvents(f)
			return slices.ContainsFunc(fe, func(ev events.Event) bool {
				return ev.Type == events.StreamStarted.Type() && ev.Stream == "cam"
			})
		}, "%s has cam's stream.started", filepath.Base(f))
		assert.Empty(t, m64Family(fe), "%s has no session event", filepath.Base(f))
	}
	for _, f := range []string{ses, none, all} {
		b, err := os.ReadFile(f)
		require.NoError(t, e2ePathless(err))
		assert.NotContains(t, string(b), tok, "%s holds the token", filepath.Base(f))
		assert.NotContains(t, string(b), m64Sig(tok), "%s holds the token's signature", filepath.Base(f))
	}
}

// TestM64EventFlood is R3-2. Two file targets: all, with no filter, and
// ses, with ["session.*"]. fo plays a UDP feed (input 0) with the fixture
// as input 1; the feed stops, and 3 s later (the stall timeout is 4 s)
// HLS playlist requests of fo, each with a User-Agent of its own, flood
// the server, paced at 5000 in 1.5 s (the client's pace, logged, not
// asserted): at least 5000, until fo's input.switched is in all's file;
// the sessions opened are well over the bucket's 200 + 50 a second.
// all has input.switched and no session event, and dropped none; ses has
// at most 200 + 50 a second session.started over the flood, and
// openstreamer_sessions_events_suppressed_total accounts for the rest of
// the sessions the flood opened.
func TestM64EventFlood(t *testing.T) {
	const m64FloodEvery = 300 * time.Microsecond
	t.Parallel()
	const flood = 5000
	root := t.TempDir()
	all, ses := filepath.Join(root, "all.jsonl"), filepath.Join(root, "ses.jsonl")
	m := m64Server(t, m64Opt{sessions: m64Secrets(), hooks: m63Hooks(root,
		m64FileTarget("all", all, ""), m64FileTarget("ses", ses, `["session.*"]`))})
	port := freeUDPPort(t)
	fo := spec.Stream{Name: "fo", Inputs: []spec.Input{{URL: "udp://127.0.0.1:" + strconv.Itoa(port)}}, Outputs: &spec.Outputs{HLS: true}}
	m63Create(t, m, fo)
	waitBound(t, port)
	stop := m5dSendLoop(t, port, fixtureBytes(t, "h264_aac.ts"))
	m.running(t, "fo")
	fo.Inputs = append(fo.Inputs, spec.Input{URL: m5aSource(t)})
	code, applied := m.put(t, fo)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "live", applied)
	m64Listed(t, m, "fo")
	require.Equal(t, 0, m.status(t, "fo").ActiveInput)

	switched := func() bool {
		evs, _ := m63FileEvents(all)
		return slices.ContainsFunc(evs, func(ev events.Event) bool {
			return ev.Type == events.InputSwitched.Type() && ev.Stream == "fo"
		})
	}
	tr := &http.Transport{MaxIdleConnsPerHost: 64}
	t.Cleanup(tr.CloseIdleConnections)
	hc := &http.Client{Transport: tr, Timeout: time.Minute}
	u := m.url(stream.OutHLS, "fo")
	stop()
	m5aSleepUntil(time.Now().Add(3 * time.Second))
	var (
		next, ok200 atomic.Int64
		done        atomic.Bool
		wg          sync.WaitGroup
	)
	begin := time.Now()
	var hit5000 atomic.Int64
	deadline := begin.Add(20 * time.Second)
	go func() {
		for !done.Load() {
			if next.Load() >= flood && switched() {
				done.Store(true)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	for range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !done.Load() && time.Now().Before(deadline) {
				i := next.Add(1)
				// Paced at one request per 300 µs: 5000 in 1.5 s.
				m5aSleepUntil(begin.Add(time.Duration(i) * m64FloodEvery))
				if i == flood {
					hit5000.Store(int64(time.Since(begin)))
				}
				req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, u, nil)
				if err != nil {
					continue
				}
				req.Header.Set("User-Agent", "m64-flood-"+strconv.FormatInt(i, 10))
				res, err := hc.Do(req)
				if err != nil {
					continue
				}
				_, _ = io.Copy(io.Discard, res.Body)
				_ = res.Body.Close()
				if res.StatusCode == http.StatusOK {
					ok200.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	done.Store(true)
	span := time.Since(begin)
	opened := ok200.Load()
	t.Logf("%d requests (%d answered 200) in %v; the first %d in %v", next.Load(), opened, span.Round(time.Millisecond),
		flood, time.Duration(hit5000.Load()).Round(time.Millisecond))
	require.True(t, switched(), "fo's input switched during the flood")
	assert.GreaterOrEqual(t, next.Load(), int64(flood))
	// The flood's own pace is the test client's (5000 in 1.5 s when it
	// keeps up; logged above): what is asserted is that it overran the
	// bucket, so that the limit was what held the events back.
	assert.Greater(t, float64(opened), 2*(200+50*span.Seconds()), "the flood opened well over the bucket's burst and rate over %v", span)
	assert.Equal(t, 1, m.status(t, "fo").ActiveInput)

	evs, ok := m63FileEvents(all)
	require.True(t, ok)
	assert.Empty(t, m64Family(evs), "all has no session event")
	suppressed := m.metric(t, "openstreamer_sessions_events_suppressed_total")
	var started int
	m5aUntil(t, m5aWait, func() bool {
		sevs, _ := m63FileEvents(ses)
		started = 0
		for _, ev := range sevs {
			if ev.Type == events.SessionStarted.Type() {
				started++
			}
		}
		return float64(started)+suppressed == float64(opened)
	}, "ses's session.started (%d) and the suppressed (%v) account for the %d sessions opened", &started, suppressed, opened)
	assert.LessOrEqual(t, float64(started), 200+50*span.Seconds()+1, "ses's session.started: the bucket's burst and rate over %v", span)
	assert.Positive(t, suppressed, "the limit suppressed the rest")
	assert.Zero(t, m63Status(t, m, "all").Dropped, "all dropped nothing")
	assert.Zero(t, m63Status(t, m, "ses").Dropped, "ses dropped nothing")
	t.Logf("ses: %d session.started, %v suppressed", started, suppressed)
}

// m64Proxy is an HTTP front of the media listener, with
// httputil.ReverseProxy, that sets every request's X-Forwarded-For to xff.
func m64Proxy(t *testing.T, m *m5a, xff string) string {
	t.Helper()
	target, err := url.Parse("http://" + m.addrs.HTTP)
	require.NoError(t, err)
	p := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		pr.Out.Header.Set("X-Forwarded-For", xff)
	}}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestM64Proxy is R-SE19: trusted_proxies ["127.0.0.0/8"]; two HLS players
// of the test's own play through two httputil.ReverseProxy fronts, one
// setting X-Forwarded-For to 203.0.113.7 and the other to 198.51.100.9:
// two records with those remotes; kicking the first ends its player (its
// next request is 403) and leaves the second playing.
func TestM64Proxy(t *testing.T) {
	t.Parallel()
	m := m64Server(t, m64Opt{sessions: m64Secrets(`trusted_proxies: ["127.0.0.0/8"]`)})
	m64Ready(t, m, m64Cam(t, "cam", false))
	addrs := []string{"203.0.113.7", "198.51.100.9"}
	ua := m64UA(m64HLS, "proxied")
	cs := make([]*m64Client, 0, len(addrs))
	for _, a := range addrs {
		c := m64OpenURL(t, m, m64HLS, m64Proxy(t, m, a)+"/live/cam/hls/index.m3u8", ua)
		c.started(t)
		cs = append(cs, c)
	}
	recs := m64Wait(t, m, "?stream=cam", 2, m5aWait)
	byRemote := map[string]sessions.Record{}
	for _, r := range recs {
		byRemote[r.Remote] = r
	}
	require.ElementsMatch(t, addrs, slices.Collect(maps.Keys(byRemote)), "the records' remotes are X-Forwarded-For's")
	m64Kick(t, m, byRemote[addrs[0]].ID)
	require.True(t, cs[0].endedBy(m64Exit), "the kicked player is refused")
	assert.EqualError(t, cs[0].result(), "e2e: 403")
	n := cs[1].n.Load()
	m5aUntil(t, m5aWait, func() bool { return cs[1].n.Load() > n }, "the other player plays on")
	assert.Nil(t, cs[1].result())
	got := m64List(t, m, "?stream=cam")
	require.Len(t, got, 1)
	assert.Equal(t, byRemote[addrs[1]].ID, got[0].ID, "the other session stays")
}

// seenOf reports whether the poller saw a record of output out that holds
// a verified token.
func (w *m64Seen) seenOf(out sessions.Output) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, r := range w.recs {
		if r.Output == out && r.Authorized {
			return true
		}
	}
	return false
}

// TestM64Peers plays cam, which has play_auth, with a token, with the rows
// of the Peers table that Task 0 confirmed (VLC 3.0.20 and GStreamer 1.24
// in the CI image; skipped without the peer unless OS_REQUIRE_PEERS=1), by
// vlcPlays' and gstPlays' pass rules; each row's output has a record that
// holds the token while it plays.
//   - VLC: HLS TS, DASH and RTMP (VLC as packaged has no RTSP client: P1).
//   - GStreamer: HLS TS, RTSP over TCP (its SETUP inherits the DESCRIBE's
//     token, P1), RTMP (rtmp2src), and DASH of loop, a second play_auth
//     stream of the looped fixture made by the row itself, by gstPlays'
//     rule on every GStreamer version. The row proves a young-window join
//     only: GStreamer joins while loop's window still starts at segment 0.
//     R-B9's limit (gstDASHWindowLimit) is the stall once eviction has
//     gone on, which TestM4bPlayers' limit probe covers.
//
// cam's source is a 180 s clip in the scratch mount: VLC 3 cannot play past
// an fMP4 discontinuity (TestM3VLCClass). GStreamer's live DASH of this
// server, measured 2026-11-30 with a token and without one: a young window
// of the looped source plays reliably, with a first buffer in about 0.1 s,
// on both 1.28.2 (the host) and 1.24.2 (the CI image). Measured on 1.28.2
// only: a window a few segments in (first segment 3) still played, past
// about 8 evicted segments no buffer came in 12 s, and the 180 s clip's
// young window was slow and unreliable (1 of 2), so the DASH row plays the
// looped source.
func TestM64Peers(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	src := scratchURL(t, loopClip(t, ffmpeg, "h264_aac.ts", 30, 0))
	m := m64Server(t, m64Opt{sessions: m64Secrets()})
	sp := m64Cam(t, "cam", true)
	sp.Inputs = []spec.Input{{URL: src}}
	m63Create(t, m, sp)
	m.running(t, "cam")
	// A window of five segments, as TestM3VLCClass waits for.
	m64ListedN(t, m, "cam", 5)
	tok := m64Good(t)
	loopTok := m64Sign(t, m64Secret, token.Play, "loop", time.Now().Add(time.Hour), "")
	// playingOf watches the records of a stream's output while a peer
	// plays; the func it returns requires one that holds the token.
	playingOf := func(t *testing.T, name string, out sessions.Output) func() {
		t.Helper()
		w := m64Watch(t, m, "?stream="+name+"&output="+string(out))
		return func() {
			t.Helper()
			w.end()
			assert.True(t, w.seenOf(out), "a %s record of %s that holds the token while the peer played", out, name)
		}
	}
	playing := func(t *testing.T, out sessions.Output) func() {
		t.Helper()
		return playingOf(t, "cam", out)
	}

	// The vlc group does not run beside the gstreamer one: a dump instance
	// that started late under the load of both missed vlcMinDump.
	t.Run("vlc", func(t *testing.T) {
		for _, row := range []struct {
			name    string
			r       m64Row
			modules []string
			tol     bool
		}{
			{"hls-ts", m64HLS, []string{"adaptive", "ts", "avcodec"}, true},
			{"dash", m64DASH, []string{"adaptive", "mp4", "avcodec"}, true},
			{"rtmp", m64RTMP, []string{"avio", "avcodec"}, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				vlc := testpeer.VLC(t, row.modules...)
				ffprobe := testpeer.Require(t, "ffprobe")
				check := playing(t, row.r.out)
				vlcPlays(t, vlc, ffprobe, row.r.url(m, "cam", tok), row.tol)
				check()
			})
		}
	})
	t.Run("gstreamer", func(t *testing.T) {
		t.Parallel()
		t.Run("hls-ts", func(t *testing.T) {
			gst := testpeer.GStreamer(t, "uridecodebin3", "hlsdemux2", "tsdemux", "avdec_h264", "avdec_aac", "queue", "fakesink")
			check := playing(t, sessions.HLS)
			gstPlays(t, gst, hlsPipeline(m64HLS.url(m, "cam", tok)))
			check()
		})
		t.Run("rtsp", func(t *testing.T) {
			gst := testpeer.GStreamer(t, rtspElements...)
			check := playing(t, sessions.RTSP)
			gstPlays(t, gst, rtspPipeline(m64RTSP.url(m, "cam", tok)))
			check()
		})
		t.Run("rtmp", func(t *testing.T) {
			gst := testpeer.GStreamer(t, "rtmp2src", "flvdemux", "h264parse", "aacparse", "avdec_h264", "avdec_aac", "queue", "fakesink")
			check := playing(t, sessions.RTMP)
			gstPlays(t, gst, []string{
				"rtmp2src", "location=" + m64RTMP.url(m, "cam", tok),
				"!", "flvdemux", "name=d",
				"d.video", "!", "h264parse", "!", "avdec_h264", "!", "queue", "!", "fakesink", "name=v", "silent=false",
				"d.audio", "!", "aacparse", "!", "avdec_aac", "!", "queue", "!", "fakesink", "name=a", "silent=false",
			})
			check()
		})
		t.Run("dash", func(t *testing.T) {
			gst := testpeer.GStreamer(t, "uridecodebin3", "dashdemux2", "qtdemux", "avdec_h264", "avdec_aac", "queue", "fakesink")
			// loop is made here, so that its window has not slid yet when
			// GStreamer joins it (see the test's comment).
			m63Create(t, m, m64Cam(t, "loop", true))
			m.running(t, "loop")
			m64ListedN(t, m, "loop", 4)
			p, _ := m.srv.Manager().Packager(stream.OutDASH, "loop")
			require.Zero(t, p.Snapshot().Segments[0].Seq, "loop's window has not slid yet")
			u := m64DASH.url(m, "loop", loopTok)
			check := playingOf(t, "loop", sessions.DASH)
			gstPlays(t, gst, hlsPipeline(u))
			check()
		})
	})
}

// BenchmarkM64SegmentRequest is the media handler end to end over
// loopback HTTP: a GET of a 1 MiB segment, answered as live.Handler
// answers a file (Content-Type, Content-Length, the body), bare and behind
// sessions.Service.HTTP for a viewer whose session is open, without and
// with play_auth (a token on every request).
func BenchmarkM64SegmentRequest(b *testing.B) {
	seg := bytes.Repeat([]byte{0x47}, 1<<20)
	file := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		w.Header().Set("Content-Length", strconv.Itoa(len(seg)))
		_, _ = w.Write(seg)
	})
	for _, row := range []struct {
		name             string
		wrapped, protect bool
	}{{"bare", false, false}, {"wrapped", true, false}, {"wrapped-play_auth", true, true}} {
		b.Run(row.name, func(b *testing.B) {
			svc := sessions.New(sessions.Options{Lookup: func(string) (sessions.Info, bool) {
				return sessions.Info{Stream: "cam", PlayAuth: row.protect}, true
			}})
			svc.Configure(sessions.Settings{Secret: []byte(m64Secret), IdleTimeout: time.Hour})
			ctx, cancel := context.WithCancel(context.Background())
			ran := make(chan struct{})
			go func() { defer close(ran); svc.Run(ctx) }()
			b.Cleanup(func() { cancel(); <-ran })
			var h http.Handler = file
			if row.wrapped {
				h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					svc.HTTP(w, r, sessions.Target{Served: "cam", Output: sessions.HLS, Playlist: strings.HasSuffix(r.URL.Path, ".m3u8")}, file)
				})
			}
			srv := httptest.NewServer(h)
			b.Cleanup(srv.Close)
			q := ""
			if row.protect {
				tok, err := token.Sign([]byte(m64Secret), token.Claims{Action: token.Play, Stream: "cam", Expires: time.Now().Add(time.Hour)})
				require.NoError(b, err)
				q = "?token=" + tok
			}
			get := func(path string) {
				res, err := srv.Client().Get(srv.URL + path + q) //nolint:noctx // a benchmark's loopback request
				if err != nil {
					b.Fatal(e2eScrubErr(err)) // the error quotes the URL, token included
				}
				_, _ = io.Copy(io.Discard, res.Body)
				_ = res.Body.Close()
				if res.StatusCode != http.StatusOK {
					b.Fatalf("status %d", res.StatusCode)
				}
			}
			get("/live/cam/hls/index.m3u8") // opens the session (bare: a 1 MiB "playlist")
			b.SetBytes(int64(len(seg)))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				get("/live/cam/hls/7.ts")
			}
		})
	}
}
