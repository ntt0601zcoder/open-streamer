package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

// csTrip answers requests in memory, with a status and a body; status 0 is a
// connection that was cut.
type csTrip func(*http.Request) (int, string)

func (f csTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := f(r)
	if status == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// csHost is a host whose wall clock and awake time part, with a server whose
// sign-ins are the real store on the awake time, and the tool's checks.
type csHost struct {
	t     *testing.T
	wall  time.Time // the zone's is UTC
	awake time.Duration
	dir   string

	// The server.
	users   *auth.Users
	store   *auth.SignIns
	start   float64
	opened  map[string]time.Duration // the awake time of each token's opening
	used    map[string]time.Duration // and of its last use
	issued  map[string]bool          // every token, of an earlier process too
	asked   []string                 // the tokens that /me was asked with
	ended   []string                 // and those that a logout was asked with
	restart func(*http.Request)      // before a request is answered
	down    bool
	refuses bool // every login
	extra   int  // live sign-ins of others

	recs   soaktest.Recorder[soak.Record]
	guard  *soak.Guard
	checks *Checks
}

func csNewHost(t *testing.T) *csHost {
	t.Helper()
	x := &csHost{t: t, wall: caT0.Add(30 * time.Second), awake: 50 * time.Hour, dir: t.TempDir(), issued: map[string]bool{}}
	hash := auth.NewHash(soaktest.Viewer.Password, make([]byte, auth.SaltBytes), auth.Iterations)
	var err error
	x.users, err = auth.NewUsers([]auth.User{
		{Name: soaktest.Viewer.Name, Role: auth.Viewer, Hash: hash}, {Name: soaktest.Editor.Name, Role: auth.Editor, Hash: hash},
	})
	require.NoError(t, err)
	x.boot()
	x.tool()
	return x
}

// boot starts a new server process.
func (x *csHost) boot() {
	x.start = float64(x.wall.UnixNano()) / 1e9
	x.opened, x.used = map[string]time.Duration{}, map[string]time.Duration{}
	x.store = auth.NewSignIns(func() *auth.Users { return x.users }, func() time.Time { return time.Unix(0, 0).Add(x.awake) })
}

// tool starts a new process of the tool, which opens what is missing.
func (x *csHost) tool() {
	x.guard = soak.NewGuard(nil)
	x.checks = NewChecks(CheckOptions{
		Viewer: &Client{Base: "http://x", User: soak.User(soaktest.Viewer), HTTP: &http.Client{Transport: csTrip(x.serve)}},
		Clock:  csWall{x}, Record: x.recs.Record, Dir: x.dir, Guard: x.guard, awake: func() time.Duration { return x.awake },
	})
	x.checks.openSignIns(context.Background(), "sign-ins")
}

// csWall is the wall clock of a host.
type csWall struct{ x *csHost }

func (c csWall) Now() time.Time                             { return c.x.wall }
func (c csWall) NewTimer(time.Duration) Timer               { panic("nobody waits") }
func (c csWall) Sleep(context.Context, time.Duration) error { return errors.New("nobody waits") }

// serve is the server. Each request takes 2 s, and is judged in the middle.
func (x *csHost) serve(r *http.Request) (int, string) {
	x.pass(time.Second)
	defer x.pass(time.Second)
	if x.restart != nil {
		x.restart(r)
	}
	if x.down {
		return 0, ""
	}
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if bearer && r.URL.Path == "/api/v1/me" {
		require.Equal(x.t, x.issued[token], x.guard.Check([]byte(token)) != nil, "the guard knows each token that was issued")
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /metrics":
		return 200, csSeries(x.start, float64(x.store.Len()+x.extra), 0)
	case "POST /api/v1/login":
		require.False(x.t, bearer)
		if x.refuses {
			return 401, "{}"
		}
		token, _, err := x.store.Open(x.users, soaktest.Viewer.Name)
		require.NoError(x.t, err)
		x.opened[token], x.used[token], x.issued[token] = x.awake, x.awake, true
		return 200, `{"token":"` + token + `"}`
	case "POST /api/v1/logout":
		require.NotEmpty(x.t, r.Header.Get("X-Requested-By"))
		x.ended = append(x.ended, token)
		if in, ok := x.store.Lookup(token); ok {
			x.store.End(in)
		}
		return 204, ""
	case "GET /api/v1/me":
		x.asked = append(x.asked, token)
		if _, ok := x.store.Lookup(token); !ok {
			return 401, "{}"
		}
		x.used[token] = x.awake
		return 200, "{}"
	}
	x.t.Fatal("no such route: " + r.URL.Path)
	return 0, ""
}

// pass is time in which the host is awake.
func (x *csHost) pass(d time.Duration) { x.awake, x.wall = x.awake+d, x.wall.Add(d) }

// sleep is a suspend.
func (x *csHost) sleep(d time.Duration) { x.wall = x.wall.Add(d) }

// run is a time in which the tool runs, with a check each hour at :54:40 and
// a write each minute.
func (x *csHost) run(d time.Duration) {
	for end := x.awake + d; x.awake < end; {
		before := x.wall
		x.pass(time.Minute)
		if due := before.Truncate(time.Hour).Add(54*time.Minute + 40*time.Second); before.Before(due) && !x.wall.Before(due) {
			x.check()
		}
		x.checks.signs.save()
		x.bounds()
	}
}

// check is one pass.
func (x *csHost) check() { x.checks.signIns(context.Background(), "sign-ins") }

// off is a time in which the tool is down, by a stop that wrote the file.
func (x *csHost) off(d time.Duration) {
	x.checks.signs.save()
	x.pass(d)
	x.tool()
	x.bounds()
}

// bounds holds the ages of both sign-ins to the server's.
func (x *csHost) bounds() {
	x.t.Helper()
	for which := range 2 {
		in, ok := x.checks.signs.get(which)
		if !ok || x.opened[in.Token] == 0 {
			continue
		}
		for _, c := range []struct {
			age   checkAge
			since time.Duration
		}{{in.Life, x.opened[in.Token]}, {in.Idle, x.used[in.Token]}} {
			real := x.awake - c.since
			require.LessOrEqual(x.t, c.age.Least, real)
			require.GreaterOrEqual(x.t, c.age.Most, real)
		}
	}
}

// csAnswer is one answer of a check, and the wall time since the beginning.
type csAnswer struct {
	text string
	at   time.Duration
}

// answers are the checks so far of the standing sign-ins, "expect got", but
// those that were admitted as they must be. It fails when anything else
// went wrong.
func (x *csHost) answers() (odd []csAnswer, admitted []soak.Event) {
	x.t.Helper()
	for _, r := range x.recs.All() {
		e := *r.Event
		require.Equal(x.t, []any{"sign-ins", soak.EventKind("check")}, []any{e.Row, e.Kind})
		require.True(x.t, slices.Contains(soak.Words(), e.Expect) && slices.Contains(soak.Words(), e.Got), e.Got)
		switch {
		case e.Expect == "unknown" || e.Expect == "bounded":
			require.Equal(x.t, e.Expect, e.Got)
		case e.Expect == "admitted" && e.Got == "admitted":
			admitted = append(admitted, e)
		default:
			odd = append(odd, csAnswer{e.Expect + " " + e.Got, e.At.Sub(caT0)})
		}
	}
	return odd, admitted
}

// texts are the texts of answers.
func csTexts(list []csAnswer) []string {
	out := make([]string, 0, len(list))
	for _, a := range list {
		out = append(out, a.text)
	}
	return out
}

func TestSignInsAwakeTime(t *testing.T) {
	const h, m = time.Hour, time.Minute
	idles := func(list []csAnswer) (rest []csAnswer, n int) {
		for _, a := range list {
			if a.text == "idle idle" {
				n++
			} else {
				rest = append(rest, a)
			}
		}
		return rest, n
	}

	t.Run("a suspend of 9 h after 4 h awake", func(t *testing.T) {
		x := csNewHost(t)
		x.run(4 * h)
		x.sleep(9 * h)
		x.run(h + m) // 14 h by the wall
		odd, admitted := x.answers()
		require.Empty(t, odd)
		require.Len(t, admitted, 5)
		x.run(8 * h)
		odd, _ = x.answers()
		// The first check past 12 h and a minute awake is that of 21:54:40.
		require.Equal(t, []csAnswer{{"idle idle", 21*h + 54*m}}, csRound(odd))
	})

	t.Run("suspends of 20 h inside the 7 days", func(t *testing.T) {
		x := csNewHost(t)
		for range 4 {
			x.run(30 * h)
			x.sleep(5 * h)
		}
		x.run(47 * h) // 167 h awake
		rest, n := idles(func() []csAnswer { odd, _ := x.answers(); return odd }())
		require.Empty(t, rest)
		require.Equal(t, 12, n)
		x.run(3 * h)
		odd, admitted := x.answers()
		rest, _ = idles(odd)
		require.Equal(t, []csAnswer{{"expired expired", (168+20)*h + 54*m}}, csRound(rest), "20 h later by the wall")
		first, last := admitted[0].Value, admitted[len(admitted)-1].Value
		require.InDelta(t, float64(caT0.Unix()), first, 60)
		require.InDelta(t, float64(caT0.Add((168+20)*h+54*m).Unix()), last, 120, "another sign-in")
		require.NotEqual(t, first, last)
	})

	t.Run("the tool down for 13 h", func(t *testing.T) {
		x := csNewHost(t)
		x.run(3 * h)
		before, _ := x.checks.signs.get(checkUsed)
		x.off(13 * h)
		x.run(14 * h)
		odd, admitted := x.answers()
		require.Equal(t, []string{"idle idle"}, csTexts(odd), "by its least, 13 h after the tool came back at the latest")
		values := map[float64]bool{}
		for _, e := range admitted {
			values[e.Value] = true
		}
		require.Len(t, values, 2)
		require.Equal(t, []string{before.Token}, x.ended, "it may have been live")
	})

	t.Run("the tool down for 10 minutes in a week", func(t *testing.T) {
		x := csNewHost(t)
		x.run(70*h + 20*m)
		x.off(10 * m)
		x.run(100 * h)
		odd, admitted := x.answers()
		rest, n := idles(odd)
		require.Equal(t, []csAnswer{{"expired expired", 168*h + 54*m}}, csRound(rest))
		require.Equal(t, 13, n)
		require.Len(t, admitted, 168+1, "each hour but that of its end, and once after")
	})

	t.Run("the tool down for 90 minutes twice", func(t *testing.T) {
		x := csNewHost(t)
		x.run(30 * h)
		x.off(90 * m)
		x.run(24 * h)
		x.off(90 * m)
		x.run(110 * h) // 167 h
		used, _ := x.checks.signs.get(checkUsed)
		require.InDelta(t, float64(3*h), float64(used.Life.Most-used.Life.Least), float64(m), "both restarts are remembered")
		x.run(6 * h)
		odd, _ := x.answers()
		rest, _ := idles(odd)
		// Its end is between 7 days and 3 h less; the checks in between ask
		// nothing.
		require.Equal(t, []csAnswer{{"expired expired", 171*h + 54*m}}, csRound(rest))
		asked := 0
		for _, token := range x.asked {
			if token == used.Token {
				asked++
			}
		}
		_, admitted := x.answers()
		n := 0
		for _, e := range admitted {
			if e.Value == float64(used.Opened.Unix()) {
				n++
			}
		}
		require.Equal(t, n+1, asked, "the answers, and the one at its end")
		last := time.Unix(int64(admitted[0].Value), 0)
		for _, e := range admitted[:n] {
			last = e.At
		}
		require.WithinDuration(t, caT0.Add(167*h+54*m+40*time.Second), last, 2*m, "the last check with a most under 7 days")
	})

	t.Run("six restarts of a minute", func(t *testing.T) {
		x := csNewHost(t)
		for range 6 {
			x.run(25 * h)
			x.off(m)
		}
		x.run(20 * h)
		odd, _ := x.answers()
		rest, _ := idles(odd)
		require.Equal(t, []csAnswer{{"expired expired", 168*h + 54*m}}, csRound(rest))
	})

	// The tool dies between two writes, and the wall clock is set back: the
	// ages are still right, but for what the clock hides.
	t.Run("a kill", func(t *testing.T) {
		x := csNewHost(t)
		x.run(5 * h)
		x.pass(50 * time.Second)
		x.tool()
		x.bounds()
		x.checks.signs.save()
		before, _ := x.checks.signs.get(checkUsed)
		x.wall = x.wall.Add(-h)
		x.tool()
		after, _ := x.checks.signs.get(checkUsed)
		require.Equal(t, before.Life, after.Life)
		odd, _ := x.answers()
		require.Empty(t, odd)
	})
}

// csRound cuts the times of answers to the minute.
func csRound(list []csAnswer) []csAnswer {
	for i := range list {
		list[i].at = list[i].at.Truncate(time.Minute)
	}
	return list
}

// TestSignInsNearALimit: to the minute around each limit, what is asked and
// what is not.
func TestSignInsNearALimit(t *testing.T) {
	const h, m = time.Hour, time.Minute
	for _, c := range []struct {
		name  string
		which int
		life  checkAge
		idle  checkAge
		want  []string // of the standing one; nil: nothing is asked
		opens bool     // another one
	}{
		{"in use", checkUsed, checkAge{100 * h, 7*24*h - m - 1}, checkAge{h, 12*h - m - 1}, []string{"admitted refused"}, true},
		{"it ends about now", checkUsed, checkAge{100 * h, 7*24*h - m}, checkAge{h, h}, nil, false},
		{"it may have ended", checkUsed, checkAge{7*24*h + m - 1, 7*24*h + 9*h}, checkAge{h, h}, nil, false},
		{"it has ended", checkUsed, checkAge{7*24*h + m, 7*24*h + m}, checkAge{h, h}, []string{"expired expired"}, true},
		{"it may be idle", checkUsed, checkAge{100 * h, 100 * h}, checkAge{0, 12*h - m}, nil, true},
		{"it may be idle, past its life", checkUsed, checkAge{8 * 24 * h, 8 * 24 * h}, checkAge{0, 12*h - m}, nil, true},
		{"not idle yet", checkIdle, checkAge{12*h + m - 1, 99 * h}, checkAge{12*h + m - 1, 99 * h}, nil, false},
		{"idle", checkIdle, checkAge{12*h + m, 12*h + m}, checkAge{12*h + m, 12*h + m}, []string{"idle idle"}, true},
	} {
		x := csNewHost(t)
		in, _ := x.checks.signs.get(c.which)
		x.store = auth.NewSignIns(func() *auth.Users { return x.users }, nil) // which has none
		in.Life, in.Idle = c.life, c.idle
		x.checks.signs.set(c.which, &in)
		x.checks.standing(context.Background(), "sign-ins", c.which, x.start)
		list := x.recs.All()
		got := make([]string, 0, len(list))
		for _, r := range list {
			got = append(got, r.Event.Expect+" "+r.Event.Got)
		}
		require.Equal(t, append([]string{}, c.want...), got, c.name)
		now, ok := x.checks.signs.get(c.which)
		require.True(t, ok)
		require.Equal(t, c.opens, now.Token != in.Token, c.name)
	}
}

// TestSignInsFaults: a server that lets a sign-in live too long, or ends it
// too soon, and one that answers badly.
func TestSignInsFaults(t *testing.T) {
	const h = time.Hour
	last := func(x *csHost, n int) []string {
		list := x.recs.All()
		out := make([]string, 0, len(list))
		for _, r := range list {
			out = append(out, r.Event.Expect+" "+r.Event.Got)
		}
		return out[max(len(out)-n, 0):]
	}
	tokens := func(x *csHost) (used, idle string) {
		a, _ := x.checks.signs.get(checkUsed)
		b, _ := x.checks.signs.get(checkIdle)
		return a.Token, b.Token
	}

	// One that never ends a sign-in: each is signed out, and replaced.
	x := csNewHost(t)
	x.store = auth.NewSignIns(func() *auth.Users { return x.users }, func() time.Time { return time.Unix(0, 0) })
	x.checks.signs.list = [2]*checkSignIn{}
	x.checks.openSignIns(context.Background(), "sign-ins")
	used, idle := tokens(x)
	x.pass(11 * h)
	x.check()
	x.pass(2 * h)
	x.check()
	require.Equal(t, []string{"admitted admitted", "idle admitted", "unknown unknown", "bounded bounded"}, last(x, 4))
	nowUsed, nowIdle := tokens(x)
	require.Equal(t, used, nowUsed)
	require.NotEqual(t, idle, nowIdle)
	_, live := x.store.Lookup(idle)
	require.False(t, live)
	for range 16 {
		x.pass(11 * h)
		x.check()
	}
	require.Contains(t, last(x, 80), "expired admitted")

	// One that ends the sign-in in use too soon.
	x = csNewHost(t)
	used, _ = tokens(x)
	in, _ := x.store.Lookup(used)
	x.store.End(in)
	x.check()
	require.Equal(t, []string{"admitted refused", "unknown unknown", "bounded bounded"}, last(x, 9))
	x.check()
	require.Equal(t, "admitted admitted", last(x, 3)[0], "another one")

	// One that holds too many, and one that does not say.
	x = csNewHost(t)
	x.extra = 6
	x.check()
	require.Equal(t, "bounded bounded", last(x, 1)[0])
	require.InDelta(t, 8, x.recs.All()[2].Event.Value, 0)
	x.extra = 7
	x.check()
	require.Equal(t, "bounded over", last(x, 1)[0])

	// One that is down: nobody knows whether it started again.
	n := len(x.recs.All())
	used, _ = tokens(x)
	x.down = true
	x.check()
	require.Len(t, x.recs.All(), n+2)
	require.Equal(t, []string{"unknown eof", "bounded eof"}, last(x, 2))
	x.down = false
	x.check()
	again, _ := tokens(x)
	require.Equal(t, used, again)

	// One that goes down as it is asked: the sign-in is asked again later. It
	// may have been a use, or not.
	x.pass(h)
	x.restart = func(r *http.Request) { x.down = r.URL.Path == "/api/v1/me" }
	x.check()
	require.Equal(t, []string{"admitted eof", "unknown eof"}, last(x, 3)[:2])
	s, _ := x.checks.signs.get(checkUsed)
	require.Equal(t, used, s.Token)
	require.Less(t, s.Idle.Least, time.Minute)
	require.GreaterOrEqual(t, s.Idle.Most, h)
	x.restart, x.down = nil, false

	// A login that is refused leaves none, and the next check opens one.
	x = csNewHost(t)
	x.checks.signs.set(checkUsed, nil)
	x.refuses = true
	x.check()
	require.Equal(t, "admitted refused", last(x, 3)[0])
	x.refuses = false
	x.check()
	require.Equal(t, []string{"unknown unknown", "bounded bounded"}, last(x, 2))
	used, _ = tokens(x)
	require.NotEmpty(t, used)
}

func TestSignInsRestart(t *testing.T) {
	const h = time.Hour
	texts := func(x *csHost) []string { odd, _ := x.answers(); return csTexts(odd) }

	// A server start: each is refused once, and opened again.
	x := csNewHost(t)
	x.run(3 * h)
	x.boot()
	x.run(10 * h)
	require.Equal(t, []string{"restarted restarted", "restarted restarted"}, texts(x))
	require.Equal(t, 2, x.store.Len())

	// One that comes between the reading of the start and the request.
	x = csNewHost(t)
	x.restart = func(r *http.Request) {
		if r.URL.Path == "/api/v1/me" {
			x.restart = nil
			x.boot()
		}
	}
	x.check()
	require.Equal(t, []string{"restarted restarted"}, texts(x))
	x.check()
	require.Equal(t, []string{"restarted restarted", "restarted restarted"}, texts(x), "the idle one")
	x.check()
	odd, admitted := x.answers()
	require.Len(t, odd, 2)
	require.Len(t, admitted, 2)

	// One that comes before the login: nobody would know whose sign-in it
	// is, so it is ended, and opened at the next check.
	x = csNewHost(t)
	x.checks.signs.set(checkUsed, nil)
	x.restart = func(r *http.Request) {
		if r.URL.Path == "/api/v1/login" {
			x.restart = nil
			x.boot()
		}
	}
	x.check()
	require.Zero(t, x.store.Len())
	_, ok := x.checks.signs.get(checkUsed)
	require.False(t, ok)
	x.check()
	require.Equal(t, 2, x.store.Len())

	// A server that knows its sign-ins after a start is open.
	x = csNewHost(t)
	x.start++
	x.check()
	require.Equal(t, []string{"restarted admitted", "restarted admitted"}, texts(x))
	require.Equal(t, 2, x.store.Len(), "the old ones are signed out")
}

func TestSignInsFile(t *testing.T) {
	x := csNewHost(t)
	name := filepath.Join(x.dir, "sign-ins.json")
	read := func() (doc checkSignInsDoc) {
		t.Helper()
		b, err := os.ReadFile(name)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(b, &doc))
		return doc
	}
	info, err := os.Stat(name)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode())
	doc := read()
	require.Equal(t, caT0.Unix(), doc.Used.Opened.Unix()-32, "30 s, and the request before it")
	require.Equal(t, 2, x.store.Len())

	// The two ages, and the time of the write.
	x.pass(time.Hour)
	x.checks.signs.save()
	require.Equal(t, x.wall, read().Written)
	x.pass(10 * time.Minute)
	x.tool()
	x.checks.signs.save()
	doc = read()
	for _, in := range []*checkSignIn{doc.Used, doc.Idle} {
		require.InDelta(t, float64(time.Hour), float64(in.Life.Least), float64(20*time.Second))
		require.InDelta(t, float64(70*time.Minute), float64(in.Life.Most), float64(20*time.Second))
		require.Equal(t, in.Life, in.Idle)
	}
	require.Equal(t, 2, x.store.Len(), "a restart of the tool goes on with them")
	entries, err := os.ReadDir(x.dir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "no half-written file is left")

	// A file that others may read, or that is none, is not used.
	require.NoError(t, os.Chmod(name, 0o644))
	x.tool()
	require.NotEqual(t, doc.Used.Token, read().Used.Token)
	info, err = os.Stat(name)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode())
	require.NoError(t, os.WriteFile(name, []byte(`{"Written":7}`), 0o600))
	x.tool()
	require.NotEmpty(t, read().Used.Token)

	// Without the directory they live in memory.
	x.checks.signs.path = filepath.Join(x.dir, "none", "sign-ins.json")
	x.check()
	odd, admitted := x.answers()
	require.Empty(t, odd)
	require.Len(t, admitted, 1)
	x.checks.signs.path = ""
	x.check()
}

