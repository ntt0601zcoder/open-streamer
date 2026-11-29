package redact_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode"

	"github.com/ntt0601zcoder/open-streamer/internal/config"
	"github.com/ntt0601zcoder/open-streamer/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/internal/redact"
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
	if got := logging.Scrub("dial gopher://admin:my pw@cam/s failed"); got != "dial <invalid url> pw@cam/s failed" {
		t.Errorf("Scrub = %q", got)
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
// userinfo of a URL whose scheme is no network scheme, and checks that
// neither Value (both ways), nor Scrub, nor config.Mask of a plain scalar,
// a flow mapping or a comment shows it: rule 0 is never applied to a piece
// cut out of the URL (R-V15, fix round 1). A first half of digits only is
// left out: the piece before the space then reads as a host and a port
// (gopher://admin:123), which HEAD (853185a) shows on every scheme, rtsp
// included; that is no work of rule 0's.
func FuzzSpacedSecretHidden(f *testing.F) {
	f.Add("gopher", "admin", "my", "pw")
	f.Add("ftp", "admin", "my", "pw")
	f.Add("smb", "user", "p4ss", "word")
	f.Add("vod", "admin", "s3cr3t", "pass")
	f.Add("movies", "admin", "my", "pw")
	f.Add("ws", "admin", "my", "pw")
	f.Add("X-1", "u", "12a", "456")
	f.Fuzz(func(t *testing.T, scheme, user, a, b string) {
		// The scheme is a bare name, the grammar rule 0 looks for before
		// "://": what makes a cut piece look literal.
		if !spacedPart(scheme) || strings.ContainsAny(scheme, "._~") || !unicode.IsLetter(rune(scheme[0])) ||
			!spacedPart(user) || !spacedPart(a) || !spacedPart(b) ||
			redact.NetworkScheme(scheme) || redact.RTMPScheme(strings.TrimSuffix(strings.ToLower(scheme), "+insecure")) {
			return
		}
		if strings.Trim(a, "0123456789") == "" {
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
		// The secret must be no part of the fixed text around it, nor of
		// Invalid ("d u" is in "<invalid url>").
		around := []string{redact.Invalid, scrub(url("\x00"))}
		for _, f := range texts {
			around = append(around, f(url("\x00")))
		}
		for _, x := range around {
			if strings.Contains(x, secret) {
				return
			}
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
			if strings.Contains(out, secret) {
				t.Errorf("%s of %q = %q shows %q", name, v, out, secret)
			}
		}
	})
}
