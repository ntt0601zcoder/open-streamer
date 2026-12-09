package main

import (
	"bytes"
	"errors"
	"go/format"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFiles writes files (base name → content) into dir.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, src := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// pkgDir is a new temporary package directory holding files.
func pkgDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, files)
	return dir
}

// mapOf parses rows written as "old_file old_name kind new_file new_name".
func mapOf(t *testing.T, rows ...string) *Map {
	t.Helper()
	var b strings.Builder
	b.WriteString("# old_file\told_name\tkind\tnew_file\tnew_name\n")
	for _, r := range rows {
		b.WriteString(strings.Join(strings.Fields(r), "\t") + "\n")
	}
	m, err := ParseMap(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func gofmt(t *testing.T, src string) string {
	t.Helper()
	b, err := format.Source([]byte(src))
	if err != nil {
		t.Fatalf("format: %v\n%s", err, src)
	}
	return string(b)
}

func wantFile(t *testing.T, path, want string) {
	t.Helper()
	if got := read(t, path); got != want {
		t.Errorf("%s:\n--- got\n%s--- want\n%s", filepath.Base(path), got, want)
	}
}

func wantErr(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want one naming %q", parts)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Errorf("error %q does not name %q", err, p)
		}
	}
}

func noHostPath(t *testing.T, s string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if strings.Contains(s, d) {
			t.Errorf("output names a host path: %q", s)
		}
	}
}

func copyDir(t *testing.T, from string) string {
	t.Helper()
	to := t.TempDir()
	ents, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(from, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(to, e.Name()), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return to
}

func runAudit(t *testing.T, m *Map, base, head string, partial bool, allow ...string) (string, bool, string) {
	t.Helper()
	out := t.TempDir()
	var w bytes.Buffer
	ok, err := Audit(m, AuditOptions{Base: base, Head: head, Out: out, Partial: partial, AllowNew: allow}, &w)
	if err != nil {
		t.Fatal(err)
	}
	return w.String(), ok, out
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return lines[len(lines)-1]
}

func TestLoadMapRejectsTwoNames(t *testing.T) {
	p := filepath.Join(t.TempDir(), "map.tsv")
	writeFiles(t, filepath.Dir(p), map[string]string{"map.tsv": "# header\na.go\tm5aX\tfunc\tb.go\tx\nc.go\tm5aX\tvar\td.go\ty\n"})
	_, err := LoadMap(p)
	wantErr(t, err, "m5aX")
	noHostPath(t, err.Error(), filepath.Dir(p))

	writeFiles(t, filepath.Dir(p), map[string]string{"map.tsv": "# header\na.go\tm5aX\tfunc\tb.go\tx\nc.go\tm5aY\tvar\td.go\ty\n"})
	m, err := LoadMap(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Rows) != 2 || m.Ident["m5aX"] != "x" || m.Ident["m5aY"] != "y" {
		t.Errorf("map: %+v", m)
	}
}

func TestCheckFindsDrift(t *testing.T) {
	dir := pkgDir(t, map[string]string{"a_test.go": `package e2e

func m5aOne() {}

func m5aNew() {}

func use() {
	serverWait := 1
	_ = serverWait
}
`})
	_, err := Check(mapOf(t, "a_test.go m5aOne func b_test.go one", "a_test.go use func a_test.go use"), dir, CheckOptions{})
	wantErr(t, err, "a_test.go", "m5aNew")

	_, err = Check(mapOf(t, "a_test.go m5aOne func b_test.go one", "a_test.go m5aNew func b_test.go fresh",
		"a_test.go use func a_test.go use", "a_test.go m5aGone func b_test.go gone"), dir, CheckOptions{})
	wantErr(t, err, "m5aGone")

	_, err = Check(mapOf(t, "a_test.go m5aOne func b_test.go serverWait", "a_test.go m5aNew func b_test.go fresh",
		"a_test.go use func a_test.go use"), dir, CheckOptions{})
	wantErr(t, err, "serverWait")

	_, err = Check(mapOf(t, "a_test.go m5aOne func b_test.go len", "a_test.go m5aNew func b_test.go fresh",
		"a_test.go use func a_test.go use"), dir, CheckOptions{})
	wantErr(t, err, "len")

	_, err = Check(mapOf(t, "a_test.go m5aOne var b_test.go one", "a_test.go m5aNew func b_test.go fresh",
		"a_test.go use func a_test.go use"), dir, CheckOptions{})
	wantErr(t, err, "m5aOne", "kind")

	_, err = Check(mapOf(t, "a_test.go m5aOne func b_test.go one", "a_test.go m5aNew func b_test.go one",
		"a_test.go use func a_test.go use"), dir, CheckOptions{})
	wantErr(t, err, "one")

	got, err := Check(mapOf(t, "a_test.go m5aOne func b_test.go one", "a_test.go m5aNew func b_test.go fresh",
		"a_test.go use func a_test.go use"), dir, CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got != "map ok: 3 rows, 3 units, 2 renames" {
		t.Errorf("got %q", got)
	}
}

func TestCheckLocalRow(t *testing.T) {
	dir := pkgDir(t, map[string]string{"m64_test.go": `package e2e

import "testing"

const m64Top = 1

func TestM64X(t *testing.T) {
	m64FloodEvery := 3
	_ = m64FloodEvery
}
`})
	rows := []string{"m64_test.go TestM64X func sessions_test.go TestSessionsX", "m64_test.go m64Top const sessions_test.go sessTop"}
	got, err := Check(mapOf(t, append(rows, "m64_test.go m64FloodEvery local sessions_test.go floodEvery")...), dir, CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got != "map ok: 3 rows, 2 units, 3 renames" {
		t.Errorf("got %q", got)
	}
	_, err = Check(mapOf(t, append(rows, "m64_test.go m64Gone local sessions_test.go gone")...), dir, CheckOptions{})
	wantErr(t, err, "m64Gone")
	// A top-level name is no local.
	_, err = Check(mapOf(t, "m64_test.go TestM64X func sessions_test.go TestSessionsX", "m64_test.go m64Top local sessions_test.go sessTop",
		"m64_test.go m64FloodEvery local sessions_test.go floodEvery"), dir, CheckOptions{})
	wantErr(t, err, "m64Top")
}

func TestCheckRepoTestNames(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"internal/e2e/m5a_test.go": "package e2e\n\nimport \"testing\"\n\nfunc TestM5aRoles(t *testing.T) {}\n\nfunc TestMain(m *testing.M) {}\n",
		"internal/api/x_test.go":   "package api\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) {}\n\nfunc TestAPIOther(t *testing.T) {}\n",
		"tools/t/y_test.go":        "package t\n\nimport \"testing\"\n\nfunc TestAPIRoles(t *testing.T) {}\n",
		"testdata/z_test.go":       "package z\n\nfunc TestAPIRoles(t *testing.T) {}\n",
	})
	dir := filepath.Join(root, "internal", "e2e")
	m := mapOf(t, "m5a_test.go TestM5aRoles func api_test.go TestAPIRoles", "m5a_test.go TestMain func m5a_test.go TestMain")
	if _, err := Check(m, dir, CheckOptions{Repo: root, Extra: []string{"TestServerDVRPlayAuthGate"}}); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, root, map[string]string{"internal/api/w_test.go": "package api\n\nimport \"testing\"\n\nfunc TestAPIRoles(t *testing.T) {}\n\nfunc TestServerDVRPlayAuthGate(t *testing.T) {}\n"})
	_, err := Check(m, dir, CheckOptions{Repo: root, Extra: []string{"TestServerDVRPlayAuthGate"}})
	wantErr(t, err, "TestAPIRoles", "internal/api/w_test.go", "TestServerDVRPlayAuthGate")
	noHostPath(t, err.Error(), root)
}

