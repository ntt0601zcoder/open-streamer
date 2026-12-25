package auth

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// signInEnv is a SignIns over a users set the test replaces, on a fake
// clock.
type signInEnv struct {
	t     *testing.T
	clock *fakeClock
	mu    sync.Mutex
	users *Users
	s     *SignIns
}

func newSignInEnv(t *testing.T) *signInEnv {
	t.Helper()
	e := &signInEnv{t: t, clock: newFakeClock(), users: testUsers(t)}
	e.s = NewSignIns(e.load, e.clock.now)
	return e
}

func (e *signInEnv) load() *Users {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.users
}

// replace puts another set in force and tells the store, as the server
// does.
func (e *signInEnv) replace(u *Users) {
	e.mu.Lock()
	e.users = u
	e.mu.Unlock()
	e.s.Sync()
}

func (e *signInEnv) open(name string) string {
	e.t.Helper()
	tok, in, err := e.s.Open(e.load(), name)
	require.NoError(e.t, err)
	require.Equal(e.t, name, in.User)
	return tok
}

func (e *signInEnv) alive(tok string) bool {
	_, ok := e.s.Lookup(tok)
	return ok
}

func mustUsers(t *testing.T, list ...User) *Users {
	t.Helper()
	u, err := NewUsers(list)
	require.NoError(t, err)
	return u
}

func TestSignInToken(t *testing.T) {
	e := newSignInEnv(t)
	seen := map[string]bool{}
	for range 64 {
		tok := e.open("ops")
		require.Len(t, tok, len(redact.SignInPrefix)+43, "the prefix and 32 bytes in unpadded base64url")
		require.True(t, strings.HasPrefix(tok, redact.SignInPrefix))
		require.True(t, SignInToken(tok))
		require.False(t, seen[tok], "every sign-in makes a new value")
		seen[tok] = true
		require.NotContains(t, tok, ".", "a play token always holds a dot")
		assert.Equal(t, redact.Mask, redact.SignInTokens(tok), "the redaction knows it")
		// 64 sign-ins of one user: only the last 16 live.
	}
	assert.Equal(t, MaxSignInsPerUser, e.s.Len())

	body := strings.Repeat("A", 43)
	for name, text := range map[string]string{
		"empty":          "",
		"the prefix":     redact.SignInPrefix,
		"short":          redact.SignInPrefix + body[1:],
		"long":           redact.SignInPrefix + body + "A",
		"no prefix":      "xxxx_" + body,
		"upper prefix":   "OSSI_" + body,
		"a dot":          redact.SignInPrefix + body[1:] + ".",
		"padding":        redact.SignInPrefix + body[1:] + "=",
		"a space":        redact.SignInPrefix + body[1:] + " ",
		"standard +":     redact.SignInPrefix + body[1:] + "+",
		"a play token":   "1767225600." + strings.Repeat("s", 43),
		"with an id":     "1767225600.id." + strings.Repeat("s", 43),
		"not ASCII":      redact.SignInPrefix + body[2:] + "é",
		"a control byte": redact.SignInPrefix + body[1:] + "\x00",
	} {
		assert.False(t, SignInToken(text), name)
		_, ok := e.s.Lookup(text)
		assert.False(t, ok, name)
	}
	// Well formed and never issued.
	forged := redact.SignInPrefix + body
	require.True(t, SignInToken(forged))
	assert.False(t, e.alive(forged))
}

// TestSignInsKeepNoToken: the store holds a keyed hash of each token and
// nothing of its text, and the handle a caller gets prints neither.
func TestSignInsKeepNoToken(t *testing.T) {
	e := newSignInEnv(t)
	tok, in, err := e.s.Open(e.load(), "ops")
	require.NoError(t, err)
	secret := strings.TrimPrefix(tok, redact.SignInPrefix)
	for what, text := range map[string]string{
		"the store":  fmt.Sprintf("%+v %#v", e.s, e.s),
		"the handle": fmt.Sprintf("%v %+v %#v", in, in, in),
	} {
		assert.NotContains(t, text, secret, what)
		assert.NotContains(t, text, secret[:8], what)
	}
	e.s.mu.Lock()
	defer e.s.mu.Unlock()
	require.Len(t, e.s.byHash, 1)
	for h, rec := range e.s.byHash {
		assert.Equal(t, h, rec.hash)
		assert.NotContains(t, string(h[:]), secret[:8])
		assert.NotContains(t, fmt.Sprintf("%x", h), secret[:8])
	}
	// Another store hashes under another key: a hash of one is no use to
	// the next process.
	other := NewSignIns(e.load, e.clock.now)
	assert.NotEqual(t, e.s.digest(tok), other.digest(tok))
}

