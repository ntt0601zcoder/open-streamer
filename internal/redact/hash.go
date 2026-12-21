package redact

import (
	"regexp"
	"strings"
)

// hashScheme starts a user's password hash (auth.Hash.String).
const hashScheme = "pbkdf2-sha256$"

// hashRE matches a password hash, whole or cut short in its salt or its
// key: the scheme, the iteration count, and what the salt and the key are
// written with.
var hashRE = regexp.MustCompile(`pbkdf2-sha256\$[0-9]+\$[A-Za-z0-9+/=_-][A-Za-z0-9+/=_$-]*`)

// Hashes returns s with every password hash in it replaced by Mask. An
// error text may quote one that was written in the wrong place (as a key,
// say, when the blank after "password:" is missing), and a comment of the
// config may keep an old one.
func Hashes(s string) string {
	if !strings.Contains(s, hashScheme) {
		return s
	}
	return hashRE.ReplaceAllLiteralString(s, Mask)
}
