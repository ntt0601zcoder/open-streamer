package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"unicode"
)

// DVR is the dvr section. dir "" turns DVR off.
//
// Dir is the directory the recordings are kept in: no control character,
// absolute, clean and not the root. It is one of CheckPaths' directories,
// and it takes effect only at a restart.
type DVR struct {
	Dir string `yaml:"dir"`
}

// dvrDirKey is the key of DVR.Dir, as errors and Diff name it.
const dvrDirKey = "dvr.dir"

// Diff returns the keys that need a restart and differ: "dvr.dir" or nothing.
func (d DVR) Diff(o DVR) []string {
	if d.Dir == o.Dir {
		return nil
	}
	return []string{dvrDirKey}
}

// check returns the section's own errors, each naming its key: dir is "" or
// an absolute, clean path other than / with no control character. No
// error quotes the path. Whether the directory lies in another path of the
// config is CheckPaths' (R-DV4); Parse never looks at the file system for
// it.
func (d DVR) check() []error {
	if d.Dir == "" {
		return nil
	}
	if err := checkDVRDir(d.Dir); err != nil {
		return []error{fmt.Errorf("%s: %w", dvrDirKey, err)}
	}
	return nil
}

// checkDVRDir checks a dvr.dir that is not empty.
func checkDVRDir(dir string) error {
	switch {
	case hasControl(dir):
		return errors.New("the directory holds a control byte")
	case !filepath.IsAbs(dir):
		return errors.New("the directory must be an absolute path")
	case filepath.Clean(dir) != dir:
		return errors.New(`the directory must be clean (no ".", "..", empty segment or trailing separator)`)
	case filepath.Dir(dir) == dir:
		return errors.New("the directory must not be /, which holds every other path")
	}
	return nil
}

// hasControl reports whether s holds a character a path is refused for,
// as vod refuses it in a mount's path: a control character (Unicode Cc,
// the bytes below 0x20 and 0x7F among them), a line or paragraph
// separator, or a bidirectional control.
func hasControl(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || isBidiControl(r) {
			return true
		}
	}
	return false
}

// isBidiControl reports whether r is a bidirectional control: U+061C,
// U+200E, U+200F, U+202A to U+202E, U+2066 to U+2069 (vod's list).
func isBidiControl(r rune) bool {
	switch {
	case r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}
