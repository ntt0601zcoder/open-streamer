package redact_test

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// leakNames are secret names (SecretName) placed in the URLs of
// FuzzNoSecretSurvives, R-T2's table and the review's odd forms.
var leakNames = []string{
	"password", "PASSWORD", "pass%77ord", "pwd", "psw", "pw", "pass", "passphrase", "client_secret", "access_token",
	"hdnts", "hdnea", "wmsauthsign", "sig", "X-Amz-Signature", "X-Amz-Credential", "auth", "key", "api_key",
	"streamkey", "loginpas", "authbasic", "jwt", "hmac", "hash", "md5", "password_b64", "token_v2", "secret_id",
	"pass.word", "my.password", "2password", "api%5Fkey", "authorization", "cred", "credentials", "sessionid",
	"sid", "AWSAccessKeyId", "signature",
}

// leakPlaces are URL templates: %[1]s is the scheme, %[2]s the name and
// %[3]s the secret, escaped.
var leakPlaces = []string{
	"%[1]s://h:9/x?a=1&%[2]s=%[3]s&b=2",
	"%[1]s://h:9/x?a=1;%[2]s=%[3]s;b=2",
	"%[1]s://h:9/user=a_%[2]s=%[3]s_channel=1/x",
	"%[1]s://h:9/live/user=a&%[2]s=%[3]s&channel=1",
	"%[1]s://h:9/app/%[2]s%%3D%[3]s/streamkey",
	"%[1]s://h:9/live/%[2]s%%3D%[3]s/x",
	"%[1]s://h:9/x?a=1&%[2]s%%3D%[3]s",
	"%[1]s://h:9/app/user=a%%26%[2]s=%[3]s/streamkey",
	"%[1]s://h:9/app/a%%2F%[2]s=%[3]s/streamkey",
	"%[1]s://h:9/x#a/%[2]s=%[3]s",
	"%[1]s://h:9?streamid=%%23!::r=x,%[2]s=%[3]s,m=y",
	"%[1]s://h:9?streamid=%%23!::r=x,s=%[3]s",
	"%[1]s://h:9?streamid=live%%2Fcam%%3F%[2]s%%3D%[3]s",
	"%[1]s://h:9?streamid=publish:cam:user:%[3]s",
	"%[1]s://h:9?streamid=read:cam:user:%[3]s;x=1",
	"%[1]s://h:9?streamid=publish:live/AA%[3]s",
	"%[1]s://h:9?streamid=read:AA%[3]s?x=1",
	"%[1]s://h:9?streamid=%%23!::r=live/AA%[3]s,m=publish",
	"%[1]s://h:9?streamid=%%23!::m=publish,r=AA%[3]s?x=1,u=u",
	"%[1]s://u:%[3]s@h:9/x",
}

// leakSchemes are the schemes of FuzzNoSecretSurvives. An escaped '='
// (%3D) after a secret name hides its value on every scheme. The templates
// under /app/, where an escaped '&' or '/' stands before the pair, hide the
// secret on the RTMP family only, whose rule 5 decodes the path; elsewhere
// that escape stays and separates nothing (R-T2), so they are run with an
// RTMP scheme.
var leakSchemes = []string{"rtsp", "rtmp", "rtmps", "rtmp+insecure", "srt", "http"}

