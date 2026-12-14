package token

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	testSecret = []byte("0123456789abcdef0123456789abcdef") // 32 bytes
	testExp    = time.Unix(2000000000, 0)
	testNow    = time.Unix(1900000000, 0)
	tokenRE    = regexp.MustCompile(`^[0-9]{1,12}(\.[A-Za-z0-9_-]{1,64})?\.[A-Za-z0-9_-]{43}$`)
)

func mustSign(t testing.TB, secret []byte, c Claims) string {
	t.Helper()
	text, err := Sign(secret, c)
	require.NoError(t, err)
	return text
}

// rawSig is the signature part of a token over msg, computed independently of the package.
func rawSig(secret []byte, msg string) string {
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(msg))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

func TestSignVerifyRoundTrip(t *testing.T) {
	for _, c := range []Claims{
		{Action: Play, Stream: "cam", Expires: testExp},
		{Action: Play, Stream: "cam", Expires: testExp, ID: "viewer-7"},
		{Action: Publish, Stream: "live/cam ü", Expires: time.Unix(1, 0), ID: strings.Repeat("Z", MaxIDBytes)},
		{Action: Play, Stream: strings.Repeat("s", MaxStreamBytes), Expires: time.Unix(999999999999, 0), ID: strings.Repeat("_", MaxIDBytes)},
	} {
		text := mustSign(t, testSecret, c)
		assert.Regexp(t, tokenRE, text)
		assert.LessOrEqual(t, len(text), MaxBytes)
		got, err := Verify(testSecret, c.Action, c.Stream, text, time.Unix(0, 0))
		require.NoError(t, err)
		assert.Equal(t, c.Action, got.Action)
		assert.Equal(t, c.Stream, got.Stream)
		assert.Equal(t, c.ID, got.ID)
		assert.True(t, c.Expires.Equal(got.Expires))
	}
}

func TestSignTruncatesToSeconds(t *testing.T) {
	a := mustSign(t, testSecret, Claims{Action: Play, Stream: "cam", Expires: testExp.Add(999 * time.Millisecond)})
	b := mustSign(t, testSecret, Claims{Action: Play, Stream: "cam", Expires: testExp})
	assert.Equal(t, b, a)
}

// ExpiresAfter rounds now + ttl up to the second, never down.
func TestExpiresAfter(t *testing.T) {
	base := time.Unix(1_800_000_000, 0)
	for _, c := range []struct {
		now  time.Time
		ttl  time.Duration
		want time.Time
	}{
		{base, time.Hour, base.Add(time.Hour)},
		{base.Add(time.Nanosecond), time.Hour, base.Add(time.Hour + time.Second)},
		{base.Add(999 * time.Millisecond), time.Second, base.Add(2 * time.Second)},
		{base.Add(500 * time.Millisecond), 500 * time.Millisecond, base.Add(time.Second)},
	} {
		got := ExpiresAfter(c.now, c.ttl)
		assert.True(t, got.Equal(c.want), "%v + %v: %v, want %v", c.now, c.ttl, got, c.want)
		assert.False(t, got.Before(c.now.Add(c.ttl)), "never less than ttl")
		assert.Zero(t, got.Nanosecond())
	}
}

func TestVerifyKnownVector(t *testing.T) {
	secret := []byte("0123456789abcdef")
	want := "2000000000." + rawSig(secret, "openstreamer-token-v1\nplay\ncam\n2000000000\n")
	got := mustSign(t, secret, Claims{Action: Play, Stream: "cam", Expires: testExp})
	assert.Equal(t, want, got)
	// The literal doc.go's openssl line prints for this vector.
	assert.Equal(t, "2000000000.suMA5x0cKNhPSFfZgkRxMVD2bIvRCvXvnmggTfTXGrU", got)

	c, err := Verify(secret, Play, "cam", want, testNow)
	require.NoError(t, err)
	assert.Equal(t, Claims{Action: Play, Stream: "cam", Expires: testExp}, c)

	wantID := "2000000000.viewer-7." + rawSig(secret, "openstreamer-token-v1\nplay\ncam\n2000000000\nviewer-7")
	assert.Equal(t, wantID, mustSign(t, secret, Claims{Action: Play, Stream: "cam", Expires: testExp, ID: "viewer-7"}))
}

type refuseRow struct {
	name   string
	secret []byte
	action Action
	stream string
	text   string
	now    time.Time
	want   error
}

