package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// maskHooks is TestMaskWebhooks' webhooks block: a target with a secret in
// its url, its secret and a header value, comment lines that hold more,
// a key written SECRET, and a file target.
const maskHooks = `webhooks:
  file_root: /var/log/os
  targets:
    - name: ops
      url: https://u:PW1@h/x?token=TK1
      secret: SECRETVALUE1 # was SECRETVALUE5
      headers: {Authorization: Bearer HV1}
      events: [stream.*, input.switched]
      streams: [cam]
      timeout_sec: 5
      #   secret: SECRETVALUE2
      # - secret = SECRETVALUE3
      # {name: a, secret: SECRETVALUE4}
      # client_secret: kept
    - name: other
      url: http://h2/in
      SECRET: SECRETVALUE6
    - name: audit
      file: /var/log/os/events.jsonl
      keep: 3
`

// maskHooksFlow is the same targets in flow form.
const maskHooksFlow = `webhooks: {file_root: /var/log/os, targets: [{name: ops, url: 'https://u:PW1@h/x?token=TK1', secret: SECRETVALUE1, headers: {Authorization: Bearer HV1}, events: [stream.*]}, {name: other, url: 'http://h2/in', SECRET: SECRETVALUE6}]} # secret: SECRETVALUE2
`

// hookSecrets are the secrets of maskHooks.
var hookSecrets = []string{"PW1", "TK1", "HV1", "SECRETVALUE1", "SECRETVALUE2", "SECRETVALUE3", "SECRETVALUE4", "SECRETVALUE5", "SECRETVALUE6"}

func TestMaskWebhooks(t *testing.T) {
	stream := "streams:\n  - name: cam\n    inputs:\n      - url: udp://239.0.0.1:1234\n"
	text := head() + maskHooks + stream
	want := head() + strings.NewReplacer(
		"https://u:PW1@h/x?token=TK1", "https://u:xxxxx@h/x?token=xxxxx",
		"secret: SECRETVALUE1 # was SECRETVALUE5", "secret: xxxxx # xxxxx",
		"{Authorization: Bearer HV1}", "{Authorization: xxxxx}",
		"#   secret: SECRETVALUE2", "#   secret: xxxxx",
		"# - secret = SECRETVALUE3", "# - secret = xxxxx",
		"# {name: a, secret: SECRETVALUE4}", "# {name: a, secret: xxxxx",
		"SECRET: SECRETVALUE6", "SECRET: xxxxx",
	).Replace(maskHooks) + stream
	out := checkMask(t, text, hookSecrets...)
	assert.Equal(t, shownUsers(want), string(out))
	// The names, file, events, streams and numbers are as written, and so
	// is a comment's client_secret: no secret is planted there, the row
	// pins the boundary of the secret entry.
	for _, kept := range []string{
		"name: ops", "headers: {Authorization: ", "events: [stream.*, input.switched]", "streams: [cam]",
		"timeout_sec: 5", "file: /var/log/os/events.jsonl", "keep: 3", "# client_secret: kept", "url: http://h2/in",
	} {
		assert.Contains(t, string(out), kept)
	}

	out = checkMask(t, head()+maskHooksFlow, hookSecrets...)
	assert.Contains(t, string(out), "'https://u:xxxxx@h/x?token=xxxxx', secret: xxxxx, headers: {Authorization: xxxxx}")
	assert.Contains(t, string(out), "SECRET: xxxxx}]} # secret: xxxxx\n")

	// The boundary of the comment rule: a token character before the key
	// keeps the line, but a quote, a '#' or a '.' (a key path, as the
	// server's error texts write one); a key that only starts with secret
	// is no key. (A lone pair at the line's start whose name reads
	// as a credential's is hidden by R-D11's rule b' whatever its name.)
	for line, want := range map[string]string{
		"# client_secret: SECRETVALUE7":      "# client_secret: SECRETVALUE7",
		"# note x.secret: SECRETVALUE7":      "# note x.secret: xxxxx",
		"# targets[0].secret: SECRETVALUE7":  "# targets[0].secret: xxxxx",
		"# client.SECRET = SECRETVALUE7":     "# client.SECRET = xxxxx",
		"# note x_secret: SECRETVALUE7":      "# note x_secret: SECRETVALUE7",
		"# note secrets: SECRETVALUE7":       "# note secrets: SECRETVALUE7",
		"# note secret-key: SECRETVALUE7":    "# note secret-key: SECRETVALUE7",
		"#secret: SECRETVALUE7":              "#secret: xxxxx",
		"# 'secret': SECRETVALUE7":           "# 'secret': xxxxx",
		"# \"Secret\" = SECRETVALUE7":        "# \"Secret\" = xxxxx",
		"# {a: 1, SECRET:SECRETVALUE7}":      "# {a: 1, SECRET: xxxxx",
		"# old secret: SECRETVALUE7 (gone)":  "# old secret: xxxxx",
		"# {a: 1, 'secret': SECRETVALUE7}":   "# {a: 1, 'secret': xxxxx",
		"# a #secret: SECRETVALUE7":          "# a #secret: xxxxx",
		"# {a: 1, \"secret\": SECRETVALUE7}": "# {a: 1, \"secret\": xxxxx",
	} {
		got, err := Mask([]byte(head() + line + "\n"))
		require.NoError(t, err, line)
		assert.Equal(t, shownUsers(head())+want+"\n", string(got), line)
	}
}

