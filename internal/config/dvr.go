package config

import (
	"errors"
	"fmt"
	"path/filepath"
)

// DVR is the dvr section. dir "" turns DVR off.
//
// Dir is the directory the recordings are kept in: absolute, clean and not
// the root. It is one of CheckPaths' directories, and it takes effect only
// at a restart.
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
// an absolute, clean path other than /. No error quotes the path. Whether
// the directory lies in another path of the config is CheckPaths' (R-DV4);
// Parse never looks at the file system for it.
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
	case !filepath.IsAbs(dir):
		return errors.New("the directory must be an absolute path")
	case filepath.Clean(dir) != dir:
		return errors.New(`the directory must be clean (no ".", "..", empty segment or trailing separator)`)
	case filepath.Dir(dir) == dir:
		return errors.New("the directory must not be /, which holds every other path")
	}
	return nil
}
