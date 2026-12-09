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
// player; elsewhere the players are the test's own clients (sessClient),
// whose requests the test controls exactly. A refusal is judged by the
// server (its record, its counters, its answer), never by a peer's exit
// code or exit time: VLC exits 0 on a refusal, VLC and GStreamer reconnect
// after an SRT rejection, and ffmpeg retries a mid-play DASH 403 at once
// (Task 0, P5). Every peer run is bounded by sessPeer and killed with its
// process group. Tokens are signed with token.Sign: openstreamer
// sign-token is package main's, proved by its own tests (F14).

const (
	// sessSecret is the token secret of the scenarios' servers, sessSecret2
	// the one TestSessionsLiveEdit replaces it with, and sessForeign one no
	// server has: a token signed with it is invalid.
	sessSecret  = "m64-play-secret-0123456789"
	sessSecret2 = "m64-play-secret-9876543210"
	sessForeign = "m64-foreign-secret-0123456789"
	// sessMinter is the config user of the token role, and minterPW its
	// password.
	sessMinter = "mint"
	minterPW   = "mint-password-for-e2e"
	// sessPeer is the deadline of every ffmpeg run.
	sessPeer = 30 * time.Second
	// sessRefusal is the deadline of an ffmpeg run that is to be refused:
	// the server's counters judge it, and the run is killed by then.
	sessRefusal = 10 * time.Second
	// sessIdle is the idle_timeout_sec of the scenarios with inferred
	// sessions, and idleSec its text.
	sessIdle = 5 * time.Second
	idleSec  = "5"
	// sessLeave bounds the end of a connection's record after its player
	// left, and of a revoked session's record after the revoke's cause
	// (R-SE1.1, .5; Review Focus 3).
	sessLeave = 2 * time.Second
	// sessExit bounds the exit of a kicked connection player (R-SE1.2).
	sessExit = 5 * time.Second
)

// sessOpt is what a scenario's server has beside the M5a config.
type sessOpt struct {
	// sessions are the lines of the sessions section ("token_secret: …");
	// nil leaves the section out.
	sessions []string
	debug    bool   // log at the debug level
	udp      bool   // RTSP over UDP on the plain listener
	users    string // more entries of the users list
	hooks    string // a webhooks section (hookHooks)
}

// sessSection is a sessions section of the given lines.
func sessSection(lines []string) string {
	if lines == nil {
		return ""
	}
	s := "\n# The play sessions.\nsessions:\n"
	for _, l := range lines {
		s += "  " + l + "\n"
	}
	return s
}

// sessSecrets is the sessions lines of sessSecret with idle_timeout_sec 5
// and extra lines.
func sessSecrets(extra ...string) []string {
	return append([]string{`token_secret: "` + sessSecret + `"`, "idle_timeout_sec: " + idleSec}, extra...)
}

// sessConfig is the M5a config with o applied.
func sessConfig(t *testing.T, o sessOpt) string {
	t.Helper()
	text := serverConfig("", "")
	if o.udp {
		text = replaceOnce(t, text, "  rtsp: {listen: \"127.0.0.1:0\"}\n", "  rtsp: {listen: \"127.0.0.1:0\", udp: true}\n")
	}
	if o.debug {
		text = replaceOnce(t, text, "log: {level: info,", "log: {level: debug,")
	}
	if o.users != "" {
		text = replaceOnce(t, text, "\n\n# The VOD mounts", "\n"+o.users+"\n# The VOD mounts")
	}
	return text + sessSection(o.sessions) + o.hooks
}

// sessServer starts a server from sessConfig(o), stopped when the test ends.
func sessServer(t *testing.T, o sessOpt) *harness {
	t.Helper()
	path := filepath.Join(t.TempDir(), "openstreamer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(sessConfig(t, o)), 0o600))
	return startServer(t, path)
}

// sessUser is a users entry of the token role with the stream allowlist.
func sessUser(streams string) string {
	return "  - name: " + sessMinter + "\n    role: token\n    password: \"" + passwordHash(minterPW) + "\"\n    streams: " + streams + "\n"
}

// sessCam is a stream of the fixture with every output on, play_auth as
// given.
func sessCam(t *testing.T, name string, playAuth bool) spec.Stream {
	t.Helper()
	sp := allOutputsSpec(name, fixtureSource(t))
	sp.Outputs.PlayAuth = playAuth
	return sp
}

// sessReady creates sp and waits until it runs and its packager lists two
// segments. It asks the packager, not the media listener: a playlist
// request would open a session (and be refused under play_auth).
func sessReady(t *testing.T, m *harness, sp spec.Stream) {
	t.Helper()
	hookCreate(t, m, sp)
	m.running(t, sp.Name)
	sessListed(t, m, sp.Name)
}

// sessListed waits until the HLS packager of served lists two segments.
func sessListed(t *testing.T, m *harness, served string) {
	t.Helper()
	listedN(t, m, served, 2)
}

// listedN waits until the HLS packager of served lists n segments.
func listedN(t *testing.T, m *harness, served string, n int) {
	t.Helper()
	pollUntil(t, serverWait, func() bool {
		p, ok := m.srv.Manager().Packager(stream.OutHLS, served)
		return ok && p.Snapshot().Listed >= n
	}, "%s's packager lists %d segments", served, n)
}

// sessSign signs a token.
func sessSign(t *testing.T, secret string, a token.Action, name string, exp time.Time, id string) string {
	t.Helper()
	tok, err := token.Sign([]byte(secret), token.Claims{Action: a, Stream: name, Expires: exp, ID: id})
	require.NoError(t, err)
	return tok
}

// sessGood is a play token of cam under sessSecret, valid for an hour.
func sessGood(t *testing.T) string {
	t.Helper()
	return sessSign(t, sessSecret, token.Play, "cam", time.Now().Add(time.Hour), "")
}

// sessSig is a token's signature, its last part.
func sessSig(tok string) string { return tok[strings.LastIndexByte(tok, '.')+1:] }

// sessWith is u with the token query; an SRT URL's stream ID gets it in its
// resource (live/cam?token=T, R-SE5).
func sessWith(u, tok string) string {
	if tok == "" {
		return u
	}
	return u + "?token=" + tok
}

// sessMint mints a token of name over the API as m's user, with the body
// given ("" for none), and returns the answer.
func sessMint(t *testing.T, m *harness, name, body string) apiResp {
	t.Helper()
	return m.do(t, http.MethodPost, "/api/v1/streams/"+name+"/token", []byte(body), "Content-Type", "application/json")
}

// sessMinted is a token of cam that sessMint answered 200 with, and its
// expiry.
func sessMinted(t *testing.T, m *harness, body string) (string, time.Time) {
	t.Helper()
	r := sessMint(t, m, "cam", body)
	require.Equal(t, http.StatusOK, r.code, "the mint: %s", e2eShow(r.body))
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	require.NoError(t, json.Unmarshal(r.body, &out), "%s", e2eShow(r.body))
	require.NotEmpty(t, out.Token)
	return out.Token, out.ExpiresAt
}

// sessList is GET /api/v1/sessions with query q, as the viewer.
func sessList(t *testing.T, m *harness, q string) []sessions.Record {
	t.Helper()
	code, body := m.as(viewerUser, viewerPW).get(t, "/api/v1/sessions"+q)
	require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
	var out struct {
		Sessions []sessions.Record `json:"sessions"`
		Total    int               `json:"total"`
	}
	require.NoError(t, json.Unmarshal(body, &out), "%s", e2eShow(body))
	require.Len(t, out.Sessions, out.Total, "total counts the records (no limit is reached)")
	return out.Sessions
}

// sessGet is GET /api/v1/sessions/{id}: the record and whether it is there.
func sessGet(t *testing.T, m *harness, id string) (sessions.Record, bool) {
	t.Helper()
	code, body := m.as(viewerUser, viewerPW).get(t, "/api/v1/sessions/"+id)
	if code == http.StatusNotFound {
		return sessions.Record{}, false
	}
	require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
	var rec sessions.Record
	require.NoError(t, json.Unmarshal(body, &rec), "%s", e2eShow(body))
	return rec, true
}

// sessKick is DELETE /api/v1/sessions/{id} as the editor, which must be
// answered 204.
func sessKick(t *testing.T, m *harness, id string) {
	t.Helper()
	r := m.do(t, http.MethodDelete, "/api/v1/sessions/"+id, nil)
	require.Equal(t, http.StatusNoContent, r.code, "DELETE session: %s", e2eShow(r.body))
}

// sessOf returns the records of output out (and of the transport, when not
// "") among recs.
func sessOf(recs []sessions.Record, out sessions.Output, transport string) []sessions.Record {
	var got []sessions.Record
	for _, r := range recs {
		if r.Output == out && (transport == "" || r.Transport == transport) {
			got = append(got, r)
		}
	}
	return got
}

// sessWait waits until the records of query q number n and returns them.
func sessWait(t *testing.T, m *harness, q string, n int, d time.Duration) []sessions.Record {
	t.Helper()
	var recs []sessions.Record
	pollUntil(t, d, func() bool {
		recs = sessList(t, m, q)
		return len(recs) == n
	}, "%d sessions of %q (%d now)", n, q, &recs)
	return recs
}

// sessIDs are the records' IDs, sorted.
func sessIDs(recs []sessions.Record) []string {
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.ID)
	}
	slices.Sort(out)
	return out
}

// sessRefused is openstreamer_play_refused_total of an output and reason.
func sessRefused(t *testing.T, m *harness, out sessions.Output, reason string) float64 {
	t.Helper()
	return m.metric(t, "openstreamer_play_refused_total", "output", string(out), "reason", reason)
}

// sessReasons are the refusal reasons of R-SE9.
var sessReasons = []string{"missing", "invalid", "expired", "held"}

