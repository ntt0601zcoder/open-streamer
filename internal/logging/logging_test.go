package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

func TestNewLevelsAndFormats(t *testing.T) {
	var buf bytes.Buffer
	log, err := New(&buf, "", "")
	if err != nil {
		t.Fatal(err)
	}
	log.Debug("dropped")
	log.Info("hello", "n", 1)
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("lines = %q, want exactly one", lines)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatalf("not JSON: %v: %s", err, lines[0])
	}
	for _, k := range []string{"time", "level", "msg"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing %q in %s", k, lines[0])
		}
	}

	buf.Reset()
	log, err = New(&buf, "debug", "text")
	if err != nil {
		t.Fatal(err)
	}
	log.Debug("hi")
	if out := buf.String(); !strings.Contains(out, "msg=hi") || json.Valid([]byte(out)) {
		t.Errorf("text output = %q", out)
	}

	for _, c := range [][2]string{{"loud", "json"}, {"info", "xml"}} {
		if _, err := New(&buf, c[0], c[1]); err == nil {
			t.Errorf("New(%q, %q) succeeded, want error", c[0], c[1])
		}
	}
	for _, lv := range []string{"debug", "info", "warn", "error"} {
		if _, err := New(&buf, lv, "json"); err != nil {
			t.Errorf("level %q: %v", lv, err)
		}
	}
}

// A password hash an error quotes, whole or cut short, is hidden.
func TestScrubHashes(t *testing.T) {
	const h = "pbkdf2-sha256$600000$c2FsdHNhbHRzYWx0c2FsdA$a2V5+a2V5/a2V5"
	for in, want := range map[string]string{
		"field password:" + h + " not found":            "field password:xxxxx not found",
		"field password:" + h[:45] + "… not found":      "field password:xxxxx… not found",
		`rtsp://u:pw@h/s and "` + h + `", twice ` + h:   `rtsp://u:xxxxx@h/s and "xxxxx", twice xxxxx`,
		"the hash has 599999 iterations: pbkdf2-sha256": "the hash has 599999 iterations: pbkdf2-sha256",
	} {
		if got := Scrub(in); got != want {
			t.Errorf("Scrub(%q) = %q, want %q", in, got, want)
		}
		if got := Scrub(want); got != want {
			t.Errorf("Scrub(%q) = %q, want it kept", want, got)
		}
	}
}

// A sign-in token of the API, wherever a client put it, is hidden: as a
// message's text, an attribute and an error, whole or cut.
func TestScrubSignInTokens(t *testing.T) {
	tok := redact.SignInPrefix + strings.Repeat("aZ0_-", 8) + "abc"
	for in, want := range map[string]string{
		"failed login of " + tok:                             "failed login of xxxxx",
		"Authorization: Bearer " + tok + ", then":            "Authorization: Bearer xxxxx, then",
		"http://h/api/v1/me?x=" + tok + " and " + tok[:30]:   "http://h/api/v1/me?x=xxxxx and xxxxx",
		"an asset named " + redact.SignInPrefix + "logo.png": "an asset named " + redact.SignInPrefix + "logo.png",
	} {
		if got := Scrub(in); got != want {
			t.Errorf("Scrub(%q) = %q, want %q", in, got, want)
		}
		if got := Scrub(want); got != want {
			t.Errorf("Scrub(%q) = %q, want it kept", want, got)
		}
	}
	var buf bytes.Buffer
	log, err := New(&buf, "info", "json")
	if err != nil {
		t.Fatal(err)
	}
	log.Warn("api: failed login", "user", tok, "err", errors.New("no user "+tok), "note", "cut "+tok[:32])
	if out := buf.String(); strings.Contains(out, tok[:25]) || !strings.Contains(out, `"user":"xxxxx"`) {
		t.Errorf("the line holds the token: %s", out)
	}
}

