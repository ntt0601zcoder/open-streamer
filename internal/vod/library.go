package vod

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// The seams of the tests over the limits and the writes.
var (
	maxFileBytes = MaxFileBytes
	maxListed    = MaxListed
	tempWrite    = (*os.File).Write
)

const (
	// sniffBytes is how much of an upload is checked before it is written.
	sniffBytes = 512
	// sweepAge is the age of a temp file's modification time past which an
	// upload into its directory removes it.
	sweepAge = 24 * time.Hour
	// tempSuffix ends the name of an upload's temp file.
	tempSuffix = ".vodtmp"
	// maxTempBase is the most bytes of the target's name a temp file's name
	// keeps, so that ".<base>.<8 hex>.vodtmp" fits in a segment.
	maxTempBase = MaxSegmentBytes - len("..12345678"+tempSuffix)
	// copyBytes is the buffer of an upload's copy.
	copyBytes = 256 << 10
)

// tempRE matches the name of an upload's temp file.
var tempRE = regexp.MustCompile(`^\..+\.[0-9a-f]{8}\.vodtmp$`)

// mp4Boxes are the types of the first box of an MP4, MOV or M4V upload.
var mp4Boxes = map[string]bool{
	"ftyp": true, "styp": true, "moov": true, "mdat": true, "free": true, "skip": true, "wide": true, "pnot": true,
}

// Entry is one listed file or directory.
type Entry struct {
	Name, Path string // Path is from the mount's root, '/'-separated
	Dir        bool
	Size       int64
	Modified   time.Time
	ETag       string // files only
}

// Library is the file operations of the VOD API over the mounts in force.
type Library struct {
	mounts func() Mounts
	mu     sync.Mutex // the commit of Put and Delete, and an upload's directories
}

// NewLibrary returns the library over the mounts mounts returns at each
// call.
func NewLibrary(mounts func() Mounts) *Library { return &Library{mounts: mounts} }

// Available reports whether the mount name exists and its directory can be
// opened.
func (l *Library) Available(name string) bool {
	r, err := l.mounts().root("list", name)
	if err != nil {
		return false
	}
	_ = r.Close() // read only
	return true
}

// List returns one level of the directory dir of mount name ("" is its
// root): the directories, then the files, each by name in byte order. It
// shows what Open would accept and the directories CheckDir accepts; a
// hidden name, another extension, a link that leaves the mount and anything
// that is no regular file or directory are not shown. At most MaxListed
// entries are returned, the first found, and truncated says that there are
// more.
func (l *Library) List(name, dir string) (entries []Entry, truncated bool, err error) {
	m := l.mounts()
	if err := m.lookup(name); err != nil {
		return nil, false, err
	}
	if err := CheckDir(dir); err != nil {
		return nil, false, err
	}
	r, err := m.root("list", name)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = r.Close() }() // read only
	d, err := openDir(r, dir)
	if err != nil {
		return nil, false, mapErr("list", err)
	}
	defer func() { _ = d.Close() }() // read only
	fi, err := d.Stat()
	if err != nil {
		return nil, false, mapErr("list", err)
	}
	if !fi.IsDir() {
		return nil, false, fmt.Errorf("vod: list: %w", fs.ErrNotExist)
	}
	var dirs, files []Entry
	for !truncated {
		des, rerr := d.ReadDir(256)
		for _, de := range des {
			e, ok, err := entryOf(r, dir, de.Name())
			if err != nil {
				return nil, false, err
			}
			if !ok {
				continue
			}
			if len(dirs)+len(files) == maxListed {
				truncated = true
				break
			}
			if e.Dir {
				dirs = append(dirs, e)
			} else {
				files = append(files, e)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, false, mapErr("list", rerr)
		}
	}
	byName := func(a, b Entry) int { return strings.Compare(a.Name, b.Name) }
	slices.SortFunc(dirs, byName)
	slices.SortFunc(files, byName)
	return append(dirs, files...), truncated, nil
}

