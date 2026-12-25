package config

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// userHash is a well-formed hash that differs for every n.
func userHash(n int) string {
	return auth.Hash{
		Iterations: 1000,
		Salt:       fmt.Appendf(nil, "salt-%011d", n),
		Key:        []byte(fmt.Sprintf("key-%028d", n)),
	}.String()
}

// usersStored is a config with three users, their hashes in double quotes,
// plain and in single quotes, with comments and a blank line.
func usersStored() string {
	return `# the config
version: 1 # one
users:
  # the operator
  - name: ops
    role: editor   # writes
    password: "` + userHash(1) + `"

  - {name: eye, role: viewer, password: ` + userHash(2) + `}
  - name: 'mint'
    password: '` + userHash(3) + `'
    role: token
    streams: [cam]
`
}

// userRefusal is resolveUsers' text for users[i], who being `user "x": `.
func userRefusal(i int, who string) string {
	return fmt.Sprintf("users[%d].password: %sholds the redaction mask and no password hash is stored for that name; send the real value", i, who)
}

func TestMaskUsers(t *testing.T) {
	text := usersStored()
	parseOK(t, text)
	want := strings.NewReplacer(userHash(1), redact.Mask, userHash(2), redact.Mask, userHash(3), redact.Mask).Replace(text)
	out := checkMask(t, text, userHash(1), userHash(2), userHash(3), "pbkdf2")
	assert.Equal(t, want, string(out), "only the three scalars change")

	t.Run("shapes", func(t *testing.T) {
		h := userHash(4)
		user := func(password string) string {
			return "version: 1\nusers:\n  - name: ops\n    role: editor\n    " + password + "\n"
		}
		for name, text := range map[string]string{
			"another case":      user("PassWord: " + h),
			"a quoted key":      user(`"password": '` + h + `'`),
			"a literal block":   user("password: |-\n      " + h),
			"a folded block":    user("password: >-\n      " + h),
			"an escape":         user(`password: "` + strings.Replace(h, "$", `\x24`, 1) + `"`),
			"a tag":             user("password: !!str " + h),
			"an anchor":         user("password: &h " + h + "\n    was: *h"),
			"an alias":          "old: &h " + h + "\n" + user("password: *h"),
			"an aliased user":   "old: &u {name: ops, role: editor, password: " + h + "}\nversion: 1\nusers: [*u]\n",
			"a merge key":       "old: &u {password: " + h + "}\nversion: 1\nusers:\n  - <<: *u\n    name: ops\n",
			"base64":            user("password: !!binary cGJrZGYyLXNoYTI1NiQx"),
			"a list":            user("password: [" + h + "]"),
			"a plaintext":       user("password: hunter2-pw"),
			"JSON":              `{"version": 1, "users": [{"name": "ops", "role": "editor", "password": "` + h + `"}]}`,
			"CRLF":              strings.ReplaceAll(user("password: "+h), "\n", "\r\n"),
			"outside the users": "password: " + h + "\n" + user("password: "+h),
		} {
			t.Run(name, func(t *testing.T) {
				checkMask(t, text, h, h[len(h)-20:], "cGJrZGYyLXNoYTI1NiQx", "hunter2-pw")
			})
		}
	})
}

