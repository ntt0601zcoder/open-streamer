// Command osdocs builds, generates and serves the documentation site (M6c,
// R-DC1): the Markdown pages of package docs, built by internal/docsite.
//
//	osdocs build [-mode pages|embedded] [-version V] -out DIR   write the site to DIR
//	osdocs gen [-root DIR]                                       write docs/reference/api.md
//	osdocs versions -root DIR [-pages-url URL]                   write the root of a GitHub Pages tree
//	osdocs serve [-listen ADDR] (-src DIR | -site DIR)           serve a site under /docs/
//
// build writes what docsite.Build makes of the sources embedded in the
// binary, with the API's OpenAPI document at reference/openapi.json, as the
// server does for /docs. DIR must be absent or empty. The mode is pages
// unless -mode says embedded. A pages build is one version's directory of
// the published site, labelled -version (dev when absent); a release tag
// with no release page fails it, so a tag cannot publish without its notes.
// An embedded build is the site as the server serves it, which names no
// version.
//
// gen writes the one generated page, docs/reference/api.md under -root,
// from the OpenAPI document. A test of package docs keeps the committed
// page equal to it.
//
// versions writes, into a directory holding one built site per version,
// index.html (the version list: the latest release when there is one, then
// the releases, newest first, then dev), 404.html (GitHub Pages answers the
// root's at any depth, so its links start at the path of -pages-url) and
// .nojekyll. The list is a page a reader stays on: the version menu's "All
// versions" links it, so it forwards nowhere.
//
// serve answers on -listen through docsite.Handler, so with the server's
// routes, headers and Content-Security-Policy, and prints one line with the
// address once it listens. With -src it builds the sources in DIR again for
// every request, so an edit shows on the next one; it reads DIR through
// docs.Filter, so only the site's own entries. With -site it serves a built
// directory as it is.
//
// Exit codes: 0, 1 for a failure, 2 for a call that is not understood. An
// error names a flag or a page, never a host path. Nothing the caller typed
// is written back: not a flag's value, not another argument, and not a flag
// the command does not have (the flag package would name it as typed, so
// its messages are dropped and the tool's own are printed). The exceptions
// are two values that cannot be a path: build prints the label of -version,
// which is letters, digits, "." and "-", and serve prints the address it
// bound.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/docs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/docsite"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/docsite/apiref"
)

const usageText = `usage: osdocs build [-mode pages|embedded] [-version V] -out DIR
       osdocs gen [-root DIR]
       osdocs versions -root DIR [-pages-url URL]
       osdocs serve [-listen ADDR] (-src DIR | -site DIR)

build writes the documentation site, built from the sources in the binary.
  -mode pages|embedded  pages (the default): one version's directory of the published site;
                        embedded: the site as the server serves it
  -version V            with -mode pages: the version's label (default dev), of letters,
                        digits, "." and "-"; a release tag needs its release page
  -out DIR              where to write the site: a directory that is absent or empty

gen writes docs/reference/api.md from the API's OpenAPI document.
  -root DIR             the repository's root (default ".")

versions writes index.html (the version list), 404.html and .nojekyll at the root of a
published tree.
  -root DIR             the directory that holds one built site per version, and dev and latest
  -pages-url URL        where the tree is published
                        (default https://ntt0601zcoder.github.io/open-streamer/)

serve serves a site at http://ADDR/docs/ with the server's headers, and prints the address.
  -listen ADDR          the address to listen on (default 127.0.0.1:8099)
  -src DIR              build the sources in DIR, the repository's docs directory, again for
                        every request
  -site DIR             serve the built site in DIR as it is
`

// The files of the site and of the repository that the tool names.
const (
	openAPIName = "reference/openapi.json"        // in a built site: the API's OpenAPI document
	apiPage     = "docs/reference/api.md"         // under gen's -root: the generated page
	siteIndex   = "index.html"                    // a built site's home page
	subjAPIPage = apiPage + " under -root"        // what gen's errors name instead of a path
	commands    = "build, gen, versions or serve" // for a usage error
)

// The names osdocs versions gives a meaning to, beside the release tags.
const (
	devDir    = "dev"    // the head of the branch
	latestDir = "latest" // a copy of the newest release
)

