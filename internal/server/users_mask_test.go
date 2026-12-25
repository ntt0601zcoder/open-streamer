package server

import (
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
)

// hashTails are the salt and the key of usersYAML's hashes, made once: a
// hash made under auth.SetHashHook is counted by it.
var hashTails = sync.OnceValue(func() []string {
	return []string{hashOf(editorPW)[20:], hashOf(viewerPW)[20:]}
})

// noHash fails when text holds a password hash of usersYAML, or a part of
// one.
func noHash(t *testing.T, what, text string) {
	t.Helper()
	for _, s := range append([]string{"pbkdf2"}, hashTails()...) {
		assert.NotContains(t, text, s, what)
	}
}

// TestPutConfigKeepsUsers: the config editor's text holds the mask for
// each user's hash, and a PUT of it keeps the hashes. One that changes no
// user costs no login: the user set, with its remembered logins, stays.
func TestPutConfigKeepsUsers(t *testing.T) {
	s := testConfig(t, func(su *setup) { su.Text = baseText(streamYAML("cam", "{hls: true}")) })
	auth.WarmDummy()
	hashTails()
	require.Equal(t, http.StatusOK, s.do(http.MethodGet, "/api/v1/streams", "ops", "").code)
	require.Equal(t, http.StatusOK, s.do(http.MethodGet, "/api/v1/streams", "eye", "").code)
	var hashes atomic.Int64
	t.Cleanup(auth.SetHashHook(func(next func() []byte) []byte {
		hashes.Add(1)
		return next()
	}))
	users, file, gen := s.users.Load(), s.fileText(), s.generation("cam")
	get := func() string {
		t.Helper()
		res := s.do(http.MethodGet, "/api/v1/config", "ops", "")
		require.Equal(t, http.StatusOK, res.code)
		noHash(t, "GET config", res.body)
		return res.body
	}
	put := func(text string) {
		t.Helper()
		res := s.putConfig(text)
		require.Equal(t, http.StatusOK, res.code, res.body)
		noHash(t, "the answer", res.body)
	}

	shown := get()
	assert.Equal(t, 2, strings.Count(shown, `password: "xxxxx"`))
	put(shown)
	assert.Equal(t, file, s.fileText(), "written back as it was shown")

	// Edits elsewhere, a comment among the users included.
	edit := func(text string) string {
		return strings.Replace(strings.Replace(text, "users:\n", "users: # who may log in\n", 1), "hls: true", "hls: true, dash: true", 1)
	}
	put(edit(shown))
	file = edit(file)
	assert.Equal(t, file, s.fileText(), "only the edits and the hashes")
	assert.Same(t, users, s.users.Load(), "no user changed")
	for _, user := range []string{"ops", "eye"} {
		require.Equal(t, http.StatusOK, s.do(http.MethodGet, "/api/v1/streams", user, "").code)
	}
	assert.Zero(t, hashes.Load(), "every login is still remembered")
	assert.Equal(t, gen, s.generation("cam"))

	// eye becomes an editor and moves first: both keep their passwords.
	entry := func(name, role, password string) string {
		return "  - name: " + name + "\n    role: " + role + "\n    password: \"" + password + "\"\n"
	}
	was := entry("ops", "editor", "xxxxx") + entry("eye", "viewer", "xxxxx")
	text := get()
	require.Contains(t, text, was)
	put(strings.Replace(text, was, entry("eye", "editor", "xxxxx")+entry("ops", "editor", "xxxxx"), 1))
	assert.Contains(t, s.fileText(), entry("eye", "editor", hashOf(viewerPW))+entry("ops", "editor", hashOf(editorPW)))
	assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/api/v1/config", "eye", "").code, "eye reads the config now")
	assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/api/v1/config", "ops", "").code)
	noHash(t, "the log", s.logs.String())
}

// TestPutConfigRefusesUserMask: the mask for a user with no stored hash.
func TestPutConfigRefusesUserMask(t *testing.T) {
	s := testConfig(t, func(su *setup) { su.Text = baseText() })
	file := s.fileText()
	shown := shownText(t, file)
	for name, c := range map[string]struct{ text, want string }{
		"renamed": {strings.Replace(shown, "name: eye", "name: eve", 1), `users[1].password: user \"eve\": holds the redaction mask`},
		"new":     {strings.Replace(shown, "users:\n", "users:\n  - {name: new, role: token, password: xxxxx}\n", 1), `users[0].password: user \"new\": holds the redaction mask`},
		"twice":   {strings.Replace(shown, "users:\n", "users:\n  - {name: ops, role: token, password: xxxxx}\n", 1), `users[1].name: user \"ops\" appears twice`},
	} {
		t.Run(name, func(t *testing.T) {
			res := s.putConfig(c.text)
			assert.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
			assert.Contains(t, res.body, `"invalid_config"`)
			assert.Contains(t, res.body, c.want)
			noHash(t, "the answer", res.body)
			assert.Equal(t, file, s.fileText())
		})
	}
	noHash(t, "the log", s.logs.String())
}

// TestReloadUserMask: a file with the mask as a password, or with the hash
// glued to its key, is refused; neither the answer, nor the status a
// viewer reads, nor the log holds a hash.
func TestReloadUserMask(t *testing.T) {
	s := testConfig(t, func(su *setup) { su.Text = baseText() })
	file, users := s.fileText(), s.users.Load()
	for name, c := range map[string]struct{ text, want string }{
		"the mask":     {shownText(t, file), `users[0].password: user \"ops\": holds the redaction mask, not the secret; send the real value`},
		"a glued hash": {strings.Replace(file, "users:\n", "users:\n  - {name: x, role: viewer, password:"+hashOf(viewerPW)+"}\n", 1), "field password:xxxxx"},
	} {
		t.Run(name, func(t *testing.T) {
			s.handEdit(c.text)
			res := s.do(http.MethodPost, "/api/v1/reload", "ops", "")
			assert.Contains(t, []int{http.StatusBadRequest, http.StatusUnprocessableEntity}, res.code)
			assert.Contains(t, res.body, c.want)
			status := s.do(http.MethodGet, "/api/v1/config/status", "eye", "")
			assert.Contains(t, status.body, c.want)
			noHash(t, "the answer", res.body)
			noHash(t, "the status", status.body)
			assert.Same(t, users, s.users.Load())
			assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/api/v1/streams", "ops", "").code)
		})
	}
	noHash(t, "the log", s.logs.String())

	// The server does not start from such a file either.
	_, err := config.Parse([]byte(shownText(t, file)), config.Options{RequiredIterations: testIter})
	require.ErrorContains(t, err, "users[0].password: ")
}
