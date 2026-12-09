package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// modulePrefix starts the import paths of the third import group.
const modulePrefix = "github.com/ntt0601zcoder/open-streamer"

// piece is one spec of a split group: Start..End is its text (its doc and
// the free comments inside the group before it), SpecStart its first line.
type piece struct {
	Start, SpecStart, End int
}

// frag is a run of text that a file receives or keeps: a whole chunk, or
// some specs of a group.
type frag struct {
	order int // map row of its first unit (incoming), or source order
	file  *SrcFile
	chunk *Chunk
	whole bool    // the chunk's carried text as it is
	pre   string  // for pieces: the group's free comments and doc
	post  string  // for pieces: the file's trailing free comments
	parts []piece // for pieces
	units []*Unit
}

func (fr *frag) text() string {
	src := fr.file.Src
	if fr.whole {
		return strings.Trim(string(src[fr.chunk.CarryStart:fr.chunk.TailEnd]), "\n")
	}
	g := fr.chunk.Decl.(*ast.GenDecl)
	var b strings.Builder
	b.WriteString(fr.pre)
	if len(fr.parts) == 1 {
		p := fr.parts[0]
		b.WriteString(strings.TrimLeft(string(src[p.Start:p.SpecStart]), "\n"))
		b.WriteString(g.Tok.String() + " ")
		b.WriteString(strings.TrimLeft(string(src[p.SpecStart:p.End]), " \t"))
	} else {
		b.WriteString(g.Tok.String() + " (\n")
		for _, p := range fr.parts {
			b.WriteString(string(src[p.Start:p.End]))
		}
		b.WriteString(")\n")
	}
	b.WriteString(fr.post)
	return strings.Trim(b.String(), "\n")
}

// merge appends o's pieces to fr when both are pieces of one group.
func (fr *frag) merge(o *frag) bool {
	if fr.whole || o.whole || fr.chunk != o.chunk || o.pre != "" || fr.post != "" {
		return false
	}
	fr.parts = append(fr.parts, o.parts...)
	fr.units = append(fr.units, o.units...)
	return true
}

// Move moves every unit whose new_file is in to from its old_file to that
// file, in map order. It writes nothing when any check fails.
func Move(m *Map, dir string, to []string) error {
	pkg, err := loadPkg(dir)
	if err != nil {
		return fmt.Errorf("move: %w", err)
	}
	toSet := map[string]bool{}
	for _, t := range to {
		toSet[t] = true
	}
	dest := map[*Unit]string{} // units that leave, to their target
	order := map[*Unit]int{}
	find := func(file, name string) *Unit {
		f := pkg.Files[file]
		if f == nil {
			return nil
		}
		for _, c := range f.Chunks {
			for _, u := range c.Units {
				if u.Name == name {
					return u
				}
			}
		}
		return nil
	}
	for i, r := range m.Rows {
		if r.Kind == "local" || !toSet[r.NewFile] || r.NewFile == r.OldFile {
			continue
		}
		u := find(r.OldFile, r.NewName)
		if u == nil {
			u = find(r.OldFile, r.OldName)
		}
		if u == nil {
			if find(r.NewFile, r.NewName) != nil || find(r.NewFile, r.OldName) != nil {
				continue // moved already
			}
			return fmt.Errorf("move: row %s %s: no such unit in %s or %s", r.OldFile, r.OldName, r.OldFile, r.NewFile)
		}
		if u.Kind != r.Kind {
			return fmt.Errorf("move: row %s %s: kind %s, the unit is a %s", r.OldFile, r.OldName, r.Kind, u.Kind)
		}
		dest[u], order[u] = r.NewFile, i
	}
	if len(dest) == 0 {
		return nil
	}

	keep := map[string][]*frag{}     // file → what stays, in order
	incoming := map[string][]*frag{} // target → what arrives
	touched := map[string]bool{}
	for _, name := range pkg.Names {
		f := pkg.Files[name]
		for ci, c := range f.Chunks {
			stay, leave, err := splitChunk(f, c, ci, dest, order)
			if err != nil {
				return fmt.Errorf("move: %w", err)
			}
			if len(leave) > 0 {
				touched[name] = true
			}
			keep[name] = append(keep[name], stay...)
			for _, fr := range leave {
				t := dest[fr.units[0]]
				incoming[t] = append(incoming[t], fr)
				touched[t] = true
			}
		}
	}

	out := map[string][]byte{} // nil: delete
	for t := range touched {
		frs := keep[t]
		in := incoming[t]
		sort.SliceStable(in, func(i, j int) bool { return in[i].order < in[j].order })
		var merged []*frag
		for _, fr := range in {
			if n := len(merged); n > 0 && merged[n-1].merge(fr) {
				continue
			}
			merged = append(merged, fr)
		}
		frs = append(frs, merged...)
		if len(frs) == 0 {
			out[t] = nil
			continue
		}
		b, err := render(pkg, t, frs)
		if err != nil {
			return fmt.Errorf("move: %w", err)
		}
		out[t] = b
	}
	names := make([]string, 0, len(out))
	for n := range out {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := filepath.Join(dir, n)
		if out[n] == nil {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("move: %w", pathless(err))
			}
			continue
		}
		if err := os.WriteFile(p, out[n], 0o644); err != nil {
			return fmt.Errorf("move: %w", pathless(err))
		}
	}
	return nil
}