func TestSignInLookup(t *testing.T) {
	e := newSignInEnv(t)
	opened := e.clock.now()
	tok, in, err := e.s.Open(e.load(), "watch")
	require.NoError(t, err)
	assert.Equal(t, "watch", in.User)
	assert.Equal(t, Viewer, in.Role)
	assert.Same(t, e.load(), in.Users)
	assert.Equal(t, opened.Add(SignInLife), in.Expires)

	e.clock.add(time.Minute)
	got, ok := e.s.Lookup(tok)
	require.True(t, ok)
	assert.Equal(t, in, got, "the same sign-in, whenever it is asked for")

	_, _, err = e.s.Open(e.load(), "nobody")
	require.ErrorIs(t, err, ErrSignInStale, "a name the set in force does not have")
	assert.Equal(t, 1, e.s.Len())
}

func TestSignInIdleAndLife(t *testing.T) {
	e := newSignInEnv(t)
	idle := e.open("ops")
	busy := e.open("ops")

	// One nanosecond short of the idle limit, a request keeps it; the
	// limit then counts from that request.
	e.clock.add(SignInIdle - time.Nanosecond)
	require.True(t, e.alive(busy))
	e.clock.add(time.Nanosecond)
	assert.False(t, e.alive(idle), "12 hours without a request")
	assert.False(t, e.alive(idle), "and it stays ended")
	require.True(t, e.alive(busy))
	assert.Equal(t, 1, e.s.Len())

	// A request every hour: only the 7 days end it.
	start := e.clock.now().Add(-SignInIdle)
	for e.clock.now().Sub(start) < SignInLife-time.Hour {
		e.clock.add(time.Hour)
		require.True(t, e.alive(busy), "after %v", e.clock.now().Sub(start))
	}
	e.clock.add(time.Hour - time.Nanosecond)
	require.True(t, e.alive(busy), "one nanosecond short of 7 days")
	e.clock.add(time.Nanosecond)
	assert.False(t, e.alive(busy), "7 days in all, whatever its use")
	assert.Zero(t, e.s.Len())

	// Len sweeps: an ended sign-in nobody asks for is not counted.
	e.open("ops")
	e.clock.add(SignInIdle)
	assert.Zero(t, e.s.Len())
}

func TestSignInTouchAndEnd(t *testing.T) {
	e := newSignInEnv(t)
	tok, in, err := e.s.Open(e.load(), "ops")
	require.NoError(t, err)
	other := e.open("ops")

	// A touch is a use: it keeps the sign-in alive as a request does.
	e.clock.add(SignInIdle - time.Second)
	require.True(t, e.s.Touch(in))
	e.clock.add(SignInIdle - time.Second)
	require.True(t, e.alive(tok))
	assert.False(t, e.alive(other))

	e.s.End(in)
	assert.False(t, e.alive(tok))
	assert.False(t, e.s.Touch(in))
	e.s.End(in) // safe to repeat
	e.s.End(SignIn{})
	assert.False(t, e.s.Touch(SignIn{}))
	assert.Zero(t, e.s.Len())

	// A touch does not outlive the limits either.
	tok, in, err = e.s.Open(e.load(), "ops")
	require.NoError(t, err)
	e.clock.add(SignInIdle)
	assert.False(t, e.s.Touch(in))
	assert.False(t, e.alive(tok))
}

func TestSignInCaps(t *testing.T) {
	e := newSignInEnv(t)
	toks := make([]string, 0, MaxSignInsPerUser)
	for range MaxSignInsPerUser {
		toks = append(toks, e.open("ops"))
		e.clock.add(time.Second)
	}
	// The first is used again: the second is now the one unused longest.
	require.True(t, e.alive(toks[0]))
	e.clock.add(time.Second)
	extra := e.open("ops")
	assert.Equal(t, MaxSignInsPerUser, e.s.Len())
	assert.False(t, e.alive(toks[1]), "the sign-in unused the longest is dropped")
	for i, tok := range toks {
		if i != 1 {
			assert.True(t, e.alive(tok), "sign-in %d", i)
		}
	}
	assert.True(t, e.alive(extra))
	// Another user's sign-ins are not counted against this one.
	watch := e.open("watch")
	assert.Equal(t, MaxSignInsPerUser+1, e.s.Len())
	assert.True(t, e.alive(watch))
}