func TestScrub(t *testing.T) {
	in := `open rtsp://u:hunter2@cam/1 failed, then srt://h:9?passphrase=topsecret&x=1`
	out := Scrub(in)
	for _, s := range []string{"hunter2", "topsecret"} {
		if strings.Contains(out, s) {
			t.Errorf("%q leaked in %q", s, out)
		}
	}
	for _, s := range []string{"cam/1", "x=1"} {
		if !strings.Contains(out, s) {
			t.Errorf("%q lost in %q", s, out)
		}
	}

	if out := Scrub("rtmp://h/live/secretkey"); strings.Contains(out, "secretkey") {
		t.Errorf("rtmp key leaked: %q", out)
	}
	out = Scrub("push to rtmps+insecure://u:pw@h/live/secretkey failed")
	for _, s := range []string{"pw", "secretkey"} {
		if strings.Contains(out, s) {
			t.Errorf("%q leaked in %q", s, out)
		}
	}
	if !strings.Contains(out, "rtmps+insecure://") {
		t.Errorf("scheme lost in %q", out)
	}
	out = Scrub("refused rtmp+insecure://u:pw@h/live/secretkey?token=t0k here")
	for _, s := range []string{"pw", "secretkey", "t0k"} {
		if strings.Contains(out, s) {
			t.Errorf("%q leaked in %q", s, out)
		}
	}
	if !strings.Contains(out, "rtmp+insecure://") {
		t.Errorf("scheme lost in %q", out)
	}

	out = Scrub("input https+insecure://u:pw@h/live.m3u8?token=t0k failed")
	if want := "input https+insecure://u:xxxxx@h/live.m3u8?token=xxxxx failed"; out != want {
		t.Errorf("got %q, want %q", out, want)
	}

	out = Scrub(`rtsp://u:pa'ss"w<d@cam/1 down`)
	for _, s := range []string{"pa'ss", `"w`, "w<d", "ss", "pa'"} {
		if strings.Contains(out, s) {
			t.Errorf("password piece %q leaked in %q", s, out)
		}
	}
	if !strings.HasSuffix(out, " down") {
		t.Errorf("trailing word lost: %q", out)
	}

	const plain = "no url here: a:b/c"
	if got := Scrub(plain); got != plain {
		t.Errorf("Scrub(plain) = %q", got)
	}
}

type valuer struct{ u string }

func (v valuer) LogValue() slog.Value { return slog.StringValue("via " + v.u) }

func TestHandlerScrubs(t *testing.T) {
	var buf bytes.Buffer
	log, err := New(&buf, "debug", "json")
	if err != nil {
		t.Fatal(err)
	}
	u1 := "rtsp://a:pw1x@host1/1"
	u2 := "rtsp://b:pw2x@host2/1"
	u3 := "rtsp://c:pw3x@host3/1"
	u4 := "rtsp://d:pw4x@host4/1"
	u5 := "rtsp://e:pw5x@host5/1"
	log.With("url", u1).Error("failed "+u2, "err", fmt.Errorf("dial %s: refused", u3),
		slog.Group("g", "url", u4), "Token", "abc123", "password", "pw",
		"v", valuer{u5}, slog.Group("authorization", "x", "y"))
	out := buf.String()
	for _, s := range []string{"pw1x", "pw2x", "pw3x", "pw4x", "pw5x", "abc123", `"pw"`, `"y"`} {
		if strings.Contains(out, s) {
			t.Errorf("%q leaked: %s", s, out)
		}
	}
	for i := 1; i <= 5; i++ {
		if h := fmt.Sprintf("host%d", i); !strings.Contains(out, h) {
			t.Errorf("%s lost: %s", h, out)
		}
	}

	// WithGroup then WithAttrs still scrubs.
	buf.Reset()
	log.WithGroup("w").With("secret", "s3", "u", u1).Info("x")
	if out := buf.String(); strings.Contains(out, "s3") || strings.Contains(out, "pw1x") {
		t.Errorf("leak via WithGroup: %s", out)
	}
	if !log.Handler().Enabled(t.Context(), slog.LevelDebug) {
		t.Error("Enabled should delegate")
	}
}

func TestHandlerKeepsStructure(t *testing.T) {
	var buf bytes.Buffer
	log, err := New(&buf, "info", "json")
	if err != nil {
		t.Fatal(err)
	}
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	log.Info("m", "i", 42, "b", true, "d", 1500*time.Millisecond, "t", ts, "f", 1.5,
		slog.Group("grp", "k", 7))
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m["i"] != float64(42) || m["b"] != true || m["d"] != float64(1.5e9) || m["f"] != 1.5 {
		t.Errorf("values changed: %v", m)
	}
	if m["t"] != "2026-01-02T03:04:05Z" {
		t.Errorf("time = %v", m["t"])
	}
	g, ok := m["grp"].(map[string]any)
	if !ok || g["k"] != float64(7) {
		t.Errorf("group = %v", m["grp"])
	}
}

