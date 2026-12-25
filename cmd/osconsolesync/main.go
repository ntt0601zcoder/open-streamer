// Command osconsolesync pins a console release into internal/console/site/
// and internal/console/console.lock (M6b, R-CN2).
//
//	osconsolesync -version V -sha256 H     download the release V, check its sha256, install it
//	osconsolesync -check [-require-release] check site/ against the lock and the lock against its release
//	osconsolesync -from-dir D              install D/site/ from a console checkout, as version dev
//
// The sha256 comes from the release's SHA256SUMS, copied by the person
// pinning: the tool never trusts a download whose hash it was not told. A
// tarball is checked in full before anything is written, and site/ is
// swapped in with a rename, so a failure leaves the previous site/ and lock.
//
// Errors name a flag or a setting, never a host path or a tarball entry
// (I-12). The network is used only by -version and by -check on a release
// lock.
package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/console"
)

// defaultBaseURL is where the console's releases are published.
const defaultBaseURL = "https://github.com/ntt0601zcoder/open-streamer-console/releases/download"

// downloadTimeout bounds one download, redirects included.
const downloadTimeout = 10 * time.Minute

// The limits on a tarball and on -from-dir; variables so tests can lower them.
var (
	maxDownload int64 = 64 << 20 // bytes of the tarball itself
	maxUnpacked int64 = 64 << 20 // bytes of all regular files together
	maxEntries        = 2000     // entries, directories included
)

// maxTail bounds what may follow the tar's end inside the gzip stream: tar
// pads to its record size, 10 KiB by default.
const maxTail = 1 << 20

// The subjects that errors name instead of a path.
const (
	subjSite = "the site directory (internal/console/site under -root)"
	subjLock = "the lock file (internal/console/console.lock under -root)"
	subjTemp = "a temporary directory"
)

