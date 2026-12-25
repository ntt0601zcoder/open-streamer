package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// The bounds of a sign-in. They are constants: no config key changes them.
const (
	// SignInIdle is how long a sign-in lasts without a use: a request that
	// presents its token, or a keep-alive of an event feed it opened.
	SignInIdle = 12 * time.Hour
	// SignInLife is how long a sign-in lasts in all, whatever its use.
	SignInLife = 7 * 24 * time.Hour
	// MaxSignInsPerUser is how many sign-ins one user may have at once, and
	// MaxSignIns how many there may be in all. One more drops the one that
	// was unused the longest, of that user or of all.
	MaxSignInsPerUser = 16
	MaxSignIns        = 256

	// signInBytes is the random value of a token: 256 bits.
	signInBytes = 32
	// signInChars is that value in unpadded base64url.
	signInChars = 43
)

// ErrSignInStale is Open's error when the set that verified the user is
// not the one in force any more, or does not have the name: the users
// changed while the login was verified, and the client signs in again.
var ErrSignInStale = errors.New("auth: sign in: the users changed")

// signIn is one sign-in as the store keeps it. The token is not in it.
type signIn struct {
	// hash is HMAC-SHA-256 of the token under the store's key.
	hash [sha256.Size]byte
	user string
	// stamp is the user's entry when it signed in (userEntry.stamp).
	stamp  [sha256.Size]byte
	opened time.Time
	used   time.Time
}

// SignIn is one live sign-in, as Open and Lookup return it. It holds
// neither the token nor its hash, and printing it shows neither.
type SignIn struct {
	User string
	Role Role
	// Users is the set in force the sign-in was last judged against.
	Users *Users
	// Expires is when SignInLife ends it; SignInIdle may end it before.
	Expires time.Time

	rec *signIn
}

// SignIns are the sign-ins of the API: a client that proved a name and a
// password gets a token, and presents it in place of them until the
// sign-in ends. A token is SignInPrefix and 32 bytes of crypto/rand in
// unpadded base64url. The store keeps only HMAC-SHA-256 of it, under a key
// that is random per store and never leaves it, in memory: a restart ends
// every sign-in.
//
// A sign-in ends by End, after SignInIdle without a use, after SignInLife
// in all, when a newer sign-in takes its place under a cap, and at once
// when the entry of its user in the set in force is no longer the one it
// signed in with: another password hash (also of the same password),
// another role, another streams list as a set, or no entry. The store
// reads the set in force itself, under its lock, in every call: so a
// sign-in opened by one set is judged against every set that came after,
// provided the server calls Sync after each replacement, and a password
// changed and changed back does not bring a sign-in back.
//
// It is safe for concurrent use and starts no goroutine: it drops what
// ended when it is called.
type SignIns struct {
	now   func() time.Time
	users func() *Users
	key   []byte // HMAC key of the hashes, per store

	mu     sync.Mutex
	seen   *Users // the set the sign-ins were last judged against
	byHash map[[sha256.Size]byte]*signIn
}

// NewSignIns returns an empty store that judges its sign-ins against the
// set users returns, the one in force, and reads the time from now; nil
// means time.Now.
func NewSignIns(users func() *Users, now func() time.Time) *SignIns {
	if now == nil {
		now = time.Now
	}
	key := make([]byte, 32)
	randomBytes(key)
	return &SignIns{
		now:    now,
		users:  users,
		key:    key,
		byHash: make(map[[sha256.Size]byte]*signIn),
	}
}

// SignInToken reports whether text has the form of a sign-in token:
// SignInPrefix and 43 characters of base64url. It says nothing about
// whether one was issued. A play or a publish token never has the form:
// it holds a '.'.
func SignInToken(text string) bool {
	if len(text) != len(redact.SignInPrefix)+signInChars || text[:len(redact.SignInPrefix)] != redact.SignInPrefix {
		return false
	}
	for i := len(redact.SignInPrefix); i < len(text); i++ {
		c := text[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// digest is the hash a token is kept and looked up under.
func (s *SignIns) digest(token string) [sha256.Size]byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(token))
	var d [sha256.Size]byte
	m.Sum(d[:0])
	return d
}

// sync reads the set in force and, when it is another one than the
// sign-ins were last judged against, drops every sign-in whose user's
// entry changed. The caller holds s.mu.
func (s *SignIns) sync() *Users {
	users := s.users()
	if users == s.seen {
		return users
	}
	s.seen = users
	for h, rec := range s.byHash {
		if !current(rec, users) {
			delete(s.byHash, h)
		}
	}
	return users
}

// current reports whether rec's user has, in users, the entry it signed
// in with.
func current(rec *signIn, users *Users) bool {
	if users == nil {
		return false
	}
	e, ok := users.byName[rec.user]
	return ok && e.stamp == rec.stamp
}

// expired reports whether a limit has ended rec.
func expired(rec *signIn, now time.Time) bool {
	return now.Sub(rec.used) >= SignInIdle || now.Sub(rec.opened) >= SignInLife
}

// sweep drops the sign-ins a limit has ended. The caller holds s.mu.
func (s *SignIns) sweep(now time.Time) {
	for h, rec := range s.byHash {
		if expired(rec, now) {
			delete(s.byHash, h)
		}
	}
}

// view is rec as a caller sees it.
func view(rec *signIn, users *Users) SignIn {
	return SignIn{
		User:    rec.user,
		Role:    users.byName[rec.user].role,
		Users:   users,
		Expires: rec.opened.Add(SignInLife),
		rec:     rec,
	}
}

// Sync judges every sign-in against the set in force now. The server calls
// it right after it replaced the set, so that a sign-in ends with the
// change that ends it, and not at its next use.
func (s *SignIns) Sync() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sync()
}

