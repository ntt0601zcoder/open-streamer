package redact

import (
	"regexp"
	"strings"
)

// SignInPrefix starts every sign-in token of the API (auth.SignIns): it is
// followed by the 43 characters of 32 random bytes in unpadded base64url.
// A play or a publish token never starts with it and always holds a '.',
// which a sign-in token never does, so neither is taken for the other.
const SignInPrefix = "ossi_"

// signInRE matches a sign-in token, whole or cut short: the prefix and at
// least 20 of the characters a token is written with. A shorter cut holds
// under half of the token's 256 bits and is left as it is, as a word that
// only starts like one is.
var signInRE = regexp.MustCompile(SignInPrefix + `[A-Za-z0-9_-]{20,}`)

// SignInTokens returns s with every sign-in token in it replaced by Mask:
// a client may put one where the server quotes its input (a user name, a
// path, a header it was not meant for), and no log line or error may hold
// one.
func SignInTokens(s string) string {
	if !strings.Contains(s, SignInPrefix) {
		return s
	}
	return signInRE.ReplaceAllLiteralString(s, Mask)
}
