package main

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
)

// The names notices gives in its output, beside those of the licence files.
const (
	goFolder       = "go"                      // the Go toolchain's folder
	modulesFile    = "MODULES"                 // the list of what is linked
	fromSourceFile = "LICENSE-from-source.txt" // licences that only a source file states
)

var (
	// noticeRE is the name, in upper case, of a file that goes with a binary:
	// a licence, or what a licence asks to pass on.
	noticeRE = regexp.MustCompile(`^(LICEN[CS]E|UNLICENSE|COPYING|COPYRIGHT|NOTICE|PATENTS)`)
	// licenceRE is the name, in upper case, of a file that is a licence.
	licenceRE = regexp.MustCompile(`^(LICEN[CS]E|UNLICENSE|COPYING)`)
	// grantRE is text that only a whole licence has. "Governed by the licence
	// in the LICENSE file" is none.
	grantRE = regexp.MustCompile(`(?i)redistribution\s+and\s+use|permission\s+is\s+hereby\s+granted|permission\s+to\s+use,\s+copy`)
)

// linked is what a Go program was built from.
type linked struct {
	program string   // the import path of its main package
	version string   // Go's version
	env     []string // the target: GOOS, GOARCH and their like, CGO_ENABLED
	tags    string   // the build tags, comma-joined
	modules []string // the modules, "path version", sorted
}

// listedPackage is what notices reads of a package that go list prints.
type listedPackage struct {
	ImportPath string
	Dir        string
	Root       string
	Standard   bool
	GoFiles    []string
	CgoFiles   []string
	Module     *listedModule
}

type listedModule struct {
	Path, Version, Dir string
	Main               bool
	Replace            *listedModule
}

// notices writes into the new directory out the licence texts of the Go code
// linked into the programs: those of every module but the main one, and Go's
// own. What is linked comes from the build information inside each program,
// and the texts from the module cache and the toolchain that built it. An
// error names a program by its place on the command line.
func notices(ctx context.Context, goCmd goCommand, out string, programs []string, stdout io.Writer) error {
	sum := collected{files: map[string][]byte{}, modules: map[string]bool{}}
	for i, name := range programs {
		l, err := readLinked(name)
		if err != nil {
			return fmt.Errorf("osci: notices: program %d: %w", i+1, err)
		}
		if err := sum.collect(ctx, goCmd, l); err != nil {
			return fmt.Errorf("osci: notices: program %d: %w", i+1, err)
		}
	}
	if err := sum.write(out); err != nil {
		return fmt.Errorf("osci: notices: the output cannot be written: %w", pathless(err))
	}
	_, _ = fmt.Fprintf(stdout, "osci: the notices of Go and of %d modules\n", len(sum.modules)-1)
	return nil
}

// readLinked reads the build information of a Go program for any platform.
func readLinked(name string) (linked, error) {
	bi, err := buildinfo.ReadFile(name)
	if err != nil {
		// debug/xcoff cannot open the program of an AIX release: go build
		// -ldflags -s leaves it no symbol table.
		data, err := os.ReadFile(name) //nolint:gosec // the caller names its own programs
		if err != nil {
			return linked{}, pathless(err)
		}
		if bi = scanBuildInfo(data); bi == nil {
			return linked{}, errors.New("it has no Go build information")
		}
	}
	return linkedOf(bi)
}

// scanBuildInfo finds the build information in a program of any format, or
// returns nil. The linker writes it, as debug/buildinfo describes, as a
// 32-byte header that starts with the magic, then Go's version and the module
// information, each after its length as a varint. The latter stands between
// two marks of 16 bytes.
func scanBuildInfo(data []byte) *debug.BuildInfo {
	const header, mark = 32, 16
	text := func(b []byte) (s, rest []byte) {
		n, size := binary.Uvarint(b)
		if size <= 0 || n > uint64(len(b)-size) {
			return nil, nil
		}
		end := size + int(n) //nolint:gosec // at most len(b)
		return b[size:end], b[end:]
	}
	for magic := []byte("\xff Go buildinf:"); ; data = data[len(magic):] {
		i := bytes.Index(data, magic)
		if i < 0 {
			return nil
		}
		data = data[i:]
		if len(data) < header {
			return nil
		}
		version, rest := text(data[header:])
		mod, _ := text(rest)
		if len(version) == 0 || len(mod) <= 2*mark {
			continue // the magic of a program that reads build information
		}
		bi, err := debug.ParseBuildInfo(string(mod[mark : len(mod)-mark]))
		if err == nil && bi.Path != "" {
			bi.GoVersion = string(version)
			return bi
		}
	}
}