func TestSignInCapInAll(t *testing.T) {
	const pw = "some password 1"
	h := testHash(pw)
	list := make([]User, 0, MaxUsers)
	list = append(list, User{Name: "ops", Role: Editor, Hash: h})
	for i := range MaxUsers - 1 {
		list = append(list, User{Name: fmt.Sprintf("u%d", i), Role: Viewer, Hash: h})
	}
	e := newSignInEnv(t)
	e.replace(mustUsers(t, list...))
	require.Greater(t, len(list)*MaxSignInsPerUser, MaxSignIns, "the users can reach the cap")
	toks := make([]string, 0, MaxSignInsPerUser)
	for len(toks) < MaxSignIns {
		toks = append(toks, e.open(list[len(toks)%len(list)].Name))
		e.clock.add(time.Second)
	}
	require.Equal(t, MaxSignIns, e.s.Len())
	require.True(t, e.alive(toks[0]))
	e.clock.add(time.Second)
	last := e.open("ops")
	assert.Equal(t, MaxSignIns, e.s.Len())
	assert.False(t, e.alive(toks[1]), "the sign-in unused the longest, of any user")
	assert.True(t, e.alive(toks[0]))
	assert.True(t, e.alive(toks[2]))
	assert.True(t, e.alive(last))
}

// TestSignInDiesWithItsUser: a sign-in ends when its user's password hash,
// role or streams list changes or the user is removed, and only then.
func TestSignInDiesWithItsUser(t *testing.T) {
	ops := User{Name: "ops", Role: Editor, Hash: testHash(edPass)}
	watch := User{Name: "watch", Role: Viewer, Hash: testHash(viPass)}
	bot := User{Name: "bot", Role: Token, Hash: testHash("token password 1"), Streams: []string{"a", "b"}}
	with := func(u User, f func(*User)) User {
		u.Streams = append([]string(nil), u.Streams...)
		if len(u.Streams) == 0 {
			u.Streams = nil
		}
		f(&u)
		return u
	}
	for name, c := range map[string]struct {
		next []User
		dead []string
	}{
		"the same users again":     {[]User{ops, watch, bot}, nil},
		"another order":            {[]User{bot, watch, ops}, nil},
		"a new user":               {[]User{ops, watch, bot, {Name: "new", Role: Viewer, Hash: testHash("new password 12")}}, nil},
		"a streams list reordered": {[]User{ops, watch, with(bot, func(u *User) { u.Streams = []string{"b", "a"} })}, nil},
		"a new password":           {[]User{ops, with(watch, func(u *User) { u.Hash = testHash("another password 2") }), bot}, []string{"watch"}},
		"the same password, hashed again": {[]User{ops, with(watch, func(u *User) {
			u.Hash = NewHash(viPass, []byte("fedcba9876543210"), 1000)
		}), bot}, []string{"watch"}},
		"a new role":                    {[]User{ops, with(watch, func(u *User) { u.Role = Editor }), bot}, []string{"watch"}},
		"a stream more":                 {[]User{ops, watch, with(bot, func(u *User) { u.Streams = []string{"a", "b", "c"} })}, []string{"bot"}},
		"a stream fewer":                {[]User{ops, watch, with(bot, func(u *User) { u.Streams = []string{"a"} })}, []string{"bot"}},
		"another stream":                {[]User{ops, watch, with(bot, func(u *User) { u.Streams = []string{"a", "c"} })}, []string{"bot"}},
		"no streams list any more":      {[]User{ops, watch, with(bot, func(u *User) { u.Streams = nil })}, []string{"bot"}},
		"a streams list where none was": {[]User{with(ops, func(u *User) { u.Streams = []string{"a"} }), watch, bot}, []string{"ops"}},
		"removed":                       {[]User{ops, bot}, []string{"watch"}},
		"two at once":                   {[]User{ops, with(bot, func(u *User) { u.Role = Viewer })}, []string{"watch", "bot"}},
	} {
		for _, synced := range []bool{true, false} {
			e := newSignInEnv(t)
			e.replace(mustUsers(t, ops, watch, bot))
			toks := map[string]string{"ops": e.open("ops"), "watch": e.open("watch"), "bot": e.open("bot")}
			next := mustUsers(t, c.next...)
			if synced {
				e.replace(next)
				assert.Equal(t, 3-len(c.dead), e.s.Len(), "%s: the dead are dropped at once", name)
			} else {
				// Nobody told the store: the next lookup finds out.
				e.mu.Lock()
				e.users = next
				e.mu.Unlock()
			}
			for user, tok := range toks {
				dead := false
				for _, d := range c.dead {
					dead = dead || d == user
				}
				in, ok := e.s.Lookup(tok)
				assert.Equal(t, !dead, ok, "%s (synced %v): %s", name, synced, user)
				if ok {
					assert.Same(t, next, in.Users, "%s: judged by the set in force", name)
				}
			}
		}
	}
}