// Len is the number of live sign-ins.
func (s *SignIns) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sync()
	s.sweep(s.now())
	return len(s.byHash)
}

// Open signs the user named name in and returns its token, which is new
// at every call and is written nowhere else. by is the set that verified
// the user's password: when it is not the set in force, or does not have
// the name, the error is ErrSignInStale and nothing is opened. Under a cap
// (MaxSignInsPerUser, MaxSignIns) the sign-in unused the longest goes
// first.
func (s *SignIns) Open(by *Users, name string) (string, SignIn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	users := s.sync()
	if users == nil || users != by {
		return "", SignIn{}, ErrSignInStale
	}
	e, ok := users.byName[name]
	if !ok {
		return "", SignIn{}, ErrSignInStale
	}
	now := s.now()
	s.sweep(now)
	for s.count(name) >= MaxSignInsPerUser {
		s.dropOldest(name)
	}
	for len(s.byHash) >= MaxSignIns {
		s.dropOldest("")
	}
	var (
		token string
		hash  [sha256.Size]byte
	)
	for {
		raw := make([]byte, signInBytes)
		randomBytes(raw)
		token = redact.SignInPrefix + base64.RawURLEncoding.EncodeToString(raw)
		hash = s.digest(token)
		if _, taken := s.byHash[hash]; !taken {
			break
		}
	}
	rec := &signIn{hash: hash, user: name, stamp: e.stamp, opened: now, used: now}
	s.byHash[hash] = rec
	return token, view(rec, users), nil
}

// count is the number of sign-ins of the user named name. The caller holds
// s.mu.
func (s *SignIns) count(name string) int {
	n := 0
	for _, rec := range s.byHash {
		if rec.user == name {
			n++
		}
	}
	return n
}

// dropOldest drops the sign-in that was unused the longest, and of two
// used at once the one opened first: of the user named name, or of every
// user when name is "". The caller holds s.mu.
func (s *SignIns) dropOldest(name string) {
	var oldest *signIn
	for _, rec := range s.byHash {
		if name != "" && rec.user != name {
			continue
		}
		if oldest == nil || rec.used.Before(oldest.used) ||
			rec.used.Equal(oldest.used) && rec.opened.Before(oldest.opened) {
			oldest = rec
		}
	}
	if oldest != nil {
		delete(s.byHash, oldest.hash)
	}
}

// Lookup returns the live sign-in of token and counts a use of it. It is
// false for a text that is no sign-in token, for one that was never
// issued, and for a sign-in that ended; what ended is dropped. The token
// is compared as its keyed hash, in constant time: nothing about a guess
// can be learned from how long the answer takes.
func (s *SignIns) Lookup(token string) (SignIn, bool) {
	if !SignInToken(token) {
		return SignIn{}, false
	}
	hash := s.digest(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	users := s.sync()
	rec, ok := s.byHash[hash]
	// The map is keyed by an HMAC the client cannot compute, so where a
	// guess falls in it tells nothing; the comparison that decides is in
	// constant time all the same, and runs when there is nothing to
	// compare with too.
	var none signIn
	against := &none
	if ok {
		against = rec
	}
	if !hmac.Equal(against.hash[:], hash[:]) || !ok {
		return SignIn{}, false
	}
	now := s.now()
	// sync has dropped what is not current; asked again, so that the one
	// check that lets a token in does not lean on it.
	if expired(rec, now) || !current(rec, users) {
		delete(s.byHash, hash)
		return SignIn{}, false
	}
	rec.used = now
	return view(rec, users), true
}

// live returns the record of in while its sign-in is in the store. The
// caller holds s.mu.
func (s *SignIns) live(in SignIn) (*signIn, bool) {
	if in.rec == nil {
		return nil, false
	}
	rec, ok := s.byHash[in.rec.hash]
	return rec, ok && rec == in.rec
}

// Touch counts a use of in and reports whether it is still live: an open
// event feed asks at each keep-alive, and ends when it is not.
func (s *SignIns) Touch(in SignIn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	users := s.sync()
	rec, ok := s.live(in)
	if !ok {
		return false
	}
	now := s.now()
	// current is redundant with sync, as in Lookup.
	if expired(rec, now) || !current(rec, users) {
		delete(s.byHash, rec.hash)
		return false
	}
	rec.used = now
	return true
}

// End ends in, for a sign-out. A sign-in that has ended already, and the
// zero SignIn, are left alone: it is safe to repeat.
func (s *SignIns) End(in SignIn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec, ok := s.live(in); ok {
		delete(s.byHash, rec.hash)
	}
}
