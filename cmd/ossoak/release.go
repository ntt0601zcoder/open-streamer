package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// The names of a release archive: archivePrefix, the version, the platform
// and archiveSuffix. Its one top directory has the same name without the
// suffix.
const (
	archivePrefix = "open-streamer-"
	archiveSuffix = ".tar.gz"
)

// releaseDir is the directory of the data directory that archives are
// unpacked into.
const releaseDir = "release"

// maxSums bounds a SHA256SUMS file, which has a line for each archive.
const maxSums = 1 << 20

// release is the subcommand of that name: it checks an archive, unpacks it
// into the data directory, asks the server in it for its version and records
// the release in the plan. A refusal changes nothing.
func (t *tool) release(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := cliflag.NewFlagSet("release")
	data := fs.String("data", "", "the data `directory` of the soak")
	archive := fs.String("archive", "", "the release archive, a `file` named open-streamer-VERSION-PLATFORM.tar.gz")
	sums := fs.String("sums", "", "the SHA256SUMS `file` of the same release")
	if code, ok := parse(fs, args, stderr, "data", "archive", "sums"); !ok {
		return code
	}
	p, err := t.unpackRelease(ctx, *data, *archive, *sums)
	if err != nil {
		return fail(stderr, err)
	}
	_, _ = fmt.Fprintf(stdout, "%s\n%s\n", p.Version, p.ArchiveSHA256)
	return 0
}

// unpackRelease does the work of release and returns the plan it saved.
func (t *tool) unpackRelease(ctx context.Context, data, archive, sums string) (p soak.Plan, err error) {
	// The guard looks for the release's directory in every record, so the
	// plan holds it in full.
	if data, err = filepath.Abs(data); err != nil {
		return p, errors.New("-data: the working directory cannot be read")
	}
	if p, err = soak.LoadPlan(data); err != nil {
		return p, fmt.Errorf("-data: %w", err)
	}
	f, err := os.Open(archive)
	if err != nil {
		return p, fmt.Errorf("-archive: %w", cause(err))
	}
	defer func() { _ = f.Close() }()

	name := filepath.Base(archive)
	want, err := sumOf(sums, name)
	if err != nil {
		return p, fmt.Errorf("-sums: %w", err)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return p, fmt.Errorf("-archive: %w", cause(err))
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if sum != want {
		return p, errors.New("-sums: its SHA-256 of the archive is another one")
	}

	top, err := checkArchive(ctx, f)
	if err != nil {
		return p, fmt.Errorf("-archive: %w", err)
	}
	if name != top+archiveSuffix {
		return p, errors.New("-archive: its name is not that of its top directory")
	}
	release := filepath.Join(data, releaseDir)
	dst := filepath.Join(release, top)
	if _, err := os.Lstat(dst); err == nil {
		return p, errors.New("-archive: it is already unpacked in the data directory")
	} else if !errors.Is(err, os.ErrNotExist) {
		return p, fmt.Errorf("-data: %w", cause(err))
	}

	// The files go through a directory of their own, so that one failure
	// leaves no half of a release behind.
	if err := os.MkdirAll(release, 0o755); err != nil {
		return p, fmt.Errorf("-data: %w", cause(err))
	}
	work, err := os.MkdirTemp(release, ".unpack-*")
	if err != nil {
		return p, fmt.Errorf("-data: %w", cause(err))
	}
	defer func() { _ = os.RemoveAll(work) }()
	if err := unpack(ctx, f, work); err != nil {
		return p, fmt.Errorf("unpack the archive: %w", cause(err))
	}
	out, err := t.exec(ctx, filepath.Join(work, top, "openstreamer"), "-version")
	if err != nil {
		return p, fmt.Errorf("run the archive's openstreamer -version: %w", cause(err))
	}
	version := strings.TrimSpace(string(out))
	if version == "" || !strings.HasPrefix(top, archivePrefix+version+"-") {
		return p, errors.New("the archive's openstreamer prints another version than the archive's name has")
	}
	if err := os.Rename(filepath.Join(work, top), dst); err != nil {
		return p, fmt.Errorf("-data: %w", cause(err))
	}
	old := p
	p.Version, p.Archive, p.ArchiveSHA256, p.ReleaseDir = version, name, sum, dst
	if err := p.Save(data); err != nil {
		// plan.json is written before plan.env, and may name dst by now.
		_ = old.Save(data)
		_ = os.RemoveAll(dst)
		return p, fmt.Errorf("-data: %w", err)
	}
	return p, nil
}

// sumOf is the SHA-256 that a SHA256SUMS file has for a name, in lower-case
// hex. The file has exactly one line for it.
func sumOf(sums, name string) (string, error) {
	f, err := os.Open(sums)
	if err != nil {
		return "", cause(err)
	}
	defer func() { _ = f.Close() }()
	var found []string
	lines := bufio.NewScanner(io.LimitReader(f, maxSums))
	for lines.Scan() {
		// Two spaces, or a space and a star for a binary file.
		sum, file, ok := strings.Cut(lines.Text(), " ")
		if ok && (file == " "+name || file == "*"+name) {
			found = append(found, strings.ToLower(sum))
		}
	}
	if err := lines.Err(); err != nil {
		return "", cause(err)
	}
	if len(found) != 1 {
		return "", fmt.Errorf("it has %d lines for the archive, not one", len(found))
	}
	return found[0], nil
}

// eachEntry reads a .tar.gz from its start and calls f for each entry.
func eachEntry(ctx context.Context, archive io.ReadSeeker, f func(h *tar.Header, body io.Reader) error) error {
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return cause(err)
	}
	zr, err := gzip.NewReader(archive)
	if err != nil {
		return cause(err)
	}
	tr := tar.NewReader(zr)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return cause(err)
		}
		if err := f(h, tr); err != nil {
			return err
		}
	}
}

