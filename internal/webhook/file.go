package webhook

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

// The file sink's fixed values (R-W9).
const (
	fileBatchMax = 1000
	fileMode     = 0o640
	dirMode      = 0o750
)

// The file sink's fixed error texts. None holds a host path (F4).
var (
	errOutsideRoot = errors.New("webhook: file: outside the root in force (webhooks.file_root takes effect at restart)")
	errNotRegular  = errors.New("not a regular file")
	errProtected   = errors.New("is a file the server needs")
)

// fileSink appends each batch to one file inside the started file_root as
// JSON lines (R-W9). It holds nothing open between batches: each batch
// opens the root, judges the target, rotates it when due, opens, appends
// and closes.
type fileSink struct {
	root      string           // the started file_root; "" contains nothing
	path      string           // the target's absolute path
	maxBytes  int64            // rotate before a write that would pass it; 0 never
	keep      int              // old files kept
	protected []string         // files no target may write: the config and TLS files
	temps     []*regexp.Regexp // the protected files' temp names, as config.File writes them

	write func(f *os.File, b []byte) (int, error) // tests: replaces f.Write
}

// newFileSink returns the sink of a file target.
func newFileSink(root, path string, maxBytes int64, keep int, protected []string) *fileSink {
	f := &fileSink{
		root: root, path: path, maxBytes: maxBytes, keep: keep,
		protected: append([]string(nil), protected...),
		write:     (*os.File).Write,
	}
	for _, p := range protected {
		f.temps = append(f.temps, regexp.MustCompile(`^\.`+regexp.QuoteMeta(filepath.Base(p))+`\.[0-9a-f]{8}\.tmp$`))
	}
	return f
}

func (f *fileSink) batchMax() int            { return fileBatchMax }
func (f *fileSink) batchWait() time.Duration { return 0 }
func (f *fileSink) close()                   {}

// deliver writes batch, one line per event (R-W9). Every failure is a
// retryable *failure{file}. A batch whose ctx ended before the write is
// not written: the next generation delivers it.
func (f *fileSink) deliver(ctx context.Context, batch [][]byte) error {
	if err := f.append(ctx, batch); err != nil {
		return &failure{reason: ReasonFile, err: err}
	}
	return nil
}

// append does R-W9's steps for one batch.
func (f *fileSink) append(ctx context.Context, batch [][]byte) error {
	// 1. The target lies strictly inside the started root, lexically.
	if f.root == "" {
		return errOutsideRoot
	}
	rel, err := filepath.Rel(f.root, f.path)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return errOutsideRoot
	}
	shown := filepath.ToSlash(rel)
	if f.tempName(filepath.Base(rel)) {
		return fileErr("name", shown, errProtected)
	}
	// 2. The root, opened afresh so a root created later is found.
	r, err := os.OpenRoot(f.root)
	if err != nil {
		return fmt.Errorf("webhook: file: the file_root cannot be opened: %w", innerFS(err))
	}
	defer func() { _ = r.Close() }()
	// 3. The parent directories.
	if dir := filepath.Dir(rel); dir != "." {
		if err := r.MkdirAll(dir, dirMode); err != nil {
			return fileErr("mkdir", filepath.ToSlash(dir), err)
		}
	}
	// 4. What is there now. A symlink is judged by the open, which the
	// root confines; anything else but a regular file is refused.
	var size int64
	regular := true
	switch fi, err := r.Lstat(rel); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return fileErr("lstat", shown, err)
	case fi.Mode().IsRegular():
		size = fi.Size()
	case fi.Mode()&fs.ModeSymlink != 0:
		regular = false
	default:
		return fileErr("lstat", shown, errNotRegular)
	}
	n := int64(0)
	for _, b := range batch {
		n += int64(len(b)) + 1
	}
	// 5. The rotation, only of a regular file (N6).
	if regular && f.maxBytes > 0 && size > 0 && size+n > f.maxBytes {
		if err := f.rotate(r, rel); err != nil {
			return err
		}
	}
	// 6. The open, non-blocking, and the real file judged.
	file, err := r.OpenFile(rel, os.O_RDWR|os.O_APPEND|os.O_CREATE|nonblock, fileMode)
	if err != nil {
		return fileErr("open", shown, err)
	}
	defer func() { _ = file.Close() }()
	fi, err := file.Stat()
	if err != nil {
		return fileErr("stat", shown, err)
	}
	if !fi.Mode().IsRegular() {
		return fileErr("open", shown, errNotRegular)
	}
	if f.isProtected(fi) {
		return fileErr("open", shown, errProtected)
	}
	// 7. A cut last line, left by a short write or a crash, is ended first.
	buf := make([]byte, 0, n+1)
	if fi.Size() > 0 {
		last := make([]byte, 1)
		if _, err := file.ReadAt(last, fi.Size()-1); err != nil {
			return fileErr("read", shown, err)
		}
		if last[0] != '\n' {
			buf = append(buf, '\n')
		}
	}
	// 8. One write of every line, and one close.
	for _, b := range batch {
		buf = append(append(buf, b...), '\n')
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("webhook: file: write %s: %w", shown, err)
	}
	if _, err := f.write(file, buf); err != nil {
		return fileErr("write", shown, err)
	}
	if err := file.Close(); err != nil {
		return fileErr("close", shown, err)
	}
	return nil
}

