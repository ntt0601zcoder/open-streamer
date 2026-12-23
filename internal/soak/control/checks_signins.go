package control

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/internal/soak"
)

const (
	// The server's limits of a sign-in, internal/auth's SignInIdle and
	// SignInLife, and what is left around them for the requests themselves.
	checkSignInIdle   = 12 * time.Hour
	checkSignInLife   = 7 * 24 * time.Hour
	checkSignInMargin = time.Minute

	checkSignInsSave = time.Minute // the file is written this often
	checkSignInsFile = "sign-ins.json"
	checkSignInsMax  = 64 << 10

	checkSignInPath = "/api/v1/me" // what a token is tried on: every role reads it
)

// checkAge is how long ago something happened in the time that the host was
// awake: at least, and at most.
type checkAge struct{ Least, Most time.Duration }

// checkSignIn is a standing sign-in of the viewer.
type checkSignIn struct {
	Token  string
	Opened time.Time // by the wall clock, in whole seconds
	Server float64   // the start of the server process that opened it
	Life   checkAge  // since it was opened
	Idle   checkAge  // since the last use that was let in, or since it was opened
}

// Which of the two standing sign-ins: the one that every check uses, and the
// one that nothing uses until its idle limit is over.
const (
	checkUsed = iota
	checkIdle
)

// checkSignIns are the two standing sign-ins, and their file.
//
// The server takes both ages of a sign-in from its monotonic clock, which
// stands still while the host sleeps. By the wall clock the checks would ask
// for a refusal after a sleep that the server is right not to give. So the
// ages are counted by this process's own monotonic clock. Across a restart of
// the tool nobody counted: the host was awake for none of that time, or for
// all of it, so the least goes on from its saved value and the most grows by
// the wall time since the write. Both are saved, since a most worked out
// again from the least would forget what an earlier restart left unknown.
type checkSignIns struct {
	clock Clock
	awake func() time.Duration
	guard *soak.Guard
	path  string // "": no file

	mu   sync.Mutex
	at   time.Duration // the awake time that the ages are counted up to
	list [2]*checkSignIn
}

// checkSignInsDoc is the file.
type checkSignInsDoc struct {
	Written    time.Time
	Used, Idle *checkSignIn
}

// newCheckSignIns returns the sign-ins that the file in dir holds. The guard
// is told of them first.
func newCheckSignIns(clock Clock, awake func() time.Duration, guard *soak.Guard, dir string) *checkSignIns {
	if awake == nil {
		// The difference of two times of the host's clock is monotonic.
		start := clock.Now()
		awake = func() time.Duration { return clock.Now().Sub(start) }
	}
	s := &checkSignIns{clock: clock, awake: awake, guard: guard, at: awake()}
	if dir != "" {
		s.path = filepath.Join(dir, checkSignInsFile)
		s.load()
	}
	return s
}

// load reads the file. One that is absent, that others may read or that is
// not the soak's holds no sign-in: new ones are opened.
func (s *checkSignIns) load() {
	f, err := os.Open(s.path)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	var doc checkSignInsDoc
	if info, err := f.Stat(); err != nil || info.Mode() != 0o600 { // a regular file, too
		return
	}
	if json.NewDecoder(io.LimitReader(f, checkSignInsMax)).Decode(&doc) != nil {
		return
	}
	away := max(s.clock.Now().Round(0).Sub(doc.Written), 0)
	for i, in := range []*checkSignIn{doc.Used, doc.Idle} {
		if in == nil || in.Token == "" {
			continue
		}
		in.Life.Most += away
		in.Idle.Most += away
		s.tell(in.Token)
		s.list[i] = in
	}
}

// tell gives a token to the guard. The guard forgets it by the wall clock,
// by which a sign-in may live for longer than its limit.
func (s *checkSignIns) tell(token string) {
	if s.guard != nil {
		s.guard.Add(token, s.clock.Now().Add(soak.HeldTokenLife))
	}
}

// count adds the awake time since the last call to every age. The caller
// holds s.mu.
func (s *checkSignIns) count() {
	now := s.awake()
	d := max(now-s.at, 0)
	s.at = now
	for _, in := range s.list {
		if in != nil {
			for _, age := range []*checkAge{&in.Life, &in.Idle} {
				age.Least += d
				age.Most += d
			}
		}
	}
}