// versionRE is a release version: vMAJOR.MINOR.PATCH with an optional
// prerelease such as -rc.1 (R-CN18). "none" and "dev" are not releases.
var versionRE = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$`)

// finalRE is versionRE without a prerelease: the only lock -require-release
// accepts, since the server embeds no rc (the user's ruling of 2026-12-07).
// ci.yml's console-smoke job matches the lock's version with this pattern.
var finalRE = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

var (
	errInsecureRedirect = errors.New("osconsolesync: a redirect left HTTPS")
	errTooManyRedirects = errors.New("osconsolesync: too many redirects")
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

const usageText = `usage: osconsolesync [-root dir] -version V -sha256 H
       osconsolesync [-root dir] -check [-require-release]
       osconsolesync [-root dir] -from-dir D

  -version V -sha256 H  download the console release V, check it against H (from the
                        release's SHA256SUMS), then replace internal/console/site/ and
                        internal/console/console.lock
  -check                check that site/ matches console.lock and, for a release lock,
                        that the release tarball matches both
  -require-release      with -check: fail unless the lock pins a release with no
                        prerelease suffix (vMAJOR.MINOR.PATCH)
  -from-dir D           install D/site/ from a console checkout where it is built, as
                        version dev (dot paths such as .vite/ are left out)
  -root dir             the server repository's root (default ".")
`

// paths are the files the tool writes, under -root.
type paths struct {
	console string // internal/console
	site    string // internal/console/site
	lock    string // internal/console/console.lock
}

func newPaths(root string) paths {
	c := filepath.Join(root, "internal", "console")
	return paths{console: c, site: filepath.Join(c, "site"), lock: filepath.Join(c, "console.lock")}
}

// tool is one run's settings and output.
type tool struct {
	p       paths
	baseURL string
	client  *http.Client
	stdout  io.Writer
	stderr  io.Writer
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	// The flag package's own messages quote the argument, which may be a
	// path: cliflag names the flag only, and only when it is one of ours.
	fset := cliflag.NewFlagSet("osconsolesync")
	version := fset.String("version", "", "")
	sha := fset.String("sha256", "", "")
	check := fset.Bool("check", false, "")
	requireRelease := fset.Bool("require-release", false, "")
	fromDir := fset.String("from-dir", "", "")
	root := fset.String("root", ".", "")
	baseURL := fset.String("base-url", defaultBaseURL, "") // for tests; not in the usage text
	usage := func(msg string) int {
		_, _ = fmt.Fprintf(stderr, "osconsolesync: usage: %s\n", msg)
		return 2
	}
	if err := cliflag.Parse(fset, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stderr, usageText)
			return 0
		}
		code := usage(err.Error())
		_, _ = io.WriteString(stderr, usageText)
		return code
	}
	if fset.NArg() > 0 {
		return usage("unexpected argument")
	}
	modes := 0
	for _, on := range []bool{*version != "" || *sha != "", *check, *fromDir != ""} {
		if on {
			modes++
		}
	}
	switch {
	case modes != 1:
		return usage("choose one of -version with -sha256, -check or -from-dir")
	case *requireRelease && !*check:
		return usage("-require-release: only with -check")
	case *root == "":
		return usage("-root: required")
	}
	if u, err := url.Parse(*baseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return usage("-base-url: want an http or https URL")
	}
	t := &tool{
		p:       newPaths(*root),
		baseURL: strings.TrimSuffix(*baseURL, "/"),
		client:  &http.Client{CheckRedirect: checkRedirect},
		stdout:  stdout,
		stderr:  stderr,
	}
	var err error
	switch {
	case *check:
		err = t.check(ctx, *requireRelease)
	case *fromDir != "":
		err = t.fromDir(*fromDir)
	default:
		h := strings.ToLower(*sha)
		switch {
		case *version == "":
			return usage("-version: required with -sha256")
		case *sha == "":
			return usage("-sha256: required with -version")
		case !versionRE.MatchString(*version):
			return usage("-version: want vMAJOR.MINOR.PATCH or vMAJOR.MINOR.PATCH-PRERELEASE")
		case !isHex256(h):
			return usage("-sha256: want 64 hex digits")
		}
		err = t.sync(ctx, *version, h)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

// releaseURL is the release tarball of version under the base URL.
func (t *tool) releaseURL(version string) string {
	return t.baseURL + "/" + version + "/open-streamer-console-" + version + "-site.tar.gz"
}

// sync downloads the release, checks it and installs it with its lock.
func (t *tool) sync(ctx context.Context, version, sha string) error {
	// The lock must exist: a wrong -root then fails before any download.
	if _, err := os.Stat(t.p.lock); err != nil {
		return fsError("install", subjLock, "read", err)
	}
	tmp, err := os.MkdirTemp("", "osconsolesync-")
	if err != nil {
		return fsError("download", subjTemp, "created", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	tarball := filepath.Join(tmp, "site.tar.gz")
	u := t.releaseURL(version)
	if err := t.download(ctx, u, tarball, sha, "-sha256"); err != nil {
		return err
	}
	if err := walkTarball(tarball, nil); err != nil {
		return err
	}
	tree, err := t.install(func(stage string) error { return extractTarball(tarball, stage) },
		func(tree string) console.Lock {
			return console.Lock{Version: version, URL: u, SHA256: sha, Tree: tree}
		})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(t.stdout, "osconsolesync: installed console %s (tree %s)\n", version, tree)
	return nil
}

// fromDir installs a console checkout's built site/ as version dev.
func (t *tool) fromDir(dir string) error {
	if _, err := os.Stat(t.p.lock); err != nil {
		return fsError("install", subjLock, "read", err)
	}
	src := filepath.Join(dir, "site")
	st, err := os.Stat(src)
	if err != nil {
		return fsError("-from-dir", "its site directory", "read", err)
	}
	if !st.IsDir() {
		return errorf("-from-dir", "its site directory is not a directory")
	}
	// The whole listing is checked before anything is written.
	if err := copySite(src, ""); err != nil {
		return err
	}
	tree, err := t.install(func(stage string) error { return copySite(src, stage) },
		func(tree string) console.Lock {
			return console.Lock{Version: "dev", URL: "-", SHA256: "-", Tree: tree}
		})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(t.stdout, "osconsolesync: installed the console from -from-dir as version dev (tree %s)\n", tree)
	return nil
}

// install fills a new directory beside site/, writes the lock that mk makes
// from its tree beside console.lock, then swaps both in with renames. Any
// failure leaves the previous site/ and lock as they were.
func (t *tool) install(fill func(stage string) error, mk func(tree string) console.Lock) (string, error) {
	// Dot names: neither embedded (go:embed names site and console.lock) nor
	// part of the tree if one is left behind by a kill.
	stage, err := os.MkdirTemp(t.p.console, ".site-new-")
	if err != nil {
		return "", fsError("install", subjSite, "written", err)
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := fill(stage); err != nil {
		return "", err
	}
	if err := setModes(stage); err != nil {
		return "", err
	}
	tree, err := treeOf(stage, "install")
	if err != nil {
		return "", err
	}
	lockTmp, err := writeTemp(t.p.console, ".console.lock-", mk(tree).Format())
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(lockTmp) }()

	old := stage + "-old"
	if err := os.Rename(t.p.site, old); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fsError("install", subjSite, "replaced", err)
		}
		old = ""
	}
	// restore puts the previous site back; false when it could not.
	restore := func() bool {
		return old == "" || os.Rename(old, t.p.site) == nil
	}
	oldName := "" // the leftover's base name, for a failed rollback's error
	if old != "" {
		oldName = filepath.Base(old)
	}
	if err := os.Rename(stage, t.p.site); err != nil {
		return "", rollbackError(fsError("install", subjSite, "replaced", err), restore(), true, oldName)
	}
	if err := os.Rename(lockTmp, t.p.lock); err != nil {
		// The new site goes back to stage, removed by the deferred RemoveAll.
		newOut := os.Rename(t.p.site, stage) == nil
		return "", rollbackError(fsError("install", subjLock, "written", err), newOut && restore(), newOut, oldName)
	}
	if old != "" {
		if err := os.RemoveAll(old); err != nil {
			// Installed; only the copy of the previous site is left over.
			_, _ = fmt.Fprintln(t.stderr, "osconsolesync: install: warning: the previous site directory could not be removed (a dot directory under internal/console)")
		}
	}
	return tree, nil
}

// rollbackError adds to err what a failed rollback left behind: restored
// is false when the previous site is not back in place, newOut false when
// the new site still sits in site/ (beside the previous lock). oldName is the
// base name of the dot directory holding the previous site ("" when there was
// none), named under -root, never as a host path.
func rollbackError(err error, restored, newOut bool, oldName string) error {
	if restored {
		return err
	}
	var where string
	switch {
	case !newOut:
		where = "site/ holds the new site with the previous lock"
	default:
		where = "site/ is missing"
	}
	if oldName == "" { // there was no previous site
		return fmt.Errorf("%w; the rollback failed: %s", err, where)
	}
	return fmt.Errorf("%w; the rollback failed: %s, and the previous site is left in internal/console/%s under -root", err, where, oldName)
}

// writeTemp writes b to a new 0644 file in dir and returns its name.
func writeTemp(dir, pattern string, b []byte) (string, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", fsError("install", subjLock, "written", err)
	}
	name := f.Name()
	_, werr := f.Write(b)
	cerr := f.Close()
	if err := errors.Join(werr, cerr, os.Chmod(name, 0o644)); err != nil {
		_ = os.Remove(name)
		return "", fsError("install", subjLock, "written", err)
	}
	return name, nil
}

// setModes makes every directory under dir 0755 and every file 0644, whatever
// the umask.
func setModes(dir string) error {
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if d.IsDir() {
			mode = 0o755
		}
		return os.Chmod(p, mode)
	})
	if err != nil {
		return fsError("install", subjSite, "written", err)
	}
	return nil
}

// check verifies site/ against the lock and, for a release, the lock against
// the release tarball.
func (t *tool) check(ctx context.Context, requireRelease bool) error {
	b, err := os.ReadFile(t.p.lock)
	if err != nil {
		return fsError("check", subjLock, "read", err)
	}
	l, err := console.ParseLock(b)
	if err != nil {
		// ParseLock names the line and the key, never a value.
		return errorf("check", "the lock file is not valid: %s", strings.TrimPrefix(err.Error(), "console: parse lock: "))
	}
	tree, err := treeOf(t.p.site, "check")
	if err != nil {
		return err
	}
	if tree != l.Tree {
		return errorf("check", "site/ does not match console.lock")
	}
	if l.Version == "none" || l.Version == "dev" {
		if requireRelease {
			return errorf("check", "the lock is not a release (version %s)", l.Version)
		}
		_, _ = fmt.Fprintf(t.stdout, "osconsolesync: check: site/ matches console.lock; version %s is not a release, so no tarball is checked\n", l.Version)
		return nil
	}
	switch {
	case !versionRE.MatchString(l.Version):
		return errorf("check", "the lock's version is not a release version")
	case requireRelease && !finalRE.MatchString(l.Version):
		return errorf("check", "the lock pins a prerelease, not a release")
	case l.SHA256 == "-":
		return errorf("check", "the lock's sha256 is not set")
	case l.URL != t.releaseURL(l.Version):
		return errorf("check", "the lock's url is not the release URL of its version")
	}
	tmp, err := os.MkdirTemp("", "osconsolesync-")
	if err != nil {
		return fsError("download", subjTemp, "created", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	tarball := filepath.Join(tmp, "site.tar.gz")
	if err := t.download(ctx, l.URL, tarball, l.SHA256, "the lock's sha256"); err != nil {
		return err
	}
	if err := walkTarball(tarball, nil); err != nil {
		return err
	}
	site := filepath.Join(tmp, "site")
	if err := os.Mkdir(site, 0o755); err != nil {
		return fsError("unpack", subjTemp, "written", err)
	}
	if err := extractTarballTo(tarball, site, "unpack", subjTemp); err != nil {
		return err
	}
	rtree, err := treeOf(site, "check")
	if err != nil {
		return err
	}
	if rtree != l.Tree {
		return errorf("check", "the release's tree does not match console.lock")
	}
	_, _ = fmt.Fprintf(t.stdout, "osconsolesync: check: site/ matches console.lock (version %s), and the release tarball matches both\n", l.Version)
	return nil
}

// download fetches u into dst and checks its sha256 against want; label
// names where want came from.
func (t *tool) download(ctx context.Context, u, dst, want, label string) error {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return errorf("download", "the release URL is not valid")
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return errorf("download", "%s", netClass(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return errorf("download", "HTTP %d", resp.StatusCode)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fsError("download", subjTemp, "written", err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	body := &readErr{r: io.LimitReader(resp.Body, maxDownload+1)}
	n, err := io.Copy(io.MultiWriter(f, h), body)
	if err != nil {
		if body.err != nil {
			return errorf("download", "%s", netClass(body.err))
		}
		return fsError("download", subjTemp, "written", err)
	}
	if n > maxDownload {
		return errorf("download", "the tarball is larger than %s", sizeText(maxDownload))
	}
	if err := f.Close(); err != nil {
		return fsError("download", subjTemp, "written", err)
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return errorf("download", "the tarball does not match %s", label)
	}
	return nil
}

// readErr remembers its reader's error, so a copy can tell a network failure
// from a disk one.
type readErr struct {
	r   io.Reader
	err error
}

func (r *readErr) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

// checkRedirect follows at most 10 redirects (GitHub sends release downloads
// to its object store) and never from HTTPS to plain HTTP.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errTooManyRedirects
	}
	if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return errInsecureRedirect
	}
	return nil
}

// netClass names the class of a network error, never its address or URL.
func netClass(err error) string {
	var (
		ne   net.Error
		dns  *net.DNSError
		cert *tls.CertificateVerificationError
		rec  tls.RecordHeaderError
	)
	switch {
	case errors.Is(err, errInsecureRedirect):
		return "a redirect left HTTPS"
	case errors.Is(err, errTooManyRedirects):
		return "too many redirects"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "the request timed out"
	case errors.Is(err, context.Canceled):
		return "the request was interrupted"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the connection was refused"
	case errors.Is(err, syscall.ECONNRESET):
		return "the connection was reset"
	case errors.As(err, &dns):
		return "the host name did not resolve"
	case errors.As(err, &cert):
		return "the server's certificate was not accepted"
	case errors.As(err, &rec):
		return "the TLS handshake failed"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "the connection closed early"
	default:
		return "the request failed"
	}
}

// walkTarball reads a gzip tar and checks every entry against the rules,
// calling fn (when not nil) for each one that passes: rel is the path under
// site/ ("" for site/ itself), r the file's content (nil for a directory).
// With fn nil it checks the whole listing and writes nothing.
func walkTarball(tarball string, fn func(rel string, dir bool, r io.Reader) error) error {
	f, err := os.Open(tarball)
	if err != nil {
		return fsError("unpack", "the downloaded tarball", "read", err)
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return errorf("unpack", "the tarball is not a valid gzip tar")
	}
	tr := tar.NewReader(zr)
	l := newListing()
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errorf("unpack", "the tarball is not a valid gzip tar")
		}
		rel, dir, rule := checkHeader(h)
		if rule == "" {
			rule = l.add(rel, dir, h.Size)
		}
		if rule != "" {
			return errorf("unpack", "%s", rule)
		}
		if fn != nil {
			var r io.Reader
			if !dir {
				r = tr
			}
			if err := fn(rel, dir, r); err != nil {
				return err
			}
		}
	}
	// Reading to the end checks the gzip trailer too. Past the tar's end
	// there is only padding, so a long tail is refused, not inflated.
	n, err := io.Copy(io.Discard, io.LimitReader(zr, maxTail))
	if err != nil {
		return errorf("unpack", "the tarball is not a valid gzip tar")
	}
	if n == maxTail {
		return errorf("unpack", "the tarball holds data past its end")
	}
	if !l.hasIndex() {
		return errorf("unpack", "the tarball holds no site/index.html")
	}
	return nil
}

// checkHeader applies the rules that one entry alone breaks. It returns the
// path under site/, whether the entry is a directory, and the broken rule
// (empty when none). Rules are named; the entry never is.
func checkHeader(h *tar.Header) (rel string, dir bool, rule string) {
	name := h.Name
	switch {
	case name == "":
		return "", false, "an entry has no name"
	case strings.ContainsAny(name, "\x00\n\r\\"):
		return "", false, "a name holds a NUL, a newline, a carriage return or a backslash"
	case strings.HasPrefix(name, "/"):
		return "", false, "an absolute path"
	}
	segs := strings.Split(strings.TrimSuffix(name, "/"), "/")
	for _, s := range segs {
		if s == ".." {
			return "", false, `a path climbs out with ".."`
		}
	}
	for _, s := range segs {
		if s == "" || s == "." {
			return "", false, "a path is not in canonical form"
		}
	}
	if segs[0] != "site" {
		return "", false, "an entry outside site/"
	}
	for _, s := range segs[1:] {
		if strings.HasPrefix(s, ".") {
			return "", false, `a dot path (a name that starts with ".")`
		}
	}
	rel = strings.Join(segs[1:], "/")
	switch h.Typeflag {
	case tar.TypeDir:
		return rel, true, ""
	case tar.TypeReg:
		if rel == "" {
			return "", false, "site/ is not a directory"
		}
		if strings.HasSuffix(name, "/") {
			return "", false, "a path is not in canonical form"
		}
		return rel, false, ""
	case tar.TypeSymlink:
		return "", false, "a symlink"
	case tar.TypeLink:
		return "", false, "a hard link"
	case tar.TypeChar, tar.TypeBlock:
		return "", false, "a device"
	case tar.TypeFifo:
		return "", false, "a FIFO"
	default:
		return "", false, "an entry that is neither a file nor a directory"
	}
}

// listing applies the rules that span entries: repeats, a file where a
// directory is, the entry count and the total size.
type listing struct {
	kinds    map[string]bool // rel → is a directory; parents are added implicitly
	explicit map[string]bool // rels named by an entry
	folded   caseNames
	entries  int
	total    int64
}

func newListing() *listing {
	return &listing{kinds: map[string]bool{"": true}, explicit: map[string]bool{}, folded: caseNames{}}
}

func (l *listing) add(rel string, dir bool, size int64) string {
	l.entries++
	if l.entries > maxEntries {
		return fmt.Sprintf("the tarball holds more than %d entries", maxEntries)
	}
	if !dir {
		l.total += size
		if size < 0 || l.total > maxUnpacked {
			return "the tarball unpacks to more than " + sizeText(maxUnpacked)
		}
	}
	if l.explicit[rel] {
		return "an entry is repeated"
	}
	if isDir, ok := l.kinds[rel]; ok && isDir != dir {
		return "a file and a directory share a name"
	}
	if rel != "" {
		segs := strings.Split(rel, "/")
		for i := 1; i < len(segs); i++ {
			parent := strings.Join(segs[:i], "/")
			if isDir, ok := l.kinds[parent]; ok && !isDir {
				return "a file and a directory share a name"
			}
			if !l.folded.add(parent) {
				return errCaseRule
			}
			l.kinds[parent] = true
		}
	}
	if !l.folded.add(rel) {
		return errCaseRule
	}
	l.kinds[rel] = dir
	l.explicit[rel] = true
	return ""
}

// errCaseRule is the rule a case-insensitive file system needs: there, one of
// the two files would be lost, and the tree would differ from the lock's.
const errCaseRule = "two names differ only in case"

// caseNames maps each path, case-folded, to its first spelling.
type caseNames map[string]string

// add records p and reports whether no other spelling of it was recorded.
func (c caseNames) add(p string) bool {
	k := strings.ToLower(p)
	if prev, ok := c[k]; ok {
		return prev == p
	}
	c[k] = p
	return true
}

func (l *listing) hasIndex() bool {
	isDir, ok := l.kinds["index.html"]
	return ok && !isDir
}

// extractTarball writes a checked tarball's site/ into stage.
func extractTarball(tarball, stage string) error {
	return extractTarballTo(tarball, stage, "install", subjSite)
}

func extractTarballTo(tarball, dst, op, subject string) error {
	return walkTarball(tarball, func(rel string, dir bool, r io.Reader) error {
		p := filepath.Join(dst, filepath.FromSlash(rel))
		if dir {
			if err := os.MkdirAll(p, 0o755); err != nil {
				return fsError(op, subject, "written", err)
			}
			return nil
		}
		if err := writeFile(p, r); err != nil {
			return fsError(op, subject, "written", err)
		}
		return nil
	})
}

// writeFile creates p (never over an existing file) with r's content.
func writeFile(p string, r io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, werr := io.Copy(f, r)
	return errors.Join(werr, f.Close())
}

// copySite copies src (a console checkout's site/) into dst, leaving out
// every dot path. With dst empty it only checks src. Symlinks and special
// files are refused, and the tarball's limits apply.
func copySite(src, dst string) error {
	const op, subject = "-from-dir", "its site directory"
	entries, total := 0, int64(0)
	hasIndex := false
	folded := caseNames{}
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fsError(op, subject, "read", err)
		}
		if p == src {
			return nil
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return fsError(op, subject, "read", err)
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.ContainsAny(filepath.ToSlash(rel), "\x00\n\r\\") {
			return errorf(op, "a name holds a NUL, a newline, a carriage return or a backslash")
		}
		entries++
		if entries > maxEntries {
			return errorf(op, "%s holds more than %d entries", subject, maxEntries)
		}
		if !folded.add(filepath.ToSlash(rel)) {
			return errorf(op, "%s", errCaseRule)
		}
		out := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			if dst != "" {
				if err := os.MkdirAll(out, 0o755); err != nil {
					return fsError("install", subjSite, "written", err)
				}
			}
			return nil
		case !d.Type().IsRegular():
			return errorf(op, "%s holds a symlink or a special file", subject)
		}
		info, err := d.Info()
		if err != nil {
			return fsError(op, subject, "read", err)
		}
		total += info.Size()
		if total > maxUnpacked {
			return errorf(op, "%s holds more than %s", subject, sizeText(maxUnpacked))
		}
		if rel == "index.html" {
			hasIndex = true
		}
		if dst == "" {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return fsError(op, subject, "read", err)
		}
		defer func() { _ = in.Close() }()
		r := &readErr{r: in}
		if err := writeFile(out, r); err != nil {
			if r.err != nil {
				return fsError(op, subject, "read", r.err)
			}
			return fsError("install", subjSite, "written", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !hasIndex {
		return errorf(op, "%s holds no index.html", subject)
	}
	return nil
}

// treeOf is the tree hash of a site directory. A dot path or an entry that
// is not a regular file or a directory fails it: neither belongs in site/.
func treeOf(dir, op string) (string, error) {
	fsys := os.DirFS(dir)
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fsError(op, subjSite, "read", err)
		}
		if p == "." {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			return errorf(op, "site/ holds a dot path")
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return errorf(op, "site/ holds an entry that is neither a regular file nor a directory")
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	tree, err := console.TreeHash(fsys)
	if err != nil {
		// A read failure carries the system's error number; a refusal of a
		// name (a newline, a carriage return or a backslash) does not.
		var errno syscall.Errno
		if errors.As(err, &errno) {
			return "", fsError(op, subjSite, "read", err)
		}
		return "", errorf(op, "site/ holds a name the tree hash refuses")
	}
	return tree, nil
}

// errorf is "osconsolesync: <op>: <message>". Callers never format a path or
// a tarball entry into it.
func errorf(op, format string, args ...any) error {
	return fmt.Errorf("osconsolesync: %s: %s", op, fmt.Sprintf(format, args...))
}

// fsError reports a file-system failure as its subject and what could not be
// done to it, plus the system's error number, never the path (I-12): an
// *fs.PathError or *os.LinkError carries the host path.
func fsError(op, subject, verb string, err error) error {
	msg := fmt.Sprintf("osconsolesync: %s: %s cannot be %s", op, subject, verb)
	var errno syscall.Errno
	if errors.As(err, &errno) {
		msg += " (" + errno.Error() + ")"
	}
	return errors.New(msg)
}

func isHex256(s string) bool {
	if len(s) != 2*sha256.Size {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// sizeText writes n bytes in the largest binary unit that divides it.
func sizeText(n int64) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", n>>10)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