func TestRenameGo(t *testing.T) {
	dir := pkgDir(t, map[string]string{"a_test.go": `package e2e

import "testing"

func m5aWait() {}

func TestM5aRoles(t *testing.T) { m5aWait(); t.Log("TestM5aRoles m5aWait") } // m5aWait waits
`})
	m := mapOf(t, "a_test.go m5aWait func helpers_test.go serverWait", "a_test.go TestM5aRoles func api_test.go TestAPIRoles")
	if err := RenameDir(m, dir); err != nil {
		t.Fatal(err)
	}
	wantFile(t, filepath.Join(dir, "a_test.go"), gofmt(t, `package e2e

import "testing"

func serverWait() {}

func TestAPIRoles(t *testing.T) { serverWait(); t.Log("TestAPIRoles m5aWait") } // serverWait waits
`))
}

func TestRenameText(t *testing.T) {
	m := mapOf(t, "a_test.go m5aWait func helpers_test.go serverWait", "a_test.go TestM5aRoles func api_test.go TestAPIRoles")
	if got, want := RenameText(m, "`m5aWait` and TestM5aRoles, m5aWait, TestM5aRolesX"), "`serverWait` and TestAPIRoles, m5aWait, TestM5aRolesX"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := RenameText(m, "a `b\nm5aWait` c"), "a `b\nm5aWait` c"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	p := filepath.Join(t.TempDir(), "ci.yml")
	writeFiles(t, filepath.Dir(p), map[string]string{"ci.yml": "run: go test -run '^TestM5aRoles$'\n"})
	if err := RenameTextFiles(m, []string{p}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, p, "run: go test -run '^TestAPIRoles$'\n")
}

func TestRenameSkipsNamingTest(t *testing.T) {
	src := "package e2e\n\nvar   x = \"m5aWait\"\n\nfunc f() { m5aWait := 1; _ = m5aWait }\n"
	dir := pkgDir(t, map[string]string{"naming_test.go": src})
	if err := RenameDir(mapOf(t, "a_test.go m5aWait func helpers_test.go serverWait"), dir); err != nil {
		t.Fatal(err)
	}
	wantFile(t, filepath.Join(dir, "naming_test.go"), src)
}

func TestMoveFunc(t *testing.T) {
	dir := pkgDir(t, map[string]string{"src_test.go": `package e2e

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
)

// keep stays.
func keep(t *testing.T) { require.True(t, strings.HasPrefix("ab", "a")) }

// mover moves.
func mover() string {
	return fmt.Sprint(media.ClockRate, assert.ObjectsAreEqual(1, 1)) + strings.Repeat("x", 1)
}

func TestM64X(t *testing.T) {
	m64FloodEvery := 2
	_ = m64FloodEvery
}
`})
	m := mapOf(t, "src_test.go keep func src_test.go keep", "src_test.go mover func dst_test.go mover",
		"src_test.go TestM64X func src_test.go TestM64X", "src_test.go m64FloodEvery local dst_test.go floodEvery")
	if err := Move(m, dir, []string{"dst_test.go"}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, filepath.Join(dir, "dst_test.go"), `package e2e

import (
	"fmt"
	"strings"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
)

// mover moves.
func mover() string {
	return fmt.Sprint(media.ClockRate, assert.ObjectsAreEqual(1, 1)) + strings.Repeat("x", 1)
}
`)
	wantFile(t, filepath.Join(dir, "src_test.go"), `package e2e

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// keep stays.
func keep(t *testing.T) { require.True(t, strings.HasPrefix("ab", "a")) }

func TestM64X(t *testing.T) {
	m64FloodEvery := 2
	_ = m64FloodEvery
}
`)
	// A second run finds the unit moved and changes nothing.
	if err := Move(m, dir, []string{"dst_test.go"}); err != nil {
		t.Fatal(err)
	}
}

