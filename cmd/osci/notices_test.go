package main

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// noticesModule is a small module whose program links the module dep's root
// and its folder a, but not its folder b, and the module bare, whose licence
// stands only in a comment.
var noticesModule = map[string]string{
	"go.mod": "module example.com/m\n\ngo 1.26\n\nrequire (\n\texample.com/bare v0.2.0\n\texample.com/dep/v3 v3.1.0\n)\n\n" +
		"replace (\n\texample.com/bare => ./bare\n\texample.com/dep/v3 => ./dep\n)\n",
	"LICENSE": "The main module's.\n",
	"main.go": "package main\n\nimport (\n\t\"example.com/bare/x\"\n\t\"example.com/dep/v3\"\n\t\"example.com/dep/v3/a\"\n)\n\n" +
		"func main() { println(x.N + dep.N + a.N) }\n",
	"dep/go.mod":         "module example.com/dep/v3\n\ngo 1.26\n",
	"dep/dep.go":         "package dep\n\nconst N = 1\n",
	"dep/LICENSE":        "The licence of dep.\n",
	"dep/NOTICE.txt":     "The notice of dep.\n",
	"dep/license.go":     "package dep\n",
	"dep/README.md":      "Nothing.\n",
	"dep/a/a.go":         "package a\n\nconst N = 1\n",
	"dep/a/License.md":   "The licence of dep's a.\n",
	"dep/b/b.go":         "package b\n",
	"dep/b/LICENSE":      "The licence of dep's b.\n",
	"bare/go.mod":        "module example.com/bare\n\ngo 1.26\n",
	"bare/x/doc.go":      "// Package x has a doc comment.\npackage x\n",
	"bare/x/x.go":        "// Copyright of bare.\n//\n// Redistribution and\n// use are permitted.\n\npackage x\n\nconst N = 1\n",
	"bare/x/x_test.go":   "// Permission is hereby granted by a test.\n\npackage x\n",
	"bare/y/LICENSE":     "The licence of bare's y.\n",
	"bare/y/unlinked.go": "package y\n",
}

// module writes files into a new directory and returns it and its go command,
// which needs no network.
func module(t *testing.T, files map[string]string) (string, goCommand) {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("the go command is not on PATH")
	}
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(text), 0o600))
	}
	return dir, func(ctx context.Context, stdout io.Writer, env []string, args ...string) error {
		cmd := exec.CommandContext(ctx, gobin, args...)
		cmd.Dir = dir
		cmd.Env = append(append(os.Environ(), "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off"), env...)
		cmd.Stdout = stdout
		return cmd.Run()
	}
}

// buildFor builds the module's program for a target and returns its path.
func buildFor(t *testing.T, dir string, goCmd goCommand, goos, goarch string) string {
	t.Helper()
	out := filepath.Join(dir, "program-"+goos)
	require.NoError(t, goCmd(t.Context(), io.Discard, []string{"CGO_ENABLED=0", "GOOS=" + goos, "GOARCH=" + goarch},
		"build", "-trimpath", "-ldflags", "-s -w", "-o", out, "."))
	return out
}

// tree reads the files below dir, by slash-separated path.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	require.NoError(t, fs.WalkDir(os.DirFS(dir), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p))) //nolint:gosec // the test's own directory
		files[p] = string(b)
		return err
	}))
	return files
}

// TestNotices: the output holds the licences of what is linked, and of
// nothing else, for the host and for an AIX program, whose stripped file
// debug/buildinfo cannot read.
func TestNotices(t *testing.T) {
	dir, goCmd := module(t, noticesModule)
	programs := []string{
		buildFor(t, dir, goCmd, runtime.GOOS, runtime.GOARCH),
		buildFor(t, dir, goCmd, "aix", "ppc64"),
	}
	for i, args := range [][]string{programs[:1], programs[1:], programs} {
		out := filepath.Join(dir, "out", string(rune('a'+i)))
		require.NoError(t, os.MkdirAll(filepath.Dir(out), 0o750))
		var stdout, stderr bytes.Buffer
		require.Equal(t, 0, run(t.Context(), goCmd, append([]string{"notices", out}, args...), &stdout, &stderr), stderr.String())
		assert.Equal(t, "osci: the notices of Go and of 2 modules\n", stdout.String())

		got := tree(t, out)
		assert.Contains(t, got["go/LICENSE"], "The Go Authors")
		assert.Contains(t, got, "go/PATENTS")
		goVersion := strings.Fields(runtimeGo(t, goCmd))[0]
		assert.Equal(t, "example.com/bare v0.2.0 (a modified copy)\nexample.com/dep/v3 v3.1.0 (a modified copy)\ngo "+goVersion+"\n", got["MODULES"])
		for name := range got {
			if name == "MODULES" || strings.HasPrefix(name, "go/") {
				delete(got, name)
			}
		}
		assert.Equal(t, map[string]string{
			"example.com/dep/v3/LICENSE":                 "The licence of dep.\n",
			"example.com/dep/v3/NOTICE.txt":              "The notice of dep.\n",
			"example.com/dep/v3/a/License.md":            "The licence of dep's a.\n",
			"example.com/bare/x/LICENSE-from-source.txt": "From example.com/bare/x/x.go:\n\nCopyright of bare.\n\nRedistribution and\nuse are permitted.\n\n",
		}, got)
	}
}