// hookStored is TestUnmaskWebhooks' stored config: two targets and two
// streams, every secret of each in clear.
func hookStored() string {
	return head() + `webhooks:
  file_root: /var/log/os
  targets:
    - name: ops
      url: https://u:PWD-0123@hooks.example/x?token=TOK-0123
      secret: SECRET-ops-0123456789
      headers: {Authorization: Bearer HDR-0123}
      events: [stream.*]
      streams: [cam]
    - name: audit
      file: /var/log/os/events.jsonl
streams:
  - name: cam
    inputs:
      - url: rtsp://admin:hunter2-pw@192.0.2.1/s
    outputs:
      srt: true
      srt_passphrase: srtpass-0123456789
  - name: plain
    inputs:
      - url: udp://239.0.0.1:1234
`
}

// The places of hookStored as Mask shows them, and in clear.
const (
	hookURL       = "https://u:PWD-0123@hooks.example/x?token=TOK-0123"
	hookURLShown  = "https://u:xxxxx@hooks.example/x?token=xxxxx"
	hookSecret    = "secret: SECRET-ops-0123456789"
	hookHdr       = "headers: {Authorization: Bearer HDR-0123}"
	hookHdrShown  = "headers: {Authorization: xxxxx}"
	hookSecretOps = "SECRET-ops-0123456789"
)

// hookRefusal is R-W8's text for the field of a target.
func hookRefusal(field string) string {
	return field + ": holds the redaction mask and the stored target has no one secret it stands for; send the real value"
}