func refuseRows(t testing.TB) []refuseRow {
	t.Helper()
	plain := mustSign(t, testSecret, Claims{Action: Play, Stream: "cam", Expires: testExp})
	withID := mustSign(t, testSecret, Claims{Action: Play, Stream: "cam", Expires: testExp, ID: "viewer-7"})
	sig := plain[strings.LastIndexByte(plain, '.')+1:]
	idSig := withID[strings.LastIndexByte(withID, '.')+1:]

	std := base64.RawStdEncoding.EncodeToString(mustDecode(t, sig))
	if !strings.ContainsAny(std, "+/") {
		// Force a standard-alphabet character so the row tests what it names.
		std = "+" + std[1:]
	}
	row := func(name, text string, want error) refuseRow {
		return refuseRow{name: name, secret: testSecret, action: Play, stream: "cam", text: text, now: testNow, want: want}
	}
	rows := []refuseRow{
		row("another stream", plain, ErrSignature),
		row("action publish for a play token", plain, ErrSignature),
		row("another secret", plain, ErrSignature),
		row("empty secret", plain, ErrSignature),
		row("short secret", plain, ErrSignature),
		row("unknown action", plain, ErrSignature),
		row("stream with a control byte", plain, ErrSignature),
		row("id changed", "2000000000.viewer-8."+idSig, ErrSignature),
		row("id removed", "2000000000."+idSig, ErrSignature),
		row("id added", "2000000000.viewer-7."+sig, ErrSignature),
		row("exp changed", "2000000001."+sig, ErrSignature),
		row("now == exp", plain, ErrExpired),
		row("now after exp", plain, ErrExpired),
		row("forged token with a past exp", "1000."+sig, ErrSignature),
		row("forged token with a past exp, signature of another stream", "1000."+rawSig(testSecret, "openstreamer-token-v1\nplay\ndog\n1000\n"), ErrSignature),
		row("one part", "2000000000", ErrMalformed),
		row("one part, a signature only", sig, ErrMalformed),
		row("four parts", "2000000000.viewer-7.x."+idSig, ErrMalformed),
		row("empty id", "2000000000.."+sig, ErrMalformed),
		row("id of 65 bytes", "1."+strings.Repeat("a", 65)+"."+sig, ErrMalformed),
		row("exp 007", "007."+sig, ErrMalformed),
		row("exp 0", "0."+sig, ErrMalformed),
		row("exp empty", "."+sig, ErrMalformed),
		row("exp -1", "-1."+sig, ErrMalformed),
		row("exp with a letter", "2000000000a."+sig, ErrMalformed),
		row("exp of 13 digits", "1000000000000."+sig, ErrMalformed),
		row("sig of 42 chars", "2000000000."+sig[:42], ErrMalformed),
		row("sig of 44 chars", "2000000000."+sig+"A", ErrMalformed),
		row("sig empty", "2000000000.", ErrMalformed),
		row("sig padded", "2000000000."+sig+"=", ErrMalformed),
		row("sig in standard base64", "2000000000."+std, ErrMalformed),
		row("byte outside the alphabet", "2000000000."+sig[:42]+"~", ErrMalformed),
		row("a space", "2000000000 ."+sig, ErrMalformed),
		row("a NUL", "2000000000.\x00"+sig[1:], ErrMalformed),
		row("a byte above 0x7f", "2000000000.\xc3"+sig[1:], ErrMalformed),
		row("empty text", "", ErrMalformed),
		row("one byte over the bound", "1."+strings.Repeat("a", 76)+"."+sig, ErrMalformed),
	}
	for i := range rows {
		switch rows[i].name {
		case "another stream":
			rows[i].stream = "dog"
		case "action publish for a play token":
			rows[i].action = Publish
		case "another secret":
			rows[i].secret = []byte("fedcba9876543210fedcba9876543210")
		case "empty secret":
			rows[i].secret = nil
		case "short secret":
			rows[i].secret = testSecret[:MinSecretBytes-1]
		case "unknown action":
			rows[i].action = "x"
		case "stream with a control byte":
			rows[i].stream = "ca\nm"
		case "now == exp":
			rows[i].now = testExp
		case "now after exp":
			rows[i].now = testExp.Add(time.Hour)
		case "forged token with a past exp", "forged token with a past exp, signature of another stream":
			rows[i].now = testExp
		}
	}
	return rows
}

func mustDecode(t testing.TB, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	require.NoError(t, err)
	return b
}

func TestVerifyRefuses(t *testing.T) {
	for _, r := range refuseRows(t) {
		t.Run(r.name, func(t *testing.T) {
			c, err := Verify(r.secret, r.action, r.stream, r.text, r.now)
			require.ErrorIs(t, err, r.want)
			assert.Equal(t, r.want, err) // the sentinel itself, never wrapped
			assert.Equal(t, Claims{}, c)
		})
	}
}

