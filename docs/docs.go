// Package docs holds the sources of the documentation site: the Markdown
// pages under the site's top-level entries (Roots), embedded so that the
// server can build the site with no file on disk.
//
// Only Roots are part of the site. REBUILD_PLAN.md, bug-review/,
// superpowers/, and the pictures of screenshots/, readme/ and logo/ live in
// the same directory and are never embedded or built. The go:embed line uses all: so that every section's _index.md is
// kept; it would also keep a dot file, which the docs lint refuses
// (TestSourceFileKinds: only .md, .svg and .png files belong to the
// site).
package docs

import (
	"embed"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
)

//go:embed index.md all:getting-started all:tutorials all:how-to all:concepts all:reference all:contribute all:releases
var files embed.FS

// Roots are the site's top-level entries, the same as the go:embed line
// (TestRootsMatchEmbed).
var Roots = []string{"index.md", "getting-started", "tutorials", "how-to", "concepts", "reference", "contribute", "releases"}

// Source is the embedded site sources.
func Source() fs.FS { return files }

// Filter returns fsys restricted to Roots: osdocs serve reads the docs/
// directory through it, so REBUILD_PLAN.md, bug-review/ and superpowers/
// are never part of a build. Any other name is fs.ErrNotExist, and the
// root directory lists only the Roots that fsys holds.
func Filter(fsys fs.FS) fs.FS { return filtered{fsys: fsys} }

// filtered is Filter's file system.
type filtered struct{ fsys fs.FS }

// allowed reports whether name, a valid path, is a Root or inside one.
func allowed(name string) bool {
	first, _, _ := strings.Cut(name, "/")
	return slices.Contains(Roots, first)
}

// Open opens name, a Root or a name inside one; the root directory lists
// only the Roots.
func (f filtered) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if name != "." && !allowed(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	file, err := f.fsys.Open(name)
	if err != nil || name != "." {
		return file, err
	}
	dir, ok := file.(fs.ReadDirFile)
	if !ok {
		_ = file.Close()
		return nil, &fs.PathError{Op: "open", Path: name, Err: errors.New("not a directory")}
	}
	return &rootDir{ReadDirFile: dir}, nil
}

// ReadDir reads the directory name, sorted by name.
func (f filtered) ReadDir(name string) ([]fs.DirEntry, error) {
	file, err := f.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	dir, ok := file.(fs.ReadDirFile)
	if !ok {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: errors.New("not a directory")}
	}
	list, err := dir.ReadDir(-1)
	slices.SortFunc(list, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return list, err
}

// rootDir is the root directory of a filtered file system: its listing
// holds the Roots only.
type rootDir struct {
	fs.ReadDirFile
	list []fs.DirEntry // the filtered listing, read at the first ReadDir
	read bool
}

// ReadDir reads the Roots of the directory, n at a time as
// fs.ReadDirFile.ReadDir does.
func (d *rootDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if !d.read {
		all, err := d.ReadDirFile.ReadDir(-1)
		if err != nil {
			return nil, err
		}
		for _, e := range all {
			if allowed(e.Name()) {
				d.list = append(d.list, e)
			}
		}
		d.read = true
	}
	if n <= 0 {
		out := d.list
		d.list = nil
		return out, nil
	}
	if len(d.list) == 0 {
		return nil, io.EOF
	}
	k := min(n, len(d.list))
	out := d.list[:k:k]
	d.list = d.list[k:]
	return out, nil
}