func TestUnmaskWebhooks(t *testing.T) {
	stored := hookStored()
	parseOK(t, stored)
	shown := string(mustMask(t, stored))
	require.Contains(t, shown, hookURLShown)
	require.Contains(t, shown, "secret: xxxxx")
	require.Contains(t, shown, hookHdrShown)
	require.Contains(t, shown, "rtsp://admin:xxxxx@192.0.2.1/s")

	back, err := Unmask([]byte(shown), []byte(stored))
	require.NoError(t, err)
	assert.Equal(t, stored, string(back))
	// Without the shortcut every mask, of both sections, goes through its
	// resolver.
	back, err = UnmaskWith([]byte(shown), []byte(stored), nil)
	require.NoError(t, err)
	assert.Equal(t, stored, string(back))

	edit := func(s string, pairs ...string) string { return strings.NewReplacer(pairs...).Replace(s) }
	unmask := func(t *testing.T, sent string) string {
		t.Helper()
		out, err := Unmask([]byte(sent), []byte(stored))
		require.NoError(t, err)
		return string(out)
	}

	t.Run("kept", func(t *testing.T) {
		// The path and the query change on the same origin: the URL's
		// tokens are typed anew in clear, the header too (it is bound to
		// the URL's text); the secret's mask keeps the stored secret.
		moved := "https://u:PWD-0123@HOOKS.example:443/y?token=TOK-0123&v=2"
		sent := edit(shown, hookURLShown, moved, hookHdrShown, hookHdr)
		assert.Equal(t, edit(stored, hookURL, moved), unmask(t, sent))

		// The url's mask with events, streams or a file target's file
		// edited: every mask keeps its value.
		for _, pair := range [][2]string{
			{"events: [stream.*]", "events: [stream.*, input.*]"},
			{"streams: [cam]", "streams: [cam, plain]"},
			{"file: /var/log/os/events.jsonl", "file: /var/log/os/other.jsonl"},
		} {
			assert.Equal(t, edit(stored, pair[0], pair[1]), unmask(t, edit(shown, pair[0], pair[1])), pair[0])
		}

		// The secret typed anew, the header left masked: the new secret is
		// stored and the header kept.
		fresh := "secret: SECRET-new-0123456789"
		assert.Equal(t, edit(stored, hookSecret, fresh), unmask(t, edit(shown, "secret: xxxxx", fresh)))
	})

	t.Run("refused", func(t *testing.T) {
		ops := "webhooks.targets[0] (ops)"
		rows := []struct {
			name string
			sent string
			want []string
		}{
			{
				"another host", edit(shown, hookURLShown, "https://u:PWD-0123@evil.example/x?token=TOK-0123", hookHdrShown, hookHdr),
				[]string{hookRefusal(ops + ".secret")},
			},
			{
				"another port", edit(shown, hookURLShown, "https://u:PWD-0123@hooks.example:8443/x?token=TOK-0123", hookHdrShown, hookHdr),
				[]string{hookRefusal(ops + ".secret")},
			},
			{
				"http from https", edit(shown, hookURLShown, "http://u:PWD-0123@hooks.example/x?token=TOK-0123", hookHdrShown, hookHdr),
				[]string{hookRefusal(ops + ".secret")},
			},
			{
				"http on port 443", edit(shown, hookURLShown, "http://u:PWD-0123@hooks.example:443/x?token=TOK-0123", hookHdrShown, hookHdr),
				[]string{hookRefusal(ops + ".secret")},
			},
			{
				"the path changed, the header masked", edit(shown, hookURLShown, "https://u:PWD-0123@hooks.example/y?token=TOK-0123"),
				[]string{hookRefusal(ops + `.headers["Authorization"]`)},
			},
			{
				"a new target", edit(shown, "      file: /var/log/os/events.jsonl\n",
					"      file: /var/log/os/events.jsonl\n    - name: new\n      url: https://u:xxxxx@h/x?token=xxxxx\n      secret: xxxxx\n"),
				[]string{hookRefusal("webhooks.targets[2] (new).url"), hookRefusal("webhooks.targets[2] (new).secret")},
			},
			{
				"a renamed target", edit(shown, "    - name: ops\n      url:", "    - name: ops2\n      url:"),
				[]string{
					hookRefusal("webhooks.targets[0] (ops2).url"), hookRefusal("webhooks.targets[0] (ops2).secret"),
					hookRefusal(`webhooks.targets[0] (ops2).headers["Authorization"]`),
				},
			},
			{"a header's name", edit(shown, hookHdrShown, "headers: {xxxxx: xxxxx}"), []string{hookRefusal(ops)}},
			{"a masked URL in a header's value", edit(shown, hookHdrShown, "headers: {Authorization: 'Bearer https://u:xxxxx@h/'}"), []string{hookRefusal(ops)}},
			{"the whole headers value", edit(shown, hookHdrShown, "headers: xxxxx"), []string{hookRefusal(ops)}},
			{"in events", edit(shown, "events: [stream.*]", "events: [xxxxx]"), []string{hookRefusal(ops)}},
			{"in streams", edit(shown, "streams: [cam]", "streams: [xxxxx]"), []string{hookRefusal(ops)}},
			{"in file", edit(shown, "file: /var/log/os/events.jsonl", "file: xxxxx"), []string{hookRefusal("webhooks.targets[1] (audit)")}},
			{"as a key", edit(shown, "events: [stream.*]", "xxxxx: [stream.*]"), []string{hookRefusal(ops)}},
			{"as the name", edit(shown, "    - name: ops\n      url:", "    - name: xxxxx\n      url:"), []string{hookRefusal("webhooks.targets[0] (xxxxx)")}},
			{
				"a header's mask without a url", edit(shown, "      file: /var/log/os/events.jsonl\n", "      file: /var/log/os/events.jsonl\n      headers: {X-K: xxxxx}\n"),
				[]string{hookRefusal(`webhooks.targets[1] (audit).headers["X-K"]`)},
			},
			{
				"a target that is the mask", edit(shown, "    - name: audit\n      file: /var/log/os/events.jsonl\n", "    - xxxxx\n"),
				[]string{hookRefusal("webhooks.targets[1]")},
			},
			{
				"a refusal in each section", edit(shown,
					hookURLShown, "https://u:PWD-0123@evil.example/x?token=TOK-0123", hookHdrShown, hookHdr,
					"  - name: plain\n", "  - name: cam2\n    inputs:\n      - url: rtsp://admin:xxxxx@192.0.2.9/s\n  - name: plain\n"),
				[]string{refusal("streams[1] (cam2)", "inputs[0].url"), hookRefusal(ops + ".secret")},
			},
		}
		for _, r := range rows {
			require.NotEqual(t, shown, r.sent, r.name)
			got := unmaskErrors(t, r.sent, stored)
			assert.Equal(t, r.want, got, r.name)
			for _, g := range got {
				for _, s := range []string{"PWD-0123", "TOK-0123", "HDR-0123", hookSecretOps, "hooks.example", "evil.example", "https://"} {
					assert.NotContains(t, g, s, r.name)
				}
			}
		}
	})

	t.Run("streams resolve with the targets", func(t *testing.T) {
		// A stream's mask and a target's mask in one write, the target's
		// events edited.
		sent := edit(shown, "events: [stream.*]", "events: ['*']")
		assert.Equal(t, edit(stored, "events: [stream.*]", "events: ['*']"), unmask(t, sent))
	})

	t.Run("re-encoded", func(t *testing.T) {
		// A secret's mask that cannot be written in place (a flow mapping
		// whose header value is in double quotes after an escape): the
		// document goes through the node tree, and every mask resolves.
		sent := edit(shown, hookHdrShown, "headers: {Authorization: \"xxxxx\", X-Note: \"a\\tb\"}")
		out := unmask(t, sent)
		assert.Contains(t, out, "Bearer HDR-0123")
		assert.Contains(t, out, hookSecretOps)
		assert.Contains(t, out, hookURL)
		assert.NotContains(t, out, "xxxxx")
	})
}

