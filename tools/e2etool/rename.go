package main

import (
	"bytes"
	"fmt"
	"go/format"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// skipRename is the file rename -dir never touches: the naming guard.
const skipRename = "naming_test.go"

// RenameDir renames, in every .go file of dir but naming_test.go, every
// identifier that is an old name; whole-word old identifiers and Test
// names inside comments; whole-word old Test names inside string literals.
func RenameDir(m *Map, dir string) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("rename: %w", pathless(err))
	}
	idents := m.renames()
	words := newWordReplacer(idents)
	tests := newWordReplacer(m.testRenames())
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || e.Name() == skipRename {
			continue
		}
		p := filepath.Join(dir, e.Name())
		src, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("rename: %w", pathless(err))
		}
		out, err := renameGo(src, idents, words, tests)
		if err != nil {
			return fmt.Errorf("rename %s: %w", e.Name(), err)
		}
		if bytes.Equal(out, src) {
			continue
		}
		if err := os.WriteFile(p, out, 0o644); err != nil {
			return fmt.Errorf("rename: %w", pathless(err))
		}
	}
	return nil
}

type edit struct {
	start, end int
	text       string
}

func renameGo(src []byte, idents map[string]string, words, tests *wordReplacer) ([]byte, error) {
	fset := token.NewFileSet()
	f := fset.AddFile("", -1, len(src))
	var s scanner.Scanner
	var serr error
	s.Init(f, src, func(pos token.Position, msg string) {
		if serr == nil {
			serr = fmt.Errorf("line %d: %s", pos.Line, msg)
		}
	}, scanner.ScanComments)
	var edits []edit
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		o := f.Offset(pos)
		var nw string
		switch tok {
		case token.IDENT:
			n, ok := idents[lit]
			if !ok {
				continue
			}
			nw = n
		case token.COMMENT:
			nw = words.replace(lit)
		case token.STRING:
			nw = tests.replace(lit)
		default:
			continue
		}
		if nw != lit {
			edits = append(edits, edit{o, o + len(lit), nw})
		}
	}
	if serr != nil {
		return nil, serr
	}
	if len(edits) == 0 {
		return src, nil
	}
	out := applyEdits(src, edits)
	b, err := format.Source(out)
	if err != nil {
		return nil, fmt.Errorf("format: %w", err)
	}
	return b, nil
}

func applyEdits(src []byte, edits []edit) []byte {
	sort.Slice(edits, func(i, j int) bool { return edits[i].start < edits[j].start })
	var b bytes.Buffer
	last := 0
	for _, e := range edits {
		b.Write(src[last:e.start])
		b.WriteString(e.text)
		last = e.end
	}
	b.Write(src[last:])
	return b.Bytes()
}

// RenameText renames, in prose, whole-word old Test and Benchmark names
// everywhere and other old identifiers only inside `backtick` spans, a
// span never crossing a line end.
func RenameText(m *Map, s string) string {
	tests := newWordReplacer(m.testRenames())
	words := newWordReplacer(m.renames())
	lines := strings.SplitAfter(s, "\n")
	for i, line := range lines {
		var b strings.Builder
		rest := line
		for {
			a := strings.IndexByte(rest, '`')
			if a < 0 {
				b.WriteString(tests.replace(rest))
				break
			}
			z := strings.IndexByte(rest[a+1:], '`')
			if z < 0 {
				b.WriteString(tests.replace(rest))
				break
			}
			z += a + 1
			b.WriteString(tests.replace(rest[:a]))
			b.WriteString("`" + words.replace(rest[a+1:z]) + "`")
			rest = rest[z+1:]
		}
		lines[i] = b.String()
	}
	return strings.Join(lines, "")
}

// RenameTextFiles applies RenameText to each file in place.
func RenameTextFiles(m *Map, files []string) error {
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("rename: %w", pathless(err))
		}
		out := RenameText(m, string(b))
		if out == string(b) {
			continue
		}
		if err := os.WriteFile(p, []byte(out), 0o644); err != nil {
			return fmt.Errorf("rename: %w", pathless(err))
		}
	}
	return nil
}
