package redact

import "testing"

func TestHashes(t *testing.T) {
	const h = "pbkdf2-sha256$600000$c2FsdHNhbHRzYWx0c2FsdA$a2V5+a2V5/a2V5"
	for in, want := range map[string]string{
		"":                           "",
		h:                            Mask,
		"a " + h + ", b":             "a " + Mask + ", b",
		`"` + h + `"` + h:            `"` + Mask + `"` + Mask,
		"password:" + h[:40] + "…":   "password:" + Mask + "…",
		h[:22] + " x":                Mask + " x",
		"pbkdf2-sha256":              "pbkdf2-sha256",
		"pbkdf2-sha256$600000$":      "pbkdf2-sha256$600000$",
		"pbkdf2-sha256$600000$<s>$k": "pbkdf2-sha256$600000$<s>$k",
	} {
		got := Hashes(in)
		if got != want {
			t.Errorf("Hashes(%q) = %q, want %q", in, got, want)
		}
		if again := Hashes(got); again != got {
			t.Errorf("Hashes(%q) = %q, not stable", got, again)
		}
	}
}
