package vod

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The limits of the VOD library.
const (
	// MaxMounts is the most mounts the config's vod section holds.
	MaxMounts = 64
	// MaxPathBytes is the longest path in a VOD, in bytes.
	MaxPathBytes = 1024
	// MaxSegmentBytes is the longest segment of a path in a VOD, in bytes.
	MaxSegmentBytes = 255
	// MaxDepth is the most segments of a path in a VOD.
	MaxDepth = 32
	// MaxRootBytes is the longest path of a mount's directory, in bytes.
	MaxRootBytes = 4096
	// MaxFileBytes is the largest file an upload stores.
	MaxFileBytes = int64(32) << 30
	// MaxListed is the most entries a listing returns.
	MaxListed = 10000
)

// Reserved holds the names no mount may have, sorted: every base scheme
// ingest.Parse accepts, and the likely future input schemes (R-V3).
var Reserved = []string{
	"copy", "dash", "data", "file", "ftp", "hls", "http", "https", "mixer", "pipe", "publish", "rist", "rtmp", "rtmps", "rtp",
	"rtsp", "rtsps", "s3", "sftp", "srt", "tcp", "udp", "vod", "webrtc", "whip", "ws", "wss",
}

// nameFormat is the text of a name that is no VOD name.
const nameFormat = "a VOD name must match ^[a-z][a-z0-9-]{0,31}$"

// ValidName reports why name is no mount name: it must match
// ^[a-z][a-z0-9-]{0,31}$ and not be Reserved.
func ValidName(name string) error {
	if !nameShape(name) {
		return errors.New(nameFormat)
	}
	if _, reserved := slices.BinarySearch(Reserved, name); reserved {
		return fmt.Errorf("%q is an input scheme or reserved for one: a VOD name may not be one", name)
	}
	return nil
}

