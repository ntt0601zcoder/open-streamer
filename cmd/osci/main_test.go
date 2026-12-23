package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeGo answers the go commands of a run from out, keyed by the first two
// arguments of the listing commands, and records every call. A command that
// out does not have, the run of the tests, prints nothing.
type fakeGo struct {
	calls [][]string
	list  string // go list
	tests string // go test -list
	fail  string // the call that fails: "list", "tests" or "run"
}

func (f *fakeGo) run(_ context.Context, stdout io.Writer, _ []string, args ...string) error {
	f.calls = append(f.calls, args)
	kind, out := "run", ""
	switch {
	case args[0] == "list":
		kind, out = "list", f.list
	case slices.Contains(args, "-list"):
		kind, out = "tests", f.tests
	}
	_, _ = io.WriteString(stdout, out)
	if f.fail == kind {
		return errors.New("exit status 1")
	}
	return nil
}

// osci runs the command line args against f.
func osci(t *testing.T, f *fakeGo, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(t.Context(), f.run, args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestTestShard(t *testing.T) {
	const pkgs = "example.com/m/cmd/a\nexample.com/m/internal/e2e\nexample.com/m/pkg/b\nexample.com/m/pkg/c\n"
	flags := []string{"test", "-race", "-shuffle=on", "-count=1", "-timeout=20m", "-coverprofile=p.out"}

	f := &fakeGo{list: pkgs}
	code, stdout, stderr := osci(t, f, "test", "packages-1-of-2", "p.out")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "osci: packages-1-of-2: 2 of 3 packages\n")
	assert.Equal(t, [][]string{{"list", "./..."}, append(slices.Clone(flags), "example.com/m/cmd/a", "example.com/m/pkg/c")}, f.calls)

	f = &fakeGo{list: pkgs + "example.com/m/internal/soak\nexample.com/m/internal/soak/d\n"}
	code, stdout, stderr = osci(t, f, "test", "soak-1-of-1", "p.out")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "osci: soak-1-of-1: 2 of 2 packages\n")
	assert.Equal(t, append(slices.Clone(flags), "example.com/m/internal/soak", "example.com/m/internal/soak/d"), f.calls[1])

	f = &fakeGo{tests: listing("TestA", "TestB", "BenchmarkA", "TestC")}
	code, stdout, stderr = osci(t, f, "test", "e2e-1-of-2", "p.out")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "osci: e2e-1-of-2: 2 of 3 tests\n")
	assert.Equal(t, [][]string{
		{"test", "-race", "-list", ".", "./internal/e2e"},
		append(slices.Clone(flags), "-run", "^(TestA|TestC)$", "./internal/e2e"),
	}, f.calls)

	// A listing or a run that fails, and a shard with no test, fail the shard.
	for _, tc := range []struct {
		name  string
		f     *fakeGo
		shard string
		calls int
		want  string
	}{
		{"go list fails", &fakeGo{list: pkgs, fail: "list"}, "packages-1-of-1", 1, "go list"},
		{"no e2e", &fakeGo{list: "example.com/m/a\n"}, "packages-1-of-1", 1, "internal/e2e"},
		{"the packages fail", &fakeGo{list: pkgs, fail: "run"}, "packages-1-of-1", 2, "go test"},
		{"an empty shard of packages", &fakeGo{list: pkgs}, "packages-4-of-4", 1, "is empty"},
		{"only e2e", &fakeGo{list: "example.com/m/internal/e2e\n"}, "packages-1-of-1", 1, "is empty"},
		{"no soak", &fakeGo{list: pkgs}, "soak-1-of-1", 1, "is empty"},
		{"go test -list fails", &fakeGo{tests: listing("TestA"), fail: "tests"}, "e2e-1-of-1", 1, "go test -list"},
		{"a listing cut short", &fakeGo{tests: "TestA\n"}, "e2e-1-of-1", 1, "go test -list"},
		{"an empty shard", &fakeGo{tests: listing("TestA")}, "e2e-2-of-2", 1, "is empty"},
		{"the tests fail", &fakeGo{tests: listing("TestA"), fail: "run"}, "e2e-1-of-1", 2, "go test"},
	} {
		code, _, stderr := osci(t, tc.f, "test", tc.shard, "p.out")
		assert.Equal(t, 1, code, tc.name)
		assert.Contains(t, stderr, tc.want, tc.name)
		assert.Len(t, tc.f.calls, tc.calls, tc.name)
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"/a/path"},
		{"-/a/path"},
		{"test"},
		{"test", "packages-1-of-1"},
		{"test", "/a/path", "p.out"},
		{"test", "e2e-5-of-4", "p.out"},
		{"test", "packages", "p.out"},
		{"test", "packages-1-of-1", ""},
		{"test", "packages-1-of-1", "p.out", "/a/path"},
		{"merge"},
		{"merge", "/a/path"},
		{"notices"},
		{"notices", "/a/path"},
		{"notices", "", "/a/path"},
	} {
		f := &fakeGo{}
		code, stdout, stderr := osci(t, f, args...)
		assert.Equal(t, 2, code, "%q", args)
		assert.Empty(t, stdout, "%q", args)
		assert.True(t, strings.HasPrefix(stderr, "osci: usage: "), "%q: %s", args, stderr)
		assert.NotContains(t, stderr, "/a/path")
		assert.Empty(t, f.calls)
	}
	code, stdout, stderr := osci(t, &fakeGo{}, "-h")
	assert.Equal(t, 0, code)
	assert.Empty(t, stdout)
	assert.Equal(t, usageText, stderr)
}