func TestMoveGroupSplit(t *testing.T) {
	dir := pkgDir(t, map[string]string{"src_test.go": `package e2e

// group doc.
const (
	a = 1 // x
	b = 2
)

func keep() {}
`})
	m := mapOf(t, "src_test.go a const a1_test.go a", "src_test.go b const b1_test.go b", "src_test.go keep func src_test.go keep")
	if err := Move(m, dir, []string{"a1_test.go", "b1_test.go"}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, filepath.Join(dir, "a1_test.go"), "package e2e\n\n// group doc.\nconst a = 1 // x\n")
	wantFile(t, filepath.Join(dir, "b1_test.go"), "package e2e\n\nconst b = 2\n")
	wantFile(t, filepath.Join(dir, "src_test.go"), "package e2e\n\nfunc keep() {}\n")

	// A group whose values depend on their order cannot be split.
	dir = pkgDir(t, map[string]string{"src_test.go": "package e2e\n\nconst (\n\tc = iota\n\td\n)\n"})
	err := Move(mapOf(t, "src_test.go c const c1_test.go c", "src_test.go d const d1_test.go d"), dir, []string{"c1_test.go", "d1_test.go"})
	wantErr(t, err, "src_test.go")
}

func TestMoveMethodElsewhere(t *testing.T) {
	dir := pkgDir(t, map[string]string{
		"m5a_test.go":   "package e2e\n\ntype m5a struct{}\n\nfunc (h *m5a) one() {}\n",
		"m61_test.go":   "package e2e\n\nfunc (h *m5a) m61Put() {}\n\nfunc keep() {}\n",
		"other_test.go": "package e2e\n\nfunc other() {}\n",
	})
	m := mapOf(t, "m5a_test.go m5a type helpers_test.go harness", "m5a_test.go m5a.one method helpers_test.go harness.one",
		"m61_test.go m5a.m61Put method vod_test.go harness.putFile", "m61_test.go keep func m61_test.go keep",
		"other_test.go other func other_test.go other")
	if err := RenameDir(m, dir); err != nil {
		t.Fatal(err)
	}
	if err := Move(m, dir, []string{"helpers_test.go", "vod_test.go"}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, filepath.Join(dir, "helpers_test.go"), "package e2e\n\ntype harness struct{}\n\nfunc (h *harness) one() {}\n")
	wantFile(t, filepath.Join(dir, "vod_test.go"), "package e2e\n\nfunc (h *harness) putFile() {}\n")
	wantFile(t, filepath.Join(dir, "m61_test.go"), "package e2e\n\nfunc keep() {}\n")
}

func TestMoveFreeComment(t *testing.T) {
	dir := pkgDir(t, map[string]string{"src_test.go": `package e2e

func first() {}

// A free block about second.

// second doc.
func second() {}

func third() {}

// trailing free comment.
`})
	m := mapOf(t, "src_test.go first func src_test.go first", "src_test.go second func s2_test.go second", "src_test.go third func t3_test.go third")
	if err := Move(m, dir, []string{"s2_test.go", "t3_test.go"}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, filepath.Join(dir, "s2_test.go"), "package e2e\n\n// A free block about second.\n\n// second doc.\nfunc second() {}\n")
	wantFile(t, filepath.Join(dir, "t3_test.go"), "package e2e\n\nfunc third() {}\n\n// trailing free comment.\n")
	wantFile(t, filepath.Join(dir, "src_test.go"), "package e2e\n\nfunc first() {}\n")
}

func TestMoveBuildTag(t *testing.T) {
	dir := pkgDir(t, map[string]string{
		"m62_unix_test.go": "//go:build unix\n\npackage e2e\n\nfunc tagged() {}\n",
		"plain_test.go":    "package e2e\n\nfunc plain() {}\n\nfunc stays() {}\n",
	})
	m := mapOf(t, "m62_unix_test.go tagged func dvr_unix_test.go tagged", "plain_test.go plain func plain_test.go plain",
		"plain_test.go stays func plain_test.go stays")
	if err := Move(m, dir, []string{"dvr_unix_test.go"}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, filepath.Join(dir, "dvr_unix_test.go"), "//go:build unix\n\npackage e2e\n\nfunc tagged() {}\n")

	m = mapOf(t, "dvr_unix_test.go tagged func dvr_unix_test.go tagged", "plain_test.go plain func dvr_unix_test.go plain",
		"plain_test.go stays func plain_test.go stays")
	err := Move(m, dir, []string{"dvr_unix_test.go"})
	wantErr(t, err, "plain", "dvr_unix_test.go")
	noHostPath(t, err.Error(), dir)
	if !strings.Contains(read(t, filepath.Join(dir, "plain_test.go")), "func plain()") {
		t.Error("a failed move changed a file")
	}

	// A file-name suffix limits the builds as a tag does.
	m = mapOf(t, "dvr_unix_test.go tagged func dvr_unix_test.go tagged", "plain_test.go plain func plain_windows_test.go plain",
		"plain_test.go stays func plain_test.go stays")
	wantErr(t, Move(m, dir, []string{"plain_windows_test.go"}), "plain", "plain_windows_test.go")
}