// checkArchive refuses an archive that could write outside its one top
// directory, now or through a link that it leaves behind, and returns that
// directory's name. Its errors quote no name of the archive.
func checkArchive(ctx context.Context, archive io.ReadSeeker) (top string, err error) {
	isDir := map[string]bool{} // each name so far, the directories above it included
	err = eachEntry(ctx, archive, func(h *tar.Header, _ io.Reader) error {
		if path.IsAbs(h.Name) {
			return errors.New("an entry has an absolute name")
		}
		if slices.Contains(strings.Split(h.Name, "/"), "..") {
			return errors.New("an entry has a '..' in its name")
		}
		dir := h.Typeflag == tar.TypeDir
		name := path.Clean(h.Name)
		first, _, below := strings.Cut(name, "/")
		if name == "." || !below && !dir || top != "" && first != top {
			return errors.New("it does not hold one top directory and nothing else")
		}
		top = first

		switch h.Typeflag {
		case tar.TypeReg, tar.TypeDir:
		case tar.TypeSymlink:
			if !linkStays(top, name, h.Linkname) {
				return errors.New("a link's target is not a plain relative path inside the top directory")
			}
		default:
			return errors.New("an entry's type is not a file, a directory or a symbolic link")
		}

		if was, ok := isDir[name]; ok && (!was || !dir) {
			return errors.New("it holds a name twice")
		}
		isDir[name] = dir
		for up := path.Dir(name); up != "."; up = path.Dir(up) {
			if was, ok := isDir[up]; ok && !was {
				return errors.New("it holds a name twice, as a directory and as something else")
			}
			isDir[up] = true
		}
		return nil
	})
	if err == nil && top == "" {
		err = errors.New("it does not hold one top directory and nothing else")
	}
	return top, err
}

// linkStays reports whether a link of the top directory points inside it.
// The target must be a clean path, whose ".." elements all come first: one
// after a name could step out of the directory that another link leads to.
func linkStays(top, name, target string) bool {
	if target == "" || path.IsAbs(target) || path.Clean(target) != target {
		return false
	}
	to := path.Join(path.Dir(name), target)
	return to == top || strings.HasPrefix(to, top+"/")
}

// unpack writes the entries of an archive that checkArchive passed into dir.
func unpack(ctx context.Context, archive io.ReadSeeker, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return eachEntry(ctx, archive, func(h *tar.Header, body io.Reader) error {
		name := path.Clean(h.Name)
		if h.Typeflag == tar.TypeDir {
			return root.MkdirAll(name, 0o755)
		}
		if err := root.MkdirAll(path.Dir(name), 0o755); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeSymlink {
			return root.Symlink(h.Linkname, name)
		}
		mode := os.FileMode(0o644)
		if h.Mode&0o111 != 0 {
			mode = 0o755
		}
		f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, body)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	})
}
