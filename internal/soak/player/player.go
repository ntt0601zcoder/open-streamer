package player

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

const (
	defaultEvery   = 10 * time.Second
	maxReadTimeout = 15 * time.Second
	// retryAfter is the wait before a connection that follows an error. It
	// does not grow: the recovery bounds measure how soon the players play.
	retryAfter = time.Second
	// mintAgain is the longest wait after a token that could not be minted
	// again; it is a tenth of the life of a short-lived one.
	mintAgain = 5 * time.Second
	// replaySettled is how long after the first media of a session that
	// follows a silence media must still come to count. What a server holds
	// of a stream it sends within moments.
	replaySettled = 2 * time.Second
	// maxBody bounds a playlist, a manifest or a segment.
	maxBody = 64 << 20
)

// Target is one output to play.
type Target struct {
	Row string
	// URL is where the output is, without its token. It is never recorded,
	// and no error of this package that a caller sees quotes it.
	URL string
	// TLS holds the soak's CA, for https, rtmps and rtsps.
	TLS *tls.Config
	// HTTP makes the requests; nil is a plain client. Its transport is
	// cloned, so no two players share a connection.
	HTTP *http.Client
	// UserAgent is every HTTP request's: PlayerAgent(Row) for a long-lived
	// player, which is also what "" means there, and a new ChurnAgent() for
	// each Churn and each held session. Burst sets its own.
	UserAgent string
	// Token mints a play token and says when it expires (the zero time:
	// never); nil when the output asks for none. It is called at each
	// connect, and again at 75 % of a token's life.
	Token func(ctx context.Context) (tok string, expiry time.Time, err error)
	// Every is the period of the reports; 0 means 10 s.
	Every time.Duration
	// ReadTimeout is the longest wait for the next bytes of any read; 0, or
	// more than 15 s, means 15 s.
	ReadTimeout time.Duration
}

// withDefaults fills the zero fields.
func (t Target) withDefaults() Target {
	if t.Every <= 0 {
		t.Every = defaultEvery
	}
	if t.ReadTimeout <= 0 || t.ReadTimeout > maxReadTimeout {
		t.ReadTimeout = maxReadTimeout
	}
	return t
}

// Player is one long-lived player.
type Player interface {
	// Run plays until ctx ends, connecting again whenever the output ends,
	// and then returns nil. It calls report every Target.Every from a ticker
	// of its own, whatever a read is doing, one call at a time. It leaves
	// Progress.Mono at 0: only the caller knows when its process started.
	Run(ctx context.Context, report func(soak.Progress)) error
	// Drop closes the connection now, and the player connects again at
	// once. That is planned: it is no error, and not in Reconnects.
	Drop()
}

// PlayerAgent is the User-Agent of a row's long-lived player. The server
// tells HLS and DASH viewers of one address apart by it, so each row has its
// own session.
//
//nolint:revive // the counterpart of ChurnAgent; Agent alone would not say whose.
func PlayerAgent(row string) string { return "ossoak-player/" + row }

var churnAgents atomic.Uint64

// ChurnAgent returns a User-Agent that this process has not used: one
// inferred session for each window, held session or burst session.
func ChurnAgent() string {
	return "ossoak-churn/" + strconv.FormatUint(churnAgents.Add(1), 10)
}

// playFunc plays one session, until it ends or ctx does. It calls
// s.connected once it has a connection.
type playFunc func(ctx context.Context, s *session) error

// kind is how a protocol is played.
type kind struct {
	play  playFunc
	bits  uint // the width of its times
	polls bool // a session makes many requests, and each may carry another token
}