func linkedOf(bi *debug.BuildInfo) (linked, error) {
	// A version may be followed by the experiments it was built with.
	version, _, _ := strings.Cut(bi.GoVersion, " ")
	l := linked{program: bi.Path, version: version}
	if !importPathRE.MatchString(l.program) {
		return linked{}, errors.New("its build information names no package")
	}
	for _, s := range bi.Settings {
		switch {
		case s.Key == "-tags":
			l.tags = s.Value
		case s.Key == "CGO_ENABLED", strings.HasPrefix(s.Key, "GO"):
			l.env = append(l.env, s.Key+"="+s.Value)
		}
	}
	for _, m := range bi.Deps {
		l.modules = append(l.modules, m.Path+" "+m.Version)
	}
	slices.Sort(l.modules)
	return l, nil
}

// collected is the notices of one or more programs.
type collected struct {
	files   map[string][]byte // by slash-separated path in the output
	modules map[string]bool   // the lines of modulesFile
}

// collect adds the notices of l. The packages are go list's for l's target:
// those that were compiled, so that a licence of one folder of a module goes
// along when that folder is linked. Each package needs a licence, in its
// folder or in one above it in its module, or in a comment of its source.
func (c *collected) collect(ctx context.Context, goCmd goCommand, l linked) error {
	pkgs, err := listLinked(ctx, goCmd, l)
	if err != nil {
		return err
	}
	modules, err := c.add(pkgs, l.version)
	if err != nil {
		return err
	}
	if !slices.Equal(modules, l.modules) {
		return errors.New("its modules are not those of this checkout's go.mod: build it again")
	}
	return nil
}

// add adds the notices of pkgs, linked by the Go of that version, and returns
// their modules, "path version", sorted.
func (c *collected) add(pkgs []listedPackage, version string) ([]string, error) {
	var modules []string
	for _, p := range pkgs {
		folder, root := goFolder, p.Root
		switch {
		case p.Standard:
			c.modules["go "+version] = true
		case p.Module == nil:
			return nil, fmt.Errorf("the package %s is in no module", p.ImportPath)
		case p.Module.Main:
			continue // its licence is the archive's own
		default:
			folder, root = p.Module.Path, p.Module.Dir
			modules = append(modules, p.Module.Path+" "+p.Module.Version)
			c.modules[moduleLine(p.Module)] = true
		}
		if err := c.addPackage(p, folder, root); err != nil {
			return nil, err
		}
	}
	slices.Sort(modules)
	return slices.Compact(modules), nil
}

func moduleLine(m *listedModule) string {
	line := m.Path + " " + m.Version
	if m.Replace != nil {
		line += " (a modified copy)"
	}
	return line
}

// listLinked lists the packages linked into l, with the Go that built it.
func listLinked(ctx context.Context, goCmd goCommand, l linked) ([]listedPackage, error) {
	var out bytes.Buffer
	if err := goCmd(ctx, &out, l.env, "env", "GOVERSION"); err != nil {
		return nil, fmt.Errorf("go env: %w", err)
	}
	version, _, _ := strings.Cut(strings.TrimSpace(out.String()), " ")
	if version != l.version {
		return nil, fmt.Errorf("it was built with %s, and go is %s: set GOTOOLCHAIN=%[1]s", l.version, version)
	}
	args := []string{"list", "-deps", "-json=ImportPath,Dir,Root,Standard,GoFiles,CgoFiles,Module"}
	if l.tags != "" {
		args = append(args, "-tags="+l.tags)
	}
	out.Reset()
	if err := goCmd(ctx, &out, l.env, append(args, l.program)...); err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	var pkgs []listedPackage
	for dec := json.NewDecoder(&out); ; {
		var p listedPackage
		err := dec.Decode(&p)
		if errors.Is(err, io.EOF) {
			return pkgs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("go list: %w", err)
		}
		pkgs = append(pkgs, p)
	}
}