// entryOf returns the entry of name in dir, resolved through r, and whether
// it is shown.
func entryOf(r *os.Root, dir, name string) (Entry, bool, error) {
	rel := join(dir, name)
	if name == "" || CheckDir(rel) != nil {
		return Entry{}, false, nil //nolint:nilerr // a name the path rule refuses is not shown
	}
	fi, err := r.Stat(filepath.FromSlash(rel))
	if err != nil {
		if isIOErr(err) {
			return Entry{}, false, &ioError{op: "list", cause: bare(err)}
		}
		return Entry{}, false, nil //nolint:nilerr // escaping, dangling or gone since: not shown
	}
	switch {
	case fi.IsDir():
		return Entry{Name: name, Path: rel, Dir: true, Modified: fi.ModTime()}, true, nil
	case fi.Mode().IsRegular():
		if _, err := CheckPath(rel); err != nil {
			return Entry{}, false, nil //nolint:nilerr // a name Open refuses is not shown
		}
		return fileEntry(rel, fi), true, nil
	}
	return Entry{}, false, nil
}

// join joins a directory from a mount's root ("" for the root) and a name.
func join(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// fileEntry returns the entry of the file rel that fi describes.
func fileEntry(rel string, fi os.FileInfo) Entry {
	return Entry{Name: path.Base(rel), Path: rel, Size: fi.Size(), Modified: fi.ModTime(), ETag: ETag(fi)}
}

// Open opens the file rel of mount name, as Mounts.Open, with its entry.
func (l *Library) Open(name, rel string) (*os.File, Entry, error) {
	f, fi, err := l.mounts().Open(name, rel)
	if err != nil {
		return nil, Entry{}, err
	}
	return f, fileEntry(rel, fi), nil
}

// target is what a path holds, for an upload's conditions.
type target struct {
	exists bool   // a regular file, links followed
	tag    string // its ETag
}

// current returns what rel holds, through r: a *ConflictError when it is a
// directory. A link that leaves the mount or dangles, and anything that is
// no regular file, is no file: the rename replaces it.
func current(r *os.Root, rel string) (target, error) {
	fi, err := r.Stat(filepath.FromSlash(rel))
	switch {
	case err == nil && fi.IsDir():
		return target{}, &ConflictError{Reason: conflictDir}
	case err == nil && fi.Mode().IsRegular():
		return target{exists: true, tag: ETag(fi)}, nil
	case err == nil:
		return target{}, nil
	case errors.Is(err, fs.ErrPermission), isIOErr(err):
		return target{}, mapErr("put", err)
	}
	return target{}, nil
}

// judge applies an upload's conditions to what the path holds.
func judge(t target, match string, noneMatch bool) error {
	switch {
	case noneMatch && t.exists:
		return fmt.Errorf("%w: the file exists", ErrPrecondition)
	case match != "" && !t.exists:
		return fmt.Errorf("%w: the file does not exist", ErrPrecondition)
	case match != "" && match != "*" && match != t.tag:
		return fmt.Errorf("%w: the file has changed", ErrPrecondition)
	}
	return nil
}

// Put stores r as the file rel of mount name (R-V13): created reports
// whether no file was there. match, when not "", is an If-Match value (a
// tag, or "*": the file exists); noneMatch true is If-None-Match: * (the
// file must not exist); a failed condition is ErrPrecondition, judged again
// under the mutex right before the rename.
//
// A *ConflictError (the path is a directory, a parent is a file) and the
// conditions are judged before a byte of r is read. The first 512 bytes
// must be of the extension's type (ErrContent); more than MaxFileBytes is
// ErrTooLarge; a read of r that fails is ErrBody wrapping the cause, and a
// cancelled ctx is its error. Missing parents are made (0755); the bytes go
// to a temp file (0644) in the target's directory, fsynced and renamed over
// the target, and the directory is fsynced. A failure removes the temp file
// and the directories the upload made, innermost first, each only while
// empty. An ErrWrite from the directory's fsync comes after the rename: the
// new bytes are then in place, only their durability is unknown. A failure
// to make a directory or the temp file for lack of descriptors, memory or an
// I/O error is ErrIO.
//
// A target that is a link staying inside the mount to a regular file is
// that file for the conditions (If-Match is judged against the target's
// tag, and created is false), and the rename replaces the link itself: its
// target is left as it was.
func (l *Library) Put(ctx context.Context, name, rel string, r io.Reader, match string, noneMatch bool) (e Entry, created bool, err error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, false, fmt.Errorf("vod: put: %w", err)
	}
	m := l.mounts()
	root, err := m.checked("put", name, rel)
	if err != nil {
		return Entry{}, false, err
	}
	defer func() { _ = root.Close() }() // the files opened from it are closed apart
	c := containerOf(rel)
	dir := path.Dir(rel)
	if dir == "." {
		dir = ""
	}

	// Before a byte of the body: the conflicts, and the conditions as they
	// stand.
	whole, err := parentsExist(root, dir)
	if err != nil {
		return Entry{}, false, err
	}
	t := target{}
	if whole {
		if t, err = current(root, rel); err != nil {
			return Entry{}, false, err
		}
	}
	if err := judge(t, match, noneMatch); err != nil {
		return Entry{}, false, err
	}
	if whole {
		sweep(root, dir)
	}

	body := io.LimitReader(&ctxReader{ctx: ctx, r: r}, maxFileBytes+1)
	head := make([]byte, sniffBytes)
	n, err := io.ReadFull(body, head)
	head = head[:n]
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return Entry{}, false, bodyErr(ctx, err)
	}
	if int64(n) > maxFileBytes {
		return Entry{}, false, fmt.Errorf("%w: at most %d bytes", ErrTooLarge, maxFileBytes)
	}
	if err := sniff(c, head); err != nil {
		return Entry{}, false, err
	}

	tmp, f, made, err := l.create(root, rel, dir)
	if err != nil {
		return Entry{}, false, err
	}
	open, keep := true, false
	defer func() {
		if open {
			_ = f.Close() // removed below
		}
		if !keep {
			l.cleanup(root, tmp, made)
		}
	}()
	fi, err := fill(ctx, f, head, body)
	if err != nil {
		return Entry{}, false, err
	}
	open = false
	if err := f.Close(); err != nil {
		return Entry{}, false, writeErr(err)
	}
	created, renamed, err := l.commit(ctx, root, rel, tmp, match, noneMatch)
	keep = renamed
	if err != nil {
		return Entry{}, false, err
	}
	if err := syncDir(root, dir); err != nil {
		return Entry{}, false, writeErr(err)
	}
	// The directories the upload made are entries of their parents: fsync
	// those too, so that the new path survives a power loss.
	for _, d := range made {
		parent := path.Dir(d)
		if parent == "." {
			parent = ""
		}
		if err := syncDir(root, parent); err != nil {
			return Entry{}, false, writeErr(err)
		}
	}
	return fileEntry(rel, fi), created, nil
}

