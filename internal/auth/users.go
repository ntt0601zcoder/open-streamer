package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// Role is what a user may do.
type Role string

// The roles: a viewer reads, an editor reads and writes.
const (
	Viewer Role = "viewer"
	Editor Role = "editor"
	// Token is the role of a user that may only mint play tokens (R-SE21).
	// It is outside the order of Viewer and Editor: Allows is false with it
	// on either side.
	Token Role = "token"
)

// Allows reports whether r may do what need may: an editor allows both
// viewer and editor, a viewer allows viewer. Token allows nothing and is
// allowed by nothing: a route takes a token user only by saying so itself
// (R-SE21). An unknown role allows nothing and is allowed by nothing.
func (r Role) Allows(need Role) bool {
	if need != Viewer && need != Editor {
		return false
	}
	switch r {
	case Editor:
		return true
	case Viewer:
		return need == Viewer
	case Token:
		return false
	default:
		return false
	}
}

// User is one entry of the users section of the config file.
type User struct {
	Name string
	Role Role
	Hash Hash
	// Streams, when not nil, are the only streams the user may mint a token
	// for. It limits minting only, not what the role allows otherwise.
	Streams []string
}

// The errors of Verify.
var (
	ErrBadCredentials = errors.New("auth: bad credentials")
	ErrBusy           = errors.New("auth: too many logins waiting")
)

// Verify's process-wide bounds: at most maxRunning PBKDF2 at once and at
// most maxWaiting callers queued behind them.
const (
	maxRunning = 2
	maxWaiting = 16
)

var (
	// verifyAdmit holds a place for each caller running or waiting.
	verifyAdmit = make(chan struct{}, maxRunning+maxWaiting)
	// verifyRun holds a place for each caller running PBKDF2.
	verifyRun = make(chan struct{}, maxRunning)
)

// rememberKey keys the remembered-login tags. It is made once per process
// and never leaves it.
var rememberKey = sync.OnceValue(func() []byte {
	k := make([]byte, 32)
	randomBytes(k)
	return k
})

type userEntry struct {
	role Role
	hash Hash
	str  string // hash.String(), for Equal
	// streams is User.Streams in order, for Equal; nil when absent.
	streams []string
	// mint is streams as a set, for MayMint; nil when absent.
	mint map[string]struct{}
	// stamp is what a sign-in of the user depends on (SignIns): a digest
	// of the role, the hash string and the streams list as a set.
	stamp [sha256.Size]byte
}

// Users is an immutable set of users, apart from the logins it remembers.
type Users struct {
	byName map[string]userEntry

	mu   sync.Mutex
	tags map[string][sha256.Size]byte // name → tag of its last verified password
}

// NewUsers refuses: a name not matching ^[a-z0-9][a-z0-9._-]{0,31}$, a
// duplicate name, a role other than viewer, editor or token, more than
// MaxUsers, a list without an editor (a token user is not one), a hash with
// no usable key, salt or iteration count, and a Streams that is empty but
// not nil, holds a name that is no stream name (spec.ValidName) or a
// repeat, or has more than spec.MaxStreams entries. It runs no PBKDF2. Its
// errors never contain a hash.
func NewUsers(list []User) (*Users, error) {
	if len(list) > MaxUsers {
		return nil, fmt.Errorf("auth: users: more than %d users", MaxUsers)
	}
	u := &Users{
		byName: make(map[string]userEntry, len(list)),
		tags:   make(map[string][sha256.Size]byte),
	}
	editor := false
	for i, usr := range list {
		if !validName(usr.Name) {
			return nil, fmt.Errorf("auth: users: user %d: name must match ^[a-z0-9][a-z0-9._-]{0,31}$", i+1)
		}
		if _, dup := u.byName[usr.Name]; dup {
			return nil, fmt.Errorf("auth: users: user %q appears twice", usr.Name)
		}
		switch usr.Role {
		case Editor:
			editor = true
		case Viewer, Token:
		default:
			return nil, fmt.Errorf("auth: users: user %q: role must be viewer, editor or token", usr.Name)
		}
		streams, mint, err := checkStreams(usr.Streams)
		if err != nil {
			return nil, fmt.Errorf("auth: users: user %q: streams: %w", usr.Name, err)
		}
		h := usr.Hash
		if h.Iterations < 1 || h.Iterations > MaxIterations || len(h.Salt) < minSaltBytes || len(h.Key) != KeyBytes {
			return nil, fmt.Errorf("auth: users: user %q: unusable password hash", usr.Name)
		}
		h = Hash{
			Iterations: h.Iterations,
			Salt:       append([]byte(nil), h.Salt...),
			Key:        append([]byte(nil), h.Key...),
		}
		e := userEntry{role: usr.Role, hash: h, str: h.String(), streams: streams, mint: mint}
		e.stamp = stampOf(e)
		u.byName[usr.Name] = e
	}
	if !editor {
		return nil, errors.New("auth: users: no editor")
	}
	return u, nil
}