func TestMoveDeletesEmptySource(t *testing.T) {
	dir := pkgDir(t, map[string]string{"m1_test.go": "package e2e\n\nimport \"fmt\"\n\nfunc only() { fmt.Println() }\n"})
	if err := Move(mapOf(t, "m1_test.go only func core_test.go only"), dir, []string{"core_test.go"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "m1_test.go")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the empty source is still there: %v", err)
	}
	wantFile(t, filepath.Join(dir, "core_test.go"), "package e2e\n\nimport \"fmt\"\n\nfunc only() { fmt.Println() }\n")
}

func TestMoveImportNames(t *testing.T) {
	dir := pkgDir(t, map[string]string{"s_test.go": `package e2e

import (
	"math/rand/v2"

	srt "github.com/datarhei/gosrt"
)

func useSRT() any { return srt.DefaultConfig() }

func useRand() int { return rand.IntN(3) }
`})
	if err := Move(mapOf(t, "s_test.go useSRT func d_test.go useSRT", "s_test.go useRand func d_test.go useRand"), dir, []string{"d_test.go"}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, filepath.Join(dir, "d_test.go"), `package e2e

import (
	"math/rand/v2"

	srt "github.com/datarhei/gosrt"
)

func useSRT() any { return srt.DefaultConfig() }

func useRand() int { return rand.IntN(3) }
`)

	files := map[string]string{
		"c_test.go": "package e2e\n\nimport \"crypto/rand\"\n\nfunc cr() { _, _ = rand.Read(nil) }\n",
		"m_test.go": "package e2e\n\nimport \"math/rand\"\n\nfunc mr() int { return rand.Int() }\n",
	}
	dir = pkgDir(t, files)
	err := Move(mapOf(t, "c_test.go cr func one_test.go cr", "m_test.go mr func one_test.go mr"), dir, []string{"one_test.go"})
	wantErr(t, err, "rand", "one_test.go")
	if err := Move(mapOf(t, "c_test.go cr func cr_test.go cr", "m_test.go mr func mr_test.go mr"), dir, []string{"cr_test.go", "mr_test.go"}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, filepath.Join(dir, "cr_test.go"), files["c_test.go"])
	wantFile(t, filepath.Join(dir, "mr_test.go"), files["m_test.go"])
}

func TestMoveTrailingComment(t *testing.T) {
	dir := pkgDir(t, map[string]string{"src_test.go": "package e2e\n\nfunc f() int { return 1 } //nolint:forcetypeassert // why\n\nfunc g() {}\n"})
	if err := Move(mapOf(t, "src_test.go f func dst_test.go f", "src_test.go g func src_test.go g"), dir, []string{"dst_test.go"}); err != nil {
		t.Fatal(err)
	}
	wantFile(t, filepath.Join(dir, "dst_test.go"), "package e2e\n\nfunc f() int { return 1 } //nolint:forcetypeassert // why\n")
	wantFile(t, filepath.Join(dir, "src_test.go"), "package e2e\n\nfunc g() {}\n")
}

const auditBase = `package e2e

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// m5aWait waits.
func m5aWait() bool { return strings.Contains("TestM5aRoles", "x") }

func TestM5aRoles(t *testing.T) {
	m5aFlood := 1
	_ = m5aFlood
	require.True(t, m5aWait())
}
`

func auditMap(t *testing.T) *Map {
	return mapOf(t, "m5a_test.go m5aWait func helpers_test.go serverWait", "m5a_test.go TestM5aRoles func api_test.go TestAPIRoles",
		"m5a_test.go m5aFlood local api_test.go flood")
}