// A hash in a comment: beside the key the comment goes whole; anywhere
// else what follows password: goes, and a hash by itself.
func TestMaskUsersComments(t *testing.T) {
	h := userHash(9)
	for line, want := range map[string]string{
		"# password: " + h:                              "# password: xxxxx",
		"#password: '" + h + "'":                        "#password: xxxxx",
		"#    password = " + h + " # was":               "#    password = xxxxx",
		"# - {name: old, password: " + h + "}":          "# - {name: old, password: xxxxx",
		"# - {name: old, password: hunter2-pw}":         "# - {name: old, password: xxxxx",
		"# users[0].password: " + h:                     "# users[0].password: xxxxx",
		"# the old one " + h + ", until May":            "# the old one xxxxx, until May",
		"# " + h[:len(h)-30]:                            "# xxxxx",
		"# (" + h + ") and '" + h + "'":                 "# (xxxxx) and 'xxxxx'",
		"# see http://h/a " + h:                         "# see http://h/a xxxxx",
		"# the password of ops is in the vault":         "# the password of ops is in the vault",
		"# old_password: kept":                          "# old_password: kept",
		"# http://h/x?password=PW-0123&a=1":             "# http://h/x?password=xxxxx&a=1",
		"# http://h/x?a=1;password=PW-0123&b=2":         "# http://h/x?a=1;password=xxxxx&b=2",
		"# http://h/a\u00a0;password=PW-0123":           "# http://h/a%C2%A0;password=xxxxx",
		"# ;password = hunter2-pw":                      "# ;password = xxxxx",
		"# ;password=hunter2-pw":                        "# ;password= xxxxx",
		"#;password=hunter2-pw":                         "#;password= xxxxx",
		"# ?password=hunter2-pw":                        "# ?password= xxxxx",
		"# cam?password=PW-0123":                        "# cam?password= xxxxx",
		"# see http://h/a ;password = hunter2-pw":       "# see http://h/a%20;password%20=xxxxx",
		"# the form is pbkdf2-sha256$600000$<salt>$<k>": "# the form is pbkdf2-sha256$600000$<salt>$<k>",
	} {
		t.Run(line, func(t *testing.T) {
			text := usersStored() + line + "\n"
			out := string(checkMask(t, text, h, h[len(h)-20:], userHash(1), "hunter2-pw", "PW-0123"))
			assert.Equal(t, string(mustMask(t, usersStored()))+want+"\n", out)
		})
	}

	// Beside the value, of a block and of a flow mapping, and where the
	// parser drops the comment.
	for name, text := range map[string]string{
		"beside the value":     "version: 1\nusers:\n  - name: ops\n    password: " + userHash(1) + " # was hunter2-pw\n",
		"beside a quoted one":  "version: 1\nusers:\n  - name: ops\n    password: \"" + userHash(1) + "\" # " + h + "\n",
		"beside the key":       "version: 1\nusers:\n  - name: ops\n    password: # " + h + "\n      " + userHash(1) + "\n",
		"after a flow mapping": "version: 1\nusers:\n  - {name: ops, password: " + userHash(1) + "} # " + h + "\n",
		"in a flow mapping":    "version: 1\nusers:\n  - {name: ops, # " + h + "\n     password: " + userHash(1) + "}\n",
		"after the list":       "version: 1\nusers: [ # " + h + "\n  {name: ops, password: " + userHash(1) + "}]\n",
	} {
		t.Run(name, func(t *testing.T) {
			checkMask(t, text, h, userHash(1), "hunter2-pw")
		})
	}
}

// A '#' inside a single-quoted scalar starts no comment, so what follows it
// is judged as the scalar's value, and the text keeps its form: its blank
// lines, its quotes. After the scalar a comment is one again.
func TestMaskHashInSingleQuotes(t *testing.T) {
	text := usersStored() + "\npolicies:\n  - code: geo\n    description: 'the # password: rule, it''s # headers: too'\n\n" +
		"  - code: other\n    description: 'over # password: two\n      lines # secret: x'\n"
	want := string(mustMask(t, usersStored())) + strings.TrimPrefix(text, usersStored())
	out := string(checkMask(t, text, userHash(1)))
	assert.Equal(t, want, out)
	back, err := UnmaskWith([]byte(out), []byte(text), nil)
	require.NoError(t, err)
	assert.Equal(t, text, string(back))

	// The comment beside one, and a URL's secret inside one, stay hidden.
	text = head() + "policies:\n  - code: geo\n    description: 'a # password: rule' # password: hunter2-pw\n" +
		"  - code: b\n    description: 'rtsp://u:PW-0123@h/s # password: rule'# rtsp://u:PW-0123@h/s\n"
	out = string(checkMask(t, text, "hunter2-pw", "PW-0123"))
	assert.Contains(t, out, "description: 'a # password: rule' # password: xxxxx\n")
}

