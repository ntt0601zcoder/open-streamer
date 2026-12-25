package control

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

// cbSignIns is a world whose scheduler has a guard, and whose fake checks
// that the guard knows each token by the time that it is first used.
func cbSignIns(t *testing.T) (*cbWorld, *Scheduler, *soak.Guard) {
	t.Helper()
	w := cbNewWorld(t)
	// The guard forgets by the wall clock, which a hash's time is held to.
	w.clock.Advance(max(0, time.Since(cbT0)))
	o := w.options(1)
	guard := soak.NewGuard(nil)
	o.Guard = guard
	known := func() {
		for _, r := range w.api.Requests() {
			if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
				assert.Contains(t, guard.Find([]byte(token)), "secret")
			}
		}
	}
	w.before["GET /api/v1/me"] = known
	s := w.scheduler(o)
	t.Cleanup(func() {
		known()
		for _, r := range w.recorded.All() {
			line, err := json.Marshal(r)
			require.NoError(t, err)
			require.Empty(t, guard.Find(line))
		}
	})
	return w, s, guard
}

// cbAsked are the requests of a world that carry a token or open a sign-in,
// each with its user and the status of its answer.
func cbAsked(w *cbWorld) []string {
	var out []string
	for _, r := range w.api.Requests() {
		if r.Bearer || r.Path == "/api/v1/login" {
			out = append(out, r.Method+" "+strings.TrimPrefix(r.Path, "/api/v1/")+" "+r.User+" "+http.StatusText(r.Status))
		}
	}
	return out
}

func TestSignInRound(t *testing.T) {
	w, s, _ := cbSignIns(t)
	begin := w.clock.Now()
	w.operate(s, "sign-in")
	require.Equal(t, []string{
		"POST login soak-viewer OK", "GET me soak-viewer OK", "POST logout soak-viewer No Content", "GET me  Unauthorized",
	}, cbAsked(w))
	require.Equal(t, []soak.Event{
		{At: begin, Row: "sign-in", Kind: "check", Expect: "admitted", Got: "admitted"},
		{At: begin, Row: "sign-in", Kind: "check", Expect: "signed-out", Got: "signed-out"},
	}, w.events("check", ""))
	require.Len(t, w.events("op", "sign-in"), 2)
	require.Zero(t, w.api.SignIns())

	for name, c := range map[string]struct {
		set  func(w *cbWorld)
		want []string
		left int
	}{
		"a login that is refused": {
			func(w *cbWorld) { w.cases.signIn = cbStatus(http.StatusUnauthorized) }, []string{"admitted>refused"}, 0,
		},
		"a login that fails": {
			func(w *cbWorld) { w.cases.signIn = cbStatus(http.StatusServiceUnavailable) }, []string{"admitted>http-5xx"}, 0,
		},
		"a login without a token": {
			func(w *cbWorld) { w.cases.signIn = cbStatus(http.StatusOK) }, []string{"admitted>parse"}, 0,
		},
		"a token that is no sign-in's": {
			func(w *cbWorld) {
				w.cases.signIn = func(rw http.ResponseWriter, _ *http.Request) {
					token := w.api.SignIn(soaktest.Viewer)
					w.api.SignOut(token)
					cbJSON(rw, 200, map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour)})
				}
			}, []string{"admitted>refused", "signed-out>signed-out"}, 0,
		},
		"a page that fails": {
			func(w *cbWorld) { w.refuse["GET /api/v1/me"] = http.StatusBadGateway }, []string{"admitted>http-5xx", "signed-out>signed-out"}, 0,
		},
		"a refusal that is not about the token": {
			func(w *cbWorld) {
				// The sign-in lives on, since the fake answers one that has
				// ended with a 401 before any handler.
				w.cases.signOut = func(rw http.ResponseWriter, _ *http.Request) {
					w.mu.Lock()
					w.refuse["GET /api/v1/me"] = http.StatusForbidden
					w.mu.Unlock()
					rw.WriteHeader(http.StatusNoContent)
				}
			}, []string{"admitted>admitted", "signed-out>http-4xx"}, 1,
		},
		"a sign-out that ends nothing": {
			func(w *cbWorld) { w.cases.signOut = cbStatus(http.StatusNoContent) }, []string{"admitted>admitted", "signed-out>admitted"}, 1,
		},
		"a sign-out that fails": {
			func(w *cbWorld) { w.cases.signOut = cbStatus(http.StatusInternalServerError) }, []string{"admitted>admitted", "signed-out>http-5xx"}, 1,
		},
	} {
		w, s, _ := cbSignIns(t)
		w.mu.Lock()
		c.set(w)
		w.mu.Unlock()
		w.operate(s, "sign-in")
		require.Equal(t, c.want, cbPairs(w.events("check", "")), name)
		require.Equal(t, c.left, w.api.SignIns(), name)
	}

	// A run that ends while the token is asked signs out all the same.
	w, s, _ = cbSignIns(t)
	ctx, end := context.WithCancel(context.Background())
	w.before["GET /api/v1/me"] = end
	w.drive(s, w.beginIn(ctx, s, "sign-in"))
	require.Zero(t, w.api.SignIns())
	require.Empty(t, w.events("check", ""))
}

