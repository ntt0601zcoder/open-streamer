package sessions

import (
	"log/slog"
	"math"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

// Output names the output a session plays.
type Output string

// The outputs.
const (
	HLS    Output = "hls"
	DASH   Output = "dash"
	HTTPTS Output = "httpts"
	RTMP   Output = "rtmp"
	RTSP   Output = "rtsp"
	SRT    Output = "srt"
)

// Outputs lists every Output, in the order metrics and statuses use.
var Outputs = []Output{HLS, DASH, HTTPTS, RTMP, RTSP, SRT}

// numOutputs is len(Outputs).
const numOutputs = 6

// index is o's place in Outputs, or -1 for an unknown output.
func (o Output) index() int {
	switch o {
	case HLS:
		return 0
	case DASH:
		return 1
	case HTTPTS:
		return 2
	case RTMP:
		return 3
	case RTSP:
		return 4
	case SRT:
		return 5
	}
	return -1
}

// The directions of a session (R-TP15): a viewer plays, a publisher
// publishes.
const (
	DirPlay    = "play"
	DirPublish = "publish"
)

// publishOutputs are the protocols a publisher arrives on, in the order of
// the publish series.
var publishOutputs = [...]Output{RTMP, RTSP, SRT}

// numPublish is len(publishOutputs).
const numPublish = len(publishOutputs)

// publishIndex is o's place in publishOutputs, or -1.
func publishIndex(o Output) int {
	switch o {
	case RTMP:
		return 0
	case RTSP:
		return 1
	case SRT:
		return 2
	case HLS, DASH, HTTPTS:
		return -1
	}
	return -1
}

// The reasons the service ends a session with (R-SE11), and the bounds.
const (
	Kicked       = "kicked"
	TokenExpired = "token_expired"
	Auth         = "auth"
	RevokePolicy = "policy" // the stream's playback policy no longer admits a connection session
	// ListenerClosed ends the connection sessions of a listener that an
	// edit of the config closed or replaced (CloseListener).
	ListenerClosed = "listener_closed"
	Idle           = "idle"

	KickHold    = 60 * time.Second
	MaxSessions = 100_000
	MaxHolds    = 4096
)

// The reasons of an end no revoke made.
const (
	shutdown = "shutdown" // Run's end
	closed   = "closed"   // CloseWith("")
)

// revokeReasons are the reasons a revoke is counted under, in the order
// of openstreamer_sessions_revoked_total's series.
var revokeReasons = [...]string{Kicked, TokenExpired, Auth, RevokePolicy, ListenerClosed}

// revokeIndex is reason's place in revokeReasons, or -1.
func revokeIndex(reason string) int {
	for i, r := range revokeReasons {
		if r == reason {
			return i
		}
	}
	return -1
}

// Grant is an admitted play or publish request. It holds no token text;
// its String is "sessions.Grant(<stream>, <output>)".
type Grant struct {
	Stream, Served string
	Output         Output
	Timeshift      bool           // a /dvr/ request (R-SE20)
	Remote         netip.AddrPort // the port is 0 for an inferred session and for an address from X-Forwarded-For
	Secure         bool
	Authorized     bool // a server token verified, whether or not the stream requires one (R-SE4); a policy token never sets it
	TokenID        string
	Expires        time.Time // the verified token's expiry, a server's or a policy's; zero: no verified token
	Publish        bool      // a publisher's, from AuthorizePublish: Output is its protocol

	gen       uint64  // the secret generation the token verified under
	tag       tag     // the token tag; zero without a verified token
	hold      holdKey // the hold key; zero means Open makes it
	required  bool    // a publisher's route needs a token (R-TP9)
	polTok    bool    // a token of the stream's playback policy verified (and no server token did)
	pol       string  // the stream's playback_policy at admission; "" none
	polGen    uint64  // the generation of the policy set that admitted it
	polSecret uint64  // with polTok: the policy secret's tag (policy.Set.SecretTag)
}

// direction is DirPublish for a publisher's grant, else DirPlay.
func (g Grant) direction() string {
	if g.Publish {
		return DirPublish
	}
	return DirPlay
}

// String returns "sessions.Grant(<stream>, <output>)".
func (g Grant) String() string { return "sessions.Grant(" + g.Stream + ", " + string(g.Output) + ")" }

// GoString is String, so %#v prints nothing more.
func (g Grant) GoString() string { return g.String() }

// LogValue is String, so slog prints nothing more.
func (g Grant) LogValue() slog.Value { return slog.StringValue(g.String()) }

// Detail is what only the output knows.
type Detail struct {
	Transport string // rtsp: "tcp" or "udp"
	SRTP      bool
}

// Record is a session as the API shows it (R-SE12, R-TP15).
type Record struct {
	ID             string     `json:"id"`
	Direction      string     `json:"direction"` // DirPlay or DirPublish
	Stream         string     `json:"stream"`
	Served         string     `json:"served"`
	Output         Output     `json:"output"` // a publisher's: the protocol it arrived on
	Remote         string     `json:"remote"`
	Country        string     `json:"country,omitempty"` // of Remote when the session started, ISO 3166-1 alpha-2; "" unknown
	Secure         bool       `json:"secure"`
	Transport      string     `json:"transport,omitempty"`
	SRTP           bool       `json:"srtp,omitempty"`
	Inferred       bool       `json:"inferred,omitempty"`
	Timeshift      bool       `json:"timeshift,omitempty"`
	Authorized     bool       `json:"authorized"`           // a server or a policy token verified
	TokenKind      string     `json:"token_kind,omitempty"` // "server" or "policy"; "" without a verified token
	TokenID        string     `json:"token_id,omitempty"`   // a server token's
	TokenExpiresAt *time.Time `json:"token_expires_at,omitempty"`
	StartedAt      time.Time  `json:"started_at"`
	LastSeenAt     time.Time  `json:"last_seen_at"`
	Bytes          uint64     `json:"bytes"`
}

// Session is one play or publish session. Its methods are safe from any
// goroutine, and every method of a nil *Session is a no-op.
type Session struct {
	// What the sweep reads of every session comes first, so a sweep of
	// 100 000 sessions misses the cache once per session, not once per
	// field.
	pending  bool // guarded by sh.mu; placed, not yet promoted: every reader but inferredOf and pairOf skips it
	inferred bool
	publish  bool         // g.Publish: no play counts, no served state, the publish verdict
	required bool         // g.required
	authed   bool         // g.Authorized
	polTok   bool         // g.polTok
	seen     atomic.Int64 // unix nanoseconds of the coarse clock
	expires  int64        // g.Expires in unix nanoseconds (plus policy.Skew with polTok); 0 for none
	gen      uint64       // g.gen
	served   *servedState // nil for a publisher
	ended    atomic.Bool  // the first of a revoke, a close, the idle reap and the shutdown pass sets it
	// The policy set's generation and the policy code the session was
	// last judged by: set by newSession, then read and written by the
	// sweep alone, under sweepMu.
	polGen    uint64
	pol       string
	polSecret uint64 // g.polSecret

	svc     *Service
	sh      *shard
	clock   *atomic.Int64
	id      string
	g       Grant
	d       Detail
	kick    func()
	key     httpKey // inferred only
	out     int     // g.Output's index in Outputs
	pout    int     // a publisher's index in publishOutputs
	st      *streamState
	counts  *outCounts // &st.counts
	started time.Time

	bytes   atomic.Uint64
	revoked atomic.Pointer[string]

	// Guarded by sh.mu.
	counted  bool    // in the counts
	deferred *string // the reason of a CloseWith that came while pending

	announced bool   // its session.started was published; written before the promotion
	country   string // the country of its address; "" unknown; written before the promotion
}

// expiryNanos is t in unix nanoseconds for the sweep: 0 for the zero
// time, at least 1 otherwise, and the largest int64 past what it holds.
func expiryNanos(t time.Time) int64 {
	switch {
	case t.IsZero():
		return 0
	case t.After(maxNanosTime):
		return math.MaxInt64
	case t.UnixNano() < 1:
		return 1
	}
	return t.UnixNano()
}

// maxNanosTime is the last time UnixNano holds.
var maxNanosTime = time.Unix(0, math.MaxInt64)

// Add counts n bytes written and marks the session seen: two atomic
// operations.
func (x *Session) Add(n int) {
	if x == nil {
		return
	}
	x.bytes.Add(uint64(n))
	x.seen.Store(x.clock.Load())
}

// Revoked returns why the service ended the session ("" when it did not).
func (x *Session) Revoked() string {
	if x == nil {
		return ""
	}
	if r := x.revoked.Load(); r != nil {
		return *r
	}
	return ""
}

// ID returns the session's ID, 32 hex digits.
func (x *Session) ID() string {
	if x == nil {
		return ""
	}
	return x.id
}

// Close is CloseWith("").
func (x *Session) Close() { x.CloseWith("") }

// CloseWith ends the record with the output's own end reason ("" reads
// "closed"), which session.ended carries unless the service revoked the
// session first. It is idempotent, and safe beside a kick.
func (x *Session) CloseWith(reason string) {
	if x == nil || !x.ended.CompareAndSwap(false, true) {
		return
	}
	if reason == "" {
		reason = closed
	}
	x.sh.mu.Lock()
	if x.pending {
		// An inferred session handed to a concurrent first request: its
		// opener removes it when it promotes it.
		x.deferred = &reason
		x.sh.mu.Unlock()
		return
	}
	x.svc.removeLocked(x)
	x.sh.mu.Unlock()
	x.svc.finish(x, reason, false)
}

// The values of Record.TokenKind.
const (
	tokenServer = "server"
	tokenPolicy = "policy"
)

// authorized reports whether a server or a policy token verified: what a
// record and the session's events show as authorized.
func (x *Session) authorized() bool { return x.authed || x.polTok }

// tokenKind is Record.TokenKind.
func (x *Session) tokenKind() string {
	switch {
	case x.authed:
		return tokenServer
	case x.polTok:
		return tokenPolicy
	}
	return ""
}

// remote is the record's remote address: ip:port, or the IP alone when the
// port is 0 or the session is inferred.
func (x *Session) remote() string {
	a := x.g.Remote.Addr()
	if !a.IsValid() {
		return ""
	}
	a = a.Unmap()
	if x.inferred || x.g.Remote.Port() == 0 {
		return a.String()
	}
	return netip.AddrPortFrom(a, x.g.Remote.Port()).String()
}

// record returns the session as the API shows it.
func (x *Session) record() Record {
	r := Record{
		ID:         x.id,
		Direction:  x.g.direction(),
		Stream:     x.g.Stream,
		Served:     x.g.Served,
		Output:     x.g.Output,
		Remote:     x.remote(),
		Country:    x.country,
		Secure:     x.g.Secure,
		Transport:  x.d.Transport,
		SRTP:       x.d.SRTP,
		Inferred:   x.inferred,
		Timeshift:  x.g.Timeshift,
		Authorized: x.authorized(),
		TokenKind:  x.tokenKind(),
		TokenID:    x.g.TokenID,
		StartedAt:  x.started,
		LastSeenAt: time.Unix(0, x.seen.Load()).In(x.started.Location()),
		Bytes:      x.bytes.Load(),
	}
	if !x.g.Expires.IsZero() {
		at := x.g.Expires
		r.TokenExpiresAt = &at
	}
	return r
}

// data returns the session as its events carry it.
func (x *Session) data() events.Session {
	return events.Session{
		ID:             x.id,
		Direction:      x.g.direction(),
		Served:         x.g.Served,
		Output:         string(x.g.Output),
		Remote:         x.remote(),
		Country:        x.country,
		Secure:         x.g.Secure,
		Transport:      x.d.Transport,
		SRTP:           x.d.SRTP,
		Inferred:       x.inferred,
		Timeshift:      x.g.Timeshift,
		Authorized:     x.authorized(),
		TokenID:        x.g.TokenID,
		TokenExpiresAt: x.g.Expires,
		StartedAt:      x.started,
	}
}