// The timeouts of serve.
const (
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 5 * time.Second
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// tool is one run's output.
type tool struct {
	stdout io.Writer
	stderr io.Writer
}

// run runs the command line args and returns the exit code. ctx ends serve.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	t := &tool{stdout: stdout, stderr: stderr}
	// No flag comes before the command; this set answers -h and refuses the rest.
	top := flags("osdocs")
	if err := top.Parse(args); err != nil {
		return t.flagError("", top, err)
	}
	args = top.Args()
	if len(args) == 0 {
		return t.usage("a command is required: " + commands)
	}
	switch args[0] {
	case "build":
		return t.build(args[1:])
	case "gen":
		return t.gen(args[1:])
	case "versions":
		return t.versions(args[1:])
	case "serve":
		return t.serve(ctx, args[1:])
	}
	// The argument is not written back: it may be a path.
	return t.usage("unknown command: want " + commands)
}

// flags returns an empty flag set that writes nothing itself. The flag
// package reports a flag it refuses as the caller typed it ("-/a/path",
// "-=/a/path"), so its messages and its usage are dropped; flagError
// answers instead.
func flags(name string) *flag.FlagSet {
	fset := flag.NewFlagSet(name, flag.ContinueOnError)
	fset.SetOutput(io.Discard)
	fset.Usage = func() {}
	return fset
}

// needsValue starts the flag package's error for a flag given without its
// value; the flag's name follows.
const needsValue = "flag needs an argument: -"

// flagError answers after fset refused the arguments of command ("" before
// any command) with err, and returns the exit code. A call for help gets
// the usage text and 0. Anything else is a usage error in the tool's own
// words: it names the flag that lacks its value when that is one of fset's
// own, and nothing of what was typed otherwise.
func (t *tool) flagError(command string, fset *flag.FlagSet, err error) int {
	if errors.Is(err, flag.ErrHelp) {
		_, _ = io.WriteString(t.stderr, usageText)
		return 0
	}
	if command == "" {
		return t.usage("the command comes before its flags: " + commands)
	}
	if name, ok := strings.CutPrefix(err.Error(), needsValue); ok && fset.Lookup(name) != nil {
		return t.usage(command + ": -" + name + ": needs a value")
	}
	return t.usage(command + ": a flag is not understood (osdocs -h lists the flags)")
}

// parse reads a command's arguments into fset. It returns false, with the
// exit code, when the command must not run: help was asked for, a flag was
// refused, or an argument is left over.
func (t *tool) parse(command string, fset *flag.FlagSet, args []string) (code int, ok bool) {
	if err := fset.Parse(args); err != nil {
		return t.flagError(command, fset, err), false
	}
	if fset.NArg() > 0 {
		return t.usage(command + ": unexpected argument"), false
	}
	return 0, true
}

// usage reports a call that is not understood and returns its exit code.
func (t *tool) usage(msg string) int {
	_, _ = fmt.Fprintf(t.stderr, "osdocs: usage: %s\n", msg)
	return 2
}

// fail reports a failure and returns its exit code.
func (t *tool) fail(err error) int {
	_, _ = fmt.Fprintln(t.stderr, err)
	return 1
}

// fsError reports a failure of the file system or the network as its
// subject, a flag or a file under one, and what could not be done to it,
// plus the system's error text, never the path: an *fs.PathError carries
// the path the tool was given.
func fsError(command, subject, verb string, err error) error {
	msg := fmt.Sprintf("osdocs: %s: %s cannot be %s", command, subject, verb)
	var errno syscall.Errno
	if errors.As(err, &errno) {
		msg += " (" + errno.Error() + ")"
	}
	return errors.New(msg)
}

// buildSite builds the sources src as the server does for /docs: with the
// API's OpenAPI document beside the API reference. An error is docsite's,
// which names a page of src and a line.
func buildSite(src fs.FS, mode docsite.Mode, version string) (*docsite.Site, error) {
	return docsite.Build(src, docsite.Options{
		Mode:    mode,
		Version: version,
		Extra:   map[string][]byte{openAPIName: api.OpenAPIDocument()},
	})
}