// sessRefusedAll is every series of openstreamer_play_refused_total, keyed
// "output/reason", in one scrape.
func sessRefusedAll(t *testing.T, m *harness) map[string]float64 {
	t.Helper()
	samples := m.scrape(t)
	out := map[string]float64{}
	for _, o := range sessions.Outputs {
		for _, r := range sessReasons {
			out[string(o)+"/"+r] = srvFind(t, samples, "openstreamer_play_refused_total", "output", string(o), "reason", r)
		}
	}
	return out
}

// sessStarted is the sessions an output started: its
// openstreamer_output_sessions_started_total, or, for SRT, which has no
// such series, its sessions that ended (every reason of
// openstreamer_output_sessions_ended_total) and its live ones
// (openstreamer_output_sessions).
func sessStarted(t *testing.T, m *harness, out sessions.Output) float64 {
	t.Helper()
	samples := m.scrape(t)
	if v, ok := metricstest.Find(samples, "openstreamer_output_sessions_started_total", "output", string(out)); ok {
		return v
	}
	n := srvFind(t, samples, "openstreamer_output_sessions", "output", string(out))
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

// sessRevoked is openstreamer_sessions_revoked_total of an output and
// reason.
func sessRevoked(t *testing.T, m *harness, out sessions.Output, reason string) float64 {
	t.Helper()
	return m.metric(t, "openstreamer_sessions_revoked_total", "output", string(out), "reason", reason)
}

// sessRow is one way to play: an output, and for RTSP its transport.
type sessRow struct {
	name      string
	out       sessions.Output
	transport string // rtsp: "tcp" or "udp"
}

// The rows: sessEvery is every output (RTSP over TCP), sessConns the
// connection outputs, sessInferred HLS and DASH.
var (
	sessHLS      = sessRow{"hls", sessions.HLS, ""}
	sessDASH     = sessRow{"dash", sessions.DASH, ""}
	sessHTTPTS   = sessRow{"httpts", sessions.HTTPTS, ""}
	sessRTMP     = sessRow{"rtmp", sessions.RTMP, ""}
	sessRTSP     = sessRow{"rtsp", sessions.RTSP, "tcp"}
	sessRTSPUDP  = sessRow{"rtsp-udp", sessions.RTSP, "udp"}
	sessSRT      = sessRow{"srt", sessions.SRT, ""}
	sessEvery    = []sessRow{sessHLS, sessDASH, sessHTTPTS, sessRTMP, sessRTSP, sessSRT}
	sessConns    = []sessRow{sessHTTPTS, sessRTMP, sessRTSP, sessSRT}
	sessInferred = []sessRow{sessHLS, sessDASH}
)

// inferred reports whether the row's sessions are inferred (HLS, DASH).
func (r sessRow) inferred() bool { return r.out == sessions.HLS || r.out == sessions.DASH }

// sessOutput is the stream.Output of a session output.
func sessOutput(o sessions.Output) stream.Output {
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
func (r sessRow) url(m *harness, served, tok string) string {
	return sessWith(m.url(sessOutput(r.out), served), tok)
}

// sessUA is the User-Agent of a row's HTTP player: the inferred session's
// key holds it, so each player of one address is a session of its own.
func sessUA(r sessRow, who string) string { return "m64-" + r.name + "-" + who }

// peerProc is one ffmpeg run in the background, killed with its process
// group at sessPeer or the test's end.
type peerProc struct {
	what   string
	cmd    *exec.Cmd
	cancel context.CancelFunc
	done   chan struct{}
	log    *peerLog
	err    error     // set before done is closed
	at     time.Time // when it exited; set before done is closed
}

// peerLog is a peer's output, with the time its first line holding mark
// was written.
type peerLog struct {
	mu   sync.Mutex
	b    bytes.Buffer
	mark string
	at   time.Time
}

func (l *peerLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Write(p)
	if l.at.IsZero() && l.mark != "" && bytes.Contains(l.b.Bytes(), []byte(l.mark)) {
		l.at = time.Now()
	}
	return len(p), nil
}

func (l *peerLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// marked is when the mark was written, zero before.
func (l *peerLog) marked() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at
}

// sessFFArgs are ffmpeg's input arguments that play the row's URL of cam
// with tok, as the User-Agent ua on HLS and DASH.
func sessFFArgs(m *harness, r sessRow, tok, ua string) []string {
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

// sessFFmpeg starts ffmpeg with the input arguments in, copying every
// stream to the null muxer; its log marks "Input #0", which ffmpeg writes
// once it has read and probed the input.
func sessFFmpeg(t *testing.T, ffmpeg, what string, d time.Duration, in ...string) *peerProc {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	args := slices.Concat([]string{"-hide_banner", "-nostdin", "-loglevel", "info"}, in, []string{"-c", "copy", "-f", "null", "-"})
	p := &peerProc{what: what, cancel: cancel, done: make(chan struct{}), log: &peerLog{mark: "Input #0"}}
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
func (p *peerProc) stop() {
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		p.kill()
	}
}

// kill kills ffmpeg's process group and waits for it; it is idempotent.
func (p *peerProc) kill() {
	p.cancel()
	<-p.done
}

// exited waits at most d for ffmpeg to exit, and reports whether it did.
func (p *peerProc) exited(d time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(d):
		return false
	}
}

// tail is the last lines of ffmpeg's log.
func (p *peerProc) tail() string { return srvLast(p.log.String(), 6) }

// sessClient is one of the test's own players: an HTTP-TS, RTMP, RTSP or
// SRT connection that reads until it ends or end is called, or an HLS or
// DASH poller that asks for its playlist or manifest and a file of it
// every 300 ms until it is answered 403 or end is called.
type sessClient struct {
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

// sessLong is the client of a connection player: an HTTP-TS response lasts
// until its context ends.
var sessLong = &http.Client{}

// sessOpen starts a client of the row on cam with tok and, for HLS and
// DASH, the User-Agent ua.
func sessOpen(t *testing.T, m *harness, r sessRow, tok, ua string) *sessClient {
	t.Helper()
	return openURL(t, m, r, r.url(m, "cam", tok), ua)
}

// openURL is sessOpen of the URL u of the row (one through a proxy, say).
func openURL(t *testing.T, m *harness, r sessRow, u, ua string) *sessClient {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runLimit)
	c := &sessClient{what: r.name + " " + ua, cancel: cancel, done: make(chan struct{}), first: make(chan struct{}), codes: map[int]int{}}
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
func (c *sessClient) got() { c.once.Do(func() { close(c.first) }) }

// add counts n media bytes.
func (c *sessClient) add(n int) {
	if n > 0 {
		c.n.Add(int64(n))
		c.got()
	}
}

func (c *sessClient) run(ctx context.Context, m *harness, r sessRow, u, ua string) error {
	switch r.out {
	case sessions.HTTPTS:
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		res, err := sessLong.Do(req)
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
		cfg.ConnectionTimeout = readLimit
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
func (c *sessClient) copy(rd io.Reader) error {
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
func (c *sessClient) poll(ctx context.Context, r sessRow, u, ua string) error {
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		body, code := c.fetch(ctx, u, ua, false)
		if code == http.StatusOK {
			next := sessNext(body, r.out == sessions.DASH)
			if r.out == sessions.HLS && bytes.Contains(body, []byte("#EXT-X-STREAM-INF")) {
				// A master: its first variant's playlist, then its newest segment.
				vu := sessResolve(u, next)
				body, code = c.fetch(ctx, vu, ua, false)
				next, u = sessNext(body, false), vu
			}
			if code == http.StatusOK && next != "" {
				_, code = c.fetch(ctx, sessResolve(u, next), ua, true)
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
func (c *sessClient) fetch(ctx context.Context, u, ua string, media bool) ([]byte, int) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0
	}
	req.Header.Set("User-Agent", ua)
	res, err := apiClient.Do(req)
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

// sessAttr matches an MPD's initialization attribute.
var sessAttr = regexp.MustCompile(`initialization="([^"]+)"`)

// sessNext is the newest segment URI of a playlist, or the first
// initialization of an MPD (its entities unescaped).
func sessNext(body []byte, mpd bool) string {
	if mpd {
		if m := sessAttr.FindSubmatch(body); m != nil {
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

// sessResolve resolves ref against base.
func sessResolve(base, ref string) string {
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
func (c *sessClient) end() {
	c.cancel()
	<-c.done
}

// started waits at most readLimit for the client's first media byte, and
// requires that it came.
func (c *sessClient) started(t *testing.T) {
	t.Helper()
	const d = readLimit
	select {
	case <-c.first:
	case <-time.After(d):
	}
	require.Positive(t, c.n.Load(), "%s: no media within %v (ended: %v)", c.what, d, c.result())
}

// result is how the client ended, nil while it runs.
func (c *sessClient) result() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// endedBy waits at most d for the client to end on its own, and reports
// whether it did.
func (c *sessClient) endedBy(d time.Duration) bool {
	select {
	case <-c.done:
		return true
	case <-time.After(d):
		return false
	}
}

// sessSeen polls the session list every 100 ms in the background and
// remembers when each record ID was first and last seen, and the record
// as last seen.
type sessSeen struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu    sync.Mutex
	first map[string]time.Time
	last  map[string]time.Time
	recs  map[string]sessions.Record
}

// sessWatch starts an sessSeen on m's session list of query q.
func sessWatch(t *testing.T, m *harness, q string) *sessSeen {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	w := &sessSeen{cancel: cancel, done: make(chan struct{}), first: map[string]time.Time{}, last: map[string]time.Time{}, recs: map[string]sessions.Record{}}
	eye := m.as(viewerUser, viewerPW)
	go func() {
		defer close(w.done)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			if recs, ok := tryList(ctx, eye, q); ok {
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

// tryList is sessList without a test: ok is false when the request
// failed.
func tryList(ctx context.Context, m *harness, q string) ([]sessions.Record, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+m.addrs.API+"/api/v1/sessions"+q, nil)
	if err != nil {
		return nil, false
	}
	req.SetBasicAuth(m.user, m.password)
	res, err := apiClient.Do(req)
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
func (w *sessSeen) end() {
	w.cancel()
	<-w.done
}

// when returns when the record id was first and last seen.
func (w *sessSeen) when(id string) (first, last time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.first[id], w.last[id]
}

// TestSessions is R-SE1.1 and .3: ffmpeg plays HLS, DASH, HTTP-TS, RTMP,
// RTSP over TCP and over UDP, and SRT at once, and our RTSP client plays
// RTSPS with SRTP; each record is listed within 2 s of its player's first
// byte (ffmpeg's "Input #0", written once it has read and probed the
// input, with -probesize 32 -analyzeduration 0 so that the probe is the
// first bytes; our client's first packet), with the fields of R-SE12; between two
// reads every record's bytes grow and its last_seen_at advances; the
// status and openstreamer_stream_sessions agree with the list; each player
// is stopped and its record goes, within 2 s for a connection and within
// idle_timeout_sec (5) + 2 s for HLS and DASH.
func TestSessions(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m := tlsServerEdit(t, "", func(text string) string {
		return replaceOnce(t, text, "  rtsp: {listen: \"127.0.0.1:0\", tls_listen: \"127.0.0.1:0\"}\n", srtpLine) +
			sessSection([]string{"idle_timeout_sec: " + idleSec})
	})
	m.create(t, sessCam(t, "cam", false))
	m.running(t, "cam")
	sessListed(t, m.harness, "cam")
	seen := sessWatch(t, m.harness, "?stream=cam")
	begin := time.Now()

	rows := []sessRow{sessHLS, sessDASH, sessHTTPTS, sessRTMP, sessRTSP, sessRTSPUDP, sessSRT}
	players := map[string]*peerProc{}
	for _, r := range rows {
		// The least probing, so that "Input #0" follows the first byte
		// closely: it is the first-byte time the listing is measured from.
		in := append([]string{"-probesize", "32", "-analyzeduration", "0"}, sessFFArgs(m.harness, r, "", sessUA(r, "ffmpeg"))...)
		players[r.name] = sessFFmpeg(t, ffmpeg, r.name, sessPeer, in...)
	}
	// Our own RTSPS client, with the SRTP keys of the SDP.
	ctx, cancel := context.WithTimeout(context.Background(), sessPeer)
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
		pollUntil(t, sessPeer, func() bool { return !p.log.marked().IsZero() }, "%s probed its input: %s", name, p.tail())
	}
	pollUntil(t, 10*time.Second, func() bool { return rtspsBytes.Load() > 0 }, "our RTSPS client got a packet")
	byRow := map[string]sessions.Record{}
	var recs []sessions.Record
	pollUntil(t, 10*time.Second, func() bool {
		recs = sessList(t, m.harness, "?stream=cam")
		for _, r := range rows {
			if got := sessOf(recs, r.out, r.transport); len(got) > 0 {
				byRow[r.name] = got[0]
			}
		}
		for _, rec := range sessOf(recs, sessions.RTSP, "tcp") {
			if rec.Secure {
				byRow["rtsps"] = rec
			} else {
				byRow[sessRTSP.name] = rec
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
	for _, rec := range sessList(t, m.harness, "?stream=cam") {
		before[rec.ID] = rec
	}
	pollUntil(t, 5*time.Second, func() bool {
		now := sessList(t, m.harness, "?stream=cam")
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
	for _, rec := range sessList(t, m.harness, "?stream=cam") {
		listed[string(rec.Output)]++
	}
	assert.Equal(t, want, listed, "the list by output")
	assert.Equal(t, want, m.status(t, "cam").Sessions, "the status's sessions")
	samples := m.scrape(t)
	for out, n := range want {
		assert.InDelta(t, float64(n), srvFind(t, samples, "openstreamer_stream_sessions", "stream", "cam", "output", out), 0, "openstreamer_stream_sessions of %s", out)
	}

	// Each player leaves; its record goes.
	gone := func(name, id string, left time.Time, within time.Duration) {
		t.Helper()
		pollUntil(t, within+3*time.Second, func() bool { _, ok := sessGet(t, m.harness, id); return !ok }, "%s's record goes", name)
		_, last := seen.when(id)
		assert.LessOrEqual(t, last.Sub(left), within, "%s's record went within %v of its player leaving", name, within)
		t.Logf("%s: last listed %v after its player left", name, last.Sub(left).Round(time.Millisecond))
	}
	for _, r := range rows {
		p := players[r.name]
		p.stop()
		within := sessLeave
		if r.inferred() {
			within = sessIdle + sessLeave
		}
		gone(r.name, byRow[r.name].ID, p.at, within)
	}
	closeRTSPS()
	gone("rtsps", byRow["rtsps"].ID, time.Now(), sessLeave)
	sessWait(t, m.harness, "?stream=cam", 0, serverWait)
}

// rtspConn is a raw RTSP client connection: the test writes each
// request and reads each answer itself.
type rtspConn struct {
	c    net.Conn
	br   *bufio.Reader
	cseq int
}

// rtspAnswer is one RTSP answer.
type rtspAnswer struct {
	code   int
	header map[string]string // by lower-case name
	body   []byte
}

// dialRTSP connects to the RTSP listener at addr; the connection is
// closed when the test ends.
func dialRTSP(t *testing.T, addr string) *rtspConn {
	t.Helper()
	rc, err := dialRTSPConn(addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = rc.c.Close() })
	return rc
}

// dialRTSPConn connects to the RTSP listener at addr; the caller closes
// the connection.
func dialRTSPConn(addr string) (*rtspConn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := new(net.Dialer).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("e2e: dial: %w", err)
	}
	return &rtspConn{c: c, br: bufio.NewReader(c)}, nil
}

// do sends one request with the header pairs hdr and reads its answer,
// each within 10 s.
func (r *rtspConn) do(method, u string, hdr ...string) (rtspAnswer, error) {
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
		return rtspAnswer{}, err
	}
	line, err := r.br.ReadString('\n')
	if err != nil {
		return rtspAnswer{}, err
	}
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != "RTSP/1.0" {
		return rtspAnswer{}, fmt.Errorf("e2e: an RTSP status line %q", line)
	}
	a := rtspAnswer{header: map[string]string{}}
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

// sessDescribe sends one raw DESCRIBE of u, which must be refused with 403
// and no SDP.
func sessDescribe(t *testing.T, m *harness, u string) {
	t.Helper()
	// Closed at once: the listener holds at most 4 connections of one
	// address that are not playing (pkg/rtsp's MaxPendingPerIP).
	rc := dialRTSP(t, m.addrs.RTSP)
	a, err := rc.do("DESCRIBE", u, "Accept", "application/sdp")
	_ = rc.c.Close()
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, a.code, "DESCRIBE")
	assert.Empty(t, a.body, "no SDP")
	assert.NotContains(t, a.header["content-type"], "sdp")
}

// forbiddenHTTP requires a 403 with R-SE9's body and headers.
func forbiddenHTTP(t *testing.T, r apiResp, what string) {
	t.Helper()
	require.Equal(t, http.StatusForbidden, r.code, "%s: %s", what, e2eShow(r.body))
	assert.Equal(t, "forbidden\n", string(r.body), what)
	assert.Equal(t, "no-store", r.header.Get("Cache-Control"), what)
	assert.Equal(t, "*", r.header.Get("Access-Control-Allow-Origin"), what)
}

// srtUnauthorized is gosrt's error for a REJX_UNAUTHORIZED (1401)
// rejection: it prints the code in base 32.
var srtUnauthorized = "REJECT (" + strconv.FormatUint(1401, 32) + ")"

// refuseOnce makes one request of the row on served with tok, by the
// test's own client, and requires the output's refusal (R-SE9): HTTP 403
// "forbidden", RTMP NetStream.Play.StreamNotFound, an RTSP DESCRIBE 403
// without an SDP, SRT REJX_UNAUTHORIZED.
func refuseOnce(t *testing.T, m *harness, r sessRow, served, tok, ua string) {
	t.Helper()
	u := r.url(m, served, tok)
	switch r.out {
	case sessions.HLS, sessions.DASH, sessions.HTTPTS:
		forbiddenHTTP(t, doRequest(t, http.MethodGet, u, "", "", nil, "User-Agent", ua), r.name)
	case sessions.RTMP:
		ctx, cancel := context.WithTimeout(context.Background(), readLimit)
		defer cancel()
		pc, err := rtmp.Play(ctx, u)
		if err == nil {
			_ = pc.Close()
		}
		require.Error(t, err, "an RTMP play is refused")
		assert.Contains(t, err.Error(), "NetStream.Play.StreamNotFound")
	case sessions.RTSP:
		sessDescribe(t, m, u)
	case sessions.SRT:
		cfg := srt.DefaultConfig()
		cfg.StreamId = strings.SplitN(u, "streamid=", 2)[1]
		cfg.ConnectionTimeout = 5 * time.Second
		sc, err := srt.Dial("srt", m.addrs.SRT, cfg)
		if err == nil {
			_ = sc.Close()
		}
		require.Error(t, err, "an SRT caller is rejected")
		assert.Contains(t, err.Error(), srtUnauthorized)
	}
}

// dashSegment is the first media segment of an MPD's first
// SegmentTemplate: its media template with startNumber filled in.
func dashSegment(t *testing.T, mpd []byte) string {
	t.Helper()
	m := regexp.MustCompile(`media="([^"]+)"[^>]*startNumber="(\d+)"`).FindSubmatch(mpd)
	require.NotNil(t, m, "a SegmentTemplate in %s", e2eShow(mpd))
	return strings.ReplaceAll(html.UnescapeString(string(m[1])), "$Number$", string(m[2]))
}

// TestSessionsKick is R-SE1.2. HTTP-TS, RTMP, RTSP and SRT: DELETE the ffmpeg
// player's session; its record is gone at once and ffmpeg exits within
// 5 s; the same player started again is refused (held, and no record).
// HLS and DASH: DELETE the session; the record is gone at once, and a
// request of the test's own client with the player's address and
// User-Agent for the playlist (the MPD) and for a segment is 403; the
// player is then killed. (What a mid-play 403 does to ffmpeg's reload
// loop is not a peer fact this plan measured; Task 0's P5 saw ffmpeg's
// DASH demuxer retry it without a pause.)
func TestSessionsKick(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m := sessServer(t, sessOpt{sessions: sessSecrets()})
	sessReady(t, m, sessCam(t, "cam", false))
	q := func(r sessRow) string { return "?stream=cam&output=" + string(r.out) }

	for _, r := range sessConns {
		t.Run(r.name, func(t *testing.T) {
			p := sessFFmpeg(t, ffmpeg, r.name, sessPeer, sessFFArgs(m, r, "", "")...)
			rec := sessWait(t, m, q(r), 1, 15*time.Second)[0]
			held, kicked := sessRefused(t, m, r.out, "held"), sessRevoked(t, m, r.out, sessions.Kicked)
			at := time.Now()
			sessKick(t, m, rec.ID)
			_, ok := sessGet(t, m, rec.ID)
			require.False(t, ok, "the record is gone at once")
			require.True(t, p.exited(sessExit), "ffmpeg exits within %v of the kick: %s", sessExit, p.tail())
			t.Logf("ffmpeg exited %v after the kick: %v", p.at.Sub(at).Round(time.Millisecond), p.err)
			assert.InDelta(t, kicked+1, sessRevoked(t, m, r.out, sessions.Kicked), 0, "revoked, kicked")

			// The same player again: refused by the hold, with no record
			// and no session started.
			started := sessStarted(t, m, r.out)
			w := sessWatch(t, m, q(r))
			again := sessFFmpeg(t, ffmpeg, r.name+" again", sessRefusal, sessFFArgs(m, r, "", "")...)
			pollUntil(t, sessRefusal, func() bool { return sessRefused(t, m, r.out, "held") > held }, "the player is refused as held")
			again.kill()
			w.end()
			assert.Empty(t, w.first, "no record of the refused player")
			assert.Empty(t, sessList(t, m, q(r)), "no record of the refused player")
			assert.InDelta(t, started, sessStarted(t, m, r.out), 0, "no session started for the refused player")
		})
	}
	for _, r := range sessInferred {
		t.Run(r.name, func(t *testing.T) {
			ua := sessUA(r, "ffmpeg")
			p := sessFFmpeg(t, ffmpeg, r.name, sessPeer, sessFFArgs(m, r, "", ua)...)
			rec := sessWait(t, m, q(r), 1, 15*time.Second)[0]
			// A segment of the player's, asked for as the player (the same
			// session: its key is the address and the User-Agent).
			u := r.url(m, "cam", "")
			got := doRequest(t, http.MethodGet, u, "", "", nil, "User-Agent", ua)
			require.Equal(t, http.StatusOK, got.code)
			seg := sessResolve(u, sessNext(got.body, false))
			if r.out == sessions.DASH {
				seg = sessResolve(u, dashSegment(t, got.body))
			}
			require.Equal(t, http.StatusOK, doRequest(t, http.MethodGet, seg, "", "", nil, "User-Agent", ua).code, "the segment before the kick")
			assert.Len(t, sessList(t, m, q(r)), 1, "the test's requests are the player's session")

			sessKick(t, m, rec.ID)
			_, ok := sessGet(t, m, rec.ID)
			require.False(t, ok, "the record is gone at once")
			forbiddenHTTP(t, doRequest(t, http.MethodGet, u, "", "", nil, "User-Agent", ua), "the playlist after the kick")
			forbiddenHTTP(t, doRequest(t, http.MethodGet, seg, "", "", nil, "User-Agent", ua), "the segment after the kick")
			p.kill()
		})
	}
}

// sessBad are the five requests R-SE1.4 refuses, for a stream of name: no
// token, a token of another stream, a publish token, an expired token and
// a token of another secret, with the reason each is counted under.
func sessBad(t *testing.T, name string) []struct{ what, tok, reason string } {
	t.Helper()
	exp := time.Now().Add(time.Hour)
	return []struct{ what, tok, reason string }{
		{"no token", "", "missing"},
		{"another stream's token", sessSign(t, sessSecret, token.Play, name+"x", exp, ""), "invalid"},
		{"a publish token", sessSign(t, sessSecret, token.Publish, name, exp, ""), "invalid"},
		{"an expired token", sessSign(t, sessSecret, token.Play, name, time.Now().Add(-time.Minute), ""), "expired"},
		{"another secret's token", sessSign(t, sessForeign, token.Play, name, exp, ""), "invalid"},
	}
}

// TestSessionsGate is R-SE1.4: cam has play_auth.
//   - ffmpeg, per output (RTSP over TCP): each of the five bad requests is
//     refused: the counter of its reason moves, and no record is made.
//     ffmpeg's exit is not judged (Task 0, P5); each run is killed at its
//     deadline.
//   - The test's own client, which asks exactly once: each of the five is
//     refused as the output refuses (refuseOnce: for RTSP a raw DESCRIBE
//     gets 403 and no SDP), and openstreamer_play_refused_total moved by
//     exactly the refusals: missing 1, invalid 3, expired 1, held 0 per
//     output.
//   - A token of token.Sign (as openstreamer sign-token makes one, F14) and
//     one of the mint route play on every output with ffmpeg: a record with
//     authorized and the token's expiry, and bytes; no refusal is counted
//     meanwhile.
func TestSessionsGate(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m := sessServer(t, sessOpt{sessions: sessSecrets()})
	sessReady(t, m, sessCam(t, "cam", true))
	bad := sessBad(t, "cam")
	watch := sessWatch(t, m, "?stream=cam")

	t.Run("ffmpeg refused", func(t *testing.T) {
		for _, r := range sessEvery {
			t.Run(r.name, func(t *testing.T) {
				t.Parallel()
				started := sessStarted(t, m, r.out)
				defer func() {
					assert.InDelta(t, started, sessStarted(t, m, r.out), 0, "no %s session started for a refused player", r.out)
				}()
				for _, b := range bad {
					before := sessRefused(t, m, r.out, b.reason)
					p := sessFFmpeg(t, ffmpeg, r.name+" "+b.what, sessRefusal, sessFFArgs(m, r, b.tok, sessUA(r, "bad"))...)
					pollUntil(t, sessRefusal, func() bool { return sessRefused(t, m, r.out, b.reason) > before },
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
		before := sessRefusedAll(t, m)
		for _, r := range sessEvery {
			for _, b := range bad {
				refuseOnce(t, m, r, "cam", b.tok, sessUA(r, "own"))
			}
		}
		after := sessRefusedAll(t, m)
		for _, o := range sessions.Outputs {
			want := map[string]float64{"missing": 1, "invalid": 3, "expired": 1, "held": 0}
			for reason, n := range want {
				k := string(o) + "/" + reason
				assert.InDelta(t, n, after[k]-before[k], 0, "openstreamer_play_refused_total{output=%s,reason=%s} moved by the refusals", o, reason)
			}
		}
		assert.Empty(t, sessList(t, m, "?stream=cam"), "no record")
	})

	signed := sessSign(t, sessSecret, token.Play, "cam", time.Now().Add(time.Hour), "")
	minted, mintedExp := sessMinted(t, m, `{"ttl_sec": 600}`)
	signedExp := time.Now().Add(time.Hour).Truncate(time.Second)
	t.Run("good tokens play", func(t *testing.T) {
		before := sessRefusedAll(t, m)
		for _, r := range sessEvery {
			t.Run(r.name, func(t *testing.T) {
				t.Parallel()
				for _, g := range []struct {
					what, tok string
					exp       time.Time
				}{{"token.Sign's", signed, signedExp}, {"the mint route's", minted, mintedExp}} {
					p := sessFFmpeg(t, ffmpeg, r.name+" "+g.what, sessPeer, sessFFArgs(m, r, g.tok, sessUA(r, g.what))...)
					var rec sessions.Record
					pollUntil(t, 15*time.Second, func() bool {
						for _, x := range sessOf(sessList(t, m, "?stream=cam&output="+string(r.out)), r.out, "") {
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
		after := sessRefusedAll(t, m)
		assert.Equal(t, before, after, "no refusal while the good tokens play")
	})
}

// TestSessionsExpiry is R-SE1.5: cam has play_auth; ffmpeg plays every output
// (RTSP over TCP) with one token whose exp is 6 to 7 s away. Every record
// is still listed 0.5 s before exp and is gone by exp + 2 s;
// openstreamer_sessions_revoked_total{reason=token_expired} moved by one
// per output; each connection player exits within 5 s of exp (the
// inferred ones are killed once their record is gone: ffmpeg's DASH
// demuxer retries a 403 without a pause, Task 0's P5).
func TestSessionsExpiry(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m := sessServer(t, sessOpt{sessions: sessSecrets()})
	sessReady(t, m, sessCam(t, "cam", true))
	exp := time.Now().Truncate(time.Second).Add(7 * time.Second)
	tok := sessSign(t, sessSecret, token.Play, "cam", exp, "")
	before := map[sessions.Output]float64{}
	for _, r := range sessEvery {
		before[r.out] = sessRevoked(t, m, r.out, sessions.TokenExpired)
	}
	watch := sessWatch(t, m, "?stream=cam")
	players := map[string]*peerProc{}
	for _, r := range sessEvery {
		players[r.name] = sessFFmpeg(t, ffmpeg, r.name, sessPeer, sessFFArgs(m, r, tok, sessUA(r, "ffmpeg"))...)
	}
	recs := sessWait(t, m, "?stream=cam", len(sessEvery), time.Until(exp.Add(-time.Second)))
	byOut := map[sessions.Output]sessions.Record{}
	for _, rec := range recs {
		byOut[rec.Output] = rec
		require.NotNil(t, rec.TokenExpiresAt, "%s's token_expires_at", rec.Output)
		assert.True(t, rec.TokenExpiresAt.Equal(exp), "%s's token_expires_at %v", rec.Output, rec.TokenExpiresAt)
	}
	require.Len(t, byOut, len(sessEvery), "one record per output: %+v", recs)
	pollUntil(t, time.Until(exp.Add(sessLeave+time.Second)), func() bool {
		for _, r := range sessEvery {
			if r.inferred() {
				if _, ok := sessGet(t, m, byOut[r.out].ID); !ok {
					players[r.name].kill()
				}
			}
		}
		return len(sessList(t, m, "?stream=cam")) == 0
	}, "every record goes")
	watch.end()
	for _, r := range sessEvery {
		_, last := watch.when(byOut[r.out].ID)
		assert.True(t, last.After(exp.Add(-500*time.Millisecond)), "%s's record was listed until 0.5 s before exp (last %v before it)", r.name, exp.Sub(last))
		assert.True(t, last.Before(exp.Add(sessLeave)), "%s's record went by exp + 2 s (last listed %v after it)", r.name, last.Sub(exp))
		t.Logf("%s: last listed %v after exp", r.name, last.Sub(exp).Round(time.Millisecond))
		assert.InDelta(t, before[r.out]+1, sessRevoked(t, m, r.out, sessions.TokenExpired), 0, "%s: revoked, token_expired", r.name)
	}
	for _, r := range sessConns {
		p := players[r.name]
		assert.True(t, p.exited(time.Until(exp.Add(sessExit))), "%s: ffmpeg exits within %v of exp: %s", r.name, sessExit, p.tail())
	}
}

// sessStall is a raw player of TestSessionsMassExpiry: it plays, reads for its
// first second and then stops reading, holding its connection open until
// close.
type sessStall struct {
	close func()
}

// stallRTSP plays u over RTSP interleaved on a raw connection
// (rtspConn.play), then reads for 1 s and stops.
func stallRTSP(addr, u string) (*sessStall, error) {
	rc, err := dialRTSPConn(addr)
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
	return &sessStall{close: func() { _ = rc.c.Close(); <-done }}, nil
}

// play sends DESCRIBE of u (with its token), a SETUP of each track of the
// SDP, interleaved (which inherits the DESCRIBE's token, R-SE8), and PLAY.
func (r *rtspConn) play(u string) error {
	answered := func(what string, a rtspAnswer, err error) error {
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
		a, err := r.do("SETUP", sessResolve(base, ctl), hdr...)
		if err := answered("SETUP "+ctl, a, err); err != nil {
			return err
		}
		session, _, _ = strings.Cut(a.header["session"], ";")
		ch += 2
	}
	a, err = r.do("PLAY", base, "Session", session)
	return answered("PLAY", a, err)
}

// stallRTMP plays u over RTMP, reads for 1 s and stops.
func stallRTMP(u string) (*sessStall, error) {
	ctx, cancel := context.WithTimeout(context.Background(), readLimit)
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
	return &sessStall{close: func() { _ = pc.Close(); <-done }}, nil
}

// TestSessionsMassExpiry is Critical 1 of review round 1: 40 RTSP-over-TCP and
// 40 RTMP raw players of the test's own, which stop reading after their
// first second, play cam (play_auth) on one token whose exp is 7 to 8 s
// away (their set-up takes a few seconds). Every one of their records is
// gone by exp + 2 s. Meanwhile two HTTP-TS readers with a token of an hour
// play on: the last_seen_at of one advances across exp, and a DELETE of
// the other, sent just after exp, answers within 1 s.
func TestSessionsMassExpiry(t *testing.T) {
	t.Parallel()
	const n = 40
	m := sessServer(t, sessOpt{sessions: sessSecrets()})
	sessReady(t, m, sessCam(t, "cam", true))
	exp := time.Now().Truncate(time.Second).Add(8 * time.Second)
	tok := sessSign(t, sessSecret, token.Play, "cam", exp, "")
	long := sessGood(t)
	watched := sessOpen(t, m, sessHTTPTS, long, "")
	watched.started(t)
	kicked := sessOpen(t, m, sessHTTPTS, long, "")
	kicked.started(t)
	httpts := sessWait(t, m, "?stream=cam&output=httpts", 2, serverWait)

	// The raw players, at most 3 setting up at once: the listeners hold
	// at most 4 connections of one address that are not playing yet.
	var (
		mu     sync.Mutex
		stalls []*sessStall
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
				s   *sessStall
				err error
			)
			if i%2 == 0 {
				s, err = stallRTSP(m.addrs.RTSP, sessRTSP.url(m, "cam", tok))
			} else {
				s, err = stallRTMP(sessRTMP.url(m, "cam", tok))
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
	sessWait(t, m, "?stream=cam&output=rtsp", n, time.Until(listed))
	sessWait(t, m, "?stream=cam&output=rtmp", n, time.Until(listed))

	// Across exp: watched's last_seen_at, sampled from 1.5 s before exp
	// to exp + 2 s, and the DELETE of kicked just after exp.
	sleepUntil(listed)
	var seen []time.Time
	deleted := false
	for time.Now().Before(exp.Add(sessLeave)) {
		rec, ok := sessGet(t, m, httpts[0].ID)
		require.True(t, ok, "the watched HTTP-TS reader plays on")
		if len(seen) == 0 || !rec.LastSeenAt.Equal(seen[len(seen)-1]) {
			seen = append(seen, rec.LastSeenAt)
		}
		if !deleted && time.Now().After(exp.Add(100*time.Millisecond)) {
			at := time.Now()
			sessKick(t, m, httpts[1].ID)
			took := time.Since(at)
			assert.Less(t, took, time.Second, "the DELETE during the mass expiry answers within 1 s")
			t.Logf("the DELETE took %v", took.Round(time.Millisecond))
			deleted = true
		}
		time.Sleep(200 * time.Millisecond)
	}
	assert.GreaterOrEqual(t, len(seen), 3, "the watched reader's last_seen_at advanced across exp: %v", seen)
	recs := sessList(t, m, "?stream=cam")
	assert.Len(t, recs, 1, "by exp + 2 s only the watched reader is left: %+v", recs)
	assert.True(t, kicked.endedBy(sessExit), "the kicked reader ends")
	assert.Positive(t, watched.n.Load())
	assert.Nil(t, watched.result(), "the watched reader plays on")
}

// secretLine matches the sessions secret as GET /api/v1/config shows it.
var secretLine = regexp.MustCompile(`token_secret: "?xxxxx"?`)

// uriAttr matches the URI attribute of an HLS tag, and mpdAttr the
// media and initialization attributes of an MPD.
var (
	uriAttr = regexp.MustCompile(`URI="([^"]*)"`)
	mpdAttr = regexp.MustCompile(`(?:media|initialization)="([^"]*)"`)
)

// sessTokened requires that every URI of a playlist (each URI line and URI
// attribute), or every media and initialization template of an MPD,
// carries the token query (R-SE6).
func sessTokened(t *testing.T, body []byte, mpd bool) {
	t.Helper()
	var uris []string
	if mpd {
		for _, m := range mpdAttr.FindAllSubmatch(body, -1) {
			uris = append(uris, html.UnescapeString(string(m[1])))
		}
	} else {
		for line := range strings.SplitSeq(string(body), "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				uris = append(uris, line)
			}
		}
		for _, m := range uriAttr.FindAllSubmatch(body, -1) {
			uris = append(uris, string(m[1]))
		}
	}
	require.NotEmpty(t, uris, "URIs in %s", e2eShow(body))
	for _, u := range uris {
		assert.Regexp(t, `[?&]token=`, u, "a URI of the rewritten text")
	}
}

// sessPlayers opens one client of each row on cam with tok, as who, and
// waits for each one's first media byte.
func sessPlayers(t *testing.T, m *harness, tok, who string) map[string]*sessClient {
	t.Helper()
	cs := map[string]*sessClient{}
	for _, r := range sessEvery {
		cs[r.name] = sessOpen(t, m, r, tok, sessUA(r, who))
	}
	for _, c := range cs {
		c.started(t)
	}
	return cs
}

// sessEnded requires that every client of cs ends within d.
func sessEnded(t *testing.T, cs map[string]*sessClient, d time.Duration, what string) {
	t.Helper()
	for name, c := range cs {
		assert.True(t, c.endedBy(d), "%s: the %s player ends within %v", what, name, d)
	}
}

// TestSessionsLiveEdit is Review Focus 3, with the test's own players. cam has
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
func TestSessionsLiveEdit(t *testing.T) {
	t.Parallel()
	m := sessServer(t, sessOpt{sessions: sessSecrets()})
	cam := sessCam(t, "cam", false)
	sessReady(t, m, cam)
	tok := sessGood(t)
	plain := sessPlayers(t, m, "", "plain")
	held := sessPlayers(t, m, tok, "token")
	recs := sessWait(t, m, "?stream=cam", 12, serverWait)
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
		auth[o] = sessRevoked(t, m, o, sessions.Auth)
	}

	// F4: on the open stream, the token holders' playlist and MPD are
	// rewritten, every URI carrying the token; a segment and an init of
	// those pre-PUT texts are kept and asked for again once play_auth is on.
	hlsU, hlsUA := sessHLS.url(m, "cam", tok), sessUA(sessHLS, "token")
	pl := doRequest(t, http.MethodGet, hlsU, "", "", nil, "User-Agent", hlsUA)
	require.Equal(t, http.StatusOK, pl.code)
	sessTokened(t, pl.body, false)
	keptSeg := sessResolve(hlsU, sessNext(pl.body, false))
	dashU, dashUA := sessDASH.url(m, "cam", tok), sessUA(sessDASH, "token")
	mpd := doRequest(t, http.MethodGet, dashU, "", "", nil, "User-Agent", dashUA)
	require.Equal(t, http.StatusOK, mpd.code)
	sessTokened(t, mpd.body, true)
	keptInit := sessResolve(dashU, sessNext(mpd.body, true))

	cam.Outputs.PlayAuth = true
	code, applied := m.put(t, cam)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "outputs", applied)
	at := time.Now()
	assert.Equal(t, http.StatusOK, doRequest(t, http.MethodGet, keptSeg, "", "", nil, "User-Agent", hlsUA).code,
		"the segment of the pre-PUT playlist plays under play_auth")
	assert.Equal(t, http.StatusOK, doRequest(t, http.MethodGet, keptInit, "", "", nil, "User-Agent", dashUA).code,
		"the init of the pre-PUT MPD plays under play_auth")
	sessWait(t, m, "?stream=cam", 6, sessLeave+time.Second)
	assert.LessOrEqual(t, time.Since(at), sessLeave+200*time.Millisecond, "the tokenless records end within 2 s")
	assert.Equal(t, tokenIDs, sessIDs(sessList(t, m, "?stream=cam")), "the token holders keep their sessions")
	for _, o := range sessions.Outputs {
		assert.InDelta(t, auth[o]+1, sessRevoked(t, m, o, sessions.Auth), 0, "%s: one revoked with auth", o)
	}
	sessEnded(t, plain, sessExit, "play_auth on")
	for name, c := range held {
		n := c.n.Load()
		pollUntil(t, 5*time.Second, func() bool { return c.n.Load() > n }, "the %s token holder plays on", name)
		assert.Nil(t, c.result(), "the %s token holder plays on", name)
	}
	assert.Equal(t, tokenIDs, sessIDs(sessList(t, m, "?stream=cam")), "the token holders keep their sessions")
	assert.Equal(t, gen, m.status(t, "cam").Generation, "the generation is unchanged")

	// A new secret: the token holders end.
	text, etag := m.configText(t)
	code, _ = m.putConfig(t, hookOnce(t, text, secretLine, `token_secret: "`+sessSecret2+`"`), etag)
	require.Equal(t, http.StatusOK, code)
	sessWait(t, m, "?stream=cam", 0, sessLeave+time.Second)
	for _, o := range sessions.Outputs {
		assert.InDelta(t, auth[o]+2, sessRevoked(t, m, o, sessions.Auth), 0, "%s: the token holder revoked with auth", o)
	}
	sessEnded(t, held, sessExit, "a new secret")

	// The secret removed while cam needs it: refused, nothing changed.
	text, etag = m.configText(t)
	file := m.fileText(t)
	r := m.putConfigRaw(t, hookOnce(t, text, regexp.MustCompile(`(?m)^  token_secret: .*\n`), ""), etag)
	assert.Equal(t, http.StatusUnprocessableEntity, r.code, "%s", e2eShow(r.body))
	assert.Contains(t, string(r.body), "outputs.play_auth: needs sessions.token_secret")
	after, etag2 := m.configText(t)
	assert.Equal(t, text, after, "the config is unchanged")
	assert.Equal(t, etag, etag2, "its ETag is unchanged")
	assert.Equal(t, file, m.fileText(t), "the file is unchanged")

	// A rebuild under an HLS session.
	tok2 := sessSign(t, sessSecret2, token.Play, "cam", time.Now().Add(time.Hour), "")
	hls := sessOpen(t, m, sessHLS, tok2, sessUA(sessHLS, "rebuild"))
	hls.started(t)
	rec := sessWait(t, m, "?stream=cam&output=hls", 1, serverWait)[0]
	cam.Layout = []string{"audio", "video"}
	code, applied = m.put(t, cam)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "rebuild", applied)
	pollUntil(t, serverWait, func() bool {
		st := m.status(t, "cam")
		return st.Generation > gen && st.State == "running"
	}, "cam is rebuilt")
	sessListed(t, m, "cam")
	pollUntil(t, serverWait, func() bool {
		got, ok := sessGet(t, m, rec.ID)
		require.True(t, ok, "the HLS session survives the rebuild")
		return got.Bytes > rec.Bytes && got.LastSeenAt.After(rec.LastSeenAt)
	}, "the HLS session's bytes grow after the rebuild")
	got, _ := sessGet(t, m, rec.ID)
	assert.True(t, got.StartedAt.Equal(rec.StartedAt), "its started_at survives")
	assert.Nil(t, hls.result(), "the HLS player plays on")
	assert.Len(t, sessList(t, m, "?stream=cam"), 1, "one session")
}

// srtForm plays SRT with the stream ID sid (the access-control form,
// say) until the first media byte, and returns the error of the dial or
// the read.
func srtForm(m *harness, sid string) error {
	cfg := srt.DefaultConfig()
	cfg.StreamId = sid
	cfg.ConnectionTimeout = 5 * time.Second
	sc, err := srt.Dial("srt", m.addrs.SRT, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = sc.Close() }()
	_ = sc.SetReadDeadline(time.Now().Add(readLimit))
	_, err = sc.Read(make([]byte, 1500))
	return err
}

// sessBodies are the API reads a scan looks at, as the editor (who also
// reads the config) and the viewer.
var sessBodies = []string{
	"/api/v1/streams", "/api/v1/streams/cam", "/api/v1/streams/cam/status", "/api/v1/sessions",
	"/api/v1/config/status", "/metrics",
}

// TestSessionsNoTokenLeak is R-SE1.6, on a server logging at the debug level:
// a token whose id is LEAKID plays all six outputs (and SRT in the
// access-control form too); its expired twin and a twin of another stream
// are refused on all six (and in that form); one session is kicked and a
// token is minted over the API. Then no token's text or signature is in
// any log line, in any API answer but the mint's own body (streams, the
// stream, its status, sessions, the config, the config status) or in
// /metrics, as the editor and as the viewer; and LEAKID is in the session
// records' token_id alone.
func TestSessionsNoTokenLeak(t *testing.T) {
	t.Parallel()
	const id = "LEAKID"
	m := sessServer(t, sessOpt{sessions: sessSecrets(), debug: true})
	sessReady(t, m, sessCam(t, "cam", true))
	hour := time.Now().Add(time.Hour)
	played := sessSign(t, sessSecret, token.Play, "cam", hour, id)
	expired := sessSign(t, sessSecret, token.Play, "cam", time.Now().Add(-time.Minute), id)
	other := sessSign(t, sessSecret, token.Play, "cam2", hour, id)
	minted, _ := sessMinted(t, m, `{"id": "MINTID"}`)

	cs := sessPlayers(t, m, played, "leak")
	require.NoError(t, srtForm(m, "#!::r=live/cam?token="+played+",m=request"), "the access-control form plays")
	for _, r := range sessEvery {
		for _, tok := range []string{expired, other} {
			refuseOnce(t, m, r, "cam", tok, sessUA(r, "twin"))
		}
	}
	for _, tok := range []string{expired, other} {
		err := srtForm(m, "#!::r=live/cam?token="+tok+",m=request")
		require.Error(t, err, "a twin in the access-control form is refused")
		assert.Contains(t, err.Error(), srtUnauthorized)
	}
	recs := sessWait(t, m, "?stream=cam", len(sessEvery), serverWait)
	for _, r := range recs {
		assert.Equal(t, id, r.TokenID, "%s's token_id", r.Output)
	}
	sessKick(t, m, sessOf(recs, sessions.RTMP, "")[0].ID)
	require.True(t, cs["rtmp"].endedBy(sessExit), "the kicked player ends")

	tokens := []string{played, expired, other, minted}
	leak := func(what, text string) {
		t.Helper()
		for _, tok := range tokens {
			assert.NotContains(t, text, tok, "%s holds a token", what)
			assert.NotContains(t, text, sessSig(tok), "%s holds a token's signature", what)
		}
	}
	eye := m.as(viewerUser, viewerPW)
	for _, who := range []*harness{m, eye} {
		paths := sessBodies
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

// TestSessionsSecretMasked is R-SE1.7: GET /api/v1/config shows the editor
// token_secret: xxxxx and not the secret, and is 403 to the viewer; no
// answer the viewer can read (streams, the status, sessions, the config
// status, the OpenAPI document, /metrics) holds the secret; the editor
// PUTs the masked text back unchanged: the file keeps the secret, and a
// token signed with it still plays. The log holds no secret either.
func TestSessionsSecretMasked(t *testing.T) {
	t.Parallel()
	m := sessServer(t, sessOpt{sessions: sessSecrets(), debug: true})
	sessReady(t, m, sessCam(t, "cam", true))
	text, etag := m.configText(t)
	assert.Regexp(t, secretLine, text, "the editor sees the mask")
	assert.NotContains(t, text, sessSecret)
	eye := m.as(viewerUser, viewerPW)
	code, _ := eye.get(t, "/api/v1/config")
	assert.Equal(t, http.StatusForbidden, code, "the viewer may not read the config")
	for _, path := range append(slices.Clone(sessBodies), "/api/v1/openapi.json") {
		code, body := eye.get(t, path)
		require.Equal(t, http.StatusOK, code, "%s: %s", path, e2eShow(body))
		assert.NotContains(t, string(body), sessSecret, "%s as the viewer", path)
	}
	code, res := m.putConfig(t, text, etag)
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, res.RestartRequired)
	assert.Contains(t, m.fileText(t), sessSecret, "the file keeps the secret")
	c := sessOpen(t, m, sessHTTPTS, sessGood(t), "")
	c.started(t)
	assert.True(t, sessWait(t, m, "?stream=cam", 1, serverWait)[0].Authorized, "a token of the secret still verifies")
	c.end()
	m.stop()
	assert.NotContains(t, m.logs.String(), sessSecret, "the log")
}

// TestSessionsCountsAgree is Review Focus 5: 20 of the test's own players, of
// every output, start and stop at random for 10 s (some are refused by the
// listeners' per-address limits on connections that are not playing yet,
// which is a case of its own). At rest the list is empty, and the
// status's sessions, openstreamer_stream_sessions and
// openstreamer_output_sessions are 0 for every output.
func TestSessionsCountsAgree(t *testing.T) {
	t.Parallel()
	m := sessServer(t, sessOpt{sessions: sessSecrets()})
	sessReady(t, m, sessCam(t, "cam", false))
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
				r := sessEvery[rng.IntN(len(sessEvery))]
				c := sessOpen(t, m, r, "", fmt.Sprintf("m64-counts-%d-%d", w, i))
				opened.Add(1)
				time.Sleep(time.Duration(200+rng.IntN(1300)) * time.Millisecond)
				c.end()
				time.Sleep(time.Duration(rng.IntN(500)) * time.Millisecond)
			}
		}()
	}
	wg.Wait()
	t.Logf("%d players", opened.Load())
	sessWait(t, m, "?stream=cam", 0, sessIdle+sessLeave+5*time.Second)
	samples := m.scrape(t)
	st := m.status(t, "cam")
	for _, o := range sessions.Outputs {
		assert.Zero(t, st.Sessions[string(o)], "the status's %s sessions", o)
		assert.Zero(t, srvFind(t, samples, "openstreamer_stream_sessions", "stream", "cam", "output", string(o)), "openstreamer_stream_sessions of %s", o)
		assert.Zero(t, srvFind(t, samples, "openstreamer_output_sessions", "output", string(o)), "openstreamer_output_sessions of %s", o)
	}
	assert.Len(t, st.Sessions, len(sessions.Outputs), "the status counts every output that is on")
}

// TestSessionsUnprotected is R-SE1.10: with no sessions section, an HLS
// playlist, the fMP4 master, the MPD and a segment are byte for byte what
// the packager's own handler (live.Handler) answers.
func TestSessionsUnprotected(t *testing.T) {
	t.Parallel()
	m := sessServer(t, sessOpt{})
	sessReady(t, m, sessCam(t, "cam", false))
	own := live.Handler(func(n string) (*live.Packager, bool) { return m.srv.Manager().Packager(stream.OutHLS, n) })
	direct := func(path string) apiResp {
		rec := httptest.NewRecorder()
		own.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		return apiResp{code: rec.Code, body: rec.Body.Bytes(), header: rec.Header()}
	}
	same := func(path string, clock bool) []byte {
		t.Helper()
		var a, b apiResp
		// The MPD tells the time of its request (publishTime and the
		// UTCTiming value): those two are masked in all three reads.
		norm := func(b []byte) []byte {
			if !clock {
				return b
			}
			return sessClock.ReplaceAll(b, []byte("${1}=\"\""))
		}
		// A window may slide between two reads: three reads in a row that
		// agree, the packager's between the server's two.
		pollUntil(t, serverWait, func() bool {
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
	require.Len(t, sessClock.FindAll(mpd, -1), 2, "the MPD's two clock attributes: %s", e2eShow(mpd))
	same("/live/cam/hls/"+sessNext(pl, false), false)
}

// sessClock matches the two attributes of an MPD that tell the time of the
// request: publishTime, and the value of the UTCTiming element.
var sessClock = regexp.MustCompile(`(publishTime|<UTCTiming [^>]*value)="[^"]*"`)

// TestSessionsTokenRole is R-SE21: the config user mint has the token role and
// streams [cam]; sessions.max_token_ttl_sec is 60. It mints for cam (a
// default mint expires within 60 s) and the token plays HLS and RTMP; it
// gets 403 for cam2's token, for GET /api/v1/streams, /api/v1/sessions and
// /metrics; a ttl_sec of 61 is 400.
func TestSessionsTokenRole(t *testing.T) {
	t.Parallel()
	m := sessServer(t, sessOpt{sessions: sessSecrets("max_token_ttl_sec: 60"), users: sessUser("[cam]")})
	sessReady(t, m, sessCam(t, "cam", true))
	hookCreate(t, m, sessCam(t, "cam2", true))
	mint := m.as(sessMinter, minterPW)
	before := time.Now()
	tok, exp := sessMinted(t, mint, "")
	assert.False(t, exp.After(before.Add(60*time.Second+time.Second)), "the default mint expires within 60 s: %v", exp.Sub(before))
	assert.True(t, exp.After(before), "it expires in the future")
	for _, r := range []sessRow{sessHLS, sessRTMP} {
		c := sessOpen(t, m, r, tok, sessUA(r, "minter"))
		c.started(t)
		c.end()
	}
	assert.Equal(t, http.StatusForbidden, sessMint(t, mint, "cam2", "").code, "cam2 is outside the allowlist")
	for _, path := range []string{"/api/v1/streams", "/api/v1/sessions", "/metrics"} {
		code, _ := mint.get(t, path)
		assert.Equal(t, http.StatusForbidden, code, "%s as the token user", path)
	}
	assert.Equal(t, http.StatusBadRequest, sessMint(t, mint, "cam", `{"ttl_sec": 61}`).code, "a ttl_sec over the maximum")
	_, exp = sessMinted(t, mint, `{"ttl_sec": 60}`)
	assert.False(t, exp.After(time.Now().Add(61*time.Second)), "ttl_sec 60")
}

// sessFileTarget is a file target entry with an events filter ("" for
// none).
func sessFileTarget(name, file, filter string) string {
	s := "    - name: " + name + "\n      file: " + strconv.Quote(file) + "\n"
	if filter != "" {
		s += "      events: " + filter + "\n"
	}
	return s
}

// endOf decodes a session.ended event's data.
func endOf(t *testing.T, ev events.Event) events.SessionEnd {
	t.Helper()
	b, err := json.Marshal(ev.Data)
	require.NoError(t, err)
	var d events.SessionEnd
	require.NoError(t, json.Unmarshal(b, &d), "%s", b)
	return d
}

// sessFamily returns the events of evs whose type is in the session
// family.
func sessFamily(evs []events.Event) []events.Event {
	var out []events.Event
	for _, ev := range evs {
		if strings.HasPrefix(string(ev.Type), "session.") {
			out = append(out, ev)
		}
	}
	return out
}

// TestSessionsEvents is R-SE18, the proof TestWebhooks/EveryKindPublished's list of
// kinds proved elsewhere names for session.started and session.ended.
// Three file targets: ses with events ["session.*"], none with no events
// list, all with ["*"]. On cam (play_auth), with a token whose id is
// EVID, an RTMP player and an HLS player start and are stopped, and an
// HTTP-TS player is kicked. ses has a session.started and a session.ended
// for each, of stream cam, with the reasons left (RTMP), idle (HLS) and
// kicked (HTTP-TS), the token's ID, and the started data's ID in the
// ended; no line of any file holds the token's text; none and all have
// cam's stream.started and no session event.
func TestSessionsEvents(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ses, none, all := filepath.Join(root, "ses.jsonl"), filepath.Join(root, "none.jsonl"), filepath.Join(root, "all.jsonl")
	m := sessServer(t, sessOpt{sessions: sessSecrets(), hooks: hookHooks(root,
		sessFileTarget("ses", ses, `["session.*"]`), sessFileTarget("none", none, ""), sessFileTarget("all", all, `["*"]`))})
	sessReady(t, m, sessCam(t, "cam", true))
	tok := sessSign(t, sessSecret, token.Play, "cam", time.Now().Add(time.Hour), "EVID")
	cs := map[sessions.Output]*sessClient{}
	for _, r := range []sessRow{sessRTMP, sessHLS, sessHTTPTS} {
		cs[r.out] = sessOpen(t, m, r, tok, sessUA(r, "events"))
		cs[r.out].started(t)
	}
	recs := sessWait(t, m, "?stream=cam", 3, serverWait)
	cs[sessions.RTMP].end()
	cs[sessions.HLS].end()
	sessKick(t, m, sessOf(recs, sessions.HTTPTS, "")[0].ID)

	want := map[sessions.Output]string{sessions.RTMP: "left", sessions.HLS: sessions.Idle, sessions.HTTPTS: sessions.Kicked}
	var evs []events.Event
	pollUntil(t, serverWait+sessIdle, func() bool {
		evs, _ = fileEvents(ses)
		return len(evs) >= 2*len(want)
	}, "ses holds the six session events: %d", &evs)
	require.Len(t, evs, 2*len(want), "ses holds the session events alone")
	started := map[string]events.Event{}
	for _, ev := range evs {
		assert.Equal(t, "cam", ev.Stream, "%s's stream", ev.Type)
		switch ev.Type {
		case events.SessionStarted.Type():
			d := endOf(t, ev).Session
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
		d := endOf(t, ev)
		_, ok := started[d.ID]
		assert.True(t, ok, "the ended session %s had its session.started", d.ID)
		assert.Equal(t, "EVID", d.TokenID, "the token's ID")
		assert.True(t, d.Authorized)
		got[sessions.Output(d.Output)] = d.Reason
	}
	assert.Equal(t, want, got, "the reasons of the ends")
	for _, f := range []string{none, all} {
		var fe []events.Event
		pollUntil(t, serverWait, func() bool {
			fe, _ = fileEvents(f)
			return slices.ContainsFunc(fe, func(ev events.Event) bool {
				return ev.Type == events.StreamStarted.Type() && ev.Stream == "cam"
			})
		}, "%s has cam's stream.started", filepath.Base(f))
		assert.Empty(t, sessFamily(fe), "%s has no session event", filepath.Base(f))
	}
	for _, f := range []string{ses, none, all} {
		b, err := os.ReadFile(f)
		require.NoError(t, e2ePathless(err))
		assert.NotContains(t, string(b), tok, "%s holds the token", filepath.Base(f))
		assert.NotContains(t, string(b), sessSig(tok), "%s holds the token's signature", filepath.Base(f))
	}
}

// TestSessionsEventFlood is R3-2. Two file targets: all, with no filter, and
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
func TestSessionsEventFlood(t *testing.T) {
	const floodEvery = 300 * time.Microsecond
	t.Parallel()
	const flood = 5000
	root := t.TempDir()
	all, ses := filepath.Join(root, "all.jsonl"), filepath.Join(root, "ses.jsonl")
	m := sessServer(t, sessOpt{sessions: sessSecrets(), hooks: hookHooks(root,
		sessFileTarget("all", all, ""), sessFileTarget("ses", ses, `["session.*"]`))})
	port := freeUDPPort(t)
	fo := spec.Stream{Name: "fo", Inputs: []spec.Input{{URL: "udp://127.0.0.1:" + strconv.Itoa(port)}}, Outputs: &spec.Outputs{HLS: true}}
	hookCreate(t, m, fo)
	waitBound(t, port)
	stop := sendLoop(t, port, fixtureBytes(t, "h264_aac.ts"))
	m.running(t, "fo")
	fo.Inputs = append(fo.Inputs, spec.Input{URL: fixtureSource(t)})
	code, applied := m.put(t, fo)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "live", applied)
	sessListed(t, m, "fo")
	require.Equal(t, 0, m.status(t, "fo").ActiveInput)

	switched := func() bool {
		evs, _ := fileEvents(all)
		return slices.ContainsFunc(evs, func(ev events.Event) bool {
			return ev.Type == events.InputSwitched.Type() && ev.Stream == "fo"
		})
	}
	tr := &http.Transport{MaxIdleConnsPerHost: 64}
	t.Cleanup(tr.CloseIdleConnections)
	hc := &http.Client{Transport: tr, Timeout: time.Minute}
	u := m.url(stream.OutHLS, "fo")
	stop()
	sleepUntil(time.Now().Add(3 * time.Second))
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
				sleepUntil(begin.Add(time.Duration(i) * floodEvery))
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

	evs, ok := fileEvents(all)
	require.True(t, ok)
	assert.Empty(t, sessFamily(evs), "all has no session event")
	suppressed := m.metric(t, "openstreamer_sessions_events_suppressed_total")
	var started int
	pollUntil(t, serverWait, func() bool {
		sevs, _ := fileEvents(ses)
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
	assert.Zero(t, hookStatus(t, m, "all").Dropped, "all dropped nothing")
	assert.Zero(t, hookStatus(t, m, "ses").Dropped, "ses dropped nothing")
	t.Logf("ses: %d session.started, %v suppressed", started, suppressed)
}

// sessProxy is an HTTP front of the media listener, with
// httputil.ReverseProxy, that sets every request's X-Forwarded-For to xff.
func sessProxy(t *testing.T, m *harness, xff string) string {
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

// TestSessionsProxy is R-SE19: trusted_proxies ["127.0.0.0/8"]; two HLS players
// of the test's own play through two httputil.ReverseProxy fronts, one
// setting X-Forwarded-For to 203.0.113.7 and the other to 198.51.100.9:
// two records with those remotes; kicking the first ends its player (its
// next request is 403) and leaves the second playing.
func TestSessionsProxy(t *testing.T) {
	t.Parallel()
	m := sessServer(t, sessOpt{sessions: sessSecrets(`trusted_proxies: ["127.0.0.0/8"]`)})
	sessReady(t, m, sessCam(t, "cam", false))
	addrs := []string{"203.0.113.7", "198.51.100.9"}
	ua := sessUA(sessHLS, "proxied")
	cs := make([]*sessClient, 0, len(addrs))
	for _, a := range addrs {
		c := openURL(t, m, sessHLS, sessProxy(t, m, a)+"/live/cam/hls/index.m3u8", ua)
		c.started(t)
		cs = append(cs, c)
	}
	recs := sessWait(t, m, "?stream=cam", 2, serverWait)
	byRemote := map[string]sessions.Record{}
	for _, r := range recs {
		byRemote[r.Remote] = r
	}
	require.ElementsMatch(t, addrs, slices.Collect(maps.Keys(byRemote)), "the records' remotes are X-Forwarded-For's")
	sessKick(t, m, byRemote[addrs[0]].ID)
	require.True(t, cs[0].endedBy(sessExit), "the kicked player is refused")
	assert.EqualError(t, cs[0].result(), "e2e: 403")
	n := cs[1].n.Load()
	pollUntil(t, serverWait, func() bool { return cs[1].n.Load() > n }, "the other player plays on")
	assert.Nil(t, cs[1].result())
	got := sessList(t, m, "?stream=cam")
	require.Len(t, got, 1)
	assert.Equal(t, byRemote[addrs[1]].ID, got[0].ID, "the other session stays")
}

// seenOf reports whether the poller saw a record of output out that holds
// a verified token.
func (w *sessSeen) seenOf(out sessions.Output) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, r := range w.recs {
		if r.Output == out && r.Authorized {
			return true
		}
	}
	return false
}

// TestSessionsPeers plays cam, which has play_auth, with a token, with the rows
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
//     gone on, which TestABRPlayers' limit probe covers.
//
// cam's source is a 180 s clip in the scratch mount: VLC 3 cannot play past
// an fMP4 discontinuity (TestVLCClass). GStreamer's live DASH of this
// server, measured 2026-11-30 with a token and without one: a young window
// of the looped source plays reliably, with a first buffer in about 0.1 s,
// on both 1.28.2 (the host) and 1.24.2 (the CI image). Measured on 1.28.2
// only: a window a few segments in (first segment 3) still played, past
// about 8 evicted segments no buffer came in 12 s, and the 180 s clip's
// young window was slow and unreliable (1 of 2), so the DASH row plays the
// looped source.
func TestSessionsPeers(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	src := scratchURL(t, loopClip(t, ffmpeg, "h264_aac.ts", 30, 0))
	m := sessServer(t, sessOpt{sessions: sessSecrets()})
	sp := sessCam(t, "cam", true)
	sp.Inputs = []spec.Input{{URL: src}}
	hookCreate(t, m, sp)
	m.running(t, "cam")
	// A window of five segments, as TestVLCClass waits for.
	listedN(t, m, "cam", 5)
	tok := sessGood(t)
	loopTok := sessSign(t, sessSecret, token.Play, "loop", time.Now().Add(time.Hour), "")
	// playingOf watches the records of a stream's output while a peer
	// plays; the func it returns requires one that holds the token.
	playingOf := func(t *testing.T, name string, out sessions.Output) func() {
		t.Helper()
		w := sessWatch(t, m, "?stream="+name+"&output="+string(out))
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
			r       sessRow
			modules []string
			tol     bool
		}{
			{"hls-ts", sessHLS, []string{"adaptive", "ts", "avcodec"}, true},
			{"dash", sessDASH, []string{"adaptive", "mp4", "avcodec"}, true},
			{"rtmp", sessRTMP, []string{"avio", "avcodec"}, false},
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
			gstPlays(t, gst, hlsPipeline(sessHLS.url(m, "cam", tok)))
			check()
		})
		t.Run("rtsp", func(t *testing.T) {
			gst := testpeer.GStreamer(t, rtspElements...)
			check := playing(t, sessions.RTSP)
			gstPlays(t, gst, rtspPipeline(sessRTSP.url(m, "cam", tok)))
			check()
		})
		t.Run("rtmp", func(t *testing.T) {
			gst := testpeer.GStreamer(t, "rtmp2src", "flvdemux", "h264parse", "aacparse", "avdec_h264", "avdec_aac", "queue", "fakesink")
			check := playing(t, sessions.RTMP)
			gstPlays(t, gst, []string{
				"rtmp2src", "location=" + sessRTMP.url(m, "cam", tok),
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
			hookCreate(t, m, sessCam(t, "loop", true))
			m.running(t, "loop")
			listedN(t, m, "loop", 4)
			p, _ := m.srv.Manager().Packager(stream.OutDASH, "loop")
			require.Zero(t, p.Snapshot().Segments[0].Seq, "loop's window has not slid yet")
			u := sessDASH.url(m, "loop", loopTok)
			check := playingOf(t, "loop", sessions.DASH)
			gstPlays(t, gst, hlsPipeline(u))
			check()
		})
	})
}

// BenchmarkSessionsSegmentRequest is the media handler end to end over
// loopback HTTP: a GET of a 1 MiB segment, answered as live.Handler
// answers a file (Content-Type, Content-Length, the body), bare and behind
// sessions.Service.HTTP for a viewer whose session is open, without and
// with play_auth (a token on every request).
func BenchmarkSessionsSegmentRequest(b *testing.B) {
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
			svc.Configure(sessions.Settings{Secret: []byte(sessSecret), IdleTimeout: time.Hour})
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
				tok, err := token.Sign([]byte(sessSecret), token.Claims{Action: token.Play, Stream: "cam", Expires: time.Now().Add(time.Hour)})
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
