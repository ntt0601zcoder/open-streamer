package markdown

import "strings"

// Slug lower-cases s, maps every run of characters outside [a-z0-9._] to "-", and trims "-" and ".".
// A heading that is one code span keeps its code's case-folded text with the same mapping.
func Slug(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	b.Grow(len(s))
	gap := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' {
			if gap && b.Len() > 0 {
				b.WriteByte('-')
			}
			gap = false
			b.WriteRune(r)
			continue
		}
		gap = true
	}
	return strings.Trim(b.String(), "-.")
}