// labelRE is a version's label: dev, a release tag or another plain word.
// build prints the label and the pages show it, so it is held to what
// cannot be a path.
var labelRE = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.-]{0,63}$`)

// build is "osdocs build": the embedded sources, built and written to -out.
func (t *tool) build(args []string) int {
	const command = "build"
	fset := flags("osdocs " + command)
	modeFlag := fset.String("mode", string(docsite.ModePages), "")
	version := fset.String("version", devDir, "")
	out := fset.String("out", "", "")
	if code, ok := t.parse(command, fset, args); !ok {
		return code
	}
	versionSet := false
	fset.Visit(func(f *flag.Flag) { versionSet = versionSet || f.Name == "version" })
	mode := docsite.Mode(*modeFlag)
	switch {
	case mode != docsite.ModePages && mode != docsite.ModeEmbedded:
		return t.usage(command + ": -mode: want pages or embedded")
	case mode == docsite.ModeEmbedded && versionSet:
		return t.usage(command + ": -version: only with -mode pages (the embedded site names no version)")
	case !labelRE.MatchString(*version):
		return t.usage(command + `: -version: want dev, a release tag or another label of letters, digits, "." and "-"`)
	case *out == "":
		return t.usage(command + ": -out: required")
	}
	// -out is checked before the build and written after it, so a refused
	// call and a failed build leave the disk as it was.
	switch entries, err := os.ReadDir(*out); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return t.fail(fsError(command, "-out", "read", err))
	case len(entries) > 0:
		return t.fail(errors.New("osdocs: build: -out is not empty: name a directory that is absent or empty"))
	}
	// The embedded site names no version, and docsite.Build reads none for it.
	what, label := "the embedded site", ""
	if mode == docsite.ModePages {
		what, label = "the pages site, version "+*version, *version
	}
	site, err := buildSite(docs.Source(), mode, label)
	if err != nil {
		return t.fail(fmt.Errorf("osdocs: build: %w", err))
	}
	files, err := writeSite(*out, site)
	if err != nil {
		return t.fail(err)
	}
	_, _ = fmt.Fprintf(t.stdout, "osdocs: built %s: %d files\n", what, files)
	return 0
}

// writeSite writes every directory and file of site under out, which it
// creates when absent, and returns the number of files. Every write goes
// through an os.Root of out. A write that fails leaves what was written
// before it: the next build refuses the directory until it is emptied.
func writeSite(out string, site fs.FS) (files int, err error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return 0, fsError("build", "-out", "created", err)
	}
	root, err := os.OpenRoot(out)
	if err != nil {
		return 0, fsError("build", "-out", "read", err)
	}
	defer func() { _ = root.Close() }()
	err = fs.WalkDir(site, ".", func(name string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case name == ".":
			return nil
		case d.IsDir():
			return root.Mkdir(name, 0o755)
		}
		data, err := fs.ReadFile(site, name)
		if err != nil {
			return err
		}
		files++
		return root.WriteFile(name, data, 0o644)
	})
	if err != nil {
		return 0, fsError("build", "-out", "written", err)
	}
	return files, nil
}

// gen is "osdocs gen": the API reference page, written under -root.
func (t *tool) gen(args []string) int {
	const command = "gen"
	fset := flags("osdocs " + command)
	rootDir := fset.String("root", ".", "")
	if code, ok := t.parse(command, fset, args); !ok {
		return code
	}
	if *rootDir == "" {
		return t.usage(command + ": -root: must not be empty")
	}
	page, err := apiref.Markdown(api.OpenAPIDocument())
	if err != nil {
		return t.fail(fmt.Errorf("osdocs: gen: %w", err))
	}
	root, err := os.OpenRoot(*rootDir)
	if err != nil {
		return t.fail(fsError(command, "-root", "read", err))
	}
	defer func() { _ = root.Close() }()
	if err := root.WriteFile(apiPage, page, 0o644); err != nil {
		return t.fail(fsError(command, subjAPIPage, "written", err))
	}
	_, _ = fmt.Fprintf(t.stdout, "osdocs: wrote %s\n", apiPage)
	return 0
}

// published is what a published tree holds: the directories that
// "osdocs versions" lists.
type published struct {
	Releases []string // the release tags, newest first
	Dev      bool     // dev/, the head of the branch
	Latest   bool     // latest/, a copy of the newest release
}

// versionsView is what the root's two pages show.
type versionsView struct {
	published
	CSP  string // docsite.MetaCSP: the pages load and run nothing
	Base string // the path of -pages-url, with its closing slash
}

// Docs is where the 404 page sends a reader for the documentation: the
// latest release, or else the development docs, or "" when the tree has
// neither.
func (v versionsView) Docs() string {
	switch {
	case v.Latest:
		return v.Base + latestDir + "/"
	case v.Dev:
		return v.Base + devDir + "/"
	}
	return ""
}

// versionsIndex is the root's index.html, the version list: every version,
// as links relative to the root, the latest release first when the tree has
// one. It is the page that the version menu and the development banner of
// every published version link as "All versions", so it never forwards: a
// refresh to latest/ would leave no way to read the list.
var versionsIndex = template.Must(template.New("index").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="{{.CSP}}">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>All versions: Open Streamer documentation</title>
<meta name="description" content="Every published version of the Open Streamer documentation.">
</head>
<body>
<main>
<h1>Open Streamer documentation</h1>
{{if .Latest}}<p><a href="latest/">The latest release</a></p>
{{end}}<h2>All versions</h2>
<ul>
{{range .Releases}}<li><a href="{{.}}/">{{.}}</a></li>
{{end}}{{if .Dev}}<li><a href="dev/">dev</a>, the unreleased development docs</li>
{{end}}</ul>
</main>
</body>
</html>
`))