// TestSignInsKept: Run opens the sign-ins at its start, once the gate is
// open, writes the file once a minute and once more at its end.
func TestSignInsKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := csNewHost(t)
		x.restart = nil
		dir, gate, begin := t.TempDir(), NewGate(), time.Now()
		o := x.checks.o
		o.Clock, o.awake, o.Dir, o.Gate = nil, nil, dir, gate
		o.Skip = []string{"auth", "docs", "console-read", "secret-scan"}
		gate.Pause(1)
		written := func() time.Duration {
			b, err := os.ReadFile(filepath.Join(dir, "sign-ins.json"))
			require.NoError(t, err)
			var doc checkSignInsDoc
			require.NoError(t, json.Unmarshal(b, &doc))
			if doc.Used == nil {
				return -1
			}
			require.Equal(t, doc.Written.Sub(begin)-25*time.Second, doc.Used.Life.Least)
			return doc.Written.Sub(begin)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error)
		go func() { done <- NewChecks(o).Run(ctx) }()
		time.Sleep(10 * time.Second)
		gate.Judged(true, 1, false)
		time.Sleep(20 * time.Second)
		require.Equal(t, 25*time.Second, written())
		for i := range 60 {
			time.Sleep(time.Minute)
			require.Equal(t, time.Duration(i+1)*time.Minute, written())
		}
		time.Sleep(17 * time.Second)
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
		require.Equal(t, 60*time.Minute+47*time.Second, written())
	})
}

// TestSignInLimits: the limits and the page are the server's.
func TestSignInLimits(t *testing.T) {
	require.Equal(t, auth.SignInIdle, checkSignInIdle)
	require.Equal(t, auth.SignInLife, checkSignInLife)
}