// kindOf returns the kind of a URL. Its errors never quote the URL.
func kindOf(raw string) (kind, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return kind{}, errors.New("player: new: invalid URL")
	}
	switch u.Scheme {
	case "rtmp", "rtmps":
		return kind{play: playRTMP, bits: 32}, nil
	case "rtsp", "rtsps":
		return kind{play: playRTSP, bits: 32}, nil
	case "srt":
		return kind{play: playSRT, bits: 33}, nil
	case "http", "https":
		switch {
		case strings.HasSuffix(u.Path, ".m3u8"):
			return kind{play: playHLS, bits: 33, polls: true}, nil
		case strings.HasSuffix(u.Path, ".mpd"):
			return kind{play: playDASH, bits: 33, polls: true}, nil
		case strings.HasSuffix(u.Path, ".ts"):
			return kind{play: playHTTPTS, bits: 33}, nil
		}
	}
	return kind{}, errors.New("player: new: no player for this URL")
}

// player runs the sessions of one target, one at a time.
type player struct {
	t    Target
	kind kind
	http *http.Client
	tc   *TimeCheck
	c    counters
	// onConnected, when set, is called when a session has its connection.
	onConnected func()

	mu      sync.Mutex
	cancel  context.CancelCauseFunc // ends the session, or the wait for the next
	dropped bool                    // a Drop since the latest session began
	minted  token                   // minted ahead of the next session

	silent bool // the output fell silent, and nothing new came since; of session's goroutine
}

// New returns the player of a target's URL: .m3u8 is HLS, every variant of a
// master; .mpd DASH; .ts HTTP-TS; and rtmp(s), rtsp(s), over UDP with
// ?transport=udp, and srt.
func New(t Target) (Player, error) { return newPlayer(t) }

func newPlayer(t Target) (*player, error) {
	k, err := kindOf(t.URL)
	if err != nil {
		return nil, err
	}
	t = t.withDefaults()
	if t.UserAgent == "" {
		t.UserAgent = PlayerAgent(t.Row)
	}
	p := &player{t: t, kind: k, http: newHTTPClient(t), tc: NewTimeCheck(k.bits)}
	p.c.setWrapIn(-1)
	return p, nil
}

// agentTransport sends every request with one User-Agent.
type agentTransport struct {
	base  http.RoundTripper
	agent string
}

// RoundTrip sends r with the agent.
func (a agentTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("User-Agent", a.agent)
	return a.base.RoundTrip(r)
}