func TestAuditIdentical(t *testing.T) {
	base := pkgDir(t, map[string]string{"m5a_test.go": auditBase})
	head := copyDir(t, base)
	m := auditMap(t)
	if err := RenameDir(m, head); err != nil {
		t.Fatal(err)
	}
	if err := Move(m, head, []string{"helpers_test.go", "api_test.go"}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(head, "helpers_test.go")
	src := strings.Replace(read(t, p), "{ return", "{\n\n\treturn", 1)
	src = strings.Replace(src, "waits.", "polls the server.", 1)
	writeFiles(t, head, map[string]string{"helpers_test.go": src})
	out, ok, _ := runAudit(t, m, base, head, false)
	if !ok || lastLine(out) != "audit: identical" {
		t.Errorf("audit:\n%s", out)
	}
	noHostPath(t, out, base, head)
}

func TestAuditStringRule(t *testing.T) {
	base := pkgDir(t, map[string]string{"m5a_test.go": "package e2e\n\nimport \"testing\"\n\nfunc m5aWait() {}\n\nfunc TestM5aRoles(t *testing.T) { t.Log(\"TestM5aRoles m5aWait\") }\n"})
	m := mapOf(t, "m5a_test.go m5aWait func m5a_test.go serverWait", "m5a_test.go TestM5aRoles func m5a_test.go TestAPIRoles")
	for _, c := range []struct {
		str string
		ok  bool
	}{{"TestAPIRoles m5aWait", true}, {"TestAPIRoles serverWait", false}, {"TestM5aRoles m5aWait", false}} {
		head := pkgDir(t, map[string]string{"m5a_test.go": "package e2e\n\nimport \"testing\"\n\nfunc serverWait() {}\n\nfunc TestAPIRoles(t *testing.T) { t.Log(\"" + c.str + "\") }\n"})
		out, ok, _ := runAudit(t, m, base, head, false)
		if ok != c.ok {
			t.Errorf("%q: ok %v, want %v:\n%s", c.str, ok, c.ok, out)
		}
		if !c.ok && !strings.Contains(out, "TestAPIRoles") {
			t.Errorf("%q: the difference does not name the unit:\n%s", c.str, out)
		}
	}
}

func TestAuditChanged(t *testing.T) {
	base := pkgDir(t, map[string]string{"m5a_test.go": "package e2e\n\nfunc m5aN() int { return 1 }\n"})
	head := pkgDir(t, map[string]string{"helpers_test.go": "package e2e\n\nfunc serverN() int { return 2 }\n"})
	out, ok, _ := runAudit(t, mapOf(t, "m5a_test.go m5aN func helpers_test.go serverN"), base, head, false)
	if ok || lastLine(out) == "audit: identical" {
		t.Fatalf("a changed literal passed:\n%s", out)
	}
	for _, s := range []string{"serverN", "helpers_test.go"} {
		if !strings.Contains(out, s) {
			t.Errorf("output does not name %q:\n%s", s, out)
		}
	}
}

func TestAuditImportPairs(t *testing.T) {
	unit := "func pick() int {\n\tb := make([]byte, 1)\n\t_, _ = rand.Read(b)\n\treturn int(b[0])\n}\n"
	base := pkgDir(t, map[string]string{"c_test.go": "package e2e\n\nimport \"crypto/rand\"\n\n" + unit})
	head := pkgDir(t, map[string]string{"d_test.go": "package e2e\n\nimport \"math/rand\"\n\n" + unit})
	m := mapOf(t, "c_test.go pick func d_test.go pick")
	out, ok, _ := runAudit(t, m, base, head, false)
	if ok || !strings.Contains(out, "pick") || !strings.Contains(out, "math/rand") {
		t.Errorf("a rebound import passed:\n%s", out)
	}
	head = pkgDir(t, map[string]string{"d_test.go": "package e2e\n\nimport \"crypto/rand\"\n\n" + unit})
	if out, ok, _ := runAudit(t, m, base, head, false); !ok {
		t.Errorf("audit:\n%s", out)
	}
}

func TestAuditAllowNewInventory(t *testing.T) {
	base := pkgDir(t, map[string]string{"m5a_test.go": auditBase})
	head := copyDir(t, base)
	m := auditMap(t)
	if err := RenameDir(m, head); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, head, map[string]string{"naming_test.go": `package e2e

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNamingX(t *testing.T) { require.True(t, true) }
`})
	out, ok, dir := runAudit(t, m, base, head, true, "naming_test.go")
	if !ok || lastLine(out) != "audit: identical" {
		t.Errorf("audit:\n%s", out)
	}
	inv := read(t, filepath.Join(dir, "inventory-head.txt"))
	if strings.Contains(inv, "TestNamingX") || !strings.Contains(inv, "TestAPIRoles") {
		t.Errorf("inventory-head.txt:\n%s", inv)
	}
	if out, ok, _ := runAudit(t, m, base, head, true); ok || !strings.Contains(out, "TestNamingX") {
		t.Errorf("an added unit passed without -allow-new:\n%s", out)
	}
}

func TestAuditMissingExtraWrongFile(t *testing.T) {
	base := pkgDir(t, map[string]string{"src_test.go": "package e2e\n\nfunc a() {}\n\nfunc b() {}\n\nfunc c() {}\n"})
	head := pkgDir(t, map[string]string{
		"src_test.go": "package e2e\n\nfunc c() {}\n",
		"x_test.go":   "package e2e\n\nfunc d() {}\n",
		"y_test.go":   "package e2e\n\nfunc b() {}\n",
	})
	m := mapOf(t, "src_test.go a func x_test.go a", "src_test.go b func x_test.go b", "src_test.go c func x_test.go c")
	out, ok, _ := runAudit(t, m, base, head, false)
	if ok {
		t.Fatalf("audit passed:\n%s", out)
	}
	for _, s := range []string{"missing: a", "added: d", "wrong file: b in y_test.go", "wrong file: c in src_test.go"} {
		if !strings.Contains(out, s) {
			t.Errorf("no %q in:\n%s", s, out)
		}
	}
	out, _, _ = runAudit(t, m, base, head, true)
	if strings.Contains(out, "wrong file: c") || !strings.Contains(out, "wrong file: b in y_test.go") || !strings.Contains(out, "missing: a") {
		t.Errorf("-partial:\n%s", out)
	}
}

func TestInventoryEnv(t *testing.T) {
	base := pkgDir(t, map[string]string{"a_test.go": "package e2e\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { t.Setenv(\"OS_FOO\", \"1\") }\n"})
	head := pkgDir(t, map[string]string{"a_test.go": "package e2e\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { t.Setenv(\"OS_BAR\", \"1\") }\n"})
	out, ok, dir := runAudit(t, mapOf(t, "a_test.go TestA func a_test.go TestA"), base, head, false)
	if ok {
		t.Fatalf("audit passed:\n%s", out)
	}
	if !strings.Contains(read(t, filepath.Join(dir, "inventory-base.txt")), "env: OS_FOO\n") ||
		!strings.Contains(read(t, filepath.Join(dir, "inventory-head.txt")), "env: OS_BAR\n") {
		t.Errorf("env lines:\n%s", out)
	}
}