func TestMergeCommand(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(text), 0o600))
		return p
	}
	a := write("a.out", "mode: atomic\nm/a.go:1.2,3.4 2 1\n")
	b := write("b.out", "mode: atomic\nm/a.go:1.2,3.4 2 2\n")
	bad := write("bad.out", "mode: atomic\nm/a.go:1.2,3.4 2\n")
	out := filepath.Join(dir, "coverage.out")

	// Nothing is written until every profile is read.
	for name, args := range map[string][]string{
		"a bad profile":             {"merge", out, a, bad},
		"a missing one":             {"merge", out, a, filepath.Join(dir, "absent.out")},
		"an output in no directory": {"merge", filepath.Join(dir, "absent", "x.out"), a},
	} {
		code, _, stderr := osci(t, &fakeGo{}, args...)
		assert.Equal(t, 1, code, name)
		assert.NotContains(t, stderr, dir, name)
		assert.NoFileExists(t, out, name)
	}
	_, _, stderr := osci(t, &fakeGo{}, "merge", out, a, bad)
	assert.Contains(t, stderr, "profile 2: line 2")

	code, stdout, stderr := osci(t, &fakeGo{}, "merge", out, a, b)
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "osci: merged 2 profiles: 1 blocks\n", stdout)
	got, err := os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, "mode: atomic\nm/a.go:1.2,3.4 2 3\n", string(got))
}