// createErr maps a failure to make a directory or a temp file: ErrIO for
// the errnos of R-V5 (descriptors exhausted, an I/O error: 503), else as
// writeErr.
func createErr(err error) error {
	if isIOErr(err) {
		return &ioError{op: "put", cause: bare(err)}
	}
	return writeErr(err)
}

// parentsExist reports whether every directory of dir exists, through r: a
// *ConflictError when one is a file, the mapped error when one leaves the
// mount or cannot be stated.
func parentsExist(r *os.Root, dir string) (bool, error) {
	if dir == "" {
		return true, nil
	}
	segs := strings.Split(dir, "/")
	for i := range segs {
		fi, err := r.Stat(filepath.FromSlash(strings.Join(segs[:i+1], "/")))
		switch {
		case err == nil && !fi.IsDir():
			return false, &ConflictError{Reason: conflictParent}
		case err == nil:
		case errors.Is(err, fs.ErrNotExist):
			return false, nil
		default:
			return false, mapErr("put", err)
		}
	}
	return true, nil
}

// sweep removes, in the directory dir of r, the temp files of uploads whose
// modification time is more than sweepAge old. It is best effort.
func sweep(r *os.Root, dir string) {
	d, err := openDir(r, dir)
	if err != nil {
		return
	}
	defer func() { _ = d.Close() }() // read only
	cutoff := time.Now().Add(-sweepAge)
	for {
		des, err := d.ReadDir(256)
		for _, de := range des {
			if !de.Type().IsRegular() || !tempRE.MatchString(de.Name()) {
				continue
			}
			if fi, err := de.Info(); err == nil && fi.ModTime().Before(cutoff) {
				_ = r.Remove(filepath.FromSlash(join(dir, de.Name()))) // best effort
			}
		}
		if err != nil {
			return
		}
	}
}