// cbStatus answers every request with a status and an empty document.
func cbStatus(status int) http.HandlerFunc {
	return func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = rw.Write([]byte("{}"))
		}
	}
}

func TestSignInRevoke(t *testing.T) {
	w, s, guard := cbSignIns(t)
	standing := w.api.SignIn(soaktest.Viewer) // of the hourly check
	guard.Add(standing, time.Now().Add(time.Hour))
	hashed := func(w *cbWorld, name string) string {
		w.mu.Lock()
		defer w.mu.Unlock()
		users := w.config().Users
		return users[slices.IndexFunc(users, func(u cbUser) bool { return u.Name == name })].Password
	}
	guarded := false
	w.after["PUT /api/v1/config"] = func() { guarded = len(guard.Find([]byte("x "+hashed(w, "soak-editor")+" x"))) > 0 }
	before := w.api.SignIns()
	w.operate(s, "sign-in-revoke")
	require.Equal(t, before, w.api.SignIns())
	require.Equal(t, []string{"unchanged>unchanged"}, cbPairs(w.events("edit", "")))
	require.Equal(t, []string{"revoked>revoked", "admitted>admitted", "admitted>admitted"}, cbPairs(w.events("check", "")))
	require.Equal(t, []string{
		"POST login soak-editor OK", "POST login soak-viewer OK",
		"GET me  Unauthorized", "GET me soak-viewer OK", "POST login soak-editor OK",
	}, cbAsked(w)[:5])
	require.True(t, guarded)
	// The viewer's password is verified once more, which nothing recorded:
	// the server has forgotten every login, and several come at once.
	asked := w.api.Requests()
	put := slices.IndexFunc(asked, func(r soaktest.Request) bool { return r.Method == http.MethodPut })
	require.True(t, slices.ContainsFunc(asked[put:], func(r soaktest.Request) bool {
		return r.Path == "/api/v1/me" && r.User == "soak-viewer" && !r.Bearer && r.Status == http.StatusOK
	}), "the viewer's login is warm again")

	// The hash is another one of the same password, at the server's rounds,
	// and it stays; the viewer's is what it was.
	hash := hashed(w, "soak-editor")
	require.NotEqual(t, cbHash, hash)
	parsed, err := auth.ParseHash(hash, auth.Iterations)
	require.NoError(t, err)
	require.Equal(t, auth.Iterations, parsed.Iterations)
	require.True(t, parsed.Verify(soaktest.Editor.Password))
	require.Equal(t, cbHash, hashed(w, "soak-viewer"))
	status, err := s.o.Viewer.GetBearer(w.ctx, standing, "/api/v1/me")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, "a sign-in that is not its own goes on")
	// The guard knows the hash itself, and not its shape alone.
	require.Contains(t, guard.Find([]byte(hash)), "secret")

	for name, c := range map[string]struct {
		set   func(w *cbWorld)
		edits []string
		want  []string
	}{
		"a sign-in that lives on": {
			func(w *cbWorld) { w.cases.keepSignIns = true },
			[]string{"unchanged>unchanged"},
			[]string{"revoked>admitted", "admitted>admitted", "admitted>admitted"},
		},
		"another user's that ends too": {
			func(w *cbWorld) { w.after["PUT /api/v1/config"] = func() { w.api.EndSignIns("") } },
			[]string{"unchanged>unchanged"},
			[]string{"revoked>revoked", "admitted>refused", "admitted>admitted"},
		},
		"an edit that is refused": {
			func(w *cbWorld) { w.refuse["PUT /api/v1/config"] = http.StatusUnprocessableEntity },
			[]string{"unchanged>http-4xx"},
			nil,
		},
		"a password that logs in no more": {
			func(w *cbWorld) {
				w.after["PUT /api/v1/config"] = func() {
					w.mu.Lock()
					defer w.mu.Unlock()
					w.cases.signIn = cbStatus(http.StatusUnauthorized)
				}
			},
			[]string{"unchanged>unchanged"},
			[]string{"revoked>revoked", "admitted>admitted", "admitted>refused"},
		},
	} {
		w, s, _ := cbSignIns(t)
		w.mu.Lock()
		c.set(w)
		w.mu.Unlock()
		w.operate(s, "sign-in-revoke")
		require.Equal(t, c.edits, cbPairs(w.events("edit", "")), name)
		require.Equal(t, c.want, cbPairs(w.events("check", "")), name)
		require.Zero(t, w.api.SignIns(), name)
	}

	// The second login fails: the first sign-in is ended, and nothing edited.
	w, s, _ = cbSignIns(t)
	w.mu.Lock()
	w.cases.signIn = func(rw http.ResponseWriter, r *http.Request) {
		if name, _, _ := r.BasicAuth(); name == soaktest.Viewer.Name {
			cbJSON(rw, http.StatusInternalServerError, nil)
			return
		}
		cbJSON(rw, 200, map[string]any{"token": w.api.SignIn(soaktest.Editor), "expires_at": time.Now().Add(time.Hour)})
	}
	w.mu.Unlock()
	w.operate(s, "sign-in-revoke")
	require.Equal(t, []string{"admitted>http-5xx"}, cbPairs(w.events("check", "")))
	require.Zero(t, w.api.SignIns())
	require.Empty(t, w.requests(http.MethodPut))

	// A password that cannot be hashed.
	w, s, _ = cbSignIns(t)
	defer auth.SetHashHook(func(func() []byte) []byte { return nil })()
	w.operate(s, "sign-in-revoke")
	require.Equal(t, []string{"unchanged>error"}, cbPairs(w.events("edit", "")))
	require.Zero(t, w.api.SignIns())
}