// CloseIdleConnections closes those of the base, for
// http.Client.CloseIdleConnections.
func (a agentTransport) CloseIdleConnections() {
	if c, ok := a.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// newHTTPClient returns the client of one player: a clone of the target's
// transport, so that it keeps connections of its own and can close them, and
// no overall timeout, which would cut an endless stream.
func newHTTPClient(t Target) *http.Client {
	var c http.Client
	if t.HTTP != nil {
		c = *t.HTTP
	}
	base := c.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	if tr, ok := base.(*http.Transport); ok {
		tr = tr.Clone()
		if t.TLS != nil && (tr.TLSClientConfig == nil || tr.TLSClientConfig.RootCAs == nil) {
			tr.TLSClientConfig = t.TLS.Clone()
		}
		base = tr
	}
	c.Transport, c.Timeout = agentTransport{base: base, agent: t.UserAgent}, 0
	return &c
}

// counters are what a player reports: the read loop writes them and the
// ticker reads them.
type counters struct {
	units, bytes, errors, lost, reconnects, wraps, jumps atomic.Uint64

	wrapIn   atomic.Uint64        // math.Float64bits
	link     atomic.Pointer[link] // the connection; nil: none
	beyond24 atomic.Bool
	err      atomic.Value // string: the category of the latest error
	failing  atomic.Bool  // an error, and no connection since
}

// link is what a report tells of the connection itself. It is one value, so
// that no report mixes two connections.
type link struct {
	since   time.Time
	packets func() uint64 // Progress.Packets; nil for a protocol that has none
}

func (c *counters) setWrapIn(s float64) { c.wrapIn.Store(math.Float64bits(s)) }

// progress is the report of now. Err is the category of the latest error in
// the first report after it, and until there is a connection again; else it
// is "".
func (p *player) progress(now time.Time, reported *uint64) soak.Progress {
	c := &p.c
	out := soak.Progress{
		At: now, Row: p.t.Row,
		Units: c.units.Load(), Bytes: c.bytes.Load(), Errors: c.errors.Load(), Lost: c.lost.Load(),
		Reconnects: c.reconnects.Load(), Wraps: c.wraps.Load(), Jumps: c.jumps.Load(),
		WrapIn: math.Float64frombits(c.wrapIn.Load()), Beyond24: c.beyond24.Load(),
	}
	if l := c.link.Load(); l != nil {
		out.Connected = true
		out.SessionAge = max(0, now.Sub(l.since).Seconds())
		if l.packets != nil {
			out.Packets = l.packets()
		}
	}
	if c.failing.Load() || out.Errors > *reported {
		out.Err, _ = c.err.Load().(string)
	}
	*reported = out.Errors
	return out
}

// Run implements Player.
func (p *player) Run(ctx context.Context, report func(soak.Progress)) error {
	var reports sync.WaitGroup
	defer reports.Wait()
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	reports.Go(func() {
		tick := time.NewTicker(p.t.Every)
		defer tick.Stop()
		var reported uint64
		for {
			select {
			case <-rctx.Done():
				return
			case now := <-tick.C:
				report(p.progress(now, &reported))
			}
		}
	})
	failed := false // the session before ended by an error, after a connection
	ever := false
	for ctx.Err() == nil {
		err := p.session(ctx, func() {
			if failed {
				p.c.reconnects.Add(1)
			}
			failed, ever = false, true
			p.c.failing.Store(false)
		})
		if ctx.Err() != nil || planned(err) {
			continue
		}
		failed = ever
		p.c.err.Store(Category(err))
		p.c.failing.Store(true)
		p.c.errors.Add(1)
		p.pause(ctx, retryAfter)
	}
	return nil
}

// planned reports whether a session ended by the player's own doing.
func planned(err error) bool { return errors.Is(err, errDropped) || errors.Is(err, errReminted) }

// Drop implements Player.
func (p *player) Drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dropped = true
	if p.cancel != nil {
		p.cancel(errDropped)
	}
}

// cancellable returns a context that Drop ends: that of a new session, which
// a Drop before it does not concern, or that of the wait after one.
func (p *player) cancellable(ctx context.Context, session bool) (context.Context, context.CancelCauseFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cancel, p.dropped = cancel, p.dropped && !session
	if p.dropped {
		cancel(errDropped)
	}
	return ctx, cancel
}

// pause waits d; a Drop ends the wait, also one that came while the session
// before it was ending.
func (p *player) pause(ctx context.Context, d time.Duration) {
	ctx, cancel := p.cancellable(ctx, false)
	defer cancel(nil)
	sleep(ctx, d)
}

// sleep waits d or until ctx ends.
func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// session plays one connection and returns why it ended, never nil.
func (p *player) session(ctx context.Context, connected func()) error {
	ctx, cancel := p.cancellable(ctx, true)
	var minter sync.WaitGroup
	defer minter.Wait()
	defer cancel(errOver)
	defer p.http.CloseIdleConnections()
	defer func() {
		p.c.link.Store(nil)
		p.c.setWrapIn(-1)
	}()

	g, err := p.address(ctx)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return err
	}
	p.tc.Start()
	p.c.beyond24.Store(false)
	s := &session{t: p.t, http: p.http, tc: p.tc, c: &p.c, asked: g.tok}
	s.grant.Store(g)
	minter.Go(func() { p.mintAhead(ctx, cancel, s) })
	s.watch = time.AfterFunc(p.t.ReadTimeout, func() { cancel(errStalled) })
	s.watch.Stop()
	defer s.watch.Stop()
	s.silent = p.silent
	s.onConnected = func() {
		connected()
		if p.onConnected != nil {
			p.onConnected()
		}
	}
	err = p.kind.play(ctx, s)
	if cause := context.Cause(ctx); cause != nil {
		err = cause // why the connection was closed, not how that showed
	}
	p.silent = s.silent || p.c.link.Load() != nil && Category(err) == "timeout"
	if err == nil {
		err = io.EOF
	}
	return s.asked.refused(err)
}