// create makes the missing directories of dir (0755) and a new temp file
// for rel, under the mutex, so that another upload's cleanup never removes
// a directory this one is writing into. It returns the temp file's path
// from the root, the open file, and the directories it made, outermost
// first. On a failure it leaves nothing.
func (l *Library) create(r *os.Root, rel, dir string) (string, *os.File, []string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var made []string
	fail := func(err error) (string, *os.File, []string, error) {
		removeMade(r, made)
		return "", nil, nil, err
	}
	if dir != "" {
		segs := strings.Split(dir, "/")
		for i := range segs {
			p := strings.Join(segs[:i+1], "/")
			err := r.Mkdir(filepath.FromSlash(p), 0o755)
			switch {
			case err == nil:
				made = append(made, p)
				if err := setDirMode(r, p, 0o755); err != nil {
					return fail(createErr(err))
				}
			case errors.Is(err, fs.ErrExist):
				fi, err := r.Stat(filepath.FromSlash(p))
				if err != nil {
					return fail(mapErr("put", err))
				}
				if !fi.IsDir() {
					return fail(&ConflictError{Reason: conflictParent})
				}
			default:
				return fail(createErr(err))
			}
		}
	}
	var (
		tmp string
		f   *os.File
		err error
	)
	for range 3 {
		tmp = join(dir, tempName(path.Base(rel)))
		f, err = rootOpenFile(r, filepath.FromSlash(tmp), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if !errors.Is(err, fs.ErrExist) {
			break
		}
	}
	if err != nil {
		return fail(createErr(err))
	}
	return tmp, f, made, nil
}

// tempName returns a new temp file's name for base:
// .<base>.<8 hex digits>.vodtmp, base cut at a rune so that it fits in a
// segment.
func tempName(base string) string {
	for len(base) > maxTempBase {
		_, size := utf8.DecodeLastRuneInString(base)
		base = base[:len(base)-size]
	}
	var b [4]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails on a supported platform
	return "." + base + "." + hex.EncodeToString(b[:]) + tempSuffix
}

// fill writes head and the rest of body to f, fsyncs it, sets its mode and
// returns its FileInfo (the size and modification time the renamed file
// keeps).
func fill(ctx context.Context, f *os.File, head []byte, body io.Reader) (os.FileInfo, error) {
	if _, err := tempWrite(f, head); err != nil {
		return nil, writeErr(err)
	}
	total := int64(len(head))
	buf := make([]byte, copyBytes)
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > maxFileBytes {
				return nil, fmt.Errorf("%w: at most %d bytes", ErrTooLarge, maxFileBytes)
			}
			if _, err := tempWrite(f, buf[:n]); err != nil {
				return nil, writeErr(err)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, bodyErr(ctx, rerr)
		}
	}
	if err := f.Sync(); err != nil {
		return nil, writeErr(err)
	}
	if err := setFileMode(f, 0o644); err != nil {
		return nil, writeErr(err)
	}
	fi, err := f.Stat()
	if err != nil {
		return nil, writeErr(err)
	}
	return fi, nil
}

// commit judges the conditions again under the mutex and renames the temp
// file over rel. renamed reports whether the rename happened.
func (l *Library) commit(ctx context.Context, r *os.Root, rel, tmp, match string, noneMatch bool) (created, renamed bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, false, fmt.Errorf("vod: put: %w", err)
	}
	t, err := current(r, rel)
	if err != nil {
		return false, false, err
	}
	if err := judge(t, match, noneMatch); err != nil {
		return false, false, err
	}
	if err := r.Rename(filepath.FromSlash(tmp), filepath.FromSlash(rel)); err != nil {
		return false, false, writeErr(err)
	}
	return !t.exists, true, nil
}