type strg struct{ u string }

func (s strg) String() string { return "dial " + s.u }

type nilErr struct{ msg string }

func (e *nilErr) Error() string { return e.msg }

type holder struct {
	Name string
	URL  string
}

func TestHandlerScrubsAnyValues(t *testing.T) {
	const pw = "rtsp://u:pwsecret@cam/1?token=qsecret"
	pu, err := url.Parse(pw)
	if err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"json", "text"} {
		t.Run(format, func(t *testing.T) {
			var buf bytes.Buffer
			log, err := New(&buf, "info", format)
			if err != nil {
				t.Fatal(err)
			}
			log.Info("m", "u", pu, "s", strg{pw}, "l", []string{pw}, "h", holder{"n", pw},
				"mp", map[string]string{"k": pw}, "k", "v", "api_key", "ak", "ok", []int{1, 2})
			out := buf.String()
			for _, s := range []string{"pwsecret", "qsecret", `"ak"`, "=ak"} {
				if strings.Contains(out, s) {
					t.Errorf("%q leaked: %s", s, out)
				}
			}
			if strings.Count(out, "cam/1") != 5 {
				t.Errorf("hosts lost: %s", out)
			}
			if !strings.Contains(out, "[1 2]") && !strings.Contains(out, "[1,2]") {
				t.Errorf("plain slice changed: %s", out)
			}
		})
	}
}

func TestHandlerTypedNil(t *testing.T) {
	var buf bytes.Buffer
	log, err := New(&buf, "info", "text")
	if err != nil {
		t.Fatal(err)
	}
	log.Info("m", "u", (*url.URL)(nil), "e", error((*nilErr)(nil)))
	out := buf.String()
	if strings.Count(out, "<nil>") != 2 {
		t.Errorf("output = %s", out)
	}
}

func TestHandlerScrubsURLValue(t *testing.T) {
	u := url.URL{Scheme: "srt", Host: "h:9", RawQuery: "passphrase=qsecret&x=1", Path: "/live/pathsecret"}
	r := url.URL{Scheme: "rtmp", Host: "h", Path: "/live/streamkeyval"}
	for _, format := range []string{"json", "text"} {
		var buf bytes.Buffer
		log, err := New(&buf, "info", format)
		if err != nil {
			t.Fatal(err)
		}
		log.Info("m", "u", u, "r", r)
		out := buf.String()
		for _, s := range []string{"qsecret", "streamkeyval"} {
			if strings.Contains(out, s) {
				t.Errorf("%s: %q leaked: %s", format, s, out)
			}
		}
		if !strings.Contains(out, "x=1") {
			t.Errorf("%s: x=1 lost: %s", format, out)
		}
	}
}

func TestScrubEmbeddedCredentials(t *testing.T) {
	var buf bytes.Buffer
	log, err := New(&buf, "debug", "json")
	if err != nil {
		t.Fatal(err)
	}
	log.Info("open rtsp://192.0.2.1/user=admin_password=tlJwpbo6_channel=1: refused",
		"pwd", "pwdvalue7", "srt_passphrase", "passvalue7", "X-Amz-Signature", "sigvalue7", "api_key", "keyvalue7",
		"user", "admin7", "stream", "cam7", "input", "rtsp://cam/s7")
	out := buf.String()
	for _, s := range []string{"tlJwpbo6", "pwdvalue7", "passvalue7", "sigvalue7", "keyvalue7"} {
		if strings.Contains(out, s) {
			t.Errorf("%q leaked in %s", s, out)
		}
	}
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"pwd", "srt_passphrase", "X-Amz-Signature", "api_key"} {
		if m[k] != "xxxxx" {
			t.Errorf("%s = %v, want xxxxx", k, m[k])
		}
	}
	for k, v := range map[string]string{"user": "admin7", "stream": "cam7", "input": "rtsp://cam/s7"} {
		if m[k] != v {
			t.Errorf("%s = %v, want %s", k, m[k], v)
		}
	}
	if !strings.Contains(m["msg"].(string), "user=admin_password=xxxxx_channel=1") {
		t.Errorf("msg = %v", m["msg"])
	}
}