// rotate moves rel's old files up by one, keeping keep of them, and rel to
// rel.1 (R-W9). Missing old files are no error. Before anything moves,
// rel and every rotation name are checked against the protected files, so
// none is removed or replaced.
func (f *fileSink) rotate(r *os.Root, rel string) error {
	keep := max(f.keep, 1)
	name := func(i int) string {
		if i == 0 {
			return rel
		}
		return rel + "." + strconv.Itoa(i)
	}
	for i := range keep + 1 {
		fi, err := r.Lstat(name(i))
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return fileErr("rotate", filepath.ToSlash(name(i)), err)
		case f.isProtected(fi):
			return fileErr("rotate", filepath.ToSlash(name(i)), errProtected)
		}
	}
	if err := r.Remove(name(keep)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fileErr("rotate", filepath.ToSlash(name(keep)), err)
	}
	for i := keep - 1; i >= 0; i-- {
		if err := r.Rename(name(i), name(i+1)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fileErr("rotate", filepath.ToSlash(name(i)), err)
		}
	}
	return nil
}

// isProtected reports whether fi is one of the protected files. One that
// cannot be stat'ed is skipped.
func (f *fileSink) isProtected(fi fs.FileInfo) bool {
	for _, p := range f.protected {
		if pi, err := os.Stat(p); err == nil && os.SameFile(fi, pi) {
			return true
		}
	}
	return false
}

// tempName reports whether base is a temp name a protected file's atomic
// write uses: .<base>.<8 hex digits>.tmp. It is judged by name alone,
// whatever the directory.
func (f *fileSink) tempName(base string) bool {
	for _, re := range f.temps {
		if re.MatchString(base) {
			return true
		}
	}
	return false
}

// fileErr is the error of op on the target's path shown relative to the
// root. Only the innermost error's text is kept: a *fs.PathError's
// text would name the host path (F4).
func fileErr(op, shown string, err error) error {
	return fmt.Errorf("webhook: file: %s %s: %w", op, shown, innerFS(err))
}

// innerFS returns the error inside any *fs.PathError, *os.LinkError and
// *os.SyscallError wrapping err.
func innerFS(err error) error {
	for {
		var pe *fs.PathError
		var le *os.LinkError
		var se *os.SyscallError
		switch {
		case errors.As(err, &pe) && pe.Err != nil:
			err = pe.Err
		case errors.As(err, &le) && le.Err != nil:
			err = le.Err
		case errors.As(err, &se) && se.Err != nil:
			err = se.Err
		default:
			return err
		}
	}
}