// addPackage adds the notices of p, a package of the module or toolchain at
// root, below folder.
func (c *collected) addPackage(p listedPackage, folder, root string) error {
	rel, err := filepath.Rel(root, p.Dir)
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("the package %s is outside its module", p.ImportPath)
	}
	licensed := false
	for dir := filepath.ToSlash(rel); ; dir = path.Dir(dir) {
		found, err := c.addFolder(root, folder, dir)
		if err != nil {
			return fmt.Errorf("the licence of %s: %w", p.ImportPath, err)
		}
		licensed = licensed || found
		if dir == "." {
			break
		}
	}
	if licensed {
		return nil
	}
	text, err := sourceLicence(p)
	if err != nil {
		return fmt.Errorf("the licence of %s: %w", p.ImportPath, err)
	}
	if text == "" {
		return fmt.Errorf("the package %s has no licence", p.ImportPath)
	}
	c.files[path.Join(folder, filepath.ToSlash(rel), fromSourceFile)] = []byte(text)
	return nil
}

// addFolder adds the notices in the folder dir of root, and reports whether
// one of them is a licence.
func (c *collected) addFolder(root, folder, dir string) (bool, error) {
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
	if err != nil {
		return false, pathless(err)
	}
	licensed := false
	for _, e := range entries {
		name := strings.ToUpper(e.Name())
		if !e.Type().IsRegular() || strings.HasSuffix(name, ".GO") || !noticeRE.MatchString(name) {
			continue
		}
		text, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(dir), e.Name())) //nolint:gosec // a file of a linked module
		if err != nil {
			return false, pathless(err)
		}
		if len(bytes.TrimSpace(text)) == 0 {
			return false, fmt.Errorf("%s is empty", e.Name())
		}
		c.files[path.Join(folder, dir, e.Name())] = text
		licensed = licensed || licenceRE.MatchString(name)
	}
	return licensed, nil
}

// sourceLicence returns the licences that the comments before the package
// clauses of p's files hold, each under its file's name, or "".
func sourceLicence(p listedPackage) (string, error) {
	var text strings.Builder
	for _, name := range slices.Concat(p.GoFiles, p.CgoFiles) {
		src, err := os.ReadFile(filepath.Join(p.Dir, name)) //nolint:gosec // a file of a linked module
		if err != nil {
			return "", pathless(err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.PackageClauseOnly|parser.ParseComments)
		if err != nil {
			return "", err
		}
		for _, g := range f.Comments {
			if t := g.Text(); g.Pos() < f.Package && grantRE.MatchString(t) {
				_, _ = fmt.Fprintf(&text, "From %s/%s:\n\n%s\n", p.ImportPath, name, t)
			}
		}
	}
	return text.String(), nil
}

// write makes the directory out, which must not exist, with the files and
// the list of the modules.
func (c *collected) write(out string) error {
	if err := os.Mkdir(out, 0o750); err != nil {
		return err
	}
	lines := make([]string, 0, len(c.modules))
	for m := range c.modules {
		lines = append(lines, m+"\n")
	}
	slices.Sort(lines)
	if err := os.WriteFile(filepath.Join(out, modulesFile), []byte(strings.Join(lines, "")), 0o600); err != nil {
		return err
	}
	for name, text := range c.files {
		file := filepath.Join(out, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
			return err
		}
		if err := os.WriteFile(file, text, 0o600); err != nil {
			return err
		}
	}
	return nil
}