// splitChunk divides a chunk into what stays in its file and what leaves.
func splitChunk(f *SrcFile, c *Chunk, ci int, dest map[*Unit]string, order map[*Unit]int) (stay, leave []*frag, err error) {
	whole := &frag{order: ci, file: f, chunk: c, whole: true, units: c.Units}
	g, grouped := c.Decl.(*ast.GenDecl)
	grouped = grouped && g.Lparen.IsValid()
	// Every name of one spec goes one way.
	specDest := map[ast.Spec]string{}
	for _, u := range c.Units {
		d := dest[u]
		key := u.Spec
		if key == nil || !grouped {
			key = nil
		}
		if prev, ok := specDest[key]; ok && prev != d {
			return nil, nil, fmt.Errorf("%s: %s and the other names of its declaration go to different files", f.Name, u.Name)
		}
		specDest[key] = d
	}
	if !grouped || len(specDest) == 1 {
		d := dest[c.Units[0]]
		if d == "" {
			return []*frag{whole}, nil, nil
		}
		whole.order = order[c.Units[0]]
		return nil, []*frag{whole}, nil
	}
	// A split group: specs whose values depend on their place cannot move.
	for _, s := range g.Specs {
		if vs, ok := s.(*ast.ValueSpec); ok && g.Tok == token.CONST {
			implicit := len(vs.Values) == 0
			ast.Inspect(vs, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "iota" {
					implicit = true
				}
				return true
			})
			if implicit {
				return nil, nil, fmt.Errorf("%s: the const group of %s cannot be split (iota or implicit values)", f.Name, c.Units[0].Name)
			}
		}
	}
	src := f.Src
	pre := string(src[c.CarryStart:lineStart(src, f.off(g.TokPos))])
	if rest := strings.TrimSpace(string(src[f.off(g.Lparen)+1 : lineEnd(src, f.off(g.Lparen))])); rest != "" {
		return nil, nil, fmt.Errorf("%s: a comment after the ( of %s's group", f.Name, c.Units[0].Name)
	}
	byDest := map[string]*frag{}
	var dests []string
	prev := lineEnd(src, f.off(g.Lparen))
	closeLine := lineStart(src, f.off(g.Rparen))
	for i, s := range g.Specs {
		end := lineEnd(src, f.off(s.End())-1)
		if i == len(g.Specs)-1 {
			end = closeLine
		}
		p := piece{Start: prev, SpecStart: lineStart(src, f.off(s.Pos())), End: end}
		prev = end
		var units []*Unit
		for _, u := range c.Units {
			if u.Spec == s {
				units = append(units, u)
			}
		}
		d := dest[units[0]]
		fr := byDest[d]
		if fr == nil {
			fr = &frag{order: ci, file: f, chunk: c, units: nil}
			if d != "" {
				fr.order = order[units[0]]
			}
			if i == 0 {
				fr.pre = pre
			}
			byDest[d] = fr
			dests = append(dests, d)
		}
		fr.parts = append(fr.parts, p)
		fr.units = append(fr.units, units...)
	}
	// Trailing free comments of the file go with the last spec.
	byDest[dest[c.Units[len(c.Units)-1]]].post = string(src[lineEnd(src, f.off(g.Rparen)):c.TailEnd])
	if rest := strings.TrimSpace(string(src[f.off(g.Rparen)+1 : lineEnd(src, f.off(g.Rparen))])); rest != "" {
		return nil, nil, fmt.Errorf("%s: a comment after the ) of %s's group", f.Name, c.Units[0].Name)
	}
	for _, d := range dests {
		if d == "" {
			stay = append(stay, byDest[d])
		} else {
			leave = append(leave, byDest[d])
		}
	}
	return stay, leave, nil
}

