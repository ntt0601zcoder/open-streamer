//go:build !unix

package webhook

import (
	"io/fs"
	"testing"
)

// assertMode checks nothing where file modes are not Unix's.
func assertMode(*testing.T, string, fs.FileMode) {}