func TestUnmaskUsers(t *testing.T) {
	stored := usersStored()
	shown := string(mustMask(t, stored))
	edit := func(s string, pairs ...string) string { return strings.NewReplacer(pairs...).Replace(s) }

	// Without the shortcut every mask goes through the resolver.
	back, err := UnmaskWith([]byte(shown), []byte(stored), nil)
	require.NoError(t, err)
	assert.Equal(t, stored, string(back))

	const flowEye = "{name: eye, role: viewer, password: xxxxx}"
	for name, c := range map[string]struct{ sent, want string }{
		"a comment and a role change": {
			edit(shown, "# the operator", "# the night shift", "role: viewer", "role: editor"),
			edit(stored, "# the operator", "# the night shift", "role: viewer", "role: editor"),
		},
		"reordered, and the streams changed": {
			"version: 1\nusers:\n  - {name: mint, role: token, streams: [cam, dvr], password: xxxxx}\n  - " + flowEye + " # last\n  - {password: 'xxxxx', name: ops, role: editor}\n",
			"version: 1\nusers:\n  - {name: mint, role: token, streams: [cam, dvr], password: " + userHash(3) + "}\n  - " +
				strings.Replace(flowEye, "xxxxx", userHash(2), 1) + " # last\n  - {password: '" + userHash(1) + "', name: ops, role: editor}\n",
		},
		"one deleted": {
			edit(shown, "  - "+flowEye+"\n", ""),
			edit(stored, "  - "+strings.Replace(flowEye, "xxxxx", userHash(2), 1)+"\n", ""),
		},
		"one new hash": {
			edit(shown, `password: "xxxxx"`, `password: "`+userHash(7)+`"`),
			edit(stored, userHash(1), userHash(7)),
		},
		"a new user with a hash": {
			shown + "  - {name: new, role: viewer, password: " + userHash(8) + "}\n",
			stored + "  - {name: new, role: viewer, password: " + userHash(8) + "}\n",
		},
		"two names swapped": {
			edit(shown, "name: ops", "name: eye", "name: eye", "name: ops"),
			edit(stored, "name: ops", "name: eye", "name: eye", "name: ops", userHash(1), userHash(2), userHash(2), userHash(1)),
		},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := Unmask([]byte(c.sent), []byte(stored))
			require.NoError(t, err)
			assert.Equal(t, c.want, string(out))
			parseOK(t, string(out))
		})
	}

	t.Run("a block scalar is re-encoded", func(t *testing.T) {
		out, err := Unmask([]byte(edit(shown, `password: "xxxxx"`, "password: |-\n      xxxxx")), []byte(stored))
		require.NoError(t, err)
		p, err := Parse(out, testOpt)
		require.NoError(t, err)
		assert.Equal(t, userHash(1), p.Doc.Users[0].Password)
	})

	for name, c := range map[string]struct {
		sent string
		want []string
	}{
		"renamed":            {edit(shown, "name: ops", "name: ops2"), []string{userRefusal(0, `user "ops2": `)}},
		"another case":       {edit(shown, "name: ops", "name: OPS"), []string{userRefusal(0, "")}},
		"a new user":         {shown + "  - {name: new, role: viewer, password: xxxxx}\n", []string{userRefusal(3, `user "new": `)}},
		"no name":            {edit(shown, "name: ops\n    role", "role"), []string{userRefusal(0, "")}},
		"a name in base64":   {edit(shown, "name: ops", "name: !!binary b3Bz"), []string{userRefusal(0, "")}},
		"two, in the order":  {edit(shown, "name: ops", "name: a", "name: 'mint'", "name: b"), []string{userRefusal(0, `user "a": `), userRefusal(2, `user "b": `)}},
		"beside a stream":    {edit(shown, "name: ops", "name: a") + "streams:\n  - name: cam\n    inputs: [{url: 'rtsp://u:xxxxx@h/s'}]\n", []string{refusal("streams[0] (cam)", "inputs[0].url"), userRefusal(0, `user "a": `)}},
		"a name with a hash": {edit(shown, "name: ops", "name: "+userHash(1)), []string{userRefusal(0, "")}},
	} {
		t.Run(name, func(t *testing.T) {
			got := unmaskErrors(t, c.sent, stored)
			assert.Equal(t, c.want, got)
			leak(t, []byte(strings.Join(got, "\n")), userHash(1), userHash(2), userHash(3))
		})
	}
	assert.Equal(t, []string{userRefusal(0, `user "ops": `)}, unmaskErrors(t, "users: [{name: ops, password: xxxxx}]\n", "version: 1\n"), "no users stored")
}

