package policy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const vecSecret = "0123456789abcdef"

// vecMAC is the MAC of v1's format for stream "cam1" and exp 1700000000
// under vecSecret, computed here independently of the package.
func vecMAC() []byte {
	m := hmac.New(sha256.New, []byte(vecSecret))
	m.Write([]byte("cam1|1700000000"))
	return m.Sum(nil)
}

func TestSignVector(t *testing.T) {
	want := "1700000000." + base64.RawURLEncoding.EncodeToString(vecMAC())
	assert.Equal(t, want, Sign([]byte(vecSecret), "cam1", time.Unix(1700000000, 0)))
	// The expiry has second precision: a fraction is dropped.
	assert.Equal(t, want, Sign([]byte(vecSecret), "cam1", time.Unix(1700000000, 999_000_000)))
}

func TestVerify(t *testing.T) {
	secret := []byte(vecSecret)
	exp := time.Unix(1700000000, 0)
	text := Sign(secret, "cam1", exp)

	for _, now := range []time.Time{exp.Add(-time.Hour), exp, exp.Add(Skew)} {
		got, err := Verify(secret, "cam1", text, now)
		require.NoError(t, err, "at %v", now)
		assert.True(t, got.Equal(exp))
	}
	for _, now := range []time.Time{exp.Add(Skew + time.Nanosecond), exp.Add(61 * time.Second)} {
		got, err := Verify(secret, "cam1", text, now)
		require.ErrorIs(t, err, ErrExpired, "at %v", now)
		assert.True(t, got.IsZero(), "no expiry with an error")
	}

	_, err := Verify(secret, "cam2", text, exp)
	require.ErrorIs(t, err, ErrSignature, "another stream")
	_, err = Verify([]byte("fedcba9876543210"), "cam1", text, exp)
	require.ErrorIs(t, err, ErrSignature, "another secret")
	_, err = Verify(nil, "cam1", text, exp)
	require.ErrorIs(t, err, ErrNoSecret)
	_, err = Verify([]byte{}, "cam1", "", exp)
	require.ErrorIs(t, err, ErrNoSecret)

	sig := text[strings.IndexByte(text, '.')+1:]
	require.Len(t, sig, 43)
	// The last character of a 43-character signature carries 4 bits of
	// the MAC and 2 spare bits: flip a spare bit for a non-canonical text
	// of the same MAC.
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := strings.IndexByte(alphabet, sig[42])
	require.GreaterOrEqual(t, last, 0)
	spare := sig[:42] + string(alphabet[last^1])
	padded := base64.URLEncoding.EncodeToString(vecMAC())
	std := base64.StdEncoding.EncodeToString(vecMAC())
	for name, bad := range map[string]string{
		"empty":            "",
		"x.y":              "x.y",
		"no dot":           "1700000000" + sig,
		"leading zero":     "01700000000." + sig,
		"zero":             "0." + sig,
		"sign":             "+1." + sig,
		"minus":            "-1." + sig,
		"13 digits":        "1700000000000." + sig,
		"empty exp":        "." + sig,
		"42 chars":         "1700000000." + sig[:42],
		"44 chars":         "1700000000." + sig + "A",
		"padded":           "1700000000." + padded,
		"pad char":         "1700000000." + sig[:42] + "=",
		"standard base64":  "1700000000." + strings.TrimRight(std, "="),
		"spare bits":       "1700000000." + spare,
		"second dot":       "1700000000.id." + sig,
		"space":            "1700000000. " + sig[1:],
		"non-digit in exp": "17000x0000." + sig,
	} {
		if name == "standard base64" && !strings.ContainsAny(std, "+/") {
			continue // this MAC has no character that differs
		}
		_, err := Verify(secret, "cam1", bad, exp)
		assert.ErrorIs(t, err, ErrMalformed, name)
	}

	// The MAC is checked before the expiry: a forged token that expired
	// long ago is a wrong signature, so a forger learns nothing of it.
	forged := "1000." + sig
	_, err = Verify(secret, "cam1", forged, exp)
	require.ErrorIs(t, err, ErrSignature)
	// The genuine token of that expiry is expired.
	_, err = Verify(secret, "cam1", Sign(secret, "cam1", time.Unix(1000, 0)), exp)
	require.ErrorIs(t, err, ErrExpired)

	// 12 digits is the largest expiry.
	far := time.Unix(999999999999, 0)
	got, err := Verify(secret, "cam1", Sign(secret, "cam1", far), exp)
	require.NoError(t, err)
	assert.True(t, got.Equal(far))
}

func TestVerifyConstantTime(t *testing.T) {
	secret := []byte(vecSecret)
	exp := time.Unix(1700000000, 0)
	text := Sign(secret, "cam1", exp)
	mac := vecMAC()
	for i := range mac {
		b := append([]byte(nil), mac...)
		b[i] ^= 0x01
		bad := "1700000000." + base64.RawURLEncoding.EncodeToString(b)
		_, err := Verify(secret, "cam1", bad, exp)
		require.ErrorIs(t, err, ErrSignature, "byte %d", i)
	}
	_, err := Verify(secret, "cam1", text, exp)
	require.NoError(t, err)

	// The comparison is hmac.Equal, a constant-time compare (a review
	// assertion, pinned here on the source).
	src, err := os.ReadFile(filepath.Join(".", "token.go"))
	require.NoError(t, err)
	assert.Contains(t, string(src), "hmac.Equal(")
	assert.NotContains(t, string(src), "bytes.Equal(")
}