// escapeAll escapes every byte of s but letters and digits.
func escapeAll(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// FuzzNoSecretSurvives builds a URL from a fuzzed secret, a secret name, a
// place and a scheme, and checks that the secret, as written in the URL,
// is in neither URL's result nor a scrubbed log line.
func FuzzNoSecretSurvives(f *testing.F) {
	for i := range leakPlaces {
		f.Add("S3CR3Tv4lue", uint8(i), uint8(i), uint8(1))
		f.Add("a_b&c=d/e?f", uint8(i), uint8(i+3), uint8(i))
	}
	f.Add("x%26y=z", uint8(0), uint8(4), uint8(1))
	f.Add("p/q;r,s", uint8(2), uint8(5), uint8(2))
	f.Add("tlJwpbo6", uint8(0), uint8(2), uint8(0))
	f.Add("S3CR3Tv4lue", uint8(0), uint8(5), uint8(0))  // rtsp://h:9/live/password%3D…/x
	f.Add("S3CR3Tv4lue", uint8(34), uint8(6), uint8(5)) // http query, a new name before %3D
	f.Fuzz(func(t *testing.T, secret string, name, place, scheme uint8) {
		tmpl := leakPlaces[int(place)%len(leakPlaces)]
		esc := escapeAll(secret)
		if strings.Contains(tmpl, "streamid=") && !strings.Contains(tmpl, ":user:") || strings.Contains(tmpl, "%%3D%[3]s") {
			// A streamid is walked once decoded (R-T2 rule 4), and an
			// RTMP path is written decoded by rule 5, so a value after an
			// escaped '=' or inside a streamid is literal only when
			// escaped twice.
			esc = escapeAll(esc)
		}
		if len(esc) < 4 || strings.Contains(redact.Mask, esc) {
			return
		}
		sch := leakSchemes[int(scheme)%len(leakSchemes)]
		if strings.Contains(tmpl, "/app/") {
			sch = leakSchemes[1+int(scheme)%3]
		}
		u := fmt.Sprintf(tmpl, sch, leakNames[int(name)%len(leakNames)], esc)
		// The secret must not be part of the template's own text.
		if strings.Count(u, esc) != 1 || strings.Contains(fmt.Sprintf(tmpl, sch, leakNames[int(name)%len(leakNames)], "Q"), esc) {
			return
		}
		// Rule 5 writes the path decoded, so the secret is also looked
		// for as it is, when that cannot be the template's own text.
		forms := []string{esc}
		if len(secret) >= 4 && secret != esc && !strings.Contains(redact.Mask, secret) &&
			!strings.Contains(fmt.Sprintf(tmpl, sch, leakNames[int(name)%len(leakNames)], "Q"), secret) {
			forms = append(forms, secret)
		}
		out, line := redact.URL(u), logging.Scrub("open "+u+": x")
		for _, s := range forms {
			if strings.Contains(out, s) {
				t.Errorf("URL(%q) = %q holds %q", u, out, s)
			}
			if strings.Contains(line, s) {
				t.Errorf("Scrub of %q = %q holds %q", u, line, s)
			}
		}
	})
}

// spacedSecrets are URLs of schemes that are no network scheme whose
// password (or user) holds a space (R-V15, fix round 1, C1): a piece cut
// at that space looks literal, so rule 0 must never judge one.
var spacedSecrets = []string{
	"gopher://admin:my pw@cam/s",
	"ftp://admin:my pw@cam/s",
	"smb://user:p4ss word@fs/share",
	"vod://admin:s3cr3t pass@nas/x.mp4",
	"movies://admin:my pw@cam/s",
	"gopher://ad^min more@cam/s",
}

// TestCutPiecesAsAtHEAD pins what a value, a config text and a log line
// show of spacedSecrets to HEAD's output (853185a): rule 0 judges whole
// fields only, never a piece of a longer text.
func TestCutPiecesAsAtHEAD(t *testing.T) {
	for _, v := range spacedSecrets {
		if got := redact.Value(v, false); got != redact.Mask {
			t.Errorf("Value(%q, false) = %q, want the mask", v, got)
		}
		if got := redact.Value(v, true); got != redact.Mask {
			t.Errorf("Value(%q, true) = %q, want the mask", v, got)
		}
		if got := redact.URL(v); got != redact.Invalid {
			t.Errorf("URL(%q) = %q, want Invalid", v, got)
		}
		if got := redact.URLWhole(v); got != redact.Invalid {
			t.Errorf("URLWhole(%q) = %q, want Invalid", v, got)
		}
	}
	for _, c := range []struct{ in, want string }{
		{"note: gopher://admin:my pw@cam/s\n", "note: xxxxx\n"},
		{"watermark: {text: ws://admin:my pw@cam/s}\n", "watermark: {text: xxxxx}\n"},
		{"# gopher://admin:my pw@cam/s\nx: 1\n", "# <invalid url>\nx: 1\n"},
		{"x: 1 # gopher://admin:my pw@cam/s\n", "x: 1 # <invalid url>\n"},
		// A whole scalar that is literal is shown as written (R-V15).
		{"note: movies://Phim Hay/tập 1.mp4\n", "note: movies://Phim Hay/tập 1.mp4\n"},
	} {
		got, err := config.Mask([]byte(c.in))
		if err != nil || string(got) != c.want {
			t.Errorf("config.Mask(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	// HEAD showed the rest of the secret here ("dial <invalid url>
	// pw@cam/s failed"); the look-ahead (redact.Ahead) hides it.
	if got := logging.Scrub("dial gopher://admin:my pw@cam/s failed"); got != "dial gopher://xxxxx@cam/s failed" {
		t.Errorf("Scrub = %q", got)
	}
}

// TestTokenWalk pins the token walk of logging.Scrub, redact.Value and
// config.Mask on the final review's probe strings: a userinfo whose secret
// holds a space is hidden by all of them, on every scheme (redact.Ahead);
// a token with a path keeps the reason after it; a token in which nothing
// is hidden keeps its own bytes in a log line; and a token that cannot be
// read keeps the ':' that ends it.
func TestTokenWalk(t *testing.T) {
	const kept = "\x00" // the line, or the value, is unchanged
	for _, c := range []struct {
		v     string // the URL, or the text around it
		scrub string // logging.Scrub("dial " + v + " failed"); kept: unchanged
		value string // redact.Value(v, false) and a plain config.Mask scalar; kept: unchanged
	}{
		// A secret that holds a space (finding 2).
		{"rtsp://tok en@cam/s", "dial rtsp://xxxxx@cam/s failed", redact.Mask},
		{"http://abc def@h/x", "dial http://xxxxx@h/x failed", redact.Mask},
		{"gopher://admin:123 pw@cam/s", "dial gopher://xxxxx@cam/s failed", redact.Mask},
		{"srt://pass phrase@h:9000", "dial srt://xxxxx@h:9000 failed", redact.Mask},
		{"rtsp://tok en@cam/s?token=abc", "dial rtsp://xxxxx@cam/s?token=xxxxx failed", redact.Mask},
		{"rtsp://admin:my pw@cam/s", "dial rtsp://xxxxx@cam/s failed", redact.Mask},
		{"rtsp://u:pa ss/word@cam/s", "dial rtsp://xxxxx@cam/s failed", redact.Mask},
		{"RTSP://admin:12 34@cam/s", "dial RTSP://xxxxx@cam/s failed", redact.Mask},
		// The look-ahead's cost: a host alone before an '@' on its line.
		{"rtsp://cam failed, mail ops@example.org", "dial rtsp://xxxxx@example.org failed", redact.Mask},
		// No look-ahead after a token with a path, a query or a userinfo it
		// reads (R-P18), nor past the line's end or the next token.
		{"pull rtsp://cam/s failed: dial tcp: refused", kept, kept},
		{"rtsp://cam/s failed, mail ops@example.org", kept, kept},
		{"rtsp://cam?x=1 failed, mail ops@example.org", kept, kept},
		{"rtsp://cam\nmail ops@example.org", kept, kept},
		{"rtsp://cam then http://h/x, mail ops@example.org", kept, kept},
		{"rtsp://u:pw@cam failed", "dial rtsp://u:xxxxx@cam failed failed", "rtsp://u:xxxxx@cam failed"},
		// A token in which nothing is hidden keeps its bytes (finding 3).
		{"ingest: vod: movies://tập/a.mp4: no such file", kept, kept},
		{"ingest: vod: movies://Tập 1/a.mp4: no such file", kept, kept},
		{"MOVIES://a/b.ts", kept, kept},
		{"http://h/a%20b", kept, kept},
		// A token that cannot be read keeps the ':' that ends it (finding 4).
		{`ingest: parse scratch://a\..\x.ts: the path holds "\"`, `dial ingest: parse <invalid url>: the path holds "\" failed`, redact.Mask},
		{"movies://a:b/c.ts: no such file", "dial <invalid url>: no such file failed", kept},
		{"movies://[x]/a.mp4: no such file", "dial <invalid url>: no such file failed", kept},
		{"movies://a{b}/a.mp4: no such file", "dial <invalid url>: no such file failed", kept},
		{"movies://a^b|c/a.mp4: no such file", "dial <invalid url>: no such file failed", kept},
	} {
		line := "dial " + c.v + " failed"
		want := c.scrub
		if want == kept {
			want = line
		}
		if got := logging.Scrub(line); got != want {
			t.Errorf("Scrub(%q) = %q, want %q", line, got, want)
		}
		want = c.value
		if want == kept {
			want = c.v
		}
		if got := redact.Value(c.v, false); got != want {
			t.Errorf("Value(%q, false) = %q, want %q", c.v, got, want)
		}
		if want == redact.Mask {
			// The scalar is masked whole, and a comment ends with Invalid in
			// the token's place.
			in := "note: " + strconv.Quote(c.v) + "\n"
			if got, err := config.Mask([]byte(in)); err != nil || !strings.Contains(string(got), redact.Mask) ||
				strings.Contains(string(got), "@") {
				t.Errorf("config.Mask(%q) = %q, %v", in, got, err)
			}
			in = "x: 1 # " + c.v + "\n"
			if got, err := config.Mask([]byte(in)); err != nil || strings.Contains(string(got), "@") {
				t.Errorf("config.Mask(%q) = %q, %v", in, got, err)
			}
		}
	}
	// ingest.Redact writes Invalid in a '\' path's place at the source, so
	// an error keeps its ": " (finding 4 a).
	if got := redact.URLWhole(`scratch://a\..\x.ts`); got != redact.Invalid {
		t.Errorf("URLWhole = %q, want Invalid", got)
	}
}

// spacedPart reports whether s is a non-empty run of [A-Za-z0-9._~-]: a
// half of a planted secret that YAML reads as plain text in a mapping and
// a flow mapping alike.
func spacedPart(s string) bool {
	const extra = "._~-"
	return s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"+extra) == ""
}

// FuzzSpacedSecretHidden plants a secret that holds a space in the
// userinfo of a URL, on any scheme that is a bare name, network schemes
// and the RTMP family included, and checks that neither Value (both ways),
// nor Scrub, nor config.Mask of a plain scalar, a flow mapping or a
// comment shows it, nor either half of it: rule 0 is never applied to a
// piece cut out of the URL (R-V15, fix round 1), and a piece that reads
// as a URL of a host alone (rtsp://tok, or gopher://admin:123 when the
// first half is digits) or does not read is followed to the secret's '@'
// (redact.Ahead, final fix wave).
func FuzzSpacedSecretHidden(f *testing.F) {
	f.Add("gopher", "admin", "my", "pw")
	f.Add("ftp", "admin", "my", "pw")
	f.Add("smb", "user", "p4ss", "word")
	f.Add("vod", "admin", "s3cr3t", "pass")
	f.Add("movies", "admin", "my", "pw")
	f.Add("ws", "admin", "my", "pw")
	f.Add("X-1", "u", "12a", "456")
	f.Add("gopher", "admin", "123", "pw")
	f.Add("rtsp", "admin", "123", "456")
	f.Add("rtsp", "tok", "my", "pw")
	f.Add("http", "abc", "my", "def")
	f.Add("srt", "pass", "9000", "phrase")
	f.Add("rtmp", "u", "12", "key")
	f.Add("rtsps+insecure", "u", "my", "pw")
	f.Add("rtsp", "u", "123456", "://x")
	f.Add("rtsp", "u", "123", "a=://b")
	f.Add("rtsp", "u", "12:34", "5/6")
	f.Fuzz(func(t *testing.T, scheme, user, a, b string) {
		// The scheme is a bare name, the grammar rule 0 looks for before
		// "://": what makes a cut piece look literal; or one with
		// "+insecure", which the RTMP and RTSP families take.
		bare := strings.TrimSuffix(strings.ToLower(scheme), "+insecure")
		// A half of the secret may also hold ':', and the second '/' too:
		// " ://" in a password starts a token of its own (NextSchemed). A
		// '/' before the space ends the authority, so for net/url and the
		// server what follows is a path and there is no password.
		half := func(s, also string) bool {
			for _, c := range also {
				s = strings.ReplaceAll(s, string(c), "")
			}
			return spacedPart(s)
		}
		if !spacedPart(bare) || strings.ContainsAny(bare, "._~") || !unicode.IsLetter(rune(bare[0])) ||
			!spacedPart(user) || !half(a, ":") || strings.HasSuffix(a, ":") || !half(b, ":/") ||
			logging.URLPattern.MatchString(b+"@cam/s") {
			// A second half that is a URL of its own, with a scheme
			// (rtsp://u:123 a://x@cam/s), ends the look-ahead: a residual
			// older than this test's widening, in the backlog.
			return
		}
		secret := a + " " + b
		url := func(s string) string { return scheme + "://" + user + ":" + s + "@cam/s" }
		v := url(secret)
		texts := map[string]func(v string) string{
			"scalar":  func(v string) string { return "note: " + v + "\n" },
			"flow":    func(v string) string { return "watermark: {text: " + v + "}\n" },
			"comment": func(v string) string { return "x: 1 # " + v + "\n" },
		}
		scrub := func(v string) string { return "dial " + v + " failed" }
		// The secret, or a half of it, must be no part of the fixed text
		// around it, nor of Invalid ("d u" is in "<invalid url>") or the
		// mask.
		around := []string{
			redact.Invalid, redact.Mask, scrub(url("\x00")), strings.ToLower(scrub(url("\x00"))),
			// A half that holds ':' or '/' may be part of a mask's form.
			strings.ToLower(scheme) + "://" + redact.Mask + "@cam/s", strings.ToLower(url(redact.Mask)),
		}
		for _, f := range texts {
			around = append(around, f(url("\x00")))
		}
		parts := []string{secret, a, b}
		for _, x := range around {
			parts = slices.DeleteFunc(parts, func(p string) bool { return strings.Contains(x, p) })
		}
		if !slices.Contains(parts, secret) {
			return
		}
		shown := map[string]string{
			"Value(false)": redact.Value(v, false),
			"Value(true)":  redact.Value(v, true),
			"URLWhole":     redact.URLWhole(v),
			"Scrub":        logging.Scrub(scrub(v)),
		}
		for name, f := range texts {
			out, err := config.Mask([]byte(f(v)))
			if err != nil {
				continue
			}
			shown["config.Mask "+name] = string(out)
		}
		for name, out := range shown {
			for _, p := range parts {
				if strings.Contains(out, p) {
					t.Errorf("%s of %q = %q shows %q", name, v, out, p)
				}
			}
		}
	})
}

// A "://" with no scheme before it that starts with a letter (FuzzSpaced-
// SecretHidden's seed 4c7d144d7cf9a388: U+0130 lowers to 'i', so the fuzz
// test took it for a bare name): no URL reads it, and a log line, a config
// scalar or a URL that holds it nested showed the userinfo whole. net/url's own error quotes
// such a URL, so a log line holds it whenever one is mistyped. Every path
// hides the secret, with or without a space in it.
func TestSchemelessUserinfoHidden(t *testing.T) {
	const secret = "Zq7hunterZq7"
	for _, v := range []string{
		"\u0130://0:" + secret + " 0@cam/s",
		"\u0130://u:" + secret + "@cam/s",
		"\u212a://u:" + secret + "@cam/s",
		"\u00e9://u:pw " + secret + "@cam/s",
		"x\u0130://u:" + secret + "@cam/s",
		"1://u:" + secret + "@cam/s",
		"-://u:" + secret + "@cam/s",
		"://u:" + secret + "@cam/s",
		"://u:pw " + secret + "@cam/s",
		// Nested in another URL, raw and escaped (findNested).
		"http://gw/x?u=\u0130://u:" + secret + "@h/s",
		"http://gw/relay/1://u:" + secret + "@h/s",
		"http://gw/x#\u0130://u:" + secret + "@h/s",
		"http://gw/x?u=%3A%2F%2Fu:" + secret + "@h/s",
		"rtmp://h/app/\u0130://u:" + secret + "@h/s",
		// A secret that holds white space and a "://" with no scheme: the
		// look-ahead for its '@' goes past that "://" (NextSchemed).
		"rtsp://u:" + secret + " ://Qv9@cam/s",
		"rtsp://u:" + secret + " a=://Qv9@cam/s",
		"rtsp://u:" + secret + " \u00e9://Qv9@cam/s",
		"\u0130://u:" + secret + " ://Qv9@cam/s",
		// One whose second half no URL reads (FuzzSpacedSecretHidden's
		// seed 2999b63db9bb772d): in a comment its token ends the line,
		// and the '@' with it (config's atRest).
		"rtsp://u:" + secret + " ://:Qv9/@cam/s",
	} {
		shown := map[string]string{
			"URL":                      redact.URL(v),
			"Value(false)":             redact.Value(v, false),
			"Value(true)":              redact.Value(v, true),
			"Scrub":                    logging.Scrub("dial " + v + " failed"),
			"Scrub of net/url's error": logging.Scrub(fmt.Sprintf("parse %q: missing protocol scheme", v)),
		}
		for name, f := range map[string]func(string) string{
			"scalar":  func(v string) string { return "note: " + v + "\n" },
			"flow":    func(v string) string { return "watermark: {text: " + v + "}\n" },
			"comment": func(v string) string { return "x: 1 # " + v + "\n" },
			"url": func(v string) string {
				return "streams:\n  - name: cam\n    inputs:\n      - url: " + strconv.Quote(v) + "\n"
			},
		} {
			out, err := config.Mask([]byte(f(v)))
			var syntax *config.SyntaxError
			if errors.As(err, &syntax) {
				continue // {text: ://u:…} is no YAML
			}
			if err != nil {
				t.Errorf("config.Mask %s of %q: %v", name, v, err)
				continue
			}
			shown["config.Mask "+name] = string(out)
		}
		for name, out := range shown {
			if strings.Contains(out, secret) || strings.Contains(out, secret[3:]) || strings.Contains(out, "Qv9") {
				t.Errorf("%s of %q = %q shows the secret", name, v, out)
			}
		}
	}
}

// A "://" with no scheme and nothing to hide keeps its bytes: it is
// judged as a URL with a placeholder scheme (redact.URL), and a
// placeholder such as the VOD hint is no token at all. net/url's error and
// net/http's stay readable, closing quote included.
func TestSchemelessReadable(t *testing.T) {
	for _, line := range []string{
		`parse "://cam:554/live?channel=1": missing protocol scheme`,
		`Get "://127.0.0.1:8080/x": unsupported protocol scheme ""`,
		"write <vod_name>://<path in the VOD>; the VOD mounts are: clips, movies",
		"listen udp://:5000 and http://127.0.0.1:8080 at 12:30:05",
		"see ://h/x?mode=caller&latency=200 now",
	} {
		assert.Equal(t, line, logging.Scrub(line), "Scrub")
		assert.Equal(t, line, redact.Value(line, false), "Value as text")
		for _, text := range []string{"note: " + strconv.Quote(line) + "\n", "x: 1 # " + line + "\n"} {
			out, err := config.Mask([]byte(text))
			if assert.NoError(t, err, text) {
				assert.Equal(t, text, string(out))
			}
		}
	}
	// What a URL hides in it is hidden, the rest kept.
	assert.Equal(t, "://u:xxxxx@cam/s", redact.URL("://u:pw@cam/s"))
	assert.Equal(t, "://h/x?token=xxxxx", redact.URL("://h/x?token=t0k"))
	assert.True(t, redact.Masked("://u:xxxxx@cam/s"))
	// Hidden, the token is URL's form, as one with a scheme is
	// (parse "rtsp://u:xxxxx@cam/s%22: …).
	assert.Equal(t, `parse "://u:xxxxx@cam/s%22: missing protocol scheme`, logging.Scrub(`parse "://u:pw@cam/s": missing protocol scheme`))
}