// versionsNotFound is the root's 404.html. GitHub Pages answers it for a
// missing page at any depth, so its links start at the site's path.
var versionsNotFound = template.Must(template.New("404").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="{{.CSP}}">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Page not found: Open Streamer documentation</title>
</head>
<body>
<main>
<h1>Page not found</h1>
<p>This address is not a page of the Open Streamer documentation.</p>
<ul>
{{with .Docs}}<li><a href="{{.}}">{{if $.Latest}}The latest release{{else}}The development docs{{end}}</a></li>
{{end}}<li><a href="{{.Base}}">All versions</a></li>
</ul>
</main>
</body>
</html>
`))

// plainPathRE is a URL path of plain segments, which needs no escaping
// anywhere: the path of -pages-url goes into the 404 page's links.
var plainPathRE = regexp.MustCompile(`^(/[A-Za-z0-9][A-Za-z0-9._~-]*)*/?$`)

// pagesPath returns the path of the published site's address, with a
// closing slash: "/open-streamer/" for the default. It is false when
// address is not an https address of a host and a plain path, with no
// user, query or fragment: what the refusal of -pages-url says.
func pagesPath(address string) (string, bool) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(address, "#") ||
		!plainPathRE.MatchString(u.EscapedPath()) {
		return "", false
	}
	return strings.TrimSuffix(u.EscapedPath(), "/") + "/", true
}

// versions is "osdocs versions": the root pages of a published tree.
func (t *tool) versions(args []string) int {
	const command = "versions"
	fset := flags("osdocs " + command)
	rootDir := fset.String("root", "", "")
	pagesURL := fset.String("pages-url", docsite.DefaultPagesURL, "")
	if code, ok := t.parse(command, fset, args); !ok {
		return code
	}
	if *rootDir == "" {
		return t.usage(command + ": -root: required")
	}
	base, ok := pagesPath(*pagesURL)
	if !ok {
		return t.usage(command + ": -pages-url: want an https address of a host and a plain path, with no user, query or fragment")
	}
	root, err := os.OpenRoot(*rootDir)
	if err != nil {
		return t.fail(fsError(command, "-root", "read", err))
	}
	defer func() { _ = root.Close() }()
	found, err := readPublished(root)
	if err != nil {
		return t.fail(err)
	}
	view := versionsView{published: found, CSP: docsite.MetaCSP, Base: base}
	for _, f := range []struct {
		name string
		page *template.Template
	}{{siteIndex, versionsIndex}, {"404.html", versionsNotFound}, {".nojekyll", nil}} {
		// .nojekyll is empty: it only tells GitHub Pages to publish the tree as it is.
		var b bytes.Buffer
		if f.page != nil {
			if err := f.page.Execute(&b, view); err != nil {
				return t.fail(fmt.Errorf("osdocs: versions: %s: %w", f.name, err))
			}
		}
		if err := root.WriteFile(f.name, b.Bytes(), 0o644); err != nil {
			return t.fail(fsError(command, "-root", "written", err))
		}
	}
	count := strconv.Itoa(len(found.Releases)) + " releases"
	if len(found.Releases) == 1 {
		count = "1 release"
	}
	if found.Dev {
		count += " and " + devDir
	}
	_, _ = fmt.Fprintf(t.stdout, "osdocs: wrote %s, 404.html and .nojekyll: %s\n", siteIndex, count)
	return 0
}

// readPublished finds the versions of the tree root: the entries named
// after a release tag, dev and latest. Each must hold an index.html, or the
// page would link nowhere; an error names the entry, which is one of those
// names. A tree with neither a release nor dev is refused.
func readPublished(root *os.Root) (published, error) {
	const command = "versions"
	var found published
	dir, err := root.Open(".")
	if err != nil {
		return found, fsError(command, "-root", "read", err)
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return found, fsError(command, "-root", "read", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
		found.Dev = found.Dev || e.Name() == devDir
		found.Latest = found.Latest || e.Name() == latestDir
	}
	found.Releases = docsite.Releases(names)
	listed := append([]string(nil), found.Releases...)
	if found.Dev {
		listed = append(listed, devDir)
	}
	if len(listed) == 0 {
		return found, errors.New("osdocs: versions: -root holds no version: no directory named dev or after a release tag")
	}
	if found.Latest {
		listed = append(listed, latestDir)
	}
	for _, name := range listed {
		if st, err := root.Stat(name + "/" + siteIndex); err != nil || !st.Mode().IsRegular() {
			return found, fmt.Errorf("osdocs: versions: %s under -root holds no %s", name, siteIndex)
		}
	}
	return found, nil
}

// serve is "osdocs serve": a site under docsite.EmbeddedRoot, until ctx
// ends.
func (t *tool) serve(ctx context.Context, args []string) int {
	const command = "serve"
	fset := flags("osdocs " + command)
	listen := fset.String("listen", "127.0.0.1:8099", "")
	src := fset.String("src", "", "")
	site := fset.String("site", "", "")
	if code, ok := t.parse(command, fset, args); !ok {
		return code
	}
	switch {
	case (*src == "") == (*site == ""):
		return t.usage(command + ": choose one of -src and -site")
	case *listen == "":
		return t.usage(command + ": -listen: must not be empty")
	}
	var handler http.Handler
	if *src != "" {
		if err := checkDir(command, "-src", *src); err != nil {
			return t.fail(err)
		}
		handler = t.rebuilding(docs.Filter(os.DirFS(*src)))
	} else {
		if err := checkDir(command, "-site", *site); err != nil {
			return t.fail(err)
		}
		built := os.DirFS(*site)
		if st, err := fs.Stat(built, siteIndex); err != nil || !st.Mode().IsRegular() {
			return t.fail(errors.New("osdocs: serve: -site holds no " + siteIndex + ": build the site with osdocs build first"))
		}
		handler = docsite.Handler(func() (fs.FS, error) { return built, nil })
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", *listen)
	if err != nil {
		return t.fail(fsError(command, "-listen", "bound", err))
	}
	// The server's own log is dropped: it would write a panic's stack, which
	// holds the paths of the build. A build that panics is reported by
	// rebuilding, without the stack.
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout, ErrorLog: log.New(io.Discard, "", 0)}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }() // ends at Shutdown or Close, below
	_, _ = fmt.Fprintf(t.stdout, "osdocs: serving http://%s%s\n", browsable(ln.Addr()), docsite.EmbeddedRoot)
	select {
	case err := <-served:
		return t.fail(fsError(command, "-listen", "served", err))
	case <-ctx.Done():
	}
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(stop); err != nil {
		_ = srv.Close() // a request outlived the timeout
	}
	<-served
	return 0
}

// checkDir reports why the directory a flag names cannot be served: it is
// missing, unreadable or not a directory.
func checkDir(command, flagName, dir string) error {
	st, err := os.Stat(dir)
	if err != nil {
		return fsError(command, flagName, "read", err)
	}
	if !st.IsDir() {
		return fmt.Errorf("osdocs: %s: %s is not a directory", command, flagName)
	}
	return nil
}

// rebuilding serves src, the sources of the site, built again for every
// request: each request gets a docsite.Handler of its own, whose one build
// is that request's, on its goroutine. A build that fails is answered by
// the handler (503), which shows nothing of the error, so the reason is
// written to stderr here, one line a failure: it is docsite's, a page and a
// line. A build that panics is a failed build too, with a line that holds
// no stack: left to net/http, it would drop the connection and, the
// server's log being dropped, say nothing.
func (t *tool) rebuilding(src fs.FS) http.Handler {
	var mu sync.Mutex // requests are concurrent and stderr is one writer
	report := func(reason string) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = fmt.Fprintf(t.stderr, "osdocs: serve: %s\n", reason)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		docsite.Handler(func() (site fs.FS, err error) {
			defer func() {
				if v := recover(); v != nil {
					report("the build panicked: " + panicText(v))
					site, err = nil, errBuildPanicked
				}
			}()
			built, err := buildSite(src, docsite.ModeEmbedded, "")
			if err != nil {
				report(err.Error())
				return nil, err
			}
			return built, nil
		}).ServeHTTP(w, r)
	})
}

// errBuildPanicked fails a build that panicked; the handler shows no error.
var errBuildPanicked = errors.New("osdocs: serve: the build panicked")

// panicText is what a panic's value says without a host path: the message
// of a runtime error (a nil pointer, an index out of range), which holds
// none, and only the type of any other value, which may be an error or a
// text that carries one.
func panicText(v any) string {
	if e, ok := v.(runtime.Error); ok {
		return e.Error()
	}
	return fmt.Sprintf("a value of type %T", v)
}

// browsable is the listener's address as a browser opens it: an address of
// every interface ("0.0.0.0", "::") is written as localhost.
func browsable(addr net.Addr) string {
	if tcp, ok := addr.(*net.TCPAddr); ok && (len(tcp.IP) == 0 || tcp.IP.IsUnspecified()) {
		return net.JoinHostPort("localhost", strconv.Itoa(tcp.Port))
	}
	return addr.String()
}