// TestScrubTokenWalk pins Scrub's own branches (the probe table is
// redact's TestTokenWalk): a spaced userinfo read through its '@', the
// next token judged on its own, a token kept as written, and the ':' kept
// after an unreadable token.
func TestScrubTokenWalk(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"dial rtsp://tok en@cam/s?token=abc failed", "dial rtsp://xxxxx@cam/s?token=xxxxx failed"},
		{"a rtsp://a b@xrtsp://u:pw@h/s z", "a rtsp://xxxxx@xrtsp://u:xxxxx@h/s z"},
		{"open movies://tập/a.mp4: no such file", "open movies://tập/a.mp4: no such file"},
		{"parse movies://a:b/c.ts: no such file", "parse <invalid url>: no such file"},
		{"parse movies://a:b/c.ts no such file", "parse <invalid url> no such file"},
		{"no url here", "no url here"},
		{"a :// b", "a :// b"},
	} {
		if got := Scrub(c.in); got != c.want {
			t.Errorf("Scrub(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// HidePaths names a path by its config key wherever an os or exec error of
// the tree carries one, joined and wrapped errors included.
func TestHidePaths(t *testing.T) {
	const dir = "/srv/secret/assets"
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"plain", errors.New("disk full"), "disk full"},
		{
			"path", fmt.Errorf("asset: write: %w", &fs.PathError{Op: "open", Path: dir + "/.a.png.tmp", Err: syscall.EACCES}),
			"asset: write: open KEY: permission denied",
		},
		{
			"link", fmt.Errorf("asset: write: rename: %w", &os.LinkError{Op: "rename", Old: dir + "/.a.png.tmp", New: dir + "/a.png", Err: syscall.EROFS}),
			"asset: write: rename: rename KEY KEY: read-only file system",
		},
		{
			"exec", fmt.Errorf("transcode: spawn: %w", &exec.Error{Name: "/opt/bin/ostranscoder", Err: exec.ErrNotFound}),
			`transcode: spawn: exec: "KEY": executable file not found in $PATH`,
		},
		{
			"joined, the longer path first", errors.Join(
				&fs.PathError{Op: "stat", Path: dir, Err: syscall.ENOENT},
				&fs.PathError{Op: "open", Path: dir + "/a.png", Err: syscall.ENOENT},
			),
			"stat KEY: no such file or directory\nopen KEY: no such file or directory",
		},
		{"a URL is scrubbed", errors.New("get http://u:pw@h/x: refused"), "get http://u:xxxxx@h/x: refused"},
		{
			"one-byte paths and .. are left alone", errors.Join(
				&fs.PathError{Op: "open", Path: "/", Err: syscall.EACCES},
				&fs.PathError{Op: "open", Path: ".", Err: syscall.EACCES},
				&fs.PathError{Op: "open", Path: "..", Err: syscall.EACCES},
			),
			"open /: permission denied\nopen .: permission denied\nopen ..: permission denied",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := HidePaths(c.err, "KEY")
			if got != c.want {
				t.Errorf("HidePaths = %q, want %q", got, c.want)
			}
			if strings.Contains(got, "/srv/") || strings.Contains(got, "/opt/") {
				t.Errorf("a path is left: %q", got)
			}
		})
	}
}