// stampOf is the digest of what a sign-in of the user depends on: SHA-256
// over the role, the hash string, whether there is a streams list and its
// names in sorted order, each part ended by a 0x00, which none can hold.
// A reordered list is the same limit and the same stamp; a new hash of the
// same password is another one, since nothing tells it from a new
// password. It stays in the process, as the hash does.
func stampOf(e userEntry) [sha256.Size]byte {
	h := sha256.New()
	h.Write([]byte(e.role))
	h.Write([]byte{0})
	h.Write([]byte(e.str))
	h.Write([]byte{0})
	if e.streams == nil {
		h.Write([]byte{0})
	} else {
		h.Write([]byte{1})
		for _, s := range slices.Sorted(slices.Values(e.streams)) {
			h.Write([]byte(s))
			h.Write([]byte{0})
		}
	}
	var d [sha256.Size]byte
	h.Sum(d[:0])
	return d
}

// checkStreams checks a user's Streams and returns a copy of it and its
// set, both nil for a nil list.
func checkStreams(list []string) ([]string, map[string]struct{}, error) {
	if list == nil {
		return nil, nil, nil
	}
	switch {
	case len(list) == 0:
		return nil, nil, errors.New("lists no stream")
	case len(list) > spec.MaxStreams:
		return nil, nil, fmt.Errorf("%d streams, want at most %d", len(list), spec.MaxStreams)
	}
	set := make(map[string]struct{}, len(list))
	for i, s := range list {
		if !spec.ValidName(s) {
			return nil, nil, fmt.Errorf("entry %d is no stream name", i+1)
		}
		if _, dup := set[s]; dup {
			return nil, nil, fmt.Errorf("%q appears twice", s)
		}
		set[s] = struct{}{}
	}
	return slices.Clone(list), set, nil
}

// validName reports whether name matches ^[a-z0-9][a-z0-9._-]{0,31}$.
func validName(name string) bool {
	if len(name) == 0 || len(name) > 32 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case i > 0 && (c == '.' || c == '_' || c == '-'):
		default:
			return false
		}
	}
	return true
}

// Len is the number of users.
func (u *Users) Len() int { return len(u.byName) }

// Equal reports whether list has the same names with the same role, the
// same hash string and the same Streams (nil or not, in the same order) as
// u, in any order of the users.
func (u *Users) Equal(list []User) bool {
	if len(list) != len(u.byName) {
		return false
	}
	seen := make(map[string]struct{}, len(list))
	for _, usr := range list {
		e, ok := u.byName[usr.Name]
		if !ok || e.role != usr.Role || e.str != usr.Hash.String() {
			return false
		}
		if (e.streams == nil) != (usr.Streams == nil) || !slices.Equal(e.streams, usr.Streams) {
			return false
		}
		if _, dup := seen[usr.Name]; dup {
			return false
		}
		seen[usr.Name] = struct{}{}
	}
	return true
}

