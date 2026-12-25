package main

import (
	"cmp"
	"path/filepath"
	"slices"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
)

// startText is err's text as stderr shows it: every form of the config
// file's path (as given, absolute, resolved) reads "the config file", any
// other path an os error of err's tree carries reads "a file", and URLs are
// scrubbed. Nothing the server prints holds a host path.
func startText(err error, path string) string {
	text := logging.ReplacePaths(err.Error(), configForms(path), "the config file")
	return logging.Scrub(logging.ReplacePaths(text, logging.PathsOf(err), "a file"))
}

// configForms returns the forms of the config file's path, longest first,
// without repeats; a one-byte form names no directory and is left out.
func configForms(path string) []string {
	forms := []string{path}
	if abs, err := filepath.Abs(path); err == nil {
		forms = append(forms, abs)
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		forms = append(forms, resolved)
		if abs, err := filepath.Abs(resolved); err == nil {
			forms = append(forms, abs)
		}
	}
	forms = slices.DeleteFunc(forms, func(p string) bool { return len(p) <= 1 })
	slices.SortFunc(forms, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) })
	return slices.Compact(forms)
}

// pathlessErr is an error whose text has had its host paths hidden
// (startText); errors.Is and errors.As still see the cause.
type pathlessErr struct {
	err  error
	text string
}

func (e *pathlessErr) Error() string { return e.text }
func (e *pathlessErr) Unwrap() error { return e.err }

// hideConfigPaths returns err with startText's text.
func hideConfigPaths(err error, path string) error {
	if err == nil {
		return nil
	}
	return &pathlessErr{err: err, text: startText(err, path)}
}