func TestInventoryCounts(t *testing.T) {
	src := `package e2e

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func helper(t *testing.T) {
	require.NoError(t, nil)
	require.NoError(t, nil)
}

type runner struct{}

func (runner) Run(name string, f func()) {}

func TestA(t *testing.T) {
	t.Run("x", func(t *testing.T) { helper(t) })
	name := "z"
	t.Run(name, func(t *testing.T) {
		var pk runner
		pk.Run("y", nil)
	})
}
`
	dir := pkgDir(t, map[string]string{"a_test.go": src})
	out, ok, inv := runAudit(t, mapOf(t, "a_test.go helper func a_test.go helper", "a_test.go TestA func a_test.go TestA",
		"a_test.go runner type a_test.go runner", "a_test.go runner.Run method a_test.go runner.Run"), dir, dir, false)
	if !ok {
		t.Fatalf("audit:\n%s", out)
	}
	lines := strings.Split(read(t, filepath.Join(inv, "inventory-head.txt")), "\n")
	var line string
	for _, l := range lines {
		if strings.HasPrefix(l, "TestA ") {
			line = l
		}
	}
	// Only a Run on a *testing.T or *testing.B parameter is a subtest.
	if !strings.Contains(line, "subtests=name,x ") || !strings.Contains(line, "require.NoError=2") {
		t.Errorf("TestA's line: %q", line)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "tests: TestA\n") {
		t.Errorf("no tests line:\n%s", strings.Join(lines, "\n"))
	}
}

// profile writes a cover profile with the given covered blocks out of 1..3.
func profile(t *testing.T, dir, name string, covered ...int) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("mode: set\n")
	for i := 1; i <= 3; i++ {
		n := "0"
		for _, c := range covered {
			if c == i {
				n = "1"
			}
		}
		b.WriteString("github.com/x/y/p.go:" + string(rune('0'+i)) + ".1," + string(rune('0'+i)) + ".9 1 " + n + "\n")
	}
	writeFiles(t, dir, map[string]string{name: b.String()})
	return filepath.Join(dir, name)
}

func elapsed(t *testing.T, dir, name, secs string) string {
	t.Helper()
	writeFiles(t, dir, map[string]string{name: `{"Action":"run","Package":"github.com/x/internal/e2e","Test":"TestA"}
{"Action":"pass","Package":"github.com/x/internal/e2e","Test":"TestA","Elapsed":1}
{"Action":"pass","Package":"github.com/x/internal/other","Elapsed":7}
{"Action":"pass","Package":"github.com/x/internal/e2e","Elapsed":` + secs + `}
`})
	return filepath.Join(dir, name)
}

func runRuns(t *testing.T, o RunsOptions) (string, bool) {
	t.Helper()
	var w bytes.Buffer
	ok, err := Runs(o, &w)
	if err != nil {
		t.Fatal(err)
	}
	return w.String(), ok
}

func TestRunsStableBlocks(t *testing.T) {
	d := t.TempDir()
	a, b := profile(t, d, "a.out", 1, 2), profile(t, d, "b.out", 1, 3)
	aj, bj := elapsed(t, d, "a.json", "100"), elapsed(t, d, "b.json", "90")
	o := RunsOptions{Base: []string{a, b}, BaseJSON: []string{aj, bj}}
	o.Head, o.HeadJSON = []string{profile(t, d, "c.out", 1)}, []string{elapsed(t, d, "c.json", "109")}
	if out, ok := runRuns(t, o); !ok {
		t.Errorf("runs:\n%s", out)
	}
	o.Head = []string{profile(t, d, "c2.out", 2, 3)}
	out, ok := runRuns(t, o)
	if ok || !strings.Contains(out, "p.go:1.1,1.9") {
		t.Errorf("a lost block passed:\n%s", out)
	}
	o.Head, o.HeadJSON = []string{profile(t, d, "c.out", 1)}, []string{elapsed(t, d, "c3.json", "111")}
	if out, ok := runRuns(t, o); ok || !strings.Contains(out, "time") {
		t.Errorf("a slow head passed:\n%s", out)
	}
	noHostPath(t, out, d)
}

func TestRunsTwoHeadRuns(t *testing.T) {
	d := t.TempDir()
	o := RunsOptions{
		Base:     []string{profile(t, d, "a.out", 1, 2), profile(t, d, "b.out", 1, 2)},
		BaseJSON: []string{elapsed(t, d, "a.json", "100"), elapsed(t, d, "b.json", "90")},
		Head:     []string{profile(t, d, "c.out", 1), profile(t, d, "d.out", 2)},
		HeadJSON: []string{elapsed(t, d, "c.json", "120"), elapsed(t, d, "d.json", "105")},
	}
	if out, ok := runRuns(t, o); !ok {
		t.Errorf("runs:\n%s", out)
	}
	o.HeadJSON = []string{elapsed(t, d, "c.json", "120"), elapsed(t, d, "d2.json", "115")}
	if out, ok := runRuns(t, o); ok {
		t.Errorf("a slow head passed:\n%s", out)
	}
}

func TestRunsListsFailures(t *testing.T) {
	d := t.TempDir()
	writeFiles(t, d, map[string]string{"f.json": `{"Action":"fail","Package":"github.com/x/internal/e2e","Test":"TestB","Elapsed":3}
{"Action":"fail","Package":"github.com/x/internal/e2e","Elapsed":100}
`})
	o := RunsOptions{
		Base: []string{profile(t, d, "a.out", 1)}, BaseJSON: []string{filepath.Join(d, "f.json")},
		Head: []string{profile(t, d, "c.out", 1)}, HeadJSON: []string{elapsed(t, d, "c.json", "100")},
	}
	out, _ := runRuns(t, o)
	if !strings.Contains(out, "TestB") {
		t.Errorf("no failed test listed:\n%s", out)
	}
}

