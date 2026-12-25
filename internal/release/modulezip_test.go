package release

import (
	"io/fs"
	"os"
	"path"
	"strings"
	"testing"
)

// TestModuleZipPaths: no two files or directories of the repository have names that differ in case alone. Go
// refuses to make a module's zip out of such names, so the tag would exist and no `go get` could take it.
func TestModuleZipPaths(t *testing.T) {
	seen := map[string]string{}
	err := fs.WalkDir(os.DirFS("../.."), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (path.Base(name) == ".git" || name == "dist" || name == "bin") {
			return fs.SkipDir // not in the zip
		}
		folded := strings.ToLower(name)
		if other, ok := seen[folded]; ok {
			t.Errorf("%s and %s differ in case alone", other, name)
		}
		seen[folded] = name
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