// TestShardsEqualOneRun runs a small module with the go command, whole and
// in shards: every test, Example and fuzz seed of its internal/e2e and of its
// other packages runs once in all, and the merged profile is the whole run's,
// though internal/e2e has code that several shards cover.
func TestShardsEqualOneRun(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("the go command is not on PATH")
	}
	cc, err := exec.CommandContext(t.Context(), gobin, "env", "CGO_ENABLED").Output()
	require.NoError(t, err)
	if strings.TrimSpace(string(cc)) != "1" {
		t.Skip("go test -race needs cgo")
	}

	dir := t.TempDir()
	for name, text := range map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"b/b.go": "// Package b has no test.\npackage b\n\n// F is not covered.\nfunc F() int { return 1 }\n",
		"a/a.go": "package a\n\n// F is covered by half.\nfunc F(b bool) int {\n\tif b {\n\t\treturn 1\n\t}\n\treturn 2\n}\n",
		"a/a_test.go": "package a\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\n" +
			"func TestF(t *testing.T) {\n\tfmt.Println(\"ran a.TestF\")\n\tF(true)\n}\n",
		"internal/soak/c_test.go": "package soak\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\n" +
			"func TestC(t *testing.T) {\n\tfmt.Println(\"ran soak.TestC\")\n}\n",
		"internal/e2e/e.go": "// Package e2e is code that every shard covers a part of.\npackage e2e\n\n" +
			"// G returns n's size.\nfunc G(n int) string {\n\tswitch {\n\tcase n > 100:\n\t\treturn \"big\"\n\tcase n > 10:\n\t\treturn \"some\"\n\t}\n\treturn \"small\"\n}\n",
		"internal/e2e/e_test.go": "package e2e\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\n" +
			"func ran(name string, n int) {\n\tfmt.Println(\"ran \" + name)\n\tG(n)\n}\n\n" +
			"func TestOne(t *testing.T)   { ran(t.Name(), 1) }\n" +
			"func TestOneMore(t *testing.T) { ran(t.Name(), 20) }\n" +
			"func TestSub(t *testing.T) {\n\tt.Run(\"x\", func(t *testing.T) { ran(t.Name(), 2) })\n\tt.Run(\"y\", func(t *testing.T) { ran(t.Name(), 3) })\n}\n" +
			"func FuzzG(f *testing.F) {\n\tf.Add(30)\n\tf.Fuzz(func(t *testing.T, n int) { ran(t.Name(), n) })\n}\n" +
			"func ExampleG() {\n\tfmt.Println(G(200))\n\t// Output: big\n}\n",
	} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(text), 0o600))
	}

	// goRun runs go in the module, with -v so that the run names each Example.
	goRun := func(ctx context.Context, stdout io.Writer, _ []string, args ...string) error {
		if args[0] == "test" {
			args = slices.Insert(slices.Clone(args), 1, "-v")
		}
		cmd := exec.CommandContext(ctx, gobin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local")
		cmd.Stdout, cmd.Stderr = stdout, stdout
		return cmd.Run()
	}
	ranRE := regexp.MustCompile(`(?m)^(?:ran \S+|--- PASS: Example\S*)`)
	merged := func(name string, profiles ...string) string {
		out := filepath.Join(dir, name)
		var stdout, stderr bytes.Buffer
		require.Equal(t, 0, run(t.Context(), goRun, append([]string{"merge", out}, profiles...), &stdout, &stderr), stderr.String())
		b, err := os.ReadFile(out)
		require.NoError(t, err)
		lines := strings.SplitAfter(string(b), "\n")
		slices.Sort(lines)
		return strings.Join(lines, "")
	}

	var whole bytes.Buffer
	one := filepath.Join(dir, "one.out")
	require.NoError(t, goRun(t.Context(), &whole, nil, "test", "-race", "-count=1", "-coverprofile="+one, "./..."), whole.String())
	want := ranRE.FindAllString(whole.String(), -1)
	slices.Sort(want)
	require.Len(t, want, 8, whole.String())

	shards := []string{"packages-1-of-2", "packages-2-of-2", "soak-1-of-1", "e2e-1-of-3", "e2e-2-of-3", "e2e-3-of-3"}
	got := make([]string, 0, len(want))
	profiles := make([]string, 0, len(shards))
	for _, name := range shards {
		profile := filepath.Join(dir, name+".out")
		var stdout, stderr bytes.Buffer
		require.Equal(t, 0, run(t.Context(), goRun, []string{"test", name, profile}, &stdout, &stderr), "%s%s", &stdout, &stderr)
		got = append(got, ranRE.FindAllString(stdout.String(), -1)...)
		profiles = append(profiles, profile)
	}
	slices.Sort(got)
	assert.Equal(t, want, got, "what the shards ran")
	assert.Equal(t, merged("whole.out", one), merged("merged.out", profiles...))
}
