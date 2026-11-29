package config

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/redact"
)

// headerSecret is the header value the tests of this file plant.
const headerSecret = "SECRETVALUE"

// headersText is a config with two streams whose inputs hold headers, in
// block and in flow form, beside the other input options.
func headersText() string {
	return head() + `streams:
  - name: cam
    inputs:
      - url: http://admin:urlpw-1@origin.example/live/index.m3u8
        program: 2
        pids: [256, 257]
        timeout_sec: 5
        headers:
          Authorization: Bearer SECRETVALUE-cam   # was Bearer SECRETVALUE-old
          'X-Quoted': "SECRETVALUE-quoted"
          X-Number: 12345678
      - url: http://backup.example/live.ts
  - name: dvr
    inputs:
      - url: https://cdn.example/dvr.m3u8
        headers: {Authorization: Bearer SECRETVALUE-dvr, Cookie: 'sid=SECRETVALUE-sid'}
`
}

// headersShown is headersText as Mask shows it.
func headersShown() string {
	return head() + `streams:
  - name: cam
    inputs:
      - url: http://admin:xxxxx@origin.example/live/index.m3u8
        program: 2
        pids: [256, 257]
        timeout_sec: 5
        headers:
          Authorization: xxxxx   # xxxxx
          'X-Quoted': "xxxxx"
          X-Number: xxxxx
      - url: http://backup.example/live.ts
  - name: dvr
    inputs:
      - url: https://cdn.example/dvr.m3u8
        headers: {Authorization: xxxxx, Cookie: 'xxxxx'}
`
}

// plainStream is a stream entry with nothing to hide.
const plainStream = "  - name: cam\n    inputs:\n      - url: udp://239.0.0.1:1234\n"

func TestMaskHeaders(t *testing.T) {
	t.Run("block and flow", func(t *testing.T) {
		parseOK(t, headersText())
		out := checkMask(t, headersText(), headerSecret, "urlpw-1", "12345678")
		assert.Equal(t, headersShown(), string(out))
	})

	t.Run("every shape of value", func(t *testing.T) {
		// No config Parse accepts: Mask hides what a hand wrote there
		// whatever its shape, and the key in any case.
		text := `shared: &auth Bearer SECRETVALUE-anchor
x:
  HEADERS:
    Authorization: *auth
    X-List: [SECRETVALUE-a, SECRETVALUE-b]
    X-Map: {inner: SECRETVALUE-c}
    X-Empty: ""
    X-Null:
  url: udp://239.0.0.1:1234
  program: 7
  pids: [1, 2]
  timeout_sec: 9
y:
  headers: SECRETVALUE-scalar
z:
  headers: [SECRETVALUE-d, {Authorization: SECRETVALUE-e}]
`
		out := checkMask(t, text, headerSecret)
		got := string(out)
		for _, shown := range []string{
			"HEADERS:", "Authorization:", "X-List:", "X-Map:", "X-Empty: \"\"", "X-Null:",
			"url: udp://239.0.0.1:1234", "program: 7", "pids: [1, 2]", "timeout_sec: 9",
		} {
			assert.Contains(t, got, shown)
		}
		// Under a value that is itself a mapping or a list, nothing is a
		// header's name: its keys are hidden too.
		assert.NotContains(t, got, "inner")
		root, err := decodeNode(out)
		require.NoError(t, err)
		masks := 0
		for _, n := range scalarNodes(root) {
			if n.Value == redact.Mask {
				masks++
			}
		}
		// The anchor's value, the two of the list, the inner key and its
		// value, the scalar, and the three under z.
		assert.Equal(t, 9, masks, got)
	})

	t.Run("an anchored mapping", func(t *testing.T) {
		text := "common: &h\n  Authorization: Bearer SECRETVALUE-1\na:\n  headers: *h\nb:\n  headers: *h\n"
		out := checkMask(t, text, headerSecret)
		assert.Contains(t, string(out), "Authorization: xxxxx")
	})

	t.Run("nothing to hide", func(t *testing.T) {
		for _, text := range []string{
			head() + "streams:\n" + plainStream,
			head() + "streams:\n" + plainStream + "# listen: :8080\n# key: value\n# a note: with a colon\n# Custom: shown\n",
			// Already as shown.
			headersShown(),
		} {
			in := []byte(text)
			out, err := Mask(in)
			require.NoError(t, err)
			assert.True(t, sameSlice(in, out), "Mask copied a text with nothing to hide:\n%s", text)
		}
	})
}

