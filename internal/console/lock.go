package console

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
)

// Lock is console.lock: the console release that site/ holds.
type Lock struct {
	Version string // a release such as v2.0.0; "none" (the pre-release placeholder) and "dev" are not releases
	URL     string // the release tarball, "-" when Version is not a release
	SHA256  string // hex of the tarball, "-" when Version is not a release
	Tree    string // TreeHash of site/
}

// lockKeys are the lock's keys, in their only order.
var lockKeys = [...]string{"version", "url", "sha256", "tree"}

// ReadLock parses the embedded console.lock.
func ReadLock() (Lock, error) {
	b, err := fs.ReadFile(embedded, "console.lock")
	if err != nil {
		return Lock{}, fmt.Errorf("console: read lock: %w", err) // unreachable: the file is embedded
	}
	l, err := ParseLock(b)
	if err != nil {
		return Lock{}, fmt.Errorf("console: read lock: %w", err)
	}
	return l, nil
}

// ParseLock parses a lock: exactly the four keys, in order, one "key value" line each, every line
// ending in "\n". The text must be exactly what Format writes back. Errors name the line and the
// key, never a value.
func ParseLock(b []byte) (Lock, error) {
	if len(b) == 0 || b[len(b)-1] != '\n' {
		return Lock{}, errors.New("console: parse lock: the text must end with a newline")
	}
	lines := strings.Split(string(b[:len(b)-1]), "\n")
	if len(lines) != len(lockKeys) {
		return Lock{}, fmt.Errorf("console: parse lock: want %d lines, got %d", len(lockKeys), len(lines))
	}
	var vals [len(lockKeys)]string
	for i, line := range lines {
		key, val, ok := strings.Cut(line, " ")
		if !ok || key != lockKeys[i] {
			return Lock{}, fmt.Errorf("console: parse lock: line %d: want key %s", i+1, lockKeys[i])
		}
		if val == "" || strings.ContainsFunc(val, isSpace) {
			return Lock{}, fmt.Errorf("console: parse lock: %s: want one non-empty value with no space", key)
		}
		vals[i] = val
	}
	l := Lock{Version: vals[0], URL: vals[1], SHA256: vals[2], Tree: vals[3]}
	if !isHex256(l.Tree) {
		return Lock{}, errors.New("console: parse lock: tree: want 64 lowercase hex digits")
	}
	if l.SHA256 != "-" && !isHex256(l.SHA256) {
		return Lock{}, errors.New(`console: parse lock: sha256: want "-" or 64 lowercase hex digits`)
	}
	// The checks above leave one text per lock: Format(ParseLock(b)) == b.
	return l, nil
}

// Format writes the lock as ParseLock reads it.
func (l Lock) Format() []byte {
	var b bytes.Buffer
	for i, v := range [...]string{l.Version, l.URL, l.SHA256, l.Tree} {
		b.WriteString(lockKeys[i])
		b.WriteByte(' ')
		b.WriteString(v)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func isSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\v' || r == '\f'
}

func isHex256(s string) bool {
	if len(s) != 2*sha256.Size {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// TreeHash is the tree hash of R-CN2: the hex SHA-256 of one line "<hex sha256>  <path>\n" per
// regular file, paths relative to the root of fsys with no "./", sorted bytewise. It equals
// `LC_ALL=C find . -type f -printf '%P\0' | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum`
// run at that root. Directories are walked and not hashed; a symlink, a device or any other
// non-regular entry is an error, as is a name sha256sum would escape (a newline, a carriage
// return or a backslash).
// Errors name the path inside fsys, never a host path.
func TreeHash(fsys fs.FS) (string, error) {
	var paths []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return nil
		case !d.Type().IsRegular():
			return fmt.Errorf("%q is not a regular file", p)
		case strings.ContainsAny(p, "\n\r\\"):
			return errors.New("a name holds a newline, a carriage return or a backslash")
		}
		paths = append(paths, p)
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("console: tree hash: %w", stripPath(err))
	}
	// WalkDir's order is not bytewise ("a/b" before "a.txt"), so sort the whole paths.
	sort.Strings(paths)
	sum := sha256.New()
	for _, p := range paths {
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return "", fmt.Errorf("console: tree hash: read %q: %w", p, stripPath(err))
		}
		h := sha256.Sum256(b)
		_, _ = fmt.Fprintf(sum, "%x  %s\n", h, p) // a hash never fails a write
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// stripPath drops the path an fs.PathError carries: with os.DirFS it can be a host path.
func stripPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s: %w", pe.Op, pe.Err)
	}
	return err
}