// MayMint reports whether the user named name may mint a token for stream:
// its role is Editor or Token, and its Streams is nil or holds the stream.
// An unknown name may not.
func (u *Users) MayMint(name, stream string) bool {
	e, ok := u.byName[name]
	if !ok {
		return false
	}
	switch e.role {
	case Editor, Token:
	case Viewer:
		return false
	default:
		return false
	}
	if e.mint == nil {
		return true
	}
	_, in := e.mint[stream]
	return in
}

// Info returns the role of the user named name and a copy of its Streams,
// nil when it has no list, whatever its role. An unknown name is false.
func (u *Users) Info(name string) (role Role, streams []string, ok bool) {
	e, ok := u.byName[name]
	if !ok {
		return "", nil, false
	}
	return e.role, slices.Clone(e.streams), true
}

// tag is HMAC-SHA-256(rememberKey, name ‖ 0x00 ‖ password). A valid name
// holds no 0x00, so the split is unambiguous.
func tag(name, password string) [sha256.Size]byte {
	m := hmac.New(sha256.New, rememberKey())
	m.Write([]byte(name))
	m.Write([]byte{0})
	m.Write([]byte(password))
	var t [sha256.Size]byte
	m.Sum(t[:0])
	return t
}

// Remembered reports a login this set has already verified: no PBKDF2,
// constant time in the password. It is never true for a wrong password.
func (u *Users) Remembered(name, password string) (Role, bool) {
	role, m := u.Recall(name, password)
	return role, m == Match
}

// Memory is what a set remembers of a name, for a presented password.
type Memory int

// The answers of Recall.
const (
	// Unknown: the set remembers no login of the name. The password may be
	// right or wrong: only Verify tells.
	Unknown Memory = iota
	// Match: the password is the one the set verified for the name.
	Match
	// Mismatch: the set remembers a login of the name, and the password is
	// another one. It is a wrong password: a set is immutable, so the hash
	// that verified the remembered password is still the name's hash, and a
	// user has one password.
	Mismatch
)

// Recall is Remembered that also tells a wrong password apart: no PBKDF2,
// constant time in the password, and one reading of the memory, so a login
// that is being remembered meanwhile is either Unknown or Match, never
// Mismatch for the right password.
//
// A changed password never meets the old memory: the users are immutable,
// so a new hash comes with a new set, which remembers nothing.
func (u *Users) Recall(name, password string) (Role, Memory) {
	got := tag(name, password)
	u.mu.Lock()
	want, has := u.tags[name]
	u.mu.Unlock()
	// Compare even when there is no tag, so the work does not depend on it.
	eq := hmac.Equal(got[:], want[:])
	e, ok := u.byName[name]
	switch {
	case !has || !ok:
		return "", Unknown
	case !eq:
		return "", Mismatch
	default:
		return e.role, Match
	}
}

// Verify runs PBKDF2 (against the dummy hash for an unknown name) and
// remembers a success, replacing the user's older remembered login. At
// most 2 run at once and at most 16 wait, in the whole process: the slots
// are package-level, not per Users, so replacing the user set on a reload
// neither resets the queue nor doubles the CPU. Beyond that it returns
// ErrBusy at once. A waiter whose ctx ends leaves the queue and gets
// ctx.Err().
func (u *Users) Verify(ctx context.Context, name, password string) (Role, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	select {
	case verifyAdmit <- struct{}{}:
	default:
		return "", ErrBusy
	}
	defer func() { <-verifyAdmit }()
	select {
	case verifyRun <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-verifyRun }()
	if err := ctx.Err(); err != nil {
		return "", err
	}

	e, known := u.byName[name]
	h := e.hash
	if !known {
		h = dummyHash()
	}
	if !h.Verify(password) || !known {
		return "", ErrBadCredentials
	}
	t := tag(name, password)
	u.mu.Lock()
	u.tags[name] = t
	u.mu.Unlock()
	return e.role, nil
}
