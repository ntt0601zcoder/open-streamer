package soak

import (
	"bytes"
	"errors"
	"net/url"
	"slices"
	"sync"
	"time"
)

// ErrGuard is the refusal of a line that holds a secret or a host path. It
// says no more, so it can go anywhere.
var ErrGuard = errors.New("soak: a record holds a secret or a host path")

// kindSecret is the guard's kind of a known secret. The other kinds are
// shapes: "pbkdf2-hash", "pem-key", "authorization", "home-path" and
// "layout-path".
const kindSecret = "secret"

// tokenKept is how long the guard still looks for a token after it expired.
const tokenKept = 2 * time.Hour

// Guard finds secrets and host paths in text: the values it was given, in
// clear and percent-encoded, and the shapes of guardShapes. It is safe for
// concurrent use.
type Guard struct {
	layout []string
	now    func() time.Time

	mu     sync.Mutex
	known  [][]byte // the fixed secrets, in every form
	tokens []guardToken
}

// guardToken is a secret that is forgotten after a time.
type guardToken struct {
	forms [][]byte
	until time.Time
}

// NewGuard returns a guard of the layout's paths and of secrets. An empty
// path or secret, which every text would hold, is left out.
func NewGuard(layout []string, secrets ...string) *Guard {
	g := &Guard{now: time.Now}
	for _, p := range layout {
		if p != "" {
			g.layout = append(g.layout, p)
		}
	}
	for _, s := range secrets {
		g.known = append(g.known, guardForms(s)...)
	}
	return g
}

// guardForms are the texts that show a secret: in clear, and escaped for a
// URL's query and path.
func guardForms(secret string) [][]byte {
	if secret == "" {
		return nil
	}
	forms := []string{secret, url.QueryEscape(secret), url.PathEscape(secret)}
	slices.Sort(forms)
	var out [][]byte
	for _, f := range slices.Compact(forms) {
		out = append(out, []byte(f))
	}
	return out
}

// Add makes a token known that was minted or signed while the soak runs. It
// is forgotten two hours after until, by the wall clock.
func (g *Guard) Add(secret string, until time.Time) {
	forms := guardForms(secret)
	if forms == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.forgetLocked()
	g.tokens = append(g.tokens, guardToken{forms: forms, until: until.Add(tokenKept)})
}

// forgetLocked drops the tokens whose time is over.
func (g *Guard) forgetLocked() {
	now := g.now()
	g.tokens = slices.DeleteFunc(g.tokens, func(t guardToken) bool { return now.After(t.until) })
}

// Find returns the kinds of what text holds and should not, sorted, each
// once, and nil when it is clean: "secret", "pbkdf2-hash", "pem-key",
// "authorization", "home-path", "layout-path". It is for the journal, the
// feed's data, webhook bodies and the soak's own lines.
func (g *Guard) Find(text []byte) []string { return g.find(text, true) }

// FindBody is Find for a body of the API and for /metrics: it never reports
// "authorization", whose shape a body may show masked. The kinds in allow
// are left out.
func (g *Guard) FindBody(body []byte, allow ...string) []string {
	return slices.DeleteFunc(g.find(body, false), func(k string) bool { return slices.Contains(allow, k) })
}

// Check returns ErrGuard when Find finds anything in line.
func (g *Guard) Check(line []byte) error {
	if len(g.Find(line)) > 0 {
		return ErrGuard
	}
	return nil
}

func (g *Guard) find(text []byte, headers bool) []string {
	kinds := guardShapes(text, g.layout, headers)
	if g.holdsSecret(text) {
		kinds = append(kinds, kindSecret)
	}
	slices.Sort(kinds)
	return slices.Compact(kinds)
}

// holdsSecret reports whether text holds a known secret in any form.
func (g *Guard) holdsSecret(text []byte) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.forgetLocked()
	holds := func(form []byte) bool { return bytes.Contains(text, form) }
	return slices.ContainsFunc(g.known, holds) ||
		slices.ContainsFunc(g.tokens, func(t guardToken) bool { return slices.ContainsFunc(t.forms, holds) })
}
