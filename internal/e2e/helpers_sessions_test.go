package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
)

// Play and publish sessions: listing, kicking, signing and the session
// client.

const (
	// sessSecret is the token secret of the scenarios' servers, sessSecret2
	// the one TestSessionsLiveEdit replaces it with, and sessForeign one no
	// server has: a token signed with it is invalid.
	sessSecret = "m64-play-secret-0123456789"
	// sessRefusal is the deadline of an ffmpeg run that is to be refused:
	// the server's counters judge it, and the run is killed by then.
	sessRefusal = 10 * time.Second
	idleSec     = "5"
)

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

// srtPatient is the SRT URL u, which has a query, with 2 s of latency for
// ffmpeg, which takes microseconds. With the default a receiver that a
// loaded machine leaves waiting for a second loses what it was sent then,
// and the server ends it as stalled.
func srtPatient(u string) string { return u + "&latency=2000000" }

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

// sessKick is DELETE /api/v1/sessions/{id} as the editor, which must be
// answered 204.
func sessKick(t *testing.T, m *harness, id string) {
	t.Helper()
	r := m.do(t, http.MethodDelete, "/api/v1/sessions/"+id, nil)
	require.Equal(t, http.StatusNoContent, r.code, "DELETE session: %s", e2eShow(r.body))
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

// sessRow is one way to play: an output, and for RTSP its transport.
type sessRow struct {
	name      string
	out       sessions.Output
	transport string // rtsp: "tcp" or "udp"
}

// sessHLS is the HLS row; its sessions are inferred. The other rows are
// declared with the sessions tests.
var sessHLS = sessRow{"hls", sessions.HLS, ""}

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

// openURL is sessOpen of the URL u of the row (one through a proxy, say).
// The HTTP players send ua, when not "", as their User-Agent.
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
		if ua != "" {
			req.Header.Set("User-Agent", ua)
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

// sessFileTarget is a file target entry with an events filter ("" for
// none).
func sessFileTarget(name, file, filter string) string {
	s := "    - name: " + name + "\n      file: " + strconv.Quote(file) + "\n"
	if filter != "" {
		s += "      events: " + filter + "\n"
	}
	return s
}