func TestVerifyValidUntilExp(t *testing.T) {
	plain := mustSign(t, testSecret, Claims{Action: Play, Stream: "cam", Expires: testExp})
	for _, now := range []time.Time{testExp.Add(-time.Second), testExp.Add(-time.Nanosecond), time.Unix(0, 0)} {
		_, err := Verify(testSecret, Play, "cam", plain, now)
		require.NoError(t, err, now)
	}
	_, err := Verify(testSecret, Play, "cam", plain, testExp)
	require.ErrorIs(t, err, ErrExpired)
}

func TestVerifyPastToken(t *testing.T) {
	past := mustSign(t, testSecret, Claims{Action: Play, Stream: "cam", Expires: time.Unix(1000, 0)})
	_, err := Verify(testSecret, Play, "cam", past, testNow)
	require.ErrorIs(t, err, ErrExpired)
	_, err = Verify(testSecret, Play, "cam", past, time.Unix(999, 0))
	require.NoError(t, err)
}

func TestVerifyBounds(t *testing.T) {
	big := strings.Repeat("a", 1<<20)
	_, err := Verify(testSecret, Play, "cam", big, testNow)
	require.ErrorIs(t, err, ErrMalformed)
	allocs := testing.AllocsPerRun(100, func() {
		_, _ = Verify(testSecret, Play, "cam", big, testNow)
	})
	assert.Zero(t, allocs)

	edge := mustSign(t, testSecret, Claims{Action: Play, Stream: "cam", Expires: time.Unix(999999999999, 0), ID: strings.Repeat("a", MaxIDBytes)})
	assert.Len(t, edge, MaxBytes)
}

func TestVerifyErrorsQuoteNothing(t *testing.T) {
	for _, r := range refuseRows(t) {
		if r.want == nil {
			continue
		}
		_, err := Verify(r.secret, r.action, r.stream, r.text, r.now)
		require.Error(t, err)
		msg := err.Error()
		if r.text != "" {
			assert.NotContains(t, msg, r.text, r.name)
			if i := strings.LastIndexByte(r.text, '.'); i >= 0 && i+1 < len(r.text) {
				assert.NotContains(t, msg, r.text[i+1:], r.name)
			}
		}
		assert.NotContains(t, msg, r.stream, r.name)
		if len(r.secret) > 0 {
			assert.NotContains(t, msg, string(r.secret), r.name)
		}
		assert.Contains(t, []string{ErrMalformed.Error(), ErrSignature.Error(), ErrExpired.Error()}, msg, r.name)
	}
}

func TestSignRefuses(t *testing.T) {
	good := Claims{Action: Play, Stream: "streamname", Expires: testExp, ID: "viewerid"}
	secret257 := []byte(strings.Repeat("k", MaxSecretBytes+1))
	cases := []struct {
		name   string
		secret []byte
		mod    func(*Claims)
	}{
		{"action x", testSecret, func(c *Claims) { c.Action = "x" }},
		{"action empty", testSecret, func(c *Claims) { c.Action = "" }},
		{"secret of 15 bytes", []byte("secretsecret123"), func(*Claims) {}},
		{"secret of 257 bytes", secret257, func(*Claims) {}},
		{"secret nil", nil, func(*Claims) {}},
		{"stream empty", testSecret, func(c *Claims) { c.Stream = "" }},
		{"stream of 256 bytes", testSecret, func(c *Claims) { c.Stream = strings.Repeat("s", MaxStreamBytes+1) }},
		{"stream a\\nb", testSecret, func(c *Claims) { c.Stream = "streamname\nb" }},
		{"stream a\\x7f", testSecret, func(c *Claims) { c.Stream = "streamname\x7f" }},
		{"stream a\\x00", testSecret, func(c *Claims) { c.Stream = "streamname\x00" }},
		{"id a.b", testSecret, func(c *Claims) { c.ID = "viewerid.b" }},
		{"id of 65 bytes", testSecret, func(c *Claims) { c.ID = "viewerid" + strings.Repeat("v", MaxIDBytes+1-8) }},
		{"id with a space", testSecret, func(c *Claims) { c.ID = "viewer id" }},
		{"exp 0", testSecret, func(c *Claims) { c.Expires = time.Unix(0, 0) }},
		{"exp 1e12", testSecret, func(c *Claims) { c.Expires = time.Unix(1e12, 0) }},
		{"exp zero time", testSecret, func(c *Claims) { c.Expires = time.Time{} }},
		{"exp negative", testSecret, func(c *Claims) { c.Expires = time.Unix(-5, 0) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := good
			tc.mod(&c)
			text, err := Sign(tc.secret, c)
			require.Error(t, err)
			assert.Empty(t, text)
			msg := err.Error()
			assert.True(t, strings.HasPrefix(msg, "token: sign: "), msg)
			if len(tc.secret) > 0 {
				assert.NotContains(t, msg, string(tc.secret))
			}
			assert.NotContains(t, msg, "streamname")
			assert.NotContains(t, msg, "viewer")
			assert.NotContains(t, msg, "secret123")
			assert.NotContains(t, msg, strings.Repeat("k", 8))
		})
	}
}