// Scrub hides the credential of a network URL without "//" quoted raw in a
// line, which no "://" token covers: rule 6's forms, a query-only form and
// one nested in a "://" token; other words keep their bytes (residual
// round, defense in depth).
func TestScrubBareURLs(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"parse rtsp:/user:hunter2@h/x failed", "parse rtsp:xxxxx failed"},
		{`dial "rtsp:user:hunter2@h/x": refused`, `dial "rtsp:xxxxx": refused`},
		{"open srt:?mode=caller&passphrase=topsecret now", "open srt:?mode=caller&passphrase=xxxxx now"},
		{"(RTMP:h/app/secretkey?token=topsecret)", "(rtmp:xxxxx)"},
		// The token pass hides a nested value to the token's end.
		{"get http://h/x.m3u8?u=rtsp:/user:hunter2@h/x: 404", "get http://h/x.m3u8?u=rtsp:xxxxx 404"},
		{"try rtsp:///user:hunter2@h/x then", "try rtsp:xxxxx then"},
		{"\trtsp:/u:hunter2@h\n", "\trtsp:xxxxx\n"},
	} {
		if got := Scrub(c.in); got != c.want {
			t.Errorf("Scrub(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	for _, s := range []string{
		"dial udp: lookup h: no such host", "rtsp: session ended", "listen udp:5000", "http: server closed",
		"movies:/a@b.mp4", "time: 10:30:00", "a:b@c", "",
	} {
		if got := Scrub(s); got != s {
			t.Errorf("Scrub(%q) = %q, want it as it is", s, got)
		}
	}
}

// Scrub's work grows with the line, and its constant is small: a line 8
// times as long takes less than 32 times as long (64 were it quadratic),
// and the longest is scrubbed under a ceiling. A "://" with no scheme is
// a token where it may hold a credential, and the look-ahead for a
// secret's '@' reads the line once for all its tokens (redact.Lookahead):
// it read up to 4 KiB for each token, 2.8 s for 512 KiB of "://x ".
func TestScrubIsLinear(t *testing.T) {
	const small, times, ratioBound = 64 << 10, 8, 32.0
	slow := time.Duration(1)
	if raceEnabled {
		slow = 10 // the race detector makes everything slower
	}
	for _, c := range []struct {
		unit    string
		ceiling time.Duration
	}{
		{"://x ", 200 * time.Millisecond},
		{"://a=1 ", time.Second},
		{"\u0130://u:p w ", time.Second},
		{"rtsp://u:p w ", time.Second},
		{"a://x ", time.Second},
		{"://x@", time.Second},
	} {
		text := func(n int) string { return strings.Repeat(c.unit, n/len(c.unit)) }
		best := func(s string) time.Duration {
			d := time.Duration(1 << 62)
			for range 2 {
				start := time.Now()
				Scrub(s)
				d = min(d, time.Since(start))
			}
			return d
		}
		a, b := text(small), text(times*small)
		ratio, large := 0.0, time.Duration(0)
		for range 3 {
			var short time.Duration
			short, large = best(a), best(b)
			ratio = float64(large) / float64(max(short, time.Millisecond))
			t.Logf("%q: %d bytes in %s, %d bytes in %s: %.1f times", c.unit, len(a), short, len(b), large, ratio)
			if ratio < ratioBound && large < slow*c.ceiling {
				break
			}
		}
		if ratio >= ratioBound {
			t.Errorf("%q: the work grows %.1f times for %d times the line", c.unit, ratio, times)
		}
		if large >= slow*c.ceiling {
			t.Errorf("%q: %d bytes in %s, over %s", c.unit, len(b), large, slow*c.ceiling)
		}
	}
}

// A logger made with NewLeveled judges every line by the level at the time
// it is written, a logger derived from it before the change included.
func TestNewLeveledFollowsTheLevel(t *testing.T) {
	var buf bytes.Buffer
	var level slog.LevelVar
	log, err := NewLeveled(&buf, &level, "json")
	if err != nil {
		t.Fatal(err)
	}
	child := log.With("part", "child")
	log.Debug("first")
	child.Debug("first child")
	if buf.Len() != 0 {
		t.Fatalf("debug lines at info: %s", buf.String())
	}
	level.Set(slog.LevelDebug)
	log.Debug("second")
	child.Debug("second child")
	if out := buf.String(); strings.Count(out, "\n") != 2 || !strings.Contains(out, `"msg":"second"`) || !strings.Contains(out, `"msg":"second child"`) {
		t.Fatalf("after debug: %s", out)
	}
	buf.Reset()
	level.Set(slog.LevelError)
	log.Warn("third")
	child.Info("third child")
	log.Error("fourth")
	if out := buf.String(); strings.Count(out, "\n") != 1 || !strings.Contains(out, `"msg":"fourth"`) {
		t.Fatalf("after error: %s", out)
	}
	if _, err := NewLeveled(&buf, &level, "xml"); err == nil {
		t.Error("NewLeveled with the format xml succeeded, want error")
	}
}

func TestParseLevel(t *testing.T) {
	for text, want := range map[string]slog.Level{
		"": slog.LevelInfo, "info": slog.LevelInfo, "debug": slog.LevelDebug, "warn": slog.LevelWarn, "error": slog.LevelError,
	} {
		got, err := ParseLevel(text)
		if err != nil || got != want {
			t.Errorf("ParseLevel(%q) = %v, %v, want %v", text, got, err, want)
		}
	}
	if _, err := ParseLevel("loud"); err == nil {
		t.Error("ParseLevel(loud) succeeded, want error")
	}
}