// get returns a sign-in with its ages of now; false when there is none.
func (s *checkSignIns) get(which int) (checkSignIn, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count()
	if s.list[which] == nil {
		return checkSignIn{}, false
	}
	return *s.list[which], true
}

// set replaces a sign-in, whose ages are of now; nil for none. The file is
// written at once: a token that it lacks would stay in the server.
func (s *checkSignIns) set(which int, in *checkSignIn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count()
	s.list[which] = in
	s.write()
}

// used says that the sign-in in use was let in, by a request that took that
// long. With no answer nobody knows whether the server counted the use, so
// only the least starts again.
func (s *checkSignIns) used(took time.Duration, answered bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count()
	in := s.list[checkUsed]
	in.Idle.Least = 0
	if answered {
		in.Idle.Most = took
	}
	s.write()
}

// save writes the file with the ages of now.
func (s *checkSignIns) save() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.write()
}

// write replaces the file, whole and with mode 0600. A write that fails
// leaves the one before, whose ages grow by the wall time since: they are
// still right. The caller holds s.mu.
func (s *checkSignIns) write() {
	if s.path == "" {
		return
	}
	written := s.clock.Now().Round(0).UTC() // before the count: the time between is in the most
	s.count()
	b, err := json.Marshal(checkSignInsDoc{Written: written, Used: s.list[checkUsed], Idle: s.list[checkIdle]})
	if err != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".tmp-*") // mode 0600
	if err != nil {
		return
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), s.path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
}

// keep writes the file once a minute until ctx ends, and once more then.
func (s *checkSignIns) keep(ctx context.Context) {
	for s.clock.Sleep(ctx, checkSignInsSave) == nil {
		s.save()
	}
	s.save()
}

// ---- the check ----

// openSignIns opens the standing sign-ins that are missing at the start of
// the run, so that the 7 days of the one in use begin with it.
func (c *Checks) openSignIns(ctx context.Context, row string) {
	_, used := c.signs.get(checkUsed)
	_, idle := c.signs.get(checkIdle)
	if used && idle {
		return
	}
	if _, _, ok := c.await(ctx, c.clock.Now()); !ok {
		return
	}
	series, _ := c.metrics(ctx)
	start, ok := series[checkSeriesStart]
	if !ok {
		return // the next check opens them
	}
	if !used {
		c.signIn(ctx, row, checkUsed, start)
	}
	if !idle {
		c.signIn(ctx, row, checkIdle, start)
	}
}

// signIns checks the standing sign-ins, a token that was never issued, and
// how many sign-ins are live. Without the start of the server's process
// nobody knows whether it still has the standing ones, and they are not
// asked.
func (c *Checks) signIns(ctx context.Context, row string) {
	at := c.clock.Now()
	series, bounded := c.metrics(ctx)
	if start, ok := series[checkSeriesStart]; ok {
		for _, which := range []int{checkUsed, checkIdle} {
			c.standing(ctx, row, which, start)
		}
	}

	unknown := c.clock.Now()
	raw := make([]byte, 32)
	_, _ = rand.Read(raw) // it never fails
	got, _ := c.present(ctx, redact.SignInPrefix+base64.RawURLEncoding.EncodeToString(raw), "unknown")
	c.check(ctx, unknown, row, "unknown", got, 0)

	live := 0.0
	if bounded == "200" {
		n, ok := series[checkSeriesSignIns]
		switch live = n; {
		case !ok:
			bounded = "parse"
		case live > soak.SignInsMost:
			bounded = "over"
		default:
			bounded = "bounded"
		}
	}
	c.check(ctx, at, row, "bounded", bounded, live)
}