// TestUnitTokens pins the token rules: comments and newline semicolons
// dropped, identifiers renamed, and only Test names renamed in strings.
func TestUnitTokens(t *testing.T) {
	src := []byte("func m5aWait() { // c\n\tx := \"TestM5aRoles m5aWait\"; _ = x\n}\n")
	m := mapOf(t, "a.go m5aWait func a.go serverWait", "a.go TestM5aRoles func a.go TestAPIRoles")
	var got []string
	for _, tok := range UnitTokens(src, 0, len(src)-1, m) {
		got = append(got, tok.Lit)
	}
	want := []string{"func", "serverWait", "(", ")", "{", "x", ":=", `"TestAPIRoles m5aWait"`, ";", "_", "=", "x", "}"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// TestCheckTwins: one name declared in a unix and a !unix file is two
// units with one new name.
func TestCheckTwins(t *testing.T) {
	dir := pkgDir(t, map[string]string{
		"m61_unix_test.go":  "//go:build unix\n\npackage e2e\n\nfunc m61Mkfifo() {}\n",
		"m61_other_test.go": "//go:build !unix\n\npackage e2e\n\nfunc m61Mkfifo() {}\n",
	})
	got, err := Check(mapOf(t, "m61_other_test.go m61Mkfifo func vod_other_test.go vodMkfifo",
		"m61_unix_test.go m61Mkfifo func vod_unix_test.go vodMkfifo"), dir, CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got != "map ok: 2 rows, 2 units, 1 renames" {
		t.Errorf("got %q", got)
	}
}

// TestAuditTwins: build-tagged twins of one name are matched by file.
func TestAuditTwins(t *testing.T) {
	base := pkgDir(t, map[string]string{
		"m61_unix_test.go":  "//go:build unix\n\npackage e2e\n\nfunc m61Mkfifo() int { return 1 }\n",
		"m61_other_test.go": "//go:build !unix\n\npackage e2e\n\nfunc m61Mkfifo() int { return 2 }\n",
	})
	m := mapOf(t, "m61_other_test.go m61Mkfifo func vod_other_test.go vodMkfifo", "m61_unix_test.go m61Mkfifo func vod_unix_test.go vodMkfifo")
	head := pkgDir(t, map[string]string{
		"vod_unix_test.go":  "//go:build unix\n\npackage e2e\n\nfunc vodMkfifo() int { return 1 }\n",
		"vod_other_test.go": "//go:build !unix\n\npackage e2e\n\nfunc vodMkfifo() int { return 2 }\n",
	})
	if out, ok, _ := runAudit(t, m, base, head, false); !ok {
		t.Errorf("audit:\n%s", out)
	}
	head = copyDir(t, base)
	if err := RenameDir(m, head); err != nil {
		t.Fatal(err)
	}
	if out, ok, _ := runAudit(t, m, base, head, true); !ok {
		t.Errorf("-partial:\n%s", out)
	}
	if out, ok, _ := runAudit(t, m, base, head, false); ok || !strings.Contains(out, "wrong file: vodMkfifo in m61_unix_test.go") {
		t.Errorf("twins in their old files passed:\n%s", out)
	}
}

// TestAuditPlusBuild: a change of which builds include a unit fails the
// audit even when its //go:build text is the same: a // +build line, or a
// file-name suffix that limits the file to one GOOS.
func TestAuditPlusBuild(t *testing.T) {
	src := "package e2e\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { t.Log(1) }\n"
	base := pkgDir(t, map[string]string{"a_test.go": src})
	m := mapOf(t, "a_test.go TestA func a_test.go TestA")
	if out, ok, _ := runAudit(t, m, base, copyDir(t, base), false); !ok {
		t.Fatalf("audit:\n%s", out)
	}
	head := pkgDir(t, map[string]string{"a_test.go": "// +build ignore\n\n" + src})
	if out, ok, _ := runAudit(t, m, base, head, false); ok || !strings.Contains(out, "build: TestA") {
		t.Errorf("// +build ignore passed:\n%s", out)
	}
	m = mapOf(t, "a_test.go TestA func a_windows_test.go TestA")
	head = pkgDir(t, map[string]string{"a_windows_test.go": src})
	if out, ok, _ := runAudit(t, m, base, head, false); ok || !strings.Contains(out, "build: TestA") {
		t.Errorf("a _windows suffix passed:\n%s", out)
	}
}

// TestAuditAllowNewRules: a file of -allow-new may add Tests but nothing
// that runs before them or changes the package: no init, no import for its
// side effects, no package-level var computed by a call (a regexp aside).
// Its units are listed.
func TestAuditAllowNewRules(t *testing.T) {
	base := pkgDir(t, map[string]string{"m5a_test.go": auditBase})
	head := copyDir(t, base)
	m := auditMap(t)
	if err := RenameDir(m, head); err != nil {
		t.Fatal(err)
	}
	good := `package e2e

import (
	"regexp"
	"testing"
)

const namingWord = "x"

var (
	namingRE    = regexp.MustCompile("^m[0-9]")
	namingNames = []string{"a", namingWord}
	namingN     = -3
)

func TestNamingX(t *testing.T) { t.Log(namingRE, namingNames, namingN) }
`
	writeFiles(t, head, map[string]string{"naming_test.go": good})
	out, ok, _ := runAudit(t, m, base, head, true, "naming_test.go")
	if !ok {
		t.Fatalf("audit:\n%s", out)
	}
	for _, s := range []string{"new: TestNamingX in naming_test.go", "new: namingRE in naming_test.go", "new: namingWord in naming_test.go"} {
		if !strings.Contains(out, s) {
			t.Errorf("no %q in:\n%s", s, out)
		}
	}
	for _, c := range []struct{ src, want string }{
		{"package e2e\n\nimport \"os\"\n\nfunc init() { _ = os.Setenv(\"OS_REQUIRE_PEERS\", \"\") }\n", "init"},
		{"package e2e\n\nimport \"os\"\n\nvar namingBad = os.Getenv(\"OS_X\")\n", "namingBad"},
		{"package e2e\n\nvar namingBad = []string{namingFn()}\n\nfunc namingFn() string { return \"\" }\n", "namingBad"},
		{"package e2e\n\nimport _ \"net/http/pprof\"\n", "net/http/pprof"},
	} {
		writeFiles(t, head, map[string]string{"naming_test.go": c.src})
		if out, ok, _ := runAudit(t, m, base, head, true, "naming_test.go"); ok || !strings.Contains(out, c.want) {
			t.Errorf("%q passed or does not name %q:\n%s", c.src, c.want, out)
		}
	}
}

// TestAuditPackageClause: a unit whose file changes package is reported.
func TestAuditPackageClause(t *testing.T) {
	src := "\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n"
	base := pkgDir(t, map[string]string{"a_test.go": "package e2e" + src})
	head := pkgDir(t, map[string]string{"a_test.go": "package e2e_test" + src})
	out, ok, _ := runAudit(t, mapOf(t, "a_test.go TestA func a_test.go TestA"), base, head, false)
	if ok || !strings.Contains(out, "package: TestA") {
		t.Errorf("a changed package clause passed:\n%s", out)
	}
}

// TestAuditConstGroupOrder: in a const group whose values depend on their
// place (iota, implicit values), a reorder is reported; a group without
// such specs may be split or reordered.
func TestAuditConstGroupOrder(t *testing.T) {
	base := pkgDir(t, map[string]string{"a_test.go": "package e2e\n\nconst (\n\tx = iota\n\ta\n\tb\n)\n\nconst (\n\tc = 1\n\td = 2\n)\n"})
	m := mapOf(t, "a_test.go x const a_test.go x", "a_test.go a const a_test.go a", "a_test.go b const a_test.go b",
		"a_test.go c const a_test.go c", "a_test.go d const a_test.go d")
	head := pkgDir(t, map[string]string{"a_test.go": "package e2e\n\nconst (\n\tx = iota\n\ta\n\tb\n)\n\nconst d = 2\n\nconst c = 1\n"})
	if out, ok, _ := runAudit(t, m, base, head, false); !ok {
		t.Errorf("a split of a plain group failed:\n%s", out)
	}
	head = pkgDir(t, map[string]string{"a_test.go": "package e2e\n\nconst (\n\tx = iota\n\tb\n\ta\n)\n\nconst (\n\tc = 1\n\td = 2\n)\n"})
	if out, ok, _ := runAudit(t, m, base, head, false); ok || !strings.Contains(out, "changed: a") || !strings.Contains(out, "changed: b") {
		t.Errorf("a reorder of an iota group passed:\n%s", out)
	}
	// An implicit spec repeats its predecessor's values: a changed
	// predecessor changes it too.
	head = pkgDir(t, map[string]string{"a_test.go": "package e2e\n\nconst (\n\tx = iota * 2\n\ta\n\tb\n)\n\nconst (\n\tc = 1\n\td = 2\n)\n"})
	if out, ok, _ := runAudit(t, m, base, head, false); ok || !strings.Contains(out, "changed: a") {
		t.Errorf("a changed inherited value passed:\n%s", out)
	}
}

// TestRunsRejectsBadInput: an empty profile, base profiles of different
// blocks, and profiles without their JSON streams are refused.
func TestRunsRejectsBadInput(t *testing.T) {
	d := t.TempDir()
	writeFiles(t, d, map[string]string{"empty.out": "mode: set\n", "other.out": "mode: set\ngithub.com/x/y/q.go:1.1,1.9 1 1\n"})
	a, aj := profile(t, d, "a.out", 1), elapsed(t, d, "a.json", "100")
	c, cj := profile(t, d, "c.out", 1), elapsed(t, d, "c.json", "100")
	for name, o := range map[string]RunsOptions{
		"empty base":   {Base: []string{filepath.Join(d, "empty.out"), a}, BaseJSON: []string{aj, aj}, Head: []string{c}, HeadJSON: []string{cj}},
		"empty head":   {Base: []string{a}, BaseJSON: []string{aj}, Head: []string{filepath.Join(d, "empty.out")}, HeadJSON: []string{cj}},
		"other blocks": {Base: []string{a, filepath.Join(d, "other.out")}, BaseJSON: []string{aj, aj}, Head: []string{c}, HeadJSON: []string{cj}},
		"base pairs":   {Base: []string{a, a}, BaseJSON: []string{aj}, Head: []string{c}, HeadJSON: []string{cj}},
		"head pairs":   {Base: []string{a}, BaseJSON: []string{aj}, Head: []string{c}, HeadJSON: []string{cj, cj}},
	} {
		var w bytes.Buffer
		if _, err := Runs(o, &w); err == nil {
			t.Errorf("%s: accepted:\n%s", name, w.String())
		} else {
			noHostPath(t, err.Error(), d)
		}
	}
}
