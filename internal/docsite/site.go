package docsite

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"
)

// Site is a built site: an in-memory, read-only fs.FS (it also implements fs.ReadFileFS, fs.ReadDirFS
// and fs.StatFS). Nothing changes it after Build returns, so it is safe for concurrent use.
type Site struct {
	files map[string][]byte   // by path
	dirs  map[string][]*entry // by path, "." the root; each list sorted by name
	size  int64
}

// entry is a file or a directory of a Site: its fs.FileInfo and its fs.DirEntry.
type entry struct {
	name string // the last element of the path, "." for the root
	size int64
	dir  bool
}

// Name is the entry's base name.
func (e *entry) Name() string { return e.name }

// Size is a file's length in bytes, and 0 for a directory.
func (e *entry) Size() int64 { return e.size }

// Mode is read-only: 0444 for a file, 0555 for a directory.
func (e *entry) Mode() fs.FileMode {
	if e.dir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}

// ModTime is the zero time: a built site has no clock, so two builds are equal.
func (e *entry) ModTime() time.Time { return time.Time{} }

// IsDir reports whether the entry is a directory.
func (e *entry) IsDir() bool { return e.dir }

// Sys is nil.
func (e *entry) Sys() any { return nil }

// Type is the type bits of Mode.
func (e *entry) Type() fs.FileMode { return e.Mode().Type() }

// Info is the entry itself.
func (e *entry) Info() (fs.FileInfo, error) { return e, nil }

// newSite returns an empty site.
func newSite() *Site {
	return &Site{files: map[string][]byte{}, dirs: map[string][]*entry{".": nil}}
}

// put adds the file name, which must be new, with its directories. The site keeps data.
func (s *Site) put(name string, data []byte) {
	s.files[name] = data
	s.size += int64(len(data))
	child := &entry{name: path.Base(name), size: int64(len(data))}
	for dir := path.Dir(name); ; dir = path.Dir(dir) {
		_, known := s.dirs[dir]
		s.dirs[dir] = append(s.dirs[dir], child)
		if known {
			return
		}
		child = &entry{name: path.Base(dir), dir: true}
	}
}

// taken says why name cannot be added: it or a directory above it is a file, or it is a directory.
// It returns "" when name is free.
func (s *Site) taken(name string) string {
	if _, ok := s.dirs[name]; ok {
		return name + " is already a directory of the site"
	}
	for p := name; p != "."; p = path.Dir(p) {
		if _, ok := s.files[p]; ok {
			return p + " is already a file of the site"
		}
	}
	return ""
}

// seal sorts every directory's list, once every file is in.
func (s *Site) seal() {
	for _, list := range s.dirs {
		slices.SortFunc(list, func(a, b *entry) int { return strings.Compare(a.name, b.name) })
	}
}

// Size is the total number of bytes of every file.
func (s *Site) Size() int64 { return s.size }

// stat returns the entry at name, a valid path.
func (s *Site) stat(op, name string) (*entry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	if data, ok := s.files[name]; ok {
		return &entry{name: path.Base(name), size: int64(len(data))}, nil
	}
	if _, ok := s.dirs[name]; ok {
		return &entry{name: path.Base(name), dir: true}, nil
	}
	return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
}

// Open opens the file or the directory at name.
func (s *Site) Open(name string) (fs.File, error) {
	e, err := s.stat("open", name)
	if err != nil {
		return nil, err
	}
	if e.dir {
		return &openDir{info: e, path: name, list: s.dirs[name]}, nil
	}
	return &openFile{Reader: bytes.NewReader(s.files[name]), info: e}, nil
}

// Stat describes the file or the directory at name.
func (s *Site) Stat(name string) (fs.FileInfo, error) {
	return s.stat("stat", name)
}

// ReadFile returns a copy of the file at name.
func (s *Site) ReadFile(name string) ([]byte, error) {
	e, err := s.stat("read", name)
	if err != nil {
		return nil, err
	}
	if e.dir {
		return nil, &fs.PathError{Op: "read", Path: name, Err: errors.New("is a directory")}
	}
	return bytes.Clone(s.files[name]), nil
}

// ReadDir lists the directory at name, sorted by name.
func (s *Site) ReadDir(name string) ([]fs.DirEntry, error) {
	e, err := s.stat("readdir", name)
	if err != nil {
		return nil, err
	}
	if !e.dir {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: errors.New("not a directory")}
	}
	list := s.dirs[name]
	out := make([]fs.DirEntry, len(list))
	for i, c := range list {
		out[i] = c
	}
	return out, nil
}

// openFile is an open file: a reader over the site's bytes, which it never changes.
type openFile struct {
	*bytes.Reader
	info *entry
}

// Stat describes the file.
func (f *openFile) Stat() (fs.FileInfo, error) { return f.info, nil }

// Close does nothing: the file holds no resource.
func (f *openFile) Close() error { return nil }

// openDir is an open directory.
type openDir struct {
	info *entry
	path string
	list []*entry
	off  int
}

// Stat describes the directory.
func (d *openDir) Stat() (fs.FileInfo, error) { return d.info, nil }

// Read fails: a directory has no bytes.
func (d *openDir) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.path, Err: errors.New("is a directory")}
}

// Close does nothing.
func (d *openDir) Close() error { return nil }

// ReadDir reads the next n entries, or the rest when n <= 0, as fs.ReadDirFile.ReadDir does.
func (d *openDir) ReadDir(n int) ([]fs.DirEntry, error) {
	rest := d.list[d.off:]
	if n > 0 && len(rest) == 0 {
		return nil, io.EOF
	}
	if n > 0 && n < len(rest) {
		rest = rest[:n]
	}
	out := make([]fs.DirEntry, len(rest))
	for i, c := range rest {
		out[i] = c
	}
	d.off += len(rest)
	return out, nil
}
