package redact

import (
	"strings"
	"testing"
)

func TestSignInTokens(t *testing.T) {
	tok := SignInPrefix + strings.Repeat("aZ0_-", 8) + "abc" // 43 characters after the prefix
	if len(tok) != len(SignInPrefix)+43 {
		t.Fatalf("the test's token has %d bytes", len(tok))
	}
	for in, want := range map[string]string{
		"":                                  "",
		tok:                                 Mask,
		"Bearer " + tok:                     "Bearer " + Mask,
		`user="` + tok + `", next`:          `user="` + Mask + `", next`,
		tok + " " + tok:                     Mask + " " + Mask,
		"/api/v1/streams/" + tok + "/x":     "/api/v1/streams/" + Mask + "/x",
		"cut " + tok[:len(SignInPrefix)+20]: "cut " + Mask,
		// Longer than a token: the whole run goes.
		tok + "AAAA": Mask,
		// A word that only starts like one, and the prefix alone, stay.
		SignInPrefix:                               SignInPrefix,
		SignInPrefix + "logo.png":                  SignInPrefix + "logo.png",
		tok[:len(SignInPrefix)+19] + ".":           tok[:len(SignInPrefix)+19] + ".",
		"1767225600.id." + strings.Repeat("s", 43): "1767225600.id." + strings.Repeat("s", 43),
	} {
		got := SignInTokens(in)
		if got != want {
			t.Errorf("SignInTokens(%q) = %q, want %q", in, got, want)
		}
		if again := SignInTokens(got); again != got {
			t.Errorf("SignInTokens(%q) = %q, not stable", got, again)
		}
	}
}