func TestVerifyOneText(t *testing.T) {
	text := mustSign(t, testSecret, Claims{Action: Play, Stream: "cam", Expires: testExp, ID: "viewer-7"})
	_, err := Verify(testSecret, Play, "cam", text, testNow)
	require.NoError(t, err)

	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := strings.IndexByte(alphabet, text[len(text)-1])
	require.GreaterOrEqual(t, last, 0)
	sigStart := strings.LastIndexByte(text, '.') + 1
	want := mustDecode(t, text[sigStart:])
	others := 0
	for k := range 4 {
		v := last&^3 | k
		if v == last {
			continue
		}
		others++
		alt := text[:len(text)-1] + string(alphabet[v])
		// A lenient decoder takes it for the same MAC...
		assert.Equal(t, want, mustDecode(t, alt[sigStart:]))
		// ...Verify does not.
		_, err := Verify(testSecret, Play, "cam", alt, testNow)
		require.ErrorIs(t, err, ErrMalformed, alt)
	}
	assert.Equal(t, 3, others)

	_, err = Verify(testSecret, Play, "cam", text+"=", testNow)
	require.ErrorIs(t, err, ErrMalformed)
	_, err = Verify(testSecret, Play, "cam", "+"+text, testNow)
	require.ErrorIs(t, err, ErrMalformed)
}

func TestMACMatchesCryptoHMAC(t *testing.T) {
	stream := strings.Repeat("s", MaxStreamBytes)
	id := strings.Repeat("i", MaxIDBytes)
	for _, n := range []int{MinSecretBytes, 63, 64, 65, 128, MaxSecretBytes} {
		secret := make([]byte, n)
		for i := range secret {
			secret[i] = byte(0x21 + i%94)
		}
		for _, c := range []struct {
			action     Action
			stream, id string
		}{{Play, "cam", ""}, {Publish, stream, id}} {
			got := mac(secret, c.action, c.stream, []byte("999999999999"), c.id)
			h := hmac.New(sha256.New, secret)
			h.Write([]byte("openstreamer-token-v1\n" + string(c.action) + "\n" + c.stream + "\n999999999999\n" + c.id))
			assert.Equal(t, h.Sum(nil), got[:], "secret of %d bytes", n)
		}
	}
}

func FuzzVerify(f *testing.F) {
	secret := []byte("0123456789abcdef")
	f.Add(secret, "play", "cam", mustSign(f, secret, Claims{Action: Play, Stream: "cam", Expires: testExp}), int64(1900000000))
	f.Add(secret, "play", "cam", mustSign(f, secret, Claims{Action: Play, Stream: "cam", Expires: testExp, ID: "viewer-7"}), int64(1900000000))
	f.Add(secret, "publish", "live/a", mustSign(f, secret, Claims{Action: Publish, Stream: "live/a", Expires: time.Unix(1, 0)}), int64(0))
	f.Add(secret, "play", "cam", "2000000000.viewer-7.x.y", int64(0))
	f.Add([]byte{}, "play", "cam", "1.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", int64(0))
	f.Add(secret, "play", "c\nam", "007.=", int64(-1))
	f.Fuzz(func(t *testing.T, secret []byte, action, stream, text string, now int64) {
		c, err := Verify(secret, Action(action), stream, text, time.Unix(now, 0))
		if err != nil {
			if c != (Claims{}) {
				t.Fatalf("claims with an error: %+v", c)
			}
			return
		}
		again, err := Sign(secret, c)
		if err != nil {
			t.Fatalf("verified claims do not sign: %v", err)
		}
		if again != text {
			t.Fatalf("verified text is not the signed text")
		}
	})
}

func BenchmarkVerify(b *testing.B) {
	text := mustSign(b, testSecret, Claims{Action: Play, Stream: "cam", Expires: testExp, ID: "viewer-7"})
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Verify(testSecret, Play, "cam", text, testNow); err != nil {
			b.Fatal(err)
		}
	}
}
