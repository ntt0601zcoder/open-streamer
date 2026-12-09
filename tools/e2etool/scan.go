package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/scanner"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Tok is one token of a unit as the audit compares it.
type Tok struct {
	Tok token.Token
	Lit string
}

// UnitTokens scans src[start:end] without comments and without the
// semicolons the scanner inserts at line ends. With m, identifiers are
// renamed by m.Ident and, inside string literals, whole-word old Test and
// Benchmark names by m.Tests.
func UnitTokens(src []byte, start, end int, m *Map) []Tok {
	var ren map[string]string
	var tests *wordReplacer
	if m != nil {
		ren = m.renames()
		tests = newWordReplacer(m.testRenames())
	}
	fset := token.NewFileSet()
	b := src[start:end]
	f := fset.AddFile("", -1, len(b))
	var s scanner.Scanner
	s.Init(f, b, nil, 0)
	var out []Tok
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			return out
		}
		if tok == token.SEMICOLON && lit == "\n" {
			continue
		}
		switch {
		case tok == token.IDENT && ren != nil:
			if n, ok := ren[lit]; ok {
				lit = n
			}
		case tok == token.STRING && tests != nil:
			lit = tests.replace(lit)
		case lit == "":
			lit = tok.String()
		}
		out = append(out, Tok{tok, lit})
	}
}

// wordReplacer replaces whole words (ASCII word boundaries) by a table.
type wordReplacer struct {
	re  *regexp.Regexp
	tab map[string]string
}

func newWordReplacer(tab map[string]string) *wordReplacer {
	if len(tab) == 0 {
		return &wordReplacer{}
	}
	keys := make([]string, 0, len(tab))
	for k := range tab {
		keys = append(keys, regexp.QuoteMeta(k))
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	return &wordReplacer{re: regexp.MustCompile(`\b(?:` + strings.Join(keys, "|") + `)\b`), tab: tab}
}

func (w *wordReplacer) replace(s string) string {
	if w.re == nil {
		return s
	}
	return w.re.ReplaceAllStringFunc(s, func(k string) string { return w.tab[k] })
}

// Unit is one top-level declaration of the package: a func, a method, a
// type spec, or one name of a const or var spec.
type Unit struct {
	File string // base name of its file
	Name string // "f", or "Recv.f" for a method
	Bare string // the declared name (a method's own name)
	Kind string // func, method, type, const, var

	Chunk *Chunk
	Spec  ast.Spec // nil for a func

	// CodeStart and CodeEnd delimit the tokens the audit compares: a func
	// from "func" to its closing brace, a spec without its doc. Keyword
	// is the decl's keyword for a spec (prepended to its tokens).
	CodeStart, CodeEnd int
	Keyword            token.Token

	// Pairs are the import names the unit uses, each with the path its
	// file binds the name to.
	Pairs map[string]string
}

// Chunk is a top-level declaration (imports aside) with its text range.
// CarryStart includes the free comments that precede it, Start is its
// doc (or first token) line, End the end of its last line, and TailEnd
// runs to the end of the file for the last chunk (trailing free comments).
type Chunk struct {
	Decl                            ast.Decl
	Units                           []*Unit
	CarryStart, Start, End, TailEnd int
}

// SrcFile is one parsed Go file of the package.
type SrcFile struct {
	Name    string
	Src     []byte
	Fset    *token.FileSet
	AST     *ast.File
	Build   string // the //go:build line, "" if none
	Builds  string // which of the platforms of buildMatches include the file
	Imports []ImportSpec
	Chunks  []*Chunk

	PreEnd, ImportEnd int // the preamble ends at PreEnd; imports run to ImportEnd
}

// ImportSpec is one import of a file. Name is the name the file uses
// (explicit or the package's own); Explicit is set when the spec names it.
type ImportSpec struct {
	Name, Path string
	Explicit   bool
}

// Pkg is the package of one directory.
type Pkg struct {
	Dir   string
	Files map[string]*SrcFile
	Names []string // file names, sorted
}

// loadPkg parses every .go file of dir.
func loadPkg(dir string) (*Pkg, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read the package: %w", pathless(err))
	}
	p := &Pkg{Dir: dir, Files: map[string]*SrcFile{}}
	srcs := map[string][]byte{}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", e.Name(), pathless(err))
		}
		srcs[e.Name()] = b
		p.Names = append(p.Names, e.Name())
	}
	sort.Strings(p.Names)
	var paths []string
	asts := map[string]*ast.File{}
	fsets := map[string]*token.FileSet{}
	for _, n := range p.Names {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, n, srcs[n], parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", n, err)
		}
		asts[n], fsets[n] = f, fset
		for _, is := range f.Imports {
			path, _ := strconv.Unquote(is.Path.Value)
			paths = append(paths, path)
		}
	}
	names := packageNames(dir, paths)
	for _, n := range p.Names {
		sf, err := newSrcFile(n, srcs[n], fsets[n], asts[n], names)
		if err != nil {
			return nil, err
		}
		p.Files[n] = sf
	}
	return p, nil
}