func runtimeGo(t *testing.T, goCmd goCommand) string {
	t.Helper()
	var out bytes.Buffer
	require.NoError(t, goCmd(t.Context(), &out, nil, "env", "GOVERSION"))
	return out.String()
}

// TestScanBuildInfo: the scan finds what debug/buildinfo reads, and nothing in
// a file that holds the magic alone or a cut one.
func TestScanBuildInfo(t *testing.T) {
	dir, goCmd := module(t, noticesModule)
	program := buildFor(t, dir, goCmd, runtime.GOOS, runtime.GOARCH)
	want, err := buildinfo.ReadFile(program)
	require.NoError(t, err)
	data, err := os.ReadFile(program) //nolint:gosec // the test's own program
	require.NoError(t, err)

	const magic = "\xff Go buildinf:"
	assert.Equal(t, want, scanBuildInfo(data))
	assert.Equal(t, want, scanBuildInfo(append([]byte(magic+strings.Repeat("\x00", 40)), data...)), "a magic with no information before it")
	for _, text := range []string{"", "ELF", magic, magic + strings.Repeat("\x00", 40), magic + strings.Repeat("\xff", 60)} {
		assert.Nil(t, scanBuildInfo([]byte(text)), "%q", text)
	}
	at := bytes.Index(data, []byte(magic))
	assert.Nil(t, scanBuildInfo(data[at:at+60]), "a cut file")
}

// TestNoticesRefused: a module without a licence, and a program that is not
// this checkout's, fail, write nothing, and name no host path.
func TestNoticesRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string // over noticesModule; "" removes one
		after map[string]string // written once the program is built
		want  string
	}{
		{"no licence", map[string]string{"bare/x/x.go": "package x\n\nconst N = 1\n"}, nil, "the package example.com/bare/x has no licence"},
		{
			"a notice alone",
			map[string]string{"dep/LICENSE": "", "dep/PATENTS": "A grant.\n"},
			nil,
			"the package example.com/dep/v3 has no licence",
		},
		{
			"a comment that only names a licence",
			map[string]string{"bare/x/x.go": "// Use of this source code is governed by the licence in the LICENSE file.\n\npackage x\n\nconst N = 1\n"},
			nil,
			"the package example.com/bare/x has no licence",
		},
		{"an empty licence", map[string]string{"dep/LICENSE": " \n"}, nil, "the licence of example.com/dep/v3: LICENSE is empty"},
		{
			"another go.mod", nil,
			map[string]string{"go.mod": strings.ReplaceAll(noticesModule["go.mod"], "v3.1.0", "v3.1.1")},
			"its modules are not those of this checkout's go.mod",
		},
		{"no go.mod", nil, map[string]string{"go.mod": "module"}, "go list: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{}
			for name, text := range noticesModule {
				files[name] = text
			}
			for name, text := range tc.files {
				files[name] = text
				if text == "" {
					delete(files, name)
				}
			}
			dir, goCmd := module(t, files)
			program := buildFor(t, dir, goCmd, runtime.GOOS, runtime.GOARCH)
			for name, text := range tc.after {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
			}
			out := filepath.Join(dir, "out")
			var stdout, stderr bytes.Buffer
			assert.Equal(t, 1, run(t.Context(), goCmd, []string{"notices", out, program}, &stdout, &stderr))
			assert.Contains(t, stderr.String(), "osci: notices: program 1: ")
			assert.Contains(t, stderr.String(), tc.want)
			assert.NotContains(t, stderr.String(), dir)
			assert.Empty(t, stdout.String())
			assert.NoDirExists(t, out)
		})
	}

	dir, goCmd := module(t, noticesModule)
	program := buildFor(t, dir, goCmd, runtime.GOOS, runtime.GOARCH)
	text := filepath.Join(dir, "main.go")
	out := filepath.Join(dir, "out")
	other := func(_ context.Context, stdout io.Writer, _ []string, args ...string) error {
		_, _ = io.WriteString(stdout, "go1.1\n")
		if args[0] != "env" {
			return errors.New("the wrong Go was asked")
		}
		return nil
	}
	fails := func(context.Context, io.Writer, []string, ...string) error { return errors.New("exit status 1") }
	for _, tc := range []struct {
		name  string
		goCmd goCommand
		args  []string
		want  string
	}{
		{"no program", goCmd, []string{out, program, text}, "program 2: it has no Go build information"},
		{"a missing file", goCmd, []string{out, filepath.Join(dir, "absent")}, "program 1: "},
		{"another Go", other, []string{out, program}, "and go is go1.1: set GOTOOLCHAIN=go"},
		{"go fails", fails, []string{out, program}, "program 1: go env: exit status 1"},
		{"an output that exists", goCmd, []string{dir, program}, "the output cannot be written"},
	} {
		var stdout, stderr bytes.Buffer
		assert.Equal(t, 1, run(t.Context(), tc.goCmd, append([]string{"notices"}, tc.args...), &stdout, &stderr), tc.name)
		assert.Contains(t, stderr.String(), tc.want, tc.name)
		assert.NotContains(t, stderr.String(), dir, tc.name)
		assert.NoDirExists(t, out, tc.name)
	}
}

