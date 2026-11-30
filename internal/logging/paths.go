package logging

import (
	"cmp"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// HidePaths returns err's text, scrubbed (Scrub), with every path that an
// *fs.PathError, an *os.LinkError or an *exec.Error in err's tree carries
// replaced by key, the config key that names it (server.assets_dir,
// server.transcoder.binary): no log line holds a host path. A path written
// into a plain error's text is not found; the callers wrap the os and exec
// errors that carry one.
func HidePaths(err error, key string) string {
	if err == nil {
		return ""
	}
	var paths []string
	walkErrors(err, func(e error) {
		switch x := e.(type) { //nolint:errorlint // walkErrors visits each error of the tree
		case *fs.PathError:
			paths = append(paths, x.Path)
		case *os.LinkError:
			paths = append(paths, x.Old, x.New)
		case *exec.Error:
			paths = append(paths, x.Name)
		}
	})
	text := err.Error()
	// The longer first: a path may hold a shorter one.
	slices.SortFunc(paths, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) })
	for _, p := range slices.Compact(paths) {
		if p != "" {
			text = strings.ReplaceAll(text, p, key)
		}
	}
	return Scrub(text)
}

// walkErrors calls f on err and on every error its Unwrap methods reach.
func walkErrors(err error, f func(error)) {
	for err != nil {
		f(err)
		switch u := err.(type) { //nolint:errorlint // walks the tree itself
		case interface{ Unwrap() []error }:
			for _, e := range u.Unwrap() {
				walkErrors(e, f)
			}
			return
		case interface{ Unwrap() error }:
			err = u.Unwrap()
		default:
			return
		}
	}
}