// render writes file name of pkg holding frs: its preamble (or a new one),
// the imports its units use, and the fragments.
func render(pkg *Pkg, name string, frs []*frag) ([]byte, error) {
	old := pkg.Files[name]
	build := ""
	pkgName := ""
	if old != nil {
		build, pkgName = old.Build, old.AST.Name.Name
	} else {
		build, pkgName = frs[0].file.Build, frs[0].file.AST.Name.Name
	}
	for _, fr := range frs {
		if fr.file.Build != build {
			what := "an untagged unit"
			if fr.file.Build != "" {
				what = "a unit under " + fr.file.Build
			}
			where := "an untagged file"
			if build != "" {
				where = "a file under " + build
			}
			return nil, fmt.Errorf("%s: %s cannot enter %s, %s", fr.units[0].Name, what, where, name)
		}
	}
	// Imports: every pair the units use, one path per name.
	paths := map[string]string{}
	explicit := map[string]bool{}
	for _, fr := range frs {
		for _, u := range fr.units {
			for n, p := range u.Pairs {
				if q, ok := paths[n]; ok && q != p {
					return nil, fmt.Errorf("%s: %s would name both %s and %s", name, n, q, p)
				}
				paths[n] = p
				for _, is := range fr.file.Imports {
					if is.Path == p && is.Name == n && is.Explicit {
						explicit[p] = true
					}
				}
			}
		}
	}
	var specs []ImportSpec
	for n, p := range paths {
		specs = append(specs, ImportSpec{Name: n, Path: p, Explicit: explicit[p]})
	}
	if old != nil {
		for _, is := range old.Imports {
			if is.Name == "_" || is.Name == "." {
				specs = append(specs, is)
			}
		}
	}
	var b strings.Builder
	if old != nil {
		b.Write(old.Src[:old.PreEnd])
	} else {
		if build != "" {
			b.WriteString(build + "\n\n")
		}
		b.WriteString("package " + pkgName + "\n")
	}
	b.WriteString("\n" + importBlock(specs))
	for _, fr := range frs {
		b.WriteString("\n" + fr.text() + "\n")
	}
	out, err := format.Source([]byte(b.String()))
	if err != nil {
		return nil, fmt.Errorf("%s: format: %w", name, err)
	}
	// The file's name and lines must include it in the same builds as
	// every unit's source file (a _windows suffix limits like a tag).
	builds, err := buildMatches(name, out)
	if err != nil {
		return nil, err
	}
	for _, fr := range frs {
		if fr.file.Builds != builds {
			return nil, fmt.Errorf("%s: built for %s in %s, for %s in %s", fr.units[0].Name, fr.file.Builds, fr.file.Name, builds, name)
		}
	}
	return out, nil
}

// importBlock is specs in three groups: standard library, third party, module.
func importBlock(specs []ImportSpec) string {
	if len(specs) == 0 {
		return ""
	}
	line := func(s ImportSpec) string {
		if s.Explicit || s.Name == "_" || s.Name == "." {
			return s.Name + " " + fmt.Sprintf("%q", s.Path)
		}
		return fmt.Sprintf("%q", s.Path)
	}
	if len(specs) == 1 {
		return "import " + line(specs[0]) + "\n"
	}
	groups := make([][]string, 3)
	for _, s := range specs {
		g := 1
		switch {
		case !strings.Contains(strings.Split(s.Path, "/")[0], "."):
			g = 0
		case s.Path == modulePrefix || strings.HasPrefix(s.Path, modulePrefix+"/"):
			g = 2
		}
		groups[g] = append(groups[g], line(s))
	}
	var parts []string
	for _, g := range groups {
		if len(g) > 0 {
			sort.Slice(g, func(i, j int) bool { return importPath(g[i]) < importPath(g[j]) })
			parts = append(parts, "\t"+strings.Join(g, "\n\t"))
		}
	}
	return "import (\n" + strings.Join(parts, "\n\n") + "\n)\n"
}

func importPath(line string) string {
	if i := strings.IndexByte(line, '"'); i >= 0 {
		return line[i:]
	}
	return line
}