// TestClientSignIn: the three requests of a sign-in on a client of its own.
func TestClientSignIn(t *testing.T) {
	limit := true
	api := soaktest.NewAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/me": func(rw http.ResponseWriter, _ *http.Request) {
			if limit {
				limit = false
				rw.Header().Set("Retry-After", "1")
				rw.WriteHeader(http.StatusTooManyRequests)
				return
			}
			cbJSON(rw, 200, map[string]string{"name": "x"})
		},
	})
	c := NewClient(api.URL, soak.User(soaktest.Viewer))
	token, expires, err := c.Login(t.Context())
	require.NoError(t, err)
	require.True(t, auth.SignInToken(token))
	require.WithinDuration(t, time.Now().Add(auth.SignInLife), expires, time.Minute)
	status, err := c.GetBearer(t.Context(), token, "/api/v1/me")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, "a 429 is tried again")
	require.Equal(t, uint64(1), c.RateLimited(), "and counted as the client's")
	require.NoError(t, c.Logout(t.Context(), token))
	require.NoError(t, c.Logout(t.Context(), token), "it is safe to repeat")
	status, err = c.GetBearer(t.Context(), token, "/api/v1/me")
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, status)
	for _, r := range api.Requests()[1:] {
		require.True(t, r.Bearer, "no password goes with a token")
	}
	require.Eventually(t, func() bool { return api.OpenConns() == 0 }, 5*time.Second, time.Millisecond, "no connection is left")

	// No error has the token, the password or the address.
	bad := NewClient("http://127.0.0.1:1", soak.User(soaktest.Viewer))
	_, _, err = bad.Login(t.Context())
	require.EqualError(t, err, "control: sign in: refused")
	require.EqualError(t, bad.Logout(t.Context(), token), "control: sign out: refused")
	_, err = bad.GetBearer(t.Context(), token, "/api/v1/me")
	require.EqualError(t, err, "control: read a page with a sign-in: refused")
}