// headerCommentRows are comment lines R-D11 hides, with what each shows.
func headerCommentRows() [][2]string {
	return [][2]string{
		{"#     headers: {Authorization: Bearer SECRETVALUE}", "#     headers: xxxxx"},
		{"#       Authorization: Bearer SECRETVALUE", "#       Authorization: xxxxx"},
		{"#     - Cookie: sid=SECRETVALUE", "#     - Cookie: xxxxx"},
		{"#  'X-Custom': SECRETVALUE", "#  'X-Custom': xxxxx"},
		{`#  "X-Custom": SECRETVALUE`, `#  "X-Custom": xxxxx`},
		{"# X-Api-Key: SECRETVALUE", "# X-Api-Key: xxxxx"},
		{"# x-auth-token = SECRETVALUE", "# x-auth-token = xxxxx"},
		{"# x-auth-token=SECRETVALUE", "# x-auth-token= xxxxx"},
		{"## Token: SECRETVALUE", "## Token: xxxxx"},
		{"# password: SECRETVALUE", "# password: xxxxx"},
		{"# HEADERS = SECRETVALUE", "# HEADERS = xxxxx"},
		{"# 'headers': SECRETVALUE", "# 'headers': xxxxx"},
		{"# the headers: Authorization SECRETVALUE", "# the headers: xxxxx"},
		{"#   Authorization: Bearer http://u:SECRETVALUE@h/x", "#   Authorization: xxxxx"},
		{"#   X-Url: rtsp://u:p wSECRETVALUE@cam/s", "#   X-Url: xxxxx"},
		// The earlier of the two rules' rests is the one hidden.
		{"# X-Key: SECRETVALUE headers: none", "# X-Key: xxxxx"},
		{"# X-Key: SECRETVALUE headers:", "# X-Key: xxxxx"},
	}
}