// nameShape reports whether name matches ^[a-z][a-z0-9-]{0,31}$.
func nameShape(name string) bool {
	if name == "" || len(name) > 32 || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// Mount is one entry of the config's vod section.
type Mount struct {
	Name string `yaml:"name"`
	Path string `yaml:"path"`
}

// Mounts is an immutable set of mounts; the zero value has none.
type Mounts struct {
	roots map[string]string // name to directory
	names []string          // sorted
}

// New checks list and returns its mounts. Each error names its entry
// (vod[i].name, vod[i].path) and never quotes a path; a list with an error
// gives no mount. New never looks at the file system: a missing directory is
// a mount that is not available.
func New(list []Mount) (Mounts, []error) {
	var errs []error
	if len(list) > MaxMounts {
		return Mounts{}, []error{fmt.Errorf("vod: %d mounts, want at most %d", len(list), MaxMounts)}
	}
	roots := make(map[string]string, len(list))
	first := make(map[string]int, len(list))
	for i, m := range list {
		if err := ValidName(m.Name); err != nil {
			errs = append(errs, fmt.Errorf("vod[%d].name: %w", i, err))
		} else if j, ok := first[m.Name]; ok {
			errs = append(errs, fmt.Errorf("vod[%d].name: %q is repeated (vod[%d])", i, m.Name, j))
		} else {
			first[m.Name] = i
		}
		if err := checkRoot(m.Path); err != nil {
			errs = append(errs, fmt.Errorf("vod[%d].path: %w", i, err))
		}
		roots[m.Name] = m.Path
	}
	if len(errs) > 0 {
		return Mounts{}, errs
	}
	return Mounts{roots: roots, names: slices.Sorted(maps.Keys(roots))}, nil
}

// checkRoot reports why p is no mount directory (R-V2). The check is
// lexical: a guard against a typo, not a boundary.
func checkRoot(p string) error {
	switch {
	case !filepath.IsAbs(p):
		return errors.New("is not absolute")
	case len(p) > MaxRootBytes:
		return fmt.Errorf("is longer than %d bytes", MaxRootBytes)
	case filepath.Clean(p) != p:
		return errors.New(`is not clean (no ".", "..", empty segment or trailing separator)`)
	}
	for _, d := range systemDirs {
		if overlaps(p, d) {
			return fmt.Errorf("overlaps the system directory %s", d)
		}
	}
	return nil
}

// overlaps reports whether the clean absolute paths a and b are equal or
// one contains the other.
func overlaps(a, b string) bool {
	within := func(inner, outer string) bool {
		return inner == outer || strings.HasPrefix(inner, strings.TrimSuffix(outer, string(filepath.Separator))+string(filepath.Separator))
	}
	return within(a, b) || within(b, a)
}

// Names returns the mount names, sorted.
func (m Mounts) Names() []string { return slices.Clone(m.names) }

// Root returns the directory of the mount name.
func (m Mounts) Root(name string) (string, bool) {
	r, ok := m.roots[name]
	return r, ok
}

// Equal reports whether m and o have the same names with the same
// directories.
func (m Mounts) Equal(o Mounts) bool { return maps.Equal(m.roots, o.roots) }

// Removed returns the names of old that cur lacks, sorted.
func Removed(old, cur Mounts) []string {
	var gone []string
	for _, n := range old.names {
		if _, ok := cur.roots[n]; !ok {
			gone = append(gone, n)
		}
	}
	return gone
}

// List names the mounts of m, for an error's text: "the VOD mounts are:
// clips, movies", or how to add one when there is none.
func List(m Mounts) string { return listNames(m.names) }

func listNames(names []string) string {
	if len(names) == 0 {
		return "no VOD mount is configured (add one under vod: in the config)"
	}
	return "the VOD mounts are: " + strings.Join(names, ", ")
}

// NoMountError is a name no mount has. Its text names the mounts there
// are.
type NoMountError struct {
	Name  string
	Names []string
}

func (e *NoMountError) Error() string {
	return fmt.Sprintf("no VOD mount is named %q; %s", e.Name, listNames(e.Names))
}

// The errors of the library. Each one's text is fixed: it never holds a
// host path.
var (
	// ErrNotRegular is a VOD path that names a directory, a FIFO or
	// anything else that is no regular file.
	ErrNotRegular = errors.New("vod: not a regular file")
	// ErrUnavailable is a mount whose directory cannot be opened.
	ErrUnavailable = errors.New("vod: the directory of the mount cannot be opened")
	// ErrPrecondition is an If-Match or If-None-Match condition that does
	// not hold.
	ErrPrecondition = errors.New("vod: precondition failed")
	// ErrTooLarge is an upload over MaxFileBytes.
	ErrTooLarge = errors.New("vod: the file is too large")
	// ErrContent is an upload whose first bytes are not of its extension's
	// type.
	ErrContent = errors.New("vod: the bytes are not of the file's type")
	// ErrFull is a write refused for space or quota (ENOSPC, EDQUOT).
	ErrFull = errors.New("vod: the file system is full")
	// ErrWrite is any other failure to store an upload or remove a file.
	ErrWrite = errors.New("vod: write failed")
	// ErrUnsynced is a delete that removed the file and could not fsync
	// its directory: the removal is done and may not survive a crash. It
	// wraps the cause.
	ErrUnsynced = errors.New("vod: the file was removed, but its directory could not be synced")
	// ErrBody is an upload whose body could not be read; it wraps the
	// reader's error.
	ErrBody = errors.New("vod: the body could not be read")
	// ErrIO is a file-system failure that is no missing file (R-V5):
	// descriptors or memory exhausted, an I/O error. Cause returns the
	// underlying error, for the operator's log only.
	ErrIO = errors.New("vod: the file system failed")
)

// ioError is an ErrIO with its cause.
type ioError struct {
	op    string
	cause error
}

// Error is ErrIO's text with the operation, never the cause's.
func (e *ioError) Error() string { return "vod: " + e.op + ": the file system failed" }

// Is makes an ioError match ErrIO.
func (e *ioError) Is(target error) bool { return target == ErrIO }

// Cause returns the underlying error of err without the path wrappers
// whose texts hold host paths (*fs.PathError, *os.LinkError,
// *os.SyscallError), for the operator's log: an ErrIO's cause, or the error
// inside the innermost wrapper of any other error (such as a Read of a file
// from Open). An error with no such wrapper is returned as it is.
func Cause(err error) error {
	var e *ioError
	if errors.As(err, &e) {
		return e.cause
	}
	return bare(err)
}

// bare strips the path wrappers of err (*fs.PathError, *os.LinkError,
// *os.SyscallError), whose texts hold host paths.
func bare(err error) error {
	for {
		var pe *fs.PathError
		var le *os.LinkError
		var se *os.SyscallError
		switch {
		case errors.As(err, &pe):
			err = pe.Err
		case errors.As(err, &le):
			err = le.Err
		case errors.As(err, &se):
			err = se.Err
		default:
			return err
		}
	}
}
