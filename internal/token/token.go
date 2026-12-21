package token

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Action is what a token allows.
type Action string

// The actions a token can allow. Each is part of the MAC, so a token of one never allows the other.
const (
	Play    Action = "play"
	Publish Action = "publish"
)

// The bounds of a token and of its parts.
const (
	MaxBytes       = 121
	MaxIDBytes     = 64
	MaxStreamBytes = 255
	MinSecretBytes = 16
	MaxSecretBytes = 256
)

// Claims are what a token says. Expires has second precision.
type Claims struct {
	Action  Action
	Stream  string
	Expires time.Time
	ID      string // "" for none
}

// ExpiresAfter is the expiry of a token valid for ttl from now: now + ttl
// rounded up to the second (a token's precision), so the token never
// lives less than ttl.
func ExpiresAfter(now time.Time, ttl time.Duration) time.Time {
	at := now.Add(ttl)
	exp := at.Truncate(time.Second)
	if exp.Before(at) {
		exp = exp.Add(time.Second)
	}
	return time.Unix(exp.Unix(), 0)
}

// The errors of Verify. Each is a constant text that quotes nothing.
var (
	ErrMalformed = errors.New("token: malformed")
	ErrSignature = errors.New("token: wrong signature")
	ErrExpired   = errors.New("token: expired")
)

// The errors of Sign. Each is a constant text that quotes nothing of the claims or the secret.
var (
	errSignAction = errors.New("token: sign: action is not play or publish")
	errSignSecret = errors.New("token: sign: secret is not 16 to 256 bytes")
	errSignStream = errors.New("token: sign: stream is empty, over 255 bytes or holds a control byte")
	errSignID     = errors.New("token: sign: id is not 1 to 64 of A-Z a-z 0-9 _ -")
	errSignExpiry = errors.New("token: sign: expiry is not 1 to 999999999999 Unix seconds")
)

const (
	domain       = "openstreamer-token-v1\n"
	sigLen       = 43 // base64url, unpadded, of 32 bytes
	macLen       = sha256.Size
	maxExp       = 999999999999
	maxExpDigits = 12
)

// strictB64 decodes a signature with its spare bits required to be zero, so one MAC has one text.
var strictB64 = base64.RawURLEncoding.Strict()

// Sign returns the token of c under secret. It fails for an unknown action, a secret outside
// MinSecretBytes..MaxSecretBytes, a stream that is empty, longer than MaxStreamBytes or holds a byte
// below 0x20 or 0x7f, an ID outside the id rule, and an expiry before 1 or after 999999999999.
func Sign(secret []byte, c Claims) (string, error) {
	if !validAction(c.Action) {
		return "", errSignAction
	}
	if !validSecret(secret) {
		return "", errSignSecret
	}
	if !ValidStream(c.Stream) {
		return "", errSignStream
	}
	if c.ID != "" && !validID(c.ID) {
		return "", errSignID
	}
	exp := c.Expires.Unix()
	if exp < 1 || exp > maxExp {
		return "", errSignExpiry
	}
	var expBuf [20]byte
	expText := strconv.AppendInt(expBuf[:0], exp, 10)
	sum := mac(secret, c.Action, c.Stream, expText, c.ID)

	var b strings.Builder
	b.Grow(MaxBytes)
	b.Write(expText)
	b.WriteByte('.')
	if c.ID != "" {
		b.WriteString(c.ID)
		b.WriteByte('.')
	}
	var sig [sigLen]byte
	strictB64.Encode(sig[:], sum[:])
	b.Write(sig[:])
	return b.String(), nil
}

// Verify checks text as a token for action on stream under secret at now. The claims are returned
// only with a nil error. An empty secret verifies nothing (ErrSignature). The MAC is compared in
// constant time, and before the expiry: a forged token never learns that it "expired".
//
// A text that breaks the format is ErrMalformed before any MAC is computed. A secret, an action or a
// stream that Sign refuses verifies nothing (ErrSignature). A token is valid while now < Expires.
func Verify(secret []byte, action Action, stream, text string, now time.Time) (Claims, error) {
	if len(text) > MaxBytes {
		return Claims{}, ErrMalformed
	}
	for i := range len(text) {
		if !tokenByte(text[i]) {
			return Claims{}, ErrMalformed
		}
	}
	expText, rest, ok := strings.Cut(text, ".")
	if !ok {
		return Claims{}, ErrMalformed
	}
	id, sigText, hasID := strings.Cut(rest, ".")
	if !hasID {
		id, sigText = "", rest
	} else if id == "" || len(id) > MaxIDBytes || strings.IndexByte(sigText, '.') >= 0 {
		return Claims{}, ErrMalformed
	}
	exp, ok := parseExp(expText)
	if !ok || len(sigText) != sigLen {
		return Claims{}, ErrMalformed
	}
	var sigIn [sigLen]byte
	copy(sigIn[:], sigText)
	var sig [macLen]byte
	if n, err := strictB64.Decode(sig[:], sigIn[:]); err != nil || n != macLen {
		return Claims{}, ErrMalformed
	}

	if !validSecret(secret) || !validAction(action) || !ValidStream(stream) {
		return Claims{}, ErrSignature
	}
	sum := mac(secret, action, stream, []byte(expText), id)
	if !hmac.Equal(sig[:], sum[:]) {
		return Claims{}, ErrSignature
	}
	expires := time.Unix(exp, 0)
	if !now.Before(expires) {
		return Claims{}, ErrExpired
	}
	return Claims{Action: action, Stream: stream, Expires: expires, ID: id}, nil
}

// maxMsg bounds the MAC's message: the domain, the longest action, the stream, exp and id with
// their three newlines.
const maxMsg = len(domain) + len(Publish) + 1 + MaxStreamBytes + 1 + maxExpDigits + 1 + MaxIDBytes

// mac is HMAC-SHA-256(secret, domain action "\n" stream "\n" exp "\n" id), by crypto/hmac. The
// message is assembled in one buffer, which holds nothing of the secret, and written in one call.
func mac(secret []byte, action Action, stream string, exp []byte, id string) [macLen]byte {
	var buf [maxMsg]byte
	msg := append(buf[:0], domain...)
	msg = append(msg, action...)
	msg = append(msg, '\n')
	msg = append(msg, stream...)
	msg = append(msg, '\n')
	msg = append(msg, exp...)
	msg = append(msg, '\n')
	msg = append(msg, id...)
	h := hmac.New(sha256.New, secret)
	_, _ = h.Write(msg) // a hash.Hash never returns an error
	var sum [macLen]byte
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

func validAction(a Action) bool {
	switch a {
	case Play, Publish:
		return true
	default:
		return false
	}
}

func validSecret(s []byte) bool {
	return len(s) >= MinSecretBytes && len(s) <= MaxSecretBytes
}

// ValidStream reports whether a token can be for the stream named s: 1 to MaxStreamBytes bytes, none
// below 0x20 or 0x7f.
func ValidStream(s string) bool {
	if s == "" || len(s) > MaxStreamBytes {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

func validID(s string) bool {
	if s == "" || len(s) > MaxIDBytes {
		return false
	}
	for i := range len(s) {
		if !idByte(s[i]) {
			return false
		}
	}
	return true
}

// idByte reports whether c is in [A-Za-z0-9_-].
func idByte(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// tokenByte reports whether c is in [A-Za-z0-9._-].
func tokenByte(c byte) bool {
	return c == '.' || idByte(c)
}