// session is one connection of a player, and what a protocol's loop tells
// the reports.
type session struct {
	t           Target
	grant       atomic.Pointer[grant] // the latest; mintAhead changes it
	asked       token                 // of the last address, which a refusal is about
	http        *http.Client
	tc          *TimeCheck
	c           *counters
	onConnected func()
	// watch ends a session that reads nothing for ReadTimeout. It runs from
	// the first alive on: the loops of one long read use it, and those that
	// make many requests bound each one instead.
	watch  *time.Timer
	tracks int
	body   bytes.Buffer
	// silent: the output fell silent before this session, so what comes at
	// first may be media that a session before it was sent. since is when the
	// first of it came.
	silent bool
	since  time.Time
}

// address is the target's, with the token to ask with from now on. Only the
// protocol's loop calls it.
func (s *session) address() string {
	g := s.grant.Load()
	s.asked = g.tok
	return g.address
}

// connected says that the output answered.
func (s *session) connected() { s.connectedWith(nil) }

// connectedWith is connected for a connection that counts its data packets.
// The reports call packets, from another goroutine than the read loop's.
func (s *session) connectedWith(packets func() uint64) {
	// Round drops the monotonic reading, which stands still while the host
	// sleeps: the age of a session is in wall time.
	s.c.link.Store(&link{since: time.Now().Round(0), packets: packets})
	s.onConnected()
}

// alive starts the read timeout again.
func (s *session) alive() { s.watch.Reset(s.t.ReadTimeout) }

// unit counts one unit of media. A server gives a player that connects what
// it still holds of the stream, so a player of a stream whose source is gone
// is sent the same media each time that it connects again. That is no
// progress: after a silence the units count from replaySettled on, when media
// still comes.
func (s *session) unit() {
	if s.silent {
		now := time.Now()
		if s.since.IsZero() {
			s.since = now
		}
		if now.Sub(s.since) < replaySettled {
			return
		}
		s.silent = false
	}
	s.c.units.Add(1)
}

// track returns a new track of the time check; the first is track 0.
func (s *session) track() int {
	s.tracks++
	return s.tracks - 1
}

// times publishes the time check's counts.
func (s *session) times() {
	s.c.wraps.Store(s.tc.Wraps())
	s.c.jumps.Store(s.tc.Jumps())
	s.c.setWrapIn(s.tc.WrapIn())
}

// get fetches one playlist, manifest or segment within ReadTimeout. The body
// is valid until the next get.
func (s *session) get(ctx context.Context, address string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.t.ReadTimeout)
	defer cancel()
	resp, err := s.open(ctx, address)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	s.body.Reset()
	n, err := s.body.ReadFrom(io.LimitReader(resp.Body, maxBody+1))
	s.c.bytes.Add(uint64(n))
	if err != nil {
		return nil, fmt.Errorf("player: read: %w", err)
	}
	if n > maxBody {
		return nil, fmt.Errorf("%w: a body above %d bytes", errProtocol, maxBody)
	}
	return s.body.Bytes(), nil
}

// open sends one GET, which must answer 200. The caller closes the body.
func (s *session) open(ctx context.Context, address string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: an invalid URL", errProtocol)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("player: get: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, &statusError{code: resp.StatusCode}
	}
	return resp, nil
}

// resolve resolves the reference of a playlist or a manifest.
func resolve(base, ref string) (string, error) {
	b, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("%w: an invalid URL", errProtocol)
	}
	u, err := b.Parse(ref)
	if err != nil {
		return "", fmt.Errorf("%w: an invalid reference", errProtocol)
	}
	return u.String(), nil
}