// Two users of one name: in the text sent, Parse refuses them as it always
// did; in a stored text, which Parse never lets through, a mask resolves
// only when they hold one hash.
func TestUnmaskUsersTwice(t *testing.T) {
	stored := usersStored()
	sent := string(mustMask(t, stored)) + "  - {name: ops, role: viewer, password: xxxxx}\n"
	out, err := Unmask([]byte(sent), []byte(stored))
	require.NoError(t, err)
	_, err = Parse(out, testOpt)
	require.EqualError(t, err, `users[3].name: user "ops" appears twice`)

	two := "users: [{name: ops, password: " + userHash(1) + "}, {name: ops, password: " + userHash(2) + "}]\n"
	assert.Equal(t, []string{userRefusal(0, `user "ops": `)}, unmaskErrors(t, "users: [{name: ops, password: xxxxx}]\n", two))
}

// A mask that reaches Parse, from a file on disk, is refused with the key
// named, at the start and at a reload.
func TestParseUserMask(t *testing.T) {
	text := []byte(mustMask(t, head()))
	want := `users[0].password: user "ops": holds the redaction mask, not the secret; send the real value`
	_, err := Parse(text, testOpt)
	require.EqualError(t, err, want)
	_, _, err = ParseLenient(text, testOpt)
	require.EqualError(t, err, want)
}

// "password:" with no blank after it is a key that holds the hash: no
// error quotes it.
func TestParseHashInKey(t *testing.T) {
	h := userHash(1)
	for name, text := range map[string]string{
		"flow":  "version: 1\nusers: [{name: ops, role: editor, password:" + h + "}]\n",
		"block": "version: 1\nusers:\n  - name: ops\n    password:" + h + ": x\n",
		"top":   "version: 1\n" + h + ": x\n",
	} {
		_, err := Parse([]byte(text), testOpt)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "xxxxx", name)
		assert.NotContains(t, err.Error(), h[:30], name)
	}
}

// The property: over random lists of users in random styles, the shown
// text holds no hash; and an edit of it that shuffles the users, changes
// roles and drops some gives each user that is left its own hash back.
func TestMaskUsersProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	write := func(names []string, password func(string) string) string {
		var b strings.Builder
		b.WriteString("version: 1\nusers:\n")
		for i, n := range names {
			role := []string{"viewer", "token"}[rng.IntN(2)]
			if i == 0 {
				role = "editor"
			}
			p := password(n)
			switch rng.IntN(5) {
			case 0:
				fmt.Fprintf(&b, "  - {name: %s, password: %s, role: %s}\n", n, p, role)
			case 1:
				fmt.Fprintf(&b, "  - {\"password\": \"%s\", \"name\":\"%s\", \"role\": '%s'} # %s\n", p, n, role, n)
			case 2:
				fmt.Fprintf(&b, "\n  - password: '%s' # note\n    name: '%s'\n    role: %s\n", p, n, role)
			case 3:
				fmt.Fprintf(&b, "  # %s\n  - name: %s\n    role: %s\n    password: |-\n      %s\n", n, n, role, p)
			default:
				fmt.Fprintf(&b, "  -   name: %s\n      role:   %s\n      password:   %s\n", n, role, p)
			}
		}
		return b.String()
	}
	for round := range 300 {
		names := make([]string, 1+rng.IntN(8))
		hashes := make(map[string]string, len(names))
		for i := range names {
			names[i] = fmt.Sprintf("u%d", i)
			hashes[names[i]] = userHash(round*10 + i)
		}
		stored := write(names, func(n string) string { return hashes[n] })
		parseOK(t, stored)
		shown := string(checkMask(t, stored, "pbkdf2"))
		require.Equal(t, len(names), strings.Count(strings.ReplaceAll(shown, "# "+redact.Mask, ""), redact.Mask), shown)

		rng.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
		names = names[:1+rng.IntN(len(names))]
		sent := write(names, func(string) string { return redact.Mask })
		out, err := Unmask([]byte(sent), []byte(stored))
		require.NoError(t, err, sent)
		p, err := Parse(out, testOpt)
		require.NoError(t, err, sent)
		require.Len(t, p.Doc.Users, len(names))
		for i, u := range p.Doc.Users {
			require.Equal(t, names[i], u.Name)
			require.Equal(t, hashes[u.Name], u.Password, sent)
		}
	}
}