// cleanup removes a failed upload's temp file and the directories it made,
// under the mutex.
func (l *Library) cleanup(r *os.Root, tmp string, made []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = r.Remove(filepath.FromSlash(tmp)) // best effort: a later upload sweeps it
	removeMade(r, made)
}

// removeMade removes the directories made, innermost first, each only while
// empty.
func removeMade(r *os.Root, made []string) {
	for i := len(made) - 1; i >= 0; i-- {
		if r.Remove(filepath.FromSlash(made[i])) != nil {
			return // not empty, so neither is any parent
		}
	}
}

// ctxReader fails its reads once ctx is done.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// bodyErr maps a failed read of an upload's body: ctx's error when it is
// done, else ErrBody wrapping the cause.
func bodyErr(ctx context.Context, err error) error {
	if cerr := ctx.Err(); cerr != nil && errors.Is(err, cerr) {
		return fmt.Errorf("vod: put: %w", err)
	}
	return fmt.Errorf("%w: %w", ErrBody, err)
}

// sniff reports why head, the first bytes of an upload, is not of the
// container c (R-V13).
func sniff(c Container, head []byte) error {
	switch c {
	case ContainerTS:
		if len(head) == 0 || head[0] != 0x47 {
			return fmt.Errorf("%w: a .ts file starts with the sync byte 0x47", ErrContent)
		}
		if len(head) >= 2*188 && head[188] != 0x47 {
			return fmt.Errorf("%w: a .ts file has the sync byte 0x47 every 188 bytes", ErrContent)
		}
	case ContainerMP4:
		if len(head) < 8 || !mp4Boxes[string(head[4:8])] {
			return fmt.Errorf("%w: an MP4 file starts with an ftyp, styp, moov, mdat, free, skip, wide or pnot box", ErrContent)
		}
	}
	return nil
}

// Delete removes the file rel of mount name (R-V13): one regular file, or a
// link itself and never its target, never a directory (ErrNotRegular).
// match, when not "", is an If-Match value (a tag, or "*": the file
// exists); a link's tag is its target's, as Open serves it. The check and
// the removal run under the mutex. When the file was removed and the fsync
// of its directory failed, the error is ErrUnsynced: the delete is done.
func (l *Library) Delete(name, rel, match string) error {
	m := l.mounts()
	r, err := m.checked("delete", name, rel)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }() // no file is opened from it
	p := filepath.FromSlash(rel)
	l.mu.Lock()
	defer l.mu.Unlock()
	fi, err := r.Lstat(p)
	if err != nil {
		return mapErr("delete", err)
	}
	var tag string
	switch {
	case fi.Mode().IsRegular():
		tag = ETag(fi)
	case fi.Mode()&fs.ModeSymlink != 0:
		if tfi, err := r.Stat(p); err == nil && tfi.Mode().IsRegular() {
			tag = ETag(tfi)
		}
	default:
		return ErrNotRegular
	}
	if match != "" && match != "*" && match != tag {
		return fmt.Errorf("%w: the file has changed", ErrPrecondition)
	}
	// Between the Lstat and the Remove the entry may be replaced by hand: an
	// empty directory put there would be removed, which is accepted (Remove
	// takes nothing else, and nothing outside the mount).
	if err := r.Remove(p); err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || isIOErr(err) {
			return mapErr("delete", err)
		}
		return writeErr(err)
	}
	if err := deleteSync(r, path.Dir(rel)); err != nil {
		return fmt.Errorf("%w: %w", ErrUnsynced, bare(err))
	}
	return nil
}

// deleteSync is the fsync of a delete's directory; a test makes it fail.
var deleteSync = syncDir

// tagOf returns the quoted first 32 hex digits of SHA-256 over b.
func tagOf(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}
