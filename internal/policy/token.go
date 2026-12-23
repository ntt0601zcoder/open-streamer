package policy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Skew is how long a policy token stays valid past its exp: the clock
// difference allowed between the minter and the server.
const Skew = 60 * time.Second

// The errors of Verify and Set.VerifyToken. Each is a constant text that
// quotes nothing of the token, the stream or the secret.
var (
	ErrNoSecret  = errors.New("policy: no token secret")
	ErrMalformed = errors.New("policy: malformed token")
	ErrSignature = errors.New("policy: wrong signature")
	ErrExpired   = errors.New("policy: expired token")
)

const (
	sigLen       = 43 // base64url, unpadded, of 32 bytes
	maxExpDigits = 12
)

// strictB64 decodes a signature with its spare bits required to be zero, so
// one MAC has one text.
var strictB64 = base64.RawURLEncoding.Strict()

// Sign returns the token of stream under secret, valid until exp (second
// precision, then Skew). An exp outside 1..999999999999 Unix seconds gives
// a token that never verifies.
func Sign(secret []byte, stream string, exp time.Time) string {
	expText := strconv.FormatInt(exp.Unix(), 10)
	sum := mac(secret, stream, expText)
	return expText + "." + strictB64.EncodeToString(sum[:])
}

// Verify checks text as stream's token under secret at now, and returns
// its exp. An empty secret verifies nothing (ErrNoSecret). A text that
// breaks the format is ErrMalformed before any MAC is computed. The MAC is
// compared in constant time and before the expiry, so a forged token never
// learns that it expired. A token is valid while now <= exp + Skew.
func Verify(secret []byte, stream, text string, now time.Time) (expires time.Time, err error) {
	if len(secret) == 0 {
		return time.Time{}, ErrNoSecret
	}
	expText, sigText, ok := strings.Cut(text, ".")
	if !ok || len(sigText) != sigLen {
		return time.Time{}, ErrMalformed
	}
	exp, ok := parseExp(expText)
	if !ok {
		return time.Time{}, ErrMalformed
	}
	var sig [sha256.Size]byte
	if n, err := strictB64.Decode(sig[:], []byte(sigText)); err != nil || n != sha256.Size {
		return time.Time{}, ErrMalformed
	}
	sum := mac(secret, stream, expText)
	if !hmac.Equal(sig[:], sum[:]) {
		return time.Time{}, ErrSignature
	}
	expires = time.Unix(exp, 0)
	if now.After(expires.Add(Skew)) {
		return time.Time{}, ErrExpired
	}
	return expires, nil
}

// mac is HMAC-SHA-256(secret, stream "|" exp), by crypto/hmac: v1's
// message.
func mac(secret []byte, stream, exp string) [sha256.Size]byte {
	h := hmac.New(sha256.New, secret)
	_, _ = h.Write([]byte(stream + "|" + exp)) // a hash.Hash never returns an error
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

// parseExp reads 1 to 12 decimal digits with no leading zero.
func parseExp(s string) (int64, bool) {
	if s == "" || len(s) > maxExpDigits || s[0] == '0' {
		return 0, false
	}
	var n int64
	for i := range len(s) {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	return n, true
}