// Units lists every unit of the package, by file and source order.
func (p *Pkg) Units() []*Unit {
	var out []*Unit
	for _, n := range p.Names {
		for _, c := range p.Files[n].Chunks {
			out = append(out, c.Units...)
		}
	}
	return out
}

// Idents is the set of every identifier written anywhere in the package.
func (p *Pkg) Idents() map[string]bool {
	out := map[string]bool{}
	for _, n := range p.Names {
		f := p.Files[n]
		for _, t := range UnitTokens(f.Src, 0, len(f.Src), nil) {
			if t.Tok == token.IDENT {
				out[t.Lit] = true
			}
		}
	}
	return out
}

var nameCache = map[string]string{}

// packageNames maps import paths to package names: go list in dir (the
// module of the package), and for what it cannot resolve the last path
// element without a major version suffix.
func packageNames(dir string, paths []string) map[string]string {
	out := map[string]string{}
	var ask []string
	for _, p := range paths {
		if n, ok := nameCache[p]; ok {
			out[p] = n
		} else if _, dup := out[p]; !dup {
			out[p] = ""
			ask = append(ask, p)
		}
	}
	if len(ask) > 0 {
		cmd := exec.Command("go", append([]string{"list", "-e", "-f", "{{.ImportPath}} {{.Name}}"}, ask...)...)
		cmd.Dir = dir
		if b, err := cmd.Output(); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				if f := strings.Fields(line); len(f) == 2 {
					nameCache[f[0]] = f[1]
				}
			}
		}
		for _, p := range ask {
			if nameCache[p] == "" {
				nameCache[p] = guessName(p)
			}
		}
	}
	for p := range out {
		out[p] = nameCache[p]
	}
	return out
}

func guessName(path string) string {
	el := strings.Split(path, "/")
	n := el[len(el)-1]
	if len(el) > 1 && len(n) > 1 && n[0] == 'v' && strings.Trim(n[1:], "0123456789") == "" {
		n = el[len(el)-2]
	}
	n = strings.TrimPrefix(n, "go-")
	return strings.NewReplacer("-", "", ".", "").Replace(n)
}

func newSrcFile(name string, src []byte, fset *token.FileSet, f *ast.File, pkgNames map[string]string) (*SrcFile, error) {
	sf := &SrcFile{Name: name, Src: src, Fset: fset, AST: f}
	off := func(p token.Pos) int { return fset.Position(p).Offset }
	for _, cg := range f.Comments {
		if cg.Pos() > f.Package {
			break
		}
		for _, c := range cg.List {
			if strings.HasPrefix(c.Text, "//go:build ") {
				sf.Build = c.Text
			}
		}
	}
	for _, is := range f.Imports {
		path, _ := strconv.Unquote(is.Path.Value)
		spec := ImportSpec{Path: path, Name: pkgNames[path]}
		if is.Name != nil {
			spec.Name, spec.Explicit = is.Name.Name, true
		}
		sf.Imports = append(sf.Imports, spec)
	}
	builds, err := buildMatches(name, src)
	if err != nil {
		return nil, err
	}
	sf.Builds = builds
	sf.PreEnd = lineEnd(src, off(f.Name.End()))
	sf.ImportEnd = sf.PreEnd
	var decls []ast.Decl
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			if len(decls) > 0 {
				return nil, fmt.Errorf("%s: an import after a declaration", name)
			}
			if sf.ImportEnd == sf.PreEnd {
				start := g.Pos()
				if g.Doc != nil {
					start = g.Doc.Pos()
				}
				sf.PreEnd = lineStart(src, off(start))
			}
			sf.ImportEnd = lineEnd(src, off(g.End())-1)
			continue
		}
		decls = append(decls, d)
	}
	prev := sf.ImportEnd
	for i, d := range decls {
		c := &Chunk{Decl: d, CarryStart: prev}
		start := d.Pos()
		var doc *ast.CommentGroup
		switch d := d.(type) {
		case *ast.FuncDecl:
			doc = d.Doc
		case *ast.GenDecl:
			doc = d.Doc
		}
		if doc != nil {
			start = doc.Pos()
		}
		c.Start = lineStart(src, off(start))
		c.End = lineEnd(src, off(d.End())-1)
		c.TailEnd = c.End
		if i == len(decls)-1 {
			c.TailEnd = len(src)
		}
		if c.Start < prev {
			return nil, fmt.Errorf("%s: two declarations share a line", name)
		}
		prev = c.End
		units, err := sf.unitsOf(c, pkgNames)
		if err != nil {
			return nil, err
		}
		c.Units = units
		sf.Chunks = append(sf.Chunks, c)
	}
	return sf, nil
}

// platforms are the builds whose inclusion of a file the audit compares.
var platforms = [][2]string{{"linux", "amd64"}, {"windows", "amd64"}, {"darwin", "arm64"}}