func TestUnmaskWebhooksSameSlice(t *testing.T) {
	stored := []byte(hookStored())
	sent := []byte(strings.Replace(hookStored(), "events: [stream.*]", "events: ['*']", 1))
	out, err := Unmask(sent, stored)
	require.NoError(t, err)
	assert.True(t, sameSlice(out, sent), "a text without a mask is returned as it is")

	shown := mustMask(t, string(stored))
	out, err = Unmask(shown, stored)
	require.NoError(t, err)
	assert.True(t, sameSlice(out, stored), "Mask(stored) is stored")

	// What unresolved sees of the webhooks section, against the stored
	// document.
	kept := tree(stored)
	c, r := resolveAll(tree(shown), kept)
	assert.NotEmpty(t, c)
	assert.Empty(t, r)
	c, r = resolveWebhooks(tree(shown), kept)
	assert.Len(t, c, 3, "the url, the secret and the header")
	assert.Empty(t, r)
	assert.False(t, unresolved(stored, kept))
	assert.True(t, unresolved(shown, kept), "masks that would be resolved")
	assert.True(t, unresolved([]byte(hookText("", "{name: new, url: 'https://u:xxxxx@h/'}")), kept), "a mask that would be refused")
	assert.True(t, unresolved([]byte(hookText("", "{name: ops, url: 'https://h/', secret: xxxxx}")), nil), "nothing stored")
	assert.False(t, unresolved([]byte(head()+"webhooks: {file_root: xxxxx}\n"), kept), "a mask where Unmask does not look")
}