func TestMaskHeaderComments(t *testing.T) {
	t.Run("hidden", func(t *testing.T) {
		for _, row := range headerCommentRows() {
			got := newScan().commentLine(row[0])
			assert.Equal(t, row[1], got, row[0])
			assert.Equal(t, got, (*scan)(nil).commentLine(row[0]), "with and without a scan: %s", row[0])
			// One pass settles.
			assert.Equal(t, got, newScan().commentLine(got), row[0])
			_, ok := headerRest(got)
			assert.False(t, ok, "headerRest still finds something in %q", got)
		}
	})

	t.Run("unchanged", func(t *testing.T) {
		for _, line := range []string{
			"#     headers:",
			"# headers: xxxxx",
			"# Authorization: xxxxx",
			"# Authorization:",
			"# see the Authorization header: it is required", // the name is not the line's first word
			"# tls_key: /etc/key.pem",
			"# srt-passphrase",
			"# key: value",
			"# response_headers: none",
			"# the x-headers = none",
			"# X-Time:12", // no blank after the ':'
			"# listen: :8080",
			"# a note about X-Api-Key: it is sent on every request",
			"X-Api-Key: SECRETVALUE", // no comment's line: it starts with no '#'
		} {
			assert.Equal(t, line, newScan().commentLine(line))
			_, ok := headerRest(line)
			assert.False(t, ok, line)
		}
	})

	// The cost of rule b' (R-D11), pinned so that a change of it is seen: a
	// name of one word with no secret-like part is not known for a
	// header's.
	t.Run("the cost", func(t *testing.T) {
		for _, line := range []string{"# Custom: SECRETVALUE", "# Accept: SECRETVALUE", "#   - User: SECRETVALUE"} {
			assert.Equal(t, line, newScan().commentLine(line))
		}
	})

	t.Run("credentialName", func(t *testing.T) {
		for _, name := range []string{"X-A", "x-api-key", "Cookie", "COOKIE", "Authorization", "token", "Password", "apikey", "sid"} {
			assert.True(t, credentialName(name), name)
		}
		for _, name := range []string{"", "key", "KEY", "tls_key", "srt_passphrase", "x_auth-token", "Custom", "Accept", "url", "listen"} {
			assert.False(t, credentialName(name), name)
		}
	})

	t.Run("not UTF-8", func(t *testing.T) {
		for _, c := range []struct{ line, want string }{
			// Before and inside the name: it is no token, so no pair.
			{"# \xffX-A\xc3: v", "# \xffX-A\xc3: v"},
			{"# \xc4\xb0-Key: v", "# \xc4\xb0-Key: v"},
			// After the name, in the value: the value's span is replaced.
			{"# X-A: \xff\xc3v\xc4", "# X-A: xxxxx"},
			{"# X-\xc4\xb0: v headers: \xffw", "# X-\xc4\xb0: v headers: xxxxx"},
			{"# \xc4\xb0 HEADERS\t= \xc4\xb0", "# \xc4\xb0 HEADERS\t= xxxxx"},
			{"# \xe2\x84\xaa-A: v", "# \xe2\x84\xaa-A: v"}, // the Kelvin sign folds to k, three bytes to one
		} {
			require.NotPanics(t, func() {
				assert.Equal(t, c.want, newScan().commentLine(c.line), "%q", c.line)
			}, "%q", c.line)
		}
	})

	// A line break that is not ASCII ends a comment for the parser, and
	// not the scan's region: each line of it is judged by itself.
	t.Run("wide breaks", func(t *testing.T) {
		for _, c := range []struct{ line, want string }{
			{"# a note\u0085# X-A: SECRETVALUE", "# a note\u0085# X-A: xxxxx"},
			{"# X-A: SECRETVALUE   # X-B: SECRETVALUE # plain", "# X-A: xxxxx   # X-B: xxxxx # plain"},
			{"# a # b: 1 # c # d # Token: SECRETVALUE\r# Cookie = SECRETVALUE", "# a # b: 1 # c # d # Token: xxxxx\r# Cookie = xxxxx"},
		} {
			got := newScan().commentLine(c.line)
			assert.Equal(t, c.want, got)
			assert.Equal(t, got, newScan().commentLine(got))
		}
	})

	t.Run("in a config", func(t *testing.T) {
		for _, row := range headerCommentRows() {
			line := row[0]
			for place, text := range map[string]string{
				"head":    head() + "streams:\n  " + line + "\n" + plainStream,
				"line":    head() + "streams:\n  - name: cam   " + line + "\n    inputs:\n      - url: udp://239.0.0.1:1234\n",
				"foot":    head() + "streams:\n" + plainStream + "\n" + line + "\n",
				"dropped": head() + "streams:\n  - name: cam\n    inputs: [ " + line + "\n      {url: udp://239.0.0.1:1234}]\n",
			} {
				t.Run(place+"/"+line, func(t *testing.T) {
					out := checkMask(t, text, headerSecret)
					if place == "dropped" {
						// Found by the scan, not the parser: the text is
						// written again from the tree, without it.
						assert.NotContains(t, string(out), "#")
						return
					}
					assert.Contains(t, string(out), row[1])
				})
			}
		}
	})

	// Where the scan's region runs over a line break the parser ends the
	// comment at, and in a text with CR LF or CR line ends.
	t.Run("line ends", func(t *testing.T) {
		lines := head() + "# X-Api-Key: SECRETVALUE\nstreams:\n  # Authorization: SECRETVALUE\n" + plainStream + "# headers: {a: SECRETVALUE}\n"
		for _, text := range []string{
			head() + "streams:\n  - name: cam\n    inputs: [ # a note\u0085 # X-Api-Key: SECRETVALUE\n      {url: udp://239.0.0.1:1234}]\n",
			head() + "streams:\n  - name: cam\n    inputs: [ # a note\u2028# Token = SECRETVALUE\u2028# Cookie: SECRETVALUE\n      {url: udp://239.0.0.1:1234}]\n",
			head() + "# a note\u0085# X-Api-Key: SECRETVALUE\nstreams:\n" + plainStream,
			strings.ReplaceAll(lines, "\n", "\r\n"),
			strings.ReplaceAll(lines, "\n", "\r"),
		} {
			out := checkMask(t, text, headerSecret)
			// Written in place: only the values changed.
			assert.Equal(t, strings.NewReplacer("SECRETVALUE", "xxxxx", "{a: SECRETVALUE}", "xxxxx").Replace(text), string(out))
		}
	})

	// Inside a headers block: a header commented out, and an old value
	// noted beside the new one.
	t.Run("in a headers block", func(t *testing.T) {
		text := head() + "streams:\n" + plainStream + "        headers:\n          # Authorization: Bearer SECRETVALUE\n          X-A: SECRETVALUE # Token: SECRETVALUE\n"
		want := head() + "streams:\n" + plainStream + "        headers:\n          # Authorization: xxxxx\n          X-A: xxxxx # xxxxx\n"
		assert.Equal(t, want, string(checkMask(t, text, headerSecret)))
	})

	// A scalar's line that reads as such a comment is no comment: its text
	// is kept, in double quotes, where the scan does not take it for one.
	t.Run("a scalar that reads as a comment", func(t *testing.T) {
		text := head() + "streams:\n" + plainStream + "note: |\n  # X-Api-Key: kept-0123\n  text\n"
		out := checkMask(t, text)
		root, err := decodeNode(out)
		require.NoError(t, err)
		was, err := decodeNode([]byte(text))
		require.NoError(t, err)
		assert.True(t, sameTree(root, was), "%s", out)
	})

	// A commented-out input, as an operator leaves one (S4: a literal
	// block; the README's example is Task 10's).
	t.Run("a commented-out block", func(t *testing.T) {
		text := head() + `streams:
  - name: cam
    inputs:
      - url: udp://239.0.0.1:1234
      # - url: https://viewer:blockpw-1@origin.example/live/index.m3u8
      #   headers:
      #     Authorization: Bearer SECRETVALUE
      #     X-Api-Key: SECRETVALUE
      #   timeout_sec: 5
`
		want := head() + `streams:
  - name: cam
    inputs:
      - url: udp://239.0.0.1:1234
      # - url: https://viewer:xxxxx@origin.example/live/index.m3u8
      #   headers:
      #     Authorization: xxxxx
      #     X-Api-Key: xxxxx
      #   timeout_sec: 5
`
		out := checkMask(t, text, headerSecret, "blockpw-1")
		assert.Equal(t, want, string(out))
	})

	// Frozen exception 4: these are no headers, and read the mask now.
	t.Run("not only headers", func(t *testing.T) {
		text := head() + "# password: oldpw-0123456789\n# token = oldtok-0123456789\n# X-Anything: oldany-0123456789\nstreams:\n" + plainStream
		want := head() + "# password: xxxxx\n# token = xxxxx\n# X-Anything: xxxxx\nstreams:\n" + plainStream
		out := checkMask(t, text, "oldpw-0123456789", "oldtok-0123456789", "oldany-0123456789")
		assert.Equal(t, want, string(out))
	})
}