// buildMatches says, per platform, whether go/build includes the file:
// //go:build and // +build lines, "ignore", and GOOS/GOARCH file-name
// suffixes all count.
func buildMatches(name string, src []byte) (string, error) {
	var out []string
	for _, p := range platforms {
		ctx := build.Default
		ctx.GOOS, ctx.GOARCH = p[0], p[1]
		ctx.BuildTags, ctx.ToolTags = nil, nil
		ctx.CgoEnabled = false
		ctx.JoinPath = func(elem ...string) string { return elem[len(elem)-1] }
		ctx.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil }
		ok, err := ctx.MatchFile(".", name)
		if err != nil {
			return "", fmt.Errorf("%s: build constraints: %w", name, err)
		}
		out = append(out, fmt.Sprintf("%s/%s=%t", p[0], p[1], ok))
	}
	return strings.Join(out, " "), nil
}

func (sf *SrcFile) off(p token.Pos) int { return sf.Fset.Position(p).Offset }

func (sf *SrcFile) unitsOf(c *Chunk, pkgNames map[string]string) ([]*Unit, error) {
	imports := map[string]string{}
	for _, is := range sf.Imports {
		if is.Name != "_" && is.Name != "." {
			imports[is.Name] = is.Path
		}
	}
	pairs := func(n ast.Node) map[string]string {
		out := map[string]string{}
		ast.Inspect(n, func(n ast.Node) bool {
			if se, ok := n.(*ast.SelectorExpr); ok {
				if x, ok := se.X.(*ast.Ident); ok && x.Obj == nil { //nolint:staticcheck // the parser's file-scope resolution is the rule
					if p, ok := imports[x.Name]; ok {
						out[x.Name] = p
					}
				}
			}
			return true
		})
		return out
	}
	switch d := c.Decl.(type) {
	case *ast.FuncDecl:
		u := &Unit{File: sf.Name, Name: d.Name.Name, Bare: d.Name.Name, Kind: "func", Chunk: c,
			CodeStart: sf.off(d.Pos()), CodeEnd: sf.off(d.End()), Pairs: pairs(d)}
		if d.Recv != nil && len(d.Recv.List) > 0 {
			u.Kind = "method"
			u.Name = recvName(d.Recv.List[0].Type) + "." + d.Name.Name
		}
		return []*Unit{u}, nil
	case *ast.GenDecl:
		var out []*Unit
		for _, s := range d.Specs {
			cs, ce := sf.off(s.Pos()), sf.off(s.End())
			switch s := s.(type) {
			case *ast.TypeSpec:
				out = append(out, &Unit{File: sf.Name, Name: s.Name.Name, Bare: s.Name.Name, Kind: "type", Chunk: c, Spec: s,
					CodeStart: cs, CodeEnd: ce, Keyword: d.Tok, Pairs: pairs(s)})
			case *ast.ValueSpec:
				p := pairs(s)
				for _, n := range s.Names {
					out = append(out, &Unit{File: sf.Name, Name: n.Name, Bare: n.Name, Kind: d.Tok.String(), Chunk: c, Spec: s,
						CodeStart: cs, CodeEnd: ce, Keyword: d.Tok, Pairs: p})
				}
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s: unexpected declaration", sf.Name)
}

// recvName is a receiver's type name, pointer and type parameters stripped.
func recvName(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.StarExpr:
			e = x.X
		case *ast.ParenExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		case *ast.Ident:
			return x.Name
		default:
			return "?"
		}
	}
}

// declaresLocal reports whether name is declared inside a function body.
func (sf *SrcFile) declaresLocal(name string) bool {
	found := false
	for _, d := range sf.AST.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if n.Tok == token.DEFINE {
					for _, l := range n.Lhs {
						if id, ok := l.(*ast.Ident); ok && id.Name == name {
							found = true
						}
					}
				}
			case *ast.ValueSpec:
				for _, id := range n.Names {
					if id.Name == name {
						found = true
					}
				}
			case *ast.TypeSpec:
				if n.Name.Name == name {
					found = true
				}
			case *ast.RangeStmt:
				if n.Tok == token.DEFINE {
					for _, e := range []ast.Expr{n.Key, n.Value} {
						if id, ok := e.(*ast.Ident); ok && id.Name == name {
							found = true
						}
					}
				}
			case *ast.FuncType:
				for _, fl := range []*ast.FieldList{n.Params, n.Results} {
					if fl == nil {
						continue
					}
					for _, f := range fl.List {
						for _, id := range f.Names {
							if id.Name == name {
								found = true
							}
						}
					}
				}
			case *ast.LabeledStmt:
				if n.Label.Name == name {
					found = true
				}
			}
			return !found
		})
		if found {
			return true
		}
	}
	return false
}

// lineStart is the offset of the start of the line holding off.
func lineStart(src []byte, off int) int {
	for off > 0 && src[off-1] != '\n' {
		off--
	}
	return off
}

// lineEnd is the offset just past the newline ending the line holding off.
func lineEnd(src []byte, off int) int {
	for off < len(src) && src[off] != '\n' {
		off++
	}
	if off < len(src) {
		off++
	}
	return off
}