// TestReleaseHasEveryLicence: every package of openstreamer, on every platform
// of a release, and of ostranscoder, on its two, has a licence. A dependency
// without one fails here, long before scripts/release/build.sh would refuse
// the release.
func TestReleaseHasEveryLicence(t *testing.T) {
	const module = "github.com/ntt0601zcoder/open-streamer/v2/cmd/"
	root := filepath.Join("..", "..")
	list, err := os.ReadFile(filepath.Join(root, "scripts", "release", "platforms.txt"))
	require.NoError(t, err)
	var targets []linked
	for line := range strings.Lines(string(list)) {
		f := strings.Fields(line)
		require.GreaterOrEqual(t, len(f), 3, "%q", line)
		env := append([]string{"GOOS=" + f[1], "GOARCH=" + f[2], "CGO_ENABLED=0"}, f[3:]...)
		targets = append(targets, linked{program: module + "openstreamer", env: env})
	}
	for _, arch := range []string{"amd64", "arm64"} {
		env := []string{"GOOS=linux", "GOARCH=" + arch, "CGO_ENABLED=1"}
		targets = append(targets, linked{program: module + "ostranscoder", env: env, tags: "libav"})
	}

	goCmd := func(ctx context.Context, stdout io.Writer, env []string, args ...string) error {
		cmd := exec.CommandContext(ctx, "go", args...)
		cmd.Dir, cmd.Stdout, cmd.Env = root, stdout, append(os.Environ(), env...)
		return cmd.Run()
	}
	version := strings.Fields(runtimeGo(t, goCmd))[0]
	// Four at a time: each go list reads every package's files.
	slots := make(chan struct{}, 4)
	got := make([][]string, len(targets))
	var wg sync.WaitGroup
	for i, l := range targets {
		l.version = version
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			pkgs, err := listLinked(t.Context(), goCmd, l)
			if !assert.NoError(t, err, "%s %v", l.program, l.env) {
				return
			}
			c := collected{files: map[string][]byte{}, modules: map[string]bool{}}
			got[i], err = c.add(pkgs, l.version)
			assert.NoError(t, err, "%s %v", l.program, l.env)
			assert.Contains(t, c.files, "go/LICENSE", "%v", l.env)
			// What archives.sh packs: no other character in a name.
			for name := range c.files {
				assert.Regexp(t, `^[A-Za-z0-9._+/-]+$`, name)
			}
		})
	}
	wg.Wait()
	has := func(modules []string, path string) bool {
		return slices.ContainsFunc(modules, func(m string) bool { return strings.HasPrefix(m, path+" ") })
	}
	assert.True(t, has(got[0], "github.com/datarhei/gosrt"), "%q", got[0])
	assert.True(t, has(got[len(got)-1], "github.com/asticode/go-astiav"), "%q", got[len(got)-1])
}