// TestSignInNeverComesBack: a password changed and changed back, with no
// request in between, still ended the sign-in.
func TestSignInNeverComesBack(t *testing.T) {
	e := newSignInEnv(t)
	first := e.load()
	tok, in, err := e.s.Open(first, "ops")
	require.NoError(t, err)
	e.replace(mustUsers(t,
		User{Name: "ops", Role: Editor, Hash: testHash("another password 2")},
		User{Name: "watch", Role: Viewer, Hash: testHash(viPass)},
	))
	again := testUsers(t)
	e.replace(again)
	assert.False(t, e.alive(tok))
	assert.False(t, e.s.Touch(in))
	assert.Zero(t, e.s.Len())

	// A sign-in verified by a set that is no longer in force is refused,
	// so none is ever opened with a stale password.
	_, _, err = e.s.Open(first, "ops")
	require.ErrorIs(t, err, ErrSignInStale)
	assert.NotContains(t, err.Error(), "ops")
	assert.Zero(t, e.s.Len())
	_, _, err = e.s.Open(again, "ops")
	require.NoError(t, err)
}

func TestSignInsWithoutUsers(t *testing.T) {
	clock := newFakeClock()
	var users *Users
	s := NewSignIns(func() *Users { return users }, clock.now)
	_, _, err := s.Open(nil, "ops")
	require.ErrorIs(t, err, ErrSignInStale)
	_, ok := s.Lookup(redact.SignInPrefix + strings.Repeat("A", 43))
	assert.False(t, ok)
	s.Sync()
	assert.Zero(t, s.Len())

	// A set that goes away ends every sign-in.
	users = testUsers(t)
	tok, _, err := s.Open(users, "ops")
	require.NoError(t, err)
	users = nil
	_, ok = s.Lookup(tok)
	assert.False(t, ok)
	assert.Zero(t, s.Len())

	// nil funcs: the clock is time.Now.
	real := NewSignIns(func() *Users { return users }, nil)
	users = testUsers(t)
	tok, in, err := real.Open(users, "ops")
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now().Add(SignInLife), in.Expires, time.Minute)
	_, ok = real.Lookup(tok)
	assert.True(t, ok)
}

func TestSignInsConcurrent(t *testing.T) {
	e := newSignInEnv(t)
	sets := []*Users{e.load(), testUsers(t), mustUsers(t,
		User{Name: "ops", Role: Editor, Hash: testHash("another password 2")},
		User{Name: "watch", Role: Viewer, Hash: testHash(viPass)},
	)}
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				switch (w + i) % 4 {
				case 0:
					e.replace(sets[i%len(sets)])
				case 1:
					if tok, in, err := e.s.Open(e.load(), "ops"); err == nil {
						e.s.Lookup(tok)
						e.s.Touch(in)
						if i%3 == 0 {
							e.s.End(in)
						}
					}
				case 2:
					e.s.Lookup(redact.SignInPrefix + strings.Repeat("B", 43))
				default:
					e.s.Len()
				}
			}
		}()
	}
	wg.Wait()
	assert.LessOrEqual(t, e.s.Len(), MaxSignInsPerUser)
}