func TestUnmaskConfigHeaders(t *testing.T) {
	stored, shown := headersText(), headersShown()
	const (
		camRef = "streams[0] (cam)"
		dvrRef = "streams[1] (dvr)"
	)
	auth := func(i int) string { return fmt.Sprintf(`inputs[%d].headers["Authorization"]`, i) }

	t.Run("round trip", func(t *testing.T) {
		got, err := Unmask([]byte(shown), []byte(stored))
		require.NoError(t, err)
		assert.Equal(t, stored, string(got))
	})

	t.Run("one typed, the others kept", func(t *testing.T) {
		sent := strings.Replace(shown, `'X-Quoted': "xxxxx"`, `'X-Quoted': "typed-0123"`, 1)
		sent = strings.Replace(sent, "Cookie: 'xxxxx'", "Cookie: sid=typed-4567", 1)
		require.NotEqual(t, shown, sent)
		got, err := Unmask([]byte(sent), []byte(stored))
		require.NoError(t, err)
		cam, was := stream(t, got, "cam"), stream(t, []byte(stored), "cam")
		// The entry's url, masked too, resolves in the same write.
		assert.Equal(t, was.Inputs[0].URL, cam.Inputs[0].URL)
		assert.Equal(t, map[string]string{
			"Authorization": "Bearer SECRETVALUE-cam",
			"X-Quoted":      "typed-0123",
			"X-Number":      "12345678",
		}, cam.Inputs[0].Headers)
		assert.Equal(t, map[string]string{
			"Authorization": "Bearer SECRETVALUE-dvr",
			"Cookie":        "sid=typed-4567",
		}, stream(t, got, "dvr").Inputs[0].Headers)
		// Only the masks were written: the rest is the sent text.
		want := strings.NewReplacer(
			"http://admin:xxxxx@", "http://admin:urlpw-1@",
			"Authorization: xxxxx   # xxxxx", "Authorization: Bearer SECRETVALUE-cam   # xxxxx",
			"X-Number: xxxxx", `X-Number: "12345678"`,
			"{Authorization: xxxxx,", "{Authorization: Bearer SECRETVALUE-dvr,",
		).Replace(sent)
		assert.Equal(t, want, string(got))
	})

	t.Run("a name in another case", func(t *testing.T) {
		sent := strings.Replace(shown, "{Authorization: xxxxx,", "{authorization: xxxxx,", 1) + "\n"
		got, err := Unmask([]byte(sent), []byte(stored))
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"authorization": "Bearer SECRETVALUE-dvr", "Cookie": "sid=SECRETVALUE-sid"},
			stream(t, got, "dvr").Inputs[0].Headers)
		// A mask in quotes is written inside them.
		assert.Contains(t, string(got), "{authorization: Bearer SECRETVALUE-dvr, Cookie: 'sid=SECRETVALUE-sid'}")
	})

	// One input of sixty-five: the list is longer than maxList.
	long := func(first string) string {
		var b strings.Builder
		b.WriteString(head() + "streams:\n  - name: cam\n    inputs:\n" + first)
		for i := range maxList {
			fmt.Fprintf(&b, "      - url: udp://239.0.0.1:%d\n", 2000+i)
		}
		return b.String()
	}

	for _, c := range []struct {
		name, sent, stored string
		want               []string
	}{
		{
			"the entry's url changed",
			strings.Replace(shown, "@origin.example/live/index.m3u8", "@origin.example/live/other.m3u8", 1),
			stored,
			[]string{
				refusal(camRef, "inputs[0].url"),
				refusal(camRef, auth(0)), refusal(camRef, `inputs[0].headers["X-Quoted"]`), refusal(camRef, `inputs[0].headers["X-Number"]`),
			},
		},
		{
			"the url typed whole, to another host",
			strings.Replace(shown, "https://cdn.example/dvr.m3u8", "https://editor.example/dvr.m3u8", 1),
			stored,
			[]string{refusal(dvrRef, auth(0)), refusal(dvrRef, `inputs[0].headers["Cookie"]`)},
		},
		{
			"the url typed whole, the same host and another query",
			strings.Replace(shown, "https://cdn.example/dvr.m3u8", "https://cdn.example/dvr.m3u8?x=1", 1),
			stored,
			[]string{refusal(dvrRef, auth(0)), refusal(dvrRef, `inputs[0].headers["Cookie"]`)},
		},
		{
			"the entry copied under another name",
			shown + "  - name: mine\n    inputs:\n      - url: https://cdn.example/dvr.m3u8\n        headers: {Authorization: xxxxx}\n",
			stored,
			[]string{refusal("streams[2] (mine)", auth(0))},
		},
		{
			"the headers copied to another input of the stream",
			strings.Replace(shown, "      - url: http://backup.example/live.ts\n", "      - url: http://backup.example/live.ts\n        headers: {Authorization: xxxxx}\n", 1),
			stored,
			[]string{refusal(camRef, auth(1))},
		},
		{
			"a name the stored input lacks",
			strings.Replace(shown, "{Authorization: xxxxx,", "{Authorization: xxxxx, X-Other: xxxxx,", 1),
			stored,
			[]string{refusal(dvrRef, `inputs[0].headers["X-Other"]`)},
		},
		{
			"a name that is no token is not quoted",
			strings.Replace(shown, "{Authorization: xxxxx,", `{Authorization: xxxxx, "Bearer SECRETVALUE-pasted": xxxxx,`, 1),
			stored,
			[]string{refusal(dvrRef, "inputs[0].headers")},
		},
		{
			"a list longer than maxList",
			long("      - url: https://cdn.example/dvr.m3u8\n        headers: {Authorization: xxxxx, X-Typed: typed-0123}\n"),
			long("      - url: https://cdn.example/dvr.m3u8\n        headers: {Authorization: Bearer SECRETVALUE-long}\n"),
			[]string{refusal(camRef, auth(0))},
		},
		// What stays stray, refused as the entry (R-T8).
		{
			"the mask as a header's name",
			strings.Replace(shown, "{Authorization: xxxxx,", "{xxxxx: Bearer typed-0123,", 1),
			stored,
			[]string{refusal(dvrRef, "inputs[0]")},
		},
		{
			"the mask as the whole headers value",
			strings.Replace(shown, "headers: {Authorization: xxxxx, Cookie: 'xxxxx'}", "headers: xxxxx", 1),
			stored,
			[]string{refusal(dvrRef, "inputs[0]")},
		},
		{
			"the mask under another key of the entry",
			strings.Replace(shown, "        timeout_sec: 5\n", "        timeout_sec: xxxxx\n", 1),
			stored,
			[]string{refusal(camRef, "inputs[0]")},
		},
		{
			"the mask in a list under a header's name",
			strings.Replace(shown, "{Authorization: xxxxx,", "{Authorization: [xxxxx],", 1),
			stored,
			[]string{refusal(dvrRef, "inputs[0]")},
		},
		{
			"a masked URL token as a header's value",
			strings.Replace(shown, "{Authorization: xxxxx,", "{Authorization: 'http://u:xxxxx@h/x',", 1),
			stored,
			[]string{refusal(dvrRef, "inputs[0]")},
		},
		{
			"a stray mask in a list longer than maxList",
			long("      - url: https://cdn.example/dvr.m3u8\n        headers: {Authorization: xxxxx, xxxxx: v}\n"),
			long("      - url: https://cdn.example/dvr.m3u8\n        headers: {Authorization: Bearer SECRETVALUE-long}\n"),
			[]string{refusal(camRef, "inputs[0]")},
		},
		// Only an inputs entry has headers (preflight finding 9).
		{
			"headers of a push entry",
			shown + "    outputs:\n      push:\n        - url: rtmp://h/live/app\n          headers: {Authorization: xxxxx}\n",
			stored + "    outputs:\n      push:\n        - url: rtmp://h/live/app\n          headers: {Authorization: Bearer SECRETVALUE-push}\n",
			[]string{refusal(dvrRef, "outputs.push[0]")},
		},
		{
			"an entry without a url",
			strings.Replace(shown, "      - url: https://cdn.example/dvr.m3u8\n        headers:", "      - headers:", 1),
			strings.Replace(stored, "      - url: https://cdn.example/dvr.m3u8\n        headers:", "      - headers:", 1) + "\n",
			[]string{refusal(dvrRef, auth(0)), refusal(dvrRef, `inputs[0].headers["Cookie"]`)},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := unmaskErrors(t, c.sent, c.stored)
			assert.Equal(t, c.want, got)
			for _, e := range got {
				assert.NotContains(t, e, headerSecret)
			}
		})
	}

	t.Run("two stored inputs of one URL", func(t *testing.T) {
		two := func(first, second string) string {
			return head() + "streams:\n  - name: cam\n    inputs:\n" +
				"      - url: http://origin.example/a.ts\n        headers: {Authorization: " + first + "}\n" +
				"      - url: http://origin.example/a.ts\n        headers: {Authorization: " + second + "}\n"
		}
		// Each mask takes the stored input's at its own place.
		got, err := Unmask([]byte(two("xxxxx", "xxxxx")+"\n"), []byte(two("first-0123", "second-0123")))
		require.NoError(t, err)
		assert.Equal(t, two("first-0123", "second-0123")+"\n", string(got))
		// A third has no place of its own, and two values to stand for.
		third := "      - url: http://origin.example/a.ts\n        headers: {Authorization: xxxxx}\n"
		assert.Equal(t, []string{refusal("streams[0] (cam)", auth(2))},
			unmaskErrors(t, two("xxxxx", "xxxxx")+third, two("first-0123", "second-0123")))
		got, err = Unmask([]byte(two("xxxxx", "xxxxx")+third), []byte(two("same-0123", "same-0123")))
		require.NoError(t, err)
		assert.Equal(t, 3, bytes.Count(got, []byte("same-0123")))
	})

	t.Run("many masks are refused in linear time", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(head() + "streams:\n  - name: dvr\n    inputs:\n      - url: https://cdn.example/dvr.m3u8\n        headers:\n")
		for i := range 20000 {
			fmt.Fprintf(&b, "          X-%d: xxxxx\n", i)
		}
		got := unmaskErrors(t, b.String(), stored)
		assert.Len(t, got, MaxErrors+1)
	})
}