func TestSameOrigin(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"https://H/a", "https://h:443/b", true},
		{"https://h/a?x=1", "https://h/b?y=2", true},
		{"https://u:pw@h/a", "https://v:other@h/a", true},
		{"https://u:pw@h/a", "https://h/a", true},
		{"HTTPS://h/a", "https://h/a", true},
		{"http://h", "http://h:80/", true},
		{"http://[::1]:8080/a", "http://[::1]:8080/b", true},
		{"http://h", "https://h", false},
		{"http://h:8080", "http://h", false},
		{"https://h:8443/a", "https://h/a", false},
		{"https://h/a", "https://g/a", false},
		{"https://h.example/a", "https://h.example.evil/a", false},
		{"https://K/a", "https://k/a", false},
		{"https://h/a", "", false},
		{"", "", false},
		{"https:///a", "https:///a", false},
		{"http://h:x/", "http://h:x/", false},
		{"http://h:443/a", "https://h/a", false},
		{"http://h:8080/", "https://h:8080/", false},
		{"https://h/a", "https://h/%zz", false},
		{"ftp://h/a", "ftp://H/b", true},
	} {
		assert.Equal(t, c.same, sameOrigin(c.a, c.b), "%q %q", c.a, c.b)
		assert.Equal(t, c.same, sameOrigin(c.b, c.a), "%q %q", c.b, c.a)
	}
}

// Two stored targets of one name on the same origin with different
// secrets: the mask stands for no one of them.
func TestUnmaskWebhooksTwoSecrets(t *testing.T) {
	stored := hookText("",
		"{name: ops, url: 'https://hooks.example/a', secret: SECRET-one-0123456789}",
		"{name: ops, url: 'https://hooks.example/b', secret: SECRET-two-0123456789}")
	sent := hookText("", "{name: ops, url: 'https://hooks.example/a', secret: xxxxx}")
	assert.Equal(t, []string{hookRefusal("webhooks.targets[0] (ops).secret")}, unmaskErrors(t, sent, stored))
	// One secret on that origin, the other elsewhere: it stands for that one.
	stored = hookText("",
		"{name: ops, url: 'https://hooks.example/a', secret: SECRET-one-0123456789}",
		"{name: ops, url: 'https://other.example/b', secret: SECRET-two-0123456789}")
	out, err := Unmask([]byte(sent), []byte(stored))
	require.NoError(t, err)
	assert.Contains(t, string(out), "secret: SECRET-one-0123456789}")
}

// A key of secretKeys that extends another is found: every key is tried
// at each place (restAt). The list is extended for this test only.
func TestPassRestsLongerKey(t *testing.T) {
	was := secretKeys
	t.Cleanup(func() { secretKeys = was })
	secretKeys = append(slices.Clone(was), "secret_key")
	var got []string
	line := "# secret_key: V1, x secret = V2"
	for _, r := range passRests(line) {
		got = append(got, line[r.at:r.end])
	}
	assert.Equal(t, []string{" V1, x secret = V2"}, got)
	line = "# a secret_key = V1"
	got = got[:0]
	for _, r := range passRests(line) {
		got = append(got, line[r.at:r.end])
	}
	assert.Equal(t, []string{" V1"}, got)
}
