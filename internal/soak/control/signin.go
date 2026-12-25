package control

import (
	"context"
	"net/http"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// schedMe is the route that a sign-in token is tried on: every role reads it.
const schedMe = "/api/v1/me"

// Login opens a sign-in with the client's name and password, and returns its
// token and when it ends at the latest. The caller gives the token to the
// guard before any other use.
func (c *Client) Login(ctx context.Context) (token string, expires time.Time, err error) {
	r := clientRequest{op: "sign in", method: http.MethodPost, path: "/api/v1/login"}
	var res struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	a, err := c.ask(ctx, r, &res)
	if err == nil && res.Token == "" {
		err = r.unreadable(a.status, nil)
	}
	if err != nil {
		return "", time.Time{}, err
	}
	return res.Token, res.ExpiresAt, nil
}

// Logout ends the sign-in of token. One that has ended already is no error.
func (c *Client) Logout(ctx context.Context, token string) error {
	b := c.bearer(token)
	defer func() { c.limited.Add(b.RateLimited()) }()
	_, err := b.ask(ctx, clientRequest{op: "sign out", method: http.MethodPost, path: "/api/v1/logout"}, nil)
	return err
}

// GetBearer returns the status of a path that is asked for with a sign-in
// token, and with no name and password. A status is no error, whatever it is.
func (c *Client) GetBearer(ctx context.Context, token, path string) (status int, err error) {
	b := c.bearer(token)
	defer func() { c.limited.Add(b.RateLimited()) }()
	a, err := b.do(ctx, clientRequest{op: "read a page with a sign-in", method: http.MethodGet, path: path})
	return a.status, err
}

// bearer is c with a sign-in token in place of its name and password.
func (c *Client) bearer(token string) *Client {
	h := *c.HTTP
	h.Transport = clientBearer{base: h.Transport, token: token}
	return &Client{Base: c.Base, HTTP: &h, clock: c.clock}
}

// clientBearer sends every request with a sign-in token.
type clientBearer struct {
	base  http.RoundTripper // nil: http.DefaultTransport
	token string
}

// RoundTrip sends r with the token as its one credential.
func (b clientBearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	if b.base == nil {
		return http.DefaultTransport.RoundTrip(r)
	}
	return b.base.RoundTrip(r)
}

// signIn opens a sign-in of the viewer, which must be let in, and ends it,
// after which its token must be refused.
func (s *Scheduler) signIn(op *schedOp) {
	token, ok := s.open(op, s.o.Viewer)
	if !ok {
		return
	}
	s.present(op, s.o.Viewer, token, "admitted")
	if err := s.o.Viewer.Logout(op.ctx, token); err != nil {
		// It may live on: its token is not asked, since a server that lets it
		// in would be right.
		s.check(op, nil, "signed-out", schedKind(err), 0)
		s.signOut(op.ctx, s.o.Viewer, token)
		return
	}
	s.present(op, s.o.Viewer, token, "signed-out")
}

// signInRevoke replaces the hash of the editor's password by a new one of
// the same password, which ends the editor's sign-in and not the viewer's.
// The new hash stays, and the password goes on logging in. Whatever comes of
// it, no sign-in of it is left.
func (s *Scheduler) signInRevoke(op *schedOp) {
	editor, viewer := s.o.Editor, s.o.Viewer
	revoked, ok := s.open(op, editor)
	if !ok {
		return
	}
	defer s.signOut(op.ctx, editor, revoked) // it lives on when the edit fails
	other, ok := s.open(op, viewer)
	if !ok {
		return
	}
	defer s.signOut(op.ctx, viewer, other)

	hash, err := auth.HashPassword(editor.User.Password)
	if err != nil {
		s.edit(op, nil, "unchanged", "error")
		return
	}
	// The hash is in force until the next operation, or to the end of the run.
	s.guard(hash, s.clock.Now().Add(soak.HeldTokenLife))
	if !s.rewrite(op, schedSetPassword(editor.User.Name, hash)) {
		return
	}
	s.present(op, editor, revoked, "revoked")
	s.present(op, viewer, other, "admitted")
	if fresh, ok := s.open(op, editor); ok {
		defer s.signOut(op.ctx, editor, fresh)
		s.check(op, nil, "admitted", "admitted", 0)
	}
	// The new set of users remembers no login. The editor's is verified
	// again by now, and this is the viewer's, before several come at once.
	_ = viewer.Warm(op.ctx)
}

// open opens a sign-in of c's user and tells the guard its token. A login
// that fails is recorded, and gives false.
func (s *Scheduler) open(op *schedOp, c *Client) (token string, ok bool) {
	token, expires, err := c.Login(op.ctx)
	if err != nil {
		s.check(op, nil, "admitted", schedRefusal(err), 0)
		return "", false
	}
	s.guard(token, expires)
	return token, true
}

// present asks for a page with a sign-in token and records whether the
// server let it in as expected: "admitted", or the word of why it must
// refuse. The server does not say why, so each refusal has the expected word.
func (s *Scheduler) present(op *schedOp, c *Client, token, expect string) {
	got := ""
	switch status, err := c.GetBearer(op.ctx, token, schedMe); {
	case err != nil:
		got = schedKind(err)
	case status >= 200 && status <= 299:
		got = "admitted"
	case status == http.StatusUnauthorized && expect != "admitted":
		got = expect
	case status == http.StatusUnauthorized:
		got = "refused"
	default:
		got = clientStatusKind(status)
	}
	s.check(op, nil, expect, got, 0)
}

// signOut ends a sign-in, also when ctx has ended: the server would keep it
// for hours, and count it. One that fails ends by the server's limits.
func (s *Scheduler) signOut(ctx context.Context, c *Client, token string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), schedLetGoIn)
	defer cancel()
	_ = c.Logout(ctx, token)
}

// guard tells the guard of a secret that the schedule got or made, before
// anything else is done with it.
func (s *Scheduler) guard(secret string, until time.Time) {
	if s.o.Guard != nil {
		s.o.Guard.Add(secret, until)
	}
}

// schedRefusal is the word of a request that should have been let in:
// "refused" when its credentials were not, else the category of err.
func schedRefusal(err error) string {
	if status := schedStatus(err); status == http.StatusUnauthorized || status == http.StatusForbidden {
		return "refused"
	}
	return schedKind(err)
}

// schedSetPassword gives a user of the config another password hash.
func schedSetPassword(name, hash string) func(*yaml.Node) bool {
	return func(top *yaml.Node) bool {
		return schedSet(schedEntry(schedValue(top, "users"), name), "password", hash)
	}
}
