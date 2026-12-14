package srtp

import (
	"encoding/base64"
	"strconv"
	"strings"
)

// inlineLen is the length of the base64 of a key and salt: 30 bytes are 40
// characters and never pad.
const inlineLen = (KeyLen + SaltLen) / 3 * 4

// maxLifetime is the longest master key lifetime of the suite, in packets
// (RFC 4568 §6.2.1: 2^48 SRTP packets).
const (
	maxLifetime    = 1 << 48
	maxLifetimeExp = 48
)

// ParseCrypto reads the value of an a=crypto attribute (RFC 4568 §9.1 and
// §9.2): "<tag> <suite> inline:<base64>[|lifetime] [params]", its fields
// split at spaces and tabs.
//
// It returns ErrSuite for a well-formed value that this package cannot
// serve: another suite, an MKI, more than one key, a KDR, or a session
// parameter other than WSH that is not marked optional with "-". It returns
// ErrCrypto for anything malformed, which includes a lifetime over 2^48. A
// well-formed lifetime and a WSH are accepted and ignored. Its errors are
// those two as they are, and quote nothing.
func ParseCrypto(value string) (tag int, k Keys, err error) {
	fields := strings.FieldsFunc(value, func(r rune) bool { return r == ' ' || r == '\t' })
	if len(fields) < 3 {
		return 0, Keys{}, ErrCrypto
	}
	tag, ok := parseTag(fields[0])
	if !ok || !isSuiteName(fields[1]) {
		return 0, Keys{}, ErrCrypto
	}
	if fields[1] != Suite {
		// The length of another suite's key is not known here, so nothing
		// after its name is read.
		return 0, Keys{}, ErrSuite
	}
	k, unsupported, ok := parseKeyParams(fields[2])
	if !ok {
		return 0, Keys{}, ErrCrypto
	}
	for _, p := range fields[3:] {
		supported, ok := sessionParam(p)
		if !ok {
			return 0, Keys{}, ErrCrypto
		}
		unsupported = unsupported || !supported
	}
	if unsupported {
		return 0, Keys{}, ErrSuite
	}
	return tag, k, nil
}

// FormatCrypto is "<tag> AES_CM_128_HMAC_SHA1_80 inline:<base64 of
// key||salt>", 40 base64 characters, no padding: the value of an a=crypto
// attribute, and the one place a key leaves this package. tag is 1 to
// 999999999, as the grammar has it; another value is written as it is and
// ParseCrypto refuses the line.
func FormatCrypto(tag int, k Keys) string {
	var raw [KeyLen + SaltLen]byte
	copy(raw[:], k.key[:])
	copy(raw[KeyLen:], k.salt[:])
	return strconv.Itoa(tag) + " " + Suite + " inline:" + base64.StdEncoding.EncodeToString(raw[:])
}

// parseTag reads a tag: 1 to 9 digits without a leading zero (RFC 4568
// §4.1), which also makes it not zero.
func parseTag(s string) (int, bool) {
	if len(s) < 1 || len(s) > 9 || s[0] == '0' {
		return 0, false
	}
	n := 0
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, true
}

// isSuiteName reports whether s is a crypto-suite of the grammar: letters,
// digits and "_".
func isSuiteName(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return s != ""
}

// parseKeyParams reads the key-params field: key-param *(";" key-param). ok
// is false when it is malformed. unsupported is set for a second key and for
// an MKI, which this package does not serve.
func parseKeyParams(s string) (k Keys, unsupported, ok bool) {
	params := strings.Split(s, ";")
	for _, p := range params[1:] {
		// A further key: its method and something after the colon.
		if i := strings.IndexByte(p, ':'); i < 1 || i == len(p)-1 {
			return Keys{}, false, false
		}
		unsupported = true
	}
	info, ok := strings.CutPrefix(params[0], "inline:")
	if !ok {
		return Keys{}, false, false
	}
	// srtp-key-info = key-salt ["|" lifetime] ["|" mki].
	parts := strings.Split(info, "|")
	var raw [KeyLen + SaltLen]byte
	if len(parts[0]) != inlineLen {
		return Keys{}, false, false
	}
	// The decoder skips CR and LF, so the count of bytes is checked too.
	if n, err := base64.RawStdEncoding.Decode(raw[:], []byte(parts[0])); err != nil || n != len(raw) {
		return Keys{}, false, false
	}
	rest := parts[1:]
	if len(rest) > 0 && !strings.Contains(rest[0], ":") {
		// A lifetime never holds a colon and an MKI always does (§6.1).
		if !validLifetime(rest[0]) {
			return Keys{}, false, false
		}
		rest = rest[1:]
	}
	if len(rest) > 0 {
		if len(rest) > 1 || !validMKI(rest[0]) {
			return Keys{}, false, false
		}
		unsupported = true
	}
	copy(k.key[:], raw[:KeyLen])
	copy(k.salt[:], raw[KeyLen:])
	return k, unsupported, true
}

// validLifetime reports whether s is a lifetime of at most 2^48 packets:
// "2^n", or a positive decimal, without leading zeros.
func validLifetime(s string) bool {
	if exp, ok := strings.CutPrefix(s, "2^"); ok {
		n, ok := decimal(exp, 2)
		return ok && n <= maxLifetimeExp
	}
	n, ok := decimal(s, 15)
	return ok && n >= 1 && n <= maxLifetime
}

// validMKI reports whether s is "<mki>:<length>": a positive decimal and a
// length of 1 to 128 bytes, without leading zeros.
func validMKI(s string) bool {
	value, length, _ := strings.Cut(s, ":")
	for i := range len(value) {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	if value == "" || value[0] == '0' {
		return false
	}
	n, ok := decimal(length, 3)
	return ok && n >= 1 && n <= 128
}

// decimal reads a decimal of 1 to maxDigits digits without a leading zero
// ("0" itself is one).
func decimal(s string, maxDigits int) (uint64, bool) {
	if len(s) < 1 || len(s) > maxDigits || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	var n uint64
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + uint64(s[i]-'0')
	}
	return n, true
}

// sessionParam reads one session parameter (RFC 4568 §6.3 and §9.2). ok is
// false when it is malformed: a character that is not visible ASCII, a WSH
// without its two digits, or a lone "-". supported is true for a WSH, which
// is a hint, and for an extension marked optional with "-", which may be
// ignored; a KDR (a key derivation rate, where this package derives once)
// and every other parameter are not supported.
func sessionParam(p string) (supported, ok bool) {
	for i := range len(p) {
		if p[i] < 0x21 || p[i] > 0x7E {
			return false, false
		}
	}
	if n, isWSH := strings.CutPrefix(p, "WSH="); isWSH {
		for i := range len(n) {
			if n[i] < '0' || n[i] > '9' {
				return false, false
			}
		}
		return true, len(n) >= 2
	}
	if p[0] == '-' {
		return true, len(p) > 1
	}
	return false, true
}