// TestHeadersYAMLScalars pins how the config's own rules read a header's
// value: the number rule of document.go and spec's Validate, which this
// package only relies on (preflight finding 10).
func TestHeadersYAMLScalars(t *testing.T) {
	entry := func(lines ...string) string {
		return head() + "streams:\n  - name: cam\n    inputs:\n      - url: http://origin.example/a.ts\n" + strings.Join(lines, "\n") + "\n"
	}
	p := parseOK(t, entry("        headers:", "          X-Number: 123", `          X-Text: "0123"`))
	assert.Equal(t, map[string]string{"X-Number": "123", "X-Text": "0123"}, p.Doc.Streams[0].Inputs[0].Headers)

	for _, c := range []struct {
		name, text string
		number     bool // refused by the number rule, in its words
	}{
		{"a leading zero", entry("        headers:", "          X-Number: 0123"), true},
		{"an exponent", entry("        headers:", "          X-Number: 1e3"), true},
		{"a hex pid", entry("        pids: [0x100]"), true},
		{"a null value", entry("        headers:", "          X-Null:"), false},
		{"two names equal but for case", entry("        headers:", "          X-Key: one", "          x-key: two"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.text), testOpt)
			text := errText(t, err)
			if c.number {
				assert.Contains(t, text, msgNumber)
			}
		})
	}
}