// standing asks with one standing sign-in when it is known what the server
// must answer, and opens another in place of one that has ended. start is
// the server process's.
func (c *Checks) standing(ctx context.Context, row string, which int, start float64) {
	in, ok := c.signs.get(which)
	if !ok {
		c.signIn(ctx, row, which, start)
		return
	}
	var expect string
	switch {
	case in.Server != start:
		expect = "restarted"
	case which == checkIdle:
		if in.Idle.Least < checkSignInIdle+checkSignInMargin {
			return // a request would be a use
		}
		expect = "idle"
	case in.Idle.Most >= checkSignInIdle-checkSignInMargin:
		// It may have ended as idle, and nobody knows.
		c.signOut(ctx, in.Token)
		c.signIn(ctx, row, which, start)
		return
	case in.Life.Least >= checkSignInLife+checkSignInMargin:
		expect = "expired"
	case in.Life.Most < checkSignInLife-checkSignInMargin:
		expect = "admitted"
	default:
		return // it ends about now
	}

	at, sent := c.clock.Now(), c.signs.awake()
	got, answered := c.present(ctx, in.Token, expect)
	took := c.signs.awake() - sent
	if got == "refused" && answered {
		// The server may have started again since it was asked for its start.
		if series, _ := c.metrics(ctx); series[checkSeriesStart] != 0 && series[checkSeriesStart] != start {
			start, expect, got = series[checkSeriesStart], "restarted", "restarted"
		}
	}
	c.check(ctx, at, row, expect, got, float64(in.Opened.Unix()))
	switch {
	case expect == "admitted" && (got == "admitted" || !answered):
		c.signs.used(took, answered)
		return
	case !answered:
		return // the next check asks again
	case got == "admitted":
		c.signOut(ctx, in.Token)
	}
	c.signIn(ctx, row, which, start)
}

// signIn opens a standing sign-in with the server process that started at
// start. A login that fails is recorded, and leaves none.
func (c *Checks) signIn(ctx context.Context, row string, which int, start float64) {
	at, sent := c.clock.Now(), c.signs.awake()
	var res struct {
		Token string `json:"token"`
	}
	a, err := c.o.Viewer.ask(ctx, clientRequest{op: "sign in", method: http.MethodPost, path: "/api/v1/login"}, &res)
	if err != nil || res.Token == "" {
		c.signs.set(which, nil)
		got := "parse"
		switch {
		case a.status == http.StatusUnauthorized || a.status == http.StatusForbidden:
			got = "refused"
		case err != nil:
			got = checkKind(err)
		}
		c.check(ctx, at, row, "admitted", got, 0)
		return
	}
	c.signs.tell(res.Token)
	age := checkAge{Most: c.signs.awake() - sent} // it began at some time of the request
	c.signs.set(which, &checkSignIn{Token: res.Token, Opened: at.UTC().Truncate(time.Second), Server: start, Life: age, Idle: age})

	// Had the server started again before the login, the sign-in would be
	// taken for one of the process before.
	if series, _ := c.metrics(ctx); series[checkSeriesStart] != start && ctx.Err() == nil {
		c.signOut(ctx, res.Token)
		c.signs.set(which, nil) // the next check opens another
	}
}

// present asks for a page with a sign-in token. It returns "admitted", or
// for a refusal the word of why the server must refuse, "refused" when it
// must not: the server does not say why. answered is false when it gave
// neither answer, and got is the category of that.
func (c *Checks) present(ctx context.Context, token, expect string) (got string, answered bool) {
	switch status, kind := c.bearer(ctx, http.MethodGet, checkSignInPath, token); {
	case kind != "":
		return kind, false
	case status >= 200 && status <= 299:
		return "admitted", true
	case status != http.StatusUnauthorized:
		return clientStatusKind(status), false
	case expect == "admitted":
		return "refused", true
	default:
		return expect, true
	}
}

// signOut ends a sign-in. One that cannot be ended ends by its limits.
func (c *Checks) signOut(ctx context.Context, token string) {
	_, _ = c.bearer(ctx, http.MethodPost, "/api/v1/logout", token)
}

// bearer sends one request with a sign-in token in place of the viewer's
// name and password. It returns the status, or the category of what failed.
func (c *Checks) bearer(ctx context.Context, method, path, token string) (status int, kind string) {
	h := *c.o.Viewer.HTTP
	h.Transport = checkBearer{base: h.Transport, token: token}
	client := &Client{Base: c.o.Viewer.Base, HTTP: &h, clock: c.o.Viewer.clock}
	a, err := client.do(ctx, clientRequest{op: "use a sign-in", method: method, path: path})
	if err != nil {
		return 0, checkKind(err)
	}
	return a.status, ""
}

// checkBearer sends every request with a sign-in token as its credentials.
type checkBearer struct {
	base  http.RoundTripper
	token string
}

// RoundTrip sends one request.
func (b checkBearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}
